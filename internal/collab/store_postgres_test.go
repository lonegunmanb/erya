package collab

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestCollabPostgresCore(t *testing.T) {
	t.Run("collab_postgres_wiki_document_and_cas_conflict", testCollabPostgresWikiDocumentAndCASConflict)
	t.Run("collab_postgres_proposal_approval_saga_and_user_draft_lifecycle", testCollabPostgresProposalApprovalSagaAndUserDraftLifecycle)
	t.Run("collab_postgres_auto_migrate_false_and_schema_shape", testCollabPostgresAutoMigrateFalseAndSchemaShape)
}

func TestCollabPostgresCore_Adversarial(t *testing.T) {
	t.Run("repeated_open_preserves_data", testCollabPostgresRepeatedOpenPreservesData)
	t.Run("concurrent_acquire_proposal_approval_mutex", testCollabPostgresConcurrentAcquireProposalApprovalMutex)
}

func testCollabPostgresWikiDocumentAndCASConflict(t *testing.T) {
	t.Parallel()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	entityID := "person:ce36-cas"
	doc := WikiDocument{
		EntityID:        entityID,
		ContentMarkdown: "first version",
		AuthorPrincipal: protocol.CallerPrincipal{},
		Summary:         "v1",
	}
	created, err := store.PutWikiDocument(ctx, 0, doc)
	if err != nil {
		t.Fatalf("PutWikiDocument(base=0): %v", err)
	}
	if created.Version != 1 {
		t.Fatalf("created version = %d, want 1", created.Version)
	}
	latest, err := store.GetWikiDocument(ctx, entityID, 0)
	if err != nil {
		t.Fatalf("GetWikiDocument(latest): %v", err)
	}
	if latest.Version != 1 || latest.ContentMarkdown != "first version" {
		t.Fatalf("latest document = %+v, want version 1 content", latest)
	}
	exact, err := store.GetWikiDocument(ctx, entityID, 1)
	if err != nil {
		t.Fatalf("GetWikiDocument(version=1): %v", err)
	}
	if exact.Version != 1 {
		t.Fatalf("exact version = %d, want 1", exact.Version)
	}
	if _, err := store.GetWikiDocument(ctx, "person:missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetWikiDocument(missing) err = %v, want ErrNotFound", err)
	}

	raceDoc := WikiDocument{
		EntityID:        "person:ce36-race",
		ContentMarkdown: "race candidate",
		AuthorPrincipal: protocol.CallerPrincipal{},
		Summary:         "race",
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, putErr := store.PutWikiDocument(ctx, 0, raceDoc)
			errs <- putErr
		}()
	}
	close(start)
	successes, stale := 0, 0
	for i := 0; i < 2; i++ {
		putErr := <-errs
		switch {
		case putErr == nil:
			successes++
		case errors.Is(putErr, ErrStaleWikiVersion):
			stale++
		default:
			t.Fatalf("concurrent PutWikiDocument unexpected error: %v", putErr)
		}
	}
	if successes != 1 || stale != 1 {
		t.Fatalf("concurrent baseVersion=0 results: successes=%d stale=%d, want 1/1", successes, stale)
	}

	var versionColumnType string
	if err := schemaDB.QueryRowContext(ctx, `SELECT data_type FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'wiki_documents' AND column_name = 'version'`).Scan(&versionColumnType); err != nil {
		t.Fatalf("inspect wiki_documents.version type: %v", err)
	}
	if versionColumnType != "bigint" {
		t.Fatalf("wiki_documents.version type = %q, want bigint", versionColumnType)
	}
}

