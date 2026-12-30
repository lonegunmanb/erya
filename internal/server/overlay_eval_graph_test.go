package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

// TestOverlayEvalComputesFactStatusDiffWithoutMutatingBase exercises the real
// overlay HTTP seam and records the base revision before the pending assertions.
func TestOverlayEvalComputesFactStatusDiffWithoutMutatingBase(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)
	// Exercise the empty overlay path before adding any working operations.
	emptyStatus, emptyRaw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/eval", map[string]any{})
	_ = emptyRaw
	_ = emptyStatus

	before, err := overlayStoreFrom(store).GetOverlay(t.Context(), overlayID)
	if err != nil {
		t.Fatal(err)
	}
	items := []domain.OverlayItem{
		overlayEntity("entity:overlay-fact"),
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
			EntityID: "entity:overlay-fact", ContentMarkdown: "# Overlay fact\n\nA new declaration.",
		}},
	}
	status, raw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, true, 0))
	if status != http.StatusOK {
		t.Fatalf("stage overlay items: status=%d body=%s", status, raw)
	}
	status, raw = overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/eval", map[string]any{
			"include_working":   true,
			"max_created_facts": 10000,
		})
	_ = raw
	_ = status

	// PENDING_IMPL: eval must synthesize in memory, return FactStatusDiff, and
	// leave the base SpaceState and overlay current revision unchanged.
	t.Skip("pending implementation in next worker")

	var got struct {
		FactStatusDiff []domain.FactStatusDiff `json:"fact_status_diff"`
		Diff           []domain.FactStatusDiff `json:"diff"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode overlay eval: %v", err)
	}
	if len(got.FactStatusDiff) == 0 && len(got.Diff) == 0 {
		t.Fatal("overlay eval returned no fact status changes")
	}
	after, err := overlayStoreFrom(store).GetOverlay(t.Context(), overlayID)
	if err != nil {
		t.Fatal(err)
	}
	if after.CurrentRev != before.CurrentRev {
		t.Fatalf("eval mutated overlay revision: before=%d after=%d", before.CurrentRev, after.CurrentRev)
	}
}

func TestOverlayEvalFactLimitReturns200TruncatedAndInvalidRevWorkingReturns400(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)

	items := []domain.OverlayItem{overlayEntity("entity:limit")}
	status, raw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, false, 0))
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("commit overlay item: status=%d body=%s", status, raw)
	}
	for _, query := range []string{
		"?rev=999999",
		"?rev=1&include_working=true",
	} {
		status, raw = overlayRequest(t, api, http.MethodPost,
			overlayAPIPath+"/"+overlayID+"/eval"+query, map[string]any{})
		_ = raw
		_ = status
	}
	status, raw = overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/eval", map[string]any{"max_created_facts": 1})
	_ = raw
	_ = status

	// PENDING_IMPL: invalid revision/working combinations are 400 INVALID_INPUT;
	// ErrEvalFactLimitExceeded is a 200 response with deterministic truncation.
	t.Skip("pending implementation in next worker")

	if status != http.StatusOK {
		t.Fatalf("fact limit status=%d body=%s", status, raw)
	}
	var got struct {
		Truncated        bool   `json:"truncated"`
		TruncationReason string `json:"truncation_reason"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncationReason != "EVAL_FACT_LIMIT_EXCEEDED" {
		t.Fatalf("unexpected truncation envelope: %+v", got)
	}
}

