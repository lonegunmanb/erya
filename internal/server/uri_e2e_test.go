package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	e2eLocalWS     = domain.WorkspaceID("ws_e2e01")
	e2eForeignWS   = domain.WorkspaceID("ws_foreign99")
	e2eObjShopID   = "obj:01j9x7k2m9a1b2c3d4e5f6g7h8"
	e2eObjSecretID = "obj:01j9x7k2m9a1b2c3d4e5f6g7h9"
	e2eLegacySlash = "org:mall/lease"
)

type uriE2EFixture struct {
	wiki *wikiFixture
	srv  *server.Server
	ts   *httptest.Server
}

func newURIE2EFixture(t *testing.T) *uriE2EFixture {
	t.Helper()
	wf := newWikiFixture(t)
	store, err := collab.OpenSQLiteStore(context.Background(), filepath.Join(t.TempDir(), "collab.sqlite"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	srv, err := server.NewServer(wf.actor, server.Options{
		CollabStore: store,
		StateDir:    t.TempDir(),
		WorkspaceID: e2eLocalWS,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
	})
	return &uriE2EFixture{wiki: wf, srv: srv, ts: ts}
}

func (f *uriE2EFixture) registerEntity(
	t *testing.T,
	entityID, ownerSpace string,
	vis domain.Visibility,
	kind domain.ObjectKind,
) {
	t.Helper()
	resp, err := f.wiki.cluster.Catalog().RegisterEntity(context.Background(), catalog.RegisterEntityReq{
		EntityID:       entityID,
		OwnerSpacePath: ownerSpace,
		Visibility:     vis,
		ObjectKind:     kind,
	})
	if err != nil || resp == nil {
		t.Fatalf("RegisterEntity(%s): err=%v resp=%v", entityID, err, resp)
	}
}

func (f *uriE2EFixture) httpJSON(
	t *testing.T,
	method, path, userID string,
	body any,
) (int, []byte) {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, f.ts.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
	req.Header.Set(server.HeaderIdentityID, userID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, raw
}

func (f *uriE2EFixture) runCLI(t *testing.T, userID string, args ...string) (string, string, error) {
	t.Helper()
	fullArgs := append([]string{
		"--server", f.ts.URL,
		"--principal-kind", "USER",
		"--identity", userID,
	}, args...)
	var stdout, stderr bytes.Buffer
	err := cli.ExecuteContext(context.Background(), fullArgs, nil, &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

type headerInjectRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (rt *headerInjectRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range rt.headers {
		clone.Header.Set(k, v)
	}
	return rt.base.RoundTrip(clone)
}

func (f *uriE2EFixture) connectMCP(t *testing.T, headers map[string]string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "uri-e2e-client", Version: "0.1.0"}, nil)
	httpClient := &http.Client{
		Transport: &headerInjectRoundTripper{
			base:    f.ts.Client().Transport,
			headers: headers,
		},
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:   f.ts.URL + "/mcp",
		HTTPClient: httpClient,
	}
	sess, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func (f *uriE2EFixture) connectUserMCP(t *testing.T, userID string) *mcp.ClientSession {
	t.Helper()
	return f.connectMCP(t, map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    userID,
	})
}

func TestFourSurfaceURI_REST_CLI_MCP_IdenticalCanonicalAndDisplayURI(t *testing.T) {
	f := newURIE2EFixture(t)
	f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)

	// Publish initial wiki doc with Chinese title.
	status, rawPut := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
		"base_version":     0,
		"content_markdown": "# 商铺 301\n\n初始正文。\n",
		"summary":          "initial shop 301",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT wiki status=%d body=%s", status, string(rawPut))
	}
	var putPayload struct {
		CanonicalURI string `json:"canonical_uri"`
		DisplayURI   string `json:"display_uri"`
	}
	if err := json.Unmarshal(rawPut, &putPayload); err != nil {
		t.Fatalf("decode PUT wiki: %v", err)
	}
	wantCanonical := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjShopID
	wantInitialDisplay := "erya://" + string(e2eLocalWS) + "/objects/%E5%95%86%E9%93%BA-301~" + e2eObjShopID
	if putPayload.CanonicalURI != wantCanonical || putPayload.DisplayURI != wantInitialDisplay {
		t.Fatalf("PUT wiki URIs = (%q, %q), want (%q, %q)",
			putPayload.CanonicalURI, putPayload.DisplayURI, wantCanonical, wantInitialDisplay)
	}

	// 1. REST GET /api/v1/wiki/{id} and GET /api/v1/resolve.
	status, rawWiki := f.httpJSON(t, http.MethodGet, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", nil)
	if status != http.StatusOK {
		t.Fatalf("GET wiki status=%d body=%s", status, string(rawWiki))
	}
	var wikiResp struct {
		CanonicalURI string `json:"canonical_uri"`
		DisplayURI   string `json:"display_uri"`
	}
	if err := json.Unmarshal(rawWiki, &wikiResp); err != nil {
		t.Fatalf("decode GET wiki: %v", err)
	}
	if wikiResp.CanonicalURI != wantCanonical || wikiResp.DisplayURI != wantInitialDisplay {
		t.Fatalf("REST GET wiki URIs = (%q, %q), want (%q, %q)",
			wikiResp.CanonicalURI, wikiResp.DisplayURI, wantCanonical, wantInitialDisplay)
	}

	// 2. CLI `erya resolve --json`.
	stdout, stderr, err := f.runCLI(t, "user:admin", "resolve", wantCanonical, "--json")
	if err != nil {
		t.Fatalf("CLI resolve failed: %v stderr=%s", err, stderr)
	}
	var cliResolved server.ResolvedResource
	if err := json.Unmarshal([]byte(stdout), &cliResolved); err != nil {
		t.Fatalf("decode CLI resolve: %v stdout=%s", err, stdout)
	}
	if cliResolved.CanonicalURI != wantCanonical || cliResolved.DisplayURI != wantInitialDisplay {
		t.Fatalf("CLI resolve URIs = (%q, %q), want (%q, %q)",
			cliResolved.CanonicalURI, cliResolved.DisplayURI, wantCanonical, wantInitialDisplay)
	}

	// 3. MCP templates + resources/read + erya_resolve.
	sess := f.connectUserMCP(t, "user:admin")
	tplRes, err := sess.ListResourceTemplates(context.Background(), nil)
	if err != nil {
		t.Fatalf("MCP ListResourceTemplates: %v", err)
	}
	wantTemplates := map[string]bool{
		"erya://{ws_id}/objects/{entity_id}":         false,
		"erya://{ws_id}/spaces/{space_path}":         false,
		"erya://{ws_id}/manifests/{manifest_digest}": false,
		"erya://{ws_id}/drafts/{draft_id}":           false,
	}
	for _, tpl := range tplRes.ResourceTemplates {
		if _, ok := wantTemplates[tpl.URITemplate]; ok {
			wantTemplates[tpl.URITemplate] = true
		}
		if strings.HasPrefix(tpl.URITemplate, "erya://") && !strings.Contains(tpl.URITemplate, "{ws_id}") &&
			!strings.HasPrefix(tpl.URITemplate, "erya://events/") {
			t.Fatalf("found legacy URI template without {ws_id}: %s", tpl.URITemplate)
		}
	}
	for tpl, seen := range wantTemplates {
		if !seen {
			t.Fatalf("missing required MCP resource template %q", tpl)
		}
	}

	readRes, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: wantInitialDisplay})
	if err != nil {
		t.Fatalf("MCP ReadResource: %v", err)
	}
	if len(readRes.Contents) != 1 || readRes.Contents[0].URI != wantCanonical {
		t.Fatalf("MCP ReadResource contents URI = %+v, want %q", readRes.Contents, wantCanonical)
	}
	var mcpResolved server.ResolvedResource
	if err := json.Unmarshal([]byte(readRes.Contents[0].Text), &mcpResolved); err != nil {
		t.Fatalf("decode MCP resource: %v", err)
	}
	if mcpResolved.CanonicalURI != wantCanonical || mcpResolved.DisplayURI != wantInitialDisplay {
		t.Fatalf("MCP resource URIs = (%q, %q), want (%q, %q)",
			mcpResolved.CanonicalURI, mcpResolved.DisplayURI, wantCanonical, wantInitialDisplay)
	}

	// 4. CE-19 Rename + Directory Move: old display_uri still resolves identically across REST, CLI, and MCP.
	status, rawRename := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
		"base_version":     1,
		"content_markdown": "# 商铺 A\n\n改名后正文。\n",
		"summary":          "rename to shop A",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT rename status=%d body=%s", status, string(rawRename))
	}
	status, rawMove := f.httpJSON(t, http.MethodPost, "/api/v1/entities/move", "user:admin", map[string]any{
		"entity_id":       e2eObjShopID,
		"from_space_path": "/a",
		"to_space_path":   "/b",
	})
	if status != http.StatusOK {
		t.Fatalf("POST move status=%d body=%s", status, string(rawMove))
	}
	wantRenamedDisplay := "erya://" + string(e2eLocalWS) + "/objects/%E5%95%86%E9%93%BA-A~" + e2eObjShopID

	// REST resolve using OLD display_uri.
	status, rawOldResolve := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(wantInitialDisplay), "user:admin", nil)
	if status != http.StatusOK {
		t.Fatalf("REST resolve old display_uri status=%d body=%s", status, string(rawOldResolve))
	}
	var restAfter server.ResolvedResource
	if err := json.Unmarshal(rawOldResolve, &restAfter); err != nil {
		t.Fatalf("decode REST resolve after rename: %v", err)
	}
	if restAfter.CanonicalURI != wantCanonical || restAfter.DisplayURI != wantRenamedDisplay || restAfter.OwnerSpacePath != "/b" {
		t.Fatalf("REST resolve after rename/move = %+v", restAfter)
	}

	// CLI resolve + CLI wiki get using OLD display_uri.
	stdout, stderr, err = f.runCLI(t, "user:admin", "resolve", wantInitialDisplay, "--json")
	if err != nil {
		t.Fatalf("CLI resolve old display_uri failed: %v stderr=%s", err, stderr)
	}
	var cliAfter server.ResolvedResource
	if err := json.Unmarshal([]byte(stdout), &cliAfter); err != nil {
		t.Fatalf("decode CLI resolve after rename: %v", err)
	}
	if cliAfter.CanonicalURI != restAfter.CanonicalURI || cliAfter.DisplayURI != restAfter.DisplayURI {
		t.Fatalf("CLI/REST parity mismatch after rename: cli=(%q,%q) rest=(%q,%q)",
			cliAfter.CanonicalURI, cliAfter.DisplayURI, restAfter.CanonicalURI, restAfter.DisplayURI)
	}
	stdout, stderr, err = f.runCLI(t, "user:admin", "wiki", "get", wantInitialDisplay, "--json")
	if err != nil {
		t.Fatalf("CLI wiki get with old display_uri failed: %v stderr=%s", err, stderr)
	}
	if !strings.Contains(stdout, e2eObjShopID) || !strings.Contains(stdout, `"/b"`) || !strings.Contains(stdout, "商铺 A") {
		t.Fatalf("CLI wiki get did not resolve old display_uri to renamed/moved entity: %s", stdout)
	}

	// MCP resources/read + erya_wiki_get using OLD display_uri.
	readAfter, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: wantInitialDisplay})
	if err != nil {
		t.Fatalf("MCP ReadResource old display_uri: %v", err)
	}
	var mcpAfter server.ResolvedResource
	if err := json.Unmarshal([]byte(readAfter.Contents[0].Text), &mcpAfter); err != nil {
		t.Fatalf("decode MCP resource after rename: %v", err)
	}
	if mcpAfter.CanonicalURI != restAfter.CanonicalURI || mcpAfter.DisplayURI != restAfter.DisplayURI {
		t.Fatalf("MCP/REST parity mismatch after rename: mcp=(%q,%q) rest=(%q,%q)",
			mcpAfter.CanonicalURI, mcpAfter.DisplayURI, restAfter.CanonicalURI, restAfter.DisplayURI)
	}
	wikiToolRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "wiki_get",
		Arguments: map[string]any{"entity_id": wantInitialDisplay},
	})
	if err != nil || wikiToolRes.IsError {
		t.Fatalf("MCP wiki_get with old display_uri failed: err=%v res=%+v", err, wikiToolRes)
	}
	toolText := wikiToolRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(toolText, wantRenamedDisplay) {
		t.Fatalf("MCP wiki_get missing updated display_uri %q: %s", wantRenamedDisplay, toolText)
	}

	// 5. Draft REST responses emit canonical_uri and display_uri.
	status, rawDraft := f.httpJSON(t, http.MethodPut, "/api/v1/drafts?entity_id="+url.QueryEscape(e2eObjShopID), "user:admin", map[string]any{
		"expected_rev":     0,
		"content_markdown": "# 商铺 A\n\n草稿内容。\n",
		"summary":          "draft",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT draft status=%d body=%s", status, string(rawDraft))
	}
	var draftPayload struct {
		DraftID      string `json:"draft_id"`
		CanonicalURI string `json:"canonical_uri"`
		DisplayURI   string `json:"display_uri"`
	}
	if err := json.Unmarshal(rawDraft, &draftPayload); err != nil {
		t.Fatalf("decode PUT draft: %v", err)
	}
	wantDraftURI := "erya://" + string(e2eLocalWS) + "/drafts/" + draftPayload.DraftID
	if draftPayload.DraftID == "" || draftPayload.CanonicalURI != wantDraftURI || draftPayload.DisplayURI != wantDraftURI {
		t.Fatalf("draft URIs = (%q, %q), want %q", draftPayload.CanonicalURI, draftPayload.DisplayURI, wantDraftURI)
	}
}

