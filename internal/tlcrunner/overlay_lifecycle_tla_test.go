//go:build with_tla

package tlcrunner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
)

const overlayName = "OverlayLifecycle"

var (
	overlayInvariants = []string{
		"NoReviewApplyVersionSkew",
		"NoPartialOrDuplicateApply",
		"DiscardedNeverApplies",
		"DiscardSagaFence",
		"RollbackPreservesHistory",
		"SagaRowReconciliation",
		"NoApplyWithUncommittedWorking",
	}
	overlayL2Modules = []string{"EryaCluster", "EventJournal", "PeerLink", "Space", "SpaceCatalog", "WorkerTicket"}
)

func overlayOptions(dir, jar string) tlcrunner.Options {
	return tlcrunner.Options{SpecName: overlayName, SpecDir: dir, JarPath: jar, Workers: 2}
}

func readOverlayFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func writeOverlayFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// Read the directory list in the discovery loop to tell the test-author
// pre-state from a missing model after the verifier has been wired up.
func overlayDiscoveryEnabled(t *testing.T) bool {
	t.Helper()
	path := filepath.Join(repoRoot(t), "scripts", "verify-tla.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("read standalone discovery: %v", err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "discoverStandaloneTLA" {
			continue
		}
		for _, stmt := range fn.Body.List {
			loop, ok := stmt.(*ast.RangeStmt)
			if !ok {
				continue
			}
			list, ok := loop.X.(*ast.CompositeLit)
			if !ok {
				continue
			}
			var dirs []string
			for _, elt := range list.Elts {
				lit, ok := elt.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					break
				}
				dir, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				dirs = append(dirs, dir)
			}
			if slices.Contains(dirs, "draftsession") && slices.Contains(dirs, "processspawn") {
				return slices.Contains(dirs, "overlaylifecycle")
			}
		}
	}
	t.Fatal("could not identify standalone model directory list")
	return false
}

// Missing inputs must reach Verify. Only a wholly absent pair before discovery
// is enabled counts as pending; every other missing-input result fails setup.
func overlayInputStatus(opts tlcrunner.Options, discoveryEnabled func() bool) (pending bool, err error) {
	var missing []string
	for _, ext := range []string{".tla", ".cfg"} {
		path := filepath.Join(opts.SpecDir, opts.SpecName+ext)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			missing = append(missing, path)
		} else if err != nil {
			return false, err
		}
	}
	if len(missing) == 0 {
		return false, nil
	}
	result, err := tlcrunner.Verify(context.Background(), opts)
	var pathErr *os.PathError
	if result != nil || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Path != missing[0] {
		return false, fmt.Errorf("unexpected Verify missing-input baseline for %s: result=%+v; runner error: %s", missing[0], result, fmt.Sprint(err))
	}
	return len(missing) == 2 && !discoveryEnabled(), err
}

func requireOverlayLifecycleModel(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "verification", "tla", "overlaylifecycle")
	// Verify reads model inputs before accessing the jar; the baseline needs no runtime.
	probe := overlayOptions(dir, filepath.Join(t.TempDir(), "unused.jar"))
	if _, err := overlayInputStatus(probe, func() bool { return overlayDiscoveryEnabled(t) }); err != nil {
		t.Fatalf("OverlayLifecycle inputs: %v", err)
	}
	return dir
}

func writeOverlayPair(t *testing.T, dir, tla, cfg string) {
	t.Helper()
	writeOverlayFile(t, filepath.Join(dir, overlayName+".tla"), []byte(tla))
	writeOverlayFile(t, filepath.Join(dir, overlayName+".cfg"), []byte(cfg))
}

// TLC must report a violation of exactly this invariant. Evaluation errors
// can name the same invariant and also include a behavior trace.
func overlayInvariantViolated(err error, name string) bool {
	if err == nil {
		return false
	}
	want := "Error: Invariant " + name + " is violated."
	for _, line := range strings.Split(err.Error(), "\n") {
		if strings.TrimSuffix(line, "\r") == want {
			return true
		}
	}
	return false
}

func requireOverlayViolation(t *testing.T, err error, name string) {
	t.Helper()
	if !overlayInvariantViolated(err, name) {
		t.Fatalf("expected TLC violation of %s, got: %v", name, err)
	}
}

// Mask comments and strings without changing byte offsets. TLA+ has nested
// block comments, and quoted text must not count as config or module syntax.
func overlaySyntax(src string) string {
	out := []byte(src)
	for i := 0; i < len(src); {
		start := i
		switch {
		case strings.HasPrefix(src[i:], `\*`):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.HasPrefix(src[i:], "(*"):
			i += 2
			for depth := 1; i < len(src) && depth > 0; {
				switch {
				case strings.HasPrefix(src[i:], "(*"):
					depth++
					i += 2
				case strings.HasPrefix(src[i:], "*)"):
					depth--
					i += 2
				default:
					i++
				}
			}
		case src[i] == '"':
			i++
			for i < len(src) {
				ch := src[i]
				i++
				if ch == '"' {
					break
				}
				if ch == '\\' && i < len(src) {
					i++
				}
			}
		default:
			i++
			continue
		}
		for j := start; j < i; j++ {
			if out[j] != '\n' {
				out[j] = ' '
			}
		}
	}
	return string(out)
}

var overlaySyntaxTokens = regexp.MustCompile(`[a-zA-Z_0-9]+|[^\s]`)

func missingOverlayInvariants(cfg string) []string {
	active := map[string]bool{}
	invariants := false
	for _, word := range overlaySyntaxTokens.FindAllString(overlaySyntax(cfg), -1) {
		switch word {
		case "INVARIANT", "INVARIANTS":
			invariants = true
		case "INIT", "NEXT", "SPECIFICATION", "PROPERTY", "PROPERTIES", "CONSTANT", "CONSTANTS",
			"CONSTRAINT", "CONSTRAINTS", "ACTION_CONSTRAINT", "ACTION_CONSTRAINTS", "SYMMETRY", "VIEW",
			"CHECK_DEADLOCK", "ALIAS", "POSTCONDITION", "PERIODIC", "REWARD", "RL_REWARD", "RL_STATE_REWARD":
			invariants = false
		default:
			if invariants {
				active[word] = true
			}
		}
	}
	var missing []string
	for _, inv := range overlayInvariants {
		if !active[inv] {
			missing = append(missing, inv)
		}
	}
	return missing
}

func checkFreshOverlayProof(res *tlcrunner.Result) error {
	if res == nil || res.CacheHit || res.DistinctStates <= 0 || res.DistinctStates >= 200_000 || res.StatesGenerated < res.DistinctStates {
		return fmt.Errorf("expected a fresh proof with 0 < distinct states < 200000: %+v", res)
	}
	if !strings.Contains(res.RawOutput, "Model checking completed. No error has been found.") {
		return fmt.Errorf("missing TLC success marker:\n%s", res.RawOutput)
	}
	return nil
}

