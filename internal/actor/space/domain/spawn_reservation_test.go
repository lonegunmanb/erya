package domain_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
)

type spySaveStateManager struct {
	actor.StateManagerContext
	mu       sync.Mutex
	saves    int
	failNext error
}

func (m *spySaveStateManager) Save(ctx context.Context) error {
	m.mu.Lock()
	err := m.failNext
	if err != nil {
		m.failNext = nil
		m.mu.Unlock()
		m.Flush(ctx)
		return err
	}
	m.saves++
	m.mu.Unlock()
	return m.StateManagerContext.Save(ctx)
}

func (m *spySaveStateManager) saveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saves
}

func (m *spySaveStateManager) injectNextSaveError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNext = err
}

func newSpySpaceActor(spaceID string) (*space.SpaceActor, *spySaveStateManager, *actorrt.MemHarness[*space.SpaceActor]) {
	h := btActorHarness()
	baseSM := h.StateManager(spaceID)
	spySM := &spySaveStateManager{StateManagerContext: baseSM}
	a := h.GetOrActivate(spaceID)
	a.SetStateManager(spySM)
	return a, spySM, h
}

func sampleReserveReq(eventID string) space.ReserveProcessSpawnReq {
	return space.ReserveProcessSpawnReq{
		StableSpaceID:         "/sales/mall",
		ProcessDefID:          "proc:lease",
		ProcessDefVersion:     3,
		SpawnRuleID:           "rule:showing_starts_lease",
		TriggerEventID:        eventID,
		NormalizedBusinessKey: `"customer"="person:wang"&"property"="unit:301"`,
		ManifestDigest:        "sha256:manifest-lease-v3",
		InitStateID:           "showing",
		SupportingRootObsIDs:  []string{"obs:root-b", "obs:root-a", "obs:root-a"},
		RoleBindings: []domain.SpawnRoleBinding{
			{
				RoleName:             "customer",
				TargetID:             "person:wang",
				SupportingRootObsIDs: []string{"obs:root-a"},
				SourceEventID:        eventID,
			},
			{
				RoleName:             "property",
				TargetID:             "unit:301",
				SupportingRootObsIDs: []string{"obs:root-b"},
				SourceEventID:        eventID,
			},
		},
	}
}

func TestSpaceActorSpawn_TwoConcurrentEventsSameBusinessKeyProduceSingleReservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("two_concurrent_events_same_business_key_produce_single_reservation", func(t *testing.T) {
		t.Parallel()
		a, _, _ := newSpySpaceActor("/sales/mall")

		const workers = 8
		start := make(chan struct{})
		resps := make([]*space.ReserveProcessSpawnResp, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				req := sampleReserveReq(fmt.Sprintf("evt:showing-%02d", idx+1))
				resps[idx], errs[idx] = a.ReserveProcessSpawn(ctx, req)
			}(i)
		}
		close(start)
		wg.Wait()

		var createdCount, reusedCount int
		var winnerOpID, winnerInstID string
		for i, resp := range resps {
			if errs[i] != nil {
				t.Fatalf("worker %d ReserveProcessSpawn failed: %v", i, errs[i])
			}
			if resp == nil {
				t.Fatalf("worker %d returned nil response", i)
			}
			if winnerOpID == "" {
				winnerOpID = resp.OperationID
				winnerInstID = resp.ReservedInstanceID
			}
			if resp.OperationID != winnerOpID || resp.ReservedInstanceID != winnerInstID {
				t.Fatalf("worker %d diverged: got (%s, %s), want (%s, %s)",
					i, resp.OperationID, resp.ReservedInstanceID, winnerOpID, winnerInstID)
			}
			if resp.Status != space.SpawnStatusPendingActivation {
				t.Fatalf("worker %d status = %q, want %q", i, resp.Status, space.SpawnStatusPendingActivation)
			}
			switch resp.Outcome {
			case space.SpawnReserveReserved:
				if !resp.Created || resp.Reused {
					t.Fatalf("worker %d RESERVED flags mismatch: %+v", i, resp)
				}
				createdCount++
			case space.SpawnReserveReusedActive:
				if resp.Created || !resp.Reused {
					t.Fatalf("worker %d REUSED_ACTIVE flags mismatch: %+v", i, resp)
				}
				reusedCount++
			default:
				t.Fatalf("worker %d unexpected outcome %q", i, resp.Outcome)
			}
		}
		if createdCount != 1 || reusedCount != workers-1 {
			t.Fatalf("created=%d reused=%d, want created=1 reused=%d", createdCount, reusedCount, workers-1)
		}

		// Pending list has exactly 1 reservation; external active list has 0.
		pending, err := a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{ProcessDefID: "proc:lease"})
		if err != nil {
			t.Fatalf("ListPendingProcessSpawns: %v", err)
		}
		if len(pending.Spawns) != 1 || pending.Spawns[0].OperationID != winnerOpID {
			t.Fatalf("pending spawns = %+v, want single %s", pending.Spawns, winnerOpID)
		}
		if !slices.Equal(pending.Spawns[0].SupportingRootObsIDs, []string{"obs:root-a", "obs:root-b"}) {
			t.Fatalf("supporting roots not normalized: %+v", pending.Spawns[0].SupportingRootObsIDs)
		}
		active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{ProcessDefID: "proc:lease"})
		if err != nil {
			t.Fatalf("ListActiveProcessSpawns: %v", err)
		}
		if len(active.Spawns) != 0 {
			t.Fatalf("active spawns before activation = %+v, want empty", active.Spawns)
		}
	})
}

