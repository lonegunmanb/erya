//go:build ignore

// Command check-go-quality is erya's global Go quality gatekeeper.
//
// Usage:
//
//	go run ./scripts/check-go-quality.go [--force-tla] [--all-tla] [--with-integration]
//
// Gates executed in one deterministic run across Windows, macOS, and Linux:
//  1. LF-normalized gofmt check across all tracked/repo .go files (including scripts/).
//  2. Static linters:
//     - go vet ./...
//     - golangci-lint run (configured by .golangci.yml)
//     - tools/hookspurity (once tools/hookspurity/cmd/hookspurity exists)
//     - golang.org/x/tools/cmd/deadcode (-test -json ./..., intersecting active build tags
//     and failing closed on any unreachable function outside AST DSL marker packages)
//  3. Full test suite:
//     - go test [-race when CGO C compiler is available] -count=1 ./...
//     - go test -tags=with_tla -count=1 ./internal/actorrt/... (when trace_tla.go exists)
//     - go test -tags=integration -count=1 ./... (when --with-integration or ERYA_WITH_INTEGRATION=1)
//  4. On-demand formal TLA+ proofs:
//     - Triggers scripts/verify-tla.go (relying on proofs.lock.json cache unless --force-tla)
//     whenever formal specs/codegen/tlcrunner changed vs base branch or proofs.lock.json is absent.
package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/tools/formallock"
	"github.com/lonegunmanb/erya/tools/slowtest"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

const (
	fallbackGolangCILintPkg = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0"
	fallbackDeadcodePkg     = "golang.org/x/tools/cmd/deadcode@v0.54.0"
)

type options struct {
	forceTLA        bool
	allTLA          bool
	withIntegration bool
}

type deadcodePackage struct {
	Name  string             `json:"Name"`
	Path  string             `json:"Path"`
	Funcs []deadcodeFunction `json:"Funcs"`
}

type deadcodeFunction struct {
	Name      string           `json:"Name"`
	Position  deadcodePosition `json:"Position"`
	Generated bool             `json:"Generated"`
	Marker    bool             `json:"Marker"`
}

type deadcodePosition struct {
	File string `json:"File"`
	Line int    `json:"Line"`
	Col  int    `json:"Col"`
}

type parallelCheck struct {
	name string
	run  func(stdout, stderr io.Writer) error
}

func main() {
	var opts options
	flag.BoolVar(&opts.forceTLA, "force-tla", isTruthyEnv("ERYA_FORCE_TLA"), "re-run TLC proofs ignoring proofs.lock.json cache")
	flag.BoolVar(&opts.allTLA, "all-tla", isTruthyEnv("ERYA_ALL_TLA"), "always trigger TLA+ proof check even when no formal files changed")
	flag.BoolVar(&opts.withIntegration, "with-integration", isTruthyEnv("ERYA_WITH_INTEGRATION"), "also run -tags=integration tests")
	flag.Parse()

	start := time.Now()
	if err := run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "check-go-quality: FAILED (%s): %v\n", time.Since(start).Round(time.Millisecond), err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "check-go-quality: ALL GATES PASSED (%s)\n", time.Since(start).Round(time.Millisecond))
}

func run(opts options) error {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return err
	}
	if chdirErr := os.Chdir(repoRoot); chdirErr != nil {
		return fmt.Errorf("chdir %s: %w", repoRoot, chdirErr)
	}

	env := sanitizedEnv()

	unformatted, err := checkGofmt(".")
	if err != nil {
		return fmt.Errorf("gofmt check: %w", err)
	}
	if len(unformatted) > 0 {
		return fmt.Errorf("unformatted Go files (run gofmt -w):\n  %s", strings.Join(unformatted, "\n  "))
	}

	pkgs, err := listModulePackages(env)
	if err != nil {
		return err
	}
	if len(pkgs) == 0 {
		fmt.Fprintln(os.Stderr, "check-go-quality: gofmt OK (0 buildable Go packages in module yet; skipping linters, deadcode, tests, and proofs)")
		return nil
	}

	if err := ensurePinnedTLA2ToolsJar(); err != nil {
		return err
	}
	if err := runAllGatesParallel(env, opts, pkgs); err != nil {
		return err
	}
	return runProofsOnDemand(env, opts)
}