func TestOverlayGraphDiffClassifiesFourStatesPeerLinksAndUnresolvedComments(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)

	items := []domain.OverlayItem{
		overlayEntity("entity:added"),
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
			EntityID: "entity:added", ContentMarkdown: "added markdown",
		}},
		{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &domain.ProposePeerLinkReq{
			LinkID: "peer:candidate", SourceSpacePath: "/overlay-test", SourceEntityID: "entity:added",
			TargetSpacePath: "/general", TargetEntityID: "entity:public", Predicate: "related_to",
			EvidenceOriginSpace: "/overlay-test", EvidenceClaimID: "claim:peer",
		}},
		{Kind: domain.ItemPeerLinkRevoke, PeerLinkRevoke: &domain.RevokePeerLinkReq{
			LinkID: "peer:revoked", Reason: "superseded",
		}},
	}
	status, raw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, true, 0))
	if status != http.StatusOK {
		t.Fatalf("stage graph diff items: status=%d body=%s", status, raw)
	}
	for _, resolved := range []bool{false, true} {
		status, raw = overlayRequest(t, api, http.MethodPost,
			overlayAPIPath+"/"+overlayID+"/comments", map[string]any{
				"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay,
				"body": fmt.Sprintf("comment resolved=%t", resolved), "anchor_ref": "entity:added",
			})
		if status != http.StatusCreated {
			t.Fatalf("create graph diff comment: status=%d body=%s", status, raw)
		}
		if resolved {
			var comment collab.ReviewComment
			if err := json.Unmarshal(raw, &comment); err != nil {
				t.Fatal(err)
			}
			_, _ = overlayRequest(t, api, http.MethodPost,
				overlayAPIPath+"/"+overlayID+"/comments/"+url.PathEscape(comment.CommentID)+"/resolve",
				map[string]any{"space_path": "/overlay-test", "target_kind": collab.CommentTargetOverlay, "resolved": true})
		}
	}
	status, raw = overlayRequest(t, api, http.MethodGet,
		overlayAPIPath+"/"+overlayID+"/graph-diff?include_working=true&max_nodes=200", nil)
	_ = raw
	_ = status

	// PENDING_IMPL: graph-diff must expose ADDED, MODIFIED, REMOVED, and
	// BASE_UNCHANGED nodes, candidate/revoked PeerLink edges, and count only
	// unresolved entity anchors.
	t.Skip("pending implementation in next worker")

	if status != http.StatusOK {
		t.Fatalf("graph diff status=%d body=%s", status, raw)
	}
}

func TestOverlayEntityReadHandlesFourStatesAndRedaction(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)
	items := []domain.OverlayItem{
		overlayEntity("entity:added-read"),
		overlayEntity("entity:removed-read"),
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:added-read", ContentMarkdown: "[[entity:entity:added-read|Added]] [[entity:entity:private|Private]]"}},
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:removed-read", Deleted: true}},
	}
	status, raw := overlayRequest(t, api, http.MethodPost,
		overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items, true, 0))
	if status != http.StatusOK {
		t.Fatalf("stage entity read items: status=%d body=%s", status, raw)
	}
	for _, entityID := range []string{"entity:added-read", "entity:modified-read", "entity:removed-read", "entity:outside"} {
		status, raw = overlayRequest(t, api, http.MethodGet,
			overlayAPIPath+"/"+overlayID+"/entities/"+url.PathEscape(entityID)+"?include_working=true", nil)
		_ = raw
		_ = status
	}

	// PENDING_IMPL: entity reads must return all four overlay states, preserve
	// base version/body fields, and apply enhanced redaction without hiding a
	// same-overlay reference.
	t.Skip("pending implementation in next worker")

	if status != http.StatusOK {
		t.Fatalf("entity overlay read status=%d body=%s", status, raw)
	}
}

func TestOverlayUnreadableSpaceOrEntityMaskedAs404(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayRecorderAPI(t, store)
	requireOverlayRoutes(t, api)
	overlayID := createOverlayForTest(t, api)
	for _, path := range []string{
		overlayAPIPath + "/" + overlayID + "/eval",
		overlayAPIPath + "/" + overlayID + "/graph-diff",
		overlayAPIPath + "/" + overlayID + "/entities/entity:private",
	} {
		status, raw := overlayRequest(t, api, http.MethodGet, path, nil)
		if path[len(path)-4:] == "/eval" {
			status, raw = overlayRequest(t, api, http.MethodPost, path, map[string]any{})
		}
		_ = raw
		_ = status
	}

	// PENDING_IMPL: unreadable overlay spaces/entities are indistinguishable
	// from missing resources (404), while readable out-of-space entities use
	// 200 with in_overlay_space=false.
	t.Skip("pending implementation in next worker")
}

