package formallock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRepo_CatchesUnlockedPositiveFormalTest(t *testing.T) {
	dir := t.TempDir()
	pkgDir := filepath.Join(dir, "tools", "specgen")
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src := `//go:build formal

package specgen_test

import (
	"context"
	"testing"
)

type fakeRunner struct{}
func (fakeRunner) Verify(context.Context, any) (any, error) { return nil, nil }

func runModel(t *testing.T) {
	var r fakeRunner
	_, _ = r.Verify(context.Background(), nil)
}

func TestFormalSpace_PositiveAndStateBudget(t *testing.T) {
	runModel(t)
}

func TestFormalSpace_NegControl_Violation(t *testing.T) {
	runModel(t)
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "formal_space_test.go"), []byte(src), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	violations, err := CheckRepo(dir)
	if err != nil {
		t.Fatalf("CheckRepo: %v", err)
	}
	if len(violations) != 1 {
		t.Fatalf("got %d violations (%v), want 1", len(violations), violations)
	}
	if violations[0].Func != "TestFormalSpace_PositiveAndStateBudget" {
		t.Fatalf("violation func = %q, want TestFormalSpace_PositiveAndStateBudget", violations[0].Func)
	}
	if formatted := FormatViolations(violations); formatted == nil || !strings.Contains(formatted.Error(), "TestFormalSpace_PositiveAndStateBudget") {
		t.Fatalf("unexpected formatted error: %v", formatted)
	}
}

func TestCheckRepo_PassesLockedAndExemptTests(t *testing.T) {
	dir := t.TempDir()
	pkgDir := filepath.Join(dir, "pkg")
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	helperSrc := `//go:build formal

package pkg_test

import "testing"

type runner struct{}
func (runner) Verify() {}

func runTLC(t *testing.T) {
	var r runner
	r.Verify()
}

func shouldSkipWithProofLock() bool {
	return true
}
`
	testSrc := `//go:build formal

package pkg_test

import "testing"

func TestFormal_LockedByHelper(t *testing.T) {
	if shouldSkipWithProofLock() {
		return
	}
	runTLC(t)
}

func TestFormal_LockedByLiteral(t *testing.T) {
	_ = "verification/tla/generated/proofs.lock.json"
	runTLC(t)
}

func TestFormal_SyntheticTestdataFixture(t *testing.T) {
	_ = "./testdata/tlamin"
	runTLC(t)
}

func TestFormal_MutantRejected(t *testing.T) {
	runTLC(t)
}

func TestFormal_DriftCheckOnly(t *testing.T) {
}
`
	for name, content := range map[string]string{
		"helper_formal_test.go": helperSrc,
		"cases_formal_test.go":  testSrc,
	} {
		if err := os.WriteFile(filepath.Join(pkgDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	violations, err := CheckRepo(dir)
	if err != nil {
		t.Fatalf("CheckRepo: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("expected 0 violations, got: %v", FormatViolations(violations))
	}
	if err := FormatViolations(violations); err != nil {
		t.Fatalf("expected nil error for empty violations, got: %v", err)
	}
}

func TestCheckRepo_RepositoryClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	violations, err := CheckRepo(root)
	if err != nil {
		t.Fatalf("CheckRepo(%s): %v", root, err)
	}
	if err := FormatViolations(violations); err != nil {
		t.Fatalf("repository formal tests violate proof-lock guard:\n%v", err)
	}
}
