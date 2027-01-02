//go:build integration

package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/dbmigrate"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

func stage10FixedNow() time.Time {
	return time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
}

func stage10AssertNoSQLiteFiles(t *testing.T, stateDir string) {
	t.Helper()
	var found []string
	err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		name := strings.ToLower(entry.Name())
		if strings.HasSuffix(name, ".sqlite") || strings.HasSuffix(name, ".sqlite3") || strings.HasSuffix(name, ".db") {
			found = append(found, path)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("walk state dir %s: %v", stateDir, err)
	}
	if len(found) != 0 {
		t.Fatalf("PostgreSQL state dir contains SQLite application data files: %v", found)
	}
}

type stage10PostgresStack struct {
	blobStore     blob.BlobStore
	collabStore   collab.Store
	searchBackend *search.PostgresBackend
	srv           *server.Server
	api           *testAPI
	closed        bool
}

func stage10OpenPostgresStack(
	t *testing.T,
	cluster *actorhost.MemCluster,
	schemaDSN, stateDir string,
) *stage10PostgresStack {
	t.Helper()
	ctx := context.Background()
	blobStore, err := blob.OpenStoreWithOptions(ctx, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN,
	})
	if err != nil {
		t.Fatalf("open postgres blob store: %v", err)
	}
	collabStore, err := collab.OpenPostgresStore(ctx, schemaDSN)
	if err != nil {
		_ = blobStore.Close()
		t.Fatalf("open postgres collab store: %v", err)
	}
	searchBackend, err := search.OpenPostgresProjection(ctx, schemaDSN)
	if err != nil {
		_ = collabStore.Close()
		_ = blobStore.Close()
		t.Fatalf("open postgres search projection: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		BlobStore:     blobStore,
		CollabStore:   collabStore,
		OverlayStore:  overlayStoreFrom(collabStore),
		SearchBackend: searchBackend,
		StateDir:      stateDir,
		Now:           stage10FixedNow,
	})
	if err != nil {
		_ = searchBackend.Close()
		_ = collabStore.Close()
		_ = blobStore.Close()
		t.Fatalf("new server over postgres stores: %v", err)
	}
	return &stage10PostgresStack{
		blobStore:     blobStore,
		collabStore:   collabStore,
		searchBackend: searchBackend,
		srv:           srv,
		api:           &testAPI{handler: srv.Handler(), cluster: cluster},
	}
}

func (s *stage10PostgresStack) Close(t *testing.T) {
	t.Helper()
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.srv != nil {
		s.srv.Close()
	}
	if s.searchBackend != nil {
		if err := s.searchBackend.Close(); err != nil {
			t.Errorf("close postgres search projection: %v", err)
		}
	}
	if s.collabStore != nil {
		if err := s.collabStore.Close(); err != nil {
			t.Errorf("close postgres collab store: %v", err)
		}
	}
	if s.blobStore != nil {
		if err := s.blobStore.Close(); err != nil {
			t.Errorf("close postgres blob store: %v", err)
		}
	}
}

type stage10ParityRuntime struct {
	api   *testAPI
	store collab.Store
	close func()
}

func stage10OpenSQLiteParityRuntime(t *testing.T) *stage10ParityRuntime {
	t.Helper()
	ctx := context.Background()
	stateDir := t.TempDir()
	blobStore, err := blob.OpenStoreWithOptions(ctx, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendSQLite,
	})
	if err != nil {
		t.Fatalf("open sqlite blob store: %v", err)
	}
	collabStore, err := collab.OpenSQLiteStore(ctx, filepath.Join(stateDir, "collab.sqlite"))
	if err != nil {
		_ = blobStore.Close()
		t.Fatalf("open sqlite collab store: %v", err)
	}
	searchBackend, err := search.OpenSQLiteFTS5(ctx, filepath.Join(stateDir, "search.sqlite"))
	if err != nil {
		_ = collabStore.Close()
		_ = blobStore.Close()
		t.Fatalf("open sqlite search projection: %v", err)
	}
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		_ = searchBackend.Close()
		_ = collabStore.Close()
		_ = blobStore.Close()
		t.Fatalf("new sqlite mem cluster: %v", err)
	}
	srv, err := server.NewServer(cluster.Invoker(), server.Options{
		BlobStore:     blobStore,
		CollabStore:   collabStore,
		OverlayStore:  overlayStoreFrom(collabStore),
		SearchBackend: searchBackend,
		StateDir:      stateDir,
		Now:           stage10FixedNow,
	})
	if err != nil {
		_ = cluster.Close()
		_ = searchBackend.Close()
		_ = collabStore.Close()
		_ = blobStore.Close()
		t.Fatalf("new server over sqlite stores: %v", err)
	}
	closed := false
	closeAll := func() {
		if closed {
			return
		}
		closed = true
		srv.Close()
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Errorf("WaitOutboxDrained: %v", err)
		}
		if err := cluster.Close(); err != nil {
			t.Errorf("Close mem cluster: %v", err)
		}
		_ = searchBackend.Close()
		_ = collabStore.Close()
		_ = blobStore.Close()
	}
	t.Cleanup(closeAll)
	return &stage10ParityRuntime{
		api:   &testAPI{handler: srv.Handler(), cluster: cluster},
		store: collabStore,
		close: closeAll,
	}
}

func stage10OpenPostgresParityRuntime(t *testing.T) *stage10ParityRuntime {
	t.Helper()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("new postgres mem cluster: %v", err)
	}
	stack := stage10OpenPostgresStack(t, cluster, schemaDSN, t.TempDir())
	closed := false
	closeAll := func() {
		if closed {
			return
		}
		closed = true
		stack.Close(t)
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Errorf("WaitOutboxDrained: %v", err)
		}
		if err := cluster.Close(); err != nil {
			t.Errorf("Close mem cluster: %v", err)
		}
	}
	t.Cleanup(closeAll)
	return &stage10ParityRuntime{
		api:   stack.api,
		store: stack.collabStore,
		close: closeAll,
	}
}

type stage10ParitySnapshot struct {
	WikiVersions                   []uint64
	WikiFinalContent               string
	DraftCreateRev                 uint64
	DraftConcurrentRev             uint64
	DraftConcurrentContent         string
	DraftConcurrentReplays         int
	DraftStaleStoreErr             bool
	DraftStaleHTTPStatus           int
	DraftStaleHTTPCode             string
	DelegationIssueStatus          int
	DelegationCatalogAllowedStatus int
	DelegationRevokeStatus         int
	DelegationRevokedStatus        int
	DelegationRevokedCode          string
	Overlay                        stage10OverlayParityState
}

type stage10OverlayParityState struct {
	Created201         int
	Replayed200        int
	SharedWinner       bool
	StoreConflict      bool
	HTTPConflictStatus int
	HTTPConflictCode   string
	CommitStatus       int
	StaleStatus        int
	StaleCode          string
	Status             string
	CurrentRev         uint64
	RevisionCount      int
	MaterializedCount  int
	MaterializedEntity int
}

