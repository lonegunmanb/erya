package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const overlayViewSpace = "/overlay-test"

func newOverlayViewAPI(t *testing.T, store collab.Store, overlays collab.OverlayStore) (*testAPI, *recordingInvoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	invoker := &recordingInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(invoker, server.Options{CollabStore: store, OverlayStore: overlays})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return &testAPI{cluster: cluster, handler: srv.Handler()}, invoker
}

type overlayViewResponse struct {
	status     int
	body       []byte
	registered bool
}

func overlayViewRequest(t *testing.T, api *testAPI, method, path string, headers map[string]string, body any) overlayViewResponse {
	t.Helper()
	status, raw := stage6Record(t, api.handler, method, path, headers, body)
	router, ok := api.handler.(chi.Routes)
	if !ok {
		t.Fatal("NewServer did not return its chi router")
	}
	return overlayViewResponse{status: status, body: raw, registered: router.Match(chi.NewRouteContext(), method, strings.SplitN(path, "?", 2)[0])}
}

func (r overlayViewResponse) requireStatus(t *testing.T, want int) {
	t.Helper()
	if r.status != want {
		t.Fatalf("status=%d want %d: %s", r.status, want, r.body)
	}
}

// PENDING_IMPL: check registration independently of the recorded response.
// The production router and handlers can both return JSON NOT_FOUND.
func (r overlayViewResponse) skipUnwired(t *testing.T) {
	t.Helper()
	if !r.registered {
		r.requireStatus(t, http.StatusNotFound)
		t.Skip("pending implementation in next worker")
	}
}

func overlayViewBatch(t *testing.T, api *testAPI, path string, rev uint64, stage bool, items []domain.OverlayItem) {
	t.Helper()
	want := http.StatusCreated
	if stage {
		want = http.StatusOK
	}
	overlayViewRequest(t, api, http.MethodPost, path+"/items:batch", adminHeaders(), overlayItemBatch(items, stage, rev)).requireStatus(t, want)
}

func overlayViewReadBase(t *testing.T, api *testAPI, kind space.QueryKind) space.QuerySpaceResp {
	t.Helper()
	body := v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", adminHeaders(),
		map[string]any{"space_path": overlayViewSpace, "kind": kind}, http.StatusOK)
	return stage6Decode[space.QuerySpaceResp](t, body)
}

func overlayViewBaseState(t *testing.T, api *testAPI) *domain.SpaceState {
	t.Helper()
	state := overlayViewReadBase(t, api, space.QueryRawState).State
	if state == nil || state.SpacePath != overlayViewSpace || state.NextRevID == 0 {
		t.Fatalf("invalid RAW_STATE baseline: %+v", state)
	}
	return state
}

func overlayViewJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func overlayEvidenceItems(mut domain.WriteMutation) []domain.OverlayItem {
	items := make([]domain.OverlayItem, 0, len(mut.Observations)+len(mut.Mentions)+len(mut.Claims))
	for i := range mut.Observations {
		items = append(items, domain.OverlayItem{Kind: domain.ItemObservation, Observation: &mut.Observations[i]})
	}
	for i := range mut.Mentions {
		items = append(items, domain.OverlayItem{Kind: domain.ItemMention, Mention: &mut.Mentions[i]})
	}
	for i := range mut.Claims {
		items = append(items, domain.OverlayItem{Kind: domain.ItemClaim, Claim: &mut.Claims[i]})
	}
	return items
}

func overlayViewItemMap(t *testing.T, items []domain.OverlayItem) map[string]domain.OverlayItem {
	t.Helper()
	out := make(map[string]domain.OverlayItem, len(items))
	for _, item := range items {
		key := item.ItemKey()
		if _, exists := out[key]; exists {
			t.Fatalf("fixture contains duplicate overlay item %q", key)
		}
		out[key] = item
	}
	return out
}

func overlayViewSynthesize(t *testing.T, base *domain.SpaceState, ancestors []domain.OntologyLayer, items map[string]domain.OverlayItem) domain.SpaceState {
	t.Helper()
	synthetic, err := domain.SynthesizeOverlaySpaceState(*base, ancestors, items)
	if err != nil {
		t.Fatalf("invalid synthesis fixture: %v", err)
	}
	return synthetic
}