func TestSpaceActorSpawn_AfterP1TerminatesOldEventRetryNoopWhileNewEventSpawnsP2(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("after_p1_terminates_old_event_retry_noop_while_new_event_spawns_p2", func(t *testing.T) {
		t.Parallel()
		a, spySM, _ := newSpySpaceActor("/sales/mall")

		// E1 reserves P1; E2 hits P1's active business key and reuses P1.
		r1, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E1"))
		if err != nil || r1.Outcome != space.SpawnReserveReserved || !r1.Created {
			t.Fatalf("Reserve(E1) = %+v, %v", r1, err)
		}
		r2, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E2"))
		if err != nil || r2.Outcome != space.SpawnReserveReusedActive || r2.ReservedInstanceID != r1.ReservedInstanceID {
			t.Fatalf("Reserve(E2) = %+v, %v", r2, err)
		}

		// Activate P1, then terminate P1.
		act1, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			StableSpaceID:      "/sales/mall",
			OperationID:        r1.OperationID,
			ReservedInstanceID: r1.ReservedInstanceID,
		})
		if err != nil || !act1.Activated || act1.AlreadyActive || act1.Status != space.SpawnStatusActive {
			t.Fatalf("MarkProcessSpawnActivated(P1) = %+v, %v", act1, err)
		}
		term1, err := a.MarkProcessSpawnTerminated(ctx, space.MarkProcessSpawnTerminatedReq{
			StableSpaceID:   "/sales/mall",
			OperationID:     r1.OperationID,
			TerminalStateID: "signed_closed",
		})
		if err != nil || !term1.Terminated || term1.AlreadyTerminated || term1.Status != space.SpawnStatusTerminated {
			t.Fatalf("MarkProcessSpawnTerminated(P1) = %+v, %v", term1, err)
		}

		// Retrying old E1 (and old E2) after P1 terminated must hit the permanent receipt with zero writes.
		savesBeforeRetry := spySM.saveCount()
		for _, oldEvt := range []string{"evt:E1", "evt:E2"} {
			retry, err := a.ReserveProcessSpawn(ctx, sampleReserveReq(oldEvt))
			if err != nil {
				t.Fatalf("Reserve(%s retry): %v", oldEvt, err)
			}
			if retry.Outcome != space.SpawnReserveReceiptHit || retry.Created || !retry.Reused {
				t.Fatalf("Reserve(%s retry) = %+v, want RECEIPT_HIT noop", oldEvt, retry)
			}
			if retry.OperationID != r1.OperationID || retry.ReservedInstanceID != r1.ReservedInstanceID {
				t.Fatalf("Reserve(%s retry) pointed to (%s,%s), want P1 (%s,%s)",
					oldEvt, retry.OperationID, retry.ReservedInstanceID, r1.OperationID, r1.ReservedInstanceID)
			}
			if retry.Status != space.SpawnStatusTerminated {
				t.Fatalf("Reserve(%s retry) status = %q, want TERMINATED", oldEvt, retry.Status)
			}
		}
		if spySM.saveCount() != savesBeforeRetry {
			t.Fatalf("old-event receipt hit triggered %d unexpected saves", spySM.saveCount()-savesBeforeRetry)
		}

		// Active and pending lists must still be empty.
		active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("active spawns after P1 termination = %+v, %v", active, err)
		}

		// A brand-new event E3 must legally reserve and activate a new round P2.
		r3, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E3"))
		if err != nil || r3.Outcome != space.SpawnReserveReserved || !r3.Created {
			t.Fatalf("Reserve(E3) = %+v, %v", r3, err)
		}
		if r3.OperationID == r1.OperationID || r3.ReservedInstanceID == r1.ReservedInstanceID {
			t.Fatalf("P2 collided with P1: P1=(%s,%s) P2=(%s,%s)",
				r1.OperationID, r1.ReservedInstanceID, r3.OperationID, r3.ReservedInstanceID)
		}
		act2, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r3.OperationID,
		})
		if err != nil || !act2.Activated || act2.Status != space.SpawnStatusActive {
			t.Fatalf("MarkProcessSpawnActivated(P2) = %+v, %v", act2, err)
		}
		active, err = a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{ProcessDefID: "proc:lease"})
		if err != nil || len(active.Spawns) != 1 || active.Spawns[0].ReservedInstanceID != r3.ReservedInstanceID {
			t.Fatalf("active spawns after P2 activation = %+v, %v", active, err)
		}
	})
}

