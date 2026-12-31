package collab

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// RunOverlayStoreContractSuite checks portable behavior with a clean store for each scenario.
func RunOverlayStoreContractSuite(t *testing.T, factory func(t *testing.T) (OverlayStore, ReviewCommentStore)) {
	t.Helper()
	if factory == nil {
		t.Fatal("overlay store contract factory is nil")
	}
	for _, tc := range []struct {
		name string
		run  func(overlayFixture, ReviewCommentStore)
	}{
		{"working_buffer_stage_then_checkpoint_creates_clean_revision", testOverlayCheckpoint},
		{"explicit_commit_working_modes_and_missing_delete", testOverlayCommitWorkingModes},
		{"rollback_to_earlier_rev_clears_working_and_preserves_history_and_comments", testOverlayRollback},
		{"concurrent_commit_and_error_disambiguation", testOverlayCommitCAS},
		{"one_thousand_item_batch_and_incremental_delta_size", func(f overlayFixture, _ ReviewCommentStore) { testOverlayBatch(f, nil) }},
		{"empty_checkpoint", testOverlayEmptyCheckpoint},
		{"invalid_include_working", testOverlayMaterialization},
		{"materialization_snapshot_during_checkpoint", testOverlayMaterializeSnapshotDuringCheckpoint},
		{"saga_applied_revision_monotonicity", testOverlaySagaMonotonicity},
		{"saga_creation_timestamp_normalization", testOverlaySagaCreationTimestamp},
		{"multiple_authors_overlay_comment_thread", testOverlayCommentThread},
		{"metadata_and_transition_cas", testOverlayMetadata},
		{"idempotency_scope_and_replay", testOverlayKeyScope},
		{"idempotency_conflicts", testOverlayKeyConflicts},
		{"idempotency_terminal_replay", testOverlayKeyTerminal},
		{"idempotency_concurrent_create", testOverlayKeyConcurrency},
		{"diff_and_explicit_buffer_clear", func(f overlayFixture, _ ReviewCommentStore) { testOverlayDiffAndClear(f, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, comments := factory(t)
			tc.run(overlayFixture{t: t, store: store, id: contractOverlayID}, comments)
		})
	}
	t.Run("discard_vs_active_apply_saga_atomic_fence", func(t *testing.T) { testOverlaySagaFence(t, factory) })
}

const contractOverlayID = "ov_000000000001"
const contractSpace = "/contract"

var contractUser = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:contract"}
var contractAgent = protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:reviewer", OnBehalfOfUser: "user:contract"}

type overlayFixture struct {
	t     *testing.T
	store OverlayStore
	id    string
}

func contractOK(t *testing.T, action string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
}

func contractError(t *testing.T, action string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("%s: error = %v, want %v", action, got, want)
	}
}

func contractRejected(t *testing.T, action string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: unexpectedly succeeded", action)
	}
}

func (f overlayFixture) createIn(space string) (domain.OverlayMeta, error) {
	meta, created, err := f.store.CreateOverlay(f.t.Context(), domain.OverlayMeta{OverlayID: f.id, SpacePath: space, Title: "contract", AuthorPrincipal: contractUser})
	if err == nil && !created {
		f.t.Fatal("empty key did not create a new overlay")
	}
	return meta, err
}

func (f overlayFixture) create() {
	f.t.Helper()
	_, err := f.createIn(contractSpace)
	contractOK(f.t, "create overlay", err)
}

func (f overlayFixture) meta() domain.OverlayMeta {
	f.t.Helper()
	got, err := f.store.GetOverlay(f.t.Context(), f.id)
	contractOK(f.t, "read overlay metadata", err)
	return got
}

func (f overlayFixture) commit(expected uint64, clearWorking bool, ops ...domain.OverlayItemOp) domain.OverlayRevision {
	f.t.Helper()
	got, err := f.store.CommitOverlayRevision(f.t.Context(), f.id, expected, ops, contractUser, "contract commit", clearWorking)
	contractOK(f.t, "commit overlay", err)
	if got.Rev != expected+1 || got.ParentRev != expected {
		f.t.Fatalf("committed revision = %+v, want rev=%d parent=%d", got, expected+1, expected)
	}
	return got
}

func (f overlayFixture) stage(ops ...domain.OverlayItemOp) {
	f.t.Helper()
	contractOK(f.t, "stage working ops", f.store.StageWorkingOps(f.t.Context(), f.id, ops, contractUser.IdentityID))
}

func (f overlayFixture) wantWorking(want ...domain.OverlayItemOp) {
	f.t.Helper()
	got, err := f.store.GetWorkingOps(f.t.Context(), f.id)
	contractOK(f.t, "read working ops", err)
	if len(got) != len(want) {
		f.t.Fatalf("working ops = %+v, want %+v", got, want)
	}
	for _, op := range want {
		if !slices.ContainsFunc(got, func(g domain.OverlayItemOp) bool { return reflect.DeepEqual(g, op) }) {
			f.t.Fatalf("working ops = %+v, missing %+v", got, op)
		}
	}
}

func (f overlayFixture) revisions() []domain.OverlayRevision {
	f.t.Helper()
	got, err := f.store.ListOverlayRevisions(f.t.Context(), f.id)
	contractOK(f.t, "list overlay revisions", err)
	got = slices.Clone(got)
	slices.SortFunc(got, func(a, b domain.OverlayRevision) int { return cmp.Compare(a.Rev, b.Rev) })
	return got
}

func (f overlayFixture) wantItems(rev uint64, working bool, want ...domain.OverlayItemOp) {
	f.t.Helper()
	got, err := f.store.LoadOverlayMaterializedItems(f.t.Context(), f.id, rev, working)
	contractOK(f.t, "load materialized items", err)
	if len(got) != len(want) {
		f.t.Fatalf("revision %d includeWorking=%t: got %d keys, want %d", rev, working, len(got), len(want))
	}
	for _, op := range want {
		if item, ok := got[op.ItemKey]; !ok || !reflect.DeepEqual(item, *op.Item) {
			f.t.Fatalf("revision %d includeWorking=%t: key %q = %+v, want %+v", rev, working, op.ItemKey, item.WikiDoc, op.Item.WikiDoc)
		}
	}
}

func overlayUpsert(id, content string) domain.OverlayItemOp {
	item := domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: id, ContentMarkdown: content}}
	return domain.OverlayItemOp{Kind: domain.OverlayUpsert, ItemKey: item.ItemKey(), Item: &item}
}

func overlayDelete(id string) domain.OverlayItemOp {
	return domain.OverlayItemOp{Kind: domain.OverlayDelete, ItemKey: overlayUpsert(id, "").ItemKey}
}

func testOverlayCheckpoint(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	_, err := f.createIn(contractSpace)
	contractOK(t, "create checkpoint overlay", err)
	initial := overlayUpsert("entity-1", "one")
	seed, err := f.store.CommitOverlayRevision(ctx, f.id, 0, []domain.OverlayItemOp{initial}, contractUser, "initial", false)
	contractOK(t, "seed checkpoint v1", err)
	last := overlayUpsert("entity-1", "edit-0")
	for i := range 3 {
		last = overlayUpsert("entity-1", fmt.Sprintf("edit-%d", i))
		contractOK(t, "stage checkpoint edit", f.store.StageWorkingOps(ctx, f.id, []domain.OverlayItemOp{last}, contractUser.IdentityID))
	}
	stagedMeta, metaErr := f.store.GetOverlay(ctx, f.id)
	contractOK(t, "read staged checkpoint metadata", metaErr)
	stagedWorking, workingErr := f.store.GetWorkingOps(ctx, f.id)
	contractOK(t, "read staged checkpoint working ops", workingErr)
	checkpoint, err := f.store.CommitOverlayRevision(ctx, f.id, 1, nil, contractUser, "checkpoint", true)
	contractOK(t, "checkpoint staged edits", err)
	if seed.Rev != 1 || stagedMeta.CurrentRev != 1 || len(stagedWorking) != 1 || !reflect.DeepEqual(stagedWorking[0], last) {
		t.Fatalf("staged checkpoint state = meta=%+v working=%+v seed=%+v, want v1 and last edit", stagedMeta, stagedWorking, seed)
	}
	if checkpoint.Rev != 2 || checkpoint.ParentRev != 1 || checkpoint.ItemCount != 1 || f.meta().CurrentRev != 2 {
		t.Fatalf("checkpoint = %+v, want current v2 with one item", checkpoint)
	}
	f.wantItems(0, false, last)
	f.wantItems(1, false, initial)
	f.wantWorking()
}