func testCollabPostgresProposalApprovalSagaAndUserDraftLifecycle(t *testing.T) {
	t.Parallel()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	store, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore: %v", err)
	}
	draftLookup, ok := store.(DraftLookupStore)
	if !ok {
		t.Fatalf("store %T does not implement DraftLookupStore", store)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	// CreateWikiProposal + ListWikiProposals (limit <= 0 and jsonb entity arrays).
	for _, proposal := range []WikiProposal{
		{
			ProposalID:        "prop-alice-1",
			EntityID:          "person:alice",
			BaseVersion:       0,
			ProposedMarkdown:  "alice draft 1",
			RetractLinks:      []RetractLinkSpec{},
			PendingLedgerAdds: []PendingLedgerAddSpec{},
			Summary:           "alice proposal 1",
			AuthorPrincipal:   protocol.CallerPrincipal{},
		},
		{
			ProposalID:        "prop-bob-1",
			EntityID:          "person:bob",
			BaseVersion:       0,
			ProposedMarkdown:  "bob draft 1",
			RetractLinks:      []RetractLinkSpec{},
			PendingLedgerAdds: []PendingLedgerAddSpec{},
			Summary:           "bob proposal 1",
			AuthorPrincipal:   protocol.CallerPrincipal{},
		},
		{
			ProposalID:        "prop-alice-2",
			EntityID:          "person:alice",
			BaseVersion:       0,
			ProposedMarkdown:  "alice draft 2",
			RetractLinks:      []RetractLinkSpec{},
			PendingLedgerAdds: []PendingLedgerAddSpec{},
			Summary:           "alice proposal 2",
			AuthorPrincipal:   protocol.CallerPrincipal{},
		},
	} {
		created, createErr := store.CreateWikiProposal(ctx, proposal)
		if createErr != nil {
			t.Fatalf("CreateWikiProposal(%s): %v", proposal.ProposalID, createErr)
		}
		if created.Status != ProposalPending {
			t.Fatalf("CreateWikiProposal(%s) status = %q, want PENDING", proposal.ProposalID, created.Status)
		}
	}

	allUnbounded, err := store.ListWikiProposals(ctx, WikiProposalFilter{})
	if err != nil {
		t.Fatalf("ListWikiProposals(all, limit=0): %v", err)
	}
	if len(allUnbounded) != 3 {
		t.Fatalf("ListWikiProposals(all, limit=0) len = %d, want 3", len(allUnbounded))
	}
	allNegativeLimit, err := store.ListWikiProposals(ctx, WikiProposalFilter{Limit: -1})
	if err != nil {
		t.Fatalf("ListWikiProposals(all, limit=-1): %v", err)
	}
	if len(allNegativeLimit) != 3 {
		t.Fatalf("ListWikiProposals(all, limit=-1) len = %d, want 3", len(allNegativeLimit))
	}
	scopedByEntity, err := store.ListWikiProposals(ctx, WikiProposalFilter{
		EntityIDs: []string{"person:alice", "person:carol"},
		Limit:     0,
	})
	if err != nil {
		t.Fatalf("ListWikiProposals(scoped entity array, limit=0): %v", err)
	}
	if len(scopedByEntity) != 2 {
		t.Fatalf("ListWikiProposals(scoped entity array) len = %d, want 2", len(scopedByEntity))
	}
	for _, proposal := range scopedByEntity {
		if proposal.EntityID != "person:alice" {
			t.Fatalf("ListWikiProposals scoped returned entity %q, want person:alice", proposal.EntityID)
		}
	}
	scopedLimited, err := store.ListWikiProposals(ctx, WikiProposalFilter{
		EntityIDs: []string{"person:alice"},
		Status:    ProposalPending,
		Limit:     1,
	})
	if err != nil {
		t.Fatalf("ListWikiProposals(scoped limited): %v", err)
	}
	if len(scopedLimited) != 1 {
		t.Fatalf("ListWikiProposals(scoped limited) len = %d, want 1", len(scopedLimited))
	}
	emptyEntities, err := store.ListWikiProposals(ctx, WikiProposalFilter{EntityIDs: []string{}})
	if err != nil {
		t.Fatalf("ListWikiProposals(empty entities): %v", err)
	}
	if len(emptyEntities) != 0 {
		t.Fatalf("ListWikiProposals(empty entities) len = %d, want 0", len(emptyEntities))
	}

	// ListWikiProposalCandidates (unscoped, scoped, limit<=0 and expired lease).
	candidates, err := store.ListWikiProposalCandidates(ctx, nil, 0)
	if err != nil {
		t.Fatalf("ListWikiProposalCandidates(unscoped, limit=0): %v", err)
	}
	if len(candidates) != 3 {
		t.Fatalf("ListWikiProposalCandidates(unscoped, limit=0) len = %d, want 3", len(candidates))
	}
	scopedCandidates, err := store.ListWikiProposalCandidates(ctx, []string{"person:alice"}, 1)
	if err != nil {
		t.Fatalf("ListWikiProposalCandidates(scoped, limit=1): %v", err)
	}
	if len(scopedCandidates) != 1 || scopedCandidates[0].EntityID != "person:alice" {
		t.Fatalf("ListWikiProposalCandidates(scoped, limit=1) = %+v, want one alice candidate", scopedCandidates)
	}
	noCandidates, err := store.ListWikiProposalCandidates(ctx, []string{}, 0)
	if err != nil {
		t.Fatalf("ListWikiProposalCandidates(empty entities): %v", err)
	}
	if len(noCandidates) != 0 {
		t.Fatalf("ListWikiProposalCandidates(empty entities) len = %d, want 0", len(noCandidates))
	}

	// Acquire/Release/Acquire/Commit lifecycle.
	acquired, lease, err := store.AcquireProposalApproval(ctx, "prop-alice-1")
	if err != nil {
		t.Fatalf("AcquireProposalApproval(prop-alice-1): %v", err)
	}
	if acquired.Status != ProposalApproving || lease.Token == "" {
		t.Fatalf("AcquireProposalApproval returned status=%q token=%q", acquired.Status, lease.Token)
	}
	if _, _, err := store.AcquireProposalApproval(ctx, "prop-alice-1"); !errors.Is(err, ErrProposalNotPending) {
		t.Fatalf("second AcquireProposalApproval err = %v, want ErrProposalNotPending", err)
	}
	if err := store.ReleaseProposalApproval(ctx, lease); err != nil {
		t.Fatalf("ReleaseProposalApproval: %v", err)
	}
	released, err := store.GetWikiProposal(ctx, "prop-alice-1")
	if err != nil {
		t.Fatalf("GetWikiProposal after release: %v", err)
	}
	if released.Status != ProposalPending {
		t.Fatalf("proposal status after release = %q, want PENDING", released.Status)
	}
	_, committedLease, err := store.AcquireProposalApproval(ctx, "prop-alice-1")
	if err != nil {
		t.Fatalf("re-AcquireProposalApproval: %v", err)
	}

	// PutWikiSagaOperation upsert + GetWikiSagaOperation.
	sagaOp := WikiSagaOperation{
		OperationID:    "saga-op-1",
		ProposalID:     "prop-alice-1",
		EntityID:       "person:alice",
		BaseVersion:    0,
		TargetVersion:  1,
		OwnerSpacePath: "/source",
		RevisionID:     7,
		ObservationIDs: []string{"obs-1"},
		ClaimIDs:       []string{"claim-1"},
		TombstoneIDs:   []string{"tomb-1"},
		LinkIDs:        []string{"link-1"},
	}
	if err := store.PutWikiSagaOperation(ctx, sagaOp); err != nil {
		t.Fatalf("PutWikiSagaOperation(insert): %v", err)
	}
	gotSaga, err := store.GetWikiSagaOperation(ctx, "saga-op-1")
	if err != nil {
		t.Fatalf("GetWikiSagaOperation(insert): %v", err)
	}
	if gotSaga.ProposalID != sagaOp.ProposalID || gotSaga.EntityID != sagaOp.EntityID ||
		gotSaga.BaseVersion != sagaOp.BaseVersion || gotSaga.TargetVersion != sagaOp.TargetVersion ||
		gotSaga.OwnerSpacePath != sagaOp.OwnerSpacePath || gotSaga.RevisionID != sagaOp.RevisionID {
		t.Fatalf("GetWikiSagaOperation = %+v, want %+v", gotSaga, sagaOp)
	}
	sagaOp.RevisionID = 8
	sagaOp.TargetVersion = 2
	sagaOp.ObservationIDs = []string{"obs-1", "obs-2"}
	if err := store.PutWikiSagaOperation(ctx, sagaOp); err != nil {
		t.Fatalf("PutWikiSagaOperation(upsert): %v", err)
	}
	gotSaga, err = store.GetWikiSagaOperation(ctx, "saga-op-1")
	if err != nil {
		t.Fatalf("GetWikiSagaOperation(upsert): %v", err)
	}
	if gotSaga.RevisionID != 8 || gotSaga.TargetVersion != 2 || len(gotSaga.ObservationIDs) != 2 {
		t.Fatalf("GetWikiSagaOperation after upsert = %+v", gotSaga)
	}
	if _, err := store.GetWikiSagaOperation(ctx, "saga-missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetWikiSagaOperation(missing) err = %v, want ErrNotFound", err)
	}

	reviewer := protocol.CallerPrincipal{}
	committedDoc, committedProposal, err := store.CommitProposalApproval(ctx, committedLease, WikiDocument{
		EntityID:        "person:alice",
		ContentMarkdown: "alice approved content",
		AuthorPrincipal: protocol.CallerPrincipal{},
		Summary:         "approved v1",
	}, reviewer, "looks good")
	if err != nil {
		t.Fatalf("CommitProposalApproval: %v", err)
	}
	if committedDoc.Version != 1 || committedDoc.EntityID != "person:alice" {
		t.Fatalf("CommitProposalApproval doc = %+v, want version 1", committedDoc)
	}
	if committedProposal.Status != ProposalApproved || committedProposal.ReviewComment != "looks good" || committedProposal.ReviewedBy == nil {
		t.Fatalf("CommitProposalApproval proposal = %+v", committedProposal)
	}
	if _, _, err := store.CommitProposalApproval(ctx, committedLease, WikiDocument{EntityID: "person:alice"}, reviewer, "again"); !errors.Is(err, ErrProposalNotPending) {
		t.Fatalf("replayed CommitProposalApproval err = %v, want ErrProposalNotPending", err)
	}

	// RejectWikiProposal.
	rejected, err := store.RejectWikiProposal(ctx, "prop-bob-1", reviewer, "not enough evidence")
	if err != nil {
		t.Fatalf("RejectWikiProposal: %v", err)
	}
	if rejected.Status != ProposalRejected || rejected.ReviewComment != "not enough evidence" {
		t.Fatalf("RejectWikiProposal = %+v", rejected)
	}
	if _, err := store.RejectWikiProposal(ctx, "prop-bob-1", reviewer, "again"); !errors.Is(err, ErrProposalNotPending) {
		t.Fatalf("second RejectWikiProposal err = %v, want ErrProposalNotPending", err)
	}

	// Expired APPROVING candidates + ReclaimStaleProposalApproval.
	_, expiredLease, err := store.AcquireProposalApproval(ctx, "prop-alice-2")
	if err != nil {
		t.Fatalf("AcquireProposalApproval(prop-alice-2): %v", err)
	}
	if _, err := schemaDB.ExecContext(ctx, `UPDATE wiki_proposals SET lease_expires_at = $1 WHERE proposal_id = $2`,
		formatTime(time.Now().UTC().Add(-time.Minute)), "prop-alice-2"); err != nil {
		t.Fatalf("age proposal lease: %v", err)
	}
	expiredCandidates, err := store.ListWikiProposalCandidates(ctx, []string{"person:alice"}, 0)
	if err != nil {
		t.Fatalf("ListWikiProposalCandidates(expired): %v", err)
	}
	foundExpired := false
	for _, candidate := range expiredCandidates {
		if candidate.ProposalID == "prop-alice-2" && candidate.Status == ProposalApproving {
			foundExpired = true
		}
	}
	if !foundExpired {
		t.Fatalf("expired APPROVING proposal missing from candidates: %+v", expiredCandidates)
	}
	reclaimed, err := store.ReclaimStaleProposalApproval(ctx, "prop-alice-2")
	if err != nil {
		t.Fatalf("ReclaimStaleProposalApproval: %v", err)
	}
	if !reclaimed {
		t.Fatal("ReclaimStaleProposalApproval = false, want true")
	}
	if err := store.ReleaseProposalApproval(ctx, expiredLease); !errors.Is(err, ErrProposalNotPending) {
		t.Fatalf("ReleaseProposalApproval after reclaim err = %v, want ErrProposalNotPending", err)
	}

	// User draft lifecycle: Put -> Update with delta -> Get/List -> Delete/DeleteByID.
	draft, err := store.PutUserDraft(ctx, UserDraft{
		OwnerUserID:         "user-1",
		EntityID:            "person:alice",
		ContentMarkdown:     "line1\r\nline2",
		Summary:             "draft 1",
		LastEditorPrincipal: "user-1",
		DelegationID:        "dlg-1",
	})
	if err != nil {
		t.Fatalf("PutUserDraft(new): %v", err)
	}
	if draft.DraftID == "" || draft.DraftRev != 1 || draft.ContentMarkdown != "line1\nline2" {
		t.Fatalf("PutUserDraft(new) = %+v", draft)
	}
	secondDraft, err := store.PutUserDraft(ctx, UserDraft{
		OwnerUserID:     "user-1",
		EntityID:        "person:bob",
		ContentMarkdown: "bob draft",
		Summary:         "draft bob",
	})
	if err != nil {
		t.Fatalf("PutUserDraft(second): %v", err)
	}
	if secondDraft.DraftID == "" || secondDraft.DraftRev != 1 {
		t.Fatalf("PutUserDraft(second) = %+v", secondDraft)
	}
	if _, err := store.PutUserDraft(ctx, UserDraft{
		OwnerUserID:     "user-1",
		EntityID:        "person:carol",
		DraftRev:        2,
		ContentMarkdown: "stale new",
		Summary:         "stale",
	}); !errors.Is(err, ErrStaleDraftRevision) {
		t.Fatalf("PutUserDraft(new with DraftRev=2) err = %v, want ErrStaleDraftRevision", err)
	}

	gotDraft, err := store.GetUserDraft(ctx, "user-1", "person:alice")
	if err != nil {
		t.Fatalf("GetUserDraft: %v", err)
	}
	if gotDraft.DraftID != draft.DraftID || gotDraft.ContentMarkdown != "line1\nline2" {
		t.Fatalf("GetUserDraft = %+v, want %+v", gotDraft, draft)
	}
	gotByID, err := draftLookup.GetUserDraftByID(ctx, draft.DraftID)
	if err != nil {
		t.Fatalf("GetUserDraftByID: %v", err)
	}
	if gotByID.EntityID != "person:alice" || gotByID.DraftRev != 1 {
		t.Fatalf("GetUserDraftByID = %+v", gotByID)
	}
	listed, err := store.ListUserDrafts(ctx, "user-1")
	if err != nil {
		t.Fatalf("ListUserDrafts: %v", err)
	}
	if len(listed) != 2 || listed[0].EntityID != "person:alice" || listed[1].EntityID != "person:bob" {
		t.Fatalf("ListUserDrafts = %+v", listed)
	}

	updated, err := draftLookup.UpdateUserDraftByID(ctx, draft.DraftID, UserDraft{
		OwnerUserID:         "user-1",
		EntityID:            "person:alice",
		DraftRev:            1,
		ContentMarkdown:     "line1\nline2\nline3",
		Summary:             "draft 2",
		LastEditorPrincipal: "agent-1",
		DelegationID:        "dlg-1",
	})
	if err != nil {
		t.Fatalf("UpdateUserDraftByID: %v", err)
	}
	if updated.DraftRev != 2 || updated.ContentMarkdown != "line1\nline2\nline3" {
		t.Fatalf("UpdateUserDraftByID = %+v", updated)
	}
	var deltaCount int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_deltas WHERE draft_id = $1 AND rev = 2`, draft.DraftID).Scan(&deltaCount); err != nil {
		t.Fatalf("count draft_deltas rev 2: %v", err)
	}
	if deltaCount != 1 {
		t.Fatalf("draft_deltas rev 2 count = %d, want 1", deltaCount)
	}
	if _, err := draftLookup.UpdateUserDraftByID(ctx, draft.DraftID, UserDraft{
		OwnerUserID:     "user-1",
		EntityID:        "person:alice",
		DraftRev:        1,
		ContentMarkdown: "stale update",
		Summary:         "stale",
	}); !errors.Is(err, ErrStaleDraftRevision) {
		t.Fatalf("stale UpdateUserDraftByID err = %v, want ErrStaleDraftRevision", err)
	}
	putUpdated, err := store.PutUserDraft(ctx, UserDraft{
		OwnerUserID:         "user-1",
		EntityID:            "person:alice",
		DraftRev:            2,
		ContentMarkdown:     "line1\nline2\nline3\nline4",
		Summary:             "draft 3",
		LastEditorPrincipal: "agent-2",
		DelegationID:        "dlg-2",
	})
	if err != nil {
		t.Fatalf("PutUserDraft(existing): %v", err)
	}
	if putUpdated.DraftRev != 3 {
		t.Fatalf("PutUserDraft(existing) rev = %d, want 3", putUpdated.DraftRev)
	}
	if _, err := store.PutUserDraft(ctx, UserDraft{
		OwnerUserID:     "user-1",
		EntityID:        "person:alice",
		DraftRev:        1,
		ContentMarkdown: "stale put",
		Summary:         "stale",
	}); !errors.Is(err, ErrStaleDraftRevision) {
		t.Fatalf("stale PutUserDraft(existing) err = %v, want ErrStaleDraftRevision", err)
	}

	if err := store.DeleteUserDraft(ctx, "user-1", "person:alice"); err != nil {
		t.Fatalf("DeleteUserDraft: %v", err)
	}
	if _, err := store.GetUserDraft(ctx, "user-1", "person:alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUserDraft after delete err = %v, want ErrNotFound", err)
	}
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_deltas WHERE draft_id = $1`, draft.DraftID).Scan(&deltaCount); err != nil {
		t.Fatalf("count draft_deltas after delete: %v", err)
	}
	if deltaCount != 0 {
		t.Fatalf("draft_deltas count after DeleteUserDraft = %d, want 0", deltaCount)
	}
	if err := store.DeleteUserDraft(ctx, "user-1", "person:alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteUserDraft err = %v, want ErrNotFound", err)
	}
	if err := draftLookup.DeleteUserDraftByID(ctx, "user-1", secondDraft.DraftID); err != nil {
		t.Fatalf("DeleteUserDraftByID: %v", err)
	}
	if _, err := draftLookup.GetUserDraftByID(ctx, secondDraft.DraftID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetUserDraftByID after delete err = %v, want ErrNotFound", err)
	}
	if err := draftLookup.DeleteUserDraftByID(ctx, "user-1", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteUserDraftByID(empty) err = %v, want ErrNotFound", err)
	}
	if err := draftLookup.DeleteUserDraftByID(ctx, "user-1", "drf_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteUserDraftByID(missing) err = %v, want ErrNotFound", err)
	}
}

