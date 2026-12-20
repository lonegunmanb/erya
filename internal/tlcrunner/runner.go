package tlcrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const PinnedTLA2ToolsSHA256 = "d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5"
const DefaultJavaImage = "eclipse-temurin:21-jre-alpine"

const tlcSuccessMarker = "Model checking completed. No error has been found."

var stateCountsRE = regexp.MustCompile(`([0-9][0-9,]*) states generated, ([0-9][0-9,]*) distinct states found`)

// Options configures one TLC verification run.
type Options struct {
	SpecName   string
	SpecDir    string
	JarPath    string
	LockFile   string
	JavaImage  string
	RuntimeBin string
	Workers    int
	Force      bool
}

// Result describes a TLC verification outcome, including cache hits.
type Result struct {
	SpecName        string
	SHA256          string
	CacheHit        bool
	StatesGenerated int64
	DistinctStates  int64
	Duration        time.Duration
	RawOutput       string
}

// DetectRuntime resolves the TLC runtime to use. ERYA_TLC_RUNTIME overrides
// preferred; when empty, docker, podman, and local java are probed in order.
func DetectRuntime(preferred string) (string, error) {
	kind, _, err := resolveRuntime(context.Background(), preferred, "")
	return kind, err
}

func resolveRuntime(ctx context.Context, preferred, image string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	explicit := strings.TrimSpace(os.Getenv("ERYA_TLC_RUNTIME"))
	if explicit == "" {
		explicit = strings.TrimSpace(preferred)
	}
	if explicit != "" {
		kind := runtimeKind(explicit)
		if kind == "" {
			return "", "", fmt.Errorf("unsupported TLC runtime %q: must be docker, podman, or java", explicit)
		}
		path, err := exec.LookPath(explicit)
		if err != nil {
			return "", "", fmt.Errorf("TLC runtime %q not found: %w", explicit, err)
		}
		return kind, path, nil
	}

	for _, candidate := range []struct{ kind, bin string }{
		{"docker", "docker"},
		{"podman", "podman"},
	} {
		path, err := exec.LookPath(candidate.bin)
		if err != nil {
			continue
		}
		if !probeRuntime(ctx, path, "info") {
			continue
		}
		if image != "" && !containerImageAvailable(ctx, path, image) {
			continue
		}
		return candidate.kind, path, nil
	}
	if path, err := exec.LookPath("java"); err == nil {
		if probeRuntime(ctx, path, "-version") {
			return "java", path, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	return "", "", errors.New("no usable TLC runtime found: install docker or podman (or local java), or set ERYA_TLC_RUNTIME")
}

func runtimeKind(bin string) string {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(bin)))
	name = strings.TrimSuffix(name, ".exe")
	switch name {
	case "docker", "podman", "java":
		return name
	default:
		return ""
	}
}

func probeRuntime(ctx context.Context, path, arg string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	//nolint:gosec // G204: path is the resolved runtime binary from a validated runtime kind and arg is fixed probe input.
	return exec.CommandContext(probeCtx, path, arg).Run() == nil
}

func containerImageAvailable(ctx context.Context, path, image string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	//nolint:gosec // G204: path is resolveRuntime's resolved binary; image is the configured Java image (default DefaultJavaImage), passed in a fixed argument vector without a shell.
	return exec.CommandContext(probeCtx, path, "image", "inspect", image).Run() == nil
}

