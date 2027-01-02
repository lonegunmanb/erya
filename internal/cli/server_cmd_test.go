package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
	nibtask "github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/model"
)

type testServerHandle struct {
	t        *testing.T
	cancel   context.CancelFunc
	done     chan runResult
	addr     string
	baseURL  string
	stopOnce sync.Once
	result   runResult
	elapsed  time.Duration
}

func startTestServer(t *testing.T, args []string) *testServerHandle {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan string, 1)
	done := make(chan runResult, 1)
	go func() {
		fullArgs := append([]string{"server"}, args...)
		err := ExecuteContext(
			ctx,
			fullArgs,
			strings.NewReader(""),
			&stdout,
			&stderr,
			WithOnListening(func(addr string) {
				select {
				case addrCh <- addr:
				default:
				}
			}),
		)
		done <- runResult{err: err, code: ExitCode(err), stdout: stdout.String(), stderr: stderr.String()}
	}()
	handle := &testServerHandle{t: t, cancel: cancel, done: done}
	select {
	case addr := <-addrCh:
		handle.addr = addr
		handle.baseURL = "http://" + addr
		t.Cleanup(func() {
			handle.stop(5 * time.Second)
		})
	case res := <-done:
		cancel()
		t.Fatalf("server exited before listening: %+v", res)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for server to start listening")
	}
	return handle
}

func (h *testServerHandle) stop(wait time.Duration) runResult {
	h.t.Helper()
	h.stopOnce.Do(func() {
		start := time.Now()
		h.cancel()
		select {
		case h.result = <-h.done:
		case <-time.After(wait):
			h.t.Fatalf("server did not shut down within %s", wait)
		}
		h.elapsed = time.Since(start)
	})
	return h.result
}

func assertServerStopOK(t *testing.T, handle *testServerHandle) runResult {
	t.Helper()
	res := handle.stop(5 * time.Second)
	if res.err != nil || res.code != ExitOK {
		t.Fatalf("server shutdown: code=%d err=%v stderr=%q", res.code, res.err, res.stderr)
	}
	if res.stdout != "" {
		t.Fatalf("server stdout must stay empty, got %q", res.stdout)
	}
	return res
}

func serverAdminHeaders() http.Header {
	headers := make(http.Header)
	headers.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
	headers.Set(server.HeaderIdentityID, "user:admin")
	return headers
}

func serverDoRequest(
	t *testing.T,
	method, target string,
	headers http.Header,
	body any,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, raw
}

func serverAssertUsage(t *testing.T, args []string) {
	t.Helper()
	res := runCLI(t, append([]string{"server"}, args...))
	if res.code != ExitUsage {
		t.Fatalf("args=%v code=%d want %d (err=%v stderr=%q)",
			args, res.code, ExitUsage, res.err, res.stderr)
	}
	if res.stdout != "" {
		t.Fatalf("args=%v stdout = %q, want empty", args, res.stdout)
	}
	if strings.TrimSpace(res.stderr) == "" {
		t.Fatalf("args=%v stderr is empty, want diagnostic", args)
	}
}

func writeTestHarness(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "erya-test-harness.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write test harness: %v", err)
	}
	return path
}

func TestServerCmd_InMemory_StartServeAndGracefulShutdown(t *testing.T) {
	handle := startTestServer(t, []string{
		"--in-memory",
		"--listen", "127.0.0.1:0",
		"--bootstrap-admin", "user:alice",
	})
	health := runCLI(t, []string{"health", "--server", handle.baseURL})
	if health.err != nil || health.code != ExitOK {
		t.Fatalf("health: code=%d err=%v stderr=%q", health.code, health.err, health.stderr)
	}
	if health.stdout != "ok\n" {
		t.Fatalf("health stdout = %q, want ok\\n", health.stdout)
	}
	if health.stderr != "" {
		t.Fatalf("health stderr = %q, want empty", health.stderr)
	}
	res := assertServerStopOK(t, handle)
	if !strings.Contains(res.stderr, "erya server listening on http://"+handle.addr) {
		t.Fatalf("startup log missing listen address: stderr=%q", res.stderr)
	}
	if handle.elapsed >= 2*time.Second {
		t.Fatalf("graceful shutdown took %s, want < 2s", handle.elapsed)
	}
}

func TestServerCmd_InMemory_ActiveStreamsGracefulShutdown(t *testing.T) {
	handle := startTestServer(t, []string{
		"--in-memory",
		"--listen", "127.0.0.1:0",
		"--bootstrap-admin", "user:admin",
		"--event-poll-interval", "5ms",
		"--disable-search",
	})
	headers := serverAdminHeaders()
	status, raw := serverDoRequest(
		t,
		http.MethodGet,
		handle.baseURL+"/api/v1/events/poll?limit=1000",
		headers,
		nil,
	)
	if status != http.StatusOK {
		t.Fatalf("baseline poll status = %d body=%s, want 200", status, raw)
	}
	var baseline domain.JournalPollResp
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatalf("decode baseline poll: %v body=%s", err, raw)
	}
	status, raw = serverDoRequest(
		t,
		http.MethodPost,
		handle.baseURL+"/api/v1/spaces",
		headers,
		map[string]any{"space_path": "/stream"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create space status = %d body=%s, want 201", status, raw)
	}
	observation := domain.Observation{
		ID:         "obs-stream",
		SpacePath:  "/stream",
		SourceID:   "src-stream",
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    "stream shutdown event",
		Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
	}
	status, raw = serverDoRequest(
		t,
		http.MethodPost,
		handle.baseURL+"/api/v1/spaces/mutations",
		headers,
		map[string]any{
			"space_path": "/stream",
			"summary":    "stream shutdown test",
			"mutation":   domain.WriteMutation{Observations: []domain.Observation{observation}},
		},
	)
	if status != http.StatusOK {
		t.Fatalf("apply mutation status = %d body=%s, want 200", status, raw)
	}

	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsTarget := fmt.Sprintf("ws://%s/api/v1/ws?after_cursor=%d&expected_epoch=%d",
		handle.addr, baseline.NextCursor, baseline.JournalEpoch)
	conn, wsResp, err := websocket.Dial(wsCtx, wsTarget, &websocket.DialOptions{HTTPHeader: headers.Clone()})
	if wsResp != nil && wsResp.Body != nil {
		_ = wsResp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()
	if _, payload, readErr := conn.Read(readCtx); readErr != nil {
		t.Fatalf("read websocket event: %v", readErr)
	} else {
		var frame server.StreamFrame
		if decodeErr := json.Unmarshal(payload, &frame); decodeErr != nil {
			t.Fatalf("decode websocket frame: %v raw=%s", decodeErr, payload)
		}
		if frame.Kind != server.FrameEvent {
			t.Fatalf("websocket frame kind = %q, want %q", frame.Kind, server.FrameEvent)
		}
	}

	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseTarget := fmt.Sprintf("%s/api/v1/events/stream?format=ndjson&after_cursor=%d&expected_epoch=%d",
		handle.baseURL, baseline.NextCursor, baseline.JournalEpoch)
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, sseTarget, nil)
	if err != nil {
		t.Fatalf("build SSE request: %v", err)
	}
	for name, values := range headers {
		for _, value := range values {
			sseReq.Header.Add(name, value)
		}
	}
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("open SSE stream: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE stream status = %d, want 200", sseResp.StatusCode)
	}
	line, err := bufio.NewReader(sseResp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE frame: %v", err)
	}
	var sseFrame server.StreamFrame
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &sseFrame); err != nil {
		t.Fatalf("decode SSE frame: %v line=%q", err, line)
	}
	if sseFrame.Kind != server.FrameEvent {
		t.Fatalf("SSE frame kind = %q, want %q", sseFrame.Kind, server.FrameEvent)
	}

	assertServerStopOK(t, handle)
	if handle.elapsed >= 2*time.Second {
		t.Fatalf("graceful shutdown with active streams took %s, want < 2s", handle.elapsed)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	for {
		if _, _, err := conn.Read(closeCtx); err != nil {
			if closeCtx.Err() != nil {
				t.Fatal("websocket stream remained open after graceful shutdown")
			}
			break
		}
	}
}