func ensurePinnedTLA2ToolsJar() error {
	jarPath := tla2tools.ResolveJarPath(filepath.Join("tools", "tla", "tla2tools.jar"))
	if err := tla2tools.Ensure(context.Background(), jarPath, os.Stderr); err != nil {
		return fmt.Errorf("ensure pinned tla2tools.jar: %w", err)
	}
	return nil
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("could not locate go.mod in current or parent directories")
		}
		dir = parent
	}
}

func isTruthyEnv(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return v == "1" || strings.EqualFold(v, "true")
}

func sanitizedEnv() []string {
	raw := os.Environ()
	dropProxy := false
	for _, kv := range raw {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if (strings.EqualFold(k, "HTTP_PROXY") || strings.EqualFold(k, "HTTPS_PROXY")) && strings.Contains(v, "_gateway") {
			dropProxy = true
			break
		}
	}
	if !dropProxy {
		return raw
	}
	out := make([]string, 0, len(raw))
	for _, kv := range raw {
		k, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "HTTP_PROXY") || strings.EqualFold(k, "HTTPS_PROXY") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func setEnvVar(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, key) {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

func skipWalkDir(name string) bool {
	return name == ".git" ||
		name == ".agents" ||
		name == ".specify" ||
		name == "node_modules" ||
		name == "vendor" ||
		name == ".venv" ||
		strings.HasPrefix(name, ".erya")
}

func checkGofmt(root string) ([]string, error) {
	var unformatted []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if skipWalkDir(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || !d.Type().IsRegular() {
			return nil
		}
		src, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		norm := bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		formatted, fmtErr := format.Source(norm)
		if fmtErr != nil {
			return fmt.Errorf("parse %s: %w", path, fmtErr)
		}
		if !bytes.Equal(norm, formatted) {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				rel = path
			}
			unformatted = append(unformatted, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(unformatted)
	return unformatted, err
}

func listModulePackages(env []string) ([]string, error) {
	cmd := exec.Command("go", "list", "./...")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errText := strings.TrimSpace(stderr.String())
		if strings.Contains(errText, "matched no packages") {
			return nil, nil
		}
		return nil, fmt.Errorf("go list ./...: %w\n%s", err, errText)
	}
	var pkgs []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			pkgs = append(pkgs, line)
		}
	}
	return pkgs, nil
}

func readModulePath() string {
	data, err := os.ReadFile("go.mod")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return fields[1]
		}
	}
	return ""
}