func runFreshOverlayProof(t *testing.T, opts tlcrunner.Options) *tlcrunner.Result {
	t.Helper()
	res, err := tlcrunner.Verify(context.Background(), opts)
	if err != nil {
		t.Fatalf("TLC verification of OverlayLifecycle: %v", err)
	}
	if err := checkFreshOverlayProof(res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOverlayLifecycleTLA_ProvesInvariants(t *testing.T) {
	t.Run("tlc_proves_overlay_lifecycle_invariants", func(t *testing.T) {
		dir := requireOverlayLifecycleModel(t)
		if missing := missingOverlayInvariants(string(readOverlayFile(t, filepath.Join(dir, overlayName+".cfg")))); len(missing) != 0 {
			t.Fatalf("OverlayLifecycle.cfg missing active invariant declarations: %v", missing)
		}

		opts := overlayOptions(dir, ensurePinnedJar(t))
		opts.LockFile, _ = copyOverlayRepoLock(t)
		before := readOverlayLock(t, opts.LockFile)
		seed := readOverlayLock(t, opts.LockFile)
		delete(seed.Proofs, overlayName) // Exercise a fresh proof and its real lock merge.
		writeOverlayLock(t, opts.LockFile, seed)
		res := runFreshOverlayProof(t, opts)
		if err := checkOverlaySiblings(t, opts.LockFile, opts.JarPath, before); err != nil {
			t.Fatal(err)
		}

		opts.LockFile, _ = copyOverlayRepoLock(t)
		cached, err := overlayCacheHit(t, opts)
		if err != nil {
			t.Fatal(err)
		}
		if cached.SHA256 != res.SHA256 {
			t.Fatalf("repo proof lock SHA256 = %s, want %s", cached.SHA256, res.SHA256)
		}
	})
}

type overlayMutation struct {
	name, toggle, invariant, omit string
	planKinds                     string
	traceContains                 []string
}

var overlayMutations = []overlayMutation{
	{name: "missing_expected_rev_cas", toggle: "EnforceExpectedRevCAS", invariant: "NoReviewApplyVersionSkew"},
	{name: "missing_admission_status_cas", toggle: "EnforceAdmissionStatusCAS", invariant: "DiscardSagaFence"},
	{name: "discard_saga_fence", toggle: "EnforceDiscardSagaFence", invariant: "DiscardedNeverApplies", omit: "DiscardSagaFence"},
	{name: "non_idempotent_saga_retry", toggle: "PreserveDurableReceiptsOnRestart", invariant: "NoPartialOrDuplicateApply"},
	{name: "fail_after_space_mutated", toggle: "ForbidFailAfterSpaceMutated", invariant: "NoPartialOrDuplicateApply"},
	{name: "fail_with_durable_space_effect", toggle: "ForbidFailWithDurableSpaceEffect", invariant: "NoPartialOrDuplicateApply"},
	{
		name: "zero_rev_post_step3_fail", toggle: "ForbidZeroRevPostStep3Fail",
		invariant: "NoPartialOrDuplicateApply", planKinds: "{4}",
		traceContains: []string{
			"planMask = 4", `sagaPhase = "FAILED"`, "step3Crossed = TRUE",
			"appliedRevisionID = 0", "spaceEffectCount = 0", "wikiEffectCount = 0",
		},
	},
	{name: "receipt_dedup", toggle: "UseReceiptDedup", invariant: "NoPartialOrDuplicateApply"},
	{name: "destructive_rollback", toggle: "PreserveRollbackHistory", invariant: "RollbackPreservesHistory"},
	{name: "saga_reconciliation", toggle: "EnforceSagaReconciliation", invariant: "SagaRowReconciliation"},
	{name: "approved_plan_revision", toggle: "UseApprovedPlanRevision", invariant: "NoReviewApplyVersionSkew"},
	{name: "finalize_status_cas", toggle: "EnforceFinalizeStatusCAS", invariant: "NoReviewApplyVersionSkew"},
	{name: "clean_buffer_preflight", toggle: "RequireCleanBufferAtPreflight", invariant: "NoApplyWithUncommittedWorking"},
}

func omitOverlayInvariants(cfg string, names ...string) string {
	if len(names) == 0 {
		return cfg
	}
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
	}
	lines := strings.Split(cfg, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSuffix(line, "\r"))
		if len(fields) == 2 && (fields[0] == "INVARIANT" || fields[0] == "INVARIANTS") && drop[fields[1]] {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func setOverlayPlanKinds(t *testing.T, cfg, value string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)^(\s*PlanKinds\s*=\s*)\{[^}]*\}(\s*\r?)$`)
	if !pattern.MatchString(cfg) {
		t.Fatalf("OverlayLifecycle.cfg missing PlanKinds declaration:\n%s", cfg)
	}
	return pattern.ReplaceAllString(cfg, "${1}"+value+"${2}")
}

func verifyOverlayMutation(t *testing.T, opts tlcrunner.Options, mutation overlayMutation) {
	t.Helper()
	tla := string(readOverlayFile(t, filepath.Join(opts.SpecDir, overlayName+".tla")))
	cfg := string(readOverlayFile(t, filepath.Join(opts.SpecDir, overlayName+".cfg")))
	old := mutation.toggle + " == TRUE"
	if strings.Count(tla, old) != 1 {
		t.Fatalf("expected one mutation target %q", old)
	}
	if mutation.omit != "" {
		cfg = omitOverlayInvariants(cfg, mutation.omit)
	}
	if mutation.planKinds != "" {
		cfg = setOverlayPlanKinds(t, cfg, mutation.planKinds)
	}
	opts.SpecDir = t.TempDir()
	writeOverlayPair(t, opts.SpecDir, strings.Replace(tla, old, mutation.toggle+" == FALSE", 1), cfg)
	_, err := tlcrunner.Verify(context.Background(), opts)
	requireOverlayViolation(t, err, mutation.invariant)
	if len(mutation.traceContains) > 0 {
		raw := strings.ReplaceAll(err.Error(), "\r\n", "\n")
		for _, want := range mutation.traceContains {
			if !strings.Contains(raw, want) {
				t.Fatalf("counterexample for %s does not contain %q:\n%s", mutation.name, want, raw)
			}
		}
	}
}

func TestOverlayLifecycleTLA_NegativeControlMutations(t *testing.T) {
	for _, mutation := range overlayMutations {
		t.Run(mutation.name, func(t *testing.T) {
			dir := requireOverlayLifecycleModel(t)
			opts := overlayOptions(dir, ensurePinnedJar(t))
			opts.LockFile = filepath.Join(t.TempDir(), "proofs.lock.json")
			verifyOverlayMutation(t, opts, mutation)
			if _, err := os.Stat(opts.LockFile); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed TLC proof must not create a lock: %v", err)
			}
		})
	}
}

// Witnesses use the model's Init/Next, plus a bounded stage variable in the
// temporary module. The stage changes only on the specified model transitions;
// TLC can still explore all branches, including lookalike terminal states.
// HardConflict is the model's fresh Apply conflict predicate, independent of
// Saga phase, and ResumeApply(rev) is the model action for same-rev replay.
type overlayWitness struct {
	name, stages, target string
	toggle               string
	omit                 []string
}

var overlayWitnesses = []overlayWitness{
	{
		name: "rollback_v1_clears_working_buffer",
		stages: `CASE /\ witnessStage = 0 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ current_rev = 2 /\ workingOps = 0 /\ StageWorking
               /\ workingOps' = 1 -> 2
          [] /\ witnessStage = 2 /\ current_rev = 2 /\ workingOps = 1 /\ DirectCommit
               /\ current_rev' = 3 /\ workingOps' = 1 -> 3
          [] /\ witnessStage = 3 /\ current_rev = 3 /\ workingOps = 1 /\ RollbackToRev(1)
               /\ current_rev' = 4 /\ restoredFromRev' = 1 /\ workingOps' = 0
               /\ history'[4] = history[1] /\ \A i \in 1..3 : history'[i] = history[i] -> 4
          [] OTHER -> witnessStage`,
		target: `witnessStage = 4 /\ current_rev = 4 /\ restoredFromRev = 1 /\ workingOps = 0
          /\ history[1] = 1 /\ history[2] = 2 /\ history[3] = 3 /\ history[4] = 1`,
	},
	{
		name: "dirty_buffer_blocks_fresh_apply",
		stages: `CASE /\ witnessStage = 0 /\ current_rev = 1 /\ DirectCommit /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ current_rev = 2 /\ workingOps = 0 /\ StageWorking
               /\ workingOps' = 1 -> 2
          [] /\ witnessStage = 2 /\ current_rev = 2 /\ workingOps = 1 /\ DirectCommit
               /\ current_rev' = 3 /\ workingOps' = 1 -> 3
          [] /\ witnessStage = 3 /\ current_rev = 3 /\ workingOps = 1 /\ preflightRev = 0
               /\ AttemptFreshApplyDirtyBuffer /\ preflightRev' = 0 -> 4
          [] OTHER -> witnessStage`,
		target: `witnessStage = 4 /\ current_rev = 3 /\ workingOps = 1 /\ preflightRev = 0
          /\ sagaPhase = "NONE" /\ status \in {"DRAFT", "PENDING_REVIEW"}`,
	},
	{
		name: "clean_read_then_stage_before_fence",
		stages: `CASE /\ witnessStage = 0 /\ current_rev = 1 /\ DirectCommit /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ current_rev = 2 /\ DirectCommit /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ current_rev = 3 /\ workingOps = 0 /\ preflightRev = 0
               /\ BeginApplyPreflight(3) /\ preflightRev' = 3 /\ admittedCleanBuffer' = TRUE -> 3
          [] /\ witnessStage = 3 /\ current_rev = 3 /\ preflightRev = 3 /\ workingOps = 0
               /\ StageWorking /\ workingOps' = 1 /\ preflightRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ current_rev = 3 /\ preflightRev = 3 /\ workingOps = 1
               /\ StoreStartSaga /\ sagaPhase' = "STARTED" /\ preflightRev' = 0
               /\ admittedCleanBuffer' = TRUE /\ workingOps' = 1 -> 5
          [] OTHER -> witnessStage`,
		target: `witnessStage = 5 /\ sagaPhase = "STARTED" /\ workingOps = 1 /\ admittedCleanBuffer
          /\ sagaOverlayRev = 3 /\ current_rev = 3 /\ preflightRev = 0`,
	},
	{
		name: "stale_preflight_rejected_then_v4_completes",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3
               /\ admittedCleanBuffer' = TRUE -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ current_rev = 3 /\ preflightRev = 3
               /\ DirectCommit /\ current_rev' = 4 /\ preflightRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ current_rev = 4 /\ preflightRev = 3
               /\ RejectStalePreflight /\ preflightRev' = 0 /\ sagaPhase' = "NONE"
               /\ alphaEntityCount' = 0 /\ spaceEffectCount' = 0 /\ wikiEffectCount' = 0 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ current_rev = 4 /\ preflightRev = 0
               /\ BeginApplyPreflight(4) /\ preflightRev' = 4
               /\ admittedCleanBuffer' = TRUE -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ current_rev = 4 /\ preflightRev = 4
               /\ StoreStartSaga /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 4 /\ startHeadRev' = 4 /\ planRev' = 4
               /\ preflightRev' = 0 /\ liveRequest' = TRUE -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 /\ alphaEntityReceipt' = 1
               /\ planRev' = 4 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1
               /\ baseRev' = 1 -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ WikiEffect /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 13
          [] /\ witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED" -> 14
          [] /\ witnessStage = 14 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" /\ liveRequest' = FALSE -> 15
          [] OTHER -> witnessStage`,
		target: `witnessStage = 15 /\ planMask = 7 /\ current_rev = 4
          /\ sagaPhase = "COMPLETED" /\ status = "APPLIED" /\ sagaOverlayRev = 4
          /\ planRev = 4 /\ preflightRev = 0 /\ appliedRevisionID = 1
          /\ alphaEntityCount = 1 /\ betaEntityCount = 0
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1`,
	},
	{
		name: "space_effect_crash_resume_single_mutation",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ planRev' = 3 /\ liveRequest' = TRUE -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1
               /\ alphaEntityReceipt' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ spaceEffectCount = 0 /\ spaceReceiptRev = 0 /\ SpaceMutationEffect
               /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1 /\ baseRev' = 1
               /\ sagaPhase' = "ENTITIES_REGISTERED" /\ appliedRevisionID' = 0 -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 1
               /\ spaceReceiptRev = 1 /\ appliedRevisionID = 0
               /\ CrashRequest /\ liveRequest' = FALSE
               /\ sagaPhase' = "ENTITIES_REGISTERED" -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ ~liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 1
               /\ spaceReceiptRev = 1 /\ appliedRevisionID = 0
               /\ AttemptOfflineAdvance /\ sagaPhase' = "ENTITIES_REGISTERED"
               /\ appliedRevisionID' = 0 /\ spaceEffectCount' = 1 -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ ~liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ sagaOverlayRev = 3
               /\ ResumeApply(3) /\ liveRequest' = TRUE -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 /\ spaceEffectCount' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ WikiEffect /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 13
          [] /\ witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED" -> 14
          [] /\ witnessStage = 14 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" -> 15
          [] OTHER -> witnessStage`,
		target: `witnessStage = 15 /\ planMask = 7 /\ sagaPhase = "COMPLETED"
          /\ status = "APPLIED" /\ alphaEntityCount = 1 /\ betaEntityCount = 0
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1 /\ spaceReceiptRev = 1
          /\ appliedRevisionID = 1 /\ baseRev = 1 /\ liveRequest = FALSE`,
	},
	{
		name: "step4_effect_crash_resume_single_mutation",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ planRev' = 3 /\ liveRequest' = TRUE -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1 -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ wikiEffectCount = 0 /\ wikiReceipt = 0 /\ WikiEffect
               /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1
               /\ sagaPhase' = "SPACE_MUTATED" -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ liveRequest
               /\ sagaPhase = "SPACE_MUTATED" /\ wikiReceipt = 1
               /\ CrashRequest /\ liveRequest' = FALSE
               /\ sagaPhase' = "SPACE_MUTATED" -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ ~liveRequest
               /\ sagaPhase = "SPACE_MUTATED" /\ wikiEffectCount = 1
               /\ AttemptOfflineAdvance /\ sagaPhase' = "SPACE_MUTATED"
               /\ wikiEffectCount' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ ~liveRequest
               /\ sagaPhase = "SPACE_MUTATED" /\ sagaOverlayRev = 3
               /\ ResumeApply(3) /\ liveRequest' = TRUE -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 13
          [] /\ witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED" -> 14
          [] /\ witnessStage = 14 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" -> 15
          [] OTHER -> witnessStage`,
		target: `witnessStage = 15 /\ planMask = 7 /\ sagaPhase = "COMPLETED"
          /\ status = "APPLIED" /\ alphaEntityCount = 1
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1 /\ wikiReceipt = 1
          /\ appliedRevisionID = 1 /\ liveRequest = FALSE`,
	},
	{
		name: "applied_before_completed_resume_single_mutation",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ preflightRev = 1 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 1 /\ planRev' = 1 /\ liveRequest' = TRUE -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ WikiEffect /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED"
               /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ liveRequest /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CrashRequest /\ liveRequest' = FALSE
               /\ status' = "APPLIED" /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ ~liveRequest /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ AttemptOfflineAdvance /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED"
               /\ status' = "APPLIED" -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ ~liveRequest /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ sagaOverlayRev = 1
               /\ ResumeApply(1) /\ liveRequest' = TRUE
               /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" /\ liveRequest' = FALSE -> 13
          [] OTHER -> witnessStage`,
		target: `witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "COMPLETED"
          /\ status = "APPLIED" /\ alphaEntityCount = 1
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1 /\ appliedRevisionID = 1
          /\ liveRequest = FALSE`,
	},
	{
		name:   "duplicate_space_write_without_dedup",
		toggle: "UseReceiptDedup",
		omit:   []string{"NoPartialOrDuplicateApply"},
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ preflightRev = 1 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 1 /\ liveRequest' = TRUE -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ spaceEffectCount = 0 /\ spaceReceiptRev = 0
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1
               /\ baseRev' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 1
               /\ spaceReceiptRev = 1 /\ baseRev = 1
               /\ CrashRequest /\ liveRequest' = FALSE
               /\ sagaPhase' = "ENTITIES_REGISTERED" -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ ~liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ sagaOverlayRev = 1
               /\ ResumeApply(1) /\ liveRequest' = TRUE -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ liveRequest
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 1
               /\ spaceReceiptRev = 1 /\ baseRev = 1
               /\ SpaceMutationEffect /\ spaceEffectCount' = 2
               /\ spaceReceiptRev' = 1 /\ baseRev' = 2 -> 8
          [] OTHER -> witnessStage`,
		target: `witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
          /\ spaceEffectCount = 2 /\ spaceReceiptRev = 1 /\ baseRev = 2`,
	},
	{
		name: "wiki_only_zero_rev_fail_and_discard_blocked",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 4 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 4 /\ preflightRev = 1 /\ StoreStartSaga
               /\ sagaPhase' = "STARTED" /\ planRev' = 1 -> 2
          [] /\ witnessStage = 2 /\ planMask = 4 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 3
          [] /\ witnessStage = 3 /\ planMask = 4 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 0 /\ step3Crossed' = TRUE -> 4
          [] /\ witnessStage = 4 /\ planMask = 4 /\ sagaPhase = "SPACE_MUTATED"
               /\ appliedRevisionID = 0 /\ step3Crossed /\ wikiEffectCount = 0
               /\ wikiReceipt = 0 /\ spaceEffectCount = 0
               /\ FailSaga /\ sagaPhase' = "SPACE_MUTATED"
               /\ liveRequest' = FALSE -> 5
          [] /\ witnessStage = 5 /\ planMask = 4 /\ sagaPhase = "SPACE_MUTATED"
               /\ ~liveRequest /\ AttemptDiscardActive /\ status' = status
               /\ sagaPhase' = "SPACE_MUTATED" -> 6
          [] OTHER -> witnessStage`,
		target: `witnessStage = 6 /\ planMask = 4 /\ sagaPhase = "SPACE_MUTATED"
          /\ appliedRevisionID = 0 /\ step3Crossed /\ spaceEffectCount = 0
          /\ wikiEffectCount = 0 /\ wikiReceipt = 0 /\ liveRequest = FALSE
          /\ status \in {"DRAFT", "PENDING_REVIEW"}`,
	},
	{
		name: "cross_revision_entity_receipt_not_credited",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 /\ planRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1
               /\ alphaEntityReceipt' = 1 /\ betaEntityCount' = 0
               /\ betaEntityReceipt' = 0 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ alphaEntityCount = 1 /\ alphaEntityReceipt = 1
               /\ FailSaga /\ sagaPhase' = "FAILED" /\ liveRequest' = FALSE
               /\ alphaEntityReceipt' = 1 /\ alphaEntityCount' = 1 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "FAILED"
               /\ current_rev = 3 /\ DirectCommit /\ current_rev' = 4
               /\ sagaPhase' = "FAILED" -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "FAILED"
               /\ current_rev = 4 /\ preflightRev = 0 /\ ~liveRequest
               /\ BeginApplyPreflight(4) /\ preflightRev' = 4 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ current_rev = 4 /\ preflightRev = 4
               /\ StoreStartSaga /\ planEntityKey' = "Beta" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 4 /\ startHeadRev' = 4 /\ planRev' = 4
               /\ alphaEntityReceipt' = 1 /\ betaEntityReceipt' = 0
               /\ liveRequest' = TRUE -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ planEntityKey = "Beta" /\ alphaEntityReceipt = 1
               /\ betaEntityReceipt = 0
               /\ AttemptCheckpointEntitiesWithoutReceipt
               /\ sagaPhase' = "STARTED" /\ betaEntityCount' = 0 -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ planEntityKey = "Beta" /\ betaEntityReceipt = 0
               /\ RegisterEntityEffect /\ betaEntityCount' = 1
               /\ betaEntityReceipt' = 1 /\ alphaEntityCount' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered
               /\ sagaPhase' = "ENTITIES_REGISTERED" -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1
               /\ spaceReceiptRev' = 1 -> 13
          [] /\ witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 -> 14
          [] /\ witnessStage = 14 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ WikiEffect /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 15
          [] /\ witnessStage = 15 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 16
          [] /\ witnessStage = 16 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED" -> 17
          [] /\ witnessStage = 17 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" -> 18
          [] OTHER -> witnessStage`,
		target: `witnessStage = 18 /\ planMask = 7 /\ sagaPhase = "COMPLETED"
          /\ status = "APPLIED" /\ current_rev = 4 /\ sagaOverlayRev = 4
          /\ alphaEntityCount = 1 /\ betaEntityCount = 1
          /\ alphaEntityReceipt = 1 /\ betaEntityReceipt = 1
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1 /\ appliedRevisionID = 1`,
	},
	{
		name: "unchanged_entity_receipt_skips_reregistration",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 /\ planRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1
               /\ alphaEntityReceipt' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ FailSaga /\ sagaPhase' = "FAILED" /\ liveRequest' = FALSE
               /\ alphaEntityCount' = 1 /\ alphaEntityReceipt' = 1 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "FAILED"
               /\ current_rev = 3 /\ DirectCommit /\ current_rev' = 4
               /\ sagaPhase' = "FAILED" -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "FAILED"
               /\ current_rev = 4 /\ preflightRev = 0 /\ ~liveRequest
               /\ BeginApplyPreflight(4) /\ preflightRev' = 4 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ current_rev = 4 /\ preflightRev = 4
               /\ StoreStartSaga /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 4 /\ startHeadRev' = 4 /\ planRev' = 4
               /\ alphaEntityReceipt' = 1 /\ alphaEntityCount' = 1
               /\ betaEntityCount' = 0 /\ liveRequest' = TRUE -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ planEntityKey = "Alpha" /\ alphaEntityReceipt = 1
               /\ alphaEntityCount = 1
               /\ CheckpointEntitiesRegistered
               /\ sagaPhase' = "ENTITIES_REGISTERED" /\ alphaEntityCount' = 1 -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1
               /\ spaceReceiptRev' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 -> 12
          [] /\ witnessStage = 12 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ WikiEffect /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 13
          [] /\ witnessStage = 13 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ CheckpointWikiApplied /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 14
          [] /\ witnessStage = 14 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ CommitOverlayApplied /\ status' = "APPLIED" -> 15
          [] /\ witnessStage = 15 /\ planMask = 7 /\ status = "APPLIED"
               /\ sagaPhase = "WIKI_AND_LINKS_APPLIED" /\ MarkSagaCompleted
               /\ sagaPhase' = "COMPLETED" -> 16
          [] OTHER -> witnessStage`,
		target: `witnessStage = 16 /\ planMask = 7 /\ sagaPhase = "COMPLETED"
          /\ status = "APPLIED" /\ current_rev = 4 /\ sagaOverlayRev = 4
          /\ alphaEntityCount = 1 /\ alphaEntityReceipt = 1
          /\ betaEntityCount = 0 /\ betaEntityReceipt = 0
          /\ spaceEffectCount = 1 /\ wikiEffectCount = 1 /\ appliedRevisionID = 1`,
	},
	{
		name: "concurrent_commit_v4_keeps_v3_plan",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 /\ planRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 3 /\ DirectCommit /\ current_rev' = 4
               /\ sagaPhase' = "STARTED" /\ sagaOverlayRev' = 3 /\ planRev' = 3 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ planRev = 3
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 /\ planRev' = 3 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ planRev = 3
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ current_rev = 4 /\ planRev = 3
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ planRev' = 3 -> 8
          [] OTHER -> witnessStage`,
		target: `witnessStage = 8 /\ current_rev = 4 /\ sagaPhase = "ENTITIES_REGISTERED"
          /\ sagaOverlayRev = 3 /\ planRev = 3 /\ alphaEntityCount = 1
          /\ spaceEffectCount = 1`,
	},
	{
		name: "concurrent_rollback_v4_keeps_v3_plan",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 /\ planRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 3 /\ RollbackToRev(1) /\ current_rev' = 4
               /\ restoredFromRev' = 1 /\ workingOps' = 0
               /\ sagaPhase' = "STARTED" /\ sagaOverlayRev' = 3 /\ planRev' = 3 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ planRev = 3
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 /\ planRev' = 3 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ planRev = 3
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ current_rev = 4 /\ planRev = 3
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1 /\ planRev' = 3 -> 8
          [] OTHER -> witnessStage`,
		target: `witnessStage = 8 /\ current_rev = 4 /\ restoredFromRev = 1
          /\ sagaPhase = "ENTITIES_REGISTERED" /\ sagaOverlayRev = 3
          /\ planRev = 3 /\ alphaEntityCount = 1 /\ spaceEffectCount = 1`,
	},
	{
		name: "stale_finalize_v4_blocked",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 /\ planRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 3 /\ DirectCommit /\ current_rev' = 4
               /\ sagaPhase' = "STARTED" -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ RegisterEntityEffect
               /\ alphaEntityCount' = 1 -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ current_rev = 4 /\ CheckpointEntitiesRegistered
               /\ sagaPhase' = "ENTITIES_REGISTERED" -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ current_rev = 4 /\ SpaceMutationEffect
               /\ spaceEffectCount' = 1 /\ spaceReceiptRev' = 1 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ current_rev = 4 /\ CheckpointSpaceMutated
               /\ sagaPhase' = "SPACE_MUTATED" /\ appliedRevisionID' = 1 -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ current_rev = 4 /\ WikiEffect
               /\ wikiEffectCount' = 1 /\ wikiReceipt' = 1 -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ current_rev = 4 /\ CheckpointWikiApplied
               /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
               /\ current_rev = 4 /\ sagaOverlayRev = 3
               /\ status \in {"DRAFT", "PENDING_REVIEW"}
               /\ AttemptStaleFinalize /\ status' = status
               /\ sagaPhase' = "WIKI_AND_LINKS_APPLIED" -> 12
          [] OTHER -> witnessStage`,
		target: `witnessStage = 12 /\ current_rev = 4 /\ sagaOverlayRev = 3
          /\ sagaPhase = "WIKI_AND_LINKS_APPLIED"
          /\ status \in {"DRAFT", "PENDING_REVIEW"} /\ planRev = 3
          /\ appliedRevisionID = 1`,
	},
	{
		name: "discard_blocked_at_entities_registered",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ preflightRev = 1 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED" -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED"
               /\ spaceEffectCount' = 0 /\ wikiEffectCount' = 0 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ spaceEffectCount = 0 /\ wikiEffectCount = 0
               /\ AttemptDiscardActive /\ status' = status
               /\ sagaPhase' = "ENTITIES_REGISTERED" -> 5
          [] OTHER -> witnessStage`,
		target: `witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
          /\ status \in {"DRAFT", "PENDING_REVIEW"}
          /\ spaceEffectCount = 0 /\ wikiEffectCount = 0`,
	},
	{
		name: "discard_before_started_blocks_old_apply",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ sagaPhase = "NONE"
               /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ sagaPhase = "NONE" /\ preflightRev = 1
               /\ Discard /\ status' = "DISCARDED" /\ sagaPhase' = "NONE"
               /\ preflightRev' = 1 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ status = "DISCARDED"
               /\ preflightRev = 1 /\ AttemptStartAfterDiscard
               /\ preflightRev' = 0 /\ sagaPhase' = "NONE"
               /\ spaceEffectCount' = 0 /\ wikiEffectCount' = 0 -> 3
          [] OTHER -> witnessStage`,
		target: `witnessStage = 3 /\ status = "DISCARDED" /\ sagaPhase = "NONE"
          /\ preflightRev = 0 /\ liveRequest = FALSE
          /\ spaceEffectCount = 0 /\ wikiEffectCount = 0`,
	},
	{
		name:   "discard_fence_removed_allows_space_commit",
		toggle: "EnforceDiscardSagaFence",
		omit:   []string{"DiscardSagaFence", "DiscardedNeverApplies"},
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(1) /\ preflightRev' = 1 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ preflightRev = 1 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ liveRequest' = TRUE -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ status \in {"DRAFT", "PENDING_REVIEW"}
               /\ Discard /\ status' = "DISCARDED" /\ sagaPhase' = "ENTITIES_REGISTERED"
               /\ liveRequest' = TRUE -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ status = "DISCARDED"
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 0
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1
               /\ spaceReceiptRev' = 1 /\ baseRev' = 1 -> 6
          [] OTHER -> witnessStage`,
		target: `witnessStage = 6 /\ planMask = 7 /\ status = "DISCARDED"
          /\ sagaPhase = "ENTITIES_REGISTERED" /\ spaceEffectCount = 1
          /\ spaceReceiptRev = 1 /\ liveRequest = TRUE`,
	},
	{
		name: "saga_store_reconciliation_preserves_row",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 7 /\ current_rev = 1 /\ DirectCommit
               /\ current_rev' = 2 -> 1
          [] /\ witnessStage = 1 /\ planMask = 7 /\ current_rev = 2 /\ DirectCommit
               /\ current_rev' = 3 -> 2
          [] /\ witnessStage = 2 /\ planMask = 7 /\ current_rev = 3 /\ workingOps = 0
               /\ preflightRev = 0 /\ BeginApplyPreflight(3) /\ preflightRev' = 3 -> 3
          [] /\ witnessStage = 3 /\ planMask = 7 /\ preflightRev = 3 /\ StoreStartSaga
               /\ planEntityKey' = "Alpha" /\ sagaPhase' = "STARTED"
               /\ sagaOpID' = "A" /\ sagaOverlayRev' = 3 /\ startHeadRev' = 3 -> 4
          [] /\ witnessStage = 4 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ RegisterEntityEffect /\ alphaEntityCount' = 1 -> 5
          [] /\ witnessStage = 5 /\ planMask = 7 /\ sagaPhase = "STARTED"
               /\ CheckpointEntitiesRegistered /\ sagaPhase' = "ENTITIES_REGISTERED" -> 6
          [] /\ witnessStage = 6 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ SpaceMutationEffect /\ spaceEffectCount' = 1
               /\ spaceReceiptRev' = 1 -> 7
          [] /\ witnessStage = 7 /\ planMask = 7 /\ sagaPhase = "ENTITIES_REGISTERED"
               /\ CheckpointSpaceMutated /\ sagaPhase' = "SPACE_MUTATED"
               /\ appliedRevisionID' = 1 /\ recordedAppliedID' = 1 -> 8
          [] /\ witnessStage = 8 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ sagaOpID = "A" /\ sagaOverlayRev = 3 /\ appliedRevisionID = 1
               /\ AttemptRivalOpUpsert /\ sagaOpID' = "A" /\ sagaOverlayRev' = 3
               /\ sagaPhase' = "SPACE_MUTATED" /\ appliedRevisionID' = 1 -> 9
          [] /\ witnessStage = 9 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ sagaOpID = "A" /\ sagaOverlayRev = 3 /\ appliedRevisionID = 1
               /\ AttemptWrongRevUpsert /\ sagaOpID' = "A" /\ sagaOverlayRev' = 3
               /\ sagaPhase' = "SPACE_MUTATED" /\ appliedRevisionID' = 1 -> 10
          [] /\ witnessStage = 10 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ sagaOpID = "A" /\ sagaOverlayRev = 3 /\ appliedRevisionID = 1
               /\ AttemptZeroAppliedUpsert /\ sagaOpID' = "A" /\ sagaOverlayRev' = 3
               /\ sagaPhase' = "SPACE_MUTATED" /\ appliedRevisionID' = 1 -> 11
          [] /\ witnessStage = 11 /\ planMask = 7 /\ sagaPhase = "SPACE_MUTATED"
               /\ sagaOpID = "A" /\ sagaOverlayRev = 3 /\ appliedRevisionID = 1
               /\ AttemptConflictingAppliedUpsert /\ sagaOpID' = "A" /\ sagaOverlayRev' = 3
               /\ sagaPhase' = "SPACE_MUTATED" /\ appliedRevisionID' = 1 -> 12
          [] OTHER -> witnessStage`,
		target: `witnessStage = 12 /\ planMask = 7 /\ sagaOpID = "A"
          /\ sagaOverlayRev = 3 /\ sagaPhase = "SPACE_MUTATED"
          /\ appliedRevisionID = 1 /\ recordedAppliedID = 1 /\ current_rev = 3`,
	},
	{
		name: "soft_drift_apply_succeeds",
		stages: `CASE /\ witnessStage = 0 /\ planMask = 0 /\ status \in {"DRAFT", "PENDING_REVIEW"}
               /\ sagaPhase \in {"NONE", "FAILED"} /\ baseRev = 0 /\ ~HardConflict
               /\ ExternalBaseAdvanceDisjoint /\ baseRev' = 1 /\ ~HardConflict' -> 1
          [] /\ witnessStage = 1 /\ planMask = 0 /\ ~HardConflict /\ baseRev = 1
               /\ preflightRev = 0 /\ BeginApplyPreflight(current_rev)
               /\ preflightRev' = current_rev /\ softDrift' -> 2
          [] /\ witnessStage = 2 /\ planMask = 0 /\ preflightRev > 0 /\ softDrift
               /\ StoreStartSaga /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = preflightRev -> 3
          [] OTHER -> witnessStage`,
		target: `witnessStage = 3 /\ planMask = 0 /\ softDrift /\ status = "APPLIED"
          /\ sagaPhase = "COMPLETED"`,
	},
	{
		name:   "wiki_only_apply_skips_space_mutation",
		stages: `witnessStage`,
		target: `planMask = 4 /\ status = "APPLIED" /\ sagaPhase = "COMPLETED"
          /\ appliedRevisionID = 0 /\ spaceEffectCount = 0 /\ wikiEffectCount = 1
          /\ step3Crossed /\ wikiReceipt = 1`,
	},
	{
		name:   "empty_plan_apply_succeeds",
		stages: `witnessStage`,
		target: `planMask = 0 /\ status = "APPLIED" /\ sagaPhase = "COMPLETED"
          /\ appliedRevisionID = 0 /\ spaceEffectCount = 0 /\ wikiEffectCount = 0
          /\ alphaEntityCount = 0 /\ betaEntityCount = 0 /\ step3Crossed`,
	},
}

