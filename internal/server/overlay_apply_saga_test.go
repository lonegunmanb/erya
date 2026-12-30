package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

// overlayApplyFixture establishes a real API, space, overlay, and immutable
// checkpoint so each assertion reaches the production HTTP boundary.
// faultRecordingInvoker is an independent oracle for Saga failure boundaries.
// failAfter lets the underlying actor commit before the transport reports an error,
// modelling a crash after Step 3's durable mutation.
type faultRecordingInvoker struct {
	inner      relay.ActorInvoker
	failType   string
	failAfter  bool
	armed      bool
	beforeFail func()
	mu         sync.Mutex
	calls      []actorCall
}

func (f *faultRecordingInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, actorCall{actorType: actorType, actorID: actorID, method: method})
	shouldFail := f.armed && method == f.failType
	if shouldFail {
		f.armed = false
	}
	beforeFail := f.beforeFail
	f.mu.Unlock()
	if shouldFail && !f.failAfter {
		if beforeFail != nil {
			beforeFail()
		}
		return nil, errors.New("injected " + method + " failure")
	}
	response, err := f.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	if err != nil {
		return response, err
	}
	if shouldFail {
		return response, errors.New("injected post-commit " + method + " failure")
	}
	return response, nil
}

func faultOverlayFixture(t *testing.T, checkpoint []domain.OverlayItem, failType string, failAfter bool) (*testAPI, collab.Store, *faultRecordingInvoker, string) {
	t.Helper()
	store := newOverlayStore(t)
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	spy := &faultRecordingInvoker{inner: cluster.Invoker(), failType: failType, failAfter: failAfter}
	srv, err := server.NewServer(spy, server.Options{CollabStore: store, OverlayStore: overlayStoreFrom(store)})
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
	api := &testAPI{handler: srv.Handler(), cluster: cluster}
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	if len(checkpoint) > 0 {
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch(checkpoint, false, 0))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("checkpoint overlay items: %d %s", status, raw)
		}
	}
	spy.mu.Lock()
	spy.calls = nil
	spy.armed = true
	spy.mu.Unlock()
	return api, store, spy, id
}

func overlayApplyFixture(t *testing.T, checkpoint []domain.OverlayItem) (*testAPI, collab.Store, *recordingInvoker, string) {
	t.Helper()
	store := newOverlayStore(t)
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
	api := &testAPI{handler: srv.Handler(), cluster: cluster}
	requireOverlayRoutes(t, api)
	id := createOverlayForTest(t, api)
	if len(checkpoint) != 0 {
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/items:batch", overlayItemBatch(checkpoint, false, 0))
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("checkpoint overlay items: %d %s", status, raw)
		}
	}
	invoker.reset()
	return api, store, invoker, id
}

func overlayRequestAs(t *testing.T, api *testAPI, headers map[string]string, method, path string, body any) (int, []byte) {
	t.Helper()
	return stage6Record(t, api.handler, method, path, headers, body)
}

func triggerOverlayApply(t *testing.T, api *testAPI, id string, expectedRev uint64) (int, []byte) {
	t.Helper()
	return triggerOverlayApplyAs(t, api, adminHeaders(), id, expectedRev, "")
}

func triggerOverlayApplyAs(t *testing.T, api *testAPI, headers map[string]string, id string, expectedRev uint64, operationID string) (int, []byte) {
	t.Helper()
	body := map[string]any{"expected_overlay_rev": expectedRev}
	if operationID != "" {
		body["operation_id"] = operationID
	}
	return overlayRequestAs(t, api, headers, http.MethodPost, overlayAPIPath+"/"+id+"/apply", body)
}

func overlayApplyRouteRegistered(t *testing.T, api *testAPI, id string) bool {
	t.Helper()
	routes, ok := api.handler.(chi.Routes)
	if !ok {
		t.Fatalf("NewServer handler does not expose chi routes")
	}
	return routes.Match(chi.NewRouteContext(), http.MethodPost, overlayAPIPath+"/"+id+"/apply")
}

func skipPendingApplyRoute(t *testing.T, api *testAPI, id string) {
	t.Helper()
	if !overlayApplyRouteRegistered(t, api, id) {
		t.Fatalf("apply route not registered for overlay %s", id)
	}
}

func countSpaceMutations(invoker *recordingInvoker) int {
	invoker.mu.Lock()
	defer invoker.mu.Unlock()
	count := 0
	for _, call := range invoker.calls {
		if call.actorType == "SpaceActor" && call.method == "ApplyMutation" {
			count++
		}
	}
	return count
}