func hasGoFiles(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipWalkDir(d.Name()) || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") && d.Type().IsRegular() {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func resolveGoBinTool(env []string, name string) (string, bool) {
	if p, err := exec.LookPath(name); err == nil {
		return p, true
	}
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	var dirs []string
	if gobin := strings.TrimSpace(goEnvValue(env, "GOBIN")); gobin != "" {
		dirs = append(dirs, gobin)
	}
	if gopath := strings.TrimSpace(goEnvValue(env, "GOPATH")); gopath != "" {
		for _, p := range filepath.SplitList(gopath) {
			if p != "" {
				dirs = append(dirs, filepath.Join(p, "bin"))
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "go", "bin"))
	}
	for _, d := range dirs {
		cand := filepath.Join(d, name+exeSuffix)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}

func goEnvValue(env []string, key string) string {
	cmd := exec.Command("go", "env", key)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func lintTargetPatterns() []string {
	var patterns []string
	for _, root := range []string{"cmd", "internal", "tools", "contracts", "verification"} {
		if hasGoFiles(root) {
			patterns = append(patterns, "./"+root+"/...")
		}
	}
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	return patterns
}

func buildStaticLinterChecks(env []string) []parallelCheck {
	var checks []parallelCheck

	// 1. go vet
	checks = append(checks, parallelCheck{
		name: "go vet",
		run: func(stdout, stderr io.Writer) error {
			cmd := exec.Command("go", "vet", "./...")
			cmd.Env = env
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("go vet ./...: %w", err)
			}
			return nil
		},
	})

	// 1b. Pure-Go build check (CGO_ENABLED=0) to enforce zero-CGo policy
	checks = append(checks, parallelCheck{
		name: "CGO_ENABLED=0 go build",
		run: func(stdout, stderr io.Writer) error {
			cmd := exec.Command("go", "build", "./...")
			cmd.Env = setEnvVar(env, "CGO_ENABLED", "0")
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("CGO_ENABLED=0 go build ./...: %w", err)
			}
			return nil
		},
	})

	// 2. golangci-lint (mandatory when .golangci.yml exists)
	if _, err := os.Stat(".golangci.yml"); err == nil {
		targets := lintTargetPatterns()
		lintBin, hasBin := resolveGoBinTool(env, "golangci-lint")
		useGoRun := !hasBin || lintBinIncompatibleWithGo127(lintBin)
		checks = append(checks, parallelCheck{
			name: "golangci-lint",
			run: func(stdout, stderr io.Writer) error {
				var cmd *exec.Cmd
				if !useGoRun {
					args := append([]string{"run", "--allow-parallel-runners"}, targets...)
					cmd = exec.Command(lintBin, args...)
				} else {
					args := append([]string{"run", fallbackGolangCILintPkg, "run", "--allow-parallel-runners"}, targets...)
					cmd = exec.Command("go", args...)
				}
				cmd.Env = env
				cmd.Stdout = stdout
				cmd.Stderr = stderr
				if runErr := cmd.Run(); runErr != nil {
					return fmt.Errorf("golangci-lint run: %w", runErr)
				}
				return nil
			},
		})
	}

	// 3. tools/hookspurity domain purity gate (active once Slice 001 lands)
	if _, err := os.Stat(filepath.Join("tools", "hookspurity", "cmd", "hookspurity", "main.go")); err == nil {
		checks = append(checks, parallelCheck{
			name: "hookspurity",
			run: func(stdout, stderr io.Writer) error {
				cmd := exec.Command("go", "run", "./tools/hookspurity/cmd/hookspurity", "./...")
				cmd.Env = env
				cmd.Stdout = stdout
				cmd.Stderr = stderr
				if runErr := cmd.Run(); runErr != nil {
					return fmt.Errorf("hookspurity ./...: %w", runErr)
				}
				return nil
			},
		})
	}

	// 3b. Formal proof-lock AST guard (every positive //go:build formal TLC test must check proofs.lock.json)
	checks = append(checks, parallelCheck{
		name: "formal-proof-lock",
		run: func(_ io.Writer, _ io.Writer) error {
			violations, err := formallock.CheckRepo(".")
			if err != nil {
				return fmt.Errorf("formal proof-lock check: %w", err)
			}
			return formallock.FormatViolations(violations)
		},
	})

	// 4. golang.org/x/tools/cmd/deadcode whole-module unreachable function check
	checks = append(checks, parallelCheck{
		name: "deadcode",
		run: func(_ io.Writer, stderr io.Writer) error {
			return runDeadcodeCheck(env, stderr)
		},
	})

	return checks
}

func runAllGatesParallel(env []string, opts options, pkgs []string) error {
	checks := buildStaticLinterChecks(env)
	checks = append(checks, buildTestChecks(env, opts, pkgs)...)
	return runParallelChecks(checks)
}

