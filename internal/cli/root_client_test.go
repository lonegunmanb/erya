package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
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

func captureProcessStderr(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = writer
	captured := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		captured <- string(data)
	}()
	defer func() { os.Stderr = original }()
	fn()
	_ = writer.Close()
	output := <-captured
	_ = reader.Close()
	return output
}

func assertNoCredentialLeak(t *testing.T, res runResult, secret string) {
	t.Helper()
	if strings.Contains(res.stdout, secret) {
		t.Fatalf("stdout leaked secret %q: %q", secret, res.stdout)
	}
	if strings.Contains(res.stderr, secret) {
		t.Fatalf("stderr leaked secret %q: %q", secret, res.stderr)
	}
	if res.err != nil && strings.Contains(res.err.Error(), secret) {
		t.Fatalf("returned error leaked secret %q: %q", secret, res.err.Error())
	}
	var cliErr *CLIError
	if errors.As(res.err, &cliErr) && cliErr != nil {
		if strings.Contains(cliErr.Message, secret) || strings.Contains(cliErr.APICode, secret) {
			t.Fatalf("CLIError leaked secret %q: %+v", secret, cliErr)
		}
	}
}

const (
	http2DebugHelperEnv = "ERYA_TEST_HTTP2_DEBUG_HELPER"
	http2DebugServerEnv = "ERYA_TEST_HTTP2_DEBUG_SERVER"
	http2DebugTokenEnv  = "ERYA_TEST_HTTP2_DEBUG_TOKEN"
	http1IdleHelperEnv  = "ERYA_TEST_HTTP1_IDLE_HELPER"
	http1IdleServerEnv  = "ERYA_TEST_HTTP1_IDLE_SERVER"
	http1IdleTokenEnv   = "ERYA_TEST_HTTP1_IDLE_TOKEN"
)

func childEnvWithout(keys ...string) []string {
	blocked := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		blocked[key] = struct{}{}
	}
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, skip := blocked[key]; !skip {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func TestClient_HTTP2DebugDoesNotLeakBearerToken(t *testing.T) {
	if os.Getenv(http2DebugHelperEnv) == "1" {
		runHTTP2DebugChild(t)
		return
	}

	const token = "synthetic-http2-debug-bearer-token-0123456789"
	var hits atomic.Int64
	var requestProto atomic.Value
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		requestProto.Store(r.Proto)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	ts.EnableHTTP2 = true
	ts.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	ts.StartTLS()
	defer ts.Close()

	certPath := t.TempDir() + "/server-cert.pem"
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write test certificate: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestClient_HTTP2DebugDoesNotLeakBearerToken$")
	cmd.Env = append(childEnvWithout("GODEBUG", "SSL_CERT_FILE", http2DebugHelperEnv,
		http2DebugServerEnv, http2DebugTokenEnv),
		"GODEBUG=http2debug=2",
		"SSL_CERT_FILE="+certPath,
		http2DebugHelperEnv+"=1",
		http2DebugServerEnv+"="+ts.URL,
		http2DebugTokenEnv+"="+token,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("HTTP/2 debug subprocess failed: %v\noutput=%s", err, output)
	}
	if strings.Contains(string(output), token) {
		t.Fatalf("process output leaked bearer token under GODEBUG=http2debug=2: %s", output)
	}
	if hits.Load() != 1 {
		t.Fatalf("server received %d requests, want 1", hits.Load())
	}
	if got, _ := requestProto.Load().(string); got != "HTTP/1.1" {
		t.Fatalf("server received protocol %q, want HTTP/1.1", got)
	}
}

func TestClient_HTTP1IdleResponseDoesNotLeakBearerToken(t *testing.T) {
	if os.Getenv(http1IdleHelperEnv) == "1" {
		runHTTP1IdleChild(t)
		return
	}

	const token = "synthetic-http1-idle-bearer-token-0123456789"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		br := bufio.NewReader(conn)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\r\n" {
				break
			}
		}
		const body = `{"status":"ok"}`
		response := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"+
			"Content-Length: %d\r\nConnection: keep-alive\r\n\r\n%s"+
			"Authorization: Bearer %s\r\n", len(body), body, token)
		if _, err := io.WriteString(conn, response); err != nil {
			return
		}
		select {
		case <-stop:
		case <-time.After(2 * time.Second):
		}
	}()

	cmd := exec.Command(os.Args[0], "-test.run=^TestClient_HTTP1IdleResponseDoesNotLeakBearerToken$")
	cmd.Env = append(childEnvWithout(
		"GODEBUG", "SSL_CERT_FILE",
		http1IdleHelperEnv, http1IdleServerEnv, http1IdleTokenEnv,
		"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy",
	),
		http1IdleHelperEnv+"=1",
		http1IdleServerEnv+"=http://"+ln.Addr().String(),
		http1IdleTokenEnv+"="+token,
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("HTTP/1.1 idle-response subprocess failed: %v\noutput=%s", err, output)
	}
	if strings.Contains(string(output), token) {
		t.Fatalf("process output leaked bearer token from idle HTTP/1.1 response: %s", output)
	}
}

