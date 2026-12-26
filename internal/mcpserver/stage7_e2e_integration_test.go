//go:build integration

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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

type mcpSubprocess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan map[string]any
	stderr *bytes.Buffer
}

func startMCPSubprocess(t *testing.T, ctx context.Context, binPath, serverURL, agentID, delToken string) *mcpSubprocess {
	t.Helper()
	args := []string{
		"mcp", "stdio",
		"--server", serverURL,
		"--principal-kind", "AGENT",
		"--identity", agentID,
	}
	if delToken != "" {
		args = append(args, "--delegation-token", delToken)
	}
	cmd := exec.CommandContext(ctx, binPath, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start erya mcp stdio (%s): %v", agentID, err)
	}
	lines := make(chan map[string]any, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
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
	p := &mcpSubprocess{cmd: cmd, stdin: stdin, lines: lines, stderr: &stderr}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return p
}

func (p *mcpSubprocess) send(t *testing.T, msg any) {
	t.Helper()
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal jsonrpc: %v", err)
	}
	if _, err := p.stdin.Write(append(raw, '\n')); err != nil {
		t.Fatalf("write stdin: %v (stderr=%s)", err, p.stderr.String())
	}
}

func (p *mcpSubprocess) readByID(t *testing.T, wantID float64) map[string]any {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case msg, ok := <-p.lines:
			if !ok {
				t.Fatalf("mcp stdio EOF waiting for id=%.0f (stderr=%s)", wantID, p.stderr.String())
			}
			if id, ok := msg["id"].(float64); ok && id == wantID {
				return msg
			}
		case <-timer.C:
			t.Fatalf("timeout waiting for jsonrpc id=%.0f (stderr=%s)", wantID, p.stderr.String())
		}
	}
}

func (p *mcpSubprocess) initialize(t *testing.T) {
	t.Helper()
	p.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "stage7-e2e", "version": "1.0"},
		},
	})
	resp := p.readByID(t, 1)
	if resp["error"] != nil {
		t.Fatalf("initialize error: %+v", resp["error"])
	}
	p.send(t, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
		"params":  map[string]any{},
	})
}

func (p *mcpSubprocess) callTool(t *testing.T, id float64, name string, args map[string]any) (string, bool) {
	t.Helper()
	p.send(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	resp := p.readByID(t, id)
	if errObj, ok := resp["error"]; ok && errObj != nil {
		raw, _ := json.Marshal(errObj)
		return string(raw), true
	}
	res, _ := resp["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	var text strings.Builder
	if content, ok := res["content"].([]any); ok {
		for _, item := range content {
			if m, ok := item.(map[string]any); ok {
				if s, ok := m["text"].(string); ok {
					text.WriteString(s)
				}
			}
		}
	}
	return text.String(), isErr
}

func buildEryaBinary(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "erya")
	buildCmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, "../../cmd/erya")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/erya failed: %v\n%s", err, string(out))
	}
	return binPath
}