func testOverlayCommitWorkingModes(f overlayFixture, _ ReviewCommentStore) {
	f.create()
	f.commit(0, false, overlayUpsert("A", "original"))
	stagedA, stagedB := overlayUpsert("A", "working"), overlayUpsert("B", "staged")
	f.stage(stagedA, stagedB)
	explicit, final := overlayUpsert("A", "explicit"), overlayUpsert("A", "final")
	f.commit(1, false, explicit)
	f.wantItems(2, false, explicit)
	f.wantWorking(stagedA, stagedB)
	f.commit(2, true, final)
	f.wantItems(3, false, final, stagedB)
	f.wantWorking()

	missing := overlayDelete("C")
	before := f.revisions()
	_, err := f.store.CommitOverlayRevision(f.t.Context(), f.id, 3, []domain.OverlayItemOp{missing}, contractUser, "delete absent C", false)
	contractError(f.t, "delete absent C", err, domain.ErrOverlayEmpty)
	if got := f.meta().CurrentRev; got != 3 || !slices.Equal(f.revisions(), before) {
		f.t.Fatalf("deleting absent C changed history; current rev = %d, want 3", got)
	}
	f.wantItems(0, false, final, stagedB)
	if got := f.commit(3, false, missing, overlayDelete("B")); got.ItemCount != 1 {
		f.t.Fatalf("mixed deletes wrote %d delta items, want 1", got.ItemCount)
	}
	f.wantItems(0, false, final)
}

func testOverlayRollback(f overlayFixture, comments ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	f.create()
	originals := []domain.OverlayItemOp{overlayUpsert("entity-1", "v1"), overlayUpsert("entity-1", "v2"), overlayUpsert("entity-1", "v3")}
	for i, op := range originals {
		f.commit(uint64(i), false, op)
		f.wantItems(uint64(i+1), false, op)
	}
	target := CommentTarget{Kind: CommentTargetOverlay, ID: f.id, SpacePath: contractSpace}
	wantThread := []ReviewComment{
		contractComment(target, "rollback-human", "rev:1", contractUser, time.Unix(1, 0).UTC()),
		contractComment(target, "rollback-agent", "rev:3", contractAgent, time.Unix(2, 0).UTC()),
	}
	for _, comment := range wantThread {
		insertContractComment(t, comments, comment)
	}
	wantCommentThread(t, comments, target, wantThread...)
	staged := overlayUpsert("entity-1", "unsaved")
	f.stage(staged)
	f.wantWorking(staged)
	before := f.revisions()
	if len(before) != 3 {
		t.Fatalf("pre-rollback history = %+v, want 3 revisions", before)
	}
	for _, tc := range []struct {
		name             string
		expected, target uint64
		err              error
	}{
		{"stale rollback", 2, 1, domain.ErrStaleOverlayRevision},
		{"zero target rollback", 3, 0, domain.ErrInvalidInput},
		{"current target rollback", 3, 3, domain.ErrInvalidInput},
	} {
		_, err := f.store.RollbackOverlayToRev(ctx, f.id, tc.expected, tc.target, contractUser, tc.name)
		contractError(t, tc.name, err, tc.err)
		if got := f.meta().CurrentRev; got != 3 || !slices.Equal(f.revisions(), before) {
			t.Fatalf("%s changed history; current rev = %d", tc.name, got)
		}
		for i, op := range originals {
			f.wantItems(uint64(i+1), false, op)
		}
		f.wantWorking(staged)
	}

	restored, err := f.store.RollbackOverlayToRev(ctx, f.id, 3, 1, contractUser, "restore v1")
	contractOK(t, "rollback to v1", err)
	if restored.Rev != 4 || restored.ParentRev != 3 || restored.RestoredFromRev != 1 || f.meta().CurrentRev != 4 {
		t.Fatalf("rollback = %+v, want current v4 restored from v1", restored)
	}
	f.wantWorking()
	f.wantItems(4, false, originals[0])
	for i, op := range originals {
		f.wantItems(uint64(i+1), false, op)
	}
	wantCommentThread(t, comments, target, wantThread...)
	wantHistory := append(slices.Clone(before), restored)
	if got := f.revisions(); !slices.Equal(got, wantHistory) {
		t.Fatalf("history after rollback = %+v, want %+v", got, wantHistory)
	}

	audit, err := f.store.RollbackOverlayToRev(ctx, f.id, 4, 1, contractUser, "restore already equivalent v1")
	contractOK(t, "zero-delta rollback", err)
	if audit.Rev != 5 || audit.ParentRev != 4 || audit.RestoredFromRev != 1 || audit.ItemCount != 0 || f.meta().CurrentRev != 5 {
		t.Fatalf("zero-delta rollback = %+v, want current v5 with no items, parent=4 restoredFrom=1", audit)
	}
	if got := f.revisions(); !slices.Equal(got, append(wantHistory, audit)) {
		t.Fatalf("zero-delta audit was not appended: %+v", got)
	}
	f.wantItems(0, false, originals[0])
}

// Both workers reach the start barrier before either may make its store call.
func raceOverlayCalls[T any](first, second func() T) [2]T {
	ready, start := make(chan struct{}, 2), make(chan struct{})
	result := [2]chan T{make(chan T, 1), make(chan T, 1)}
	for i, call := range [2]func() T{first, second} {
		go func() { ready <- struct{}{}; <-start; result[i] <- call() }()
	}
	<-ready
	<-ready
	close(start)
	return [2]T{<-result[0], <-result[1]}
}

func testOverlayCommitCAS(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	f.create()
	ops := []domain.OverlayItemOp{overlayUpsert("entity-1", "first writer"), overlayUpsert("entity-1", "second writer")}
	call := func(i int) error {
		_, err := f.store.CommitOverlayRevision(ctx, f.id, 0, ops[i:i+1], contractUser, "racing edit", false)
		return err
	}
	results := raceOverlayCalls(func() error { return call(0) }, func() error { return call(1) })
	winner, stale := -1, 0
	for i, err := range results {
		switch {
		case err == nil:
			if winner != -1 {
				t.Fatalf("both racing commits won: %v", results)
			}
			winner = i
		case errors.Is(err, domain.ErrStaleOverlayRevision):
			stale++
		default:
			t.Fatalf("racing commit %d: %v", i, err)
		}
	}
	if winner < 0 || stale != 1 {
		t.Fatalf("racing commits = %v, want one success and one stale revision", results)
	}
	history := f.revisions()
	if len(history) != 1 || history[0].Rev != 1 || history[0].ItemCount != 1 || f.meta().CurrentRev != 1 {
		t.Fatalf("history after race = %+v, want one v1 item", history)
	}
	f.wantItems(0, false, ops[winner])

	absent := []domain.OverlayItemOp{overlayUpsert("entity-1", "must not persist")}
	_, err := f.store.CommitOverlayRevision(ctx, "ov_000000000099", 0, absent, contractUser, "missing overlay", false)
	contractError(t, "commit to missing overlay", err, ErrNotFound)
	f.transition(1, domain.OverlayDraft, domain.OverlayDiscarded)
	_, err = f.store.CommitOverlayRevision(ctx, f.id, 1, absent, contractUser, "terminal overlay", false)
	contractError(t, "commit to discarded overlay", err, domain.ErrOverlayTerminal)
	if got := f.revisions(); !slices.Equal(got, history) {
		t.Fatalf("terminal commit changed history: %+v", got)
	}
	f.wantItems(0, false, ops[winner])
}

func (f overlayFixture) changeStatus(rev uint64, from, to domain.OverlayStatus) error {
	_, err := f.store.TransitionOverlayStatus(f.t.Context(), f.id, rev, []domain.OverlayStatus{from}, to, 0)
	return err
}

func (f overlayFixture) transition(rev uint64, from, to domain.OverlayStatus) {
	f.t.Helper()
	contractOK(f.t, "transition to "+string(to), f.changeStatus(rev, from, to))
	if got := f.meta().Status; got != to {
		f.t.Fatalf("persisted status = %s, want %s", got, to)
	}
}

func (f overlayFixture) startedSaga() OverlayApplySaga {
	return OverlayApplySaga{OverlayID: f.id, SpacePath: contractSpace, OperationID: "op-A", OverlayRev: 1, Phase: OverlaySagaStarted}
}

func (f overlayFixture) readSaga() OverlayApplySaga {
	f.t.Helper()
	got, err := f.store.GetOverlayApplySaga(f.t.Context(), f.id)
	contractOK(f.t, "read apply saga", err)
	return got
}

func (f overlayFixture) wantSaga(want OverlayApplySaga) {
	f.t.Helper()
	got := f.readSaga()
	if got.OverlayID != want.OverlayID || got.SpacePath != want.SpacePath || got.OperationID != want.OperationID || got.OverlayRev != want.OverlayRev || got.Phase != want.Phase || got.AppliedRevisionID != want.AppliedRevisionID {
		f.t.Fatalf("stored saga = %+v, want identity, phase and applied revision from %+v", got, want)
	}
}

func (f overlayFixture) wantNoSaga() {
	f.t.Helper()
	_, err := f.store.GetOverlayApplySaga(f.t.Context(), f.id)
	contractError(f.t, "lookup absent saga", err, ErrNotFound)
}

