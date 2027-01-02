package collab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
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
