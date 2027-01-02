package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

type emptyDelegationSearchBackend struct{}

func (emptyDelegationSearchBackend) UpsertDocuments(context.Context, []search.SearchDocument) error {
	return nil
}

func (emptyDelegationSearchBackend) ReplaceSpaceDocuments(context.Context, string, []search.SearchDocument) error {
	return nil
}

func (emptyDelegationSearchBackend) ResetAll(context.Context) error { return nil }

func (emptyDelegationSearchBackend) Query(context.Context, search.SearchQuery) (search.SearchResponse, error) {
	return search.SearchResponse{Hits: []search.SearchHit{}}, nil
}

func (emptyDelegationSearchBackend) LoadCheckpoint(context.Context) (search.ProjectionCheckpoint, error) {
	return search.ProjectionCheckpoint{}, nil
}

func (emptyDelegationSearchBackend) SaveCheckpoint(context.Context, search.ProjectionCheckpoint) error {
	return nil
}

func (emptyDelegationSearchBackend) Close() error { return nil }

type delegationSpySearchBackend struct {
	mu      sync.Mutex
	hits    []search.SearchHit
	query   search.SearchQuery
	queried bool
}

func (b *delegationSpySearchBackend) UpsertDocuments(context.Context, []search.SearchDocument) error {
	return nil
}

func (b *delegationSpySearchBackend) ReplaceSpaceDocuments(context.Context, string, []search.SearchDocument) error {
	return nil
}

func (b *delegationSpySearchBackend) ResetAll(context.Context) error { return nil }

func (b *delegationSpySearchBackend) Query(_ context.Context, q search.SearchQuery) (search.SearchResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.query = q
	b.queried = true
	return search.SearchResponse{Hits: append([]search.SearchHit(nil), b.hits...)}, nil
}

func (b *delegationSpySearchBackend) LoadCheckpoint(context.Context) (search.ProjectionCheckpoint, error) {
	return search.ProjectionCheckpoint{}, nil
}

func (b *delegationSpySearchBackend) SaveCheckpoint(context.Context, search.ProjectionCheckpoint) error {
	return nil
}

func (b *delegationSpySearchBackend) Close() error { return nil }

func (b *delegationSpySearchBackend) lastQuery() (search.SearchQuery, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.query, b.queried
}

type delegationRESTFixture struct {
	*testAPI
	srv         *server.Server
	store       collab.Store
	delegations collab.DelegationStore
	blobs       blob.BlobStore
	blobDir     string
	clockMu     sync.Mutex
	clockNow    time.Time
	salesEntity string
	otherEntity string
	hrEntity    string
	aliceHdr    map[string]string
	adminHdr    map[string]string
	otherBlobID string
}

func (f *delegationRESTFixture) advanceClock(d time.Duration) {
	f.clockMu.Lock()
	f.clockNow = f.clockNow.Add(d)
	f.clockMu.Unlock()
}

func (f *delegationRESTFixture) now() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.clockNow
}

func newDelegationRESTFixture(t *testing.T) *delegationRESTFixture {
	t.Helper()
	return newDelegationRESTFixtureWithSearch(t, emptyDelegationSearchBackend{})
}

func newDelegationRESTFixtureWithSearch(
	t *testing.T,
	searchBackend search.ProjectionBackend,
) *delegationRESTFixture {
	t.Helper()
	return newDelegationRESTFixtureWithOptions(t, searchBackend, nil)
}

func newDelegationRESTFixtureWithOptions(
	t *testing.T,
	searchBackend search.ProjectionBackend,
	configure func(*server.Options),
) *delegationRESTFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "delegation_rest.db")
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobDir := filepath.Join(t.TempDir(), "blobs")
	blobStore, err := blob.OpenStore(blobDir)
	if err != nil {
		t.Fatalf("blob.OpenStore: %v", err)
	}
	f := &delegationRESTFixture{
		store:       store,
		delegations: store.(collab.DelegationStore),
		blobs:       blobStore,
		blobDir:     blobDir,
		clockNow:    time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		salesEntity: "person:sales-a",
		otherEntity: "person:sales-other",
		hrEntity:    "person:hr-x",
		aliceHdr:    headersFor(protocol.PrincipalUser, "user:alice"),
		adminHdr:    adminHeaders(),
	}
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		_ = cluster.WaitOutboxDrained(testOutboxDrainTimeout)
		_ = cluster.Close()
	})
	opts := server.Options{
		CollabStore:     store,
		OverlayStore:    overlayStoreFrom(store),
		DelegationStore: f.delegations,
		BlobStore:       blobStore,
		SearchBackend:   searchBackend,
		Now: func() time.Time {
			f.clockMu.Lock()
			defer f.clockMu.Unlock()
			return f.clockNow
		},
	}
	if configure != nil {
		configure(&opts)
	}
	srv, err := server.NewServer(cluster.Invoker(), opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Close)
	f.srv = srv
	f.testAPI = &testAPI{cluster: cluster, handler: srv.Handler()}

	stage6Setup(t, f.testAPI, "/sales", "/sales-other", "/salesforce", "/hr")
	reviewMode := domain.AgentModeReviewRequired
	for _, space := range []string{"/sales", "/sales-other", "/salesforce"} {
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/mode", f.adminHdr, map[string]any{
			"space_path": space, "explicit_mode": reviewMode,
		}, http.StatusOK)
	}
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/hr", true)
	grantTestPermission(t, f.testAPI, f.adminHdr, "/hr", "user:admin", int(domain.PermAll))
	for _, space := range []string{"/sales", "/sales-other", "/salesforce", "/hr"} {
		grantTestPermission(t, f.testAPI, f.adminHdr, space, "user:alice", int(domain.PermRead|domain.PermWrite))
	}
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/agents/ceilings", f.adminHdr, map[string]any{
		"agent_id": "agent:bot", "max_perm": int(domain.PermRead | domain.PermWrite), "allowed_prefixes": []string{"/"},
	}, http.StatusOK)
	for _, reg := range []struct {
		id, space, vis, label string
	}{
		{f.salesEntity, "/sales", "PUBLIC", "sales-a"},
		{f.otherEntity, "/sales-other", "PUBLIC", "sales-other"},
		{f.hrEntity, "/hr", "PRIVATE", "hr-x"},
	} {
		stage6Flag(t, f.testAPI, reg.space, reg.label, reg.id, domain.PolarityPositive)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/entities/"+reg.id+"/settings", f.adminHdr,
			map[string]any{"space_path": reg.space, "visibility": reg.vis, "auto_accept_links": true}, http.StatusOK)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/wiki/"+reg.id, f.adminHdr, server.WikiPutReq{
			BaseVersion: 0, ContentMarkdown: "# " + reg.id, Summary: "seed",
		}, http.StatusOK)
	}
	otherBlob := f.uploadBlob(t, f.adminHdr, "/sales-other", "other.txt", "other", []byte("other-space"))
	if otherBlob.Code != http.StatusCreated {
		t.Fatalf("admin upload /sales-other = %d %s", otherBlob.Code, otherBlob.Body.String())
	}
	f.otherBlobID = stage6Decode[blob.BlobMeta](t, otherBlob.Body.Bytes()).BlobID
	return f
}

func (f *delegationRESTFixture) blobFileCount(t *testing.T) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(f.blobDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			count++
		}
		return nil
	}); err != nil {
		t.Fatalf("walk blob dir %s: %v", f.blobDir, err)
	}
	return count
}

func (f *delegationRESTFixture) serve(
	t *testing.T,
	method, path string,
	headers map[string]string,
	body any,
) (int, []byte) {
	t.Helper()
	var reader io.Reader
	contentType := ""
	switch value := body.(type) {
	case nil:
	case io.Reader:
		reader = value
	case string:
		reader = strings.NewReader(value)
		contentType = "application/json"
	case []byte:
		reader = bytes.NewReader(value)
		contentType = "application/json"
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(raw)
		contentType = "application/json"
	}
	req := httptest.NewRequest(method, path, reader)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (f *delegationRESTFixture) uploadBlob(
	t *testing.T,
	headers map[string]string,
	space, filename, title string,
	data []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	var frame bytes.Buffer
	writer := multipart.NewWriter(&frame)
	if err := writer.WriteField("space_path", space); err != nil {
		t.Fatalf("write space_path: %v", err)
	}
	if title != "" {
		if err := writer.WriteField("title", title); err != nil {
			t.Fatalf("write title: %v", err)
		}
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write file part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/blobs", &frame)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *delegationRESTFixture) issueDelegation(
	t *testing.T,
	req server.DelegationCreateReq,
) collab.IssuedDelegation {
	t.Helper()
	raw := v2Call(t, f.testAPI, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, req, http.StatusCreated)
	issued := stage6Decode[collab.IssuedDelegation](t, raw)
	if issued.Token == "" || !strings.HasPrefix(issued.Token, "erya_dlg_") {
		t.Fatalf("issued delegation token has unexpected shape: %q", issued.Token)
	}
	return issued
}

func pureDelegationHeaders(token string) map[string]string {
	return map[string]string{server.HeaderDelegationToken: token}
}

func delegationAgentHeaders(agentID, token string) map[string]string {
	return map[string]string{
		server.HeaderPrincipalKind:   string(protocol.PrincipalAgent),
		server.HeaderIdentityID:      agentID,
		server.HeaderOnBehalfOf:      "user:alice",
		server.HeaderDelegationToken: token,
	}
}

func (f *delegationRESTFixture) createDraft(t *testing.T, entityID string) collab.UserDraft {
	t.Helper()
	rev := uint64(0)
	return stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+entityID, f.aliceHdr,
		server.DraftCollabPutReq{ExpectedRev: &rev, ContentMarkdown: "# seed", Summary: "seed"},
		http.StatusOK))
}

func (f *delegationRESTFixture) listDelegations(t *testing.T) map[string]collab.DelegationCredential {
	t.Helper()
	raw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/auth/delegations", f.aliceHdr, nil, http.StatusOK)
	resp := stage6Decode[server.DelegationsResp](t, raw)
	byID := make(map[string]collab.DelegationCredential, len(resp.Delegations))
	for _, cred := range resp.Delegations {
		byID[cred.DelegationID] = cred
	}
	return byID
}

func (f *delegationRESTFixture) registerWikiEntity(
	t *testing.T,
	spacePath, label, entityID, visibility, markdown string,
) {
	t.Helper()
	stage6Flag(t, f.testAPI, spacePath, label, entityID, domain.PolarityPositive)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/entities/"+entityID+"/settings", f.adminHdr,
		map[string]any{"space_path": spacePath, "visibility": visibility, "auto_accept_links": true}, http.StatusOK)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/wiki/"+entityID, f.adminHdr, server.WikiPutReq{
		BaseVersion: 0, ContentMarkdown: markdown, Summary: "seed",
	}, http.StatusOK)
}

func delegationTestNow() time.Time {
	return time.Date(2026, 6, 1, 12, 5, 0, 0, time.UTC)
}

func assertDelegationStatus(t *testing.T, name string, got, want int, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: status = %d body=%s, want %d", name, got, body, want)
	}
}

func assertErrorCode(t *testing.T, name string, body []byte, wantCode string) {
	t.Helper()
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("%s: decode error body %s: %v", name, body, err)
	}
	if envelope.Code != wantCode {
		t.Fatalf("%s: error code = %q body=%s, want %q", name, envelope.Code, body, wantCode)
	}
}