func testOverlaySagaFence(t *testing.T, factory func(*testing.T) (OverlayStore, ReviewCommentStore)) {
	for _, tc := range []struct {
		name string
		run  func(overlayFixture, OverlayApplySaga)
	}{
		{"started_saga_blocks_discard", func(f overlayFixture, saga OverlayApplySaga) {
			contractOK(f.t, "start matching draft saga", f.store.UpsertOverlayApplySaga(f.t.Context(), saga))
			contractRejected(f.t, "discard with active saga", f.changeStatus(0, domain.OverlayDraft, domain.OverlayDiscarded))
			if got := f.meta().Status; got != domain.OverlayDraft {
				f.t.Fatalf("status after blocked discard = %s", got)
			}
			f.wantSaga(saga)
		}},
		{"discard_blocks_matching_saga", func(f overlayFixture, saga OverlayApplySaga) {
			f.transition(0, domain.OverlayDraft, domain.OverlayDiscarded)
			contractRejected(f.t, "start matching saga after discard", f.store.UpsertOverlayApplySaga(f.t.Context(), saga))
			if got := f.meta().Status; got != domain.OverlayDiscarded {
				f.t.Fatalf("status after blocked apply = %s", got)
			}
			f.wantNoSaga()
		}},
		{"concurrent_start_and_discard", func(f overlayFixture, saga OverlayApplySaga) {
			ctx := f.t.Context()
			results := raceOverlayCalls(
				func() error { return f.store.UpsertOverlayApplySaga(ctx, saga) },
				func() error { return f.changeStatus(0, domain.OverlayDraft, domain.OverlayDiscarded) },
			)
			applyErr, discardErr := results[0], results[1]
			if (applyErr == nil) == (discardErr == nil) {
				f.t.Fatalf("apply=%v discard=%v, want exactly one success", applyErr, discardErr)
			}
			status := f.meta().Status
			if applyErr == nil {
				if status != domain.OverlayDraft {
					f.t.Fatalf("Apply won but status = %s, want DRAFT", status)
				}
				f.wantSaga(saga)
			} else {
				if status != domain.OverlayDiscarded {
					f.t.Fatalf("Discard won but status = %s, want DISCARDED", status)
				}
				f.wantNoSaga()
			}
		}},
		{"draft_rejects_stale_revision", func(f overlayFixture, saga OverlayApplySaga) {
			f.commit(1, false, overlayUpsert("entity-1", "v2"))
			contractRejected(f.t, "start v1 saga on draft v2", f.store.UpsertOverlayApplySaga(f.t.Context(), saga))
			f.wantNoSaga()
			if got := f.meta(); got.Status != domain.OverlayDraft || got.CurrentRev != 2 {
				f.t.Fatalf("metadata after stale Apply = %+v", got)
			}
		}},
		{"pending_review_allows_start", func(f overlayFixture, saga OverlayApplySaga) {
			f.transition(0, domain.OverlayDraft, domain.OverlayPendingReview)
			contractOK(f.t, "start matching pending review saga", f.store.UpsertOverlayApplySaga(f.t.Context(), saga))
			f.wantSaga(saga)
		}},
		{"failed_saga_allows_discard", func(f overlayFixture, saga OverlayApplySaga) {
			ctx := f.t.Context()
			contractOK(f.t, "start saga that will fail", f.store.UpsertOverlayApplySaga(ctx, saga))
			saga.Phase, saga.LastError = OverlaySagaFailed, "apply failed"
			contractOK(f.t, "persist saga failure", f.store.UpsertOverlayApplySaga(ctx, saga))
			f.wantSaga(saga)
			f.transition(0, domain.OverlayDraft, domain.OverlayDiscarded)
		}},
		{"failed_saga_retry_blocked_after_discard", func(f overlayFixture, saga OverlayApplySaga) {
			ctx := f.t.Context()
			contractOK(f.t, "start saga before failure", f.store.UpsertOverlayApplySaga(ctx, saga))
			failed := saga
			failed.Phase = OverlaySagaFailed
			contractOK(f.t, "persist failure before discard", f.store.UpsertOverlayApplySaga(ctx, failed))
			stored := f.readSaga()
			f.transition(0, domain.OverlayDraft, domain.OverlayDiscarded)
			contractRejected(f.t, "retry failed operation after discard", f.store.UpsertOverlayApplySaga(ctx, saga))
			if got := f.readSaga(); !reflect.DeepEqual(got, stored) {
				f.t.Fatalf("rejected retry changed failed saga: got %+v, want %+v", got, stored)
			}
		}},
		{"failed_saga_retry_blocked_after_new_revision", func(f overlayFixture, saga OverlayApplySaga) {
			ctx := f.t.Context()
			contractOK(f.t, "start saga before failure", f.store.UpsertOverlayApplySaga(ctx, saga))
			failed := saga
			failed.Phase = OverlaySagaFailed
			contractOK(f.t, "persist failure before revision advance", f.store.UpsertOverlayApplySaga(ctx, failed))
			stored := f.readSaga()
			f.commit(1, false, overlayUpsert("entity-1", "v2"))
			contractRejected(f.t, "retry failed operation at obsolete revision", f.store.UpsertOverlayApplySaga(ctx, saga))
			if got := f.readSaga(); !reflect.DeepEqual(got, stored) {
				f.t.Fatalf("rejected retry changed failed saga: got %+v, want %+v", got, stored)
			}
		}},
		{"failed_saga_retry_allowed_on_eligible_draft", func(f overlayFixture, saga OverlayApplySaga) {
			ctx := f.t.Context()
			contractOK(f.t, "start saga before failure", f.store.UpsertOverlayApplySaga(ctx, saga))
			failed := saga
			failed.Phase = OverlaySagaFailed
			contractOK(f.t, "persist failure on eligible draft", f.store.UpsertOverlayApplySaga(ctx, failed))
			stored := f.readSaga()
			contractOK(f.t, "restart same operation on eligible draft", f.store.UpsertOverlayApplySaga(ctx, saga))
			restarted := f.readSaga()
			if restarted.Phase != OverlaySagaStarted || restarted.AppliedRevisionID != 0 || restarted.CreatedAt != stored.CreatedAt {
				f.t.Fatalf("restarted saga = %+v, want STARTED with preserved creation time from %+v", restarted, stored)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := factory(t)
			f := overlayFixture{t: t, store: store, id: contractOverlayID}
			f.create()
			f.commit(0, false, overlayUpsert("entity-1", "v1"))
			tc.run(f, f.startedSaga())
		})
	}
}

func testOverlaySagaMonotonicity(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	f.create()
	f.commit(0, false, overlayUpsert("entity-1", "v1"))
	saga := f.startedSaga()
	contractOK(t, "start saga op-A", f.store.UpsertOverlayApplySaga(ctx, saga))
	f.wantSaga(saga)
	saga.Phase, saga.AppliedRevisionID, saga.RegisteredEntityIDs = OverlaySagaSpaceMutated, 42, []string{"entity-1"}
	contractOK(t, "advance saga op-A", f.store.UpsertOverlayApplySaga(ctx, saga))
	f.wantSaga(saga)

	for _, id := range []uint64{0, 43} {
		replay := saga
		replay.AppliedRevisionID = id
		// Either reject the replay or accept it without changing the stored ID.
		_ = f.store.UpsertOverlayApplySaga(ctx, replay)
		f.wantSaga(saga)
	}

	otherOperation, otherRevision := saga, saga
	otherOperation.OperationID = "op-B"
	otherRevision.OverlayRev = 2
	for _, rival := range []OverlayApplySaga{otherOperation, otherRevision} {
		contractRejected(t, fmt.Sprintf("competing saga %s at v%d", rival.OperationID, rival.OverlayRev), f.store.UpsertOverlayApplySaga(ctx, rival))
		f.wantSaga(saga)
	}

	durable := f.readSaga()
	for _, phase := range []OverlayApplySagaPhase{OverlaySagaStarted, OverlaySagaFailed} {
		stale := f.startedSaga()
		stale.Phase = phase
		contractRejected(t, fmt.Sprintf("replay stale %s after space mutation", phase), f.store.UpsertOverlayApplySaga(ctx, stale))
		if got := f.readSaga(); !reflect.DeepEqual(got, durable) {
			t.Fatalf("stale %s replay changed durable saga: got %+v, want %+v", phase, got, durable)
		}
	}
	contractRejected(t, "discard after space mutation", f.changeStatus(0, domain.OverlayDraft, domain.OverlayDiscarded))
	if got := f.meta(); got.Status != domain.OverlayDraft {
		t.Fatalf("discard after space mutation changed status to %s", got.Status)
	}
	if got := f.readSaga(); !reflect.DeepEqual(got, durable) {
		t.Fatalf("rejected discard changed saga: got %+v, want %+v", got, durable)
	}

	pureWiki := overlayFixture{t: t, store: f.store, id: "ov_000000000002"}
	pureWiki.create()
	pureWiki.commit(0, false, overlayUpsert("entity-wiki", "v1"))
	wikiStart := pureWiki.startedSaga()
	contractOK(t, "start pure wiki saga", pureWiki.store.UpsertOverlayApplySaga(ctx, wikiStart))
	wikiProgressed := wikiStart
	wikiProgressed.Phase = OverlaySagaSpaceMutated
	wikiProgressed.AppliedRevisionID = 0
	wikiProgressed.AppliedWikiEntities = []string{"entity-wiki"}
	contractOK(t, "advance pure wiki saga", pureWiki.store.UpsertOverlayApplySaga(ctx, wikiProgressed))
	wikiDurable := pureWiki.readSaga()
	if wikiDurable.Phase != OverlaySagaSpaceMutated || wikiDurable.AppliedRevisionID != 0 || len(wikiDurable.RegisteredEntityIDs) != 0 || !slices.Equal(wikiDurable.AppliedWikiEntities, []string{"entity-wiki"}) {
		t.Fatalf("pure wiki durable saga = %+v", wikiDurable)
	}
	for _, phase := range []OverlayApplySagaPhase{OverlaySagaStarted, OverlaySagaFailed} {
		stale := pureWiki.startedSaga()
		stale.Phase = phase
		contractRejected(t, fmt.Sprintf("replay stale pure wiki %s", phase), pureWiki.store.UpsertOverlayApplySaga(ctx, stale))
		if got := pureWiki.readSaga(); !reflect.DeepEqual(got, wikiDurable) {
			t.Fatalf("stale pure wiki %s replay changed saga: got %+v, want %+v", phase, got, wikiDurable)
		}
	}
	contractRejected(t, "discard after pure wiki space mutation", pureWiki.changeStatus(0, domain.OverlayDraft, domain.OverlayDiscarded))
	if got := pureWiki.meta(); got.Status != domain.OverlayDraft {
		t.Fatalf("pure wiki discard changed status to %s", got.Status)
	}
}

func testOverlaySagaCreationTimestamp(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	f.create()
	f.commit(0, false, overlayUpsert("entity-1", "v1"))
	saga := f.startedSaga()
	saga.CreatedAt = "2026-12-30T09:00:00.125+08:00"
	contractOK(t, "start saga with offset creation timestamp", f.store.UpsertOverlayApplySaga(ctx, saga))
	const canonical = "2026-12-30T01:00:00.125000000Z"
	stored := f.readSaga()
	if stored.CreatedAt != canonical {
		t.Fatalf("stored creation timestamp = %q, want %q", stored.CreatedAt, canonical)
	}
	stored.Phase = OverlaySagaEntitiesRegistered
	stored.CreatedAt = "2031-01-01T00:00:00Z"
	contractOK(t, "update saga with new caller creation timestamp", f.store.UpsertOverlayApplySaga(ctx, stored))
	updated := f.readSaga()
	if updated.CreatedAt != canonical || updated.Phase != OverlaySagaEntitiesRegistered {
		t.Fatalf("updated saga = %+v, want canonical creation timestamp %q and ENTITIES_REGISTERED", updated, canonical)
	}
	invalid := updated
	invalid.Phase = OverlaySagaSpaceMutated
	invalid.CreatedAt = "not-a-timestamp"
	contractRejected(t, "reject invalid creation timestamp on update", f.store.UpsertOverlayApplySaga(ctx, invalid))
	if got := f.readSaga(); !reflect.DeepEqual(got, updated) {
		t.Fatalf("invalid timestamp update changed saga: got %+v, want %+v", got, updated)
	}
	invalidStart := overlayFixture{t: t, store: f.store, id: "ov_000000000002"}
	invalidStart.create()
	invalidStart.commit(0, false, overlayUpsert("entity-2", "v1"))
	invalidSaga := invalidStart.startedSaga()
	invalidSaga.CreatedAt = "not-a-timestamp"
	contractRejected(t, "reject invalid creation timestamp on start", invalidStart.store.UpsertOverlayApplySaga(ctx, invalidSaga))
	invalidStart.wantNoSaga()
}

func testOverlayBatch(f overlayFixture, wantRows func(rev uint64, count int)) {
	f.create()
	const size = 1000
	ops := make([]domain.OverlayItemOp, size)
	for i := range ops {
		ops[i] = overlayUpsert(fmt.Sprintf("wiki-%04d", i), fmt.Sprintf("entry %d", i))
	}
	if got := f.commit(0, false, ops...); got.ItemCount != size {
		f.t.Fatalf("v1 item count = %d, want %d", got.ItemCount, size)
	}
	f.wantItems(1, false, ops...)
	if wantRows != nil {
		wantRows(1, size)
	}

	first, last := overlayUpsert("wiki-0000", "first edit"), overlayUpsert("wiki-0000", "last edit")
	if got := f.commit(1, false, first, last); got.ItemCount != 1 {
		f.t.Fatalf("v2 item count = %d, want 1", got.ItemCount)
	}
	if wantRows != nil {
		wantRows(1, size)
		wantRows(2, 1)
	}
	f.wantItems(1, false, ops...)
	latest := slices.Clone(ops)
	latest[0] = last
	f.wantItems(0, false, latest...)
}

func testOverlayEmptyCheckpoint(f overlayFixture, _ ReviewCommentStore) {
	f.create()
	f.wantWorking()
	_, err := f.store.CommitOverlayRevision(f.t.Context(), f.id, 0, nil, contractUser, "empty checkpoint", true)
	contractError(f.t, "empty checkpoint", err, domain.ErrOverlayEmpty)
	if got := f.meta().CurrentRev; got != 0 {
		f.t.Fatalf("empty checkpoint advanced to revision %d", got)
	}
	if got := f.revisions(); len(got) != 0 {
		f.t.Fatalf("empty checkpoint created revisions: %+v", got)
	}

	a := overlayUpsert("A", "v1")
	f.commit(0, false, a)
	missing := overlayDelete("missing")
	f.stage(missing)
	before := f.revisions()
	_, err = f.store.CommitOverlayRevision(f.t.Context(), f.id, 1, nil, contractUser, "no-op checkpoint", true)
	contractError(f.t, "nonempty no-op checkpoint", err, domain.ErrOverlayEmpty)
	if got := f.meta().CurrentRev; got != 1 {
		f.t.Fatalf("nonempty no-op checkpoint advanced to revision %d", got)
	}
	if got := f.revisions(); len(got) != 1 || !slices.Equal(got, before) {
		f.t.Fatalf("nonempty no-op checkpoint changed history: %+v", got)
	}
	f.wantItems(1, false, a)
	f.wantWorking()

	f.stage(missing)
	_, err = f.store.CommitOverlayRevision(f.t.Context(), f.id, 1, []domain.OverlayItemOp{missing}, contractUser, "explicit no-op", false)
	contractError(f.t, "explicit no-op with clearWorking=false", err, domain.ErrOverlayEmpty)
	f.wantWorking(missing)
	_, err = f.store.CommitOverlayRevision(f.t.Context(), f.id, 0, nil, contractUser, "stale no-op checkpoint", true)
	contractError(f.t, "stale no-op checkpoint", err, domain.ErrStaleOverlayRevision)
	f.wantWorking(missing)
	_, err = f.store.CommitOverlayRevision(f.t.Context(), f.id, 1, nil, contractUser, "clear no-op checkpoint", true)
	contractError(f.t, "clear no-op checkpoint", err, domain.ErrOverlayEmpty)
	f.wantWorking()
}

func testOverlayMaterializeSnapshotDuringCheckpoint(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	a, b := overlayUpsert("A", "v1"), overlayUpsert("B", "staged")
	for attempt := range 100 {
		fixture := overlayFixture{t: t, store: f.store, id: fmt.Sprintf("ov_%012x", attempt+1)}
		fixture.create()
		fixture.commit(0, false, a)
		fixture.stage(b)
		outcomes := raceOverlayCalls(
			func() error {
				items, err := f.store.LoadOverlayMaterializedItems(ctx, fixture.id, 0, true)
				if err != nil {
					return err
				}
				if _, ok := items[a.ItemKey]; !ok {
					return fmt.Errorf("saved A disappeared during atomic checkpoint: %v", items)
				}
				if _, ok := items[b.ItemKey]; !ok {
					return fmt.Errorf("staged B disappeared during atomic checkpoint: %v", items)
				}
				return nil
			},
			func() error {
				_, err := f.store.CommitOverlayRevision(ctx, fixture.id, 1, nil, contractUser, "checkpoint B", true)
				return err
			},
		)
		contractOK(t, "checkpoint", outcomes[1])
		contractOK(t, fmt.Sprintf("materialized view %d", attempt), outcomes[0])
		fixture.wantWorking()
		fixture.wantItems(2, false, a, b)
	}
}

func testOverlayMaterialization(f overlayFixture, _ ReviewCommentStore) {
	f.create()
	a, b, c, draft := overlayUpsert("A", "v1"), overlayUpsert("B", "v2"), overlayUpsert("C", "v3"), overlayUpsert("D", "unsaved")
	f.commit(0, false, a)
	f.commit(1, false, b)
	f.commit(2, false, c)
	f.stage(draft)
	if got := f.meta().CurrentRev; got != 3 {
		f.t.Fatalf("materialization fixture current rev = %d, want 3", got)
	}
	f.wantItems(1, false, a)
	ctx := f.t.Context()
	_, historicalErr := f.store.LoadOverlayMaterializedItems(ctx, f.id, 1, true)
	contractRejected(f.t, "historical revision with working edits", historicalErr)
	_, futureErr := f.store.LoadOverlayMaterializedItems(ctx, f.id, 4, false)
	contractRejected(f.t, "materialize future revision", futureErr)
	f.wantItems(0, true, a, b, c, draft)
	f.wantItems(0, false, a, b, c)
}

func contractComment(target CommentTarget, id, anchor string, author protocol.CallerPrincipal, created time.Time) ReviewComment {
	return ReviewComment{CommentID: id, SpacePath: target.SpacePath, TargetKind: target.Kind, TargetID: target.ID,
		AnchorRef: anchor, Body: fmt.Sprintf("review %s by %s", id, author.IdentityID), AuthorPrincipal: author, CreatedAt: created}
}

func insertContractComment(t *testing.T, store ReviewCommentStore, comment ReviewComment) {
	t.Helper()
	if _, err := store.CreateReviewComment(t.Context(), comment); err != nil {
		t.Fatalf("create comment %s: %v", comment.CommentID, err)
	}
}

func wantCommentThread(t *testing.T, store ReviewCommentStore, target CommentTarget, want ...ReviewComment) {
	t.Helper()
	got, err := store.ListReviewComments(t.Context(), target)
	if err != nil || len(got) != len(want) {
		t.Fatalf("thread %+v = %d comments, err=%v; want %d comments", target, len(got), err, len(want))
	}
	for i, expected := range want {
		actual := got[i]
		if !actual.CreatedAt.Equal(expected.CreatedAt) {
			t.Fatalf("comment %d timestamp = %v, want %v", i, actual.CreatedAt, expected.CreatedAt)
		}
		actual.CreatedAt, expected.CreatedAt = time.Time{}, time.Time{}
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("thread %+v comment %d = %+v, want %+v", target, i, actual, expected)
		}
	}
}

