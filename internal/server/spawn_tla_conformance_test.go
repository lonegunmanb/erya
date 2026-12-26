//go:build with_tla

package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

func processSpawnRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from %s", file)
		}
		dir = parent
	}
}

func processSpawnSpecDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(processSpawnRepoRoot(t), "verification", "tla", "processspawn")
}

func processSpawnLockPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(processSpawnRepoRoot(t), "verification", "tla", "generated", "proofs.lock.json")
}

func ensureProcessSpawnJar(t *testing.T) string {
	t.Helper()
	jarPath := tla2tools.ResolveJarPath(filepath.Join(processSpawnRepoRoot(t), "tools", "tla", "tla2tools.jar"))
	var logBuf bytes.Buffer
	if err := tla2tools.Ensure(context.Background(), jarPath, &logBuf); err != nil {
		t.Fatalf("ensure tla2tools.jar: %v\n%s", err, logBuf.String())
	}
	return jarPath
}

func writeMutatedProcessSpawn(t *testing.T, oldToken, newToken string) string {
	t.Helper()
	srcDir := processSpawnSpecDir(t)
	dstDir := t.TempDir()

	tlaRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.tla"))
	if err != nil {
		t.Fatalf("read ProcessSpawn.tla: %v", err)
	}
	if !strings.Contains(string(tlaRaw), oldToken) {
		t.Fatalf("ProcessSpawn.tla missing mutation target %q", oldToken)
	}
	mutated := strings.Replace(string(tlaRaw), oldToken, newToken, 1)
	if err := os.WriteFile(filepath.Join(dstDir, "ProcessSpawn.tla"), []byte(mutated), 0o644); err != nil {
		t.Fatalf("write mutated ProcessSpawn.tla: %v", err)
	}

	cfgRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.cfg"))
	if err != nil {
		t.Fatalf("read ProcessSpawn.cfg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "ProcessSpawn.cfg"), cfgRaw, 0o644); err != nil {
		t.Fatalf("write ProcessSpawn.cfg: %v", err)
	}
	return dstDir
}

func assertProcessSpawnMutationViolates(t *testing.T, jarPath, oldToken, newToken, wantInvariant string) string {
	t.Helper()
	mutDir := writeMutatedProcessSpawn(t, oldToken, newToken)
	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	_, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: "ProcessSpawn",
		SpecDir:  mutDir,
		JarPath:  jarPath,
		LockFile: lockPath,
		Workers:  2,
	})
	if err == nil {
		t.Fatalf("expected TLC to catch mutation %q -> %q violating %s, but verification succeeded", oldToken, newToken, wantInvariant)
	}
	if !strings.Contains(err.Error(), wantInvariant) {
		t.Fatalf("expected error naming invariant %s, got: %v", wantInvariant, err)
	}
	if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed mutated verification must not write proofs.lock.json: %v", statErr)
	}
	return err.Error()
}

func assertProcessSpawnWitnessReachable(t *testing.T, jarPath, witnessName, witnessExpr string) string {
	t.Helper()
	srcDir := processSpawnSpecDir(t)
	dstDir := t.TempDir()

	tlaRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.tla"))
	if err != nil {
		t.Fatalf("read ProcessSpawn.tla: %v", err)
	}
	augmentedTLA := strings.Replace(
		string(tlaRaw),
		"\n====",
		"\n"+witnessName+" == ~("+witnessExpr+")\n====",
		1,
	)
	if err := os.WriteFile(filepath.Join(dstDir, "ProcessSpawn.tla"), []byte(augmentedTLA), 0o644); err != nil {
		t.Fatalf("write witness ProcessSpawn.tla: %v", err)
	}

	cfgRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.cfg"))
	if err != nil {
		t.Fatalf("read ProcessSpawn.cfg: %v", err)
	}
	augmentedCFG := string(cfgRaw) + "\nINVARIANT " + witnessName + "\n"
	if err := os.WriteFile(filepath.Join(dstDir, "ProcessSpawn.cfg"), []byte(augmentedCFG), 0o644); err != nil {
		t.Fatalf("write witness ProcessSpawn.cfg: %v", err)
	}

	_, err = tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: "ProcessSpawn",
		SpecDir:  dstDir,
		JarPath:  jarPath,
		Workers:  2,
	})
	if err == nil {
		t.Fatalf("witness %s was unreachable (TLC did not find counterexample for ~(%s))", witnessName, witnessExpr)
	}
	if !strings.Contains(err.Error(), witnessName) {
		t.Fatalf("expected witness violation %s, got: %v", witnessName, err)
	}
	return err.Error()
}

