package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const oversizedBodyBytes = (4 << 20) + 1024

type catalogEnvelope struct {
	Catalog           domain.CatalogState `json:"catalog"`
	AllowedPrefixes   []string            `json:"allowed_prefixes"`
	DeniedVaultFences []string            `json:"denied_vault_fences"`
}

type apiErrorEnvelope struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type testAPI struct {
	handler http.Handler
	cluster *actorhost.MemCluster
	server  *httptest.Server
	client  *http.Client
	prefix  string
}

type authenticatorFunc func(*http.Request) (protocol.CallerPrincipal, error)

func (f authenticatorFunc) Authenticate(r *http.Request) (protocol.CallerPrincipal, error) {
	return f(r)
}

type failingInvoker struct{}

func (failingInvoker) InvokeActor(context.Context, string, string, string, []byte) ([]byte, error) {
	return nil, errors.New("internal secret stack trace")
}

func newTestAPI(t *testing.T, opts server.Options) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(testOutboxDrainTimeout); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client()}
}

func newMountedTestAPI(t *testing.T, opts server.Options, mountPrefix string) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	root := chi.NewRouter()
	root.Mount(mountPrefix, srv.Handler())
	httpServer := httptest.NewServer(root)
	t.Cleanup(func() {
		httpServer.Close()
		if drainErr := cluster.WaitOutboxDrained(testOutboxDrainTimeout); drainErr != nil {
			t.Errorf("WaitOutboxDrained: %v", drainErr)
		}
		if closeErr := cluster.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return &testAPI{cluster: cluster, server: httpServer, client: httpServer.Client(), prefix: mountPrefix}
}

func (api *testAPI) do(
	t *testing.T,
	method, path string,
	headers map[string]string,
	body any,
) (int, []byte) {
	t.Helper()
	if api.handler != nil {
		return stage6Record(t, api.handler, method, path, headers, body)
	}
	return doHTTP(t, api.client, method, api.server.URL+path, headers, body)
}

func doHTTP(
	t *testing.T,
	client *http.Client,
	method, url string,
	headers map[string]string,
	body any,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	switch value := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(value)
	case []byte:
		reader = bytes.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close response body: %v", closeErr)
		}
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, raw
}

func adminHeaders() map[string]string {
	return headersFor(protocol.PrincipalUser, "user:admin")
}

func headersFor(kind protocol.PrincipalKind, identity string) map[string]string {
	return map[string]string{
		server.HeaderPrincipalKind: string(kind),
		server.HeaderIdentityID:    identity,
	}
}

func decodeCatalog(t *testing.T, status int, raw []byte) catalogEnvelope {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("catalog status = %d body=%s, want 200", status, raw)
	}
	var envelope catalogEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode catalog: %v body=%s", err, raw)
	}
	return envelope
}

func mustCommand(t *testing.T, status, wantStatus int, raw []byte) catalog.CatalogCommandResp {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var resp catalog.CatalogCommandResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode command response: %v body=%s", err, raw)
	}
	if !resp.Accepted {
		t.Fatalf("catalog command rejected: %+v body=%s", resp, raw)
	}
	return resp
}

func assertAPIError(t *testing.T, status, wantStatus int, wantCode string, raw []byte) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d body=%s, want %d", status, raw, wantStatus)
	}
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, raw)
	}
	if envelope.Code != wantCode {
		t.Fatalf("error code = %q body=%s, want %q", envelope.Code, raw, wantCode)
	}
	if envelope.Message == "" {
		t.Fatalf("error message is empty body=%s", raw)
	}
}

func TestCatalogAPI_FullLifecycleOverHTTP(t *testing.T) {
	api := newTestAPI(t, server.Options{})

	status, raw := api.do(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("healthz status = %d body=%s", status, raw)
	}
	var health map[string]string
	if err := json.Unmarshal(raw, &health); err != nil || health["status"] != "ok" {
		t.Fatalf("healthz body = %s err=%v", raw, err)
	}

	admin := adminHeaders()
	mustLifecycleSetup(t, api, admin)
	link := domain.SymlinkDef{
		LinkID:            "link-sales-zhang",
		ViaSpacePath:      "/general",
		HostSpacePath:     "/sales",
		EntityID:          "person:zhang",
		Mode:              domain.SymlinkRW,
		AllowedPredicates: []string{"public_note"},
		Epoch:             1,
	}
	status, raw = api.do(t, http.MethodPost, "/api/v1/symlinks", admin, link)
	mustCommand(t, status, http.StatusCreated, raw)

	assertAdminCatalogScope(t, api, admin)
	assertAgentAndAliceCatalogScope(t, api)

	status, raw = api.do(t, http.MethodDelete, "/api/v1/symlinks/link-sales-zhang", admin, nil)
	mustCommand(t, status, http.StatusOK, raw)

	status, raw = api.do(t, http.MethodGet, "/api/v1/catalog", admin, nil)
	final := decodeCatalog(t, status, raw)
	got, ok := final.Catalog.Symlinks["link-sales-zhang"]
	if !ok {
		t.Fatalf("unlinked symlink disappeared from catalog: %+v", final.Catalog.Symlinks)
	}
	if got.Active || got.Epoch != 2 {
		t.Fatalf("unlinked symlink = %+v, want inactive epoch 2", got)
	}
}

func mustLifecycleSetup(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	steps := []struct {
		method     string
		path       string
		body       any
		wantStatus int
	}{
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/sales"}, http.StatusCreated},
		{
			http.MethodPut, "/api/v1/spaces/mode",
			map[string]any{"space_path": "/sales", "explicit_mode": "AUTOPILOT"},
			http.StatusOK,
		},
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/internal"}, http.StatusCreated},
		{http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": "/internal/hr"}, http.StatusCreated},
		{
			http.MethodPut, "/api/v1/spaces/vault-fence",
			map[string]any{"space_path": "/internal/hr", "vault_fence": true},
			http.StatusOK,
		},
		{
			http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/", "subject_id": "user:alice", "perm_mask": 3},
			http.StatusOK,
		},
		{
			http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/sales", "subject_id": "agent:bot1", "perm_mask": 1},
			http.StatusOK,
		},
		{
			http.MethodPut, "/api/v1/agents/ceilings",
			map[string]any{"agent_id": "agent:bot1", "max_perm": 3, "allowed_prefixes": []string{"/sales"}},
			http.StatusOK,
		},
	}
	for _, step := range steps {
		status, raw := api.do(t, step.method, step.path, admin, step.body)
		mustCommand(t, status, step.wantStatus, raw)
	}
}

func assertAdminCatalogScope(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog", admin, nil)
	envelope := decodeCatalog(t, status, raw)
	if !slices.Equal(envelope.AllowedPrefixes, []string{"/"}) {
		t.Fatalf("admin allowed_prefixes = %v, want [/]", envelope.AllowedPrefixes)
	}
	if !slices.Equal(envelope.DeniedVaultFences, []string{"/internal/hr"}) {
		t.Fatalf("admin denied_vault_fences = %v, want [/internal/hr]", envelope.DeniedVaultFences)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode catalog fields: %v", err)
	}
	for _, key := range []string{"allowed_prefixes", "denied_vault_fences", "catalog"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("catalog JSON missing field %q body=%s", key, raw)
		}
	}
	sales := envelope.Catalog.Spaces["/sales"]
	if sales.ExplicitAgentMode == nil || *sales.ExplicitAgentMode != domain.AgentModeAutopilot {
		t.Fatalf("/sales explicit mode = %v, want AUTOPILOT", sales.ExplicitAgentMode)
	}
	if _, ok := envelope.Catalog.Spaces["/internal/hr"]; ok {
		t.Fatalf("admin catalog leaked fenced space: %+v", envelope.Catalog.Spaces["/internal/hr"])
	}
	ceiling, ok := envelope.Catalog.AgentCeilings["agent:bot1"]
	if !ok || ceiling.MaxPerm != domain.PermRead|domain.PermWrite ||
		!slices.Equal(ceiling.AllowedPrefixes, []string{"/sales"}) {
		t.Fatalf("agent:bot1 ceiling = %+v ok=%v", ceiling, ok)
	}
	link, ok := envelope.Catalog.Symlinks["link-sales-zhang"]
	if !ok || !link.Active || link.HostSpacePath != "/sales" || link.ViaSpacePath != "/general" {
		t.Fatalf("registered symlink = %+v ok=%v", link, ok)
	}
}

