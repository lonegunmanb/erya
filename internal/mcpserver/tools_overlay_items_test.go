package mcpserver_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const mcpOverlayItemsTool = "overlay_items_list"

type mcpOverlayItemsPage struct {
	Items []struct {
		Key      string             `json:"item_key"`
		Redacted *bool              `json:"redacted"`
		Item     domain.OverlayItem `json:"item"`
	} `json:"items"`
	Total          *int    `json:"total"`
	Limit          *int    `json:"limit"`
	Offset         *int    `json:"offset"`
	Rev            *uint64 `json:"rev"`
	IncludeWorking *bool   `json:"include_working"`
}

func TestMCPOverlayItemsListPassthrough(t *testing.T) {
	t.Parallel()
	const id = "ov_0123456789ab"
	const page = `{"items":[{"item_key":"CLAIM:claim-example","redacted":true,"item":{"kind":"CLAIM","claim":{"id":"claim-example","arg_mention_ids":["person:公共","[REDACTED]"]}}}],"total":9,"limit":2,"offset":3,"rev":7,"include_working":true}`
	spy := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
		if values, supplied := r.URL.Query()["kind"]; supplied && (len(values) != 1 || values[0] != "CLAIM") {
			server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid kind")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(page))
	})
	srv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()
	hdr := make(http.Header)
	hdr.Set("Authorization", "Bearer test-authorization")
	hdr.Set(server.HeaderDelegationToken, "test-delegation")
	hdr.Set(server.HeaderPrincipalKind, string(protocol.PrincipalAgent))
	hdr.Set(server.HeaderIdentityID, overlayMCPAgent)
	hdr.Set(server.HeaderOnBehalfOf, overlayMCPWriter)
	hdr.Set(server.HeaderBatchID, "batch-105")
	for _, tc := range []struct {
		name  string
		args  overlayArgs
		query url.Values
		err   bool
	}{
		{"all_parameters", overlayArgs{"overlay_id": id, "rev": 7, "include_working": true, "kind": "CLAIM", "limit": 2, "offset": 3},
			url.Values{"rev": {"7"}, "include_working": {"true"}, "kind": {"CLAIM"}, "limit": {"2"}, "offset": {"3"}}, false},
		{"explicit_zero_and_false", overlayArgs{"overlay_id": id, "rev": 0, "include_working": false, "offset": 0},
			url.Values{"rev": {"0"}, "include_working": {"false"}, "offset": {"0"}}, false},
		{"omitted_options", overlayArgs{"overlay_id": id}, url.Values{}, false},
		{"rest_input_error", overlayArgs{"overlay_id": id, "kind": "claim"}, url.Values{"kind": {"claim"}}, true},
		{"kind_keeps_leading_space", overlayArgs{"overlay_id": id, "kind": " CLAIM"}, url.Values{"kind": {" CLAIM"}}, true},
		{"kind_keeps_whitespace_only", overlayArgs{"overlay_id": id, "kind": " "}, url.Values{"kind": {" "}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := spy.callCount.Load()
			res := overlayCall(t, h, hdr, mcpOverlayItemsTool, tc.args)
			mcpOverlayItemsPending(t, h, hdr, spy, before, res)
			calls := spy.snapshot()
			if int64(len(calls)) != before+1 {
				t.Fatalf("tools/call made %d REST calls, want 1", int64(len(calls))-before)
			}
			call := calls[before]
			query, err := url.ParseQuery(call.Query)
			if err != nil || !reflect.DeepEqual(query, tc.query) || call.Method != http.MethodGet || call.Path != overlayMCPPath+"/"+id+"/items" || call.Body != "" {
				t.Fatalf("incorrect REST request: %+v, query=%v (%v), want %v", call, query, err, tc.query)
			}
			for name := range hdr {
				if want := hdr.Get(name); call.Header.Get(name) != want {
					t.Errorf("REST call did not forward header %s", name)
				}
			}
			if tc.err {
				res.requireError(t, "INVALID_INPUT")
				return
			}
			if got := res.text(t, false); !reflect.DeepEqual(overlayDecode[map[string]any](t, got), overlayDecode[map[string]any](t, []byte(page))) {
				t.Fatalf("passthrough changed the structured JSON page: %s", got)
			}
		})
	}

	t.Run("null_optional_arguments_rejected", func(t *testing.T) {
		for _, option := range []string{"limit", "offset", "rev", "include_working", "kind"} {
			t.Run(option, func(t *testing.T) {
				before := spy.callCount.Load()
				res := overlayCall(t, h, hdr, mcpOverlayItemsTool, overlayArgs{"overlay_id": id, option: nil})
				mcpOverlayItemsPending(t, h, hdr, spy, before, res)
				if res.Error == nil {
					res.requireError(t, "INVALID_INPUT")
				} else if res.Error.Code != -32602 {
					t.Fatalf("null %s error = %+v; want INVALID_INPUT or invalid params", option, res.Error)
				}
				if got := spy.callCount.Load(); got != before {
					t.Fatalf("null %s dispatched %d REST calls; want 0", option, got-before)
				}
			})
		}
	})

	t.Run("registration_and_required_id", func(t *testing.T) {
		before := spy.callCount.Load()
		list := overlayRPC(t, h, hdr, "tools/list", "", nil)
		missing := overlayCall(t, h, hdr, mcpOverlayItemsTool, overlayArgs{})
		mcpOverlayItemsPending(t, h, hdr, spy, before, missing)
		if list.Error != nil {
			t.Fatalf("tools/list: %+v", list.Error)
		}
		tools := overlayDecode[struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]json.RawMessage `json:"properties"`
					Required   []string                   `json:"required"`
				} `json:"inputSchema"`
			} `json:"tools"`
		}](t, list.Result)
		count, found := 0, 0
		for _, tool := range tools.Tools {
			if strings.HasPrefix(tool.Name, "overlay_") {
				count++
			}
			if tool.Name != mcpOverlayItemsTool {
				continue
			}
			found++
			schema := tool.InputSchema
			if !slices.Equal(schema.Required, []string{"overlay_id"}) {
				t.Errorf("required parameters = %v; want only overlay_id", schema.Required)
			}
			for key, wantType := range map[string]string{"overlay_id": "string", "rev": "integer", "include_working": "boolean", "kind": "string", "limit": "integer", "offset": "integer"} {
				property := overlayDecode[map[string]any](t, schema.Properties[key])
				if property["type"] != wantType {
					t.Errorf("schema property %s has type %v, want %s", key, property["type"], wantType)
				}
			}
			if len(schema.Properties) != 6 {
				t.Errorf("advertised parameters = %v; want exactly six", schema.Properties)
			}
		}
		if count != 24 || found != 1 {
			t.Fatalf("found %d overlay tools and %d %s registrations, want 24 and 1", count, found, mcpOverlayItemsTool)
		}
		if missing.Error == nil {
			missing.requireError(t, "INVALID_INPUT")
		} else if missing.Error.Code != -32602 {
			t.Fatalf("missing overlay_id error = %+v; want invalid params", missing.Error)
		}
		overlayCall(t, h, hdr, mcpOverlayItemsTool, overlayArgs{"overlay_id": " "}).requireError(t, "INVALID_INPUT")
		if got := spy.callCount.Load(); got != before {
			t.Fatalf("tools/list or invalid overlay_id dispatched %d REST calls", got-before)
		}
	})
}

