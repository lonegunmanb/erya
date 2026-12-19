package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/lonegunmanb/erya/tools/specgen"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	specPath, goOut, check, code := parseFlags(args, stderr)
	if code != 0 {
		return code
	}
	ir, err := specgen.LoadAndValidate(specPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: load spec: %v\n", err)
		return 1
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: generate Go: %v\n", err)
		return 1
	}
	if check {
		if err := checkFiles(goOut, files); err != nil {
			_, _ = fmt.Fprintf(stderr, "specgen: %v\n", err)
			return 1
		}
		return 0
	}
	if err := writeFiles(goOut, files); err != nil {
		_, _ = fmt.Fprintf(stderr, "specgen: write: %v\n", err)
		return 1
	}
	return 0
}

func parseFlags(args []string, stderr io.Writer) (string, string, bool, int) {
	fs := flag.NewFlagSet("specgen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", "", "path to the actor spec Go source file")
	goOut := fs.String("go-out", "", "directory for generated Go files")
	check := fs.Bool("check", false, "verify generated files are up to date without writing")
	_ = fs.String("tla-out", "", "reserved for TLA+ output (slice 008)")
	_ = fs.Bool("verify", false, "reserved for TLA+ verification (slice 008)")
	if err := fs.Parse(args); err != nil {
		return "", "", false, 2
	}
	if *specPath == "" || *goOut == "" {
		_, _ = fmt.Fprintln(stderr, "specgen: --spec and --go-out are required")
		return "", "", false, 2
	}
	return *specPath, *goOut, *check, 0
}

func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range sortedNames(files) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			return err
		}
	}
	return nil
}

func checkFiles(dir string, files map[string][]byte) error {
	var drift []string
	for _, name := range sortedNames(files) {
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
		return fmt.Errorf("generated Go files out of date: %v", drift)
	}
	return nil
}