func overlayEvalFixture(t *testing.T) (*testAPI, *recordingInvoker, collab.OverlayStore, string) {
	t.Helper()
	store := newOverlayStore(t)
	api, invoker := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	admin := adminHeaders()
	createTestSpaces(t, api, admin, overlayViewSpace)
	// A refuted input makes the base snapshot nonempty without deriving a head
	// fact or consuming any of the created-fact budget.
	seed := v2FactMutation(overlayViewSpace, "obs-base", "claim-base", "overlay_signal",
		domain.PolarityNegative, adminPrincipal, v2Person("person:baseline", "Baseline"))
	seed.Terms = []domain.TermDef{
		spaceTerm("person", domain.TermEntityKind, nil, false),
		spaceTerm("overlay_signal", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
	}
	for i := range seed.Terms {
		seed.Terms[i].OriginSpace = overlayViewSpace
	}
	v2ApplyMutation(t, api, admin, overlayViewSpace, "seed refuted baseline", seed, http.StatusOK)
	return api, invoker, overlayStoreFrom(store), createOverlayForTest(t, api)
}

func overlayEvalRuleItems() []domain.OverlayItem {
	term := spaceTerm("overlay_derived", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	term.OriginSpace = overlayViewSpace
	rule := domain.RuleDef{
		ID: "overlay-derive", OriginSpace: overlayViewSpace, Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause: "overlay_derived(X) :- overlay_signal(X).", HeadPredicate: "overlay_derived", HeadArity: 1,
	}
	return []domain.OverlayItem{{Kind: domain.ItemTermDef, TermDef: &term}, {Kind: domain.ItemRuleDef, RuleDef: &rule}}
}

func overlayEvalEvidence(label string) []domain.OverlayItem {
	return overlayEvidenceItems(v2FactMutation(overlayViewSpace, "obs-"+label, "claim-"+label, "overlay_signal",
		domain.PolarityPositive, adminPrincipal, v2Person("person:"+label, label)))
}

func overlayEvalDiff(t *testing.T, got []domain.FactStatusDiff) {
	t.Helper()
	var want []domain.FactStatusDiff
	for _, pred := range []string{"overlay_derived", "overlay_signal"} {
		for _, label := range []string{"alpha", "beta"} {
			want = append(want, domain.FactStatusDiff{
				FactKey: fmt.Sprintf(`%s("person:%s")`, pred, label), BeforeStatus: domain.StatusUnknown,
				AfterStatus: domain.StatusSupported, AddedRoots: []string{"obs-" + label},
			})
		}
	}
	slices.SortFunc(got, func(a, b domain.FactStatusDiff) int { return strings.Compare(a.FactKey, b.FactKey) })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FactStatusDiff=%s want %s", overlayViewJSON(t, got), overlayViewJSON(t, want))
	}
}

type overlayEvalWire struct {
	Snapshot         *domain.EvalSnapshot    `json:"snapshot"`
	FactStatusDiff   []domain.FactStatusDiff `json:"fact_status_diff"`
	Truncated        bool                    `json:"truncated"`
	TruncationReason string                  `json:"truncation_reason"`
}

func overlayEvalReadOnly(t *testing.T, invoker *recordingInvoker, requireRead bool) {
	t.Helper()
	invoker.mu.Lock()
	calls := slices.Clone(invoker.calls)
	invoker.mu.Unlock()
	foundQuery := false
	for _, call := range calls {
		if call.actorType != "SpaceActor" {
			continue
		}
		if call.method == "ApplyMutation" {
			t.Fatalf("preview called SpaceActor.ApplyMutation: %+v", call)
		}
		foundQuery = foundQuery || call.method == "QuerySpace" && call.actorID == overlayViewSpace
	}
	if requireRead && !foundQuery {
		t.Fatalf("preview did not query base SpaceActor %q: %+v", overlayViewSpace, calls)
	}
}

func TestOverlayEvalComputesFactStatusDiffWithoutMutatingBase(t *testing.T) {
	t.Parallel()
	api, invoker, store, id := overlayEvalFixture(t)
	path := overlayAPIPath + "/" + id
	before := overlayViewBaseState(t, api)
	beforeJSON := overlayViewJSON(t, before)
	baseSnap := overlayViewReadBase(t, api, space.QueryEvalSnapshot).Snapshot
	if baseSnap == nil || baseSnap.Facts[`overlay_signal("person:baseline")`].Status != domain.StatusRefuted {
		t.Fatalf("fixture did not seed a refuted base fact: %+v", baseSnap)
	}
	invoker.reset()
	empty := overlayViewRequest(t, api, http.MethodPost, path+"/eval", adminHeaders(), map[string]any{})
	overlayEvalReadOnly(t, invoker, empty.status == http.StatusOK)

	items := append(overlayEvalRuleItems(), overlayEvalEvidence("alpha")...)
	items = append(items, overlayEvalEvidence("beta")...)
	overlayViewBatch(t, api, path, 0, true, items)
	materialized, err := store.LoadOverlayMaterializedItems(t.Context(), id, 0, true)
	if err != nil || len(materialized) != len(items) {
		t.Fatalf("staged eval items=%d want %d: %v", len(materialized), len(items), err)
	}
	// Qualify the fixture through the existing L1 seam, independently of the
	// pending HTTP implementation. Both derived facts must have distinct roots.
	synthetic := overlayViewSynthesize(t, before, nil, materialized)
	snapshot, err := domain.EvaluateSpace(domain.ResolveEffectiveOntology(nil, synthetic.Ontology, nil, ""), nil, synthetic.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("staged rule cannot be evaluated: %v", err)
	}
	for _, label := range []string{"alpha", "beta"} {
		fact := snapshot.Facts[fmt.Sprintf(`overlay_derived("person:%s")`, label)]
		if fact.Status != domain.StatusSupported || !slices.Equal(fact.SupportingRootObsIDs, []string{"obs-" + label}) {
			t.Fatalf("fixture did not derive supported %s with its own root: %+v", label, fact)
		}
	}

	metaBefore, err := store.GetOverlay(t.Context(), id)
	if err != nil || metaBefore.CurrentRev != 0 {
		t.Fatalf("stage-only baseline=%+v err=%v", metaBefore, err)
	}
	invoker.reset()
	staged := overlayViewRequest(t, api, http.MethodPost, path+"/eval", adminHeaders(), map[string]any{"include_working": true})
	overlayEvalReadOnly(t, invoker, staged.status == http.StatusOK)

	after := overlayViewBaseState(t, api)
	if after.NextRevID != before.NextRevID || !bytes.Equal(beforeJSON, overlayViewJSON(t, after)) {
		t.Fatalf("eval changed persisted base: NextRevID %d -> %d\nbefore: %s\nafter: %s", before.NextRevID, after.NextRevID, beforeJSON, overlayViewJSON(t, after))
	}
	metaAfter, err := store.GetOverlay(t.Context(), id)
	if err != nil || metaAfter.CurrentRev != metaBefore.CurrentRev {
		t.Fatalf("eval changed overlay revision: %d -> %d err=%v", metaBefore.CurrentRev, metaAfter.CurrentRev, err)
	}
	workingAfter, err := store.LoadOverlayMaterializedItems(t.Context(), id, 0, true)
	if err != nil || !reflect.DeepEqual(workingAfter, materialized) {
		t.Fatalf("eval changed materialized working items: %v", err)
	}

	t.Run("empty_overlay_returns_base", func(t *testing.T) {
		empty.skipUnwired(t)
		empty.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEvalWire](t, empty.body)
		if got.Snapshot == nil || !bytes.Equal(overlayViewJSON(t, got.Snapshot), overlayViewJSON(t, baseSnap)) || len(got.FactStatusDiff) != 0 || got.Truncated || got.TruncationReason != "" {
			t.Fatalf("empty overlay did not return the base snapshot and empty diff: %s", empty.body)
		}
	})
	t.Run("working_overlay_returns_exact_diff", func(t *testing.T) {
		staged.skipUnwired(t)
		staged.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEvalWire](t, staged.body)
		if got.Truncated || got.TruncationReason != "" {
			t.Fatalf("unexpected truncation: %s", staged.body)
		}
		overlayEvalDiff(t, got.FactStatusDiff)
	})
}