func TestSpaceActorSpawn_PendingActivationReservationHiddenFromActiveQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("pending_activation_reservation_hidden_from_active_queries", func(t *testing.T) {
		t.Parallel()
		a, _, _ := newSpySpaceActor("/sales/mall")

		r1, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E1"))
		if err != nil || r1.Status != space.SpawnStatusPendingActivation {
			t.Fatalf("Reserve(E1) = %+v, %v", r1, err)
		}

		// Hidden from external active queries.
		active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{
			StableSpaceID:         "/sales/mall",
			ProcessDefID:          "proc:lease",
			NormalizedBusinessKey: `"customer"="person:wang"&"property"="unit:301"`,
		})
		if err != nil {
			t.Fatalf("ListActiveProcessSpawns: %v", err)
		}
		if len(active.Spawns) != 0 {
			t.Fatalf("PENDING_ACTIVATION leaked into active query: %+v", active.Spawns)
		}

		// Visible to same-key deduplication.
		r2, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E2"))
		if err != nil || r2.Outcome != space.SpawnReserveReusedActive || r2.OperationID != r1.OperationID {
			t.Fatalf("same-key dedup missed PENDING_ACTIVATION: %+v, %v", r2, err)
		}

		// Visible to internal recovery query.
		pending, err := a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 1 || pending.Spawns[0].OperationID != r1.OperationID {
			t.Fatalf("ListPendingProcessSpawns = %+v, %v", pending, err)
		}

		// Once activated, becomes visible in active queries and disappears from pending queries.
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		}); err != nil {
			t.Fatalf("MarkProcessSpawnActivated: %v", err)
		}
		active, err = a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 || active.Spawns[0].OperationID != r1.OperationID {
			t.Fatalf("ListActiveProcessSpawns after activate = %+v, %v", active, err)
		}
		pending, err = a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 0 {
			t.Fatalf("ListPendingProcessSpawns after activate = %+v, %v", pending, err)
		}
	})
}

func TestSpaceActorSpawn_ReleaseFailedReservationFreesKeyAndBlocksLateActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, spySM, _ := newSpySpaceActor("/sales/mall")

	r1, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E1"))
	if err != nil || r1.Outcome != space.SpawnReserveReserved {
		t.Fatalf("Reserve(E1) = %+v, %v", r1, err)
	}
	rel1, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
		StableSpaceID: "/sales/mall",
		OperationID:   r1.OperationID,
		Reason:        "catalog registration failed permanently",
	})
	if err != nil || !rel1.Released || rel1.AlreadyReleased || rel1.Status != space.SpawnStatusReleased {
		t.Fatalf("ReleaseFailedSpawnReservation = %+v, %v", rel1, err)
	}

	// Duplicate release is strictly idempotent with 0 additional saves.
	savesBefore := spySM.saveCount()
	rel2, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
		OperationID: r1.OperationID,
	})
	if err != nil || !rel2.Released || !rel2.AlreadyReleased || rel2.Status != space.SpawnStatusReleased {
		t.Fatalf("duplicate ReleaseFailedSpawnReservation = %+v, %v", rel2, err)
	}
	if spySM.saveCount() != savesBefore {
		t.Fatalf("duplicate release performed %d unexpected saves", spySM.saveCount()-savesBefore)
	}

	// Late activation of a released reservation MUST be rejected.
	if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
		OperationID: r1.OperationID,
	}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
		t.Fatalf("late MarkProcessSpawnActivated err = %v, want ErrInvalidSpawnTransition", err)
	}

	// Business key slot is freed so a subsequent event E2 can reserve cleanly.
	r2, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E2"))
	if err != nil || r2.Outcome != space.SpawnReserveReserved || !r2.Created {
		t.Fatalf("Reserve(E2 after release) = %+v, %v", r2, err)
	}
}