func TestServerCmd_InMemory_SearchIndexerWiredEndToEnd(t *testing.T) {
	handle := startTestServer(t, []string{
		"--in-memory",
		"--listen", "127.0.0.1:0",
		"--bootstrap-admin", "user:admin",
		"--event-poll-interval", "5ms",
		"--search-poll-interval", "5ms",
	})
	headers := serverAdminHeaders()
	status, raw := serverDoRequest(
		t,
		http.MethodPost,
		handle.baseURL+"/api/v1/spaces",
		headers,
		map[string]any{"space_path": "/sales"},
	)
	if status != http.StatusCreated {
		t.Fatalf("create space status = %d body=%s, want 201", status, raw)
	}
	observation := domain.Observation{
		ID:         "obs-zebra",
		SpacePath:  "/sales",
		SourceID:   "src-zebra",
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    "zebraunique sample excerpt",
		Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
	}
	status, raw = serverDoRequest(
		t,
		http.MethodPost,
		handle.baseURL+"/api/v1/spaces/mutations",
		headers,
		map[string]any{
			"space_path": "/sales",
			"summary":    "search indexer test",
			"mutation":   domain.WriteMutation{Observations: []domain.Observation{observation}},
		},
	)
	if status != http.StatusOK {
		t.Fatalf("apply mutation status = %d body=%s, want 200", status, raw)
	}
	deadline := time.Now().Add(3 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, raw = serverDoRequest(
			t,
			http.MethodGet,
			handle.baseURL+"/api/v1/search?q=zebraunique",
			headers,
			nil,
		)
		if status != http.StatusOK {
			t.Fatalf("search status = %d body=%s, want 200", status, raw)
		}
		var resp search.SearchResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode search response: %v body=%s", err, raw)
		}
		if len(resp.Hits) > 0 {
			break
		}
		if time.Now().After(deadline) {
			handle.stop(5 * time.Second)
			t.Fatalf("search indexer did not project observation in time: body=%s", raw)
		}
		<-ticker.C
	}
	assertServerStopOK(t, handle)
}

func TestServerCmd_DisableSearch_Returns503(t *testing.T) {
	handle := startTestServer(t, []string{
		"--in-memory",
		"--listen", "127.0.0.1:0",
		"--bootstrap-admin", "user:admin",
		"--disable-search",
	})
	status, raw := serverDoRequest(
		t,
		http.MethodGet,
		handle.baseURL+"/api/v1/search?q=test",
		serverAdminHeaders(),
		nil,
	)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("search status = %d body=%s, want 503", status, raw)
	}
	var envelope struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, raw)
	}
	if envelope.Code != "SEARCH_UNAVAILABLE" {
		t.Fatalf("search error code = %q, want SEARCH_UNAVAILABLE", envelope.Code)
	}
	assertServerStopOK(t, handle)
}

const serverPersistentStdoutHelperEnv = "ERYA_TEST_SERVER_PERSISTENT_STDOUT_HELPER"

type flakyJournalSource struct {
	mu                sync.Mutex
	remainingFailures int
	err               error
	polled            chan struct{}
	pollOnce          sync.Once
}

func (s *flakyJournalSource) ListCatalogSpaces(context.Context) (domain.CatalogState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remainingFailures > 0 {
		s.remainingFailures--
		return domain.CatalogState{}, s.err
	}
	return domain.CatalogState{}, nil
}

func (s *flakyJournalSource) FetchSpaceState(context.Context, string) (domain.SpaceState, error) {
	return domain.SpaceState{}, nil
}

func (s *flakyJournalSource) PollJournal(
	context.Context,
	domain.CatalogState,
	protocol.CallerPrincipal,
	domain.JournalPollReq,
) (domain.JournalPollResp, error) {
	if s.polled != nil {
		s.pollOnce.Do(func() { close(s.polled) })
	}
	return domain.JournalPollResp{}, nil
}

func TestServerCmd_SearchIndexerRecoversFromTransientError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const token = "indexer-secret-token-123"
	const dsn = "postgres://indexer_user:indexer_pass@127.0.0.1:5432/erya"
	backend, err := search.OpenSQLiteFTS5(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open search backend: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("close search backend: %v", closeErr)
		}
	})
	source := &flakyJournalSource{
		remainingFailures: 1,
		err:               fmt.Errorf("transient actor failure token=%s dsn=%s", token, dsn),
		polled:            make(chan struct{}),
	}
	indexer, err := search.NewIndexer(source, backend, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}
	cmd := NewRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	inst := &serverInstance{
		cmd:     cmd,
		opts:    serverOptions{AuthToken: token, PostgresDSN: dsn},
		secrets: []string{token, dsn},
	}
	inst.startIndexer(indexer)
	defer inst.stopIndexer()

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-source.polled:
	case <-timer.C:
		inst.stopIndexer()
		t.Fatalf("search indexer did not recover after transient failure; stderr=%q", stderr.String())
	}
	start := time.Now()
	inst.stopIndexer()
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("indexer stop took %s after recovery, want < 1s", elapsed)
	}
	logs := stderr.String()
	if !strings.Contains(logs, "search indexer error") || !strings.Contains(logs, "retrying") {
		t.Fatalf("transient indexer diagnostic missing: %q", logs)
	}
	if !strings.Contains(logs, "[REDACTED]") {
		t.Fatalf("indexer diagnostic not redacted: %q", logs)
	}
	if strings.Contains(logs, token) || strings.Contains(logs, dsn) {
		t.Fatalf("indexer diagnostic leaked credentials: %q", logs)
	}
	if stdout.Len() != 0 {
		t.Fatalf("indexer supervision wrote to stdout: %q", stdout.String())
	}
}