func TestOverlayApply_CommitsEntireOverlayInSingleSpaceMutation(t *testing.T) {
	items := make([]domain.OverlayItem, 0, 351)
	for i := range 50 {
		items = append(items, overlayEntity(fmt.Sprintf("entity:apply:%02d", i)))
	}
	relatedTo := spaceTerm("related_to", domain.TermPredicate, []domain.RoleDef{
		{Name: "left", EntityKind: "person"},
		{Name: "right", EntityKind: "person"},
	}, false)
	relatedTo.OriginSpace = "/overlay-test"
	items = append(items, domain.OverlayItem{Kind: domain.ItemTermDef, TermDef: &relatedTo})
	items = append(items, domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
		EntityID: "entity:apply:00", ContentMarkdown: "saga acceptance wiki",
	}})
	for i := range 75 {
		obsID := fmt.Sprintf("obs:apply:%02d", i)
		items = append(items,
			domain.OverlayItem{Kind: domain.ItemObservation, Observation: &domain.Observation{ID: obsID, SpacePath: "/overlay-test", SourceID: "source:apply", SourceKind: domain.SourceDirectRecord, Excerpt: "overlay evidence", Author: adminPrincipal}},
			domain.OverlayItem{Kind: domain.ItemMention, Mention: &domain.ScopedMention{ID: obsID + ":left", ObsID: obsID, EntityKind: "person", SurfaceText: "left"}},
			domain.OverlayItem{Kind: domain.ItemMention, Mention: &domain.ScopedMention{ID: obsID + ":right", ObsID: obsID, EntityKind: "person", SurfaceText: "right"}},
			domain.OverlayItem{Kind: domain.ItemClaim, Claim: &domain.Claim{ID: "claim:" + obsID, ObsID: obsID, Predicate: "related_to", ArgMentionIDs: []string{obsID + ":left", obsID + ":right"}, Polarity: domain.PolarityPositive, Author: adminPrincipal}},
			domain.OverlayItem{Kind: domain.ItemMentionLink, MentionLink: &domain.MentionLink{ID: "link:" + obsID, ObsID: obsID, LeftMentionID: obsID + ":left", RightMentionID: obsID + ":right", Kind: domain.MentionPossiblySame, Author: adminPrincipal}},
		)
	}
	api, store, invoker, id := overlayApplyFixture(t, items)
	status, raw := triggerOverlayApply(t, api, id, 1)
	skipPendingApplyRoute(t, api, id)
	if status != http.StatusOK {
		t.Fatalf("apply overlay: %d %s", status, raw)
	}
	meta, err := overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.Status != domain.OverlayApplied || meta.AppliedRevisionID == 0 {
		t.Fatalf("overlay terminal state = %+v, err=%v", meta, err)
	}
	saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil || saga.Phase != collab.OverlaySagaCompleted || saga.AppliedRevisionID == 0 {
		t.Fatalf("completed saga = %+v, err=%v", saga, err)
	}
	if got := countSpaceMutations(invoker); got != 1 {
		t.Fatalf("SpaceActor.ApplyMutation calls = %d, want exactly 1", got)
	}
}

func TestOverlayApply_WikiOnlyAndDeletedWikiSkipEmptySpaceMutation(t *testing.T) {
	items := []domain.OverlayItem{
		overlayEntity("entity:wiki-only"), overlayEntity("entity:wiki-deleted"),
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:wiki-only", ContentMarkdown: "live"}},
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:wiki-deleted", Deleted: true}},
	}
	api, store, invoker, id := overlayApplyFixture(t, items)
	status, raw := triggerOverlayApply(t, api, id, 1)
	skipPendingApplyRoute(t, api, id)
	if status != http.StatusOK {
		t.Fatalf("apply wiki-only overlay: %d %s", status, raw)
	}
	meta, err := overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.Status != domain.OverlayApplied || meta.AppliedRevisionID != 0 {
		t.Fatalf("wiki-only overlay = %+v, err=%v", meta, err)
	}
	if got := countSpaceMutations(invoker); got != 0 {
		t.Fatalf("wiki-only SpaceActor.ApplyMutation calls = %d, want 0", got)
	}
}

func TestOverlayApply_StaleWorkingBufferAndPrincipleCardRejectedBeforeStep1(t *testing.T) {
	t.Run("stale revision", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, []domain.OverlayItem{overlayEntity("entity:stale")})
		status, raw := triggerOverlayApply(t, api, id, 0)
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusConflict, server.ErrCodeStaleOverlayRevision, raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("stale request mutated space %d times", got)
		}
	})
	t.Run("uncommitted working buffer", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		status, raw := overlayRequest(t, api, http.MethodPut, overlayAPIPath+"/"+id+"/working", map[string]any{
			"ops": []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: ptrOverlayItem(overlayEntity("entity:working-uncommitted"))}},
		})
		if status != http.StatusOK {
			t.Fatalf("put working buffer: %d %s", status, raw)
		}
		status, raw = triggerOverlayApply(t, api, id, 0)
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusConflict, "OVERLAY_HAS_UNCOMMITTED_WORKING", raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("working-buffer request mutated space %d times", got)
		}
	})
	t.Run("principle card", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, []domain.OverlayItem{{
			Kind:          domain.ItemPrincipleCard,
			PrincipleCard: &domain.PrincipleCard{ID: "principle:unsupported", Title: "Unsupported", AllowedPurposes: []string{"test"}, Lifecycle: domain.PrincipleCandidate},
		}})
		status, raw := triggerOverlayApply(t, api, id, 1)
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusUnprocessableEntity, "PRINCIPLE_CARD_APPLY_UNSUPPORTED", raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("principle-card request mutated space %d times", got)
		}
	})
}