func assertAgentAndAliceCatalogScope(t *testing.T, api *testAPI) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog",
		headersFor(protocol.PrincipalUser, "user:alice"), nil)
	alice := decodeCatalog(t, status, raw)
	if !slices.Equal(alice.AllowedPrefixes, []string{"/"}) ||
		!slices.Equal(alice.DeniedVaultFences, []string{"/internal/hr"}) {
		t.Fatalf("alice scope = allowed %v denied %v", alice.AllowedPrefixes, alice.DeniedVaultFences)
	}

	status, raw = api.do(t, http.MethodGet, "/api/v1/catalog",
		headersFor(protocol.PrincipalAgent, "agent:bot1"), nil)
	bot := decodeCatalog(t, status, raw)
	if !slices.Equal(bot.AllowedPrefixes, []string{"/sales"}) || len(bot.DeniedVaultFences) != 0 {
		t.Fatalf("agent scope = allowed %v denied %v", bot.AllowedPrefixes, bot.DeniedVaultFences)
	}
}

type adversarialCase struct {
	name       string
	method     string
	path       string
	headers    map[string]string
	body       any
	prepare    func(t *testing.T, api *testAPI)
	wantStatus int
	wantCode   string
}

func TestCatalogAPI_Adversarial(t *testing.T) {
	admin := adminHeaders()
	cases := adversarialAuthCases()
	cases = append(cases, adversarialGovernanceCases(admin)...)
	cases = append(cases, adversarialBodyAndPathCases(admin)...)
	cases = append(cases, adversarialConflictAndNotFoundCases(admin)...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newTestAPI(t, server.Options{})
			if tc.prepare != nil {
				tc.prepare(t, api)
			}
			status, raw := api.do(t, tc.method, tc.path, tc.headers, tc.body)
			assertAPIError(t, status, tc.wantStatus, tc.wantCode, raw)
		})
	}
}