func delegationOverlayWorkingBody() map[string]any {
	return map[string]any{
		"ops": []domain.OverlayItemOp{{
			Kind: domain.OverlayUpsert,
			Item: &domain.OverlayItem{
				Kind: domain.ItemEntityReg,
				EntityReg: &domain.EntityMeta{
					EntityID:       "entity:delegation-1",
					OwnerSpacePath: "/sales",
					ObjectKind:     domain.ObjectKindEntity,
				},
			},
		}},
	}
}

func createDelegationOverlay(t *testing.T, f *delegationRESTFixture, headers map[string]string) string {
	t.Helper()
	status, raw := f.serve(t, http.MethodPost, "/api/v1/overlays", headers, map[string]any{
		"space_path": "/sales", "title": "delegation overlay", "description_markdown": "initial",
	})
	assertDelegationStatus(t, "create overlay", status, http.StatusCreated, raw)
	created := stage6Decode[struct {
		OverlayID string `json:"overlay_id"`
	}](t, raw)
	if created.OverlayID == "" {
		t.Fatalf("create overlay returned empty overlay_id: %s", raw)
	}
	return created.OverlayID
}

func TestDelegationRestAuth_HappyPathScopedAllowlist(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	dlg := pureDelegationHeaders(issued.Token)

	upload := f.uploadBlob(t, dlg, "/sales", "note.txt", "note", []byte("hello delegation"))
	assertDelegationStatus(t, "POST /blobs", upload.Code, http.StatusCreated, upload.Body.Bytes())
	meta := stage6Decode[blob.BlobMeta](t, upload.Body.Bytes())
	if meta.BlobID == "" || meta.SpacePath != "/sales" {
		t.Fatalf("unexpected uploaded blob meta: %+v", meta)
	}
	status, raw := f.serve(t, http.MethodGet, "/api/v1/blobs/"+meta.BlobID, dlg, nil)
	assertDelegationStatus(t, "GET /blobs/{id}", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/blobs/"+meta.BlobID+"/meta", dlg, nil)
	assertDelegationStatus(t, "GET /blobs/{id}/meta", status, http.StatusOK, raw)

	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", dlg, nil)
	assertDelegationStatus(t, "GET /catalog", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/spaces/query", dlg, map[string]any{
		"space_path": "/sales", "kind": "RAW_STATE",
	})
	assertDelegationStatus(t, "POST /spaces/query", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/search?space=/sales&q=test", dlg, nil)
	assertDelegationStatus(t, "GET /search", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.salesEntity, dlg, nil)
	assertDelegationStatus(t, "GET /wiki/{id}", status, http.StatusOK, raw)

	overlayID := createDelegationOverlay(t, f, dlg)
	overlayPath := "/api/v1/overlays/" + overlayID
	status, raw = f.serve(t, http.MethodGet, overlayPath, dlg, nil)
	assertDelegationStatus(t, "GET /overlays/{id}", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, overlayPath+"/items", dlg, nil)
	assertDelegationStatus(t, "GET /overlays/{id}/items", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPut, overlayPath+"/working", dlg, delegationOverlayWorkingBody())
	assertDelegationStatus(t, "PUT /overlays/{id}/working", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodDelete, overlayPath+"/working", dlg, nil)
	assertDelegationStatus(t, "DELETE /overlays/{id}/working", status, http.StatusNoContent, raw)
	status, raw = f.serve(t, http.MethodPut, overlayPath+"/working", dlg, delegationOverlayWorkingBody())
	assertDelegationStatus(t, "PUT /overlays/{id}/working (restage)", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPost, overlayPath+"/checkpoint", dlg, map[string]any{
		"expected_overlay_rev": 0, "summary": "delegation checkpoint",
	})
	assertDelegationStatus(t, "POST /overlays/{id}/checkpoint", status, http.StatusCreated, raw)
	status, raw = f.serve(t, http.MethodPatch, overlayPath+"/description", dlg, map[string]any{
		"expected_description_version": 1, "description_markdown": "updated by delegation",
	})
	assertDelegationStatus(t, "PATCH /overlays/{id}/description", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, overlayPath+"/comments", dlg, nil)
	assertDelegationStatus(t, "GET /overlays/{id}/comments", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPost, overlayPath+"/comments", dlg, map[string]any{
		"body": "delegation note",
	})
	assertDelegationStatus(t, "POST /overlays/{id}/comments", status, http.StatusCreated, raw)
	status, raw = f.serve(t, http.MethodPost, overlayPath+"/eval", dlg, map[string]any{})
	assertDelegationStatus(t, "POST /overlays/{id}/eval", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPost, overlayPath+"/submit-review", dlg, map[string]any{
		"expected_overlay_rev": 1,
	})
	assertDelegationStatus(t, "POST /overlays/{id}/submit-review", status, http.StatusOK, raw)
}

func TestDelegationRestAuth_BlocksDangerousRoutes(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	dlg := pureDelegationHeaders(issued.Token)
	overlayID := createDelegationOverlay(t, f, f.adminHdr)
	overlayPath := "/api/v1/overlays/" + overlayID

	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"apply", http.MethodPost, overlayPath + "/apply", map[string]any{"expected_overlay_rev": 0}},
		{"discard", http.MethodPost, overlayPath + "/discard", nil},
		{"rollback", http.MethodPost, overlayPath + "/rollback", map[string]any{"target_rev": 0, "expected_overlay_rev": 1}},
		{"resolve_comment", http.MethodPost, overlayPath + "/comments/cmt_1/resolve", map[string]any{"resolved": true}},
		{"ingest", http.MethodPost, "/api/v1/overlays/ingest", map[string]any{}},
		{"ingest_trailing", http.MethodPost, "/api/v1/overlays/ingest/batch", map[string]any{}},
		{"ingest_get_collision", http.MethodGet, "/api/v1/overlays/ingest", nil},
		{"ingest_items_collision", http.MethodGet, "/api/v1/overlays/ingest/items", nil},
		{"spaces_grants", http.MethodPut, "/api/v1/spaces/grants", map[string]any{}},
		{"spaces_mode", http.MethodPut, "/api/v1/spaces/mode", map[string]any{}},
		{"auth_delegations_delete", http.MethodDelete, "/api/v1/auth/delegations/" + issued.Credential.DelegationID, nil},
		{"auth_delegations_get", http.MethodGet, "/api/v1/auth/delegations", nil},
		{"wiki_put", http.MethodPut, "/api/v1/wiki/" + f.salesEntity, map[string]any{}},
		{"overlay_list", http.MethodGet, "/api/v1/overlays", nil},
		{"overlay_graph_diff", http.MethodGet, overlayPath + "/graph-diff", nil},
		{"overlay_revisions", http.MethodGet, overlayPath + "/revisions", nil},
		{"overlay_diff", http.MethodGet, overlayPath + "/diff", nil},
		{"overlay_batch", http.MethodPost, overlayPath + "/items:batch", map[string]any{}},
		{"overlay_entity", http.MethodGet, overlayPath + "/entities/" + f.salesEntity, nil},
		{"unknown_api_route", http.MethodGet, "/api/v1/does-not-exist", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, raw := f.serve(t, tc.method, tc.path, dlg, tc.body)
			assertDelegationStatus(t, tc.name, status, http.StatusForbidden, raw)
			assertErrorCode(t, tc.name, raw, server.ErrCodeForbidden)
		})
	}
}

func TestDelegationRestAuth_EnforcesSpacePrefixIsolation(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	dlg := pureDelegationHeaders(issued.Token)

	upload := f.uploadBlob(t, dlg, "/sales-other", "denied.txt", "denied", []byte("cross-space"))
	assertDelegationStatus(t, "POST /blobs cross-space", upload.Code, http.StatusForbidden, upload.Body.Bytes())
	assertErrorCode(t, "POST /blobs cross-space", upload.Body.Bytes(), server.ErrCodeForbidden)

	status, raw := f.serve(t, http.MethodGet, "/api/v1/blobs/"+f.otherBlobID, dlg, nil)
	assertDelegationStatus(t, "GET /blobs/{other}", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/blobs/"+f.otherBlobID+"/meta", dlg, nil)
	assertDelegationStatus(t, "GET /blobs/{other}/meta", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/spaces/query", dlg, map[string]any{
		"space_path": "/sales-other", "kind": "RAW_STATE",
	})
	assertDelegationStatus(t, "POST /spaces/query cross-space", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/search?space=/sales-other&q=test", dlg, nil)
	assertDelegationStatus(t, "GET /search cross-space", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/search?space=/sales-other/sub&q=test", dlg, nil)
	assertDelegationStatus(t, "GET /search nested cross-space", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.otherEntity, dlg, nil)
	assertDelegationStatus(t, "GET /wiki cross-space", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.hrEntity, dlg, nil)
	assertDelegationStatus(t, "GET /wiki vault cross-space", status, http.StatusForbidden, raw)

	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", dlg, nil)
	assertDelegationStatus(t, "GET /catalog", status, http.StatusOK, raw)
	catalogBody := string(raw)
	for _, leaked := range []string{"/sales-other", "/salesforce", f.otherEntity, "/hr", f.hrEntity} {
		if strings.Contains(catalogBody, leaked) {
			t.Fatalf("GET /catalog leaked out-of-prefix data %q: %s", leaked, raw)
		}
	}
	if !strings.Contains(catalogBody, "/sales") || !strings.Contains(catalogBody, f.salesEntity) {
		t.Fatalf("GET /catalog omitted in-prefix data: %s", raw)
	}
	var catalogPayload struct {
		AllowedPrefixes []string `json:"allowed_prefixes"`
	}
	if err := json.Unmarshal(raw, &catalogPayload); err != nil {
		t.Fatalf("decode scoped catalog: %v", err)
	}
	foundSales := false
	for _, prefix := range catalogPayload.AllowedPrefixes {
		if prefix == "/" {
			t.Fatalf("GET /catalog leaked unscoped allowed prefix: %v", catalogPayload.AllowedPrefixes)
		}
		if prefix == "/sales" {
			foundSales = true
		}
	}
	if !foundSales {
		t.Fatalf("GET /catalog allowed_prefixes = %v, want narrow /sales scope", catalogPayload.AllowedPrefixes)
	}
}

func TestDelegationRestAuth_DraftPinnedRevokedAndExpired(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	rev := uint64(0)
	raw := v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.salesEntity, f.aliceHdr,
		server.DraftCollabPutReq{ExpectedRev: &rev, ContentMarkdown: "# draft", Summary: "seed"}, http.StatusOK)
	draft := stage6Decode[collab.UserDraft](t, raw)
	if draft.DraftID == "" {
		t.Fatalf("draft creation returned no id: %s", raw)
	}

	pinned := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		DraftID:     draft.DraftID,
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	pinnedHeaders := pureDelegationHeaders(pinned.Token)

	status, body := f.serve(t, http.MethodGet, "/api/v1/catalog", pinnedHeaders, nil)
	assertDelegationStatus(t, "draft-pinned catalog", status, http.StatusForbidden, body)
	status, body = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.salesEntity, pinnedHeaders, nil)
	assertDelegationStatus(t, "draft-pinned wiki", status, http.StatusForbidden, body)
	status, body = f.serve(t, http.MethodPost, "/api/v1/overlays", pinnedHeaders, map[string]any{
		"space_path": "/sales", "title": "pinned overlay",
	})
	assertDelegationStatus(t, "draft-pinned overlay create", status, http.StatusForbidden, body)
	status, body = f.serve(t, http.MethodGet, "/api/v1/blobs/"+f.otherBlobID, pinnedHeaders, nil)
	assertDelegationStatus(t, "draft-pinned blob download", status, http.StatusForbidden, body)
	status, body = f.serve(t, http.MethodGet, "/api/v1/drafts", pinnedHeaders, nil)
	assertDelegationStatus(t, "draft-pinned drafts list", status, http.StatusOK, body)
	status, body = f.serve(t, http.MethodGet, "/api/v1/drafts/"+draft.DraftID, pinnedHeaders, nil)
	assertDelegationStatus(t, "draft-pinned draft get", status, http.StatusOK, body)

	revoked := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	revokedHeaders := pureDelegationHeaders(revoked.Token)
	status, body = f.serve(t, http.MethodGet, "/api/v1/catalog", revokedHeaders, nil)
	assertDelegationStatus(t, "pre-revoke catalog", status, http.StatusOK, body)
	v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/auth/delegations/"+revoked.Credential.DelegationID, f.aliceHdr, nil, http.StatusOK)
	status, body = f.serve(t, http.MethodGet, "/api/v1/catalog", revokedHeaders, nil)
	assertDelegationStatus(t, "revoked catalog", status, http.StatusUnauthorized, body)
	assertErrorCode(t, "revoked catalog", body, "UNAUTHORIZED")
	status, body = f.serve(t, http.MethodGet, "/api/v1/blobs/"+f.otherBlobID, revokedHeaders, nil)
	assertDelegationStatus(t, "revoked first-group blob", status, http.StatusUnauthorized, body)

	expiring := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  60,
	})
	expiringHeaders := pureDelegationHeaders(expiring.Token)
	f.advanceClock(2 * time.Minute)
	status, body = f.serve(t, http.MethodGet, "/api/v1/catalog", expiringHeaders, nil)
	assertDelegationStatus(t, "expired catalog", status, http.StatusUnauthorized, body)
	assertErrorCode(t, "expired catalog", body, "UNAUTHORIZED")
}