// Provenance witnesses run against the tiny self-contained fixtures below so
// the witness oracle itself is checked independently of the delivered model.
var overlayProvenanceWitnesses = []overlayWitness{
	{
		name: "rollback_v1_creates_v4",
		stages: `CASE witnessStage = 0 /\ current_rev = 1 /\ current_rev' = 2 -> 1
          [] witnessStage = 1 /\ current_rev = 2 /\ current_rev' = 3 -> 2
          [] witnessStage = 2 /\ current_rev = 3 /\ current_rev' = 4 ->
               IF /\ RollbackToRev(1) /\ restoredFromRev' = 1
                  /\ \A i \in 1..3 : history'[i] = history[i]
                  /\ history'[4] = history[1]
               THEN 3 ELSE 0
          [] OTHER -> witnessStage`,
		target: `witnessStage = 3 /\ current_rev = 4`,
	},
	{
		name: "step3_crash_resume_completes",
		stages: `CASE /\ witnessStage = 0 /\ hasSpaceMutation /\ ~HardConflict
               /\ sagaPhase = "ENTITIES_REGISTERED" /\ sagaPhase' = "SPACE_MUTATED"
               /\ ~crashAfterStep3 /\ ~resumed /\ baseRev' > baseRev
               /\ spaceMutationCount = 0 /\ spaceMutationCount' = 1
               /\ appliedRevisionID = 0 /\ appliedRevisionID' > 0
               /\ wikiApplyCount' = 0 /\ HardConflict' -> 1
          [] /\ witnessStage = 1 /\ ~crashAfterStep3 /\ crashAfterStep3'
               /\ ~resumed' /\ sagaPhase = "SPACE_MUTATED" /\ sagaPhase' = "SPACE_MUTATED"
               /\ HardConflict' /\ wikiApplyCount' = 0 /\ WitnessSameCommit -> 2
          [] /\ witnessStage = 2 /\ crashAfterStep3 /\ ~resumed /\ resumed'
               /\ sagaPhase = "SPACE_MUTATED" /\ sagaPhase' = "SPACE_MUTATED"
               /\ HardConflict /\ wikiApplyCount' = 0 /\ WitnessSameCommit
               /\ ResumeApply(sagaOverlayRev) -> 3
          [] /\ witnessStage \in 1..3 /\ (sagaPhase' = "FAILED" \/ ~WitnessSameCommit) -> 0
          [] OTHER -> witnessStage`,
		target: `witnessStage = 3 /\ sagaPhase = "COMPLETED" /\ status = "APPLIED"
           /\ entityRegCount = 1 /\ spaceMutationCount = 1 /\ wikiApplyCount = 1`,
	},
	{
		name: "soft_drift_apply_succeeds",
		stages: `CASE /\ witnessStage = 0 /\ status \in {"DRAFT", "PENDING_REVIEW"}
               /\ sagaPhase \notin {"STARTED", "ENTITIES_REGISTERED", "SPACE_MUTATED", "WIKI_AND_LINKS_APPLIED", "COMPLETED"}
               /\ UNCHANGED <<current_rev, sagaPhase, spaceMutationCount, wikiApplyCount>>
               /\ baseRev' > baseRev /\ ~HardConflict /\ ~HardConflict' -> 1
          [] /\ witnessStage = 1 /\ ~HardConflict /\ ~HardConflict' /\ current_rev' = current_rev
               /\ sagaPhase # "STARTED" /\ sagaPhase' = "STARTED"
               /\ sagaOverlayRev' = current_rev /\ softDrift' -> 2
          [] /\ witnessStage = 1 /\ (HardConflict \/ HardConflict' \/ current_rev' # current_rev
               \/ (sagaPhase' = "STARTED" /\ ~softDrift')) -> 0
          [] /\ witnessStage = 2 /\ (sagaPhase' = "FAILED" \/ sagaOverlayRev' # sagaOverlayRev) -> 0
          [] OTHER -> witnessStage`,
		target: `witnessStage = 2 /\ softDrift /\ status = "APPLIED" /\ sagaPhase = "COMPLETED"`,
	},
	{
		name:   "wiki_only_apply_skips_space_mutation",
		stages: `witnessStage`,
		target: `~hasSpaceMutation /\ status = "APPLIED" /\ sagaPhase = "COMPLETED"
           /\ appliedRevisionID = 0 /\ spaceMutationCount = 0 /\ wikiApplyCount = 1`,
	},
}

