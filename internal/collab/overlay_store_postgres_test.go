package collab

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
)

func TestOverlayPostgresStore(t *testing.T) {
	t.Run("overlay_postgres_passes_full_overlay_store_contract_suite", func(t *testing.T) {
		RunOverlayStoreContractSuite(t, postgresOverlayStoreFactory)
	})
	t.Run("overlay_postgres_idempotency_conflict_and_rollback_before_lookup", testOverlayPostgresIdempotencyConflictAndRollbackBeforeLookup)
}

func TestOverlayPostgresStore_Adversarial(t *testing.T) {
	// Probe 1 (sibling entrypoints): concurrent_commit_revision_same_expected_rev,
	// concurrent_status_and_revision_cas, and concurrent_saga_start_and_discard_fence
	// exercise CommitOverlayRevision, TransitionOverlayStatus, and UpsertOverlayApplySaga.
	// Probe 2 (shared keys/quotas): idempotency tests exercise the partial unique
	// index on (space_path, idempotency_key) across independent connection pools.
	// Probe 3 (independent oracles): final metadata, revision history, materialized
	// items, saga rows, and physical overlay row counts verify every race outcome.
	// Probe 4 (fault rollback/replay purity): deterministic 23505 tests verify the
	// transaction rolls back before the idempotency lookup, avoiding 25P02 errors.
	// Probe 5 (real external seam): all subtests use pgtest PostgreSQL schemas and
	// production OpenPostgresStore / newCollabStore paths.
	t.Run("concurrent_commit_revision_same_expected_rev", testOverlayPostgresConcurrentCommitCAS)
	t.Run("concurrent_status_and_revision_cas", testOverlayPostgresConcurrentStatusAndRevisionCAS)
	t.Run("concurrent_saga_start_and_discard_fence", testOverlayPostgresConcurrentSagaDiscardFence)
}

func openOverlayPostgresStoreFixture(t *testing.T) (*sql.DB, string, *sqliteStore, OverlayStore, context.Context) {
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
			t.Errorf("close postgres store: %v", err)
		}
	})
	st, ok := store.(*sqliteStore)
	if !ok || st.dialect != pgutil.DialectPostgres {
		t.Fatalf("store %T dialect = %v, want PostgreSQL *sqliteStore", store, st)
	}
	overlay, ok := store.(OverlayStore)
	if !ok {
		t.Fatalf("store %T does not implement OverlayStore", store)
	}
	return schemaDB, schemaDSN, st, overlay, ctx
}

func openOverlayPostgresStoreOnDSN(t *testing.T, ctx context.Context, schemaDSN string) OverlayStore {
	t.Helper()
	store, err := OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("OpenPostgresStore(shared schema): %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close shared-schema postgres store: %v", err)
		}
	})
	overlay, ok := store.(OverlayStore)
	if !ok {
		t.Fatalf("shared-schema store %T does not implement OverlayStore", store)
	}
	return overlay
}

func postgresOverlayStoreFactory(t *testing.T) (OverlayStore, ReviewCommentStore) {
	t.Helper()
	_, _, _, overlay, _ := openOverlayPostgresStoreFixture(t)
	comments, ok := overlay.(ReviewCommentStore)
	if !ok {
		t.Fatalf("postgres overlay store %T does not implement ReviewCommentStore", overlay)
	}
	return overlay, comments
}