func startLiveClusterHTTPServer(t *testing.T, ctx context.Context, bootstrapAdmin string) (string, *actorhost.MemCluster) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "erya-state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(%s): %v", stateDir, err)
	}
	store, err := collab.OpenSQLiteStore(ctx, filepath.Join(stateDir, "collab.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cluster, err := actorhost.NewMemCluster(bootstrapAdmin)
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		CollabStore:      store,
		StateDir:         stateDir,
		BootstrapAdmin:   bootstrapAdmin,
		EphemeralBackend: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, cluster
}

func stampE2EKnowledgeMetadata(
	t *testing.T,
	ctx context.Context,
	cluster *actorhost.MemCluster,
	spacePath, obsID, effectiveRFC3339, knownRFC3339 string,
) uint64 {
	t.Helper()
	effTime, err := time.Parse(time.RFC3339, effectiveRFC3339)
	if err != nil {
		t.Fatalf("parse effective %q: %v", effectiveRFC3339, err)
	}
	knownTime, err := time.Parse(time.RFC3339, knownRFC3339)
	if err != nil {
		t.Fatalf("parse known %q: %v", knownRFC3339, err)
	}
	interval, err := domain.NewDurationInterval(effTime, effTime)
	if err != nil {
		t.Fatalf("NewDurationInterval: %v", err)
	}
	catResp, err := cluster.Catalog().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
		Caller: &protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"},
	})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot: %v", err)
	}
	spaceActor := cluster.Space(spacePath)
	rawResp, err := spaceActor.QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: spacePath,
		Kind:      space.QueryRawState,
	})
	if err != nil || rawResp == nil || rawResp.State == nil {
		t.Fatalf("QuerySpace(RAW_STATE, %s): resp=%+v err=%v", spacePath, rawResp, err)
	}
	rawState := rawResp.State
	obs, ok := rawState.Ledger.Observations[obsID]
	if !ok || obs.Seq == 0 {
		t.Fatalf("observation %s missing from %s ledger", obsID, spacePath)
	}
	ack, err := spaceActor.IngestObservation(ctx, space.IngestObservationReq{
		Observation:       obs,
		Catalog:           &catResp.Catalog,
		EffectiveInterval: &interval,
		KnownAt:           &knownTime,
	})
	if err != nil || ack == nil || !ack.Accepted {
		t.Fatalf("IngestObservation(%s): ack=%+v err=%v", obsID, ack, err)
	}
	for _, claim := range rawState.Ledger.Claims {
		if claim.ObsID != obsID {
			continue
		}
		cAck, err := spaceActor.IngestClaim(ctx, space.IngestClaimReq{
			Claim:             claim,
			Catalog:           &catResp.Catalog,
			EffectiveInterval: &interval,
			KnownAt:           &knownTime,
		})
		if err != nil || cAck == nil || !cAck.Accepted {
			t.Fatalf("IngestClaim(%s): ack=%+v err=%v", claim.ID, cAck, err)
		}
	}
	return rawState.NextSeq - 1
}