func mcpOverlayItemsPending(t *testing.T, h http.Handler, hdr http.Header, spy *apiSpy, before int64, res overlayRPCReply) {
	t.Helper()
	if !res.unknown(mcpOverlayItemsTool) {
		return
	}
	if got := spy.callCount.Load(); got != before {
		t.Fatalf("unknown-tool request dispatched %d downstream calls", got-before)
	}
	tools := overlayMCPTools(t, h, hdr)
	for _, tool := range tools {
		if tool.Name == mcpOverlayItemsTool {
			t.Fatalf("advertised tool %s cannot be called", mcpOverlayItemsTool)
		}
	}
	if got := spy.callCount.Load(); got != before {
		t.Fatalf("tools/list dispatched %d downstream calls", got-before)
	}
	t.Fatal("overlay_items_list MCP tool is not implemented")
}

func TestMCPOverlayItemsListVaultRedaction(t *testing.T) {
	t.Parallel()
	f, cluster := newMCPOverlayItemsPrivacyFixture(t)
	f.space(t, overlayMCPSpace, domain.AgentModeReviewRequired)
	f.rest(t, http.MethodPut, "/api/v1/agents/ceilings", http.StatusOK, overlayArgs{
		"agent_id": overlayMCPAgent, "max_perm": domain.PermRead,
		"allowed_prefixes": []string{overlayMCPSpace, "/general"},
	})
	const vault = "/vault/secret"
	f.rest(t, http.MethodPost, "/api/v1/spaces", http.StatusCreated, overlayArgs{"space_path": "/vault"})
	f.rest(t, http.MethodPost, "/api/v1/spaces", http.StatusCreated, overlayArgs{"space_path": vault})
	f.rest(t, http.MethodPut, "/api/v1/spaces/grants", http.StatusOK, overlayArgs{
		"space_path": "/vault", "subject_id": overlayMCPOwner, "perm_mask": domain.PermAll,
	})
	f.rest(t, http.MethodPut, "/api/v1/spaces/vault-fence", http.StatusOK, overlayArgs{"space_path": "/vault", "vault_fence": true})
	const publicSource, publicTarget, vaultTarget = "person:mcp-items-source", "person:mcp-items-public", "person:mcp-items-vault"
	for id, path := range map[string]string{publicSource: overlayMCPSpace, publicTarget: "/general", vaultTarget: vault} {
		f.rest(t, http.MethodPost, "/api/v1/entities", http.StatusCreated, overlayArgs{
			"entity_id": id, "owner_space_path": path, "object_kind": domain.ObjectKindEntity, "visibility": domain.VisibilityPublic,
		})
	}
	const visibleObs, vaultObs = "obs-mcp-items-visible", "obs-mcp-items-vault"
	const evidence, predicate = "claim-mcp-evidence", "mcp_items_evidence"
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: overlayMCPOwner}
	f.rest(t, http.MethodPost, "/api/v1/spaces/mutations", http.StatusOK, overlayArgs{
		"space_path": overlayMCPSpace, "summary": "MCP public link evidence", "mutation": domain.WriteMutation{
			Terms: []domain.TermDef{
				{Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: overlayMCPSpace, Version: 1},
				{Name: predicate, Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "subject", EntityKind: "person"}},
					Lifecycle: domain.LifecycleActive, OriginSpace: overlayMCPSpace, Version: 1},
			},
			Observations: []domain.Observation{{ID: visibleObs, SpacePath: overlayMCPSpace, SourceID: "source:mcp-public", SourceKind: domain.SourceDirectRecord, Excerpt: "Public notes", Author: owner}},
			Mentions:     []domain.ScopedMention{{ID: publicSource, ObsID: visibleObs, EntityKind: "person", SurfaceText: "Public source"}},
			Claims:       []domain.Claim{{ID: evidence, ObsID: visibleObs, Predicate: predicate, ArgMentionIDs: []string{publicSource}, Polarity: domain.PolarityPositive, Author: owner}},
		},
	})
	f.rest(t, http.MethodPost, "/api/v1/spaces/mutations", http.StatusOK, overlayArgs{
		"space_path": vault, "summary": "MCP private observation", "mutation": domain.WriteMutation{Observations: []domain.Observation{{
			ID: vaultObs, SpacePath: vault, SourceID: "source:mcp-fixture", SourceKind: domain.SourceDirectRecord, Excerpt: "Source notes", Author: owner,
		}}},
	})
	f.rest(t, http.MethodPut, "/api/v1/spaces/grants", http.StatusOK, overlayArgs{
		"space_path": "/general", "subject_id": overlayMCPWriter, "perm_mask": domain.PermRead,
	})
	id := f.seed(t, overlayMCPSpace).OverlayID
	visible := domain.ProposePeerLinkReq{LinkID: "mcp-visible-edge", SourceSpacePath: overlayMCPSpace, SourceEntityID: publicSource,
		TargetSpacePath: "/general", TargetEntityID: publicTarget, Predicate: "knows", EvidenceOriginSpace: overlayMCPSpace, EvidenceClaimID: evidence}
	hidden := visible
	hidden.LinkID, hidden.TargetSpacePath, hidden.TargetEntityID = "mcp-vault-edge", vault, vaultTarget
	observation := domain.OverlayItem{Kind: domain.ItemObservation, Observation: &domain.Observation{
		ID: "obs-mcp-citing", SpacePath: overlayMCPSpace, SourceID: "source:mcp-import", SourceKind: domain.SourceHearsayRepost,
		Excerpt: "Cites two sources", CitesObsIDs: []string{visibleObs, vaultObs}, Author: owner,
	}}
	const (
		privateRevokeID      = "mcp-private-link-for-revoke"
		privateRetractID     = "mcp-private-link-for-wiki-retract"
		publicRetractID      = "mcp-readable-link-for-wiki-retract"
		privateRevokeReason  = "mcp private separate revoke reason"
		privateRetractReason = "mcp private separate wiki reason"
	)
	// Links validate against the catalog's fact index, which is populated by
	// the outbox after the evidence mutation returns.
	if err := cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("wait for link evidence projection: %v", err)
	}
	for _, id := range []string{privateRevokeID, privateRetractID} {
		active := hidden
		active.LinkID = id
		seedMCPOverlayItemsActiveLink(t, f, active)
	}
	publicLink := visible
	publicLink.LinkID = publicRetractID
	seedMCPOverlayItemsActiveLink(t, f, publicLink)

	revoke := domain.OverlayItem{Kind: domain.ItemPeerLinkRevoke, PeerLinkRevoke: &domain.RevokePeerLinkReq{LinkID: privateRevokeID, Reason: privateRevokeReason}}
	wiki := overlayWikiItem(publicSource, "Readable Markdown [[obs:"+visibleObs+"]]", 0)
	publicRetract := domain.OverlayRetractLink{Kind: "retract", LinkID: publicRetractID, Reason: "Public discussion"}
	wiki.WikiDoc.RetractLinks = []domain.OverlayRetractLink{{Kind: "retract", LinkID: privateRetractID, Reason: privateRetractReason}, publicRetract}
	claim := domain.OverlayItem{Kind: domain.ItemClaim, Claim: &domain.Claim{
		ID: "claim-mcp-review", ObsID: observation.Observation.ID, Predicate: "mcp_review", ArgMentionIDs: []string{publicSource, vaultTarget, "label:keep"},
		ScalarArgIndexes: []int{2}, Polarity: domain.PolarityPositive, Author: owner,
	}}
	items := []domain.OverlayItem{{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &hidden},
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &visible}, observation, revoke, wiki, claim}
	ops := make([]domain.OverlayItemOp, 0, len(items))
	for i := range items {
		ops = append(ops, domain.OverlayItemOp{Kind: domain.OverlayUpsert, Item: &items[i]})
	}
	rev, err := f.overlay.CommitOverlayRevision(t.Context(), id, 0, ops, owner, "MCP redaction fixture", false)
	if err != nil || rev.Rev != 1 || rev.ItemCount != len(items) {
		t.Fatalf("bad persisted fixture revision: %+v (%v)", rev, err)
	}
	persisted, err := f.overlay.LoadOverlayMaterializedItems(t.Context(), id, 1, false)
	if err != nil || len(persisted) != len(items) {
		t.Fatalf("bad persisted fixture payloads: %v (%v)", persisted, err)
	}
	for _, item := range items {
		if !reflect.DeepEqual(persisted[item.ItemKey()], item) {
			t.Fatalf("persisted fixture differs for %s", item.ItemKey())
		}
	}
	agent := f.agent(t, overlayMCPSpace, "", collab.DelegationScopeDraftRead)
	// Direct REST uses the same effective identity that MCP derives from the token.
	restHeaders := agent.Clone()
	restHeaders.Set(server.HeaderPrincipalKind, string(protocol.PrincipalAgent))
	restHeaders.Set(server.HeaderIdentityID, overlayMCPAgent)
	path := overlayMCPPath + "/" + id
	adminDetail := f.rest(t, http.MethodGet, path, http.StatusOK, nil)
	if got := overlayDecode[server.OverlayDetail](t, adminDetail); got.CurrentRev != 1 || got.ItemCount != len(items) {
		t.Fatalf("REST metadata is inconsistent with stored fixture: %s", adminDetail)
	}
	const limit = 6
	secrets := []string{vault, vaultObs, vaultTarget, hidden.LinkID, privateRevokeID, privateRetractID, privateRevokeReason, privateRetractReason}
	rest := overlayHTTPRequest(t, f.h, restHeaders, http.MethodGet, fmt.Sprintf("%s/items?limit=%d", path, limit), nil)
	low := overlayCall(t, f.h, agent, mcpOverlayItemsTool, overlayArgs{"overlay_id": id, "limit": limit})
	high := overlayCall(t, f.h, f.owner, mcpOverlayItemsTool, overlayArgs{"overlay_id": id, "limit": limit})
	if low.unknown(mcpOverlayItemsTool) && high.unknown(mcpOverlayItemsTool) && rest.Code == http.StatusNotImplemented {
		t.Fatal("overlay_items_list endpoint is not implemented")
	}
	lowRaw := assertMCPOverlayItemsParity(t, low, rest.Code, rest.Body.Bytes(), secrets)
	lowPage := readMCPOverlayItemsPage(t, lowRaw, 4, limit)
	wantLow := map[string]domain.OverlayItem{
		observation.ItemKey(): domain.CloneOverlayItem(observation), claim.ItemKey(): domain.CloneOverlayItem(claim),
		wiki.ItemKey(): domain.CloneOverlayItem(wiki), "PEER_LINK_PROPOSE:" + visible.LinkID: {Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &visible},
	}
	wantLow[observation.ItemKey()].Observation.CitesObsIDs[1] = "[REDACTED]"
	wantLow[claim.ItemKey()].Claim.ArgMentionIDs[1] = "[REDACTED]"
	for _, row := range lowPage.Items {
		want, exists := wantLow[row.Key]
		if !exists || *row.Redacted != (row.Item.Kind != domain.ItemPeerLinkPropose) {
			t.Fatalf("unexpected item or redaction flag: %+v", row)
		}
		if row.Key == wiki.ItemKey() {
			if row.Item.WikiDoc == nil || !slices.Contains(row.Item.WikiDoc.RetractLinks, publicRetract) {
				t.Fatalf("readable retract missing: %+v", row.Item.WikiDoc)
			}
			// A forbidden retract can be removed or masked. The raw result scan
			// verifies that neither its link ID nor its reason is exposed.
			want.WikiDoc.RetractLinks = row.Item.WikiDoc.RetractLinks
		}
		if !reflect.DeepEqual(row.Item, want) {
			t.Fatalf("unexpected visible payload for %s: got %+v want %+v", row.Key, row.Item, want)
		}
		delete(wantLow, row.Key)
	}
	if len(wantLow) != 0 {
		t.Fatalf("missing readable rows: %v", wantLow)
	}
	highPage := readMCPOverlayItemsPage(t, high.text(t, false), len(items), limit)
	for _, row := range highPage.Items {
		if *row.Redacted || !reflect.DeepEqual(row.Item, persisted[row.Key]) {
			t.Fatalf("admin lost persisted row %s: %+v", row.Key, row)
		}
	}

	revokes := overlayCall(t, f.h, agent, mcpOverlayItemsTool, overlayArgs{"overlay_id": id, "kind": "PEER_LINK_REVOKE", "limit": limit})
	restRevokes := overlayHTTPRequest(t, f.h, restHeaders, http.MethodGet, fmt.Sprintf("%s/items?kind=PEER_LINK_REVOKE&limit=%d", path, limit), nil)
	readMCPOverlayItemsPage(t, assertMCPOverlayItemsParity(t, revokes, restRevokes.Code, restRevokes.Body.Bytes(), secrets), 0, limit)
	masked := overlayCall(t, f.h, http.Header{server.HeaderPrincipalKind: {string(protocol.PrincipalUser)}, server.HeaderIdentityID: {"user:mcp-items-no-read"}},
		mcpOverlayItemsTool, overlayArgs{"overlay_id": id})
	masked.requireError(t, "NOT_FOUND")
	if after, err := f.overlay.LoadOverlayMaterializedItems(t.Context(), id, 1, false); err != nil || !reflect.DeepEqual(persisted, after) {
		t.Fatalf("MCP list changed persisted items: %v (%v)", after, err)
	}
}

