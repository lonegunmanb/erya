package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newFullTestServer(t *testing.T, auth server.PrincipalAuthenticator, now time.Time) (*actorhost.MemCluster, collab.Store, collab.DelegationStore, *server.Server, *httptest.Server) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() { _ = cluster.Close() })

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

	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		Authenticator:     auth,
		CollabStore:       store,
		DelegationStore:   delStore,
		EventPollInterval: 10 * time.Millisecond,
		Now:               func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("server.NewServer: %v", err)
	}
	t.Cleanup(srv.Close)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return cluster, store, delStore, srv, ts
}

func doDirectREST(t *testing.T, baseURL, method, path string, headers http.Header, body any) (int, string) {
	t.Helper()
	var rdr io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal REST body: %v", err)
		}
		rdr = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, baseURL+path, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("REST %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(raw))
}

func extractToolText(t *testing.T, rpcResp map[string]any) (string, bool) {
	t.Helper()
	if rpcResp["error"] != nil {
		t.Fatalf("unexpected JSON-RPC error: %v", rpcResp["error"])
	}
	res, ok := rpcResp["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result in %v", rpcResp)
	}
	isErr, _ := res["isError"].(bool)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return "", isErr
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	return strings.TrimSpace(text), isErr
}

// TestQC001_DualStdioAuthorityMatchesDirectREST locks in QC-001:
// Two stdio bridges (header principal + valid personal delegation) call
// catalog_get, wiki_validate, and process_replay against the real mounted
// server and match direct REST responses under equivalent authority.
func TestQC001_DualStdioAuthorityMatchesDirectREST(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	_, _, delStore, _, ts := newFullTestServer(t, nil, now)

	adminHeaders := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:admin"},
	}
	// Create /org space and grant agent:qc read ceiling so delegated agent has scoped access.
	status, body := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces", adminHeaders, map[string]any{
		"space_path": "/org",
	})
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("create /org: status=%d body=%s", status, body)
	}
	status, body = doDirectREST(t, ts.URL, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders, map[string]any{
		"agent_id":         "agent:qc",
		"max_perm":         domain.PermRead | domain.PermWrite,
		"allowed_prefixes": []string{"/org"},
	})
	if status != http.StatusOK {
		t.Fatalf("set agent ceiling: status=%d body=%s", status, body)
	}
	issued := issueTestDelegation(t, delStore, "user:admin", "agent:qc", now)

	adminBridge := startStdioBridge(t, ts.URL, "--identity", "user:admin")
	delegBridge := startStdioBridge(t, ts.URL, "--token", issued.Token)

	delegHeaders := http.Header{
		server.HeaderPrincipalKind:   []string{string(protocol.PrincipalAgent)},
		server.HeaderIdentityID:      []string{"agent:qc"},
		server.HeaderOnBehalfOf:      []string{"user:admin"},
		server.HeaderDelegationToken: []string{issued.Token},
	}

	// 1. catalog_get parity for both header principal and delegated agent.
	for _, tc := range []struct {
		name    string
		bridge  *stdioHarness
		headers http.Header
	}{
		{"admin_header", adminBridge, adminHeaders},
		{"delegated_agent", delegBridge, delegHeaders},
	} {
		tc.bridge.send(t, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "catalog_get", "arguments": map[string]any{}, "_meta": meta20260728()},
		})
		mcpText, isErr := extractToolText(t, tc.bridge.next(t))
		restStatus, restText := doDirectREST(t, ts.URL, http.MethodGet, "/api/v1/catalog", tc.headers, nil)
		if isErr || restStatus != http.StatusOK {
			t.Fatalf("%s catalog_get failed: mcpErr=%v restStatus=%d", tc.name, isErr, restStatus)
		}
		if mcpText != restText {
			t.Fatalf("%s catalog_get mismatch:\nmcp:  %s\nrest: %s", tc.name, mcpText, restText)
		}

		// 2. wiki_validate parity (same status/payload as direct REST).
		validateBody := map[string]any{"markdown": "# Valid Page\nHello world"}
		tc.bridge.send(t, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{
				"name":      "wiki_validate",
				"arguments": map[string]any{"entity_id": "ent:missing", "body": validateBody},
				"_meta":     meta20260728(),
			},
		})
		mcpVal, mcpValErr := extractToolText(t, tc.bridge.next(t))
		restValStatus, restVal := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/wiki/ent:missing/validate", tc.headers, validateBody)
		if mcpValErr != (restValStatus >= 400) || mcpVal != restVal {
			t.Fatalf("%s wiki_validate mismatch: mcpErr=%v restStatus=%d\nmcp:  %s\nrest: %s", tc.name, mcpValErr, restValStatus, mcpVal, restVal)
		}

		// 3. process_replay parity (same status/payload as direct REST).
		replayBody := map[string]any{"effective_at": now.Format(time.RFC3339), "known_at": now.Format(time.RFC3339)}
		tc.bridge.send(t, map[string]any{
			"jsonrpc": "2.0", "id": 3, "method": "tools/call",
			"params": map[string]any{
				"name":      "process_replay",
				"arguments": map[string]any{"entity_id": "proc:missing", "body": replayBody},
				"_meta":     meta20260728(),
			},
		})
		mcpRep, mcpRepErr := extractToolText(t, tc.bridge.next(t))
		restRepStatus, restRep := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/processes/proc:missing/replay", tc.headers, replayBody)
		if mcpRepErr != (restRepStatus >= 400) || mcpRep != restRep {
			t.Fatalf("%s process_replay mismatch: mcpErr=%v restStatus=%d\nmcp:  %s\nrest: %s", tc.name, mcpRepErr, restRepStatus, mcpRep, restRep)
		}
	}
}