func stage10RunCE36Workflow(t *testing.T, rt *stage10ParityRuntime) stage10ParitySnapshot {
	t.Helper()
	api := rt.api
	admin := adminHeaders()
	ctx := context.Background()
	const entity = "person:stage10-parity"

	stage6Setup(t, api, "/sales", "/hr")
	stage6Flag(t, api, "/sales", "stage10-parity", entity, domain.PolarityPositive)
	stage6Public(t, api, "/sales", entity)

	wikiPath := "/api/v1/wiki/" + url.PathEscape(entity)
	var snapshot stage10ParitySnapshot
	for i, markdown := range []string{"# Stage 10 v1", "# Stage 10 v2"} {
		raw := v2Call(t, api, http.MethodPut, wikiPath, admin, server.WikiPutReq{
			BaseVersion:     uint64(i),
			ContentMarkdown: markdown,
			Summary:         fmt.Sprintf("v%d", i+1),
		}, http.StatusOK)
		resp := stage6Decode[server.WikiPutResp](t, raw)
		if resp.Document == nil {
			t.Fatalf("wiki put v%d returned no document: %s", i+1, raw)
		}
		snapshot.WikiVersions = append(snapshot.WikiVersions, resp.Document.Version)
	}
	wikiRead := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet, wikiPath, admin, nil, http.StatusOK))
	snapshot.WikiFinalContent = wikiRead.ContentMarkdown

	draft := stage6Decode[collab.UserDraft](t, v2Call(t, api, http.MethodPut,
		"/api/v1/drafts?entity_id="+url.QueryEscape(entity), admin,
		draftPutWithRev(0, "# Stage 10 draft", "draft v1"), http.StatusOK))
	snapshot.DraftCreateRev = draft.DraftRev

	dc, ok := rt.store.(collab.DraftCollabStore)
	if !ok {
		t.Fatalf("collab store %T does not implement DraftCollabStore", rt.store)
	}
	changes := []collab.SpanChange{{From: 0, To: 0, Insert: "PRE-"}}
	start := make(chan struct{})
	results := make([]collab.DraftMutationResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = dc.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
				DraftID:         draft.DraftID,
				ExpectedRev:     1,
				Changes:         changes,
				OperationID:     "stage10-delta-concurrent",
				Summary:         "concurrent delta",
				EditorPrincipal: "user:admin",
				Now:             stage10FixedNow(),
			})
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("concurrent SubmitDraftDelta[%d]: %v", i, errs[i])
		}
		if results[i].Draft.DraftRev != 2 {
			t.Fatalf("concurrent SubmitDraftDelta[%d] rev = %d, want 2", i, results[i].Draft.DraftRev)
		}
		if results[i].Draft.ContentMarkdown != results[0].Draft.ContentMarkdown {
			t.Fatalf("concurrent SubmitDraftDelta content mismatch: %q vs %q", results[i].Draft.ContentMarkdown, results[0].Draft.ContentMarkdown)
		}
		if results[i].IdempotentReplay {
			snapshot.DraftConcurrentReplays++
		}
	}
	snapshot.DraftConcurrentRev = results[0].Draft.DraftRev
	snapshot.DraftConcurrentContent = results[0].Draft.ContentMarkdown
	if snapshot.DraftConcurrentReplays != 1 {
		t.Fatalf("concurrent SubmitDraftDelta replays = %d, want exactly 1", snapshot.DraftConcurrentReplays)
	}

	_, staleStoreErr := dc.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:         draft.DraftID,
		ExpectedRev:     1,
		Changes:         changes,
		OperationID:     "stage10-delta-stale-store",
		Summary:         "stale store delta",
		EditorPrincipal: "user:admin",
		Now:             stage10FixedNow(),
	})
	snapshot.DraftStaleStoreErr = errors.Is(staleStoreErr, collab.ErrStaleDraftRevision)
	if !snapshot.DraftStaleStoreErr {
		t.Fatalf("stale SubmitDraftDelta err = %v, want ErrStaleDraftRevision", staleStoreErr)
	}
	staleHTTPStatus, staleHTTPRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/drafts/"+url.PathEscape(draft.DraftID)+"/deltas", admin,
		server.DraftDeltaSubmitReq{
			ExpectedRev: 1,
			Changes:     changes,
			OperationID: "stage10-delta-stale-http",
			Summary:     "stale http delta",
		})
	assertAPIError(t, staleHTTPStatus, http.StatusConflict, "STALE_DRAFT_REVISION", staleHTTPRaw)
	snapshot.DraftStaleHTTPStatus = staleHTTPStatus
	snapshot.DraftStaleHTTPCode = "STALE_DRAFT_REVISION"

	issuedRaw := v2Call(t, api, http.MethodPost, "/api/v1/auth/delegations", admin,
		server.DelegationCreateReq{
			AgentID:     "agent:stage10",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead},
			SpacePrefix: "/sales",
			TTLSeconds:  3600,
		}, http.StatusCreated)
	snapshot.DelegationIssueStatus = http.StatusCreated
	issued := stage6Decode[collab.IssuedDelegation](t, issuedRaw)
	agentHdr := map[string]string{server.HeaderDelegationToken: issued.Token}
	allowedStatus, allowedRaw := stage6Record(t, api.handler, http.MethodGet, "/api/v1/catalog", agentHdr, nil)
	if allowedStatus != http.StatusOK {
		t.Fatalf("delegated catalog before revoke = %d %s, want 200", allowedStatus, allowedRaw)
	}
	snapshot.DelegationCatalogAllowedStatus = allowedStatus
	revokeStatus, revokeRaw := stage6Record(t, api.handler, http.MethodDelete,
		"/api/v1/auth/delegations/"+url.PathEscape(issued.Credential.DelegationID), admin, nil)
	if revokeStatus != http.StatusOK {
		t.Fatalf("revoke delegation = %d %s, want 200", revokeStatus, revokeRaw)
	}
	snapshot.DelegationRevokeStatus = revokeStatus
	revokedStatus, revokedRaw := stage6Record(t, api.handler, http.MethodGet, "/api/v1/catalog", agentHdr, nil)
	assertAPIError(t, revokedStatus, http.StatusUnauthorized, "UNAUTHORIZED", revokedRaw)
	snapshot.DelegationRevokedStatus = revokedStatus
	snapshot.DelegationRevokedCode = "UNAUTHORIZED"

	snapshot.Overlay = stage10RunCE36Overlay(t, rt)

	return snapshot
}