var overlayModuleEnd = regexp.MustCompile(`(?m)^[\t ]*={4,}[\t ]*\r?$`)

// Use INIT/NEXT in the witness config to include the extra variable in every
// transition while preserving the delivered cfg's constants and invariants.
func overlayWitnessConfig(t *testing.T, cfg string) string {
	t.Helper()
	masked := overlaySyntax(cfg)
	indices := overlaySyntaxTokens.FindAllStringIndex(masked, -1)
	counts := map[string]int{}
	for i := len(indices) - 2; i >= 0; i-- {
		start, end := indices[i][0], indices[i][1]
		word := masked[start:end]
		if word == "INIT" || word == "NEXT" || word == "SPECIFICATION" {
			counts[word]++
			cfg = cfg[:start] + cfg[indices[i+1][1]:]
		}
	}
	explicit := counts["INIT"] == 1 && counts["NEXT"] == 1 && counts["SPECIFICATION"] == 0
	spec := counts["INIT"] == 0 && counts["NEXT"] == 0 && counts["SPECIFICATION"] == 1
	if !explicit && !spec {
		t.Fatalf("expected INIT/NEXT or SPECIFICATION in OverlayLifecycle.cfg, got %v", counts)
	}
	return cfg + "\nINIT WitnessInit\nNEXT WitnessNext\nINVARIANT WitnessNotReached\n"
}

