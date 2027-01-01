package mcpserver_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	overlayMCPPath     = "/api/v1/overlays"
	overlayMCPSpace    = "/batch"
	overlayMCPNeighbor = "/batch-neighbor"
	overlayMCPOwner    = "user:owner"
	overlayMCPWriter   = "user:writer"
	overlayMCPAgent    = "agent:importer"
)

type overlayArgs = map[string]any

type overlayRPCReply struct {
	ID    int `json:"id"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result json.RawMessage `json:"result"`
}

type overlayToolResult struct {
	IsError bool `json:"isError"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func overlayJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func overlayDecode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode overlay response %s: %v", raw, err)
	}
	return v
}

func overlayHTTPRequest(t *testing.T, h http.Handler, hdr http.Header, method, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
	for key, values := range hdr {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func overlayRPC(t *testing.T, h http.Handler, hdr http.Header, method, name string, args []byte) overlayRPCReply {
	t.Helper()
	hdr = hdr.Clone()
	hdr.Set("Accept", "application/json, text/event-stream")
	hdr.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion20260728)
	hdr.Set("Mcp-Method", method)
	params := `{"_meta":` + meta20260728JSON
	if name != "" {
		hdr.Set("Mcp-Name", name)
		params += fmt.Sprintf(`,"name":%q,"arguments":%s`, name, args)
	}
	payload := fmt.Appendf(nil, `{"jsonrpc":"2.0","id":94,"method":%q,"params":%s}}`, method, params)
	rec := overlayHTTPRequest(t, h, hdr, http.MethodPost, "/mcp", payload)
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadRequest {
		t.Fatalf("%s %s: MCP HTTP %d: %s", method, name, rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		raw = ""
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok && strings.TrimSpace(data) != "" {
				raw = data
				break
			}
		}
	}
	resp := overlayDecode[overlayRPCReply](t, []byte(raw))
	if resp.ID != 94 || (resp.Error == nil) == (len(resp.Result) == 0) || (rec.Code == http.StatusBadRequest && resp.Error == nil) {
		t.Fatalf("%s %s: invalid JSON-RPC response: %s", method, name, raw)
	}
	return resp
}

func overlayCall(t *testing.T, h http.Handler, hdr http.Header, tool string, args overlayArgs) overlayRPCReply {
	t.Helper()
	return overlayRPC(t, h, hdr, "tools/call", tool, overlayJSON(t, args))
}

func (r overlayRPCReply) unknown(tool string) bool {
	return r.Error != nil && r.Error.Code == -32602 && r.Error.Message == fmt.Sprintf("unknown tool %q", tool)
}

func (r overlayRPCReply) text(t *testing.T, wantError bool) []byte {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("unexpected JSON-RPC error %d: %s", r.Error.Code, r.Error.Message)
	}
	result := overlayDecode[overlayToolResult](t, r.Result)
	if result.IsError != wantError || len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("want one text result with isError=%v; got %s", wantError, r.Result)
	}
	return []byte(result.Content[0].Text)
}

func (r overlayRPCReply) requireError(t *testing.T, code string) {
	t.Helper()
	got := overlayDecode[server.APIError](t, r.text(t, true))
	if got.Code != code || got.Message == "" {
		t.Fatalf("tool error = %+v, want %s and a message", got, code)
	}
}