func adversarialAuthCases() []adversarialCase {
	validCreate := map[string]any{"space_path": "/sales"}
	return []adversarialCase{
		{
			name:   "axis1 missing principal headers",
			method: http.MethodGet, path: "/api/v1/catalog",
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 forged principal kind",
			method: http.MethodGet, path: "/api/v1/catalog",
			headers: map[string]string{
				server.HeaderPrincipalKind: "ROOT",
				server.HeaderIdentityID:    "user:admin",
			},
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 user kind with agent identity",
			method: http.MethodGet, path: "/api/v1/catalog",
			headers:    headersFor(protocol.PrincipalUser, "agent:bot1"),
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 user with on_behalf_of",
			method: http.MethodGet, path: "/api/v1/catalog",
			headers: map[string]string{
				server.HeaderPrincipalKind: "USER",
				server.HeaderIdentityID:    "user:alice",
				server.HeaderOnBehalfOf:    "user:admin",
			},
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 agent on_behalf_of missing user prefix",
			method: http.MethodGet, path: "/api/v1/catalog",
			headers: map[string]string{
				server.HeaderPrincipalKind: "AGENT",
				server.HeaderIdentityID:    "agent:bot1",
				server.HeaderOnBehalfOf:    "alice",
			},
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 batch id with whitespace",
			method: http.MethodGet, path: "/api/v1/catalog",
			headers: map[string]string{
				server.HeaderPrincipalKind: "USER",
				server.HeaderIdentityID:    "user:admin",
				server.HeaderBatchID:       "bad batch",
			},
			wantStatus: http.StatusUnauthorized, wantCode: "UNAUTHORIZED",
		},
		{
			name:   "axis1 agent cannot create space",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers:    headersFor(protocol.PrincipalAgent, "agent:bot1"),
			body:       validCreate,
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name:   "axis1 agent impersonating admin still forbidden",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: map[string]string{
				server.HeaderPrincipalKind: "AGENT",
				server.HeaderIdentityID:    "agent:bot1",
				server.HeaderOnBehalfOf:    "user:admin",
			},
			body:       validCreate,
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name:   "axis1 system principal cannot govern catalog",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers:    headersFor(protocol.PrincipalSystem, "system:indexer"),
			body:       validCreate,
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name:   "axis1 agent cannot register symlink",
			method: http.MethodPost, path: "/api/v1/symlinks",
			headers: headersFor(protocol.PrincipalAgent, "agent:bot1"),
			body: domain.SymlinkDef{
				LinkID: "link-agent", ViaSpacePath: "/general", HostSpacePath: "/general",
				EntityID: "person:bot", Mode: domain.SymlinkRO,
			},
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
		{
			name:   "axis1 agent cannot set agent mode",
			method: http.MethodPut, path: "/api/v1/spaces/mode",
			headers:    headersFor(protocol.PrincipalAgent, "agent:bot1"),
			body:       map[string]any{"space_path": "/sales", "explicit_mode": "AUTOPILOT"},
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
	}
}

func adversarialGovernanceCases(admin map[string]string) []adversarialCase {
	return []adversarialCase{
		{
			name:   "axis5 visible agent cannot unlink symlink",
			method: http.MethodDelete, path: "/api/v1/symlinks/link-a",
			headers:    headersFor(protocol.PrincipalAgent, "agent:bot1"),
			wantStatus: http.StatusForbidden, wantCode: "GOVERNANCE_HUMAN_ONLY",
			prepare: func(t *testing.T, api *testAPI) {
				seedTwoSymlinks(t, api, admin)
				grantTestPermission(t, api, admin, "/", "agent:bot1", 1)
				mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
					map[string]any{
						"agent_id": "agent:bot1", "max_perm": domain.PermRead,
						"allowed_prefixes": []string{"/"},
					}, http.StatusOK)
			},
		},
	}
}

func adversarialBodyAndPathCases(admin map[string]string) []adversarialCase {
	return []adversarialCase{
		{
			name:   "axis2 malformed json",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: `{"space_path":`,
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 empty body",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: "",
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 trailing json value",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: `{"space_path":"/sales"}{"extra":true}`,
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 oversized body rejected",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: map[string]any{"space_path": strings.Repeat("a", oversizedBodyBytes)},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis4 invalid dotdot space path",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: map[string]any{"space_path": "/a/../b"},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_SPACE_PATH",
		},
		{
			name:   "axis4 multibyte invalid segment path",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: map[string]any{"space_path": "/销售"},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_SPACE_PATH",
		},
		{
			name:   "axis2 missing parent space fails closed",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: map[string]any{"space_path": "/missing/child"},
			wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND",
		},
		{
			name:   "axis2 root mode requires explicit mode",
			method: http.MethodPut, path: "/api/v1/spaces/mode",
			headers: admin, body: map[string]any{"space_path": "/"},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 invalid symlink payload fails closed",
			method: http.MethodPost, path: "/api/v1/symlinks",
			headers: admin, body: map[string]any{},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 ancestor-related symlink rejected",
			method: http.MethodPost, path: "/api/v1/symlinks",
			headers: admin,
			body: domain.SymlinkDef{
				LinkID: "link-bad", ViaSpacePath: "/general", HostSpacePath: "/general",
				EntityID: "person:x", Mode: domain.SymlinkRW,
			},
			wantStatus: http.StatusBadRequest, wantCode: "INVALID_INPUT",
		},
		{
			name:   "axis2 grant on missing space not found",
			method: http.MethodPut, path: "/api/v1/spaces/grants",
			headers:    admin,
			body:       map[string]any{"space_path": "/missing", "subject_id": "user:alice", "perm_mask": 1},
			wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND",
		},
	}
}

func adversarialConflictAndNotFoundCases(admin map[string]string) []adversarialCase {
	return []adversarialCase{
		{
			name:   "axis3 duplicate space conflict",
			method: http.MethodPost, path: "/api/v1/spaces",
			headers: admin, body: map[string]any{"space_path": "/sales"},
			wantStatus: http.StatusConflict, wantCode: "SPACE_ALREADY_EXISTS",
			prepare: func(t *testing.T, api *testAPI) {
				status, raw := api.do(t, http.MethodPost, "/api/v1/spaces", admin,
					map[string]any{"space_path": "/sales"})
				mustCommand(t, status, http.StatusCreated, raw)
			},
		},
		{
			name:   "axis3 delete missing symlink not found",
			method: http.MethodDelete, path: "/api/v1/symlinks/missing",
			headers:    admin,
			wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND",
		},
		{
			name:   "axis3 grant ungoverned space denied",
			method: http.MethodPut, path: "/api/v1/spaces/grants",
			headers:    headersFor(protocol.PrincipalUser, "user:alice"),
			body:       map[string]any{"space_path": "/", "subject_id": "user:mallory", "perm_mask": 7},
			wantStatus: http.StatusForbidden, wantCode: "PERMISSION_DENIED",
		},
	}
}

func seedTwoSymlinks(t *testing.T, api *testAPI, admin map[string]string) {
	t.Helper()
	for _, path := range []string{"/sales", "/eng"} {
		status, raw := api.do(t, http.MethodPost, "/api/v1/spaces", admin,
			map[string]any{"space_path": path})
		mustCommand(t, status, http.StatusCreated, raw)
	}
	links := []domain.SymlinkDef{
		{
			LinkID: "link-a", ViaSpacePath: "/general", HostSpacePath: "/sales",
			EntityID: "person:a", Mode: domain.SymlinkRO, Epoch: 1,
		},
		{
			LinkID: "link-b", ViaSpacePath: "/general", HostSpacePath: "/eng",
			EntityID: "person:b", Mode: domain.SymlinkRO, Epoch: 1,
		},
	}
	for _, link := range links {
		status, raw := api.do(t, http.MethodPost, "/api/v1/symlinks", admin, link)
		mustCommand(t, status, http.StatusCreated, raw)
	}
}

func TestCatalogAPI_SymlinkSiblingIsolation(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	seedTwoSymlinks(t, api, admin)

	status, raw := api.do(t, http.MethodDelete, "/api/v1/symlinks/link-a", admin, nil)
	mustCommand(t, status, http.StatusOK, raw)

	status, raw = api.do(t, http.MethodGet, "/api/v1/catalog", admin, nil)
	envelope := decodeCatalog(t, status, raw)
	linkA, okA := envelope.Catalog.Symlinks["link-a"]
	linkB, okB := envelope.Catalog.Symlinks["link-b"]
	if !okA || !okB {
		t.Fatalf("symlinks lost after unlink: %+v", envelope.Catalog.Symlinks)
	}
	if linkA.Active || linkA.Epoch != 2 {
		t.Fatalf("link-a = %+v, want inactive epoch 2", linkA)
	}
	if !linkB.Active || linkB.Epoch != 1 || linkB.EntityID != "person:b" {
		t.Fatalf("sibling link-b mutated: %+v", linkB)
	}
	status, raw = api.do(t, http.MethodDelete, "/api/v1/symlinks/link-missing", admin, nil)
	assertAPIError(t, status, http.StatusNotFound, "NOT_FOUND", raw)
}

func TestCatalogAPI_CustomAuthenticator(t *testing.T) {
	const tokenHeader = "X-Test-Token"
	auth := authenticatorFunc(func(r *http.Request) (protocol.CallerPrincipal, error) {
		switch r.Header.Get(tokenHeader) {
		case "admin":
			return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}, nil
		case "invalid":
			return protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "user:wrong"}, nil
		default:
			return protocol.CallerPrincipal{}, errors.New("missing token")
		}
	})
	api := newTestAPI(t, server.Options{Authenticator: auth})

	status, raw := api.do(t, http.MethodGet, "/api/v1/catalog", nil, nil)
	assertAPIError(t, status, http.StatusUnauthorized, "UNAUTHORIZED", raw)

	status, raw = api.do(t, http.MethodGet, "/api/v1/catalog",
		map[string]string{tokenHeader: "invalid"}, nil)
	assertAPIError(t, status, http.StatusUnauthorized, "UNAUTHORIZED", raw)

	status, raw = api.do(t, http.MethodGet, "/api/v1/catalog",
		map[string]string{tokenHeader: "admin"}, nil)
	decodeCatalog(t, status, raw)

	status, raw = api.do(t, http.MethodPost, "/api/v1/spaces",
		map[string]string{tokenHeader: "admin"}, map[string]any{"space_path": "/sales"})
	mustCommand(t, status, http.StatusCreated, raw)
}