func TestOverlayApply_DelegationRequiresWikiPublishAndReviewRequiredBlocksNonOwner(t *testing.T) {
	t.Run("draft-write delegation is denied even with matching prefix", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		setAgentCeiling(t, api, "agent:overlay-bot", domain.PermAll, []string{"/overlay-test"})
		setSpaceAgentMode(t, api, "/overlay-test", domain.AgentModeAutopilot)
		_, delegationRaw := mustDelegationResponse(t, api, collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite)
		delegation := stage6Decode[collab.IssuedDelegation](t, delegationRaw)

		status, raw := triggerOverlayApplyAs(t, api, delegatedAgentHeaders("agent:overlay-bot", delegation.Token), id, 0, "delegated-draft-write")
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusForbidden, server.ErrCodeDelegationScopeDenied, raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("draft:write delegation mutated space %d times", got)
		}
	})

	t.Run("delegation prefix mismatch is denied before Step 1", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		setAgentCeiling(t, api, "agent:wrong-prefix", domain.PermAll, []string{"/other"})
		_, delegationRaw := mustDelegationResponseWithPrefix(t, api, "agent:wrong-prefix", "/other", collab.DelegationScopeDraftRead, collab.DelegationScopeWikiPublish)
		delegation := stage6Decode[collab.IssuedDelegation](t, delegationRaw)
		status, raw := triggerOverlayApplyAs(t, api, delegatedAgentHeaders("agent:wrong-prefix", delegation.Token), id, 0, "delegated-wrong-prefix")
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusForbidden, server.ErrCodeDelegationScopeDenied, raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("wrong-prefix delegation mutated space %d times", got)
		}
	})

	t.Run("review-required non-owner", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		setSpaceAgentMode(t, api, "/overlay-test", domain.AgentModeReviewRequired)
		grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:reviewer", int(domain.PermRead|domain.PermWrite))
		status, raw := overlayRequestAs(t, api, userHeaders("user:reviewer"), http.MethodPost, overlayAPIPath+"/"+id+"/apply", map[string]any{"expected_overlay_rev": 0})
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusForbidden, server.ErrCodeOverlayReviewRequired, raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("review-required request mutated space %d times", got)
		}
	})

	t.Run("wiki-publish delegation and owner success are deterministic", func(t *testing.T) {
		api, _, _, id := overlayApplyFixture(t, nil)
		setAgentCeiling(t, api, "agent:overlay-publisher", domain.PermAll, []string{"/overlay-test"})
		setSpaceAgentMode(t, api, "/overlay-test", domain.AgentModeAutopilot)
		_, issuedRaw := mustDelegationResponseWithAgent(t, api, "agent:overlay-publisher", collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish)
		issued := stage6Decode[collab.IssuedDelegation](t, issuedRaw)
		status, raw := triggerOverlayApplyAs(t, api, delegatedAgentHeaders("agent:overlay-publisher", issued.Token), id, 0, "delegated-publisher")
		skipPendingApplyRoute(t, api, id)
		if status != http.StatusOK {
			t.Fatalf("wiki:publish delegation apply: %d %s", status, raw)
		}
	})
}

func mustDelegationResponse(t *testing.T, api *testAPI, scopes ...collab.DelegationScope) (int, []byte) {
	t.Helper()
	return mustDelegationResponseWithAgent(t, api, "agent:overlay-bot", scopes...)
}

func mustDelegationResponseWithAgent(t *testing.T, api *testAPI, agent string, scopes ...collab.DelegationScope) (int, []byte) {
	t.Helper()
	return mustDelegationResponseWithPrefix(t, api, agent, "/overlay-test", scopes...)
}

func mustDelegationResponseWithPrefix(t *testing.T, api *testAPI, agent, prefix string, scopes ...collab.DelegationScope) (int, []byte) {
	t.Helper()
	status, raw := overlayRequest(t, api, http.MethodPost, "/api/v1/auth/delegations", server.DelegationCreateReq{
		AgentID: agent, Scopes: scopes, SpacePrefix: prefix, TTLSeconds: 3600,
	})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("create overlay delegation: %d %s", status, raw)
	}
	return status, raw
}

func TestInboxOverlay_MarshalJSONCleanFields(t *testing.T) {
	count := 2
	item := server.InboxItem{
		Kind: server.InboxOverlay, SpacePath: "/overlay-test", OverlayID: "ov_0123456789ab",
		Title: "Review me", CurrentRev: 3, DescriptionExcerpt: "excerpt", ChangeSummary: "summary",
		UnresolvedCommentCount: &count,
		TargetEntityIDs:        nil, PendingLedgerAdds: nil, RetractLinks: nil,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"kind", "space_path", "overlay_id", "title", "current_rev", "description_excerpt", "change_summary", "unresolved_comment_count"} {
		if _, ok := wire[key]; !ok {
			t.Fatalf("missing overlay wire field %q: %s", key, raw)
		}
	}
	for _, key := range []string{"target_entity_ids", "pending_ledger_adds", "retract_links"} {
		if value, ok := wire[key]; ok {
			t.Fatalf("irrelevant overlay field %q serialized as %s", key, value)
		}
	}
	var decoded server.InboxItem
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.OverlayID != item.OverlayID || decoded.CurrentRev != item.CurrentRev {
		t.Fatalf("overlay identity/revision did not round-trip: %+v err=%v", decoded, err)
	}
}