func runParallelChecks(checks []parallelCheck) error {
	errs := make([]error, len(checks))
	stdouts := make([]bytes.Buffer, len(checks))
	stderrs := make([]bytes.Buffer, len(checks))
	durations := make([]time.Duration, len(checks))

	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func(idx int, chk parallelCheck) {
			defer wg.Done()
			t0 := time.Now()
			errs[idx] = chk.run(&stdouts[idx], &stderrs[idx])
			durations[idx] = time.Since(t0).Round(time.Millisecond)
		}(i, c)
	}
	wg.Wait()

	for i, c := range checks {
		status := "OK"
		if errs[i] != nil {
			status = "FAILED"
		}
		fmt.Fprintf(os.Stderr, "check-go-quality: [%s] %s (%s)\n", c.name, status, durations[i])
		if stdouts[i].Len() > 0 {
			_, _ = os.Stdout.Write(stdouts[i].Bytes())
		}
		if stderrs[i].Len() > 0 {
			_, _ = os.Stderr.Write(stderrs[i].Bytes())
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func activeExtraBuildTagSets() []string {
	var tagSets []string
	var active []string
	if _, err := os.Stat(filepath.Join("internal", "actorrt", "trace_tla.go")); err == nil {
		active = append(active, "with_tla")
	}
	if repoHasBuildTag("integration") {
		active = append(active, "integration")
	}
	if repoHasBuildTag("formal") {
		active = append(active, "formal")
	}
	if len(active) > 0 {
		tagSets = append(tagSets, strings.Join(active, ","))
	}
	return tagSets
}

func repoHasBuildTag(tag string) bool {
	needle := "//go:build " + tag
	found := false
	_ = filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipWalkDir(d.Name()) || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(needle)) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func isASTSpecMarkerPackage(modPath, pkgPath string) bool {
	if modPath == "" {
		return false
	}
	return pkgPath == modPath+"/internal/actorspec" ||
		pkgPath == modPath+"/contracts/actors" ||
		strings.HasPrefix(pkgPath, modPath+"/contracts/")
}

func invokeDeadcodeJSON(env []string, tags string) ([]deadcodePackage, error) {
	var args []string
	deadcodeBin, hasLocalBin := resolveGoBinTool(env, "deadcode")

	var cmd *exec.Cmd
	if hasLocalBin {
		args = []string{"-test", "-json"}
		if tags != "" {
			args = append(args, "-tags="+tags)
		}
		args = append(args, "./...")
		cmd = exec.Command(deadcodeBin, args...)
	} else {
		toolTarget := "golang.org/x/tools/cmd/deadcode"
		if !goModRequiresXTools() {
			toolTarget = fallbackDeadcodePkg
		}
		args = []string{"run", toolTarget, "-test", "-json"}
		if tags != "" {
			args = append(args, "-tags="+tags)
		}
		args = append(args, "./...")
		cmd = exec.Command("go", args...)
	}

	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("deadcode (tags=%q): %w\n%s", tags, err, strings.TrimSpace(stderr.String()))
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, nil
	}
	var pkgs []deadcodePackage
	if err := json.Unmarshal(raw, &pkgs); err != nil {
		return nil, fmt.Errorf("parse deadcode JSON output: %w", err)
	}
	return pkgs, nil
}

func goModRequiresXTools() bool {
	data, err := os.ReadFile("go.mod")
	return err == nil && bytes.Contains(data, []byte("golang.org/x/tools"))
}

// lintBinIncompatibleWithGo127 detects pre-v0.53 golang.org/x/tools embedded in an older
// golangci-lint binary (e.g. v2.13.2 with x/tools v0.49.0), which cannot decode Go 1.27+
// export data format version 5.
func lintBinIncompatibleWithGo127(lintBin string) bool {
	maj, min, ok := parseGoMajorMinor(runtime.Version())
	if !ok || maj < 1 || (maj == 1 && min < 27) {
		return false
	}
	info, err := buildinfo.ReadFile(lintBin)
	if err != nil {
		return false
	}
	for _, dep := range info.Deps {
		if dep.Path == "golang.org/x/tools" {
			ver := strings.TrimPrefix(dep.Version, "v")
			parts := strings.Split(ver, ".")
			if len(parts) >= 2 {
				xMaj, err1 := strconv.Atoi(parts[0])
				xMin, err2 := strconv.Atoi(parts[1])
				if err1 == nil && err2 == nil && xMaj == 0 && xMin < 53 {
					return true
				}
			}
		}
	}
	return false
}

func parseGoMajorMinor(ver string) (int, int, bool) {
	ver = strings.TrimPrefix(ver, "go")
	parts := strings.Split(ver, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minDigits := parts[1]
	for i := 0; i < len(minDigits); i++ {
		if minDigits[i] < '0' || minDigits[i] > '9' {
			minDigits = minDigits[:i]
			break
		}
	}
	min, err2 := strconv.Atoi(minDigits)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

func runDeadcodeCheck(env []string, stderr io.Writer) error {
	modPath := readModulePath()
	extraTagSets := activeExtraBuildTagSets()

	var (
		basePkgs   []deadcodePackage
		baseErr    error
		taggedPkgs = make([][]deadcodePackage, len(extraTagSets))
		taggedErrs = make([]error, len(extraTagSets))
		wg         sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		basePkgs, baseErr = invokeDeadcodeJSON(env, "")
	}()
	for i, tagSet := range extraTagSets {
		wg.Add(1)
		go func(idx int, tags string) {
			defer wg.Done()
			taggedPkgs[idx], taggedErrs[idx] = invokeDeadcodeJSON(env, tags)
		}(i, tagSet)
	}
	wg.Wait()
	if baseErr != nil {
		return baseErr
	}

	type deadRecord struct {
		key     string
		display string
	}

	collect := func(pkgs []deadcodePackage) map[string]string {
		m := make(map[string]string)
		for _, pkg := range pkgs {
			if isASTSpecMarkerPackage(modPath, pkg.Path) {
				continue
			}
			for _, fn := range pkg.Funcs {
				if fn.Generated || fn.Marker {
					continue
				}
				relFile := fn.Position.File
				if wd, wdErr := os.Getwd(); wdErr == nil {
					if rel, relErr := filepath.Rel(wd, fn.Position.File); relErr == nil {
						relFile = rel
					}
				}
				relFile = filepath.ToSlash(relFile)
				key := pkg.Path + "::" + fn.Name + "::" + relFile
				m[key] = fmt.Sprintf("%s:%d:%d: unreachable func: %s.%s",
					relFile, fn.Position.Line, fn.Position.Col, pkg.Path, fn.Name)
			}
		}
		return m
	}

	deadMap := collect(basePkgs)
	if len(deadMap) > 0 {
		for i := range extraTagSets {
			if taggedErrs[i] != nil {
				return taggedErrs[i]
			}
			taggedMap := collect(taggedPkgs[i])
			for k := range deadMap {
				if _, stillDead := taggedMap[k]; !stillDead {
					delete(deadMap, k)
				}
			}
		}
	}

	if len(deadMap) == 0 {
		return nil
	}

	records := make([]deadRecord, 0, len(deadMap))
	for k, disp := range deadMap {
		records = append(records, deadRecord{key: k, display: disp})
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].display < records[j].display
	})

	fmt.Fprintln(stderr, "deadcode detected unreachable functions:")
	for _, r := range records {
		fmt.Fprintln(stderr, "  "+r.display)
	}
	return fmt.Errorf("deadcode failed with %d unreachable function(s)", len(records))
}

func raceDetectorSupported(env []string) (bool, []string) {
	if strings.TrimSpace(os.Getenv("CGO_ENABLED")) == "0" {
		return false, env
	}
	cc := goEnvValue(env, "CC")
	if cc == "" {
		return false, env
	}
	ccFields := strings.Fields(cc)
	if len(ccFields) == 0 {
		return false, env
	}
	if _, err := exec.LookPath(ccFields[0]); err != nil {
		return false, env
	}
	return true, setEnvVar(env, "CGO_ENABLED", "1")
}

func testParallelism() int {
	n := runtime.GOMAXPROCS(0)
	if n < 1 {
		return 1
	}
	if n > 8 {
		return 8
	}
	return n
}

// orderPackagesForTest schedules historically heaviest packages first (LPT) so
// long-tail packages like tools/specgen start at t=0 rather than after all
// alphabetically earlier packages finish. Every package in pkgs is preserved.
func orderPackagesForTest(pkgs []string) []string {
	if len(pkgs) == 0 {
		return []string{"./..."}
	}
	priority := map[string]int{
		"/tools/specgen":                 1,
		"/internal/actor/space/domain":   2,
		"/internal/server":               3,
		"/tools/hookspurity":             4,
		"/internal/cli":                  5,
		"/internal/domain":               6,
		"/internal/tlcrunner":            7,
		"/internal/actor/catalog/domain": 8,
	}
	rank := func(pkg string) int {
		for suffix, r := range priority {
			if strings.HasSuffix(pkg, suffix) {
				return r
			}
		}
		return 100
	}
	ordered := append([]string(nil), pkgs...)
	sort.SliceStable(ordered, func(i, j int) bool {
		ri, rj := rank(ordered[i]), rank(ordered[j])
		if ri != rj {
			return ri < rj
		}
		return ordered[i] < ordered[j]
	})
	return ordered
}

func loadSlowTestAllowlist() ([]slowtest.AllowlistEntry, error) {
	raw, err := os.ReadFile(filepath.FromSlash(slowtest.AllowlistPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", slowtest.AllowlistPath, err)
	}
	return slowtest.ParseAllowlist(string(raw))
}

func runGoTestWithBudget(stdout, stderr io.Writer, env []string, args []string, printTop bool) error {
	budget, err := slowtest.ResolveBudget(os.Getenv("ERYA_SLOW_TEST_BUDGET"), slowtest.DefaultBudget)
	if err != nil {
		return err
	}
	allowlist, err := loadSlowTestAllowlist()
	if err != nil {
		return err
	}

	jsonArgs := make([]string, 0, len(args)+1)
	jsonArgs = append(jsonArgs, args[0], "-json")
	jsonArgs = append(jsonArgs, args[1:]...)

	cmd := exec.Command("go", jsonArgs...)
	cmd.Env = env
	var jsonBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &jsonBuf
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()

	summary, parseErr := slowtest.ParseGoTestJSON(&jsonBuf, readModulePath())
	if runErr != nil {
		if stderrBuf.Len() > 0 {
			_, _ = stderr.Write(stderrBuf.Bytes())
		}
		if summary.FailureOutput != "" {
			_, _ = io.WriteString(stdout, summary.FailureOutput)
		}
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), runErr)
	}
	if parseErr != nil {
		return parseErr
	}

	report := slowtest.Check(summary.Timings, budget, allowlist)
	if printTop {
		if top := report.FormatTop(5); top != "" {
			_, _ = io.WriteString(stderr, top)
		}
	}
	if !report.OK() {
		return fmt.Errorf("%s", report.Error())
	}
	return nil
}