func testCollabPostgresAutoMigrateFalseAndSchemaShape(t *testing.T) {
	t.Parallel()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	falseVal := false
	store, err := OpenPostgresStoreWithOptions(ctx, schemaDSN, PostgresStoreOptions{AutoMigrate: &falseVal})
	if store != nil {
		_ = store.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("OpenPostgresStoreWithOptions(AutoMigrate=false) err = %v, want ErrSchemaNotInitialized", err)
	}
	var tableCount int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema()`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables after AutoMigrate=false: %v", err)
	}
	if tableCount != 0 {
		t.Fatalf("AutoMigrate=false created %d tables, want 0", tableCount)
	}

	migrated, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore(auto-migrate): %v", err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}
	reopened, err := OpenPostgresStoreWithOptions(ctx, schemaDSN, PostgresStoreOptions{AutoMigrate: &falseVal})
	if err != nil {
		t.Fatalf("OpenPostgresStoreWithOptions(AutoMigrate=false) after migrate: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened store: %v", err)
	}

	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name <> 'erya_schema_migrations'`).Scan(&tableCount); err != nil {
		t.Fatalf("count collab tables: %v", err)
	}
	if tableCount != 13 {
		t.Fatalf("collab table count = %d, want 13", tableCount)
	}

	var bigintColumns int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND data_type = 'bigint'
		  AND (table_name, column_name) IN (
			('wiki_documents','version'),
			('wiki_proposals','base_version'),
			('wiki_saga_operations','base_version'),
			('wiki_saga_operations','target_version'),
			('wiki_saga_operations','revision_id'),
			('user_drafts','draft_rev'),
			('draft_deltas','rev'),
			('draft_deltas','base_rev'),
			('draft_idempotency_receipts','result_rev'),
			('overlays','description_version'),
			('overlays','base_rev_id'),
			('overlays','current_rev'),
			('overlays','applied_revision_id'),
			('overlay_revisions','rev'),
			('overlay_revisions','parent_rev'),
			('overlay_revisions','restored_from_rev'),
			('overlay_revision_items','rev'),
			('overlay_apply_sagas','overlay_rev'),
			('overlay_apply_sagas','applied_revision_id'),
			('overlay_apply_sagas','base_rev_before')
		  )`).Scan(&bigintColumns); err != nil {
		t.Fatalf("count bigint columns: %v", err)
	}
	if bigintColumns != 20 {
		t.Fatalf("bigint column count = %d, want 20", bigintColumns)
	}

	var partialIndexes int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_indexes
		WHERE schemaname = current_schema()
		  AND indexname IN ('idx_overlays_space_idempotency', 'idx_user_drafts_draft_id')
		  AND indexdef ILIKE '% WHERE %'`).Scan(&partialIndexes); err != nil {
		t.Fatalf("count partial unique indexes: %v", err)
	}
	if partialIndexes != 2 {
		t.Fatalf("partial unique index count = %d, want 2", partialIndexes)
	}

	var appliedVersion int
	if err := schemaDB.QueryRowContext(ctx, `SELECT MAX(version) FROM erya_schema_migrations WHERE component = $1`, string(dbmigrate.ComponentCollab)).Scan(&appliedVersion); err != nil {
		t.Fatalf("read applied collab migration: %v", err)
	}
	if appliedVersion != 2 {
		t.Fatalf("applied collab migration version = %d, want 2", appliedVersion)
	}
}