func stage10RunCE36Overlay(
	t *testing.T,
	rt *stage10ParityRuntime,
) stage10OverlayParityState {
	t.Helper()
	api := rt.api
	admin := adminHeaders()
	ctx := context.Background()
	var state stage10OverlayParityState
	overlayStore := overlayStoreFrom(rt.store)
	if overlayStore == nil {
		t.Fatalf("collab store %T does not expose OverlayStore", rt.store)
	}

	const key = "stage10:parity:overlay"
	body := map[string]any{
		"space_path":           "/sales",
		"title":                "Imported source",
		"description_markdown": "Original **source**",
		"idempotency_key":      key,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal overlay body: %v", err)
	}
	const workers = 6
	type result struct {
		status int
		body   []byte
	}
	results := make(chan result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, overlayAPIPath, bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			for k, v := range admin {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			api.handler.ServeHTTP(rec, req)
			results <- result{status: rec.Code, body: rec.Body.Bytes()}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	winnerID := ""
	for res := range results {
		switch res.status {
		case http.StatusCreated:
			state.Created201++
		case http.StatusOK:
			state.Replayed200++
		default:
			t.Fatalf("concurrent keyed overlay create status = %d body=%s", res.status, res.body)
		}
		detail := stage6Decode[server.OverlayDetail](t, res.body)
		if detail.OverlayID == "" {
			t.Fatalf("keyed overlay create returned empty overlay_id: %s", res.body)
		}
		if winnerID == "" {
			winnerID = detail.OverlayID
		} else if detail.OverlayID != winnerID {
			t.Fatalf("idempotent overlay create returned divergent IDs: %q vs %q", detail.OverlayID, winnerID)
		}
	}
	state.SharedWinner = winnerID != ""
	if state.Created201 != 1 || state.Replayed200 != workers-1 {
		t.Fatalf("concurrent keyed overlay create = %d created / %d replayed, want 1 / %d", state.Created201, state.Replayed200, workers-1)
	}

	existing, err := overlayStore.GetOverlay(ctx, winnerID)
	if err != nil {
		t.Fatalf("GetOverlay(%s): %v", winnerID, err)
	}
	conflictMeta := existing
	conflictMeta.OverlayID = "ov_0123456789ac"
	conflictMeta.Title = "Different title"
	if _, _, err := overlayStore.CreateOverlay(ctx, conflictMeta); !errors.Is(err, collab.ErrIdempotencyConflict) {
		t.Fatalf("mismatched keyed CreateOverlay err = %v, want ErrIdempotencyConflict", err)
	}
	state.StoreConflict = true

	httpConflictBody := map[string]any{
		"space_path":           "/sales",
		"title":                "HTTP different title",
		"description_markdown": "Original **source**",
		"idempotency_key":      key,
	}
	httpConflictStatus, conflictRaw := stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, admin, httpConflictBody)
	state.HTTPConflictStatus = httpConflictStatus
	assertOverlayError(t, state.HTTPConflictStatus, conflictRaw, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
	state.HTTPConflictCode = "IDEMPOTENCY_CONFLICT"

	batchPath := overlayAPIPath + "/" + url.PathEscape(winnerID) + "/items:batch"
	batchItem := domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
		EntityID:       "entity:stage10-batch",
		OwnerSpacePath: "/sales",
		ObjectKind:     domain.ObjectKindEntity,
	}}
	commitStatus, commitRaw := stage6Record(t, api.handler, http.MethodPost, batchPath, admin,
		overlayItemBatch([]domain.OverlayItem{batchItem}, false, 0))
	state.CommitStatus = commitStatus
	if state.CommitStatus != http.StatusCreated && state.CommitStatus != http.StatusOK {
		t.Fatalf("overlay batch commit = %d %s, want 200/201", state.CommitStatus, commitRaw)
	}
	staleItem := domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
		EntityID:       "entity:stage10-stale",
		OwnerSpacePath: "/sales",
		ObjectKind:     domain.ObjectKindEntity,
	}}
	staleStatus, staleRaw := stage6Record(t, api.handler, http.MethodPost, batchPath, admin,
		overlayItemBatch([]domain.OverlayItem{staleItem}, false, 0))
	state.StaleStatus = staleStatus
	assertOverlayError(t, state.StaleStatus, staleRaw, http.StatusConflict, "STALE_OVERLAY_REVISION")
	state.StaleCode = "STALE_OVERLAY_REVISION"

	meta, err := overlayStore.GetOverlay(ctx, winnerID)
	if err != nil {
		t.Fatalf("GetOverlay after commit: %v", err)
	}
	state.Status = string(meta.Status)
	state.CurrentRev = meta.CurrentRev
	revisions, err := overlayStore.ListOverlayRevisions(ctx, winnerID)
	if err != nil {
		t.Fatalf("ListOverlayRevisions: %v", err)
	}
	state.RevisionCount = len(revisions)
	items, err := overlayStore.LoadOverlayMaterializedItems(ctx, winnerID, 1, false)
	if err != nil {
		t.Fatalf("LoadOverlayMaterializedItems: %v", err)
	}
	state.MaterializedCount = len(items)
	for _, item := range items {
		if item.Kind == domain.ItemEntityReg && item.EntityReg != nil && item.EntityReg.EntityID == "entity:stage10-batch" {
			state.MaterializedEntity++
		}
	}
	if state.CurrentRev != 1 || state.RevisionCount != 1 || state.MaterializedEntity != 1 {
		t.Fatalf("overlay state = rev %d revisions %d materialized %d entity %d",
			state.CurrentRev, state.RevisionCount, state.MaterializedCount, state.MaterializedEntity)
	}
	return state
}

func TestStage10CE36_SQLiteVsPostgresContractParity(t *testing.T) {
	sqliteRuntime := stage10OpenSQLiteParityRuntime(t)
	sqliteSnapshot := stage10RunCE36Workflow(t, sqliteRuntime)
	sqliteRuntime.close()

	postgresRuntime := stage10OpenPostgresParityRuntime(t)
	postgresSnapshot := stage10RunCE36Workflow(t, postgresRuntime)
	postgresRuntime.close()

	if !reflect.DeepEqual(sqliteSnapshot, postgresSnapshot) {
		t.Fatalf("SQLite vs PostgreSQL contract parity mismatch:\nsqlite   = %+v\npostgres = %+v", sqliteSnapshot, postgresSnapshot)
	}
}

func stage10ParitySearchCorpus() []search.SearchDocument {
	return []search.SearchDocument{
		{
			DocID: "doc_cn_finance", SpacePath: "/internal", Kind: search.DocObservation,
			EntityID: "ent_finance", Title: "星海科技财报重述",
			Body: "星海科技财报重述 显示营收下调", RevID: 11, UpdatedCursor: 1,
		},
		{
			DocID: "doc_en_run", SpacePath: "/internal", Kind: search.DocEntity,
			EntityID: "ent_run", Title: "running", Body: "the team run a review",
			RevID: 12, UpdatedCursor: 2,
		},
		{
			DocID: "doc_en_studies", SpacePath: "/internal/hr", Kind: search.DocObservation,
			Title: "studies", Body: "case studies on salary_policy", RevID: 13, UpdatedCursor: 3,
		},
		{
			DocID: "doc_hr_secret", SpacePath: "/internal/hr/secret", Kind: search.DocObservation,
			Title: "secret", Body: "salary_policy confidential", RevID: 14, UpdatedCursor: 4,
		},
		{
			DocID: "doc_hr_public_jobs", SpacePath: "/internal/hr/public_jobs", Kind: search.DocObservation,
			Title: "jobs", Body: "salary_policy public", RevID: 15, UpdatedCursor: 5,
		},
		{
			DocID: "doc_internal_other", SpacePath: "/internal/other", Kind: search.DocObservation,
			Title: "handbook", Body: "salary_policy overview", RevID: 16, UpdatedCursor: 6,
		},
		{
			DocID: "doc_symbol", SpacePath: "/legal", Kind: search.DocRevision,
			Title: "Form 10-K/A", Body: "annual filing Form 10-K/A 100% marker",
			RevID: 17, UpdatedCursor: 7,
		},
		{
			DocID: "doc_sales", SpacePath: "/sales", Kind: search.DocEntity,
			Title: "Sales policy", Body: `a:b "unclosed alpha beta 黑色手提箱 sales policy`,
			RevID: 18, UpdatedCursor: 8,
		},
		{
			DocID: "doc_sales_archive", SpacePath: "/sales_archive", Kind: search.DocEntity,
			Title: "Archive policy", Body: "sales policy archive copy", RevID: 19, UpdatedCursor: 9,
		},
		{
			DocID: "doc_sales_private", SpacePath: "/sales/private", Kind: search.DocEntity,
			Title: "Private policy", Body: "sales policy confidential", RevID: 20, UpdatedCursor: 10,
		},
		{
			DocID: "doc_underscore", SpacePath: "/legal", Kind: search.DocEntity,
			EntityID: "ent_waiver", Title: "custody_waiver",
			Body: "signed custody_waiver form obs_w1", RevID: 21, UpdatedCursor: 11,
		},
		{
			DocID: "doc_cjk_space", SpacePath: "/knowledge", Kind: search.DocObservation,
			Title: "现场记录", Body: "晚上八点 黑色手提箱", RevID: 22, UpdatedCursor: 12,
		},
	}
}