func TestInboxOverlay_AggregatesCleanlyAndClearsAfterApplyOrDiscard(t *testing.T) {
	for _, terminal := range []string{"apply", "discard"} {
		t.Run(terminal, func(t *testing.T) {
			api, _, _, id := overlayApplyFixture(t, []domain.OverlayItem{overlayEntity("entity:inbox")})
			status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/submit-review", map[string]any{})
			if status != http.StatusOK {
				t.Fatalf("submit overlay for review: %d %s", status, raw)
			}
			status, raw = overlayRequest(t, api, http.MethodGet, "/api/v1/inbox?kind=OVERLAY", nil)
			if status != http.StatusOK {
				t.Fatalf("overlay inbox: %d %s", status, raw)
			}
			var payload struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("decode overlay inbox: %v (%s)", err, raw)
			}
			if len(payload.Items) != 1 {
				t.Fatalf("overlay inbox returned %d items: %s", len(payload.Items), raw)
			}
			assertOverlayInboxCard(t, payload.Items[0], id)
			status, raw = overlayRequest(t, api, http.MethodGet, "/api/v1/inbox?kind=OVERLAY&entity_id=entity:inbox", nil)
			if status != http.StatusOK {
				t.Fatalf("overlay entity filter: %d %s", status, raw)
			}
			var entityFiltered struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(raw, &entityFiltered); err != nil || len(entityFiltered.Items) != 1 {
				t.Fatalf("entity filter returned %d items: %s (err=%v)", len(entityFiltered.Items), raw, err)
			}
			status, raw = overlayRequest(t, api, http.MethodGet, "/api/v1/inbox?kind=OVERLAY&entity_id=entity:absent", nil)
			if status != http.StatusOK {
				t.Fatalf("overlay nonmatching entity filter: %d %s", status, raw)
			}
			var noEntity struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(raw, &noEntity); err != nil || noEntity.Items == nil || len(noEntity.Items) != 0 {
				t.Fatalf("nonmatching entity filter returned %s (err=%v)", raw, err)
			}

			if terminal == "apply" {
				status, raw = triggerOverlayApply(t, api, id, 1)
				skipPendingApplyRoute(t, api, id)
				if status != http.StatusOK {
					t.Fatalf("apply review overlay: %d %s", status, raw)
				}
			} else {
				status, raw = overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/discard", map[string]any{"expected_overlay_rev": 1})
				if status != http.StatusOK && status != http.StatusNoContent {
					t.Fatalf("discard review overlay: %d %s", status, raw)
				}
			}
			assertInboxEmpty(t, api, "OVERLAY")
		})
	}
}

func assertOverlayInboxCard(t *testing.T, raw json.RawMessage, id string) {
	t.Helper()
	var item map[string]json.RawMessage
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatalf("decode overlay inbox item: %v", err)
	}
	var got server.InboxItem
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode typed overlay inbox item: %v", err)
	}
	if got.Kind != server.InboxOverlay || got.OverlayID != id || got.Title == "" || got.CurrentRev == 0 || got.UnresolvedCommentCount == nil {
		t.Fatalf("incomplete overlay card: %+v", got)
	}
	for _, key := range []string{"kind", "space_path", "overlay_id", "title", "current_rev", "description_excerpt", "change_summary", "unresolved_comment_count"} {
		if _, ok := item[key]; !ok {
			t.Fatalf("overlay card missing %q: %s", key, raw)
		}
	}
	for _, key := range []string{"target_entity_ids", "pending_ledger_adds", "retract_links"} {
		if value, ok := item[key]; ok && string(value) == "null" {
			t.Fatalf("overlay card has irrelevant null array %q: %s", key, raw)
		}
	}
}

func assertInboxEmpty(t *testing.T, api *testAPI, kind string) {
	t.Helper()
	status, raw := overlayRequest(t, api, http.MethodGet, "/api/v1/inbox?kind="+kind, nil)
	if status != http.StatusOK {
		t.Fatalf("inbox after terminal action: %d %s", status, raw)
	}
	var payload struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode inbox after terminal action: %v", err)
	}
	if payload.Items == nil || len(payload.Items) != 0 {
		t.Fatalf("terminal overlay remains in inbox: %s", raw)
	}
}

