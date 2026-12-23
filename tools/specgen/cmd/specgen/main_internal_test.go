package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

func TestRun_FreshOutputCreationModesHonorUmask(t *testing.T) {
	specPath := filepath.Join("..", "..", "testdata", "worker_ticket_spec.go")
	root := t.TempDir()
	goOut := filepath.Join(root, "go-out")
	tlaOut := filepath.Join(root, "tla-out")
	var stderr bytes.Buffer
	if code := run([]string{"--spec", specPath, "--go-out", goOut, "--tla-out", tlaOut}, &stderr); code != 0 {
		t.Fatalf("run failed (%d): %s", code, stderr.String())
	}

	if runtime.GOOS != "windows" {
		wantTLAFileMode := probeCreationMode(t, false, 0o644)
		wantTLADirMode := probeCreationMode(t, true, 0o755)
		wantGoFileMode := probeCreationMode(t, false, 0o600)
		wantGoDirMode := probeCreationMode(t, true, 0o750)
		for _, name := range []string{"WorkerTicket.tla", "WorkerTicket.cfg"} {
			info, err := os.Stat(filepath.Join(tlaOut, name))
			if err != nil {
				t.Fatalf("stat generated %s: %v", name, err)
			}
			if got := info.Mode().Perm(); got != wantTLAFileMode {
				t.Fatalf("generated %s mode = %04o, want creation mode %04o under current umask", name, got, wantTLAFileMode)
			}
		}
		tlaDirInfo, err := os.Stat(tlaOut)
		if err != nil {
			t.Fatalf("stat TLA output dir: %v", err)
		}
		if got := tlaDirInfo.Mode().Perm(); got != wantTLADirMode {
			t.Fatalf("TLA output dir mode = %04o, want creation mode %04o under current umask", got, wantTLADirMode)
		}
		goDirInfo, err := os.Stat(goOut)
		if err != nil {
			t.Fatalf("stat Go output dir: %v", err)
		}
		if got := goDirInfo.Mode().Perm(); got != wantGoDirMode {
			t.Fatalf("Go output dir mode = %04o, want creation mode %04o under current umask", got, wantGoDirMode)
		}
		entries, err := os.ReadDir(goOut)
		if err != nil {
			t.Fatalf("read Go output dir: %v", err)
		}
		if len(entries) == 0 {
			t.Fatal("expected generated Go outputs")
		}
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				t.Fatalf("stat generated Go file %s: %v", entry.Name(), err)
			}
			if got := info.Mode().Perm(); got != wantGoFileMode {
				t.Fatalf("generated Go file %s mode = %04o, want creation mode %04o under current umask", entry.Name(), got, wantGoFileMode)
			}
		}
	}
}

func probeCreationMode(t *testing.T, isDir bool, mode os.FileMode) os.FileMode {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mode-probe")
	if isDir {
		if err := os.Mkdir(path, mode); err != nil {
			t.Fatalf("create directory mode probe: %v", err)
		}
	} else if err := os.WriteFile(path, []byte("probe"), mode); err != nil {
		t.Fatalf("create file mode probe: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat mode probe: %v", err)
	}
	return info.Mode().Perm()
}