func TestDelegationRestAuth_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("dual_group_route_consistency", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		readOnly := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		ro := pureDelegationHeaders(readOnly.Token)
		upload := f.uploadBlob(t, f.adminHdr, "/sales", "shared.txt", "shared", []byte("shared"))
		assertDelegationStatus(t, "admin upload", upload.Code, http.StatusCreated, upload.Body.Bytes())
		blobID := stage6Decode[blob.BlobMeta](t, upload.Body.Bytes()).BlobID

		status, body := f.serve(t, http.MethodGet, "/api/v1/blobs/"+blobID, ro, nil)
		assertDelegationStatus(t, "first-group blob read", status, http.StatusOK, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/blobs/"+blobID+"/meta", ro, nil)
		assertDelegationStatus(t, "second-group blob meta read", status, http.StatusOK, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/catalog", ro, nil)
		assertDelegationStatus(t, "second-group catalog read", status, http.StatusOK, body)

		// A draft-pinned token is rejected identically on both route groups.
		rev := uint64(0)
		raw := v2Call(t, f.testAPI, http.MethodPut, "/api/v1/drafts?entity_id="+f.salesEntity, f.aliceHdr,
			server.DraftCollabPutReq{ExpectedRev: &rev, ContentMarkdown: "# draft", Summary: "seed"}, http.StatusOK)
		draft := stage6Decode[collab.UserDraft](t, raw)
		pinned := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
			DraftID:     draft.DraftID,
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		pinnedHeaders := pureDelegationHeaders(pinned.Token)
		status, body = f.serve(t, http.MethodGet, "/api/v1/blobs/"+blobID, pinnedHeaders, nil)
		assertDelegationStatus(t, "pinned first-group blob", status, http.StatusForbidden, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/catalog", pinnedHeaders, nil)
		assertDelegationStatus(t, "pinned second-group catalog", status, http.StatusForbidden, body)
	})

	t.Run("scope_escalation_denied_for_read_only_token", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		readOnly := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		ro := pureDelegationHeaders(readOnly.Token)
		overlayID := createDelegationOverlay(t, f, f.adminHdr)
		overlayPath := "/api/v1/overlays/" + overlayID

		upload := f.uploadBlob(t, ro, "/sales", "denied.txt", "denied", []byte("read-only"))
		assertDelegationStatus(t, "read-only POST /blobs", upload.Code, http.StatusForbidden, upload.Body.Bytes())
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   any
		}{
			{"create_overlay", http.MethodPost, "/api/v1/overlays", map[string]any{"space_path": "/sales", "title": "x"}},
			{"put_working", http.MethodPut, overlayPath + "/working", delegationOverlayWorkingBody()},
			{"delete_working", http.MethodDelete, overlayPath + "/working", nil},
			{"checkpoint", http.MethodPost, overlayPath + "/checkpoint", map[string]any{"expected_overlay_rev": 0}},
			{"patch_description", http.MethodPatch, overlayPath + "/description", map[string]any{"expected_description_version": 1, "description_markdown": "x"}},
			{"add_comment", http.MethodPost, overlayPath + "/comments", map[string]any{"body": "x"}},
			{"submit_review", http.MethodPost, overlayPath + "/submit-review", map[string]any{"expected_overlay_rev": 0}},
		} {
			status, raw := f.serve(t, tc.method, tc.path, ro, tc.body)
			assertDelegationStatus(t, "read-only "+tc.name, status, http.StatusForbidden, raw)
		}
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   any
		}{
			{"catalog", http.MethodGet, "/api/v1/catalog", nil},
			{"search", http.MethodGet, "/api/v1/search?space=/sales&q=test", nil},
			{"wiki", http.MethodGet, "/api/v1/wiki/" + f.salesEntity, nil},
			{"space_query", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}},
			{"get_overlay", http.MethodGet, overlayPath, nil},
			{"overlay_items", http.MethodGet, overlayPath + "/items", nil},
			{"overlay_comments", http.MethodGet, overlayPath + "/comments", nil},
			{"overlay_eval", http.MethodPost, overlayPath + "/eval", map[string]any{}},
		} {
			status, raw := f.serve(t, tc.method, tc.path, ro, tc.body)
			assertDelegationStatus(t, "read-only "+tc.name, status, http.StatusOK, raw)
		}
	})

	t.Run("write_only_token_cannot_read", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		writeOnly := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftWrite},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		wo := pureDelegationHeaders(writeOnly.Token)
		overlayID := createDelegationOverlay(t, f, f.adminHdr)
		overlayPath := "/api/v1/overlays/" + overlayID
		upload := f.uploadBlob(t, f.adminHdr, "/sales", "in-space.txt", "in-space", []byte("in-space"))
		assertDelegationStatus(t, "admin in-space upload", upload.Code, http.StatusCreated, upload.Body.Bytes())
		salesBlobID := stage6Decode[blob.BlobMeta](t, upload.Body.Bytes()).BlobID
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   any
		}{
			{"catalog", http.MethodGet, "/api/v1/catalog", nil},
			{"search", http.MethodGet, "/api/v1/search?space=/sales&q=test", nil},
			{"wiki", http.MethodGet, "/api/v1/wiki/" + f.salesEntity, nil},
			{"space_query", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}},
			{"get_overlay", http.MethodGet, overlayPath, nil},
			{"overlay_items", http.MethodGet, overlayPath + "/items", nil},
			{"overlay_comments", http.MethodGet, overlayPath + "/comments", nil},
			{"overlay_eval", http.MethodPost, overlayPath + "/eval", map[string]any{}},
			{"blob_download", http.MethodGet, "/api/v1/blobs/" + salesBlobID, nil},
			{"blob_meta", http.MethodGet, "/api/v1/blobs/" + salesBlobID + "/meta", nil},
		} {
			status, raw := f.serve(t, tc.method, tc.path, wo, tc.body)
			assertDelegationStatus(t, "write-only "+tc.name, status, http.StatusForbidden, raw)
		}
		status, raw := f.serve(t, http.MethodPost, overlayPath+"/comments", wo, map[string]any{"body": "write ok"})
		assertDelegationStatus(t, "write-only add comment", status, http.StatusCreated, raw)
	})

	t.Run("prefix_boundary_and_missing_scope", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		issued := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		dlg := pureDelegationHeaders(issued.Token)
		status, body := f.serve(t, http.MethodGet, "/api/v1/search", dlg, nil)
		assertDelegationStatus(t, "search without space", status, http.StatusForbidden, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/search?space=", dlg, nil)
		assertDelegationStatus(t, "search with blank space", status, http.StatusForbidden, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/search?space=/%2Fsales", dlg, nil)
		assertDelegationStatus(t, "search malformed space", status, http.StatusForbidden, body)

		// A sibling space sharing the "/sales" string prefix is not inside "/sales".
		status, body = f.serve(t, http.MethodGet, "/api/v1/search?space=/salesforce&q=test", dlg, nil)
		assertDelegationStatus(t, "search sibling prefix", status, http.StatusForbidden, body)
		status, body = f.serve(t, http.MethodPost, "/api/v1/spaces/query", dlg, map[string]any{
			"space_path": "/salesforce", "kind": "RAW_STATE",
		})
		assertDelegationStatus(t, "space query sibling prefix", status, http.StatusForbidden, body)
	})

	t.Run("non_pure_requests_keep_existing_behavior", func(t *testing.T) {
		t.Parallel()
		f := newDelegationRESTFixture(t)
		status, body := f.serve(t, http.MethodGet, "/api/v1/catalog", f.adminHdr, nil)
		assertDelegationStatus(t, "admin catalog", status, http.StatusOK, body)
		status, body = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.hrEntity, f.adminHdr, nil)
		assertDelegationStatus(t, "admin wiki", status, http.StatusOK, body)
	})
}