func TestOverlayApply_Adversarial(t *testing.T) {
	// Probe 1: Step 3 crash/replay plus sibling apply invocation.
	// Probe 2: same-Wiki conflict versus unrelated base drift.
	// Probe 3: independent actor mutation counts and persisted saga reload.
	// Probe 4: replay after a simulated Step 3 failure and terminal idempotency.
	// Probe 5: HTTP JSON boundary and nil OverlayStore Inbox degradation.
	t.Run("step three crash resume and duplicate replay", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, []domain.OverlayItem{
			overlayEntity("entity:resume"),
			{Kind: domain.ItemObservation, Observation: &domain.Observation{ID: "obs:resume", SpacePath: "/overlay-test", SourceID: "source:resume", SourceKind: domain.SourceDirectRecord, Excerpt: "resume", Author: adminPrincipal}},
		})
		if !overlayApplyRouteRegistered(t, api, id) {
			t.Fatalf("apply route not registered for overlay %s", id)
		}
		status, raw := triggerOverlayApply(t, api, id, 1)
		if status != http.StatusOK && status != http.StatusInternalServerError {
			t.Fatalf("first apply: %d %s", status, raw)
		}
		status, raw = triggerOverlayApply(t, api, id, 1)
		if status != http.StatusOK {
			t.Fatalf("replayed apply: %d %s", status, raw)
		}
		saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
		if err != nil || saga.Phase != collab.OverlaySagaCompleted {
			t.Fatalf("replayed saga = %+v, err=%v", saga, err)
		}
		if got := countSpaceMutations(invoker); got != 1 {
			t.Fatalf("replayed SpaceActor.ApplyMutation calls = %d, want 1", got)
		}
	})
	t.Run("soft drift and same wiki conflict", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, []domain.OverlayItem{overlayEntity("entity:drift"), {Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
			EntityID: "entity:drift", BaseVersion: 1, ContentMarkdown: "overlay content",
		}}})
		if !overlayApplyRouteRegistered(t, api, id) {
			t.Fatalf("apply route not registered for overlay %s", id)
		}
		if _, err := store.PutWikiDocument(t.Context(), 0, collab.WikiDocument{
			EntityID: "entity:drift", ContentMarkdown: "base content", AuthorPrincipal: adminPrincipal, Summary: "base",
		}); err != nil {
			t.Fatalf("seed base wiki: %v", err)
		}
		// Advance an unrelated base row: this is soft drift and must remain applyable.
		v2ApplyMutation(t, api, adminHeaders(), "/overlay-test", "unrelated base drift", domain.WriteMutation{
			Observations: []domain.Observation{{ID: "obs:unrelated", SpacePath: "/overlay-test", SourceID: "source:drift", SourceKind: domain.SourceDirectRecord, Excerpt: "unrelated", Author: adminPrincipal}},
		}, http.StatusOK)
		status, raw := triggerOverlayApply(t, api, id, 1)
		if status != http.StatusOK {
			t.Fatalf("soft-drift apply: %d %s", status, raw)
		}
		saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
		if err != nil || !saga.SoftDrift {
			t.Fatalf("soft-drift saga = %+v, err=%v", saga, err)
		}
		if got := countSpaceMutations(invoker); got != 1 {
			t.Fatalf("soft-drift mutation calls = %d, want 1", got)
		}

		// A second overlay with a same-Wiki base change must conflict before Saga creation.
		secondAPI, secondStore, secondInvoker, secondID := overlayApplyFixture(t, []domain.OverlayItem{
			overlayEntity("entity:drift"),
			{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{EntityID: "entity:drift", BaseVersion: 1, ContentMarkdown: "conflict"}},
		})
		if _, err := secondStore.PutWikiDocument(t.Context(), 0, collab.WikiDocument{
			EntityID: "entity:drift", ContentMarkdown: "base v1", AuthorPrincipal: adminPrincipal, Summary: "base v1",
		}); err != nil {
			t.Fatalf("seed second base wiki: %v", err)
		}
		if _, err := secondStore.PutWikiDocument(t.Context(), 1, collab.WikiDocument{
			EntityID: "entity:drift", ContentMarkdown: "base v2", AuthorPrincipal: adminPrincipal, Summary: "base v2",
		}); err != nil {
			t.Fatalf("seed second conflicting wiki: %v", err)
		}
		v2ApplyMutation(t, secondAPI, adminHeaders(), "/overlay-test", "same wiki drift", domain.WriteMutation{
			Observations: []domain.Observation{{ID: "obs:same-wiki", SpacePath: "/overlay-test", SourceID: "source:drift", SourceKind: domain.SourceDirectRecord, Excerpt: "same wiki drift", Author: adminPrincipal}},
		}, http.StatusOK)
		secondInvoker.reset()
		status, raw = triggerOverlayApply(t, secondAPI, secondID, 1)
		if status != http.StatusConflict {
			t.Fatalf("same-Wiki conflict: %d %s", status, raw)
		}
		assertAPIError(t, status, http.StatusConflict, "OVERLAY_CONFLICT", raw)
		assertNoApplySaga(t, secondStore, secondID)
		if got := countSpaceMutations(secondInvoker); got != 0 {
			t.Fatalf("same-Wiki conflict mutated space %d times", got)
		}
	})
	t.Run("step two failure and post-step-three failure boundaries", func(t *testing.T) {
		t.Run("registration failure is FAILED with zero applied revision", func(t *testing.T) {
			api, store, spy, id := faultOverlayFixture(t, []domain.OverlayItem{overlayEntity("entity:register-fail")}, "RegisterEntity", false)
			if !overlayApplyRouteRegistered(t, api, id) {
				t.Fatalf("apply route not registered for overlay %s", id)
			}
			status, raw := triggerOverlayApply(t, api, id, 1)
			if status < http.StatusInternalServerError {
				t.Fatalf("registration failure status=%d body=%s", status, raw)
			}
			saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
			if err != nil || saga.Phase != collab.OverlaySagaFailed || saga.AppliedRevisionID != 0 {
				t.Fatalf("registration failure saga=%+v err=%v", saga, err)
			}
			spy.mu.Lock()
			defer spy.mu.Unlock()
			for _, call := range spy.calls {
				if call.actorType == "SpaceActor" && call.method == "ApplyMutation" {
					t.Fatalf("registration failure reached SpaceActor: %+v", spy.calls)
				}
			}
		})
		t.Run("post-mutation failure resumes without duplicate mutation", func(t *testing.T) {
			api, store, spy, id := faultOverlayFixture(t, []domain.OverlayItem{
				overlayEntity("entity:post-mutation-fail"),
				{Kind: domain.ItemObservation, Observation: &domain.Observation{ID: "obs:post-mutation-fail", SpacePath: "/overlay-test", SourceID: "source:post-mutation-fail", SourceKind: domain.SourceDirectRecord, Excerpt: "post-mutation", Author: adminPrincipal}},
			}, "ApplyMutation", true)
			if !overlayApplyRouteRegistered(t, api, id) {
				t.Fatalf("apply route not registered for overlay %s", id)
			}
			status, raw := triggerOverlayApply(t, api, id, 1)
			if status < http.StatusInternalServerError {
				t.Fatalf("post-mutation failure status=%d body=%s", status, raw)
			}
			saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
			if err != nil || saga.Phase == collab.OverlaySagaFailed || saga.AppliedRevisionID == 0 {
				t.Fatalf("post-mutation failure rolled back saga=%+v err=%v", saga, err)
			}
			status, raw = triggerOverlayApply(t, api, id, 1)
			if status != http.StatusOK {
				t.Fatalf("post-mutation retry status=%d body=%s", status, raw)
			}
			saga, err = overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
			if err != nil || saga.Phase != collab.OverlaySagaCompleted {
				t.Fatalf("post-mutation retry saga=%+v err=%v", saga, err)
			}
			if got := faultSpaceMutationCalls(spy); got != 1 {
				t.Fatalf("post-mutation retry ApplyMutation calls=%d want 1", got)
			}
		})
	})
	t.Run("nil overlay store inbox degradation", func(t *testing.T) {
		store := newOverlayStore(t)
		api := newStage6APIWithOptions(t, server.Options{CollabStore: &pureCollabStoreDecorator{Store: store}})
		stage6Setup(t, api, "/overlay-test")
		status, raw := overlayRequest(t, api, http.MethodGet, "/api/v1/inbox", nil)
		if status != http.StatusOK {
			t.Fatalf("inbox without overlay store: %d %s", status, raw)
		}
		var payload struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode inbox without overlay store: %v", err)
		}
		if payload.Items == nil {
			t.Fatalf("inbox without overlay store returned null items: %s", raw)
		}
		for _, item := range payload.Items {
			var kind struct {
				Kind server.InboxKind `json:"kind"`
			}
			if err := json.Unmarshal(item, &kind); err != nil {
				t.Fatal(err)
			}
			if kind.Kind == server.InboxOverlay {
				t.Fatalf("nil overlay store produced OVERLAY item: %s", item)
			}
		}
	})
}