func TestPrincipalMiddleware_ContextAndValidation(t *testing.T) {
	var (
		got   protocol.CallerPrincipal
		found bool
	)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, found = server.PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	handler := server.PrincipalMiddleware(nil)(next)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set(server.HeaderPrincipalKind, "AGENT")
	req.Header.Set(server.HeaderIdentityID, "agent:bot1")
	req.Header.Set(server.HeaderOnBehalfOf, "user:alice")
	req.Header.Set(server.HeaderBatchID, "batch-42")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid request status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !found || got.Kind != protocol.PrincipalAgent || got.IdentityID != "agent:bot1" ||
		got.OnBehalfOfUser != "user:alice" || got.BatchID != "batch-42" {
		t.Fatalf("principal from context = %+v found=%v", got, found)
	}
	if _, ok := server.PrincipalFromContext(context.Background()); ok {
		t.Fatalf("PrincipalFromContext on empty context unexpectedly found a principal")
	}

	badReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized ||
		!strings.Contains(badRec.Body.String(), `"code":"UNAUTHORIZED"`) {
		t.Fatalf("missing headers response = %d body=%s", badRec.Code, badRec.Body.String())
	}
}

func TestNewServerRejectsNilInvoker(t *testing.T) {
	if _, err := server.NewServer(nil, server.Options{}); err == nil {
		t.Fatalf("NewServer(nil) error = nil, want error")
	}
	if _, err := server.NewActorClient(nil); err == nil {
		t.Fatalf("NewActorClient(nil) error = nil, want error")
	}
}

func TestCatalogAPI_InvokerFailureReturnsInternalError(t *testing.T) {
	srv, err := server.NewServer(failingInvoker{}, server.Options{})
	if err != nil {
		t.Fatalf("NewServer(failingInvoker): %v", err)
	}
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	admin := adminHeaders()

	status, raw := doHTTP(t, httpServer.Client(), http.MethodGet,
		httpServer.URL+"/api/v1/catalog", admin, nil)
	assertAPIError(t, status, http.StatusInternalServerError, "INTERNAL_ERROR", raw)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("internal error leaked detail: %s", raw)
	}

	status, raw = doHTTP(t, httpServer.Client(), http.MethodPost,
		httpServer.URL+"/api/v1/spaces", admin, map[string]any{"space_path": "/sales"})
	assertAPIError(t, status, http.StatusInternalServerError, "INTERNAL_ERROR", raw)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("internal error leaked detail: %s", raw)
	}
}

func mustAPICommand(
	t *testing.T,
	api *testAPI,
	method, path string,
	headers map[string]string,
	body any,
	wantStatus int,
) {
	t.Helper()
	status, raw := api.do(t, method, path, headers, body)
	mustCommand(t, status, wantStatus, raw)
}

func createTestSpaces(t *testing.T, api *testAPI, admin map[string]string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		mustAPICommand(t, api, http.MethodPost, "/api/v1/spaces", admin,
			map[string]any{"space_path": path}, http.StatusCreated)
	}
}

func setTestVaultFence(t *testing.T, api *testAPI, admin map[string]string, path string, enabled bool) {
	t.Helper()
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/vault-fence", admin,
		map[string]any{"space_path": path, "vault_fence": enabled}, http.StatusOK)
}

func grantTestPermission(
	t *testing.T,
	api *testAPI,
	admin map[string]string,
	spacePath, subjectID string,
	mask int,
) {
	t.Helper()
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/grants", admin,
		map[string]any{"space_path": spacePath, "subject_id": subjectID, "perm_mask": mask},
		http.StatusOK)
}

func fetchCatalog(t *testing.T, api *testAPI, headers map[string]string) (catalogEnvelope, []byte) {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, api.prefix+"/api/v1/catalog", headers, nil)
	return decodeCatalog(t, status, raw), raw
}

func rawJSONObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode raw JSON object: %v body=%s", err, raw)
	}
	return fields
}

func assertEquivalentAPIError(
	t *testing.T,
	name string,
	statusA int,
	rawA []byte,
	statusB int,
	rawB []byte,
) {
	t.Helper()
	if statusA != statusB {
		t.Fatalf("%s statuses differ: %d body=%s vs %d body=%s",
			name, statusA, rawA, statusB, rawB)
	}
	var first, second apiErrorEnvelope
	if err := json.Unmarshal(rawA, &first); err != nil {
		t.Fatalf("%s decode first error: %v body=%s", name, err, rawA)
	}
	if err := json.Unmarshal(rawB, &second); err != nil {
		t.Fatalf("%s decode second error: %v body=%s", name, err, rawB)
	}
	if first.Code != second.Code || first.Message != second.Message {
		t.Fatalf("%s responses differ: %+v body=%s vs %+v body=%s",
			name, first, rawA, second, rawB)
	}
}

