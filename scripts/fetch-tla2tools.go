//go:build ignore

// Command fetch-tla2tools idempotently downloads and SHA-256-verifies erya's
// pinned tla2tools.jar.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/lonegunmanb/erya/tools/tla2tools"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fetch-tla2tools: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	root, err := findRepoRoot()
	if err != nil {
		return err
	}
	jarPath := filepath.Join(root, "tools", "tla", "tla2tools.jar")
	return tla2tools.Ensure(context.Background(), jarPath, os.Stdout)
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