func buildTestChecks(env []string, opts options, pkgs []string) []parallelCheck {
	useRace, testEnv := raceDetectorSupported(env)
	if !useRace {
		fmt.Fprintln(os.Stderr, "check-go-quality: C compiler not found (or CGO_ENABLED=0); running full go test suite without -race")
	}

	makeSuite := func(name string, enforceBudget, printTop bool, extraArgs ...string) parallelCheck {
		return parallelCheck{
			name: name,
			run: func(stdout, stderr io.Writer) error {
				args := []string{"test", "-count=1", fmt.Sprintf("-p=%d", testParallelism())}
				if useRace {
					args = append(args, "-race")
				}
				args = append(args, extraArgs...)
				if enforceBudget {
					return runGoTestWithBudget(stdout, stderr, testEnv, args, printTop)
				}
				cmd := exec.Command("go", args...)
				cmd.Env = testEnv
				cmd.Stdout = stdout
				cmd.Stderr = stderr
				if err := cmd.Run(); err != nil {
					return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
				}
				return nil
			},
		}
	}

	checks := []parallelCheck{makeSuite("go test ./...", true, true, orderPackagesForTest(pkgs)...)}

	if _, err := os.Stat(filepath.Join("internal", "actorrt", "trace_tla.go")); err == nil {
		checks = append(checks, makeSuite("go test -tags=with_tla", true, false, "-tags=with_tla", "./internal/actorrt/..."))
	}

	if opts.withIntegration && repoHasBuildTag("integration") {
		checks = append(checks, makeSuite("go test -tags=integration", false, false, "-tags=integration", "./..."))
	}
	return checks
}