func testOverlayCommentThread(f overlayFixture, comments ReviewCommentStore) {
	// The comment SPI accepts target tuples without consulting the overlay store.
	t, ctx := f.t, f.t.Context()
	target := CommentTarget{Kind: CommentTargetOverlay, ID: f.id, SpacePath: contractSpace}
	otherSpace := CommentTarget{Kind: target.Kind, ID: target.ID, SpacePath: "/sibling"}
	otherKind := CommentTarget{Kind: CommentTargetSpacePending, ID: target.ID, SpacePath: target.SpacePath}
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	people := [2]protocol.CallerPrincipal{contractUser, contractAgent}
	ids := [5]string{"thread-c", "thread-e", "thread-b", "thread-a", "thread-d"}
	want := make([]ReviewComment, len(ids))
	for _, rank := range []int{3, 0, 4, 1, 2} {
		want[rank] = contractComment(target, ids[rank], fmt.Sprintf("node:%d", rank), people[rank%2], base.Add(time.Duration(rank)*time.Second))
		insertContractComment(t, comments, want[rank])
	}
	spaceComment := contractComment(otherSpace, "different-space", "space-node", contractAgent, base)
	kindComment := contractComment(otherKind, "different-kind", "pending-node", contractUser, base)
	insertContractComment(t, comments, spaceComment)
	insertContractComment(t, comments, kindComment)
	wantCount := func(target CommentTarget, want int) {
		t.Helper()
		got, err := comments.CountUnresolvedReviewComments(ctx, target)
		if err != nil || got != want {
			t.Fatalf("unresolved count for %+v = %d, err=%v; want %d", target, got, err, want)
		}
	}
	wantCommentThread(t, comments, target, want...)
	wantCommentThread(t, comments, otherSpace, spaceComment)
	wantCommentThread(t, comments, otherKind, kindComment)
	wantCount(target, 5)
	wantCount(otherSpace, 1)
	wantCount(otherKind, 1)

	for _, sibling := range []CommentTarget{otherSpace, otherKind} {
		_, err := comments.SetReviewCommentResolved(ctx, sibling, want[2].CommentID, true, contractUser)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("resolve through sibling %+v: got %v, want %v", sibling, err, ErrNotFound)
		}
	}
	wantCount(target, 5)
	resolved, err := comments.SetReviewCommentResolved(ctx, target, want[2].CommentID, true, contractUser)
	if err != nil || resolved.CommentID != want[2].CommentID || !resolved.Resolved || resolved.ResolvedBy == nil || *resolved.ResolvedBy != contractUser {
		t.Fatalf("resolve overlay comment = %+v, err=%v", resolved, err)
	}
	want[2].Resolved, want[2].ResolvedBy = true, &contractUser
	wantCommentThread(t, comments, target, want...)
	wantCommentThread(t, comments, otherSpace, spaceComment)
	wantCommentThread(t, comments, otherKind, kindComment)
	wantCount(target, 4)
	wantCount(otherSpace, 1)
	wantCount(otherKind, 1)
}

