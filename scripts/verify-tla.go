//go:build ignore

// Command verify-tla regenerates TLA+ models from actor specs, checks for
// drift, and runs TLC verification against proofs.lock.json.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

type verifyJob struct {
	path         string
	isCompose    bool
	isStandalone bool
}

func main() {
	fs := flag.NewFlagSet("verify-tla", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	force := fs.Bool("force", false, "force TLC re-verification ignoring proofs.lock.json cache")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if err := run(*force); err != nil {
		fmt.Fprintf(os.Stderr, "verify-tla: %v\n", err)
		os.Exit(1)
	}
}

func run(force bool) error {
	root, err := findRepoRoot()
	if err != nil {
		return err
	}
	if err := os.Chdir(root); err != nil {
		return fmt.Errorf("chdir %s: %w", root, err)
	}

	specs, err := discoverSpecs(root)
	if err != nil {
		return err
	}
	composes, err := discoverComposes(root)
	if err != nil {
		return err
	}
	if err := specgen.PreflightModuleNames(specs, composes); err != nil {
		return err
	}
	standalones, err := discoverStandaloneTLA(root)
	if err != nil {
		return err
	}
	if err := preflightStandaloneModuleNames(specs, composes, standalones); err != nil {
		return err
	}

	jarPath := tla2tools.ResolveJarPath(filepath.Join(root, "tools", "tla", "tla2tools.jar"))
	if err := tla2tools.Ensure(context.Background(), jarPath, os.Stdout); err != nil {
		return fmt.Errorf("ensure tla2tools.jar: %w", err)
	}

	outDir := filepath.Join(root, "verification", "tla", "generated")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	lockFile := filepath.Join(outDir, "proofs.lock.json")

	jobs := make([]verifyJob, 0, len(specs)+len(composes)+len(standalones))
	for _, s := range specs {
		jobs = append(jobs, verifyJob{path: s})
	}
	for _, c := range composes {
		jobs = append(jobs, verifyJob{path: c, isCompose: true})
	}
	for _, st := range standalones {
		jobs = append(jobs, verifyJob{path: st, isStandalone: true})
	}

	logs := make([]string, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))

	var wg sync.WaitGroup
	for i, job := range jobs {
		wg.Add(1)
		go func(idx int, j verifyJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			logs[idx], errs[idx] = runVerifyJob(j, outDir, lockFile, jarPath, force)
		}(i, job)
	}
	wg.Wait()

	for i := range jobs {
		if logs[i] != "" {
			_, _ = os.Stdout.WriteString(logs[i])
		}
		if errs[i] != nil {
			return errs[i]
		}
	}
	return nil
}

func runVerifyJob(job verifyJob, outDir, lockFile, jarPath string, force bool) (string, error) {
	var buf bytes.Buffer
	workers := resolveTLCWorkers()

	if job.isStandalone {
		moduleName := strings.TrimSuffix(filepath.Base(job.path), ".tla")
		specDir := filepath.Dir(job.path)
		fmt.Fprintf(&buf, "standalone: verifying TLA+ for %s\n", job.path)
		res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
			SpecName: moduleName,
			SpecDir:  specDir,
			JarPath:  jarPath,
			LockFile: lockFile,
			Force:    force,
			Workers:  workers,
		})
		if err != nil {
			return buf.String(), fmt.Errorf("verify standalone TLA %s: %w", moduleName, err)
		}
		fmt.Fprintf(&buf, "standalone: verified %s sha256=%s cacheHit=%t distinctStates=%d\n",
			res.SpecName, res.SHA256, res.CacheHit, res.DistinctStates)
		return buf.String(), nil
	}

	var moduleName string
	var tlaBytes, cfgBytes []byte

	if job.isCompose {
		fmt.Fprintf(&buf, "specgen: generating compose TLA+ for %s\n", job.path)
		ir, err := specgen.LoadAndValidateCompose(job.path)
		if err != nil {
			return buf.String(), fmt.Errorf("load compose %s: %w", job.path, err)
		}
		tlaBytes, cfgBytes, err = specgen.GenerateComposeTLA(ir)
		if err != nil {
			return buf.String(), fmt.Errorf("generate compose TLA %s: %w", job.path, err)
		}
		moduleName = ir.Name
	} else {
		fmt.Fprintf(&buf, "specgen: generating TLA+ for %s\n", job.path)
		ir, err := specgen.LoadAndValidate(job.path)
		if err != nil {
			return buf.String(), fmt.Errorf("load spec %s: %w", job.path, err)
		}
		moduleName = ir.SpecName
		tlaBytes, cfgBytes, err = specgen.GenerateTLA(ir, specgen.TLAGenOptions{ModuleName: moduleName})
		if err != nil {
			return buf.String(), fmt.Errorf("generate TLA %s: %w", job.path, err)
		}
	}

	files := map[string][]byte{
		moduleName + ".tla": tlaBytes,
		moduleName + ".cfg": cfgBytes,
	}
	if err := syncAndCheckTLAFiles(outDir, files); err != nil {
		return buf.String(), err
	}

	res, err := tlcrunner.Verify(context.Background(), tlcrunner.Options{
		SpecName: moduleName,
		SpecDir:  outDir,
		JarPath:  jarPath,
		LockFile: lockFile,
		Force:    force,
		Workers:  workers,
	})
	if err != nil {
		return buf.String(), fmt.Errorf("verify TLA %s: %w", moduleName, err)
	}
	fmt.Fprintf(&buf, "specgen: verified %s sha256=%s cacheHit=%t distinctStates=%d\n",
		res.SpecName, res.SHA256, res.CacheHit, res.DistinctStates)
	return buf.String(), nil
}