func stage10AdversarialPrefixCorpus() []search.SearchDocument {
	return []search.SearchDocument{
		{DocID: "doc_sales", SpacePath: "/sales", Kind: search.DocEntity, Title: "Sales policy", Body: "sales policy", UpdatedCursor: 1},
		{DocID: "doc_sales_archive", SpacePath: "/sales_archive", Kind: search.DocEntity, Title: "Archive policy", Body: "sales policy", UpdatedCursor: 2},
		{DocID: "doc_sales_private", SpacePath: "/sales/private", Kind: search.DocEntity, Title: "Private policy", Body: "sales policy", UpdatedCursor: 3},
		{DocID: "doc_internal", SpacePath: "/internal", Kind: search.DocEntity, Title: "Internal policy", Body: "salary_policy", UpdatedCursor: 4},
		{DocID: "doc_internal_other", SpacePath: "/internal/other", Kind: search.DocEntity, Title: "Other policy", Body: "salary_policy", UpdatedCursor: 5},
		{DocID: "doc_hr", SpacePath: "/internal/hr", Kind: search.DocEntity, Title: "HR policy", Body: "salary_policy", UpdatedCursor: 6},
		{DocID: "doc_hr_secret", SpacePath: "/internal/hr/secret", Kind: search.DocEntity, Title: "Secret policy", Body: "salary_policy", UpdatedCursor: 7},
		{DocID: "doc_hr_public_jobs", SpacePath: "/internal/hr/public_jobs", Kind: search.DocEntity, Title: "Jobs policy", Body: "salary_policy", UpdatedCursor: 8},
	}
}

func stage10HitIDs(hits []search.SearchHit) []string {
	ids := make([]string, len(hits))
	for i, hit := range hits {
		ids[i] = hit.DocID
	}
	return ids
}

func stage10NormalizedHits(hits []search.SearchHit) []search.SearchHit {
	normalized := make([]search.SearchHit, len(hits))
	copy(normalized, hits)
	for i := range normalized {
		normalized[i].Score = 0
	}
	return normalized
}

func stage10AssertSearchOrdering(t *testing.T, label string, hits []search.SearchHit) {
	t.Helper()
	for i := 1; i < len(hits); i++ {
		prev, cur := hits[i-1], hits[i]
		if prev.Score < cur.Score || (prev.Score == cur.Score && prev.DocID > cur.DocID) {
			t.Fatalf("%s hits violate ORDER BY score DESC, doc_id ASC at index %d: %+v then %+v", label, i, prev, cur)
		}
	}
}

type stage10SearchParityCase struct {
	name      string
	query     search.SearchQuery
	wantOrder []string
}

func stage10OpenSearchParityBackends(t *testing.T) (*search.SQLiteFTS5Backend, *search.PostgresBackend) {
	t.Helper()
	ctx := context.Background()
	sqliteBackend, err := search.OpenSQLiteFTS5(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open sqlite search projection: %v", err)
	}
	t.Cleanup(func() { _ = sqliteBackend.Close() })
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	postgresBackend, err := search.OpenPostgresProjection(ctx, schemaDSN)
	if err != nil {
		t.Fatalf("open postgres search projection: %v", err)
	}
	t.Cleanup(func() { _ = postgresBackend.Close() })
	return sqliteBackend, postgresBackend
}

func stage10RunSearchParityCases(
	t *testing.T,
	sqliteBackend *search.SQLiteFTS5Backend,
	postgresBackend *search.PostgresBackend,
	docs []search.SearchDocument,
	cases []stage10SearchParityCase,
) {
	t.Helper()
	ctx := context.Background()
	if err := sqliteBackend.UpsertDocuments(ctx, docs); err != nil {
		t.Fatalf("sqlite UpsertDocuments: %v", err)
	}
	if err := postgresBackend.UpsertDocuments(ctx, docs); err != nil {
		t.Fatalf("postgres UpsertDocuments: %v", err)
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sqliteResp, err := sqliteBackend.Query(ctx, tc.query)
			if err != nil {
				t.Fatalf("sqlite Query: %v", err)
			}
			postgresResp, err := postgresBackend.Query(ctx, tc.query)
			if err != nil {
				t.Fatalf("postgres Query: %v", err)
			}
			if sqliteResp.Hits == nil || postgresResp.Hits == nil {
				t.Fatalf("hits must be non-nil: sqlite=%#v postgres=%#v", sqliteResp.Hits, postgresResp.Hits)
			}
			stage10AssertSearchOrdering(t, "sqlite", sqliteResp.Hits)
			stage10AssertSearchOrdering(t, "postgres", postgresResp.Hits)
			if !slices.Equal(stage10HitIDs(sqliteResp.Hits), stage10HitIDs(postgresResp.Hits)) {
				t.Fatalf("ordered DocID mismatch: sqlite=%v postgres=%v",
					stage10HitIDs(sqliteResp.Hits), stage10HitIDs(postgresResp.Hits))
			}
			if !reflect.DeepEqual(stage10NormalizedHits(sqliteResp.Hits), stage10NormalizedHits(postgresResp.Hits)) {
				t.Fatalf("hit metadata mismatch ignoring score:\nsqlite   = %+v\npostgres = %+v",
					stage10NormalizedHits(sqliteResp.Hits), stage10NormalizedHits(postgresResp.Hits))
			}
			if !slices.Equal(stage10HitIDs(sqliteResp.Hits), tc.wantOrder) {
				t.Fatalf("hits = %v, want %v", stage10HitIDs(sqliteResp.Hits), tc.wantOrder)
			}
			for _, hit := range postgresResp.Hits {
				if !domain.MatchSearchScope(hit.SpacePath, tc.query.AllowedSpacePrefixes, tc.query.DeniedVaultFencePrefixes) {
					t.Fatalf("postgres hit %q in space %q escapes allowed/denied scope (allowed=%v denied=%v)",
						hit.DocID, hit.SpacePath, tc.query.AllowedSpacePrefixes, tc.query.DeniedVaultFencePrefixes)
				}
			}
		})
	}
}