// Adversarial Probe Mapping (5-Probe Matrix):
// Probe 1 (Sibling Entrypoints & Concurrency): sibling_entrypoints_and_concurrent_interleaving
// Probe 2 (Key-Space & Scope Collision):       key_space_delimiter_and_scope_collision
// Probe 3 (Independent Oracle & Reload):       independent_spy_oracle_and_reactivation_survival
// Probe 4 (Fault Rollback & Illegal Transitions): fault_rollback_purity_and_illegal_transitions
// Probe 5 (Zero-Bypass Production Assembly):   zero_bypass_production_assembly_and_boundary_inputs
func TestSpaceActorSpawn_Adversarial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("sibling_entrypoints_and_concurrent_interleaving", func(t *testing.T) {
		t.Parallel()
		a, _, _ := newSpySpaceActor("/test")
		r1, err := a.ReserveProcessSpawn(ctx, space.ReserveProcessSpawnReq{
			StableSpaceID:         "/test",
			ProcessDefID:          "proc:lease",
			SpawnRuleID:           "rule:r1",
			TriggerEventID:        "evt:seed",
			NormalizedBusinessKey: `"k"="v"`,
			ManifestDigest:        "sha256:m1",
		})
		if err != nil {
			t.Fatalf("seed ReserveProcessSpawn: %v", err)
		}

		// Concurrently interleave sibling SpaceActor writes/reads with spawn reads and activation.
		var wg sync.WaitGroup
		var errCount atomic.Int32
		for i := range 6 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if _, err := a.IngestObservation(ctx, space.IngestObservationReq{
					SpacePath:   "/test",
					Observation: btObservation(fmt.Sprintf("obs:sibling-%d", idx)),
				}); err != nil {
					errCount.Add(1)
				}
				if _, err := a.QuerySpace(ctx, space.QuerySpaceReq{
					Kind:      space.QueryEpoch,
					SpacePath: "/test",
				}); err != nil {
					errCount.Add(1)
				}
				if _, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{}); err != nil {
					errCount.Add(1)
				}
				if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
					OperationID: r1.OperationID,
				}); err != nil {
					errCount.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if errCount.Load() != 0 {
			t.Fatalf("concurrent sibling interleaving encountered %d errors", errCount.Load())
		}

		// Verify spawn reservation survived all sibling IngestObservation writes.
		active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 || active.Spawns[0].OperationID != r1.OperationID {
			t.Fatalf("spawn reservation clobbered by sibling mutations: %+v, %v", active, err)
		}
	})

	t.Run("key_space_delimiter_and_scope_collision", func(t *testing.T) {
		t.Parallel()
		dom := space.SpaceDomain{}
		logic := &spacedomain.Logic{}
		ctrl := space.SpaceCtrl{}

		// Delimiter injection across (stable_space_id, process_def_id, normalized_business_key)
		// and across (process_def_id, spawn_rule_id, trigger_event_id).
		cases := []space.ReserveProcessSpawnReq{
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "c",
				SpawnRuleID:           "r|1",
				TriggerEventID:        "e",
				NormalizedBusinessKey: "k",
				ManifestDigest:        "sha256:m1",
			},
			{
				StableSpaceID:         "space:a",
				ProcessDefID:          "b|c",
				SpawnRuleID:           "r",
				TriggerEventID:        "1|e",
				NormalizedBusinessKey: "k",
				ManifestDigest:        "sha256:m1",
			},
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "c",
				SpawnRuleID:           "r|1",
				TriggerEventID:        "e2",
				NormalizedBusinessKey: "k\x00extra",
				ManifestDigest:        "sha256:m1",
			},
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "other_def",
				SpawnRuleID:           "r|1",
				TriggerEventID:        "e",
				NormalizedBusinessKey: "k",
				ManifestDigest:        "sha256:m2",
			},
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "c",
				SpawnRuleID:           "other_rule",
				TriggerEventID:        "e",
				NormalizedBusinessKey: "k_other",
				ManifestDigest:        "sha256:m1",
			},
			// QC-004: same process definition, different business keys, colliding rule/event split (r|1,e) vs (r,1|e).
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "proc:same_def",
				SpawnRuleID:           "r|1",
				TriggerEventID:        "e",
				NormalizedBusinessKey: "k_split_1",
				ManifestDigest:        "sha256:m3",
			},
			{
				StableSpaceID:         "space:a|b",
				ProcessDefID:          "proc:same_def",
				SpawnRuleID:           "r",
				TriggerEventID:        "1|e",
				NormalizedBusinessKey: "k_split_2",
				ManifestDigest:        "sha256:m3",
			},
		}
		seenOps := make(map[string]bool, len(cases))
		seenInsts := make(map[string]bool, len(cases))
		opsByCase := make([]string, len(cases))
		var err error
		for i, tc := range cases {
			var resp *space.ReserveProcessSpawnResp
			dom, resp, err = logic.ReserveProcessSpawn(ctrl, dom, tc)
			if err != nil {
				t.Fatalf("case %d ReserveProcessSpawn failed: %v", i, err)
			}
			if resp.Outcome != space.SpawnReserveReserved || !resp.Created {
				t.Fatalf("case %d unexpectedly collided with another key: %+v", i, resp)
			}
			if seenOps[resp.OperationID] || seenInsts[resp.ReservedInstanceID] {
				t.Fatalf("case %d produced duplicate op/instance ID: %+v", i, resp)
			}
			seenOps[resp.OperationID] = true
			seenInsts[resp.ReservedInstanceID] = true
			opsByCase[i] = resp.OperationID
		}
		// Replay the same-process-def split pair and verify each hits its own receipt.
		for _, idx := range []int{len(cases) - 2, len(cases) - 1} {
			_, replay, err := logic.ReserveProcessSpawn(ctrl, dom, cases[idx])
			if err != nil || replay.Outcome != space.SpawnReserveReceiptHit || replay.OperationID != opsByCase[idx] {
				t.Fatalf("case %d replay = %+v, %v; want RECEIPT_HIT for %s", idx, replay, err, opsByCase[idx])
			}
		}
	})

	t.Run("independent_spy_oracle_and_reactivation_survival", func(t *testing.T) {
		t.Parallel()
		a, spySM, h := newSpySpaceActor("/test")

		// Reserve P1 -> deactivate actor -> reactivate -> perform sibling IngestObservation.
		r1, err := a.ReserveProcessSpawn(ctx, space.ReserveProcessSpawnReq{
			StableSpaceID:         "/test",
			ProcessDefID:          "proc:lease",
			SpawnRuleID:           "rule:r1",
			TriggerEventID:        "evt:E1",
			NormalizedBusinessKey: `"c"="1"`,
			ManifestDigest:        "sha256:m1",
		})
		if err != nil || r1.Outcome != space.SpawnReserveReserved {
			t.Fatalf("Reserve(E1): %+v, %v", r1, err)
		}
		if spySM.saveCount() != 1 {
			t.Fatalf("saveCount after first reserve = %d, want 1", spySM.saveCount())
		}

		// Deactivate & reactivate via MemHarness (real JSON envelope reload).
		h.SimulateDeactivate("/test")
		reloaded := h.GetOrActivate("/test")
		spyReloaded := &spySaveStateManager{StateManagerContext: h.StateManager("/test")}
		reloaded.SetStateManager(spyReloaded)

		// Sibling mutation after reload must preserve PENDING_ACTIVATION reservation.
		if _, err := reloaded.IngestObservation(ctx, space.IngestObservationReq{
			SpacePath:   "/test",
			Observation: btObservation("obs:post-reload"),
		}); err != nil {
			t.Fatalf("post-reload IngestObservation: %v", err)
		}

		// Still hidden from active queries, still visible to same-key dedup.
		active, err := reloaded.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("post-reload active spawns = %+v, %v", active, err)
		}
		savesBeforeReplay := spyReloaded.saveCount()
		replay, err := reloaded.ReserveProcessSpawn(ctx, space.ReserveProcessSpawnReq{
			StableSpaceID:         "/test",
			ProcessDefID:          "proc:lease",
			SpawnRuleID:           "rule:r1",
			TriggerEventID:        "evt:E1",
			NormalizedBusinessKey: `"c"="1"`,
			ManifestDigest:        "sha256:m1",
		})
		if err != nil || replay.Outcome != space.SpawnReserveReceiptHit || replay.OperationID != r1.OperationID {
			t.Fatalf("post-reload replay(E1) = %+v, %v", replay, err)
		}
		if spyReloaded.saveCount() != savesBeforeReplay {
			t.Fatalf("idempotent replay performed %d saves, want 0", spyReloaded.saveCount()-savesBeforeReplay)
		}

		// Activate, reload again, and verify idempotent duplicate activation does 0 saves.
		act1, err := reloaded.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		})
		if err != nil || !act1.Activated || act1.AlreadyActive {
			t.Fatalf("MarkProcessSpawnActivated: %+v, %v", act1, err)
		}
		savesBeforeDupAct := spyReloaded.saveCount()
		act2, err := reloaded.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		})
		if err != nil || !act2.Activated || !act2.AlreadyActive {
			t.Fatalf("duplicate MarkProcessSpawnActivated: %+v, %v", act2, err)
		}
		if spyReloaded.saveCount() != savesBeforeDupAct {
			t.Fatalf("duplicate activate performed %d saves, want 0", spyReloaded.saveCount()-savesBeforeDupAct)
		}
	})

	t.Run("fault_rollback_purity_and_illegal_transitions", func(t *testing.T) {
		t.Parallel()
		a, spySM, _ := newSpySpaceActor("/sales/mall")
		injectedErr := errors.New("simulated storage outage")

		// Inject Save failure during ReserveProcessSpawn -> zero state leaked.
		spySM.injectNextSaveError(injectedErr)
		if _, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:fail-save")); !errors.Is(err, injectedErr) {
			t.Fatalf("expected injected save error, got %v", err)
		}
		pending, err := a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 0 {
			t.Fatalf("uncommitted reservation leaked after Save failure: %+v, %v", pending, err)
		}

		// Now succeed on ReserveProcessSpawn.
		r1, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:fail-save"))
		if err != nil || r1.Outcome != space.SpawnReserveReserved {
			t.Fatalf("retry after failed save should reserve cleanly: %+v, %v", r1, err)
		}

		// Inject Save failure during MarkProcessSpawnActivated -> remains PENDING_ACTIVATION.
		spySM.injectNextSaveError(injectedErr)
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		}); !errors.Is(err, injectedErr) {
			t.Fatalf("expected injected activate save error, got %v", err)
		}
		active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("failed activation leaked into active list: %+v, %v", active, err)
		}

		// Illegal transitions while PENDING_ACTIVATION: cannot terminate directly.
		if _, err := a.MarkProcessSpawnTerminated(ctx, space.MarkProcessSpawnTerminatedReq{
			OperationID: r1.OperationID,
		}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
			t.Fatalf("PENDING->TERMINATED err = %v, want ErrInvalidSpawnTransition", err)
		}
		// Mismatched instance_id / space_id / unknown operation_id.
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: "spawnop:nonexistent",
		}); !errors.Is(err, space.ErrSpawnReservationNotFound) {
			t.Fatalf("unknown op activate err = %v, want ErrSpawnReservationNotFound", err)
		}
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID:        r1.OperationID,
			ReservedInstanceID: "procinst:wrong",
		}); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("wrong instance_id activate err = %v, want ErrInvalidInput", err)
		}

		// Activate -> cannot release an ACTIVE reservation.
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		}); err != nil {
			t.Fatalf("MarkProcessSpawnActivated: %v", err)
		}
		if _, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
			OperationID: r1.OperationID,
		}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
			t.Fatalf("ACTIVE->RELEASED err = %v, want ErrInvalidSpawnTransition", err)
		}

		// Terminate -> cannot re-activate or release a TERMINATED reservation; duplicate terminate is idempotent.
		if _, err := a.MarkProcessSpawnTerminated(ctx, space.MarkProcessSpawnTerminatedReq{
			ReservedInstanceID: r1.ReservedInstanceID,
			TerminalStateID:    "done",
		}); err != nil {
			t.Fatalf("MarkProcessSpawnTerminated by instance_id: %v", err)
		}
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
			OperationID: r1.OperationID,
		}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
			t.Fatalf("TERMINATED->ACTIVE err = %v, want ErrInvalidSpawnTransition", err)
		}
		if _, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
			OperationID: r1.OperationID,
		}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
			t.Fatalf("TERMINATED->RELEASED err = %v, want ErrInvalidSpawnTransition", err)
		}
		dupTerm, err := a.MarkProcessSpawnTerminated(ctx, space.MarkProcessSpawnTerminatedReq{
			OperationID: r1.OperationID,
		})
		if err != nil || !dupTerm.Terminated || !dupTerm.AlreadyTerminated {
			t.Fatalf("duplicate terminate = %+v, %v", dupTerm, err)
		}
	})

	t.Run("zero_bypass_production_assembly_and_boundary_inputs", func(t *testing.T) {
		t.Parallel()
		// Real production constructor with default Config.
		a := space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{}, &spacedomain.Logic{})
		a.SetID("/sales/mall")
		sm := btActorHarness().StateManager("/sales/mall")
		a.SetStateManager(sm)

		// Boundary-hostile invalid inputs rejected cleanly.
		badReqs := []space.ReserveProcessSpawnReq{
			{ProcessDefID: "", SpawnRuleID: "r", TriggerEventID: "e", NormalizedBusinessKey: "k", ManifestDigest: "d"},
			{ProcessDefID: "p", SpawnRuleID: "  ", TriggerEventID: "e", NormalizedBusinessKey: "k", ManifestDigest: "d"},
			{ProcessDefID: "p", SpawnRuleID: "r", TriggerEventID: "", NormalizedBusinessKey: "k", ManifestDigest: "d"},
			{ProcessDefID: "p", SpawnRuleID: "r", TriggerEventID: "e", NormalizedBusinessKey: " ", ManifestDigest: "d"},
			{ProcessDefID: "p", SpawnRuleID: "r", TriggerEventID: "e", NormalizedBusinessKey: "k", ManifestDigest: ""},
			{ProcessDefID: "p", SpawnRuleID: "r", TriggerEventID: "e", NormalizedBusinessKey: "k", ManifestDigest: "d", SupportingRootObsIDs: []string{"obs:1", " "}},
			{StableSpaceID: "/other/space", ProcessDefID: "p", SpawnRuleID: "r", TriggerEventID: "e", NormalizedBusinessKey: "k", ManifestDigest: "d"},
		}
		for i, bad := range badReqs {
			if _, err := a.ReserveProcessSpawn(ctx, bad); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("badReq[%d] err = %v, want ErrInvalidInput", i, err)
			}
		}

		// Trailing-slash space path must be rejected by NormalizeSpacePath.
		if _, err := a.ReserveProcessSpawn(ctx, space.ReserveProcessSpawnReq{
			StableSpaceID:         "/sales/mall/",
			ProcessDefID:          "proc:lease",
			SpawnRuleID:           "rule:r1",
			TriggerEventID:        "evt:slash",
			NormalizedBusinessKey: "k",
			ManifestDigest:        "d",
		}); !errors.Is(err, domain.ErrInvalidSpacePath) {
			t.Fatalf("trailing slash err = %v, want ErrInvalidSpacePath", err)
		}

		// Non-ASCII UTF-8 keys and padded space path " /sales/mall " normalize deterministically.
		utf8Req := space.ReserveProcessSpawnReq{
			StableSpaceID:         " /sales/mall ",
			ProcessDefID:          "proc:租赁流程",
			SpawnRuleID:           "rule:带看触发",
			TriggerEventID:        "evt:带看-301",
			NormalizedBusinessKey: `"客户"="张三"&"房源"="301室"`,
			ManifestDigest:        "sha256:utf8-manifest",
			SupportingRootObsIDs:  []string{"obs:2", "obs:1"},
		}
		r1, err := a.ReserveProcessSpawn(ctx, utf8Req)
		if err != nil || r1.Outcome != space.SpawnReserveReserved {
			t.Fatalf("UTF-8 ReserveProcessSpawn = %+v, %v", r1, err)
		}
		// Verify real JSON envelope persisted on StateManager roundtrips cleanly.
		var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
		if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
			t.Fatalf("load persisted envelope: %v", err)
		}
		raw, err := json.Marshal(env.Domain)
		if err != nil {
			t.Fatalf("marshal SpaceDomain: %v", err)
		}
		var decoded space.SpaceDomain
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal SpaceDomain: %v", err)
		}
		if decoded.SpawnReservations[r1.OperationID].StableSpaceID != "/sales/mall" {
			t.Fatalf("roundtripped stable_space_id = %q, want /sales/mall", decoded.SpawnReservations[r1.OperationID].StableSpaceID)
		}
	})
}

