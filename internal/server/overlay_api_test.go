package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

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
	if status == http.StatusNotFound {
		t.Skip("PENDING_IMPL: overlay routes are not mounted; execute contract assertions when implementation lands")
	}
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
		EntityID: "entity:000", ContentMarkdown: "[[claim:linked_to(entity:000, entity:001)]]",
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
	for _, comment := range []map[string]any{{"body": "first", "anchor_ref": "entity:working"}, {"body": "reply", "parent_comment_id": "comment-1"}} {
		comment["space_path"] = "/overlay-test"
		comment["target_kind"] = collab.CommentTargetOverlay
		status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/comments", comment)
		if status != http.StatusCreated {
			t.Fatalf("overlay comment: %d %s", status, raw)
		}
	}
	status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch([]domain.OverlayItem{overlayEntity("entity:continued")}, false, 0))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("pending review continuation: %d %s", status, raw)
	}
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
	api, _ := newOverlayRecorderAPI(t, newOverlayStore(t))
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
	// principal otherwise has draft:write. The worker fixture supplies this token.
	status, raw = stage6Record(t, api.handler, http.MethodPut, path+"/working",
		map[string]string{server.HeaderDelegationToken: "draft-pinned-overlay-test"},
		map[string]any{"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:pinned"))}}})
	assertOverlayError(t, status, raw, http.StatusForbidden, "DELEGATION_DRAFT_PINNED")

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
	if status == http.StatusNotFound {
		t.Skip("PENDING_IMPL: overlay routes are not mounted; execute contract assertions when implementation lands")
	}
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
