package mcpserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type draftTestFixture struct {
	cluster  *actorhost.MemCluster
	store    collab.Store
	delStore collab.DelegationStore
	srv      *server.Server
	ts       *httptest.Server
	wsID     domain.WorkspaceID

	clockMu sync.Mutex
	now     time.Time
}

func (f *draftTestFixture) currentNow() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.now
}

func (f *draftTestFixture) advanceClock(d time.Duration) {
	f.clockMu.Lock()
	f.now = f.now.Add(d)
	f.clockMu.Unlock()
}

func newDraftTestFixture(t *testing.T, wsID domain.WorkspaceID) *draftTestFixture {
	t.Helper()
	if wsID == "" {
		wsID = "ws_drafts"
	}
	f := &draftTestFixture{
		wsID: wsID,
		now:  time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC),
	}
	cluster, err := actorhost.NewMemCluster("user:alice")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() { _ = cluster.Close() })
	f.cluster = cluster

	dbPath := filepath.Join(t.TempDir(), "draft_mcp.sqlite")
	store, err := collab.OpenSQLiteStore(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	delStore, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatalf("store does not implement DelegationStore")
	}
	f.store = store
	f.delStore = delStore

	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		CollabStore:       store,
		DelegationStore:   delStore,
		WorkspaceID:       wsID,
		AwarenessTTL:      30 * time.Second,
		EventPollInterval: 10 * time.Millisecond,
		Now:               f.currentNow,
	})
	if err != nil {
		t.Fatalf("server.NewServer: %v", err)
	}
	t.Cleanup(srv.Close)
	f.srv = srv

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	f.ts = ts

	f.seedSpaceAndEntities(t)
	return f
}

func (f *draftTestFixture) seedSpaceAndEntities(t *testing.T) {
	t.Helper()
	aliceHdrs := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:alice"},
	}
	mustREST := func(method, path string, body any) {
		t.Helper()
		status, resp := doDirectREST(t, f.ts.URL, method, path, aliceHdrs, body)
		if status < 200 || status >= 300 {
			t.Fatalf("%s %s failed (%d): %s", method, path, status, resp)
		}
	}
	mustREST(http.MethodPost, "/api/v1/spaces", map[string]any{
		"space_path": "/sales",
	})
	mustREST(http.MethodPut, "/api/v1/spaces/grants", map[string]any{
		"space_path": "/sales",
		"subject_id": "user:bob",
		"perm_mask":  int(domain.PermRead | domain.PermWrite),
	})
	mustREST(http.MethodPut, "/api/v1/agents/ceilings", map[string]any{
		"agent_id":         "agent:copilot",
		"max_perm":         int(domain.PermRead | domain.PermWrite),
		"allowed_prefixes": []string{"/sales"},
	})
	mustREST(http.MethodPut, "/api/v1/spaces/mode", map[string]any{
		"space_path":    "/sales",
		"explicit_mode": domain.AgentModeAutopilot,
	})
	alice := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
	mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
		"space_path": "/sales",
		"summary":    "define process kind and flagged term",
		"mutation": domain.WriteMutation{
			Terms: []domain.TermDef{
				{
					Name:        "process",
					Kind:        domain.TermEntityKind,
					Lifecycle:   domain.LifecycleActive,
					OriginSpace: "/sales",
					Version:     1,
				},
				{
					Name:        "flagged",
					Kind:        domain.TermPredicate,
					Roles:       []domain.RoleDef{{Name: "subject", EntityKind: "process"}},
					Lifecycle:   domain.LifecycleActive,
					OriginSpace: "/sales",
					Version:     1,
				},
			},
		},
	})
	for _, eid := range []string{"process:lease", "process:renewal"} {
		obsID := "obs-" + strings.ReplaceAll(eid, ":", "-")
		claimID := "claim-" + strings.ReplaceAll(eid, ":", "-")
		mut := domain.WriteMutation{
			Observations: []domain.Observation{{
				ID:         obsID,
				SpacePath:  "/sales",
				SourceID:   "src-" + obsID,
				SourceKind: domain.SourceDirectRecord,
				Excerpt:    "seed " + eid,
				Author:     alice,
			}},
			Mentions: []domain.ScopedMention{{
				ID:          eid,
				ObsID:       obsID,
				EntityKind:  "process",
				SurfaceText: eid,
			}},
			Claims: []domain.Claim{{
				ID:            claimID,
				ObsID:         obsID,
				Predicate:     "flagged",
				ArgMentionIDs: []string{eid},
				Polarity:      domain.PolarityPositive,
				Author:        alice,
			}},
		}
		mustREST(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
			"space_path": "/sales",
			"summary":    "seed " + eid,
			"mutation":   mut,
		})
		if err := f.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
			t.Fatalf("WaitOutboxDrained: %v", err)
		}
		mustREST(http.MethodPut, "/api/v1/entities/"+eid+"/settings", map[string]any{
			"space_path":        "/sales",
			"visibility":        "PUBLIC",
			"auto_accept_links": true,
		})
	}
}

func (f *draftTestFixture) issueDelegation(
	t *testing.T,
	ownerUserID, agentID, draftID, spacePrefix string,
	scopes []collab.DelegationScope,
) (collab.DelegationCredential, string) {
	t.Helper()
	issued, err := f.delStore.CreateDelegation(context.Background(), collab.CreateDelegationRequest{
		OwnerUserID: ownerUserID,
		AgentID:     agentID,
		Scopes:      scopes,
		DraftID:     draftID,
		SpacePrefix: spacePrefix,
		ExpiresAt:   f.currentNow().Add(time.Hour),
		Now:         f.currentNow(),
	})
	if err != nil {
		t.Fatalf("CreateDelegation: %v", err)
	}
	return issued.Credential, issued.Token
}

