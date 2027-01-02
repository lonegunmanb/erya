package collab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestCollabPostgresSubsystems(t *testing.T) {
	t.Run("collab_postgres_submit_delta_semantic_patch_and_idempotency_receipt", testCollabPostgresSubmitDeltaSemanticPatchAndIdempotencyReceipt)
	t.Run("collab_postgres_comments_and_delegations_full_lifecycle", testCollabPostgresCommentsAndDelegationsFullLifecycle)
	t.Run("collab_postgres_idempotency_payload_mismatch_and_expired_or_revoked_delegation", testCollabPostgresIdempotencyPayloadMismatchAndExpiredOrRevokedDelegation)
	t.Run("collab_postgres_delegation_new_scopes_roundtrip_and_fail_closed", testCollabPostgresDelegationNewScopesRoundTripAndFailClosed)
	t.Run("collab_postgres_delegation_multi_prefix_attenuation_depth_and_cascade", testCollabPostgresDelegationMultiPrefixAttenuationDepthAndCascade)
	t.Run("collab_postgres_collation_parity", testCollabPostgresCollationParity)
}

func TestCollabPostgresSubsystems_Adversarial(t *testing.T) {
	// Probe 1 (sibling entrypoints): concurrent_submit_delta_same_operation_id_and_same_base_rev runs SubmitDraftDelta and ApplySemanticPatch races in separate phases; delta_ring_limit_snapshot_split coordinates ListDraftDeltas with a concurrent SubmitDraftDelta; concurrent_revoke_delegation_preserves_first_timestamp covers delegation revocation separately.
	// Probe 2 (shared keys/quotas): delta_ring_limit_snapshot_split, cross_draft_receipt_prune_deadlock, receipt_prune_quota_deadlock, receipt_prune_statement_count, cas_create_unique_race, and concurrent_revoke_delegation_preserves_first_timestamp exercise shared receipt keys, quota boundaries, prune backlogs, and ring-pruned history.
	// Probe 3 (independent oracles): postgres_semantic_patch_rebase_history verifies persisted contiguous deltas and replay; concurrent_revoke_delegation_preserves_first_timestamp verifies stored revocation timestamps; receipt_prune_quota_deadlock verifies exactly the two new receipts remain.
	// Probe 4 (fault rollback/replay purity): cas_create_unique_race verifies failed INSERT rollback plus replay/conflict purity; cross_draft_receipt_prune_deadlock and receipt_prune_quota_deadlock verify atomic mutation and receipt commits under contention; receipt_prune_statement_count verifies bounded cleanup work.
	// Probe 5 (real external seam): all subtests use pgtest real PostgreSQL schemas through production collab stores; postgres_semantic_patch_rebase_history crosses real SQL history reconstruction and UTF-16 delta replay.
	t.Run("concurrent_submit_delta_same_operation_id_and_same_base_rev", testCollabPostgresConcurrentDeltasAndPatches)
	t.Run("concurrent_revoke_delegation_preserves_first_timestamp", testCollabPostgresConcurrentRevokeDelegation)
	t.Run("concurrent_distinct_revoke_and_grandchild_mint", testCollabPostgresConcurrentDistinctRevokeAndMint)
	t.Run("delta_ring_limit_snapshot_split", testCollabPostgresListDraftDeltasSnapshotIsolation)
	t.Run("cross_draft_receipt_prune_deadlock", testCollabPostgresCrossDraftReceiptPruneNoDeadlock)
	t.Run("receipt_prune_quota_deadlock", testCollabPostgresReceiptPruneQuotaDeadlock)
	t.Run("receipt_prune_statement_count", testCollabPostgresReceiptPruneStatementCount)
	t.Run("cas_create_unique_race", testCollabPostgresCASCreateUniqueRace)
	t.Run("postgres_semantic_patch_rebase_history", testCollabPostgresSemanticPatchRebaseHistory)
}

func openCollabPostgresSubsystemsStore(t *testing.T) (*sql.DB, Store, DraftCollabStore, DelegationStore, context.Context) {
	t.Helper()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	store, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	drafts, ok := store.(DraftCollabStore)
	if !ok {
		t.Fatalf("store %T does not implement DraftCollabStore", store)
	}
	delegations, ok := store.(DelegationStore)
	if !ok {
		t.Fatalf("store %T does not implement DelegationStore", store)
	}
	return schemaDB, store, drafts, delegations, ctx
}