func runHTTP1IdleChild(t *testing.T) {
	t.Helper()
	res := runCLI(t, []string{
		"health",
		"--server", os.Getenv(http1IdleServerEnv),
		"--token", os.Getenv(http1IdleTokenEnv),
		"--timeout", "5s",
	})
	if res.code != ExitOK {
		t.Fatalf("health failed: code=%d err=%v stdout=%q stderr=%q", res.code, res.err, res.stdout, res.stderr)
	}
	if res.stdout != "ok\n" {
		t.Fatalf("stdout = %q, want ok\\n", res.stdout)
	}
	if res.stderr != "" {
		t.Fatalf("stderr = %q, want empty", res.stderr)
	}
	// Allow the transport readLoop to observe any trailing bytes after the response.
	time.Sleep(250 * time.Millisecond)
}

func runHTTP2DebugChild(t *testing.T) {
	t.Helper()
	token := os.Getenv(http2DebugTokenEnv)
	serverURL := os.Getenv(http2DebugServerEnv)
	if token == "" || serverURL == "" {
		t.Fatal("missing HTTP/2 debug child environment")
	}
	res := runCLI(t, []string{
		"health", "--server", serverURL, "--token", token, "--timeout", "10s",
	})
	if res.err != nil || res.code != ExitOK {
		t.Fatalf("health with bearer token failed: code=%d err=%v stdout=%q stderr=%q",
			res.code, res.err, res.stdout, res.stderr)
	}
	if res.stdout != "ok\n" {
		t.Fatalf("stdout = %q, want ok\\n", res.stdout)
	}
	if res.stderr != "" {
		t.Fatalf("stderr = %q, want empty", res.stderr)
	}
	if strings.Contains(res.stderr, token) {
		t.Fatalf("captured stderr leaked bearer token: %q", res.stderr)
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

func TestHealth_BatchIDOnly_WithoutIdentity(t *testing.T) {
	realHandler := newRealControlPlaneHandler(t)
	var mu sync.Mutex
	var captured http.Header
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		captured = r.Header.Clone()
		mu.Unlock()
		realHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	t.Setenv("ERYA_IDENTITY", "")
	t.Setenv("ERYA_ON_BEHALF_OF", "")
	t.Setenv("ERYA_PRINCIPAL_KIND", "")
	t.Setenv("ERYA_TOKEN", "")
	t.Setenv("ERYA_BATCH_ID", "batch-ci-correlation-42")

	res := runCLI(t, []string{"health", "--server", ts.URL})
	if res.err != nil || res.code != ExitOK {
		t.Fatalf("health with batch id only: code=%d err=%v stderr=%q", res.code, res.err, res.stderr)
	}
	if res.stdout != "ok\n" {
		t.Fatalf("stdout = %q, want ok\n", res.stdout)
	}
	if res.stderr != "" {
		t.Fatalf("stderr = %q, want empty", res.stderr)
	}
	mu.Lock()
	headers := captured.Clone()
	mu.Unlock()
	for _, name := range []string{
		server.HeaderPrincipalKind,
		server.HeaderIdentityID,
		server.HeaderOnBehalfOf,
		server.HeaderBatchID,
	} {
		if got := headers.Get(name); got != "" {
			t.Fatalf("health sent %s = %q, want no principal headers", name, got)
		}
	}

	// Health is exempt from CallerPrincipal prefix validation as well.
	res = runCLI(t, []string{
		"health", "--server", ts.URL,
		"--principal-kind", "USER", "--identity", "alice",
	})
	if res.err != nil || res.code != ExitOK || res.stdout != "ok\n" {
		t.Fatalf("health principal-exempt probe: code=%d err=%v stdout=%q", res.code, res.err, res.stdout)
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

func TestCLI_EarlyParserErrors_DoNotLeakConfiguredToken(t *testing.T) {
	const secret = "erya-early-secret-token-98765"
	cases := []struct {
		name     string
		args     []string
		envToken bool
	}{
		{
			name:     "invalid_duration_flag",
			args:     []string{"health", "--timeout", secret},
			envToken: true,
		},
		{
			name:     "invalid_equals_flag",
			args:     []string{"health", "--timeout=" + secret},
			envToken: true,
		},
		{
			name:     "unknown_flag_named_secret",
			args:     []string{"health", "--" + secret},
			envToken: true,
		},
		{
			name:     "unexpected_positional_arg",
			args:     []string{"health", secret},
			envToken: true,
		},
		{
			name:     "unknown_command",
			args:     []string{secret},
			envToken: true,
		},
		{
			name:     "explicit_token_parse_error",
			args:     []string{"health", "--timeout", secret, "--token", secret},
			envToken: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envToken {
				t.Setenv("ERYA_TOKEN", secret)
			} else {
				t.Setenv("ERYA_TOKEN", "")
			}
			res := runCLI(t, tc.args)
			if res.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if strings.TrimSpace(res.stderr) == "" {
				t.Fatalf("stderr is empty, want value-free diagnostic")
			}
			if res.err == nil || strings.TrimSpace(res.err.Error()) == "" {
				t.Fatalf("returned error is empty, want safe diagnostic")
			}
			assertNoCredentialLeak(t, res, secret)
		})
	}
}

func TestCLI_HelpContract(t *testing.T) {
	valid := []struct {
		name string
		args []string
		want string
	}{
		{name: "root_help_command", args: []string{"help"}, want: "erya"},
		{name: "subcommand_help_command", args: []string{"help", "health"}, want: "health"},
		{name: "root_help_flag", args: []string{"--help"}, want: "erya"},
		{name: "subcommand_help_flag", args: []string{"health", "--help"}, want: "health"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, tc.args)
			if res.err != nil || res.code != ExitOK {
				t.Fatalf("help: code=%d err=%v stderr=%q", res.code, res.err, res.stderr)
			}
			if !strings.Contains(res.stdout, tc.want) {
				t.Fatalf("stdout = %q, want %q", res.stdout, tc.want)
			}
			if res.stderr != "" {
				t.Fatalf("stderr = %q, want empty", res.stderr)
			}
		})
	}

	invalid := []struct {
		name string
		args []string
	}{
		{name: "unknown_topic", args: []string{"help", "does-not-exist"}},
		{name: "nested_extra_topic", args: []string{"help", "health", "extra"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, tc.args)
			if res.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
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

func TestCLI_CompletionDisabled_NoTokenLeak(t *testing.T) {
	const token = "completion-secret-token-0123456789"
	root := NewRootCmd()
	for _, sub := range root.Commands() {
		if sub.Name() == "completion" {
			t.Fatalf("default completion command must be disabled")
		}
	}
	debugLog := t.TempDir() + "/completion-debug.log"
	t.Setenv("BASH_COMP_DEBUG_FILE", debugLog)

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "generated_shell_completion_dispatch",
			args: []string{"completion", "bash", "--token", token},
		},
		{
			name: "hidden_complete_entry",
			args: []string{
				cobra.ShellCompRequestCmd,
				"health", "--token", token, "--timeout", "not-a-duration", "",
			},
		},
		{
			name: "hidden_complete_no_desc_entry",
			args: []string{
				cobra.ShellCompNoDescRequestCmd,
				"health", "--token=" + token, "--timeout", "not-a-duration", "",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var res runResult
			processStderr := captureProcessStderr(t, func() {
				res = runCLI(t, tc.args)
			})
			if res.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if res.stderr == "" {
				t.Fatalf("stderr is empty, want a redacted diagnostic")
			}
			assertNoCredentialLeak(t, res, token)
			if processStderr != "" {
				t.Fatalf("direct process stderr = %q, want empty", processStderr)
			}
			if data, err := os.ReadFile(debugLog); err == nil && len(data) != 0 {
				t.Fatalf("completion debug log unexpectedly written: %q", string(data))
			}
		})
	}
}

func TestCLI_TokenWhitespaceRejectedWithoutLeak(t *testing.T) {
	const usable = "wire-secret-token-whitespace-0123456789"
	cases := []struct {
		name  string
		token string
	}{
		{name: "trailing_space", token: usable + " "},
		{name: "leading_space", token: " " + usable},
	}
	for _, tc := range cases {
		t.Run(tc.name+"_client_and_flag", func(t *testing.T) {
			ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
			_, err := NewClient(GlobalOptions{
				Server:        ts.URL,
				PrincipalKind: "USER",
				Identity:      "user:alice",
				Token:         tc.token,
				Timeout:       time.Second,
			})
			if err == nil {
				t.Fatalf("NewClient accepted noncanonical token %q", tc.token)
			}
			if ExitCode(err) != ExitUsage {
				t.Fatalf("NewClient exit code = %d, want %d (err=%v)", ExitCode(err), ExitUsage, err)
			}
			checkRedactedError(t, err, "token must not contain leading or trailing whitespace", tc.token)
			checkRedactedError(t, err, "", usable)

			res := runCLI(t, []string{"health", "--server", ts.URL, "--token", tc.token})
			if res.code != ExitUsage {
				t.Fatalf("CLI exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("CLI stdout = %q, want empty", res.stdout)
			}
			if res.stderr == "" {
				t.Fatalf("CLI stderr is empty, want diagnostic")
			}
			assertNoCredentialLeak(t, res, tc.token)
			assertNoCredentialLeak(t, res, usable)
			if hits.Load() != 0 {
				t.Fatalf("server hits = %d, want 0", hits.Load())
			}
		})

		t.Run(tc.name+"_env", func(t *testing.T) {
			ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
			t.Setenv("ERYA_TOKEN", tc.token)
			res := runCLI(t, []string{"health", "--server", ts.URL})
			if res.code != ExitUsage {
				t.Fatalf("CLI exit code = %d, want %d (err=%v)", res.code, ExitUsage, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("CLI stdout = %q, want empty", res.stdout)
			}
			if res.stderr == "" {
				t.Fatalf("CLI stderr is empty, want diagnostic")
			}
			assertNoCredentialLeak(t, res, tc.token)
			assertNoCredentialLeak(t, res, usable)
			if hits.Load() != 0 {
				t.Fatalf("server hits = %d, want 0", hits.Load())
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
		ts, hits := newCountingServer(t, http.StatusOK, `{"status":"ok"}`)
		cases := []GlobalOptions{
			{
				Server: ts.URL, PrincipalKind: "USER", Identity: "alice", Timeout: time.Second,
			},
			{
				Server: ts.URL, PrincipalKind: "AGENT", Identity: "bot-1", Timeout: time.Second,
			},
			{
				Server: ts.URL, PrincipalKind: "AGENT", Identity: "agent:bot-1",
				OnBehalfOf: "bob", Timeout: time.Second,
			},
		}
		for _, opts := range cases {
			rt := &Runtime{opts: opts}
			_, err := rt.Client()
			if ExitCode(err) != ExitUsage {
				t.Fatalf("opts %+v exit code = %d, want %d (err=%v)", opts, ExitCode(err), ExitUsage, err)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("principal rejection made %d network requests, want 0", hits.Load())
		}
		valid := &Runtime{opts: GlobalOptions{
			Server: ts.URL, PrincipalKind: "AGENT", Identity: "agent:bot-1",
			OnBehalfOf: "user:alice", Timeout: time.Second,
		}}
		if _, err := valid.Client(); err != nil {
			t.Fatalf("valid agent principal rejected: %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("client construction made %d network requests, want 0", hits.Load())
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

func TestClient_WireErrorRedaction(t *testing.T) {
	const token = "gateway-secret-token-0123456789"
	cases := []struct {
		name         string
		status       int
		contentType  string
		body         string
		wantExit     int
		wantCode     string
		wantContains string
		wantAbsent   string
	}{
		{
			name:         "json_message_token",
			status:       http.StatusInternalServerError,
			contentType:  "application/json",
			body:         fmt.Sprintf(`{"code":"INTERNAL_ERROR","message":"upstream rejected token %s"}`, token),
			wantExit:     ExitGeneral,
			wantCode:     "INTERNAL_ERROR",
			wantContains: "upstream rejected token",
			wantAbsent:   token,
		},
		{
			name:         "json_code_token_dropped",
			status:       http.StatusInternalServerError,
			contentType:  "application/json",
			body:         fmt.Sprintf(`{"code":%q,"message":"gateway fault"}`, token),
			wantExit:     ExitGeneral,
			wantContains: "gateway fault",
			wantAbsent:   token,
		},
		{
			name:         "json_invalid_code_dropped",
			status:       http.StatusBadRequest,
			contentType:  "application/json",
			body:         `{"code":"bad code","message":"safe message"}`,
			wantExit:     ExitUsage,
			wantContains: "safe message",
			wantAbsent:   "bad code",
		},
		{
			name:         "nonjson_token_straddles_cutoff",
			status:       http.StatusBadGateway,
			contentType:  "text/html",
			body:         strings.Repeat("A", 250) + token + strings.Repeat("B", 100),
			wantExit:     ExitGeneral,
			wantContains: "server returned HTTP 502",
			wantAbsent:   token[:8],
		},
		{
			name:         "nonjson_control_chars_stripped",
			status:       http.StatusBadGateway,
			contentType:  "text/html",
			body:         "gateway\r\nfailure\x00detail",
			wantExit:     ExitGeneral,
			wantContains: "server returned HTTP 502",
			wantAbsent:   "\x00",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer ts.Close()
			client, err := NewClient(GlobalOptions{
				Server:        ts.URL,
				PrincipalKind: "USER",
				Identity:      "user:alice",
				Token:         token,
				Timeout:       time.Second,
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			directErr := client.DoJSON(ctx, http.MethodGet, "/api/v1/probe", nil, nil, nil)
			if directErr == nil {
				t.Fatalf("DoJSON direct error = nil, want failure")
			}
			if got := ExitCode(directErr); got != tc.wantExit {
				t.Fatalf("direct exit code = %d, want %d (err=%v)", got, tc.wantExit, directErr)
			}
			checkRedactedError(t, directErr, tc.wantContains, tc.wantAbsent)
			var cliErr *CLIError
			if !errors.As(directErr, &cliErr) || cliErr == nil {
				t.Fatalf("direct error type = %T, want *CLIError", directErr)
			}
			if cliErr.APICode != tc.wantCode {
				t.Fatalf("APICode = %q, want %q", cliErr.APICode, tc.wantCode)
			}
			if tc.wantCode == "" && cliErr.APICode != "" {
				t.Fatalf("APICode = %q, want dropped", cliErr.APICode)
			}

			res := runCLI(t, []string{"health", "--server", ts.URL, "--token", token})
			if res.code != tc.wantExit {
				t.Fatalf("CLI exit code = %d, want %d (err=%v)", res.code, tc.wantExit, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("CLI stdout = %q, want empty", res.stdout)
			}
			if !strings.Contains(res.stderr, tc.wantContains) {
				t.Fatalf("CLI stderr = %q, want %q", res.stderr, tc.wantContains)
			}
			for _, secret := range []string{token, tc.wantAbsent} {
				if secret == "" {
					continue
				}
				assertNoCredentialLeak(t, res, secret)
			}
		})
	}
}

func checkRedactedError(t *testing.T, err error, wantContains, wantAbsent string) {
	t.Helper()
	text := err.Error()
	if wantContains != "" && !strings.Contains(text, wantContains) {
		t.Fatalf("error = %q, want %q", text, wantContains)
	}
	if wantAbsent != "" && strings.Contains(text, wantAbsent) {
		t.Fatalf("error = %q, must not contain %q", text, wantAbsent)
	}
}

func TestClient_DoHealthUnexpectedStatusRedaction(t *testing.T) {
	const token = "health-secret-token-abcdef"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"status":%q}`, "degraded "+token+"\r\nnoise")
	}))
	defer ts.Close()
	client, err := NewClient(GlobalOptions{
		Server:        ts.URL,
		PrincipalKind: "USER",
		Identity:      "user:alice",
		Token:         token,
		Timeout:       time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	directErr := client.DoHealth(ctx)
	if directErr == nil {
		t.Fatalf("DoHealth direct error = nil, want unexpected status error")
	}
	if ExitCode(directErr) != ExitGeneral {
		t.Fatalf("DoHealth exit code = %d, want %d", ExitCode(directErr), ExitGeneral)
	}
	checkRedactedError(t, directErr, "unexpected health response status", token)

	res := runCLI(t, []string{"health", "--server", ts.URL, "--token", token})
	if res.code != ExitGeneral {
		t.Fatalf("CLI exit code = %d, want %d (err=%v)", res.code, ExitGeneral, res.err)
	}
	if res.stdout != "" {
		t.Fatalf("CLI stdout = %q, want empty", res.stdout)
	}
	assertNoCredentialLeak(t, res, token)
}

func TestClient_WireTokenReflectionRedaction(t *testing.T) {
	const token = "wire-secret-token-reflection-0123456789"
	modes := []struct {
		name        string
		contentType string
		writeBody   func(io.Writer, string)
	}{
		{
			name:        "plain_text_header_at_end",
			contentType: "text/plain",
			writeBody: func(w io.Writer, auth string) {
				_, _ = io.WriteString(w, "gateway auth diagnostics: "+auth)
			},
		},
		{
			name:        "json_message_header_at_end",
			contentType: "application/json",
			writeBody: func(w io.Writer, auth string) {
				_, _ = fmt.Fprintf(
					w,
					`{"code":"BAD_GATEWAY","message":%q}`,
					"gateway auth diagnostics: "+auth,
				)
			},
		},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", mode.contentType)
				w.WriteHeader(http.StatusBadGateway)
				mode.writeBody(w, r.Header.Get("Authorization"))
			}))
			t.Cleanup(ts.Close)

			client, err := NewClient(GlobalOptions{
				Server:        ts.URL,
				PrincipalKind: "USER",
				Identity:      "user:alice",
				Token:         token,
				Timeout:       time.Second,
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			directErr := client.DoJSON(ctx, http.MethodGet, "/probe", nil, nil, nil)
			if directErr == nil {
				t.Fatalf("DoJSON succeeded, want gateway error")
			}
			if ExitCode(directErr) != ExitGeneral {
				t.Fatalf("direct exit code = %d, want %d", ExitCode(directErr), ExitGeneral)
			}
			checkRedactedError(t, directErr, "Bearer [REDACTED]", token)

			res := runCLI(t, []string{"health", "--server", ts.URL, "--token", token})
			if res.code != ExitGeneral {
				t.Fatalf("CLI exit code = %d, want %d (err=%v)", res.code, ExitGeneral, res.err)
			}
			if res.stdout != "" {
				t.Fatalf("CLI stdout = %q, want empty", res.stdout)
			}
			if !strings.Contains(res.stderr, "Bearer [REDACTED]") {
				t.Fatalf("CLI stderr = %q, want redacted bearer diagnostic", res.stderr)
			}
			assertNoCredentialLeak(t, res, token)
		})
	}
}

func TestClient_BaseURLComposition(t *testing.T) {
	type capturedRequest struct {
		path        string
		rawPath     string
		escapedPath string
		requestURI  string
		rawQuery    string
		fragment    string
	}
	var mu sync.Mutex
	var captured capturedRequest
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		captured = capturedRequest{
			path:        r.URL.Path,
			rawPath:     r.URL.RawPath,
			escapedPath: r.URL.EscapedPath(),
			requestURI:  r.RequestURI,
			rawQuery:    r.URL.RawQuery,
			fragment:    r.URL.Fragment,
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer ts.Close()

	readCaptured := func() capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return captured
	}
	assertRequest := func(t *testing.T, got capturedRequest, wantPath, wantRawPath, wantEscaped, wantQuery string) {
		t.Helper()
		wantRequestURI := wantEscaped
		if wantQuery != "" {
			wantRequestURI += "?" + wantQuery
		}
		if got.path != wantPath {
			t.Fatalf("path = %q, want %q", got.path, wantPath)
		}
		if got.rawPath != wantRawPath {
			t.Fatalf("raw path = %q, want %q", got.rawPath, wantRawPath)
		}
		if got.escapedPath != wantEscaped {
			t.Fatalf("escaped path = %q, want %q", got.escapedPath, wantEscaped)
		}
		if got.requestURI != wantRequestURI {
			t.Fatalf("request URI = %q, want %q", got.requestURI, wantRequestURI)
		}
		if got.rawQuery != wantQuery {
			t.Fatalf("query = %q, want %q", got.rawQuery, wantQuery)
		}
		if got.fragment != "" {
			t.Fatalf("fragment = %q, want empty", got.fragment)
		}
	}

	t.Run("validate_server_url_preserves_escaped_path", func(t *testing.T) {
		got, err := ValidateServerURL(ts.URL + "/tenants/acme%2Fops/?gateway=1#frag")
		if err != nil {
			t.Fatalf("ValidateServerURL: %v", err)
		}
		want := ts.URL + "/tenants/acme%2Fops?gateway=1"
		if got != want {
			t.Fatalf("normalized URL = %q, want %q", got, want)
		}
	})

	healthCases := []struct {
		name        string
		base        string
		wantPath    string
		wantRawPath string
		wantEscaped string
		wantQuery   string
	}{
		{
			name:        "path_query_fragment",
			base:        ts.URL + "/base?gateway=1#frag",
			wantPath:    "/base/healthz",
			wantEscaped: "/base/healthz",
			wantQuery:   "gateway=1",
		},
		{
			name:        "query_fragment_only",
			base:        ts.URL + "?gateway=1#frag",
			wantPath:    "/healthz",
			wantEscaped: "/healthz",
			wantQuery:   "gateway=1",
		},
		{
			name:        "trailing_path_slash_preserves_query",
			base:        ts.URL + "/base/?x=/",
			wantPath:    "/base/healthz",
			wantEscaped: "/base/healthz",
			wantQuery:   "x=%2F",
		},
		{
			name:        "encoded_slash_preserved",
			base:        ts.URL + "/tenants/acme%2Fops",
			wantPath:    "/tenants/acme/ops/healthz",
			wantRawPath: "/tenants/acme%2Fops/healthz",
			wantEscaped: "/tenants/acme%2Fops/healthz",
		},
		{
			name:        "encoded_slash_preserved_with_trailing_slash",
			base:        ts.URL + "/tenants/acme%2Fops/",
			wantPath:    "/tenants/acme/ops/healthz",
			wantRawPath: "/tenants/acme%2Fops/healthz",
			wantEscaped: "/tenants/acme%2Fops/healthz",
		},
	}
	for _, tc := range healthCases {
		t.Run(tc.name, func(t *testing.T) {
			res := runCLI(t, []string{"health", "--server", tc.base})
			if res.err != nil || res.code != ExitOK || res.stdout != "ok\n" {
				t.Fatalf("health code=%d err=%v stdout=%q stderr=%q", res.code, res.err, res.stdout, res.stderr)
			}
			assertRequest(t, readCaptured(), tc.wantPath, tc.wantRawPath, tc.wantEscaped, tc.wantQuery)
		})
	}

	t.Run("dojson_path_and_query_merge", func(t *testing.T) {
		client, err := NewClient(GlobalOptions{
			Server:        ts.URL + "/api?gateway=1#frag",
			PrincipalKind: "USER",
			Identity:      "user:alice",
			Timeout:       time.Second,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var dst map[string]string
		if err := client.DoJSON(
			ctx,
			http.MethodGet,
			"/v1/probe",
			map[string][]string{"probe": {"1"}},
			nil,
			&dst,
		); err != nil {
			t.Fatalf("DoJSON: %v", err)
		}
		assertRequest(t, readCaptured(), "/api/v1/probe", "", "/api/v1/probe", "gateway=1&probe=1")
	})

	t.Run("dojson_preserves_preeescaped_segment", func(t *testing.T) {
		client, err := NewClient(GlobalOptions{
			Server:        ts.URL + "/api?gateway=1#frag",
			PrincipalKind: "USER",
			Identity:      "user:alice",
			Timeout:       time.Second,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		segment := url.PathEscape("a/b?evil=1#frag")
		var dst map[string]string
		if err := client.DoJSON(
			ctx,
			http.MethodGet,
			"/v1/symlinks/"+segment,
			nil,
			nil,
			&dst,
		); err != nil {
			t.Fatalf("DoJSON: %v", err)
		}
		wantEscaped := "/api/v1/symlinks/" + segment
		assertRequest(
			t,
			readCaptured(),
			"/api/v1/symlinks/a/b?evil=1#frag",
			wantEscaped,
			wantEscaped,
			"gateway=1",
		)
	})

	t.Run("rejects_invalid_endpoint_paths_before_network", func(t *testing.T) {
		client, err := NewClient(GlobalOptions{
			Server:        ts.URL,
			PrincipalKind: "USER",
			Identity:      "user:alice",
			Timeout:       time.Second,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		before := hits.Load()
		for _, badPath := range []string{"/v1/x?evil=1", "/v1/x#frag", "/v1/%zz"} {
			err := client.DoJSON(ctx, http.MethodGet, badPath, nil, nil, nil)
			if ExitCode(err) != ExitUsage {
				t.Fatalf("DoJSON(%q) exit code = %d, want %d (err=%v)", badPath, ExitCode(err), ExitUsage, err)
			}
		}
		if after := hits.Load(); after != before {
			t.Fatalf("invalid endpoint paths made %d network requests, want 0", after-before)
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