func TestStage10CE37_PostgresSearchParityAndACLTrimming(t *testing.T) {
	t.Run("bilingual_stem_and_fail_closed_parity", func(t *testing.T) {
		sqliteBackend, postgresBackend := stage10OpenSearchParityBackends(t)
		stage10RunSearchParityCases(t, sqliteBackend, postgresBackend, stage10ParitySearchCorpus(), []stage10SearchParityCase{
			{
				name:      "empty_allowed_prefixes_fail_closed",
				query:     search.SearchQuery{Query: "policy", AllowedSpacePrefixes: []string{}},
				wantOrder: []string{},
			},
			{
				name: "cjk_title_parity",
				query: search.SearchQuery{
					Query: "星海科技财报重述", AllowedSpacePrefixes: []string{"/internal"},
				},
				wantOrder: []string{"doc_cn_finance"},
			},
			{
				name: "cjk_fallback_parity",
				query: search.SearchQuery{
					Query: "黑色手提箱", AllowedSpacePrefixes: []string{"/"},
				},
				wantOrder: []string{"doc_cjk_space", "doc_sales"},
			},
			{
				name: "english_gerund_stem_parity",
				query: search.SearchQuery{
					Query: "running", AllowedSpacePrefixes: []string{"/internal"},
				},
				wantOrder: []string{"doc_en_run"},
			},
			{
				name: "english_plural_stem_parity",
				query: search.SearchQuery{
					Query: "study", AllowedSpacePrefixes: []string{"/internal/hr"},
				},
				wantOrder: []string{"doc_en_studies"},
			},
		})
	})

	t.Run("prefix_isolation_and_vault_fence_parity", func(t *testing.T) {
		sqliteBackend, postgresBackend := stage10OpenSearchParityBackends(t)
		stage10RunSearchParityCases(t, sqliteBackend, postgresBackend, stage10AdversarialPrefixCorpus(), []stage10SearchParityCase{
			{
				name: "allowed_prefix_does_not_match_sibling_prefix",
				query: search.SearchQuery{
					Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
				},
				wantOrder: []string{"doc_sales", "doc_sales_private"},
			},
			{
				name: "allowed_sibling_prefix_is_distinct",
				query: search.SearchQuery{
					Query: "policy", AllowedSpacePrefixes: []string{"/sales_archive"},
				},
				wantOrder: []string{"doc_sales_archive"},
			},
			{
				name: "denied_child_fence",
				query: search.SearchQuery{
					Query: "policy", AllowedSpacePrefixes: []string{"/sales"},
					DeniedVaultFencePrefixes: []string{"/sales/private"},
				},
				wantOrder: []string{"doc_sales"},
			},
			{
				name: "vault_fence_with_regranted_child",
				query: search.SearchQuery{
					Query:                    "salary_policy",
					AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
					DeniedVaultFencePrefixes: []string{"/internal/hr"},
				},
				wantOrder: []string{"doc_hr_public_jobs", "doc_internal", "doc_internal_other"},
			},
			{
				name: "vault_fence_without_regrant_blocks_child",
				query: search.SearchQuery{
					Query:                    "salary_policy",
					AllowedSpacePrefixes:     []string{"/internal"},
					DeniedVaultFencePrefixes: []string{"/internal/hr"},
				},
				wantOrder: []string{"doc_internal", "doc_internal_other"},
			},
			{
				name: "vault_fence_limit_consumed_only_by_visible_rows",
				query: search.SearchQuery{
					Query:                    "salary_policy",
					Limit:                    1,
					AllowedSpacePrefixes:     []string{"/internal", "/internal/hr/public_jobs"},
					DeniedVaultFencePrefixes: []string{"/internal/hr"},
				},
				wantOrder: []string{"doc_hr_public_jobs"},
			},
		})
	})
}