func (f *draftTestFixture) createDraft(t *testing.T, ownerUserID, entityID, markdown string) collab.UserDraft {
	t.Helper()
	hdrs := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{ownerUserID},
	}
	status, body := doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts?entity_id="+entityID, hdrs, map[string]any{
		"expected_rev":     0,
		"content_markdown": markdown,
		"summary":          "initial draft",
	})
	if status != http.StatusOK {
		t.Fatalf("createDraft(%s) status=%d body=%s", entityID, status, body)
	}
	var out collab.UserDraft
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode created draft: %v", err)
	}
	return out
}

func (f *draftTestFixture) connectMCP(t *testing.T, headers http.Header, onUpdated func(string)) *mcp.ClientSession {
	t.Helper()
	opts := &mcp.ClientOptions{}
	if onUpdated != nil {
		opts.ResourceUpdatedHandler = func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			onUpdated(req.Params.URI)
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "draft-mcp-test", Version: "1.0"}, opts)
	httpClient := &http.Client{
		Transport: &headerInjectRoundTripper{
			base:    f.ts.Client().Transport,
			headers: headers,
		},
	}
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   f.ts.URL + "/mcp",
		HTTPClient: httpClient,
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatalf("mcp Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func (f *draftTestFixture) dialAwarenessWS(t *testing.T, headers http.Header, query string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(f.ts.URL, "http") + "/api/v1/ws?" + query
	conn, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("websocket.Dial(%s): %v", query, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func sendAwarenessUpdateAndWaitAck(t *testing.T, conn *websocket.Conn, payload map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal awareness_update: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("ws write awareness_update: %v", err)
	}
	for {
		_, reply, rErr := conn.Read(ctx)
		if rErr != nil {
			t.Fatalf("ws read awareness ack: %v", rErr)
		}
		var env map[string]any
		if uErr := json.Unmarshal(reply, &env); uErr != nil {
			t.Fatalf("unmarshal ws reply: %v", uErr)
		}
		kind, _ := env["kind"].(string)
		if kind == string(server.FrameAwarenessAck) || kind == string(server.FrameAwarenessError) {
			return env
		}
	}
}

func callDraftToolJSON(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) RPC error: %v", name, err)
	}
	if len(res.Content) == 0 {
		return map[string]any{}, res.IsError
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s) expected TextContent, got %T", name, res.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("CallTool(%s) decode JSON %q: %v", name, tc.Text, err)
	}
	return out, res.IsError
}

const sampleProcessMarkdown = `# Lease Process
Intro text for lease workflow.

[[state:scheduled*initial|Scheduled]]
[[state:viewed|Viewed]]
[[state:failed*terminal|Failed]]
[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Complete Viewing]]
[[transition:sign_failed(viewed->failed)@on:type:SignFailedEvent|Sign Failed]]
`

