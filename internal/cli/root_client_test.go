package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/server"
)

type runResult struct {
	err    error
	code   int
	stdout string
	stderr string
}

func runCLI(t *testing.T, args []string, opts ...RootOption) runResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := ExecuteContext(ctx, args, strings.NewReader(""), &stdout, &stderr, opts...)
	return runResult{
		err:    err,
		code:   ExitCode(err),
		stdout: stdout.String(),
		stderr: stderr.String(),
	}
}

func newRealControlPlaneHandler(t *testing.T) http.Handler {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), server.Options{})
	if err != nil {
		_ = cluster.Close()
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() {
		if drainErr := cluster.WaitOutboxDrained(5 * time.Second); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return srv.Handler()
}

func newCountingServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

func assertNoCredentialLeak(t *testing.T, res runResult, secret string) {
	t.Helper()
	if strings.Contains(res.stdout, secret) {
		t.Fatalf("stdout leaked secret %q: %q", secret, res.stdout)
	}
	if strings.Contains(res.stderr, secret) {
		t.Fatalf("stderr leaked secret %q: %q", secret, res.stderr)
	}
}

func TestHealth_HappyPath_TextAndJSON(t *testing.T) {
	ts := httptest.NewServer(newRealControlPlaneHandler(t))
	defer ts.Close()

	res := runCLI(t, []string{"health", "--server", ts.URL})
	if res.err != nil {
		t.Fatalf("health text error: %v (stderr=%q)", res.err, res.stderr)
	}
	if res.code != ExitOK {
		t.Fatalf("health text exit code = %d, want %d", res.code, ExitOK)
	}
	if res.stdout != "ok\n" {
		t.Fatalf("health text stdout = %q, want %q", res.stdout, "ok\n")
	}
	if res.stderr != "" {
		t.Fatalf("health text stderr = %q, want empty", res.stderr)
	}

	jsonRes := runCLI(t, []string{"health", "--server", ts.URL + "/", "--json"})
	if jsonRes.err != nil {
		t.Fatalf("health json error: %v", jsonRes.err)
	}
	if jsonRes.code != ExitOK {
		t.Fatalf("health json exit code = %d, want %d", jsonRes.code, ExitOK)
	}
	if jsonRes.stderr != "" {
		t.Fatalf("health json stderr = %q, want empty", jsonRes.stderr)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonRes.stdout)), &payload); err != nil {
		t.Fatalf("health json output invalid: %v (%q)", err, jsonRes.stdout)
	}
	if len(payload) != 1 || payload["status"] != "ok" {
		t.Fatalf("health json payload = %v, want {\"status\":\"ok\"}", payload)
	}
}

func TestVersion_HappyPath_TextAndJSON(t *testing.T) {
	info := BuildInfo{Version: "1.2.3", Commit: "abc1234", BuildDate: "2026-12-21T00:00:00Z"}

	res := runCLI(t, []string{"version", "--server", "http://127.0.0.1:1"}, WithBuildInfo(info))
	if res.err != nil {
		t.Fatalf("version text error: %v", res.err)
	}
	if res.code != ExitOK || res.stderr != "" {
		t.Fatalf("version text code=%d stderr=%q", res.code, res.stderr)
	}
	wantText := "erya 1.2.3 (commit=abc1234, built=2026-12-21T00:00:00Z)\n"
	if res.stdout != wantText {
		t.Fatalf("version text stdout = %q, want %q", res.stdout, wantText)
	}

	jsonRes := runCLI(t, []string{"version", "--json", "--server", "http://127.0.0.1:1"}, WithBuildInfo(info))
	if jsonRes.err != nil {
		t.Fatalf("version json error: %v", jsonRes.err)
	}
	if jsonRes.code != ExitOK || jsonRes.stderr != "" {
		t.Fatalf("version json code=%d stderr=%q", jsonRes.code, jsonRes.stderr)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonRes.stdout)), &got); err != nil {
		t.Fatalf("version json output invalid: %v (%q)", err, jsonRes.stdout)
	}
	if got["version"] != info.Version || got["commit"] != info.Commit || got["build_date"] != info.BuildDate {
		t.Fatalf("version json payload = %v", got)
	}
}