func stage10SyncSearchUntilHits(
	t *testing.T,
	source search.JournalSource,
	backend search.ProjectionBackend,
	query search.SearchQuery,
) search.SearchResponse {
	t.Helper()
	ctx := context.Background()
	idx, err := search.NewIndexer(source, backend, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("search.NewIndexer: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	var lastResp search.SearchResponse
	for {
		if _, _, err := idx.SyncOnce(ctx); err != nil {
			t.Fatalf("indexer.SyncOnce: %v", err)
		}
		lastResp, err = backend.Query(ctx, query)
		if err != nil {
			t.Fatalf("search projection Query: %v", err)
		}
		if len(lastResp.Hits) > 0 {
			return lastResp
		}
		if time.Now().After(deadline) {
			t.Fatalf("search projection did not surface %q under %v; last hits=%+v", query.Query, query.AllowedSpacePrefixes, lastResp.Hits)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStage10CE38_PostgresFullStackWorkflowAndRestartDurability(t *testing.T) {
	ctx := context.Background()
	_, schemaDSN := pgtest.OpenTestSchemaDB(t)
	stateDir := t.TempDir()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("new mem cluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Errorf("WaitOutboxDrained: %v", err)
		}
		if err := cluster.Close(); err != nil {
			t.Errorf("Close mem cluster: %v", err)
		}
	})

	stack := stage10OpenPostgresStack(t, cluster, schemaDSN, stateDir)
	t.Cleanup(func() { stack.Close(t) })
	api := stack.api
	admin := adminHeaders()
	stage10AssertNoSQLiteFiles(t, stateDir)

	stage6Setup(t, api, "/stage10")
	const (
		entityID          = "entity:stage10-persisted"
		observationID     = "obs-stage10-persist"
		appliedOverlayRev = uint64(2)
		marker            = "stage10persistmarker 星海科技持久化证据"
	)

	content := []byte("# Stage 10 Evidence\n\n" + marker + "\n")
	blobMeta := uploadBlobBytes(t, api, admin, "/stage10", "evidence.md", "Stage 10 Evidence", content)
	if blobMeta.BlobID == "" || blobMeta.SizeBytes != int64(len(content)) {
		t.Fatalf("uploaded blob meta = %+v, want non-empty ID and size %d", blobMeta, len(content))
	}
	downloadResp := recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(blobMeta.BlobID), admin, nil))
	assertBlobStatus(t, downloadResp, http.StatusOK)
	if !bytes.Equal(downloadResp.Body.Bytes(), content) {
		t.Fatalf("uploaded blob body mismatch: got %q want %q", downloadResp.Body.Bytes(), content)
	}

	createStatus, createRaw := stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, admin, map[string]any{
		"space_path":           "/stage10",
		"title":                "Stage 10 durability overlay",
		"description_markdown": "durable overlay for Stage 10 restart acceptance",
	})
	if createStatus != http.StatusCreated {
		t.Fatalf("create overlay = %d %s, want 201", createStatus, createRaw)
	}
	created := stage6Decode[server.OverlayDetail](t, createRaw)
	overlayID := created.OverlayID
	if overlayID == "" {
		t.Fatalf("created overlay missing ID: %s", createRaw)
	}

	revision1 := []domain.OverlayItem{
		{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
			EntityID: entityID, OwnerSpacePath: "/stage10",
			Visibility: domain.VisibilityPublic, AutoAcceptLinks: true,
			ObjectKind: domain.ObjectKindEntity,
		}},
		{Kind: domain.ItemObservation, Observation: &domain.Observation{
			ID: observationID, SpacePath: "/stage10",
			SourceID: "source:stage10-persist", SourceKind: domain.SourceDirectRecord,
			Excerpt: marker, Author: adminPrincipal,
		}},
	}
	batchPath := overlayAPIPath + "/" + url.PathEscape(overlayID) + "/items:batch"
	status, raw := stage6Record(t, api.handler, http.MethodPost, batchPath, admin,
		overlayItemBatch(revision1, false, 0))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("commit overlay revision 1 = %d %s, want 200/201", status, raw)
	}
	wikiMarkdown := "# 星海科技\n" + marker + " 持久化维基文档"
	revision2 := []domain.OverlayItem{
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
			EntityID:        entityID,
			ContentMarkdown: wikiMarkdown,
		}},
	}
	status, raw = stage6Record(t, api.handler, http.MethodPost, batchPath, admin,
		overlayItemBatch(revision2, false, 1))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("commit overlay revision 2 = %d %s, want 200/201", status, raw)
	}

	applyStatus, applyRaw := stage6Record(t, api.handler, http.MethodPost,
		overlayAPIPath+"/"+url.PathEscape(overlayID)+"/apply", admin,
		map[string]any{"expected_overlay_rev": appliedOverlayRev})
	if applyStatus != http.StatusOK {
		t.Fatalf("apply overlay = %d %s, want 200", applyStatus, applyRaw)
	}
	overlayStore := overlayStoreFrom(stack.collabStore)
	appliedMeta, err := overlayStore.GetOverlay(ctx, overlayID)
	if err != nil {
		t.Fatalf("GetOverlay after apply: %v", err)
	}
	if appliedMeta.Status != domain.OverlayApplied || appliedMeta.CurrentRev != appliedOverlayRev || appliedMeta.AppliedRevisionID == 0 {
		t.Fatalf("overlay meta after apply = %+v, want APPLIED rev %d with applied revision", appliedMeta, appliedOverlayRev)
	}
	revisions, err := overlayStore.ListOverlayRevisions(ctx, overlayID)
	if err != nil {
		t.Fatalf("ListOverlayRevisions after apply: %v", err)
	}
	if len(revisions) != int(appliedOverlayRev) {
		t.Fatalf("overlay revisions after apply = %d, want %d", len(revisions), appliedOverlayRev)
	}
	materializedBeforeRestart, err := overlayStore.LoadOverlayMaterializedItems(ctx, overlayID, appliedOverlayRev, false)
	if err != nil {
		t.Fatalf("LoadOverlayMaterializedItems before restart: %v", err)
	}
	stage10AssertOverlayMaterializedPayload(t, materializedBeforeRestart, entityID, observationID, marker, wikiMarkdown)
	wikiPath := "/api/v1/wiki/" + url.PathEscape(entityID)
	wikiRead := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet, wikiPath, admin, nil, http.StatusOK))
	if wikiRead.Version != 1 || !strings.Contains(wikiRead.ContentMarkdown, "持久化维基文档") {
		t.Fatalf("wiki after apply = %+v, want version 1 with persisted markdown", wikiRead)
	}

	waitEventsOutboxDrained(t, api)
	source, err := server.NewJournalSource(cluster.Invoker())
	if err != nil {
		t.Fatalf("NewJournalSource: %v", err)
	}
	searchQuery := search.SearchQuery{Query: "stage10persistmarker", AllowedSpacePrefixes: []string{"/stage10"}}
	indexedResp := stage10SyncSearchUntilHits(t, source, stack.searchBackend, searchQuery)
	if len(indexedResp.Hits) == 0 {
		t.Fatal("indexer produced no hits for stage10persistmarker")
	}
	searchParams := url.Values{"q": {"stage10persistmarker"}, "space": {"/stage10"}}
	preRestartSearch := stage6Decode[search.SearchResponse](t, v2Call(t, api, http.MethodGet, "/api/v1/search?"+searchParams.Encode(), admin, nil, http.StatusOK))
	if len(preRestartSearch.Hits) == 0 {
		t.Fatalf("REST search before restart returned no hits: %+v", preRestartSearch)
	}
	preRestartIDs := stage10HitIDs(preRestartSearch.Hits)
	preRestartHits := stage10NormalizedHits(preRestartSearch.Hits)

	stack.Close(t)
	stack = stage10OpenPostgresStack(t, cluster, schemaDSN, stateDir)
	api = stack.api

	reopenedMeta, err := stack.blobStore.Stat(ctx, blobMeta.BlobID)
	if err != nil {
		t.Fatalf("blob Stat after restart: %v", err)
	}
	if reopenedMeta.BlobID != blobMeta.BlobID || reopenedMeta.Filename != blobMeta.Filename ||
		reopenedMeta.SizeBytes != blobMeta.SizeBytes || reopenedMeta.ContentType != blobMeta.ContentType ||
		reopenedMeta.SpacePath != blobMeta.SpacePath {
		t.Fatalf("blob meta after restart = %+v, want %+v", reopenedMeta, blobMeta)
	}
	blobReader, err := stack.blobStore.Open(ctx, blobMeta.BlobID)
	if err != nil {
		t.Fatalf("blob Open after restart: %v", err)
	}
	reopenedBytes, err := io.ReadAll(blobReader)
	if closeErr := blobReader.Close(); closeErr != nil {
		t.Errorf("close reopened blob reader: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read reopened blob: %v", err)
	}
	if !bytes.Equal(reopenedBytes, content) {
		t.Fatalf("reopened blob bytes = %q, want %q", reopenedBytes, content)
	}
	downloadResp = recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(blobMeta.BlobID), admin, nil))
	assertBlobStatus(t, downloadResp, http.StatusOK)
	if !bytes.Equal(downloadResp.Body.Bytes(), content) {
		t.Fatalf("REST blob download after restart mismatch")
	}

	reopenedOverlayStore := overlayStoreFrom(stack.collabStore)
	metaAfterRestart, err := reopenedOverlayStore.GetOverlay(ctx, overlayID)
	if err != nil {
		t.Fatalf("GetOverlay after restart: %v", err)
	}
	if metaAfterRestart.Status != domain.OverlayApplied || metaAfterRestart.CurrentRev != appliedOverlayRev ||
		metaAfterRestart.AppliedRevisionID != appliedMeta.AppliedRevisionID {
		t.Fatalf("overlay meta after restart = %+v, want %+v", metaAfterRestart, appliedMeta)
	}
	revisionsAfterRestart, err := reopenedOverlayStore.ListOverlayRevisions(ctx, overlayID)
	if err != nil {
		t.Fatalf("ListOverlayRevisions after restart: %v", err)
	}
	if len(revisionsAfterRestart) != int(appliedOverlayRev) {
		t.Fatalf("overlay revisions after restart = %d, want %d", len(revisionsAfterRestart), appliedOverlayRev)
	}
	materializedAfterRestart, err := reopenedOverlayStore.LoadOverlayMaterializedItems(ctx, overlayID, metaAfterRestart.CurrentRev, false)
	if err != nil {
		t.Fatalf("LoadOverlayMaterializedItems after restart: %v", err)
	}
	stage10AssertOverlayMaterializedPayload(t, materializedAfterRestart, entityID, observationID, marker, wikiMarkdown)
	if !reflect.DeepEqual(materializedAfterRestart, materializedBeforeRestart) {
		t.Fatalf("overlay materialized payload changed across restart:\nbefore = %+v\nafter  = %+v", materializedBeforeRestart, materializedAfterRestart)
	}

	wikiAfterRestart := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet, wikiPath, admin, nil, http.StatusOK))
	if wikiAfterRestart.Version != 1 || wikiAfterRestart.ContentMarkdown != wikiRead.ContentMarkdown {
		t.Fatalf("wiki after restart = %+v, want %+v", wikiAfterRestart, wikiRead)
	}
	storedWiki, err := stack.collabStore.GetWikiDocument(ctx, entityID, 0)
	if err != nil || storedWiki.Version != 1 || storedWiki.ContentMarkdown != wikiRead.ContentMarkdown {
		t.Fatalf("collab GetWikiDocument after restart = %+v err=%v", storedWiki, err)
	}

	searchAfterRestart := stage6Decode[search.SearchResponse](t, v2Call(t, api, http.MethodGet, "/api/v1/search?"+searchParams.Encode(), admin, nil, http.StatusOK))
	if !slices.Equal(stage10HitIDs(searchAfterRestart.Hits), preRestartIDs) ||
		!reflect.DeepEqual(stage10NormalizedHits(searchAfterRestart.Hits), preRestartHits) {
		t.Fatalf("search after restart changed:\nbefore = %+v\nafter  = %+v", preRestartSearch.Hits, searchAfterRestart.Hits)
	}

	updatedRaw := v2Call(t, api, http.MethodPut, wikiPath, admin, server.WikiPutReq{
		BaseVersion:     wikiAfterRestart.Version,
		ContentMarkdown: "# 星海科技\n二次编辑 " + marker,
		Summary:         "post-restart edit",
	}, http.StatusOK)
	updated := stage6Decode[server.WikiPutResp](t, updatedRaw)
	if updated.Document == nil || updated.Document.Version != wikiAfterRestart.Version+1 {
		t.Fatalf("wiki put after restart = %s, want version %d", updatedRaw, wikiAfterRestart.Version+1)
	}
	finalWiki := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet, wikiPath, admin, nil, http.StatusOK))
	if finalWiki.Version != 2 || !strings.Contains(finalWiki.ContentMarkdown, "二次编辑") {
		t.Fatalf("wiki after post-restart edit = %+v, want version 2 with updated markdown", finalWiki)
	}
	stage10AssertNoSQLiteFiles(t, stateDir)
}

