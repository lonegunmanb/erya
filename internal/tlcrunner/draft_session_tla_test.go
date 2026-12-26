//go:build with_tla

package tlcrunner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
)

func draftSessionSpecDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "verification", "tla", "draftsession")
}

func repoProofLockPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "verification", "tla", "generated", "proofs.lock.json")
}

func writeMutatedDraftSession(t *testing.T, oldToken, newToken string) string {
	t.Helper()
	srcDir := draftSessionSpecDir(t)
	dstDir := t.TempDir()

	tlaRaw, err := os.ReadFile(filepath.Join(srcDir, "DraftSession.tla"))
	if err != nil {
		t.Fatalf("read DraftSession.tla: %v", err)
	}
	if !strings.Contains(string(tlaRaw), oldToken) {
		t.Fatalf("DraftSession.tla missing mutation target %q", oldToken)
	}
	mutated := strings.Replace(string(tlaRaw), oldToken, newToken, 1)
	if err := os.WriteFile(filepath.Join(dstDir, "DraftSession.tla"), []byte(mutated), 0o644); err != nil {
		t.Fatalf("write mutated DraftSession.tla: %v", err)
	}

	cfgRaw, err := os.ReadFile(filepath.Join(srcDir, "DraftSession.cfg"))
	if err != nil {
		t.Fatalf("read DraftSession.cfg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "DraftSession.cfg"), cfgRaw, 0o644); err != nil {
		t.Fatalf("write DraftSession.cfg: %v", err)
	}
	return dstDir
}

func assertMutationViolatesInvariant(t *testing.T, jarPath, oldToken, newToken, wantInvariant string) string {
	t.Helper()
	mutDir := writeMutatedDraftSession(t, oldToken, newToken)
	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	_, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: "DraftSession",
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

// assertWitnessReachable appends a negated reachability invariant to a temporary
// copy of DraftSession.{tla,cfg} and asserts TLC produces a counterexample trace
// witnessing that the target state is genuinely reachable in the delivered model.
func assertWitnessReachable(t *testing.T, jarPath, witnessName, witnessExpr string) string {
	t.Helper()
	srcDir := draftSessionSpecDir(t)
	dstDir := t.TempDir()

	tlaRaw, err := os.ReadFile(filepath.Join(srcDir, "DraftSession.tla"))
	if err != nil {
		t.Fatalf("read DraftSession.tla: %v", err)
	}
	augmentedTLA := strings.Replace(
		string(tlaRaw),
		"\n====",
		"\n"+witnessName+" == ~("+witnessExpr+")\n====",
		1,
	)
	if err := os.WriteFile(filepath.Join(dstDir, "DraftSession.tla"), []byte(augmentedTLA), 0o644); err != nil {
		t.Fatalf("write witness DraftSession.tla: %v", err)
	}

	cfgRaw, err := os.ReadFile(filepath.Join(srcDir, "DraftSession.cfg"))
	if err != nil {
		t.Fatalf("read DraftSession.cfg: %v", err)
	}
	augmentedCFG := string(cfgRaw) + "\nINVARIANT " + witnessName + "\n"
	if err := os.WriteFile(filepath.Join(dstDir, "DraftSession.cfg"), []byte(augmentedCFG), 0o644); err != nil {
		t.Fatalf("write witness DraftSession.cfg: %v", err)
	}

	_, err = tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: "DraftSession",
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

func TestDraftSessionTLA_ProvesInvariants(t *testing.T) {
	jarPath := ensurePinnedJar(t)
	specDir := draftSessionSpecDir(t)

	t.Run("tlc_proves_draft_session_invariants", func(t *testing.T) {
		cfgRaw, err := os.ReadFile(filepath.Join(specDir, "DraftSession.cfg"))
		if err != nil {
			t.Fatalf("read DraftSession.cfg: %v", err)
		}
		for _, inv := range []string{
			"NoLostConfirmedUpdate",
			"NoDuplicateReplayOnLostAck",
			"NoStaleOrABAAutoRebase",
			"PublishedSnapshotImmutable",
		} {
			if !strings.Contains(string(cfgRaw), "INVARIANT "+inv) {
				t.Fatalf("DraftSession.cfg missing INVARIANT %s", inv)
			}
		}

		tempLock := filepath.Join(t.TempDir(), "proofs.lock.json")
		res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: "DraftSession",
			SpecDir:  specDir,
			JarPath:  jarPath,
			LockFile: tempLock,
			Workers:  2,
		})
		if err != nil {
			t.Fatalf("TLC verification of DraftSession failed: %v", err)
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

		// Verify the repository proofs.lock.json matches this exact fingerprint
		// and serves a 0s cache hit without spawning any TLC runtime.
		cached, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName:   "DraftSession",
			SpecDir:    specDir,
			JarPath:    jarPath,
			LockFile:   repoProofLockPath(t),
			RuntimeBin: "nonexistent-tlc-runtime",
		})
		if err != nil {
			t.Fatalf("repo proofs.lock.json must contain matching DraftSession entry: %v", err)
		}
		if !cached.CacheHit {
			t.Fatal("expected CacheHit=true from repo proofs.lock.json")
		}
		if cached.SHA256 != res.SHA256 {
			t.Fatalf("repo lock SHA256 = %s, want %s", cached.SHA256, res.SHA256)
		}
	})
}