func TestConfigPrecedence_FlagOverEnvOverDefault(t *testing.T) {
	t.Setenv("ERYA_SERVER", "http://env.example:9000/")
	t.Setenv("ERYA_IDENTITY", "user:env")
	t.Setenv("ERYA_JSON", "true")
	t.Setenv("ERYA_TIMEOUT", "20s")

	flagRoot := NewRootCmd()
	flagSets := map[string]string{
		"server":   "http://flag.example:8000/",
		"identity": "user:flag",
		"json":     "false",
		"timeout":  "30s",
		"batch-id": "flag-batch",
	}
	for name, value := range flagSets {
		if err := flagRoot.PersistentFlags().Set(name, value); err != nil {
			t.Fatalf("set flag %s: %v", name, err)
		}
	}
	cfg, err := ResolveConfig(flagRoot, os.Getenv)
	if err != nil {
		t.Fatalf("ResolveConfig(flags): %v", err)
	}
	if cfg.Server != "http://flag.example:8000" {
		t.Fatalf("flag server = %q", cfg.Server)
	}
	if cfg.Identity != "user:flag" {
		t.Fatalf("flag identity = %q", cfg.Identity)
	}
	if cfg.BatchID != "flag-batch" {
		t.Fatalf("flag batch id = %q", cfg.BatchID)
	}
	if cfg.JSON {
		t.Fatalf("flag json = true, want false overriding env true")
	}
	if cfg.Timeout != 30*time.Second {
		t.Fatalf("flag timeout = %s, want 30s", cfg.Timeout)
	}

	envRoot := NewRootCmd()
	envCfg, err := ResolveConfig(envRoot, os.Getenv)
	if err != nil {
		t.Fatalf("ResolveConfig(env): %v", err)
	}
	if envCfg.Server != "http://env.example:9000" {
		t.Fatalf("env server = %q", envCfg.Server)
	}
	if envCfg.Identity != "user:env" || !envCfg.JSON || envCfg.Timeout != 20*time.Second {
		t.Fatalf("env config = %+v", envCfg)
	}

	defaultRoot := NewRootCmd()
	defCfg, err := ResolveConfig(defaultRoot, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ResolveConfig(default): %v", err)
	}
	if defCfg.Server != DefaultServerURL || defCfg.PrincipalKind != DefaultPrincipalKind ||
		defCfg.Timeout != DefaultTimeout || defCfg.JSON {
		t.Fatalf("default config = %+v", defCfg)
	}
}