// QC-001 regression: once released, an attempt cannot be reopened by redelivering
// the same trigger, cannot be activated by a stale command, and cannot mutate a
// replacement reservation created by a new event on the freed business key.
func TestSpaceActorSpawn_QC001_ReleasedAttemptCannotReopenOrActivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, spySM, _ := newSpySpaceActor("/sales/mall")

	reqE1 := sampleReserveReq("evt:E1")
	first, err := a.ReserveProcessSpawn(ctx, reqE1)
	if err != nil || first.Outcome != space.SpawnReserveReserved {
		t.Fatalf("Reserve(E1) = %+v, %v", first, err)
	}
	rel1, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
		OperationID: first.OperationID,
		Reason:      "pre-activation failure",
	})
	if err != nil || !rel1.Released || rel1.Status != space.SpawnStatusReleased {
		t.Fatalf("Release(E1) = %+v, %v", rel1, err)
	}

	// Redeliver exact E1 request -> must hit terminal RELEASED receipt without reopening.
	savesBefore := spySM.saveCount()
	retryE1, err := a.ReserveProcessSpawn(ctx, reqE1)
	if err != nil {
		t.Fatalf("redeliver E1: %v", err)
	}
	if retryE1.Outcome != space.SpawnReserveReceiptHit || retryE1.Created || retryE1.Status != space.SpawnStatusReleased {
		t.Fatalf("redeliver E1 = %+v, want RECEIPT_HIT with RELEASED status", retryE1)
	}
	if spySM.saveCount() != savesBefore {
		t.Fatalf("redeliver E1 performed %d saves, want 0", spySM.saveCount()-savesBefore)
	}

	// New event E2 can still reserve the freed business key.
	replacement, err := a.ReserveProcessSpawn(ctx, sampleReserveReq("evt:E2"))
	if err != nil || replacement.Outcome != space.SpawnReserveReserved || replacement.OperationID == first.OperationID {
		t.Fatalf("Reserve(E2) = %+v, %v; want fresh replacement distinct from %s", replacement, err, first.OperationID)
	}

	// Delayed activation and duplicate release for original operation must fail / no-op without touching E2.
	if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{
		OperationID:        first.OperationID,
		ReservedInstanceID: first.ReservedInstanceID,
	}); !errors.Is(err, space.ErrInvalidSpawnTransition) {
		t.Fatalf("stale activation err = %v, want ErrInvalidSpawnTransition", err)
	}
	dupRel, err := a.ReleaseFailedSpawnReservation(ctx, space.ReleaseFailedSpawnReservationReq{
		OperationID: first.OperationID,
	})
	if err != nil || !dupRel.AlreadyReleased || dupRel.Status != space.SpawnStatusReleased {
		t.Fatalf("duplicate stale release = %+v, %v", dupRel, err)
	}

	// No active instance is exposed, and E2's replacement remains PENDING_ACTIVATION.
	active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
	if err != nil || len(active.Spawns) != 0 {
		t.Fatalf("active spawns = %+v, %v; want empty", active, err)
	}
	pending, err := a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{})
	if err != nil || len(pending.Spawns) != 1 || pending.Spawns[0].OperationID != replacement.OperationID {
		t.Fatalf("pending spawns = %+v, %v; want replacement %s", pending, err, replacement.OperationID)
	}
}