func verifyOverlayWitness(t *testing.T, opts tlcrunner.Options, witness overlayWitness) (*tlcrunner.Result, error) {
	t.Helper()
	tla := string(readOverlayFile(t, filepath.Join(opts.SpecDir, overlayName+".tla")))
	cfg := string(readOverlayFile(t, filepath.Join(opts.SpecDir, overlayName+".cfg")))
	if witness.toggle != "" {
		old := witness.toggle + " == TRUE"
		if strings.Count(tla, old) != 1 {
			t.Fatalf("expected one witness mutation target %q", old)
		}
		tla = strings.Replace(tla, old, witness.toggle+" == FALSE", 1)
	}
	if len(witness.omit) > 0 {
		cfg = omitOverlayInvariants(cfg, witness.omit...)
	}
	terminators := overlayModuleEnd.FindAllStringIndex(overlaySyntax(tla), -1)
	if len(terminators) == 0 {
		t.Fatal("OverlayLifecycle.tla missing module terminator")
	}
	end := terminators[len(terminators)-1][0]
	instrumentation := "\nVARIABLE witnessStage\n"
	if witness.name == "step3_crash_resume_completes" {
		instrumentation += `WitnessSameCommit ==
    /\ sagaOverlayRev = current_rev /\ sagaOverlayRev' = current_rev'
    /\ UNCHANGED <<current_rev, sagaOverlayRev, appliedRevisionID, spaceMutationCount>>
`
	}
	instrumentation += `WitnessInit == Init /\ witnessStage = 0` + "\n"
	instrumentation += `WitnessNext == Next /\ witnessStage' = (` + witness.stages + ")\n"
	instrumentation += "WitnessNotReached == ~(" + witness.target + ")\n"
	opts.SpecDir = t.TempDir()
	writeOverlayPair(t, opts.SpecDir, tla[:end]+instrumentation+tla[end:], overlayWitnessConfig(t, cfg))
	return tlcrunner.Verify(context.Background(), opts)
}