func resolveTLCWorkers() int {
	raw := strings.TrimSpace(os.Getenv("SOFA_TLC_WORKERS"))
	if raw == "" {
		return 1
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 1
	}
	return n
}

func syncAndCheckTLAFiles(dir string, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		p := filepath.Join(dir, name)
		want := files[name]
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			if writeErr := os.WriteFile(p, want, 0o644); writeErr != nil {
				return fmt.Errorf("write %s: %w", p, writeErr)
			}
			got, err = os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("re-read %s: %w", p, err)
			}
			if !bytes.Equal(got, want) {
				return fmt.Errorf("generated TLA file out of date after write: %s", name)
			}
		}
	}
	return nil
}

func discoverSpecs(root string) ([]string, error) {
	var specs []string
	for _, dir := range []string{
		filepath.Join(root, "tools", "specgen", "testdata"),
		filepath.Join(root, "contracts", "actors"),
	} {
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("stat spec directory %s: %w", dir, err)
		}
		var matches []string
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), "_spec.go") {
				matches = append(matches, path)
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("walk spec directory %s: %w", dir, err)
		}
		sort.Strings(matches)
		specs = append(specs, matches...)
	}
	sort.Strings(specs)
	if len(specs) == 0 {
		return nil, errors.New("no actor spec files found to verify")
	}
	return specs, nil
}

func discoverComposes(root string) ([]string, error) {
	pattern := filepath.Join(root, "contracts", "actors", "*_compose.go")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob compose files: %w", err)
	}
	sort.Strings(matches)
	return matches, nil
}

func discoverStandaloneTLA(root string) ([]string, error) {
	var all []string
	for _, sub := range []string{"draftsession", "processspawn", "overlaylifecycle"} {
		dir := filepath.Join(root, "verification", "tla", sub)
		if _, err := os.Stat(dir); err != nil {
			return nil, fmt.Errorf("stat standalone TLA directory %s: %w", dir, err)
		}
		matches, err := filepath.Glob(filepath.Join(dir, "*.tla"))
		if err != nil {
			return nil, fmt.Errorf("glob standalone TLA files in %s: %w", dir, err)
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("standalone TLA directory %s contains no .tla models", dir)
		}
		for _, match := range matches {
			cfgPath := strings.TrimSuffix(match, ".tla") + ".cfg"
			if _, err := os.Stat(cfgPath); err != nil {
				return nil, fmt.Errorf("standalone TLA model %s missing config %s: %w", match, cfgPath, err)
			}
		}
		all = append(all, matches...)
	}
	sort.Strings(all)
	return all, nil
}

func preflightStandaloneModuleNames(specs, composes, standalones []string) error {
	if len(standalones) == 0 {
		return nil
	}
	seen := make(map[string]string, len(specs)+len(composes)+len(standalones))
	for _, s := range specs {
		ir, err := specgen.LoadAndValidate(s)
		if err != nil {
			return fmt.Errorf("preflight load spec %s: %w", s, err)
		}
		seen[ir.SpecName] = s
	}
	for _, c := range composes {
		ir, err := specgen.LoadAndValidateCompose(c)
		if err != nil {
			return fmt.Errorf("preflight load compose %s: %w", c, err)
		}
		seen[ir.Name] = c
	}
	for _, st := range standalones {
		name := strings.TrimSuffix(filepath.Base(st), ".tla")
		if name == "" {
			return fmt.Errorf("standalone TLA file %s has empty module name", st)
		}
		if prev, dup := seen[name]; dup {
			return fmt.Errorf("duplicate TLA module name %q: standalone %s collides with %s", name, st, prev)
		}
		seen[name] = st
	}
	return nil
}

func findRepoRoot() (string, error) {
	if _, file, _, ok := runtime.Caller(0); ok {
		if root, found := walkToGoMod(filepath.Dir(file)); found {
			return root, nil
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if root, found := walkToGoMod(wd); found {
		return root, nil
	}
	return "", fmt.Errorf("could not locate go.mod from %s", wd)
}

func walkToGoMod(dir string) (string, bool) {
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}