func TestFourSurfaceURI_MCPToolRejectsForeignWorkspaceURI(t *testing.T) {
	f := newURIE2EFixture(t)
	f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
	status, rawPut := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
		"base_version":     0,
		"content_markdown": "# Local Shop\n",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT wiki status=%d body=%s", status, string(rawPut))
	}

	foreignURI := "erya://" + string(e2eForeignWS) + "/objects/" + e2eObjShopID
	sess := f.connectUserMCP(t, "user:admin")

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "wiki_get", args: map[string]any{"entity_id": foreignURI}},
		{name: "erya_entity_export_jsonld", args: map[string]any{"entity_id": foreignURI}},
		{name: "erya_draft_get", args: map[string]any{"entity_id": foreignURI}},
	} {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      tc.name,
			Arguments: tc.args,
		})
		if err != nil {
			t.Fatalf("%s unexpected transport error: %v", tc.name, err)
		}
		if !res.IsError {
			t.Fatalf("%s silently accepted foreign workspace URI %q: %+v", tc.name, foreignURI, res)
		}
		body := res.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(body, domain.URIErrCodeWorkspaceMismatch) {
			t.Fatalf("%s expected %s, got: %s", tc.name, domain.URIErrCodeWorkspaceMismatch, body)
		}
	}

	if _, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: foreignURI}); err == nil {
		t.Fatalf("MCP ReadResource accepted foreign workspace URI %q", foreignURI)
	}

	// CLI must also fail closed on foreign workspace URIs.
	if _, stderr, err := f.runCLI(t, "user:admin", "resolve", foreignURI); err == nil {
		t.Fatalf("CLI resolve accepted foreign workspace URI")
	} else if !strings.Contains(stderr, domain.URIErrCodeWorkspaceMismatch) {
		t.Fatalf("CLI resolve foreign workspace stderr = %q, want %s", stderr, domain.URIErrCodeWorkspaceMismatch)
	}
	if _, stderr, err := f.runCLI(t, "user:admin", "entity", "export-jsonld", foreignURI); err == nil {
		t.Fatalf("CLI export-jsonld accepted foreign workspace URI")
	} else if !strings.Contains(stderr, domain.URIErrCodeWorkspaceMismatch) {
		t.Fatalf("CLI export-jsonld foreign workspace stderr = %q, want %s", stderr, domain.URIErrCodeWorkspaceMismatch)
	}
}

