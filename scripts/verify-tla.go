//go:build ignore

// Command verify-tla regenerates TLA+ models from actor specs, checks for
// drift, and runs TLC verification against proofs.lock.json.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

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

	jarPath := filepath.Join(root, "tools", "tla", "tla2tools.jar")
	if err := tla2tools.Ensure(context.Background(), jarPath, os.Stdout); err != nil {
		return fmt.Errorf("ensure tla2tools.jar: %w", err)
	}

	outDir := filepath.Join(root, "verification", "tla", "generated")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	lockFile := filepath.Join(outDir, "proofs.lock.json")

	tmpDir, err := os.MkdirTemp("", "erya-specgen-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	bin := filepath.Join(tmpDir, "specgen")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if err := runChecked("go", "build", "-o", bin, "./tools/specgen/cmd/specgen"); err != nil {
		return err
	}

	for _, spec := range specs {
		fmt.Fprintf(os.Stdout, "specgen: generating TLA+ for %s\n", spec)
		if err := verifySpec(bin, spec, outDir, lockFile, jarPath, force); err != nil {
			return err
		}
	}
	for _, compose := range composes {
		fmt.Fprintf(os.Stdout, "specgen: generating compose TLA+ for %s\n", compose)
		if err := verifyCompose(bin, compose, outDir, lockFile, jarPath, force); err != nil {
			return err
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

func verifyCompose(bin, compose, outDir, lockFile, jarPath string, force bool) error {
	if err := runChecked(bin, "--compose", compose, "--tla-out", outDir); err != nil {
		return err
	}
	if err := runChecked(bin, "--compose", compose, "--tla-out", outDir, "--check"); err != nil {
		return err
	}
	args := []string{
		"--compose", compose,
		"--tla-out", outDir,
		"--verify",
		"--lock-file", lockFile,
		"--jar", jarPath,
	}
	if force {
		args = append(args, "--force")
	}
	return runChecked(bin, args...)
}

func verifySpec(bin, spec, outDir, lockFile, jarPath string, force bool) error {
	if err := runChecked(bin, "--spec", spec, "--tla-out", outDir); err != nil {
		return err
	}
	if err := runChecked(bin, "--spec", spec, "--tla-out", outDir, "--check"); err != nil {
		return err
	}
	args := []string{
		"--spec", spec,
		"--tla-out", outDir,
		"--verify",
		"--lock-file", lockFile,
		"--jar", jarPath,
	}
	if force {
		args = append(args, "--force")
	}
	return runChecked(bin, args...)
}

func runChecked(exe string, args ...string) error {
	cmd := exec.CommandContext(context.Background(), exe, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w", exe, args, err)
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