func TestClient_DoJSON_PropagatesPrincipalAndBearerHeaders(t *testing.T) {
	handler := newRealControlPlaneHandler(t)
	var mu sync.Mutex
	var captured http.Header
	var capturedQuery string
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		captured = r.Header.Clone()
		capturedQuery = r.URL.RawQuery
		mu.Unlock()
		handler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	client, err := NewClient(GlobalOptions{
		Server:        ts.URL,
		PrincipalKind: "AGENT",
		Identity:      "agent:bot-1",
		OnBehalfOf:    "user:alice",
		BatchID:       "batch-1",
		Token:         "tok-123",
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var response map[string]any
	if err := client.DoJSON(ctx, http.MethodGet, "/api/v1/catalog", map[string][]string{"probe": {"1"}}, nil, &response); err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	if response == nil {
		t.Fatalf("catalog response is nil")
	}
	mu.Lock()
	defer mu.Unlock()
	wantHeaders := map[string]string{
		"Accept":                   "application/json",
		server.HeaderPrincipalKind: "AGENT",
		server.HeaderIdentityID:    "agent:bot-1",
		server.HeaderOnBehalfOf:    "user:alice",
		server.HeaderBatchID:       "batch-1",
		"Authorization":            "Bearer tok-123",
	}
	for name, want := range wantHeaders {
		if got := captured.Get(name); got != want {
			t.Errorf("header %s = %q, want %q", name, got, want)
		}
	}
	if capturedQuery != "probe=1" {
		t.Errorf("query = %q, want probe=1", capturedQuery)
	}
}

func TestCLI_UnknownFlagAndExtraArgs_ReturnExitUsage(t *testing.T) {
	cases := [][]string{
		{"health", "--nope"},
		{"health", "extra"},
		{"health", "--secret-unknown-flag", "value"},
		{"definitely-not-a-command"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			res := runCLI(t, args)
			if res.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
			}
			if res.err == nil {
				t.Fatalf("expected error")
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if strings.TrimSpace(res.stderr) == "" {
				t.Fatalf("stderr is empty, want diagnostic")
			}
		})
	}
}

func TestCLI_UnreachableServer_ReturnsExitGeneral(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	res := runCLI(t, []string{"health", "--server", "http://" + addr, "--timeout", "1s"})
	if res.code != ExitGeneral {
		t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitGeneral, res.err)
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if strings.TrimSpace(res.stderr) == "" {
		t.Fatalf("stderr is empty, want diagnostic")
	}
}

func TestClient_HTTPStatusToExitCodeMapping(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   int
	}{
		{http.StatusBadRequest, "INVALID_INPUT", ExitUsage},
		{http.StatusUnauthorized, "UNAUTHORIZED", ExitAuth},
		{http.StatusForbidden, "PERMISSION_DENIED", ExitAuth},
		{http.StatusNotFound, "NOT_FOUND", ExitNotFound},
		{http.StatusConflict, "STALE_EPOCH", ExitConflict},
		{http.StatusInternalServerError, "INTERNAL_ERROR", ExitGeneral},
		{http.StatusServiceUnavailable, "SEARCH_UNAVAILABLE", ExitGeneral},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				server.WriteError(w, tc.status, tc.code, "server boom")
			}))
			defer ts.Close()
			res := runCLI(t, []string{"health", "--server", ts.URL})
			if res.code != tc.want {
				t.Fatalf("exit code = %d, want %d (err=%v)", res.code, tc.want, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if !strings.Contains(res.stderr, tc.code) {
				t.Fatalf("stderr = %q, want API code %q", res.stderr, tc.code)
			}
		})
	}
}

func TestClient_NonJSON502HTMLBody_HandledCleanly(t *testing.T) {
	longHTML := "<html><body>" + strings.Repeat("upstream-gateway-error ", 200) + "</body></html>"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, longHTML)
	}))
	defer ts.Close()

	res := runCLI(t, []string{"health", "--server", ts.URL})
	if res.code != ExitGeneral {
		t.Fatalf("exit code = %d, want %d", res.code, ExitGeneral)
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if !strings.Contains(res.stderr, "502") {
		t.Fatalf("stderr = %q, want HTTP 502 diagnostic", res.stderr)
	}
	if len(res.stderr) > 400 {
		t.Fatalf("stderr length = %d, want bounded diagnostic", len(res.stderr))
	}
}

func TestConfig_InvalidTimeoutOrBoolEnv_ReturnsExitUsage(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{
			name: "timeout_abc",
			env:  map[string]string{"ERYA_TIMEOUT": "abc"},
		},
		{
			name: "timeout_negative",
			env:  map[string]string{"ERYA_TIMEOUT": "-1s"},
		},
		{
			name: "timeout_zero",
			env:  map[string]string{"ERYA_TIMEOUT": "0s"},
		},
		{
			name: "json_maybe",
			env:  map[string]string{"ERYA_JSON": "maybe"},
		},
		{
			name: "principal_kind_root",
			args: []string{"--principal-kind", "ROOT"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			args := []string{"health", "--server", "http://127.0.0.1:1"}
			args = append(args, tc.args...)
			res := runCLI(t, args)
			if res.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (err=%v stderr=%q)", res.code, ExitUsage, res.err, res.stderr)
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
		})
	}
}

