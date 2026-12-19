package tlcrunner_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return root
}

func testdataDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "internal", "tlcrunner", "testdata")
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

func ensurePinnedJar(t *testing.T) string {
	t.Helper()
	root := repoRoot(t)
	jarPath := filepath.Join(root, "tools", "tla", "tla2tools.jar")
	if got, err := fileSHA256(jarPath); err == nil && got == tlcrunner.PinnedTLA2ToolsSHA256 {
		return jarPath
	}

	for _, shell := range []string{"pwsh", "powershell"} {
		bin, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		script := filepath.Join(root, "scripts", "fetch-tla2tools.ps1")
		cmd := exec.Command(bin, "-NoProfile", "-File", script)
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			t.Fatalf("fetch-tla2tools.ps1 failed: %v\n%s", runErr, out)
		}
		got, err := fileSHA256(jarPath)
		if err != nil || got != tlcrunner.PinnedTLA2ToolsSHA256 {
			t.Fatalf("fetch script did not produce pinned jar at %s: sha=%s err=%v", jarPath, got, err)
		}
		return jarPath
	}

	t.Skipf("pinned tla2tools.jar missing at %s and no PowerShell available to run scripts/fetch-tla2tools.ps1", jarPath)
	return ""
}

func writeCRLFSpecCopy(t *testing.T, specName string) string {
	t.Helper()
	srcDir := testdataDir(t)
	dstDir := t.TempDir()
	for _, ext := range []string{".tla", ".cfg"} {
		raw, err := os.ReadFile(filepath.Join(srcDir, specName+ext))
		if err != nil {
			t.Fatalf("read fixture %s%s: %v", specName, ext, err)
		}
		crlf := strings.ReplaceAll(string(raw), "\n", "\r\n")
		if err := os.WriteFile(filepath.Join(dstDir, specName+ext), []byte(crlf), 0o644); err != nil {
			t.Fatalf("write CRLF fixture %s%s: %v", specName, ext, err)
		}
	}
	return dstDir
}

func writeLockEntry(t *testing.T, path, specName, fingerprint string, generated, distinct int64) {
	t.Helper()
	lock := tlcrunner.ProofLock{
		Version: 1,
		Proofs: map[string]tlcrunner.ProofEntry{
			specName: {
				SpecName:        specName,
				SHA256:          fingerprint,
				StatesGenerated: generated,
				DistinctStates:  distinct,
				VerifiedAtUTC:   "2026-12-19T00:00:00Z",
			},
		},
	}
	raw, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatalf("marshal lock: %v", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}
}

func TestComputeFingerprint_CRLFNormalization(t *testing.T) {
	t.Parallel()

	tlaLF := []byte("---- MODULE Demo ----\nEXTENDS Naturals\nVARIABLE n\nInit == n = 0\n====\n")
	cfgLF := []byte("SPECIFICATION Spec\nINVARIANT Range\n")
	tlaCRLF := []byte(strings.ReplaceAll(string(tlaLF), "\n", "\r\n"))
	cfgCRLF := []byte(strings.ReplaceAll(string(cfgLF), "\n", "\r\n"))
	jarSHA := tlcrunner.PinnedTLA2ToolsSHA256

	lf := tlcrunner.ComputeFingerprint(tlaLF, cfgLF, jarSHA)
	crlf := tlcrunner.ComputeFingerprint(tlaCRLF, cfgCRLF, jarSHA)
	if lf != crlf {
		t.Fatalf("LF and CRLF fingerprints differ:\n LF=%s\nCRLF=%s", lf, crlf)
	}
	if len(lf) != 64 {
		t.Fatalf("fingerprint length = %d, want 64", len(lf))
	}
	if lf != strings.ToLower(lf) {
		t.Fatalf("fingerprint must be lowercase hex: %s", lf)
	}
	if _, err := hex.DecodeString(lf); err != nil {
		t.Fatalf("fingerprint must be valid hex: %v", err)
	}

	expected := sha256Hex([]byte("erya-tlc-v1\n" + jarSHA + "\n---TLA---\n" + string(tlaLF) + "\n---CFG---\n" + string(cfgLF)))
	if lf != expected {
		t.Fatalf("fingerprint mismatch with normative formula: got %s want %s", lf, expected)
	}

	changedTLA := []byte(strings.Replace(string(tlaLF), "Demo", "Demx", 1))
	if got := tlcrunner.ComputeFingerprint(changedTLA, cfgLF, jarSHA); got == lf {
		t.Fatal("changing one character in .tla must change fingerprint")
	}
	changedCFG := []byte(strings.Replace(string(cfgLF), "Range", "Rango", 1))
	if got := tlcrunner.ComputeFingerprint(tlaLF, changedCFG, jarSHA); got == lf {
		t.Fatal("changing one character in .cfg must change fingerprint")
	}
	otherJar := strings.Repeat("0", 64)
	if got := tlcrunner.ComputeFingerprint(tlaLF, cfgLF, otherJar); got == lf {
		t.Fatal("changing jar SHA-256 must change fingerprint")
	}

	utf8TLA := []byte("---- MODULE 中文 ----\n\\* 注释\n====\n")
	utf8CRLF := []byte(strings.ReplaceAll(string(utf8TLA), "\n", "\r\n"))
	if a, b := tlcrunner.ComputeFingerprint(utf8TLA, cfgLF, jarSHA), tlcrunner.ComputeFingerprint(utf8CRLF, cfgCRLF, jarSHA); a != b {
		t.Fatalf("UTF-8 CRLF normalization mismatch: %s vs %s", a, b)
	}
}