func TestOverlayApply_PreconditionsHaveZeroStepOneSideEffects(t *testing.T) {
	t.Run("missing expected revision", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, []domain.OverlayItem{overlayEntity("entity:missing-rev")})
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/apply", map[string]any{"operation_id": "missing-rev"})
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("missing revision mutated space %d times", got)
		}
	})
	t.Run("nil overlay store returns service unavailable", func(t *testing.T) {
		store := newOverlayStore(t)
		api := newStage6APIWithOptions(t, server.Options{CollabStore: &pureCollabStoreDecorator{Store: store}})
		stage6Setup(t, api, "/overlay-test")
		path := overlayAPIPath + "/ov_000000000000/apply"
		if routes, ok := api.handler.(chi.Routes); !ok || !routes.Match(chi.NewRouteContext(), http.MethodPost, path) {
			t.Fatalf("apply route not registered for %s", path)
		}
		status, raw := overlayRequest(t, api, http.MethodPost, path, map[string]any{"expected_overlay_rev": 0})
		assertAPIError(t, status, http.StatusServiceUnavailable, server.ErrCodeOverlayStoreUnavailable, raw)
	})
	t.Run("unreadable overlay is anti-enumeration 404", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		status, raw := overlayRequestAs(t, api, userHeaders("user:outsider"), http.MethodPost, overlayAPIPath+"/"+id+"/apply", map[string]any{"expected_overlay_rev": 0})
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusNotFound, "NOT_FOUND", raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("unreadable overlay mutated space %d times", got)
		}
	})
	t.Run("terminal overlay is rejected before saga", func(t *testing.T) {
		api, store, invoker, id := overlayApplyFixture(t, nil)
		status, raw := overlayRequest(t, api, http.MethodPost, overlayAPIPath+"/"+id+"/discard", map[string]any{"expected_overlay_rev": 0})
		if status != http.StatusOK && status != http.StatusNoContent {
			t.Fatalf("discard fixture: %d %s", status, raw)
		}
		status, raw = triggerOverlayApply(t, api, id, 0)
		skipPendingApplyRoute(t, api, id)
		assertAPIError(t, status, http.StatusConflict, server.ErrCodeOverlayTerminal, raw)
		assertNoApplySaga(t, store, id)
		if got := countSpaceMutations(invoker); got != 0 {
			t.Fatalf("terminal overlay mutated space %d times", got)
		}
	})
}

func TestOverlayApply_SagaFailureBoundaryPersistsNoRollback(t *testing.T) {
	_, store, _, id := overlayApplyFixture(t, []domain.OverlayItem{overlayEntity("entity:saga-failure")})
	overlays := overlayStoreFrom(store)
	started := collab.OverlayApplySaga{OverlayID: id, OperationID: "op-failure", SpacePath: "/overlay-test", OverlayRev: 1, Phase: collab.OverlaySagaStarted, CreatedAt: "2026-01-01T00:00:00Z"}
	if err := overlays.UpsertOverlayApplySaga(t.Context(), started); err != nil {
		t.Fatal(err)
	}
	failed := started
	failed.Phase = collab.OverlaySagaFailed
	failed.LastError = "registration failed"
	if err := overlays.UpsertOverlayApplySaga(t.Context(), failed); err != nil {
		t.Fatal(err)
	}
	got, err := overlays.GetOverlayApplySaga(t.Context(), id)
	if err != nil || got.Phase != collab.OverlaySagaFailed || got.AppliedRevisionID != 0 {
		t.Fatalf("pre-mutation failure saga = %+v, err=%v", got, err)
	}
	mutated := got
	mutated.Phase = collab.OverlaySagaSpaceMutated
	mutated.AppliedRevisionID = 42
	mutated.LastError = ""
	if err := overlays.UpsertOverlayApplySaga(t.Context(), mutated); err != nil {
		t.Fatal(err)
	}
	staleRetry := mutated
	staleRetry.Phase = collab.OverlaySagaFailed
	staleRetry.AppliedRevisionID = 0
	staleRetry.LastError = "late step-2 error"
	_ = overlays.UpsertOverlayApplySaga(t.Context(), staleRetry)
	got, err = overlays.GetOverlayApplySaga(t.Context(), id)
	if err != nil || got.Phase != collab.OverlaySagaSpaceMutated || got.AppliedRevisionID != 42 {
		t.Fatalf("post-mutation saga rolled back: %+v, err=%v", got, err)
	}
}