func TestRootClient_Adversarial(t *testing.T) {
	t.Run("crlf_header_injection_identity", func(t *testing.T) {
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		res := runCLI(t, []string{
			"health", "--server", ts.URL,
			"--identity", "user:alice\r\nX-Injected: evil",
		})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d", res.code, ExitUsage)
		}
		if hits.Load() != 0 {
			t.Fatalf("server received %d requests, want 0", hits.Load())
		}
		if res.stdout != "" {
			t.Fatalf("stdout = %q, want empty", res.stdout)
		}
	})

	t.Run("crlf_header_injection_token", func(t *testing.T) {
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		const secret = "secret\nEvil: 1"
		res := runCLI(t, []string{"health", "--server", ts.URL, "--token", secret})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d", res.code, ExitUsage)
		}
		if hits.Load() != 0 {
			t.Fatalf("server received %d requests, want 0", hits.Load())
		}
		assertNoCredentialLeak(t, res, "secret")
	})

	t.Run("nul_byte_in_batch_id", func(t *testing.T) {
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		res := runCLI(t, []string{"health", "--server", ts.URL, "--batch-id", "b1\x00x"})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d", res.code, ExitUsage)
		}
		if hits.Load() != 0 {
			t.Fatalf("server received %d requests, want 0", hits.Load())
		}
	})

	t.Run("redirect_credential_leak_blocked", func(t *testing.T) {
		var evilHits atomic.Int64
		evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			evilHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}))
		defer evil.Close()
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
		}))
		defer redirect.Close()
		const token = "redirect-secret-token-abc"
		res := runCLI(t, []string{"health", "--server", redirect.URL, "--token", token})
		if res.code == ExitOK {
			t.Fatalf("exit code = 0, want non-zero on redirect refusal")
		}
		if res.code != ExitGeneral {
			t.Fatalf("exit code = %d, want %d", res.code, ExitGeneral)
		}
		if evilHits.Load() != 0 {
			t.Fatalf("redirect target received %d requests, want 0", evilHits.Load())
		}
		assertNoCredentialLeak(t, res, token)
	})

	t.Run("url_scheme_and_userinfo_rejected", func(t *testing.T) {
		liveTS, liveHits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		withUserInfo := strings.Replace(liveTS.URL, "http://", "http://user:livepass@", 1)
		cases := []struct {
			name      string
			server    string
			forbidden string
			zeroHit   bool
		}{
			{name: "file_scheme", server: "file:///etc/passwd"},
			{name: "gopher_scheme", server: "gopher://127.0.0.1:70"},
			{name: "ftp_scheme", server: "ftp://127.0.0.1:21"},
			{name: "missing_scheme", server: "127.0.0.1:8080"},
			{name: "embedded_userinfo_static", server: "http://user:pass@127.0.0.1:8080", forbidden: "pass"},
			{name: "embedded_userinfo_live", server: withUserInfo, forbidden: "livepass", zeroHit: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := runCLI(t, []string{"health", "--server", tc.server})
				if res.code != ExitUsage {
					t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
				}
				if res.stdout != "" {
					t.Fatalf("stdout = %q, want empty", res.stdout)
				}
				if tc.forbidden != "" {
					assertNoCredentialLeak(t, res, tc.forbidden)
				}
				if tc.zeroHit && liveHits.Load() != 0 {
					t.Fatalf("live server received %d requests, want 0", liveHits.Load())
				}
			})
		}
	})

	t.Run("token_never_leaked_on_network_error", func(t *testing.T) {
		const token = "super-secret-tok-999"
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			t.Fatalf("close listener: %v", err)
		}
		res := runCLI(t, []string{"health", "--server", "http://" + addr, "--token", token, "--timeout", "1s"})
		if res.code != ExitGeneral {
			t.Fatalf("unreachable exit code = %d, want %d", res.code, ExitGeneral)
		}
		assertNoCredentialLeak(t, res, token)

		for _, tc := range []struct {
			status int
			code   string
			want   int
		}{
			{http.StatusUnauthorized, "UNAUTHORIZED", ExitAuth},
			{http.StatusInternalServerError, "INTERNAL_ERROR", ExitGeneral},
		} {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				server.WriteError(w, tc.status, tc.code, "boom")
			}))
			res = runCLI(t, []string{"health", "--server", ts.URL, "--token", token})
			ts.Close()
			if res.code != tc.want {
				t.Fatalf("status %d exit code = %d, want %d", tc.status, res.code, tc.want)
			}
			assertNoCredentialLeak(t, res, token)
		}
	})

	t.Run("oversized_response_body_capped", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			chunk := bytes.Repeat([]byte("a"), 1<<20)
			for i := 0; i < 17; i++ {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}))
		defer ts.Close()
		res := runCLI(t, []string{"health", "--server", ts.URL, "--timeout", "10s"})
		if res.code != ExitGeneral {
			t.Fatalf("exit code = %d, want %d", res.code, ExitGeneral)
		}
		if !strings.Contains(strings.ToLower(res.stderr), "exceed") {
			t.Fatalf("stderr = %q, want size cap diagnostic", res.stderr)
		}
		if res.stdout != "" {
			t.Fatalf("stdout = %q, want empty", res.stdout)
		}
	})

	t.Run("user_with_on_behalf_of_rejected", func(t *testing.T) {
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		res := runCLI(t, []string{
			"health", "--server", ts.URL,
			"--principal-kind", "USER",
			"--identity", "user:alice",
			"--on-behalf-of", "user:bob",
		})
		if res.code != ExitUsage {
			t.Fatalf("exit code = %d, want %d", res.code, ExitUsage)
		}
		if hits.Load() != 0 {
			t.Fatalf("server received %d requests, want 0", hits.Load())
		}
	})

	t.Run("missing_principal_prefix_rejected", func(t *testing.T) {
		cases := [][]string{
			{"--principal-kind", "USER", "--identity", "alice"},
			{"--principal-kind", "AGENT", "--identity", "bot-1"},
			{"--principal-kind", "AGENT", "--identity", "agent:bot-1", "--on-behalf-of", "bob"},
		}
		for _, extra := range cases {
			ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
			args := append([]string{"health", "--server", ts.URL}, extra...)
			res := runCLI(t, args)
			if res.code != ExitUsage {
				t.Fatalf("args %v exit code = %d, want %d (err=%v)", extra, res.code, ExitUsage, res.err)
			}
			if hits.Load() != 0 {
				t.Fatalf("args %v server received %d requests, want 0", extra, hits.Load())
			}
		}
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		res := runCLI(t, []string{
			"health", "--server", ts.URL,
			"--principal-kind", "AGENT",
			"--identity", "agent:bot-1",
			"--on-behalf-of", "user:alice",
		})
		if res.err != nil || res.code != ExitOK {
			t.Fatalf("valid agent principal failed: code=%d err=%v stderr=%q", res.code, res.err, res.stderr)
		}
		if hits.Load() != 1 {
			t.Fatalf("valid agent server hits = %d, want 1", hits.Load())
		}
	})

	t.Run("command_tree_state_isolation", func(t *testing.T) {
		info := BuildInfo{Version: "9.9.9", Commit: "deadbeef", BuildDate: "2026-01-01"}
		first := NewRootCmd(WithBuildInfo(info))
		var out1, err1 bytes.Buffer
		first.SetArgs([]string{"version", "--json"})
		first.SetOut(&out1)
		first.SetErr(&err1)
		if err := first.Execute(); err != nil {
			t.Fatalf("first execute: %v (stderr=%q)", err, err1.String())
		}
		if !strings.Contains(out1.String(), `"version":"9.9.9"`) {
			t.Fatalf("first stdout = %q, want JSON version", out1.String())
		}
		second := NewRootCmd(WithBuildInfo(info))
		var out2, err2 bytes.Buffer
		second.SetArgs([]string{"version"})
		second.SetOut(&out2)
		second.SetErr(&err2)
		if err := second.Execute(); err != nil {
			t.Fatalf("second execute: %v (stderr=%q)", err, err2.String())
		}
		want := "erya 9.9.9 (commit=deadbeef, built=2026-01-01)\n"
		if out2.String() != want {
			t.Fatalf("second stdout = %q, want %q", out2.String(), want)
		}
	})
}