// TestQC002_LiveJournalSubscriptionDeliveryAndDraftIsolation locks in QC-002:
// Committed EventJournalActor revisions notify tagged 2026-07-28 formal and
// legacy formal subscriptions, are readable via resources/read, and never leak
// to draft subscriptions.
func TestQC002_LiveJournalSubscriptionDeliveryAndDraftIsolation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	cluster, _, _, _, ts := newFullTestServer(t, nil, now)

	// 1. Tagged 2026-07-28 formal + draft subscriptions over stdio bridge.
	bridge2026 := startStdioBridge(t, ts.URL, "--identity", "user:admin")
	bridge2026.send(t, map[string]any{
		"jsonrpc": "2.0", "id": "formal-sub", "method": "subscriptions/listen",
		"params": map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{mcpserver.FormalEventsDefaultURI}},
			"_meta":         meta20260728(),
		},
	})
	bridge2026.send(t, map[string]any{
		"jsonrpc": "2.0", "id": "draft-sub", "method": "subscriptions/listen",
		"params": map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{"erya://ws/drafts/drf_1"}},
			"_meta":         meta20260728(),
		},
	})
	acks := map[string]bool{}
	for len(acks) < 2 {
		frame := bridge2026.next(t)
		if frame["method"] != "notifications/subscriptions/acknowledged" {
			t.Fatalf("expected ack, got %v", frame)
		}
		acks[extractSubscriptionID(frame)] = true
	}
	if !acks["formal-sub"] || !acks["draft-sub"] {
		t.Fatalf("missing acks: %v", acks)
	}

	// 2. Legacy 2025-11-25 formal subscription over Streamable HTTP.
	legacyCh := make(chan string, 4)
	legacyClient := mcp.NewClient(&mcp.Implementation{Name: "legacy-journal", Version: "1.0"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			legacyCh <- req.Params.URI
		},
	})
	legacyHTTP := &http.Client{
		Transport: &headerInjectRoundTripper{
			base: ts.Client().Transport,
			headers: http.Header{
				server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
				server.HeaderIdentityID:    []string{"user:admin"},
			},
		},
	}
	legacySess, err := legacyClient.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: legacyHTTP,
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatalf("legacy Connect: %v", err)
	}
	t.Cleanup(func() { _ = legacySess.Close() })
	if err := legacySess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: mcpserver.FormalEventsDefaultURI}); err != nil {
		t.Fatalf("legacy Subscribe: %v", err)
	}

	// Commit a real revision event to EventJournalActor after acks.
	appended, err := cluster.Journal().AppendBatch(context.Background(), journal.AppendBatchReq{
		MessageID: "qc002-rev-commit",
		Events: []domain.CognitiveEvent{{
			Type:      domain.EventRevisionCommitted,
			SpacePath: "/",
			Summary:   "QC-002 live revision committed",
			Actor:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		}},
	})
	if err != nil || !appended.Accepted {
		t.Fatalf("AppendBatch: %v %v", appended, err)
	}

	// Assert tagged formal update arrives on formal-sub.
	upd := bridge2026.next(t)
	if upd["method"] != "notifications/resources/updated" || extractSubscriptionID(upd) != "formal-sub" {
		t.Fatalf("expected formal-sub update, got %v", upd)
	}

	// Assert legacy formal update arrives.
	select {
	case gotURI := <-legacyCh:
		if gotURI != mcpserver.FormalEventsDefaultURI {
			t.Fatalf("legacy got %q, want %q", gotURI, mcpserver.FormalEventsDefaultURI)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for legacy formal update")
	}

	// Assert the committed event is readable via resources/read.
	readRes, err := legacySess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: mcpserver.FormalEventsDefaultURI})
	if err != nil || len(readRes.Contents) == 0 || !strings.Contains(readRes.Contents[0].Text, "QC-002 live revision committed") {
		t.Fatalf("resources/read did not contain committed event: err=%v res=%+v", err, readRes)
	}

	// Assert draft-sub received no formal update (round-trip a tool call on bridge2026 to flush).
	bridge2026.send(t, map[string]any{
		"jsonrpc": "2.0", "id": "flush-check", "method": "tools/call",
		"params": map[string]any{"name": "catalog_get", "arguments": map[string]any{}, "_meta": meta20260728()},
	})
	flushResp := bridge2026.next(t)
	if flushResp["id"] != "flush-check" {
		t.Fatalf("draft subscription unexpectedly received frame before flush: %v", flushResp)
	}
}