func TestOverlayLifecycleTLA_ReachabilityWitnesses(t *testing.T) {
	for _, witness := range overlayWitnesses {
		t.Run(witness.name, func(t *testing.T) {
			dir := requireOverlayLifecycleModel(t)
			_, err := verifyOverlayWitness(t, overlayOptions(dir, ensurePinnedJar(t)), witness)
			requireOverlayViolation(t, err, "WitnessNotReached")
		})
	}
}

func overlayForbiddenDependency(src string) string {
	words := overlaySyntaxTokens.FindAllString(overlaySyntax(src), -1)
	for i, word := range words {
		if word != "EXTENDS" && word != "INSTANCE" {
			continue
		}
		for j := i + 1; j < len(words); j += 2 {
			module := words[j]
			if slices.Contains(overlayL2Modules, module) || module == "DraftSession" || module == "ProcessSpawn" {
				return module
			}
			if word == "INSTANCE" || j+1 == len(words) || words[j+1] != "," {
				break
			}
		}
	}
	return ""
}

func copyOverlayRepoLock(t *testing.T) (string, []byte) {
	t.Helper()
	data := readOverlayFile(t, repoProofLockPath(t))
	path := filepath.Join(t.TempDir(), "proofs.lock.json")
	writeOverlayFile(t, path, data)
	return path, data
}

func readOverlayLock(t *testing.T, path string) tlcrunner.ProofLock {
	t.Helper()
	var lock tlcrunner.ProofLock
	if err := json.Unmarshal(readOverlayFile(t, path), &lock); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return lock
}

func writeOverlayLock(t *testing.T, path string, lock tlcrunner.ProofLock) {
	t.Helper()
	data, err := json.Marshal(lock)
	if err != nil {
		t.Fatalf("encode proof lock: %v", err)
	}
	writeOverlayFile(t, path, data)
}

// Verify resolves the env override before RuntimeBin. Disable both routes to
// a runtime so a miss fails before TLC can start or publish a new cache entry.
func overlayCacheHit(t *testing.T, opts tlcrunner.Options) (*tlcrunner.Result, error) {
	t.Helper()
	t.Setenv("ERYA_TLC_RUNTIME", "")
	opts.RuntimeBin = filepath.Join(t.TempDir(), "java")
	res, err := tlcrunner.Verify(context.Background(), opts)
	if err != nil {
		return nil, fmt.Errorf("expected %s cache hit without TLC: %w", opts.SpecName, err)
	}
	if res == nil || !res.CacheHit || res.RawOutput != "" {
		return nil, fmt.Errorf("expected %s cache hit without TLC: %+v", opts.SpecName, res)
	}
	return res, nil
}

func checkOverlaySiblings(t *testing.T, lockPath, jar string, before tlcrunner.ProofLock) error {
	t.Helper()
	after := readOverlayLock(t, lockPath)
	for _, name := range overlayL2Modules {
		want, had := before.Proofs[name]
		got, has := after.Proofs[name]
		if !had || !has || got != want {
			return fmt.Errorf("sibling proof %s changed: present before=%t after=%t; before=%+v after=%+v", name, had, has, want, got)
		}
		opts := tlcrunner.Options{
			SpecName: name, SpecDir: filepath.Dir(repoProofLockPath(t)), JarPath: jar, LockFile: lockPath,
		}
		if _, err := overlayCacheHit(t, opts); err != nil {
			return err
		}
	}
	return nil
}