func TestFourSurfaceURI_CE19_OpaqueRedactionAndHeadlessMCP(t *testing.T) {
	f := newURIE2EFixture(t)
	f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
	f.registerEntity(t, e2eObjSecretID, "/b", domain.VisibilityPublic, domain.ObjectKindEntity)

	// Seed active evidence claims on both endpoints, publish wiki, and create active PeerLink -> secret object.
	stage6Flag(t, f.wiki.testAPI, "/a", "shop", e2eObjShopID, domain.PolarityPositive)
	stage6Flag(t, f.wiki.testAPI, "/b", "secret", e2eObjSecretID, domain.PolarityPositive)
	status, raw := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
		"base_version":     0,
		"content_markdown": "# Public Shop\n",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT wiki status=%d body=%s", status, string(raw))
	}
	status, rawLink := f.httpJSON(t, http.MethodPost, "/api/v1/links", "user:admin", map[string]any{
		"link_id":               "link-shop-secret",
		"source_space_path":     "/a",
		"source_entity_id":      e2eObjShopID,
		"target_space_path":     "/b",
		"target_entity_id":      e2eObjSecretID,
		"predicate":             "flagged",
		"evidence_origin_space": "/a",
		"evidence_claim_id":     "claim-shop",
	})
	if status != http.StatusOK && status != http.StatusCreated && status != http.StatusAccepted {
		t.Fatalf("POST /api/v1/links status=%d body=%s", status, string(rawLink))
	}
	for _, side := range []string{"SOURCE", "TARGET"} {
		_, _ = f.httpJSON(t, http.MethodPost, "/api/v1/links/link-shop-secret/review", "user:admin", map[string]any{
			"side":             side,
			"expected_version": 1,
			"approve":          true,
			"comment":          "approve for CE-19",
		})
	}

	// Fence /b as PRIVATE and grant user:outsider read on /a only so outsider can read
	// e2eObjShopID but NOT e2eObjSecretID -> JSON-LD must emit opaque:link-shop-secret.
	grantTestPermission(t, f.wiki.testAPI, adminHeaders(), "/a", "user:outsider", 1)
	status, raw = f.httpJSON(t, http.MethodPut, "/api/v1/spaces/vault-fence", "user:admin", map[string]any{
		"space_path":  "/b",
		"vault_fence": true,
	})
	if status != http.StatusOK {
		t.Fatalf("vault-fence status=%d body=%s", status, string(raw))
	}
	status, raw = f.httpJSON(t, http.MethodPut, "/api/v1/spaces/visibility", "user:admin", map[string]any{
		"space_path":                "/b",
		"package_visibility":        "PRIVATE",
		"default_object_visibility": "PRIVATE",
	})
	if status != http.StatusOK {
		t.Fatalf("visibility status=%d body=%s", status, string(raw))
	}

	// Unauthorized user:outsider exports JSON-LD via REST, CLI, and MCP -> must get opaque:link-shop-secret and NEVER e2eObjSecretID.
	status, rawLD := f.httpJSON(t, http.MethodGet, "/api/v1/entities/"+url.PathEscape(e2eObjShopID)+"/export.jsonld", "user:outsider", nil)
	if status != http.StatusOK {
		t.Fatalf("REST export.jsonld status=%d body=%s", status, string(rawLD))
	}
	if strings.Contains(string(rawLD), e2eObjSecretID) || !strings.Contains(string(rawLD), "opaque:link-shop-secret") {
		t.Fatalf("REST JSON-LD opaque redaction failed: %s", string(rawLD))
	}

	cliOut, cliErr, err := f.runCLI(t, "user:outsider", "entity", "export-jsonld", "erya://"+string(e2eLocalWS)+"/objects/public-shop~"+e2eObjShopID)
	if err != nil {
		t.Fatalf("CLI export-jsonld failed: %v stderr=%s", err, cliErr)
	}
	if strings.Contains(cliOut, e2eObjSecretID) || !strings.Contains(cliOut, "opaque:link-shop-secret") {
		t.Fatalf("CLI JSON-LD opaque redaction failed: %s", cliOut)
	}

	outsiderMCP := f.connectUserMCP(t, "user:outsider")
	mcpLD, err := outsiderMCP.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "erya_entity_export_jsonld",
		Arguments: map[string]any{"entity_id": "erya://" + string(e2eLocalWS) + "/objects/public-shop~" + e2eObjShopID},
	})
	if err != nil || mcpLD.IsError {
		t.Fatalf("MCP export.jsonld failed: err=%v res=%+v", err, mcpLD)
	}
	mcpLDText := mcpLD.Content[0].(*mcp.TextContent).Text
	if strings.Contains(mcpLDText, e2eObjSecretID) || !strings.Contains(mcpLDText, "opaque:link-shop-secret") {
		t.Fatalf("MCP JSON-LD opaque redaction failed: %s", mcpLDText)
	}

	// Headless MCP: delegated agent patches draft without focus_ref using erya:// draft URI.
	status, rawDraft := f.httpJSON(t, http.MethodPut, "/api/v1/drafts?entity_id="+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
		"expected_rev":     0,
		"content_markdown": "# Public Shop\n\n[[state:draft*initial|Draft]]\n",
		"summary":          "seed draft",
	})
	if status != http.StatusOK {
		t.Fatalf("PUT draft status=%d body=%s", status, string(rawDraft))
	}
	var draftObj struct {
		DraftID  string `json:"draft_id"`
		DraftRev uint64 `json:"draft_rev"`
	}
	if err := json.Unmarshal(rawDraft, &draftObj); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	status, rawDlg := f.httpJSON(t, http.MethodPost, "/api/v1/auth/delegations", "user:admin", map[string]any{
		"agent_id":   "agent:helper",
		"draft_id":   draftObj.DraftID,
		"scopes":     []string{"draft:read", "draft:write"},
		"expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	})
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("create delegation status=%d body=%s", status, string(rawDlg))
	}
	var dlgResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rawDlg, &dlgResp); err != nil || dlgResp.Token == "" {
		t.Fatalf("decode delegation token: err=%v body=%s", err, string(rawDlg))
	}

	// Grant agent:helper ceiling on /a so triple-intersection passes for delegated draft patch.
	status, rawCeil := f.httpJSON(t, http.MethodPut, "/api/v1/agents/ceilings", "user:admin", map[string]any{
		"agent_id":         "agent:helper",
		"max_perm":         3,
		"allowed_prefixes": []string{"/a"},
	})
	if status != http.StatusOK {
		t.Fatalf("set agent ceiling status=%d body=%s", status, string(rawCeil))
	}
	agentMCP := f.connectMCP(t, map[string]string{
		server.HeaderDelegationToken: dlgResp.Token,
	})
	draftURI := "erya://" + string(e2eLocalWS) + "/drafts/" + draftObj.DraftID
	patchRes, err := agentMCP.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "erya_draft_patch",
		Arguments: map[string]any{
			"draft_id":     draftURI,
			"base_rev":     draftObj.DraftRev,
			"operation_id": "op-headless-uri-1",
			"operations": []map[string]any{{
				"op":       "replace_hunk",
				"old_text": "[[state:draft*initial|Draft]]",
				"new_text": "[[state:draft*initial|Draft]]\n[[state:active|Active]]",
			}},
		},
	})
	if err != nil || patchRes.IsError {
		var body string
		if patchRes != nil && len(patchRes.Content) > 0 {
			if tc, ok := patchRes.Content[0].(*mcp.TextContent); ok {
				body = tc.Text
			}
		}
		t.Fatalf("headless MCP erya_draft_patch via URI failed: err=%v body=%s", err, body)
	}
}