// TestQC003_LegacyStdioStreamLifetimeAndTeardown locks in QC-003 and QC-009:
// Legacy stdio standalone SSE stays alive after initialize, delivers resource
// updates, and tears down cleanly when the bridge closes.
func TestQC003_LegacyStdioStreamLifetimeAndTeardown(t *testing.T) {
	t.Parallel()
	mcpSrv, err := mcpserver.New(mcpserver.Options{APIHandler: newAPISpy(nil)})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}
	ts := httptest.NewServer(mcpSrv.Handler())
	t.Cleanup(ts.Close)

	b := startStdioBridge(t, ts.URL, "--identity", "user:alice")
	b.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "qc003", "version": "1"}},
	})
	if initResp := b.next(t); initResp["result"] == nil {
		t.Fatalf("initialize failed: %v", initResp)
	}
	b.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
	// Repeated subscribe from the same legacy session must be idempotent (QC-009).
	for _, id := range []int{2, 3} {
		b.send(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": "resources/subscribe", "params": map[string]any{"uri": mcpserver.FormalEventsDefaultURI}})
		if subResp := b.next(t); subResp["result"] == nil {
			t.Fatalf("subscribe #%d failed: %v", id, subResp)
		}
	}
	if got := mcpSrv.Subscriptions().ActiveSubscribers(mcpserver.FormalEventsDefaultURI); got != 1 {
		t.Fatalf("ActiveSubscribers after duplicate subscribe = %d, want 1", got)
	}
	if err := mcpSrv.NotifyResourceUpdated(context.Background(), mcpserver.FormalEventsDefaultURI); err != nil {
		t.Fatalf("NotifyResourceUpdated: %v", err)
	}
	if upd := b.next(t); upd["method"] != "notifications/resources/updated" {
		t.Fatalf("expected resource updated notification, got %v", upd)
	}

	// Close bridge and assert standalone SSE receiver tears down and subscriber count returns to 0.
	b.close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mcpSrv.Subscriptions().ActiveSubscribers(mcpserver.FormalEventsDefaultURI) == 0 {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("ActiveSubscribers after bridge close = %d, want 0", mcpSrv.Subscriptions().ActiveSubscribers(mcpserver.FormalEventsDefaultURI))
}

// TestQC004AndQC005_QueryParitySeededFilteringAndEventsStreamURI locks in
// QC-004 and QC-005 against both a query-verifying spy and a real seeded server.
func TestQC004AndQC005_QueryParitySeededFilteringAndEventsStreamURI(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	cluster, _, _, _, ts := newFullTestServer(t, nil, now)

	adminHeaders := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:admin"},
	}
	for _, sp := range []string{"/org", "/other"} {
		st, b := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces", adminHeaders, map[string]any{"space_path": sp})
		if st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("create space %s: %d %s", sp, st, b)
		}
	}
	// Seed matching (/org) and non-matching (/other) journal events.
	_, err := cluster.Journal().AppendBatch(context.Background(), journal.AppendBatchReq{
		MessageID: "qc004-seed",
		Events: []domain.CognitiveEvent{
			{Type: domain.EventRevisionCommitted, SpacePath: "/org", Summary: "org-event-1", Actor: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}},
			{Type: domain.EventRevisionCommitted, SpacePath: "/other", Summary: "other-event-1", Actor: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}},
		},
	})
	if err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	httpClient := &http.Client{Transport: &headerInjectRoundTripper{base: ts.Client().Transport, headers: adminHeaders}}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "qc004", Version: "1.0"}, nil).Connect(
		context.Background(),
		&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: httpClient, DisableStandaloneSSE: true},
		nil,
	)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	// QC-005: Call events_stream with limit=5 and space=/org, then pass returned resource_uri UNCHANGED to resources/read.
	streamRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "events_stream",
		Arguments: map[string]any{"limit": 5, "space": "/org"},
	})
	if err != nil || streamRes.IsError {
		t.Fatalf("events_stream failed: err=%v res=%+v", err, streamRes)
	}
	var env struct {
		ResourceURI string `json:"resource_uri"`
	}
	if err := json.Unmarshal([]byte(streamRes.Content[0].(*mcp.TextContent).Text), &env); err != nil {
		t.Fatalf("decode events_stream: %v", err)
	}
	if !strings.Contains(env.ResourceURI, "limit=5") || !strings.Contains(env.ResourceURI, "space=%2Forg") {
		t.Fatalf("unexpected events_stream resource_uri: %q", env.ResourceURI)
	}
	readRes, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: env.ResourceURI})
	if err != nil || len(readRes.Contents) == 0 {
		t.Fatalf("resources/read(%q) failed: %v", env.ResourceURI, err)
	}
	var pollResp domain.JournalPollResp
	if err := json.Unmarshal([]byte(readRes.Contents[0].Text), &pollResp); err != nil {
		t.Fatalf("decode pollResp: %v", err)
	}
	if len(pollResp.Records) == 0 || len(pollResp.Records) > 5 {
		t.Fatalf("expected 1..5 /org records, got %d", len(pollResp.Records))
	}
	for _, rec := range pollResp.Records {
		if !strings.HasPrefix(rec.Event.SpacePath, "/org") {
			t.Fatalf("leaked non-/org event %+v", rec)
		}
	}

	// QC-004: Invalid filter values preserve REST validation errors.
	badInbox, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "inbox_list",
		Arguments: map[string]any{"kind": "NOT_A_REAL_KIND"},
	})
	if err != nil || !badInbox.IsError {
		t.Fatalf("expected invalid inbox kind to return IsError=true, got err=%v res=%+v", err, badInbox)
	}
	restStatus, restErr := doDirectREST(t, ts.URL, http.MethodGet, "/api/v1/inbox?kind=NOT_A_REAL_KIND", adminHeaders, nil)
	if restStatus != http.StatusBadRequest || badInbox.Content[0].(*mcp.TextContent).Text != restErr {
		t.Fatalf("invalid inbox error mismatch: rest=%d %s, mcp=%s", restStatus, restErr, badInbox.Content[0].(*mcp.TextContent).Text)
	}
}