func TestServerCmd_PersistentMode_DaprStartupDoesNotPolluteStdout(t *testing.T) {
	if os.Getenv(serverPersistentStdoutHelperEnv) == "1" {
		runServerPersistentStdoutChild(t)
		return
	}
	blocked := []string{
		serverPersistentStdoutHelperEnv,
		"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy",
		"DAPR_API_TOKEN",
		envServerListen, envServerAllowNonLoopback, envServerAllowUnauthRemote,
		envServerAuthToken, envServerInMemory, envServerStateDir, envServerStore,
		envServerPostgresDSN, envServerBootstrapAdmin, envServerSearchDB,
		envServerDisableSearch, envServerEventPoll, envServerSearchPoll,
		envServerDaprdBin, envServerSchedulerBin,
		envServerNibEndpoint, envServerNibToken, envServerDisableNib,
		envServerAdvertisedAddress, envServerHarnessBin, envServerHarnessWorkDir,
		envServerHarnessModel, envServerHarnessProfile, envServerHarnessPermMode,
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerCmd_PersistentMode_DaprStartupDoesNotPolluteStdout$")
	cmd.Env = append(childEnvWithout(blocked...), serverPersistentStdoutHelperEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("persistent stdout subprocess failed: %v\nstdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "dapr client initializing") {
		t.Fatalf("persistent startup wrote Dapr SDK diagnostic to process stdout: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "dapr client initializing") {
		t.Fatalf("routed Dapr SDK diagnostic missing from process stderr: %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "persistent-secret-token") ||
		strings.Contains(stderr.String(), "persistent-secret-token") {
		t.Fatalf("persistent startup leaked auth token: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func runServerPersistentStdoutChild(t *testing.T) {
	t.Helper()
	original := startDaprActorHost
	t.Cleanup(func() {
		startDaprActorHost = original
	})
	startDaprActorHost = func(context.Context, actorhost.HostOptions) (*actorhost.DaprActorHost, error) {
		runCtx, cancel := context.WithCancel(context.Background())
		cancel()
		client, err := daprclient.NewClientWithAddressContext(runCtx, "127.0.0.1:65535")
		if client != nil {
			client.Close()
		}
		if err == nil {
			return nil, fmt.Errorf("expected canceled SDK client construction to fail")
		}
		return nil, err
	}
	err := ExecuteContext(context.Background(), []string{
		"server",
		"--listen", "127.0.0.1:0",
		"--state-dir", t.TempDir(),
		"--auth-token", "persistent-secret-token",
		"--ingest-harness-bin", writeTestHarness(t),
		"--disable-search",
	}, strings.NewReader(""), os.Stdout, os.Stderr)
	if err == nil {
		t.Fatal("expected persistent startup to fail after injected SDK client error")
	}
}

func TestServerCmd_EnvFallback_StartsInMemory(t *testing.T) {
	t.Setenv(envServerInMemory, "true")
	t.Setenv(envServerListen, "127.0.0.1:0")
	handle := startTestServer(t, nil)
	health := runCLI(t, []string{"health", "--server", handle.baseURL})
	if health.err != nil || health.code != ExitOK {
		t.Fatalf("health: code=%d err=%v stderr=%q", health.code, health.err, health.stderr)
	}
	assertServerStopOK(t, handle)
}

func TestServerCmd_InvalidStoreBackend_ReturnsExitUsage(t *testing.T) {
	serverAssertUsage(t, []string{"--store", "mysql"})
}

func TestServerCmd_PostgresWithoutDSN_ReturnsExitUsage(t *testing.T) {
	serverAssertUsage(t, []string{"--store", "postgresql", "--postgres-dsn", ""})
}

func TestServerCmd_InvalidBootstrapAdminOrNonPositivePollInterval_ReturnsExitUsage(t *testing.T) {
	cases := [][]string{
		{"--bootstrap-admin", ""},
		{"--bootstrap-admin", "alice"},
		{"--event-poll-interval", "0s"},
		{"--search-poll-interval", "-1ms"},
	}
	for _, args := range cases {
		serverAssertUsage(t, args)
	}
}

func TestServerCmd_InvalidListenAddress_ReturnsExitUsage(t *testing.T) {
	serverAssertUsage(t, []string{"--listen", "not-a-host-port"})
}

func TestServerCmd_ServiceDelegationOptionsFlagsAndEnv(t *testing.T) {
	assertStrings := func(t *testing.T, label string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", label, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", label, got, want)
			}
		}
	}
	assertScopes := func(t *testing.T, got []collab.DelegationScope, want []collab.DelegationScope) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("scope ceiling = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("scope ceiling = %v, want %v", got, want)
			}
		}
	}

	t.Run("defaults_disable_service_minting_and_cap_ttl", func(t *testing.T) {
		cmd := newServerCmd(&Runtime{})
		if err := cmd.ParseFlags([]string{"--in-memory"}); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		opts, err := resolveServerOptions(cmd, func(string) string { return "" })
		if err != nil {
			t.Fatalf("resolveServerOptions: %v", err)
		}
		if len(opts.TrustedServicePrincipals) != 0 {
			t.Fatalf("default trusted service principals = %v, want empty", opts.TrustedServicePrincipals)
		}
		if opts.MaxServiceDelegationTTL != server.DefaultMaxServiceDelegationTTL {
			t.Fatalf("default max TTL = %s, want %s", opts.MaxServiceDelegationTTL, server.DefaultMaxServiceDelegationTTL)
		}
		if opts.MaxServiceDelegationTTL <= 0 || opts.MaxServiceDelegationTTL > 15*time.Minute {
			t.Fatalf("default max TTL = %s, want (0, 15m]", opts.MaxServiceDelegationTTL)
		}
		if len(opts.ServiceDelegationScopeCeiling) != 0 {
			t.Fatalf("default configured scope ceiling = %v, want empty", opts.ServiceDelegationScopeCeiling)
		}
	})

	t.Run("flags_override_env_and_normalize", func(t *testing.T) {
		env := map[string]string{
			envServerTrustedServicePrincipals:      "agent:env-only",
			envServerMaxServiceDelegationTTL:       "7m",
			envServerServiceDelegationScopeCeiling: "observation:write",
		}
		cmd := newServerCmd(&Runtime{})
		err := cmd.ParseFlags([]string{
			"--in-memory",
			"--trusted-service-principal", "cortex,agent:ops",
			"--max-service-delegation-ttl", "5m",
			"--service-delegation-scope-ceiling", "events:poll,draft:read",
		})
		if err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		opts, err := resolveServerOptions(cmd, func(key string) string { return env[key] })
		if err != nil {
			t.Fatalf("resolveServerOptions: %v", err)
		}
		assertStrings(t, "flag trusted service principals", opts.TrustedServicePrincipals, []string{"agent:cortex", "agent:ops"})
		if opts.MaxServiceDelegationTTL != 5*time.Minute {
			t.Fatalf("flag max TTL = %s, want 5m", opts.MaxServiceDelegationTTL)
		}
		assertScopes(t, opts.ServiceDelegationScopeCeiling, []collab.DelegationScope{
			collab.DelegationScopeEventsPoll, collab.DelegationScopeDraftRead,
		})
	})

	t.Run("env_resolves_without_flags", func(t *testing.T) {
		env := map[string]string{
			envServerTrustedServicePrincipals:      "cortex, agent:ops",
			envServerMaxServiceDelegationTTL:       "7m",
			envServerServiceDelegationScopeCeiling: " observation:write , draft:write ",
		}
		cmd := newServerCmd(&Runtime{})
		if err := cmd.ParseFlags([]string{"--in-memory"}); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		opts, err := resolveServerOptions(cmd, func(key string) string { return env[key] })
		if err != nil {
			t.Fatalf("resolveServerOptions: %v", err)
		}
		assertStrings(t, "env trusted service principals", opts.TrustedServicePrincipals, []string{"agent:cortex", "agent:ops"})
		if opts.MaxServiceDelegationTTL != 7*time.Minute {
			t.Fatalf("env max TTL = %s, want 7m", opts.MaxServiceDelegationTTL)
		}
		assertScopes(t, opts.ServiceDelegationScopeCeiling, []collab.DelegationScope{
			collab.DelegationScopeObservationWrite, collab.DelegationScopeDraftWrite,
		})
	})

	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"invalid_principal_flag", []string{"--trusted-service-principal", "user:alice"}, nil},
		{"invalid_principal_env", nil, map[string]string{envServerTrustedServicePrincipals: "system:cortex"}},
		{"zero_ttl_flag", []string{"--max-service-delegation-ttl", "0s"}, nil},
		{"negative_ttl_env", nil, map[string]string{envServerMaxServiceDelegationTTL: "-1s"}},
		{"invalid_ttl_env", nil, map[string]string{envServerMaxServiceDelegationTTL: "forever"}},
		{"invalid_scope_flag", []string{"--service-delegation-scope-ceiling", "events:poll,admin:all"}, nil},
		{"invalid_scope_env", nil, map[string]string{envServerServiceDelegationScopeCeiling: "bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newServerCmd(&Runtime{})
			if err := cmd.ParseFlags(append([]string{"--in-memory"}, tc.args...)); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			if _, err := resolveServerOptions(cmd, func(key string) string { return tc.env[key] }); err == nil {
				t.Fatal("resolveServerOptions succeeded, want usage error")
			}
		})
	}
}