func TestDelegationRestAuth_NewScopesRoundTripAndIsolation(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	eventsOnly := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeEventsPoll},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	obsOnly := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeObservationWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	both := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID: "agent:bot",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeObservationWrite,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeEventsPoll,
		},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	mixed := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID: "agent:bot",
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
			collab.DelegationScopeWikiPublish,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeObservationWrite,
		},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})

	wantByID := map[string][]collab.DelegationScope{
		eventsOnly.Credential.DelegationID: {collab.DelegationScopeEventsPoll},
		obsOnly.Credential.DelegationID:    {collab.DelegationScopeObservationWrite},
		both.Credential.DelegationID:       {collab.DelegationScopeEventsPoll, collab.DelegationScopeObservationWrite},
		mixed.Credential.DelegationID: {
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
			collab.DelegationScopeEventsPoll,
			collab.DelegationScopeObservationWrite,
			collab.DelegationScopeWikiPublish,
		},
	}
	for _, issued := range []collab.IssuedDelegation{eventsOnly, obsOnly, both, mixed} {
		want := wantByID[issued.Credential.DelegationID]
		if !reflect.DeepEqual(issued.Credential.Scopes, want) {
			t.Fatalf("issued %s scopes = %v, want %v", issued.Credential.DelegationID, issued.Credential.Scopes, want)
		}
		verified, err := f.delegations.VerifyDelegationToken(t.Context(), issued.Token, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("VerifyDelegationToken(%s): %v", issued.Credential.DelegationID, err)
		}
		if !reflect.DeepEqual(verified.Scopes, want) {
			t.Fatalf("verified %s scopes = %v, want %v", issued.Credential.DelegationID, verified.Scopes, want)
		}
	}
	for _, scope := range []collab.DelegationScope{
		collab.DelegationScopeDraftRead,
		collab.DelegationScopeDraftWrite,
		collab.DelegationScopeWikiPublish,
	} {
		if both.Credential.HasScope(scope) {
			t.Fatalf("events:poll+observation:write credential unexpectedly has %q", scope)
		}
	}

	listRaw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/auth/delegations", f.aliceHdr, nil, http.StatusOK)
	listed := stage6Decode[server.DelegationsResp](t, listRaw)
	if len(listed.Delegations) != 4 {
		t.Fatalf("listed delegations = %d, want 4", len(listed.Delegations))
	}
	for _, cred := range listed.Delegations {
		want, ok := wantByID[cred.DelegationID]
		if !ok {
			t.Fatalf("unexpected delegation in list: %+v", cred)
		}
		if !reflect.DeepEqual(cred.Scopes, want) {
			t.Fatalf("listed %s scopes = %v, want %v", cred.DelegationID, cred.Scopes, want)
		}
	}
	for _, issued := range []collab.IssuedDelegation{eventsOnly, obsOnly, both, mixed} {
		if strings.Contains(string(listRaw), issued.Token) {
			t.Fatalf("delegation list leaked plaintext token for %s", issued.Credential.DelegationID)
		}
	}

	bothHeaders := pureDelegationHeaders(both.Token)
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"catalog", http.MethodGet, "/api/v1/catalog", nil},
		{"search", http.MethodGet, "/api/v1/search?space=/sales&q=test", nil},
		{"wiki", http.MethodGet, "/api/v1/wiki/" + f.salesEntity, nil},
		{"space_query", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}},
		{"overlay_create", http.MethodPost, "/api/v1/overlays", map[string]any{"space_path": "/sales"}},
	} {
		status, raw := f.serve(t, tc.method, tc.path, bothHeaders, tc.body)
		assertDelegationStatus(t, "new-scope-only pure "+tc.name, status, http.StatusForbidden, raw)
	}

	var rev uint64
	draft := stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
		"/api/v1/drafts?entity_id="+f.salesEntity, f.aliceHdr,
		server.DraftCollabPutReq{ExpectedRev: &rev, ContentMarkdown: "# seed", Summary: "seed"},
		http.StatusOK))
	agentHeaders := map[string]string{
		server.HeaderPrincipalKind:   string(protocol.PrincipalAgent),
		server.HeaderIdentityID:      "agent:bot",
		server.HeaderDelegationToken: both.Token,
	}
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"draft_read", http.MethodGet, "/api/v1/drafts/" + draft.DraftID, nil},
		{"draft_write", http.MethodPut, "/api/v1/drafts/" + draft.DraftID, map[string]any{"expected_rev": 1, "content_markdown": "# blocked"}},
		{"draft_delete", http.MethodDelete, "/api/v1/drafts/" + draft.DraftID, nil},
		{"wiki_publish", http.MethodPut, "/api/v1/wiki/" + f.salesEntity, server.WikiPutReq{BaseVersion: 1, ContentMarkdown: "# blocked", Summary: "blocked"}},
	} {
		status, raw := f.do(t, tc.method, tc.path, agentHeaders, tc.body)
		assertDelegationStatus(t, "new-scope-only agent "+tc.name, status, http.StatusForbidden, raw)
	}

	revoked := stage6Decode[collab.DelegationCredential](t, v2Call(t, f.testAPI, http.MethodDelete,
		"/api/v1/auth/delegations/"+both.Credential.DelegationID, f.aliceHdr, nil, http.StatusOK))
	if revoked.RevokedAt == nil {
		t.Fatalf("revoked delegation missing revoked_at: %+v", revoked)
	}
	if !reflect.DeepEqual(revoked.Scopes, wantByID[both.Credential.DelegationID]) {
		t.Fatalf("revoked scopes = %v, want %v", revoked.Scopes, wantByID[both.Credential.DelegationID])
	}
	if _, err := f.delegations.VerifyDelegationToken(t.Context(), both.Token, now.Add(time.Minute)); !errors.Is(err, collab.ErrDelegationRevoked) {
		t.Fatalf("VerifyDelegationToken after revoke = %v, want ErrDelegationRevoked", err)
	}
	status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", bothHeaders, nil)
	assertDelegationStatus(t, "revoked new-scope token", status, http.StatusUnauthorized, raw)
}

func TestDelegationRestAuth_UnknownScopesFailClosed(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	for _, bad := range []collab.DelegationScope{
		"events:pol",
		"events:poll ",
		"observation:read",
		"observation:write ",
		"draft:rad",
		"wiki:published",
		"DRAFT:READ",
		"admin:all",
		"",
	} {
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeEventsPoll, bad},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		})
		assertDelegationStatus(t, "bad scope "+string(bad), status, http.StatusBadRequest, raw)
	}
	status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	assertDelegationStatus(t, "empty scopes", status, http.StatusBadRequest, raw)

	listRaw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/auth/delegations", f.aliceHdr, nil, http.StatusOK)
	listed := stage6Decode[server.DelegationsResp](t, listRaw)
	if len(listed.Delegations) != 0 {
		t.Fatalf("invalid scope requests persisted delegations: %+v", listed.Delegations)
	}
}