func stage10AssertOverlayMaterializedPayload(
	t *testing.T,
	items map[string]domain.OverlayItem,
	entityID, observationID, marker, wikiMarkdown string,
) {
	t.Helper()
	if len(items) != 3 {
		t.Fatalf("overlay materialized item count = %d, want 3: %+v", len(items), items)
	}
	entityKey := (domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{EntityID: entityID}}).ItemKey()
	entityItem, ok := items[entityKey]
	if !ok || entityItem.Kind != domain.ItemEntityReg || entityItem.EntityReg == nil {
		t.Fatalf("overlay entity item %q = %+v (present=%t), want ENTITY_REG payload", entityKey, entityItem, ok)
	}
	if entityItem.EntityReg.EntityID != entityID ||
		entityItem.EntityReg.OwnerSpacePath != "/stage10" ||
		entityItem.EntityReg.Visibility != domain.VisibilityPublic ||
		!entityItem.EntityReg.AutoAcceptLinks ||
		entityItem.EntityReg.ObjectKind != domain.ObjectKindEntity {
		t.Fatalf("overlay entity item %q = %+v, want exact committed entity metadata", entityKey, entityItem.EntityReg)
	}
	observationKey := (domain.OverlayItem{Kind: domain.ItemObservation, Observation: &domain.Observation{ID: observationID}}).ItemKey()
	observationItem, ok := items[observationKey]
	if !ok || observationItem.Kind != domain.ItemObservation || observationItem.Observation == nil {
		t.Fatalf("overlay observation item %q = %+v (present=%t), want OBSERVATION payload", observationKey, observationItem, ok)
	}
	if observationItem.Observation.ID != observationID ||
		observationItem.Observation.SpacePath != "/stage10" ||
		observationItem.Observation.SourceID != "source:stage10-persist" ||
		observationItem.Observation.SourceKind != domain.SourceDirectRecord ||
		observationItem.Observation.Excerpt != marker ||
		observationItem.Observation.Author != adminPrincipal {
		t.Fatalf("overlay observation item %q = %+v, want exact committed observation with marker %q", observationKey, observationItem.Observation, marker)
	}
	wikiKey := (domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: entityID}}).ItemKey()
	wikiItem, ok := items[wikiKey]
	if !ok || wikiItem.Kind != domain.ItemWikiDoc || wikiItem.WikiDoc == nil {
		t.Fatalf("overlay wiki item %q = %+v (present=%t), want WIKI_DOC payload", wikiKey, wikiItem, ok)
	}
	if wikiItem.WikiDoc.EntityID != entityID || wikiItem.WikiDoc.ContentMarkdown != wikiMarkdown ||
		!strings.Contains(wikiItem.WikiDoc.ContentMarkdown, marker) {
		t.Fatalf("overlay wiki item %q = %+v, want exact committed markdown containing marker %q", wikiKey, wikiItem.WikiDoc, marker)
	}
}

type stage10DBStatusOutput struct {
	Components []struct {
		Component      string `json:"component"`
		Initialized    bool   `json:"initialized"`
		CurrentVersion int    `json:"current_version"`
		TargetVersion  int    `json:"target_version"`
	} `json:"components"`
}

type stage10DBMigrateOutput struct {
	Upgraded   bool `json:"upgraded"`
	Components []struct {
		Component       string `json:"component"`
		PreviousVersion int    `json:"previous_version"`
		CurrentVersion  int    `json:"current_version"`
		TargetVersion   int    `json:"target_version"`
		AppliedVersions []int  `json:"applied_versions"`
		Upgraded        bool   `json:"upgraded"`
	} `json:"components"`
}

func stage10RunCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := cli.ExecuteContext(t.Context(), args, strings.NewReader(""), &stdout, &stderr)
	return stdout.String(), stderr.String(), err
}