func testCollabPostgresRepeatedOpenPreservesData(t *testing.T) {
	t.Parallel()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	first, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("first OpenPostgresStore: %v", err)
	}
	doc := WikiDocument{
		EntityID:        "person:reopen",
		ContentMarkdown: "persisted",
		AuthorPrincipal: protocol.CallerPrincipal{},
		Summary:         "reopen",
	}
	if _, err := first.PutWikiDocument(ctx, 0, doc); err != nil {
		t.Fatalf("PutWikiDocument before reopen: %v", err)
	}
	proposal, err := first.CreateWikiProposal(ctx, WikiProposal{
		ProposalID:        "prop-reopen",
		EntityID:          "person:reopen",
		BaseVersion:       1,
		ProposedMarkdown:  "persisted proposal",
		RetractLinks:      []RetractLinkSpec{},
		PendingLedgerAdds: []PendingLedgerAddSpec{},
		Summary:           "reopen proposal",
		AuthorPrincipal:   protocol.CallerPrincipal{},
	})
	if err != nil {
		t.Fatalf("CreateWikiProposal before reopen: %v", err)
	}
	draft, err := first.PutUserDraft(ctx, UserDraft{
		OwnerUserID:     "user-1",
		EntityID:        "person:reopen",
		ContentMarkdown: "persisted draft",
		Summary:         "draft",
	})
	if err != nil {
		t.Fatalf("PutUserDraft before reopen: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	second, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("second OpenPostgresStore: %v", err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Errorf("close second store: %v", err)
		}
	})
	gotDoc, err := second.GetWikiDocument(ctx, "person:reopen", 0)
	if err != nil || gotDoc.Version != 1 || gotDoc.ContentMarkdown != "persisted" {
		t.Fatalf("GetWikiDocument after reopen = (%+v, %v)", gotDoc, err)
	}
	gotProposal, err := second.GetWikiProposal(ctx, proposal.ProposalID)
	if err != nil || gotProposal.EntityID != proposal.EntityID || gotProposal.Summary != proposal.Summary {
		t.Fatalf("GetWikiProposal after reopen = (%+v, %v)", gotProposal, err)
	}
	gotDraft, err := second.GetUserDraft(ctx, "user-1", "person:reopen")
	if err != nil || gotDraft.DraftID != draft.DraftID || gotDraft.ContentMarkdown != "persisted draft" {
		t.Fatalf("GetUserDraft after reopen = (%+v, %v)", gotDraft, err)
	}
}

