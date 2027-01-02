package collab

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/protocol"
	modernc "modernc.org/sqlite"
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
		{"multi_item_batch_and_incremental_delta_size", func(f overlayFixture, _ ReviewCommentStore) { testOverlayBatch(f, nil) }},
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
const contractBatchSize = 2
const contractCheckpointRounds = 4

var contractUser = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:contract"}
var contractAgent = protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:reviewer", OnBehalfOfUser: "user:contract"}

type overlayFixture struct {
	t     *testing.T
	store OverlayStore
	id    string
}

func contractOK(tb testing.TB, action string, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatalf("%s: %v", action, err)
	}
}

func contractError(tb testing.TB, action string, got, want error) {
	tb.Helper()
	if !errors.Is(got, want) {
		tb.Fatalf("%s: error = %v, want %v", action, got, want)
	}
}

func contractRejected(tb testing.TB, action string, err error) {
	tb.Helper()
	if err == nil {
		tb.Fatalf("%s: unexpectedly succeeded", action)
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
	assertOverlayItems(f.t, f.store, f.id, rev, working, want...)
}

func assertOverlayItems(tb testing.TB, store OverlayStore, overlayID string, rev uint64, working bool, want ...domain.OverlayItemOp) {
	tb.Helper()
	got, err := store.LoadOverlayMaterializedItems(tb.Context(), overlayID, rev, working)
	contractOK(tb, "load materialized items", err)
	assertOverlayItemMap(tb, got, rev, working, want...)
}

func assertOverlayItemMap(tb testing.TB, got map[string]domain.OverlayItem, rev uint64, working bool, want ...domain.OverlayItemOp) {
	tb.Helper()
	if len(got) != len(want) {
		tb.Fatalf("revision %d includeWorking=%t: got %d keys, want %d", rev, working, len(got), len(want))
	}
	for _, op := range want {
		if item, ok := got[op.ItemKey]; !ok || !reflect.DeepEqual(item, *op.Item) {
			tb.Fatalf("revision %d includeWorking=%t: key %q = %+v, want %+v", rev, working, op.ItemKey, item.WikiDoc, op.Item.WikiDoc)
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
	runOverlayBatchScenario(f.t, f.store, f.id, contractBatchSize, wantRows)
}

func runOverlayBatchScenario(tb testing.TB, store OverlayStore, overlayID string, size int, wantRows func(rev uint64, count int)) {
	tb.Helper()
	ctx := tb.Context()
	_, created, err := store.CreateOverlay(ctx, domain.OverlayMeta{OverlayID: overlayID, SpacePath: contractSpace, Title: "contract", AuthorPrincipal: contractUser})
	if err == nil && !created {
		tb.Fatal("empty key did not create a new overlay")
	}
	contractOK(tb, "create overlay", err)

	ops := make([]domain.OverlayItemOp, size)
	for i := range ops {
		ops[i] = overlayUpsert(fmt.Sprintf("wiki-%04d", i), fmt.Sprintf("entry %d", i))
	}
	rev1, err := store.CommitOverlayRevision(ctx, overlayID, 0, ops, contractUser, "contract commit", false)
	contractOK(tb, "commit overlay", err)
	if rev1.Rev != 1 || rev1.ParentRev != 0 {
		tb.Fatalf("committed revision = %+v, want rev=1 parent=0", rev1)
	}
	if rev1.ItemCount != size {
		tb.Fatalf("v1 item count = %d, want %d", rev1.ItemCount, size)
	}
	assertOverlayItems(tb, store, overlayID, 1, false, ops...)
	if wantRows != nil {
		wantRows(1, size)
	}

	first, last := overlayUpsert("wiki-0000", "first edit"), overlayUpsert("wiki-0000", "last edit")
	rev2, err := store.CommitOverlayRevision(ctx, overlayID, 1, []domain.OverlayItemOp{first, last}, contractUser, "contract commit", false)
	contractOK(tb, "commit overlay", err)
	if rev2.Rev != 2 || rev2.ParentRev != 1 || rev2.ItemCount != 1 {
		tb.Fatalf("v2 revision = %+v, want rev=2 parent=1 itemCount=1", rev2)
	}
	if wantRows != nil {
		wantRows(1, size)
		wantRows(2, 1)
	}
	assertOverlayItems(tb, store, overlayID, 1, false, ops...)
	latest := slices.Clone(ops)
	latest[0] = last
	assertOverlayItems(tb, store, overlayID, 0, false, latest...)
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
	if st, ok := f.store.(*sqliteStore); ok && st.dialect == pgutil.DialectSQLite {
		testOverlayMaterializeSnapshotGate(f.t)
		return
	}
	runOverlayMaterializeSnapshotRounds(f.t, f.store, contractCheckpointRounds)
}

func runOverlayMaterializeSnapshotRounds(tb testing.TB, store OverlayStore, rounds int) {
	tb.Helper()
	ctx := tb.Context()
	a, b := overlayUpsert("A", "v1"), overlayUpsert("B", "staged")
	for attempt := range rounds {
		overlayID := fmt.Sprintf("ov_%012x", attempt+1)
		_, created, err := store.CreateOverlay(ctx, domain.OverlayMeta{OverlayID: overlayID, SpacePath: contractSpace, Title: "contract", AuthorPrincipal: contractUser})
		if err == nil && !created {
			tb.Fatal("empty key did not create a new overlay")
		}
		contractOK(tb, "create overlay", err)
		rev, err := store.CommitOverlayRevision(ctx, overlayID, 0, []domain.OverlayItemOp{a}, contractUser, "contract commit", false)
		contractOK(tb, "commit overlay", err)
		if rev.Rev != 1 || rev.ParentRev != 0 || rev.ItemCount != 1 {
			tb.Fatalf("checkpoint fixture revision = %+v, want rev=1 parent=0 itemCount=1", rev)
		}
		contractOK(tb, "stage working ops", store.StageWorkingOps(ctx, overlayID, []domain.OverlayItemOp{b}, contractUser.IdentityID))
		outcomes := raceOverlayCalls(
			func() error {
				items, err := store.LoadOverlayMaterializedItems(ctx, overlayID, 0, true)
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
				_, err := store.CommitOverlayRevision(ctx, overlayID, 1, nil, contractUser, "checkpoint B", true)
				return err
			},
		)
		contractOK(tb, "checkpoint", outcomes[1])
		contractOK(tb, fmt.Sprintf("materialized view %d", attempt), outcomes[0])
		working, err := store.GetWorkingOps(ctx, overlayID)
		contractOK(tb, "read working ops", err)
		if len(working) != 0 {
			tb.Fatalf("working ops after checkpoint = %+v, want empty", working)
		}
		assertOverlayItems(tb, store, overlayID, 2, false, a, b)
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

func overlayRevisionItemCount(tb testing.TB, store OverlayStore, overlayID string, rev uint64) int {
	tb.Helper()
	sqlite, ok := store.(*sqliteStore)
	if !ok {
		tb.Fatal("SQLite-only row oracle used with non-SQLite store")
	}
	var count int
	if err := sqlite.db.QueryRowContext(tb.Context(), `SELECT COUNT(*) FROM overlay_revision_items WHERE overlay_id = ? AND rev = ?`, overlayID, rev).Scan(&count); err != nil {
		tb.Fatalf("count revision rows: %v", err)
	}
	return count
}

func TestOverlayStore_Contract(t *testing.T) {
	RunOverlayStoreContractSuite(t, reusableSQLiteOverlayStoreFactory(t))
}

// BenchmarkOverlayStore_Batch1000 preserves the 1,000-item SQLite batch,
// physical-row, and incremental-delta scale check on demand via:
//
//	go test -bench=BenchmarkOverlayStore_Batch1000 ./internal/collab
func BenchmarkOverlayStore_Batch1000(b *testing.B) {
	b.ReportAllocs()
	root := b.TempDir()
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		dir := filepath.Join(root, fmt.Sprintf("batch-%d", i))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			b.Fatal(err)
		}
		store, err := OpenSQLiteStore(context.Background(), filepath.Join(dir, "overlay-batch.db"))
		if err != nil {
			b.Fatal(err)
		}
		overlay, ok := store.(OverlayStore)
		if !ok {
			_ = store.Close()
			b.Fatal("SQLite store does not implement OverlayStore")
		}
		overlayID := fmt.Sprintf("ov_%012x", i+1)
		b.StartTimer()
		runOverlayBatchScenario(b, overlay, overlayID, 1000, func(rev uint64, want int) {
			if got := overlayRevisionItemCount(b, overlay, overlayID, rev); got != want {
				b.Fatalf("revision %d physical rows = %d, want %d", rev, got, want)
			}
		})
		b.StopTimer()
		if err := store.Close(); err != nil {
			b.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// BenchmarkOverlayStore_MaterializeSnapshot100Rounds preserves the 100-round
// concurrent checkpoint/materialization snapshot stress check on demand via:
//
//	go test -bench=BenchmarkOverlayStore_MaterializeSnapshot100Rounds ./internal/collab
func BenchmarkOverlayStore_MaterializeSnapshot100Rounds(b *testing.B) {
	b.ReportAllocs()
	root := b.TempDir()
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		dir := filepath.Join(root, fmt.Sprintf("materialize-%d", i))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			b.Fatal(err)
		}
		store, err := OpenSQLiteStore(context.Background(), filepath.Join(dir, "overlay-materialize.db"))
		if err != nil {
			b.Fatal(err)
		}
		overlay, ok := store.(OverlayStore)
		if !ok {
			_ = store.Close()
			b.Fatal("SQLite store does not implement OverlayStore")
		}
		b.StartTimer()
		runOverlayMaterializeSnapshotRounds(b, overlay, 100)
		b.StopTimer()
		if err := store.Close(); err != nil {
			b.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

func sqliteOverlayStoreFactory(t *testing.T) (OverlayStore, ReviewCommentStore) {
	t.Helper()
	return openOverlaySQLiteStoreFactory(t, filepath.Join(t.TempDir(), "overlay-contract.db"))
}

func reusableSQLiteOverlayStoreFactory(t *testing.T) func(*testing.T) (OverlayStore, ReviewCommentStore) {
	t.Helper()
	store, comments := openOverlaySQLiteStoreFactory(t, ":memory:")
	raw, ok := store.(*sqliteStore)
	if !ok {
		t.Fatal("SQLite overlay store has unexpected concrete type")
	}
	rows, err := raw.db.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list contract tables: %v", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close contract table rows: %v", err)
		}
	}()
	var deletes []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan contract table: %v", err)
		}
		deletes = append(deletes, `DELETE FROM "`+strings.ReplaceAll(name, `"`, `""`)+`"`)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate contract tables: %v", err)
	}
	return func(tb *testing.T) (OverlayStore, ReviewCommentStore) {
		tb.Helper()
		tx, err := raw.db.BeginTx(tb.Context(), nil)
		if err != nil {
			tb.Fatalf("begin contract store reset: %v", err)
		}
		for _, stmt := range deletes {
			if _, err := tx.ExecContext(tb.Context(), stmt); err != nil {
				_ = tx.Rollback()
				tb.Fatalf("reset contract store: %v", err)
			}
		}
		if err := tx.Commit(); err != nil {
			tb.Fatalf("commit contract store reset: %v", err)
		}
		return store, comments
	}
}

func openOverlaySQLiteStoreFactory(t *testing.T, target string) (OverlayStore, ReviewCommentStore) {
	t.Helper()
	store, err := OpenSQLiteStore(context.Background(), target)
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

// testOverlayMaterializeSnapshotGate forces a checkpoint between the preview's
// metadata read and its working-items query. The preview runs inside a plain
// BEGIN read snapshot on the gated handle while an independent writer handle
// checkpoints staged B to rev 2 on the same WAL database.
func testOverlayMaterializeSnapshotGate(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "snapshot-gate.db")
	writerStore, err := OpenSQLiteStore(ctx, dbPath)
	contractOK(t, "open snapshot writer store", err)
	t.Cleanup(func() { _ = writerStore.Close() })
	writer := writerStore.(OverlayStore)

	reached, release := make(chan struct{}), make(chan struct{})
	var gateOnce sync.Once
	reader := openGatedSQLiteStore(t, dbPath, &gatedSQLiteHooks{
		BeforeQuery: func(query string) {
			if strings.Contains(query, "FROM overlay_working_items") {
				gateOnce.Do(func() {
					close(reached)
					<-release
				})
			}
		},
	})

	overlayID := "ov_0000000000a1"
	a, b := overlayUpsert("A", "v1"), overlayUpsert("B", "staged")
	_, created, err := writer.CreateOverlay(ctx, domain.OverlayMeta{
		OverlayID: overlayID, SpacePath: contractSpace, Title: "snapshot gate", AuthorPrincipal: contractUser,
	})
	contractOK(t, "create snapshot overlay", err)
	if !created {
		t.Fatal("snapshot overlay create did not insert a new row")
	}
	seed, err := writer.CommitOverlayRevision(ctx, overlayID, 0, []domain.OverlayItemOp{a}, contractUser, "seed A", false)
	contractOK(t, "seed rev 1 with A", err)
	if seed.Rev != 1 || seed.ParentRev != 0 || seed.ItemCount != 1 {
		t.Fatalf("seed revision = %+v, want rev=1 parent=0 itemCount=1", seed)
	}
	contractOK(t, "stage B in working buffer", writer.StageWorkingOps(ctx, overlayID, []domain.OverlayItemOp{b}, contractUser.IdentityID))

	type previewResult struct {
		items map[string]domain.OverlayItem
		err   error
	}
	previewDone := make(chan previewResult, 1)
	go func() {
		items, err := reader.LoadOverlayMaterializedItems(ctx, overlayID, 0, true)
		previewDone <- previewResult{items: items, err: err}
	}()

	<-reached
	checkpoint, err := writer.CommitOverlayRevision(ctx, overlayID, 1, nil, contractUser, "checkpoint B", true)
	contractOK(t, "checkpoint B to rev 2 while preview is paused", err)
	if checkpoint.Rev != 2 || checkpoint.ParentRev != 1 {
		t.Fatalf("checkpoint revision = %+v, want rev=2 parent=1", checkpoint)
	}
	working, err := writer.GetWorkingOps(ctx, overlayID)
	contractOK(t, "read working ops after checkpoint", err)
	if len(working) != 0 {
		t.Fatalf("working ops after checkpoint = %+v, want empty", working)
	}
	close(release)

	preview := <-previewDone
	contractOK(t, "preview materialization across checkpoint", preview.err)
	assertOverlayItemMap(t, preview.items, 1, true, a, b)
	assertOverlayItems(t, writer, overlayID, 2, false, a, b)
}

// runOverlayKeyCreateInFlightGate forces a second database handle into
// CreateOverlay's transaction boundary while the first handle's create is
// still uncommitted, then asserts idempotent convergence on one physical row.
func runOverlayKeyCreateInFlightGate(t *testing.T, dbPath string) (domain.OverlayMeta, *sqliteStore, *sqliteStore) {
	t.Helper()
	ctx := t.Context()
	insertReached, releaseInsert, rightAtBegin := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var insertOnce, beginOnce sync.Once
	left := openGatedSQLiteStore(t, dbPath, &gatedSQLiteHooks{
		BeforeExec: func(query string) {
			if strings.Contains(query, "INSERT INTO overlays(") {
				insertOnce.Do(func() {
					close(insertReached)
					<-releaseInsert
				})
			}
		},
	})
	right := openGatedSQLiteStore(t, dbPath, &gatedSQLiteHooks{
		BeforeBegin: func() {
			beginOnce.Do(func() { close(rightAtBegin) })
		},
	})

	type keyOutcome struct {
		meta    domain.OverlayMeta
		created bool
		err     error
	}
	leftDone, rightDone := make(chan keyOutcome, 1), make(chan keyOutcome, 1)
	go func() {
		meta, created, err := left.CreateOverlay(ctx, keyedOverlayMeta("ov_0000000000a1"))
		leftDone <- keyOutcome{meta: meta, created: created, err: err}
	}()
	<-insertReached
	go func() {
		meta, created, err := right.CreateOverlay(ctx, keyedOverlayMeta("ov_0000000000a2"))
		rightDone <- keyOutcome{meta: meta, created: created, err: err}
	}()
	<-rightAtBegin
	close(releaseInsert)

	leftResult, rightResult := <-leftDone, <-rightDone
	contractOK(t, "in-flight first handle create", leftResult.err)
	contractOK(t, "in-flight second handle create", rightResult.err)
	if !leftResult.created || rightResult.created {
		t.Fatalf("in-flight creates: left.created=%t right.created=%t, want one winner on the first handle", leftResult.created, rightResult.created)
	}
	if leftResult.meta.OverlayID != "ov_0000000000a1" || rightResult.meta != leftResult.meta {
		t.Fatalf("in-flight creates returned (%+v, %+v), want identical winner metadata for ov_0000000000a1", leftResult.meta, rightResult.meta)
	}
	requireOverlayKeyRows(t, left, contractSpace, leftResult.meta)
	return leftResult.meta, left, right
}

// gatedSQLiteHooks lets tests pause a SQLite connection at exact SQL or
// transaction boundaries instead of relying on goroutine scheduling.
type gatedSQLiteHooks struct {
	BeforeBegin func()
	BeforeQuery func(query string)
	BeforeExec  func(query string)
	AfterCommit func()
	armed       atomic.Bool
}

type gatedSQLiteDriver struct {
	base  modernc.Driver
	hooks *gatedSQLiteHooks
}

func (d *gatedSQLiteDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &gatedSQLiteConn{Conn: conn, hooks: d.hooks}, nil
}

type gatedSQLiteConn struct {
	driver.Conn
	hooks *gatedSQLiteHooks
}

func (c *gatedSQLiteConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.hooks.armed.Load() && c.hooks.BeforeBegin != nil {
		c.hooks.BeforeBegin()
	}
	beginner, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, errors.New("gated sqlite: underlying connection does not support BeginTx")
	}
	tx, err := beginner.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &gatedSQLiteTx{Tx: tx, hooks: c.hooks}, nil
}

type gatedSQLiteTx struct {
	driver.Tx
	hooks *gatedSQLiteHooks
}

func (t *gatedSQLiteTx) Commit() error {
	err := t.Tx.Commit()
	if err == nil && t.hooks.armed.Load() && t.hooks.AfterCommit != nil {
		t.hooks.AfterCommit()
	}
	return err
}

func (c *gatedSQLiteConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.hooks.armed.Load() && c.hooks.BeforeQuery != nil {
		c.hooks.BeforeQuery(query)
	}
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, errors.New("gated sqlite: underlying connection does not support QueryContext")
	}
	return queryer.QueryContext(ctx, query, args)
}