func TestDraftSessionTLA_NegativeControlMutations(t *testing.T) {
	jarPath := ensurePinnedJar(t)

	// CE-18: selective 410-recovery receipt bypass (keeping intact-history receipts active)
	// MUST produce a counterexample traversing ring pruning, 410 entry, and 410 recovery.
	t.Run("tlc_catches_lost_ack_duplicate_replay_mutation", func(t *testing.T) {
		trace := assertMutationViolatesInvariant(
			t,
			jarPath,
			"UseReceiptTableIn410 == TRUE",
			"UseReceiptTableIn410 == FALSE",
			"NoDuplicateReplayOnLostAck",
		)
		for _, wantStep := range []string{"oldestRev = 1", "BrowserHit410Pruned", "BrowserRecover410"} {
			if !strings.Contains(trace, wantStep) {
				t.Fatalf("CE-18 pruned lost-ACK counterexample must show %q, got:\n%s", wantStep, trace)
			}
		}
	})

	// CE-17: four-condition MCP gate negative-control mutations (pruned history, ABA,
	// wrong supplied fingerprint, code-fence wrapping, and duplicate-definition scope ambiguity).
	t.Run("tlc_catches_pruned_history_aba_mutation", func(t *testing.T) {
		t.Run("pruned_history_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforceHistoryIntact == TRUE",
				"EnforceHistoryIntact == FALSE",
				"NoStaleOrABAAutoRebase",
			)
		})
		t.Run("aba_delete_recreate_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforcePrimUntouched == TRUE",
				"EnforcePrimUntouched == FALSE",
				"NoStaleOrABAAutoRebase",
			)
		})
		t.Run("wrong_fingerprint_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforceFingerprintMatch == TRUE",
				"EnforceFingerprintMatch == FALSE",
				"NoStaleOrABAAutoRebase",
			)
		})
		t.Run("duplicate_definition_scope_ambiguity_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforceScopeUnique == TRUE",
				"EnforceScopeUnique == FALSE",
				"NoStaleOrABAAutoRebase",
			)
		})
	})

	// QC-001: mutating a write to start from InitDoc must be caught by NoLostConfirmedUpdate.
	t.Run("tlc_catches_lost_document_effect_mutation", func(t *testing.T) {
		assertMutationViolatesInvariant(
			t,
			jarPath,
			"nextDoc == ApplyTarget(doc, bTarget)",
			"nextDoc == ApplyTarget(InitDoc, bTarget)",
			"NoLostConfirmedUpdate",
		)
	})

	// QC-002 (CE-16): removing either dual-CAS operand guard must be caught by PublishedSnapshotImmutable.
	t.Run("tlc_catches_stale_dual_cas_publish_mutations", func(t *testing.T) {
		t.Run("stale_draft_rev_cas_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforcePublishDraftCAS == TRUE",
				"EnforcePublishDraftCAS == FALSE",
				"PublishedSnapshotImmutable",
			)
		})
		t.Run("stale_doc_ver_cas_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforcePublishDocCAS == TRUE",
				"EnforcePublishDocCAS == FALSE",
				"PublishedSnapshotImmutable",
			)
		})
	})
}

