package cli

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
)

func newServerAuthTestCommand(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "erya"}
	registerGlobalFlags(cmd)
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags(%v): %v", args, err)
	}
	return cmd
}

func TestServerAuth_PersistsToken0600AndReusesIt(t *testing.T) {
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), "state")

	token, created, tokenPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}
	if !created {
		t.Fatal("first call did not report creation")
	}
	if len(token) < 64 || strings.TrimSpace(token) != token {
		t.Fatalf("generated token has unexpected shape: len=%d", len(token))
	}
	if tokenPath != filepath.Join(stateDir, serverTokenFilename) {
		t.Fatalf("tokenPath = %q, want %q", tokenPath, filepath.Join(stateDir, serverTokenFilename))
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(raw) != token {
		t.Fatalf("persisted token differs from returned token")
	}

	reused, createdAgain, reusedPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken reuse: %v", err)
	}
	if createdAgain {
		t.Fatal("second call reported creation for existing token")
	}
	if reused != token || reusedPath != tokenPath {
		t.Fatalf("second call did not reuse persisted token")
	}
}

func TestServerAuth_ReplacesEmptyTokenFileAtomically(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	tokenPath := filepath.Join(stateDir, serverTokenFilename)
	if err := os.WriteFile(tokenPath, nil, 0o600); err != nil {
		t.Fatalf("write empty token file: %v", err)
	}

	token, created, gotPath, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}
	if !created || token == "" || gotPath != tokenPath {
		t.Fatalf("empty token file was not replaced: created=%v token=%q path=%q", created, token, gotPath)
	}
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("replaced token mode = %o, want 600", perm)
	}
	if _, _, _, err := EnsurePersistedServerToken("   "); err == nil {
		t.Fatal("empty state dir was accepted")
	}
}

func TestServerAuth_ResolveConfigReadsTokenOnlyOnLoopbackOrExplicitStateDir(t *testing.T) {
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	workDir := t.TempDir()
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(originalWD); chdirErr != nil {
			t.Errorf("restore cwd: %v", chdirErr)
		}
	})
	stateDir := filepath.Join(workDir, serverDefaultStateDir)
	persisted, _, _, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}

	// Loopback server reads the persisted token using the default state dir.
	opts, err := ResolveConfig(newServerAuthTestCommand(t, "--server", "http://127.0.0.1:9999"), nil)
	if err != nil {
		t.Fatalf("ResolveConfig loopback: %v", err)
	}
	if opts.Token != persisted {
		t.Fatalf("loopback token = %q, want persisted token", opts.Token)
	}

	// localhost is also loopback.
	opts, err = ResolveConfig(newServerAuthTestCommand(t, "--server", "http://localhost:9999"), nil)
	if err != nil {
		t.Fatalf("ResolveConfig localhost: %v", err)
	}
	if opts.Token != persisted {
		t.Fatalf("localhost token = %q, want persisted token", opts.Token)
	}

	// Remote server without explicit --state-dir must never attach the local token.
	opts, err = ResolveConfig(newServerAuthTestCommand(t, "--server", "https://remote.example:8443"), nil)
	if err != nil {
		t.Fatalf("ResolveConfig remote: %v", err)
	}
	if opts.Token != "" {
		t.Fatalf("remote server leaked persisted token: %q", opts.Token)
	}

	// ERYA_STATE_DIR alone must not turn a remote server into a local token consumer.
	opts, err = ResolveConfig(newServerAuthTestCommand(t, "--server", "https://remote.example:8443"), func(key string) string {
		if key == envServerStateDir {
			return stateDir
		}
		return ""
	})
	if err != nil {
		t.Fatalf("ResolveConfig remote with env state-dir: %v", err)
	}
	if opts.Token != "" {
		t.Fatalf("remote server leaked token via env state-dir: %q", opts.Token)
	}

	// Explicit --state-dir permits reading the token for a remote server.
	opts, err = ResolveConfig(newServerAuthTestCommand(t,
		"--server", "https://remote.example:8443",
		"--state-dir", stateDir,
	), nil)
	if err != nil {
		t.Fatalf("ResolveConfig remote explicit state-dir: %v", err)
	}
	if opts.Token != persisted {
		t.Fatalf("explicit state-dir token = %q, want persisted token", opts.Token)
	}
}

func TestServerAuth_ExplicitTokenAndDelegationTokenSuppressFallback(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	persisted, _, _, err := EnsurePersistedServerToken(stateDir)
	if err != nil {
		t.Fatalf("EnsurePersistedServerToken: %v", err)
	}

	cases := []struct {
		name      string
		args      []string
		env       map[string]string
		wantToken string
	}{
		{
			name:      "explicit_flag_wins",
			args:      []string{"--token", "explicit-token", "--state-dir", stateDir},
			wantToken: "explicit-token",
		},
		{
			name:      "env_token_wins",
			args:      []string{"--state-dir", stateDir},
			env:       map[string]string{envToken: "env-token"},
			wantToken: "env-token",
		},
		{
			name:      "explicit_empty_token_does_not_fallback",
			args:      []string{"--token", "", "--state-dir", stateDir},
			wantToken: "",
		},
		{
			name:      "delegation_token_suppresses_fallback",
			args:      []string{"--delegation-token", "erya_dlg_abcdef", "--state-dir", stateDir},
			wantToken: "",
		},
		{
			name:      "state_dir_fallback",
			args:      []string{"--state-dir", stateDir},
			wantToken: persisted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			envLookup := func(key string) string {
				if tc.env == nil {
					return ""
				}
				return tc.env[key]
			}
			opts, err := ResolveConfig(newServerAuthTestCommand(t, tc.args...), envLookup)
			if err != nil {
				t.Fatalf("ResolveConfig: %v", err)
			}
			if opts.Token != tc.wantToken {
				t.Fatalf("Token = %q, want %q", opts.Token, tc.wantToken)
			}
		})
	}
}

func TestServerAuth_ConcurrentEnsureReturnsSinglePersistedToken(t *testing.T) {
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
	raw, err := os.ReadFile(filepath.Join(stateDir, serverTokenFilename))
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(raw) != first {
		t.Fatalf("persisted token differs from concurrent result")
	}
}
