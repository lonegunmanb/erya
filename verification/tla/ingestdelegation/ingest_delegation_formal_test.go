//go:build formal

package ingestdelegation_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

const (
	modelName = "IngestDelegation"
)

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from %s", dir)
		}
		dir = parent
	}
}

func specDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(findRepoRoot(t), "verification", "tla", "ingestdelegation")
}

func modelArtifact(dir string) tlcrunner.ModelArtifact {
	return tlcrunner.ModelArtifact{
		Name:    modelName,
		Kind:    "standalone",
		Dir:     dir,
		TLAFile: filepath.Join(dir, modelName+".tla"),
		CFGFile: filepath.Join(dir, modelName+".cfg"),
	}
}

// newRealRunner leaves MaxHeap and Workers empty so nib/tlcrunner honors
// SOFA_TLC_MAX_HEAP and SOFA_TLC_WORKERS (or its pinned defaults).
func newRealRunner(t *testing.T) *tlcrunner.Runner {
	t.Helper()
	return &tlcrunner.Runner{RepoRoot: findRepoRoot(t)}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func verifyProofLock(t *testing.T) {
	t.Helper()
	lockPath := filepath.Join(findRepoRoot(t), "verification", "tla", "generated", "proofs.lock.json")
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read shared proofs.lock.json: %v", err)
	}
	var lock struct {
		Version int                        `json:"version"`
		Proofs  map[string]json.RawMessage `json:"proofs"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatalf("parse shared proofs.lock.json: %v", err)
	}
	if lock.Version != 1 || len(lock.Proofs) == 0 {
		t.Fatalf("shared proofs.lock.json has version=%d proofs=%d", lock.Version, len(lock.Proofs))
	}
}

func TestIngestDelegationTLA_Positive(t *testing.T) {
	dir := specDir(t)
	verifyProofLock(t)
	cfg := readFile(t, filepath.Join(dir, modelName+".cfg"))
	for _, want := range []string{
		"INVARIANT TypeOK",
		"INVARIANT TerminalRevocationObligation",
		"INVARIANT NoLeakedTentativeDelegation",
		"INVARIANT RunningTaskNeverPrematurelyRevoked",
		"PROPERTY DelegationRevokedOnEveryTerminalPath",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("%s.cfg missing %q", modelName, want)
		}
	}

	runner := newRealRunner(t)
	res, err := runner.Verify(context.Background(), modelArtifact(dir))
	if err != nil {
		t.Fatalf("nib/tlcrunner failed to execute TLC: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("TLC rejected positive model (exit %d)\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	output := res.Stdout + "\n" + res.Stderr
	if !strings.Contains(output, "No error has been found") {
		t.Fatalf("TLC did not report a successful proof\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	if res.DistinctStates <= 0 {
		t.Fatalf("TLC reported %d distinct states; expected a real state-space exploration", res.DistinctStates)
	}
	t.Logf("positive TLC proof: distinct_states=%d duration=%s", res.DistinctStates, res.Duration)
}

func TestIngestDelegationTLA_NegativeControls(t *testing.T) {
	cases := []struct {
		name       string
		oldToken   string
		newToken   string
		wantOutput string
	}{
		{
			name:       "terminal_revocation_enforcement_disabled",
			oldToken:   "EnforceTerminalRevocation == TRUE",
			newToken:   "EnforceTerminalRevocation == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "revoke_on_success_disabled",
			oldToken:   "RevokeOnSuccess == TRUE",
			newToken:   "RevokeOnSuccess == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "revoke_on_failure_disabled",
			oldToken:   "RevokeOnFailure == TRUE",
			newToken:   "RevokeOnFailure == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "revoke_on_cancel_disabled",
			oldToken:   "RevokeOnCancel == TRUE",
			newToken:   "RevokeOnCancel == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "revocation_loop_disabled",
			oldToken:   "AllowRevocationLoop == TRUE",
			newToken:   "AllowRevocationLoop == FALSE",
			wantOutput: "Temporal properties were violated.",
		},
		{
			name:       "wait_task_reconnect_drops_revocation",
			oldToken:   "RevokeOnWaitReconnect == TRUE",
			newToken:   "RevokeOnWaitReconnect == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "restart_retry_drops_revocation",
			oldToken:   "RevokeOnRestartRetry == TRUE",
			newToken:   "RevokeOnRestartRetry == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "restart_reconcile_drops_revocation",
			oldToken:   "RevokeOnRestartReconcile == TRUE",
			newToken:   "RevokeOnRestartReconcile == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "unused_tentative_delegation_not_revoked",
			oldToken:   "RevokeUnusedTentative == TRUE",
			newToken:   "RevokeUnusedTentative == FALSE",
			wantOutput: "Invariant TerminalRevocationObligation is violated.",
		},
		{
			name:       "premature_revocation_during_v1_v2_self_repair",
			oldToken:   "PrematureRevokeDuringSelfRepair == FALSE",
			newToken:   "PrematureRevokeDuringSelfRepair == TRUE",
			wantOutput: "Invariant RunningTaskNeverPrematurelyRevoked is violated.",
		},
		{
			name:       "premature_revocation_during_transient_reconnect",
			oldToken:   "PrematureRevokeDuringReconnect == FALSE",
			newToken:   "PrematureRevokeDuringReconnect == TRUE",
			wantOutput: "Invariant RunningTaskNeverPrematurelyRevoked is violated.",
		},
	}

	runner := newRealRunner(t)
	srcDir := specDir(t)
	srcTLA := readFile(t, filepath.Join(srcDir, modelName+".tla"))
	srcCFG := readFile(t, filepath.Join(srcDir, modelName+".cfg"))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Count(srcTLA, tc.oldToken) != 1 {
				t.Fatalf("mutation target %q must occur exactly once in %s.tla", tc.oldToken, modelName)
			}
			mutated := strings.Replace(srcTLA, tc.oldToken, tc.newToken, 1)
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, modelName+".tla"), mutated)
			writeFile(t, filepath.Join(dir, modelName+".cfg"), srcCFG)

			res, err := runner.Verify(context.Background(), modelArtifact(dir))
			if err != nil {
				t.Fatalf("nib/tlcrunner failed to execute TLC for mutation %q: %v", tc.name, err)
			}
			if res.ExitCode == 0 {
				t.Fatalf("negative control %q unexpectedly passed TLC (exit 0)\nstdout:\n%s\nstderr:\n%s", tc.name, res.Stdout, res.Stderr)
			}
			output := res.Stdout + "\n" + res.Stderr
			if !strings.Contains(output, tc.wantOutput) {
				t.Fatalf("negative control %q exited %d but did not report %q\nstdout:\n%s\nstderr:\n%s", tc.name, res.ExitCode, tc.wantOutput, res.Stdout, res.Stderr)
			}
			if strings.Contains(output, "Parsing or semantic analysis failed") {
				t.Fatalf("negative control %q failed due to syntax/semantic error instead of property violation\nstdout:\n%s\nstderr:\n%s", tc.name, res.Stdout, res.Stderr)
			}
			t.Logf("negative control %q rejected by TLC: exit=%d (%s)", tc.name, res.ExitCode, tc.wantOutput)
		})
	}
}

type recordingRunner struct {
	args []string
}

func (r *recordingRunner) Run(_ context.Context, _ string, _ string, args ...string) ([]byte, []byte, int, error) {
	r.args = append([]string(nil), args...)
	return []byte("1234 distinct states found"), nil, 0, nil
}

func (r *recordingRunner) LookPath(file string) (string, error) {
	return file, nil
}

func TestIngestDelegationFormalRunnerRespectsEnv(t *testing.T) {
	verifyProofLock(t)
	t.Setenv(tlcrunner.MaxHeapEnv, "1536m")
	t.Setenv(tlcrunner.WorkersEnv, "2")

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools", "tla"), 0o755); err != nil {
		t.Fatalf("mkdir fake jar dir: %v", err)
	}
	writeFile(t, filepath.Join(root, tlcrunner.JarRelPath), "fake jar for argument capture")

	rec := &recordingRunner{}
	runner := &tlcrunner.Runner{
		RepoRoot: root,
		Cmd:      rec,
		Runtime:  tlcrunner.ContainerRuntime{Name: "java", Path: "java", Local: true},
	}
	if _, err := runner.Verify(context.Background(), modelArtifact(specDir(t))); err != nil {
		t.Fatalf("Verify with recording runner: %v", err)
	}
	if !slices.Contains(rec.args, "-Xmx1536m") {
		t.Fatalf("java args missing SOFA_TLC_MAX_HEAP override: %v", rec.args)
	}
	workerIdx := slices.Index(rec.args, "-workers")
	if workerIdx < 0 || workerIdx+1 >= len(rec.args) || rec.args[workerIdx+1] != "2" {
		t.Fatalf("java args missing SOFA_TLC_WORKERS override: %v", rec.args)
	}
}
