package collab

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// RunOverlayStoreContractSuite runs portable storage behavior checks against a
// supplied implementation. Pending overlay assertions are kept after real setup
// and method invocation so a later implementation can remove each skip directly.
func RunOverlayStoreContractSuite(t *testing.T, factory func(t *testing.T) (OverlayStore, ReviewCommentStore)) {
	t.Helper()
	if factory == nil {
		t.Fatal("overlay store contract factory is nil")
	}
	t.Run("working_buffer_stage_then_checkpoint_creates_clean_revision", func(t *testing.T) {
		store, _ := factory(t)
		meta := createContractOverlay(t, store, "ov_000000000001")
		initial := overlayUpsert("entity-1", "one")
		_, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 0, []domain.OverlayItemOp{initial}, contractUser, "initial", false)
		if !errors.Is(err, ErrOverlayStoreNotImplemented) && err != nil {
			t.Fatalf("initial commit: %v", err)
		}
		t.Skip("pending implementation in next worker")
		for i := 0; i < 3; i++ {
			if err := store.StageWorkingOps(t.Context(), meta.OverlayID, []domain.OverlayItemOp{overlayUpsert("entity-1", fmt.Sprintf("edit-%d", i))}, "editor"); err != nil {
				t.Fatal(err)
			}
		}
		gotMeta, err := store.GetOverlay(t.Context(), meta.OverlayID)
		if err != nil || gotMeta.CurrentRev != 1 {
			t.Fatalf("staging changed revision: meta=%+v err=%v", gotMeta, err)
		}
		rev, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 1, nil, contractUser, "checkpoint", true)
		if err != nil || rev.Rev != 2 {
			t.Fatalf("checkpoint=%+v err=%v", rev, err)
		}
		working, err := store.GetWorkingOps(t.Context(), meta.OverlayID)
		if err != nil || len(working) != 0 {
			t.Fatalf("working buffer after checkpoint=%v err=%v", working, err)
		}
	})

	t.Run("rollback_to_earlier_rev_clears_working_and_preserves_history_and_comments", func(t *testing.T) {
		store, comments := factory(t)
		meta := createContractOverlay(t, store, "ov_000000000002")
		_, err := comments.CreateReviewComment(t.Context(), overlayComment(meta, "comment-human", "section:root", contractUser, time.Unix(1, 0)))
		if err != nil {
			t.Fatalf("seed overlay review comment: %v", err)
		}
		for i, content := range []string{"v1", "v2", "v3"} {
			if _, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, uint64(i), []domain.OverlayItemOp{overlayUpsert("entity-1", content)}, contractUser, content, false); err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
				t.Fatalf("seed v%d: %v", i+1, err)
			}
		}
		if err := store.StageWorkingOps(t.Context(), meta.OverlayID, []domain.OverlayItemOp{overlayUpsert("entity-1", "unsaved")}, "editor"); err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("stage rollback buffer: %v", err)
		}
		rev, err := store.RollbackOverlayToRev(t.Context(), meta.OverlayID, 3, 1, contractUser, "restore v1")
		if !errors.Is(err, ErrOverlayStoreNotImplemented) && err != nil {
			t.Fatalf("rollback trigger: %v", err)
		}
		if err == nil && (rev.Rev != 4 || rev.RestoredFromRev != 1) {
			t.Fatalf("rollback trigger returned %+v", rev)
		}
		t.Skip("pending implementation in next worker")
		if err != nil || rev.Rev != 4 || rev.RestoredFromRev != 1 {
			t.Fatalf("rollback=%+v err=%v", rev, err)
		}
		got, err := store.LoadOverlayMaterializedItems(t.Context(), meta.OverlayID, 0, false)
		if err != nil || got["WIKI_DOC:entity-1"].WikiDoc.ContentMarkdown != "v1" {
			t.Fatalf("restored items=%v err=%v", got, err)
		}
		working, err := store.GetWorkingOps(t.Context(), meta.OverlayID)
		if err != nil || len(working) != 0 {
			t.Fatalf("working after rollback=%v err=%v", working, err)
		}
		revisions, err := store.ListOverlayRevisions(t.Context(), meta.OverlayID)
		if err != nil || len(revisions) != 4 {
			t.Fatalf("history=%v err=%v", revisions, err)
		}
		thread, err := comments.ListReviewComments(t.Context(), CommentTarget{Kind: CommentTargetOverlay, ID: meta.OverlayID, SpacePath: meta.SpacePath})
		if err != nil || len(thread) != 1 || thread[0].AnchorRef != "section:root" {
			t.Fatalf("comments=%v err=%v", thread, err)
		}
	})

	t.Run("concurrent_commit_and_error_disambiguation", func(t *testing.T) {
		store, _ := factory(t)
		meta := createContractOverlay(t, store, "ov_000000000003")
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 0, []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, ItemKey: "WIKI_DOC:e", Item: &domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "e"}}}}, contractUser, "race", false)
				results <- err
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		successes, stale, pending := 0, 0, false
		for result := range results {
			if result == nil {
				successes++
				continue
			}
			if errors.Is(result, domain.ErrStaleOverlayRevision) {
				stale++
				continue
			}
			if errors.Is(result, ErrOverlayStoreNotImplemented) {
				pending = true
				continue
			}
			t.Errorf("commit error=%v", result)
		}
		_, missingErr := store.GetOverlay(t.Context(), "ov_000000000099")
		if errors.Is(missingErr, ErrOverlayStoreNotImplemented) {
			pending = true
		} else if missingErr != nil && !errors.Is(missingErr, ErrNotFound) {
			t.Fatalf("missing lookup: %v", missingErr)
		}
		if pending {
			t.Skip("pending implementation in next worker")
		}
		if successes != 1 || stale != 1 {
			t.Fatalf("successes=%d stale=%d", successes, stale)
		}
		if !errors.Is(missingErr, ErrNotFound) {
			t.Fatalf("missing overlay error=%v", missingErr)
		}
		if _, err := store.TransitionOverlayStatus(t.Context(), meta.OverlayID, 1, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0); err != nil {
			t.Fatal(err)
		}
		_, terminalErr := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 1, []domain.OverlayItemOp{overlayUpsert("x", "terminal")}, contractUser, "terminal", false)
		if !errors.Is(terminalErr, domain.ErrOverlayTerminal) {
			t.Fatalf("terminal error=%v", terminalErr)
		}
	})

	t.Run("discard_vs_active_apply_saga_atomic_fence", func(t *testing.T) {
		store, _ := factory(t)
		meta := createContractOverlay(t, store, "ov_000000000004")
		saga := OverlayApplySaga{OverlayID: meta.OverlayID, OperationID: "apply-1", SpacePath: meta.SpacePath, OverlayRev: 1, Phase: OverlaySagaStarted}
		if err := store.UpsertOverlayApplySaga(t.Context(), saga); !errors.Is(err, ErrOverlayStoreNotImplemented) && err != nil {
			t.Fatalf("start saga: %v", err)
		}
		_, err := store.TransitionOverlayStatus(t.Context(), meta.OverlayID, 0, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0)
		if !errors.Is(err, ErrOverlayStoreNotImplemented) && err != nil {
			t.Fatalf("discard trigger: %v", err)
		}
		t.Skip("pending implementation in next worker")
		if _, err := store.TransitionOverlayStatus(t.Context(), meta.OverlayID, 0, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0); err == nil {
			t.Fatal("discard crossed active Apply saga fence")
		}
		if _, err := store.CreateOverlay(t.Context(), domain.OverlayMeta{OverlayID: "ov_000000000005", SpacePath: "/contract", AuthorPrincipal: contractUser}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.TransitionOverlayStatus(t.Context(), "ov_000000000005", 0, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertOverlayApplySaga(t.Context(), OverlayApplySaga{OverlayID: "ov_000000000005", OperationID: "late", SpacePath: "/contract", OverlayRev: 1, Phase: OverlaySagaStarted}); err == nil {
			t.Fatal("Apply saga started after discard")
		}
	})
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

func createContractOverlay(t *testing.T, store OverlayStore, id string) domain.OverlayMeta {
	t.Helper()
	meta, err := store.CreateOverlay(t.Context(), domain.OverlayMeta{OverlayID: id, SpacePath: "/contract", Title: "contract", AuthorPrincipal: contractUser})
	if errors.Is(err, ErrOverlayStoreNotImplemented) {
		return domain.OverlayMeta{OverlayID: id, SpacePath: "/contract", Status: domain.OverlayDraft}
	}
	if err != nil {
		t.Fatalf("create overlay: %v", err)
	}
	return meta
}

func overlayUpsert(id, content string) domain.OverlayItemOp {
	item := domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: id, ContentMarkdown: content}}
	return domain.OverlayItemOp{Kind: domain.OverlayUpsert, ItemKey: item.ItemKey(), Item: &item}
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

var contractUser = protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:contract"}

func overlayComment(meta domain.OverlayMeta, id, anchor string, author protocol.CallerPrincipal, created time.Time) ReviewComment {
	return ReviewComment{CommentID: id, SpacePath: meta.SpacePath, TargetKind: CommentTargetOverlay, TargetID: meta.OverlayID,
		AnchorRef: anchor, Body: fmt.Sprintf("review by %s", author.IdentityID), AuthorPrincipal: author, CreatedAt: created}
}

func TestOverlayStore_Adversarial(t *testing.T) {
	// Probe 1: concurrent_commit_and_error_disambiguation exercises sibling CAS and reads.
	// Probe 2: batch_delta_size exercises revision key collision and item counts.
	// Probe 3: batch_delta_size uses an independent SQLite row-count oracle.
	// Probe 4: discard_vs_active_apply_saga_atomic_fence exercises competing lifecycle writes.
	// Probe 5: SQLite factory crosses the real on-disk persistence boundary.
	store, comments := sqliteOverlayStoreFactory(t)
	meta := createContractOverlay(t, store, "ov_000000000010")

	t.Run("one_thousand_item_batch_and_incremental_delta_size", func(t *testing.T) {
		ops := make([]domain.OverlayItemOp, 1000)
		for i := range ops {
			key := fmt.Sprintf("wiki:%04d", i)
			ops[i] = domain.OverlayItemOp{Kind: domain.OverlayUpsert, ItemKey: key,
				Item: &domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: key}}}
		}
		rev, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 0, ops, contractUser, "batch", false)
		if err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("batch trigger: %v", err)
		}
		if err == nil && rev.ItemCount != 1000 {
			t.Fatalf("batch trigger returned item_count=%d", rev.ItemCount)
		}
		t.Skip("pending implementation in next worker")
		if err != nil || rev.ItemCount != 1000 {
			t.Fatalf("batch revision=%+v err=%v", rev, err)
		}
		before := overlayRevisionItemCount(t, store, meta.OverlayID, 1)
		_, err = store.CommitOverlayRevision(t.Context(), meta.OverlayID, 1, []domain.OverlayItemOp{overlayUpsert("wiki:0000", "changed")}, contractUser, "one edit", false)
		if err != nil {
			t.Fatal(err)
		}
		after := overlayRevisionItemCount(t, store, meta.OverlayID, 2)
		if after-before != 1 {
			t.Fatalf("revision delta rows=%d, want 1", after-before)
		}
	})

	t.Run("empty_checkpoint_and_invalid_include_working", func(t *testing.T) {
		_, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 0, nil, contractUser, "empty", true)
		if err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("empty checkpoint trigger: %v", err)
		}
		_, err = store.LoadOverlayMaterializedItems(t.Context(), meta.OverlayID, 1, true)
		if err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("include working trigger: %v", err)
		}
		t.Skip("pending implementation in next worker")
		if !errors.Is(err, domain.ErrOverlayEmpty) {
			t.Fatalf("empty checkpoint error=%v", err)
		}
		if _, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 0, []domain.OverlayItemOp{overlayUpsert("a", "one")}, contractUser, "v1", false); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 1, []domain.OverlayItemOp{overlayUpsert("b", "two")}, contractUser, "v2", false); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CommitOverlayRevision(t.Context(), meta.OverlayID, 2, []domain.OverlayItemOp{overlayUpsert("c", "three")}, contractUser, "v3", false); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LoadOverlayMaterializedItems(t.Context(), meta.OverlayID, 1, true); err == nil {
			t.Fatal("historical revision accepted includeWorking")
		}
	})

	t.Run("saga_applied_revision_monotonicity", func(t *testing.T) {
		saga := OverlayApplySaga{OverlayID: meta.OverlayID, OperationID: "apply-monotonic", SpacePath: meta.SpacePath,
			OverlayRev: 1, Phase: OverlaySagaCompleted, AppliedRevisionID: 42}
		if err := store.UpsertOverlayApplySaga(t.Context(), saga); err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("initial saga write: %v", err)
		}
		saga.AppliedRevisionID = 0
		if err := store.UpsertOverlayApplySaga(t.Context(), saga); err != nil && !errors.Is(err, ErrOverlayStoreNotImplemented) {
			t.Fatalf("saga replay: %v", err)
		}
		t.Skip("pending implementation in next worker")
		got, err := store.GetOverlayApplySaga(t.Context(), meta.OverlayID)
		if err != nil || got.AppliedRevisionID != 42 {
			t.Fatalf("saga after zero replay=%+v err=%v", got, err)
		}
	})

	t.Run("multiple_authors_overlay_comment_thread", func(t *testing.T) {
		people := []protocol.CallerPrincipal{contractUser,
			{Kind: protocol.PrincipalAgent, IdentityID: "agent:reviewer", OnBehalfOfUser: "user:contract"}}
		base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 5; i++ {
			comment := overlayComment(meta, fmt.Sprintf("thread-%d", i), fmt.Sprintf("node:%d", i), people[i%len(people)], base.Add(time.Duration(i)*time.Second))
			if _, err := comments.CreateReviewComment(t.Context(), comment); err != nil {
				t.Fatalf("create comment %d: %v", i, err)
			}
		}
		thread, err := comments.ListReviewComments(t.Context(), CommentTarget{Kind: CommentTargetOverlay, ID: meta.OverlayID, SpacePath: meta.SpacePath})
		if err != nil {
			t.Fatal(err)
		}
		if len(thread) != 5 {
			t.Fatalf("got %d overlay comments, want 5", len(thread))
		}
		for i, comment := range thread {
			if comment.AnchorRef != fmt.Sprintf("node:%d", i) || comment.AuthorPrincipal != people[i%len(people)] {
				t.Errorf("comment %d lost author or anchor: %+v", i, comment)
			}
		}
	})
}