func TestDraftMCP_HappyPaths(t *testing.T) {
	t.Parallel()

	t.Run("headless_agent_patches_without_focus_ref_when_browser_closed", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_headless")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})
		agentSess := f.connectMCP(t, http.Header{
			server.HeaderDelegationToken: []string{token},
		}, nil)

		// Browser is completely closed: erya_draft_get returns zero focus_refs and online=false.
		got, isErr := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{
			"draft_id": draft.DraftID,
		})
		if isErr {
			t.Fatalf("erya_draft_get failed: %v", got)
		}
		awareness, _ := got["human_awareness"].(map[string]any)
		if online, _ := awareness["online"].(bool); online {
			t.Fatalf("expected human_awareness.online=false when browser is closed, got %v", awareness)
		}
		if _, hasFocusRef := got["focus_ref"]; hasFocusRef {
			t.Fatalf("expected no focus_ref when browser is closed, got %v", got["focus_ref"])
		}
		fp := findOutlineFingerprint(t, got, "transition", "complete_viewing")

		// Headless patch without focus_ref succeeds using explicit target + fingerprint + base_rev + operation_id.
		patched, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-headless-1",
			"operations": []map[string]any{{
				"op":                   "replace_primitive",
				"target":               map[string]any{"kind": "transition", "id": "complete_viewing"},
				"expected_fingerprint": fp,
				"new_markdown":         "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer,property|Complete Viewing]]",
			}},
		})
		if isErr {
			t.Fatalf("headless erya_draft_patch failed: %v", patched)
		}
		if rev := uint64(patched["draft_rev"].(float64)); rev != draft.DraftRev+1 {
			t.Fatalf("expected rev %d, got %d", draft.DraftRev+1, rev)
		}
		if md, _ := patched["content_markdown"].(string); !strings.Contains(md, "#match:customer,property") {
			t.Fatalf("expected patched markdown to contain #match:customer,property, got %s", md)
		}
	})

	t.Run("agent_reads_focus_ref_and_patches_selected_transition", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_focus")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})

		// Human opens tab_01 via /api/v1/ws and selects transition:complete_viewing.
		aliceWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, "channel=drafts&draft_id="+draft.DraftID)
		ack := sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":                     "awareness_update",
			"editor_session_id":        "tab_01",
			"draft_id":                 draft.DraftID,
			"draft_rev":                draft.DraftRev,
			"cursor_utf16":             120,
			"selection_utf16":          map[string]any{"from": 120, "to": 180},
			"focused_target":           map[string]any{"kind": "transition", "id": "complete_viewing"},
			"has_unsynced_local_edits": false,
		})
		if ack["kind"] != string(server.FrameAwarenessAck) {
			t.Fatalf("expected awareness_ack, got %v", ack)
		}

		agentSess := f.connectMCP(t, http.Header{
			server.HeaderDelegationToken: []string{token},
		}, nil)
		got, isErr := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{
			"draft_id": draft.DraftID,
		})
		if isErr {
			t.Fatalf("erya_draft_get failed: %v", got)
		}
		focusObj, ok := got["focus_ref"].(map[string]any)
		if !ok {
			t.Fatalf("expected focus_ref object, got %v", got["focus_ref"])
		}
		focusRefID, _ := focusObj["focus_ref"].(string)
		if focusRefID == "" || focusObj["editable"] != true || focusObj["editor_session_id"] != "tab_01" {
			t.Fatalf("unexpected focus_ref: %v", focusObj)
		}

		// Agent patches using focus_ref (even omitting target/fingerprint -> auto-bound from frozen focus_ref).
		patched, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-focus-1",
			"focus_ref":    focusRefID,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer,property|Complete Viewing]]",
			}},
		})
		if isErr {
			t.Fatalf("focus-guided erya_draft_patch failed: %v", patched)
		}
		if rev := uint64(patched["draft_rev"].(float64)); rev != draft.DraftRev+1 {
			t.Fatalf("expected rev %d, got %d", draft.DraftRev+1, rev)
		}
		diags, _ := patched["diagnostics"].([]any)
		for _, d := range diags {
			dm, _ := d.(map[string]any)
			if dm["severity"] == "ERROR" {
				t.Fatalf("expected zero ERROR diagnostics, got %v", diags)
			}
		}
	})

	t.Run("tools_only_client_completes_full_draft_workflow", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_tools")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
			collab.DelegationScopeWikiPublish,
		})
		agentSess := f.connectMCP(t, http.Header{
			server.HeaderDelegationToken: []string{token},
		}, nil)

		// 1. erya_draft_list
		listed, isErr := callDraftToolJSON(t, agentSess, "erya_draft_list", map[string]any{})
		if isErr {
			t.Fatalf("erya_draft_list failed: %v", listed)
		}
		drafts, _ := listed["drafts"].([]any)
		if len(drafts) != 1 {
			t.Fatalf("expected 1 draft, got %v", drafts)
		}
		firstDraft, _ := drafts[0].(map[string]any)
		if firstDraft["canonical_uri"] != "erya://ws_tools/drafts/"+draft.DraftID {
			t.Fatalf("unexpected canonical_uri: %v", firstDraft["canonical_uri"])
		}

		// 2. erya_draft_get
		got, isErr := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{
			"draft_id": draft.DraftID,
		})
		if isErr {
			t.Fatalf("erya_draft_get failed: %v", got)
		}
		fp := findOutlineFingerprint(t, got, "transition", "complete_viewing")

		// 3. erya_draft_patch
		patched, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-wf-patch",
			"operations": []map[string]any{{
				"op":                   "replace_primitive",
				"target":               map[string]any{"kind": "transition", "id": "complete_viewing"},
				"expected_fingerprint": fp,
				"new_markdown":         "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer,property|Complete Viewing]]",
			}},
		})
		if isErr {
			t.Fatalf("erya_draft_patch failed: %v", patched)
		}
		revAfterPatch := uint64(patched["draft_rev"].(float64))

		// 4. erya_draft_put with strict expected_rev
		putResp, isErr := callDraftToolJSON(t, agentSess, "erya_draft_put", map[string]any{
			"draft_id":         draft.DraftID,
			"expected_rev":     revAfterPatch,
			"content_markdown": patched["content_markdown"],
			"summary":          "final polish",
			"operation_id":     "op-wf-put",
		})
		if isErr {
			t.Fatalf("erya_draft_put failed: %v", putResp)
		}
		revAfterPut := uint64(putResp["draft_rev"].(float64))

		// 5. CE-16 stale expected_draft_rev rejected, then valid dual-CAS publish succeeds.
		stalePub, isErr := callDraftToolJSON(t, agentSess, "erya_wiki_publish_draft", map[string]any{
			"entity_id":                 "process:lease",
			"draft_id":                  draft.DraftID,
			"expected_draft_rev":        revAfterPatch, // stale!
			"expected_document_version": 0,
		})
		if !isErr || stalePub["code"] != server.ErrCodeStaleDraftRevision {
			t.Fatalf("expected 409 STALE_DRAFT_REVISION on stale publish, got isErr=%v resp=%v", isErr, stalePub)
		}

		pubResp, isErr := callDraftToolJSON(t, agentSess, "erya_wiki_publish_draft", map[string]any{
			"entity_id":                 "process:lease",
			"draft_id":                  draft.DraftID,
			"expected_draft_rev":        revAfterPut,
			"expected_document_version": 0,
			"summary":                   "publish lease process",
		})
		if isErr {
			t.Fatalf("erya_wiki_publish_draft failed: %v", pubResp)
		}
	})
}