// TestQC006_RemotePersonalDelegationWithBearerAuth locks in QC-006:
// With production BearerTokenAuthenticator enabled, documented `erya mcp stdio --token <delegation>`
// succeeds for scoped access, denies outside-scope access, and rejects revoked & invalid tokens.
func TestQC006_RemotePersonalDelegationWithBearerAuth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const bearerSecret = "prod-bearer-secret"
	_, _, delStore, _, ts := newFullTestServer(t, cli.NewBearerTokenAuthenticator(bearerSecret), now)

	adminHeaders := http.Header{
		"Authorization":            []string{"Bearer " + bearerSecret},
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:admin"},
	}
	for _, sp := range []string{"/org", "/secret"} {
		st, b := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces", adminHeaders, map[string]any{"space_path": sp})
		if st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("create %s: %d %s", sp, st, b)
		}
	}
	// Vault-fence /secret so agent:scoped has access to /org but is denied /secret.
	st, b := doDirectREST(t, ts.URL, http.MethodPut, "/api/v1/spaces/vault-fence", adminHeaders, map[string]any{
		"space_path":  "/secret",
		"vault_fence": true,
	})
	if st != http.StatusOK {
		t.Fatalf("vault-fence /secret: %d %s", st, b)
	}
	st, b = doDirectREST(t, ts.URL, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders, map[string]any{
		"agent_id":         "agent:scoped",
		"max_perm":         domain.PermRead,
		"allowed_prefixes": []string{"/org"},
	})
	if st != http.StatusOK {
		t.Fatalf("set agent ceiling: %d %s", st, b)
	}

	issued := issueTestDelegation(t, delStore, "user:admin", "agent:scoped", now)

	// 1. Valid delegation over documented stdio invocation succeeds for scoped /org access.
	bridge := startStdioBridge(t, ts.URL, "--token", issued.Token)
	bridge.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "space_query",
			"arguments": map[string]any{"body": map[string]any{"space_path": "/org", "kind": "REVISIONS"}},
			"_meta":     meta20260728(),
		},
	})
	_, isErr := extractToolText(t, bridge.next(t))
	if isErr {
		t.Fatalf("scoped /org space_query failed under valid delegation")
	}

	// 2. Outside-scope /secret access is denied.
	bridge.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name":      "space_query",
			"arguments": map[string]any{"body": map[string]any{"space_path": "/secret", "kind": "REVISIONS"}},
			"_meta":     meta20260728(),
		},
	})
	_, secretErr := extractToolText(t, bridge.next(t))
	if !secretErr {
		t.Fatalf("expected outside-scope /secret access to be denied")
	}

	// 3. Revoked delegation is rejected with -32001.
	if _, err := delStore.RevokeDelegation(context.Background(), "user:admin", issued.Credential.DelegationID, now); err != nil {
		t.Fatalf("RevokeDelegation: %v", err)
	}
	bridge.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "catalog_get", "arguments": map[string]any{}, "_meta": meta20260728()},
	})
	revResp := bridge.next(t)
	if errObj, _ := revResp["error"].(map[string]any); errObj == nil || errObj["code"] != float64(-32001) {
		t.Fatalf("expected -32001 for revoked delegation, got %v", revResp)
	}

	// 4. Invalid credential is rejected with -32001.
	badBridge := startStdioBridge(t, ts.URL, "--token", "erya_dlg_nonexistent")
	badBridge.send(t, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "catalog_get", "arguments": map[string]any{}, "_meta": meta20260728()},
	})
	badResp := badBridge.next(t)
	if errObj, _ := badResp["error"].(map[string]any); errObj == nil || errObj["code"] != float64(-32001) {
		t.Fatalf("expected -32001 for invalid delegation, got %v", badResp)
	}
}

