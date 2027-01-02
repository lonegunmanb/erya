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
	"path/filepath"
	"reflect"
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

type delegationRESTFixture struct {
	*testAPI
	srv         *server.Server
	store       collab.Store
	delegations collab.DelegationStore
	blobs       blob.BlobStore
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

func newDelegationRESTFixture(t *testing.T) *delegationRESTFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "delegation_rest.db")
	store, err := collab.OpenSQLiteStore(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobStore, err := blob.OpenStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("blob.OpenStore: %v", err)
	}
	f := &delegationRESTFixture{
		store:       store,
		delegations: store.(collab.DelegationStore),
		blobs:       blobStore,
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
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		CollabStore:     store,
		OverlayStore:    overlayStoreFrom(store),
		DelegationStore: f.delegations,
		BlobStore:       blobStore,
		SearchBackend:   emptyDelegationSearchBackend{},
		Now: func() time.Time {
			f.clockMu.Lock()
			defer f.clockMu.Unlock()
			return f.clockNow
		},
	})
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
		{"auth_delegations", http.MethodPost, "/api/v1/auth/delegations", map[string]any{}},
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