func TestExitCode_AndCLIError(t *testing.T) {
	if got := ExitCode(nil); got != ExitOK {
		t.Fatalf("ExitCode(nil) = %d, want %d", got, ExitOK)
	}
	if got := ExitCode(errors.New("raw")); got != ExitGeneral {
		t.Fatalf("ExitCode(raw) = %d, want %d", got, ExitGeneral)
	}
	cause := errors.New("root cause")
	cliErr := &CLIError{Code: ExitConflict, APICode: "STALE_EPOCH", Message: "stale epoch", Cause: cause}
	if got := ExitCode(cliErr); got != ExitConflict {
		t.Fatalf("ExitCode(cliErr) = %d, want %d", got, ExitConflict)
	}
	wrapped := fmt.Errorf("wrapped: %w", cliErr)
	if !errors.Is(wrapped, cause) {
		t.Fatalf("errors.Is(wrapped, cause) = false, want true")
	}
	if got := ExitCode(wrapped); got != ExitConflict {
		t.Fatalf("ExitCode(wrapped) = %d, want %d", got, ExitConflict)
	}
	if !strings.Contains(cliErr.Error(), "STALE_EPOCH") || !strings.Contains(cliErr.Error(), "stale epoch") {
		t.Fatalf("CLIError.Error() = %q, want api code and message", cliErr.Error())
	}
}