func testCollabPostgresSubmitDeltaSemanticPatchAndIdempotencyReceipt(t *testing.T) {
	t.Parallel()
	_, store, drafts, _, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)

	initial := "# 草稿 😀\n\nalpha beta\n"
	created, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:ce36",
		ExpectedRev:     0,
		ContentMarkdown: initial,
		Summary:         "initial",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS create: %v", err)
	}
	draftID := created.Draft.DraftID
	if draftID == "" || created.Draft.DraftRev != 1 {
		t.Fatalf("created draft = %+v, want nonempty id and rev 1", created.Draft)
	}

	emojiStart, err := UTF8OffsetToUTF16(initial, len("# 草稿 "))
	if err != nil {
		t.Fatalf("UTF8OffsetToUTF16: %v", err)
	}
	deltaReq := SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: emojiStart, To: emojiStart + 2, Insert: "🚀"}},
		OperationID:     "op-delta-emoji",
		Summary:         "swap emoji",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Second),
	}
	deltaRes, err := drafts.SubmitDraftDelta(ctx, deltaReq)
	if err != nil {
		t.Fatalf("SubmitDraftDelta: %v", err)
	}
	wantAfterDelta := "# 草稿 🚀\n\nalpha beta\n"
	if deltaRes.Draft.DraftRev != 2 || deltaRes.Draft.ContentMarkdown != wantAfterDelta {
		t.Fatalf("delta result = rev %d content %q, want rev 2 content %q", deltaRes.Draft.DraftRev, deltaRes.Draft.ContentMarkdown, wantAfterDelta)
	}
	if deltaRes.Delta == nil || deltaRes.Delta.Rev != 2 || deltaRes.Delta.BaseRev != 1 || deltaRes.Delta.OperationID != "op-delta-emoji" {
		t.Fatalf("delta metadata = %+v", deltaRes.Delta)
	}
	deltaReplay, err := drafts.SubmitDraftDelta(ctx, deltaReq)
	if err != nil {
		t.Fatalf("SubmitDraftDelta replay: %v", err)
	}
	if !deltaReplay.IdempotentReplay || deltaReplay.Draft.DraftRev != 2 || deltaReplay.Draft.ContentMarkdown != wantAfterDelta {
		t.Fatalf("delta replay = %+v, want idempotent rev 2 replay", deltaReplay)
	}

	receipt, err := drafts.GetDraftReceipt(ctx, draftID, "op-delta-emoji", now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("GetDraftReceipt: %v", err)
	}
	if receipt.ResultRev != 2 || receipt.RequestHash == "" || receipt.ResponseJSON == "" {
		t.Fatalf("receipt = %+v, want result_rev=2 with hash and response", receipt)
	}
	if _, err := drafts.GetDraftReceipt(ctx, draftID, "op-delta-emoji", receipt.ExpiresAt.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired GetDraftReceipt = %v, want ErrNotFound", err)
	}

	patchReq := SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     1,
		OperationID: "op-patch-alpha",
		Operations: []PatchOperation{{
			Op:      PatchOpReplaceHunk,
			OldText: "alpha",
			NewText: "ALPHA",
		}},
		Summary:         "uppercase alpha",
		EditorPrincipal: "agent:worker",
		DelegationID:    "dlg-worker",
		Now:             now.Add(3 * time.Second),
	}
	patchRes, err := drafts.ApplySemanticPatch(ctx, patchReq)
	if err != nil {
		t.Fatalf("ApplySemanticPatch: %v", err)
	}
	wantAfterPatch := "# 草稿 🚀\n\nALPHA beta\n"
	if patchRes.Draft.DraftRev != 3 || patchRes.Draft.ContentMarkdown != wantAfterPatch {
		t.Fatalf("patch result = rev %d content %q, want rev 3 content %q", patchRes.Draft.DraftRev, patchRes.Draft.ContentMarkdown, wantAfterPatch)
	}
	patchReplay, err := drafts.ApplySemanticPatch(ctx, patchReq)
	if err != nil {
		t.Fatalf("ApplySemanticPatch replay: %v", err)
	}
	if !patchReplay.IdempotentReplay || patchReplay.Draft.DraftRev != 3 {
		t.Fatalf("patch replay = %+v, want idempotent rev 3 replay", patchReplay)
	}

	casReq := PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:ce36",
		ExpectedRev:     3,
		ContentMarkdown: "# 草稿 🚀\n\nALPHA beta\n\ncas-updated\n",
		Summary:         "cas update",
		OperationID:     "op-cas-owner-entity",
		EditorPrincipal: "user:alice",
		Now:             now.Add(4 * time.Second),
	}
	casRes, err := drafts.PutUserDraftCAS(ctx, casReq)
	if err != nil {
		t.Fatalf("PutUserDraftCAS update: %v", err)
	}
	if casRes.Draft.DraftRev != 4 || casRes.Draft.ContentMarkdown != casReq.ContentMarkdown {
		t.Fatalf("cas result = rev %d content %q", casRes.Draft.DraftRev, casRes.Draft.ContentMarkdown)
	}
	casReplay, err := drafts.PutUserDraftCAS(ctx, casReq)
	if err != nil {
		t.Fatalf("PutUserDraftCAS replay: %v", err)
	}
	if !casReplay.IdempotentReplay || casReplay.Draft.DraftRev != 4 {
		t.Fatalf("cas replay = %+v, want idempotent rev 4 replay", casReplay)
	}

	casByIDReq := PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		DraftID:         draftID,
		ExpectedRev:     4,
		ContentMarkdown: "# 草稿 🚀\n\nALPHA beta\n\ncas-by-id\n",
		Summary:         "cas by id",
		OperationID:     "op-cas-by-id",
		EditorPrincipal: "user:alice",
		Now:             now.Add(5 * time.Second),
	}
	casByIDRes, err := drafts.PutUserDraftCAS(ctx, casByIDReq)
	if err != nil {
		t.Fatalf("PutUserDraftCAS by id: %v", err)
	}
	if casByIDRes.Draft.DraftRev != 5 {
		t.Fatalf("cas by id rev = %d, want 5", casByIDRes.Draft.DraftRev)
	}
	casByIDReplay, err := drafts.PutUserDraftCAS(ctx, casByIDReq)
	if err != nil {
		t.Fatalf("PutUserDraftCAS by id replay: %v", err)
	}
	if !casByIDReplay.IdempotentReplay || casByIDReplay.Draft.DraftRev != 5 {
		t.Fatalf("cas by id replay = %+v, want idempotent rev 5 replay", casByIDReplay)
	}

	deltas, draft, err := drafts.ListDraftDeltas(ctx, draftID, 1)
	if err != nil {
		t.Fatalf("ListDraftDeltas: %v", err)
	}
	if len(deltas) != 4 || draft.DraftRev != 5 {
		t.Fatalf("ListDraftDeltas = %d deltas at rev %d, want 4 deltas at rev 5", len(deltas), draft.DraftRev)
	}
	for i, delta := range deltas {
		wantRev := uint64(i + 2)
		if delta.Rev != wantRev || delta.BaseRev != wantRev-1 {
			t.Fatalf("delta[%d] = rev %d base %d, want rev %d base %d", i, delta.Rev, delta.BaseRev, wantRev, wantRev-1)
		}
	}
	emptyDeltas, draft, err := drafts.ListDraftDeltas(ctx, draftID, 5)
	if err != nil || len(emptyDeltas) != 0 || draft.DraftRev != 5 {
		t.Fatalf("ListDraftDeltas(latest) = %d deltas rev %d err %v", len(emptyDeltas), draft.DraftRev, err)
	}

	if err := drafts.DeleteUserDraftCAS(ctx, "user:alice", draftID, 4); !errors.Is(err, ErrStaleDraftRevision) {
		t.Fatalf("DeleteUserDraftCAS(stale) = %v, want ErrStaleDraftRevision", err)
	}
	if err := drafts.DeleteUserDraftCAS(ctx, "user:alice", draftID, 5); err != nil {
		t.Fatalf("DeleteUserDraftCAS: %v", err)
	}
	if _, err := drafts.GetUserDraftByID(ctx, draftID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUserDraftByID after delete = %v, want ErrNotFound", err)
	}
	if _, _, err := drafts.ListDraftDeltas(ctx, draftID, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListDraftDeltas after delete = %v, want ErrNotFound", err)
	}
	if _, err := store.GetUserDraft(ctx, "user:alice", "ent:ce36"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUserDraft after delete = %v, want ErrNotFound", err)
	}
}

func testCollabPostgresCommentsAndDelegationsFullLifecycle(t *testing.T) {
	t.Parallel()
	_, store, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)

	target := CommentTarget{Kind: CommentTargetSpacePending, ID: "pending:pg-1", SpacePath: "/research"}
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:editor"}
	reviewer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:reviewer"}
	rootAt := now.Add(time.Second)
	root, err := store.CreateReviewComment(ctx, ReviewComment{
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		AnchorRef:       "section:引用#1",
		Body:            "O'Brien said:\n\"请核对原文。\"",
		AuthorPrincipal: author,
		CreatedAt:       rootAt,
	})
	if err != nil {
		t.Fatalf("CreateReviewComment root: %v", err)
	}
	if root.CommentID == "" || root.Resolved || root.ResolvedBy != nil {
		t.Fatalf("root comment = %+v", root)
	}
	reply, err := store.CreateReviewComment(ctx, ReviewComment{
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		ParentCommentID: root.CommentID,
		Body:            "Checked the source",
		AuthorPrincipal: reviewer,
		CreatedAt:       rootAt.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("CreateReviewComment reply: %v", err)
	}

	comments, err := store.ListReviewComments(ctx, target)
	if err != nil {
		t.Fatalf("ListReviewComments: %v", err)
	}
	if len(comments) != 2 || !reflect.DeepEqual(comments, []ReviewComment{root, reply}) {
		t.Fatalf("ListReviewComments = %+v, want [%+v %+v]", comments, root, reply)
	}
	unresolved, err := store.CountUnresolvedReviewComments(ctx, target)
	if err != nil || unresolved != 2 {
		t.Fatalf("CountUnresolvedReviewComments = %d err %v, want 2", unresolved, err)
	}

	wrongTarget := target
	wrongTarget.SpacePath = "/sibling"
	if _, err := store.SetReviewCommentResolved(ctx, wrongTarget, root.CommentID, true, reviewer); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetReviewCommentResolved(wrong target) = %v, want ErrNotFound", err)
	}
	resolved, err := store.SetReviewCommentResolved(ctx, target, root.CommentID, true, reviewer)
	if err != nil {
		t.Fatalf("SetReviewCommentResolved(true): %v", err)
	}
	if !resolved.Resolved || resolved.ResolvedBy == nil || !reflect.DeepEqual(*resolved.ResolvedBy, reviewer) {
		t.Fatalf("resolved comment = %+v, want resolved by reviewer", resolved)
	}
	unresolved, err = store.CountUnresolvedReviewComments(ctx, target)
	if err != nil || unresolved != 1 {
		t.Fatalf("CountUnresolvedReviewComments after resolve = %d err %v, want 1", unresolved, err)
	}
	reopened, err := store.SetReviewCommentResolved(ctx, target, root.CommentID, false, reviewer)
	if err != nil {
		t.Fatalf("SetReviewCommentResolved(false): %v", err)
	}
	if reopened.Resolved || reopened.ResolvedBy != nil {
		t.Fatalf("reopened comment = %+v, want unresolved with nil ResolvedBy", reopened)
	}
	unresolved, err = store.CountUnresolvedReviewComments(ctx, target)
	if err != nil || unresolved != 2 {
		t.Fatalf("CountUnresolvedReviewComments after reopen = %d err %v, want 2", unresolved, err)
	}

	issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []DelegationScope{DelegationScopeDraftWrite, DelegationScopeDraftRead},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken: %v", err)
	}
	if verified.DelegationID != issued.Credential.DelegationID || verified.OwnerUserID != "user:alice" || verified.AgentID != "agent:bot" {
		t.Fatalf("verified delegation = %+v", verified)
	}
	if !reflect.DeepEqual(verified.Scopes, []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite}) {
		t.Fatalf("verified scopes = %+v", verified.Scopes)
	}
	got, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID)
	if err != nil || !reflect.DeepEqual(got, verified) {
		t.Fatalf("GetDelegation = %+v err %v, want %+v", got, err, verified)
	}
	if _, err := delegations.GetDelegation(ctx, "user:bob", issued.Credential.DelegationID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user GetDelegation = %v, want ErrNotFound", err)
	}
	listed, err := delegations.ListDelegations(ctx, "user:alice")
	if err != nil || len(listed) != 1 || !reflect.DeepEqual(listed[0], verified) {
		t.Fatalf("ListDelegations = %+v err %v, want [%+v]", listed, err, verified)
	}
	if _, err := delegations.RevokeDelegation(ctx, "user:bob", issued.Credential.DelegationID, now.Add(10*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user RevokeDelegation = %v, want ErrNotFound", err)
	}
	firstRevoke := now.Add(10 * time.Minute)
	revoked, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, firstRevoke)
	if err != nil || revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(firstRevoke) {
		t.Fatalf("RevokeDelegation = %+v err %v, want revoked_at %v", revoked, err, firstRevoke)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(11*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken after revoke = %v, want ErrDelegationRevoked", err)
	}
	secondRevoke, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, now.Add(20*time.Minute))
	if err != nil || secondRevoke.RevokedAt == nil || !secondRevoke.RevokedAt.Equal(firstRevoke) {
		t.Fatalf("second RevokeDelegation = %+v err %v, want preserved revoked_at %v", secondRevoke, err, firstRevoke)
	}
}