func TestOverlayEvalFactLimitReturns200TruncatedAndInvalidRevWorkingReturns400(t *testing.T) {
	t.Parallel()
	api, invoker, store, id := overlayEvalFixture(t)
	path := overlayAPIPath + "/" + id
	overlayViewBatch(t, api, path, 0, false, overlayEvalRuleItems())
	overlayViewBatch(t, api, path, 1, false, overlayEvalEvidence("alpha"))
	overlayViewBatch(t, api, path, 2, true, overlayEvalEvidence("beta"))
	meta, err := store.GetOverlay(t.Context(), id)
	if err != nil || meta.CurrentRev != 2 {
		t.Fatalf("revision baseline=%+v err=%v want current_rev=2", meta, err)
	}
	base := overlayViewBaseState(t, api)
	for _, includeWorking := range []bool{false, true} {
		items, err := store.LoadOverlayMaterializedItems(t.Context(), id, 2, includeWorking)
		if err != nil {
			t.Fatal(err)
		}
		synthetic := overlayViewSynthesize(t, base, nil, items)
		_, err = domain.EvaluateSpace(domain.ResolveEffectiveOntology(nil, synthetic.Ontology, nil, ""), nil, synthetic.Ledger, domain.EvalOptions{MaxCreatedFacts: 1})
		if includeWorking && !errors.Is(err, domain.ErrEvalFactLimitExceeded) || !includeWorking && err != nil {
			t.Fatalf("invalid cap fixture with include_working=%t: %v", includeWorking, err)
		}
	}

	revisionRoutes := []struct{ method, endpoint string }{
		{http.MethodPost, "/eval"},
		{http.MethodGet, "/graph-diff"},
		{http.MethodGet, overlayEntityRoute("person:baseline", "")},
	}
	for _, route := range revisionRoutes {
		for _, invalid := range []string{"?rev=1&include_working=true", "?rev=3"} {
			t.Run(route.endpoint+invalid, func(t *testing.T) {
				var body any
				if route.method == http.MethodPost {
					body = map[string]any{}
				}
				invoker.reset()
				res := overlayViewRequest(t, api, route.method, path+route.endpoint+invalid, adminHeaders(), body)
				overlayEvalReadOnly(t, invoker, false)
				res.skipUnwired(t)
				assertOverlayError(t, res.status, res.body, http.StatusBadRequest, "INVALID_INPUT")
			})
		}
	}
	for _, tc := range []struct {
		name, query string
		cap         int
		truncated   bool
	}{
		{"current_revision_with_working", "?rev=2&include_working=true", 100, false},
		{"one_derived_fact_fits", "?rev=2", 1, false},
		{"two_derived_facts_exceed_limit", "?rev=2&include_working=true", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invoker.reset()
			res := overlayViewRequest(t, api, http.MethodPost, path+"/eval"+tc.query, adminHeaders(), map[string]any{"max_created_facts": tc.cap})
			overlayEvalReadOnly(t, invoker, res.status == http.StatusOK)
			res.skipUnwired(t)
			res.requireStatus(t, http.StatusOK)
			got := stage6Decode[overlayEvalWire](t, res.body)
			wantReason := ""
			if tc.truncated {
				wantReason = "EVAL_FACT_LIMIT_EXCEEDED"
			}
			if got.Truncated != tc.truncated || got.TruncationReason != wantReason {
				t.Fatalf("truncated=%t reason=%q; want %t %q: %s", got.Truncated, got.TruncationReason, tc.truncated, wantReason, res.body)
			}
			if tc.cap == 100 {
				overlayEvalDiff(t, got.FactStatusDiff)
			}
		})
	}
}

const (
	overlayViewReader = "user:overlay-reader"
	overlayPrivate    = "person:overlay-private"
	overlayPublic     = "person:overlay-public"
	overlayMissing    = "person:overlay-missing"
)

func overlayEntityRoute(id, query string) string {
	return "/entities/" + url.PathEscape(id) + query
}

func overlayRegisterEntity(t *testing.T, api *testAPI, owner, id string, visibility domain.Visibility) {
	t.Helper()
	v2Call(t, api, http.MethodPost, "/api/v1/entities", adminHeaders(), map[string]any{
		"entity_id": id, "owner_space_path": owner, "object_kind": domain.ObjectKindEntity, "visibility": visibility,
	}, http.StatusCreated)
}

func overlayWikiItem(id, markdown string, baseVersion uint64, deleted bool) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &domain.OverlayWikiDoc{
		EntityID: id, BaseVersion: baseVersion, ContentMarkdown: markdown, Deleted: deleted,
	}}
}