func TestDraftMCP_ErrorPathsAndCE17CE18(t *testing.T) {
	t.Parallel()

	t.Run("user_switches_selection_after_focus_ref_issued_does_not_edit_wrong_target", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_ce18")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})
		aliceWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, "channel=drafts&draft_id="+draft.DraftID)

		// Step 1: Human selects complete_viewing.
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_01",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      120,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})

		agentSess := f.connectMCP(t, http.Header{server.HeaderDelegationToken: []string{token}}, nil)
		got, isErr := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{"draft_id": draft.DraftID})
		if isErr {
			t.Fatalf("erya_draft_get failed: %v", got)
		}
		focusRef1 := got["focus_ref"].(map[string]any)["focus_ref"].(string)

		// Step 2: Human switches selection to sign_failed on the same tab_01.
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_01",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      210,
			"focused_target":    map[string]any{"kind": "transition", "id": "sign_failed"},
		})

		// Step 3: Agent patches using frozen focusRef1 -> MUST edit complete_viewing, NOT sign_failed!
		patched, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-ce18-frozen",
			"focus_ref":    focusRef1,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer,property|Complete Viewing]]",
			}},
		})
		if isErr {
			t.Fatalf("expected frozen focus_ref patch to succeed on complete_viewing: %v", patched)
		}
		md, _ := patched["content_markdown"].(string)
		if !strings.Contains(md, "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer,property|Complete Viewing]]") {
			t.Fatalf("expected complete_viewing updated, got %s", md)
		}
		if !strings.Contains(md, "[[transition:sign_failed(viewed->failed)@on:type:SignFailedEvent|Sign Failed]]") {
			t.Fatalf("sign_failed must remain untouched, got %s", md)
		}

		// Step 4: Reusing focusRef1 now that complete_viewing was modified -> 409 FOCUS_TARGET_DRIFTED.
		drifted, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     uint64(patched["draft_rev"].(float64)),
			"operation_id": "op-ce18-drifted",
			"focus_ref":    focusRef1,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing|scheduled->viewed|Should Fail]]",
			}},
		})
		if !isErr || drifted["code"] != mcpserver.ErrCodeFocusTargetDrifted {
			t.Fatalf("expected 409 FOCUS_TARGET_DRIFTED, got isErr=%v resp=%v", isErr, drifted)
		}
	})

	t.Run("unsynced_or_expired_focus_ref_returns_structured_409", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_err409")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})
		aliceWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, "channel=drafts&draft_id="+draft.DraftID)

		// 1. has_unsynced_local_edits=true -> editable=false, reason=UNSYNCED_LOCAL_INPUT -> 409 FOCUS_UNSYNCED_LOCAL_INPUT.
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":                     "awareness_update",
			"editor_session_id":        "tab_unsynced",
			"draft_id":                 draft.DraftID,
			"draft_rev":                draft.DraftRev,
			"cursor_utf16":             120,
			"focused_target":           map[string]any{"kind": "transition", "id": "complete_viewing"},
			"has_unsynced_local_edits": true,
		})
		agentSess := f.connectMCP(t, http.Header{server.HeaderDelegationToken: []string{token}}, nil)
		gotUnsynced, isErr := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{"draft_id": draft.DraftID})
		if isErr {
			t.Fatalf("erya_draft_get failed: %v", gotUnsynced)
		}
		fObj := gotUnsynced["focus_ref"].(map[string]any)
		if fObj["editable"] != false || fObj["reason"] != "UNSYNCED_LOCAL_INPUT" {
			t.Fatalf("expected editable=false reason=UNSYNCED_LOCAL_INPUT, got %v", fObj)
		}
		unsyncedRef := fObj["focus_ref"].(string)
		errResp, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-unsynced",
			"focus_ref":    unsyncedRef,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing|scheduled->viewed|Nope]]",
			}},
		})
		if !isErr || errResp["code"] != mcpserver.ErrCodeFocusUnsyncedLocalInput {
			t.Fatalf("expected 409 FOCUS_UNSYNCED_LOCAL_INPUT, got isErr=%v resp=%v", isErr, errResp)
		}

		// 2. Synced focus_ref becomes 409 FOCUS_REF_STALE after TTL expiration (deterministic clock, zero sleep).
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":                     "awareness_update",
			"editor_session_id":        "tab_unsynced",
			"draft_id":                 draft.DraftID,
			"draft_rev":                draft.DraftRev,
			"cursor_utf16":             120,
			"focused_target":           map[string]any{"kind": "transition", "id": "complete_viewing"},
			"has_unsynced_local_edits": false,
		})
		gotSynced, _ := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{"draft_id": draft.DraftID})
		syncedRef := gotSynced["focus_ref"].(map[string]any)["focus_ref"].(string)

		f.advanceClock(31 * time.Second)
		staleResp, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-stale-ttl",
			"focus_ref":    syncedRef,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing|scheduled->viewed|Expired]]",
			}},
		})
		if !isErr || staleResp["code"] != mcpserver.ErrCodeFocusRefStale {
			t.Fatalf("expected 409 FOCUS_REF_STALE after TTL, got isErr=%v resp=%v", isErr, staleResp)
		}
	})

	t.Run("ce17_fenced_target_returns_focus_target_drifted_and_unrelated_edit_merges", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_ce17")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		_, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})
		aliceWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, "channel=drafts&draft_id="+draft.DraftID)
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_ce17",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      120,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})

		agentSess := f.connectMCP(t, http.Header{server.HeaderDelegationToken: []string{token}}, nil)
		got, _ := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{"draft_id": draft.DraftID})
		focusRef := got["focus_ref"].(map[string]any)["focus_ref"].(string)

		// Human edits unrelated intro text via delta -> agent patch on base_rev=1 still merges cleanly!
		aliceHdrs := http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}
		introIdx := strings.Index(sampleProcessMarkdown, "Intro text")
		status, body := doDirectREST(t, f.ts.URL, http.MethodPost, "/api/v1/drafts/"+draft.DraftID+"/deltas", aliceHdrs, map[string]any{
			"expected_rev": draft.DraftRev,
			"operation_id": "human-intro-delta",
			"changes":      []map[string]any{{"from": introIdx, "to": introIdx + len("Intro text"), "insert": "Updated intro"}},
		})
		if status != http.StatusOK {
			t.Fatalf("human delta failed: %d %s", status, body)
		}

		merged, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"operation_id": "op-ce17-merge",
			"focus_ref":    focusRef,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer|Complete Viewing]]",
			}},
		})
		if isErr {
			t.Fatalf("expected unrelated intro edit to merge cleanly, got %v", merged)
		}
		mergedRev := uint64(merged["draft_rev"].(float64))

		// Issue fresh focus_ref, then human wraps transition in a Markdown code fence -> 409 FOCUS_TARGET_DRIFTED.
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_ce17",
			"draft_id":          draft.DraftID,
			"draft_rev":         mergedRev,
			"cursor_utf16":      120,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})
		got2, _ := callDraftToolJSON(t, agentSess, "erya_draft_get", map[string]any{"draft_id": draft.DraftID})
		focusRef2 := got2["focus_ref"].(map[string]any)["focus_ref"].(string)

		fencedMD := strings.Replace(
			merged["content_markdown"].(string),
			"[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer|Complete Viewing]]",
			"```\n[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent#match:customer|Complete Viewing]]\n```",
			1,
		)
		status, body = doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts/"+draft.DraftID, aliceHdrs, map[string]any{
			"expected_rev":     mergedRev,
			"content_markdown": fencedMD,
		})
		if status != http.StatusOK {
			t.Fatalf("fence put failed: %d %s", status, body)
		}
		fencedErr, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     mergedRev,
			"operation_id": "op-ce17-fenced",
			"focus_ref":    focusRef2,
			"operations": []map[string]any{{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing|scheduled->viewed|Bypass Fence]]",
			}},
		})
		if !isErr || fencedErr["code"] != mcpserver.ErrCodeFocusTargetDrifted {
			t.Fatalf("expected 409 FOCUS_TARGET_DRIFTED when target is fenced, got isErr=%v resp=%v", isErr, fencedErr)
		}
	})
}