func copyOverlayCRLF(t *testing.T, sourceDir, name string) string {
	t.Helper()
	out := t.TempDir()
	for _, ext := range []string{".tla", ".cfg"} {
		src := readOverlayFile(t, filepath.Join(sourceDir, name+ext))
		lf := bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		writeOverlayFile(t, filepath.Join(out, name+ext), bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n")))
	}
	return out
}

// TestOverlayLifecycleTLA_Adversarial maps the five mechanical probes:
// Probe 1: l2_zero_coupling_and_compose_cache_intact (sibling L2 proof cache).
// Probe 2: proof_lock_key_isolation_and_crlf_cache_hit (shared lock and normalized bytes).
// Probe 3: TestOverlayLifecycleTLA_NegativeControlMutations and TestOverlayLifecycleTLA_ReachabilityWitnesses.
// Probe 4: failed_mutation_preserves_lock (negative verification rollback purity).
// Probe 5: standalone_model_has_no_l2_or_generated_bypass (real model file boundary).
func TestOverlayLifecycleTLA_Adversarial(t *testing.T) {
	t.Run("standalone_model_has_no_l2_or_generated_bypass", func(t *testing.T) {
		for _, ext := range []string{".tla", ".cfg"} {
			generated := filepath.Join(filepath.Dir(repoProofLockPath(t)), overlayName+ext)
			if _, err := os.Lstat(generated); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s must remain outside generated/: %v", generated, err)
			}
		}
		t.Run("module_imports", func(t *testing.T) {
			dir := requireOverlayLifecycleModel(t)
			src := readOverlayFile(t, filepath.Join(dir, overlayName+".tla"))
			if dep := overlayForbiddenDependency(string(src)); dep != "" {
				t.Fatalf("OverlayLifecycle.tla must not depend on module %s", dep)
			}
		})
	})

	t.Run("l2_zero_coupling_and_compose_cache_intact", testOverlaySharedLock)

	t.Run("proof_lock_key_isolation_and_crlf_cache_hit", func(t *testing.T) {
		t.Run("checkout_line_endings_and_stale_lock", testOverlayCacheIsolation)
		t.Run("overlay_model", func(t *testing.T) {
			dir := requireOverlayLifecycleModel(t)
			opts := overlayOptions(copyOverlayCRLF(t, dir, overlayName), ensurePinnedJar(t))
			opts.LockFile, _ = copyOverlayRepoLock(t)
			if _, err := overlayCacheHit(t, opts); err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("failed_mutation_preserves_lock", func(t *testing.T) {
		dir := requireOverlayLifecycleModel(t)
		opts := overlayOptions(dir, ensurePinnedJar(t))
		lockPath, before := copyOverlayRepoLock(t)
		opts.LockFile = lockPath
		verifyOverlayMutation(t, opts, overlayMutations[0])
		if after := readOverlayFile(t, lockPath); !bytes.Equal(before, after) {
			t.Fatal("failed proof corrupted existing proof lock")
		}
	})
}

const overlayTinyTLA = `---- MODULE OverlayLifecycle ----
EXTENDS Naturals
VARIABLE rev
Init == rev = 1
Next == rev' = 2
vars == <<rev>>
Spec == Init /\ [][Next]_vars
EvalFailure == IF rev = 1 THEN TRUE ELSE <<rev>>[4] = 1
NoReviewApplyVersionSkew == rev = 1
NoPartialOrDuplicateApply == rev = 1
====
`

const overlayTinyCFG = "INIT Init\nNEXT Next\n"

func testOverlaySharedLock(t *testing.T) {
	opts := overlayOptions(t.TempDir(), ensurePinnedJar(t))
	writeOverlayPair(t, opts.SpecDir, overlayTinyTLA, overlayTinyCFG)
	opts.LockFile, _ = copyOverlayRepoLock(t)
	before := readOverlayLock(t, opts.LockFile)
	runFreshOverlayProof(t, opts) // Publish an Overlay entry alongside the existing L2 entries.
	if err := checkOverlaySiblings(t, opts.LockFile, opts.JarPath, before); err != nil {
		t.Fatal(err)
	}
	if _, err := overlayCacheHit(t, opts); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []bool{true, false} {
		name := "replace_actor_proof"
		if removed {
			name = "drop_compose_proof"
		}
		t.Run(name, func(t *testing.T) {
			bad := readOverlayLock(t, opts.LockFile)
			sibling := "Space"
			if removed {
				sibling = "EryaCluster"
				delete(bad.Proofs, sibling)
			} else {
				bad.Proofs[sibling] = bad.Proofs[overlayName]
			}
			path := filepath.Join(t.TempDir(), "proofs.lock.json")
			writeOverlayLock(t, path, bad)
			if err := checkOverlaySiblings(t, path, opts.JarPath, before); err == nil || !strings.Contains(err.Error(), sibling) {
				t.Fatalf("expected rejection of changed %s entry, got %v", sibling, err)
			}
		})
	}
}

func testOverlayCacheIsolation(t *testing.T) {
	jar := ensurePinnedJar(t)
	// Use a real repository proof so this regression runs before Overlay is delivered.
	const name = "DraftSession"
	dir := draftSessionSpecDir(t)
	lockPath, before := copyOverlayRepoLock(t)
	opts := tlcrunner.Options{SpecName: name, JarPath: jar, LockFile: lockPath}
	for _, input := range []string{"LF", "CRLF"} {
		t.Run(input, func(t *testing.T) {
			source := t.TempDir()
			for _, ext := range []string{".tla", ".cfg"} {
				data := readOverlayFile(t, filepath.Join(dir, name+ext))
				data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
				if input == "CRLF" {
					data = bytes.ReplaceAll(data, []byte("\n"), []byte("\r\n"))
				}
				writeOverlayFile(t, filepath.Join(source, name+ext), data)
			}
			opts.SpecDir = copyOverlayCRLF(t, source, name)
			if _, err := overlayCacheHit(t, opts); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("stale_copy_with_runtime_override", func(t *testing.T) {
		runtime, err := tlcrunner.DetectRuntime("")
		if err != nil {
			t.Fatal(err)
		}
		if inherited := strings.TrimSpace(os.Getenv("ERYA_TLC_RUNTIME")); inherited != "" {
			runtime = inherited
		}
		t.Setenv("ERYA_TLC_RUNTIME", runtime)
		opts.SpecDir = dir
		stale := readOverlayLock(t, lockPath)
		entry := stale.Proofs[name]
		entry.SHA256 = strings.Repeat("0", 64)
		stale.Proofs[name] = entry
		opts.LockFile = filepath.Join(t.TempDir(), "proofs.lock.json")
		writeOverlayLock(t, opts.LockFile, stale)
		staleBytes := readOverlayFile(t, opts.LockFile)
		var execErr *exec.Error
		if _, err := overlayCacheHit(t, opts); !errors.As(err, &execErr) || filepath.Base(execErr.Name) != "java" || !filepath.IsAbs(execErr.Name) {
			t.Fatalf("stale cache must fail at the disabled runtime without starting TLC: %v", err)
		}
		if !bytes.Equal(staleBytes, readOverlayFile(t, opts.LockFile)) || !bytes.Equal(before, readOverlayFile(t, repoProofLockPath(t))) {
			t.Fatal("cache-only miss rewrote a proof lock")
		}
	})
}

func TestOverlayLifecycleTLA_InputBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		tla, cfg, discover, wait bool
		missing                  string
	}{
		{name: "absent_pair_before_discovery", wait: true, missing: ".tla"},
		{name: "absent_pair_after_discovery", discover: true, missing: ".tla"},
		{name: "incomplete_tla_only", tla: true, missing: ".cfg"},
		{name: "incomplete_cfg_only", cfg: true, missing: ".tla"},
		{name: "complete_pair", tla: true, cfg: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := overlayOptions(dir, filepath.Join(dir, "unused.jar"))
			if tc.tla {
				writeOverlayFile(t, filepath.Join(dir, overlayName+".tla"), []byte(overlayTinyTLA))
			}
			if tc.cfg {
				writeOverlayFile(t, filepath.Join(dir, overlayName+".cfg"), []byte(overlayTinyCFG))
			}
			pending, err := overlayInputStatus(opts, func() bool { return tc.discover })
			if pending != tc.wait {
				t.Fatalf("pending = %t, want %t (err=%v)", pending, tc.wait, err)
			}
			if tc.missing != "" {
				var pe *os.PathError
				if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pe) || pe.Path != filepath.Join(dir, overlayName+tc.missing) {
					t.Fatalf("expected Verify's missing %s result, got %v", tc.missing, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			opts.JarPath = ensurePinnedJar(t)
			runFreshOverlayProof(t, opts)
		})
	}
}

func TestOverlayLifecycleTLA_CounterexampleOracle(t *testing.T) {
	const name = "NoReviewApplyVersionSkew"
	for _, tc := range []struct {
		name, checked, diagnostic string
		evalErr, want             bool
	}{
		{"real_violation", name, "Error: Invariant " + name + " is violated.", false, true},
		{"undefined_lookup", name, "Error: Evaluating invariant " + name + " failed.", true, false},
		{"different_invariant", "NoPartialOrDuplicateApply", "Error: Invariant NoPartialOrDuplicateApply is violated.", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := overlayOptions(t.TempDir(), ensurePinnedJar(t))
			tla := overlayTinyTLA
			if tc.evalErr {
				tla = strings.Replace(tla, name+" == rev = 1", name+" == EvalFailure", 1)
			}
			writeOverlayPair(t, opts.SpecDir, tla, overlayTinyCFG+"INVARIANT "+tc.checked+"\n")
			lockPath, before := copyOverlayRepoLock(t)
			opts.LockFile = lockPath
			_, err := tlcrunner.Verify(context.Background(), opts)
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) || !strings.Contains(err.Error(), "State 2:") {
				t.Fatalf("expected TLC diagnostic %q with a state trace, got %v", tc.diagnostic, err)
			}
			if got := overlayInvariantViolated(err, name); got != tc.want {
				t.Fatalf("violation oracle = %t, want %t from: %v", got, tc.want, err)
			}
			if !bytes.Equal(before, readOverlayFile(t, lockPath)) {
				t.Fatal("failed TLC run changed the preexisting lock")
			}
		})
	}
}

func TestOverlayLifecycleTLA_PositiveProofContract(t *testing.T) {
	const grouped = `SPECIFICATION Spec
INVARIANTS NoReviewApplyVersionSkew NoPartialOrDuplicateApply
  DiscardedNeverApplies DiscardSagaFence
  RollbackPreservesHistory SagaRowReconciliation
  NoApplyWithUncommittedWorking
`
	const last = "NoApplyWithUncommittedWorking"
	for _, tc := range []struct {
		name, cfg string
		missing   []string
	}{
		{"active_group", grouped, nil},
		{"comment_only", strings.Replace(grouped, last, `\* INVARIANT `+last, 1), []string{last}},
		{"longer_name", strings.Replace(grouped, last, last+"Extra", 1), []string{last}},
		{"declared_as_property", strings.Replace(grouped, last, "PROPERTY "+last, 1), []string{last}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := missingOverlayInvariants(tc.cfg); !slices.Equal(got, tc.missing) {
				t.Fatalf("missing invariants = %v, want %v", got, tc.missing)
			}
		})
	}
	for _, distinct := range []int64{0, 199_999, 200_000} {
		t.Run(strconv.FormatInt(distinct, 10)+"_distinct_states", func(t *testing.T) {
			err := checkFreshOverlayProof(&tlcrunner.Result{
				DistinctStates: distinct, StatesGenerated: distinct + 1,
				RawOutput: "Model checking completed. No error has been found.",
			})
			if (err == nil) != (distinct == 199_999) {
				t.Fatalf("unexpected fresh-proof decision at %d distinct states: %v", distinct, err)
			}
		})
	}
}

func TestOverlayLifecycleTLA_ModuleDependencyOracle(t *testing.T) {
	for _, tc := range []struct{ name, source, forbidden string }{
		{"extends_space", "EXTENDS Naturals, Space", "Space"},
		{"extends_multiline", "EXTENDS Naturals, \\* standalone dependencies\n SpaceCatalog", "SpaceCatalog"},
		{"named_instance", "PL == INSTANCE PeerLink", "PeerLink"},
		{"unnamed_instance", "INSTANCE WorkerTicket", "WorkerTicket"},
		{"compose_module", "INSTANCE EryaCluster", "EryaCluster"},
		{"event_journal", "EXTENDS EventJournal", "EventJournal"},
		{"comments", "EXTENDS Naturals \\* INSTANCE Space\n(* ignored (* EXTENDS Space *) *)", ""},
		{"distinct_identifier", "EXTENDS SpaceMath\n PL == INSTANCE PeerLinkHelper", ""},
		{"quoted_text", `Text == "INSTANCE Space"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := overlayForbiddenDependency(tc.source); got != tc.forbidden {
				t.Fatalf("forbidden dependency = %q, want %q", got, tc.forbidden)
			}
		})
	}
}

const overlayRollbackFixture = `---- MODULE OverlayLifecycle ----
EXTENDS Naturals, Sequences
CONSTANT RestoreByEdit
VARIABLES current_rev, history, restoredFromRev
Init == current_rev = 1 /\ history = <<1>> /\ restoredFromRev = 0
AppendRev(value) == current_rev' = current_rev + 1 /\ history' = Append(history, value)
RollbackToRev(target) == current_rev = 3 /\ AppendRev(history[target]) /\ restoredFromRev' = target
Edit == /\ restoredFromRev' = 0
        /\ \/ (current_rev < 3 /\ AppendRev(current_rev + 1))
           \/ (current_rev = 3 /\ RestoreByEdit /\ AppendRev(1))
Next == \/ Edit \/ (~RestoreByEdit /\ RollbackToRev(1))
        \/ (current_rev = 4 /\ UNCHANGED <<current_rev, history, restoredFromRev>>)
====
`

const overlayReplayFixture = `---- MODULE OverlayLifecycle ----
EXTENDS Naturals
CONSTANTS HasMutation, RecheckConflict, WrongRev, DuplicateWrite, TakeCrash
VARIABLE pc
Init == pc = 0
hasSpaceMutation == HasMutation
current_rev == 3
sagaOverlayRev == 3
entityRegCount == IF pc >= 1 THEN 1 ELSE 0
spaceMutationCount == IF pc < 2 \/ ~hasSpaceMutation THEN 0 ELSE IF pc = 5 /\ DuplicateWrite THEN 2 ELSE 1
appliedRevisionID == IF spaceMutationCount = 0 THEN 0 ELSE 1
wikiApplyCount == IF pc = 5 THEN 1 ELSE 0
baseRev == IF appliedRevisionID = 0 THEN 0 ELSE 1
HardConflict == baseRev > 0
crashAfterStep3 == TakeCrash /\ pc >= 3
resumed == TakeCrash /\ pc >= 4
sagaPhase == CASE pc = 0 -> "STARTED" [] pc = 1 -> "ENTITIES_REGISTERED"
                 [] pc \in 2..4 -> "SPACE_MUTATED" [] OTHER -> "COMPLETED"
status == IF pc = 5 THEN "APPLIED" ELSE "DRAFT"
ResumeApply(rev) == pc = 3 /\ rev = (IF WrongRev THEN 2 ELSE sagaOverlayRev)
                 /\ (~RecheckConflict \/ ~HardConflict) /\ pc' = 4
Next == \/ (pc < 2 /\ pc' = pc + 1)
        \/ (pc = 2 /\ TakeCrash /\ pc' = 3)
        \/ ResumeApply(2) \/ ResumeApply(3)
        \/ (pc = 4 \/ (pc = 2 /\ ~TakeCrash)) /\ pc' = 5
        \/ (pc \in {3, 5} /\ UNCHANGED pc)
====
`

const overlayDriftFixture = `---- MODULE OverlayLifecycle ----
EXTENDS Naturals
CONSTANT DriftKind
VARIABLE pc
Init == pc = 0
baseRev == IF pc >= 1 /\ DriftKind # 0 THEN 1 ELSE 0
HardConflict == baseRev > 0 /\ DriftKind = 2
current_rev == 3
sagaOverlayRev == IF pc >= 2 THEN 3 ELSE 0
spaceMutationCount == 0
wikiApplyCount == IF pc >= 3 THEN 1 ELSE 0
softDrift == pc >= 2
sagaPhase == CASE pc < 2 -> "NONE" [] pc = 2 -> "STARTED" [] OTHER -> "COMPLETED"
status == IF pc >= 3 THEN "APPLIED" ELSE "DRAFT"
Next == IF pc < 3 THEN pc' = pc + 1 ELSE UNCHANGED pc
vars == <<pc>>
Spec == Init /\ [][Next]_vars
====
`

func TestOverlayLifecycleTLA_WitnessProvenance(t *testing.T) {
	const replay = "CONSTANTS HasMutation = TRUE RecheckConflict = FALSE WrongRev = FALSE DuplicateWrite = FALSE TakeCrash = TRUE\n"
	const drift = "SPECIFICATION Spec\nCONSTANT DriftKind = "
	for _, tc := range []struct {
		name, tla, cfg, witness string
		reached                 bool
	}{
		{"rollback_preserves_three_snapshots", overlayRollbackFixture, overlayTinyCFG + "CONSTANT RestoreByEdit = FALSE", "rollback_v1_creates_v4", true},
		{"edit_restores_v1_but_is_not_rollback", overlayRollbackFixture, overlayTinyCFG + "CONSTANT RestoreByEdit = TRUE", "rollback_v1_creates_v4", false},
		{"nonempty_step3_crash_same_rev_replay", overlayReplayFixture, overlayTinyCFG + replay, "step3_crash_resume_completes", true},
		{"wiki_only_replay_does_not_self_conflict", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "HasMutation = TRUE", "HasMutation = FALSE", 1), "step3_crash_resume_completes", false},
		{"wrong_revision_replay", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "WrongRev = FALSE", "WrongRev = TRUE", 1), "step3_crash_resume_completes", false},
		{"fresh_conflict_check_blocks_replay", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "RecheckConflict = FALSE", "RecheckConflict = TRUE", 1), "step3_crash_resume_completes", false},
		{"duplicate_effect_on_completion", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "DuplicateWrite = FALSE", "DuplicateWrite = TRUE", 1), "step3_crash_resume_completes", false},
		{"completion_without_crash", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "TakeCrash = TRUE", "TakeCrash = FALSE", 1), "step3_crash_resume_completes", false},
		{"disjoint_base_advance", overlayDriftFixture, drift + "1", "soft_drift_apply_succeeds", true},
		{"unchanged_base_is_not_drift", overlayDriftFixture, drift + "0", "soft_drift_apply_succeeds", false},
		{"overlapping_base_advance_is_hard_conflict", overlayDriftFixture, drift + "2", "soft_drift_apply_succeeds", false},
		{"wiki_only_completes_without_space_revision", overlayReplayFixture, overlayTinyCFG + strings.Replace(replay, "HasMutation = TRUE", "HasMutation = FALSE", 1), "wiki_only_apply_skips_space_mutation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := slices.IndexFunc(overlayProvenanceWitnesses, func(w overlayWitness) bool { return w.name == tc.witness })
			if idx < 0 {
				t.Fatalf("unknown provenance witness %s", tc.witness)
			}
			opts := overlayOptions(t.TempDir(), ensurePinnedJar(t))
			writeOverlayPair(t, opts.SpecDir, tc.tla, tc.cfg)
			res, err := verifyOverlayWitness(t, opts, overlayProvenanceWitnesses[idx])
			if tc.reached {
				requireOverlayViolation(t, err, "WitnessNotReached")
			} else if err != nil {
				t.Fatalf("expected TLC to finish with no witness, got %v", err)
			} else if err := checkFreshOverlayProof(res); err != nil {
				t.Fatal(err)
			}
		})
	}
}