func overlayPeerItem(id, from, owner, to string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &domain.ProposePeerLinkReq{
		LinkID: id, SourceSpacePath: overlayViewSpace, SourceEntityID: from,
		TargetSpacePath: owner, TargetEntityID: to, Predicate: "took_part",
		EvidenceOriginSpace: overlayViewSpace, EvidenceClaimID: "claim-graph-overlay",
	}}
}

func overlayViewGrant(t *testing.T, api *testAPI, user, path string, perm domain.PermissionMask) {
	t.Helper()
	grantTestPermission(t, api, adminHeaders(), path, user, int(perm))
}

func newOverlayPrivacyFixture(t *testing.T) (*testAPI, string, map[string]string) {
	t.Helper()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	// The memory catalog bootstraps /general; create the two other spaces.
	stage6Setup(t, api, overlayViewSpace, "/vault")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/vault", domain.PermRead|domain.PermWrite|domain.PermGovern)
	setTestVaultFence(t, api, adminHeaders(), "/vault", true)
	overlayViewGrant(t, api, overlayViewReader, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, overlayViewReader, "/general", domain.PermRead)
	overlayRegisterEntity(t, api, "/general", overlayPublic, domain.VisibilityPublic)
	overlayRegisterEntity(t, api, "/vault", overlayPrivate, domain.VisibilityPrivate)
	return api, overlayAPIPath + "/" + createOverlayForTest(t, api), headersFor(protocol.PrincipalUser, overlayViewReader)
}

type overlayGraphNodeWire struct {
	EntityID        string `json:"entity_id"`
	Status          string `json:"status"`
	WikiChanged     bool   `json:"wiki_changed"`
	AddedClaims     int    `json:"added_claims"`
	RetractedClaims int    `json:"retracted_claims"`
	CommentCount    int    `json:"comment_count"`
	TotalDegree     int    `json:"total_degree"`
	FoldedSuperNode bool   `json:"folded_super_node"`
}

type overlayGraphEdgeWire struct {
	From        string `json:"from_entity"`
	To          string `json:"to_entity"`
	Predicate   string `json:"predicate"`
	Status      string `json:"status"`
	LinkID      string `json:"link_id"`
	IsCandidate bool   `json:"is_candidate"`
}

type overlayGraphWire struct {
	Nodes                []overlayGraphNodeWire `json:"nodes"`
	Edges                []overlayGraphEdgeWire `json:"edges"`
	Truncated            bool                   `json:"truncated"`
	TotalChangedEntities int                    `json:"total_changed_entities"`
}

func overlayGraphSeedComments(t *testing.T, api *testAPI, path, id string) {
	t.Helper()
	for _, tc := range []struct{ body, anchor string }{
		{"resolved entity comment", "entity:" + id},
		{"open entity comment", "entity:" + id},
		{"open overlay comment", ""},
	} {
		raw := v2Call(t, api, http.MethodPost, path+"/comments", adminHeaders(), map[string]any{
			"target_kind": collab.CommentTargetOverlay, "space_path": overlayViewSpace,
			"body": tc.body, "anchor_ref": tc.anchor,
		}, http.StatusCreated)
		comment := stage6Decode[collab.ReviewComment](t, raw)
		if comment.CommentID == "" || comment.Resolved || comment.AnchorRef != tc.anchor {
			t.Fatalf("invalid comment fixture: %+v", comment)
		}
		if tc.body == "resolved entity comment" {
			raw = v2Call(t, api, http.MethodPost, path+"/comments/"+url.PathEscape(comment.CommentID)+"/resolve", adminHeaders(),
				map[string]any{"resolved": true}, http.StatusOK)
			if resolved := stage6Decode[collab.ReviewComment](t, raw); !resolved.Resolved || resolved.CommentID != comment.CommentID {
				t.Fatalf("could not resolve seeded comment: %+v", resolved)
			}
		}
	}
}