func TestRun_PreservesPrivateExistingOutputDirectoryPermissions(t *testing.T) {
	specPath := filepath.Join("..", "..", "testdata", "worker_ticket_spec.go")
	tlaOut := filepath.Join(t.TempDir(), "tla-out")
	if err := os.MkdirAll(tlaOut, 0o750); err != nil {
		t.Fatalf("prepare TLA output dir: %v", err)
	}
	if err := os.Chmod(tlaOut, 0o700); err != nil {
		t.Fatalf("tighten TLA output dir: %v", err)
	}
	unrelated := filepath.Join(tlaOut, "build-notes.txt")
	if err := os.WriteFile(unrelated, []byte("private notes"), 0o600); err != nil {
		t.Fatalf("prepare unrelated file: %v", err)
	}
	if err := os.Chmod(unrelated, 0o644); err != nil {
		t.Fatalf("set unrelated file mode: %v", err)
	}
	for _, name := range []string{"WorkerTicket.tla", "WorkerTicket.cfg"} {
		path := filepath.Join(tlaOut, name)
		if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
			t.Fatalf("prepare %s: %v", name, err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatalf("tighten %s: %v", name, err)
		}
	}

	var stderr bytes.Buffer
	if code := run([]string{"--spec", specPath, "--tla-out", tlaOut}, &stderr); code != 0 {
		t.Fatalf("run failed (%d): %s", code, stderr.String())
	}

	generated, err := os.ReadFile(filepath.Join(tlaOut, "WorkerTicket.tla"))
	if err != nil {
		t.Fatalf("read generated model: %v", err)
	}
	if !strings.Contains(string(generated), "WorkerTicket") {
		t.Fatalf("generated model missing module content: %q", generated)
	}
	if runtime.GOOS == "windows" {
		return
	}
	dirInfo, err := os.Stat(tlaOut)
	if err != nil {
		t.Fatalf("stat TLA output dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("existing caller output dir mode = %04o, want preserved 0700", got)
	}
	unrelatedInfo, err := os.Stat(unrelated)
	if err != nil {
		t.Fatalf("stat unrelated file: %v", err)
	}
	if got := unrelatedInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("unrelated file mode = %04o, want unchanged 0644", got)
	}
	for _, name := range []string{"WorkerTicket.tla", "WorkerTicket.cfg"} {
		info, err := os.Stat(filepath.Join(tlaOut, name))
		if err != nil {
			t.Fatalf("stat generated %s: %v", name, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("pre-existing %s mode = %04o, want preserved 0600", name, got)
		}
	}
}

func TestRun_PreservesSharedWritableOutputModes(t *testing.T) {
	specPath := filepath.Join("..", "..", "testdata", "worker_ticket_spec.go")
	tlaOut := filepath.Join(t.TempDir(), "tla-out")
	if err := os.MkdirAll(tlaOut, 0o750); err != nil {
		t.Fatalf("prepare TLA output dir: %v", err)
	}
	if err := os.Chmod(tlaOut, 0o775); err != nil {
		t.Fatalf("set shared output dir mode: %v", err)
	}
	existing := filepath.Join(tlaOut, "WorkerTicket.tla")
	if err := os.WriteFile(existing, []byte("stale"), 0o640); err != nil {
		t.Fatalf("prepare existing model: %v", err)
	}
	if err := os.Chmod(existing, 0o640); err != nil {
		t.Fatalf("set shared model mode: %v", err)
	}

	var stderr bytes.Buffer
	if code := run([]string{"--spec", specPath, "--tla-out", tlaOut}, &stderr); code != 0 {
		t.Fatalf("run failed (%d): %s", code, stderr.String())
	}
	generated, err := os.ReadFile(existing)
	if err != nil {
		t.Fatalf("read generated model: %v", err)
	}
	if !strings.Contains(string(generated), "WorkerTicket") {
		t.Fatalf("generated model missing module content: %q", generated)
	}
	if _, err := os.Stat(filepath.Join(tlaOut, "WorkerTicket.cfg")); err != nil {
		t.Fatalf("stat generated config: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	dirInfo, err := os.Stat(tlaOut)
	if err != nil {
		t.Fatalf("stat shared output dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o775 {
		t.Fatalf("existing shared output dir mode = %04o, want preserved 0775", got)
	}
	modelInfo, err := os.Stat(existing)
	if err != nil {
		t.Fatalf("stat existing model: %v", err)
	}
	if got := modelInfo.Mode().Perm(); got != 0o640 {
		t.Fatalf("pre-existing model mode = %04o, want preserved 0640", got)
	}
}

func TestRun_VerifyCacheHitAvoidsSharedSpecStaging(t *testing.T) {
	specPath := filepath.Join("..", "..", "testdata", "worker_ticket_spec.go")
	root := t.TempDir()
	tlaOut := filepath.Join(root, "private-out")
	if err := os.MkdirAll(tlaOut, 0o750); err != nil {
		t.Fatalf("prepare private output dir: %v", err)
	}
	if err := os.Chmod(tlaOut, 0o700); err != nil {
		t.Fatalf("tighten private output dir: %v", err)
	}
	var first bytes.Buffer
	if code := run([]string{"--spec", specPath, "--tla-out", tlaOut}, &first); code != 0 {
		t.Fatalf("generate TLA failed (%d): %s", code, first.String())
	}
	jarPath, err := filepath.Abs(tla2tools.ResolveJarPath(filepath.Join("..", "..", "..", "..", "tools", "tla", "tla2tools.jar")))
	if err != nil {
		t.Fatalf("resolve pinned jar path: %v", err)
	}
	if _, err := os.Stat(jarPath); err != nil {
		t.Fatalf("pinned tla2tools.jar missing at %s: %v", jarPath, err)
	}
	tlaBytes, err := os.ReadFile(filepath.Join(tlaOut, "WorkerTicket.tla"))
	if err != nil {
		t.Fatalf("read generated model: %v", err)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(tlaOut, "WorkerTicket.cfg"))
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	fingerprint := tlcrunner.ComputeFingerprint(tlaBytes, cfgBytes, tlcrunner.PinnedTLA2ToolsSHA256)
	lockPath := filepath.Join(root, "proofs.lock.json")
	raw, err := json.MarshalIndent(tlcrunner.ProofLock{
		Version: 1,
		Proofs: map[string]tlcrunner.ProofEntry{
			"WorkerTicket": {
				SpecName:      "WorkerTicket",
				SHA256:        fingerprint,
				VerifiedAtUTC: "2026-12-19T00:00:00Z",
			},
		},
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal lock fixture: %v", err)
	}
	if err := os.WriteFile(lockPath, raw, 0o600); err != nil {
		t.Fatalf("write lock fixture: %v", err)
	}
	missingTemp := filepath.Join(root, "missing-tmp")
	t.Setenv("TMPDIR", missingTemp)
	t.Setenv("TMP", missingTemp)
	t.Setenv("TEMP", missingTemp)

	var verifyOut bytes.Buffer
	code := verifyGeneratedTLA("WorkerTicket", cliFlags{
		tlaOut:   tlaOut,
		verify:   true,
		lockFile: lockPath,
		jarPath:  jarPath,
	}, &verifyOut)
	if code != 0 {
		t.Fatalf("cache-hit verification failed (%d): %s", code, verifyOut.String())
	}
	if !strings.Contains(verifyOut.String(), "cacheHit=true") {
		t.Fatalf("expected cache hit output, got: %s", verifyOut.String())
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(tlaOut)
		if err != nil {
			t.Fatalf("stat caller output dir: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Fatalf("caller output dir mode changed to %04o, want private 0700", got)
		}
	}
}
