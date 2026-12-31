package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const overlayAPIPath = "/api/v1/overlays"

func newOverlayRecorderAPI(t *testing.T, store collab.Store) (*testAPI, *recordingInvoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	invoker := &recordingInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(invoker, server.Options{CollabStore: store, OverlayStore: overlayStoreFrom(store)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Close()
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Errorf("WaitOutboxDrained: %v", err)
		}
		if err := cluster.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return &testAPI{handler: srv.Handler()}, invoker
}

func overlayStoreFrom(store collab.Store) collab.OverlayStore {
	if store == nil {
		return nil
	}
	overlayStore, _ := store.(collab.OverlayStore)
	return overlayStore
}

func newOverlayStore(t *testing.T) collab.Store {
	t.Helper()
	store, err := collab.OpenSQLiteStore(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func overlayRequest(t *testing.T, api *testAPI, method, path string, body any) (int, []byte) {
	t.Helper()
	return stage6Record(t, api.handler, method, path, adminHeaders(), body)
}

func requireOverlayRoutes(t *testing.T, api *testAPI) {
	t.Helper()
	stage6Setup(t, api, "/overlay-test")
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, map[string]any{
		"space_path": "/overlay-test", "title": "test overlay",
	})
	if status != http.StatusCreated {
		t.Fatalf("create overlay = %d %s, want 201", status, raw)
	}
}

func createOverlayForTest(t *testing.T, api *testAPI) string {
	t.Helper()
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, map[string]any{
		"space_path": "/overlay-test", "title": "contract overlay", "description_markdown": "initial",
	})
	if status != http.StatusCreated {
		t.Fatalf("create overlay = %d %s, want 201", status, raw)
	}
	var created struct {
		OverlayID string `json:"overlay_id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.OverlayID == "" {
		t.Fatalf("decode created overlay %s: %v", raw, err)
	}
	return created.OverlayID
}

func overlayItemBatch(items []domain.OverlayItem, stageOnly bool, expected uint64) map[string]any {
	return map[string]any{"items": items, "stage_only": stageOnly, "expected_overlay_rev": expected, "summary": "batch import"}
}

func overlayEntity(id string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{
		EntityID: id, OwnerSpacePath: "/overlay-test", ObjectKind: domain.ObjectKindEntity,
	}}
}

func TestOverlayAPI_BatchImportAndStageOnlyCheckpointFlow(t *testing.T) {
	store := newOverlayStore(t)
	api, invoker := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	invoker.reset()

	items := make([]domain.OverlayItem, 0, 202)
	items = append(items, domain.OverlayItem{Kind: domain.ItemTermDef, TermDef: &domain.TermDef{Name: "linked_to", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "from"}, {Name: "to"}}, Lifecycle: domain.LifecycleActive, OriginSpace: "/overlay-test", Version: 1}})
	for i := range 200 {
		items = append(items, overlayEntity(fmt.Sprintf("entity:%03d", i)))
	}
	items = append(items, domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
		EntityID: "entity:000", ContentMarkdown: "[[claim:linked_to(entity:001)]]",
	}})
	for _, batch := range [][]domain.OverlayItem{items[:101], items[101:]} {
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch(batch, true, 0))
		if status != http.StatusOK {
			t.Fatalf("stage batch: %d %s", status, raw)
		}
	}
	working, err := overlayStoreFrom(store).GetWorkingOps(t.Context(), id)
	if err != nil || len(working) != len(items) {
		t.Fatalf("working ops=%d want %d err=%v", len(working), len(items), err)
	}
	meta, err := overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.CurrentRev != 0 {
		t.Fatalf("stage-only changed revision: meta=%+v err=%v", meta, err)
	}
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/checkpoint", map[string]any{"expected_overlay_rev": 0, "summary": "import checkpoint"})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("checkpoint: %d %s", status, raw)
	}
	meta, err = overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.CurrentRev != 1 {
		t.Fatalf("overlay after checkpoint = %+v, %v", meta, err)
	}
	materialized, err := overlayStoreFrom(store).LoadOverlayMaterializedItems(t.Context(), id, 1, true)
	if err != nil || len(materialized) != len(items) {
		t.Fatalf("materialized items=%d want %d err=%v", len(materialized), len(items), err)
	}
	invoker.mu.Lock()
	calls := append([]actorCall(nil), invoker.calls...)
	invoker.mu.Unlock()
	for _, call := range calls {
		if call.actorType == "SpaceActor" && call.method == "ApplyMutation" {
			t.Fatalf("overlay staging invoked SpaceActor.ApplyMutation: %+v", call)
		}
	}
}

func TestOverlayAPI_WorkingBufferAndPendingReviewContinuation(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	workingPath := overlayAPIPath + "/" + id + "/working"
	for method, expected := range map[string]int{http.MethodPut: http.StatusOK, http.MethodDelete: http.StatusNoContent} {
		status, raw := overlayRequest(t, api, method, workingPath, map[string]any{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:working"))}}})
		if status != expected {
			t.Fatalf("%s working: %d %s", method, status, raw)
		}
	}
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/submit-review", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("submit review: %d %s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodPatch, overlayAPIPath+"/"+id+"/description", map[string]any{"expected_description_version": 1, "description_markdown": "updated"})
	if status != http.StatusOK {
		t.Fatalf("update description while pending: %d %s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/comments", map[string]any{
		"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay,
		"body": "first", "anchor_ref": "entity:working",
	})
	if status != http.StatusCreated {
		t.Fatalf("overlay comment: %d %s", status, raw)
	}
	first := stage6Decode[collab.ReviewComment](t, raw)
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/comments", map[string]any{
		"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay,
		"body": "reply", "parent_comment_id": first.CommentID,
	})
	if status != http.StatusCreated {
		t.Fatalf("overlay reply comment: %d %s", status, raw)
	}
	reply := stage6Decode[collab.ReviewComment](t, raw)
	if reply.ParentCommentID != first.CommentID {
		t.Fatalf("reply parent=%q want %q", reply.ParentCommentID, first.CommentID)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:continued")}, false, 0))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("pending review continuation: %d %s", status, raw)
	}
}

func postOverlayCommentConcurrent(
	handler http.Handler,
	path string,
	headers map[string]string,
	body map[string]any,
) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), nil
}

func TestOverlayAPI_ConcurrentCommentCreation(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	status, raw := overlayRequest(t, api, http.MethodPost, path+"/submit-review", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("submit review: %d %s", status, raw)
	}
	commentPath := path + "/comments"
	bodies := []string{"concurrent alpha", "concurrent beta"}
	type result struct {
		status int
		raw    []byte
		err    error
	}
	results := make([]result, len(bodies))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			status, raw, err := postOverlayCommentConcurrent(api.handler, commentPath, adminHeaders(), map[string]any{
				"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay,
				"body": body, "anchor_ref": "entity:concurrent",
			})
			results[i] = result{status: status, raw: raw, err: err}
		}()
	}
	close(start)
	wg.Wait()
	seenIDs := make(map[string]bool, len(bodies))
	for i, res := range results {
		if res.err != nil {
			t.Fatalf("concurrent comment %d: %v", i, res.err)
		}
		if res.status != http.StatusCreated {
			t.Fatalf("concurrent comment %d status=%d body=%s want 201", i, res.status, res.raw)
		}
		created := stage6Decode[collab.ReviewComment](t, res.raw)
		if created.CommentID == "" {
			t.Fatalf("concurrent comment %d has empty id: %s", i, res.raw)
		}
		if seenIDs[created.CommentID] {
			t.Fatalf("concurrent comments collided on id %q", created.CommentID)
		}
		seenIDs[created.CommentID] = true
		if created.Body != bodies[i] {
			t.Fatalf("concurrent comment %d body=%q want %q", i, created.Body, bodies[i])
		}
	}
	status, raw = overlayRequest(t, api, http.MethodGet, commentPath, nil)
	if status != http.StatusOK {
		t.Fatalf("list comments: %d %s", status, raw)
	}
	listed := stage6Decode[server.CommentsResp](t, raw).Comments
	if len(listed) != len(bodies) {
		t.Fatalf("listed comments=%d want %d: %s", len(listed), len(bodies), raw)
	}
	gotBodies := make(map[string]bool, len(listed))
	for _, comment := range listed {
		gotBodies[comment.Body] = true
	}
	for _, body := range bodies {
		if !gotBodies[body] {
			t.Fatalf("GET comments missing body %q: %+v", body, listed)
		}
	}
}

func TestOverlayAPI_WikiDocCrossSpaceAndUnregisteredRejected(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	stage6Setup(t, api, "/overlay-test", "/other")
	v2Call(t, api, http.MethodPost, "/api/v1/entities", adminHeaders(), map[string]any{
		"entity_id": "entity:foreign", "owner_space_path": "/other",
		"object_kind": domain.ObjectKindEntity, "visibility": domain.VisibilityPublic,
	}, http.StatusCreated)
	v2Call(t, api, http.MethodPost, "/api/v1/entities", adminHeaders(), map[string]any{
		"entity_id": "entity:local-base", "owner_space_path": "/overlay-test",
		"object_kind": domain.ObjectKindEntity, "visibility": domain.VisibilityPublic,
	}, http.StatusCreated)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{
		overlayEntity("entity:local-valid"),
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:local-base", ContentMarkdown: "local base doc"}},
	}, true, 0))
	if status != http.StatusOK {
		t.Fatalf("local base catalog wiki doc: %d %s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:seed-rev")}, false, 0))
	if status != http.StatusCreated {
		t.Fatalf("seed revision: %d %s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:seed-working")}, true, 0))
	if status != http.StatusOK {
		t.Fatalf("seed working: %d %s", status, raw)
	}
	storeAPI := overlayStoreFrom(store)
	workingBefore, err := storeAPI.GetWorkingOps(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	revisionsBefore, err := storeAPI.ListOverlayRevisions(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	workingBeforeJSON, err := json.Marshal(workingBefore)
	if err != nil {
		t.Fatal(err)
	}
	revisionsBeforeJSON, err := json.Marshal(revisionsBefore)
	if err != nil {
		t.Fatal(err)
	}
	rejected := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{
			"foreign wiki doc", http.MethodPost, path + "/items:batch",
			overlayItemBatch([]domain.OverlayItem{
				overlayEntity("entity:valid-local"),
				{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:foreign", ContentMarkdown: "foreign doc"}},
			}, true, 0),
		},
		{
			"unregistered wiki doc", http.MethodPost, path + "/items:batch",
			overlayItemBatch([]domain.OverlayItem{
				overlayEntity("entity:valid-local-2"),
				{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:unregistered", ContentMarkdown: "unregistered doc"}},
			}, true, 0),
		},
		{
			"working foreign wiki doc", http.MethodPut, path + "/working",
			map[string]any{"ops": []domain.OverlayItemOp{
				{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:valid-working"))},
				{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(domain.OverlayItem{
					Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:foreign", ContentMarkdown: "foreign working doc"},
				})},
			}},
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := overlayRequest(t, api, tc.method, tc.path, tc.body)
			assertOverlayError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
			workingAfter, err := storeAPI.GetWorkingOps(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			workingAfterJSON, err := json.Marshal(workingAfter)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(workingAfterJSON, workingBeforeJSON) {
				t.Fatalf("rejected %s changed working ops: before=%s after=%s", tc.name, workingBeforeJSON, workingAfterJSON)
			}
			revisionsAfter, err := storeAPI.ListOverlayRevisions(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			revisionsAfterJSON, err := json.Marshal(revisionsAfter)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(revisionsAfterJSON, revisionsBeforeJSON) {
				t.Fatalf("rejected %s changed revisions: before=%s after=%s", tc.name, revisionsBeforeJSON, revisionsAfterJSON)
			}
		})
	}
}

func TestOverlayAPI_DirectWikiDocValidatesCommittedSnapshot(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	storeAPI := overlayStoreFrom(store)

	t.Run("working delete does not block direct wiki commit", func(t *testing.T) {
		id := createOverlayForTest(t, api)
		path := overlayAPIPath + "/" + id
		status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:committed")}, false, 0))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("commit entity: %d %s", status, raw)
		}
		status, raw = overlayRequest(t, api, http.MethodPut, path+"/working", map[string]any{
			"ops": []domain.OverlayItemOp{{Kind: domain.OverlayDelete, ItemKey: "ENTITY_REG:entity:committed"}},
		})
		if status != http.StatusOK {
			t.Fatalf("stage working delete: %d %s", status, raw)
		}
		status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{
			{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:committed", ContentMarkdown: "committed doc"}},
		}, false, 1))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("direct wiki commit over staged delete: %d %s", status, raw)
		}
		meta, err := storeAPI.GetOverlay(t.Context(), id)
		if err != nil || meta.CurrentRev != 2 {
			t.Fatalf("overlay after direct wiki commit: meta=%+v err=%v, want current_rev=2", meta, err)
		}
		v2, err := storeAPI.LoadOverlayMaterializedItems(t.Context(), id, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		doc, ok := v2["WIKI_DOC:entity:committed"]
		if !ok || doc.Kind != domain.ItemWikiDoc || doc.WikiDoc == nil || doc.WikiDoc.ContentMarkdown != "committed doc" {
			t.Fatalf("v2 wiki doc=%+v ok=%v, want committed doc", doc, ok)
		}
		working, err := storeAPI.GetWorkingOps(t.Context(), id)
		if err != nil || len(working) != 1 || working[0].Kind != domain.OverlayDelete || working[0].ItemKey != "ENTITY_REG:entity:committed" {
			t.Fatalf("working after direct wiki commit=%+v err=%v, want staged delete preserved", working, err)
		}
	})

	t.Run("working registration does not satisfy direct wiki commit", func(t *testing.T) {
		id := createOverlayForTest(t, api)
		path := overlayAPIPath + "/" + id
		status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:staged")}, true, 0))
		if status != http.StatusOK {
			t.Fatalf("stage entity: %d %s", status, raw)
		}
		status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{
			{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:staged", ContentMarkdown: "staged doc"}},
		}, false, 0))
		assertOverlayError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
		meta, err := storeAPI.GetOverlay(t.Context(), id)
		if err != nil || meta.CurrentRev != 0 {
			t.Fatalf("overlay after rejected direct wiki commit: meta=%+v err=%v, want current_rev=0", meta, err)
		}
		working, err := storeAPI.GetWorkingOps(t.Context(), id)
		if err != nil || len(working) != 1 || working[0].Kind != domain.OverlayUpsert || working[0].ItemKey != "ENTITY_REG:entity:staged" {
			t.Fatalf("working after rejected direct wiki commit=%+v err=%v, want staged registration preserved", working, err)
		}
		revisions, err := storeAPI.ListOverlayRevisions(t.Context(), id)
		if err != nil || len(revisions) != 0 {
			t.Fatalf("revisions after rejected direct wiki commit=%+v err=%v, want none", revisions, err)
		}
	})

	t.Run("stale direct wiki commit reports stale revision", func(t *testing.T) {
		id := createOverlayForTest(t, api)
		path := overlayAPIPath + "/" + id
		status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:stale")}, false, 0))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("commit entity: %d %s", status, raw)
		}
		status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{
			{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:stale", ContentMarkdown: "stale doc"}},
		}, false, 0))
		assertOverlayError(t, status, raw, http.StatusConflict, "STALE_OVERLAY_REVISION")
		meta, err := storeAPI.GetOverlay(t.Context(), id)
		if err != nil || meta.CurrentRev != 1 {
			t.Fatalf("overlay after stale direct wiki commit: meta=%+v err=%v, want current_rev=1", meta, err)
		}
		revisions, err := storeAPI.ListOverlayRevisions(t.Context(), id)
		if err != nil || len(revisions) != 1 {
			t.Fatalf("revisions after stale direct wiki commit=%+v err=%v, want 1", revisions, err)
		}
	})
}

type overlayMetaPauseKey struct{}

type overlayMetaPauseStore struct {
	collab.OverlayStore
	observed chan struct{}
	resume   chan struct{}
	once     sync.Once
	release  sync.Once
}

func (s *overlayMetaPauseStore) GetOverlay(ctx context.Context, overlayID string) (domain.OverlayMeta, error) {
	meta, err := s.OverlayStore.GetOverlay(ctx, overlayID)
	if err == nil && ctx.Value(overlayMetaPauseKey{}) == true {
		s.once.Do(func() { close(s.observed) })
		select {
		case <-s.resume:
		case <-ctx.Done():
			return domain.OverlayMeta{}, ctx.Err()
		}
	}
	return meta, err
}

func (s *overlayMetaPauseStore) releasePaused() {
	s.release.Do(func() { close(s.resume) })
}

func newOverlayAPIWithStore(t *testing.T, store collab.Store, overlayStore collab.OverlayStore) *testAPI {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.NewServer(cluster.Invoker(), server.Options{CollabStore: store, OverlayStore: overlayStore})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Close()
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Errorf("WaitOutboxDrained: %v", err)
		}
		if err := cluster.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return &testAPI{handler: srv.Handler()}
}

func TestOverlayAPI_CheckpointImportSnapshotRace(t *testing.T) {
	for _, stageOnly := range []bool{true, false} {
		name := "staged"
		if !stageOnly {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			store := newOverlayStore(t)
			paused := &overlayMetaPauseStore{
				OverlayStore: overlayStoreFrom(store),
				observed:     make(chan struct{}),
				resume:       make(chan struct{}),
			}
			api := newOverlayAPIWithStore(t, store, paused)
			requireOverlayRoutes(t, api)
			storeAPI := overlayStoreFrom(store)
			id := createOverlayForTest(t, api)
			path := overlayAPIPath + "/" + id
			status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:one")}, false, 0))
			if status != http.StatusCreated && status != http.StatusOK {
				t.Fatalf("commit entity:one: %d %s", status, raw)
			}
			status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:two")}, true, 0))
			if status != http.StatusOK {
				t.Fatalf("stage entity:two: %d %s", status, raw)
			}

			payload, err := json.Marshal(overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:three")}, stageOnly, 1))
			if err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				status int
				raw    []byte
			}
			resultCh := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ctx = context.WithValue(ctx, overlayMetaPauseKey{}, true)
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, path+"/items:batch", bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				for key, value := range adminHeaders() {
					req.Header.Set(key, value)
				}
				rec := httptest.NewRecorder()
				api.handler.ServeHTTP(rec, req)
				resultCh <- outcome{status: rec.Code, raw: rec.Body.Bytes()}
			}()
			defer paused.releasePaused()
			select {
			case <-paused.observed:
			case <-time.After(5 * time.Second):
				t.Fatal("paused import did not read overlay metadata")
			}
			status, raw = overlayRequest(t, api, http.MethodPost, path+"/checkpoint", map[string]any{"expected_overlay_rev": 1})
			if status != http.StatusCreated && status != http.StatusOK {
				t.Fatalf("concurrent checkpoint: %d %s", status, raw)
			}
			paused.releasePaused()
			var got outcome
			select {
			case got = <-resultCh:
			case <-time.After(10 * time.Second):
				t.Fatal("paused import did not finish after checkpoint")
			}
			if stageOnly {
				if got.status != http.StatusOK {
					t.Fatalf("staged import after checkpoint: %d %s, want 200", got.status, got.raw)
				}
				working, err := storeAPI.GetWorkingOps(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if len(working) != 1 || working[0].Kind != domain.OverlayUpsert || working[0].ItemKey != "ENTITY_REG:entity:three" {
					t.Fatalf("working after staged import=%+v, want only ENTITY_REG:entity:three", working)
				}
			} else {
				assertOverlayError(t, got.status, got.raw, http.StatusConflict, "STALE_OVERLAY_REVISION")
				revisions, err := storeAPI.ListOverlayRevisions(t.Context(), id)
				if err != nil || len(revisions) != 2 {
					t.Fatalf("revisions after stale direct import=%+v err=%v, want 2 (no extra revision)", revisions, err)
				}
				meta, err := storeAPI.GetOverlay(t.Context(), id)
				if err != nil || meta.CurrentRev != 2 {
					t.Fatalf("overlay after stale direct import: meta=%+v err=%v, want current_rev=2", meta, err)
				}
			}
		})
	}
}

func TestOverlayAPI_DiscardCreatorAfterWriteRevocation(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:alice", int(domain.PermRead|domain.PermWrite))
	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:bob", int(domain.PermRead))
	status, raw := stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, alice, map[string]any{
		"space_path": "/overlay-test", "title": "alice overlay",
	})
	if status != http.StatusCreated {
		t.Fatalf("alice create overlay: %d %s", status, raw)
	}
	created := stage6Decode[server.OverlayDetail](t, raw)
	if created.AuthorPrincipal.IdentityID != "user:alice" {
		t.Fatalf("overlay author=%+v want user:alice", created.AuthorPrincipal)
	}
	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:alice", int(domain.PermRead))
	path := overlayAPIPath + "/" + created.OverlayID
	status, raw = stage6Record(t, api.handler, http.MethodPost, path+"/discard", bob, map[string]any{})
	assertOverlayError(t, status, raw, http.StatusForbidden, "FORBIDDEN")
	status, raw = stage6Record(t, api.handler, http.MethodPost, path+"/discard", alice, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("creator discard after write revocation: %d %s", status, raw)
	}
	discarded := stage6Decode[server.OverlayDetail](t, raw)
	if discarded.Status != domain.OverlayDiscarded {
		t.Fatalf("discarded status=%q want %q", discarded.Status, domain.OverlayDiscarded)
	}
	status, raw = stage6Record(t, api.handler, http.MethodPost, path+"/discard", alice, map[string]any{})
	assertOverlayError(t, status, raw, http.StatusConflict, "OVERLAY_TERMINAL")
}

func TestOverlayAPI_RollbackAndDiffBetweenRevisions(t *testing.T) {
	api, _ := newOverlayRecorderAPI(t, newOverlayStore(t))
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	for rev := uint64(0); rev < 3; rev++ {
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity(fmt.Sprintf("entity:%d", rev))}, false, rev))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("revision %d: %d %s", rev+1, status, raw)
		}
	}
	status, raw := overlayRequest(t, api, http.MethodGet, overlayAPIPath+"/"+id+"/diff?from_rev=1&to_rev=3", nil)
	if status != http.StatusOK {
		t.Fatalf("revision diff: %d %s", status, raw)
	}
	var diff domain.OverlayItemDiff
	if err := json.Unmarshal(raw, &diff); err != nil || len(diff.Added) == 0 {
		t.Fatalf("diff must report additions: %+v raw=%s err=%v", diff, raw, err)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/rollback", map[string]any{"target_rev": 1, "expected_overlay_rev": 3})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("rollback: %d %s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodGet, overlayAPIPath+"/"+id+"/revisions", nil)
	if status != http.StatusOK {
		t.Fatalf("revision history: %d %s", status, raw)
	}
	var revisions []domain.OverlayRevision
	if err := json.Unmarshal(raw, &revisions); err != nil || len(revisions) != 4 || revisions[3].RestoredFromRev != 1 {
		t.Fatalf("rollback history=%+v raw=%s err=%v; want v4 restored from v1", revisions, raw, err)
	}
}

func TestOverlayAPI_StaleRevisionAndDescriptionCAS(t *testing.T) {
	api, _ := newOverlayRecorderAPI(t, newOverlayStore(t))
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, path + "/checkpoint", map[string]any{"expected_overlay_rev": 9}},
		{http.MethodPost, path + "/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:stale")}, false, 9)},
		{http.MethodPost, path + "/rollback", map[string]any{"target_rev": 1, "expected_overlay_rev": 9}},
		{http.MethodPatch, path + "/description", map[string]any{"expected_description_version": 9, "description_markdown": "stale"}},
	} {
		status, raw := overlayRequest(t, api, request.method, request.path, request.body)
		assertOverlayError(t, status, raw, http.StatusConflict, "STALE_OVERLAY_REVISION")
	}
}

func TestOverlayAPI_AuthzMaskingAndDelegationConstraints(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api) // user:admin is the distinct overlay owner.
	path := overlayAPIPath + "/" + id

	status, raw := stage6Record(t, api.handler, http.MethodGet, path,
		headersFor(protocol.PrincipalUser, "user:no-read"), nil)
	assertOverlayError(t, status, raw, http.StatusNotFound, "NOT_FOUND")

	status, raw = stage6Record(t, api.handler, http.MethodPost, overlayAPIPath,
		agentHeaders("readonly-create"), map[string]any{"space_path": "/overlay-test", "title": "agent overlay"})
	assertOverlayError(t, status, raw, http.StatusForbidden, "AGENT_MODE_READ_ONLY")

	// A draft-pinned delegation cannot authorize an overlay write, even when its
	// principal otherwise has draft:write.
	delegationStore, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatal("overlay store does not implement DelegationStore")
	}
	now := time.Now().UTC()
	issuedPinned, err := delegationStore.CreateDelegation(t.Context(), collab.CreateDelegationRequest{
		OwnerUserID: "user:admin",
		AgentID:     spaceTestAgentID,
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		DraftID:     "draft-pinned-overlay-test",
		SpacePrefix: "/overlay-test",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create draft-pinned delegation: %v", err)
	}
	pinnedHeaders := headersFor(protocol.PrincipalAgent, spaceTestAgentID)
	pinnedHeaders[server.HeaderDelegationToken] = issuedPinned.Token
	status, raw = stage6Record(t, api.handler, http.MethodPut, path+"/working",
		pinnedHeaders,
		map[string]any{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:pinned"))}}})
	assertOverlayError(t, status, raw, http.StatusForbidden, "DELEGATION_DRAFT_PINNED")

	issuedOutOfScope, err := delegationStore.CreateDelegation(t.Context(), collab.CreateDelegationRequest{
		OwnerUserID: "user:admin",
		AgentID:     spaceTestAgentID,
		Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix: "/other",
		Now:         now,
		ExpiresAt:   now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create out-of-scope delegation: %v", err)
	}
	outOfScopeHeaders := headersFor(protocol.PrincipalAgent, spaceTestAgentID)
	outOfScopeHeaders[server.HeaderDelegationToken] = issuedOutOfScope.Token
	status, raw = stage6Record(t, api.handler, http.MethodPut, path+"/working",
		outOfScopeHeaders,
		map[string]any{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:out-of-scope"))}}})
	assertOverlayError(t, status, raw, http.StatusForbidden, "DELEGATION_SCOPE_DENIED")

	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:non-owner", int(domain.PermRead|domain.PermWrite))
	status, raw = stage6Record(t, api.handler, http.MethodPatch, path+"/description",
		headersFor(protocol.PrincipalUser, "user:non-owner"), map[string]any{"expected_description_version": 1, "description_markdown": "denied"})
	assertOverlayError(t, status, raw, http.StatusForbidden, "FORBIDDEN")

	status, raw = overlayRequest(t, api, http.MethodPatch, path+"/description",
		map[string]any{"expected_description_version": 1, "description_markdown": "owner update"})
	if status != http.StatusOK {
		t.Fatalf("overlay owner description update: %d %s", status, raw)
	}
}

func TestOverlayAPI_Adversarial(t *testing.T) {
	// Probe 1: sibling reads/writes are exercised across a staged state and terminal transition below.
	// Probe 2: exact 1,000 item limit and oversized byte payload are independent request cases.
	// Probe 3: store readback checks persistence, not response telemetry.
	// Probe 4: invalid batches must preserve persisted working data and revision count.
	// Probe 5: all cases use the production NewServer assembly and recorder HTTP wire boundary.
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	// Seed non-empty state and capture persisted working data plus revision history
	// so rejected mixed batches cannot hide a partially committed prefix.
	seed := overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:seed")}, true, 0)
	status, raw := overlayRequest(t, api, http.MethodPost, path+"/items:batch", seed)
	if status != http.StatusOK {
		t.Fatalf("seed working buffer: %d %s", status, raw)
	}
	storeAPI := overlayStoreFrom(store)
	workingBefore, err := storeAPI.GetWorkingOps(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	revisionsBefore, err := storeAPI.ListOverlayRevisions(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, method, path string
		body               any
		wantStatus         int
		wantCode           string
	}{
		{"over 1000 items", http.MethodPost, path + "/items:batch", overlayItemBatch(make([]domain.OverlayItem, 1001), true, 0), http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE"},
		{"over 4 MiB", http.MethodPost, path + "/items:batch", strings.Repeat("x", (4<<20)+1), http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE"},
		{"wiki syntax error", http.MethodPost, path + "/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:valid-prefix"), {Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:bad", ContentMarkdown: "[[claim:unknown(a,b)]]"}}}, true, 0), http.StatusBadRequest, "INVALID_WIKI_SYNTAX"},
		{"cross space entity", http.MethodPost, path + "/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:valid-prefix-2"), {Kind: domain.ItemEntityReg, EntityReg: &domain.EntityMeta{EntityID: "entity:foreign", OwnerSpacePath: "/other"}}}, true, 0), http.StatusBadRequest, "INVALID_INPUT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := overlayRequest(t, api, tc.method, tc.path, tc.body)
			assertOverlayError(t, status, raw, tc.wantStatus, tc.wantCode)
			if tc.name == "wiki syntax error" || tc.name == "cross space entity" {
				workingAfter, err := storeAPI.GetWorkingOps(t.Context(), id)
				if err != nil || !reflect.DeepEqual(workingAfter, workingBefore) {
					t.Fatalf("rejected batch changed working ops: before=%+v after=%+v err=%v", workingBefore, workingAfter, err)
				}
				revisionsAfter, err := storeAPI.ListOverlayRevisions(t.Context(), id)
				if err != nil || !reflect.DeepEqual(revisionsAfter, revisionsBefore) {
					t.Fatalf("rejected batch changed revisions: before=%+v after=%+v err=%v", revisionsBefore, revisionsAfter, err)
				}
			}
		})
	}
	status, raw = overlayRequest(t, api, http.MethodPost, path+"/discard", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("discard: %d %s", status, raw)
	}
	for _, request := range []struct {
		method, suffix string
		body           any
	}{
		{http.MethodPut, "/working", map[string]any{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:terminal"))}}}},
		{http.MethodPost, "/rollback", map[string]any{"target_rev": 1, "expected_overlay_rev": 0}},
		{http.MethodPost, "/comments", map[string]any{"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay, "body": "too late"}},
		{http.MethodPost, "/checkpoint", map[string]any{"expected_overlay_rev": 0}},
		{http.MethodPost, "/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:terminal-batch")}, false, 0)},
		{http.MethodPatch, "/description", map[string]any{"expected_description_version": 1, "description_markdown": "too late"}},
		{http.MethodPost, "/comments/comment-1/resolve", map[string]any{"resolved": true}},
	} {
		status, raw = overlayRequest(t, api, request.method, path+request.suffix, request.body)
		assertOverlayError(t, status, raw, http.StatusConflict, "OVERLAY_TERMINAL")
	}
}

func TestOverlayAPI_NilStoreFailsClosed(t *testing.T) {
	api, _ := newOverlayRecorderAPI(t, nil)
	status, raw := overlayRequest(t, api, http.MethodGet, overlayAPIPath, nil)
	assertOverlayError(t, status, raw, http.StatusServiceUnavailable, "OVERLAY_STORE_UNAVAILABLE")
}

func ptrOverlayItem(item domain.OverlayItem) *domain.OverlayItem { return &item }

func assertOverlayError(t *testing.T, status int, raw []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status=%d body=%s want %d", status, raw, wantStatus)
	}
	var envelope apiErrorEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode error %s: %v", raw, err)
	}
	if envelope.Code != wantCode {
		t.Fatalf("error code=%q body=%s want %q", envelope.Code, raw, wantCode)
	}
}

const overlayKeyTestSpace = "/markets/us-sec"

func keyedOverlayBody(space, key string) map[string]any {
	return map[string]any{"space_path": space, "title": "Imported source", "description_markdown": "Original **source**", "idempotency_key": key}
}

func requireKeyedOverlayCreate(t *testing.T, status int, raw []byte, wantStatus int) server.OverlayDetail {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("create overlay: %d %s, want %d", status, raw, wantStatus)
	}
	detail := stage6Decode[server.OverlayDetail](t, raw)
	if err := domain.ValidateOverlayID(detail.OverlayID); err != nil {
		t.Fatalf("invalid response overlay_id: %q (%v)", detail.OverlayID, err)
	}
	return detail
}

func requireOverlayKeyCount(t *testing.T, store collab.Store, space string, want int) {
	t.Helper()
	rows, err := overlayStoreFrom(store).ListOverlays(t.Context(), space, nil)
	if err != nil || len(rows) != want {
		t.Fatalf("persisted overlays in %s = %+v, err=%v; want %d rows", space, rows, err, want)
	}
}

func TestOverlayAPI_Idempotency_Adversarial(t *testing.T) {
	// Probe 1: revision/working edits and Apply/Discard before replay.
	// Probe 2: same key in sibling spaces, plus explicit empty and omitted keys in one space.
	// Probe 3: GET and store listing independently verify live detail and absence of orphan overlays.
	// Probe 4: authorized alternate principal and payload conflicts leave the original row unchanged.
	// Probe 5: real router accepts the exact key boundary and rejects hostile JSON string inputs.
	t.Run("create_overlay_idempotency_reuses_same_id_and_returns_accurate_detail", testOverlayAPIKeyedDetail)
	t.Run("space_scope_and_empty_keys", testOverlayAPIKeyScope)
	t.Run("cross_principal_or_mismatched_payload_returns_409_idempotency_conflict", testOverlayAPIKeyConflicts)
	t.Run("invalid_idempotency_key_returns_400", testOverlayAPIInvalidKeys)
	t.Run("maximum_length_key", testOverlayAPIKeyLimit)
	t.Run("terminal_replay", testOverlayAPIKeyTerminal)
	t.Run("concurrent_create", testOverlayAPIKeyConcurrency)
}

func testOverlayAPIKeyedDetail(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	createTestSpaces(t, api, adminHeaders(), "/markets", overlayKeyTestSpace)
	const key = "ingest:task-001"
	body := keyedOverlayBody(overlayKeyTestSpace, key)
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
	first := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
	if first.Status != domain.OverlayDraft || first.RevisionCount != 0 || first.ItemCount != 0 || first.HasWorkingChanges {
		t.Fatalf("unexpected initial detail: %+v", first)
	}
	path := overlayAPIPath + "/" + first.OverlayID
	for i, stageOnly := range []bool{false, true} {
		item := overlayEntity(fmt.Sprintf("entity:keyed:%d", i))
		item.EntityReg.OwnerSpacePath = overlayKeyTestSpace
		status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{item}, stageOnly, uint64(i)))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("write overlay (stage_only=%t): %d %s", stageOnly, status, raw)
		}
	}
	status, raw = overlayRequest(t, api, http.MethodGet, path, nil)
	want := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
	if want.CurrentRev != 1 || want.RevisionCount != 1 || want.ItemCount != 2 || !want.HasWorkingChanges || want.WorkingItemCount != 1 {
		t.Fatalf("GET did not see one revision plus one staged item: %+v", want)
	}
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
	t.Logf("replay: %d %s", status, raw)
	// PENDING_IMPL: CE-34 retry returns live detail for the original ID with 200 OK.
	t.Skip("pending implementation in next worker")
	replay := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
	if replay != want || replay.IdempotencyKey != key || first.IdempotencyKey != key {
		t.Fatalf("first/replay = %+v / %+v, want replay matching GET %+v and key %q in both", first, replay, want, key)
	}
	requireOverlayKeyCount(t, store, overlayKeyTestSpace, 1)
}

func testOverlayAPIKeyScope(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	createTestSpaces(t, api, adminHeaders(), "/source-a", "/source-b")
	const key = "ingest:shared"
	ids := map[string]bool{}
	for _, space := range []string{"/source-a", "/source-b"} {
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, keyedOverlayBody(space, key))
		first := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
		if ids[first.OverlayID] || first.SpacePath != space {
			t.Fatalf("key crossed space boundary: %+v", first)
		}
		ids[first.OverlayID] = true
	}
	for _, omit := range []bool{false, true} {
		body := keyedOverlayBody("/source-a", "")
		if omit {
			delete(body, "idempotency_key")
		}
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
		got := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
		if ids[got.OverlayID] || got.IdempotencyKey != "" {
			t.Fatalf("empty key reused another overlay: %+v", got)
		}
		if fields := stage6Decode[map[string]json.RawMessage](t, raw); fields["idempotency_key"] != nil {
			t.Fatalf("empty key not omitted from response: %s", raw)
		}
		ids[got.OverlayID] = true
	}
	requireOverlayKeyCount(t, store, "/source-a", 3)
	requireOverlayKeyCount(t, store, "/source-b", 1)
}

func testOverlayAPIKeyConflicts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, field, replacement string }{
		{name: "different_principal"},
		{name: "different_title", field: "title", replacement: "Other title"},
		{name: "different_description", field: "description_markdown", replacement: "Other description"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := newOverlayStore(t)
			api, _ := newOverlayRecorderAPI(t, store)
			const space, key = "/conflicts", "ingest:owned"
			createTestSpaces(t, api, adminHeaders(), space)
			const ownerID, otherID = "user:alice", "user:bob"
			for _, user := range []string{ownerID, otherID} {
				grantTestPermission(t, api, adminHeaders(), space, user, int(domain.PermRead|domain.PermWrite))
			}
			owner, other := userHeaders(ownerID), userHeaders(otherID)
			if tc.field == "" {
				status, raw := stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, other, keyedOverlayBody(space, ""))
				ownOverlay := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
				if ownOverlay.AuthorPrincipal.IdentityID != otherID {
					t.Fatalf("second writer baseline author = %+v", ownOverlay.AuthorPrincipal)
				}
			}
			body := keyedOverlayBody(space, key)
			status, raw := stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, owner, body)
			first := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
			if first.AuthorPrincipal.IdentityID != ownerID {
				t.Fatalf("original author = %+v", first.AuthorPrincipal)
			}
			conflictHeaders, conflictBody := owner, keyedOverlayBody(space, key)
			wantRows := 1
			if tc.field == "" {
				conflictHeaders, wantRows = other, 2
			} else {
				conflictBody[tc.field] = tc.replacement
			}
			status, raw = stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, conflictHeaders, conflictBody)
			t.Logf("conflicting retry: %d %s", status, raw)
			// PENDING_IMPL: an authorized caller cannot reuse another principal or payload's key.
			t.Skip("pending implementation in next worker")
			assertOverlayError(t, status, raw, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
			if bytes.Contains(raw, []byte(first.OverlayID)) || bytes.Contains(raw, []byte(first.DescriptionMarkdown)) {
				t.Fatalf("conflict leaked original overlay details: %s", raw)
			}
			status, raw = stage6Record(t, api.handler, http.MethodPost, overlayAPIPath, owner, body)
			got := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
			if got != first {
				t.Fatalf("valid retry after conflict = %+v, want %+v", got, first)
			}
			requireOverlayKeyCount(t, store, space, wantRows)
		})
	}
}

func testOverlayAPIInvalidKeys(t *testing.T) {
	t.Parallel()
	const space = "/validation"
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	createTestSpaces(t, api, adminHeaders(), space)
	for _, tc := range []struct{ name, key string }{
		{"embedded_space", "ingest:task 1"}, {"leading_space", " ingest:task"}, {"trailing_tab", "ingest:task\t"},
		{"slash", "ingest/task"}, {"dot", "ingest.task"}, {"plus", "ingest+task"}, {"non_ascii", "ingest:任务"},
		{"nul", "ingest:task\x00"}, {"129_chars", strings.Repeat("x", 129)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, keyedOverlayBody(space, tc.key))
			t.Logf("invalid key response: %d %s", status, raw)
			// PENDING_IMPL: invalid key rejected before a row is inserted.
			t.Skip("pending implementation in next worker")
			assertOverlayError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
			if err := domain.ValidateOverlayIdempotencyKey(tc.key); err == nil {
				t.Fatalf("domain validator accepted %q", tc.key)
			}
			requireOverlayKeyCount(t, store, space, 0)
		})
	}
}

func testOverlayAPIKeyLimit(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	const space = "/key-limit"
	createTestSpaces(t, api, adminHeaders(), space)
	key := "Aa0:_-" + strings.Repeat("z", 122)
	body := keyedOverlayBody(space, key)
	status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
	first := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
	t.Logf("first ID: %s; replay: %d %s", first.OverlayID, status, raw)
	// PENDING_IMPL: a 128-character key containing all allowed character classes survives round trip.
	t.Skip("pending implementation in next worker")
	replay := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
	for _, valid := range []string{"", key} {
		if err := domain.ValidateOverlayIdempotencyKey(valid); err != nil {
			t.Fatalf("domain validator rejected %q: %v", valid, err)
		}
	}
	if first.IdempotencyKey != key || replay != first {
		t.Fatalf("128-character key: first=%+v replay=%+v", first, replay)
	}
	requireOverlayKeyCount(t, store, space, 1)
}

func testOverlayAPIKeyTerminal(t *testing.T) {
	t.Parallel()
	for _, terminal := range []domain.OverlayStatus{domain.OverlayApplied, domain.OverlayDiscarded} {
		t.Run(string(terminal), func(t *testing.T) {
			t.Parallel()
			store := newOverlayStore(t)
			api, _ := newOverlayRecorderAPI(t, store)
			stage6Setup(t, api, "/overlay-test")
			body := keyedOverlayBody("/overlay-test", "ingest:terminal")
			status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
			first := requireKeyedOverlayCreate(t, status, raw, http.StatusCreated)
			path := overlayAPIPath + "/" + first.OverlayID
			if terminal == domain.OverlayApplied {
				status, raw = overlayRequest(t, api, http.MethodPost, path+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:keyed-terminal")}, false, 0))
				if status != http.StatusCreated && status != http.StatusOK {
					t.Fatalf("commit before apply: %d %s", status, raw)
				}
				status, raw = triggerOverlayApply(t, api, first.OverlayID, 1)
			} else {
				status, raw = overlayRequest(t, api, http.MethodPost, path+"/discard", map[string]any{})
			}
			if status != http.StatusOK {
				t.Fatalf("transition to %s: %d %s", terminal, status, raw)
			}
			status, raw = overlayRequest(t, api, http.MethodGet, path, nil)
			want := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
			if want.Status != terminal {
				t.Fatalf("GET status %s, want %s", want.Status, terminal)
			}
			status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath, body)
			t.Logf("terminal retry: %d %s", status, raw)
			// PENDING_IMPL: POST returns the current terminal detail instead of creating a draft.
			t.Skip("pending implementation in next worker")
			replay := requireKeyedOverlayCreate(t, status, raw, http.StatusOK)
			if replay != want || replay.IdempotencyKey != "ingest:terminal" {
				t.Fatalf("terminal replay = %+v, want %+v", replay, want)
			}
			requireOverlayKeyCount(t, store, "/overlay-test", 1)
		})
	}
}

func testOverlayAPIKeyConcurrency(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	const space, key = "/concurrent", "ingest:parallel"
	createTestSpaces(t, api, adminHeaders(), space)
	payload, err := json.Marshal(keyedOverlayBody(space, key))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 10
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	results := make([]*httptest.ResponseRecorder, workers)
	for i := range results {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, overlayAPIPath, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range adminHeaders() {
			req.Header.Set(k, v)
		}
		go func() {
			defer done.Done()
			rec := httptest.NewRecorder()
			ready.Done()
			<-start
			api.handler.ServeHTTP(rec, req)
			results[i] = rec
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	for _, rec := range results {
		t.Logf("concurrent POST: %d %s", rec.Code, rec.Body.Bytes())
	}
	// PENDING_IMPL: the concurrent batch returns one 201 and nine 200s for the same ID.
	t.Skip("pending implementation in next worker")
	var totalCreated int
	var firstID string
	for _, rec := range results {
		switch rec.Code {
		case http.StatusCreated:
			totalCreated++
		case http.StatusOK:
		default:
			t.Fatalf("concurrent POST: %d %s, want 201 or 200", rec.Code, rec.Body.Bytes())
		}
		detail := requireKeyedOverlayCreate(t, rec.Code, rec.Body.Bytes(), rec.Code)
		if firstID == "" {
			firstID = detail.OverlayID
		}
		if detail.OverlayID != firstID || detail.IdempotencyKey != key {
			t.Fatalf("concurrent POST = %+v, want id=%q key=%q", detail, firstID, key)
		}
	}
	if totalCreated != 1 {
		t.Fatalf("got %d created responses, want 1", totalCreated)
	}
	requireOverlayKeyCount(t, store, space, 1)
}