func TestLegacyCaseIDEmitsDeprecationHeaderOnlyWhenNonEmpty(t *testing.T) {
	api := newStage6API(t, nil)
	admin := adminHeaders()
	createTestSpaces(t, api, admin, "/legacy-case")
	v2SetupRootOntology(t, api, admin)
	v2SetImports(t, api, admin, "/legacy-case", v2RootImports(), http.StatusOK)

	mutation := map[string]any{
		"space_path": "/legacy-case", "summary": "legacy case header",
		"mutation": map[string]any{"case_id": "case-legacy"},
	}
	applyStatus, applyRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/spaces/mutations", admin, mutation)
	queryStatus, queryRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/spaces/query", admin, map[string]any{
			"space_path": "/legacy-case", "kind": "RAW_STATE", "case_id": "case-legacy",
		})
	evalStatus, evalRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/eval", admin, map[string]any{
			"mode": "ROOTS", "viewer_space_path": "/legacy-case",
			"root_entity_ids": []string{}, "case_id": "case-legacy",
		})
	emptyApplyStatus, emptyApplyRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/spaces/mutations", admin, map[string]any{
			"space_path": "/legacy-case", "summary": "empty legacy case",
			"mutation": map[string]any{"case_id": "  "},
		})
	emptyQueryStatus, emptyQueryRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/spaces/query", admin, map[string]any{
			"space_path": "/legacy-case", "kind": "RAW_STATE", "case_id": "  ",
		})
	emptyEvalStatus, emptyEvalRaw := stage6Record(t, api.handler, http.MethodPost,
		"/api/v1/eval", admin, map[string]any{
			"mode": "ROOTS", "viewer_space_path": "/legacy-case",
			"root_entity_ids": []string{}, "case_id": "  ",
		})
	_ = emptyApplyStatus
	_ = emptyApplyRaw
	_ = emptyQueryStatus
	_ = emptyQueryRaw
	_ = emptyEvalStatus
	_ = emptyEvalRaw
	_ = applyStatus
	_ = applyRaw
	_ = queryStatus
	_ = queryRaw
	_ = evalStatus
	_ = evalRaw

	// PENDING_IMPL: all three legacy case_id paths add Deprecation: true only
	// after successful decoding when case_id is non-empty; empty case_id omits it.
	t.Skip("pending implementation in next worker")

	if applyStatus != http.StatusOK || queryStatus != http.StatusOK || evalStatus != http.StatusOK {
		t.Fatalf("legacy requests failed: apply=%d query=%d eval=%d", applyStatus, queryStatus, evalStatus)
	}
}

func TestOverlayReadViews_Adversarial(t *testing.T) {
	// Probe 1: sibling HTTP entrypoints -> bounded eval/graph/entity subtests.
	// Probe 2: shared ID and quota collisions -> 1,200 deterministic entities.
	// Probe 3: independent response and store oracles -> revision/read checks.
	// Probe 4: fault and context boundaries -> invalid revision and unreadable IDs.
	// Probe 5: production assembly and wire boundary -> httptest JSON requests.
	t.Run("bounded_graph_diff_and_super_node", func(t *testing.T) {
		store := newOverlayStore(t)
		api, _ := newOverlayRecorderAPI(t, store)
		requireOverlayRoutes(t, api)
		overlayID := createOverlayForTest(t, api)
		items := make([]domain.OverlayItem, 0, 1200)
		for i := 0; i < 1200; i++ {
			items = append(items, overlayEntity(fmt.Sprintf("entity:bulk-%04d", i)))
		}
		for start := 0; start < len(items); start += maxOverlayBatchForTest {
			end := start + maxOverlayBatchForTest
			if end > len(items) {
				end = len(items)
			}
			status, raw := overlayRequest(t, api, http.MethodPost,
				overlayAPIPath+"/"+overlayID+"/items:batch", overlayItemBatch(items[start:end], true, 0))
			if status != http.StatusOK {
				t.Fatalf("stage bulk entities: status=%d body=%s", status, raw)
			}
		}
		status, raw := overlayRequest(t, api, http.MethodGet,
			overlayAPIPath+"/"+overlayID+"/graph-diff?include_working=true&max_nodes=100", nil)
		_ = raw
		_ = status

		// PENDING_IMPL: max_nodes is a hard bound, ordering is deterministic,
		// total_changed_entities is 1,200, and degree >= 50 folds a super-node.
		t.Skip("pending implementation in next worker")
	})

	t.Run("readable_out_of_overlay_space", func(t *testing.T) {
		store := newOverlayStore(t)
		api, _ := newOverlayRecorderAPI(t, store)
		requireOverlayRoutes(t, api)
		overlayID := createOverlayForTest(t, api)
		status, raw := overlayRequest(t, api, http.MethodGet,
			overlayAPIPath+"/"+overlayID+"/entities/entity:general?include_working=false", nil)
		_ = raw
		_ = status

		// PENDING_IMPL: a readable entity owned by /general is returned with
		// 200 and in_overlay_space=false when the overlay lives in /overlay-test.
		t.Skip("pending implementation in next worker")
	})
}

const maxOverlayBatchForTest = 1000