func TestCatalogAPI_CatalogProjectionHidesVaultMetadata(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/payroll", "/payroll/employees", "/private-vault")
	setTestVaultFence(t, api, admin, "/payroll", true)
	setTestVaultFence(t, api, admin, "/private-vault", true)
	grantTestPermission(t, api, admin, "/", "user:alice", 3)
	grantTestPermission(t, api, admin, "/payroll/employees", "user:reviewer", 1)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id": "agent:secretbot", "max_perm": 1,
			"allowed_prefixes": []string{"/payroll/employees"},
		}, http.StatusOK)
	link := domain.SymlinkDef{
		LinkID: "link-secret", ViaSpacePath: "/payroll/employees",
		HostSpacePath: "/private-vault", EntityID: "person:secret",
		Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)

	alice := headersFor(protocol.PrincipalUser, "user:alice")
	aliceCatalog, _ := fetchCatalog(t, api, alice)
	if !slices.Equal(aliceCatalog.AllowedPrefixes, []string{"/"}) ||
		!slices.Equal(aliceCatalog.DeniedVaultFences, []string{"/payroll", "/private-vault"}) {
		t.Fatalf("alice scope = allowed %v denied %v",
			aliceCatalog.AllowedPrefixes, aliceCatalog.DeniedVaultFences)
	}
	if _, ok := aliceCatalog.Catalog.Spaces["/sales"]; !ok {
		t.Fatalf("alice missing readable /sales: %+v", aliceCatalog.Catalog.Spaces)
	}
	for _, hidden := range []string{"/payroll", "/payroll/employees", "/private-vault"} {
		if _, ok := aliceCatalog.Catalog.Spaces[hidden]; ok {
			t.Fatalf("alice catalog leaked hidden space %q: %+v", hidden, aliceCatalog.Catalog.Spaces)
		}
	}
	if _, ok := aliceCatalog.Catalog.Symlinks["link-secret"]; ok {
		t.Fatalf("alice catalog leaked private symlink: %+v", aliceCatalog.Catalog.Symlinks)
	}
	if _, ok := aliceCatalog.Catalog.AgentCeilings["agent:secretbot"]; ok {
		t.Fatalf("alice catalog leaked hidden ceiling: %+v", aliceCatalog.Catalog.AgentCeilings)
	}
	aliceBytes, err := json.Marshal(aliceCatalog.Catalog)
	if err != nil {
		t.Fatalf("marshal alice catalog: %v", err)
	}
	for _, forbidden := range []string{
		"/payroll", "/private-vault", "user:reviewer", "person:secret", "link-secret", "secretbot",
	} {
		if strings.Contains(string(aliceBytes), forbidden) {
			t.Fatalf("alice catalog contains forbidden %q: %s", forbidden, aliceBytes)
		}
	}

	adminCatalog, _ := fetchCatalog(t, api, admin)
	if !slices.Equal(adminCatalog.DeniedVaultFences, []string{"/payroll", "/private-vault"}) {
		t.Fatalf("admin denied_vault_fences = %v", adminCatalog.DeniedVaultFences)
	}
	if _, ok := adminCatalog.Catalog.Spaces["/payroll"]; ok {
		t.Fatalf("admin catalog leaked fenced space: %+v", adminCatalog.Catalog.Spaces)
	}
	if _, ok := adminCatalog.Catalog.Symlinks["link-secret"]; ok {
		t.Fatalf("admin catalog leaked fenced symlink: %+v", adminCatalog.Catalog.Symlinks)
	}
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/payroll/employees", "explicit_mode": "AUTOPILOT"},
		http.StatusOK)
	mustAPICommand(t, api, http.MethodDelete, "/api/v1/symlinks/link-secret", admin, nil,
		http.StatusOK)
}

func TestCatalogAPI_ScopeFieldsAlwaysEmitted(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	adminCatalog, adminRaw := fetchCatalog(t, api, admin)
	adminFields := rawJSONObject(t, adminRaw)
	for _, key := range []string{"catalog", "allowed_prefixes", "denied_vault_fences"} {
		if _, ok := adminFields[key]; !ok {
			t.Fatalf("admin catalog missing %q body=%s", key, adminRaw)
		}
	}
	if string(bytes.TrimSpace(adminFields["denied_vault_fences"])) != "[]" {
		t.Fatalf("admin denied_vault_fences raw = %s body=%s",
			adminFields["denied_vault_fences"], adminRaw)
	}
	if !slices.Equal(adminCatalog.AllowedPrefixes, []string{"/"}) ||
		len(adminCatalog.DeniedVaultFences) != 0 {
		t.Fatalf("admin scope = allowed %v denied %v",
			adminCatalog.AllowedPrefixes, adminCatalog.DeniedVaultFences)
	}

	alice := headersFor(protocol.PrincipalUser, "user:alice")
	noGrantCatalog, noGrantRaw := fetchCatalog(t, api, alice)
	noGrantFields := rawJSONObject(t, noGrantRaw)
	for _, key := range []string{"catalog", "allowed_prefixes", "denied_vault_fences"} {
		if _, ok := noGrantFields[key]; !ok {
			t.Fatalf("no-grant catalog missing %q body=%s", key, noGrantRaw)
		}
	}
	if string(bytes.TrimSpace(noGrantFields["allowed_prefixes"])) != "[]" ||
		string(bytes.TrimSpace(noGrantFields["denied_vault_fences"])) != "[]" {
		t.Fatalf("no-grant scope raw = %s body=%s", noGrantRaw, noGrantRaw)
	}
	if len(noGrantCatalog.AllowedPrefixes) != 0 || len(noGrantCatalog.DeniedVaultFences) != 0 ||
		len(noGrantCatalog.Catalog.Spaces) != 0 {
		t.Fatalf("no-grant catalog = %+v", noGrantCatalog)
	}
}

func TestCatalogAPI_UnlinkResolvesEscapedLinkIDs(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/eng")
	links := []domain.SymlinkDef{
		{
			LinkID: "sales/quarterly", ViaSpacePath: "/general", HostSpacePath: "/sales",
			EntityID: "person:q1", Mode: domain.SymlinkRO, Epoch: 1,
		},
		{
			LinkID: "sales%2Fquarterly", ViaSpacePath: "/general", HostSpacePath: "/eng",
			EntityID: "person:q2", Mode: domain.SymlinkRO, Epoch: 1,
		},
	}
	for _, link := range links {
		mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	}
	slashPath := "/api/v1/symlinks/" + url.PathEscape("sales/quarterly")
	mustAPICommand(t, api, http.MethodDelete, slashPath, admin, nil, http.StatusOK)
	envelope, _ := fetchCatalog(t, api, admin)
	first := envelope.Catalog.Symlinks["sales/quarterly"]
	second := envelope.Catalog.Symlinks["sales%2Fquarterly"]
	if first.Active || first.Epoch != 2 {
		t.Fatalf("escaped slash link = %+v, want inactive epoch 2", first)
	}
	if !second.Active || second.Epoch != 1 {
		t.Fatalf("literal percent link mutated by slash unlink: %+v", second)
	}

	literalPath := "/api/v1/symlinks/" + url.PathEscape("sales%2Fquarterly")
	mustAPICommand(t, api, http.MethodDelete, literalPath, admin, nil, http.StatusOK)
	envelope, _ = fetchCatalog(t, api, admin)
	if got := envelope.Catalog.Symlinks["sales/quarterly"]; got.Active || got.Epoch != 2 {
		t.Fatalf("slash link changed by literal unlink: %+v", got)
	}
	if got := envelope.Catalog.Symlinks["sales%2Fquarterly"]; got.Active || got.Epoch != 2 {
		t.Fatalf("literal link = %+v, want inactive epoch 2", got)
	}
}

