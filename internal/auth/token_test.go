package auth

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEnsurePersistedServerTokenCreates0600AndReuses(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")

	token, created, tokenPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}
	if !created {
		t.Fatal("first call did not report creation")
	}
	if len(token) != ServerTokenBytes*2 || strings.TrimSpace(token) != token {
		t.Fatalf("generated token has unexpected shape: len=%d", len(token))
	}
	if tokenPath != filepath.Join(stateDir, ServerTokenFilename) {
		t.Fatalf("tokenPath = %q, want %q", tokenPath, filepath.Join(stateDir, ServerTokenFilename))
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}

	reused, createdAgain, reusedPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken reuse: %v", err)
	}
	if createdAgain || reused != token || reusedPath != tokenPath {
		t.Fatalf("reuse = (%q, %v, %q), want (%q, false, %q)", reused, createdAgain, reusedPath, token, tokenPath)
	}
}

func TestEnsurePersistedServerTokenReplacesEmptyFile(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	tokenPath := filepath.Join(stateDir, ServerTokenFilename)
	if err := os.WriteFile(tokenPath, nil, 0o600); err != nil {
		t.Fatalf("write empty token: %v", err)
	}

	token, created, gotPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}
	if !created || token == "" || gotPath != tokenPath {
		t.Fatalf("empty token replacement = (%q, %v, %q)", token, created, gotPath)
	}
	if _, _, _, err := EnsurePersistedServerToken("   "); err == nil {
		t.Fatal("empty state-dir was accepted")
	}
}

func TestEnsurePersistedServerTokenConcurrentSingleToken(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")
	const callers = 16
	type result struct {
		token   string
		created bool
		err     error
	}
	results := make([]result, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			token, created, _, err := EnsurePersistedServerToken(stateDir)
			results[index] = result{token: token, created: created, err: err}
		}(i)
	}
	wg.Wait()

	first := results[0].token
	createdCount := 0
	for i, got := range results {
		if got.err != nil {
			t.Fatalf("caller %d: %v", i, got.err)
		}
		if got.token == "" || got.token != first {
			t.Fatalf("caller %d token = %q, want %q", i, got.token, first)
		}
		if got.created {
			createdCount++
		}
	}
	if createdCount != 1 {
		t.Fatalf("created count = %d, want 1", createdCount)
	}
}

func TestReadPersistedServerTokenDoesNotCreate(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "missing")
	token, present, tokenPath, err := ReadPersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("ReadPersistedServerToken: %v", err)
	}
	if token != "" || present {
		t.Fatalf("missing token = (%q, %v), want empty and absent", token, present)
	}
	if tokenPath != filepath.Join(stateDir, ServerTokenFilename) {
		t.Fatalf("tokenPath = %q", tokenPath)
	}
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("read created state directory: %v", err)
	}
}