func TestOverlayGraphDiffClassifiesFourStatesPeerLinksAndUnresolvedComments(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	const (
		added    = "event:graph-added"
		modified = "person:graph-modified"
		removed  = "person:graph-removed"
		context  = "event:graph-context"
	)
	for _, id := range []string{modified, removed, context} {
		overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
	}
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-graph-base", "claim-graph-base", "took_part",
		domain.PolarityPositive, adminPrincipal, v2Person(modified, "Modified"), v2Arg{ID: context, Kind: "event", Surface: "Context"})
	base := overlayViewBaseState(t, api)
	basePeer := *overlayPeerItem("peer-revoked", modified, "/general", overlayPublic).PeerLinkPropose
	basePeer.EvidenceClaimID = "claim-graph-base"
	v2Call(t, api, http.MethodPost, "/api/v1/links", adminHeaders(), basePeer, http.StatusCreated)
	cat, _ := fetchCatalog(t, api, adminHeaders())
	link := cat.Catalog.PeerLinks[basePeer.LinkID]
	if link.Status != domain.PeerLinkActive {
		v2Call(t, api, http.MethodPost, "/api/v1/links/peer-revoked/review", adminHeaders(), map[string]any{
			"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "seed active peer link",
		}, http.StatusOK)
	}
	cat, _ = fetchCatalog(t, api, adminHeaders())
	if cat.Catalog.PeerLinks[basePeer.LinkID].Status != domain.PeerLinkActive {
		t.Fatal("revocation fixture has no active base link")
	}

	evidence := v2FactMutation(overlayViewSpace, "obs-graph-overlay", "claim-graph-overlay", "took_part",
		domain.PolarityPositive, adminPrincipal, v2Person(modified, "Modified"), v2Arg{ID: added, Kind: "event", Surface: "Added"})
	evidence.Mentions = evidence.Mentions[1:] // Reuse the modified entity's existing mention.
	items := []domain.OverlayItem{
		overlayEntity(added), overlayWikiItem(modified, "Revised markdown", 0, false), overlayWikiItem(removed, "", 0, true),
		overlayPeerItem("peer-public", added, "/general", overlayPublic),
		overlayPeerItem("peer-private", added, "/vault", overlayPrivate),
		{Kind: domain.ItemPeerLinkRevoke, PeerLinkRevoke: &domain.RevokePeerLinkReq{LinkID: basePeer.LinkID, Reason: "superseded"}},
	}
	items = append(items, overlayEvidenceItems(evidence)...)
	rootOnto := stage6Decode[space.QuerySpaceResp](t, v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", adminHeaders(),
		map[string]any{"space_path": "/", "kind": space.QueryOntology}, http.StatusOK)).Ontology
	if rootOnto == nil {
		t.Fatal("missing root ontology fixture")
	}
	// SpaceDomain drops the persisted adjacency projection when it decodes.
	// Qualify the base relation by rebuilding it from the real actor ledger.
	onto := domain.ResolveEffectiveOntology([]domain.OntologyLayer{*rootOnto}, base.Ontology, nil, "")
	adj := domain.RebuildSpaceAdjacency(onto, *base)
	if edges := adj.NeighborsByEntity[modified]; len(edges) != 1 || edges[0].ToEntity != context {
		t.Fatalf("fixture has no base adjacency to the context node: %+v", edges)
	}
	synthetic := overlayViewSynthesize(t, base, []domain.OntologyLayer{*rootOnto}, overlayViewItemMap(t, items))
	if edges := synthetic.Adjacency.NeighborsByEntity[added]; len(edges) != 1 || edges[0].ToEntity != modified || edges[0].Predicate != "took_part" {
		t.Fatalf("fixture did not create the new local relation: %+v", edges)
	}
	overlayViewBatch(t, api, path, 0, true, items)
	overlayGraphSeedComments(t, api, path, modified)
	res := overlayViewRequest(t, api, http.MethodGet, path+"/graph-diff?include_working=true&diff_only=false", reader, nil)
	res.skipUnwired(t)
	res.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayGraphWire](t, res.body)
	wantNodes := map[string]string{added: "ADDED", modified: "MODIFIED", removed: "REMOVED", context: "BASE_UNCHANGED", overlayPublic: "BASE_UNCHANGED"}
	gotNodes := make(map[string]string)
	for _, node := range got.Nodes {
		if _, exists := gotNodes[node.EntityID]; exists {
			t.Fatalf("duplicate graph node %q", node.EntityID)
		}
		gotNodes[node.EntityID] = node.Status
		if node.EntityID == modified {
			if !node.WikiChanged || node.AddedClaims != 1 || node.RetractedClaims != 0 || node.CommentCount != 1 {
				t.Errorf("modified node lost wiki/claim/unresolved comment counts: %+v", node)
			}
		} else if node.CommentCount != 0 {
			t.Errorf("unexpected comment count for %q: %+v", node.EntityID, node)
		}
	}
	if !maps.Equal(gotNodes, wantNodes) || got.Truncated {
		t.Errorf("graph classes=%v want %v, truncated=%t", gotNodes, wantNodes, got.Truncated)
	}
	wantEdges := []overlayGraphEdgeWire{
		{From: modified, To: context, Predicate: "took_part", Status: "BASE_UNCHANGED"},
		{From: context, To: modified, Predicate: "took_part", Status: "BASE_UNCHANGED"},
		{From: modified, To: added, Predicate: "took_part", Status: "ADDED"},
		{From: added, To: modified, Predicate: "took_part", Status: "ADDED"},
		{From: added, To: overlayPublic, Predicate: "took_part", Status: "ADDED", LinkID: "peer-public", IsCandidate: true},
		{From: modified, To: overlayPublic, Predicate: "took_part", Status: "REMOVED", LinkID: "peer-revoked"},
	}
	gotCounts := make(map[overlayGraphEdgeWire]int)
	wantCounts := make(map[overlayGraphEdgeWire]int)
	for _, edge := range got.Edges {
		gotCounts[edge]++
	}
	for _, edge := range wantEdges {
		wantCounts[edge]++
	}
	if !maps.Equal(gotCounts, wantCounts) {
		t.Errorf("graph edges=%+v; want %+v", got.Edges, wantEdges)
	}
	for _, hidden := range []string{overlayPrivate, "peer-private", "/vault"} {
		if bytes.Contains(res.body, []byte(hidden)) {
			t.Errorf("graph disclosed %q: %s", hidden, res.body)
		}
	}
}

type overlayEntityWire struct {
	ObjectKind     domain.ObjectKind `json:"object_kind"`
	EntityKind     string            `json:"entity_kind"`
	Owner          string            `json:"owner_space_path"`
	Visibility     domain.Visibility `json:"visibility"`
	InOverlaySpace *bool             `json:"in_overlay_space"`
	Status         string            `json:"overlay_status"`
	Content        string            `json:"content_markdown"`
	BaseMarkdown   string            `json:"base_markdown"`
	BaseVersion    *uint64           `json:"base_version"`
	Deleted        bool              `json:"deleted"`
}

func overlayPublishBaseWiki(t *testing.T, api *testAPI, id, markdown string, baseVersion uint64) {
	t.Helper()
	raw := v2Call(t, api, http.MethodPut, wikiAPI+url.PathEscape(id), adminHeaders(), server.WikiPutReq{
		BaseVersion: baseVersion, ContentMarkdown: markdown, Summary: "seed base document",
	}, http.StatusOK)
	doc := stage6Decode[server.WikiPutResp](t, raw).Document
	if doc == nil || doc.Version != baseVersion+1 || doc.ContentMarkdown != markdown {
		t.Fatalf("base document seed failed: %s", raw)
	}
}