func TestDelegationRestAuth_MultiPrefixReadWriteScopes(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	legacy := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	if !reflect.DeepEqual(legacy.Credential.ReadSpacePrefixes, []string{"/sales"}) ||
		!reflect.DeepEqual(legacy.Credential.WriteSpacePrefixes, []string{"/sales"}) {
		t.Fatalf("legacy delegation prefixes = read %v write %v, want both [/sales]",
			legacy.Credential.ReadSpacePrefixes, legacy.Credential.WriteSpacePrefixes)
	}
	legacyHeaders := pureDelegationHeaders(legacy.Token)
	status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", legacyHeaders, nil)
	assertDelegationStatus(t, "legacy catalog", status, http.StatusOK, raw)
	legacyUpload := f.uploadBlob(t, legacyHeaders, "/sales", "legacy.txt", "legacy", []byte("legacy"))
	assertDelegationStatus(t, "legacy upload", legacyUpload.Code, http.StatusCreated, legacyUpload.Body.Bytes())

	for _, tc := range []struct {
		name string
		req  server.DelegationCreateReq
	}{
		{
			name: "uppercase_read_prefix",
			req: server.DelegationCreateReq{
				AgentID:           "agent:bot",
				Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				ReadSpacePrefixes: []string{"/Sales"},
				TTLSeconds:        3600,
			},
		},
		{
			name: "case_target_write_prefix",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftWrite},
				WriteSpacePrefixes: []string{"/sales@case-q1"},
				TTLSeconds:         3600,
			},
		},
		{
			name: "overlength_read_prefix",
			req: server.DelegationCreateReq{
				AgentID:           "agent:bot",
				Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes: []string{"/" + strings.Repeat("a", 256)},
				TTLSeconds:        3600,
			},
		},
		{
			name: "overlength_write_prefix",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftWrite},
				WriteSpacePrefixes: []string{"/" + strings.Repeat("b", 256)},
				TTLSeconds:         3600,
			},
		},
		{
			name: "traversal_read_prefix",
			req: server.DelegationCreateReq{
				AgentID:           "agent:bot",
				Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes: []string{"/sales/../hr"},
				TTLSeconds:        3600,
			},
		},
	} {
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, tc.req)
		assertDelegationStatus(t, "create invalid prefixes "+tc.name, status, http.StatusBadRequest, raw)
	}

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales/", "/sales", "/sales-other"},
		WriteSpacePrefixes: []string{"/sales/", "/sales"},
		TTLSeconds:         3600,
	})
	if !reflect.DeepEqual(issued.Credential.ReadSpacePrefixes, []string{"/sales", "/sales-other"}) ||
		!reflect.DeepEqual(issued.Credential.WriteSpacePrefixes, []string{"/sales"}) {
		t.Fatalf("multi-prefix credential prefixes = read %v write %v, want read [/sales /sales-other] write [/sales]",
			issued.Credential.ReadSpacePrefixes, issued.Credential.WriteSpacePrefixes)
	}
	verified, err := f.delegations.VerifyDelegationToken(t.Context(), issued.Token, delegationTestNow())
	if err != nil {
		t.Fatalf("VerifyDelegationToken normalized duplicate prefixes: %v", err)
	}
	if !reflect.DeepEqual(verified.ReadSpacePrefixes, []string{"/sales", "/sales-other"}) ||
		!reflect.DeepEqual(verified.WriteSpacePrefixes, []string{"/sales"}) {
		t.Fatalf("verified multi-prefix credential = read %v write %v", verified.ReadSpacePrefixes, verified.WriteSpacePrefixes)
	}
	dlg := pureDelegationHeaders(issued.Token)
	agentHeadersFor := delegationAgentHeaders
	multiAgentHeaders := agentHeadersFor("agent:bot", issued.Token)

	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", dlg, nil)
	assertDelegationStatus(t, "multi-prefix catalog", status, http.StatusOK, raw)
	catalogBody := string(raw)
	for _, want := range []string{"/sales", "/sales-other", f.salesEntity, f.otherEntity} {
		if !strings.Contains(catalogBody, want) {
			t.Fatalf("multi-prefix catalog omitted %q: %s", want, raw)
		}
	}
	for _, leaked := range []string{"/hr", f.hrEntity, "/salesforce"} {
		if strings.Contains(catalogBody, leaked) {
			t.Fatalf("multi-prefix catalog leaked %q: %s", leaked, raw)
		}
	}
	var catalogPayload struct {
		AllowedPrefixes []string `json:"allowed_prefixes"`
	}
	if err := json.Unmarshal(raw, &catalogPayload); err != nil {
		t.Fatalf("decode multi-prefix catalog: %v", err)
	}
	allowedSet := make(map[string]struct{}, len(catalogPayload.AllowedPrefixes))
	for _, prefix := range catalogPayload.AllowedPrefixes {
		allowedSet[prefix] = struct{}{}
	}
	for _, want := range []string{"/sales", "/sales-other"} {
		if _, ok := allowedSet[want]; !ok {
			t.Fatalf("multi-prefix allowed_prefixes = %v, want %q", catalogPayload.AllowedPrefixes, want)
		}
	}
	if _, ok := allowedSet["/"]; ok {
		t.Fatalf("multi-prefix allowed_prefixes leaked unscoped root: %v", catalogPayload.AllowedPrefixes)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
		want   int
	}{
		{"search_sales", http.MethodGet, "/api/v1/search?space=/sales&q=test", nil, http.StatusOK},
		{"search_sales_other", http.MethodGet, "/api/v1/search?space=/sales-other&q=test", nil, http.StatusOK},
		{"search_hr", http.MethodGet, "/api/v1/search?space=/hr&q=test", nil, http.StatusForbidden},
		{"search_salesforce", http.MethodGet, "/api/v1/search?space=/salesforce&q=test", nil, http.StatusForbidden},
		{"query_sales", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}, http.StatusOK},
		{"query_sales_other", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales-other", "kind": "RAW_STATE"}, http.StatusOK},
		{"query_hr", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/hr", "kind": "RAW_STATE"}, http.StatusForbidden},
		{"wiki_sales", http.MethodGet, "/api/v1/wiki/" + f.salesEntity, nil, http.StatusOK},
		{"wiki_sales_other", http.MethodGet, "/api/v1/wiki/" + f.otherEntity, nil, http.StatusOK},
		{"wiki_hr", http.MethodGet, "/api/v1/wiki/" + f.hrEntity, nil, http.StatusForbidden},
		{"blob_sales_other", http.MethodGet, "/api/v1/blobs/" + f.otherBlobID, nil, http.StatusOK},
	} {
		status, raw := f.serve(t, tc.method, tc.path, dlg, tc.body)
		assertDelegationStatus(t, "multi-prefix "+tc.name, status, tc.want, raw)
	}

	salesUpload := f.uploadBlob(t, dlg, "/sales", "sales.txt", "sales", []byte("sales"))
	assertDelegationStatus(t, "multi-prefix upload /sales", salesUpload.Code, http.StatusCreated, salesUpload.Body.Bytes())
	otherUpload := f.uploadBlob(t, dlg, "/sales-other", "other.txt", "other", []byte("other"))
	assertDelegationStatus(t, "multi-prefix upload /sales-other", otherUpload.Code, http.StatusForbidden, otherUpload.Body.Bytes())
	assertErrorCode(t, "multi-prefix upload /sales-other", otherUpload.Body.Bytes(), server.ErrCodeForbidden)

	overlaySalesID := createDelegationOverlay(t, f, dlg)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/overlays", dlg, map[string]any{
		"space_path": "/sales-other", "title": "denied write overlay", "description_markdown": "denied",
	})
	assertDelegationStatus(t, "multi-prefix create overlay /sales-other", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/overlays", f.adminHdr, map[string]any{
		"space_path": "/sales-other", "title": "read-only overlay", "description_markdown": "readable",
	})
	assertDelegationStatus(t, "admin create overlay /sales-other", status, http.StatusCreated, raw)
	otherOverlay := stage6Decode[struct {
		OverlayID string `json:"overlay_id"`
	}](t, raw)
	otherOverlayPath := "/api/v1/overlays/" + otherOverlay.OverlayID
	status, raw = f.serve(t, http.MethodGet, otherOverlayPath, dlg, nil)
	assertDelegationStatus(t, "multi-prefix get /sales-other overlay", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPut, otherOverlayPath+"/working", dlg, delegationOverlayWorkingBody())
	assertDelegationStatus(t, "multi-prefix write /sales-other overlay", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/overlays/"+overlaySalesID+"/working", dlg, delegationOverlayWorkingBody())
	assertDelegationStatus(t, "multi-prefix write /sales overlay", status, http.StatusOK, raw)

	createDraft := func(entityID string) collab.UserDraft {
		t.Helper()
		rev := uint64(0)
		return stage6Decode[collab.UserDraft](t, v2Call(t, f.testAPI, http.MethodPut,
			"/api/v1/drafts?entity_id="+entityID, f.aliceHdr,
			server.DraftCollabPutReq{ExpectedRev: &rev, ContentMarkdown: "# seed", Summary: "seed"},
			http.StatusOK))
	}
	salesDraft := createDraft(f.salesEntity)
	otherDraft := createDraft(f.otherEntity)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/drafts/"+salesDraft.DraftID, multiAgentHeaders, nil)
	assertDelegationStatus(t, "multi-prefix get /sales draft", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/drafts/"+otherDraft.DraftID, multiAgentHeaders, nil)
	assertDelegationStatus(t, "multi-prefix get /sales-other draft", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/drafts/"+salesDraft.DraftID, multiAgentHeaders, map[string]any{
		"expected_rev": 1, "content_markdown": "# updated sales",
	})
	assertDelegationStatus(t, "multi-prefix write /sales draft", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/drafts/"+otherDraft.DraftID, multiAgentHeaders, map[string]any{
		"expected_rev": 1, "content_markdown": "# denied sales-other",
	})
	assertDelegationStatus(t, "multi-prefix write /sales-other draft", status, http.StatusForbidden, raw)

	publishToken := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeWikiPublish},
		ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	publishAgentHeaders := agentHeadersFor("agent:bot", publishToken.Token)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/wiki/"+f.salesEntity, publishAgentHeaders, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: "# proposal", Summary: "proposal",
	})
	assertDelegationStatus(t, "multi-prefix wiki publish /sales", status, http.StatusAccepted, raw)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/wiki/"+f.otherEntity, publishAgentHeaders, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: "# denied proposal", Summary: "denied",
	})
	assertDelegationStatus(t, "multi-prefix wiki publish /sales-other", status, http.StatusForbidden, raw)

	readOnly := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	if len(readOnly.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("read-only credential write prefixes = %v, want empty", readOnly.Credential.WriteSpacePrefixes)
	}
	ro := pureDelegationHeaders(readOnly.Token)
	roAgentHeaders := agentHeadersFor("agent:bot", readOnly.Token)
	adminUpload := f.uploadBlob(t, f.adminHdr, "/sales", "admin-sales.txt", "admin-sales", []byte("admin-sales"))
	assertDelegationStatus(t, "admin upload /sales", adminUpload.Code, http.StatusCreated, adminUpload.Body.Bytes())
	salesBlobID := stage6Decode[blob.BlobMeta](t, adminUpload.Body.Bytes()).BlobID
	readOverlayID := createDelegationOverlay(t, f, f.adminHdr)
	readOverlayPath := "/api/v1/overlays/" + readOverlayID

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"catalog", http.MethodGet, "/api/v1/catalog", nil},
		{"search", http.MethodGet, "/api/v1/search?space=/sales&q=test", nil},
		{"space_query", http.MethodPost, "/api/v1/spaces/query", map[string]any{"space_path": "/sales", "kind": "RAW_STATE"}},
		{"wiki", http.MethodGet, "/api/v1/wiki/" + f.salesEntity, nil},
		{"blob", http.MethodGet, "/api/v1/blobs/" + salesBlobID, nil},
		{"overlay", http.MethodGet, readOverlayPath, nil},
		{"overlay_eval", http.MethodPost, readOverlayPath + "/eval", map[string]any{}},
	} {
		status, raw := f.serve(t, tc.method, tc.path, ro, tc.body)
		assertDelegationStatus(t, "read-only prefix "+tc.name, status, http.StatusOK, raw)
	}
	status, raw = f.serve(t, http.MethodGet, "/api/v1/drafts/"+salesDraft.DraftID, roAgentHeaders, nil)
	assertDelegationStatus(t, "read-only prefix draft", status, http.StatusOK, raw)

	deniedUpload := f.uploadBlob(t, ro, "/sales", "denied.txt", "denied", []byte("denied"))
	assertDelegationStatus(t, "read-only prefix upload /sales", deniedUpload.Code, http.StatusForbidden, deniedUpload.Body.Bytes())
	assertErrorCode(t, "read-only prefix upload /sales", deniedUpload.Body.Bytes(), server.ErrCodeForbidden)
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"create_overlay", http.MethodPost, "/api/v1/overlays", map[string]any{"space_path": "/sales", "title": "denied"}},
		{"put_working", http.MethodPut, readOverlayPath + "/working", delegationOverlayWorkingBody()},
		{"delete_working", http.MethodDelete, readOverlayPath + "/working", nil},
		{"checkpoint", http.MethodPost, readOverlayPath + "/checkpoint", map[string]any{"expected_overlay_rev": 0}},
		{"patch_description", http.MethodPatch, readOverlayPath + "/description", map[string]any{"expected_description_version": 1, "description_markdown": "denied"}},
		{"add_comment", http.MethodPost, readOverlayPath + "/comments", map[string]any{"body": "denied"}},
		{"submit_review", http.MethodPost, readOverlayPath + "/submit-review", map[string]any{"expected_overlay_rev": 0}},
	} {
		status, raw := f.serve(t, tc.method, tc.path, ro, tc.body)
		assertDelegationStatus(t, "read-only prefix write "+tc.name, status, http.StatusForbidden, raw)
	}
	status, raw = f.serve(t, http.MethodPut, "/api/v1/drafts/"+salesDraft.DraftID, roAgentHeaders, map[string]any{
		"expected_rev": 1, "content_markdown": "# denied",
	})
	assertDelegationStatus(t, "read-only prefix write draft_write", status, http.StatusForbidden, raw)

	readOnlyPublish := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeWikiPublish},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	status, raw = f.serve(t, http.MethodPut, "/api/v1/wiki/"+f.salesEntity, agentHeadersFor("agent:bot", readOnlyPublish.Token), server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: "# denied publish", Summary: "denied",
	})
	assertDelegationStatus(t, "read-only prefix wiki publish", status, http.StatusForbidden, raw)
}

func TestDelegationRestAuth_SplitReadWritePartitions(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	root := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales", "/salesforce"},
		WriteSpacePrefixes: []string{"/sales-other"},
		TTLSeconds:         3600,
	})
	child := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales-other"},
		ParentDelegationID: root.Credential.DelegationID,
		TTLSeconds:         1800,
	})

	byID := f.listDelegations(t)
	for name, want := range map[string]struct {
		id           string
		read, writes []string
	}{
		"root":  {root.Credential.DelegationID, []string{"/sales", "/salesforce"}, []string{"/sales-other"}},
		"child": {child.Credential.DelegationID, []string{"/sales"}, []string{"/sales-other"}},
	} {
		listed, ok := byID[want.id]
		if !ok {
			t.Fatalf("reloaded %s delegation %q not found", name, want.id)
		}
		if !reflect.DeepEqual(listed.ReadSpacePrefixes, want.read) ||
			!reflect.DeepEqual(listed.WriteSpacePrefixes, want.writes) {
			t.Fatalf("reloaded %s prefixes = read %v write %v, want read %v write %v",
				name, listed.ReadSpacePrefixes, listed.WriteSpacePrefixes, want.read, want.writes)
		}
	}
	for name, token := range map[string]string{"root": root.Token, "child": child.Token} {
		verified, err := f.delegations.VerifyDelegationToken(t.Context(), token, delegationTestNow())
		if err != nil {
			t.Fatalf("VerifyDelegationToken %s: %v", name, err)
		}
		if len(verified.WriteSpacePrefixes) != 1 || verified.WriteSpacePrefixes[0] != "/sales-other" {
			t.Fatalf("%s verified write prefixes = %v", name, verified.WriteSpacePrefixes)
		}
	}

	for name, token := range map[string]string{"root": root.Token, "child": child.Token} {
		headers := pureDelegationHeaders(token)
		status, raw := f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.salesEntity, headers, nil)
		assertDelegationStatus(t, name+" read-only partition wiki read", status, http.StatusOK, raw)
		deniedUpload := f.uploadBlob(t, headers, "/sales", "read-only.txt", "read-only", []byte("denied"))
		assertDelegationStatus(t, name+" read-only partition upload", deniedUpload.Code, http.StatusForbidden, deniedUpload.Body.Bytes())

		writeUpload := f.uploadBlob(t, headers, "/sales-other", "write-only.txt", "write-only", []byte("write"))
		assertDelegationStatus(t, name+" disjoint write partition upload", writeUpload.Code, http.StatusCreated, writeUpload.Body.Bytes())
		meta := stage6Decode[blob.BlobMeta](t, writeUpload.Body.Bytes())
		status, raw = f.serve(t, http.MethodGet, "/api/v1/blobs/"+meta.BlobID+"/meta", headers, nil)
		assertDelegationStatus(t, name+" disjoint write partition read denied", status, http.StatusForbidden, raw)
		status, raw = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.otherEntity, headers, nil)
		assertDelegationStatus(t, name+" disjoint write partition wiki denied", status, http.StatusForbidden, raw)

		status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", headers, nil)
		assertDelegationStatus(t, name+" split catalog", status, http.StatusOK, raw)
		if strings.Contains(string(raw), f.otherEntity) {
			t.Fatalf("%s split catalog leaked read-excluded spaces: %s", name, raw)
		}
		if name == "root" && !strings.Contains(string(raw), "/salesforce") {
			t.Fatalf("root split catalog omitted permitted read prefix /salesforce: %s", raw)
		}
		if name == "child" && strings.Contains(string(raw), "/salesforce") {
			t.Fatalf("child split catalog leaked parent-only read prefix /salesforce: %s", raw)
		}
	}
}