func TestOverlayApply_RecoveryRequiresCurrentWriteAuthorization(t *testing.T) {
	items := []domain.OverlayItem{
		overlayEntity("entity:auth-recovery"),
		{Kind: domain.ItemObservation, Observation: &domain.Observation{
			ID: "obs:auth-recovery", SpacePath: "/overlay-test", SourceID: "source:auth-recovery",
			SourceKind: domain.SourceDirectRecord, Excerpt: "authorized mutation", Author: adminPrincipal,
		}},
		{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
			EntityID: "entity:auth-recovery", ContentMarkdown: "protected wiki content",
		}},
	}
	api, store, spy, id := faultOverlayFixture(t, items, "ApplyMutation", true)
	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:overlay-publisher",
		int(domain.PermRead|domain.PermWrite|domain.PermGovern))

	operationID := "qc001-recovery-auth"
	status, raw := triggerOverlayApplyAs(t, api, userHeaders("user:overlay-publisher"), id, 1, operationID)
	if status < http.StatusInternalServerError {
		t.Fatalf("drive saga to SPACE_MUTATED status=%d body=%s", status, raw)
	}
	saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil || saga.Phase != collab.OverlaySagaSpaceMutated || saga.AppliedRevisionID == 0 {
		t.Fatalf("post-Step-3 saga=%+v err=%v", saga, err)
	}
	if _, err := store.GetWikiDocument(t.Context(), "entity:auth-recovery", 0); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("wiki document should not exist before Step 4: err=%v", err)
	}
	appliedRev := saga.AppliedRevisionID
	mutationCalls := faultSpaceMutationCalls(spy)

	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:overlay-publisher", int(domain.PermRead))
	status, raw = triggerOverlayApplyAs(t, api, userHeaders("user:overlay-publisher"), id, 1, operationID)
	assertAPIError(t, status, http.StatusForbidden, server.ErrCodeOverlayReviewRequired, raw)
	if _, err := store.GetWikiDocument(t.Context(), "entity:auth-recovery", 0); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("unauthorized recovery added wiki document version: err=%v", err)
	}
	deniedSaga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil || deniedSaga.Phase != collab.OverlaySagaSpaceMutated || deniedSaga.AppliedRevisionID != appliedRev {
		t.Fatalf("unauthorized recovery altered resumable saga=%+v err=%v", deniedSaga, err)
	}
	if got := faultSpaceMutationCalls(spy); got != mutationCalls {
		t.Fatalf("unauthorized recovery invoked SpaceActor.ApplyMutation: got %d want %d", got, mutationCalls)
	}

	grantTestPermission(t, api, adminHeaders(), "/overlay-test", "user:overlay-publisher",
		int(domain.PermRead|domain.PermWrite|domain.PermGovern))
	status, raw = triggerOverlayApplyAs(t, api, userHeaders("user:overlay-publisher"), id, 1, operationID)
	if status != http.StatusOK {
		t.Fatalf("authorized recovery status=%d body=%s", status, raw)
	}
	recovered, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil || recovered.Phase != collab.OverlaySagaCompleted || recovered.AppliedRevisionID != appliedRev {
		t.Fatalf("authorized recovery saga=%+v err=%v", recovered, err)
	}
	doc, err := store.GetWikiDocument(t.Context(), "entity:auth-recovery", 0)
	if err != nil || doc.Version != 1 || doc.ContentMarkdown != "protected wiki content" {
		t.Fatalf("authorized recovery wiki=%+v err=%v", doc, err)
	}
	if got := faultSpaceMutationCalls(spy); got != mutationCalls {
		t.Fatalf("authorized recovery re-ran Step 3: ApplyMutation calls=%d want %d", got, mutationCalls)
	}
	meta, err := overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.Status != domain.OverlayApplied || meta.AppliedRevisionID != appliedRev {
		t.Fatalf("authorized recovery overlay=%+v err=%v", meta, err)
	}
}