func newMCPOverlayItemsPrivacyFixture(t *testing.T) (*overlayMCPFixture, *actorhost.MemCluster) {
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
	store, err := collab.OpenSQLiteStore(t.Context(), filepath.Join(t.TempDir(), "overlay-items.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	srv, err := server.NewServer(cluster.Invoker(), server.Options{CollabStore: store, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return &overlayMCPFixture{h: srv.Handler(), store: store, overlay: store.(collab.OverlayStore), now: now,
		owner: http.Header{server.HeaderPrincipalKind: {string(protocol.PrincipalUser)}, server.HeaderIdentityID: {overlayMCPOwner}},
	}, cluster
}

func seedMCPOverlayItemsActiveLink(t *testing.T, f *overlayMCPFixture, req domain.ProposePeerLinkReq) {
	t.Helper()
	f.rest(t, http.MethodPost, "/api/v1/links", http.StatusCreated, req)
	getLink := func() domain.PeerLink {
		raw := f.rest(t, http.MethodGet, "/api/v1/catalog", http.StatusOK, nil)
		return overlayDecode[struct{ Catalog domain.CatalogState }](t, raw).Catalog.PeerLinks[req.LinkID]
	}
	link := getLink()
	if link.Status != domain.PeerLinkActive {
		f.rest(t, http.MethodPost, "/api/v1/links/"+req.LinkID+"/review", http.StatusOK, overlayArgs{
			"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "seed active MCP privacy fixture",
		})
		link = getLink()
	}
	if link.Status != domain.PeerLinkActive || link.SourceEntityID != req.SourceEntityID || link.TargetEntityID != req.TargetEntityID {
		t.Fatalf("invalid active link fixture for %s: %+v", req.LinkID, link)
	}
}

func assertMCPOverlayItemsParity(t *testing.T, tool overlayRPCReply, status int, rest []byte, secrets []string) []byte {
	t.Helper()
	text := tool.text(t, false)
	if status != http.StatusOK || !reflect.DeepEqual(overlayDecode[map[string]any](t, text), overlayDecode[map[string]any](t, rest)) {
		t.Fatalf("MCP response differs from direct REST: MCP=%s REST=%d %s", text, status, rest)
	}
	for _, secret := range secrets {
		if bytes.Contains(tool.Result, []byte(secret)) || bytes.Contains(text, []byte(secret)) || bytes.Contains(rest, []byte(secret)) {
			t.Errorf("delegated response leaked %q: MCP=%s REST=%s", secret, tool.Result, rest)
		}
	}
	return text
}

func readMCPOverlayItemsPage(t *testing.T, raw []byte, total, limit int) mcpOverlayItemsPage {
	t.Helper()
	page := overlayDecode[mcpOverlayItemsPage](t, raw)
	if page.Total == nil || *page.Total != total || page.Limit == nil || *page.Limit != limit || page.Offset == nil || *page.Offset != 0 ||
		page.Rev == nil || *page.Rev != 1 || page.IncludeWorking == nil || *page.IncludeWorking || page.Items == nil || len(page.Items) != total {
		t.Fatalf("wrong items envelope (want total %d, limit %d): %s", total, limit, raw)
	}
	seen := make(map[string]bool, len(page.Items))
	for _, row := range page.Items {
		if row.Key == "" || row.Key != row.Item.ItemKey() || row.Redacted == nil || seen[row.Key] {
			t.Fatalf("invalid or duplicate items entry: %s", raw)
		}
		seen[row.Key] = true
	}
	return page
}