func TestDelegationRestAuth_WriteOnlyCredentialCatalogDenied(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	if len(issued.Credential.ReadSpacePrefixes) != 0 {
		t.Fatalf("write-only credential read prefixes = %v, want empty", issued.Credential.ReadSpacePrefixes)
	}
	headers := delegationAgentHeaders("agent:bot", issued.Token)
	status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", headers, nil)
	assertDelegationStatus(t, "write-only agent catalog read", status, http.StatusForbidden, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.salesEntity, headers, nil)
	assertDelegationStatus(t, "write-only agent wiki read", status, http.StatusForbidden, raw)
	upload := f.uploadBlob(t, headers, "/sales", "write-only.txt", "write-only", []byte("write"))
	assertDelegationStatus(t, "write-only agent upload", upload.Code, http.StatusCreated, upload.Body.Bytes())
}

func TestDelegationRestAuth_ExplicitEmptyWritesLegacyFallback(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	mixed := []byte(`{"agent_id":"agent:bot","scopes":["draft:read","draft:write"],"space_prefix":"/sales","write_space_prefixes":[],"ttl_seconds":3600}`)
	status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, mixed)
	assertDelegationStatus(t, "legacy prefix with explicit empty writes", status, http.StatusBadRequest, raw)

	mixedStruct := server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix:        "/sales",
		WriteSpacePrefixes: []string{},
		TTLSeconds:         3600,
	}
	encodedMixed, err := json.Marshal(mixedStruct)
	if err != nil {
		t.Fatalf("marshal explicit empty writes request: %v", err)
	}
	if !strings.Contains(string(encodedMixed), `"write_space_prefixes":[]`) {
		t.Fatalf("explicit empty writes were omitted during serialization: %s", encodedMixed)
	}
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, mixedStruct)
	assertDelegationStatus(t, "legacy prefix with explicit empty writes struct", status, http.StatusBadRequest, raw)

	legacyOnly := []byte(`{"agent_id":"agent:bot","scopes":["draft:read","draft:write"],"space_prefix":"/sales","ttl_seconds":3600}`)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, legacyOnly)
	assertDelegationStatus(t, "legacy-only issuance", status, http.StatusCreated, raw)
	legacy := stage6Decode[collab.IssuedDelegation](t, raw)
	legacyHeaders := pureDelegationHeaders(legacy.Token)
	legacyUpload := f.uploadBlob(t, legacyHeaders, "/sales", "legacy.txt", "legacy", []byte("legacy"))
	assertDelegationStatus(t, "legacy-only upload", legacyUpload.Code, http.StatusCreated, legacyUpload.Body.Bytes())

	explicitReadOnly := []byte(`{"agent_id":"agent:bot","scopes":["draft:read","draft:write"],"read_space_prefixes":["/sales"],"write_space_prefixes":[],"ttl_seconds":3600}`)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, explicitReadOnly)
	assertDelegationStatus(t, "explicit read-only issuance", status, http.StatusCreated, raw)
	readOnly := stage6Decode[collab.IssuedDelegation](t, raw)
	if len(readOnly.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("explicit read-only credential write prefixes = %v, want empty", readOnly.Credential.WriteSpacePrefixes)
	}
	deniedUpload := f.uploadBlob(t, pureDelegationHeaders(readOnly.Token), "/sales", "denied.txt", "denied", []byte("denied"))
	assertDelegationStatus(t, "explicit read-only upload", deniedUpload.Code, http.StatusForbidden, deniedUpload.Body.Bytes())

	byID := f.listDelegations(t)
	legacyStored := byID[legacy.Credential.DelegationID]
	if !reflect.DeepEqual(legacyStored.ReadSpacePrefixes, []string{"/sales"}) ||
		!reflect.DeepEqual(legacyStored.WriteSpacePrefixes, []string{"/sales"}) {
		t.Fatalf("reloaded legacy prefixes = read %v write %v", legacyStored.ReadSpacePrefixes, legacyStored.WriteSpacePrefixes)
	}
	readOnlyStored := byID[readOnly.Credential.DelegationID]
	if !reflect.DeepEqual(readOnlyStored.ReadSpacePrefixes, []string{"/sales"}) ||
		len(readOnlyStored.WriteSpacePrefixes) != 0 {
		t.Fatalf("reloaded explicit read-only prefixes = read %v write %v",
			readOnlyStored.ReadSpacePrefixes, readOnlyStored.WriteSpacePrefixes)
	}
}

func TestDelegationRestAuth_DraftPinnedReadOnlyBlobWrite(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	draft := f.createDraft(t, f.salesEntity)
	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:           draft.DraftID,
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	headers := delegationAgentHeaders("agent:bot", issued.Token)

	beforeBlobs := f.blobFileCount(t)
	upload := f.uploadBlob(t, headers, "/sales", "pinned.txt", "pinned", []byte("must not commit"))
	assertDelegationStatus(t, "draft-pinned read-only upload", upload.Code, http.StatusForbidden, upload.Body.Bytes())
	if afterBlobs := f.blobFileCount(t); afterBlobs != beforeBlobs {
		t.Fatalf("rejected draft-pinned upload stored blobs: before=%d after=%d", beforeBlobs, afterBlobs)
	}

	status, raw := f.serve(t, http.MethodGet, "/api/v1/drafts/"+draft.DraftID, headers, nil)
	assertDelegationStatus(t, "draft-pinned read", status, http.StatusOK, raw)
}

func TestDelegationRestAuth_ExplicitEmptyDraftPinDoesNotBypassSpaceScope(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	draft := f.createDraft(t, f.salesEntity)

	explicitEmpty := []byte(`{"agent_id":"agent:bot","scopes":["draft:write"],"draft_id":"` + draft.DraftID +
		`","read_space_prefixes":[],"write_space_prefixes":[],"ttl_seconds":3600}`)
	status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, explicitEmpty)
	assertDelegationStatus(t, "explicit-empty draft-pin issuance", status, http.StatusCreated, raw)
	explicit := stage6Decode[collab.IssuedDelegation](t, raw)
	if len(explicit.Credential.ReadSpacePrefixes) != 0 || len(explicit.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("explicit-empty draft-pin prefixes = read %v write %v, want both empty",
			explicit.Credential.ReadSpacePrefixes, explicit.Credential.WriteSpacePrefixes)
	}
	explicitHeaders := delegationAgentHeaders("agent:bot", explicit.Token)
	beforeBlobs := f.blobFileCount(t)
	explicitUpload := f.uploadBlob(t, explicitHeaders, "/sales", "explicit-empty.txt", "explicit-empty", []byte("must not commit"))
	assertDelegationStatus(t, "explicit-empty draft-pin upload", explicitUpload.Code, http.StatusForbidden, explicitUpload.Body.Bytes())
	if afterBlobs := f.blobFileCount(t); afterBlobs != beforeBlobs {
		t.Fatalf("rejected explicit-empty draft-pin upload stored blobs: before=%d after=%d", beforeBlobs, afterBlobs)
	}

	explicitEmptyRead := []byte(`{"agent_id":"agent:bot","scopes":["draft:read"],"draft_id":"` + draft.DraftID +
		`","read_space_prefixes":[],"write_space_prefixes":[],"ttl_seconds":3600}`)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, explicitEmptyRead)
	assertDelegationStatus(t, "explicit-empty read draft-pin issuance", status, http.StatusCreated, raw)
	explicitRead := stage6Decode[collab.IssuedDelegation](t, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", delegationAgentHeaders("agent:bot", explicitRead.Token), nil)
	assertDelegationStatus(t, "explicit-empty draft-pin catalog", status, http.StatusForbidden, raw)

	legacyRaw := []byte(`{"agent_id":"agent:bot","scopes":["draft:write"],"draft_id":"` + draft.DraftID +
		`","ttl_seconds":3600}`)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, legacyRaw)
	assertDelegationStatus(t, "legacy draft-pin issuance", status, http.StatusCreated, raw)
	legacy := stage6Decode[collab.IssuedDelegation](t, raw)
	legacyHeaders := delegationAgentHeaders("agent:bot", legacy.Token)
	legacyUpload := f.uploadBlob(t, legacyHeaders, "/sales", "legacy-pinned.txt", "legacy-pinned", []byte("legacy compatible"))
	assertDelegationStatus(t, "legacy draft-pin upload", legacyUpload.Code, http.StatusCreated, legacyUpload.Body.Bytes())

	pureLegacyUpload := f.uploadBlob(t, pureDelegationHeaders(legacy.Token), "/sales", "pure-legacy.txt", "pure-legacy", []byte("must not commit"))
	assertDelegationStatus(t, "pure delegation legacy draft-pin upload", pureLegacyUpload.Code, http.StatusForbidden, pureLegacyUpload.Body.Bytes())

	legacyReadRaw := []byte(`{"agent_id":"agent:bot","scopes":["draft:read"],"draft_id":"` + draft.DraftID +
		`","ttl_seconds":3600}`)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, legacyReadRaw)
	assertDelegationStatus(t, "legacy read draft-pin issuance", status, http.StatusCreated, raw)
	legacyRead := stage6Decode[collab.IssuedDelegation](t, raw)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", delegationAgentHeaders("agent:bot", legacyRead.Token), nil)
	assertDelegationStatus(t, "legacy draft-pin catalog compatibility", status, http.StatusOK, raw)
}