type overlayToolSchema struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"inputSchema"`
}

func overlayMCPTools(t *testing.T, h http.Handler, hdr http.Header) []overlayToolSchema {
	t.Helper()
	r := overlayRPC(t, h, hdr, "tools/list", "", nil)
	if r.Error != nil {
		t.Fatalf("tools/list: %+v", r.Error)
	}
	page := overlayDecode[struct {
		Tools      []overlayToolSchema `json:"tools"`
		NextCursor string              `json:"nextCursor"`
	}](t, r.Result)
	if len(page.Tools) == 0 || page.NextCursor != "" {
		t.Fatalf("expected a complete nonempty tools/list result, got %s", r.Result)
	}
	var overlays []overlayToolSchema
	for _, tool := range page.Tools {
		if strings.HasPrefix(tool.Name, "overlay_") {
			overlays = append(overlays, tool)
		}
	}
	return overlays
}

func overlayPending(t *testing.T, h http.Handler, hdr http.Header, tool string, r overlayRPCReply) {
	t.Helper()
	// Run the actual tool call first. A partial registration or any failure
	// from a registered tool must reach the assertions below.
	if r.unknown(tool) && len(overlayMCPTools(t, h, hdr)) == 0 {
		t.Fatalf("overlay tool %q is not registered", tool)
	}
}

type overlayMCPFixture struct {
	h       http.Handler
	store   collab.Store
	overlay collab.OverlayStore
	owner   http.Header
	now     time.Time
}

func newOverlayMCPFixture(t *testing.T) *overlayMCPFixture {
	t.Helper()
	cluster, err := actorhost.NewMemCluster(overlayMCPOwner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	store, err := collab.OpenSQLiteStore(t.Context(), filepath.Join(t.TempDir(), "overlay.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		CollabStore: store, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	f := &overlayMCPFixture{h: srv.Handler(), store: store, overlay: store.(collab.OverlayStore), now: now,
		owner: http.Header{server.HeaderPrincipalKind: {string(protocol.PrincipalUser)}, server.HeaderIdentityID: {overlayMCPOwner}},
	}
	f.rest(t, http.MethodPut, "/api/v1/agents/ceilings", http.StatusOK, overlayArgs{
		"agent_id": overlayMCPAgent, "max_perm": domain.PermRead | domain.PermWrite,
		"allowed_prefixes": []string{overlayMCPSpace, overlayMCPNeighbor, "/readonly", "/autopilot"},
	})
	return f
}

func (f *overlayMCPFixture) rest(t *testing.T, method, path string, want int, body any) []byte {
	t.Helper()
	var raw []byte
	if body != nil {
		raw = overlayJSON(t, body)
	}
	rec := overlayHTTPRequest(t, f.h, f.owner, method, path, raw)
	if rec.Code != want {
		t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func (f *overlayMCPFixture) space(t *testing.T, path string, mode domain.AgentMode) {
	t.Helper()
	f.rest(t, http.MethodPost, "/api/v1/spaces", http.StatusCreated, overlayArgs{"space_path": path})
	f.rest(t, http.MethodPut, "/api/v1/spaces/grants", http.StatusOK, overlayArgs{
		"space_path": path, "subject_id": overlayMCPWriter, "perm_mask": domain.PermRead | domain.PermWrite,
	})
	f.rest(t, http.MethodPut, "/api/v1/spaces/mode", http.StatusOK, overlayArgs{"space_path": path, "explicit_mode": mode})
}

func (f *overlayMCPFixture) agent(t *testing.T, prefix, draftID string, scopes ...collab.DelegationScope) http.Header {
	t.Helper()
	issued, err := f.store.(collab.DelegationStore).CreateDelegation(t.Context(), collab.CreateDelegationRequest{
		OwnerUserID: overlayMCPWriter, AgentID: overlayMCPAgent, SpacePrefix: prefix, DraftID: draftID,
		Scopes: scopes, Now: f.now, ExpiresAt: f.now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("issue test delegation: %v", err)
	}
	return http.Header{server.HeaderDelegationToken: {issued.Token}}
}

func (f *overlayMCPFixture) seed(t *testing.T, path string, batches ...[]domain.OverlayItem) server.OverlayDetail {
	t.Helper()
	out := overlayDecode[server.OverlayDetail](t, f.rest(t, http.MethodPost, overlayMCPPath, http.StatusCreated, overlayArgs{
		"space_path": path, "title": "REST fixture overlay",
	}))
	if err := domain.ValidateOverlayID(out.OverlayID); err != nil || out.Status != domain.OverlayDraft {
		t.Fatalf("invalid overlay fixture: %+v (%v)", out, err)
	}
	for i, items := range batches {
		v := overlayDecode[domain.OverlayRevision](t, f.rest(t, http.MethodPost, overlayMCPPath+"/"+out.OverlayID+"/items:batch", http.StatusCreated, overlayArgs{
			"items": items, "expected_overlay_rev": i,
		}))
		if v.Rev != uint64(i+1) {
			t.Fatalf("fixture revision: %+v", v)
		}
		out.CurrentRev = v.Rev
	}
	return out
}

func (f *overlayMCPFixture) base(t *testing.T, path string) [2][]byte {
	t.Helper()
	state := f.rest(t, http.MethodPost, "/api/v1/spaces/query", http.StatusOK, overlayArgs{"space_path": path, "kind": space.QueryRawState})
	if s := overlayDecode[space.QuerySpaceResp](t, state).State; s == nil || s.SpacePath != path {
		t.Fatalf("invalid base state for %s: %s", path, state)
	}
	return [2][]byte{state, f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)}
}

func (f *overlayMCPFixture) requireUnchangedBase(t *testing.T, path string, before [2][]byte) {
	t.Helper()
	after := f.base(t, path)
	for i, name := range []string{"space ledger", "catalog"} {
		if !bytes.Equal(before[i], after[i]) {
			t.Errorf("%s changed: before=%s after=%s", name, before[i], after[i])
		}
	}
}

func overlayEntityItem(path, id string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
		EntityID: id, OwnerSpacePath: path, ObjectKind: domain.ObjectKindEntity,
	}}
}

func overlayWikiItem(id, markdown string, version uint64) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
		EntityID: id, ContentMarkdown: markdown, BaseVersion: version,
	}}
}

func overlayEvidenceItems(entityID string) []domain.OverlayItem {
	const obsID = "obs:imported-alpha"
	return []domain.OverlayItem{
		{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: overlayMCPSpace, Version: 1,
		}},
		{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{
			Name: "imported", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "subject", EntityKind: "person"}},
			Lifecycle: domain.LifecycleActive, OriginSpace: overlayMCPSpace, Version: 1,
		}},
		{Kind: domain.ItemObservation, Observation: &domain.Observation{
			ID: obsID, SpacePath: overlayMCPSpace, SourceID: "source:import", SourceKind: domain.SourceDirectRecord,
			Excerpt: "Alpha was imported.", Author: overlayAgentPrincipal(),
		}},
		{Kind: domain.ItemMention, Mention: &domain.ScopedMention{
			ID: entityID, ObsID: obsID, EntityKind: "person", SurfaceText: "Alpha",
		}},
		{Kind: domain.ItemClaim, Claim: &domain.Claim{
			ID: "claim:imported-alpha", ObsID: obsID, Predicate: "imported", ArgMentionIDs: []string{entityID},
			Polarity: domain.PolarityPositive, Author: overlayAgentPrincipal(),
		}},
	}
}

func TestMCPOverlayTools_HappyPaths(t *testing.T) {
	t.Parallel()
	t.Run("mcp_agent_batch_import_eval_describe_comment_and_submit_review", testOverlayBatchReview)
	t.Run("mcp_agent_working_discard_revisions_diff_rollback_and_discard", testOverlayWorkingHistory)
}

func testOverlayBatchReview(t *testing.T) {
	t.Parallel()
	f := newOverlayMCPFixture(t)
	f.space(t, overlayMCPSpace, domain.AgentModeReviewRequired)
	agent := f.agent(t, overlayMCPSpace, "", collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish)
	before := f.base(t, overlayMCPSpace)
	const title, alpha, beta = "Import quarterly notes", "entity:alpha", "entity:beta"
	const markdown, description = "# Alpha\n\nImported notes.", "## Import notes\nReviewed both batches."
	create := overlayCall(t, f.h, agent, "overlay_create", overlayArgs{"space_path": overlayMCPSpace, "title": title})
	overlayPending(t, f.h, agent, "overlay_create", create)
	fresh := overlayDecode[server.OverlayDetail](t, create.text(t, false))
	if err := domain.ValidateOverlayID(fresh.OverlayID); err != nil || fresh.Status != domain.OverlayDraft ||
		fresh.CurrentRev != 0 || fresh.Title != title || fresh.SpacePath != overlayMCPSpace || fresh.AuthorPrincipal != overlayAgentPrincipal() {
		t.Fatalf("created overlay = %+v, invalid ID: %v", fresh, err)
	}
	id := fresh.OverlayID
	call := func(name string, args overlayArgs) []byte {
		t.Helper()
		args["overlay_id"] = id
		return overlayCall(t, f.h, agent, name, args).text(t, false)
	}
	list := overlayDecode[[]server.OverlayDetail](t, overlayCall(t, f.h, agent, "overlay_list", overlayArgs{
		"space_path": overlayMCPSpace, "status": "DRAFT",
	}).text(t, false))
	if len(list) != 1 || list[0].OverlayID != id {
		t.Fatalf("draft list = %+v, want only %s", list, id)
	}
	batches := [][]domain.OverlayItem{
		{overlayEntityItem(overlayMCPSpace, alpha)},
		append([]domain.OverlayItem{overlayEntityItem(overlayMCPSpace, beta), overlayWikiItem(alpha, markdown, 0)}, overlayEvidenceItems(alpha)...),
	}
	itemCount := 0
	for _, items := range batches {
		itemCount += len(items)
		staged := overlayDecode[map[string]int](t, call("overlay_batch_write", overlayArgs{"items": items, "stage_only": true}))
		if staged["staged"] != len(items) {
			t.Fatalf("staged = %v, want %d", staged, len(items))
		}
	}
	dirty := overlayDecode[server.OverlayDetail](t, call("overlay_get", overlayArgs{}))
	if dirty.CurrentRev != 0 || dirty.RevisionCount != 0 || !dirty.HasWorkingChanges || dirty.WorkingItemCount != itemCount {
		t.Fatalf("staged batches unexpectedly committed or lost items: %+v", dirty)
	}
	v1 := overlayDecode[domain.OverlayRevision](t, call("overlay_checkpoint", overlayArgs{"expected_overlay_rev": 0, "summary": "checkpoint both batches"}))
	if v1.Rev != 1 || v1.ParentRev != 0 || v1.ItemCount != itemCount || v1.Summary != "checkpoint both batches" {
		t.Fatalf("first checkpoint = %+v", v1)
	}
	entity := overlayDecode[struct {
		Status   string `json:"overlay_status"`
		Markdown string `json:"content_markdown"`
	}](t, call("overlay_entity_get", overlayArgs{"entity_id": alpha, "rev": 1}))
	if entity.Status != "ADDED" || entity.Markdown != markdown {
		t.Fatalf("overlay entity = %+v", entity)
	}
	eval := overlayDecode[struct {
		Snapshot    *domain.EvalSnapshot    `json:"snapshot"`
		Truncated   bool                    `json:"truncated"`
		Diagnostics []json.RawMessage       `json:"static_diagnostics"`
		FactDiff    []domain.FactStatusDiff `json:"fact_status_diff"`
	}](t, call("overlay_eval", overlayArgs{"rev": 1, "max_created_facts": 100}))
	if eval.Snapshot == nil || eval.Truncated || len(eval.Diagnostics) != 0 {
		t.Fatalf("unexpected dry run: %+v", eval)
	}
	wantFact := fmt.Sprintf(`imported(%q)`, alpha)
	if !slices.ContainsFunc(eval.FactDiff, func(fact domain.FactStatusDiff) bool {
		return fact.FactKey == wantFact && fact.BeforeStatus == domain.StatusUnknown && fact.AfterStatus == domain.StatusSupported &&
			slices.Equal(fact.AddedRoots, []string{"obs:imported-alpha"})
	}) {
		t.Fatalf("dry run did not derive %s from the staged observation: %+v", wantFact, eval.FactDiff)
	}
	graph := overlayDecode[struct {
		Nodes []struct {
			ID          string `json:"entity_id"`
			Status      string `json:"status"`
			WikiChanged bool   `json:"wiki_changed"`
		} `json:"nodes"`
	}](t, call("overlay_graph_diff", overlayArgs{"rev": 1, "diff_only": true, "max_nodes": 10}))
	added := make(map[string]bool)
	for _, node := range graph.Nodes {
		if node.Status != "ADDED" || node.WikiChanged != (node.ID == alpha) {
			t.Fatalf("unexpected diff node: %+v", node)
		}
		added[node.ID] = true
	}
	if len(graph.Nodes) != 2 || !added[alpha] || !added[beta] {
		t.Fatalf("graph diff = %+v, want both staged entities", graph)
	}
	updated := overlayDecode[server.OverlayDetail](t, call("overlay_update_description", overlayArgs{
		"expected_description_version": fresh.DescriptionVersion, "description_markdown": description,
	}))
	if updated.DescriptionVersion != fresh.DescriptionVersion+1 || updated.DescriptionMarkdown != description || updated.CurrentRev != 1 {
		t.Fatalf("updated description = %+v", updated)
	}
	const commentBody = "Checked the source notes."
	comment := overlayDecode[collab.ReviewComment](t, call("overlay_comment_add", overlayArgs{"body": commentBody, "anchor_ref": alpha}))
	if comment.CommentID == "" || comment.TargetID != id || comment.AnchorRef != alpha || comment.Body != commentBody || comment.Resolved {
		t.Fatalf("added comment = %+v", comment)
	}
	resolved := overlayDecode[collab.ReviewComment](t, call("overlay_comment_resolve", overlayArgs{"comment_id": comment.CommentID, "resolved": true}))
	comments := overlayDecode[server.CommentsResp](t, call("overlay_comment_list", overlayArgs{})).Comments
	if resolved.CommentID != comment.CommentID || !resolved.Resolved || len(comments) != 1 ||
		comments[0].CommentID != comment.CommentID || !comments[0].Resolved || comments[0].AnchorRef != alpha {
		t.Fatalf("resolved comment = %+v; persisted list = %+v", resolved, comments)
	}
	pending := overlayDecode[server.OverlayDetail](t, call("overlay_submit_review", overlayArgs{"expected_overlay_rev": 1}))
	if pending.Status != domain.OverlayPendingReview || pending.CurrentRev != 1 || pending.HasWorkingChanges {
		t.Fatalf("submitted overlay = %+v", pending)
	}
	overlayCall(t, f.h, agent, "overlay_apply", overlayArgs{"overlay_id": id, "expected_overlay_rev": 1}).requireError(t, server.ErrCodeOverlayReviewRequired)
	f.requireUnchangedBase(t, overlayMCPSpace, before)
	if _, err := f.store.GetWikiDocument(t.Context(), alpha, 0); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("preapproval Wiki read: %v, want not found", err)
	}

	const inboxPath = "/api/v1/inbox?kind=OVERLAY"
	cards := overlayDecode[server.InboxResp](t, f.rest(t, http.MethodGet, inboxPath, http.StatusOK, nil)).Items
	if len(cards) != 1 || cards[0].Kind != server.InboxOverlay || cards[0].OverlayID != id || cards[0].CurrentRev != 1 ||
		cards[0].UnresolvedCommentCount == nil || *cards[0].UnresolvedCommentCount != 0 {
		t.Fatalf("owner inbox = %+v, want the reviewed revision and no unresolved comments", cards)
	}
	applied := overlayDecode[struct {
		OverlayID         string               `json:"overlay_id"`
		Status            domain.OverlayStatus `json:"status"`
		OperationID       string               `json:"operation_id"`
		AppliedRevisionID uint64               `json:"applied_revision_id"`
	}](t, overlayCall(t, f.h, f.owner, "overlay_apply", overlayArgs{
		"overlay_id": cards[0].OverlayID, "expected_overlay_rev": cards[0].CurrentRev,
		"operation_id": "owner-batch-approval", "apply_summary": "Approve batch from inbox",
	}).text(t, false))
	if applied.OverlayID != id || applied.Status != domain.OverlayApplied || applied.AppliedRevisionID == 0 || applied.OperationID != "owner-batch-approval" {
		t.Fatalf("owner apply = %+v", applied)
	}
	if cards := overlayDecode[server.InboxResp](t, f.rest(t, http.MethodGet, inboxPath, http.StatusOK, nil)).Items; len(cards) != 0 {
		t.Fatalf("applied overlay remains in inbox: %+v", cards)
	}
	catalog := overlayDecode[struct {
		Catalog domain.CatalogState `json:"catalog"`
	}](t, f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)).Catalog
	for _, entityID := range []string{alpha, beta} {
		if entity := catalog.EntityRegistry[entityID]; entity.OwnerSpacePath != overlayMCPSpace {
			t.Fatalf("approved entity %s missing from base catalog: %+v", entityID, entity)
		}
	}
	if wiki, err := f.store.GetWikiDocument(t.Context(), alpha, 0); err != nil || wiki.Version != 1 || wiki.ContentMarkdown != markdown {
		t.Fatalf("approved Wiki = %+v, err=%v", wiki, err)
	}
}

func overlayAgentPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: overlayMCPAgent, OnBehalfOfUser: overlayMCPWriter}
}

func testOverlayWorkingHistory(t *testing.T) {
	t.Parallel()
	f := newOverlayMCPFixture(t)
	f.space(t, overlayMCPSpace, domain.AgentModeAutopilot)
	agent := f.agent(t, overlayMCPSpace, "", collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish)
	const baseEntity, added, abandoned = "entity:baseline", "entity:second", "entity:working-only"
	f.rest(t, http.MethodPost, "/api/v1/entities", http.StatusCreated, overlayArgs{"entity_id": baseEntity, "owner_space_path": overlayMCPSpace})
	baseWiki, err := f.store.PutWikiDocument(t.Context(), 0, collab.WikiDocument{
		EntityID: baseEntity, ContentMarkdown: "# Original", CreatedAt: f.now,
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: overlayMCPOwner},
	})
	if err != nil {
		t.Fatal(err)
	}
	before := f.base(t, overlayMCPSpace)
	created := overlayCall(t, f.h, agent, "overlay_create", overlayArgs{
		"space_path": overlayMCPSpace, "title": "Agent working history overlay",
	})
	overlayPending(t, f.h, agent, "overlay_create", created)
	id := overlayDecode[server.OverlayDetail](t, created.text(t, false)).OverlayID
	call := func(name string, args overlayArgs) overlayRPCReply {
		t.Helper()
		args["overlay_id"] = id
		return overlayCall(t, f.h, agent, name, args)
	}
	workingItem := overlayEntityItem(overlayMCPSpace, abandoned)
	put := call("overlay_working_put", overlayArgs{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: &workingItem}}})
	overlayPending(t, f.h, agent, "overlay_working_put", put)
	if staged := overlayDecode[map[string]int](t, put.text(t, false)); staged["staged"] != 1 {
		t.Fatalf("working put = %v", staged)
	}
	call("overlay_apply", overlayArgs{"expected_overlay_rev": 0}).requireError(t, server.ErrCodeOverlayHasUncommittedWorking)
	call("overlay_working_discard", overlayArgs{}).text(t, false)
	clean := overlayDecode[server.OverlayDetail](t, call("overlay_get", overlayArgs{}).text(t, false))
	if clean.CurrentRev != 0 || clean.HasWorkingChanges || clean.WorkingItemCount != 0 || clean.ItemCount != 0 {
		t.Fatalf("working discard left changes or created a revision: %+v", clean)
	}
	one := overlayWikiItem(baseEntity, "# First version", baseWiki.Version)
	two := overlayWikiItem(baseEntity, "# Second version", baseWiki.Version)
	newEntity := overlayEntityItem(overlayMCPSpace, added)
	v1 := overlayDecode[domain.OverlayRevision](t, call("overlay_batch_write", overlayArgs{
		"expected_overlay_rev": 0, "stage_only": false, "items": []domain.OverlayItem{one},
	}).text(t, false))
	v2 := overlayDecode[domain.OverlayRevision](t, call("overlay_batch_write", overlayArgs{
		"expected_overlay_rev": 1, "items": []domain.OverlayItem{two, newEntity},
	}).text(t, false))
	if v1.Rev != 1 || v2.Rev != 2 || v2.ParentRev != 1 {
		t.Fatalf("bad revision chain: v1=%+v v2=%+v", v1, v2)
	}
	delta := overlayDecode[domain.OverlayItemDiff](t, call("overlay_diff", overlayArgs{"from_rev": 1, "to_rev": 2}).text(t, false))
	if !slices.Equal(delta.Added, []string{newEntity.ItemKey()}) || !slices.Equal(delta.Modified, []string{one.ItemKey()}) || len(delta.Removed) != 0 {
		t.Fatalf("v1 to v2 diff = %+v", delta)
	}
	v3 := overlayDecode[domain.OverlayRevision](t, call("overlay_rollback", overlayArgs{
		"expected_overlay_rev": 2, "target_rev": 1, "summary": "restore first revision",
	}).text(t, false))
	if v3.Rev != 3 || v3.ParentRev != 2 || v3.RestoredFromRev != 1 || v3.Summary != "restore first revision" {
		t.Fatalf("rollback did not append a revision: %+v", v3)
	}
	history := overlayDecode[[]domain.OverlayRevision](t, call("overlay_revisions", overlayArgs{}).text(t, false))
	slices.SortFunc(history, func(a, b domain.OverlayRevision) int { return int(a.Rev) - int(b.Rev) })
	if !slices.Equal(history, []domain.OverlayRevision{v1, v2, v3}) {
		t.Fatalf("rollback rewrote history: %+v", history)
	}
	for _, rev := range []struct {
		num      uint64
		markdown string
		count    int
	}{{1, one.WikiDoc.ContentMarkdown, 1}, {2, two.WikiDoc.ContentMarkdown, 2}, {3, one.WikiDoc.ContentMarkdown, 1}} {
		items, err := f.overlay.LoadOverlayMaterializedItems(t.Context(), id, rev.num, false)
		if wiki := items[one.ItemKey()].WikiDoc; err != nil || len(items) != rev.count || wiki == nil || wiki.ContentMarkdown != rev.markdown {
			t.Fatalf("persisted revision %d: items=%+v err=%v", rev.num, items, err)
		}
	}
	discarded := overlayDecode[server.OverlayDetail](t, call("overlay_discard", overlayArgs{}).text(t, false))
	if discarded.Status != domain.OverlayDiscarded || discarded.CurrentRev != 3 {
		t.Fatalf("discard = %+v", discarded)
	}
	f.requireUnchangedBase(t, overlayMCPSpace, before)
	if wiki, err := f.store.GetWikiDocument(t.Context(), baseEntity, 0); err != nil || !bytes.Equal(overlayJSON(t, wiki), overlayJSON(t, baseWiki)) {
		t.Fatalf("discard changed base wiki: before=%+v after=%+v err=%v", baseWiki, wiki, err)
	}
}

func TestMCPOverlayTools_TypicalErrors(t *testing.T) {
	t.Parallel()
	t.Run("mcp_agent_blocked_by_review_required_read_only_and_missing_wiki_publish", testOverlayGovernanceErrors)
	t.Run("mcp_delegation_draft_pinned_and_space_prefix_rejected", testOverlayDelegationErrors)
}

func testOverlayGovernanceErrors(t *testing.T) {
	t.Parallel()
	f := newOverlayMCPFixture(t)
	const autopilot, readOnly = "/autopilot", "/readonly"
	f.space(t, overlayMCPSpace, domain.AgentModeReviewRequired)
	f.space(t, autopilot, domain.AgentModeAutopilot)
	f.space(t, readOnly, domain.AgentModeReadOnly)
	for _, tc := range []struct {
		name, path, code string
		scopes           []collab.DelegationScope
	}{
		{"review_required", overlayMCPSpace, server.ErrCodeOverlayReviewRequired, []collab.DelegationScope{collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish}},
		{"missing_wiki_publish", autopilot, server.ErrCodeDelegationScopeDenied, []collab.DelegationScope{collab.DelegationScopeDraftWrite}},
		{"read_only", readOnly, server.ErrCodeAgentModeReadOnly, []collab.DelegationScope{collab.DelegationScopeDraftWrite}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := f.agent(t, tc.path, "", tc.scopes...)
			item := overlayEntityItem(tc.path, "entity:blocked")
			id := f.seed(t, tc.path, []domain.OverlayItem{item}).OverlayID
			before := f.base(t, tc.path)
			const create, write, apply = "overlay_create", "overlay_batch_write", "overlay_apply"
			type attempt struct {
				name, path string
				args, body overlayArgs
			}
			applyBody := overlayArgs{"expected_overlay_rev": 1}
			attempts := []attempt{{apply, overlayMCPPath + "/" + id + "/apply", overlayArgs{"overlay_id": id, "expected_overlay_rev": 1}, applyBody}}
			if tc.path == readOnly {
				createBody := overlayArgs{"space_path": readOnly, "title": "READ_ONLY must reject this overlay"}
				writeBody := overlayArgs{"items": []domain.OverlayItem{overlayEntityItem(tc.path, "entity:extra")}, "expected_overlay_rev": 1}
				attempts = []attempt{
					{create, overlayMCPPath, createBody, createBody},
					{write, overlayMCPPath + "/" + id + "/items:batch", overlayArgs{"overlay_id": id, "items": writeBody["items"], "expected_overlay_rev": 1}, writeBody},
				}
			}
			for _, a := range attempts {
				// The REST control pins the HTTP status; MCP tool errors preserve the JSON error code.
				restAgent := agent.Clone()
				restAgent.Set(server.HeaderPrincipalKind, string(protocol.PrincipalAgent))
				restAgent.Set(server.HeaderIdentityID, overlayMCPAgent)
				rest := overlayHTTPRequest(t, f.h, restAgent, http.MethodPost, a.path, overlayJSON(t, a.body))
				if rest.Code != http.StatusForbidden || overlayDecode[server.APIError](t, rest.Body.Bytes()).Code != tc.code {
					t.Fatalf("REST control %s: status=%d, want 403 %s: %s", a.path, rest.Code, tc.code, rest.Body.String())
				}
			}
			replies := make([]overlayRPCReply, 0, len(attempts))
			for _, a := range attempts {
				replies = append(replies, overlayCall(t, f.h, agent, a.name, a.args))
			}
			overlayPending(t, f.h, agent, attempts[0].name, replies[0])
			for _, r := range replies {
				r.requireError(t, tc.code)
			}
			f.requireUnchangedBase(t, tc.path, before)
			metas, err := f.overlay.ListOverlays(t.Context(), tc.path, nil)
			if err != nil || len(metas) != 1 || metas[0].OverlayID != id || metas[0].Status != domain.OverlayDraft || metas[0].CurrentRev != 1 {
				t.Fatalf("blocked call altered overlays: %+v err=%v", metas, err)
			}
			if _, err := f.overlay.GetOverlayApplySaga(t.Context(), id); !errors.Is(err, collab.ErrNotFound) {
				t.Fatalf("denied request created an Apply saga: %v", err)
			}
		})
	}
}

// overlayDelegationCalls supplies otherwise valid arguments for every overlay
// tool, including tools whose payload must identify a real revision or comment.
func overlayDelegationCalls(path, id, entityID, commentID string, descriptionVersion uint64) map[string]overlayArgs {
	item := overlayEntityItem(path, "entity:third")
	calls := map[string]overlayArgs{
		"overlay_create":             {"space_path": path, "title": "Must not create"},
		"overlay_list":               {"space_path": path},
		"overlay_get":                {},
		"overlay_update_description": {"expected_description_version": descriptionVersion, "description_markdown": "Must not update"},
		"overlay_submit_review":      {"expected_overlay_rev": 2},
		"overlay_apply":              {"expected_overlay_rev": 2},
		"overlay_discard":            {},
		"overlay_working_put":        {"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: &item}}},
		"overlay_working_discard":    {},
		"overlay_batch_write":        {"expected_overlay_rev": 2, "items": []domain.OverlayItem{item}},
		"overlay_checkpoint":         {"expected_overlay_rev": 2},
		"overlay_revisions":          {},
		"overlay_diff":               {"from_rev": 1, "to_rev": 2},
		"overlay_rollback":           {"expected_overlay_rev": 2, "target_rev": 1},
		"overlay_eval":               {"rev": 2},
		"overlay_graph_diff":         {"rev": 2},
		"overlay_entity_get":         {"entity_id": entityID, "rev": 2},
		"overlay_items_list":         {},
		"overlay_comment_list":       {},
		"overlay_comment_add":        {"body": "Must not be persisted"},
		"overlay_comment_resolve":    {"comment_id": commentID, "resolved": true},
	}
	for name, args := range calls {
		if name != "overlay_create" && name != "overlay_list" {
			args["overlay_id"] = id
		}
	}
	return calls
}

func testOverlayDelegationErrors(t *testing.T) {
	t.Parallel()
	f := newOverlayMCPFixture(t)
	f.space(t, overlayMCPSpace, domain.AgentModeAutopilot)
	f.space(t, overlayMCPNeighbor, domain.AgentModeAutopilot)
	const entityID = "entity:target"
	overlay := f.seed(t, overlayMCPNeighbor, []domain.OverlayItem{overlayEntityItem(overlayMCPNeighbor, entityID)},
		[]domain.OverlayItem{overlayEntityItem(overlayMCPNeighbor, "entity:sibling")})
	id := overlay.OverlayID
	comment := overlayDecode[collab.ReviewComment](t, f.rest(t, http.MethodPost, overlayMCPPath+"/"+id+"/comments", http.StatusCreated,
		overlayArgs{"body": "Legitimate existing comment"}))
	if comment.CommentID == "" || comment.TargetID != id {
		t.Fatalf("invalid comment fixture: %+v", comment)
	}
	const draftEntity = "entity:pinned-draft"
	f.rest(t, http.MethodPost, "/api/v1/entities", http.StatusCreated, overlayArgs{"entity_id": draftEntity, "owner_space_path": overlayMCPNeighbor})
	draft, err := f.store.PutUserDraft(t.Context(), collab.UserDraft{
		OwnerUserID: overlayMCPWriter, EntityID: draftEntity, ContentMarkdown: "# Private draft", UpdatedAt: f.now,
	})
	if err != nil || draft.DraftID == "" {
		t.Fatalf("seed draft for pinned delegation: %+v err=%v", draft, err)
	}
	before := f.base(t, overlayMCPNeighbor)
	scopes := []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish}
	pinned := f.agent(t, "", draft.DraftID, scopes...)
	wrongPrefix := f.agent(t, overlayMCPSpace, "", scopes...)
	calls := overlayDelegationCalls(overlayMCPNeighbor, id, entityID, comment.CommentID, overlay.DescriptionVersion)
	names := make([]string, 0, len(calls))
	for name := range calls {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			byDraft := overlayCall(t, f.h, pinned, name, calls[name])
			byPrefix := overlayCall(t, f.h, wrongPrefix, name, calls[name])
			overlayPending(t, f.h, pinned, name, byDraft)
			byDraft.requireError(t, server.ErrCodeDelegationDraftPinned)
			if name == "overlay_list" {
				// The REST collection endpoint silently excludes out-of-scope rows.
				if rows := overlayDecode[[]server.OverlayDetail](t, byPrefix.text(t, false)); rows == nil || len(rows) != 0 {
					t.Fatalf("prefix /batch leaked overlays in /batch-neighbor: %+v", rows)
				}
			} else {
				byPrefix.requireError(t, server.ErrCodeDelegationScopeDenied)
			}
		})
	}
	f.requireUnchangedBase(t, overlayMCPNeighbor, before)
	rows, err := f.overlay.ListOverlays(t.Context(), overlayMCPNeighbor, nil)
	if err != nil || len(rows) != 1 || rows[0].OverlayID != id || rows[0].Status != domain.OverlayDraft ||
		rows[0].CurrentRev != 2 || rows[0].DescriptionVersion != overlay.DescriptionVersion {
		t.Fatalf("denied delegation modified overlay: %+v err=%v", rows, err)
	}
	if working, err := f.overlay.GetWorkingOps(t.Context(), id); err != nil || len(working) != 0 {
		t.Fatalf("denied delegation modified working buffer: %+v err=%v", working, err)
	}
	comments := overlayDecode[server.CommentsResp](t, f.rest(t, http.MethodGet, overlayMCPPath+"/"+id+"/comments", http.StatusOK, nil)).Comments
	if len(comments) != 1 || comments[0].CommentID != comment.CommentID || comments[0].Resolved {
		t.Fatalf("denied delegation modified comments: %+v", comments)
	}
}

func TestMCPOverlayTools_Adversarial(t *testing.T) {
	// Probe 1: The working/history workflow interleaves Apply, Working Discard, history reads, and Rollback.
	// Probe 2: The delegation matrix uses sibling paths /batch and /batch-neighbor to catch prefix collisions.
	// Probe 3: The CAS request spy counts real downstream calls; the forgery case reads SQLite directly.
	// Probe 4: The delegation matrix switches credentials and checks rejected calls leave state intact.
	// Probe 5: The CAS and forged-author cases send raw JSON-RPC through the real Streamable HTTP handler.
	t.Parallel()
	t.Run("cas_missing_or_null_vs_explicit_zero", testOverlayCAS)
	t.Run("raw_json_rpc_forged_comment_author_is_ignored", testOverlayCommentAuthor)
}

func newOverlayMCPSpy(t *testing.T) (http.Handler, *apiSpy, http.Header) {
	t.Helper()
	spy := newAPISpy(nil)
	srv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv.Handler(), spy, http.Header{
		"Authorization":              {"Bearer test-authorization"},
		server.HeaderDelegationToken: {"test-delegation"},
		server.HeaderPrincipalKind:   {string(protocol.PrincipalAgent)},
		server.HeaderIdentityID:      {overlayMCPAgent},
		server.HeaderOnBehalfOf:      {overlayMCPWriter},
		server.HeaderBatchID:         {"batch-094"},
	}
}

func TestMCPOverlayTools_RegistersOverlayToolSet(t *testing.T) {
	t.Parallel()
	h, spy, hdr := newOverlayMCPSpy(t)
	tools := overlayMCPTools(t, h, hdr)
	if n := spy.callCount.Load(); n != 0 {
		t.Fatalf("tools/list dispatched %d REST calls", n)
	}
	want := overlayDelegationCalls(overlayMCPSpace, "ov_0123456789ab", "entity:one", "comment-1", 1)
	want["overlay_ingest_submit"] = overlayArgs{
		"space_path": overlayMCPSpace,
		"sources":    []map[string]any{{"external_url": "https://example.com/doc"}},
	}
	want["overlay_ingest_status"] = overlayArgs{"task_id": "ingest_task"}
	want["overlay_ingest_cancel"] = overlayArgs{"task_id": "ingest_task"}
	if len(tools) != 24 {
		t.Errorf("registered %d overlay tools, want exactly 24", len(tools))
	}
	for _, tool := range tools {
		if _, ok := want[tool.Name]; !ok {
			t.Errorf("unexpected or duplicate overlay tool %q", tool.Name)
		}
		delete(want, tool.Name)
		if tool.Name == "overlay_comment_add" {
			if _, exposed := tool.InputSchema.Properties["author_principal"]; exposed {
				t.Error("overlay_comment_add advertises a caller-supplied author_principal")
			}
			if _, exposed := tool.InputSchema.Properties["body"]; !exposed {
				t.Error("overlay_comment_add does not advertise its comment body field")
			}
		}
	}
	for name := range want {
		t.Errorf("missing overlay tool %q", name)
	}
}

func testOverlayCAS(t *testing.T) {
	t.Parallel()
	const id = "ov_0123456789ab"
	const expected, target, description = "expected_overlay_rev", "target_rev", "expected_description_version"
	items := []domain.OverlayItem{overlayEntityItem(overlayMCPSpace, "entity:cas")}
	for _, tc := range []struct {
		name, method, suffix string
		args                 overlayArgs
		fields               []string
	}{
		{"overlay_checkpoint", http.MethodPost, "/checkpoint", overlayArgs{"summary": "checkpoint summary"}, []string{expected}},
		{"overlay_batch_write", http.MethodPost, "/items:batch", overlayArgs{"items": items, "stage_only": false}, []string{expected}},
		{"overlay_rollback", http.MethodPost, "/rollback", overlayArgs{"summary": "rollback summary"}, []string{expected, target}},
		{"overlay_apply", http.MethodPost, "/apply", overlayArgs{"operation_id": "apply-op", "apply_summary": "apply summary"}, []string{expected}},
		{"overlay_update_description", http.MethodPatch, "/description", overlayArgs{"description_markdown": "## Description"}, []string{description}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, spy, hdr := newOverlayMCPSpy(t)
			args := tc.args
			args["overlay_id"] = id
			for _, field := range tc.fields {
				args[field] = 1
			}
			type invalidCall struct {
				field, form string
				reply       overlayRPCReply
				calls       int64
			}
			var invalid []invalidCall
			for _, field := range tc.fields {
				delete(args, field)
				omitted := overlayCall(t, h, hdr, tc.name, args)
				invalid = append(invalid, invalidCall{field, "omitted", omitted, spy.callCount.Load()})
				args[field] = nil
				null := overlayCall(t, h, hdr, tc.name, args)
				invalid = append(invalid, invalidCall{field, "null", null, spy.callCount.Load()})
				args[field] = 1
			}
			beforeZero := spy.callCount.Load()
			for _, field := range tc.fields {
				args[field] = 0
			}
			zero := overlayCall(t, h, hdr, tc.name, args)
			forwarded := spy.snapshot()
			// A recorder-backed REST spy isolates transport acceptance of zero.
			// REST may still reject zero on semantic grounds (e.g. rollback target 0).
			overlayPending(t, h, hdr, tc.name, zero)
			for _, v := range invalid {
				if v.calls != 0 {
					t.Errorf("%s %s reached REST (%d total calls before the zero case)", v.form, v.field, v.calls)
				}
				assertOverlayCASValidation(t, v.field, v.form, v.reply)
			}
			zero.text(t, false)
			if len(forwarded) != int(beforeZero)+1 {
				t.Fatalf("zero dispatched %d REST calls, want exactly one", int64(len(forwarded))-beforeZero)
			}
			req := forwarded[beforeZero]
			if req.Method != tc.method || req.Path != overlayMCPPath+"/"+id+tc.suffix || req.Query != "" {
				t.Fatalf("zero forwarded to %s %s?%s, want %s %s/%s%s", req.Method, req.Path, req.Query, tc.method, overlayMCPPath, id, tc.suffix)
			}
			body := overlayDecode[map[string]json.RawMessage](t, []byte(req.Body))
			for _, field := range tc.fields {
				if string(body[field]) != "0" {
					t.Errorf("%s = %s in REST body, want explicit JSON number 0", field, body[field])
				}
			}
			for key, values := range hdr {
				if req.Header.Get(key) != values[0] {
					t.Errorf("REST request dropped or changed %s", key)
				}
			}
			if tc.name == "overlay_apply" && (string(body["operation_id"]) != `"apply-op"` || string(body["apply_summary"]) != `"apply summary"`) {
				t.Fatalf("Apply optional fields not forwarded: %s", req.Body)
			}
			if tc.name == "overlay_batch_write" {
				stage := overlayCall(t, h, hdr, tc.name, overlayArgs{"overlay_id": id, "items": items, "stage_only": true})
				stage.text(t, false)
				calls := spy.snapshot()
				if len(calls) != len(forwarded)+1 || calls[len(forwarded)].Path != req.Path ||
					string(overlayDecode[map[string]json.RawMessage](t, []byte(calls[len(forwarded)].Body))["stage_only"]) != "true" {
					t.Fatal("stage-only batch without expected_overlay_rev must reach the batch REST route once")
				}
			}
		})
	}
}

func assertOverlayCASValidation(t *testing.T, field, form string, r overlayRPCReply) {
	t.Helper()
	if r.Error != nil {
		if r.Error.Code != -32602 || !strings.Contains(r.Error.Message, field) {
			t.Errorf("%s %s: expected invalid params naming the CAS field, got %+v", form, field, r.Error)
		}
		return
	}
	text := r.text(t, true)
	var problem server.APIError
	if json.Unmarshal(text, &problem) == nil && problem.Code != "" && strings.Contains(problem.Message, field) {
		return
	}
	// The SDK may reject missing/null before the typed handler, in which case
	// the structured MCP tool result identifies the argument in its text block.
	if !strings.Contains(string(text), `validating "arguments"`) || !strings.Contains(string(text), field) {
		t.Errorf("%s %s: expected MCP argument validation error naming the field, got %s", form, field, text)
	}
}

func testOverlayCommentAuthor(t *testing.T) {
	t.Parallel()
	f := newOverlayMCPFixture(t)
	f.space(t, overlayMCPSpace, domain.AgentModeAutopilot)
	id := f.seed(t, overlayMCPSpace).OverlayID
	store := f.store.(collab.ReviewCommentStore)
	target := collab.CommentTarget{Kind: collab.CommentTargetOverlay, ID: id, SpacePath: overlayMCPSpace}
	if comments, err := store.ListReviewComments(t.Context(), target); err != nil || len(comments) != 0 {
		t.Fatalf("expected empty comment thread before the attack: %+v err=%v", comments, err)
	}
	agent := f.agent(t, overlayMCPSpace, "", collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite)
	bearer := http.Header{"Authorization": {"Bearer " + agent.Get(server.HeaderDelegationToken)}}
	args := fmt.Appendf(nil, `{"overlay_id":%q,"body":"Import review note","anchor_ref":"entity:anchor","author_principal":"user:admin"}`, id)
	r := overlayRPC(t, f.h, bearer, "tools/call", "overlay_comment_add", args)
	overlayPending(t, f.h, bearer, "overlay_comment_add", r)
	created := overlayDecode[collab.ReviewComment](t, r.text(t, false))
	comments, err := store.ListReviewComments(t.Context(), target)
	if err != nil || len(comments) != 1 {
		t.Fatalf("SQLite comment thread = %+v, err=%v; want exactly one persisted comment", comments, err)
	}
	c := comments[0]
	if created.CommentID == "" || c.CommentID != created.CommentID || c.Body != "Import review note" ||
		c.AnchorRef != "entity:anchor" || c.TargetKind != collab.CommentTargetOverlay || c.TargetID != id ||
		c.AuthorPrincipal != overlayAgentPrincipal() || created.AuthorPrincipal != c.AuthorPrincipal {
		t.Fatalf("forged author must be ignored; returned=%+v persisted=%+v expected author=%+v", created, c, overlayAgentPrincipal())
	}
}
