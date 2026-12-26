package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/lonegunmanb/erya/internal/webui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type noopActorInvoker struct{}

func (noopActorInvoker) InvokeActor(_ context.Context, _, _, _ string, _ []byte) ([]byte, error) {
	return []byte(`{}`), nil
}

func meta20260728() map[string]any {
	return map[string]any{
		mcp.MetaKeyProtocolVersion:    mcpserver.ProtocolVersion20260728,
		mcp.MetaKeyClientCapabilities: map[string]any{},
		mcp.MetaKeyClientInfo:         map[string]any{"name": "erya-test", "version": "1.0"},
	}
}

const meta20260728JSON = `{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"erya-test","version":"1.0"}}`

type spyRequest struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   string
}

type apiSpy struct {
	mu        sync.Mutex
	calls     []spyRequest
	callCount atomic.Int64
	handler   func(w http.ResponseWriter, r *http.Request)
}

func newAPISpy(fn func(w http.ResponseWriter, r *http.Request)) *apiSpy {
	return &apiSpy{handler: fn}
}

func (s *apiSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.callCount.Add(1)
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s.mu.Lock()
	s.calls = append(s.calls, spyRequest{
		Method: r.Method,
		Path:   r.URL.EscapedPath(),
		Query:  r.URL.RawQuery,
		Header: r.Header.Clone(),
		Body:   string(raw),
	})
	s.mu.Unlock()
	if s.handler != nil {
		s.handler(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"method": r.Method,
		"path":   r.URL.EscapedPath(),
		"query":  r.URL.RawQuery,
		"caller": r.Header.Get(server.HeaderIdentityID),
		"kind":   r.Header.Get(server.HeaderPrincipalKind),
		"obo":    r.Header.Get(server.HeaderOnBehalfOf),
	})
}

func (s *apiSpy) snapshot() []spyRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]spyRequest, len(s.calls))
	copy(out, s.calls)
	return out
}

type headerInjectRoundTripper struct {
	base    http.RoundTripper
	headers http.Header
}

func (rt *headerInjectRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, vals := range rt.headers {
		for _, v := range vals {
			clone.Header.Add(k, v)
		}
	}
	return rt.base.RoundTrip(clone)
}

type stdioHarness struct {
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	lines   chan map[string]any
	errCh   chan error
	cancel  context.CancelFunc
}

func startStdioBridge(t *testing.T, serverURL string, extraArgs ...string) *stdioHarness {
	t.Helper()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	args := append([]string{"mcp", "stdio", "--server", serverURL}, extraArgs...)
	errCh := make(chan error, 1)
	go func() {
		defer func() { _ = stdoutW.Close() }()
		errCh <- cli.ExecuteContext(ctx, args, stdinR, stdoutW, io.Discard)
	}()

	lines := make(chan map[string]any, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdoutR)
		sc.Buffer(make([]byte, 64*1024), 4<<20)
		for sc.Scan() {
			raw := bytes.TrimSpace(sc.Bytes())
			if len(raw) == 0 {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal(raw, &msg); err == nil {
				lines <- msg
			}
		}
	}()

	h := &stdioHarness{
		stdinW:  stdinW,
		stdoutR: stdoutR,
		lines:   lines,
		errCh:   errCh,
		cancel:  cancel,
	}
	t.Cleanup(func() {
		h.close()
	})
	return h
}

func (h *stdioHarness) send(t *testing.T, msg any) {
	t.Helper()
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal stdio msg: %v", err)
	}
	raw = append(raw, '\n')
	if _, err := h.stdinW.Write(raw); err != nil {
		t.Fatalf("write stdio msg: %v", err)
	}
}

func (h *stdioHarness) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case msg, ok := <-h.lines:
		if !ok {
			t.Fatalf("stdio stdout closed unexpectedly")
		}
		return msg
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for stdio JSON-RPC message")
		return nil
	}
}

func (h *stdioHarness) close() {
	_ = h.stdinW.Close()
	h.cancel()
	select {
	case err := <-h.errCh:
		_ = err
	case <-time.After(3 * time.Second):
	}
	_ = h.stdoutR.Close()
}