func TestOverlayEntityReadHandlesFourStatesAndRedaction(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	const (
		added      = "person:wiki-added"
		modified   = "person:wiki-modified"
		removed    = "person:wiki-removed"
		unchanged  = "person:wiki-unchanged"
		newRef     = "[[entity:" + added + "|New overlay person]]"
		privateRef = "[[entity:" + overlayPrivate + "|Confidential name]]"
		redacted   = "[[opaque:anon-1|[无权查看]]]"
	)
	for _, id := range []string{modified, removed, unchanged} {
		overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
		stage6Flag(t, api, overlayViewSpace, id, id, domain.PolarityPositive)
	}
	overlayPublishBaseWiki(t, api, modified, "Earlier base draft", 0)
	overlayPublishBaseWiki(t, api, modified, "Base before edits: "+privateRef, 1)
	overlayPublishBaseWiki(t, api, removed, "Deleted page's base text", 0)
	overlayPublishBaseWiki(t, api, unchanged, "Stable base text", 0)
	baseline := stage6Decode[server.WikiReadResp](t, v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape(modified), reader, nil, http.StatusOK))
	if baseline.Version != 2 || !baseline.HasRedactedContent || baseline.ContentMarkdown != "Base before edits: "+redacted {
		t.Fatalf("reader fixture does not redact the private base reference: %+v", baseline)
	}

	entity := overlayEntity(added)
	entity.EntityReg.Visibility = domain.VisibilityPublic
	items := []domain.OverlayItem{
		entity, overlayWikiItem(added, "Added text", 0, false),
		overlayWikiItem(modified, "Overlay edits: "+newRef+" and "+privateRef, 2, false),
		overlayWikiItem(removed, "", 1, true),
	}
	items = append(items, overlayEvidenceItems(v2FactMutation(overlayViewSpace, "obs-wiki-added", "claim-wiki-added", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(added, "New overlay person")))...)
	overlayViewBatch(t, api, path, 0, true, items)

	for _, tc := range []struct {
		id, status, content, base string
		version                   uint64
		deleted                   bool
	}{
		{added, "ADDED", "Added text", "", 0, false},
		{modified, "MODIFIED", "Overlay edits: " + newRef + " and " + redacted, baseline.ContentMarkdown, 2, false},
		{removed, "REMOVED", "", "Deleted page's base text", 1, true},
		{unchanged, "BASE_UNCHANGED", "Stable base text", "Stable base text", 1, false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			res := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(tc.id, "?include_working=true"), reader, nil)
			res.skipUnwired(t)
			res.requireStatus(t, http.StatusOK)
			got := stage6Decode[overlayEntityWire](t, res.body)
			if got.ObjectKind != domain.ObjectKindEntity || got.EntityKind != "person" || got.Owner != overlayViewSpace ||
				got.Visibility != domain.VisibilityPublic || got.InOverlaySpace == nil || !*got.InOverlaySpace ||
				got.Status != tc.status || got.BaseVersion == nil || *got.BaseVersion != tc.version || got.Deleted != tc.deleted ||
				got.Content != tc.content || got.BaseMarkdown != tc.base {
				t.Fatalf("entity %s: %s; want status=%s base version=%d deleted=%t content=%q base=%q", tc.id, res.body, tc.status, tc.version, tc.deleted, tc.content, tc.base)
			}
			if tc.id == modified && (bytes.Contains(res.body, []byte(overlayPrivate)) || bytes.Contains(res.body, []byte("Confidential name"))) {
				t.Fatalf("entity read disclosed the private target: %s", res.body)
			}
		})
	}
	for _, id := range []string{overlayPrivate, overlayMissing} {
		t.Run(id, func(t *testing.T) {
			res := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(id, "?include_working=true"), reader, nil)
			res.skipUnwired(t)
			assertOverlayError(t, res.status, res.body, http.StatusNotFound, "NOT_FOUND")
		})
	}
}

func assertOverlayMasked(t *testing.T, denied, missing overlayViewResponse) {
	t.Helper()
	assertOverlayError(t, denied.status, denied.body, http.StatusNotFound, "NOT_FOUND")
	assertOverlayError(t, missing.status, missing.body, http.StatusNotFound, "NOT_FOUND")
	if !bytes.Equal(denied.body, missing.body) {
		t.Fatalf("denied and missing responses leak existence: denied=%s missing=%s", denied.body, missing.body)
	}
}

func TestOverlayUnreadableSpaceOrEntityMaskedAs404(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	denied := headersFor(protocol.PrincipalUser, "user:overlay-no-read")
	const local = "person:mask-local"
	overlayRegisterEntity(t, api, overlayViewSpace, local, domain.VisibilityPublic)
	// Validate permissions through existing routes before probing the new routes.
	v2Call(t, api, http.MethodGet, path, reader, nil, http.StatusOK)
	fixtureDenied := overlayViewRequest(t, api, http.MethodGet, path, denied, nil)
	assertOverlayError(t, fixtureDenied.status, fixtureDenied.body, http.StatusNotFound, "NOT_FOUND")
	overlayPublishBaseWiki(t, api, overlayPrivate, "Private base page", 0)
	v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape(overlayPrivate), adminHeaders(), nil, http.StatusOK)
	v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape(overlayPrivate), reader, nil, http.StatusNotFound)

	missingPath := overlayAPIPath + "/ov_000000000000"
	if path == missingPath {
		missingPath = overlayAPIPath + "/ov_ffffffffffff"
	}
	for _, tc := range []struct {
		name, method, suffix string
		body                 any
	}{
		{"eval", http.MethodPost, "/eval", map[string]any{}},
		{"graph_diff", http.MethodGet, "/graph-diff", nil},
		{"entity_read", http.MethodGet, overlayEntityRoute(local, ""), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privateResponse := overlayViewRequest(t, api, tc.method, path+tc.suffix, denied, tc.body)
			missingResponse := overlayViewRequest(t, api, tc.method, missingPath+tc.suffix, denied, tc.body)
			privateResponse.skipUnwired(t)
			assertOverlayMasked(t, privateResponse, missingResponse)
		})
	}
	t.Run("entity_owner_scope", func(t *testing.T) {
		privateResponse := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(overlayPrivate, ""), reader, nil)
		missingResponse := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(overlayMissing, ""), reader, nil)
		privateResponse.skipUnwired(t)
		assertOverlayMasked(t, privateResponse, missingResponse)
	})
}

