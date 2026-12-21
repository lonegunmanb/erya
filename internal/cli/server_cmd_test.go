package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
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