// QC-002 regression: a routed SpaceActor uses a single authoritative owner identity;
// supplying an opaque stable space ID cannot partition the actor's business key namespace.
func TestSpaceActorSpawn_QC002_OwnerIdentityCannotSplitBusinessKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _, _ := newSpySpaceActor("/sales/mall")

	reqE1 := sampleReserveReq("evt:E1")
	reqE1.StableSpaceID = "" // default owner derived from routed actor ID "/sales/mall"
	first, err := a.ReserveProcessSpawn(ctx, reqE1)
	if err != nil || first.Outcome != space.SpawnReserveReserved || first.Reservation.StableSpaceID != "/sales/mall" {
		t.Fatalf("Reserve(E1 default owner) = %+v, %v", first, err)
	}

	// Same key with opaque object ID must be rejected as non-matching owner identity.
	reqOpaque := sampleReserveReq("evt:E2")
	reqOpaque.StableSpaceID = domain.FormatObjectIDFromEntropy([16]byte{1})
	if _, err := a.ReserveProcessSpawn(ctx, reqOpaque); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("Reserve(E2 opaque owner) err = %v, want ErrInvalidInput", err)
	}

	// Same key with canonical owner reuses E1.
	reqCanon := sampleReserveReq("evt:E2")
	reqCanon.StableSpaceID = "/sales/mall"
	reused, err := a.ReserveProcessSpawn(ctx, reqCanon)
	if err != nil || reused.Outcome != space.SpawnReserveReusedActive || reused.OperationID != first.OperationID {
		t.Fatalf("Reserve(E2 canonical owner) = %+v, %v; want REUSED_ACTIVE %s", reused, err, first.OperationID)
	}

	pending, err := a.ListPendingProcessSpawns(ctx, space.ListProcessSpawnsReq{})
	if err != nil || len(pending.Spawns) != 1 || pending.Spawns[0].OperationID != first.OperationID {
		t.Fatalf("pending spawns = %+v, %v; want single reservation %s", pending, err, first.OperationID)
	}
}

