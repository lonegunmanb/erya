package mcpserver_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestMCP_EntityRegister_AllFiveObjectKindsAndGovernanceGuards(t *testing.T) {
	t.Parallel()

	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("cluster close: %v", closeErr)
		}
	})

	apiSrv, err := server.NewServer(cluster.Invoker(), server.Options{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	mcpSrv, err := mcpserver.New(mcpserver.Options{
		APIHandler:  apiSrv.Handler(),
		WorkspaceID: domain.WorkspaceID("ws"),
	})
	if err != nil {
		t.Fatalf("mcpserver.New: %v", err)
	}

	callTool := func(headers http.Header, toolName string, args map[string]any) (bool, string) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      toolName,
				"arguments": args,
				"_meta": map[string]any{
					"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
					"io.modelcontextprotocol/clientCapabilities": map[string]any{},
				},
			},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", toolName)
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		rec := httptest.NewRecorder()
		mcpSrv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("MCP %s HTTP %d: %s", toolName, rec.Code, rec.Body.String())
		}
		var dataLine string
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if strings.HasPrefix(line, "data: ") {
				dataLine = strings.TrimPrefix(line, "data: ")
				break
			}
		}
		if dataLine == "" {
			dataLine = strings.TrimSpace(rec.Body.String())
		}
		var rpc struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(dataLine), &rpc); err != nil {
			t.Fatalf("decode MCP %s response %q: %v", toolName, dataLine, err)
		}
		if len(rpc.Result.Content) == 0 {
			t.Fatalf("MCP %s returned empty content: %s", toolName, dataLine)
		}
		return rpc.Result.IsError, rpc.Result.Content[0].Text
	}

	adminHdr := http.Header{
		server.HeaderPrincipalKind: {string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    {"user:admin"},
	}
	aliceHdr := http.Header{
		server.HeaderPrincipalKind: {string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    {"user:alice"},
	}
	agentHdr := http.Header{
		server.HeaderPrincipalKind: {string(protocol.PrincipalAgent)},
		server.HeaderIdentityID:    {"agent:bot1"},
		server.HeaderOnBehalfOf:    {"user:admin"},
	}

	// Setup spaces: /poi, /poi/s1e04 (PRIVATE default), /poi/ro (READ_ONLY), /poi/archived.
	for _, sp := range []string{"/poi", "/poi/s1e04", "/poi/ro", "/poi/archived"} {
		isErr, text := callTool(adminHdr, "space_create", map[string]any{
			"body": map[string]any{"space_path": sp},
		})
		if isErr {
			t.Fatalf("create space %s failed: %s", sp, text)
		}
	}
	if isErr, text := callTool(adminHdr, "space_set_visibility", map[string]any{
		"body": map[string]any{
			"space_path":                "/poi/s1e04",
			"package_visibility":        "INTERNAL",
			"default_object_visibility": "PRIVATE",
		},
	}); isErr {
		t.Fatalf("set visibility: %s", text)
	}
	if isErr, text := callTool(adminHdr, "space_set_mode", map[string]any{
		"body": map[string]any{
			"space_path":    "/poi/ro",
			"explicit_mode": string(domain.AgentModeReadOnly),
		},
	}); isErr {
		t.Fatalf("set ro mode: %s", text)
	}
	if isErr, text := callTool(adminHdr, "space_set_mode", map[string]any{
		"body": map[string]any{
			"space_path":    "/poi/s1e04",
			"explicit_mode": string(domain.AgentModeAutopilot),
		},
	}); isErr {
		t.Fatalf("set autopilot mode: %s", text)
	}
	if isErr, text := callTool(adminHdr, "agent_set_ceiling", map[string]any{
		"body": map[string]any{
			"agent_id":         "agent:bot1",
			"max_perm":         3,
			"allowed_prefixes": []string{"/poi"},
		},
	}); isErr {
		t.Fatalf("set agent ceiling: %s", text)
	}
	if isErr, text := callTool(adminHdr, "space_archive", map[string]any{
		"body": map[string]any{
			"space_path":   "/poi/archived",
			"confirm_path": "/poi/archived",
			"reason":       "archive test space",
		},
	}); isErr {
		t.Fatalf("archive space: %s", text)
	}

	// 1. Register all 5 Stage 7 ObjectKinds (also testing default_object_visibility inheritance & erya:// space URI).
	cases := []struct {
		id       string
		spaceArg string
		kind     domain.ObjectKind
		vis      string
		wantVis  domain.Visibility
	}{
		{"person:megan", "/poi/s1e04", domain.ObjectKindEntity, "", domain.VisibilityPrivate},
		{"type:Suspect", "erya://ws/spaces/%2Fpoi%2Fs1e04", domain.ObjectKindType, "PUBLIC", domain.VisibilityPublic},
		{"event:bar-drugging", "/poi/s1e04", domain.ObjectKindEvent, "INTERNAL", domain.VisibilityInternal},
		{"process_def:investigation", "/poi/s1e04", domain.ObjectKindProcessDefinition, "", domain.VisibilityPrivate},
		{"process:s1e04-run", "/poi/s1e04", domain.ObjectKindProcessInstance, "", domain.VisibilityPrivate},
	}
	for _, tc := range cases {
		args := map[string]any{
			"entity_id":        tc.id,
			"owner_space_path": tc.spaceArg,
			"object_kind":      string(tc.kind),
		}
		if tc.vis != "" {
			args["visibility"] = tc.vis
		}
		isErr, text := callTool(adminHdr, "entity_register", args)
		if isErr {
			t.Fatalf("entity_register %s (%s) failed: %s", tc.id, tc.kind, text)
		}
		var resp struct {
			Entity domain.EntityMeta `json:"entity"`
		}
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatalf("decode entity_register %s: %v (%s)", tc.id, err, text)
		}
		if resp.Entity.ObjectKind != tc.kind || resp.Entity.Visibility != tc.wantVis || resp.Entity.OwnerSpacePath != "/poi/s1e04" {
			t.Fatalf("entity_register %s got %+v, want kind=%q vis=%q owner=/poi/s1e04", tc.id, resp.Entity, tc.kind, tc.wantVis)
		}
	}

	// 2. Immutability check: changing ObjectKind must fail with OBJECT_KIND_IMMUTABLE.
	if isErr, text := callTool(adminHdr, "entity_register", map[string]any{
		"entity_id":        "type:Suspect",
		"owner_space_path": "/poi/s1e04",
		"object_kind":      string(domain.ObjectKindEvent),
	}); !isErr || !strings.Contains(text, "OBJECT_KIND_IMMUTABLE") {
		t.Fatalf("want OBJECT_KIND_IMMUTABLE, got isErr=%v text=%s", isErr, text)
	}

	// 3. Unauthorized user check: alice has no write permission in /poi/s1e04.
	if isErr, text := callTool(aliceHdr, "entity_register", map[string]any{
		"entity_id":        "person:alice-unauth",
		"owner_space_path": "/poi/s1e04",
		"object_kind":      string(domain.ObjectKindEntity),
	}); !isErr || !strings.Contains(text, "PERMISSION_DENIED") {
		t.Fatalf("want PERMISSION_DENIED, got isErr=%v text=%s", isErr, text)
	}

	// 4. AgentModeReadOnly check: agent blocked in /poi/ro, allowed in /poi/s1e04 (AUTOPILOT).
	if isErr, text := callTool(agentHdr, "entity_register", map[string]any{
		"entity_id":        "person:bot-blocked",
		"owner_space_path": "/poi/ro",
		"object_kind":      string(domain.ObjectKindEntity),
	}); !isErr || !strings.Contains(text, "AGENT_MODE_READ_ONLY") {
		t.Fatalf("want AGENT_MODE_READ_ONLY, got isErr=%v text=%s", isErr, text)
	}
	if isErr, text := callTool(agentHdr, "entity_register", map[string]any{
		"entity_id":        "event:bot-allowed",
		"owner_space_path": "/poi/s1e04",
		"object_kind":      string(domain.ObjectKindEvent),
	}); isErr {
		t.Fatalf("agent in AUTOPILOT space should succeed, got: %s", text)
	}

	// 5. Archived space check: registering into /poi/archived must fail with SPACE_NOT_FOUND.
	if isErr, text := callTool(adminHdr, "entity_register", map[string]any{
		"entity_id":        "person:in-archived",
		"owner_space_path": "/poi/archived",
		"object_kind":      string(domain.ObjectKindEntity),
	}); !isErr || !strings.Contains(text, "SPACE_NOT_FOUND") {
		t.Fatalf("want SPACE_NOT_FOUND for archived space, got isErr=%v text=%s", isErr, text)
	}
}