func stage10PostgresMigrationTableExists(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var exists bool
	if err := db.QueryRowContext(context.Background(), `SELECT to_regclass('erya_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("probe erya_schema_migrations: %v", err)
	}
	return exists
}

func TestStage10CE39_PostgresDBMigrateAndAutoMigrateFalseGate(t *testing.T) {
	ctx := context.Background()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)

	stdout, stderr, err := stage10RunCLI(t, "db", "status", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json")
	if err != nil {
		t.Fatalf("db status on empty schema: %v (stderr=%q)", err, stderr)
	}
	var status stage10DBStatusOutput
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		t.Fatalf("decode db status JSON %q: %v", stdout, err)
	}
	if len(status.Components) != 3 {
		t.Fatalf("db status components = %d, want 3", len(status.Components))
	}
	for _, component := range status.Components {
		if component.Initialized || component.CurrentVersion != 0 {
			t.Fatalf("fresh schema component %s = %+v, want uninitialized version 0", component.Component, component)
		}
	}
	if stage10PostgresMigrationTableExists(t, schemaDB) {
		t.Fatal("erya db status created erya_schema_migrations")
	}

	stateDir := t.TempDir()
	_, serverStderr, serverErr := stage10RunCLI(t,
		"server", "--store", "postgresql", "--postgres-dsn", schemaDSN,
		"--state-dir", stateDir, "--auto-migrate=false", "--disable-nib",
		"--listen", "127.0.0.1:0")
	if serverErr == nil {
		t.Fatal("erya server --auto-migrate=false succeeded on uninitialized schema")
	}
	if strings.Contains(serverStderr, "SCHEMA_VERSION_AHEAD") {
		t.Fatalf("unexpected SCHEMA_VERSION_AHEAD on uninitialized schema: %q", serverStderr)
	}
	if !strings.Contains(serverStderr, "run 'erya db migrate' first") {
		t.Fatalf("auto-migrate=false stderr missing migrate hint: %q", serverStderr)
	}

	noAutoMigrate := false
	if _, err := blob.OpenStoreWithOptions(ctx, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN, AutoMigrate: &noAutoMigrate,
	}); !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("blob auto-migrate=false err = %v, want ErrSchemaNotInitialized", err)
	}
	if _, err := collab.OpenPostgresStoreWithOptions(ctx, schemaDSN, collab.PostgresStoreOptions{
		AutoMigrate: &noAutoMigrate,
	}); !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("collab auto-migrate=false err = %v, want ErrSchemaNotInitialized", err)
	}
	if _, err := search.OpenPostgresProjectionWithOptions(ctx, schemaDSN, false); !errors.Is(err, dbmigrate.ErrSchemaNotInitialized) {
		t.Fatalf("search auto-migrate=false err = %v, want ErrSchemaNotInitialized", err)
	}
	if stage10PostgresMigrationTableExists(t, schemaDB) {
		t.Fatal("auto-migrate=false created erya_schema_migrations")
	}

	stdout, stderr, err = stage10RunCLI(t, "db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json")
	if err != nil {
		t.Fatalf("db migrate on empty schema: %v (stderr=%q)", err, stderr)
	}
	var migrated stage10DBMigrateOutput
	if err := json.Unmarshal([]byte(stdout), &migrated); err != nil {
		t.Fatalf("decode db migrate JSON %q: %v", stdout, err)
	}
	if !migrated.Upgraded || len(migrated.Components) != 3 {
		t.Fatalf("db migrate output = %+v, want upgraded with 3 components", migrated)
	}
	targets := map[string]int{}
	for _, component := range migrated.Components {
		if !component.Upgraded || component.PreviousVersion != 0 || component.CurrentVersion <= 0 ||
			component.CurrentVersion != component.TargetVersion {
			t.Fatalf("db migrate component %s = %+v, want 0 -> target", component.Component, component)
		}
		targets[component.Component] = component.CurrentVersion
	}
	for _, name := range []string{"blob", "collab", "search"} {
		if targets[name] <= 0 {
			t.Fatalf("db migrate did not report target version for component %s: %+v", name, migrated.Components)
		}
	}

	stdout, stderr, err = stage10RunCLI(t, "db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json")
	if err != nil {
		t.Fatalf("repeated db migrate: %v (stderr=%q)", err, stderr)
	}
	var repeated stage10DBMigrateOutput
	if err := json.Unmarshal([]byte(stdout), &repeated); err != nil {
		t.Fatalf("decode repeated db migrate JSON %q: %v", stdout, err)
	}
	if repeated.Upgraded || cli.ExitCode(err) != cli.ExitOK {
		t.Fatalf("repeated db migrate = %+v err=%v, want upgraded=false and ExitOK", repeated, err)
	}

	for _, component := range []string{"blob", "collab", "search"} {
		if _, err := schemaDB.ExecContext(ctx,
			`INSERT INTO erya_schema_migrations (component, version, name, checksum, applied_at) VALUES ($1, $2, 'future', 'deadbeef', '2026-01-01T00:00:00Z')`,
			component, targets[component]+1,
		); err != nil {
			t.Fatalf("inject ahead migration for %s: %v", component, err)
		}
	}

	stdout, stderr, err = stage10RunCLI(t, "db", "migrate", "--store", "postgresql", "--postgres-dsn", schemaDSN, "--json")
	if err == nil {
		t.Fatalf("db migrate on ahead schema succeeded: stdout=%q", stdout)
	}
	if cli.ExitCode(err) != cli.ExitGeneral {
		t.Fatalf("db migrate on ahead schema exit code = %d, want ExitGeneral (%d); err=%v stderr=%q",
			cli.ExitCode(err), cli.ExitGeneral, err, stderr)
	}
	var cliErr *cli.CLIError
	if !errors.As(err, &cliErr) || cliErr.APICode != "SCHEMA_VERSION_AHEAD" {
		t.Fatalf("db migrate on ahead schema error = %+v, want CLIError with SCHEMA_VERSION_AHEAD", err)
	}
	if !strings.Contains(stderr, "SCHEMA_VERSION_AHEAD") {
		t.Fatalf("ahead migrate stderr missing SCHEMA_VERSION_AHEAD: err=%q stderr=%q", err, stderr)
	}

	if _, err := blob.OpenStoreWithOptions(ctx, blob.StoreOptions{
		StateDir: stateDir, Backend: blob.BackendPostgres, PostgresDSN: schemaDSN, AutoMigrate: &noAutoMigrate,
	}); !errors.Is(err, dbmigrate.ErrSchemaVersionAhead) {
		t.Fatalf("blob auto-migrate=false on ahead schema err = %v, want ErrSchemaVersionAhead", err)
	}
	if _, err := collab.OpenPostgresStoreWithOptions(ctx, schemaDSN, collab.PostgresStoreOptions{
		AutoMigrate: &noAutoMigrate,
	}); !errors.Is(err, dbmigrate.ErrSchemaVersionAhead) {
		t.Fatalf("collab auto-migrate=false on ahead schema err = %v, want ErrSchemaVersionAhead", err)
	}
	if _, err := search.OpenPostgresProjectionWithOptions(ctx, schemaDSN, false); !errors.Is(err, dbmigrate.ErrSchemaVersionAhead) {
		t.Fatalf("search auto-migrate=false on ahead schema err = %v, want ErrSchemaVersionAhead", err)
	}
}