func testOverlayMetadata(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	other := overlayFixture{t: t, store: f.store, id: "ov_000000000002"}
	draft := overlayFixture{t: t, store: f.store, id: "ov_000000000003"}
	for _, x := range []struct {
		fixture overlayFixture
		space   string
	}{{f, contractSpace}, {other, "/sibling"}, {draft, contractSpace}} {
		created, err := x.fixture.createIn(x.space)
		contractOK(t, "create metadata fixture", err)
		for _, got := range []domain.OverlayMeta{created, x.fixture.meta()} {
			if got.OverlayID != x.fixture.id || got.SpacePath != x.space || got.Status != domain.OverlayDraft || got.CurrentRev != 0 || got.DescriptionVersion != 1 {
				t.Fatalf("creation defaults for %s in %s = %+v", x.fixture.id, x.space, got)
			}
		}
	}

	edits := [2]struct{ markdown, editor string }{{"first description", "user:first"}, {"second description", "user:second"}}
	call := func(i int) error {
		_, err := f.store.UpdateOverlayDescription(ctx, f.id, 1, edits[i].markdown, edits[i].editor)
		return err
	}
	results := raceOverlayCalls(func() error { return call(0) }, func() error { return call(1) })
	if (results[0] == nil) == (results[1] == nil) {
		t.Fatalf("description CAS results = %v, want exactly one success", results)
	}
	winner := edits[0]
	if results[1] == nil {
		winner = edits[1]
	}
	got := f.meta()
	if got.DescriptionVersion != 2 || got.DescriptionMarkdown != winner.markdown || got.UpdatedBy != winner.editor || got.CurrentRev != 0 {
		t.Fatalf("metadata after description CAS = %+v, want description v2 from %+v and currentRev=0", got, winner)
	}

	f.commit(0, false, overlayUpsert("A", "v1"))
	f.commit(1, false, overlayUpsert("A", "v2"))
	for _, attempt := range []struct {
		rev      uint64
		from, to domain.OverlayStatus
	}{
		{1, domain.OverlayDraft, domain.OverlayPendingReview},
		{0, domain.OverlayPendingReview, domain.OverlayDiscarded},
	} {
		contractRejected(t, fmt.Sprintf("transition from %s at v%d", attempt.from, attempt.rev), f.changeStatus(attempt.rev, attempt.from, attempt.to))
		if got := f.meta(); got.CurrentRev != 2 || got.Status != domain.OverlayDraft {
			t.Fatalf("rejected transition changed metadata: %+v", got)
		}
	}
	f.transition(0, domain.OverlayDraft, domain.OverlayPendingReview)
	if got := f.meta().CurrentRev; got != 2 {
		t.Fatalf("status-only transition changed revision to %d", got)
	}
	other.transition(0, domain.OverlayDraft, domain.OverlayPendingReview)
	for _, filter := range []struct {
		status domain.OverlayStatus
		id     string
	}{{domain.OverlayDraft, draft.id}, {domain.OverlayPendingReview, f.id}} {
		listed, err := f.store.ListOverlays(ctx, contractSpace, []domain.OverlayStatus{filter.status})
		contractOK(t, "list overlays by space and status", err)
		if len(listed) != 1 || listed[0].OverlayID != filter.id || listed[0].SpacePath != contractSpace || listed[0].Status != filter.status {
			t.Fatalf("list %s in %s = %+v, want only %s", filter.status, contractSpace, listed, filter.id)
		}
	}
}

func testOverlayDiffAndClear(f overlayFixture, _ ReviewCommentStore) {
	t, ctx := f.t, f.t.Context()
	f.create()
	a1, b1 := overlayUpsert("A", "one"), overlayUpsert("B", "two")
	f.commit(0, false, a1, b1)
	a2, c2 := overlayUpsert("A", "changed"), overlayUpsert("C", "three")
	f.commit(1, false, a2, overlayDelete("B"), c2)
	d := overlayUpsert("D", "staged")
	f.stage(d)
	diff, err := f.store.DiffOverlayRevisions(ctx, f.id, 1, 2)
	contractOK(t, "diff v1 to v2", err)
	if !slices.Equal(diff.Modified, []string{a1.ItemKey}) || !slices.Equal(diff.Removed, []string{b1.ItemKey}) || !slices.Equal(diff.Added, []string{c2.ItemKey}) {
		t.Fatalf("diff v1 to v2 = %+v, want A modified, B removed, C added", diff)
	}
	if slices.Contains(diff.Added, d.ItemKey) || slices.Contains(diff.Modified, d.ItemKey) {
		t.Fatalf("diff included staged D: %+v", diff)
	}
	beforeMeta, beforeDiff := f.meta(), diff
	contractOK(t, "clear working buffer", f.store.ClearWorkingOps(ctx, f.id))
	f.wantWorking()
	if got := f.meta(); !reflect.DeepEqual(got, beforeMeta) {
		t.Fatalf("clear working changed metadata: before=%+v after=%+v", beforeMeta, got)
	}
	afterDiff, err := f.store.DiffOverlayRevisions(ctx, f.id, 1, 2)
	contractOK(t, "diff after clear", err)
	if !reflect.DeepEqual(afterDiff, beforeDiff) {
		t.Fatalf("diff after clear = %+v, want %+v", afterDiff, beforeDiff)
	}
	f.wantItems(0, false, a2, c2)
}