func TestProcessSpawnTLA_ProvesInvariants(t *testing.T) {
	jarPath := ensureProcessSpawnJar(t)
	specDir := processSpawnSpecDir(t)

	t.Run("tlc_verifies_process_spawn_invariants_zero_violations", func(t *testing.T) {
		cfgRaw, err := os.ReadFile(filepath.Join(specDir, "ProcessSpawn.cfg"))
		if err != nil {
			t.Fatalf("read ProcessSpawn.cfg: %v", err)
		}
		for _, inv := range []string{
			"TypeOK",
			"InvUniqueActiveInstancePerKey",
			"InvOldEventRetryNoRespawn",
			"InvUnactivatedNeverVisible",
			"InvStrictAndReplayZeroSpawn",
			"InvCorrectionPausePreservesManualEvidence",
		} {
			if !strings.Contains(string(cfgRaw), "INVARIANT "+inv) {
				t.Fatalf("ProcessSpawn.cfg missing INVARIANT %s", inv)
			}
		}

		tempLock := filepath.Join(t.TempDir(), "proofs.lock.json")
		res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: "ProcessSpawn",
			SpecDir:  specDir,
			JarPath:  jarPath,
			LockFile: tempLock,
			Workers:  2,
		})
		if err != nil {
			t.Fatalf("TLC verification of ProcessSpawn failed: %v", err)
		}
		if res.CacheHit {
			t.Fatal("fresh verification against temp lock must not report CacheHit")
		}
		if res.DistinctStates <= 0 || res.StatesGenerated < res.DistinctStates {
			t.Fatalf("unexpected TLC state counts: generated=%d distinct=%d", res.StatesGenerated, res.DistinctStates)
		}
		if !strings.Contains(res.RawOutput, "Model checking completed. No error has been found.") {
			t.Fatalf("missing TLC success marker:\n%s", res.RawOutput)
		}

		// Repo proofs.lock.json must match this exact fingerprint and return a
		// 0s cache hit without invoking any external runtime.
		cached, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName:   "ProcessSpawn",
			SpecDir:    specDir,
			JarPath:    jarPath,
			LockFile:   processSpawnLockPath(t),
			RuntimeBin: "nonexistent-tlc-runtime",
		})
		if err != nil {
			t.Fatalf("repo proofs.lock.json must contain matching ProcessSpawn entry: %v", err)
		}
		if !cached.CacheHit {
			t.Fatal("expected CacheHit=true from repo proofs.lock.json")
		}
		if cached.SHA256 != res.SHA256 {
			t.Fatalf("repo lock SHA256 = %s, want %s", cached.SHA256, res.SHA256)
		}
	})
}