func TestDelegationRestAuth_CatalogVaultBoundary(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr,
		"/vault", "/vault/project", "/vault/project/public", "/vault/project/other")
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/vault", true)
	grantTestPermission(t, f.testAPI, f.adminHdr, "/", "user:alice", int(domain.PermRead))

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales", "/vault/project"},
		TTLSeconds:        3600,
	})
	headers := pureDelegationHeaders(issued.Token)

	decodeCatalog := func(t *testing.T, raw []byte) struct {
		Catalog           domain.CatalogState `json:"catalog"`
		AllowedPrefixes   []string            `json:"allowed_prefixes"`
		DeniedVaultFences []string            `json:"denied_vault_fences"`
	} {
		t.Helper()
		var resp struct {
			Catalog           domain.CatalogState `json:"catalog"`
			AllowedPrefixes   []string            `json:"allowed_prefixes"`
			DeniedVaultFences []string            `json:"denied_vault_fences"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode catalog: %v body=%s", err, raw)
		}
		return resp
	}

	status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", headers, nil)
	assertDelegationStatus(t, "vault boundary catalog", status, http.StatusOK, raw)
	before := decodeCatalog(t, raw)
	if !domain.MatchSearchScope("/sales", before.AllowedPrefixes, before.DeniedVaultFences) {
		t.Fatalf("catalog metadata denies /sales: allowed=%v denied=%v", before.AllowedPrefixes, before.DeniedVaultFences)
	}
	if domain.MatchSearchScope("/vault/project", before.AllowedPrefixes, before.DeniedVaultFences) {
		t.Fatalf("catalog metadata falsely allows fenced /vault/project: allowed=%v denied=%v",
			before.AllowedPrefixes, before.DeniedVaultFences)
	}

	grantTestPermission(t, f.testAPI, f.adminHdr, "/vault/project/public", "user:alice", int(domain.PermRead))
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", headers, nil)
	assertDelegationStatus(t, "vault regrant catalog", status, http.StatusOK, raw)
	after := decodeCatalog(t, raw)
	if !domain.MatchSearchScope("/vault/project/public", after.AllowedPrefixes, after.DeniedVaultFences) {
		t.Fatalf("catalog metadata denies explicit regrant /vault/project/public: allowed=%v denied=%v",
			after.AllowedPrefixes, after.DeniedVaultFences)
	}
	if domain.MatchSearchScope("/vault/project/other", after.AllowedPrefixes, after.DeniedVaultFences) {
		t.Fatalf("catalog metadata leaked /vault/project/other: allowed=%v denied=%v",
			after.AllowedPrefixes, after.DeniedVaultFences)
	}
	if _, ok := after.Catalog.Spaces["/vault/project/public"]; !ok {
		t.Fatalf("regranted /vault/project/public missing from catalog spaces: %+v", after.Catalog.Spaces)
	}
	if _, ok := after.Catalog.Spaces["/vault/project"]; ok {
		t.Fatalf("fenced /vault/project present in catalog spaces: %+v", after.Catalog.Spaces)
	}
	if _, ok := after.Catalog.Spaces["/vault/project/other"]; ok {
		t.Fatalf("unreadable /vault/project/other present in catalog spaces: %+v", after.Catalog.Spaces)
	}
}

func TestDelegationRestAuth_WikiEscapedColonScopeGate(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	inScope := "person:colon-in"
	outScope := "person:colon-out"
	f.registerWikiEntity(t, "/sales", "colon-in", inScope, "PUBLIC", "# IN_SCOPE_WIKI_BODY")
	f.registerWikiEntity(t, "/sales-other", "colon-out", outScope, "PUBLIC", "# OUT_OF_SCOPE_SECRET_BODY")

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	headers := pureDelegationHeaders(issued.Token)

	for name, path := range map[string]string{
		"literal in-scope":  "/api/v1/wiki/" + inScope,
		"encoded in-scope":  "/api/v1/wiki/person%3Acolon-in",
		"literal out-scope": "/api/v1/wiki/" + outScope,
		"encoded out-scope": "/api/v1/wiki/person%3Acolon-out",
	} {
		status, raw := f.serve(t, http.MethodGet, path, headers, nil)
		if strings.Contains(name, "in-scope") {
			assertDelegationStatus(t, name, status, http.StatusOK, raw)
			if !strings.Contains(string(raw), "IN_SCOPE_WIKI_BODY") {
				t.Fatalf("%s missing permitted body: %s", name, raw)
			}
			continue
		}
		assertDelegationStatus(t, name, status, http.StatusForbidden, raw)
		if strings.Contains(string(raw), "OUT_OF_SCOPE_SECRET_BODY") {
			t.Fatalf("%s leaked out-of-prefix body: %s", name, raw)
		}
	}
}

func TestDelegationRestAuth_DraftReadExistenceOracle(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes: []string{"/sales", "/shared"},
		TTLSeconds:        3600,
	})
	headers := delegationAgentHeaders("agent:bot", issued.Token)

	beforeStatus, beforeBody := f.serve(t, http.MethodGet, "/api/v1/drafts?entity_id="+f.otherEntity, headers, nil)
	assertDelegationStatus(t, "missing out-of-prefix draft", beforeStatus, http.StatusNotFound, beforeBody)

	otherDraft := f.createDraft(t, f.otherEntity)
	afterStatus, afterBody := f.serve(t, http.MethodGet, "/api/v1/drafts?entity_id="+f.otherEntity, headers, nil)
	assertDelegationStatus(t, "existing out-of-prefix draft", afterStatus, http.StatusNotFound, afterBody)
	if !bytes.Equal(beforeBody, afterBody) {
		t.Fatalf("draft existence oracle: missing body=%s existing body=%s", beforeBody, afterBody)
	}
	status, raw := f.serve(t, http.MethodGet, "/api/v1/drafts/"+otherDraft.DraftID, headers, nil)
	assertDelegationStatus(t, "out-of-prefix draft by ID", status, http.StatusNotFound, raw)

	salesDraft := f.createDraft(t, f.salesEntity)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/drafts/"+salesDraft.DraftID, headers, nil)
	assertDelegationStatus(t, "readable sales draft", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPut, "/api/v1/drafts/"+salesDraft.DraftID, headers, map[string]any{
		"expected_rev": 1, "content_markdown": "# denied",
	})
	assertDelegationStatus(t, "readable sales draft write without write prefix", status, http.StatusForbidden, raw)
}

func TestDelegationRestAuth_WikiHydrationRespectsReadScopes(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/shared", "/finance")
	for _, space := range []string{"/shared", "/finance"} {
		grantTestPermission(t, f.testAPI, f.adminHdr, space, "user:alice", int(domain.PermRead|domain.PermWrite))
	}

	sharedObs := spaceTestObservation("obs-shared-visible", "/shared", "shared excerpt", adminPrincipal)
	sharedObs.Title = "Shared Observation Title"
	financeObs := spaceTestObservation("obs-finance-secret", "/finance", "finance excerpt", adminPrincipal)
	financeObs.Title = "Finance Secret Observation Title"
	v2ApplyMutation(t, f.testAPI, f.adminHdr, "/shared", "seed shared observation",
		domain.WriteMutation{Observations: []domain.Observation{sharedObs}}, http.StatusOK)
	v2ApplyMutation(t, f.testAPI, f.adminHdr, "/finance", "seed finance observation",
		domain.WriteMutation{Observations: []domain.Observation{financeObs}}, http.StatusOK)

	markdown := "## Citations\n[[obs:" + sharedObs.ID + "]]\n[[obs:" + financeObs.ID + "]]"
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/wiki/"+f.salesEntity, f.adminHdr, server.WikiPutReq{
		BaseVersion: 1, ContentMarkdown: markdown, Summary: "cite cross-space observations",
	}, http.StatusOK)

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales", "/shared"},
		TTLSeconds:        3600,
	})
	status, raw := f.serve(t, http.MethodGet, "/api/v1/wiki/"+f.salesEntity, pureDelegationHeaders(issued.Token), nil)
	assertDelegationStatus(t, "scoped wiki hydration", status, http.StatusOK, raw)
	resp := stage6Decode[server.WikiReadResp](t, raw)
	if _, ok := resp.Observations[sharedObs.ID]; !ok {
		t.Fatalf("in-scope shared observation not hydrated: %+v", resp.Observations)
	}
	if _, ok := resp.Observations[financeObs.ID]; ok {
		t.Fatalf("out-of-scope finance observation hydrated: %+v", resp.Observations)
	}
	if !resp.HasRedactedContent || !strings.Contains(resp.ContentMarkdown, "[[redacted_obs|") {
		t.Fatalf("out-of-scope observation primitive was not redacted: redacted=%v markdown=%s",
			resp.HasRedactedContent, resp.ContentMarkdown)
	}
	for _, secret := range []string{financeObs.ID, financeObs.Title, financeObs.Excerpt} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("scoped wiki hydration leaked %q: %s", secret, raw)
		}
	}
}

func TestDelegationRestAuth_CatalogFactIndexMovedEntityScope(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/finance", "/shared")
	for _, space := range []string{"/finance", "/shared"} {
		grantTestPermission(t, f.testAPI, f.adminHdr, space, "user:alice", int(domain.PermRead|domain.PermWrite))
	}

	const (
		movedID       = "person:moved-fact"
		holderID      = "event:arg-holder"
		independentID = "person:independent-fact"
	)
	v2ApplyMutation(t, f.testAPI, f.adminHdr, "/sales", "seed cross-entity locator",
		v2FactMutation("/sales", "obs-cross-locator", "claim-cross-locator", "took_part", domain.PolarityPositive, adminPrincipal,
			v2Person(movedID, "Moved Fact"),
			v2Arg{ID: holderID, Kind: "event", Surface: "Arg Holder"},
		), http.StatusOK)
	v2ApplyFact(t, f.testAPI, f.adminHdr, "/sales", "obs-independent", "claim-independent", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(independentID, "Independent Fact"))
	for id, visibility := range map[string]string{
		movedID: "PUBLIC", holderID: "PUBLIC", independentID: "PUBLIC",
	} {
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/entities/"+id+"/settings", f.adminHdr,
			map[string]any{"space_path": "/sales", "visibility": visibility, "auto_accept_links": true}, http.StatusOK)
	}
	v2Call(t, f.testAPI, http.MethodPost, "/api/v1/entities/move", f.adminHdr, map[string]any{
		"entity_id": movedID, "from_space_path": "/sales", "to_space_path": "/finance", "new_visibility": "PUBLIC",
	}, http.StatusOK)
	waitEventsOutboxDrained(t, f.testAPI)

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales", "/shared"},
		TTLSeconds:        3600,
	})
	status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(issued.Token), nil)
	assertDelegationStatus(t, "moved-entity fact-index catalog", status, http.StatusOK, raw)
	var resp struct {
		Catalog domain.CatalogState `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode moved-entity catalog: %v body=%s", err, raw)
	}
	if _, ok := resp.Catalog.EntityRegistry[movedID]; ok {
		t.Fatalf("moved entity remained in delegated entity registry: %+v", resp.Catalog.EntityRegistry[movedID])
	}
	if _, ok := resp.Catalog.EntityFactIndex[movedID]; ok {
		t.Fatalf("moved entity remained as fact-index key: %+v", resp.Catalog.EntityFactIndex[movedID])
	}
	holderLocators := resp.Catalog.EntityFactIndex[holderID]
	if len(holderLocators) == 0 {
		t.Fatalf("independent in-scope holder locator missing: %+v", resp.Catalog.EntityFactIndex)
	}
	for _, locator := range holderLocators {
		for _, argID := range locator.EntityArgIDs {
			if argID == movedID {
				t.Fatalf("moved entity remained in locator EntityArgIDs: %+v", locator)
			}
		}
	}
	if len(resp.Catalog.EntityFactIndex[independentID]) == 0 {
		t.Fatalf("independent in-scope locator missing: %+v", resp.Catalog.EntityFactIndex)
	}
	if strings.Contains(string(raw), movedID) {
		t.Fatalf("moved out-of-prefix entity leaked in catalog: %s", raw)
	}
}