func TestCatalogAPI_UnlinkResolvesEscapedLinkIDsWhenMounted(t *testing.T) {
	const mountPrefix = "/control"
	api := newMountedTestAPI(t, server.Options{}, mountPrefix)
	admin := adminHeaders()
	for _, path := range []string{"/sales", "/eng"} {
		mustAPICommand(t, api, http.MethodPost, mountPrefix+"/api/v1/spaces", admin,
			map[string]any{"space_path": path}, http.StatusCreated)
	}
	links := []domain.SymlinkDef{
		{
			LinkID: "report/q2", ViaSpacePath: "/general", HostSpacePath: "/sales",
			EntityID: "person:q1", Mode: domain.SymlinkRO, Epoch: 1,
		},
		{
			LinkID: "report%2Fq2", ViaSpacePath: "/general", HostSpacePath: "/eng",
			EntityID: "person:q2", Mode: domain.SymlinkRO, Epoch: 1,
		},
	}
	for _, link := range links {
		mustAPICommand(t, api, http.MethodPost, mountPrefix+"/api/v1/symlinks",
			admin, link, http.StatusCreated)
	}
	literalPath := mountPrefix + "/api/v1/symlinks/" + url.PathEscape("report%2Fq2")
	mustAPICommand(t, api, http.MethodDelete, literalPath, admin, nil, http.StatusOK)
	envelope, _ := fetchCatalog(t, api, admin)
	slash := envelope.Catalog.Symlinks["report/q2"]
	literal := envelope.Catalog.Symlinks["report%2Fq2"]
	if !slash.Active || slash.Epoch != 1 {
		t.Fatalf("slash link mutated by mounted literal unlink: %+v", slash)
	}
	if literal.Active || literal.Epoch != 2 {
		t.Fatalf("mounted literal link = %+v, want inactive epoch 2", literal)
	}

	slashPath := mountPrefix + "/api/v1/symlinks/" + url.PathEscape("report/q2")
	mustAPICommand(t, api, http.MethodDelete, slashPath, admin, nil, http.StatusOK)
	envelope, _ = fetchCatalog(t, api, admin)
	if got := envelope.Catalog.Symlinks["report/q2"]; got.Active || got.Epoch != 2 {
		t.Fatalf("mounted slash link = %+v, want inactive epoch 2", got)
	}
	if got := envelope.Catalog.Symlinks["report%2Fq2"]; got.Active || got.Epoch != 2 {
		t.Fatalf("mounted literal link changed by slash unlink: %+v", got)
	}
}

func TestCatalogAPI_UnlinkDoesNotDoubleDecodeLiteralPercentID(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/eng")
	link := domain.SymlinkDef{
		LinkID: "sales%2Fquarterly", ViaSpacePath: "/general", HostSpacePath: "/eng",
		EntityID: "person:q2", Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, link, http.StatusCreated)
	status, raw := api.do(t, http.MethodDelete, "/api/v1/symlinks/sales%2Fquarterly", admin, nil)
	assertAPIError(t, status, http.StatusNotFound, "NOT_FOUND", raw)
	envelope, _ := fetchCatalog(t, api, admin)
	if got := envelope.Catalog.Symlinks["sales%2Fquarterly"]; !got.Active || got.Epoch != 1 {
		t.Fatalf("raw percent path mutated literal link: %+v", got)
	}
	escapedLiteral := "/api/v1/symlinks/" + url.PathEscape("sales%2Fquarterly")
	mustAPICommand(t, api, http.MethodDelete, escapedLiteral, admin, nil, http.StatusOK)
	envelope, _ = fetchCatalog(t, api, admin)
	if got := envelope.Catalog.Symlinks["sales%2Fquarterly"]; got.Active || got.Epoch != 2 {
		t.Fatalf("literal link = %+v, want inactive epoch 2", got)
	}
}

func TestCatalogAPI_GovernanceFieldValidation(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/internal", "/internal/hr")
	setTestVaultFence(t, api, admin, "/internal/hr", true)
	grantTestPermission(t, api, admin, "/sales", "user:alice", 1)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id": "agent:bot1", "max_perm": 3,
			"allowed_prefixes": []string{"/sales"},
		}, http.StatusOK)

	cases := []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		{
			"omitted vault_fence", http.MethodPut, "/api/v1/spaces/vault-fence",
			map[string]any{"space_path": "/internal/hr"},
		},
		{
			"null vault_fence", http.MethodPut, "/api/v1/spaces/vault-fence",
			map[string]any{"space_path": "/internal/hr", "vault_fence": nil},
		},
		{
			"omitted perm_mask", http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/sales", "subject_id": "user:alice"},
		},
		{
			"null perm_mask", http.MethodPut, "/api/v1/spaces/grants",
			map[string]any{"space_path": "/sales", "subject_id": "user:alice", "perm_mask": nil},
		},
		{
			"omitted max_perm", http.MethodPut, "/api/v1/agents/ceilings",
			map[string]any{"agent_id": "agent:bot1", "allowed_prefixes": []string{"/sales"}},
		},
		{
			"null max_perm", http.MethodPut, "/api/v1/agents/ceilings",
			map[string]any{
				"agent_id": "agent:bot1", "max_perm": nil,
				"allowed_prefixes": []string{"/sales"},
			},
		},
		{
			"omitted allowed_prefixes", http.MethodPut, "/api/v1/agents/ceilings",
			map[string]any{"agent_id": "agent:bot1", "max_perm": 3},
		},
		{
			"null allowed_prefixes", http.MethodPut, "/api/v1/agents/ceilings",
			map[string]any{"agent_id": "agent:bot1", "max_perm": 3, "allowed_prefixes": nil},
		},
		{
			"omitted mode space_path", http.MethodPut, "/api/v1/spaces/mode",
			map[string]any{"explicit_mode": "AUTOPILOT"},
		},
		{
			"null mode space_path", http.MethodPut, "/api/v1/spaces/mode",
			map[string]any{"space_path": nil, "explicit_mode": "AUTOPILOT"},
		},
		{
			"null create vault_fence", http.MethodPost, "/api/v1/spaces",
			map[string]any{"space_path": "/ops", "vault_fence": nil},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := api.do(t, tc.method, tc.path, admin, tc.body)
			assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
		})
	}

	catalog, _ := fetchCatalog(t, api, admin)
	if !slices.Contains(catalog.DeniedVaultFences, "/internal/hr") {
		t.Fatalf("vault fence changed after invalid PUTs: %+v", catalog.DeniedVaultFences)
	}
	sales := catalog.Catalog.Spaces["/sales"]
	if got := sales.UserGrants["user:alice"]; got != domain.PermRead {
		t.Fatalf("/sales alice grant = %v, want read after invalid PUTs", got)
	}
	ceiling, ok := catalog.Catalog.AgentCeilings["agent:bot1"]
	if !ok || ceiling.MaxPerm != domain.PermRead|domain.PermWrite ||
		!slices.Equal(ceiling.AllowedPrefixes, []string{"/sales"}) {
		t.Fatalf("ceiling changed after invalid PUTs: %+v ok=%v", ceiling, ok)
	}

	mustAPICommand(t, api, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": "/ops", "vault_fence": true}, http.StatusCreated)
	setTestVaultFence(t, api, admin, "/ops", false)
	grantTestPermission(t, api, admin, "/sales", "user:temp", 0)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id": "agent:zerobot", "max_perm": 0,
			"allowed_prefixes": []string{},
		}, http.StatusOK)
	catalog, _ = fetchCatalog(t, api, admin)
	if ops, ok := catalog.Catalog.Spaces["/ops"]; !ok || ops.VaultFence {
		t.Fatalf("/ops explicit false fence = %+v ok=%v", ops, ok)
	}
	sales = catalog.Catalog.Spaces["/sales"]
	if got, ok := sales.UserGrants["user:temp"]; !ok || got != 0 {
		t.Fatalf("/sales explicit zero grant = %v ok=%v", got, ok)
	}
	zeroCeiling, ok := catalog.Catalog.AgentCeilings["agent:zerobot"]
	if !ok || zeroCeiling.MaxPerm != 0 || len(zeroCeiling.AllowedPrefixes) != 0 {
		t.Fatalf("zero ceiling = %+v ok=%v", zeroCeiling, ok)
	}
}