func newDelegationTestStore(t *testing.T) collab.DelegationStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "collab.sqlite")
	store, err := collab.OpenSQLiteStore(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	delStore, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatalf("collab store does not implement DelegationStore")
	}
	return delStore
}

func issueTestDelegation(t *testing.T, store collab.DelegationStore, owner, agent string, now time.Time) collab.IssuedDelegation {
	t.Helper()
	issued, err := store.CreateDelegation(context.Background(), collab.CreateDelegationRequest{
		OwnerUserID: owner,
		AgentID:     agent,
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		},
		SpacePrefix: "/org",
		ExpiresAt:   now.Add(time.Hour),
		Now:         now,
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	return issued
}

func TestWebUI_MCPPathReserved(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/mcp", "/mcp/", "/mcp/stream", "/mcp/../mcp"} {
		if !webui.IsReservedPath(p) {
			t.Errorf("webui.IsReservedPath(%q) = false, want true", p)
		}
	}
	if webui.IsReservedPath("/wiki/entity:1") {
		t.Errorf("webui.IsReservedPath(/wiki/entity:1) = true, want false")
	}
}

func TestMCPServer_StreamableHTTPAndStdioBridgeShareSingleAuthority(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	delStore := newDelegationTestStore(t)
	issued := issueTestDelegation(t, delStore, "user:alice", "agent:coder", fixedNow)

	spy := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authority": "single-erya-server",
			"method":    r.Method,
			"path":      r.URL.EscapedPath(),
			"caller":    r.Header.Get(server.HeaderIdentityID),
			"kind":      r.Header.Get(server.HeaderPrincipalKind),
			"obo":       r.Header.Get(server.HeaderOnBehalfOf),
		})
	})

	mcpSrv, err := mcpserver.New(mcpserver.Options{
		APIHandler: spy,
		AuthMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := strings.TrimSpace(r.Header.Get(server.HeaderDelegationToken))
				if token == "" {
					http.Error(w, `{"code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
					return
				}
				cred, verr := delStore.VerifyDelegationToken(r.Context(), token, fixedNow)
				if verr != nil {
					http.Error(w, `{"code":"DELEGATION_INVALID"}`, http.StatusUnauthorized)
					return
				}
				clone := r.Clone(r.Context())
				clone.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalAgent))
				clone.Header.Set(server.HeaderIdentityID, cred.AgentID)
				clone.Header.Set(server.HeaderOnBehalfOf, cred.OwnerUserID)
				next.ServeHTTP(w, clone)
			})
		},
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpSrv.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	// Bridge 1 & Bridge 2: two independent `erya mcp stdio` processes sharing the single authority.
	bridge1 := startStdioBridge(t, ts.URL, "--token", issued.Token)
	bridge2 := startStdioBridge(t, ts.URL, "--token", issued.Token)

	// Bridge 1 calls wiki_validate (Stage 7 Wave B).
	bridge1.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "wiki_validate",
			"arguments": map[string]any{
				"entity_id": "proc:leasing",
				"body":      map[string]any{"markdown": "# Leasing"},
			},
			"_meta": meta20260728(),
		},
	})
	resp1 := bridge1.next(t)
	assertToolResultContains(t, resp1, `"path":"/api/v1/wiki/proc:leasing/validate"`, `"caller":"agent:coder"`, `"obo":"user:alice"`)

	// Bridge 2 calls process_replay (Stage 7 Wave B).
	bridge2.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "process_replay",
			"arguments": map[string]any{
				"entity_id": "proc:leasing",
				"body":      map[string]any{"effective_at": "2026-12-26T09:00:00Z"},
			},
			"_meta": meta20260728(),
		},
	})
	resp2 := bridge2.next(t)
	assertToolResultContains(t, resp2, `"path":"/api/v1/processes/proc:leasing/replay"`, `"caller":"agent:coder"`, `"obo":"user:alice"`)

	// Direct Streamable HTTP client calls process_diff_upgrade against the same authority.
	client := mcp.NewClient(&mcp.Implementation{Name: "direct-http", Version: "1.0"}, nil)
	httpClient := &http.Client{
		Transport: &headerInjectRoundTripper{
			base:    ts.Client().Transport,
			headers: http.Header{server.HeaderDelegationToken: []string{issued.Token}},
		},
	}
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("StreamableClientTransport Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "process_diff_upgrade",
		Arguments: map[string]any{
			"entity_id": "proc:leasing",
			"body":      map[string]any{"target_rev": 2},
		},
	})
	if err != nil {
		t.Fatalf("CallTool process_diff_upgrade: %v", err)
	}
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("unexpected tool result: %+v", res)
	}
	txt := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(txt, `/api/v1/processes/proc:leasing/diff-upgrade`) || !strings.Contains(txt, `"obo":"user:alice"`) {
		t.Fatalf("unexpected diff-upgrade response: %s", txt)
	}

	if got := spy.callCount.Load(); got != 3 {
		t.Fatalf("authority spy call count = %d, want 3", got)
	}
}

func TestMCPServer_SubscriptionsListenAcknowledgesAndTagsSubscriptionID(t *testing.T) {
	t.Parallel()

	spy := newAPISpy(nil)
	mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpSrv.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	if mode := mcpserver.NegotiatedMode(mcpserver.ProtocolVersion20260728); mode != mcpserver.SubscriptionModeListen {
		t.Fatalf("NegotiatedMode(2026-07-28) = %q, want %q", mode, mcpserver.SubscriptionModeListen)
	}

	// Open a 2026-07-28 subscriptions/listen stream via Streamable HTTP POST.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listenReqBody := `{"jsonrpc":"2.0","id":"listen-42","method":"subscriptions/listen","params":{"notifications":{"resourceSubscriptions":["erya://events/formal"]},"_meta":` + meta20260728JSON + `}}`
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/mcp", strings.NewReader(listenReqBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	httpReq.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
	httpReq.Header.Set("Mcp-Method", "subscriptions/listen")

	resp, err := ts.Client().Do(httpReq)
	if err != nil {
		t.Fatalf("POST /mcp subscriptions/listen: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, string(body))
	}

	frames := readSSEJSONFrames(resp.Body)

	// Frame 1 MUST be notifications/subscriptions/acknowledged with subscriptionId == "listen-42".
	ack := waitFrame(t, frames)
	if ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("first frame method = %v, want notifications/subscriptions/acknowledged", ack["method"])
	}
	if subID := extractSubscriptionID(ack); subID != "listen-42" {
		t.Fatalf("ack subscriptionId = %q, want listen-42 (frame=%v)", subID, ack)
	}

	// Trigger resource update on subscribed URI.
	if err := mcpSrv.NotifyResourceUpdated(context.Background(), mcpserver.FormalEventsDefaultURI); err != nil {
		t.Fatalf("NotifyResourceUpdated: %v", err)
	}

	// Frame 2 MUST be notifications/resources/updated tagged with subscriptionId == "listen-42".
	update := waitFrame(t, frames)
	if update["method"] != "notifications/resources/updated" {
		t.Fatalf("second frame method = %v, want notifications/resources/updated", update["method"])
	}
	if subID := extractSubscriptionID(update); subID != "listen-42" {
		t.Fatalf("update subscriptionId = %q, want listen-42 (frame=%v)", subID, update)
	}
	params, _ := update["params"].(map[string]any)
	if params["uri"] != mcpserver.FormalEventsDefaultURI {
		t.Fatalf("update uri = %v, want %s", params["uri"], mcpserver.FormalEventsDefaultURI)
	}
}

func TestMCPServer_LegacySubscribeClientFallbackWorks(t *testing.T) {
	t.Parallel()

	if mode := mcpserver.NegotiatedMode("2025-11-25"); mode != mcpserver.SubscriptionModeLegacy {
		t.Fatalf("NegotiatedMode(2025-11-25) = %q, want %q", mode, mcpserver.SubscriptionModeLegacy)
	}

	spy := newAPISpy(nil)
	mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpSrv.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	subCh := make(chan string, 4)
	unsubCh := make(chan string, 4)

	subClient := mcp.NewClient(&mcp.Implementation{Name: "legacy-sub", Version: "1.0"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			subCh <- req.Params.URI
		},
	})
	unsubClient := mcp.NewClient(&mcp.Implementation{Name: "legacy-unsub", Version: "1.0"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			unsubCh <- req.Params.URI
		},
	})

	legacyOpts := &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"}
	subSess, err := subClient.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: ts.Client(),
	}, legacyOpts)
	if err != nil {
		t.Fatalf("legacy subClient Connect: %v", err)
	}
	t.Cleanup(func() { _ = subSess.Close() })

	unsubSess, err := unsubClient.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: ts.Client(),
	}, legacyOpts)
	if err != nil {
		t.Fatalf("legacy unsubClient Connect: %v", err)
	}
	t.Cleanup(func() { _ = unsubSess.Close() })

	if err := subSess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: mcpserver.FormalEventsDefaultURI}); err != nil {
		t.Fatalf("legacy Subscribe: %v", err)
	}

	// Emit an unsubscribed resource first, then the subscribed resource.
	if err := mcpSrv.NotifyResourceUpdated(context.Background(), "erya://events/unsubscribed"); err != nil {
		t.Fatalf("NotifyResourceUpdated(unsubscribed): %v", err)
	}
	if err := mcpSrv.NotifyResourceUpdated(context.Background(), mcpserver.FormalEventsDefaultURI); err != nil {
		t.Fatalf("NotifyResourceUpdated(formal): %v", err)
	}

	select {
	case gotURI := <-subCh:
		if gotURI != mcpserver.FormalEventsDefaultURI {
			t.Fatalf("subscribed client got %q, want %q", gotURI, mcpserver.FormalEventsDefaultURI)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for legacy resource update")
	}

	// Confirm unsubscribed client received nothing (drain via a follow-up ping round-trip to avoid sleep).
	if err := unsubSess.Ping(context.Background(), nil); err != nil {
		t.Fatalf("unsubSess Ping: %v", err)
	}
	select {
	case leaked := <-unsubCh:
		t.Fatalf("unsubscribed client unexpectedly received notification for %q", leaked)
	default:
	}
}

func TestMCPServer_UnauthorizedTokenRejectedBeforeToolDispatch(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	delStore := newDelegationTestStore(t)
	issued := issueTestDelegation(t, delStore, "user:alice", "agent:bot", fixedNow)
	if _, err := delStore.RevokeDelegation(context.Background(), "user:alice", issued.Credential.DelegationID, fixedNow); err != nil {
		t.Fatalf("RevokeDelegation: %v", err)
	}

	spy := newAPISpy(nil)
	mcpSrv, err := mcpserver.New(mcpserver.Options{
		APIHandler: spy,
		AuthMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := strings.TrimSpace(r.Header.Get(server.HeaderDelegationToken))
				if token == "" {
					auth := strings.TrimSpace(r.Header.Get("Authorization"))
					token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
				}
				if token == "" {
					http.Error(w, `{"code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
					return
				}
				if _, verr := delStore.VerifyDelegationToken(r.Context(), token, fixedNow); verr != nil {
					http.Error(w, `{"code":"DELEGATION_REVOKED"}`, http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
			})
		},
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpSrv.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	// 1. Direct HTTP with missing, invalid, and revoked tokens must fail with 401 before tool dispatch.
	cases := []struct {
		name   string
		header http.Header
	}{
		{"missing_credentials", http.Header{}},
		{"invalid_token", http.Header{server.HeaderDelegationToken: []string{"erya_dlg_invalid"}}},
		{"revoked_token", http.Header{server.HeaderDelegationToken: []string{issued.Token}}},
	}
	toolCallBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"catalog_get","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(toolCallBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
		for k, vals := range tc.header {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		mcpSrv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", tc.name, rec.Code)
		}
	}

	// 2. Stdio bridge with revoked token returns JSON-RPC -32001 error and never leaks token.
	bridge := startStdioBridge(t, ts.URL, "--token", issued.Token)
	bridge.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      99,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "catalog_get",
			"arguments": map[string]any{},
			"_meta":     meta20260728(),
		},
	})
	errResp := bridge.next(t)
	errObj, _ := errResp["error"].(map[string]any)
	if errObj == nil || errObj["code"] != float64(-32001) {
		t.Fatalf("expected JSON-RPC -32001 error for revoked token, got %v", errResp)
	}
	if strings.Contains(errObj["message"].(string), issued.Token) {
		t.Fatalf("error message leaked raw delegation token")
	}

	if got := spy.callCount.Load(); got != 0 {
		t.Fatalf("API spy received %d calls for unauthorized requests, want 0", got)
	}
}