// TestFourSurfaceURI_Adversarial exercises all 5 mechanical adversarial probes
// across REST, CLI, and MCP URI integration:
//   - Probe 1 (Sibling Entrypoints & Concurrency): probe1_concurrent_slug_normalization_and_subscription_dedup
//   - Probe 2 (Shared Key-Space & Cross-Workspace Collision): probe2_cross_workspace_identical_id_isolation
//   - Probe 3 (Independent Oracle & Lifecycle Survival): probe3_rename_move_lifecycle_survival_and_single_notification_oracle
//   - Probe 4 (Fault-Rollback Purity & Principal Switch): probe4_unauthorized_indistinguishable_not_found_and_malformed_uris
//   - Probe 5 (Zero-Bypass External Seam & Production Assembly): probe5_real_wire_legacy_slash_id_and_utf8_slug_jsonld
func TestFourSurfaceURI_Adversarial(t *testing.T) {
	t.Run("probe1_concurrent_slug_normalization_and_subscription_dedup", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		status, _ := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
			"base_version":     0,
			"content_markdown": "# Shop Canonical\n",
		})
		if status != http.StatusOK {
			t.Fatalf("PUT wiki status=%d", status)
		}

		canonicalURI := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjShopID
		sluggedURIs := []string{
			"erya://" + string(e2eLocalWS) + "/objects/old-slug-1~" + e2eObjShopID,
			"erya://" + string(e2eLocalWS) + "/objects/old-slug-2~" + e2eObjShopID,
			"erya://" + string(e2eLocalWS) + "/objects/shop-canonical~" + e2eObjShopID,
		}

		// Subscribe via MCP using three distinct display slugs -> must collapse to 1 canonical key.
		sess := f.connectUserMCP(t, "user:admin")
		for _, u := range sluggedURIs {
			if err := sess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: u}); err != nil {
				t.Fatalf("MCP Subscribe(%q): %v", u, err)
			}
		}

		// Interleave concurrent REST resolves + MCP reads across different slugs under -race.
		var wg sync.WaitGroup
		errCh := make(chan error, 24)
		for i := 0; i < 6; i++ {
			u := sluggedURIs[i%len(sluggedURIs)]
			wg.Add(2)
			go func(target string) {
				defer wg.Done()
				code, raw := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(target), "user:admin", nil)
				if code != http.StatusOK {
					errCh <- context.DeadlineExceeded
					return
				}
				var res server.ResolvedResource
				if err := json.Unmarshal(raw, &res); err != nil || res.CanonicalURI != canonicalURI {
					errCh <- context.Canceled
				}
			}(u)
			go func(target string) {
				defer wg.Done()
				res, err := sess.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: target})
				if err != nil {
					errCh <- err
					return
				}
				if len(res.Contents) != 1 || res.Contents[0].URI != canonicalURI {
					errCh <- context.Canceled
				}
			}(u)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent slug resolution failed: %v", err)
		}
	})

	t.Run("probe2_cross_workspace_identical_id_isolation", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		foreignURI := "erya://" + string(e2eForeignWS) + "/objects/" + e2eObjShopID

		code, raw := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(foreignURI), "user:admin", nil)
		if code != http.StatusBadRequest || !strings.Contains(string(raw), domain.URIErrCodeWorkspaceMismatch) {
			t.Fatalf("REST resolve foreign workspace = (%d, %s), want 400 %s", code, string(raw), domain.URIErrCodeWorkspaceMismatch)
		}
	})

	t.Run("probe3_rename_move_lifecycle_survival_and_single_notification_oracle", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		status, _ := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
			"base_version":     0,
			"content_markdown": "# First Name\n",
		})
		if status != http.StatusOK {
			t.Fatalf("PUT wiki status=%d", status)
		}

		// Subscribe with two different slugs on the same stateful session ->
		// verify SubscriptionHub collapses both into exactly 1 canonical_uri key
		// and 0 slugged keys, then unsubscribing via a third slug clears it.
		sess := f.connectMCP(t, map[string]string{
			server.HeaderPrincipalKind: string(protocol.PrincipalUser),
			server.HeaderIdentityID:    "user:admin",
			"Mcp-Protocol-Version":     "2025-11-25",
		})
		canonicalURI := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjShopID
		slugAlpha := "erya://" + string(e2eLocalWS) + "/objects/slug-alpha~" + e2eObjShopID
		slugBeta := "erya://" + string(e2eLocalWS) + "/objects/slug-beta~" + e2eObjShopID
		slugGamma := "erya://" + string(e2eLocalWS) + "/objects/slug-gamma~" + e2eObjShopID

		if err := sess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: slugAlpha}); err != nil {
			t.Fatalf("subscribe slug-alpha: %v", err)
		}
		if err := sess.Subscribe(context.Background(), &mcp.SubscribeParams{URI: slugBeta}); err != nil {
			t.Fatalf("subscribe slug-beta: %v", err)
		}
		subs := f.srv.MCPServer().Subscriptions()
		if got := subs.ActiveSubscribers(canonicalURI); got != 1 {
			t.Fatalf("ActiveSubscribers(canonicalURI) = %d, want 1", got)
		}
		if got := subs.ActiveSubscribers(slugAlpha); got != 0 {
			t.Fatalf("ActiveSubscribers(slugAlpha) = %d, want 0 (duplicate slug key!)", got)
		}
		if got := subs.ActiveSubscribers(slugBeta); got != 0 {
			t.Fatalf("ActiveSubscribers(slugBeta) = %d, want 0 (duplicate slug key!)", got)
		}
		// Unsubscribe using a third slug -> must remove the single canonical subscription cleanly.
		if err := sess.Unsubscribe(context.Background(), &mcp.UnsubscribeParams{URI: slugGamma}); err != nil {
			t.Fatalf("unsubscribe slug-gamma: %v", err)
		}
		if got := subs.ActiveSubscribers(canonicalURI); got != 0 {
			t.Fatalf("ActiveSubscribers(canonicalURI) after unsubscribe = %d, want 0", got)
		}
	})

	t.Run("probe4_unauthorized_indistinguishable_not_found_and_malformed_uris", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjSecretID, "/b", domain.VisibilityPrivate, domain.ObjectKindEntity)
		status, _ := f.httpJSON(t, http.MethodPut, "/api/v1/spaces/vault-fence", "user:admin", map[string]any{
			"space_path":  "/b",
			"vault_fence": true,
		})
		if status != http.StatusOK {
			t.Fatalf("vault-fence status=%d", status)
		}
		status, _ = f.httpJSON(t, http.MethodPut, "/api/v1/spaces/visibility", "user:admin", map[string]any{
			"space_path":                "/b",
			"package_visibility":        "PRIVATE",
			"default_object_visibility": "PRIVATE",
		})
		if status != http.StatusOK {
			t.Fatalf("visibility status=%d", status)
		}

		secretURI := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjSecretID
		missingURI := "erya://" + string(e2eLocalWS) + "/objects/obj:01j9x7k2m9a1b2c3d4e5f6g7zz"
		c1, b1 := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(secretURI), "user:outsider", nil)
		c2, b2 := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(missingURI), "user:outsider", nil)
		if c1 != http.StatusNotFound || c2 != http.StatusNotFound || string(b1) != string(b2) {
			t.Fatalf("unauthorized vs missing must be indistinguishable: (%d,%s) vs (%d,%s)", c1, string(b1), c2, string(b2))
		}

		// Double-encoded traversal rejected cleanly.
		badURI := "erya://" + string(e2eLocalWS) + "/objects/org:mall%252Flease"
		code, rawBad := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(badURI), "user:admin", nil)
		if code != http.StatusBadRequest || !strings.Contains(string(rawBad), domain.URIErrCodeDoubleEncoding) {
			t.Fatalf("double-encoded URI = (%d, %s), want 400 %s", code, string(rawBad), domain.URIErrCodeDoubleEncoding)
		}
	})

	t.Run("probe5_real_wire_legacy_slash_id_and_utf8_slug_jsonld", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eLegacySlash, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		status, rawPut := f.httpJSON(t, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(e2eLegacySlash), "user:admin", map[string]any{
			"base_version":     0,
			"content_markdown": "# 租赁部\n\nLegacy slash ID entity.\n",
		})
		if status != http.StatusOK {
			t.Fatalf("PUT legacy slash wiki status=%d body=%s", status, string(rawPut))
		}
		wantCanonical := "erya://" + string(e2eLocalWS) + "/objects/org:mall%2Flease"
		wantDisplay := "erya://" + string(e2eLocalWS) + "/objects/%E7%A7%9F%E8%B5%81%E9%83%A8~org:mall%2Flease"

		// CLI export-jsonld with UTF-8 display_uri for legacy slash ID.
		stdout, stderr, err := f.runCLI(t, "user:admin", "entity", "export-jsonld", wantDisplay)
		if err != nil {
			t.Fatalf("CLI export-jsonld legacy slash failed: %v stderr=%s", err, stderr)
		}
		var doc server.JSONLDDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatalf("decode JSON-LD: %v stdout=%s", err, stdout)
		}
		if doc.ID != wantCanonical {
			t.Fatalf("JSON-LD @id = %q, want slug-free canonical %q", doc.ID, wantCanonical)
		}
		if strings.Contains(doc.ID, "~") {
			t.Fatalf("JSON-LD @id must never contain display slug '~': %q", doc.ID)
		}
		if doc.Label != "租赁部" {
			t.Fatalf("JSON-LD rdfs:label = %q, want 租赁部", doc.Label)
		}
	})
}