func gitOutput(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

func gitBaseRef() string {
	head, err := gitOutput("rev-parse", "HEAD")
	if err != nil || head == "" {
		return ""
	}
	for _, ref := range []string{"main", "origin/main"} {
		if mb, mbErr := gitOutput("merge-base", "HEAD", ref); mbErr == nil && mb != "" && mb != head {
			return mb
		}
	}
	if prev, prevErr := gitOutput("rev-parse", "--verify", "HEAD~1"); prevErr == nil && prev != "" {
		return prev
	}
	return ""
}

func collectChangedFiles() []string {
	seen := make(map[string]struct{})
	addPath := func(p string) {
		p = strings.TrimSpace(strings.Trim(p, `"`))
		if p != "" {
			seen[filepath.ToSlash(p)] = struct{}{}
		}
	}

	if statusOut, err := exec.Command("git", "status", "--porcelain").Output(); err == nil {
		for _, line := range strings.Split(string(statusOut), "\n") {
			if len(line) < 4 {
				continue
			}
			entry := strings.TrimSpace(line[3:])
			if _, after, ok := strings.Cut(entry, " -> "); ok {
				addPath(after)
				continue
			}
			addPath(entry)
		}
	}

	if base := gitBaseRef(); base != "" {
		if diffOut, err := exec.Command("git", "diff", "--name-only", base+"..HEAD").Output(); err == nil {
			for _, line := range strings.Split(string(diffOut), "\n") {
				addPath(line)
			}
		}
	}

	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func isFormalRelevantPath(rel string) bool {
	for _, prefix := range []string{
		"contracts/actors/",
		"tools/specgen/",
		"internal/actorspec/",
		"internal/tlcrunner/",
		"tools/tla2tools/",
		"verification/tla/",
	} {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return rel == "scripts/verify-tla.go" || rel == "scripts/fetch-tla2tools.go"
}

func hasActorSpecs() bool {
	matches, err := filepath.Glob(filepath.Join("contracts", "actors", "*_spec.go"))
	if err == nil && len(matches) > 0 {
		return true
	}
	refMatches, refErr := filepath.Glob(filepath.Join("tools", "specgen", "testdata", "*_spec.go"))
	return refErr == nil && len(refMatches) > 0
}

func shouldRunProofs(opts options) (bool, string) {
	if opts.forceTLA {
		return true, "--force-tla requested"
	}
	if opts.allTLA {
		return true, "--all-tla requested"
	}
	if hasActorSpecs() {
		lockPath := filepath.Join("verification", "tla", "generated", "proofs.lock.json")
		if _, err := os.Stat(lockPath); os.IsNotExist(err) {
			return true, "proofs.lock.json is absent while actor specs exist"
		}
	}
	for _, f := range collectChangedFiles() {
		if isFormalRelevantPath(f) {
			return true, "formal-relevant file changed (" + f + ")"
		}
	}
	return false, "no formal spec or toolchain changes detected"
}

func runProofsOnDemand(env []string, opts options) error {
	verifyScript := filepath.Join("scripts", "verify-tla.go")
	if _, err := os.Stat(verifyScript); os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "check-go-quality: scripts/verify-tla.go not yet present; skipping on-demand TLA+ proof step")
		return nil
	}

	needed, reason := shouldRunProofs(opts)
	if !needed {
		fmt.Fprintf(os.Stderr, "check-go-quality: skipping TLA+ proof run (%s)\n", reason)
		return nil
	}

	fmt.Fprintf(os.Stderr, "check-go-quality: running TLA+ proof gate (%s)\n", reason)
	args := []string{"run", "./scripts/verify-tla.go"}
	if opts.forceTLA {
		args = append(args, "--force")
	}
	cmd := exec.Command("go", args...)
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if runErr := cmd.Run(); runErr != nil {
		return fmt.Errorf("scripts/verify-tla.go: %w", runErr)
	}
	return nil
}