func TestVerify_RealContainerPassAndZeroSecondLockHit(t *testing.T) {
	jarPath := ensurePinnedJar(t)
	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	opts := tlcrunner.Options{
		SpecName: "CounterPass",
		SpecDir:  testdataDir(t),
		JarPath:  jarPath,
		LockFile: lockPath,
	}

	first, err := tlcrunner.Verify(context.Background(), opts)
	if err != nil {
		t.Fatalf("first Verify: %v", err)
	}
	if first.CacheHit {
		t.Fatal("first Verify must not report CacheHit")
	}
	if first.DistinctStates <= 0 {
		t.Fatalf("DistinctStates = %d, want > 0", first.DistinctStates)
	}
	if first.StatesGenerated < first.DistinctStates {
		t.Fatalf("StatesGenerated %d < DistinctStates %d", first.StatesGenerated, first.DistinctStates)
	}
	if len(first.SHA256) != 64 {
		t.Fatalf("SHA256 length = %d, want 64", len(first.SHA256))
	}
	if !strings.Contains(first.RawOutput, "Model checking completed. No error has been found.") {
		t.Fatalf("raw output missing success marker:\n%s", first.RawOutput)
	}

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read proofs.lock.json: %v", err)
	}
	if !strings.Contains(string(raw), `"version": 1`) {
		t.Fatalf("lock file missing version 1:\n%s", raw)
	}
	var lock tlcrunner.ProofLock
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatalf("parse lock file: %v\n%s", err, raw)
	}
	if lock.Version != 1 {
		t.Fatalf("lock version = %d, want 1", lock.Version)
	}
	entry, ok := lock.Proofs["CounterPass"]
	if !ok {
		t.Fatalf("lock file missing CounterPass entry:\n%s", raw)
	}
	if entry.SpecName != "CounterPass" || entry.SHA256 != first.SHA256 {
		t.Fatalf("unexpected lock entry: %+v", entry)
	}
	if entry.StatesGenerated != first.StatesGenerated || entry.DistinctStates != first.DistinctStates {
		t.Fatalf("lock states mismatch: %+v vs result %+v", entry, first)
	}
	if _, err := time.Parse(time.RFC3339, entry.VerifiedAtUTC); err != nil {
		t.Fatalf("VerifiedAtUTC %q is not RFC3339: %v", entry.VerifiedAtUTC, err)
	}

	secondOpts := opts
	secondOpts.RuntimeBin = "nonexistent-docker"
	start := time.Now()
	second, err := tlcrunner.Verify(context.Background(), secondOpts)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("second Verify must hit cache without spawning runtime: %v", err)
	}
	if !second.CacheHit {
		t.Fatal("second Verify must report CacheHit=true")
	}
	if second.SHA256 != first.SHA256 {
		t.Fatalf("cached SHA256 = %s, want %s", second.SHA256, first.SHA256)
	}
	if second.StatesGenerated != first.StatesGenerated || second.DistinctStates != first.DistinctStates {
		t.Fatalf("cached states = (%d,%d), want (%d,%d)", second.StatesGenerated, second.DistinctStates, first.StatesGenerated, first.DistinctStates)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("cache hit took %s, want millisecond-scale hit", elapsed)
	}
}

func TestVerify_RealContainerCatchesInvariantViolation(t *testing.T) {
	jarPath := ensurePinnedJar(t)
	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	_, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: "CounterBug",
		SpecDir:  testdataDir(t),
		JarPath:  jarPath,
		LockFile: lockPath,
	})
	if err == nil {
		t.Fatal("expected invariant violation error for CounterBug")
	}
	if !strings.Contains(err.Error(), "CountInRange") {
		t.Fatalf("error must name violated invariant CountInRange: %v", err)
	}
	if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed verification must not write proofs.lock.json: %v", statErr)
	}
}