// Verify runs TLC for opts.SpecName, returning a cached hit without spawning any
// subprocess when the lock fingerprint matches and force is false.
func Verify(ctx context.Context, opts Options) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()

	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	tlaBytes, cfgBytes, err := readSpecInputs(opts.SpecDir, opts.SpecName)
	if err != nil {
		return nil, err
	}
	jarSHA, err := verifyPinnedJar(opts.JarPath)
	if err != nil {
		return nil, err
	}
	fingerprint := ComputeFingerprint(tlaBytes, cfgBytes, jarSHA)

	if !opts.Force && opts.LockFile != "" {
		entry, err := lookupLockHit(opts.LockFile, opts.SpecName, fingerprint)
		if err != nil {
			return nil, err
		}
		if entry != nil {
			return cacheHitResult(opts.SpecName, fingerprint, *entry, time.Since(start)), nil
		}
	}

	workers := opts.Workers
	if workers <= 0 {
		workers = 1
	}
	image := strings.TrimSpace(opts.JavaImage)
	if image == "" {
		image = DefaultJavaImage
	}

	kind, execPath, err := resolveRuntime(ctx, opts.RuntimeBin, image)
	if err != nil {
		return nil, fmt.Errorf("detect TLC runtime: %w", err)
	}

	output, runErr := runTLC(ctx, kind, execPath, opts, image, workers)
	if runErr != nil {
		return nil, fmt.Errorf("tlc execution failed for %s: %w\n%s", opts.SpecName, runErr, output)
	}
	if err := validateTLCOutput(output); err != nil {
		return nil, fmt.Errorf("tlc verification failed for %s: %w\n%s", opts.SpecName, err, output)
	}

	statesGenerated, distinctStates := parseStateCounts(output)
	if opts.LockFile != "" {
		entry := ProofEntry{
			SpecName:        opts.SpecName,
			SHA256:          fingerprint,
			StatesGenerated: statesGenerated,
			DistinctStates:  distinctStates,
			VerifiedAtUTC:   time.Now().UTC().Format(time.RFC3339),
		}
		if err := updateProofLock(opts.LockFile, entry); err != nil {
			return nil, fmt.Errorf("update proofs lock: %w", err)
		}
	}

	return &Result{
		SpecName:        opts.SpecName,
		SHA256:          fingerprint,
		CacheHit:        false,
		StatesGenerated: statesGenerated,
		DistinctStates:  distinctStates,
		Duration:        time.Since(start),
		RawOutput:       output,
	}, nil
}

func cacheHitResult(specName, fingerprint string, entry ProofEntry, elapsed time.Duration) *Result {
	return &Result{
		SpecName:        specName,
		SHA256:          fingerprint,
		CacheHit:        true,
		StatesGenerated: entry.StatesGenerated,
		DistinctStates:  entry.DistinctStates,
		Duration:        elapsed,
	}
}