func TestLegacyCaseIDEmitsDeprecationHeaderOnlyWhenNonEmpty(t *testing.T) {
	t.Parallel()
	api, _ := newOverlayViewAPI(t, nil, nil)
	const legacySpace = "/legacy-case"
	stage6Setup(t, api, legacySpace)
	stage6Flag(t, api, legacySpace, "legacy", "person:legacy", domain.PolarityPositive)
	for _, route := range []struct {
		name, endpoint string
		body           func() map[string]any
	}{
		{"mutation", "/api/v1/spaces/mutations", func() map[string]any {
			return map[string]any{"space_path": legacySpace, "summary": "legacy case header", "mutation": map[string]any{}}
		}},
		{"query", "/api/v1/spaces/query", func() map[string]any {
			return map[string]any{"space_path": legacySpace, "kind": space.QueryRawState}
		}},
		{"eval", "/api/v1/eval", func() map[string]any {
			return v2EvalReq("ROOTS", legacySpace, []string{"person:legacy"}, nil)
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, value string
				omit, bad   bool
			}{
				{name: "omitted", omit: true},
				{name: "empty"},
				{name: "whitespace", value: " \t\n"},
				{name: "nonempty", value: " case-legacy "},
				{name: "malformed", value: "case-legacy", bad: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := route.body()
					fields := body
					if mutation, ok := body["mutation"].(map[string]any); ok {
						fields = mutation
						mutation["observations"] = []domain.Observation{spaceTestObservation("obs-legacy-"+tc.name, legacySpace, "Legacy case evidence", adminPrincipal)}
					}
					if !tc.omit {
						fields["case_id"] = tc.value
					}
					raw := overlayViewJSON(t, body)
					if tc.bad {
						raw = raw[:len(raw)-1] // Still contains case_id, but fails decoding.
					}
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route.endpoint, bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					for k, v := range adminHeaders() {
						req.Header.Set(k, v)
					}
					rec := httptest.NewRecorder()
					api.handler.ServeHTTP(rec, req)
					response := rec.Result() // Assert headers as sent, before any later mutations of the recorder.
					t.Cleanup(func() { _ = response.Body.Close() })
					var want []string
					if tc.bad {
						assertOverlayError(t, rec.Code, rec.Body.Bytes(), http.StatusBadRequest, "INVALID_INPUT")
					} else {
						overlayViewResponse{status: rec.Code, body: rec.Body.Bytes()}.requireStatus(t, http.StatusOK)
						if strings.TrimSpace(tc.value) != "" {
							want = []string{"true"}
							// PENDING_IMPL: all three successful legacy routes must emit Deprecation: true.
							t.Skip("pending implementation in next worker")
						}
					}
					if got := response.Header.Values("Deprecation"); !slices.Equal(got, want) {
						t.Fatalf("Deprecation header=%q want %q", got, want)
					}
				})
			}
		})
	}
}

// The large graph uses real HTTP and actor reads with a memory overlay store;
// it needs no 1,200-row database fixture. Unexpected write methods fail fast.
type overlayBulkGraphStore struct {
	collab.OverlayStore
	meta  domain.OverlayMeta
	items map[string]domain.OverlayItem
	loads []struct {
		rev            uint64
		includeWorking bool
	}
}

func (s *overlayBulkGraphStore) GetOverlay(_ context.Context, id string) (domain.OverlayMeta, error) {
	if id != s.meta.OverlayID {
		return domain.OverlayMeta{}, collab.ErrNotFound
	}
	return s.meta, nil
}

func (s *overlayBulkGraphStore) LoadOverlayMaterializedItems(_ context.Context, id string, rev uint64, includeWorking bool) (map[string]domain.OverlayItem, error) {
	if id != s.meta.OverlayID {
		return nil, collab.ErrNotFound
	}
	s.loads = append(s.loads, struct {
		rev            uint64
		includeWorking bool
	}{rev, includeWorking})
	if !includeWorking {
		return nil, nil
	}
	return maps.Clone(s.items), nil
}

func overlayBulkGraphFixture(t *testing.T, size, degree int) (string, []domain.OverlayItem) {
	t.Helper()
	const hub = "person:bulk-z-hub"
	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	term := spaceTerm("overlay_connected", domain.TermPredicate, []domain.RoleDef{
		{Name: "from", EntityKind: "person"}, {Name: "to", EntityKind: "person"},
	}, false)
	kind.OriginSpace, term.OriginSpace = overlayViewSpace, overlayViewSpace
	items := []domain.OverlayItem{overlayEntity(hub), {Kind: domain.ItemTermDef, TermDef: &kind}, {Kind: domain.ItemTermDef, TermDef: &term}}
	const obsID = "obs-bulk-graph"
	evidence := domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation(obsID, overlayViewSpace, "Bulk relation evidence", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(hub, obsID, "person", "Hub")},
	}
	for i := size - 2; i >= 0; i-- {
		id := fmt.Sprintf("person:bulk-%04d", i)
		items = append(items, overlayEntity(id))
		if i < degree {
			evidence.Mentions = append(evidence.Mentions, spaceTestMention(id, obsID, "person", id))
			evidence.Claims = append(evidence.Claims, spaceTestClaim(fmt.Sprintf("claim-bulk-%04d", i), obsID, term.Name, []string{hub, id}, domain.PolarityPositive, adminPrincipal))
		}
	}
	return hub, append(items, overlayEvidenceItems(evidence)...)
}