func TestVerify_LocalJavaFallback(t *testing.T) {
	if _, err := exec.LookPath("java"); err != nil {
		t.Skip("local java not available")
	}
	jarPath := ensurePinnedJar(t)
	lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
	res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName:   "CounterPass",
		SpecDir:    testdataDir(t),
		JarPath:    jarPath,
		LockFile:   lockPath,
		RuntimeBin: "java",
		Workers:    2,
	})
	if err != nil {
		t.Fatalf("local java fallback Verify: %v", err)
	}
	if res.CacheHit || res.DistinctStates <= 0 {
		t.Fatalf("unexpected java result: %+v", res)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("java fallback must write lock: %v", err)
	}
}

func TestTLCRunner_Adversarial(t *testing.T) {
	jarPath := ensurePinnedJar(t)
	pinned := tlcrunner.PinnedTLA2ToolsSHA256
	ctx := context.Background()

	t.Run("tampered jar rejected fail-closed", func(t *testing.T) {
		fakeJar := filepath.Join(t.TempDir(), "tla2tools.jar")
		if err := os.WriteFile(fakeJar, []byte("not the pinned tla2tools.jar"), 0o644); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    testdataDir(t),
			JarPath:    fakeJar,
			LockFile:   lockPath,
			RuntimeBin: "java",
		})
		if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected SHA-256 mismatch error, got %v", err)
		}
		if _, statErr := os.Stat(lockPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("tampered jar must not write lock: %v", statErr)
		}
	})

	t.Run("missing jar rejected", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName: "CounterPass",
			SpecDir:  testdataDir(t),
			JarPath:  filepath.Join(t.TempDir(), "absent.jar"),
			LockFile: lockPath,
		})
		if err == nil || !strings.Contains(err.Error(), "tla2tools.jar") {
			t.Fatalf("expected clear missing jar error, got %v", err)
		}
	})

	t.Run("corrupted lock fails closed", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		if err := os.WriteFile(lockPath, []byte(`{"version":1,"proofs":`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    testdataDir(t),
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-docker",
		})
		if err == nil || !strings.Contains(err.Error(), "parse proofs lock") {
			t.Fatalf("expected clear parse error for corrupted lock, got %v", err)
		}
	})

	t.Run("unsupported lock version fails closed", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		if err := os.WriteFile(lockPath, []byte(`{"version":2,"proofs":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    testdataDir(t),
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-docker",
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported proofs lock version") {
			t.Fatalf("expected unsupported version error, got %v", err)
		}
	})

	t.Run("crlf spec hits lf lock without subprocess", func(t *testing.T) {
		specDir := writeCRLFSpecCopy(t, "CounterPass")
		lfTLA, err := os.ReadFile(filepath.Join(testdataDir(t), "CounterPass.tla"))
		if err != nil {
			t.Fatal(err)
		}
		lfCFG, err := os.ReadFile(filepath.Join(testdataDir(t), "CounterPass.cfg"))
		if err != nil {
			t.Fatal(err)
		}
		fp := tlcrunner.ComputeFingerprint(lfTLA, lfCFG, pinned)
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		writeLockEntry(t, lockPath, "CounterPass", fp, 7, 4)

		res, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    specDir,
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-docker",
		})
		if err != nil {
			t.Fatalf("CRLF spec should hit LF lock: %v", err)
		}
		if !res.CacheHit || res.DistinctStates != 4 || res.StatesGenerated != 7 {
			t.Fatalf("unexpected CRLF cache hit result: %+v", res)
		}
	})

	t.Run("force bypasses cache", func(t *testing.T) {
		specDir := writeCRLFSpecCopy(t, "CounterPass")
		lfTLA, err := os.ReadFile(filepath.Join(testdataDir(t), "CounterPass.tla"))
		if err != nil {
			t.Fatal(err)
		}
		lfCFG, err := os.ReadFile(filepath.Join(testdataDir(t), "CounterPass.cfg"))
		if err != nil {
			t.Fatal(err)
		}
		fp := tlcrunner.ComputeFingerprint(lfTLA, lfCFG, pinned)
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		writeLockEntry(t, lockPath, "CounterPass", fp, 7, 4)

		_, err = tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    specDir,
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-docker",
			Force:      true,
		})
		if err == nil || !strings.Contains(err.Error(), "runtime") {
			t.Fatalf("Force=true must bypass cache and attempt runtime, got %v", err)
		}
	})

	t.Run("stale fingerprint misses cache", func(t *testing.T) {
		specDir := writeCRLFSpecCopy(t, "CounterPass")
		lockPath := filepath.Join(t.TempDir(), "proofs.lock.json")
		writeLockEntry(t, lockPath, "CounterPass", strings.Repeat("0", 64), 7, 4)

		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName:   "CounterPass",
			SpecDir:    specDir,
			JarPath:    jarPath,
			LockFile:   lockPath,
			RuntimeBin: "nonexistent-docker",
		})
		if err == nil {
			t.Fatal("stale fingerprint must miss cache and attempt runtime")
		}
	})

	t.Run("missing tla and cfg files fail clearly", func(t *testing.T) {
		emptyDir := t.TempDir()
		_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName: "CounterPass",
			SpecDir:  emptyDir,
			JarPath:  jarPath,
		})
		if err == nil || !strings.Contains(err.Error(), "CounterPass.tla") {
			t.Fatalf("expected missing .tla error, got %v", err)
		}

		tlaOnly := t.TempDir()
		if err := os.WriteFile(filepath.Join(tlaOnly, "CounterPass.tla"), []byte("---- MODULE CounterPass ----\n===="), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName: "CounterPass",
			SpecDir:  tlaOnly,
			JarPath:  jarPath,
		})
		if err == nil || !strings.Contains(err.Error(), "CounterPass.cfg") {
			t.Fatalf("expected missing .cfg error, got %v", err)
		}
	})

	t.Run("option validation errors", func(t *testing.T) {
		cases := []struct {
			name string
			opts tlcrunner.Options
		}{
			{name: "empty spec name", opts: tlcrunner.Options{SpecDir: testdataDir(t), JarPath: jarPath}},
			{name: "empty spec dir", opts: tlcrunner.Options{SpecName: "CounterPass", JarPath: jarPath}},
			{name: "empty jar path", opts: tlcrunner.Options{SpecName: "CounterPass", SpecDir: testdataDir(t)}},
			{name: "traversal spec name", opts: tlcrunner.Options{SpecName: "../CounterPass", SpecDir: testdataDir(t), JarPath: jarPath}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := tlcrunner.Verify(ctx, tc.opts); err == nil {
					t.Fatalf("expected validation error for %s", tc.name)
				}
			})
		}
	})

	t.Run("unsupported explicit runtime", func(t *testing.T) {
		_, err := tlcrunner.DetectRuntime("bogus-runtime")
		if err == nil || !strings.Contains(err.Error(), "unsupported TLC runtime") {
			t.Fatalf("expected unsupported runtime error, got %v", err)
		}
	})

	t.Run("detect runtime explicit java and podman", func(t *testing.T) {
		if _, err := exec.LookPath("java"); err == nil {
			kind, err := tlcrunner.DetectRuntime("java")
			if err != nil || kind != "java" {
				t.Fatalf("DetectRuntime(java) = (%q, %v), want (java, nil)", kind, err)
			}
		}
		if _, err := exec.LookPath("podman"); err == nil {
			kind, err := tlcrunner.DetectRuntime("podman")
			if err != nil || kind != "podman" {
				t.Fatalf("DetectRuntime(podman) = (%q, %v), want (podman, nil)", kind, err)
			}
		}
	})

	t.Run("lock preserves other entries and sorts keys", func(t *testing.T) {
		lockPath := filepath.Join(t.TempDir(), "nested", "proofs.lock.json")
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
			t.Fatal(err)
		}
		initial := tlcrunner.ProofLock{
			Version: 1,
			Proofs: map[string]tlcrunner.ProofEntry{
				"Zeta":  {SpecName: "Zeta", SHA256: strings.Repeat("a", 64), VerifiedAtUTC: "2026-12-19T00:00:00Z"},
				"Alpha": {SpecName: "Alpha", SHA256: strings.Repeat("b", 64), VerifiedAtUTC: "2026-12-19T00:00:00Z"},
			},
		}
		raw, err := json.MarshalIndent(initial, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockPath, raw, 0o644); err != nil {
			t.Fatal(err)
		}

		// A CRLF cache hit triggers no rewrites; Force would run TLC, so exercise
		// write determinism by running the real pass fixture into this lock file.
		if _, err := tlcrunner.Verify(ctx, tlcrunner.Options{
			SpecName: "CounterPass",
			SpecDir:  testdataDir(t),
			JarPath:  jarPath,
			LockFile: lockPath,
		}); err != nil {
			t.Fatalf("Verify into multi-entry lock: %v", err)
		}
		updated, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		alphaIdx := strings.Index(string(updated), `"Alpha"`)
		counterIdx := strings.Index(string(updated), `"CounterPass"`)
		zetaIdx := strings.Index(string(updated), `"Zeta"`)
		if alphaIdx < 0 || counterIdx < 0 || zetaIdx < 0 || alphaIdx >= counterIdx || counterIdx >= zetaIdx {
			t.Fatalf("lock map keys not deterministically sorted:\n%s", updated)
		}
		var parsed tlcrunner.ProofLock
		if err := json.Unmarshal(updated, &parsed); err != nil {
			t.Fatal(err)
		}
		if len(parsed.Proofs) != 3 {
			t.Fatalf("lock entries = %d, want 3", len(parsed.Proofs))
		}
		if _, err := os.Stat(lockPath + ".tmp"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("temporary lock file must be renamed away: %v", err)
		}
	})
}