func TestServerNib_InMemoryDefaultsDisabledAndExplicitEnableFailsClosed(t *testing.T) {
	t.Run("default in-memory disables nib and creates no token", func(t *testing.T) {
		cmd := newServerCmd(&Runtime{})
		if err := cmd.ParseFlags([]string{"--in-memory"}); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		opts, err := resolveServerOptions(cmd, func(string) string { return "" })
		if err != nil {
			t.Fatalf("resolveServerOptions: %v", err)
		}
		if serverNibEnabled(opts) || opts.DisableNibExplicit {
			t.Fatalf("default in-memory opts enabled nib=%v explicit=%v", serverNibEnabled(opts), opts.DisableNibExplicit)
		}

		stateDir := t.TempDir()
		handle := startTestServer(t, []string{
			"--in-memory",
			"--listen", "127.0.0.1:0",
			"--state-dir", stateDir,
			"--bootstrap-admin", "user:admin",
		})
		res := assertServerStopOK(t, handle)
		if _, err := os.Stat(filepath.Join(stateDir, "server.token")); !os.IsNotExist(err) {
			t.Fatalf("default in-memory unexpectedly created server.token: err=%v", err)
		}
		if strings.Contains(res.stderr, "server.token") {
			t.Fatalf("default in-memory logged a server token path: %q", res.stderr)
		}
	})

	t.Run("explicit flag enable fails closed", func(t *testing.T) {
		serverAssertUsage(t, []string{"--in-memory", "--disable-nib=false"})
	})

	t.Run("explicit env enable fails closed", func(t *testing.T) {
		t.Setenv(envServerDisableNib, "false")
		serverAssertUsage(t, []string{"--in-memory"})
	})
}

func TestServerNib_LoopbackZeroResolvesRealURL(t *testing.T) {
	inst := &serverInstance{opts: serverOptions{ListenAddr: "127.0.0.1:0"}}
	if err := inst.bindListener(context.Background()); err != nil {
		t.Fatalf("bindListener: %v", err)
	}
	defer inst.closeListener()

	raw := inst.serverURL()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse server URL %q: %v", raw, err)
	}
	host, port, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("split server URL host %q: %v", parsed.Host, err)
	}
	if parsed.Scheme != "http" || host != "127.0.0.1" || port == "" || port == "0" {
		t.Fatalf("resolved server URL = %q, want http://127.0.0.1:<real-port>", raw)
	}
	tcp, ok := inst.listener.Addr().(*net.TCPAddr)
	if !ok || tcp.Port <= 0 {
		t.Fatalf("listener addr = %T %v, want bound TCP port", inst.listener.Addr(), inst.listener.Addr())
	}
}