func TestProcessSpawnTLA_NegativeControlMutations(t *testing.T) {
	jarPath := ensureProcessSpawnJar(t)

	// CE-20: dropping durable trigger receipt check lets post-terminal or
	// post-release old-event retry spawn a duplicate P2 instance.
	t.Run("mutation_test_dropping_receipt_check_caught_by_tlc", func(t *testing.T) {
		trace := assertProcessSpawnMutationViolates(
			t,
			jarPath,
			"EnforceReceiptCheck == TRUE",
			"EnforceReceiptCheck == FALSE",
			"InvOldEventRetryNoRespawn",
		)
		if !strings.Contains(trace, "TerminateInstance") && !strings.Contains(trace, "ReleaseFailedReservation") {
			t.Fatalf("expected old-event retry trace to traverse TerminateInstance or ReleaseFailedReservation, got:\n%s", trace)
		}
		if !strings.Contains(trace, "nextInstId = 3") {
			t.Fatalf("expected duplicate P2 allocation (nextInstId = 3) in counterexample trace, got:\n%s", trace)
		}
	})

	// CE-20: dropping business-key uniqueness lets concurrent events create 2 live instances.
	t.Run("mutation_test_dropping_biz_key_uniqueness_caught_by_tlc", func(t *testing.T) {
		assertProcessSpawnMutationViolates(
			t,
			jarPath,
			"EnforceBizKeyUniqueness == TRUE",
			"EnforceBizKeyUniqueness == FALSE",
			"InvUniqueActiveInstancePerKey",
		)
	})

	// CE-20: exposing reservation before Step 4 activation violates InvUnactivatedNeverVisible.
	t.Run("mutation_test_exposing_unactivated_ghost_caught_by_tlc", func(t *testing.T) {
		assertProcessSpawnMutationViolates(
			t,
			jarPath,
			"EnforceActivationBeforeVisible == TRUE",
			"EnforceActivationBeforeVisible == FALSE",
			"InvUnactivatedNeverVisible",
		)
	})

	// CE-22: dropping strict_no_auto_spawn check violates InvStrictAndReplayZeroSpawn.
	t.Run("mutation_test_dropping_strict_mode_caught_by_tlc", func(t *testing.T) {
		assertProcessSpawnMutationViolates(
			t,
			jarPath,
			"EnforceStrictMode == TRUE",
			"EnforceStrictMode == FALSE",
			"InvStrictAndReplayZeroSpawn",
		)
	})

	// Slice 081: read-only bitemporal replay leaking a spawn violates InvStrictAndReplayZeroSpawn.
	t.Run("mutation_test_replay_side_effect_caught_by_tlc", func(t *testing.T) {
		assertProcessSpawnMutationViolates(
			t,
			jarPath,
			"EnforceReplayReadOnly == TRUE",
			"EnforceReplayReadOnly == FALSE",
			"InvStrictAndReplayZeroSpawn",
		)
	})

	// Slice 081 / CE-21: bypassing NEEDS_VERIFICATION advance pause or deleting manual evidence.
	t.Run("mutation_test_correction_pause_and_manual_evidence_caught_by_tlc", func(t *testing.T) {
		t.Run("bypass_advance_pause", func(t *testing.T) {
			assertProcessSpawnMutationViolates(
				t,
				jarPath,
				"EnforceCorrectionPause == TRUE",
				"EnforceCorrectionPause == FALSE",
				"InvCorrectionPausePreservesManualEvidence",
			)
		})
		t.Run("delete_manual_evidence_on_correction", func(t *testing.T) {
			assertProcessSpawnMutationViolates(
				t,
				jarPath,
				"PreserveManualEvidenceOnCorrection == TRUE",
				"PreserveManualEvidenceOnCorrection == FALSE",
				"InvCorrectionPausePreservesManualEvidence",
			)
		})
	})
}