func TestCatalogAPI_MutationExistenceMasking(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/sales", "/internal", "/internal/hr", "/internal/hr/child", "/internal/hr2")
	setTestVaultFence(t, api, admin, "/internal/hr", true)
	setTestVaultFence(t, api, admin, "/internal/hr2", true)
	grantTestPermission(t, api, admin, "/", "user:alice", 1)
	privateLink := domain.SymlinkDef{
		LinkID: "private-link", ViaSpacePath: "/internal/hr",
		HostSpacePath: "/internal/hr2", EntityID: "person:private",
		Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, privateLink, http.StatusCreated)
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	createExisting, createExistingRaw := api.do(t, http.MethodPost, "/api/v1/spaces", alice,
		map[string]any{"space_path": "/internal/hr/child"})
	createMissing, createMissingRaw := api.do(t, http.MethodPost, "/api/v1/spaces", alice,
		map[string]any{"space_path": "/internal/hr/new"})
	assertEquivalentAPIError(t, "create hidden/missing", createExisting, createExistingRaw,
		createMissing, createMissingRaw)
	assertAPIError(t, createExisting, http.StatusForbidden, "PERMISSION_DENIED", createExistingRaw)

	spaceMutations := []struct {
		name string
		path string
		body func(space string) map[string]any
	}{
		{
			"mode", "/api/v1/spaces/mode",
			func(space string) map[string]any {
				return map[string]any{"space_path": space, "explicit_mode": "AUTOPILOT"}
			},
		},
		{
			"fence", "/api/v1/spaces/vault-fence",
			func(space string) map[string]any {
				return map[string]any{"space_path": space, "vault_fence": true}
			},
		},
		{
			"grant", "/api/v1/spaces/grants",
			func(space string) map[string]any {
				return map[string]any{
					"space_path": space, "subject_id": "user:mallory", "perm_mask": 1,
				}
			},
		},
	}
	for _, tc := range spaceMutations {
		t.Run(tc.name, func(t *testing.T) {
			existingStatus, existingRaw := api.do(t, http.MethodPut, tc.path, alice,
				tc.body("/internal/hr/child"))
			missingStatus, missingRaw := api.do(t, http.MethodPut, tc.path, alice,
				tc.body("/internal/hr/new"))
			assertEquivalentAPIError(t, tc.name+" hidden/missing",
				existingStatus, existingRaw, missingStatus, missingRaw)
			assertAPIError(t, existingStatus, http.StatusNotFound, "NOT_FOUND", existingRaw)
		})
	}

	duplicateLink := privateLink
	newLink := domain.SymlinkDef{
		LinkID: "new-link", ViaSpacePath: "/internal/hr", HostSpacePath: "/internal/hr2",
		EntityID: "person:other", Mode: domain.SymlinkRO, Epoch: 1,
	}
	registerExisting, registerExistingRaw := api.do(t, http.MethodPost, "/api/v1/symlinks",
		alice, duplicateLink)
	registerMissing, registerMissingRaw := api.do(t, http.MethodPost, "/api/v1/symlinks",
		alice, newLink)
	assertEquivalentAPIError(t, "register hidden/missing",
		registerExisting, registerExistingRaw, registerMissing, registerMissingRaw)
	assertAPIError(t, registerExisting, http.StatusForbidden, "PERMISSION_DENIED", registerExistingRaw)

	unlinkExisting, unlinkExistingRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/private-link", alice, nil)
	unlinkMissing, unlinkMissingRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/missing-link", alice, nil)
	assertEquivalentAPIError(t, "unlink hidden/missing",
		unlinkExisting, unlinkExistingRaw, unlinkMissing, unlinkMissingRaw)
	assertAPIError(t, unlinkExisting, http.StatusNotFound, "NOT_FOUND", unlinkExistingRaw)

	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": "/sales"})
	assertAPIError(t, status, http.StatusConflict, "SPACE_ALREADY_EXISTS", raw)
	status, raw = api.do(t, http.MethodDelete, "/api/v1/symlinks/missing-link", admin, nil)
	assertAPIError(t, status, http.StatusNotFound, "NOT_FOUND", raw)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{"space_path": "/internal/hr/child", "explicit_mode": "AUTOPILOT"},
		http.StatusOK)
	mustAPICommand(t, api, http.MethodDelete, "/api/v1/symlinks/private-link", admin, nil,
		http.StatusOK)

	visibleLink := domain.SymlinkDef{
		LinkID: "visible-link", ViaSpacePath: "/internal", HostSpacePath: "/sales",
		EntityID: "person:visible", Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, visibleLink, http.StatusCreated)
	status, raw = api.do(t, http.MethodDelete, "/api/v1/symlinks/visible-link", alice, nil)
	assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
	mustAPICommand(t, api, http.MethodDelete, "/api/v1/symlinks/visible-link", admin, nil,
		http.StatusOK)
}