func TestOverlayApply_UnrelatedRevisionDoesNotAdvanceSaga(t *testing.T) {
	items := []domain.OverlayItem{
		overlayEntity("entity:qc002"),
		{Kind: domain.ItemObservation, Observation: &domain.Observation{
			ID: "obs:overlay-qc002", SpacePath: "/overlay-test", SourceID: "source:overlay-qc002",
			SourceKind: domain.SourceDirectRecord, Excerpt: "overlay mutation", Author: adminPrincipal,
		}},
	}
	api, store, spy, id := faultOverlayFixture(t, items, "ApplyMutation", false)
	var unrelatedOnce sync.Once
	var unrelatedRevID uint64
	spy.mu.Lock()
	spy.beforeFail = func() {
		unrelatedOnce.Do(func() {
			v2ApplyMutation(t, api, adminHeaders(), "/overlay-test", "unrelated concurrent mutation", domain.WriteMutation{
				Observations: []domain.Observation{{
					ID: "obs:unrelated-qc002", SpacePath: "/overlay-test", SourceID: "source:unrelated-qc002",
					SourceKind: domain.SourceDirectRecord, Excerpt: "unrelated concurrent", Author: adminPrincipal,
				}},
			}, http.StatusOK)
			for _, rev := range overlayApplySpaceState(t, api).Revisions {
				if rev.Summary == "unrelated concurrent mutation" {
					unrelatedRevID = rev.RevID
					break
				}
			}
		})
	}
	spy.mu.Unlock()

	status, raw := triggerOverlayApply(t, api, id, 1)
	if status < http.StatusInternalServerError {
		t.Fatalf("pre-commit failure with unrelated advance status=%d body=%s", status, raw)
	}
	if unrelatedRevID == 0 {
		t.Fatal("unrelated mutation did not produce a revision")
	}
	failedSaga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil {
		t.Fatalf("load saga after failed attempt: %v", err)
	}
	if failedSaga.Phase == collab.OverlaySagaSpaceMutated ||
		failedSaga.Phase == collab.OverlaySagaWikiAndLinksApplied ||
		failedSaga.Phase == collab.OverlaySagaCompleted ||
		failedSaga.AppliedRevisionID != 0 {
		t.Fatalf("unrelated revision advanced saga: %+v (unrelated rev %d)", failedSaga, unrelatedRevID)
	}
	afterFailure := overlayApplySpaceState(t, api)
	if _, exists := afterFailure.Ledger.Observations["obs:overlay-qc002"]; exists {
		t.Fatal("overlay mutation appeared despite pre-commit failure")
	}
	if _, exists := afterFailure.Ledger.Observations["obs:unrelated-qc002"]; !exists {
		t.Fatal("unrelated mutation missing after failure")
	}

	status, raw = triggerOverlayApply(t, api, id, 1)
	if status != http.StatusOK {
		t.Fatalf("retry Apply status=%d body=%s", status, raw)
	}
	saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if err != nil || saga.Phase != collab.OverlaySagaCompleted || saga.AppliedRevisionID == 0 {
		t.Fatalf("completed retry saga=%+v err=%v", saga, err)
	}
	if saga.AppliedRevisionID == unrelatedRevID {
		t.Fatalf("saga reported unrelated revision %d as applied", unrelatedRevID)
	}
	meta, err := overlayStoreFrom(store).GetOverlay(t.Context(), id)
	if err != nil || meta.Status != domain.OverlayApplied || meta.AppliedRevisionID != saga.AppliedRevisionID {
		t.Fatalf("overlay after retry=%+v err=%v", meta, err)
	}
	finalState := overlayApplySpaceState(t, api)
	overlayObs, exists := finalState.Ledger.Observations["obs:overlay-qc002"]
	if !exists || overlayObs.Excerpt != "overlay mutation" {
		t.Fatalf("overlay mutation missing after retry: %+v", overlayObs)
	}
	if _, exists := finalState.Ledger.Observations["obs:unrelated-qc002"]; !exists {
		t.Fatal("unrelated mutation was lost during retry")
	}
	var appliedRevision *domain.Revision
	for i := range finalState.Revisions {
		if finalState.Revisions[i].RevID == saga.AppliedRevisionID {
			appliedRevision = &finalState.Revisions[i]
			break
		}
	}
	if appliedRevision == nil {
		t.Fatalf("applied revision %d not found in space history", saga.AppliedRevisionID)
	}
	if !slices.Contains(appliedRevision.AddedObsIDs, "obs:overlay-qc002") {
		t.Fatalf("applied revision %d does not contain overlay mutation: %+v", saga.AppliedRevisionID, appliedRevision)
	}
	if slices.Contains(appliedRevision.AddedObsIDs, "obs:unrelated-qc002") {
		t.Fatalf("applied revision %d matches unrelated mutation: %+v", saga.AppliedRevisionID, appliedRevision)
	}
}

func overlayApplySpaceState(t *testing.T, api *testAPI) *domain.SpaceState {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", adminHeaders(), map[string]any{
		"space_path": "/overlay-test",
		"kind":       space.QueryRawState,
	}, http.StatusOK)
	resp := stage6Decode[space.QuerySpaceResp](t, raw)
	if resp.State == nil {
		t.Fatalf("RAW_STATE missing for /overlay-test: %+v", resp)
	}
	return resp.State
}

func faultSpaceMutationCalls(spy *faultRecordingInvoker) int {
	spy.mu.Lock()
	defer spy.mu.Unlock()
	count := 0
	for _, call := range spy.calls {
		if call.actorType == "SpaceActor" && call.method == "ApplyMutation" {
			count++
		}
	}
	return count
}

func assertNoApplySaga(t *testing.T, store collab.Store, id string) {
	t.Helper()
	saga, err := overlayStoreFrom(store).GetOverlayApplySaga(t.Context(), id)
	if !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("unexpected Apply saga for %s: %+v err=%v", id, saga, err)
	}
}