func TestDraftMCP_ResourcesAndSubscriptionBridge(t *testing.T) {
	t.Parallel()
	f := newDraftTestFixture(t, "ws_bridge")
	draft1 := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
	draft2 := f.createDraft(t, "user:alice", "process:renewal", sampleProcessMarkdown)

	// Single-draft delegation scoped strictly to draft1.
	_, token1 := f.issueDelegation(t, "user:alice", "agent:copilot", draft1.DraftID, "", []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
	})

	updatesCh := make(chan string, 16)
	agentSess := f.connectMCP(t, http.Header{
		server.HeaderDelegationToken: []string{token1},
	}, func(uri string) {
		updatesCh <- uri
	})

	// Subscribe to authorized draft1 and active drafts.
	draft1URI := "erya://ws_bridge/drafts/" + draft1.DraftID
	draft2URI := "erya://ws_bridge/drafts/" + draft2.DraftID
	activeURI := "erya://ws_bridge/drafts/active"

	if err := agentSess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: draft1URI}); err != nil {
		t.Fatalf("Subscribe(draft1) failed: %v", err)
	}
	if err := agentSess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: activeURI}); err != nil {
		t.Fatalf("Subscribe(active) failed: %v", err)
	}
	// Subscribing to unauthorized draft2 MUST be rejected.
	if err := agentSess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: draft2URI}); err == nil {
		t.Fatalf("expected Subscribe(draft2) to fail for single-draft delegation")
	}

	// Reading erya://ws_bridge/drafts/active returns ONLY draft1.
	activeRes, err := agentSess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: activeURI})
	if err != nil {
		t.Fatalf("ReadResource(active): %v", err)
	}
	var activePayload map[string]any
	if err := json.Unmarshal([]byte(activeRes.Contents[0].Text), &activePayload); err != nil {
		t.Fatalf("decode active resource: %v", err)
	}
	activeDrafts, _ := activePayload["drafts"].([]any)
	if len(activeDrafts) != 1 || activeDrafts[0].(map[string]any)["draft_id"] != draft1.DraftID {
		t.Fatalf("expected only draft1 in active resource, got %v", activeDrafts)
	}

	// Reading erya://ws_bridge/drafts/{draft1.DraftID} succeeds and returns draft1 with canonical_uri.
	singleRes, err := agentSess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: draft1URI})
	if err != nil {
		t.Fatalf("ReadResource(draft1): %v", err)
	}
	var singlePayload map[string]any
	if err := json.Unmarshal([]byte(singleRes.Contents[0].Text), &singlePayload); err != nil {
		t.Fatalf("decode single draft resource: %v", err)
	}
	if singlePayload["draft_id"] != draft1.DraftID || singlePayload["canonical_uri"] != draft1URI {
		t.Fatalf("unexpected single draft resource payload: %v", singlePayload)
	}

	// Updating unauthorized draft2 MUST NOT emit any notification to agentSess!
	aliceHdrs := http.Header{
		server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
		server.HeaderIdentityID:    []string{"user:alice"},
	}
	status, body := doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts/"+draft2.DraftID, aliceHdrs, map[string]any{
		"expected_rev":     draft2.DraftRev,
		"content_markdown": sampleProcessMarkdown + "\n# renewal edit\n",
	})
	if status != http.StatusOK {
		t.Fatalf("update draft2 failed: %d %s", status, body)
	}

	// Updating authorized draft1 MUST notify both draft1URI and activeURI.
	status, body = doDirectREST(t, f.ts.URL, http.MethodPut, "/api/v1/drafts/"+draft1.DraftID, aliceHdrs, map[string]any{
		"expected_rev":     draft1.DraftRev,
		"content_markdown": sampleProcessMarkdown + "\n# lease edit\n",
	})
	if status != http.StatusOK {
		t.Fatalf("update draft1 failed: %d %s", status, body)
	}

	seen := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(seen) < 2 {
		select {
		case u := <-updatesCh:
			if u == draft2URI {
				t.Fatalf("leaked notification for unauthorized draft2: %s", u)
			}
			seen[u] = true
		case <-deadline:
			t.Fatalf("timed out waiting for draft1 + active notifications; got %v", seen)
		}
	}
	if !seen[draft1URI] || !seen[activeURI] {
		t.Fatalf("expected both %s and %s, got %v", draft1URI, activeURI, seen)
	}
}