func TestOverlayReadViews_Adversarial(t *testing.T) {
	// Probe 1: read the base through RAW_STATE between successive graph requests.
	// Probe 2: overflow the node quota with 1,200 changes and center the last ID.
	// Probe 3: check fixture adjacency, materialization calls, and exact node order.
	// Probe 4: switch from a reader with /general access to one without it.
	// Probe 5: drive all cases through NewServer and serialized HTTP responses.
	t.Run("bounded_graph_diff_and_super_node", func(t *testing.T) {
		t.Parallel()
		const size, capNodes, degree = 1200, 100, 50
		hub, items := overlayBulkGraphFixture(t, size, degree)
		store := &overlayBulkGraphStore{
			meta:  domain.OverlayMeta{OverlayID: "ov_a00000000001", SpacePath: overlayViewSpace, Status: domain.OverlayDraft, AuthorPrincipal: adminPrincipal},
			items: overlayViewItemMap(t, items),
		}
		api, invoker := newOverlayViewAPI(t, nil, store)
		createTestSpaces(t, api, adminHeaders(), overlayViewSpace)
		base := overlayViewBaseState(t, api)
		if synthetic := overlayViewSynthesize(t, base, nil, store.items); synthetic.Adjacency.DegreeByEntity[hub] != degree {
			t.Fatalf("fixture hub degree=%d want %d", synthetic.Adjacency.DegreeByEntity[hub], degree)
		}
		endpoint := fmt.Sprintf("%s/%s/graph-diff?include_working=true&max_nodes=%d&center_entity_id=%s", overlayAPIPath, store.meta.OverlayID, capNodes, url.QueryEscape(hub))
		readGraph := func() overlayViewResponse {
			invoker.reset()
			res := overlayViewRequest(t, api, http.MethodGet, endpoint, adminHeaders(), nil)
			overlayEvalReadOnly(t, invoker, res.status == http.StatusOK)
			return res
		}
		first := readGraph()
		if after := overlayViewBaseState(t, api); !bytes.Equal(overlayViewJSON(t, after), overlayViewJSON(t, base)) {
			t.Fatal("graph preview changed the actor state")
		}
		second := readGraph()
		first.skipUnwired(t)
		first.requireStatus(t, http.StatusOK)
		second.requireStatus(t, http.StatusOK)
		if !bytes.Equal(first.body, second.body) {
			t.Fatal("repeated graph requests returned different JSON or node order")
		}
		if len(store.loads) != 2 || !store.loads[0].includeWorking || !store.loads[1].includeWorking || store.loads[0].rev != 0 || store.loads[1].rev != 0 {
			t.Fatalf("want one latest working snapshot load per graph request, got %+v", store.loads)
		}
		got := stage6Decode[overlayGraphWire](t, first.body)
		if len(got.Nodes) != capNodes || !got.Truncated || got.TotalChangedEntities != size {
			t.Fatalf("graph returned nodes=%d truncated=%t total=%d; want %d/true/%d", len(got.Nodes), got.Truncated, got.TotalChangedEntities, capNodes, size)
		}
		if node := got.Nodes[0]; node.EntityID != hub || node.Status != "ADDED" || !node.FoldedSuperNode || node.TotalDegree != degree {
			t.Fatalf("center must be first and folded at the threshold (%d): %+v", degree, node)
		}
		for i, node := range got.Nodes[1:] {
			if want := fmt.Sprintf("person:bulk-%04d", i); node.EntityID != want || node.Status != "ADDED" || node.FoldedSuperNode {
				t.Fatalf("node %d=%+v, want %s (ADDED and not folded)", i+1, node, want)
			}
		}
	})
	t.Run("readable_out_of_overlay_space", func(t *testing.T) {
		t.Parallel()
		api, path, reader := newOverlayPrivacyFixture(t)
		const restrictedUser = "user:overlay-local-only"
		overlayViewGrant(t, api, restrictedUser, overlayViewSpace, domain.PermRead)
		localOnly := headersFor(protocol.PrincipalUser, restrictedUser)
		v2Call(t, api, http.MethodGet, path, localOnly, nil, http.StatusOK)
		publicCatalog, _ := fetchCatalog(t, api, reader)
		localCatalog, _ := fetchCatalog(t, api, localOnly)
		_, localVisible := localCatalog.Catalog.EntityRegistry[overlayPublic]
		if meta := publicCatalog.Catalog.EntityRegistry[overlayPublic]; meta.OwnerSpacePath != "/general" || localVisible {
			t.Fatalf("invalid outside-space access fixture: reader sees %+v, local-only sees=%t", meta, localVisible)
		}
		endpoint := path + overlayEntityRoute(overlayPublic, "?include_working=false")
		visible := overlayViewRequest(t, api, http.MethodGet, endpoint, reader, nil)
		denied := overlayViewRequest(t, api, http.MethodGet, endpoint, localOnly, nil)
		missing := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(overlayMissing, ""), localOnly, nil)
		visible.skipUnwired(t)
		visible.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEntityWire](t, visible.body)
		if got.Owner != "/general" || got.Status != "BASE_UNCHANGED" || got.InOverlaySpace == nil || *got.InOverlaySpace ||
			got.ObjectKind != domain.ObjectKindEntity || got.Visibility != domain.VisibilityPublic ||
			got.BaseVersion == nil || *got.BaseVersion != 0 || got.BaseMarkdown != "" || got.Content != "" || got.Deleted {
			t.Fatalf("external entity must be a readable unchanged page with no document: %s", visible.body)
		}
		assertOverlayMasked(t, denied, missing)
	})
}