func TestOutputHelpers_JSONAndTable(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, map[string]string{"status": "ok"}); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if buf.String() != "{\"status\":\"ok\"}\n" {
		t.Fatalf("WriteJSON output = %q", buf.String())
	}
	buf.Reset()
	if err := WriteTable(&buf, []string{"NAME", "MODE"}, [][]string{{"sales", "RW"}, {"hr", "RO"}}); err != nil {
		t.Fatalf("WriteTable: %v", err)
	}
	table := buf.String()
	for _, want := range []string{"NAME", "MODE", "sales", "RW", "hr", "RO"} {
		if !strings.Contains(table, want) {
			t.Fatalf("WriteTable output missing %q: %q", want, table)
		}
	}
}

func TestRuntimeClient_ValidatesPrincipal(t *testing.T) {
	ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
	okRT := &Runtime{opts: GlobalOptions{
		Server:        ts.URL,
		PrincipalKind: "AGENT",
		Identity:      "agent:bot-1",
		OnBehalfOf:    "user:alice",
		BatchID:       "batch-1",
		Timeout:       time.Second,
	}}
	client, err := okRT.Client()
	if err != nil || client == nil {
		t.Fatalf("Runtime.Client() valid principal: client=%v err=%v", client, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("client construction made %d network requests, want 0", hits.Load())
	}
	badRT := &Runtime{opts: GlobalOptions{
		Server:        ts.URL,
		PrincipalKind: "USER",
		Identity:      "alice",
		Timeout:       time.Second,
	}}
	if _, err := badRT.Client(); ExitCode(err) != ExitUsage {
		t.Fatalf("Runtime.Client() invalid principal exit code = %d, want %d (err=%v)", ExitCode(err), ExitUsage, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid client construction made %d network requests, want 0", hits.Load())
	}
}