// QC-003 regression: every fresh reservation binds a deterministic canonical
// obj:<128bit_base32> ID that passes ValidateObjectID and cannot be aliased via caller input.
func TestSpaceActorSpawn_QC003_InstanceIDCanonicalAndUnique(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, _, _ := newSpySpaceActor("/sales/mall")

	// Reserve E1 with ID omitted -> canonical obj: ID, deterministic on replay.
	reqE1 := sampleReserveReq("evt:E1")
	reqE1.ReservedInstanceID = ""
	r1, err := a.ReserveProcessSpawn(ctx, reqE1)
	if err != nil || r1.Outcome != space.SpawnReserveReserved {
		t.Fatalf("Reserve(E1) = %+v, %v", r1, err)
	}
	if err := domain.ValidateObjectID(r1.ReservedInstanceID); err != nil {
		t.Fatalf("r1.ReservedInstanceID %q failed ValidateObjectID: %v", r1.ReservedInstanceID, err)
	}
	replayE1, err := a.ReserveProcessSpawn(ctx, reqE1)
	if err != nil || replayE1.Outcome != space.SpawnReserveReceiptHit || replayE1.ReservedInstanceID != r1.ReservedInstanceID {
		t.Fatalf("replay(E1) = %+v, %v; want same canonical ID %q", replayE1, err, r1.ReservedInstanceID)
	}

	// Reserve E2 with a different business key but E1's canonical ID supplied -> must reject.
	reqE2Alias := sampleReserveReq("evt:E2")
	reqE2Alias.NormalizedBusinessKey = `"customer"="person:li"&"property"="unit:302"`
	reqE2Alias.ReservedInstanceID = r1.ReservedInstanceID
	if _, err := a.ReserveProcessSpawn(ctx, reqE2Alias); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("Reserve(E2 aliasing E1 ID) err = %v, want ErrInvalidInput", err)
	}

	// Reserve E2 with ID omitted -> distinct canonical obj: ID; both activate cleanly with distinct IDs.
	reqE2 := sampleReserveReq("evt:E2")
	reqE2.NormalizedBusinessKey = `"customer"="person:li"&"property"="unit:302"`
	reqE2.ReservedInstanceID = ""
	r2, err := a.ReserveProcessSpawn(ctx, reqE2)
	if err != nil || r2.Outcome != space.SpawnReserveReserved {
		t.Fatalf("Reserve(E2) = %+v, %v", r2, err)
	}
	if err := domain.ValidateObjectID(r2.ReservedInstanceID); err != nil {
		t.Fatalf("r2.ReservedInstanceID %q failed ValidateObjectID: %v", r2.ReservedInstanceID, err)
	}
	if r2.ReservedInstanceID == r1.ReservedInstanceID {
		t.Fatalf("distinct reservations aliased instance ID %q", r1.ReservedInstanceID)
	}
	for _, opID := range []string{r1.OperationID, r2.OperationID} {
		if _, err := a.MarkProcessSpawnActivated(ctx, space.MarkProcessSpawnActivatedReq{OperationID: opID}); err != nil {
			t.Fatalf("MarkProcessSpawnActivated(%s): %v", opID, err)
		}
	}
	active, err := a.ListActiveProcessSpawns(ctx, space.ListProcessSpawnsReq{})
	if err != nil || len(active.Spawns) != 2 || active.Spawns[0].ReservedInstanceID == active.Spawns[1].ReservedInstanceID {
		t.Fatalf("active spawns = %+v, %v; want 2 distinct canonical object IDs", active, err)
	}
}