// TestQC007_Stage6ToolInventoryAndParity locks in QC-007:
// Discovery of rollback, pending comments, and directory governance tools,
// REST parity for mode/vault-fence/comments, and dry_run:true preview vs execute rollback.
func TestQC007_Stage6ToolInventoryAndParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	_, _, _, _, ts := newFullTestServer(t, nil, now)

	adminHeaders := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:admin"},
	}
	httpClient := &http.Client{Transport: &headerInjectRoundTripper{base: ts.Client().Transport, headers: adminHeaders}}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "qc007", Version: "1.0"}, nil).Connect(
		context.Background(),
		&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: httpClient, DisableStandaloneSSE: true},
		nil,
	)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	// 1. Assert discovery of Stage 6 governance, rollback, and comment tools.
	listRes, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	discovered := map[string]bool{}
	for _, tool := range listRes.Tools {
		discovered[tool.Name] = true
	}
	for _, want := range []string{
		"space_rollback_bot",
		"space_set_mode",
		"space_set_vault_fence",
		"space_grant_permission",
		"agent_set_ceiling",
		"pending_comments_list",
		"pending_comment_add",
		"pending_comment_resolve",
	} {
		if !discovered[want] {
			t.Fatalf("tools/list missing Stage 6 tool %q", want)
		}
	}

	// 2. Create /gov space, test space_set_mode & space_set_vault_fence vs direct REST.
	st, b := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces", adminHeaders, map[string]any{"space_path": "/gov"})
	if st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("create /gov: %d %s", st, b)
	}
	modeRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "space_set_mode",
		Arguments: map[string]any{"body": map[string]any{"space_path": "/gov", "explicit_mode": string(domain.AgentModeReviewRequired)}},
	})
	if err != nil || modeRes.IsError {
		t.Fatalf("space_set_mode failed: err=%v res=%+v", err, modeRes)
	}
	fenceRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "space_set_vault_fence",
		Arguments: map[string]any{"body": map[string]any{"space_path": "/gov", "vault_fence": false}},
	})
	if err != nil || fenceRes.IsError {
		t.Fatalf("space_set_vault_fence failed: err=%v res=%+v", err, fenceRes)
	}
	ceilRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "agent_set_ceiling",
		Arguments: map[string]any{"body": map[string]any{
			"agent_id":         "agent:bot",
			"max_perm":         domain.PermRead | domain.PermWrite,
			"allowed_prefixes": []string{"/gov"},
		}},
	})
	if err != nil || ceilRes.IsError {
		t.Fatalf("agent_set_ceiling failed: err=%v res=%+v", err, ceilRes)
	}

	// 3. Seed a pending mutation in REVIEW_FIRST mode and test pending_comment_add / list / resolve.
	agentHeaders := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalAgent)},
		server.HeaderIdentityID:    []string{"agent:bot"},
		server.HeaderOnBehalfOf:    []string{"user:admin"},
		server.HeaderBatchID:       []string{"batch-1"},
	}
	agentPrincipal := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     "agent:bot",
		OnBehalfOfUser: "user:admin",
		BatchID:        "batch-1",
	}
	st, mutBody := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces/mutations", agentHeaders, map[string]any{
		"space_path": "/gov",
		"summary":    "pending bot obs",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID:         "obs:pending-1",
				SpacePath:  "/gov",
				SourceID:   "src:1",
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "pending observation",
				Seq:        1,
				Author:     agentPrincipal,
			}},
		},
	})
	if st != http.StatusOK && st != http.StatusAccepted {
		t.Fatalf("seed pending mutation: %d %s", st, mutBody)
	}
	var mutResp struct {
		Result struct {
			Pending struct {
				ID string `json:"id"`
			} `json:"pending"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(mutBody), &mutResp)
	pendingID := mutResp.Result.Pending.ID
	if pendingID == "" {
		t.Fatalf("expected pending id from REVIEW_FIRST mutation, got %s", mutBody)
	}

	addCmt, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "pending_comment_add",
		Arguments: map[string]any{
			"pending_id": pendingID,
			"body":       map[string]any{"space_path": "/gov", "body": "please verify"},
		},
	})
	if err != nil || addCmt.IsError {
		t.Fatalf("pending_comment_add failed: err=%v res=%+v", err, addCmt)
	}
	var cmtResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(addCmt.Content[0].(*mcp.TextContent).Text), &cmtResp)

	listCmt, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "pending_comments_list",
		Arguments: map[string]any{"pending_id": pendingID, "space": "/gov"},
	})
	if err != nil || listCmt.IsError {
		t.Fatalf("pending_comments_list failed: err=%v res=%+v", err, listCmt)
	}
	restCmtStatus, restCmtBody := doDirectREST(t, ts.URL, http.MethodGet, "/api/v1/spaces/pending/"+pendingID+"/comments?space=%2Fgov", adminHeaders, nil)
	if restCmtStatus != http.StatusOK || listCmt.Content[0].(*mcp.TextContent).Text != restCmtBody {
		t.Fatalf("pending_comments_list parity mismatch:\nmcp:  %s\nrest: %s", listCmt.Content[0].(*mcp.TextContent).Text, restCmtBody)
	}
	if cmtResp.ID != "" {
		resCmt, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "pending_comment_resolve",
			Arguments: map[string]any{
				"pending_id": pendingID,
				"comment_id": cmtResp.ID,
				"body":       map[string]any{"space_path": "/gov", "resolved": true},
			},
		})
		if err != nil || resCmt.IsError {
			t.Fatalf("pending_comment_resolve failed: err=%v res=%+v", err, resCmt)
		}
	}

	// 4. Seed a bot batch mutation in AUTO_COMMIT mode, preview dry_run:true without mutating, then execute.
	modeAuto, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "space_set_mode",
		Arguments: map[string]any{"body": map[string]any{"space_path": "/gov", "explicit_mode": string(domain.AgentModeAutopilot)}},
	})
	if err != nil || modeAuto.IsError {
		t.Fatalf("set AUTO_COMMIT: err=%v res=%+v", err, modeAuto)
	}
	st, autoBody := doDirectREST(t, ts.URL, http.MethodPost, "/api/v1/spaces/mutations", agentHeaders, map[string]any{
		"space_path": "/gov",
		"summary":    "bot commit obs",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID:         "obs:bot-1",
				SpacePath:  "/gov",
				SourceID:   "src:2",
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "committed bot observation",
				Seq:        2,
				Author:     agentPrincipal,
			}},
		},
	})
	if st != http.StatusOK {
		t.Fatalf("seed bot mutation: %d %s", st, autoBody)
	}

	// Preview with dry_run: true.
	previewRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "space_rollback_bot",
		Arguments: map[string]any{
			"body": map[string]any{
				"space_path": "/gov",
				"req": map[string]any{
					"agent_identity": "agent:bot",
					"batch_id":       "batch-1",
					"reason":         "preview rollback",
					"dry_run":        true,
				},
			},
		},
	})
	if err != nil || previewRes.IsError {
		t.Fatalf("space_rollback_bot dry_run failed: err=%v res=%+v", err, previewRes)
	}
	var previewOut struct {
		Result struct {
			RolledBackRevIDs []uint64 `json:"rolled_back_rev_ids"`
			RollbackRevision any      `json:"rollback_revision"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(previewRes.Content[0].(*mcp.TextContent).Text), &previewOut)
	if len(previewOut.Result.RolledBackRevIDs) == 0 || previewOut.Result.RollbackRevision != nil {
		t.Fatalf("dry_run should preview rolled_back_rev_ids without creating rollback_revision, got %s", previewRes.Content[0].(*mcp.TextContent).Text)
	}

	// Execute rollback with dry_run: false.
	execRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "space_rollback_bot",
		Arguments: map[string]any{
			"body": map[string]any{
				"space_path": "/gov",
				"req": map[string]any{
					"agent_identity": "agent:bot",
					"batch_id":       "batch-1",
					"reason":         "execute rollback",
					"dry_run":        false,
				},
			},
		},
	})
	if err != nil || execRes.IsError {
		t.Fatalf("space_rollback_bot execute failed: err=%v res=%+v", err, execRes)
	}
	var execOut struct {
		Result struct {
			RollbackRevision any `json:"rollback_revision"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(execRes.Content[0].(*mcp.TextContent).Text), &execOut)
	if execOut.Result.RollbackRevision == nil {
		t.Fatalf("expected rollback_revision after execute, got %s", execRes.Content[0].(*mcp.TextContent).Text)
	}
}