func validateOptions(opts Options) error {
	if strings.TrimSpace(opts.SpecName) == "" {
		return errors.New("tlcrunner: SpecName is required")
	}
	if strings.ContainsAny(opts.SpecName, `/\`) || opts.SpecName == "." || opts.SpecName == ".." {
		return fmt.Errorf("tlcrunner: SpecName %q must be a bare module name", opts.SpecName)
	}
	if strings.TrimSpace(opts.SpecDir) == "" {
		return errors.New("tlcrunner: SpecDir is required")
	}
	if strings.TrimSpace(opts.JarPath) == "" {
		return errors.New("tlcrunner: JarPath is required")
	}
	return nil
}

func readSpecInputs(specDir, specName string) ([]byte, []byte, error) {
	tlaPath := filepath.Join(specDir, specName+".tla")
	cfgPath := filepath.Join(specDir, specName+".cfg")

	//nolint:gosec // G304: specName is validated as a bare module name and joined under the configured SpecDir.
	tlaBytes, err := os.ReadFile(tlaPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read TLA spec %s: %w", tlaPath, err)
	}
	//nolint:gosec // G304: specName is validated as a bare module name and joined under the configured SpecDir.
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read TLC config %s: %w", cfgPath, err)
	}
	return tlaBytes, cfgBytes, nil
}

func verifyPinnedJar(jarPath string) (string, error) {
	//nolint:gosec // G304: jarPath is the pinned TLC jar path whose contents are SHA-256 verified below.
	raw, err := os.ReadFile(jarPath)
	if err != nil {
		return "", fmt.Errorf("read tla2tools.jar %s: %w", jarPath, err)
	}
	sum := sha256.Sum256(raw)
	actual := hex.EncodeToString(sum[:])
	if actual != PinnedTLA2ToolsSHA256 {
		return "", fmt.Errorf("tla2tools.jar SHA-256 mismatch at %s: got %s, want %s", jarPath, actual, PinnedTLA2ToolsSHA256)
	}
	return actual, nil
}

func runTLC(ctx context.Context, kind, execPath string, opts Options, image string, workers int) (string, error) {
	absDir, err := filepath.Abs(opts.SpecDir)
	if err != nil {
		return "", fmt.Errorf("resolve spec directory: %w", err)
	}
	absJar, err := filepath.Abs(opts.JarPath)
	if err != nil {
		return "", fmt.Errorf("resolve jar path: %w", err)
	}

	var cmd *exec.Cmd
	if kind == "java" {
		metadir, err := os.MkdirTemp("", "erya-tlc-states-*")
		if err != nil {
			return "", fmt.Errorf("create TLC metadata directory: %w", err)
		}
		defer func() { _ = os.RemoveAll(metadir) }()
		javaTmp, err := os.MkdirTemp("", "erya-tlc-java-*")
		if err != nil {
			return "", fmt.Errorf("create TLC java temp directory: %w", err)
		}
		defer func() { _ = os.RemoveAll(javaTmp) }()

		args := []string{
			"-XX:+UseParallelGC",
			"-Djava.io.tmpdir=" + javaTmp,
			"-cp", absJar,
			"tlc2.TLC",
			"-cleanup",
			"-metadir", metadir,
			"-workers", strconv.Itoa(workers),
			"-config", opts.SpecName + ".cfg",
			opts.SpecName + ".tla",
		}
		//nolint:gosec // G204: execPath is resolveRuntime's resolved binary; args use validated SpecName, bounded workers >= 1, and validated jar/temp paths in an explicit argument vector without a shell.
		cmd = exec.CommandContext(ctx, execPath, args...)
		cmd.Dir = absDir
	} else {
		containerJar, cleanupJar, stageErr := stageContainerJar(absJar)
		if stageErr != nil {
			return "", stageErr
		}
		defer cleanupJar()
		containerSpecDir, cleanupSpec, stageErr := stageContainerSpec(absDir, opts.SpecName)
		if stageErr != nil {
			return "", stageErr
		}
		defer cleanupSpec()
		args := containerRunArgs(containerJar, containerSpecDir, image, opts.SpecName, workers)
		//nolint:gosec // G204: execPath is resolveRuntime's resolved container runtime; args use configured image, validated SpecName, bounded workers >= 1, and validated jar/spec paths in an explicit argument vector without a shell.
		cmd = exec.CommandContext(ctx, execPath, args...)
	}

	output, err := cmd.CombinedOutput()
	return string(output), err
}

// stageContainerJar ensures container Java can read the jar across host UID
// boundaries without mutating the caller-owned jar inode. It stages a
// readable copy only when the original file or its parent path is not
// traversable by an unrelated host UID.
func stageContainerJar(absJar string) (string, func(), error) {
	if isContainerReadable(absJar) {
		return absJar, func() {}, nil
	}
	//nolint:gosec // G304: absJar is the pinned TLC jar already SHA-256 verified by Verify before container execution.
	raw, err := os.ReadFile(absJar)
	if err != nil {
		return "", nil, fmt.Errorf("read TLC jar for container staging: %w", err)
	}
	dir, err := os.MkdirTemp("", "erya-tlc-jar-*")
	if err != nil {
		return "", nil, fmt.Errorf("create TLC container jar directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	//nolint:gosec // G302: staged jar directory is bind-mounted read-only for container Java under a different host UID.
	if err := os.Chmod(dir, 0o755); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("make TLC container jar directory traversable: %w", err)
	}
	stagedJar := filepath.Join(dir, "tla2tools.jar")
	//nolint:gosec // G703: stagedJar is a fixed filename inside the tool-owned MkdirTemp directory; bytes are the verified pinned jar.
	if err := os.WriteFile(stagedJar, raw, 0o600); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("stage TLC jar for container: %w", err)
	}
	//nolint:gosec // G302: staged jar copy must be readable across container UID boundaries; the caller-owned jar remains untouched.
	if err := os.Chmod(stagedJar, 0o644); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("publish staged TLC jar: %w", err)
	}
	return stagedJar, cleanup, nil
}

// stageContainerSpec copies only the verified model and configuration into a
// dedicated directory for container bind mounting. Cache hits and local Java
// read the caller-owned spec directory directly, so private models are never
// exposed when no container is used.
func stageContainerSpec(absDir, specName string) (string, func(), error) {
	tlaBytes, cfgBytes, err := readSpecInputs(absDir, specName)
	if err != nil {
		return "", nil, fmt.Errorf("read TLC spec inputs for container staging: %w", err)
	}
	dir, err := os.MkdirTemp("", "erya-tlc-spec-*")
	if err != nil {
		return "", nil, fmt.Errorf("create TLC container spec directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	//nolint:gosec // G302: staged spec directory is bind-mounted read-only for container Java under a different host UID.
	if err := os.Chmod(dir, 0o755); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("make TLC container spec directory traversable: %w", err)
	}
	files := []struct {
		name string
		data []byte
	}{
		{name: specName + ".tla", data: tlaBytes},
		{name: specName + ".cfg", data: cfgBytes},
	}
	for _, file := range files {
		target := filepath.Join(dir, file.name)
		if err := os.WriteFile(target, file.data, 0o600); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("stage TLC input %s: %w", file.name, err)
		}
		//nolint:gosec // G302: staged model/config copies must be readable across container UID boundaries; caller output stays untouched.
		if err := os.Chmod(target, 0o644); err != nil {
			cleanup()
			return "", nil, fmt.Errorf("publish staged TLC input %s: %w", file.name, err)
		}
	}
	return dir, cleanup, nil
}

func isContainerReadable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o004 == 0 {
		return false
	}
	dir := filepath.Dir(path)
	for {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o001 == 0 {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
}

func containerRunArgs(absJar, absDir, image, specName string, workers int) []string {
	return []string{
		"run", "--rm",
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/tla/tla2tools.jar,readonly", filepath.ToSlash(absJar)),
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/work,readonly", filepath.ToSlash(absDir)),
		"--workdir", "/work",
		image,
		"java", "-XX:+UseParallelGC",
		"-cp", "/tla/tla2tools.jar",
		"tlc2.TLC",
		"-cleanup",
		"-metadir", "/tmp/tlc-states",
		"-workers", strconv.Itoa(workers),
		"-config", specName + ".cfg",
		specName + ".tla",
	}
}

func validateTLCOutput(output string) error {
	if !strings.Contains(output, tlcSuccessMarker) {
		return fmt.Errorf("missing TLC success marker %q", tlcSuccessMarker)
	}
	if strings.Contains(output, "Error:") {
		return errors.New("TLC reported an error")
	}
	if strings.Contains(output, "Invariant ") && strings.Contains(output, " is violated") {
		return errors.New("TLC reported an invariant violation")
	}
	if strings.Contains(output, "Temporal properties were violated") {
		return errors.New("TLC reported a temporal property violation")
	}
	if strings.Contains(output, "Deadlock reached.") {
		return errors.New("TLC reported a deadlock")
	}
	return nil
}

func parseStateCounts(output string) (int64, int64) {
	match := stateCountsRE.FindStringSubmatch(output)
	if len(match) != 3 {
		return 0, 0
	}
	generated, _ := strconv.ParseInt(strings.ReplaceAll(match[1], ",", ""), 10, 64)
	distinct, _ := strconv.ParseInt(strings.ReplaceAll(match[2], ",", ""), 10, 64)
	return generated, distinct
}