func TestFourSurfaceURI_QCRound1Regressions(t *testing.T) {
	t.Run("QC001_replay_uri_title_redaction", func(t *testing.T) {
		f := newProcessPublishFixture(t)
		seedLeasingGuard(t, f)
		f.publish(t, leasingDef, 0, leasingMarkdown)
		const privateObj = "person:vault-contact"
		processPublishRegister(t, f, privateObj, "/vault", domain.ObjectKindEntity, domain.VisibilityPrivate)
		const secretLabel = "ConfidentialContactLabel"
		f.publish(t, leasingInstance, 0, "# Case [[entity:"+privateObj+"|"+secretLabel+"]]\n\n"+leasingBinding)

		headers := adminHeaders()
		headers["X-Erya-Identity-ID"] = "user:alice"
		code, raw := processPublishRaw(
			t, f, http.MethodPost, "/api/v1/processes/"+leasingInstance+"/replay",
			headers, `{"effective_at":"2026-12-25T14:40:00Z","known_at":"2026-12-25T14:45:00Z"}`,
		)
		if code != http.StatusOK {
			t.Fatalf("replay status=%d body=%s", code, raw)
		}
		var resp struct {
			CanonicalURI string `json:"canonical_uri"`
			DisplayURI   string `json:"display_uri"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode replay: %v", err)
		}
		if !strings.HasSuffix(resp.CanonicalURI, "/objects/"+leasingInstance) {
			t.Fatalf("unexpected canonical_uri %q", resp.CanonicalURI)
		}
		if strings.Contains(resp.DisplayURI, secretLabel) || strings.Contains(string(raw), secretLabel) {
			t.Fatalf("replay leaked restricted title material: %s", string(raw))
		}
	})

	t.Run("QC002_diff_upgrade_manifest_uri_pairs", func(t *testing.T) {
		f := newProcessPublishFixture(t)
		manifest := replayPublish061(t, f, leasingMarkdown)
		registerLeasingDiffTarget(t, f, manifest)
		code, raw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), leasingCutJSON)
		if code != http.StatusOK {
			t.Fatalf("diff-upgrade status=%d body=%s", code, raw)
		}
		var payload struct {
			Replay struct {
				Pinned struct {
					ProcessDefVersion uint64 `json:"process_def_version"`
					CanonicalURI      string `json:"canonical_uri"`
					DisplayURI        string `json:"display_uri"`
				} `json:"pinned"`
				Target struct {
					ProcessDefVersion uint64 `json:"process_def_version"`
					CanonicalURI      string `json:"canonical_uri"`
					DisplayURI        string `json:"display_uri"`
				} `json:"target"`
			} `json:"replay"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode diff-upgrade: %v body=%s", err, raw)
		}
		if !strings.HasSuffix(payload.Replay.Pinned.CanonicalURI, "/manifests/"+manifest.SemanticDigest) ||
			payload.Replay.Pinned.DisplayURI != payload.Replay.Pinned.CanonicalURI {
			t.Fatalf("pinned manifest URIs invalid: %+v (body=%s)", payload.Replay.Pinned, raw)
		}
		if payload.Replay.Target.ProcessDefVersion == 0 ||
			!strings.Contains(payload.Replay.Target.CanonicalURI, "/manifests/sha256:") ||
			payload.Replay.Target.DisplayURI != payload.Replay.Target.CanonicalURI ||
			payload.Replay.Target.CanonicalURI == payload.Replay.Pinned.CanonicalURI {
			t.Fatalf("target manifest URIs invalid: %+v (body=%s)", payload.Replay.Target, raw)
		}
	})

	t.Run("QC003_collaboration_draft_uri_pairs", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		code, raw := f.httpJSON(t, http.MethodPut, "/api/v1/drafts?entity_id="+url.PathEscape(e2eObjShopID), "user:admin", map[string]any{
			"expected_rev":     0,
			"content_markdown": "# Draft\n\n[[state:init*initial|Init]]\n",
		})
		var draft struct {
			DraftID      string `json:"draft_id"`
			DraftRev     uint64 `json:"draft_rev"`
			CanonicalURI string `json:"canonical_uri"`
			DisplayURI   string `json:"display_uri"`
		}
		if code != http.StatusOK || json.Unmarshal(raw, &draft) != nil || draft.DraftID == "" {
			t.Fatalf("seed draft: %d %s", code, raw)
		}
		wantURI := "erya://" + string(e2eLocalWS) + "/drafts/" + draft.DraftID

		// 1. Delta list
		code, raw = f.httpJSON(t, http.MethodGet, "/api/v1/drafts/"+url.PathEscape(draft.DraftID)+"/deltas?after_rev=1", "user:admin", nil)
		if code != http.StatusOK || !strings.Contains(string(raw), wantURI) || !strings.Contains(string(raw), `"display_uri"`) {
			t.Fatalf("delta list missing URI pair: %d %s", code, raw)
		}

		// 2. Delta submit
		code, raw = f.httpJSON(t, http.MethodPost, "/api/v1/drafts/"+url.PathEscape(draft.DraftID)+"/deltas", "user:admin", map[string]any{
			"expected_rev": draft.DraftRev,
			"operation_id": "op-qc003-delta-1",
			"changes":      []map[string]any{{"from": 0, "to": 7, "insert": "# Draft2"}},
		})
		if code != http.StatusOK || !strings.Contains(string(raw), wantURI) || !strings.Contains(string(raw), `"display_uri"`) {
			t.Fatalf("delta submit missing URI pair: %d %s", code, raw)
		}
		var afterDelta struct {
			DraftRev uint64 `json:"draft_rev"`
		}
		_ = json.Unmarshal(raw, &afterDelta)

		// 3. Semantic patch
		code, raw = f.httpJSON(t, http.MethodPost, "/api/v1/drafts/"+url.PathEscape(draft.DraftID)+"/patch", "user:admin", map[string]any{
			"base_rev":     afterDelta.DraftRev,
			"operation_id": "op-qc003-patch-1",
			"operations": []map[string]any{{
				"op":       "replace_hunk",
				"old_text": "[[state:init*initial|Init]]",
				"new_text": "[[state:init*initial|Init]]\n[[state:done*terminal|Done]]",
			}},
		})
		if code != http.StatusOK || !strings.Contains(string(raw), wantURI) || !strings.Contains(string(raw), `"display_uri"`) {
			t.Fatalf("semantic patch missing URI pair: %d %s", code, raw)
		}

		// 4. Invalid revision preserves error envelope without URI pollution
		code, raw = f.httpJSON(t, http.MethodPost, "/api/v1/drafts/"+url.PathEscape(draft.DraftID)+"/deltas", "user:admin", map[string]any{
			"expected_rev": 999,
			"operation_id": "op-qc003-stale",
			"changes":      []map[string]any{{"from": 0, "to": 1, "insert": "X"}},
		})
		if code != http.StatusConflict || strings.Contains(string(raw), `"canonical_uri"`) {
			t.Fatalf("stale delta should preserve 409 error envelope: %d %s", code, raw)
		}
	})

	t.Run("QC004_mcp_20260728_listen_canonical_keys", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		canonical := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjShopID
		slugA := strings.Replace(canonical, "/objects/", "/objects/old-a~", 1)
		slugB := strings.Replace(canonical, "/objects/", "/objects/old-b~", 1)
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":"qc-listen","method":"subscriptions/listen","params":{"notifications":{"resourceSubscriptions":[%q,%q]},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"qc","version":"1"}}}}`, slugA, slugB)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.ts.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"Content-Type":          "application/json",
			"Accept":                "application/json, text/event-stream",
			"Mcp-Protocol-Version":  "2026-07-28",
			"Mcp-Method":            "subscriptions/listen",
			"X-Erya-Principal-Kind": "USER",
			"X-Erya-Identity-ID":    "user:admin",
		} {
			req.Header.Set(k, v)
		}
		res, err := f.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()

		scan := bufio.NewScanner(res.Body)
		hub := f.srv.MCPServer().Subscriptions()
		acked := false
		for scan.Scan() {
			line := scan.Text()
			if strings.Contains(line, "notifications/subscriptions/acknowledged") {
				acked = true
				if got, a, b := hub.ActiveSubscribers(canonical), hub.ActiveSubscribers(slugA), hub.ActiveSubscribers(slugB); got != 1 || a != 0 || b != 0 {
					t.Fatalf("listen keys canonical=%d slugA=%d slugB=%d ack=%s", got, a, b, line)
				}
				if err := f.srv.MCPServer().NotifyResourceUpdated(context.Background(), canonical); err != nil {
					t.Fatalf("NotifyResourceUpdated: %v", err)
				}
				continue
			}
			if acked && strings.Contains(line, "notifications/resources/updated") {
				if !strings.Contains(line, canonical) {
					t.Fatalf("expected canonical URI in notification, got %s", line)
				}
				break
			}
		}
		if !acked {
			t.Fatalf("never received subscriptions/acknowledged: status=%d err=%v", res.StatusCode, scan.Err())
		}
		cancel()
		_ = res.Body.Close()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if hub.ActiveSubscribers(canonical) == 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("canonical key not removed after listen cancel: %d", hub.ActiveSubscribers(canonical))
	})

	t.Run("QC005_QC006_QC007_QC008_QC009_QC010_CLI_and_MCP_parity", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindType)
		wikiPath := "/api/v1/wiki/" + url.PathEscape(e2eObjShopID)
		for i, title := range []string{"First Revision", "Second Revision"} {
			code, raw := f.httpJSON(t, http.MethodPut, wikiPath, "user:admin", map[string]any{
				"base_version":     i,
				"content_markdown": "# " + title + "\n",
			})
			if code != http.StatusOK {
				t.Fatalf("seed wiki rev %d: %d %s", i+1, code, raw)
			}
		}
		canonical := "erya://" + string(e2eLocalWS) + "/objects/" + e2eObjShopID
		wantDisplay := "erya://" + string(e2eLocalWS) + "/objects/Second-Revision~" + e2eObjShopID

		// QC-005: CLI wiki get ?version=1 returns rev 1; conflicting --version 2 fails.
		out, stderr, err := f.runCLI(t, "user:admin", "wiki", "get", canonical+"?version=1", "--json")
		if err != nil || !strings.Contains(out, "First Revision") {
			t.Fatalf("QC-005 expected rev 1: err=%v stderr=%s out=%s", err, stderr, out)
		}
		if _, _, err := f.runCLI(t, "user:admin", "wiki", "get", canonical+"?version=1", "--version", "2", "--json"); err == nil {
			t.Fatalf("QC-005 expected conflict error when URI ?version=1 and --version 2")
		}

		// QC-006: CLI wiki get --json preserves canonical_uri and display_uri byte-for-byte with REST & MCP.
		out, stderr, err = f.runCLI(t, "user:admin", "wiki", "get", "erya://"+string(e2eLocalWS)+"/objects/First-Revision~"+e2eObjShopID, "--json")
		if err != nil {
			t.Fatalf("QC-006 CLI wiki get failed: %v %s", err, stderr)
		}
		var cliWiki struct {
			CanonicalURI string `json:"canonical_uri"`
			DisplayURI   string `json:"display_uri"`
		}
		if err := json.Unmarshal([]byte(out), &cliWiki); err != nil {
			t.Fatalf("QC-006 decode CLI wiki JSON: %v %s", err, out)
		}
		if cliWiki.CanonicalURI != canonical || cliWiki.DisplayURI != wantDisplay {
			t.Fatalf("QC-006 CLI URI pair = (%q,%q), want (%q,%q)", cliWiki.CanonicalURI, cliWiki.DisplayURI, canonical, wantDisplay)
		}

		// QC-007: CLI space query accepts local space URI and rejects foreign authority.
		bareQ, stderr, err := f.runCLI(t, "user:admin", "space", "query", "/a", "--kind", "RAW_STATE", "--json")
		if err != nil {
			t.Fatalf("QC-007 bare space query: %v %s", err, stderr)
		}
		uriQ, stderr, err := f.runCLI(t, "user:admin", "space", "query", "erya://"+string(e2eLocalWS)+"/spaces/%2Fa", "--kind", "RAW_STATE", "--json")
		if err != nil || uriQ != bareQ {
			t.Fatalf("QC-007 URI space query mismatch: err=%v stderr=%s", err, stderr)
		}
		if _, _, err := f.runCLI(t, "user:admin", "space", "query", "erya://"+string(e2eForeignWS)+"/spaces/%2Fa", "--kind", "RAW_STATE", "--json"); err == nil {
			t.Fatalf("QC-007 expected foreign space URI rejection")
		}

		// QC-008: MCP wiki_get honors ?version=1 and rejects conflicting version / rev args.
		sess := f.connectUserMCP(t, "user:admin")
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "wiki_get",
			Arguments: map[string]any{"entity_id": canonical + "?version=1"},
		})
		if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "First Revision") {
			t.Fatalf("QC-008 expected rev 1: err=%v res=%+v", err, res)
		}
		for _, conflictKey := range []string{"version", "rev"} {
			cRes, cErr := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "wiki_get",
				Arguments: map[string]any{"entity_id": canonical + "?version=1", conflictKey: 2},
			})
			if cErr != nil || !cRes.IsError {
				t.Fatalf("QC-008 expected error for conflicting %s=2: err=%v res=%+v", conflictKey, cErr, cRes)
			}
		}

		// QC-010: CLI wiki export by stale-slug URI matches bare ID byte-for-byte (entity_id and nondefault kind preserved).
		wantExport, stderr, err := f.runCLI(t, "user:admin", "wiki", "export", e2eObjShopID, "--json")
		if err != nil {
			t.Fatalf("QC-010 bare export: %v %s", err, stderr)
		}
		gotExport, stderr, err := f.runCLI(t, "user:admin", "wiki", "export", "erya://"+string(e2eLocalWS)+"/objects/First-Revision~"+e2eObjShopID, "--json")
		if err != nil || gotExport != wantExport {
			t.Fatalf("QC-010 URI export mismatch: err=%v stderr=%s got=%s want=%s", err, stderr, gotExport, wantExport)
		}

		// QC-009: MCP entity_move normalizes from_space_path & to_space_path and rejects foreign authorities.
		localSpacePrefix := "erya://" + string(e2eLocalWS) + "/spaces/%2F"
		foreignSpacePrefix := "erya://" + string(e2eForeignWS) + "/spaces/%2F"
		for _, body := range []map[string]any{
			{"entity_id": e2eObjShopID, "from_space_path": foreignSpacePrefix + "a", "to_space_path": localSpacePrefix + "b"},
			{"entity_id": e2eObjShopID, "from_space_path": localSpacePrefix + "a", "to_space_path": foreignSpacePrefix + "b"},
		} {
			mRes, mErr := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "entity_move",
				Arguments: map[string]any{"body": body},
			})
			if mErr != nil || !mRes.IsError {
				t.Fatalf("QC-009 expected foreign space rejection: err=%v res=%+v", mErr, mRes)
			}
		}
		moveRes, moveErr := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "entity_move",
			Arguments: map[string]any{"body": map[string]any{
				"entity_id":       e2eObjShopID,
				"from_space_path": localSpacePrefix + "a",
				"to_space_path":   localSpacePrefix + "b",
			}},
		})
		if moveErr != nil || moveRes.IsError {
			t.Fatalf("QC-009 local space URI move failed: err=%v res=%+v", moveErr, moveRes)
		}
		code, rawResolved := f.httpJSON(t, http.MethodGet, "/api/v1/resolve?uri="+url.QueryEscape(canonical), "user:admin", nil)
		if code != http.StatusOK || !strings.Contains(string(rawResolved), `"/b"`) {
			t.Fatalf("QC-009 expected owner /b after move: %d %s", code, rawResolved)
		}
	})

	t.Run("QC011_web_object_deeplink_dotted_id_and_missing_asset_404", func(t *testing.T) {
		f := newURIE2EFixture(t)
		f.registerEntity(t, "document:lease.json", "/a", domain.VisibilityPublic, domain.ObjectKindEntity)
		f.registerEntity(t, e2eObjShopID, "/a", domain.VisibilityPublic, domain.ObjectKindEntity)

		for _, p := range []string{"/objects/document:lease.json", "/objects/" + e2eObjShopID} {
			code, raw := f.httpJSON(t, http.MethodGet, p, "user:admin", nil)
			if code != http.StatusOK || !strings.Contains(string(raw), "<html") {
				t.Fatalf("QC-011 expected HTML SPA shell for %s, got %d %s", p, code, raw)
			}
		}
		code, _ := f.httpJSON(t, http.MethodGet, "/assets/does-not-exist.js", "user:admin", nil)
		if code != http.StatusNotFound {
			t.Fatalf("QC-011 missing static asset must remain 404, got %d", code)
		}
	})
}