func TestServerNib_StartupBootstrapsAgentCeilingAndRedactsSecrets(t *testing.T) {
	admin := "user:admin"
	cluster, err := actorhost.NewMemCluster(admin)
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() { _ = cluster.Close() })
	for attempt := 0; attempt < 2; attempt++ {
		if err := bootstrapIngestAgentCeiling(context.Background(), cluster.Invoker(), admin); err != nil {
			t.Fatalf("bootstrapIngestAgentCeiling attempt %d: %v", attempt+1, err)
		}
	}

	stateDir := t.TempDir()
	nibToken := "nib-secret-token-value-for-redaction-test"
	args := []string{
		"--in-memory",
		"--disable-nib=false",
		"--listen", "127.0.0.1:0",
		"--state-dir", stateDir,
		"--bootstrap-admin", admin,
		"--nib-endpoint", "http://127.0.0.1:1",
		"--nib-token", nibToken,
		"--advertised-address", "erya.example",
		"--ingest-harness-bin", writeTestHarness(t),
	}

	handle := startTestServer(t, args)
	tokenPath := filepath.Join(stateDir, "server.token")
	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat server.token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("server.token mode = %04o, want 0600", info.Mode().Perm())
	}
	rawToken, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read server.token: %v", err)
	}
	serverToken := strings.TrimSpace(string(rawToken))
	if serverToken == "" {
		t.Fatal("server.token is empty")
	}

	headers := serverAdminHeaders()
	headers.Set("Authorization", "Bearer "+serverToken)
	status, raw := serverDoRequest(t, http.MethodGet, handle.baseURL+"/api/v1/catalog", headers, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/catalog status=%d body=%s, want 200", status, raw)
	}
	var catalogResp struct {
		Catalog domain.CatalogState `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &catalogResp); err != nil {
		t.Fatalf("decode catalog response: %v", err)
	}
	ceiling, ok := catalogResp.Catalog.AgentCeilings[ingest.IngestAgentID]
	if !ok {
		t.Fatalf("catalog missing %s ceiling", ingest.IngestAgentID)
	}
	if ceiling.MaxPerm != (domain.PermRead | domain.PermWrite) {
		t.Fatalf("ingest agent ceiling max_perm = %v, want read|write", ceiling.MaxPerm)
	}
	if ceiling.MaxPerm.Has(domain.PermGovern) {
		t.Fatalf("ingest agent ceiling unexpectedly includes PermGovern: %v", ceiling.MaxPerm)
	}
	if len(ceiling.AllowedPrefixes) != 1 || ceiling.AllowedPrefixes[0] != "/" {
		t.Fatalf("ingest agent ceiling prefixes = %v, want [/]", ceiling.AllowedPrefixes)
	}

	res := assertServerStopOK(t, handle)
	if !strings.Contains(res.stderr, tokenPath) {
		t.Fatalf("stderr missing server.token path %q: %q", tokenPath, res.stderr)
	}
	for _, secret := range []string{serverToken, nibToken} {
		if strings.Contains(res.stderr, secret) {
			t.Fatalf("stderr leaked secret %q: %q", secret, res.stderr)
		}
	}

	restarted := startTestServer(t, args)
	persistedAgain, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read persisted server.token after restart: %v", err)
	}
	if strings.TrimSpace(string(persistedAgain)) != serverToken {
		t.Fatal("restart changed persisted server.token")
	}
	restartedHeaders := serverAdminHeaders()
	restartedHeaders.Set("Authorization", "Bearer "+serverToken)
	status, raw = serverDoRequest(t, http.MethodGet, restarted.baseURL+"/api/v1/catalog", restartedHeaders, nil)
	if status != http.StatusOK {
		t.Fatalf("restart GET /api/v1/catalog status=%d body=%s, want 200", status, raw)
	}
	restartedRes := assertServerStopOK(t, restarted)
	if !strings.Contains(restartedRes.stderr, tokenPath) {
		t.Fatalf("restart stderr missing server.token path %q: %q", tokenPath, restartedRes.stderr)
	}
	for _, secret := range []string{serverToken, nibToken} {
		if strings.Contains(restartedRes.stderr, secret) {
			t.Fatalf("restart stderr leaked secret %q: %q", secret, restartedRes.stderr)
		}
	}
}

func TestServerNib_SecretsRedactNibToken(t *testing.T) {
	secrets := serverSecrets(serverOptions{
		AuthToken:   "server-secret-value",
		NibToken:    "nib-secret-value",
		PostgresDSN: "postgres://user:pass@localhost/erya",
	})
	for _, want := range []string{"server-secret-value", "nib-secret-value", "postgres://user:pass@localhost/erya"} {
		found := false
		for _, secret := range secrets {
			if secret == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("serverSecrets missing %q: %v", want, secrets)
		}
	}
	inst := &serverInstance{secrets: secrets}
	got := inst.sanitize("failed server-secret-value nib-secret-value postgres://user:pass@localhost/erya")
	for _, secret := range secrets {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitize leaked secret %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("sanitize output = %q, want redaction marker", got)
	}
}

func cliIngestSpec(taskID, spacePath, idempotencyKey string) ingest.IngestTaskSpec {
	return ingest.IngestTaskSpec{
		TaskID:          taskID,
		SpacePath:       spacePath,
		Mode:            ingest.IngestModeSingleDoc,
		Sources:         []ingest.IngestSource{{SourceID: "src-a", BlobID: "blob-a", Filename: "a.md"}},
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		OwnerUserID:     "user:admin",
		IdempotencyKey:  idempotencyKey,
	}
}

func writeLocalhostTLSCert(t *testing.T) (string, string, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatalf("generate TLS key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	certDER, err := x509.CreateCertificate(cryptorand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create TLS certificate: %v", err)
	}
	parsed, err := x509.ParseCertificate(certDER)
	if err != nil {
		t.Fatalf("parse TLS certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal TLS key: %v", err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
		t.Fatalf("write TLS certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write TLS key: %v", err)
	}
	return certPath, keyPath, parsed
}

func writeCLINibJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func TestServerNib_LoopbackZeroTLSGeneratedWorkerURLIsDialable(t *testing.T) {
	certPath, keyPath, parsedCert := writeLocalhostTLSCert(t)
	inst := &serverInstance{opts: serverOptions{
		ListenAddr: "localhost:0",
		TLSCert:    certPath,
		TLSKey:     keyPath,
	}}
	if err := inst.bindListener(context.Background()); err != nil {
		t.Fatalf("bindListener: %v", err)
	}
	t.Cleanup(inst.closeListener)

	resolved, err := inst.resolveServerURL()
	if err != nil {
		t.Fatalf("resolveServerURL: %v", err)
	}
	parsedURL, err := url.Parse(resolved)
	if err != nil {
		t.Fatalf("parse generated worker URL %q: %v", resolved, err)
	}
	if parsedURL.Scheme != "https" || parsedURL.Hostname() != "localhost" {
		t.Fatalf("generated worker URL = %q, want https://localhost:<port>", resolved)
	}
	if parsedURL.Port() == "" || parsedURL.Port() == "0" {
		t.Fatalf("generated worker URL = %q, want bound non-zero port", resolved)
	}

	keyPair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("load TLS key pair: %v", err)
	}
	tlsListener := tls.NewListener(inst.listener, &tls.Config{Certificates: []tls.Certificate{keyPair}, MinVersion: tls.VersionTLS12})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(tlsListener)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-serveDone
	})

	pool := x509.NewCertPool()
	pool.AddCert(parsedCert)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    pool,
		ServerName: "localhost",
		MinVersion: tls.VersionTLS12,
	}}}
	resp, err := client.Get(resolved)
	if err != nil {
		t.Fatalf("dial generated worker URL %q: %v", resolved, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("TLS dial status = %d, want 204", resp.StatusCode)
	}
}

func TestServerNib_RemoteSubmissionCarriesConfiguredHarnessAndAdvertisedURL(t *testing.T) {
	harnessPath := writeTestHarness(t)
	workDir := t.TempDir()

	for _, tc := range []struct {
		name string
		opts serverOptions
	}{
		{name: "wildcard_without_advertised", opts: serverOptions{
			ListenAddr:  "0.0.0.0:0",
			NibEndpoint: "http://127.0.0.1:1",
			HarnessBin:  harnessPath,
		}},
		{name: "loopback_without_advertised", opts: serverOptions{
			ListenAddr:  "127.0.0.1:0",
			NibEndpoint: "http://127.0.0.1:1",
			HarnessBin:  harnessPath,
		}},
	} {
		if err := validateServerNib(tc.opts); err == nil {
			t.Fatalf("%s: validateServerNib accepted unusable shared worker URL", tc.name)
		}
	}

	submissions := make(chan nibtask.SubmitTaskReq, 4)
	var mu sync.Mutex
	specs := map[string]model.TaskSpec{}
	nibSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req nibtask.SubmitTaskReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			specs[req.Spec.TaskID] = req.Spec
			mu.Unlock()
			submissions <- req
			writeCLINibJSON(w, nibtask.SubmitTaskResp{
				Accepted:   true,
				TaskID:     req.Spec.TaskID,
				Generation: req.Spec.Generation,
				Status:     model.TaskStatusQueued,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			taskID, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"))
			mu.Lock()
			spec, ok := specs[taskID]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				writeCLINibJSON(w, map[string]string{"code": "TASK_NOT_FOUND", "message": "task not found"})
				return
			}
			writeCLINibJSON(w, nibtask.GetTaskResp{
				Found:      true,
				Spec:       spec,
				Status:     model.TaskStatusQueued,
				Generation: spec.Generation,
			})
		case r.URL.Path == "/api/v1/ws":
			http.Error(w, "websocket disabled", http.StatusUpgradeRequired)
		default:
			http.NotFound(w, r)
		}
	}))
	defer nibSrv.Close()

	ctx := context.Background()
	store, err := collab.OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "collab.db"))
	if err != nil {
		t.Fatalf("open collab store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	opts := serverOptions{
		ListenAddr:            "0.0.0.0:0",
		NibEndpoint:           nibSrv.URL,
		NibToken:              "nib-test-token",
		AdvertisedAddress:     "erya.example",
		HarnessBin:            harnessPath,
		HarnessWorkDir:        workDir,
		HarnessModel:          "claude-test",
		HarnessProfile:        "ingest-profile",
		HarnessPermissionMode: "safe",
		BootstrapAdmin:        "user:admin",
	}
	if err := validateServerNib(opts); err != nil {
		t.Fatalf("validateServerNib with advertised address: %v", err)
	}
	inst := newCLIServerInstance(opts, store)
	if err := inst.bindListener(ctx); err != nil {
		t.Fatalf("bindListener: %v", err)
	}
	t.Cleanup(inst.closeListener)
	if err := inst.configureIngestDispatcher(); err != nil {
		t.Fatalf("configureIngestDispatcher: %v", err)
	}
	if closer, ok := inst.ingestDispatcher.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}

	handle, err := inst.ingestDispatcher.SubmitIngest(ctx, cliIngestSpec("task:cli-remote", "/research", "ingest:cli-remote"))
	if err != nil {
		t.Fatalf("SubmitIngest: %v", err)
	}
	if handle.TaskID == "" {
		t.Fatal("SubmitIngest returned empty task handle")
	}

	var submitted nibtask.SubmitTaskReq
	select {
	case submitted = <-submissions:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for nib submission")
	}
	if submitted.Spec.Executor != ingest.ExecutorName {
		t.Fatalf("submitted executor = %q, want %q", submitted.Spec.Executor, ingest.ExecutorName)
	}
	if submitted.Spec.Owner.Namespace != "erya" {
		t.Fatalf("submitted owner namespace = %q, want erya", submitted.Spec.Owner.Namespace)
	}
	payload, err := ingest.DecodeIngestTaskPayload(submitted.Spec.Payload)
	if err != nil {
		t.Fatalf("decode submitted ingest payload: %v", err)
	}
	wantHarness := ingest.HarnessConfig{
		BinPath:        harnessPath,
		WorkDir:        workDir,
		Model:          "claude-test",
		Profile:        "ingest-profile",
		PermissionMode: "safe",
	}
	if payload.Harness.BinPath != wantHarness.BinPath ||
		payload.Harness.WorkDir != wantHarness.WorkDir ||
		payload.Harness.Model != wantHarness.Model ||
		payload.Harness.Profile != wantHarness.Profile ||
		payload.Harness.PermissionMode != wantHarness.PermissionMode {
		t.Fatalf("submitted harness = %+v, want %+v", payload.Harness, wantHarness)
	}
	serverURL, err := url.Parse(payload.ServerURL)
	if err != nil {
		t.Fatalf("parse submitted server URL %q: %v", payload.ServerURL, err)
	}
	if serverURL.Scheme != "http" || serverURL.Hostname() != "erya.example" || serverURL.Port() == "" || serverURL.Port() == "0" {
		t.Fatalf("submitted server URL = %q, want http://erya.example:<bound-port>", payload.ServerURL)
	}
}

func TestServerNib_EmbeddedDispatcherReceivesConfiguredHarness(t *testing.T) {
	harnessPath := writeTestHarness(t)
	workDir := t.TempDir()
	original := newEmbeddedIngestDispatcher
	t.Cleanup(func() { newEmbeddedIngestDispatcher = original })
	var captured ingest.EmbeddedDispatcherOptions
	newEmbeddedIngestDispatcher = func(opts ingest.EmbeddedDispatcherOptions) (*ingest.EmbeddedDispatcher, error) {
		captured = opts
		return original(opts)
	}

	ctx := context.Background()
	store, err := collab.OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "collab.db"))
	if err != nil {
		t.Fatalf("open collab store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	inst := newCLIServerInstance(serverOptions{
		ListenAddr:            "127.0.0.1:0",
		HarnessBin:            harnessPath,
		HarnessWorkDir:        workDir,
		HarnessModel:          "embedded-model",
		HarnessProfile:        "embedded-profile",
		HarnessPermissionMode: "embedded-safe",
		BootstrapAdmin:        "user:admin",
	}, store)
	if err := inst.bindListener(ctx); err != nil {
		t.Fatalf("bindListener: %v", err)
	}
	t.Cleanup(inst.closeListener)
	if err := inst.configureIngestDispatcher(); err != nil {
		t.Fatalf("configureIngestDispatcher: %v", err)
	}
	if inst.embeddedIngest == nil {
		t.Fatal("embedded dispatcher was not wired")
	}
	wantHarness := ingest.HarnessConfig{
		BinPath:        harnessPath,
		WorkDir:        workDir,
		Model:          "embedded-model",
		Profile:        "embedded-profile",
		PermissionMode: "embedded-safe",
	}
	if captured.Harness.BinPath != wantHarness.BinPath ||
		captured.Harness.WorkDir != wantHarness.WorkDir ||
		captured.Harness.Model != wantHarness.Model ||
		captured.Harness.Profile != wantHarness.Profile ||
		captured.Harness.PermissionMode != wantHarness.PermissionMode {
		t.Fatalf("embedded dispatcher harness = %+v, want %+v", captured.Harness, wantHarness)
	}
	serverURL, err := url.Parse(captured.ServerURL)
	if err != nil {
		t.Fatalf("parse embedded server URL %q: %v", captured.ServerURL, err)
	}
	if serverURL.Scheme != "http" || serverURL.Hostname() != "127.0.0.1" || serverURL.Port() == "" || serverURL.Port() == "0" {
		t.Fatalf("embedded server URL = %q, want http://127.0.0.1:<bound-port>", captured.ServerURL)
	}
}

func newCLIServerInstance(opts serverOptions, store collab.Store) *serverInstance {
	rt := &Runtime{}
	cmd := newServerCmd(rt)
	cmd.SetErr(io.Discard)
	return &serverInstance{
		cmd:         cmd,
		rt:          rt,
		opts:        opts,
		secrets:     serverSecrets(opts),
		collabStore: store,
	}
}

func TestServerNib_BootstrapIngestCeilingIsNoOpOnRestart(t *testing.T) {
	admin := "user:admin"
	cluster, err := actorhost.NewMemCluster(admin)
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() { _ = cluster.Close() })

	ctx := context.Background()
	if err := bootstrapIngestAgentCeiling(ctx, cluster.Invoker(), admin); err != nil {
		t.Fatalf("first bootstrapIngestAgentCeiling: %v", err)
	}
	if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("drain outbox after first bootstrap: %v", err)
	}
	first, err := cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("first GetCatalogSnapshot: %v", err)
	}
	ceiling, ok := first.Catalog.AgentCeilings[ingest.IngestAgentID]
	if !ok {
		t.Fatalf("catalog missing %s ceiling", ingest.IngestAgentID)
	}
	if ceiling.MaxPerm != (domain.PermRead | domain.PermWrite) {
		t.Fatalf("ingest ceiling max_perm = %v, want read|write", ceiling.MaxPerm)
	}
	if ceiling.MaxPerm.Has(domain.PermGovern) {
		t.Fatalf("ingest ceiling unexpectedly includes PermGovern: %v", ceiling.MaxPerm)
	}
	if len(ceiling.AllowedPrefixes) != 1 || ceiling.AllowedPrefixes[0] != "/" {
		t.Fatalf("ingest ceiling prefixes = %v, want [/]", ceiling.AllowedPrefixes)
	}
	firstEvents := countConfigChangedEvents(t, cluster, admin, first.Catalog)
	if firstEvents != 1 {
		t.Fatalf("config change events after first bootstrap = %d, want 1", firstEvents)
	}

	if err := bootstrapIngestAgentCeiling(ctx, cluster.Invoker(), admin); err != nil {
		t.Fatalf("second bootstrapIngestAgentCeiling: %v", err)
	}
	if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("drain outbox after second bootstrap: %v", err)
	}
	second, err := cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("second GetCatalogSnapshot: %v", err)
	}
	if second.Generation != first.Generation {
		t.Fatalf("catalog generation changed on idempotent restart: first=%d second=%d", first.Generation, second.Generation)
	}
	secondEvents := countConfigChangedEvents(t, cluster, admin, second.Catalog)
	if secondEvents != firstEvents {
		t.Fatalf("config change events changed on idempotent restart: first=%d second=%d", firstEvents, secondEvents)
	}
}

func countConfigChangedEvents(t *testing.T, cluster *actorhost.MemCluster, admin string, snapshot domain.CatalogState) int {
	t.Helper()
	resp, err := cluster.Journal().PollEvents(context.Background(), journal.PollEventsReq{
		CatalogSnapshot: snapshot,
		Subscriber:      protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: admin},
		Poll: domain.JournalPollReq{
			AfterCursor: 0,
			Limit:       1000,
		},
	})
	if err != nil {
		t.Fatalf("PollEvents: %v", err)
	}
	count := 0
	for _, record := range resp.Result.Records {
		if record.Event.Type == domain.EventSpaceConfigChanged {
			count++
		}
	}
	return count
}

type fakeEmbeddedIngest struct {
	mu     sync.Mutex
	events []string
	drain  func(context.Context) error
}

func (f *fakeEmbeddedIngest) record(event string) {
	f.mu.Lock()
	f.events = append(f.events, event)
	f.mu.Unlock()
}

func (f *fakeEmbeddedIngest) snapshotEvents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeEmbeddedIngest) SubmitIngest(context.Context, ingest.IngestTaskSpec) (ingest.TaskHandle, error) {
	return ingest.TaskHandle{}, errors.New("not used in shutdown test")
}

func (f *fakeEmbeddedIngest) GetIngestStatus(context.Context, string) (ingest.TaskStatus, error) {
	return ingest.TaskStatus{}, errors.New("not used in shutdown test")
}

func (f *fakeEmbeddedIngest) CancelIngest(context.Context, string) error {
	return errors.New("not used in shutdown test")
}

func (f *fakeEmbeddedIngest) HostServiceRegistrar() actorhost.HostServiceRegistrar {
	return nil
}

func (f *fakeEmbeddedIngest) BeforeStop(context.Context) error { return nil }

func (f *fakeEmbeddedIngest) Start(context.Context) error { return nil }

func (f *fakeEmbeddedIngest) StopAdmission() { f.record("stop-admission") }

func (f *fakeEmbeddedIngest) Drain(ctx context.Context) error {
	f.record("drain")
	if f.drain != nil {
		return f.drain(ctx)
	}
	return nil
}

func (f *fakeEmbeddedIngest) Stop(context.Context) error {
	f.record("stop")
	return nil
}

func startShutdownOrderingServer(
	t *testing.T,
	fake *fakeEmbeddedIngest,
) (*serverInstance, string, context.CancelFunc, <-chan error) {
	t.Helper()
	rt := &Runtime{}
	cmd := newServerCmd(rt)
	cmd.SetErr(io.Discard)
	opts := serverOptions{
		ListenAddr:     "127.0.0.1:0",
		InMemory:       true,
		AutoMigrate:    true,
		StateDir:       t.TempDir(),
		DisableNib:     true,
		DisableSearch:  true,
		AuthToken:      "shutdown-secret",
		BootstrapAdmin: "user:admin",
	}
	inst := &serverInstance{
		cmd:     cmd,
		rt:      rt,
		opts:    opts,
		secrets: serverSecrets(opts),
	}
	inst.streamCtx, inst.streamCancel = context.WithCancel(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	if err := inst.start(ctx); err != nil {
		cancel()
		t.Fatalf("serverInstance.start: %v", err)
	}
	inst.embeddedIngest = fake

	ready := make(chan string, 1)
	rt.onListening = func(addr string) {
		select {
		case ready <- addr:
		default:
		}
	}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- inst.serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(15 * time.Second):
		}
	})

	select {
	case addr := <-ready:
		return inst, addr, cancel, done
	case err := <-done:
		cancel()
		t.Fatalf("server exited before listening: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for server to listen")
	}
	return nil, "", nil, nil
}

func listLoopbackCatalog(ctx context.Context, addr string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/v1/catalog", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer shutdown-secret")
	req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
	req.Header.Set(server.HeaderIdentityID, "user:admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func TestServerNib_GracefulShutdownDrainsBeforeHTTPShutdown(t *testing.T) {
	t.Run("in_flight_request_succeeds_before_listener_stop", func(t *testing.T) {
		fake := &fakeEmbeddedIngest{}
		drainStarted := make(chan struct{})
		releaseDrain := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseDrain) }) }
		var status int
		var requestErr error

		inst, addr, cancel, done := startShutdownOrderingServer(t, fake)
		fake.drain = func(drainCtx context.Context) error {
			close(drainStarted)
			select {
			case <-releaseDrain:
			case <-drainCtx.Done():
				return drainCtx.Err()
			}
			status, requestErr = listLoopbackCatalog(drainCtx, addr)
			if requestErr != nil {
				return requestErr
			}
			if status != http.StatusOK {
				return fmt.Errorf("loopback request status %d", status)
			}
			return nil
		}
		t.Cleanup(release)

		cancel()
		select {
		case <-drainStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("graceful shutdown never entered embedded drain")
		}
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("graceful shutdown returned error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("graceful shutdown did not finish after drain released")
		}
		if requestErr != nil {
			t.Fatalf("loopback catalog request during drain failed: %v", requestErr)
		}
		if status != http.StatusOK {
			t.Fatalf("loopback catalog status during drain = %d, want 200", status)
		}
		events := fake.snapshotEvents()
		want := []string{"stop-admission", "drain", "stop"}
		if fmt.Sprint(events) != fmt.Sprint(want) {
			t.Fatalf("shutdown events = %v, want %v", events, want)
		}
		if inst.listener != nil {
			t.Fatal("listener was not closed after graceful shutdown")
		}
		if conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			t.Fatalf("listener %s still accepts connections after shutdown", addr)
		}
	})

	t.Run("drain_failure_still_stops_listener_and_dispatcher", func(t *testing.T) {
		fake := &fakeEmbeddedIngest{
			drain: func(context.Context) error { return errors.New("drain failed") },
		}
		inst, addr, cancel, done := startShutdownOrderingServer(t, fake)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("graceful shutdown returned error on drain failure: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("graceful shutdown did not finish after drain failure")
		}
		events := fake.snapshotEvents()
		want := []string{"stop-admission", "drain", "stop"}
		if fmt.Sprint(events) != fmt.Sprint(want) {
			t.Fatalf("shutdown events after drain failure = %v, want %v", events, want)
		}
		if inst.listener != nil {
			t.Fatal("listener was not closed after drain failure")
		}
		if conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			t.Fatalf("listener %s still accepts connections after drain failure", addr)
		}
	})
}

func TestServerCmd_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "refuse_non_loopback_by_default",
			run: func(t *testing.T) {
				for _, listen := range []string{"0.0.0.0:0", ":8080", "[::]:8080"} {
					serverAssertUsage(t, []string{"--listen", listen})
				}
			},
		},
		{
			name: "refuse_non_loopback_without_auth_token",
			run: func(t *testing.T) {
				serverAssertUsage(t, []string{
					"--listen", "0.0.0.0:0",
					"--allow-non-loopback",
				})
			},
		},
		{
			name: "bearer_token_missing_or_wrong_rejected",
			run: func(t *testing.T) {
				handle := startTestServer(t, []string{
					"--in-memory",
					"--listen", "127.0.0.1:0",
					"--bootstrap-admin", "user:admin",
					"--auth-token", "s3cr3t",
				})
				base := serverAdminHeaders()
				variants := []struct {
					name   string
					values []string
				}{
					{name: "no_token"},
					{name: "wrong_token", values: []string{"Bearer wrong"}},
					{name: "basic_scheme", values: []string{"Basic s3cr3t"}},
					{name: "lowercase_bearer", values: []string{"bearer s3cr3t"}},
				}
				for _, variant := range variants {
					headers := base.Clone()
					for _, value := range variant.values {
						headers.Add("Authorization", value)
					}
					status, raw := serverDoRequest(
						t, http.MethodGet, handle.baseURL+"/api/v1/catalog", headers, nil,
					)
					if status != http.StatusUnauthorized {
						t.Fatalf("%s status = %d body=%s, want 401", variant.name, status, raw)
					}
					if !strings.Contains(string(raw), "UNAUTHORIZED") {
						t.Fatalf("%s body = %s, want UNAUTHORIZED", variant.name, raw)
					}
				}
				assertServerStopOK(t, handle)
			},
		},
		{
			name: "bearer_duplicate_auth_header_smuggling",
			run: func(t *testing.T) {
				handle := startTestServer(t, []string{
					"--in-memory",
					"--listen", "127.0.0.1:0",
					"--bootstrap-admin", "user:admin",
					"--auth-token", "s3cr3t",
				})
				headers := serverAdminHeaders()
				headers.Add("Authorization", "Bearer wrong")
				headers.Add("Authorization", "Bearer s3cr3t")
				status, raw := serverDoRequest(
					t, http.MethodGet, handle.baseURL+"/api/v1/catalog", headers, nil,
				)
				if status != http.StatusUnauthorized {
					t.Fatalf("duplicate auth header status = %d body=%s, want 401", status, raw)
				}
				assertServerStopOK(t, handle)
			},
		},
		{
			name: "bearer_token_valid_allows_healthz_without_token",
			run: func(t *testing.T) {
				handle := startTestServer(t, []string{
					"--in-memory",
					"--listen", "127.0.0.1:0",
					"--bootstrap-admin", "user:admin",
					"--auth-token", "s3cr3t",
				})
				status, raw := serverDoRequest(t, http.MethodGet, handle.baseURL+"/healthz", nil, nil)
				if status != http.StatusOK {
					t.Fatalf("healthz status = %d body=%s, want 200", status, raw)
				}
				headers := serverAdminHeaders()
				headers.Set("Authorization", "Bearer s3cr3t")
				status, raw = serverDoRequest(
					t, http.MethodGet, handle.baseURL+"/api/v1/catalog", headers, nil,
				)
				if status != http.StatusOK {
					t.Fatalf("authenticated catalog status = %d body=%s, want 200", status, raw)
				}
				assertServerStopOK(t, handle)
			},
		},
		{
			name: "bearer_token_and_dsn_never_logged",
			run: func(t *testing.T) {
				const token = "tok-secret-xyz"
				const dsn = "postgres://u:p@127.0.0.1:1/erya"
				blocked := filepath.Join(t.TempDir(), "blocked")
				if err := os.WriteFile(blocked, []byte("not a dir"), 0o600); err != nil {
					t.Fatalf("write blocked file: %v", err)
				}
				invocations := [][]string{
					{
						"--store", "postgresql",
						"--postgres-dsn", dsn,
						"--auth-token", token,
						"--bootstrap-admin", "alice",
					},
					{
						"--in-memory",
						"--listen", "127.0.0.1:0",
						"--auth-token", token,
						"--postgres-dsn", dsn,
						"--search-db", filepath.Join(blocked, "search.db"),
					},
				}
				for _, args := range invocations {
					res := runCLI(t, append([]string{"server"}, args...))
					if res.code == ExitOK {
						t.Fatalf("args=%v unexpectedly exited 0", args)
					}
					assertNoCredentialLeak(t, res, token)
					assertNoCredentialLeak(t, res, dsn)
					assertNoCredentialLeak(t, res, "u:p")
				}
			},
		},
		{
			name: "auth_token_with_crlf_rejected",
			run: func(t *testing.T) {
				serverAssertUsage(t, []string{"--auth-token", "bad\r\ntoken"})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

type wiringIngestDispatcher struct {
	mu      sync.Mutex
	submits []ingest.IngestTaskSpec
}

func (d *wiringIngestDispatcher) SubmitIngest(_ context.Context, spec ingest.IngestTaskSpec) (ingest.TaskHandle, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.submits = append(d.submits, spec)
	return ingest.TaskHandle{TaskID: "wired-task-1", Status: model.TaskStatusQueued}, nil
}

func (d *wiringIngestDispatcher) GetIngestStatus(context.Context, string) (ingest.TaskStatus, error) {
	return ingest.TaskStatus{TaskID: "wired-task-1", Status: model.TaskStatusQueued}, nil
}

func (d *wiringIngestDispatcher) CancelIngest(context.Context, string) error { return nil }

func TestServerNib_BuildHandlerWiresIngestDispatcher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		dispatcher ingest.IngestDispatcher
		wantStatus int
	}{
		{name: "wired dispatcher accepts ingest", dispatcher: &wiringIngestDispatcher{}, wantStatus: http.StatusAccepted},
		{name: "nil dispatcher fails closed", dispatcher: nil, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster, err := actorhost.NewMemCluster("user:admin")
			if err != nil {
				t.Fatalf("NewMemCluster: %v", err)
			}
			t.Cleanup(func() { _ = cluster.Close() })
			inst := &serverInstance{
				opts:             serverOptions{InMemory: true, BootstrapAdmin: "user:admin"},
				ingestDispatcher: tc.dispatcher,
			}
			handler, err := inst.buildHandler(cluster.Invoker(), nil)
			if err != nil {
				t.Fatalf("buildHandler: %v", err)
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/spaces", strings.NewReader(`{"space_path":"/wire"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
			req.Header.Set(server.HeaderIdentityID, "user:admin")
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create space status = %d body=%s, want 201", rec.Code, rec.Body.String())
			}
			if tc.wantStatus == http.StatusAccepted {
				for _, setup := range []struct {
					path string
					body map[string]any
				}{
					{
						path: "/api/v1/agents/ceilings",
						body: map[string]any{
							"agent_id":         ingest.IngestAgentID,
							"max_perm":         int(domain.PermRead | domain.PermWrite),
							"allowed_prefixes": []string{"/"},
						},
					},
					{
						path: "/api/v1/spaces/mode",
						body: map[string]any{"space_path": "/wire", "explicit_mode": "REVIEW_REQUIRED"},
					},
				} {
					raw, err := json.Marshal(setup.body)
					if err != nil {
						t.Fatalf("marshal setup body: %v", err)
					}
					rec = httptest.NewRecorder()
					req = httptest.NewRequest(http.MethodPut, setup.path, bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
					req.Header.Set(server.HeaderIdentityID, "user:admin")
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("setup %s status = %d body=%s, want 200", setup.path, rec.Code, rec.Body.String())
					}
				}
			}

			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodPost, "/api/v1/overlays/ingest",
				strings.NewReader(`{"space_path":"/wire","mode":"SINGLE_DOC","sources":[{"external_url":"https://93.184.216.34/wire"}]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
			req.Header.Set(server.HeaderIdentityID, "user:admin")
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("ingest status = %d body=%s, want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if tc.wantStatus == http.StatusAccepted {
				recorder := tc.dispatcher.(*wiringIngestDispatcher)
				recorder.mu.Lock()
				submits := append([]ingest.IngestTaskSpec(nil), recorder.submits...)
				recorder.mu.Unlock()
				if len(submits) != 1 || submits[0].SpacePath != "/wire" || submits[0].OwnerUserID != "user:admin" {
					t.Fatalf("wired dispatcher submissions = %+v", submits)
				}
			}
		})
	}
}
