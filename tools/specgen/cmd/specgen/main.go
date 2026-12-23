package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

const (
	defaultJarPath  = "tools/tla/tla2tools.jar"
	defaultLockFile = "verification/tla/generated/proofs.lock.json"
)

type cliFlags struct {
	specPath    string
	composePath string
	goOut       string
	tlaOut      string
	check       bool
	verify      bool
	lockFile    string
	jarPath     string
	force       bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	flags, code := parseFlags(args, stderr)
	if code != 0 {
		return code
	}
	if flags.composePath != "" {
		return runCompose(flags, stderr)
	}
	ir, err := specgen.LoadAndValidate(flags.specPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: load spec: %v\n", err)
		return 1
	}
	if flags.goOut != "" {
		files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: generate Go: %v\n", err)
			return 1
		}
		if err := emitFiles(flags.goOut, files, "Go", flags.check); err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return 1
		}
	}
	moduleName := ir.SpecName
	if flags.tlaOut != "" {
		tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{ModuleName: moduleName})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: generate TLA: %v\n", err)
			return 1
		}
		tlaFiles := map[string][]byte{
			moduleName + ".tla": tlaBytes,
			moduleName + ".cfg": cfgBytes,
		}
		if err := emitFiles(flags.tlaOut, tlaFiles, "TLA", flags.check); err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return 1
		}
	}
	return verifyGeneratedTLA(moduleName, flags, stderr)
}

func runCompose(flags cliFlags, stderr io.Writer) int {
	ir, err := specgen.LoadAndValidateCompose(flags.composePath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: load compose: %v\n", err)
		return 1
	}
	tlaBytes, cfgBytes, err := specgen.GenerateComposeTLA(ir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: generate compose TLA: %v\n", err)
		return 1
	}
	files := map[string][]byte{
		ir.Name + ".tla": tlaBytes,
		ir.Name + ".cfg": cfgBytes,
	}
	if err := emitFiles(flags.tlaOut, files, "TLA", flags.check); err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
		return 1
	}
	return verifyGeneratedTLA(ir.Name, flags, stderr)
}

func verifyGeneratedTLA(moduleName string, flags cliFlags, stderr io.Writer) int {
	if !flags.verify {
		return 0
	}
	opts := tlcrunner.Options{
		SpecName: moduleName,
		SpecDir:  flags.tlaOut,
		JarPath:  flags.jarPath,
		LockFile: flags.lockFile,
		Force:    flags.force,
		Workers:  1,
	}
	res, err := tlcrunner.Verify(context.Background(), opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: verify TLA: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "specgen: verified %s sha256=%s cacheHit=%t distinctStates=%d\n",
		res.SpecName, res.SHA256, res.CacheHit, res.DistinctStates)
	return 0
}

func parseFlags(args []string, stderr io.Writer) (cliFlags, int) {
	fs := flag.NewFlagSet("specgen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", "", "path to the actor spec Go source file")
	composePath := fs.String("compose", "", "path to the cross-actor compose Go source file")
	goOut := fs.String("go-out", "", "directory for generated Go files")
	tlaOut := fs.String("tla-out", "", "directory for generated TLA+ files")
	check := fs.Bool("check", false, "verify generated files are up to date without writing")
	verify := fs.Bool("verify", false, "run TLC verification over generated TLA+ files")
	lockFile := fs.String("lock-file", defaultLockFile, "path to proofs.lock.json cache")
	jarPath := fs.String("jar", tla2tools.ResolveJarPath(defaultJarPath), "path to pinned tla2tools.jar")
	force := fs.Bool("force", false, "force TLC re-verification ignoring lock cache")
	if err := fs.Parse(args); err != nil {
		return cliFlags{}, 2
	}
	if *specPath == "" && *composePath == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --spec or --compose is required")
		return cliFlags{}, 2
	}
	if *specPath != "" && *composePath != "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --spec and --compose are mutually exclusive")
		return cliFlags{}, 2
	}
	if *composePath != "" {
		if *goOut != "" {
			_, _ = fmt.Fprintln(stderr, "specgen: --compose does not support --go-out")
			return cliFlags{}, 2
		}
		if *tlaOut == "" {
			_, _ = fmt.Fprintln(stderr, "specgen: --compose requires --tla-out")
			return cliFlags{}, 2
		}
	} else if *goOut == "" && *tlaOut == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --go-out or --tla-out is required")
		return cliFlags{}, 2
	}
	if *verify && *tlaOut == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --verify requires --tla-out")
		return cliFlags{}, 2
	}
	return cliFlags{
		specPath:    *specPath,
		composePath: *composePath,
		goOut:       *goOut,
		tlaOut:      *tlaOut,
		check:       *check,
		verify:      *verify,
		lockFile:    *lockFile,
		jarPath:     *jarPath,
		force:       *force,
	}, 0
}

func emitFiles(dir string, files map[string][]byte, kind string, check bool) error {
	if check {
		return checkFiles(dir, files, kind)
	}
	if kind == "TLA" {
		return writeTLAFiles(dir, files)
	}
	return writePrivateFiles(dir, files)
}

func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func writePrivateFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for _, name := range sortedNames(files) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o600); err != nil {
			return err
		}
	}
	return nil
}

// writeTLAFiles stores generated TLC model/config inputs using the baseline
// creation modes; existing caller-supplied directories and files retain their
// mode and ownership. Container verification stages dedicated readable copies
// inside tlcrunner only after the container runtime branch is selected.
func writeTLAFiles(dir string, files map[string][]byte) error {
	//nolint:gosec // G301: fresh TLC output directories keep the documented baseline 0755 layout; existing directories keep their mode and container inputs are staged separately.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range sortedNames(files) {
		//nolint:gosec // G306: fresh TLC model/config files keep the documented baseline 0644 layout; existing files keep their mode and container inputs are staged separately.
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			return err
		}
	}
	return nil
}

func checkFiles(dir string, files map[string][]byte, kind string) error {
	var drift []string
	for _, name := range sortedNames(files) {
		//nolint:gosec // G304: name comes from the internally generated file set and is joined to the output directory.
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				drift = append(drift, name)
				continue
			}
			return fmt.Errorf("read %s: %w", name, err)
		}
		if !bytes.Equal(got, files[name]) {
			drift = append(drift, name)
		}
	}
	if len(drift) > 0 {
		return fmt.Errorf("generated %s files out of date: %v", kind, drift)
	}
	return nil
}