func TestCatalogAPI_MutationExistenceMaskingUnobservableTargets(t *testing.T) {
	api := newTestAPI(t, server.Options{})
	admin := adminHeaders()
	createTestSpaces(t, api, admin,
		"/internal", "/internal/a", "/internal/b", "/visible")
	setTestVaultFence(t, api, admin, "/internal/a", true)
	setTestVaultFence(t, api, admin, "/internal/b", true)
	grantTestPermission(t, api, admin, "/", "user:alice", 1)
	privateLink := domain.SymlinkDef{
		LinkID: "private-link", ViaSpacePath: "/internal/a",
		HostSpacePath: "/internal/b", EntityID: "person:private",
		Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, privateLink, http.StatusCreated)
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	noGrants := headersFor(protocol.PrincipalUser, "user:nobody")
	agent := headersFor(protocol.PrincipalAgent, "agent:bot1")

	createRoot, createRootRaw := api.do(t, http.MethodPost, "/api/v1/spaces", noGrants,
		map[string]any{"space_path": "/"})
	createOtherRoot, createOtherRootRaw := api.do(t, http.MethodPost, "/api/v1/spaces", noGrants,
		map[string]any{"space_path": "/new-root"})
	assertEquivalentAPIError(t, "no-grant root create hidden/missing",
		createRoot, createRootRaw, createOtherRoot, createOtherRootRaw)

	modeRoot, modeRootRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", noGrants,
		map[string]any{"space_path": "/", "explicit_mode": "AUTOPILOT"})
	modeMissing, modeMissingRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", noGrants,
		map[string]any{"space_path": "/missing-root", "explicit_mode": "AUTOPILOT"})
	assertEquivalentAPIError(t, "no-grant root mode hidden/missing",
		modeRoot, modeRootRaw, modeMissing, modeMissingRaw)
	assertAPIError(t, modeRoot, http.StatusForbidden, "PERMISSION_DENIED", modeRootRaw)

	omittedRoot, omittedRootRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", noGrants,
		map[string]any{"space_path": "/"})
	omittedMissing, omittedMissingRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", noGrants,
		map[string]any{"space_path": "/missing-root"})
	assertEquivalentAPIError(t, "no-grant omitted root mode hidden/missing",
		omittedRoot, omittedRootRaw, omittedMissing, omittedMissingRaw)

	fenceRoot, fenceRootRaw := api.do(t, http.MethodPut, "/api/v1/spaces/vault-fence", noGrants,
		map[string]any{"space_path": "/", "vault_fence": true})
	fenceMissing, fenceMissingRaw := api.do(t, http.MethodPut, "/api/v1/spaces/vault-fence", noGrants,
		map[string]any{"space_path": "/missing-root", "vault_fence": true})
	assertEquivalentAPIError(t, "no-grant root fence hidden/missing",
		fenceRoot, fenceRootRaw, fenceMissing, fenceMissingRaw)
	assertAPIError(t, fenceRoot, http.StatusForbidden, "PERMISSION_DENIED", fenceRootRaw)

	grantRoot, grantRootRaw := api.do(t, http.MethodPut, "/api/v1/spaces/grants", noGrants,
		map[string]any{"space_path": "/", "subject_id": "user:mallory", "perm_mask": 1})
	grantMissing, grantMissingRaw := api.do(t, http.MethodPut, "/api/v1/spaces/grants", noGrants,
		map[string]any{"space_path": "/missing-root", "subject_id": "user:mallory", "perm_mask": 1})
	assertEquivalentAPIError(t, "no-grant root grant hidden/missing",
		grantRoot, grantRootRaw, grantMissing, grantMissingRaw)
	assertAPIError(t, grantRoot, http.StatusForbidden, "PERMISSION_DENIED", grantRootRaw)

	fencedMode, fencedModeRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", alice,
		map[string]any{"space_path": "/internal/a", "explicit_mode": "AUTOPILOT"})
	fencedMissing, fencedMissingRaw := api.do(t, http.MethodPut, "/api/v1/spaces/mode", alice,
		map[string]any{"space_path": "/internal/missing", "explicit_mode": "AUTOPILOT"})
	assertEquivalentAPIError(t, "fenced root mode hidden/missing",
		fencedMode, fencedModeRaw, fencedMissing, fencedMissingRaw)
	assertAPIError(t, fencedMode, http.StatusNotFound, "NOT_FOUND", fencedModeRaw)

	registerHiddenMissing := domain.SymlinkDef{
		LinkID: "new-hidden-link", ViaSpacePath: "/internal/a",
		HostSpacePath: "/internal/missing", EntityID: "person:missing",
		Mode: domain.SymlinkRO, Epoch: 1,
	}
	registerExisting, registerExistingRaw := api.do(t, http.MethodPost, "/api/v1/symlinks",
		alice, privateLink)
	registerMissing, registerMissingRaw := api.do(t, http.MethodPost, "/api/v1/symlinks",
		alice, registerHiddenMissing)
	assertEquivalentAPIError(t, "register hidden existing/missing endpoint",
		registerExisting, registerExistingRaw, registerMissing, registerMissingRaw)
	assertAPIError(t, registerExisting, http.StatusForbidden, "PERMISSION_DENIED", registerExistingRaw)

	agentUnlinkExisting, agentUnlinkExistingRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/private-link", agent, nil)
	agentUnlinkMissing, agentUnlinkMissingRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/missing-link", agent, nil)
	assertEquivalentAPIError(t, "agent unlink hidden/missing",
		agentUnlinkExisting, agentUnlinkExistingRaw, agentUnlinkMissing, agentUnlinkMissingRaw)
	assertAPIError(t, agentUnlinkExisting, http.StatusNotFound, "NOT_FOUND", agentUnlinkExistingRaw)

	steward := headersFor(protocol.PrincipalUser, "user:steward")
	grantTestPermission(t, api, admin, "/internal", "user:steward", int(domain.PermGovern))
	scoped, _ := fetchCatalog(t, api, steward)
	if _, shown := scoped.Catalog.Spaces["/internal/a"]; shown {
		t.Fatalf("fixture exposes fenced branch to steward: %+v", scoped)
	}
	for _, tc := range []struct {
		name, method, path string
		body               func(string) any
	}{
		{
			"steward create hidden/missing branch", http.MethodPost, "/api/v1/spaces",
			func(dir string) any { return map[string]any{"space_path": dir + "/drafts"} },
		},
		{
			"steward register hidden/missing endpoint", http.MethodPost, "/api/v1/symlinks",
			func(dir string) any {
				return domain.SymlinkDef{
					LinkID: "draft-link", ViaSpacePath: "/internal/reports",
					HostSpacePath: dir, EntityID: "report:draft",
					Mode: domain.SymlinkRO, Epoch: 1,
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hiddenStatus, hiddenRaw := api.do(t, tc.method, tc.path, steward, tc.body("/internal/a"))
			missingStatus, missingRaw := api.do(t, tc.method, tc.path, steward, tc.body("/internal/uncreated"))
			assertEquivalentAPIError(t, tc.name, hiddenStatus, hiddenRaw, missingStatus, missingRaw)
			assertAPIError(t, hiddenStatus, http.StatusNotFound, "NOT_FOUND", hiddenRaw)
		})
	}

	grantTestPermission(t, api, admin, "/", "agent:bot1", int(domain.PermRead))
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin, map[string]any{
		"agent_id": "agent:bot1", "max_perm": domain.PermRead, "allowed_prefixes": []string{"/"},
	}, http.StatusOK)
	visibleLink := domain.SymlinkDef{
		LinkID: "visible-link", ViaSpacePath: "/internal", HostSpacePath: "/visible",
		EntityID: "person:visible", Mode: domain.SymlinkRO, Epoch: 1,
	}
	mustAPICommand(t, api, http.MethodPost, "/api/v1/symlinks", admin, visibleLink, http.StatusCreated)
	agentVisible, agentVisibleRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/visible-link", agent, nil)
	assertAPIError(t, agentVisible, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", agentVisibleRaw)
	humanVisible, humanVisibleRaw := api.do(t, http.MethodDelete,
		"/api/v1/symlinks/visible-link", alice, nil)
	assertAPIError(t, humanVisible, http.StatusForbidden, "PERMISSION_DENIED", humanVisibleRaw)
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": "/visible"})
	assertAPIError(t, status, http.StatusConflict, "SPACE_ALREADY_EXISTS", raw)
}