// TestProcessSpawnTLAConformance_Adversarial exercises all 5 adversarial probes
// verifying that the Go server/actor implementation conforms to ProcessSpawn.tla:
//   - Probe 1 (Sibling Entrypoints & Background Loops): concurrent_events_business_key_uniqueness_and_l2_cache_intact
//   - Probe 2 (Shared Container, Key-Space & Quota Collision): post_terminal_old_event_retry_zero_p2_and_new_event_next_round
//   - Probe 3 (Independent Oracles & Killability): tla_reachability_witnesses_and_spy_counters
//   - Probe 4 (Fault-Rollback Purity & Crash Recovery): crash_before_activation_zero_ghost_exposure_and_idempotent_recovery
//   - Probe 5 (Zero-Bypass External Seam): strict_mode_zero_spawn_and_correction_pause_preserves_manual_evidence
func TestProcessSpawnTLAConformance_Adversarial(t *testing.T) {
	jarPath := ensureProcessSpawnJar(t)

	// Probe 1: Concurrent event arrivals racing on identical (space, def, business_key)
	// interleaved with sibling read endpoints + L2/DraftSession proof-lock cache intact.
	t.Run("concurrent_events_business_key_uniqueness_and_l2_cache_intact", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		e1 := "event:tla-race-1"
		e2 := "event:tla-race-2"
		f.seedEventClaims(spawnSpace, e1, "customer:race-c1", "property:race-p1", "301", false)
		f.seedEventClaims(spawnSpace, e2, "customer:race-c1", "property:race-p1", "301", false)

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, 4)

		for _, ev := range []string{e1, e2} {
			wg.Add(1)
			go func(eventID string) {
				defer wg.Done()
				<-start
				body, _ := json.Marshal(map[string]any{
					"base_version":     0,
					"content_markdown": "# Concurrent Viewing " + eventID,
					"summary":          "concurrent publish " + eventID,
				})
				req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+eventID, bytes.NewReader(body))
				for k, v := range adminHeaders() {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				f.api.handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errs <- errors.New("PUT /api/v1/wiki/" + eventID + " failed: " + rec.Body.String())
				}
			}(ev)
		}

		// Interleave sibling reads while concurrent spawns are in-flight.
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 5 {
				active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
				if err != nil {
					errs <- err
					return
				}
				if len(active.Spawns) > 1 {
					errs <- errors.New("InvUniqueActiveInstancePerKey violated: >1 active spawn observed")
					return
				}
				for _, sp := range active.Spawns {
					if sp.Status != space.SpawnStatusActive {
						errs <- errors.New("InvUnactivatedNeverVisible violated: non-active spawn in active list")
						return
					}
				}
			}
		}()

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil {
			t.Fatalf("ListActiveProcessSpawns: %v", err)
		}
		if len(active.Spawns) != 1 {
			t.Fatalf("InvUniqueActiveInstancePerKey: got %d active spawns, want exactly 1 (%+v)", len(active.Spawns), active.Spawns)
		}

		// Verify all existing L2 + DraftSession lock entries are preserved with 0s cache hits.
		generatedDir := filepath.Join(processSpawnRepoRoot(t), "verification", "tla", "generated")
		lockPath := processSpawnLockPath(t)
		for _, spec := range []string{"EryaCluster", "EventJournal", "PeerLink", "Space", "SpaceCatalog", "WorkerTicket"} {
			res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
				SpecName:   spec,
				SpecDir:    generatedDir,
				JarPath:    jarPath,
				LockFile:   lockPath,
				RuntimeBin: "nonexistent-tlc-runtime",
			})
			if err != nil || !res.CacheHit {
				t.Fatalf("L2 spec %s lock entry must remain a 0s cache hit: res=%+v err=%v", spec, res, err)
			}
		}
		draftRes, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName:   "DraftSession",
			SpecDir:    filepath.Join(processSpawnRepoRoot(t), "verification", "tla", "draftsession"),
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-tlc-runtime",
		})
		if err != nil || !draftRes.CacheHit {
			t.Fatalf("DraftSession lock entry must remain a 0s cache hit: res=%+v err=%v", draftRes, err)
		}
	})

	// Probe 2 (CE-20): Post-terminal old-event retry produces zero P2 (receipt hit),
	// while a distinct new event on the same business key starts a legitimate P2.
	t.Run("post_terminal_old_event_retry_zero_p2_and_new_event_next_round", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		e1 := "event:tla-round-1"
		e2 := "event:tla-round-2"
		f.seedEventClaims(spawnSpace, e1, "customer:r-c1", "property:r-p1", "301", false)
		f.publishWiki(e1, 0, "# Round 1 viewing")

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 1 {
			t.Fatalf("expected 1 active P1, got %+v err=%v", active, err)
		}
		p1 := active.Spawns[0]

		// Transition P1 to TERMINATED (releases business key, retains receipt for e1).
		termResp, err := f.cluster.Space(spawnSpace).MarkProcessSpawnTerminated(t.Context(), space.MarkProcessSpawnTerminatedReq{
			StableSpaceID:      spawnSpace,
			OperationID:        p1.OperationID,
			ReservedInstanceID: p1.ReservedInstanceID,
		})
		if err != nil || termResp == nil || termResp.Status != space.SpawnStatusTerminated {
			t.Fatalf("MarkProcessSpawnTerminated: resp=%+v err=%v", termResp, err)
		}

		// Retry old event e1 via HTTP recompute-spawns -> must NOT create P2.
		recomputeReq := httptest.NewRequest(http.MethodPost, "/api/v1/events/"+e1+"/recompute-spawns", nil)
		for k, v := range adminHeaders() {
			recomputeReq.Header.Set(k, v)
		}
		recomputeRec := httptest.NewRecorder()
		f.api.handler.ServeHTTP(recomputeRec, recomputeReq)
		if recomputeRec.Code != http.StatusOK {
			t.Fatalf("recompute old event e1 status=%d body=%s", recomputeRec.Code, recomputeRec.Body.String())
		}
		activeAfterRetry, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeAfterRetry.Spawns) != 0 {
			t.Fatalf("InvOldEventRetryNoRespawn violated: old event retry created active spawn %+v err=%v", activeAfterRetry, err)
		}

		// Now publish a fresh distinct event e2 on the same business key -> legitimate P2.
		f.seedEventClaims(spawnSpace, e2, "customer:r-c1", "property:r-p1", "301", false)
		f.publishWiki(e2, 0, "# Round 2 viewing")

		activeRound2, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeRound2.Spawns) != 1 {
			t.Fatalf("expected 1 active P2 from new event e2, got %+v err=%v", activeRound2, err)
		}
		if activeRound2.Spawns[0].ReservedInstanceID == p1.ReservedInstanceID {
			t.Fatalf("expected distinct P2 instance ID, got same as P1 %s", p1.ReservedInstanceID)
		}
	})

	// Probe 3: Independent oracles — TLC reachability witnesses prove key states are
	// non-vacuous and reachable in ProcessSpawn.tla.
	t.Run("tla_reachability_witnesses_and_spy_counters", func(t *testing.T) {
		assertProcessSpawnWitnessReachable(
			t,
			jarPath,
			"WitnessP2AfterTerminal",
			`reservations[1].status = "TERMINATED" /\ reservations[2].status = "ACTIVE"`,
		)
		assertProcessSpawnWitnessReachable(
			t,
			jarPath,
			"WitnessConcurrentReuseInFlight",
			`reservations[1].status = "PENDING_ACTIVATION" /\ receipts["e1"] = 1 /\ receipts["e2"] = 1`,
		)
		assertProcessSpawnWitnessReachable(
			t,
			jarPath,
			"WitnessCorrectionPauseWithManualEvidence",
			`reservations[1].basisStatus = "NEEDS_VERIFICATION" /\ reservations[1].manualAttached = TRUE`,
		)
	})

	// Probe 4 (CE-20): Crash before activation leaves zero ghost exposure in
	// ListActiveProcessSpawns; restart + RecoverPendingSpawns idempotently activates
	// the exact same instance_id without duplicating it; failed release retains the
	// original trigger tombstone while clearing bystander reuse receipts.
	t.Run("bystander_reuses_pending_then_reserves_after_failed_release", func(t *testing.T) {
		// 1. Killable TLC regression starting from the exact post-reuse state:
		// E1 reserved inst 1 (PENDING_ACTIVATION) and bystander E2 reused inst 1.
		// Verify all safety invariants hold from this state AND that releasing
		// inst 1 clears E2's bystander receipt so E2 can reserve inst 2 while E1
		// remains tombstoned (receipts["e1"] = 1).
		srcDir := processSpawnSpecDir(t)
		tlaRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.tla"))
		if err != nil {
			t.Fatalf("read ProcessSpawn.tla: %v", err)
		}
		cfgRaw, err := os.ReadFile(filepath.Join(srcDir, "ProcessSpawn.cfg"))
		if err != nil {
			t.Fatalf("read ProcessSpawn.cfg: %v", err)
		}
		bystanderInit := `
InitBystanderPending ==
    /\ nextInstId = 2
    /\ reservations = [i \in InstIds |->
            IF i = 1
            THEN [EmptyReservation EXCEPT !.status = "PENDING_ACTIVATION", !.triggerEvent = "e1"]
            ELSE EmptyReservation]
    /\ activeBizOwner = 1
    /\ receipts = [e \in Events |-> IF e \in {"e1", "e2"} THEN 1 ELSE 0]
    /\ visibleInstances = {}
    /\ retractedEvents = {}
    /\ sagaWorker = [phase |-> "IDLE", inst |-> 0]
    /\ spawnCountByEvent = [e \in Events |-> IF e = "e1" THEN 1 ELSE 0]
    /\ replayCount = 0
    /\ replaySpawned = FALSE

SpecBystanderPending == InitBystanderPending /\ [][Next]_vars
WitnessBystanderReservesAfterRelease ==
    ~(reservations[1].status = "RELEASED"
      /\ reservations[1].triggerEvent = "e1"
      /\ receipts["e1"] = 1
      /\ reservations[2].status \in LiveStatuses
      /\ reservations[2].triggerEvent = "e2"
      /\ receipts["e2"] = 2)
`
		tlaWithInit := strings.Replace(string(tlaRaw), "\n====", "\n"+bystanderInit+"\n====", 1)
		cfgWithInit := strings.Replace(string(cfgRaw), "SPECIFICATION Spec", "SPECIFICATION SpecBystanderPending", 1)

		invDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(invDir, "ProcessSpawn.tla"), []byte(tlaWithInit), 0o644); err != nil {
			t.Fatalf("write invariant check ProcessSpawn.tla: %v", err)
		}
		if err := os.WriteFile(filepath.Join(invDir, "ProcessSpawn.cfg"), []byte(cfgWithInit), 0o644); err != nil {
			t.Fatalf("write invariant check ProcessSpawn.cfg: %v", err)
		}
		if _, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: "ProcessSpawn",
			SpecDir:  invDir,
			JarPath:  jarPath,
			Workers:  2,
		}); err != nil {
			t.Fatalf("TLC safety invariants failed from InitBystanderPending: %v", err)
		}

		witnessDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(witnessDir, "ProcessSpawn.tla"), []byte(tlaWithInit), 0o644); err != nil {
			t.Fatalf("write witness ProcessSpawn.tla: %v", err)
		}
		if err := os.WriteFile(filepath.Join(witnessDir, "ProcessSpawn.cfg"), []byte(cfgWithInit+"\nINVARIANT WitnessBystanderReservesAfterRelease\n"), 0o644); err != nil {
			t.Fatalf("write witness ProcessSpawn.cfg: %v", err)
		}
		_, err = tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: "ProcessSpawn",
			SpecDir:  witnessDir,
			JarPath:  jarPath,
			Workers:  2,
		})
		if err == nil || !strings.Contains(err.Error(), "WitnessBystanderReservesAfterRelease") {
			t.Fatalf("expected WitnessBystanderReservesAfterRelease to be reachable after ReleaseFailedReservation, got err=%v", err)
		}

		// 2. Production SpaceActor conformance: E1 reserves K, E2 reuses pending
		// reservation for K, release E1, then redeliver E1 (tombstoned) and E2
		// (creates next reservation).
		f := newSpawnFixture(t, false)
		bizKey := "customer:rel-c1|property:rel-p1"
		resE1, err := f.cluster.Space(spawnSpace).ReserveProcessSpawn(t.Context(), space.ReserveProcessSpawnReq{
			StableSpaceID:         spawnSpace,
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			SpawnRuleID:           "auto_lease",
			TriggerEventID:        "event:rel-e1",
			NormalizedBusinessKey: bizKey,
			ManifestDigest:        "sha256:rel-test",
			InitStateID:           "created",
		})
		if err != nil || !resE1.Created || resE1.Status != space.SpawnStatusPendingActivation {
			t.Fatalf("E1 ReserveProcessSpawn: resp=%+v err=%v", resE1, err)
		}

		resE2Reuse, err := f.cluster.Space(spawnSpace).ReserveProcessSpawn(t.Context(), space.ReserveProcessSpawnReq{
			StableSpaceID:         spawnSpace,
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			SpawnRuleID:           "auto_lease",
			TriggerEventID:        "event:rel-e2",
			NormalizedBusinessKey: bizKey,
			ManifestDigest:        "sha256:rel-test",
			InitStateID:           "created",
		})
		if err != nil || resE2Reuse.Created || !resE2Reuse.Reused || resE2Reuse.OperationID != resE1.OperationID {
			t.Fatalf("E2 concurrent reuse ReserveProcessSpawn: resp=%+v err=%v", resE2Reuse, err)
		}

		relResp, err := f.cluster.Space(spawnSpace).ReleaseFailedSpawnReservation(t.Context(), space.ReleaseFailedSpawnReservationReq{
			StableSpaceID:      spawnSpace,
			OperationID:        resE1.OperationID,
			ReservedInstanceID: resE1.ReservedInstanceID,
			Reason:             "permanent_saga_failure",
		})
		if err != nil || !relResp.Released || relResp.Status != space.SpawnStatusReleased {
			t.Fatalf("ReleaseFailedSpawnReservation(E1): resp=%+v err=%v", relResp, err)
		}

		// Redeliver E1 -> must remain tombstoned as RELEASED (zero respawn).
		resE1Retry, err := f.cluster.Space(spawnSpace).ReserveProcessSpawn(t.Context(), space.ReserveProcessSpawnReq{
			StableSpaceID:         spawnSpace,
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			SpawnRuleID:           "auto_lease",
			TriggerEventID:        "event:rel-e1",
			NormalizedBusinessKey: bizKey,
			ManifestDigest:        "sha256:rel-test",
			InitStateID:           "created",
		})
		if err != nil || resE1Retry.Created || resE1Retry.Status != space.SpawnStatusReleased || resE1Retry.OperationID != resE1.OperationID {
			t.Fatalf("E1 post-release retry must remain tombstoned RELEASED: resp=%+v err=%v", resE1Retry, err)
		}

		// Redeliver E2 -> bystander receipt was cleared on release, so E2 creates next reservation.
		resE2Fresh, err := f.cluster.Space(spawnSpace).ReserveProcessSpawn(t.Context(), space.ReserveProcessSpawnReq{
			StableSpaceID:         spawnSpace,
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			SpawnRuleID:           "auto_lease",
			TriggerEventID:        "event:rel-e2",
			NormalizedBusinessKey: bizKey,
			ManifestDigest:        "sha256:rel-test",
			InitStateID:           "created",
		})
		if err != nil || !resE2Fresh.Created || resE2Fresh.Reused || resE2Fresh.Status != space.SpawnStatusPendingActivation {
			t.Fatalf("E2 post-release redelivery must create fresh reservation: resp=%+v err=%v", resE2Fresh, err)
		}
		if resE2Fresh.OperationID == resE1.OperationID || resE2Fresh.ReservedInstanceID == resE1.ReservedInstanceID {
			t.Fatalf("E2 fresh reservation must have distinct OperationID/InstanceID from released E1: e1=%+v e2=%+v", resE1, resE2Fresh)
		}

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("InvUnactivatedNeverVisible violated: active=%+v err=%v", active, err)
		}
		pending, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 1 || pending.Spawns[0].ReservedInstanceID != resE2Fresh.ReservedInstanceID {
			t.Fatalf("InvUniqueActiveInstancePerKey violated: pending=%+v err=%v", pending, err)
		}
	})

	// Probe 4 (CE-20): Crash before activation leaves zero ghost exposure in
	// ListActiveProcessSpawns; restart + RecoverPendingSpawns idempotently activates
	// the exact same instance_id without duplicating it.
	t.Run("crash_before_activation_zero_ghost_exposure_and_idempotent_recovery", func(t *testing.T) {
		f := newSpawnFixture(t, true)
		eventID := "event:tla-crash-rec"
		f.seedEventClaims(spawnSpace, eventID, "customer:cr-c1", "property:cr-p1", "301", false)

		// Inject Step 4 activation failure to simulate coordinator crash after Step 3.
		f.wire.blockMarkActivated.Store(true)
		body, _ := json.Marshal(map[string]any{
			"base_version":     0,
			"content_markdown": "# Crash before activate",
			"summary":          "publish before crash",
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+eventID, bytes.NewReader(body))
		for k, v := range adminHeaders() {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.api.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when activation fails, got %d body=%s", rec.Code, rec.Body.String())
		}

		// InvUnactivatedNeverVisible: zero active ghosts, exactly 1 pending reservation.
		activeBefore, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeBefore.Spawns) != 0 {
			t.Fatalf("InvUnactivatedNeverVisible violated: active=%+v err=%v", activeBefore, err)
		}
		pendingBefore, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(pendingBefore.Spawns) != 1 {
			t.Fatalf("expected 1 PENDING_ACTIVATION reservation, got %+v err=%v", pendingBefore, err)
		}
		pendingInstID := pendingBefore.Spawns[0].ReservedInstanceID

		// Simulate crash restart + clear fault + idempotent recovery.
		f.wire.blockMarkActivated.Store(false)
		f.restartServer()

		report, err := f.srv.RecoverPendingSpawns(t.Context())
		if err != nil {
			t.Fatalf("RecoverPendingSpawns: %v", err)
		}
		if len(report.Failed) != 0 {
			t.Fatalf("unexpected recovery failures: %+v", report)
		}

		activeAfter, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(activeAfter.Spawns) != 1 {
			t.Fatalf("expected 1 active instance after recovery, got %+v err=%v", activeAfter, err)
		}
		if activeAfter.Spawns[0].ReservedInstanceID != pendingInstID {
			t.Fatalf("recovery activated %s, want original reserved %s", activeAfter.Spawns[0].ReservedInstanceID, pendingInstID)
		}
		if f.wire.reserveCalls.Load() != 1 {
			t.Fatalf("independent spy reserveCalls = %d, want 1 (no duplicate reservation on recovery)", f.wire.reserveCalls.Load())
		}
	})

	// Probe 5 (CE-22 + Slice 081): Real HTTP strict_no_auto_spawn zero-spawn +
	// correction/retraction pause without deleting manual evidence.
	t.Run("strict_mode_zero_spawn_and_correction_pause_preserves_manual_evidence", func(t *testing.T) {
		f := newSpawnFixture(t, false)
		strictEvent := "event:tla-strict-import"
		f.seedEventClaims(spawnSpace, strictEvent, "customer:st-c1", "property:st-p1", "301", false)

		body, _ := json.Marshal(map[string]any{
			"base_version":         0,
			"content_markdown":     "# Strict historical import",
			"summary":              "strict import",
			"strict_no_auto_spawn": true,
		})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/wiki/"+strictEvent, bytes.NewReader(body))
		for k, v := range adminHeaders() {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.api.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT strict event status=%d body=%s", rec.Code, rec.Body.String())
		}

		// Even an explicit recompute-spawns must produce zero spawns for a strict event.
		recomputeReq := httptest.NewRequest(http.MethodPost, "/api/v1/events/"+strictEvent+"/recompute-spawns", nil)
		for k, v := range adminHeaders() {
			recomputeReq.Header.Set(k, v)
		}
		recomputeRec := httptest.NewRecorder()
		f.api.handler.ServeHTTP(recomputeRec, recomputeReq)
		if recomputeRec.Code != http.StatusOK {
			t.Fatalf("recompute strict event status=%d body=%s", recomputeRec.Code, recomputeRec.Body.String())
		}

		active, err := f.cluster.Space(spawnSpace).ListActiveProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(active.Spawns) != 0 {
			t.Fatalf("InvStrictAndReplayZeroSpawn violated (active): %+v err=%v", active, err)
		}
		pending, err := f.cluster.Space(spawnSpace).ListPendingProcessSpawns(t.Context(), space.ListProcessSpawnsReq{})
		if err != nil || len(pending.Spawns) != 0 {
			t.Fatalf("InvStrictAndReplayZeroSpawn violated (pending): %+v err=%v", pending, err)
		}
		if f.wire.reserveCalls.Load() != 0 {
			t.Fatalf("InvStrictAndReplayZeroSpawn: spy reserveCalls = %d, want 0", f.wire.reserveCalls.Load())
		}

		// Slice 081 conformance: trigger event correction (301 -> 302) sets
		// SpawnBasisNeedsVerification, pauses basis-dependent auto-advance, and
		// preserves immutable SpawnRecord + attached ManualProcessRecord.
		spawnRec := domain.SpawnRecord{
			InstanceID:            "obj:tla082inst0000000000000001",
			OperationID:           "spawnop:tla082op1",
			RuleID:                "auto_lease",
			ProcessDefID:          spawnDefID,
			ProcessDefVersion:     1,
			ManifestDigest:        "sha256:tla082",
			TriggerEventID:        "event:view-301",
			NormalizedBusinessKey: "customer:c1|property:p301",
			InitStateID:           "created",
			RoleBindings: []domain.SpawnRoleBinding{
				{RoleName: "property", TargetID: "property:p301", SourceEventID: "event:view-301"},
			},
			RecordedAt:  time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC),
			RecordedSeq: 1,
		}
		manualQuote := domain.ManualProcessRecord{
			ID:       "quote:mgr-1",
			Kind:     "manual_quote",
			Summary:  "Manager offered 12000/mo",
			AuthorID: "user:manager",
		}
		reconcileOut, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record:        spawnRec,
			Facts:         domain.EvalSnapshot{}, // original 301 binding no longer SUPPORTED after correction
			ManualRecords: []domain.ManualProcessRecord{manualQuote},
		})
		if err != nil {
			t.Fatalf("ReconcileSpawnOnEventChange: %v", err)
		}
		if reconcileOut.BasisStatus != domain.SpawnBasisNeedsVerification {
			t.Fatalf("BasisStatus = %s, want %s", reconcileOut.BasisStatus, domain.SpawnBasisNeedsVerification)
		}
		if !reconcileOut.AutoAdvancePaused || !reconcileOut.InstancePreserved {
			t.Fatalf("expected AutoAdvancePaused=true and InstancePreserved=true, got %+v", reconcileOut)
		}
		if err := domain.CheckSpawnAdvanceGate(reconcileOut.BasisStatus, true); !errors.Is(err, domain.ErrSpawnBasisVerificationRequired) {
			t.Fatalf("CheckSpawnAdvanceGate(basis-dependent) = %v, want ErrSpawnBasisVerificationRequired", err)
		}
		if err := domain.CheckSpawnAdvanceGate(reconcileOut.BasisStatus, false); err != nil {
			t.Fatalf("CheckSpawnAdvanceGate(manual action) = %v, want nil", err)
		}
		if len(reconcileOut.PreservedManualRecords) != 1 || reconcileOut.PreservedManualRecords[0].ID != manualQuote.ID {
			t.Fatalf("InvCorrectionPausePreservesManualEvidence violated: manual records = %+v", reconcileOut.PreservedManualRecords)
		}
		if reconcileOut.SpawnRecord.TriggerEventID != spawnRec.TriggerEventID || reconcileOut.SpawnRecord.InstanceID != spawnRec.InstanceID {
			t.Fatalf("immutable SpawnRecord mutated: got %+v, want %+v", reconcileOut.SpawnRecord, spawnRec)
		}
	})
}