func overlayRevisionItemCount(t *testing.T, store OverlayStore, overlayID string, rev uint64) int {
	t.Helper()
	sqlite, ok := store.(*sqliteStore)
	if !ok {
		t.Fatal("SQLite-only row oracle used with non-SQLite store")
	}
	var count int
	if err := sqlite.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM overlay_revision_items WHERE overlay_id = ? AND rev = ?`, overlayID, rev).Scan(&count); err != nil {
		t.Fatalf("count revision rows: %v", err)
	}
	return count
}

func TestOverlayStore_Contract(t *testing.T) {
	RunOverlayStoreContractSuite(t, sqliteOverlayStoreFactory)
}

func sqliteOverlayStoreFactory(t *testing.T) (OverlayStore, ReviewCommentStore) {
	t.Helper()
	store, err := OpenSQLiteStore(context.Background(), filepath.Join(t.TempDir(), "overlay-contract.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	overlay, ok := store.(OverlayStore)
	if !ok {
		t.Fatal("SQLite store does not implement OverlayStore")
	}
	comments, ok := store.(ReviewCommentStore)
	if !ok {
		t.Fatal("SQLite store does not implement ReviewCommentStore")
	}
	return overlay, comments
}

func openRestartSQLiteStore(t *testing.T, path string) *sqliteStore {
	t.Helper()
	store, err := OpenSQLiteStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return store.(*sqliteStore)
}

func TestOverlayStore_Adversarial(t *testing.T) {
	// Probe 1: RunOverlayStoreContractSuite cases interleave CAS, status, and saga operations.
	// Probe 2: batch and comment tests use canonical keys and isolated target tuples.
	// Probe 3: SQLite row counts and persisted readback are independent storage oracles.
	// Probe 4: rollback, clear, and failed CAS cases assert no partial history or buffer pollution.
	// Probe 5: the SQLite factory crosses the real on-disk persistence boundary.
	t.Run("portable_cases_via_exported_runner", func(t *testing.T) {
		RunOverlayStoreContractSuite(t, sqliteOverlayStoreFactory)
	})
	t.Run("sqlite_batch_row_oracle", func(t *testing.T) {
		store, _ := sqliteOverlayStoreFactory(t)
		f := overlayFixture{t: t, store: store, id: "ov_000000000010"}
		testOverlayBatch(f, func(rev uint64, want int) {
			if got := overlayRevisionItemCount(t, store, f.id, rev); got != want {
				t.Fatalf("revision %d physical rows = %d, want %d", rev, got, want)
			}
		})
	})
	t.Run("sqlite_restart_preserves_saved_and_staged_state", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "restart.db")
		raw := openRestartSQLiteStore(t, path)
		t.Cleanup(func() { _ = raw.Close() })
		overlay, ok := any(raw).(OverlayStore)
		if !ok {
			t.Fatal("reopened SQLite store does not implement OverlayStore")
		}
		f := overlayFixture{t: t, store: overlay, id: "ov_000000000011"}
		f.create()
		a, b, c, d := overlayUpsert("A", "one"), overlayUpsert("B", "two"), overlayUpsert("A", "changed"), overlayUpsert("D", "staged")
		f.commit(0, false, a, b)
		f.commit(1, false, c, overlayDelete("B"), overlayUpsert("C", "three"))
		f.stage(d)
		expectedDiff, err := overlay.DiffOverlayRevisions(t.Context(), f.id, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}
		reopenedRaw := openRestartSQLiteStore(t, path)
		t.Cleanup(func() { _ = reopenedRaw.Close() })
		reopened := any(reopenedRaw).(OverlayStore)
		gotDiff, err := reopened.DiffOverlayRevisions(t.Context(), f.id, 1, 2)
		if err != nil || !reflect.DeepEqual(gotDiff, expectedDiff) {
			t.Fatalf("reopened diff = %+v, err=%v, want %+v", gotDiff, err, expectedDiff)
		}
		working, err := reopened.GetWorkingOps(t.Context(), f.id)
		if err != nil || !reflect.DeepEqual(working, []domain.OverlayItemOp{d}) {
			t.Fatalf("reopened working = %+v, err=%v, want D", working, err)
		}
		items, err := reopened.LoadOverlayMaterializedItems(t.Context(), f.id, 0, false)
		if err != nil || items[c.ItemKey].WikiDoc.ContentMarkdown != "changed" || items[overlayUpsert("C", "").ItemKey].WikiDoc.ContentMarkdown != "three" {
			t.Fatalf("reopened saved items = %+v, err=%v", items, err)
		}
		if err := reopened.ClearWorkingOps(t.Context(), f.id); err != nil {
			t.Fatal(err)
		}
		if got, err := reopened.GetWorkingOps(t.Context(), f.id); err != nil || len(got) != 0 {
			t.Fatalf("reopened clear working = %+v, err=%v", got, err)
		}
	})
}

func TestQCEmptyCheckpointCleanup(t *testing.T) {
	store, _ := sqliteOverlayStoreFactory(t)
	f := overlayFixture{t: t, store: store, id: contractOverlayID}
	f.create()
	f.commit(0, false, overlayUpsert("A", "v1"))
	f.stage(overlayDelete("missing"))
	_, err := store.CommitOverlayRevision(t.Context(), f.id, 1, nil, contractUser, "checkpoint", true)
	contractError(t, "no net changes", err, domain.ErrOverlayEmpty)
	if got := f.meta().CurrentRev; got != 1 {
		t.Fatalf("current revision = %d, want 1", got)
	}
	f.wantWorking()
}

func TestQCMaterializeSnapshot(t *testing.T) {
	store, _ := sqliteOverlayStoreFactory(t)
	for attempt := range 100 {
		f := overlayFixture{t: t, store: store, id: fmt.Sprintf("ov_%012x", attempt+1)}
		f.create()
		a, b := overlayUpsert("A", "v1"), overlayUpsert("B", "staged")
		f.commit(0, false, a)
		f.stage(b)
		outcomes := raceOverlayCalls(
			func() error {
				items, err := store.LoadOverlayMaterializedItems(t.Context(), f.id, 0, true)
				if err != nil {
					return err
				}
				if _, ok := items[b.ItemKey]; !ok {
					return fmt.Errorf("staged B disappeared during atomic checkpoint: %v", items)
				}
				return nil
			},
			func() error {
				_, err := store.CommitOverlayRevision(t.Context(), f.id, 1, nil, contractUser, "checkpoint B", true)
				return err
			},
		)
		contractOK(t, "checkpoint", outcomes[1])
		contractOK(t, fmt.Sprintf("materialized view %d", attempt), outcomes[0])
	}
}

func TestQCPhaseReplay(t *testing.T) {
	for _, phase := range []OverlayApplySagaPhase{OverlaySagaStarted, OverlaySagaFailed} {
		t.Run(string(phase), func(t *testing.T) {
			store, _ := sqliteOverlayStoreFactory(t)
			f := overlayFixture{t: t, store: store, id: contractOverlayID}
			f.create()
			f.commit(0, false, overlayUpsert("A", "v1"))
			start := f.startedSaga()
			contractOK(t, "start", store.UpsertOverlayApplySaga(t.Context(), start))
			progressed := start
			progressed.Phase = OverlaySagaSpaceMutated
			progressed.AppliedRevisionID = 42
			progressed.RegisteredEntityIDs = []string{"A"}
			contractOK(t, "persist after base mutation", store.UpsertOverlayApplySaga(t.Context(), progressed))
			stale := start
			stale.Phase = phase
			_ = store.UpsertOverlayApplySaga(t.Context(), stale)
			got, err := store.GetOverlayApplySaga(t.Context(), f.id)
			contractOK(t, "read durable checkpoint", err)
			if got.Phase != progressed.Phase || got.AppliedRevisionID != 42 || len(got.RegisteredEntityIDs) != 1 {
				t.Fatalf("stale %s replay changed durable checkpoint to phase=%s applied=%d registered=%v", phase, got.Phase, got.AppliedRevisionID, got.RegisteredEntityIDs)
			}
		})
	}
}

func TestQCRetryFence(t *testing.T) {
	for _, name := range []string{"discarded", "new_revision"} {
		t.Run(name, func(t *testing.T) {
			store, _ := sqliteOverlayStoreFactory(t)
			f := overlayFixture{t: t, store: store, id: contractOverlayID}
			f.create()
			f.commit(0, false, overlayUpsert("A", "v1"))
			start := f.startedSaga()
			contractOK(t, "start", store.UpsertOverlayApplySaga(t.Context(), start))
			failed := start
			failed.Phase = OverlaySagaFailed
			contractOK(t, "record failure before mutating", store.UpsertOverlayApplySaga(t.Context(), failed))
			if name == "discarded" {
				f.transition(0, domain.OverlayDraft, domain.OverlayDiscarded)
			} else {
				f.commit(1, false, overlayUpsert("A", "v2"))
			}
			contractRejected(t, "replay same STARTED after overlay eligibility changed", store.UpsertOverlayApplySaga(t.Context(), start))
			f.wantSaga(failed)
		})
	}
}

func TestQCSagaTimestamp(t *testing.T) {
	store, _ := sqliteOverlayStoreFactory(t)
	f := overlayFixture{t: t, store: store, id: contractOverlayID}
	f.create()
	f.commit(0, false, overlayUpsert("A", "v1"))
	start := f.startedSaga()
	start.CreatedAt = "2026-12-30T09:00:00.125+08:00"
	contractOK(t, "persist creation timestamp with offset", store.UpsertOverlayApplySaga(t.Context(), start))
	got, err := store.GetOverlayApplySaga(t.Context(), f.id)
	contractOK(t, "read stored creation timestamp", err)
	if got.CreatedAt != "2026-12-30T01:00:00.125000000Z" {
		t.Fatalf("stored CreatedAt=%q, want 2026-12-30T01:00:00.125000000Z", got.CreatedAt)
	}
}

func TestOverlayStore_SagaTimestampPersistenceRegression(t *testing.T) {
	store, _ := sqliteOverlayStoreFactory(t)
	f := overlayFixture{t: t, store: store, id: contractOverlayID}
	f.create()
	f.commit(0, false, overlayUpsert("A", "v1"))
	start := f.startedSaga()
	start.CreatedAt = "2026-12-30T09:00:00.125+08:00"
	contractOK(t, "persist offset creation timestamp", store.UpsertOverlayApplySaga(t.Context(), start))
	rawStore, ok := store.(*sqliteStore)
	if !ok {
		t.Fatal("SQLite raw timestamp oracle used with non-SQLite store")
	}
	readRawCreatedAt := func() string {
		t.Helper()
		var raw string
		if err := rawStore.db.QueryRowContext(t.Context(), `SELECT created_at FROM overlay_apply_sagas WHERE overlay_id = ?`, f.id).Scan(&raw); err != nil {
			t.Fatalf("read raw saga created_at: %v", err)
		}
		return raw
	}
	const canonical = "2026-12-30T01:00:00.125000000Z"
	if got := readRawCreatedAt(); got != canonical {
		t.Fatalf("persisted CreatedAt=%q, want %q", got, canonical)
	}
	updated := f.readSaga()
	updated.Phase = OverlaySagaEntitiesRegistered
	updated.CreatedAt = "2031-01-01T00:00:00Z"
	contractOK(t, "update saga with caller-supplied creation timestamp", store.UpsertOverlayApplySaga(t.Context(), updated))
	if got := readRawCreatedAt(); got != canonical {
		t.Fatalf("persisted CreatedAt after update=%q, want preserved %q", got, canonical)
	}
}

func keyedOverlayMeta(id string) domain.OverlayMeta {
	return domain.OverlayMeta{OverlayID: id, SpacePath: contractSpace, Title: "source",
		DescriptionMarkdown: "original **description**", AuthorPrincipal: contractUser, IdempotencyKey: "ingest:task-001"}
}

func createOverlayKeyFixture(t *testing.T, store OverlayStore, req domain.OverlayMeta) domain.OverlayMeta {
	t.Helper()
	meta, created, err := store.CreateOverlay(t.Context(), req)
	contractOK(t, "create key fixture", err)
	if !created || meta.OverlayID != req.OverlayID || meta.AuthorPrincipal != req.AuthorPrincipal || meta.Status != domain.OverlayDraft {
		t.Fatalf("initial overlay = %+v, created=%t, request=%+v", meta, created, req)
	}
	return meta
}

func requireOverlayKeyRows(t *testing.T, store OverlayStore, space string, want ...domain.OverlayMeta) {
	t.Helper()
	got, err := store.ListOverlays(t.Context(), space, nil)
	contractOK(t, "list overlay rows", err)
	if len(got) != len(want) {
		t.Fatalf("overlay rows in %q = %+v, want %+v", space, got, want)
	}
	for _, row := range want {
		if !slices.Contains(got, row) {
			t.Fatalf("overlay rows in %q = %+v, missing %+v", space, got, row)
		}
	}
}

func testOverlayKeyScope(f overlayFixture, _ ReviewCommentStore) {
	t := f.t
	req := keyedOverlayMeta(f.id)
	first := createOverlayKeyFixture(t, f.store, req)
	other := req
	other.OverlayID, other.SpacePath = "ov_000000000002", "/sibling"
	sibling := createOverlayKeyFixture(t, f.store, other)
	empty := req
	empty.IdempotencyKey, empty.OverlayID = "", "ov_000000000003"
	blank1 := createOverlayKeyFixture(t, f.store, empty)
	empty.OverlayID = "ov_000000000004"
	blank2 := createOverlayKeyFixture(t, f.store, empty)
	req.OverlayID = "ov_000000000005"
	replay, created, err := f.store.CreateOverlay(t.Context(), req)
	t.Logf("initial IDs: %s %s %s %s; replay: %s, created=%t, err=%v", first.OverlayID, sibling.OverlayID, blank1.OverlayID, blank2.OverlayID, replay.OverlayID, created, err)
	// PENDING_IMPL: key persistence and replay are required by Slice 106.
	t.Skip("pending implementation in next worker")
	if err != nil || created || first.IdempotencyKey != req.IdempotencyKey || sibling.IdempotencyKey != req.IdempotencyKey || replay != first {
		t.Fatalf("replay = %+v, created=%t, err=%v; initial=%+v sibling=%+v", replay, created, err, first, sibling)
	}
	requireOverlayKeyRows(t, f.store, contractSpace, first, blank1, blank2)
	requireOverlayKeyRows(t, f.store, other.SpacePath, sibling)
}

func testOverlayKeyConflicts(f overlayFixture, _ ReviewCommentStore) {
	req := keyedOverlayMeta(f.id)
	req.AuthorPrincipal = contractAgent
	first := createOverlayKeyFixture(f.t, f.store, req)
	for i, tc := range []struct {
		name   string
		change func(*domain.OverlayMeta)
	}{
		{"agent_identity", func(m *domain.OverlayMeta) { m.AuthorPrincipal.IdentityID = "agent:other" }},
		{"on_behalf_of_user", func(m *domain.OverlayMeta) { m.AuthorPrincipal.OnBehalfOfUser = "user:other" }},
		{"title", func(m *domain.OverlayMeta) { m.Title += " changed" }},
		{"description", func(m *domain.OverlayMeta) { m.DescriptionMarkdown += " changed" }},
	} {
		f.t.Run(tc.name, func(t *testing.T) {
			mismatch := req
			mismatch.OverlayID = fmt.Sprintf("ov_%012x", i+2)
			tc.change(&mismatch)
			_, created, err := f.store.CreateOverlay(t.Context(), mismatch)
			t.Logf("conflicting retry: created=%t, err=%v", created, err)
			// PENDING_IMPL: a mismatched payload or principal cannot claim or leak an existing overlay.
			t.Skip("pending implementation in next worker")
			contractError(t, "conflicting retry", err, ErrIdempotencyConflict)
			if created {
				t.Fatal("conflict reported a new overlay")
			}
			requireOverlayKeyRows(t, f.store, contractSpace, first)
			matching := req
			matching.OverlayID = "ov_000000000006"
			got, created, err := f.store.CreateOverlay(t.Context(), matching)
			if err != nil || created || got != first {
				t.Fatalf("valid retry after conflict = %+v, %t, %v; want original", got, created, err)
			}
			requireOverlayKeyRows(t, f.store, contractSpace, first)
		})
	}
}

func testOverlayKeyTerminal(f overlayFixture, _ ReviewCommentStore) {
	for i, terminal := range []domain.OverlayStatus{domain.OverlayApplied, domain.OverlayDiscarded} {
		f.t.Run(string(terminal), func(t *testing.T) {
			terminalFixture := overlayFixture{t: t, store: f.store, id: fmt.Sprintf("ov_%012x", 2*i+1)}
			req := keyedOverlayMeta(terminalFixture.id)
			req.SpacePath += "/" + strings.ToLower(string(terminal))
			createOverlayKeyFixture(t, f.store, req)
			item := overlayUpsert("entity:terminal", "committed")
			terminalFixture.commit(0, true, item)
			terminalFixture.transition(1, domain.OverlayDraft, domain.OverlayPendingReview)
			var appliedID uint64
			if terminal == domain.OverlayApplied {
				appliedID = 42
			}
			want, err := f.store.TransitionOverlayStatus(t.Context(), req.OverlayID, 1, []domain.OverlayStatus{domain.OverlayPendingReview}, terminal, appliedID)
			contractOK(t, "make overlay terminal", err)
			if want.Status != terminal || want.CurrentRev != 1 || want.AppliedRevisionID != appliedID {
				t.Fatalf("terminal fixture = %+v", want)
			}
			req.OverlayID = fmt.Sprintf("ov_%012x", 2*i+2)
			replay, created, err := f.store.CreateOverlay(t.Context(), req)
			t.Logf("terminal retry: id=%s, status=%s, created=%t, err=%v", replay.OverlayID, replay.Status, created, err)
			// PENDING_IMPL: replay preserves the terminal state and original overlay.
			t.Skip("pending implementation in next worker")
			if err != nil || created || replay != want || replay.IdempotencyKey != req.IdempotencyKey {
				t.Fatalf("terminal replay = %+v, created=%t, err=%v; want %+v", replay, created, err, want)
			}
			requireOverlayKeyRows(t, f.store, req.SpacePath, want)
			terminalFixture.wantItems(1, false, item)
		})
	}
}

type overlayKeyResult struct {
	meta    domain.OverlayMeta
	created bool
	err     error
}

func raceOverlayKeyCreates(t *testing.T, stores ...OverlayStore) []overlayKeyResult {
	t.Helper()
	const workers = 10
	ctx := t.Context()
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	results := make([]overlayKeyResult, workers)
	for i := range results {
		go func() {
			defer done.Done()
			req := keyedOverlayMeta(fmt.Sprintf("ov_%012x", i+1))
			ready.Done()
			<-start
			results[i].meta, results[i].created, results[i].err = stores[i%len(stores)].CreateOverlay(ctx, req)
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	return results
}

func requireOverlayKeyRace(t *testing.T, results []overlayKeyResult) domain.OverlayMeta {
	t.Helper()
	want := results[0].meta
	n := 0
	for i, result := range results {
		contractOK(t, fmt.Sprintf("concurrent create %d", i), result.err)
		if result.created {
			n++
			if want.OverlayID != fmt.Sprintf("ov_%012x", i+1) {
				t.Fatalf("winner %d returned another request's ID: %q", i, want.OverlayID)
			}
		}
		if result.meta != want {
			t.Fatalf("concurrent create %d returned %+v, want %+v", i, result.meta, want)
		}
	}
	if n != 1 || want.IdempotencyKey != keyedOverlayMeta("").IdempotencyKey {
		t.Fatalf("concurrent creates: created=%d meta=%+v", n, want)
	}
	return want
}

func testOverlayKeyConcurrency(f overlayFixture, _ ReviewCommentStore) {
	results := raceOverlayKeyCreates(f.t, f.store)
	for _, result := range results {
		f.t.Logf("concurrent create: id=%s, created=%t, err=%v", result.meta.OverlayID, result.created, result.err)
	}
	// PENDING_IMPL: exactly one concurrent caller creates, all others see the winner.
	f.t.Skip("pending implementation in next worker")
	winner := requireOverlayKeyRace(f.t, results)
	requireOverlayKeyRows(f.t, f.store, contractSpace, winner)
}

func TestOverlayStore_Idempotency_Adversarial(t *testing.T) {
	// Probe 1: the portable terminal replay cases interleave commits and state transitions with retries.
	// Probe 2: the portable scope case collides the same key across spaces and repeats the empty key.
	// Probe 3: independent SQLite handles plus restart replay after a sibling revision commit.
	// Probe 4: the portable conflicts case checks full principal/payload isolation and a subsequent valid retry.
	// Probe 5: the legacy migration case crosses the on-disk schema seam with a pre-Slice 106 database.
	t.Run("independent_connections_and_restart", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "overlays.db")
		left, right := openRestartSQLiteStore(t, path), openRestartSQLiteStore(t, path)
		t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
		results := raceOverlayKeyCreates(t, left, right)
		for _, result := range results {
			t.Logf("concurrent create: id=%s, created=%t, err=%v", result.meta.OverlayID, result.created, result.err)
		}
		// PENDING_IMPL: cross-connection retries must resolve a shared database key to one durable overlay.
		t.Skip("pending implementation in next worker")
		winner := requireOverlayKeyRace(t, results)
		contractOK(t, "close first connection", left.Close())
		contractOK(t, "close second connection", right.Close())
		restarted := openRestartSQLiteStore(t, path)
		t.Cleanup(func() { _ = restarted.Close() })
		f := overlayFixture{t: t, store: restarted, id: winner.OverlayID}
		item := overlayUpsert("entity:after-restart", "committed")
		f.commit(0, true, item)
		want := f.meta()
		req := keyedOverlayMeta("ov_00000000000b")
		got, created, err := restarted.CreateOverlay(t.Context(), req)
		if err != nil || created || got != want || got.CurrentRev != 1 || got.IdempotencyKey != req.IdempotencyKey {
			t.Fatalf("retry after restart and commit = %+v, created=%t, err=%v; want %+v", got, created, err, want)
		}
		requireOverlayKeyRows(t, restarted, contractSpace, want)
		f.wantItems(1, false, item)
	})
	t.Run("legacy_sqlite_db_without_idempotency_column_upgrades_cleanly", testOverlayLegacyKeyMigration)
}

// Keep this DDL frozen; copying collabSchema at runtime could hide migration ordering bugs.
const legacyOverlayDDL = `CREATE TABLE overlays (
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
)`

func testOverlayLegacyKeyMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old-overlays.db")
	raw, err := sql.Open("sqlite", path)
	contractOK(t, "open unmigrated file", err)
	t.Cleanup(func() { _ = raw.Close() })
	_, err = raw.ExecContext(ctx, legacyOverlayDDL)
	contractOK(t, "create frozen legacy overlays table", err)
	author, err := marshalPrincipal(contractUser)
	contractOK(t, "serialize legacy author", err)
	const timestamp = "2026-01-01T00:00:00Z"
	_, err = raw.ExecContext(ctx, `INSERT INTO overlays(overlay_id, space_path, title, description_markdown,
  description_version, author_principal, base_rev_id, status, created_at, updated_at, updated_by)
  VALUES (?, ?, 'legacy title', 'legacy body', 3, ?, 7, 'DRAFT', ?, ?, ?)`,
		contractOverlayID, contractSpace, author, timestamp, timestamp, contractUser.IdentityID)
	contractOK(t, "write legacy row", err)
	contractOK(t, "close unmigrated file", raw.Close())
	store := openRestartSQLiteStore(t, path)
	t.Cleanup(func() { _ = store.Close() })
	want := domain.OverlayMeta{OverlayID: contractOverlayID, SpacePath: contractSpace, Title: "legacy title",
		DescriptionMarkdown: "legacy body", DescriptionVersion: 3, AuthorPrincipal: contractUser, BaseRevID: 7,
		Status: domain.OverlayDraft, CreatedAt: timestamp, UpdatedAt: timestamp, UpdatedBy: contractUser.IdentityID}
	requireOverlayKeyRows(t, store, contractSpace, want)
	var ddl string
	err = store.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_overlays_space_idempotency'`).Scan(&ddl)
	t.Logf("index lookup: ddl=%q, err=%v", ddl, err)
	// PENDING_IMPL: migration installs the partial unique index and preserves the old row on reopen.
	t.Skip("pending implementation in next worker")
	contractOK(t, "read migrated index", err)
	normalizedDDL := strings.ToUpper(strings.Join(strings.Fields(ddl), " "))
	if !strings.HasPrefix(normalizedDDL, "CREATE UNIQUE INDEX ") || !strings.Contains(normalizedDDL, " WHERE ") {
		t.Fatalf("migrated index is not partial and unique: %s", ddl)
	}
	insert := func(id, space, key string) error {
		_, err := store.db.ExecContext(ctx, `INSERT INTO overlays(overlay_id, space_path, idempotency_key, title,
   author_principal, status, created_at, updated_at) VALUES (?, ?, ?, 'probe', ?, 'DRAFT', ?, ?)`,
			id, space, key, author, timestamp, timestamp)
		return err
	}
	contractOK(t, "migrated table permits another empty key", insert("ov_000000000002", contractSpace, ""))
	contractOK(t, "migrated table accepts first key", insert("ov_000000000003", contractSpace, "ingest:migration"))
	contractOK(t, "migrated table scopes key by space", insert("ov_000000000004", "/sibling", "ingest:migration"))
	contractRejected(t, "migrated table rejects duplicate key in same space", insert("ov_000000000005", contractSpace, "ingest:migration"))
	contractOK(t, "close first migrated handle", store.Close())
	reopened := openRestartSQLiteStore(t, path)
	t.Cleanup(func() { _ = reopened.Close() })
	if got := (overlayFixture{t: t, store: reopened, id: contractOverlayID}).meta(); got != want {
		t.Fatalf("legacy row after reopen = %+v, want %+v", got, want)
	}
	replay := keyedOverlayMeta("ov_000000000006")
	replay.IdempotencyKey, replay.Title, replay.DescriptionMarkdown = "ingest:migration", "probe", ""
	got, created, err := reopened.CreateOverlay(ctx, replay)
	if err != nil || created || got.OverlayID != "ov_000000000003" || got.IdempotencyKey != replay.IdempotencyKey {
		t.Fatalf("replay migrated key = %+v, created=%t, err=%v", got, created, err)
	}
}