// TestMCPServer_Adversarial covers the 5 mechanical adversarial probes:
//   - Probe 1 (Sibling Entrypoints & Background Loops): concurrent_tools_and_subscriptions_race_free
//   - Probe 2 (Shared Container, Key-Space & Quota Collision): single_stdio_concurrent_listen_subscription_id_isolation & pure_tools_zero_subscription_dependency
//   - Probe 3 (Independent Oracles & Lifecycle Survival): independent_rest_spy_and_mid_session_revocation
//   - Probe 4 (Fault-Rollback Purity, In-Flight Cancellation & Context Switch): principal_isolation_cancellation_and_error_passthrough
//   - Probe 5 (Zero-Bypass External Seam & Production Assembly): production_server_wiring_and_hostile_inputs
func TestMCPServer_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("single_stdio_concurrent_listen_subscription_id_isolation", func(t *testing.T) {
		t.Parallel()
		spy := newAPISpy(nil)
		mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", mcpSrv.Handler())
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)

		bridge := startStdioBridge(t, ts.URL, "--identity", "user:alice")

		uriA := "erya://events/space-a"
		uriB := "erya://events/space-b"
		bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      "sub-alpha",
			"method":  "subscriptions/listen",
			"params": map[string]any{
				"notifications": map[string]any{"resourceSubscriptions": []string{uriA}},
				"_meta":         meta20260728(),
			},
		})
		bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      "sub-beta",
			"method":  "subscriptions/listen",
			"params": map[string]any{
				"notifications": map[string]any{"resourceSubscriptions": []string{uriB}},
				"_meta":         meta20260728(),
			},
		})

		acked := map[string]bool{}
		for len(acked) < 2 {
			frame := bridge.next(t)
			if frame["method"] != "notifications/subscriptions/acknowledged" {
				t.Fatalf("expected ack frame, got %v", frame)
			}
			acked[extractSubscriptionID(frame)] = true
		}
		if !acked["sub-alpha"] || !acked["sub-beta"] {
			t.Fatalf("missing expected subscription acks: %v", acked)
		}

		if err := mcpSrv.NotifyResourceUpdated(context.Background(), uriA); err != nil {
			t.Fatalf("NotifyResourceUpdated(uriA): %v", err)
		}
		if err := mcpSrv.NotifyResourceUpdated(context.Background(), uriB); err != nil {
			t.Fatalf("NotifyResourceUpdated(uriB): %v", err)
		}

		seen := map[string]string{}
		for len(seen) < 2 {
			frame := bridge.next(t)
			if frame["method"] != "notifications/resources/updated" {
				t.Fatalf("expected resource updated frame, got %v", frame)
			}
			subID := extractSubscriptionID(frame)
			uri, _ := frame["params"].(map[string]any)["uri"].(string)
			seen[subID] = uri
		}
		if seen["sub-alpha"] != uriA {
			t.Fatalf("sub-alpha received %q, want %q (cross-talk detected)", seen["sub-alpha"], uriA)
		}
		if seen["sub-beta"] != uriB {
			t.Fatalf("sub-beta received %q, want %q (cross-talk detected)", seen["sub-beta"], uriB)
		}
	})

	t.Run("pure_tools_zero_subscription_dependency", func(t *testing.T) {
		t.Parallel()
		spy := newAPISpy(nil)
		mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", mcpSrv.Handler())
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)

		bridge := startStdioBridge(t, ts.URL, "--identity", "user:alice")
		tools := []struct {
			name string
			args map[string]any
			want string
		}{
			{"catalog_get", map[string]any{}, `/api/v1/catalog`},
			{"search_query", map[string]any{"q": "lease", "limit": 5}, `/api/v1/search`},
			{"wiki_validate", map[string]any{"entity_id": "ent:1", "body": map[string]any{"markdown": "# hi"}}, `/api/v1/wiki/ent:1/validate`},
			{"process_replay", map[string]any{"entity_id": "proc:1", "body": map[string]any{}}, `/api/v1/processes/proc:1/replay`},
			{"blob_meta", map[string]any{"blob_id": "sha256:abc"}, `/api/v1/blobs/sha256:abc/meta`},
			{"archive_bin_list", map[string]any{}, `/api/v1/archive-bin`},
			{"events_list", map[string]any{"space_prefix": "org", "limit": 10}, `/api/v1/events/poll`},
			{"events_stream", map[string]any{"space_prefix": "org"}, `"channel":"formal_cognitive_events"`},
		}
		for i, tc := range tools {
			bridge.send(t, map[string]any{
				"jsonrpc": "2.0",
				"id":      i + 1,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      tc.name,
					"arguments": tc.args,
					"_meta":     meta20260728(),
				},
			})
			resp := bridge.next(t)
			assertToolResultContains(t, resp, tc.want)
		}
		if mcpSrv.Subscriptions().ActiveSubscribers(mcpserver.FormalEventsDefaultURI) != 0 {
			t.Fatalf("pure tools client should have 0 active subscriptions")
		}
	})

	t.Run("concurrent_tools_and_subscriptions_race_free", func(t *testing.T) {
		t.Parallel()
		spy := newAPISpy(nil)
		mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", mcpSrv.Handler())
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)

		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"events_poll","arguments":{"limit":5},"_meta":` + meta20260728JSON + `}}`
				req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
				if reqErr != nil {
					t.Errorf("worker %d NewRequest: %v", idx, reqErr)
					return
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
				req.Header.Set("Mcp-Method", "tools/call")
				req.Header.Set("Mcp-Name", "events_poll")
				resp, doErr := ts.Client().Do(req)
				if doErr != nil {
					t.Errorf("worker %d Do: %v", idx, doErr)
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("worker %d status = %d, want 200", idx, resp.StatusCode)
				}
				_ = mcpSrv.NotifyResourceUpdated(context.Background(), mcpserver.FormalEventsDefaultURI)
			}(i)
		}
		wg.Wait()
		if got := spy.callCount.Load(); got != 6 {
			t.Fatalf("expected 6 concurrent API dispatches, got %d", got)
		}
	})

	t.Run("independent_rest_spy_and_mid_session_revocation", func(t *testing.T) {
		t.Parallel()
		fixedNow := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
		delStore := newDelegationTestStore(t)
		issued := issueTestDelegation(t, delStore, "user:alice", "agent:revokable", fixedNow)

		spy := newAPISpy(nil)
		mcpSrv, err := mcpserver.New(mcpserver.Options{
			APIHandler: spy,
			AuthMiddleware: func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					token := strings.TrimSpace(r.Header.Get(server.HeaderDelegationToken))
					cred, verr := delStore.VerifyDelegationToken(r.Context(), token, fixedNow)
					if verr != nil {
						http.Error(w, `{"code":"DELEGATION_REVOKED"}`, http.StatusUnauthorized)
						return
					}
					clone := r.Clone(r.Context())
					clone.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalAgent))
					clone.Header.Set(server.HeaderIdentityID, cred.AgentID)
					clone.Header.Set(server.HeaderOnBehalfOf, cred.OwnerUserID)
					next.ServeHTTP(w, clone)
				})
			},
		})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"catalog_get","arguments":{},"_meta":` + meta20260728JSON + `}}`
		sendCall := func() int {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
			req.Header.Set("Mcp-Method", "tools/call")
			req.Header.Set("Mcp-Name", "catalog_get")
			req.Header.Set(server.HeaderDelegationToken, issued.Token)
			mcpSrv.Handler().ServeHTTP(rec, req)
			return rec.Code
		}
		if code := sendCall(); code != http.StatusOK {
			t.Fatalf("before revocation status = %d, want 200", code)
		}
		if spy.callCount.Load() != 1 {
			t.Fatalf("spy calls before revocation = %d, want 1", spy.callCount.Load())
		}
		if _, err := delStore.RevokeDelegation(context.Background(), "user:alice", issued.Credential.DelegationID, fixedNow); err != nil {
			t.Fatalf("RevokeDelegation: %v", err)
		}
		if code := sendCall(); code != http.StatusUnauthorized {
			t.Fatalf("after revocation status = %d, want 401", code)
		}
		if spy.callCount.Load() != 1 {
			t.Fatalf("spy calls after revocation = %d, want still 1", spy.callCount.Load())
		}
	})

	t.Run("principal_isolation_cancellation_and_error_passthrough", func(t *testing.T) {
		t.Parallel()
		spy := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "conflict") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"CONFLICT","message":"stale revision"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"caller": r.Header.Get(server.HeaderIdentityID),
				"path":   r.URL.EscapedPath(),
			})
		})
		mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		mux := http.NewServeMux()
		mux.Handle("/mcp", mcpSrv.Handler())
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)

		// Switch principal between consecutive requests: zero identity bleed.
		for _, id := range []string{"user:alice", "user:bob"} {
			rec := httptest.NewRecorder()
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"catalog_get","arguments":{},"_meta":` + meta20260728JSON + `}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
			req.Header.Set("Mcp-Method", "tools/call")
			req.Header.Set("Mcp-Name", "catalog_get")
			req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
			req.Header.Set(server.HeaderIdentityID, id)
			mcpSrv.Handler().ServeHTTP(rec, req)
			if !strings.Contains(rec.Body.String(), `\"caller\":\"`+id+`\"`) {
				t.Fatalf("principal switch failed for %s: body=%s", id, rec.Body.String())
			}
		}

		// Upstream 409 Conflict surfaces as IsError:true preserving exact error code.
		rec := httptest.NewRecorder()
		conflictBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wiki_put","arguments":{"entity_id":"conflict","body":{}},"_meta":` + meta20260728JSON + `}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(conflictBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "wiki_put")
		mcpSrv.Handler().ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), `"isError":true`) || !strings.Contains(rec.Body.String(), `CONFLICT`) {
			t.Fatalf("expected IsError with CONFLICT, got %s", rec.Body.String())
		}

		// In-flight notifications/cancelled over stdio cancels subscription cleanly.
		bridge := startStdioBridge(t, ts.URL, "--identity", "user:alice")
		bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      "cancel-me",
			"method":  "subscriptions/listen",
			"params": map[string]any{
				"notifications": map[string]any{"resourceSubscriptions": []string{"erya://events/cancel-test"}},
				"_meta":         meta20260728(),
			},
		})
		ack := bridge.next(t)
		if extractSubscriptionID(ack) != "cancel-me" {
			t.Fatalf("expected ack for cancel-me, got %v", ack)
		}
		bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/cancelled",
			"params":  map[string]any{"requestId": "cancel-me", "reason": "done"},
		})
		// Follow-up tool call on same stdio channel still succeeds cleanly.
		bridge.send(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      "after-cancel",
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "catalog_get",
				"arguments": map[string]any{},
				"_meta":     meta20260728(),
			},
		})
		after := bridge.next(t)
		assertToolResultContains(t, after, `"caller":"user:alice"`)
	})

	t.Run("production_server_wiring_and_hostile_inputs", func(t *testing.T) {
		t.Parallel()
		fixedNow := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
		delStore := newDelegationTestStore(t)
		issued := issueTestDelegation(t, delStore, "user:alice", "agent:prod", fixedNow)

		// Real production server.NewServer wiring to verify /mcp auth & SPA guard before actor calls.
		srv, err := server.NewServer(noopActorInvoker{}, server.Options{
			DelegationStore: delStore,
			Now:             func() time.Time { return fixedNow },
		})
		if err != nil {
			t.Fatalf("server.NewServer: %v", err)
		}
		t.Cleanup(srv.Close)

		// Unauthenticated POST /mcp must return 401 JSON (never SPA index.html).
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated POST /mcp status = %d, want 401", rec.Code)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
			t.Fatalf("SPA fallback intercepted /mcp: %s", rec.Body.String())
		}

		// Valid delegation-only token passes /mcp auth and lists all registered tools.
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"_meta":`+meta20260728JSON+`}}`))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Accept", "application/json, text/event-stream")
		req2.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
		req2.Header.Set("Mcp-Method", "tools/list")
		req2.Header.Set(server.HeaderDelegationToken, issued.Token)
		srv.Handler().ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("authenticated tools/list status = %d, want 200; body=%s", rec2.Code, rec2.Body.String())
		}
		for _, expectedTool := range []string{"wiki_validate", "process_replay", "process_diff_upgrade", "events_list", "events_poll", "events_stream", "search_query", "eval_run", "blob_meta"} {
			if !strings.Contains(rec2.Body.String(), expectedTool) {
				t.Errorf("tools/list missing expected tool %q", expectedTool)
			}
		}

		// Boundary-hostile UTF-8 / slash entity IDs are safely URL-escaped.
		spy := newAPISpy(nil)
		isolated, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
		if err != nil {
			t.Fatalf("mcpserver.New: %v", err)
		}
		hostileID := "entity:租客/301 #1"
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "wiki_get",
				"arguments": map[string]any{"entity_id": hostileID},
				"_meta":     meta20260728(),
			},
		})
		rec3 := httptest.NewRecorder()
		req3 := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
		req3.Header.Set("Content-Type", "application/json")
		req3.Header.Set("Accept", "application/json, text/event-stream")
		req3.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
		req3.Header.Set("Mcp-Method", "tools/call")
		req3.Header.Set("Mcp-Name", "wiki_get")
		isolated.Handler().ServeHTTP(rec3, req3)
		calls := spy.snapshot()
		wantEscaped := "/api/v1/wiki/" + url.PathEscape(hostileID)
		if len(calls) != 1 || calls[0].Path != wantEscaped {
			t.Fatalf("hostile entity ID escaped path = %+v, want %q", calls, wantEscaped)
		}
	})
}

func assertToolResultContains(t *testing.T, rpcResp map[string]any, substrings ...string) {
	t.Helper()
	raw, _ := json.Marshal(rpcResp)
	text := string(raw)
	if rpcResp["error"] != nil {
		t.Fatalf("unexpected JSON-RPC error: %s", text)
	}
	for _, sub := range substrings {
		// Check both unescaped (JSON-in-JSON text content) and raw forms.
		if !strings.Contains(text, sub) && !strings.Contains(text, strings.ReplaceAll(sub, `"`, `\"`)) {
			t.Fatalf("response %s missing expected substring %q", text, sub)
		}
	}
}

func readSSEJSONFrames(r io.Reader) <-chan map[string]any {
	ch := make(chan map[string]any, 16)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 4<<20)
		var buf bytes.Buffer
		flush := func() {
			if buf.Len() == 0 {
				return
			}
			var msg map[string]any
			if json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &msg) == nil {
				ch <- msg
			}
			buf.Reset()
		}
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, "data:") {
				chunk := strings.TrimPrefix(line, "data:")
				chunk = strings.TrimPrefix(chunk, " ")
				buf.WriteString(chunk)
			}
		}
		flush()
	}()
	return ch
}

func waitFrame(t *testing.T, ch <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case frame, ok := <-ch:
		if !ok {
			t.Fatalf("SSE stream closed before expected frame arrived")
		}
		return frame
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for SSE frame")
		return nil
	}
}

func extractSubscriptionID(frame map[string]any) string {
	params, _ := frame["params"].(map[string]any)
	meta, _ := params["_meta"].(map[string]any)
	if meta == nil {
		return ""
	}
	if v, ok := meta[mcpserver.MetaKeySubscriptionID].(string); ok {
		return v
	}
	return ""
}