// TestDraftSessionTLA_Adversarial exercises the 5 mechanical adversarial probes:
// - Probe 1 (Sibling Entrypoints & Background Loops): l2_zero_coupling_and_compose_cache_intact
// - Probe 2 (Shared Container, Key-Space & Quota Collision): shared_proof_lock_key_isolation_and_crlf_cache_hit
// - Probe 3 (Independent Oracles & Killability): remaining_invariants_killable_and_reachability_witnesses
// - Probe 4 (Fault-Rollback Purity): failed_mutation_does_not_corrupt_existing_proof_lock
// - Probe 5 (Zero-Bypass External Seam): standalone_model_decoupled_from_l2_actors
func TestDraftSessionTLA_Adversarial(t *testing.T) {
	jarPath := ensurePinnedJar(t)
	specDir := draftSessionSpecDir(t)
	lockPath := repoProofLockPath(t)

	t.Run("l2_zero_coupling_and_compose_cache_intact", func(t *testing.T) {
		generatedDir := filepath.Join(repoRoot(t), "verification", "tla", "generated")
		l2Specs := []string{"EryaCluster", "EventJournal", "PeerLink", "Space", "SpaceCatalog", "WorkerTicket"}
		for _, spec := range l2Specs {
			res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
				SpecName:   spec,
				SpecDir:    generatedDir,
				JarPath:    jarPath,
				LockFile:   lockPath,
				RuntimeBin: "nonexistent-tlc-runtime",
			})
			if err != nil {
				t.Fatalf("L2 spec %s lost cache hit in proofs.lock.json: %v", spec, err)
			}
			if !res.CacheHit {
				t.Fatalf("L2 spec %s expected CacheHit=true", spec)
			}
		}
	})

	t.Run("shared_proof_lock_key_isolation_and_crlf_cache_hit", func(t *testing.T) {
		raw, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatalf("read repo proofs.lock.json: %v", err)
		}
		var lock tlcrunner.ProofLock
		if err := json.Unmarshal(raw, &lock); err != nil {
			t.Fatalf("parse repo proofs.lock.json: %v", err)
		}
		if _, ok := lock.Proofs["DraftSession"]; !ok {
			t.Fatal("proofs.lock.json missing DraftSession entry")
		}
		if len(lock.Proofs) < 7 {
			t.Fatalf("expected DraftSession + 6 L2 entries in proofs.lock.json, got %d", len(lock.Proofs))
		}

		// Write CRLF-converted copy of DraftSession.{tla,cfg} and verify it
		// hits the LF-normalized repo lock without spawning TLC.
		crlfDir := t.TempDir()
		for _, ext := range []string{".tla", ".cfg"} {
			src, readErr := os.ReadFile(filepath.Join(specDir, "DraftSession"+ext))
			if readErr != nil {
				t.Fatalf("read DraftSession%s: %v", ext, readErr)
			}
			crlf := strings.ReplaceAll(string(src), "\n", "\r\n")
			if writeErr := os.WriteFile(filepath.Join(crlfDir, "DraftSession"+ext), []byte(crlf), 0o644); writeErr != nil {
				t.Fatalf("write CRLF DraftSession%s: %v", ext, writeErr)
			}
		}
		res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName:   "DraftSession",
			SpecDir:    crlfDir,
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-tlc-runtime",
		})
		if err != nil {
			t.Fatalf("CRLF DraftSession copy should hit LF lock without runtime: %v", err)
		}
		if !res.CacheHit {
			t.Fatal("expected CacheHit=true for CRLF DraftSession copy")
		}
	})

	t.Run("remaining_invariants_killable_and_reachability_witnesses", func(t *testing.T) {
		t.Run("code_fence_scope_bypass", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"EnforceScopeValid == TRUE",
				"EnforceScopeValid == FALSE",
				"NoStaleOrABAAutoRebase",
			)
		})
		t.Run("unfrozen_proposal_mutation", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"FreezeProposalOnPublish == TRUE",
				"FreezeProposalOnPublish == FALSE",
				"PublishedSnapshotImmutable",
			)
		})
		t.Run("crash_drops_receipts_mutation", func(t *testing.T) {
			assertMutationViolatesInvariant(
				t,
				jarPath,
				"PreserveReceiptsOnCrash == TRUE",
				"PreserveReceiptsOnCrash == FALSE",
				"NoLostConfirmedUpdate",
			)
		})

		// QC-003 witness: plain disjoint intro edit still allows MCP auto-rebase.
		t.Run("disjoint_intro_allows_mcp_auto_rebase", func(t *testing.T) {
			assertWitnessReachable(
				t,
				jarPath,
				"WitnessDisjointAutoRebase",
				`\E i \in 1..Len(rebasedLog) : rebasedLog[i].baseRev < rebasedLog[i].appliedRev - 1 /\ doc.intro >= 1`,
			)
		})

		// QC-004 witness A: uncommitted browser prim edit at rev0, 3 intervening writes
		// with RingCap=2 including overlapping prim change -> 410 receipt-miss enters
		// merge_conflict preserving local intent with no automatic retry before resolution.
		t.Run("browser_410_overlap_defers_to_merge_conflict", func(t *testing.T) {
			trace := assertWitnessReachable(
				t,
				jarPath,
				"Witness410MergeConflict",
				`bState = "merge_conflict" /\ bTarget = "prim" /\ bBase = 0 /\ oldestRev >= 1 /\ BrowserOps[bIdx] \notin DOMAIN receipts /\ doc.prim # docAtRev[bBase].prim /\ ~ENABLED BrowserCommit`,
			)
			for _, want := range []string{"BrowserHit410Pruned", "BrowserRecover410", `bState = "merge_conflict"`} {
				if !strings.Contains(trace, want) {
					t.Fatalf("410 overlap witness trace missing %q:\n%s", want, trace)
				}
			}
		})

		// QC-004 witness B: uncommitted browser intro edit at rev0, 3 intervening prim writes
		// prune base0 -> 410 receipt-miss disjoint merge rebases onto rev3 ready to commit
		// retaining both authoritative prim and local intro effects.
		t.Run("browser_410_disjoint_merge_retains_both_effects", func(t *testing.T) {
			trace := assertWitnessReachable(
				t,
				jarPath,
				"Witness410DisjointMerge",
				`bMergedAfter410 /\ bState = "inflight" /\ bTarget = "intro" /\ bBase = 3 /\ rev = 3 /\ oldestRev = 1 /\ doc.prim = "v1" /\ doc.intro = 0 /\ BrowserOps[bIdx] \notin DOMAIN receipts /\ ENABLED BrowserCommit`,
			)
			for _, want := range []string{"BrowserHit410Pruned", "BrowserRecover410", "bMergedAfter410 = TRUE"} {
				if !strings.Contains(trace, want) {
					t.Fatalf("410 disjoint merge witness trace missing %q:\n%s", want, trace)
				}
			}
		})

		// QC-002 witness: matching dual-CAS versions publish successfully.
		t.Run("matching_dual_cas_publishes_proposal", func(t *testing.T) {
			assertWitnessReachable(
				t,
				jarPath,
				"WitnessMatchingPublish",
				`Len(proposals) = 1 /\ proposals[1].draftRev = 0 /\ proposals[1].docVer = 1 /\ proposals[1].suppliedDraftRev = 0 /\ proposals[1].suppliedDocVer = 1`,
			)
		})
	})

	t.Run("failed_mutation_does_not_corrupt_existing_proof_lock", func(t *testing.T) {
		origBytes, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatalf("read repo proofs.lock.json: %v", err)
		}
		lockCopy := filepath.Join(t.TempDir(), "proofs.lock.json")
		if err := os.WriteFile(lockCopy, origBytes, 0o644); err != nil {
			t.Fatalf("write lock copy: %v", err)
		}

		mutDir := writeMutatedDraftSession(t, "UseReceiptTableIn410 == TRUE", "UseReceiptTableIn410 == FALSE")
		_, err = tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: "DraftSession",
			SpecDir:  mutDir,
			JarPath:  jarPath,
			LockFile: lockCopy,
			Workers:  2,
		})
		if err == nil {
			t.Fatal("expected mutated spec to fail verification")
		}

		afterBytes, err := os.ReadFile(lockCopy)
		if err != nil {
			t.Fatalf("re-read lock copy: %v", err)
		}
		if !bytes.Equal(origBytes, afterBytes) {
			t.Fatal("failed TLC verification mutated existing proofs.lock.json")
		}
	})

	t.Run("standalone_model_decoupled_from_l2_actors", func(t *testing.T) {
		tlaRaw, err := os.ReadFile(filepath.Join(specDir, "DraftSession.tla"))
		if err != nil {
			t.Fatalf("read DraftSession.tla: %v", err)
		}
		// Ensure DraftSession.tla is standalone and does not EXTENDS/INSTANCE any L2 Actor module.
		for _, line := range strings.Split(string(tlaRaw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, `\*`) {
				continue
			}
			for _, forbidden := range []string{"EryaCluster", "SpaceCatalog", "EventJournal"} {
				if strings.Contains(trimmed, forbidden) {
					t.Fatalf("DraftSession.tla must not couple to L2 module %q: %s", forbidden, trimmed)
				}
			}
		}
		// Ensure DraftSession.tla is NOT generated under verification/tla/generated/.
		genPath := filepath.Join(repoRoot(t), "verification", "tla", "generated", "DraftSession.tla")
		if _, statErr := os.Stat(genPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("DraftSession.tla must stay standalone under verification/tla/draftsession/, not generated/: %v", statErr)
		}
	})
}