// TestDraftMCP_Adversarial covers all 5 adversarial probes for Slice 068:
// - Probe 1 (Sibling Entrypoints & Concurrency): concurrent_awareness_and_mcp_reads_race_free
// - Probe 2 (Shared Container, Key-Space & Quota Collision): single_draft_isolation_and_multi_tab_and_cross_user_tab_collision
// - Probe 3 (Independent Oracles & Lifecycle Survival): awareness_pure_in_memory_and_snapshot_immutability
// - Probe 4 (Fault-Rollback Purity, Revocation & Context Switch): revocation_agent_ws_spoof_and_failed_patch_purity
// - Probe 5 (Zero-Bypass External Seam & Production Assembly): foreign_workspace_uri_and_unbonded_agent_boundary
func TestDraftMCP_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("single_draft_isolation_and_multi_tab_and_cross_user_tab_collision", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_adv2")
		draft1 := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		draft2 := f.createDraft(t, "user:alice", "process:renewal", sampleProcessMarkdown)
		bobDraft := f.createDraft(t, "user:bob", "process:lease", sampleProcessMarkdown)

		// Alice opens tab_01 on draft1 and tab_02 on draft2; Bob ALSO opens tab_01 on bobDraft (identical session ID!).
		aliceWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, "channel=drafts")
		bobWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:bob"},
		}, "channel=drafts")

		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_01",
			"draft_id":          draft1.DraftID,
			"draft_rev":         draft1.DraftRev,
			"cursor_utf16":      10,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})
		f.advanceClock(time.Second)
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_02",
			"draft_id":          draft2.DraftID,
			"draft_rev":         draft2.DraftRev,
			"cursor_utf16":      20,
			"focused_target":    map[string]any{"kind": "transition", "id": "sign_failed"},
		})
		sendAwarenessUpdateAndWaitAck(t, bobWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_01", // Same raw session ID as Alice!
			"draft_id":          bobDraft.DraftID,
			"draft_rev":         bobDraft.DraftRev,
			"cursor_utf16":      99,
			"focused_target":    map[string]any{"kind": "state", "id": "viewed"},
		})

		// Alice's full user MCP session sees both tabs accurately bound to their respective drafts, with draft2 pinned above draft1 (newer awareness).
		aliceSess := f.connectMCP(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, nil)
		aliceList, isErr := callDraftToolJSON(t, aliceSess, "erya_draft_list", map[string]any{})
		if isErr {
			t.Fatalf("alice erya_draft_list failed: %v", aliceList)
		}
		aDrafts := aliceList["drafts"].([]any)
		if len(aDrafts) != 2 {
			t.Fatalf("expected 2 alice drafts, got %d", len(aDrafts))
		}
		if aDrafts[0].(map[string]any)["draft_id"] != draft2.DraftID {
			t.Fatalf("expected newer online draft2 pinned first, got %v", aDrafts[0])
		}
		aliceGet1, _ := callDraftToolJSON(t, aliceSess, "erya_draft_get", map[string]any{"draft_id": draft1.DraftID})
		f1 := aliceGet1["focus_ref"].(map[string]any)
		if f1["editor_session_id"] != "tab_01" || f1["target"].(map[string]any)["id"] != "complete_viewing" {
			t.Fatalf("alice tab_01 was clobbered by bob tab_01: %v", f1)
		}
		aliceGet2, _ := callDraftToolJSON(t, aliceSess, "erya_draft_get", map[string]any{"draft_id": draft2.DraftID})
		f2 := aliceGet2["focus_ref"].(map[string]any)
		if f2["editor_session_id"] != "tab_02" || f2["target"].(map[string]any)["id"] != "sign_failed" {
			t.Fatalf("alice tab_02 mismatch: %v", f2)
		}

		// CE-15: Single-draft delegated agent (draft1 only) MUST see zero trace of draft2 or tab_02.
		_, singleTok := f.issueDelegation(t, "user:alice", "agent:copilot", draft1.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
		})
		agentSess := f.connectMCP(t, http.Header{server.HeaderDelegationToken: []string{singleTok}}, nil)
		agentList, isErr := callDraftToolJSON(t, agentSess, "erya_draft_list", map[string]any{})
		if isErr {
			t.Fatalf("agent erya_draft_list failed: %v", agentList)
		}
		if list := agentList["drafts"].([]any); len(list) != 1 || list[0].(map[string]any)["draft_id"] != draft1.DraftID {
			t.Fatalf("single-draft delegation leaked drafts: %v", list)
		}
		activeRes, err := agentSess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "erya://ws_adv2/drafts/active"})
		if err != nil {
			t.Fatalf("agent ReadResource(active): %v", err)
		}
		if strings.Contains(activeRes.Contents[0].Text, draft2.DraftID) || strings.Contains(activeRes.Contents[0].Text, "tab_02") {
			t.Fatalf("active drafts resource leaked draft2/tab_02: %s", activeRes.Contents[0].Text)
		}
		// Direct read of draft2 fails.
		if _, err := agentSess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "erya://ws_adv2/drafts/" + draft2.DraftID}); err == nil {
			t.Fatalf("expected ReadResource(draft2) to be denied")
		}
		// Passing Alice's focus_ref for draft2 while targeting draft1 returns 409 FOCUS_REF_STALE.
		crossRef, isErr := callDraftToolJSON(t, agentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft1.DraftID,
			"base_rev":     draft1.DraftRev,
			"operation_id": "op-cross-ref",
			"focus_ref":    f2["focus_ref"].(string),
			"operations":   []map[string]any{{"op": "replace_primitive", "new_markdown": "[[state:viewed|X]]"}},
		})
		if !isErr || crossRef["code"] != mcpserver.ErrCodeFocusRefStale {
			t.Fatalf("expected 409 FOCUS_REF_STALE on cross-draft focus_ref, got isErr=%v resp=%v", isErr, crossRef)
		}
	})

	t.Run("awareness_pure_in_memory_and_snapshot_immutability", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_adv3")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)

		// Capture EventJournal cursor before awareness updates.
		aliceHdrs := http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}
		beforeStatus, beforePoll := doDirectREST(t, f.ts.URL, http.MethodGet, "/api/v1/events/poll", aliceHdrs, nil)
		if beforeStatus != http.StatusOK {
			t.Fatalf("before events poll failed (%d): %s", beforeStatus, beforePoll)
		}
		var beforeEnv struct {
			NextCursor *uint64 `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(beforePoll), &beforeEnv); err != nil || beforeEnv.NextCursor == nil {
			t.Fatalf("decode before events poll %q: err=%v cursor=%v", beforePoll, err, beforeEnv.NextCursor)
		}

		aliceWS := f.dialAwarenessWS(t, aliceHdrs, "channel=drafts&draft_id="+draft.DraftID)
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_mem",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      120,
			"focused_target":    map[string]any{"kind": "transition", "id": "complete_viewing"},
		})

		// Independent oracle: EventJournalActor MUST have zero new records from awareness_update.
		afterStatus, afterPoll := doDirectREST(t, f.ts.URL, http.MethodGet, "/api/v1/events/poll", aliceHdrs, nil)
		if afterStatus != http.StatusOK {
			t.Fatalf("after events poll failed (%d): %s", afterStatus, afterPoll)
		}
		var afterEnv struct {
			NextCursor *uint64 `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(afterPoll), &afterEnv); err != nil || afterEnv.NextCursor == nil {
			t.Fatalf("decode after events poll %q: err=%v cursor=%v", afterPoll, err, afterEnv.NextCursor)
		}
		if *beforeEnv.NextCursor != *afterEnv.NextCursor {
			t.Fatalf("awareness_update polluted L2 EventJournalActor: before=%d after=%d", *beforeEnv.NextCursor, *afterEnv.NextCursor)
		}

		// Snapshot immutability: resolve before and after tab switches focus.
		snaps := f.srv.AwarenessHub().IssueFocusSnapshots("user:alice", draft.DraftID)
		if len(snaps) != 1 {
			t.Fatalf("expected 1 snapshot, got %d", len(snaps))
		}
		origRef := snaps[0].FocusRef
		sendAwarenessUpdateAndWaitAck(t, aliceWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "tab_mem",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      250,
			"focused_target":    map[string]any{"kind": "transition", "id": "sign_failed"},
		})
		resolved, err := f.srv.AwarenessHub().ResolveFocusRef("user:alice", origRef)
		if err != nil {
			t.Fatalf("ResolveFocusRef failed: %v", err)
		}
		if resolved.Target == nil || resolved.Target.ID != "complete_viewing" || resolved.CursorUTF16 != 120 {
			t.Fatalf("issued focus_ref was mutated by later awareness_update: %+v", resolved)
		}
	})

	t.Run("revocation_agent_ws_spoof_and_failed_patch_purity", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_adv4")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)
		cred, token := f.issueDelegation(t, "user:alice", "agent:copilot", draft.DraftID, "", []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		})

		// Agent trying to spoof human awareness_update over WS MUST be rejected.
		agentWS := f.dialAwarenessWS(t, http.Header{
			server.HeaderPrincipalKind:   []string{string(protocol.PrincipalAgent)},
			server.HeaderIdentityID:      []string{"agent:copilot"},
			server.HeaderDelegationToken: []string{token},
		}, "channel=drafts&draft_id="+draft.DraftID)
		errFrame := sendAwarenessUpdateAndWaitAck(t, agentWS, map[string]any{
			"type":              "awareness_update",
			"editor_session_id": "spoof_tab",
			"draft_id":          draft.DraftID,
			"draft_rev":         draft.DraftRev,
			"cursor_utf16":      10,
		})
		if errFrame["kind"] != string(server.FrameAwarenessError) || errFrame["code"] != "FORBIDDEN" {
			t.Fatalf("expected awareness_error FORBIDDEN for agent WS spoof, got %v", errFrame)
		}
		if summary := f.srv.AwarenessHub().DraftAwareness("user:alice", draft.DraftID); summary.Online {
			t.Fatalf("spoofed agent awareness polluted hub: %+v", summary)
		}

		// Connect a LIVE MCP session before revocation and verify failed-patch purity directly against committed state.
		liveAgentSess := f.connectMCP(t, http.Header{
			server.HeaderDelegationToken: []string{token},
		}, nil)
		failedPatch, isErr := callDraftToolJSON(t, liveAgentSess, "erya_draft_patch", map[string]any{
			"draft_id":     draft.DraftID,
			"base_rev":     draft.DraftRev,
			"focus_ref":    "fref_nonexistent_stale",
			"operation_id": "op-failed-purity",
			"operations": []any{map[string]any{
				"op":           "replace_primitive",
				"new_markdown": "[[transition:complete_viewing(scheduled->viewed)@on:type:ViewingEvent|Must Not Commit]]",
			}},
		})
		if !isErr || failedPatch["code"] != mcpserver.ErrCodeFocusRefStale {
			t.Fatalf("expected 409 FOCUS_REF_STALE on failed patch, got isErr=%v resp=%v", isErr, failedPatch)
		}
		aliceHdrs := http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}
		getStatus, getBody := doDirectREST(t, f.ts.URL, http.MethodGet, "/api/v1/drafts/"+draft.DraftID, aliceHdrs, nil)
		if getStatus != http.StatusOK {
			t.Fatalf("verify committed draft after failed patch: %d %s", getStatus, getBody)
		}
		var committed collab.UserDraft
		if err := json.Unmarshal([]byte(getBody), &committed); err != nil {
			t.Fatalf("decode committed draft: %v", err)
		}
		if committed.DraftRev != draft.DraftRev || committed.ContentMarkdown != draft.ContentMarkdown {
			t.Fatalf("failed patch mutated committed draft: rev=%d want=%d", committed.DraftRev, draft.DraftRev)
		}

		// Revoke delegation mid-session -> BOTH the live session AND a fresh connection fail closed.
		if _, err := f.delStore.RevokeDelegation(context.Background(), "user:alice", cred.DelegationID, f.currentNow()); err != nil {
			t.Fatalf("RevokeDelegation: %v", err)
		}
		if res, callErr := liveAgentSess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "erya_draft_get",
			Arguments: map[string]any{"draft_id": draft.DraftID},
		}); callErr == nil && (res == nil || !res.IsError) {
			t.Fatalf("expected live MCP session to fail closed after delegation revocation, got res=%+v", res)
		}
		agentClient := mcp.NewClient(&mcp.Implementation{Name: "revoked-agent", Version: "1.0"}, nil)
		httpClient := &http.Client{
			Transport: &headerInjectRoundTripper{
				base: f.ts.Client().Transport,
				headers: http.Header{
					server.HeaderDelegationToken: []string{token},
				},
			},
		}
		if _, err := agentClient.Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint:   f.ts.URL + "/mcp",
			HTTPClient: httpClient,
		}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"}); err == nil {
			t.Fatalf("expected revoked delegation token to fail MCP connect")
		}
	})

	t.Run("foreign_workspace_uri_and_unbonded_agent_boundary", func(t *testing.T) {
		t.Parallel()
		f := newDraftTestFixture(t, "ws_local")
		draft := f.createDraft(t, "user:alice", "process:lease", sampleProcessMarkdown)

		// Unbonded agent (no delegation token) is rejected on erya_draft_list and draft resources.
		unbondedSess := f.connectMCP(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalAgent)},
			server.HeaderIdentityID:    []string{"agent:copilot"},
			server.HeaderOnBehalfOf:    []string{"user:alice"}, // spoofed header must be ignored
		}, nil)
		listErr, isErr := callDraftToolJSON(t, unbondedSess, "erya_draft_list", map[string]any{})
		if !isErr || listErr["code"] != server.ErrCodeDelegationRequired {
			t.Fatalf("expected DELEGATION_REQUIRED for unbonded agent, got isErr=%v resp=%v", isErr, listErr)
		}
		if _, err := unbondedSess.ReadResource(context.Background(), &mcp.ReadResourceParams{
			URI: "erya://ws_local/drafts/" + draft.DraftID,
		}); err == nil {
			t.Fatalf("expected unbonded agent ReadResource to fail")
		}

		// Foreign workspace URI rejected with WORKSPACE_MISMATCH even for valid human user.
		aliceSess := f.connectMCP(t, http.Header{
			server.HeaderPrincipalKind: []string{string(protocol.PrincipalUser)},
			server.HeaderIdentityID:    []string{"user:alice"},
		}, nil)
		_, err := aliceSess.ReadResource(context.Background(), &mcp.ReadResourceParams{
			URI: "erya://ws_foreign/drafts/active",
		})
		if err == nil || !strings.Contains(err.Error(), domain.URIErrCodeWorkspaceMismatch) {
			t.Fatalf("expected WORKSPACE_MISMATCH for foreign workspace URI, got %v", err)
		}
	})

	t.Run("concurrent_awareness_and_mcp_reads_race_free", func(t *testing.T) {
		t.Parallel()
		hub := server.NewAwarenessHub(30*time.Second, nil)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sid := "tab_race"
				for j := 0; j < 20; j++ {
					_ = hub.Update("user:alice", server.AwarenessUpdate{
						EditorSessionID: sid,
						DraftID:         "drf_race",
						DraftRev:        uint64(j + 1),
						CursorUTF16:     idx*10 + j,
						FocusedTarget:   &server.FocusTarget{Kind: collab.PrimitiveTransition, ID: "complete_viewing"},
					})
					snaps := hub.IssueFocusSnapshots("user:alice", "drf_race")
					if len(snaps) > 0 {
						_, _ = hub.ResolveFocusRef("user:alice", snaps[0].FocusRef)
					}
					_ = hub.DraftAwareness("user:alice", "drf_race")
					if j%5 == 0 {
						hub.RemoveSession("user:alice", sid)
					}
				}
			}(i)
		}
		wg.Wait()
	})
}

func findOutlineFingerprint(t *testing.T, draftResp map[string]any, kind, id string) string {
	t.Helper()
	outline, ok := draftResp["outline"].([]any)
	if !ok {
		t.Fatalf("missing outline in draft response: %v", draftResp)
	}
	for _, item := range outline {
		m, _ := item.(map[string]any)
		if m["kind"] == kind && m["id"] == id {
			fp, _ := m["fingerprint"].(string)
			if fp != "" {
				return fp
			}
		}
	}
	t.Fatalf("primitive (%s, %s) not found in outline %v", kind, id, outline)
	return ""
}