func testOverlayPostgresIdempotencyConflictAndRollbackBeforeLookup(t *testing.T) {
	t.Run("same_payload_replay_after_23505_rollback", func(t *testing.T) {
		baseReq := domain.OverlayMeta{
			OverlayID: "ov_0000000000c1", SpacePath: "/ce36-idem-replay", IdempotencyKey: "idem-replay",
			Title: "idempotent replay", DescriptionMarkdown: "same payload", AuthorPrincipal: contractUser,
		}
		hookedReq := baseReq
		hookedReq.OverlayID = "ov_0000000000c2"
		baseMeta, hookedMeta, created, err := runOverlayPostgresBlockedInsertFixture(t, baseReq, hookedReq)
		if err != nil {
			t.Fatalf("same payload replay after 23505 err = %v", err)
		}
		if created || hookedMeta != baseMeta {
			t.Fatalf("same payload replay = (%+v, %t), want existing %+v with created=false", hookedMeta, created, baseMeta)
		}
	})

	t.Run("mismatched_payload_conflict_after_23505_rollback", func(t *testing.T) {
		baseReq := domain.OverlayMeta{
			OverlayID: "ov_0000000000c3", SpacePath: "/ce36-idem-conflict", IdempotencyKey: "idem-conflict",
			Title: "base payload", DescriptionMarkdown: "base description", AuthorPrincipal: contractUser,
		}
		hookedReq := baseReq
		hookedReq.OverlayID = "ov_0000000000c4"
		hookedReq.Title = "different payload"
		_, _, created, err := runOverlayPostgresBlockedInsertFixture(t, baseReq, hookedReq)
		if !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("mismatched payload after 23505 err = %v, want ErrIdempotencyConflict", err)
		}
		if created {
			t.Fatal("mismatched payload reported created=true")
		}
	})

	t.Run("concurrent_create_and_conflict_contract", func(t *testing.T) {
		schemaDB, schemaDSN, _, storeA, ctx := openOverlayPostgresStoreFixture(t)
		storeB := openOverlayPostgresStoreOnDSN(t, ctx, schemaDSN)
		for round := range 4 {
			space := fmt.Sprintf("/ce36-idem-race-%d", round)
			key := fmt.Sprintf("idem-race-%d", round)
			reqA := domain.OverlayMeta{
				OverlayID: fmt.Sprintf("ov_%012x", 0xd1+round*2), SpacePath: space, IdempotencyKey: key,
				Title: "racing overlay", DescriptionMarkdown: "same payload", AuthorPrincipal: contractUser,
			}
			reqB := reqA
			reqB.OverlayID = fmt.Sprintf("ov_%012x", 0xd2+round*2)
			type outcome struct {
				meta    domain.OverlayMeta
				created bool
				err     error
			}
			results := raceOverlayCalls(
				func() outcome { m, c, e := storeA.CreateOverlay(ctx, reqA); return outcome{m, c, e} },
				func() outcome { m, c, e := storeB.CreateOverlay(ctx, reqB); return outcome{m, c, e} },
			)
			createdCount := 0
			winnerID := ""
			for i, res := range results {
				if res.err != nil {
					t.Fatalf("round %d create %d: %v", round, i, res.err)
				}
				if res.created {
					createdCount++
					winnerID = res.meta.OverlayID
				}
			}
			if createdCount != 1 {
				t.Fatalf("round %d created count = %d, want 1", round, createdCount)
			}
			for i, res := range results {
				if res.meta.OverlayID != winnerID || res.meta.SpacePath != space || res.meta.IdempotencyKey != key {
					t.Fatalf("round %d create %d = %+v, want winner %s in %s with key %s", round, i, res.meta, winnerID, space, key)
				}
			}
			var rowCount int
			if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM overlays WHERE space_path = $1 AND idempotency_key = $2`, space, key).Scan(&rowCount); err != nil {
				t.Fatalf("round %d count idempotency rows: %v", round, err)
			}
			if rowCount != 1 {
				t.Fatalf("round %d idempotency rows = %d, want 1", round, rowCount)
			}
			conflictAuthor := reqA
			conflictAuthor.OverlayID = fmt.Sprintf("ov_%012x", 0xe1+round)
			conflictAuthor.AuthorPrincipal = contractAgent
			if _, _, err := storeA.CreateOverlay(ctx, conflictAuthor); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatalf("round %d different author err = %v, want ErrIdempotencyConflict", round, err)
			}
			conflictPayload := reqA
			conflictPayload.OverlayID = fmt.Sprintf("ov_%012x", 0xf1+round)
			conflictPayload.DescriptionMarkdown = "different payload"
			if _, _, err := storeA.CreateOverlay(ctx, conflictPayload); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatalf("round %d different payload err = %v, want ErrIdempotencyConflict", round, err)
			}
			sibling := reqA
			sibling.OverlayID = fmt.Sprintf("ov_%012x", 0x101+round)
			sibling.SpacePath = space + "/sibling"
			siblingMeta, created, err := storeA.CreateOverlay(ctx, sibling)
			if err != nil || !created || siblingMeta.SpacePath != sibling.SpacePath {
				t.Fatalf("round %d sibling create = (%+v, %t, %v), want created in sibling space", round, siblingMeta, created, err)
			}
		}
	})
}

func runOverlayPostgresBlockedInsertFixture(t *testing.T, baseReq, hookedReq domain.OverlayMeta) (domain.OverlayMeta, domain.OverlayMeta, bool, error) {
	t.Helper()
	atInsert := newPGBlockingGate(1)
	defer atInsert.open()
	hooks := pgConnHooks{
		exec: func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO overlays") {
				if err := atInsert.wait(ctx); err != nil {
					return nil, err
				}
			}
			return next()
		},
	}
	_, base, hooked, ctx := openCollabPostgresQCStore(t, 0, hooks)
	if base == nil || hooked == nil {
		t.Fatal("expected base and hooked PostgreSQL stores")
	}
	type outcome struct {
		meta    domain.OverlayMeta
		created bool
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		meta, created, err := hooked.CreateOverlay(ctx, hookedReq)
		done <- outcome{meta: meta, created: created, err: err}
	}()
	atInsert.waitArrivals(t, ctx, 1)
	baseMeta, baseCreated, err := base.CreateOverlay(ctx, baseReq)
	if err != nil || !baseCreated {
		t.Fatalf("base CreateOverlay = (%+v, %t, %v), want created", baseMeta, baseCreated, err)
	}
	atInsert.open()
	hookedOutcome := <-done
	if hookedOutcome.err != nil && strings.Contains(hookedOutcome.err.Error(), "25P02") {
		t.Fatalf("hooked CreateOverlay returned aborted-transaction 25P02: %v", hookedOutcome.err)
	}
	return baseMeta, hookedOutcome.meta, hookedOutcome.created, hookedOutcome.err
}

func testOverlayPostgresConcurrentCommitCAS(t *testing.T) {
	_, _, _, store, ctx := openOverlayPostgresStoreFixture(t)
	const overlayID = "ov_0000000000a1"
	_, created, err := store.CreateOverlay(ctx, domain.OverlayMeta{
		OverlayID: overlayID, SpacePath: contractSpace, Title: "commit cas", AuthorPrincipal: contractUser,
	})
	contractOK(t, "create commit-cas overlay", err)
	if !created {
		t.Fatal("commit-cas overlay was not newly created")
	}
	seed := overlayUpsert("entity-1", "seed")
	_, err = store.CommitOverlayRevision(ctx, overlayID, 0, []domain.OverlayItemOp{seed}, contractUser, "seed", false)
	contractOK(t, "seed commit-cas rev 1", err)

	const workers = 8
	ready := make(chan struct{}, workers)
	start := make(chan struct{})
	type commitOutcome struct {
		idx int
		err error
	}
	outcomes := make(chan commitOutcome, workers)
	ops := make([]domain.OverlayItemOp, workers)
	for i := range workers {
		ops[i] = overlayUpsert("entity-1", fmt.Sprintf("writer-%d", i))
	}
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ready <- struct{}{}
			<-start
			_, commitErr := store.CommitOverlayRevision(ctx, overlayID, 1, []domain.OverlayItemOp{ops[idx]}, contractUser, "racing commit", false)
			outcomes <- commitOutcome{idx: idx, err: commitErr}
		}(i)
	}
	for range workers {
		<-ready
	}
	close(start)
	wg.Wait()
	close(outcomes)
	winner := -1
	stale := 0
	for outcome := range outcomes {
		switch {
		case outcome.err == nil:
			if winner != -1 {
				t.Fatalf("multiple concurrent commits won: %d and %d", winner, outcome.idx)
			}
			winner = outcome.idx
		case errors.Is(outcome.err, domain.ErrStaleOverlayRevision):
			stale++
		default:
			t.Fatalf("concurrent commit %d unexpected error: %v", outcome.idx, outcome.err)
		}
	}
	if winner < 0 || stale != workers-1 {
		t.Fatalf("concurrent commit results: winner=%d stale=%d, want one winner and %d stale", winner, stale, workers-1)
	}
	meta, err := store.GetOverlay(ctx, overlayID)
	contractOK(t, "read commit-cas metadata", err)
	if meta.CurrentRev != 2 {
		t.Fatalf("current rev after commit race = %d, want 2", meta.CurrentRev)
	}
	revisions, err := store.ListOverlayRevisions(ctx, overlayID)
	contractOK(t, "list commit-cas revisions", err)
	if len(revisions) != 2 || revisions[0].Rev != 1 || revisions[1].Rev != 2 || revisions[1].ItemCount != 1 {
		t.Fatalf("revisions after commit race = %+v, want v1 and one-item v2", revisions)
	}
	items, err := store.LoadOverlayMaterializedItems(ctx, overlayID, 0, false)
	contractOK(t, "materialize commit-cas winner", err)
	assertOverlayItemMap(t, items, 2, false, ops[winner])
}

func testOverlayPostgresConcurrentStatusAndRevisionCAS(t *testing.T) {
	_, _, _, store, ctx := openOverlayPostgresStoreFixture(t)
	for round := range 8 {
		overlayID := fmt.Sprintf("ov_%012x", 0x201+round)
		_, created, err := store.CreateOverlay(ctx, domain.OverlayMeta{
			OverlayID: overlayID, SpacePath: contractSpace, Title: "status cas", AuthorPrincipal: contractUser,
		})
		contractOK(t, "create status-cas overlay", err)
		if !created {
			t.Fatal("status-cas overlay was not newly created")
		}
		seed := overlayUpsert("entity-1", "seed")
		_, err = store.CommitOverlayRevision(ctx, overlayID, 0, []domain.OverlayItemOp{seed}, contractUser, "seed", false)
		contractOK(t, "seed status-cas rev 1", err)
		next := overlayUpsert("entity-1", "committed")
		type outcome struct {
			rev  domain.OverlayRevision
			meta domain.OverlayMeta
			err  error
		}
		results := raceOverlayCalls(
			func() outcome {
				rev, commitErr := store.CommitOverlayRevision(ctx, overlayID, 1, []domain.OverlayItemOp{next}, contractUser, "race commit", false)
				return outcome{rev: rev, err: commitErr}
			},
			func() outcome {
				meta, transitionErr := store.TransitionOverlayStatus(ctx, overlayID, 1, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0)
				return outcome{meta: meta, err: transitionErr}
			},
		)
		commitOutcome, discardOutcome := results[0], results[1]
		if (commitOutcome.err == nil) == (discardOutcome.err == nil) {
			t.Fatalf("round %d commit=%v discard=%v, want exactly one success", round, commitOutcome.err, discardOutcome.err)
		}
		meta, err := store.GetOverlay(ctx, overlayID)
		contractOK(t, "read status-cas metadata", err)
		if commitOutcome.err == nil {
			if !errors.Is(discardOutcome.err, domain.ErrStaleOverlayRevision) {
				t.Fatalf("round %d discard loser err = %v, want ErrStaleOverlayRevision", round, discardOutcome.err)
			}
			if meta.Status != domain.OverlayDraft || meta.CurrentRev != 2 {
				t.Fatalf("round %d commit winner metadata = %+v, want DRAFT at rev 2", round, meta)
			}
		} else {
			if !errors.Is(commitOutcome.err, domain.ErrOverlayTerminal) {
				t.Fatalf("round %d commit loser err = %v, want ErrOverlayTerminal", round, commitOutcome.err)
			}
			if meta.Status != domain.OverlayDiscarded || meta.CurrentRev != 1 {
				t.Fatalf("round %d discard winner metadata = %+v, want DISCARDED at rev 1", round, meta)
			}
		}
	}
}

func testOverlayPostgresConcurrentSagaDiscardFence(t *testing.T) {
	_, _, _, store, ctx := openOverlayPostgresStoreFixture(t)
	for round := range 12 {
		overlayID := fmt.Sprintf("ov_%012x", 0x301+round)
		_, created, err := store.CreateOverlay(ctx, domain.OverlayMeta{
			OverlayID: overlayID, SpacePath: contractSpace, Title: "saga fence", AuthorPrincipal: contractUser,
		})
		contractOK(t, "create saga-fence overlay", err)
		if !created {
			t.Fatal("saga-fence overlay was not newly created")
		}
		seed := overlayUpsert("entity-1", "seed")
		_, err = store.CommitOverlayRevision(ctx, overlayID, 0, []domain.OverlayItemOp{seed}, contractUser, "seed", false)
		contractOK(t, "seed saga-fence rev 1", err)
		saga := OverlayApplySaga{
			OverlayID: overlayID, SpacePath: contractSpace, OperationID: fmt.Sprintf("op-%d", round),
			OverlayRev: 1, Phase: OverlaySagaStarted,
		}
		results := raceOverlayCalls(
			func() error { return store.UpsertOverlayApplySaga(ctx, saga) },
			func() error {
				_, transitionErr := store.TransitionOverlayStatus(ctx, overlayID, 1, []domain.OverlayStatus{domain.OverlayDraft}, domain.OverlayDiscarded, 0)
				return transitionErr
			},
		)
		applyErr, discardErr := results[0], results[1]
		if (applyErr == nil) == (discardErr == nil) {
			t.Fatalf("round %d apply=%v discard=%v, want exactly one success", round, applyErr, discardErr)
		}
		meta, err := store.GetOverlay(ctx, overlayID)
		contractOK(t, "read saga-fence metadata", err)
		storedSaga, sagaErr := store.GetOverlayApplySaga(ctx, overlayID)
		if applyErr == nil {
			if meta.Status != domain.OverlayDraft {
				t.Fatalf("round %d apply winner status = %s, want DRAFT", round, meta.Status)
			}
			if sagaErr != nil || storedSaga.Phase != OverlaySagaStarted || storedSaga.OperationID != saga.OperationID {
				t.Fatalf("round %d apply winner saga = (%+v, %v), want STARTED %s", round, storedSaga, sagaErr, saga.OperationID)
			}
			continue
		}
		if meta.Status != domain.OverlayDiscarded {
			t.Fatalf("round %d discard winner status = %s, want DISCARDED", round, meta.Status)
		}
		if !errors.Is(sagaErr, ErrNotFound) {
			t.Fatalf("round %d discard winner saga err = %v, want ErrNotFound", round, sagaErr)
		}
	}
}