func testCollabPostgresConcurrentAcquireProposalApprovalMutex(t *testing.T) {
	t.Parallel()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	if _, err := store.CreateWikiProposal(ctx, WikiProposal{
		ProposalID:        "prop-race-lease",
		EntityID:          "person:race",
		BaseVersion:       0,
		ProposedMarkdown:  "race",
		RetractLinks:      []RetractLinkSpec{},
		PendingLedgerAdds: []PendingLedgerAddSpec{},
		Summary:           "race",
		AuthorPrincipal:   protocol.CallerPrincipal{},
	}); err != nil {
		t.Fatalf("CreateWikiProposal: %v", err)
	}

	const contenders = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	type outcome struct {
		lease ProposalApprovalLease
		err   error
	}
	outcomes := make(chan outcome, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, lease, acquireErr := store.AcquireProposalApproval(ctx, "prop-race-lease")
			outcomes <- outcome{lease: lease, err: acquireErr}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	winners := 0
	var winningLease ProposalApprovalLease
	for result := range outcomes {
		switch {
		case result.err == nil:
			winners++
			winningLease = result.lease
		case errors.Is(result.err, ErrProposalNotPending):
		default:
			t.Fatalf("concurrent AcquireProposalApproval unexpected error: %v", result.err)
		}
	}
	if winners != 1 || winningLease.Token == "" {
		t.Fatalf("concurrent AcquireProposalApproval winners = %d, token=%q, want 1 non-empty lease", winners, winningLease.Token)
	}
	proposal, err := store.GetWikiProposal(ctx, "prop-race-lease")
	if err != nil {
		t.Fatalf("GetWikiProposal after lease race: %v", err)
	}
	if proposal.Status != ProposalApproving {
		t.Fatalf("proposal status after lease race = %q, want APPROVING", proposal.Status)
	}
}

func TestCollabSQLiteAutoMigrateFalseAndLegacyAdoption(t *testing.T) {
	t.Parallel()
	migrations := Migrations()
	if len(migrations) != 2 ||
		migrations[0].Version != 1 || migrations[0].Name == "" || migrations[0].UpFunc == nil ||
		migrations[1].Version != 2 || migrations[1].Name == "" || migrations[1].UpFunc == nil {
		t.Fatalf("Migrations() = %+v, want named v1 and v2 migrations with UpFunc", migrations)
	}
	sqliteDDL := strings.Join(migrations[0].UpSQLite, "\n")
	postgresDDL := strings.Join(migrations[0].UpPostgres, "\n")
	for _, table := range []string{
		"wiki_documents", "wiki_proposals", "wiki_saga_operations", "user_drafts", "draft_deltas",
		"draft_idempotency_receipts", "delegation_credentials", "review_comments", "overlays",
		"overlay_revisions", "overlay_revision_items", "overlay_working_items", "overlay_apply_sagas",
	} {
		if !strings.Contains(sqliteDDL, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("SQLite DDL missing table %s", table)
		}
		if !strings.Contains(postgresDDL, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("PostgreSQL DDL missing table %s", table)
		}
	}
	if got := strings.Count(postgresDDL, "CREATE TABLE IF NOT EXISTS "); got != 13 {
		t.Errorf("PostgreSQL CREATE TABLE count = %d, want 13", got)
	}
	if got := strings.Count(postgresDDL, "CREATE INDEX IF NOT EXISTS "); got != 6 {
		t.Errorf("PostgreSQL CREATE INDEX count = %d, want 6", got)
	}
	if got := strings.Count(postgresDDL, "CREATE UNIQUE INDEX IF NOT EXISTS "); got != 2 {
		t.Errorf("PostgreSQL CREATE UNIQUE INDEX count = %d, want 2", got)
	}
	for _, want := range []string{
		"idx_overlays_space_idempotency",
		"WHERE idempotency_key <> ''",
		"idx_user_drafts_draft_id",
		"WHERE draft_id != ''",
		"wiki_documents (\n\t\tentity_id TEXT NOT NULL,\n\t\tversion BIGINT NOT NULL",
		"draft_rev BIGINT NOT NULL DEFAULT 1",
	} {
		if !strings.Contains(postgresDDL, want) {
			t.Errorf("PostgreSQL DDL missing %q", want)
		}
	}
	v2SQLiteDDL := strings.Join(migrations[1].UpSQLite, "\n")
	v2PostgresDDL := strings.Join(migrations[1].UpPostgres, "\n")
	for _, column := range []string{
		"read_space_prefixes_json", "write_space_prefixes_json", "legacy_prefix_input",
		"parent_delegation_id", "delegation_depth",
	} {
		if !strings.Contains(v2SQLiteDDL, column) {
			t.Errorf("SQLite v2 DDL missing %s", column)
		}
		if !strings.Contains(v2PostgresDDL, column) {
			t.Errorf("PostgreSQL v2 DDL missing %s", column)
		}
	}
	for i := range migrations {
		if migrations[i].Checksum(pgutil.DialectSQLite) == "" || migrations[i].Checksum(pgutil.DialectPostgres) == "" {
			t.Fatalf("Migrations()[%d] returned empty checksum", i)
		}
	}

	falseVal := false
	missingPath := filepath.Join(t.TempDir(), "collab.sqlite")
	opened, err := OpenSQLiteStoreWithOptions(context.Background(), missingPath, SQLiteStoreOptions{AutoMigrate: &falseVal})
	if opened != nil {
		_ = opened.Close()
	}
	if !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("AutoMigrate=false on empty path err = %v, want ErrSchemaNotInitialized", err)
	}
	if _, statErr := os.Stat(missingPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("AutoMigrate=false created file %q, stat err = %v", missingPath, statErr)
	}

	legacyPath := filepath.Join(t.TempDir(), "collab.sqlite")
	seedLegacyCollabSQLite(t, legacyPath)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	adopted, err := OpenSQLiteStore(ctx, legacyPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore(legacy adoption): %v", err)
	}
	legacyDraft, err := adopted.GetUserDraft(ctx, "legacy-user", "person:legacy")
	if err != nil {
		t.Fatalf("GetUserDraft after legacy adoption: %v", err)
	}
	if !strings.HasPrefix(legacyDraft.DraftID, "drf_") {
		t.Fatalf("legacy draft_id = %q, want drf_ prefix", legacyDraft.DraftID)
	}
	if legacyDraft.DraftRev != 1 {
		t.Fatalf("legacy draft_rev = %d, want 1", legacyDraft.DraftRev)
	}
	if strings.Contains(legacyDraft.ContentMarkdown, "\r") || legacyDraft.ContentMarkdown != "line1\nline2\nline3" {
		t.Fatalf("legacy draft content = %q, want normalized LF newlines", legacyDraft.ContentMarkdown)
	}
	if _, _, err := adopted.AcquireProposalApproval(ctx, "legacy-proposal"); err != nil {
		t.Fatalf("AcquireProposalApproval on adopted legacy proposal: %v", err)
	}
	if err := adopted.Close(); err != nil {
		t.Fatalf("close adopted store: %v", err)
	}

	raw, err := sql.Open("sqlite", sqliteCollabDSN(legacyPath))
	if err != nil {
		t.Fatalf("open raw legacy sqlite: %v", err)
	}
	defer func() { _ = raw.Close() }()
	var applied int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM erya_schema_migrations WHERE component = 'collab'`).Scan(&applied); err != nil {
		t.Fatalf("read erya_schema_migrations: %v", err)
	}
	if applied != 2 {
		t.Fatalf("applied collab migrations = %d, want 2", applied)
	}
	for _, indexName := range []string{"idx_overlays_space_idempotency", "idx_user_drafts_draft_id"} {
		var found int
		if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, indexName).Scan(&found); err != nil {
			t.Fatalf("check index %s: %v", indexName, err)
		}
		if found != 1 {
			t.Fatalf("index %s count = %d, want 1", indexName, found)
		}
	}
	for _, column := range []struct{ table, name string }{
		{"wiki_proposals", "lease_expires_at"},
		{"overlays", "idempotency_key"},
		{"user_drafts", "draft_id"},
		{"user_drafts", "draft_rev"},
		{"user_drafts", "last_editor_principal"},
		{"user_drafts", "delegation_id"},
		{"delegation_credentials", "read_space_prefixes_json"},
		{"delegation_credentials", "write_space_prefixes_json"},
		{"delegation_credentials", "legacy_prefix_input"},
		{"delegation_credentials", "parent_delegation_id"},
		{"delegation_credentials", "delegation_depth"},
	} {
		checkTx, beginErr := raw.BeginTx(ctx, nil)
		if beginErr != nil {
			t.Fatalf("begin column check tx: %v", beginErr)
		}
		exists, existsErr := sqliteColumnExistsTx(ctx, checkTx, column.table, column.name)
		_ = checkTx.Rollback()
		if existsErr != nil {
			t.Fatalf("check column %s.%s: %v", column.table, column.name, existsErr)
		}
		if !exists {
			t.Fatalf("adopted legacy schema missing column %s.%s", column.table, column.name)
		}
	}

	reopened, err := OpenSQLiteStoreWithOptions(ctx, legacyPath, SQLiteStoreOptions{AutoMigrate: &falseVal})
	if err != nil {
		t.Fatalf("AutoMigrate=false reopen after adoption: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened store: %v", err)
	}
}

func TestCollabDelegationV1ToV2MigrationBackfillsLegacyPrefixes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	migrations := Migrations()
	if len(migrations) != 2 {
		t.Fatalf("Migrations() count = %d, want 2", len(migrations))
	}
	v1Only := migrations[:1]
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	token := "erya_dlg_legacy_v1_backfill_token"
	tokenHash := hashDelegationToken(token)
	legacyPinToken := "erya_dlg_legacy_v1_draft_pin_token"
	legacyPinTokenHash := hashDelegationToken(legacyPinToken)

	assertBackfilled := func(
		name string,
		queryRow func(dest ...any) error,
		store DelegationStore,
	) {
		t.Helper()
		var readJSON, writeJSON string
		var legacyPrefixInput int
		if err := queryRow(&readJSON, &writeJSON, &legacyPrefixInput); err != nil {
			t.Fatalf("%s: query backfilled prefixes: %v", name, err)
		}
		if readJSON != `["/legacy"]` || writeJSON != `["/legacy"]` || legacyPrefixInput != 1 {
			t.Fatalf("%s: backfilled prefixes = read %s write %s legacy=%d, want both [\"/legacy\"] legacy=1",
				name, readJSON, writeJSON, legacyPrefixInput)
		}
		verified, err := store.VerifyDelegationToken(ctx, token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("%s: VerifyDelegationToken legacy v1 row: %v", name, err)
		}
		if !reflect.DeepEqual(verified.ReadSpacePrefixes, []string{"/legacy"}) ||
			!reflect.DeepEqual(verified.WriteSpacePrefixes, []string{"/legacy"}) || !verified.LegacyPrefixInput {
			t.Fatalf("%s: verified prefixes = read %v write %v legacy=%t, want both [/legacy] legacy=true",
				name, verified.ReadSpacePrefixes, verified.WriteSpacePrefixes, verified.LegacyPrefixInput)
		}
	}

	sqlitePath := filepath.Join(t.TempDir(), "legacy_delegation_v1.sqlite")
	sqliteDB, err := sql.Open("sqlite", sqliteCollabDSN(sqlitePath))
	if err != nil {
		t.Fatalf("open sqlite v1 db: %v", err)
	}
	if _, err := dbmigrate.Migrate(ctx, sqliteDB, pgutil.DialectSQLite, dbmigrate.ComponentCollab, v1Only, dbmigrate.MigrateOptions{}); err != nil {
		_ = sqliteDB.Close()
		t.Fatalf("sqlite apply v1: %v", err)
	}
	if _, err := sqliteDB.ExecContext(ctx, `INSERT INTO delegation_credentials(
		delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
	) VALUES(?, ?, ?, ?, ?, '', '/legacy', ?, ?, '')`,
		"dlg-legacy-sqlite", "user:alice", "agent:bot", tokenHash, `["draft:read","draft:write"]`,
		formatTime(now), formatTime(now.Add(time.Hour))); err != nil {
		_ = sqliteDB.Close()
		t.Fatalf("sqlite seed v1 delegation: %v", err)
	}
	if _, err := sqliteDB.ExecContext(ctx, `INSERT INTO delegation_credentials(
		delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
	) VALUES(?, ?, ?, ?, ?, 'drf_legacy_pin', '', ?, ?, '')`,
		"dlg-legacy-pin-sqlite", "user:alice", "agent:bot", legacyPinTokenHash, `["draft:write"]`,
		formatTime(now), formatTime(now.Add(time.Hour))); err != nil {
		_ = sqliteDB.Close()
		t.Fatalf("sqlite seed v1 draft-pin delegation: %v", err)
	}
	if _, err := dbmigrate.Migrate(ctx, sqliteDB, pgutil.DialectSQLite, dbmigrate.ComponentCollab, migrations, dbmigrate.MigrateOptions{}); err != nil {
		_ = sqliteDB.Close()
		t.Fatalf("sqlite upgrade v1->v2: %v", err)
	}
	sqliteStore, err := OpenSQLiteStore(ctx, sqlitePath)
	if err != nil {
		_ = sqliteDB.Close()
		t.Fatalf("OpenSQLiteStore after v1->v2: %v", err)
	}
	sqliteDelegations, ok := sqliteStore.(DelegationStore)
	if !ok {
		t.Fatalf("sqlite store %T does not implement DelegationStore", sqliteStore)
	}
	assertBackfilled("sqlite", sqliteDB.QueryRowContext(ctx,
		`SELECT read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input FROM delegation_credentials WHERE delegation_id = ?`,
		"dlg-legacy-sqlite").Scan, sqliteDelegations)
	var sqlitePinRead, sqlitePinWrite string
	var sqlitePinLegacy int
	if err := sqliteDB.QueryRowContext(ctx,
		`SELECT read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input FROM delegation_credentials WHERE delegation_id = ?`,
		"dlg-legacy-pin-sqlite").Scan(&sqlitePinRead, &sqlitePinWrite, &sqlitePinLegacy); err != nil {
		t.Fatalf("sqlite query migrated draft-pin prefixes: %v", err)
	}
	if sqlitePinRead != `[]` || sqlitePinWrite != `[]` || sqlitePinLegacy != 1 {
		t.Fatalf("sqlite migrated draft-pin prefixes = read %s write %s legacy=%d, want [] [] legacy=1",
			sqlitePinRead, sqlitePinWrite, sqlitePinLegacy)
	}
	sqlitePinVerified, err := sqliteDelegations.VerifyDelegationToken(ctx, legacyPinToken, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("sqlite VerifyDelegationToken migrated draft pin: %v", err)
	}
	if !sqlitePinVerified.LegacyPrefixInput {
		t.Fatalf("sqlite migrated draft pin = %+v, want LegacyPrefixInput=true", sqlitePinVerified)
	}
	if err := sqliteStore.Close(); err != nil {
		t.Fatalf("close sqlite store: %v", err)
	}
	if err := sqliteDB.Close(); err != nil {
		t.Fatalf("close sqlite raw db: %v", err)
	}

	t.Run("postgres_v1_to_v2_backfill", func(t *testing.T) {
		pgDB, pgDSN := pgtest.OpenTestSchemaDB(t)
		if _, err := dbmigrate.Migrate(ctx, pgDB, pgutil.DialectPostgres, dbmigrate.ComponentCollab, v1Only, dbmigrate.MigrateOptions{}); err != nil {
			t.Fatalf("postgres apply v1: %v", err)
		}
		if _, err := pgDB.ExecContext(ctx, `INSERT INTO delegation_credentials(
			delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
		) VALUES($1, $2, $3, $4, $5, '', '/legacy', $6, $7, '')`,
			"dlg-legacy-postgres", "user:alice", "agent:bot", tokenHash, `["draft:read","draft:write"]`,
			formatTime(now), formatTime(now.Add(time.Hour))); err != nil {
			t.Fatalf("postgres seed v1 delegation: %v", err)
		}
		if _, err := pgDB.ExecContext(ctx, `INSERT INTO delegation_credentials(
			delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
		) VALUES($1, $2, $3, $4, $5, 'drf_legacy_pin', '', $6, $7, '')`,
			"dlg-legacy-pin-postgres", "user:alice", "agent:bot", legacyPinTokenHash, `["draft:write"]`,
			formatTime(now), formatTime(now.Add(time.Hour))); err != nil {
			t.Fatalf("postgres seed v1 draft-pin delegation: %v", err)
		}
		if _, err := dbmigrate.Migrate(ctx, pgDB, pgutil.DialectPostgres, dbmigrate.ComponentCollab, migrations, dbmigrate.MigrateOptions{}); err != nil {
			t.Fatalf("postgres upgrade v1->v2: %v", err)
		}
		pgStore, err := OpenPostgresStore(ctx, pgDSN)
		if err != nil {
			t.Fatalf("OpenPostgresStore after v1->v2: %v", err)
		}
		t.Cleanup(func() {
			if err := pgStore.Close(); err != nil {
				t.Errorf("close postgres store: %v", err)
			}
		})
		pgDelegations, ok := pgStore.(DelegationStore)
		if !ok {
			t.Fatalf("postgres store %T does not implement DelegationStore", pgStore)
		}
		assertBackfilled("postgres", pgDB.QueryRowContext(ctx,
			`SELECT read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input FROM delegation_credentials WHERE delegation_id = $1`,
			"dlg-legacy-postgres").Scan, pgDelegations)
		var pgPinRead, pgPinWrite string
		var pgPinLegacy int
		if err := pgDB.QueryRowContext(ctx,
			`SELECT read_space_prefixes_json, write_space_prefixes_json, legacy_prefix_input FROM delegation_credentials WHERE delegation_id = $1`,
			"dlg-legacy-pin-postgres").Scan(&pgPinRead, &pgPinWrite, &pgPinLegacy); err != nil {
			t.Fatalf("postgres query migrated draft-pin prefixes: %v", err)
		}
		if pgPinRead != `[]` || pgPinWrite != `[]` || pgPinLegacy != 1 {
			t.Fatalf("postgres migrated draft-pin prefixes = read %s write %s legacy=%d, want [] [] legacy=1",
				pgPinRead, pgPinWrite, pgPinLegacy)
		}
		pgPinVerified, err := pgDelegations.VerifyDelegationToken(ctx, legacyPinToken, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("postgres VerifyDelegationToken migrated draft pin: %v", err)
		}
		if !pgPinVerified.LegacyPrefixInput {
			t.Fatalf("postgres migrated draft pin = %+v, want LegacyPrefixInput=true", pgPinVerified)
		}
	})
}

func seedLegacyCollabSQLite(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteCollabDSN(dbPath))
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	statements := []string{
		`CREATE TABLE wiki_proposals (
			proposal_id TEXT PRIMARY KEY,
			entity_id TEXT NOT NULL,
			linked_pending_id TEXT NOT NULL DEFAULT '',
			base_version INTEGER NOT NULL,
			proposed_markdown TEXT NOT NULL,
			retract_links_json TEXT NOT NULL,
			pending_adds_json TEXT NOT NULL,
			summary TEXT NOT NULL,
			author_principal TEXT NOT NULL,
			status TEXT NOT NULL,
			review_comment TEXT NOT NULL DEFAULT '',
			reviewed_by TEXT,
			created_at TEXT NOT NULL,
			lease_token TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE user_drafts (
			owner_user_id TEXT NOT NULL,
			entity_id TEXT NOT NULL,
			content_markdown TEXT NOT NULL,
			summary TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (owner_user_id, entity_id)
		)`,
		`CREATE TABLE overlays (
			overlay_id TEXT PRIMARY KEY,
			space_path TEXT NOT NULL,
			title TEXT NOT NULL,
			description_markdown TEXT NOT NULL DEFAULT '',
			description_version INTEGER NOT NULL DEFAULT 1,
			author_principal TEXT NOT NULL,
			base_rev_id INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			current_rev INTEGER NOT NULL DEFAULT 0,
			applied_revision_id INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			updated_by TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed legacy schema: %v", err)
		}
	}
	now := formatTime(time.Now().UTC())
	if _, err := db.Exec(`INSERT INTO wiki_proposals(proposal_id, entity_id, linked_pending_id, base_version,
		proposed_markdown, retract_links_json, pending_adds_json, summary, author_principal, status,
		review_comment, reviewed_by, created_at, lease_token)
		VALUES('legacy-proposal', 'person:legacy', '', 0, 'legacy markdown', '[]', '[]', 'legacy', '{}', 'PENDING', '', NULL, ?, '')`, now); err != nil {
		t.Fatalf("seed legacy proposal: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO user_drafts(owner_user_id, entity_id, content_markdown, summary, updated_at)
		VALUES('legacy-user', 'person:legacy', ?, 'legacy draft', ?)`, "line1\r\nline2\rline3", now); err != nil {
		t.Fatalf("seed legacy draft: %v", err)
	}
}

func TestCollabOpenPostgresStoreRejectsEmptyAndRedactsUnreachableDSN(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{"", "   \t "} {
		opened, err := OpenPostgresStore(context.Background(), dsn)
		if opened != nil || err == nil {
			t.Fatalf("OpenPostgresStore(%q) = (%v, %v), want error", dsn, opened, err)
		}
	}

	for _, tc := range []struct {
		name   string
		dsn    string
		secret string
	}{
		{
			name:   "url_unreachable_redacts_password",
			dsn:    "postgres://erya:stage10-secret-url@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1",
			secret: "stage10-secret-url",
		},
		{
			name:   "libpq_unreachable_redacts_password",
			dsn:    "host=127.0.0.1 port=1 user=erya password=stage10-secret-libpq dbname=erya connect_timeout=1 sslmode=disable",
			secret: "stage10-secret-libpq",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			opened, err := OpenPostgresStore(ctx, tc.dsn)
			if opened != nil || err == nil {
				t.Fatalf("OpenPostgresStore = (%v, %v), want error", opened, err)
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error leaked secret %q: %v", tc.secret, err)
			}
			if strings.Contains(err.Error(), tc.dsn) {
				t.Fatalf("error leaked raw DSN: %v", err)
			}
			if !strings.Contains(err.Error(), pgutil.RedactDSN(tc.dsn)) {
				t.Fatalf("error missing redacted DSN %q: %v", pgutil.RedactDSN(tc.dsn), err)
			}
		})
	}
}

func TestCollabRebindAndBeginWriteTx(t *testing.T) {
	t.Parallel()
	store, err := OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLiteStore(:memory:): %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	sqlite, ok := store.(*sqliteStore)
	if !ok {
		t.Fatalf("store type = %T, want *sqliteStore", store)
	}
	if sqlite.dialect != pgutil.DialectSQLite {
		t.Fatalf("sqlite dialect = %q, want %q", sqlite.dialect, pgutil.DialectSQLite)
	}
	if got := sqlite.rebind(`SELECT ? WHERE note = 'it''s ?'`); got != `SELECT ? WHERE note = 'it''s ?'` {
		t.Fatalf("sqlite rebind = %q, want unchanged query", got)
	}
	pg := &sqliteStore{dialect: pgutil.DialectPostgres}
	if got := pg.rebind(`SELECT ?, '?' , "?" WHERE x = ?`); got != `SELECT $1, '?' , "?" WHERE x = $2` {
		t.Fatalf("postgres rebind = %q", got)
	}
	tx, err := sqlite.beginWriteTx(t.Context())
	if err != nil {
		t.Fatalf("sqlite beginWriteTx: %v", err)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO wiki_documents(entity_id, version, content_markdown, author_principal, summary, created_at)
		VALUES('person:tx', 1, 'tx', '{}', 'tx', ?)`, formatTime(time.Now())); err != nil {
		_ = tx.Rollback()
		t.Fatalf("exec inside beginWriteTx: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback beginWriteTx: %v", err)
	}
	var count int
	if err := sqlite.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM wiki_documents WHERE entity_id = 'person:tx'`).Scan(&count); err != nil {
		t.Fatalf("count rolled back doc: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled back transaction left %d rows, want 0", count)
	}
}