func testCollabPostgresIdempotencyPayloadMismatchAndExpiredOrRevokedDelegation(t *testing.T) {
	t.Parallel()
	schemaDB, _, drafts, delegations, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 3, 10, 0, 0, 0, time.UTC)

	initial := "payload-0"
	created, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:mismatch",
		ExpectedRev:     0,
		ContentMarkdown: initial,
		Summary:         "initial",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS: %v", err)
	}
	draftID := created.Draft.DraftID
	end := UTF16Len(initial)
	firstDelta := SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: end, To: end, Insert: " one"}},
		OperationID:     "op-mismatch",
		Summary:         "first payload",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Second),
	}
	firstRes, err := drafts.SubmitDraftDelta(ctx, firstDelta)
	if err != nil {
		t.Fatalf("SubmitDraftDelta first: %v", err)
	}
	if firstRes.Draft.DraftRev != 2 || firstRes.Draft.ContentMarkdown != "payload-0 one" {
		t.Fatalf("first delta = rev %d content %q", firstRes.Draft.DraftRev, firstRes.Draft.ContentMarkdown)
	}
	conflictDelta := firstDelta
	conflictDelta.ExpectedRev = 2
	conflictDelta.Changes = []SpanChange{{From: end, To: end, Insert: " two"}}
	conflictDelta.Summary = "second payload"
	conflictDelta.Now = now.Add(2 * time.Second)
	if _, err := drafts.SubmitDraftDelta(ctx, conflictDelta); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting SubmitDraftDelta = %v, want ErrIdempotencyConflict", err)
	}
	afterConflict, err := drafts.GetUserDraftByID(ctx, draftID)
	if err != nil || afterConflict.DraftRev != 2 || afterConflict.ContentMarkdown != "payload-0 one" {
		t.Fatalf("draft after conflict = %+v err %v, want unchanged rev 2", afterConflict, err)
	}

	firstPatch := SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     2,
		OperationID: "op-patch-mismatch",
		Operations: []PatchOperation{{
			Op:      PatchOpReplaceHunk,
			OldText: "one",
			NewText: "ONE",
		}},
		Summary:         "patch payload",
		EditorPrincipal: "agent:bot",
		Now:             now.Add(3 * time.Second),
	}
	patched, err := drafts.ApplySemanticPatch(ctx, firstPatch)
	if err != nil {
		t.Fatalf("ApplySemanticPatch first: %v", err)
	}
	if patched.Draft.DraftRev != 3 || patched.Draft.ContentMarkdown != "payload-0 ONE" {
		t.Fatalf("first patch = rev %d content %q", patched.Draft.DraftRev, patched.Draft.ContentMarkdown)
	}
	conflictPatch := firstPatch
	conflictPatch.BaseRev = 3
	conflictPatch.Operations = []PatchOperation{{
		Op:      PatchOpReplaceHunk,
		OldText: "ONE",
		NewText: "one!",
	}}
	conflictPatch.Now = now.Add(4 * time.Second)
	if _, err := drafts.ApplySemanticPatch(ctx, conflictPatch); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting ApplySemanticPatch = %v, want ErrIdempotencyConflict", err)
	}

	if _, err := schemaDB.ExecContext(ctx, `UPDATE draft_idempotency_receipts SET expires_at = $1
		WHERE draft_id = $2 AND operation_id = $3`, formatTime(now.Add(-time.Minute)), draftID, "op-mismatch"); err != nil {
		t.Fatalf("expire receipt: %v", err)
	}
	reused := SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     3,
		Changes:         []SpanChange{{From: UTF16Len("payload-0 ONE"), To: UTF16Len("payload-0 ONE"), Insert: " reused"}},
		OperationID:     "op-mismatch",
		Summary:         "reused after expiry",
		EditorPrincipal: "user:alice",
		Now:             now.Add(5 * time.Second),
	}
	reusedRes, err := drafts.SubmitDraftDelta(ctx, reused)
	if err != nil {
		t.Fatalf("SubmitDraftDelta after receipt expiry: %v", err)
	}
	if reusedRes.IdempotentReplay || reusedRes.Draft.DraftRev != 4 || reusedRes.Draft.ContentMarkdown != "payload-0 ONE reused" {
		t.Fatalf("reused receipt result = %+v", reusedRes)
	}
	newReceipt, err := drafts.GetDraftReceipt(ctx, draftID, "op-mismatch", now.Add(6*time.Second))
	if err != nil || newReceipt.ResultRev != 4 {
		t.Fatalf("refreshed GetDraftReceipt = %+v err %v, want result_rev=4", newReceipt, err)
	}

	expiredDelegation, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []DelegationScope{DelegationScopeDraftRead},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateDelegation expired: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, expiredDelegation.Token, now.Add(2*time.Minute)); !errors.Is(err, ErrDelegationExpired) {
		t.Fatalf("VerifyDelegationToken expired = %v, want ErrDelegationExpired", err)
	}
	revokedDelegation, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []DelegationScope{DelegationScopeDraftWrite},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation revoke: %v", err)
	}
	if _, err := delegations.RevokeDelegation(ctx, "user:alice", revokedDelegation.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("RevokeDelegation: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, revokedDelegation.Token, now.Add(3*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken revoked = %v, want ErrDelegationRevoked", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, "erya_dlg_unknown", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("VerifyDelegationToken unknown = %v, want ErrNotFound", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, "", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("VerifyDelegationToken empty = %v, want ErrNotFound", err)
	}
}

func testCollabPostgresDelegationNewScopesRoundTripAndFailClosed(t *testing.T) {
	t.Parallel()
	schemaDB, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)

	issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes: []DelegationScope{
			DelegationScopeObservationWrite,
			DelegationScopeEventsPoll,
			DelegationScopeEventsPoll,
		},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	wantScopes := []DelegationScope{DelegationScopeEventsPoll, DelegationScopeObservationWrite}
	if !reflect.DeepEqual(issued.Credential.Scopes, wantScopes) {
		t.Fatalf("issued scopes = %+v, want %+v", issued.Credential.Scopes, wantScopes)
	}
	verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("VerifyDelegationToken: %v", err)
	}
	if !reflect.DeepEqual(verified.Scopes, wantScopes) {
		t.Fatalf("verified scopes = %+v, want %+v", verified.Scopes, wantScopes)
	}
	for _, denied := range []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite, DelegationScopeWikiPublish} {
		if verified.HasScope(denied) {
			t.Fatalf("verified HasScope(%q) = true, want false", denied)
		}
	}
	got, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID)
	if err != nil || !reflect.DeepEqual(got.Scopes, wantScopes) {
		t.Fatalf("GetDelegation = %+v err %v, want scopes %+v", got, err, wantScopes)
	}
	listed, err := delegations.ListDelegations(ctx, "user:alice")
	if err != nil || len(listed) != 1 || !reflect.DeepEqual(listed[0].Scopes, wantScopes) {
		t.Fatalf("ListDelegations = %+v err %v, want one with scopes %+v", listed, err, wantScopes)
	}

	for _, bad := range []DelegationScope{
		"events:pol",
		"events:poll ",
		"observation:read",
		"observation:write ",
		"draft:rad",
		"wiki:published",
		"DRAFT:READ",
		"admin:all",
	} {
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID: "user:alice",
			AgentID:     "agent:bot",
			Scopes:      []DelegationScope{DelegationScopeEventsPoll, bad},
			SpacePrefix: "/research",
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		}); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("CreateDelegation with bad scope %q = %v, want ErrInvalidDelegation", bad, err)
		}
	}

	revoked, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, now.Add(5*time.Minute))
	if err != nil || revoked.RevokedAt == nil || !reflect.DeepEqual(revoked.Scopes, wantScopes) {
		t.Fatalf("RevokeDelegation = %+v err %v, want revoked_at and scopes %+v", revoked, err, wantScopes)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(6*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken after revoke = %v, want ErrDelegationRevoked", err)
	}

	corrupt, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []DelegationScope{DelegationScopeEventsPoll},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation corrupt target: %v", err)
	}
	if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET scopes_json = $1 WHERE delegation_id = $2`,
		`["events:poll","events:pol"]`, corrupt.Credential.DelegationID); err != nil {
		t.Fatalf("corrupt Postgres scopes_json: %v", err)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, corrupt.Token, now.Add(time.Minute)); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("VerifyDelegationToken with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.GetDelegation(ctx, "user:alice", corrupt.Credential.DelegationID); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("GetDelegation with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
	if _, err := delegations.ListDelegations(ctx, "user:alice"); !errors.Is(err, ErrInvalidDelegation) {
		t.Fatalf("ListDelegations with corrupt scopes = %v, want ErrInvalidDelegation", err)
	}
}

func testCollabPostgresConcurrentDeltasAndPatches(t *testing.T) {
	t.Parallel()
	_, _, drafts, _, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 4, 11, 0, 0, 0, time.UTC)

	sameOpDraft, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:same-op",
		ExpectedRev:     0,
		ContentMarkdown: "base content",
		Summary:         "base",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS same-op draft: %v", err)
	}
	sameOpID := sameOpDraft.Draft.DraftID
	sameEnd := UTF16Len("base content")
	sameReq := SubmitDeltaRequest{
		DraftID:         sameOpID,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: sameEnd, To: sameEnd, Insert: " x"}},
		OperationID:     "op-concurrent-same",
		Summary:         "same op",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Second),
	}
	const workers = 8
	type deltaOutcome struct {
		res DraftMutationResult
		err error
	}
	start := make(chan struct{})
	outcomes := make(chan deltaOutcome, workers)
	var ready sync.WaitGroup
	ready.Add(workers)
	for range workers {
		go func() {
			ready.Done()
			<-start
			res, err := drafts.SubmitDraftDelta(ctx, sameReq)
			outcomes <- deltaOutcome{res: res, err: err}
		}()
	}
	ready.Wait()
	close(start)
	fresh, replayed := 0, 0
	for range workers {
		outcome := <-outcomes
		if outcome.err != nil {
			t.Fatalf("concurrent same-operation_id SubmitDraftDelta err = %v", outcome.err)
		}
		if outcome.res.Draft.DraftRev != 2 || outcome.res.Draft.ContentMarkdown != "base content x" {
			t.Fatalf("concurrent same-op result = rev %d content %q", outcome.res.Draft.DraftRev, outcome.res.Draft.ContentMarkdown)
		}
		if outcome.res.IdempotentReplay {
			replayed++
		} else {
			fresh++
		}
	}
	if fresh != 1 || replayed != workers-1 {
		t.Fatalf("same-operation_id outcomes: fresh=%d replayed=%d, want 1/%d", fresh, replayed, workers-1)
	}
	sameOpDeltas, _, err := drafts.ListDraftDeltas(ctx, sameOpID, 1)
	if err != nil || len(sameOpDeltas) != 1 {
		t.Fatalf("same-operation_id deltas = %d err %v, want 1", len(sameOpDeltas), err)
	}

	raceDraft, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:race",
		ExpectedRev:     0,
		ContentMarkdown: "race content",
		Summary:         "race",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS race draft: %v", err)
	}
	raceID := raceDraft.Draft.DraftID
	raceEnd := UTF16Len("race content")
	start = make(chan struct{})
	raceOutcomes := make(chan struct {
		worker int
		res    DraftMutationResult
		err    error
	}, workers)
	ready = sync.WaitGroup{}
	ready.Add(workers)
	for worker := range workers {
		go func() {
			ready.Done()
			<-start
			res, err := drafts.SubmitDraftDelta(ctx, SubmitDeltaRequest{
				DraftID:         raceID,
				ExpectedRev:     1,
				Changes:         []SpanChange{{From: raceEnd, To: raceEnd, Insert: fmt.Sprintf(" w%d", worker)}},
				OperationID:     fmt.Sprintf("op-concurrent-race-%d", worker),
				Summary:         fmt.Sprintf("race %d", worker),
				EditorPrincipal: "user:alice",
				Now:             now.Add(time.Duration(worker+1) * time.Second),
			})
			raceOutcomes <- struct {
				worker int
				res    DraftMutationResult
				err    error
			}{worker: worker, res: res, err: err}
		}()
	}
	ready.Wait()
	close(start)
	winner := -1
	stale := 0
	for range workers {
		outcome := <-raceOutcomes
		if outcome.err == nil {
			if winner != -1 {
				t.Fatalf("same-base_rev winners %d and %d both succeeded", winner, outcome.worker)
			}
			winner = outcome.worker
			if outcome.res.Draft.DraftRev != 2 {
				t.Fatalf("winner rev = %d, want 2", outcome.res.Draft.DraftRev)
			}
			continue
		}
		var staleErr *StaleDraftRevisionError
		if !errors.Is(outcome.err, ErrStaleDraftRevision) || !errors.As(outcome.err, &staleErr) {
			t.Fatalf("same-base_rev worker %d err = %v, want *StaleDraftRevisionError", outcome.worker, outcome.err)
		}
		stale++
	}
	if winner == -1 || stale != workers-1 {
		t.Fatalf("same-base_rev outcomes: winner=%d stale=%d, want 1/%d", winner, stale, workers-1)
	}
	finalRace, err := drafts.GetUserDraftByID(ctx, raceID)
	if err != nil {
		t.Fatalf("GetUserDraftByID race: %v", err)
	}
	wantRace := fmt.Sprintf("race content w%d", winner)
	if finalRace.DraftRev != 2 || finalRace.ContentMarkdown != wantRace {
		t.Fatalf("race final draft = rev %d content %q, want rev 2 content %q", finalRace.DraftRev, finalRace.ContentMarkdown, wantRace)
	}

	patchDraft, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:patch-race",
		ExpectedRev:     0,
		ContentMarkdown: "alpha beta",
		Summary:         "patch race",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS patch draft: %v", err)
	}
	patchDraftID := patchDraft.Draft.DraftID
	patchReq := SemanticPatchRequest{
		DraftID:     patchDraftID,
		BaseRev:     1,
		OperationID: "op-concurrent-patch",
		Operations: []PatchOperation{{
			Op:      PatchOpReplaceHunk,
			OldText: "alpha",
			NewText: "ALPHA",
		}},
		Summary:         "patch race",
		EditorPrincipal: "agent:worker",
		Now:             now.Add(10 * time.Second),
	}
	start = make(chan struct{})
	patchOutcomes := make(chan deltaOutcome, workers)
	ready = sync.WaitGroup{}
	ready.Add(workers)
	for range workers {
		go func() {
			ready.Done()
			<-start
			res, err := drafts.ApplySemanticPatch(ctx, patchReq)
			patchOutcomes <- deltaOutcome{res: res, err: err}
		}()
	}
	ready.Wait()
	close(start)
	fresh, replayed = 0, 0
	for range workers {
		outcome := <-patchOutcomes
		if outcome.err != nil {
			t.Fatalf("concurrent same-operation_id ApplySemanticPatch err = %v", outcome.err)
		}
		if outcome.res.Draft.DraftRev != 2 || outcome.res.Draft.ContentMarkdown != "ALPHA beta" {
			t.Fatalf("concurrent patch result = rev %d content %q", outcome.res.Draft.DraftRev, outcome.res.Draft.ContentMarkdown)
		}
		if outcome.res.IdempotentReplay {
			replayed++
		} else {
			fresh++
		}
	}
	if fresh != 1 || replayed != workers-1 {
		t.Fatalf("patch same-operation_id outcomes: fresh=%d replayed=%d, want 1/%d", fresh, replayed, workers-1)
	}
}

func testCollabPostgresConcurrentRevokeDelegation(t *testing.T) {
	t.Parallel()
	_, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
		OwnerUserID: "user:alice",
		AgentID:     "agent:bot",
		Scopes:      []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
		SpacePrefix: "/research",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	const workers = 8
	type revokeOutcome struct {
		cred DelegationCredential
		err  error
	}
	start := make(chan struct{})
	outcomes := make(chan revokeOutcome, workers)
	var ready sync.WaitGroup
	ready.Add(workers)
	for worker := range workers {
		go func() {
			ready.Done()
			<-start
			cred, err := delegations.RevokeDelegation(ctx, "user:alice", issued.Credential.DelegationID, now.Add(time.Duration(worker+1)*time.Minute))
			outcomes <- revokeOutcome{cred: cred, err: err}
		}()
	}
	ready.Wait()
	close(start)
	var revokedAt time.Time
	first := true
	for range workers {
		outcome := <-outcomes
		if outcome.err != nil {
			t.Fatalf("concurrent RevokeDelegation err = %v", outcome.err)
		}
		if outcome.cred.RevokedAt == nil {
			t.Fatalf("concurrent RevokeDelegation returned nil revoked_at: %+v", outcome.cred)
		}
		if first {
			revokedAt = *outcome.cred.RevokedAt
			first = false
			continue
		}
		if !outcome.cred.RevokedAt.Equal(revokedAt) {
			t.Fatalf("concurrent RevokeDelegation overwrote revoked_at: got %v want %v", *outcome.cred.RevokedAt, revokedAt)
		}
	}
	stored, err := delegations.GetDelegation(ctx, "user:alice", issued.Credential.DelegationID)
	if err != nil || stored.RevokedAt == nil || !stored.RevokedAt.Equal(revokedAt) {
		t.Fatalf("stored revocation = %+v err %v, want revoked_at %v", stored, err, revokedAt)
	}
	if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(30*time.Second)); !errors.Is(err, ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken after concurrent revoke = %v, want ErrDelegationRevoked", err)
	}
}

func testCollabPostgresConcurrentDistinctRevokeAndMint(t *testing.T) {
	t.Parallel()
	_, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	create := func(parentID string, expiresAt time.Time) IssuedDelegation {
		t.Helper()
		issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			ParentDelegationID: parentID,
			Now:                now,
			ExpiresAt:          expiresAt,
		})
		if err != nil {
			t.Fatalf("CreateDelegation parent=%q: %v", parentID, err)
		}
		return issued
	}

	rootA := create("", now.Add(time.Hour))
	childA := create(rootA.Credential.DelegationID, now.Add(time.Hour))
	grandchildA := create(childA.Credential.DelegationID, now.Add(time.Hour))
	rootB := create("", now.Add(time.Hour))
	childB := create(rootB.Credential.DelegationID, now.Add(time.Hour))
	unrelated := create("", now.Add(time.Hour))

	start := make(chan struct{})
	errs := make(chan error, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	go func() {
		ready.Done()
		<-start
		_, err := delegations.RevokeDelegation(ctx, "user:alice", rootA.Credential.DelegationID, now.Add(2*time.Minute))
		errs <- err
	}()
	go func() {
		ready.Done()
		<-start
		_, err := delegations.RevokeDelegation(ctx, "user:alice", rootB.Credential.DelegationID, now.Add(3*time.Minute))
		errs <- err
	}()
	ready.Wait()
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent distinct RevokeDelegation err = %v", err)
		}
	}
	for name, token := range map[string]string{
		"rootA":       rootA.Token,
		"childA":      childA.Token,
		"grandchildA": grandchildA.Token,
		"rootB":       rootB.Token,
		"childB":      childB.Token,
	} {
		if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(4*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
			t.Fatalf("VerifyDelegationToken(%s) = %v, want ErrDelegationRevoked", name, err)
		}
	}
	for name, id := range map[string]string{
		"childA":      childA.Credential.DelegationID,
		"grandchildA": grandchildA.Credential.DelegationID,
		"childB":      childB.Credential.DelegationID,
	} {
		cred, err := delegations.GetDelegation(ctx, "user:alice", id)
		if err != nil || cred.RevokedAt == nil {
			t.Fatalf("GetDelegation(%s) = %+v err %v, want revoked_at set", name, cred, err)
		}
	}

	for iteration := range 8 {
		root := create("", now.Add(time.Hour))
		child := create(root.Credential.DelegationID, now.Add(time.Hour))
		start := make(chan struct{})
		revokeCh := make(chan error, 1)
		type mintOutcome struct {
			issued IssuedDelegation
			err    error
		}
		mintCh := make(chan mintOutcome, 1)
		var raceReady sync.WaitGroup
		raceReady.Add(2)
		go func() {
			raceReady.Done()
			<-start
			_, err := delegations.RevokeDelegation(ctx, "user:alice", root.Credential.DelegationID, now.Add(2*time.Minute))
			revokeCh <- err
		}()
		go func() {
			raceReady.Done()
			<-start
			issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             []DelegationScope{DelegationScopeDraftRead},
				ReadSpacePrefixes:  []string{"/sales/sub"},
				ParentDelegationID: child.Credential.DelegationID,
				Now:                now,
				ExpiresAt:          now.Add(30 * time.Minute),
			})
			mintCh <- mintOutcome{issued: issued, err: err}
		}()
		raceReady.Wait()
		close(start)
		revokeErr := <-revokeCh
		mint := <-mintCh
		if revokeErr != nil {
			t.Fatalf("iteration %d RevokeDelegation err = %v", iteration, revokeErr)
		}
		if mint.err != nil {
			if !errors.Is(mint.err, ErrInvalidDelegation) || !errors.Is(mint.err, ErrDelegationRevoked) {
				t.Fatalf("iteration %d grandchild mint err = %v, want ErrInvalidDelegation+ErrDelegationRevoked", iteration, mint.err)
			}
		} else {
			grandchild, getErr := delegations.GetDelegation(ctx, "user:alice", mint.issued.Credential.DelegationID)
			if getErr != nil || grandchild.RevokedAt == nil {
				t.Fatalf("iteration %d grandchild minted during revoke = %+v err %v, want revoked_at set", iteration, grandchild, getErr)
			}
			if _, err := delegations.VerifyDelegationToken(ctx, mint.issued.Token, now.Add(3*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
				t.Fatalf("iteration %d VerifyDelegationToken(grandchild) = %v, want ErrDelegationRevoked", iteration, err)
			}
		}
	}
	if _, err := delegations.VerifyDelegationToken(ctx, unrelated.Token, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("VerifyDelegationToken(unrelated) = %v, want nil", err)
	}
}

func testCollabPostgresDelegationMultiPrefixAttenuationDepthAndCascade(t *testing.T) {
	t.Parallel()

	t.Run("multi_prefix_normalization_legacy_fallback_and_read_only", func(t *testing.T) {
		t.Parallel()
		_, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
		now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

		issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales/", "/sales", "/hr", "/sales/sub/"},
			WriteSpacePrefixes: []string{"/sales/", "/sales"},
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation multi-prefix: %v", err)
		}
		wantRead := []string{"/sales", "/hr", "/sales/sub"}
		wantWrite := []string{"/sales"}
		if !reflect.DeepEqual(issued.Credential.ReadSpacePrefixes, wantRead) ||
			!reflect.DeepEqual(issued.Credential.WriteSpacePrefixes, wantWrite) {
			t.Fatalf("issued prefixes = read %v write %v, want read %v write %v",
				issued.Credential.ReadSpacePrefixes, issued.Credential.WriteSpacePrefixes, wantRead, wantWrite)
		}
		verified, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken multi-prefix: %v", err)
		}
		if !reflect.DeepEqual(verified.ReadSpacePrefixes, wantRead) || !reflect.DeepEqual(verified.WriteSpacePrefixes, wantWrite) {
			t.Fatalf("verified prefixes = read %v write %v, want read %v write %v",
				verified.ReadSpacePrefixes, verified.WriteSpacePrefixes, wantRead, wantWrite)
		}
		if verified.LegacyPrefixInput {
			t.Fatalf("explicit multi-prefix credential marked as legacy prefix input: %+v", verified)
		}
		if !verified.CoversReadSpace("/sales/sub/child") || !verified.CoversReadSpace("/hr") || verified.CoversReadSpace("/salesforce") {
			t.Fatalf("read coverage mismatch for multi-prefix credential: %+v", verified)
		}
		if !verified.CoversWriteSpace("/sales/sub") || verified.CoversWriteSpace("/hr") || verified.CoversWriteSpace("/sales-other") {
			t.Fatalf("write coverage mismatch for multi-prefix credential: %+v", verified)
		}

		legacy, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID: "user:alice",
			AgentID:     "agent:bot",
			Scopes:      []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			SpacePrefix: "/legacy/",
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation legacy SpacePrefix: %v", err)
		}
		if legacy.Credential.SpacePrefix != "/legacy" ||
			!reflect.DeepEqual(legacy.Credential.ReadSpacePrefixes, []string{"/legacy"}) ||
			!reflect.DeepEqual(legacy.Credential.WriteSpacePrefixes, []string{"/legacy"}) ||
			!legacy.Credential.LegacyPrefixInput {
			t.Fatalf("legacy credential = %+v, want SpacePrefix/read/write /legacy", legacy.Credential)
		}
		legacyVerified, err := delegations.VerifyDelegationToken(ctx, legacy.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken legacy: %v", err)
		}
		if !legacyVerified.CoversReadSpace("/legacy/child") || !legacyVerified.CoversWriteSpace("/legacy/child") {
			t.Fatalf("legacy coverage mismatch: %+v", legacyVerified)
		}

		readOnly, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:       "user:alice",
			AgentID:           "agent:skeptic",
			Scopes:            []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes: []string{"/sales"},
			Now:               now,
			ExpiresAt:         now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation read-only: %v", err)
		}
		if len(readOnly.Credential.WriteSpacePrefixes) != 0 {
			t.Fatalf("read-only write prefixes = %v, want empty", readOnly.Credential.WriteSpacePrefixes)
		}
		if readOnly.Credential.LegacyPrefixInput {
			t.Fatalf("explicit read-only credential marked as legacy prefix input: %+v", readOnly.Credential)
		}
		if !readOnly.Credential.CoversReadSpace("/sales/child") || readOnly.Credential.CoversWriteSpace("/sales/child") {
			t.Fatalf("read-only coverage = read %v write %v, want true/false",
				readOnly.Credential.CoversReadSpace("/sales/child"), readOnly.Credential.CoversWriteSpace("/sales/child"))
		}

		explicitEmpty, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftWrite},
			DraftID:            "drf_explicit_empty",
			ReadSpacePrefixes:  []string{},
			WriteSpacePrefixes: []string{},
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation explicit-empty draft pin: %v", err)
		}
		if explicitEmpty.Credential.LegacyPrefixInput || len(explicitEmpty.Credential.ReadSpacePrefixes) != 0 ||
			len(explicitEmpty.Credential.WriteSpacePrefixes) != 0 {
			t.Fatalf("explicit-empty draft pin = %+v, want non-legacy with empty prefixes", explicitEmpty.Credential)
		}
		explicitEmptyVerified, err := delegations.VerifyDelegationToken(ctx, explicitEmpty.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken explicit-empty draft pin: %v", err)
		}
		if explicitEmptyVerified.LegacyPrefixInput {
			t.Fatalf("verified explicit-empty draft pin marked legacy: %+v", explicitEmptyVerified)
		}

		legacyDraftPin, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID: "user:alice",
			AgentID:     "agent:bot",
			Scopes:      []DelegationScope{DelegationScopeDraftWrite},
			DraftID:     "drf_legacy_pin_only",
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation legacy draft pin: %v", err)
		}
		if !legacyDraftPin.Credential.LegacyPrefixInput {
			t.Fatalf("legacy draft pin = %+v, want LegacyPrefixInput=true", legacyDraftPin.Credential)
		}
		legacyDraftPinVerified, err := delegations.VerifyDelegationToken(ctx, legacyDraftPin.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken legacy draft pin: %v", err)
		}
		if !legacyDraftPinVerified.LegacyPrefixInput {
			t.Fatalf("verified legacy draft pin marked non-legacy: %+v", legacyDraftPinVerified)
		}

		for _, tc := range []struct {
			name  string
			read  []string
			write []string
		}{
			{"invalid_relative_read", []string{"sales"}, nil},
			{"invalid_traversal_read", []string{"/sales/../hr"}, nil},
			{"empty_read_entry", []string{""}, nil},
			{"uppercase_read", []string{"/Sales"}, nil},
			{"case_target_write", nil, []string{"/sales@case-q1"}},
			{"overlength_read", []string{"/" + strings.Repeat("a", 256)}, nil},
		} {
			_, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             []DelegationScope{DelegationScopeDraftRead},
				ReadSpacePrefixes:  tc.read,
				WriteSpacePrefixes: tc.write,
				Now:                now,
				ExpiresAt:          now.Add(time.Hour),
			})
			if !errors.Is(err, ErrInvalidDelegation) {
				t.Fatalf("%s: CreateDelegation error = %v, want ErrInvalidDelegation", tc.name, err)
			}
		}

		split, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/hr"},
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation split read/write: %v", err)
		}
		splitReloaded, err := delegations.GetDelegation(ctx, "user:alice", split.Credential.DelegationID)
		if err != nil {
			t.Fatalf("GetDelegation split read/write: %v", err)
		}
		if !reflect.DeepEqual(splitReloaded.ReadSpacePrefixes, []string{"/sales"}) ||
			!reflect.DeepEqual(splitReloaded.WriteSpacePrefixes, []string{"/hr"}) {
			t.Fatalf("split reloaded prefixes = read %v write %v, want read [/sales] write [/hr]",
				splitReloaded.ReadSpacePrefixes, splitReloaded.WriteSpacePrefixes)
		}
		splitVerified, err := delegations.VerifyDelegationToken(ctx, split.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken split read/write: %v", err)
		}
		if !splitVerified.CoversReadSpace("/sales/x") || splitVerified.CoversReadSpace("/hr/x") ||
			!splitVerified.CoversWriteSpace("/hr/x") || splitVerified.CoversWriteSpace("/sales/x") {
			t.Fatalf("split coverage mismatch for verified credential: %+v", splitVerified)
		}
		splitChild, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales/team"},
			WriteSpacePrefixes: []string{"/hr/audit"},
			ParentDelegationID: split.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation narrower split child: %v", err)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, splitChild.Token, now.Add(time.Minute)); err != nil {
			t.Fatalf("VerifyDelegationToken narrower split child: %v", err)
		}

		tooMany := make([]string, 0, 65)
		for i := range 65 {
			tooMany = append(tooMany, fmt.Sprintf("/space-%02d", i))
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:       "user:alice",
			AgentID:           "agent:bot",
			Scopes:            []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes: tooMany,
			Now:               now,
			ExpiresAt:         now.Add(time.Hour),
		}); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("65 prefixes error = %v, want ErrInvalidDelegation", err)
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:       "user:alice",
			AgentID:           "agent:bot",
			Scopes:            []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes: tooMany[:64],
			Now:               now,
			ExpiresAt:         now.Add(time.Hour),
		}); err != nil {
			t.Fatalf("64 prefixes error = %v, want nil", err)
		}
	})

	t.Run("child_attenuation_and_depth_limit", func(t *testing.T) {
		t.Parallel()
		schemaDB, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
		now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

		root, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite, DelegationScopeEventsPoll},
			ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
			WriteSpacePrefixes: []string{"/sales"},
			Now:                now,
			ExpiresAt:          now.Add(2 * time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation root: %v", err)
		}
		child, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales/sub"},
			ParentDelegationID: root.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation attenuated child: %v", err)
		}
		if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 {
			t.Fatalf("child lineage = parent %q depth %d, want parent %q depth 1",
				child.Credential.ParentDelegationID, child.Credential.Depth, root.Credential.DelegationID)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, child.Token, now.Add(time.Minute)); err != nil {
			t.Fatalf("VerifyDelegationToken child: %v", err)
		}
		readOnlyChild, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes:  []string{"/sales"},
			ParentDelegationID: root.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(30 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateDelegation read-only child: %v", err)
		}
		if len(readOnlyChild.Credential.WriteSpacePrefixes) != 0 {
			t.Fatalf("read-only child write prefixes = %v, want empty", readOnlyChild.Credential.WriteSpacePrefixes)
		}

		for _, tc := range []struct {
			name      string
			parentID  string
			scopes    []DelegationScope
			read      []string
			write     []string
			expiresAt time.Time
			now       time.Time
		}{
			{
				name: "widened_scope", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead, DelegationScopeWikiPublish},
				read:   []string{"/sales"}, write: []string{"/sales"}, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "widened_read", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead},
				read:   []string{"/hr"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "widened_write", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
				read:   []string{"/sales", "/sales-other"}, write: []string{"/sales-other"}, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "widened_expiry", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead},
				read:   []string{"/sales"}, write: nil, expiresAt: now.Add(3 * time.Hour), now: now,
			},
			{
				name: "missing_parent", parentID: "dlg-missing",
				scopes: []DelegationScope{DelegationScopeDraftRead},
				read:   []string{"/sales"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "dropped_read_scope", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead},
				read:   nil, write: nil, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "write_scope_empty_writes", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
				read:   []string{"/sales"}, write: nil, expiresAt: now.Add(time.Hour), now: now,
			},
			{
				name: "events_poll_empty_read", parentID: root.Credential.DelegationID,
				scopes: []DelegationScope{DelegationScopeEventsPoll},
				read:   nil, write: nil, expiresAt: now.Add(time.Hour), now: now,
			},
		} {
			_, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             tc.scopes,
				ReadSpacePrefixes:  tc.read,
				WriteSpacePrefixes: tc.write,
				ParentDelegationID: tc.parentID,
				Now:                tc.now,
				ExpiresAt:          tc.expiresAt,
			})
			if !errors.Is(err, ErrInvalidDelegation) {
				t.Fatalf("%s: CreateDelegation error = %v, want ErrInvalidDelegation", tc.name, err)
			}
		}

		for _, tc := range []struct {
			name   string
			scopes []DelegationScope
		}{
			{"narrowed_draft_read_empty_writes", []DelegationScope{DelegationScopeDraftRead}},
			{"narrowed_events_poll_empty_writes", []DelegationScope{DelegationScopeEventsPoll}},
		} {
			issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             tc.scopes,
				ReadSpacePrefixes:  []string{"/sales/team"},
				ParentDelegationID: root.Credential.DelegationID,
				Now:                now,
				ExpiresAt:          now.Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("%s: CreateDelegation error = %v, want nil", tc.name, err)
			}
			if len(issued.Credential.WriteSpacePrefixes) != 0 {
				t.Fatalf("%s: write prefixes = %v, want empty", tc.name, issued.Credential.WriteSpacePrefixes)
			}
			if _, err := delegations.VerifyDelegationToken(ctx, issued.Token, now.Add(time.Minute)); err != nil {
				t.Fatalf("%s: VerifyDelegationToken error = %v", tc.name, err)
			}
		}

		draftPinnedRoot, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:       "user:alice",
			AgentID:           "agent:bot",
			Scopes:            []DelegationScope{DelegationScopeDraftRead},
			DraftID:           "drf_pinnedroot",
			ReadSpacePrefixes: []string{"/sales"},
			Now:               now,
			ExpiresAt:         now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation draft-pinned root: %v", err)
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead},
			DraftID:            "drf_pinnedroot",
			ReadSpacePrefixes:  []string{"/sales-other"},
			ParentDelegationID: draftPinnedRoot.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		}); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("draft-pinned child with no prefix intersection error = %v, want ErrInvalidDelegation", err)
		}

		expiringParent, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:       "user:alice",
			AgentID:           "agent:bot",
			Scopes:            []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes: []string{"/sales"},
			Now:               now,
			ExpiresAt:         now.Add(10 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateDelegation expiring parent: %v", err)
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes:  []string{"/sales"},
			ParentDelegationID: expiringParent.Credential.DelegationID,
			Now:                now.Add(20 * time.Minute),
			ExpiresAt:          now.Add(30 * time.Minute),
		}); !errors.Is(err, ErrInvalidDelegation) || !errors.Is(err, ErrDelegationExpired) {
			t.Fatalf("child of expired parent error = %v, want ErrInvalidDelegation and ErrDelegationExpired", err)
		}

		if _, err := delegations.RevokeDelegation(ctx, "user:alice", child.Credential.DelegationID, now.Add(5*time.Minute)); err != nil {
			t.Fatalf("RevokeDelegation child: %v", err)
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes:  []string{"/sales/sub"},
			ParentDelegationID: child.Credential.DelegationID,
			Now:                now.Add(6 * time.Minute),
			ExpiresAt:          now.Add(50 * time.Minute),
		}); !errors.Is(err, ErrInvalidDelegation) || !errors.Is(err, ErrDelegationRevoked) {
			t.Fatalf("child of revoked parent error = %v, want ErrInvalidDelegation and ErrDelegationRevoked", err)
		}

		previous := root
		for depth := 1; depth <= 8; depth++ {
			next, createErr := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             previous.Credential.Scopes,
				ReadSpacePrefixes:  previous.Credential.ReadSpacePrefixes,
				WriteSpacePrefixes: previous.Credential.WriteSpacePrefixes,
				ParentDelegationID: previous.Credential.DelegationID,
				Now:                now,
				ExpiresAt:          now.Add(time.Hour),
			})
			if createErr != nil {
				t.Fatalf("CreateDelegation depth %d: %v", depth, createErr)
			}
			if next.Credential.Depth != depth {
				t.Fatalf("depth %d credential depth = %d", depth, next.Credential.Depth)
			}
			previous = next
		}
		if _, err := delegations.VerifyDelegationToken(ctx, previous.Token, now.Add(time.Minute)); err != nil {
			t.Fatalf("VerifyDelegationToken depth 8: %v", err)
		}
		if _, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             previous.Credential.Scopes,
			ReadSpacePrefixes:  previous.Credential.ReadSpacePrefixes,
			WriteSpacePrefixes: previous.Credential.WriteSpacePrefixes,
			ParentDelegationID: previous.Credential.DelegationID,
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		}); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("depth 9 child error = %v, want ErrInvalidDelegation", err)
		}
		if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET delegation_depth = 9 WHERE delegation_id = $1`,
			previous.Credential.DelegationID); err != nil {
			t.Fatalf("tamper delegation depth: %v", err)
		}
		if _, err := delegations.GetDelegation(ctx, "user:alice", previous.Credential.DelegationID); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("GetDelegation with tampered depth = %v, want ErrInvalidDelegation", err)
		}
	})

	t.Run("cascading_revocation_and_corrupt_lineage", func(t *testing.T) {
		t.Parallel()
		schemaDB, _, _, delegations, ctx := openCollabPostgresSubsystemsStore(t)
		now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

		create := func(parentID string, expiresAt time.Time) IssuedDelegation {
			t.Helper()
			issued, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
				OwnerUserID:        "user:alice",
				AgentID:            "agent:bot",
				Scopes:             []DelegationScope{DelegationScopeDraftRead, DelegationScopeDraftWrite},
				ReadSpacePrefixes:  []string{"/sales"},
				WriteSpacePrefixes: []string{"/sales"},
				ParentDelegationID: parentID,
				Now:                now,
				ExpiresAt:          expiresAt,
			})
			if err != nil {
				t.Fatalf("CreateDelegation parent=%q: %v", parentID, err)
			}
			return issued
		}

		root := create("", now.Add(time.Hour))
		child := create(root.Credential.DelegationID, now.Add(time.Hour))
		grandchild := create(child.Credential.DelegationID, now.Add(time.Hour))
		siblingRoot := create("", now.Add(time.Hour))
		siblingChild := create(siblingRoot.Credential.DelegationID, now.Add(time.Hour))

		if _, err := delegations.RevokeDelegation(ctx, "user:alice", root.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
			t.Fatalf("RevokeDelegation root: %v", err)
		}
		for name, token := range map[string]string{
			"root":       root.Token,
			"child":      child.Token,
			"grandchild": grandchild.Token,
		} {
			if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(3*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
				t.Fatalf("VerifyDelegationToken(%s) after parent revoke = %v, want ErrDelegationRevoked", name, err)
			}
		}
		for name, id := range map[string]string{
			"child":      child.Credential.DelegationID,
			"grandchild": grandchild.Credential.DelegationID,
		} {
			cred, err := delegations.GetDelegation(ctx, "user:alice", id)
			if err != nil {
				t.Fatalf("GetDelegation(%s): %v", name, err)
			}
			if cred.RevokedAt == nil {
				t.Fatalf("cascaded %s missing revoked_at: %+v", name, cred)
			}
		}
		for name, token := range map[string]string{
			"sibling_root":  siblingRoot.Token,
			"sibling_child": siblingChild.Token,
		} {
			if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(3*time.Minute)); err != nil {
				t.Fatalf("VerifyDelegationToken(%s) unexpectedly failed: %v", name, err)
			}
		}

		missedRoot := create("", now.Add(time.Hour))
		missedChild := create(missedRoot.Credential.DelegationID, now.Add(time.Hour))
		if _, err := delegations.RevokeDelegation(ctx, "user:alice", missedRoot.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
			t.Fatalf("RevokeDelegation missedRoot: %v", err)
		}
		if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET revoked_at = '' WHERE delegation_id = $1`,
			missedChild.Credential.DelegationID); err != nil {
			t.Fatalf("clear cascaded revoked_at: %v", err)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, missedChild.Token, now.Add(3*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
			t.Fatalf("VerifyDelegationToken with missed cascade = %v, want ErrDelegationRevoked", err)
		}

		middleRoot := create("", now.Add(time.Hour))
		middleChild := create(middleRoot.Credential.DelegationID, now.Add(time.Hour))
		middleGrandchild := create(middleChild.Credential.DelegationID, now.Add(time.Hour))
		if _, err := delegations.RevokeDelegation(ctx, "user:alice", middleChild.Credential.DelegationID, now.Add(2*time.Minute)); err != nil {
			t.Fatalf("RevokeDelegation middle: %v", err)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, middleRoot.Token, now.Add(3*time.Minute)); err != nil {
			t.Fatalf("VerifyDelegationToken(middle root) = %v, want nil", err)
		}
		for name, token := range map[string]string{
			"middle_child":      middleChild.Token,
			"middle_grandchild": middleGrandchild.Token,
		} {
			if _, err := delegations.VerifyDelegationToken(ctx, token, now.Add(3*time.Minute)); !errors.Is(err, ErrDelegationRevoked) {
				t.Fatalf("VerifyDelegationToken(%s) after middle revoke = %v, want ErrDelegationRevoked", name, err)
			}
		}

		corrupt, err := delegations.CreateDelegation(ctx, CreateDelegationRequest{
			OwnerUserID:        "user:alice",
			AgentID:            "agent:bot",
			Scopes:             []DelegationScope{DelegationScopeDraftRead},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			Now:                now,
			ExpiresAt:          now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation corrupt target: %v", err)
		}
		if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = $1 WHERE delegation_id = $2`,
			`["/sales/../hr"]`, corrupt.Credential.DelegationID); err != nil {
			t.Fatalf("corrupt Postgres read prefixes: %v", err)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, corrupt.Token, now.Add(time.Minute)); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("VerifyDelegationToken corrupt read prefixes = %v, want ErrInvalidDelegation", err)
		}
		if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = $1, write_space_prefixes_json = $2 WHERE delegation_id = $3`,
			`["/sales"]`, `["/hr"]`, corrupt.Credential.DelegationID); err != nil {
			t.Fatalf("split Postgres write prefixes: %v", err)
		}
		splitStored, err := delegations.GetDelegation(ctx, "user:alice", corrupt.Credential.DelegationID)
		if err != nil {
			t.Fatalf("GetDelegation split stored prefixes = %v, want nil", err)
		}
		if !reflect.DeepEqual(splitStored.ReadSpacePrefixes, []string{"/sales"}) ||
			!reflect.DeepEqual(splitStored.WriteSpacePrefixes, []string{"/hr"}) {
			t.Fatalf("split stored prefixes = read %v write %v, want read [/sales] write [/hr]",
				splitStored.ReadSpacePrefixes, splitStored.WriteSpacePrefixes)
		}
		for _, badPrefix := range []string{"/Sales", "/sales@case-q1", "/" + strings.Repeat("a", 256)} {
			encoded, marshalErr := json.Marshal([]string{badPrefix})
			if marshalErr != nil {
				t.Fatalf("marshal corrupt prefix %q: %v", badPrefix, marshalErr)
			}
			if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = $1, write_space_prefixes_json = $2 WHERE delegation_id = $3`,
				`["/sales"]`, string(encoded), corrupt.Credential.DelegationID); err != nil {
				t.Fatalf("corrupt Postgres write prefix %q: %v", badPrefix, err)
			}
			if _, err := delegations.GetDelegation(ctx, "user:alice", corrupt.Credential.DelegationID); !errors.Is(err, ErrInvalidDelegation) {
				t.Fatalf("GetDelegation corrupt write prefix %q = %v, want ErrInvalidDelegation", badPrefix, err)
			}
		}
		if _, err := schemaDB.ExecContext(ctx, `UPDATE delegation_credentials SET read_space_prefixes_json = $1, write_space_prefixes_json = $2, parent_delegation_id = $3, delegation_depth = 1 WHERE delegation_id = $4`,
			`["/sales"]`, `["/sales"]`, "dlg-missing", corrupt.Credential.DelegationID); err != nil {
			t.Fatalf("corrupt Postgres lineage: %v", err)
		}
		if _, err := delegations.VerifyDelegationToken(ctx, corrupt.Token, now.Add(time.Minute)); !errors.Is(err, ErrInvalidDelegation) {
			t.Fatalf("VerifyDelegationToken missing parent = %v, want ErrInvalidDelegation", err)
		}
	})
}