func (c *gatedSQLiteConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.hooks.armed.Load() && c.hooks.BeforeExec != nil {
		c.hooks.BeforeExec(query)
	}
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, errors.New("gated sqlite: underlying connection does not support ExecContext")
	}
	return execer.ExecContext(ctx, query, args)
}

func (c *gatedSQLiteConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *gatedSQLiteConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *gatedSQLiteConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *gatedSQLiteConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

var gatedSQLiteDriverSeq atomic.Uint64

func openGatedSQLiteStore(tb testing.TB, dbPath string, hooks *gatedSQLiteHooks) *sqliteStore {
	tb.Helper()
	name := fmt.Sprintf("erya_gated_sqlite_%d", gatedSQLiteDriverSeq.Add(1))
	sql.Register(name, &gatedSQLiteDriver{hooks: hooks})
	db, err := sql.Open(name, sqliteCollabDSN(dbPath))
	if err != nil {
		tb.Fatalf("open gated sqlite store: %v", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(tb.Context()); err != nil {
		_ = db.Close()
		tb.Fatalf("ping gated sqlite store: %v", err)
	}
	if err := initCollabSchema(tb.Context(), db); err != nil {
		_ = db.Close()
		tb.Fatalf("init gated sqlite schema: %v", err)
	}
	hooks.armed.Store(true)
	store := &sqliteStore{
		db:                 db,
		deltaRingLimit:     DefaultDeltaRingLimit,
		receiptTTL:         DefaultReceiptTTL,
		receiptMaxPerDraft: DefaultReceiptMaxPerDraft,
	}
	tb.Cleanup(func() {
		if err := store.Close(); err != nil {
			tb.Errorf("close gated sqlite store: %v", err)
		}
	})
	return store
}

func TestOverlayStore_Adversarial(t *testing.T) {
	// Probe 1: RunOverlayStoreContractSuite cases interleave CAS, status, and saga operations.
	// Probe 2: batch and comment tests use canonical keys and isolated target tuples.
	// Probe 3: SQLite row counts and persisted readback are independent storage oracles.
	// Probe 4: rollback, clear, and failed CAS cases assert no partial history or buffer pollution.
	// Probe 5: the SQLite factory crosses the real on-disk persistence boundary.
	t.Run("portable_cases_via_exported_runner", func(t *testing.T) {
		RunOverlayStoreContractSuite(t, reusableSQLiteOverlayStoreFactory(t))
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
	testOverlayMaterializeSnapshotGate(t)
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
	const workers = 4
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
		winner, left, right := runOverlayKeyCreateInFlightGate(t, path)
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