func TestDelegationRestAuth_ScopedSearchMixedHits(t *testing.T) {
	t.Parallel()
	spy := &delegationSpySearchBackend{}
	f := newDelegationRESTFixtureWithSearch(t, spy)
	createTestSpaces(t, f.testAPI, f.adminHdr, "/sales/vault")
	setTestVaultFence(t, f.testAPI, f.adminHdr, "/sales/vault", true)

	issued := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:           "agent:bot",
		Scopes:            []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes: []string{"/sales"},
		TTLSeconds:        3600,
	})
	spy.hits = []search.SearchHit{
		{DocID: "doc-sales-allowed", SpacePath: "/sales", Kind: search.DocObservation, Title: "policy allowed", Snippet: "policy allowed"},
		{DocID: "doc-sales-vault", SpacePath: "/sales/vault", Kind: search.DocObservation, Title: "policy vault", Snippet: "policy vault"},
		{DocID: "doc-sales-other", SpacePath: "/sales-other", Kind: search.DocObservation, Title: "policy other", Snippet: "policy other"},
	}

	status, raw := f.serve(t, http.MethodGet, "/api/v1/search?space=/sales&q=policy", pureDelegationHeaders(issued.Token), nil)
	assertDelegationStatus(t, "scoped mixed search", status, http.StatusOK, raw)
	resp := stage6Decode[search.SearchResponse](t, raw)
	if len(resp.Hits) != 1 || resp.Hits[0].DocID != "doc-sales-allowed" {
		t.Fatalf("scoped search hits = %+v, want only doc-sales-allowed", resp.Hits)
	}
	query, queried := spy.lastQuery()
	if !queried {
		t.Fatal("search backend was not queried")
	}
	if query.SpacePrefix != "/sales" || query.Query != "policy" {
		t.Fatalf("search backend query = %+v", query)
	}
	if !slices.Contains(query.AllowedSpacePrefixes, "/sales") {
		t.Fatalf("search backend allowed prefixes = %v, want /sales", query.AllowedSpacePrefixes)
	}
	if !slices.Contains(query.DeniedVaultFencePrefixes, "/sales/vault") {
		t.Fatalf("search backend denied fences = %v, want /sales/vault", query.DeniedVaultFencePrefixes)
	}
}

func TestDelegationRestAuth_ChildAttenuationDepthAndCascade(t *testing.T) {
	t.Parallel()
	f := newDelegationRESTFixture(t)

	root := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeEventsPoll},
		ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	for _, tc := range []struct {
		name string
		req  server.DelegationCreateReq
	}{
		{
			name: "widened_scope",
			req: server.DelegationCreateReq{
				AgentID: "agent:bot",
				Scopes: []collab.DelegationScope{
					collab.DelegationScopeDraftRead,
					collab.DelegationScopeWikiPublish,
				},
				ReadSpacePrefixes:  []string{"/sales"},
				WriteSpacePrefixes: []string{"/sales"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
		{
			name: "widened_read",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes:  []string{"/hr"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
		{
			name: "widened_write",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				ReadSpacePrefixes:  []string{"/sales", "/sales-other"},
				WriteSpacePrefixes: []string{"/sales-other"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
		{
			name: "widened_expiry",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes:  []string{"/sales"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         7200,
			},
		},
		{
			name: "missing_parent",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ReadSpacePrefixes:  []string{"/sales"},
				ParentDelegationID: "dlg-missing",
				TTLSeconds:         1800,
			},
		},
		{
			name: "widened_write_not_covered_by_parent",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				ReadSpacePrefixes:  []string{"/sales"},
				WriteSpacePrefixes: []string{"/sales-other"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
		{
			name: "write_scope_empty_writes",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
				ReadSpacePrefixes:  []string{"/sales"},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
		{
			name: "read_scope_empty_reads",
			req: server.DelegationCreateReq{
				AgentID:            "agent:bot",
				Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
				ParentDelegationID: root.Credential.DelegationID,
				TTLSeconds:         1800,
			},
		},
	} {
		status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, tc.req)
		assertDelegationStatus(t, "child rejection "+tc.name, status, http.StatusBadRequest, raw)
	}

	draft := f.createDraft(t, f.salesEntity)
	draftParent := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:     "agent:bot",
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		DraftID:     draft.DraftID,
		SpacePrefix: "/sales",
		TTLSeconds:  3600,
	})
	status, raw := f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		DraftID:            draft.DraftID,
		ParentDelegationID: draftParent.Credential.DelegationID,
		TTLSeconds:         1800,
	})
	assertDelegationStatus(t, "draft-pinned read-class child with empty read intersection", status, http.StatusBadRequest, raw)

	for _, scope := range []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeEventsPoll} {
		narrowed := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:skeptic",
			Scopes:             []collab.DelegationScope{scope},
			ReadSpacePrefixes:  []string{"/sales/team"},
			ParentDelegationID: root.Credential.DelegationID,
			TTLSeconds:         1800,
		})
		if narrowed.Credential.Depth != 1 || len(narrowed.Credential.WriteSpacePrefixes) != 0 {
			t.Fatalf("narrowed read-only child %s = depth %d writes %v, want depth 1 and empty writes",
				scope, narrowed.Credential.Depth, narrowed.Credential.WriteSpacePrefixes)
		}
	}

	child := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		ParentDelegationID: root.Credential.DelegationID,
		TTLSeconds:         1800,
	})
	if child.Credential.ParentDelegationID != root.Credential.DelegationID || child.Credential.Depth != 1 {
		t.Fatalf("child lineage = parent %q depth %d, want parent %q depth 1",
			child.Credential.ParentDelegationID, child.Credential.Depth, root.Credential.DelegationID)
	}
	childHeaders := pureDelegationHeaders(child.Token)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", childHeaders, nil)
	assertDelegationStatus(t, "child catalog", status, http.StatusOK, raw)
	if !strings.Contains(string(raw), "/sales") || !strings.Contains(string(raw), f.salesEntity) {
		t.Fatalf("child catalog omitted /sales scope: %s", raw)
	}
	for _, leaked := range []string{"/sales-other", f.otherEntity, "/hr"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("child catalog leaked parent scope %q: %s", leaked, raw)
		}
	}
	childUpload := f.uploadBlob(t, childHeaders, "/sales", "child.txt", "child", []byte("child"))
	assertDelegationStatus(t, "child upload /sales", childUpload.Code, http.StatusCreated, childUpload.Body.Bytes())
	childOtherUpload := f.uploadBlob(t, childHeaders, "/sales-other", "child-other.txt", "child-other", []byte("denied"))
	assertDelegationStatus(t, "child upload /sales-other", childOtherUpload.Code, http.StatusForbidden, childOtherUpload.Body.Bytes())

	readOnlyChild := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:skeptic",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes:  []string{"/sales"},
		ParentDelegationID: root.Credential.DelegationID,
		TTLSeconds:         1800,
	})
	if readOnlyChild.Credential.Depth != 1 || len(readOnlyChild.Credential.WriteSpacePrefixes) != 0 {
		t.Fatalf("read-only child = depth %d write prefixes %v, want depth 1 and empty writes",
			readOnlyChild.Credential.Depth, readOnlyChild.Credential.WriteSpacePrefixes)
	}
	readOnlyChildHeaders := pureDelegationHeaders(readOnlyChild.Token)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", readOnlyChildHeaders, nil)
	assertDelegationStatus(t, "read-only child catalog", status, http.StatusOK, raw)
	readOnlyChildUpload := f.uploadBlob(t, readOnlyChildHeaders, "/sales", "ro-child.txt", "ro-child", []byte("denied"))
	assertDelegationStatus(t, "read-only child upload /sales", readOnlyChildUpload.Code, http.StatusForbidden, readOnlyChildUpload.Body.Bytes())

	previous := root
	for depth := 1; depth <= 8; depth++ {
		next := f.issueDelegation(t, server.DelegationCreateReq{
			AgentID:            "agent:bot",
			Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			ReadSpacePrefixes:  []string{"/sales"},
			WriteSpacePrefixes: []string{"/sales"},
			ParentDelegationID: previous.Credential.DelegationID,
			TTLSeconds:         3600,
		})
		if next.Credential.Depth != depth {
			t.Fatalf("chain depth %d credential depth = %d", depth, next.Credential.Depth)
		}
		previous = next
	}
	depthEight := previous
	depthEightHeaders := pureDelegationHeaders(depthEight.Token)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", depthEightHeaders, nil)
	assertDelegationStatus(t, "depth 8 catalog", status, http.StatusOK, raw)
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		ParentDelegationID: depthEight.Credential.DelegationID,
		TTLSeconds:         3600,
	})
	assertDelegationStatus(t, "depth 9 rejection", status, http.StatusBadRequest, raw)

	siblingRoot := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		TTLSeconds:         3600,
	})
	siblingChild := f.issueDelegation(t, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		ReadSpacePrefixes:  []string{"/sales"},
		WriteSpacePrefixes: []string{"/sales"},
		ParentDelegationID: siblingRoot.Credential.DelegationID,
		TTLSeconds:         1800,
	})
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(siblingChild.Token), nil)
	assertDelegationStatus(t, "sibling child before cascade", status, http.StatusOK, raw)

	revokedRaw := v2Call(t, f.testAPI, http.MethodDelete,
		"/api/v1/auth/delegations/"+root.Credential.DelegationID, f.aliceHdr, nil, http.StatusOK)
	revoked := stage6Decode[collab.DelegationCredential](t, revokedRaw)
	if revoked.RevokedAt == nil {
		t.Fatalf("revoked root missing revoked_at: %+v", revoked)
	}
	for name, token := range map[string]string{
		"root":        root.Token,
		"child":       child.Token,
		"depth_eight": depthEight.Token,
	} {
		status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(token), nil)
		assertDelegationStatus(t, "cascaded revocation "+name, status, http.StatusUnauthorized, raw)
	}
	for name, token := range map[string]string{
		"sibling_root":  siblingRoot.Token,
		"sibling_child": siblingChild.Token,
	} {
		status, raw := f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(token), nil)
		assertDelegationStatus(t, "sibling survives cascade "+name, status, http.StatusOK, raw)
	}
	status, raw = f.serve(t, http.MethodPost, "/api/v1/auth/delegations", f.aliceHdr, server.DelegationCreateReq{
		AgentID:            "agent:bot",
		Scopes:             []collab.DelegationScope{collab.DelegationScopeDraftRead},
		ReadSpacePrefixes:  []string{"/sales"},
		ParentDelegationID: root.Credential.DelegationID,
		TTLSeconds:         600,
	})
	assertDelegationStatus(t, "child under revoked root", status, http.StatusBadRequest, raw)

	listRaw := v2Call(t, f.testAPI, http.MethodGet, "/api/v1/auth/delegations", f.aliceHdr, nil, http.StatusOK)
	listed := stage6Decode[server.DelegationsResp](t, listRaw)
	byID := make(map[string]collab.DelegationCredential, len(listed.Delegations))
	for _, cred := range listed.Delegations {
		byID[cred.DelegationID] = cred
	}
	for name, id := range map[string]string{
		"root":        root.Credential.DelegationID,
		"child":       child.Credential.DelegationID,
		"depth_eight": depthEight.Credential.DelegationID,
	} {
		cred, ok := byID[id]
		if !ok || cred.RevokedAt == nil {
			t.Fatalf("listed cascaded %s = %+v, want revoked_at set", name, cred)
		}
	}

	v2Call(t, f.testAPI, http.MethodDelete, "/api/v1/auth/delegations/"+siblingRoot.Credential.DelegationID,
		f.aliceHdr, nil, http.StatusOK)
	status, raw = f.serve(t, http.MethodGet, "/api/v1/catalog", pureDelegationHeaders(siblingChild.Token), nil)
	assertDelegationStatus(t, "sibling child after parent revoke", status, http.StatusUnauthorized, raw)
}