func e2eHTTPJSON(t *testing.T, baseURL, method, path string, hdrs http.Header, body any) (int, []byte) {
	t.Helper()
	var r io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, baseURL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, vals := range hdrs {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

// TestStage7_CrossProcess_FullStack_E2E boots a real `erya server` subprocess,
// two real `erya mcp stdio` subprocesses (copilot RW + observer RO), and a real
// WebSocket browser client, verifying the complete Stage 7 collaborative loop:
// create type & process draft -> browser selects transition -> MCP Agent 1 reads
// focus_ref & applies semantic patch -> browser WS receives draft.updated ->
// MCP Agent 2 (RO) sees updated rev & is blocked from writing -> user dual-CAS
// publishes frozen manifest -> CLI resolves canonical & display URIs.
func TestStage7_CrossProcess_FullStack_E2E(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()

	binPath := buildEryaBinary(t)
	baseURL, cluster := startLiveClusterHTTPServer(t, ctx, "user:alice")

	aliceHdr := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:alice"},
	}
	mustREST := func(method, path string, body any) []byte {
		t.Helper()
		code, raw := e2eHTTPJSON(t, baseURL, method, path, aliceHdr, body)
		if code < 200 || code >= 300 {
			t.Fatalf("%s %s failed (%d): %s", method, path, code, raw)
		}
		return raw
	}

	// 1. Seed /leasing space, agent ceilings, and process_def:leasing entity.
	mustREST(http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/leasing"})
	mustREST(http.MethodPut, "/api/v1/spaces/mode", map[string]any{
		"space_path": "/leasing", "explicit_mode": domain.AgentModeAutopilot,
	})
	for _, ag := range []string{"agent:copilot", "agent:observer"} {
		mustREST(http.MethodPut, "/api/v1/agents/ceilings", map[string]any{
			"agent_id":         ag,
			"max_perm":         int(domain.PermRead | domain.PermWrite),
			"allowed_prefixes": []string{"/leasing"},
		})
	}
	// Register typed Stage 7 entities via real CLI `erya entity create`.
	createEntityCLI := func(entityID, kind string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, binPath,
			"--server", baseURL,
			"--principal-kind", "USER",
			"--identity", "user:alice",
			"entity", "create", entityID,
			"--space", "/leasing",
			"--kind", kind,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("CLI entity create %s (%s) failed: %v out=%s", entityID, kind, err, string(out))
		}
		mustREST(http.MethodPut, "/api/v1/entities/"+url.PathEscape(entityID)+"/settings", map[string]any{
			"space_path": "/leasing", "visibility": "PUBLIC", "auto_accept_links": true,
		})
	}
	createEntityCLI("process_def:leasing", "process_definition")
	createEntityCLI("type:Appointment", "type")
	createEntityCLI("type:Viewing", "type")
	createEntityCLI("process:leasing-301", "process_instance")
	createEntityCLI("event:booking-301", "event")
	createEntityCLI("event:viewing-301", "event")

	mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/leasing",
		"summary":    "define process_def, event, room, and eligible_viewing guard",
		"mutation": domain.WriteMutation{
			Terms: []domain.TermDef{
				{Name: "process_def", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "process", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "event", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "type", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "part_of", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instance", EntityKind: "process"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "instance_of", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "effective_at", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instant", EntityKind: "string"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "room", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "code", EntityKind: "string"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "confirmed_room", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "code", EntityKind: "string"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
				{Name: "eligible_viewing", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "event", EntityKind: "event"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/leasing", Version: 1},
			},
			Rules: []domain.RuleDef{{
				ID:            "eligible_viewing",
				MangleClause:  `eligible_viewing(E) :- confirmed_room(E, "301").`,
				HeadPredicate: "eligible_viewing",
				HeadArity:     1,
				Lifecycle:     domain.LifecycleActive,
				OriginSpace:   "/leasing",
				Version:       1,
			}},
		},
	})

	// Publish type definitions before publishing the leasing process definition.
	mustREST(http.MethodPut, "/api/v1/wiki/"+url.PathEscape("type:Appointment"), server.WikiPutReq{
		BaseVersion:     0,
		ContentMarkdown: "[[type_meta:type:Appointment|预约带看]]",
		Summary:         "publish Appointment type",
	})
	mustREST(http.MethodPut, "/api/v1/wiki/"+url.PathEscape("type:Viewing"), server.WikiPutReq{
		BaseVersion:     0,
		ContentMarkdown: "[[type_meta:type:Viewing|现场带看]]",
		Summary:         "publish Viewing type",
	})

	// 2. Alice creates a private draft containing state machine primitives.
	initialMD := strings.Join([]string{
		"# 商铺签约流程",
		"[[process_meta:process_def:leasing|商铺签约]]",
		"[[state:inquiry*initial|待预约]]",
		"[[state:pending_viewing|待带看]]",
		"[[state:viewed*terminal|已带看]]",
		"[[transition:book(inquiry->pending_viewing)@on:type:Appointment|预约带看]]",
		"[[transition:view(pending_viewing->viewed)@on:type:Viewing#guard:eligible_viewing|完成带看]]",
	}, "\n")
	rawDraft := mustREST(http.MethodPut, "/api/v1/drafts?entity_id="+url.QueryEscape("process_def:leasing"), map[string]any{
		"expected_rev":     0,
		"content_markdown": initialMD,
		"summary":          "initial leasing process draft",
	})
	var created server.DraftCollabResp
	if err := json.Unmarshal(rawDraft, &created); err != nil {
		t.Fatalf("decode draft: %v", err)
	}

	// 3. Issue two personal delegation credentials: copilot (RW) and observer (RO).
	issueDel := func(agentID string, scopes []collab.DelegationScope) string {
		raw := mustREST(http.MethodPost, "/api/v1/auth/delegations", server.DelegationCreateReq{
			AgentID:     agentID,
			Scopes:      scopes,
			DraftID:     created.DraftID,
			SpacePrefix: "/leasing",
			TTLSeconds:  3600,
		})
		var issued collab.IssuedDelegation
		if err := json.Unmarshal(raw, &issued); err != nil {
			t.Fatalf("decode delegation: %v", err)
		}
		return issued.Token
	}
	copilotToken := issueDel("agent:copilot", []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite})
	observerToken := issueDel("agent:observer", []collab.DelegationScope{collab.DelegationScopeDraftRead})

	// 4. Launch two real `erya mcp stdio` OS subprocesses.
	copilot := startMCPSubprocess(t, ctx, binPath, baseURL, "agent:copilot", copilotToken)
	observer := startMCPSubprocess(t, ctx, binPath, baseURL, "agent:observer", observerToken)
	copilot.initialize(t)
	observer.initialize(t)

	// 5. Connect simulated browser WebSocket client and send transient Awareness selecting transition `view`.
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/api/v1/ws?draft_id=" + url.QueryEscape(created.DraftID)
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: aliceHdr})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	awarenessMsg, _ := json.Marshal(server.AwarenessUpdate{
		Type:            "awareness.update",
		EditorSessionID: "browser-tab-e2e",
		DraftID:         created.DraftID,
		DraftRev:        created.DraftRev,
		FocusedTarget: &server.FocusTarget{
			Kind: collab.PrimitiveTransition,
			ID:   "view",
		},
	})
	if err := conn.Write(ctx, websocket.MessageText, awarenessMsg); err != nil {
		t.Fatalf("ws write awareness: %v", err)
	}

	// 6. MCP Agent 1 (copilot) calls erya_draft_get -> reads frozen focus_ref for transition `view`.
	ctxText, isErr := copilot.callTool(t, 2, "erya_draft_get", map[string]any{
		"draft_id": created.DraftID,
	})
	if isErr {
		t.Fatalf("copilot erya_draft_get error: %s", ctxText)
	}
	var draftCtx struct {
		DraftRev uint64 `json:"draft_rev"`
		Outline  []struct {
			Kind        string `json:"kind"`
			ID          string `json:"id"`
			Fingerprint string `json:"fingerprint"`
		} `json:"outline"`
		FocusSnapshots []struct {
			FocusRef string `json:"focus_ref"`
			Target   *struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"target"`
		} `json:"focus_snapshots"`
	}
	if err := json.Unmarshal([]byte(ctxText), &draftCtx); err != nil {
		t.Fatalf("decode draft_get_context: %v (raw=%s)", err, ctxText)
	}
	var transFP string
	for _, o := range draftCtx.Outline {
		if o.Kind == "transition" && o.ID == "view" {
			transFP = o.Fingerprint
		}
	}
	if transFP == "" {
		t.Fatalf("expected transition `view` in outline, got %s", ctxText)
	}
	var focusRef string
	for _, snap := range draftCtx.FocusSnapshots {
		if snap.Target != nil && snap.Target.ID == "view" {
			focusRef = snap.FocusRef
		}
	}

	// 7. MCP Agent 1 applies semantic patch to refine transition `view` label.
	patchArgs := map[string]any{
		"draft_id":     created.DraftID,
		"base_rev":     draftCtx.DraftRev,
		"operation_id": "op-e2e-copilot-patch-1",
		"operations": []map[string]any{{
			"op":                   "replace_primitive",
			"target":               map[string]any{"kind": "transition", "id": "view"},
			"expected_fingerprint": transFP,
			"new_markdown":         "[[transition:view(pending_viewing->viewed)@on:type:Viewing#guard:eligible_viewing|现场带看确认]]",
		}},
	}
	if focusRef != "" {
		patchArgs["focus_ref"] = focusRef
	}
	patchText, isErr := copilot.callTool(t, 3, "erya_draft_patch", patchArgs)
	if isErr || !strings.Contains(patchText, "现场带看确认") {
		t.Fatalf("copilot erya_draft_patch failed (isErr=%v): %s", isErr, patchText)
	}

	// 8. Browser WebSocket receives real-time draft.updated frame from copilot's patch!
	readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readCancel()
	var sawUpdate bool
	for !sawUpdate {
		_, msg, err := conn.Read(readCtx)
		if err != nil {
			t.Fatalf("ws read waiting for draft.updated: %v", err)
		}
		var frame server.DraftCollabFrame
		if err := json.Unmarshal(msg, &frame); err == nil && frame.Kind == server.FrameDraftUpdated {
			if frame.DraftRev != 2 || frame.EditorPrincipal != "agent:copilot" {
				t.Fatalf("unexpected ws draft.updated frame: %+v", frame)
			}
			sawUpdate = true
		}
	}

	// 9. MCP Agent 2 (observer, RO) reads updated rev=2 and is blocked from patching.
	obsCtx, isErr := observer.callTool(t, 2, "erya_draft_get", map[string]any{"draft_id": created.DraftID})
	if isErr || !strings.Contains(obsCtx, "现场带看确认") {
		t.Fatalf("observer erya_draft_get failed (isErr=%v): %s", isErr, obsCtx)
	}
	_, roErr := observer.callTool(t, 3, "erya_draft_patch", map[string]any{
		"draft_id":     created.DraftID,
		"base_rev":     2,
		"operation_id": "op-e2e-observer-denied",
		"operations": []map[string]any{{
			"op":                   "replace_primitive",
			"target":               map[string]any{"kind": "transition", "id": "view"},
			"expected_fingerprint": collab.PrimitiveFingerprint("[[transition:view(pending_viewing->viewed)@on:type:Viewing#guard:eligible_viewing|现场带看确认]]"),
			"new_markdown":         "[[transition:view(pending_viewing->viewed)@on:type:Viewing#guard:eligible_viewing|非法篡改]]",
		}},
	})
	if !roErr {
		t.Fatalf("read-only observer agent must be rejected on draft_apply_semantic_patch")
	}

	// 10. Dual-CAS publish: stale rev=1 rejected (409), matching rev=2 succeeds (200).
	staleCode, staleRaw := e2eHTTPJSON(t, baseURL, http.MethodPost, "/api/v1/wiki/"+url.PathEscape("process_def:leasing")+"/publish-draft", aliceHdr, server.WikiPublishDraftReq{
		DraftID:                 created.DraftID,
		ExpectedDraftRev:        1,
		ExpectedDocumentVersion: 0,
		Summary:                 "stale publish",
	})
	if staleCode != http.StatusConflict {
		t.Fatalf("expected 409 on stale draft publish, got %d: %s", staleCode, staleRaw)
	}
	pubRaw := mustREST(http.MethodPost, "/api/v1/wiki/"+url.PathEscape("process_def:leasing")+"/publish-draft", server.WikiPublishDraftReq{
		DraftID:                 created.DraftID,
		ExpectedDraftRev:        2,
		ExpectedDocumentVersion: 0,
		Summary:                 "publish verified leasing process",
	})
	if !strings.Contains(string(pubRaw), "现场带看确认") {
		t.Fatalf("published wiki missing copilot patch: %s", pubRaw)
	}

	// 11. Real CLI `erya wiki get` against the live server returns canonical_uri & patched text.
	resolveCmd := exec.CommandContext(ctx, binPath,
		"--server", baseURL,
		"--principal-kind", "USER",
		"--identity", "user:alice",
		"wiki", "get", "process_def:leasing", "--json",
	)
	cliOut, err := resolveCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(cliOut), "canonical_uri") || !strings.Contains(string(cliOut), "现场带看确认") {
		t.Fatalf("CLI wiki get failed: err=%v out=%s", err, string(cliOut))
	}

	// 12. Bind process instance `process:leasing-301` to published `process_def:leasing@v1`.
	mustREST(http.MethodPut, "/api/v1/wiki/"+url.PathEscape("process:leasing-301"), server.WikiPutReq{
		BaseVersion:     0,
		ContentMarkdown: "# 商铺 301 签约\n[[process_bind:process_def:leasing@1|商铺 301 签约]]",
		Summary:         "bind leasing instance to v1 manifest",
	})

	alicePrincipal := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
	const (
		effectiveBooked = "2026-12-25T14:00:00Z"
		effectiveViewed = "2026-12-25T14:35:00Z"
		knownYesterday  = "2026-12-25T14:40:00Z"
		knownToday      = "2026-12-26T09:10:00Z"
	)

	// 13. Write ALL THREE evidence records (booking, viewing room 301, and 301->302 correction)
	// with real persisted knowledge metadata bracketing the correction, BEFORE running replay queries.
	mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/leasing",
		"summary":    "record booking for shop 301",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-e2e-booking", SpacePath: "/leasing", SourceID: "src-booking",
				SourceKind: domain.SourceDirectRecord, Excerpt: "Customer booked shop 301 viewing",
				Author: alicePrincipal,
			}},
			Mentions: []domain.ScopedMention{
				{ID: "event:booking-301", ObsID: "obs-e2e-booking", EntityKind: "event", SurfaceText: "event:booking-301"},
				{ID: "process:leasing-301", ObsID: "obs-e2e-booking", EntityKind: "process", SurfaceText: "Shop 301 Leasing"},
				{ID: "type:Appointment", ObsID: "obs-e2e-booking", EntityKind: "type", SurfaceText: "Appointment"},
			},
			Claims: []domain.Claim{
				{ID: "claim-e2e-book-part", ObsID: "obs-e2e-booking", Predicate: "part_of", ArgMentionIDs: []string{"event:booking-301", "process:leasing-301"}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
				{ID: "claim-e2e-book-kind", ObsID: "obs-e2e-booking", Predicate: "instance_of", ArgMentionIDs: []string{"event:booking-301", "type:Appointment"}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
				{ID: "claim-e2e-book-at", ObsID: "obs-e2e-booking", Predicate: "effective_at", ArgMentionIDs: []string{"event:booking-301", effectiveBooked}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
			},
		},
	})
	stampE2EKnowledgeMetadata(t, ctx, cluster, "/leasing", "obs-e2e-booking", effectiveBooked, effectiveBooked)

	mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/leasing",
		"summary":    "record viewing of room 301",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-e2e-viewing", SpacePath: "/leasing", SourceID: "src-viewing",
				SourceKind: domain.SourceDirectRecord, Excerpt: "Agent reported viewing of room 301",
				Author: alicePrincipal,
			}},
			Mentions: []domain.ScopedMention{
				{ID: "event:viewing-301", ObsID: "obs-e2e-viewing", EntityKind: "event", SurfaceText: "event:viewing-301"},
				{ID: "type:Viewing", ObsID: "obs-e2e-viewing", EntityKind: "type", SurfaceText: "Viewing"},
			},
			Claims: []domain.Claim{
				{ID: "claim-e2e-view-part", ObsID: "obs-e2e-viewing", Predicate: "part_of", ArgMentionIDs: []string{"event:viewing-301", "process:leasing-301"}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
				{ID: "claim-e2e-view-kind", ObsID: "obs-e2e-viewing", Predicate: "instance_of", ArgMentionIDs: []string{"event:viewing-301", "type:Viewing"}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
				{ID: "claim-e2e-view-at", ObsID: "obs-e2e-viewing", Predicate: "effective_at", ArgMentionIDs: []string{"event:viewing-301", effectiveViewed}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
				{ID: "claim-e2e-room-301", ObsID: "obs-e2e-viewing", Predicate: "room", ArgMentionIDs: []string{"event:viewing-301", "301"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
			},
		},
	})
	viewedCut := stampE2EKnowledgeMetadata(t, ctx, cluster, "/leasing", "obs-e2e-viewing", effectiveViewed, knownYesterday)

	mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/leasing",
		"summary":    "correct misreported viewing room 301 -> 302",
		"mutation": domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-e2e-correction-301-to-302", SpacePath: "/leasing", SourceID: "src-correction",
				SourceKind: domain.SourceDirectRecord, Excerpt: "Correction: actual viewing was room 302, not 301",
				Author: alicePrincipal,
			}},
			Claims: []domain.Claim{
				{ID: "claim-e2e-retract-room-301", ObsID: "obs-e2e-correction-301-to-302", Predicate: "room", ArgMentionIDs: []string{"event:viewing-301", "301"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityNegative, Author: alicePrincipal},
				{ID: "claim-e2e-room-302", ObsID: "obs-e2e-correction-301-to-302", Predicate: "room", ArgMentionIDs: []string{"event:viewing-301", "302"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Author: alicePrincipal},
			},
		},
	})
	correctedCut := stampE2EKnowledgeMetadata(t, ctx, cluster, "/leasing", "obs-e2e-correction-301-to-302", effectiveViewed, knownToday)
	if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}

	// Register verified snapshots bracketing the 301->302 correction on the live server.
	manifestResp, err := cluster.Catalog().GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: "process_def:leasing", Version: 1})
	if err != nil || manifestResp == nil {
		t.Fatalf("GetManifest(process_def:leasing@1): resp=%+v err=%v", manifestResp, err)
	}
	registerSnap := func(snapID, knownStr string, cut uint64) {
		t.Helper()
		knownT, err := time.Parse(time.RFC3339, knownStr)
		if err != nil {
			t.Fatalf("parse %q: %v", knownStr, err)
		}
		cuts := map[string]uint64{"/leasing": cut}
		snap := domain.VerifiedSnapshot{
			SnapshotID:      snapID,
			ProcessDefID:    manifestResp.Manifest.ProcessDefID,
			ManifestVersion: manifestResp.Manifest.Version,
			SemanticDigest:  manifestResp.Manifest.SemanticDigest,
			KnownAt:         knownT,
			VersionVector:   cuts,
			TimeMapping:     map[string]domain.SnapshotSequence{"/leasing": domain.NewSnapshotSequence(cut)},
			Coverage: domain.CoverageProof{
				WindowClosed:        true,
				PermissionsComplete: true,
				NotTruncated:        true,
				RequiredWatermarks:  cuts,
				SourceWatermarks:    cuts,
			},
		}
		if _, err := cluster.Catalog().RegisterVerifiedSnapshot(ctx, catalog.RegisterVerifiedSnapshotReq{Snapshot: snap}); err != nil {
			t.Fatalf("RegisterVerifiedSnapshot(%s): %v", snapID, err)
		}
	}
	registerSnap("snap-e2e-yesterday", knownYesterday, viewedCut)
	registerSnap("snap-e2e-today", knownToday, correctedCut)

	type replayPayload struct {
		State       string                        `json:"state"`
		Conflict    bool                          `json:"conflict"`
		Projections []domain.TransitionProjection `json:"projections"`
	}
	assertReplayBothSurfaces := func(knownAt, wantState string, wantViewed bool) {
		t.Helper()
		// A. Live HTTP API replay (pure persisted KnownAt cut without snapshot override).
		rawAPI := mustREST(http.MethodPost, "/api/v1/processes/"+url.PathEscape("process:leasing-301")+"/replay", map[string]any{
			"effective_at": effectiveViewed,
			"known_at":     knownAt,
			"dimension":    "state",
		})
		var apiReplay replayPayload
		if err := json.Unmarshal(rawAPI, &apiReplay); err != nil {
			t.Fatalf("decode API replay (%s): %v raw=%s", knownAt, err, rawAPI)
		}

		// B. Real CLI `erya process replay --json`.
		cliCmd := exec.CommandContext(ctx, binPath,
			"--server", baseURL,
			"--principal-kind", "USER",
			"--identity", "user:alice",
			"process", "replay", "process:leasing-301",
			"--effective-at", effectiveViewed,
			"--known-at", knownAt,
			"--dimension", "state",
			"--json",
		)
		cliReplayOut, err := cliCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("CLI process replay (%s) failed: %v out=%s", knownAt, err, string(cliReplayOut))
		}
		var cliReplay replayPayload
		if err := json.Unmarshal(cliReplayOut, &cliReplay); err != nil {
			t.Fatalf("decode CLI replay (%s): %v raw=%s", knownAt, err, string(cliReplayOut))
		}

		for label, got := range map[string]replayPayload{"API": apiReplay, "CLI": cliReplay} {
			if got.State != wantState || got.Conflict {
				t.Fatalf("%s replay (%s): state=%q conflict=%v, want state=%q conflict=false (projections=%+v)",
					label, knownAt, got.State, got.Conflict, wantState, got.Projections)
			}
			var sawBook, sawView bool
			for _, p := range got.Projections {
				if p.RuleID == "book" && p.EventID == "event:booking-301" && p.NextStateID == "pending_viewing" {
					sawBook = true
				}
				if p.RuleID == "view" && p.EventID == "event:viewing-301" && p.NextStateID == "viewed" && p.ProcessDefVersion == 1 {
					sawView = true
					if !slices.Contains(p.SupportingClaimIDs, "claim-e2e-room-301") {
						t.Fatalf("%s replay (%s): view projection missing supporting claim claim-e2e-room-301: %+v", label, knownAt, p)
					}
				}
			}
			if !sawBook {
				t.Fatalf("%s replay (%s): missing booking projection: %+v", label, knownAt, got.Projections)
			}
			if wantViewed && !sawView {
				t.Fatalf("%s replay (%s): expected viewed projection with supporting claim, got %+v", label, knownAt, got.Projections)
			}
			if !wantViewed && sawView {
				t.Fatalf("%s replay (%s): expected viewed transition retracted after correction, got %+v", label, knownAt, got.Projections)
			}
		}
	}

	// 14. After ALL THREE writes are persisted, query both API and CLI at effective 14:35:
	// pre-correction cut ("yesterday") -> `viewed` supported by `claim-e2e-room-301`;
	// post-correction cut ("today") -> `pending_viewing` without the `view` projection.
	assertReplayBothSurfaces(knownYesterday, "viewed", true)
	assertReplayBothSurfaces(knownToday, "pending_viewing", false)

	// Re-query pre-correction cut with verified snapshot on both API and CLI to confirm
	// historical reproducibility on the same live server after post-correction queries.
	rawSnapAPI := mustREST(http.MethodPost, "/api/v1/processes/"+url.PathEscape("process:leasing-301")+"/replay", map[string]any{
		"effective_at":         effectiveViewed,
		"known_at":             knownYesterday,
		"verified_snapshot_id": "snap-e2e-yesterday",
		"dimension":            "state",
	})
	var snapAPI replayPayload
	if err := json.Unmarshal(rawSnapAPI, &snapAPI); err != nil || snapAPI.State != "viewed" {
		t.Fatalf("API snapshot replay (snap-e2e-yesterday): err=%v state=%q raw=%s", err, snapAPI.State, rawSnapAPI)
	}
	snapCLICmd := exec.CommandContext(ctx, binPath,
		"--server", baseURL,
		"--principal-kind", "USER",
		"--identity", "user:alice",
		"process", "replay", "process:leasing-301",
		"--effective-at", effectiveViewed,
		"--known-at", knownYesterday,
		"--snapshot", "snap-e2e-yesterday",
		"--dimension", "state",
		"--json",
	)
	snapCLIOut, err := snapCLICmd.CombinedOutput()
	if err != nil || !strings.Contains(string(snapCLIOut), `"state": "viewed"`) && !strings.Contains(string(snapCLIOut), `"state":"viewed"`) {
		t.Fatalf("CLI snapshot replay (snap-e2e-yesterday): err=%v out=%s", err, string(snapCLIOut))
	}

	// 15. Live `/api/v1/eval` ties original supporting evidence (`obs-e2e-viewing`) and
	// next-day retracting evidence (`obs-e2e-correction-301-to-302`) directly to `event:viewing-301`.
	evalRaw := mustREST(http.MethodPost, "/api/v1/eval", map[string]any{
		"mode":              "ROOTS",
		"viewer_space_path": "/leasing",
		"root_entity_ids":   []string{"event:viewing-301"},
	})
	var evalResp struct {
		Snapshot *domain.EvalSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(evalRaw, &evalResp); err != nil || evalResp.Snapshot == nil {
		t.Fatalf("decode /api/v1/eval: err=%v raw=%s", err, evalRaw)
	}
	var sawContested301, sawSupported302 bool
	for _, fact := range evalResp.Snapshot.OrderedFacts {
		if fact.Predicate == "room" && slices.Equal(fact.Args, []string{"event:viewing-301", "301"}) {
			if fact.Status == domain.StatusContested &&
				slices.Contains(fact.SupportingRootObsIDs, "/leasing#obs-e2e-viewing") &&
				slices.Contains(fact.RefutingRootObsIDs, "/leasing#obs-e2e-correction-301-to-302") {
				sawContested301 = true
			}
		}
		if fact.Predicate == "room" && slices.Equal(fact.Args, []string{"event:viewing-301", "302"}) {
			if fact.Status == domain.StatusSupported &&
				slices.Contains(fact.SupportingRootObsIDs, "/leasing#obs-e2e-correction-301-to-302") {
				sawSupported302 = true
			}
		}
	}
	if !sawContested301 || !sawSupported302 {
		t.Fatalf("live /api/v1/eval failed to tie 301->302 retraction to event:viewing-301 (contested301=%v supported302=%v): %s",
			sawContested301, sawSupported302, evalRaw)
	}
}
