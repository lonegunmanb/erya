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
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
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

// requireRouteRegistered checks registration independently of the recorded
// response because the production router and handlers can both return JSON
// NOT_FOUND.
func (r overlayViewResponse) requireRouteRegistered(t *testing.T) {
	t.Helper()
	if !r.registered {
		r.requireStatus(t, http.StatusNotFound)
		t.Fatal("overlay route is not registered")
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
	Snapshot          *domain.EvalSnapshot        `json:"snapshot"`
	FactStatusDiff    []domain.FactStatusDiff     `json:"fact_status_diff"`
	Warnings          []overlayEvalWarningWire    `json:"warnings"`
	StaticDiagnostics []overlayEvalDiagnosticWire `json:"static_diagnostics"`
	Truncated         bool                        `json:"truncated"`
	TruncationReason  string                      `json:"truncation_reason"`
}

type overlayEvalWarningWire struct {
	Code    string `json:"code"`
	ItemKey string `json:"item_key"`
	Message string `json:"message"`
}

type overlayEvalDiagnosticWire struct {
	Code      string `json:"code"`
	ItemKey   string `json:"item_key"`
	RuleID    string `json:"rule_id"`
	Predicate string `json:"predicate"`
	Message   string `json:"message"`
}

type overlayProbeInvoker struct {
	inner          relay.ActorInvoker
	mu             sync.Mutex
	evalCaps       []int
	catalogWrites  int
	afterRawState  func()
	rawStateHooked bool
}

func (p *overlayProbeInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	raw, err := p.inner.InvokeActor(ctx, actorType, actorID, method, payload)
	switch {
	case actorType == "SpaceActor" && method == "QuerySpace":
		var req space.QuerySpaceReq
		if json.Unmarshal(payload, &req) != nil {
			return raw, err
		}
		if req.Kind == space.QueryEvalSnapshot {
			p.mu.Lock()
			p.evalCaps = append(p.evalCaps, req.EvalOpts.MaxCreatedFacts)
			p.mu.Unlock()
		}
		if err == nil && req.Kind == space.QueryRawState {
			p.mu.Lock()
			hook := p.afterRawState
			fire := hook != nil && !p.rawStateHooked
			if fire {
				p.rawStateHooked = true
			}
			p.mu.Unlock()
			if fire {
				hook()
			}
		}
	case err == nil && actorType == "SpaceCatalogActor" && method == "ApplyMutation":
		p.mu.Lock()
		p.catalogWrites++
		p.mu.Unlock()
	}
	return raw, err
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
	// Qualify the fixture through the existing L1 seam. Both derived facts must
	// have distinct roots.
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
		empty.requireRouteRegistered(t)
		empty.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEvalWire](t, empty.body)
		if got.Snapshot == nil || !bytes.Equal(overlayViewJSON(t, got.Snapshot), overlayViewJSON(t, baseSnap)) || len(got.FactStatusDiff) != 0 || got.Truncated || got.TruncationReason != "" {
			t.Fatalf("empty overlay did not return the base snapshot and empty diff: %s", empty.body)
		}
	})
	t.Run("working_overlay_returns_exact_diff", func(t *testing.T) {
		staged.requireRouteRegistered(t)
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
				res.requireRouteRegistered(t)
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
			res.requireRouteRegistered(t)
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

func newOverlayProbeAPI(t *testing.T, store collab.Store) (*testAPI, *overlayProbeInvoker) {
	t.Helper()
	return newOverlayProbeAPIWithStores(t, store, overlayStoreFrom(store))
}

func newOverlayProbeAPIWithStores(
	t *testing.T,
	collabStore collab.Store,
	overlayStore collab.OverlayStore,
) (*testAPI, *overlayProbeInvoker) {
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
	probe := &overlayProbeInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(probe, server.Options{CollabStore: collabStore, OverlayStore: overlayStore})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return &testAPI{cluster: cluster, handler: srv.Handler()}, probe
}

func TestOverlayEvalBaseFactCapMatchesRequestedBudget(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, probe := newOverlayProbeAPI(t, store)
	admin := adminHeaders()
	createTestSpaces(t, api, admin, overlayViewSpace)

	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	signal := spaceTerm("overlay_signal", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	derived := spaceTerm("overlay_derived", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	kind.OriginSpace, signal.OriginSpace, derived.OriginSpace = overlayViewSpace, overlayViewSpace, overlayViewSpace
	rule := domain.RuleDef{
		ID: "base-derive", OriginSpace: overlayViewSpace, Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause: "overlay_derived(X) :- overlay_signal(X).", HeadPredicate: "overlay_derived", HeadArity: 1,
	}
	first := v2FactMutation(overlayViewSpace, "obs-base-a", "claim-base-a", "overlay_signal",
		domain.PolarityPositive, adminPrincipal, v2Person("person:base-a", "Base A"))
	second := v2FactMutation(overlayViewSpace, "obs-base-b", "claim-base-b", "overlay_signal",
		domain.PolarityPositive, adminPrincipal, v2Person("person:base-b", "Base B"))
	seed := domain.WriteMutation{
		Terms:        []domain.TermDef{kind, signal, derived},
		Rules:        []domain.RuleDef{rule},
		Observations: append(first.Observations, second.Observations...),
		Mentions:     append(first.Mentions, second.Mentions...),
		Claims:       append(first.Claims, second.Claims...),
	}
	v2ApplyMutation(t, api, admin, overlayViewSpace, "seed two derived base facts", seed, http.StatusOK)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	baseSnap := overlayViewReadBase(t, api, space.QueryEvalSnapshot).Snapshot
	if baseSnap == nil ||
		baseSnap.Facts[`overlay_derived("person:base-a")`].Status != domain.StatusSupported ||
		baseSnap.Facts[`overlay_derived("person:base-b")`].Status != domain.StatusSupported {
		t.Fatalf("fixture did not derive two base facts: %+v", baseSnap)
	}
	before := overlayViewBaseState(t, api)
	beforeJSON := overlayViewJSON(t, before)

	for _, tc := range []struct {
		cap       int
		truncated bool
	}{
		{cap: 1, truncated: true},
		{cap: 2, truncated: false},
	} {
		t.Run(fmt.Sprintf("cap_%d", tc.cap), func(t *testing.T) {
			probe.mu.Lock()
			probe.evalCaps = nil
			probe.mu.Unlock()
			res := overlayViewRequest(t, api, http.MethodPost, path+"/eval", admin, map[string]any{"max_created_facts": tc.cap})
			res.requireRouteRegistered(t)
			res.requireStatus(t, http.StatusOK)
			got := stage6Decode[overlayEvalWire](t, res.body)
			if got.Truncated != tc.truncated {
				t.Fatalf("truncated=%t want %t: %s", got.Truncated, tc.truncated, res.body)
			}
			if tc.truncated {
				if got.TruncationReason != "EVAL_FACT_LIMIT_EXCEEDED" || got.Snapshot != nil {
					t.Fatalf("truncated response fields: %s", res.body)
				}
			} else if got.TruncationReason != "" || got.Snapshot == nil ||
				!bytes.Equal(overlayViewJSON(t, got.Snapshot), overlayViewJSON(t, baseSnap)) || len(got.FactStatusDiff) != 0 {
				t.Fatalf("cap %d did not return the base snapshot and empty diff: %s", tc.cap, res.body)
			}
			probe.mu.Lock()
			caps := slices.Clone(probe.evalCaps)
			probe.mu.Unlock()
			if len(caps) == 0 || caps[0] != tc.cap {
				t.Fatalf("actor QueryEvalSnapshot caps=%v want first cap %d", caps, tc.cap)
			}
		})
	}
	if after := overlayViewBaseState(t, api); !bytes.Equal(overlayViewJSON(t, after), beforeJSON) {
		t.Fatal("eval preview changed base state")
	}
}

func TestOverlayEvalReportsRuleDiagnosticsAndWarnings(t *testing.T) {
	t.Parallel()
	api, _, _, id := overlayEvalFixture(t)
	path := overlayAPIPath + "/" + id
	before := overlayViewBaseState(t, api)
	beforeJSON := overlayViewJSON(t, before)

	head := spaceTerm("overlay_derived", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	head.OriginSpace = overlayViewSpace
	badRule := domain.RuleDef{
		ID: "overlay-bad-rule", OriginSpace: overlayViewSpace, Version: 1, Lifecycle: domain.LifecycleActive,
		MangleClause: "overlay_derived(X) :- misspelled_pred(X).", HeadPredicate: "overlay_derived", HeadArity: 1,
	}
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
		{Kind: domain.ItemTermDef, TermDef: &head},
		{Kind: domain.ItemRuleDef, RuleDef: &badRule},
	})
	res := overlayViewRequest(t, api, http.MethodPost, path+"/eval", adminHeaders(), map[string]any{"include_working": true})
	res.requireRouteRegistered(t)
	res.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayEvalWire](t, res.body)
	if len(got.StaticDiagnostics) != 1 {
		t.Fatalf("static diagnostics=%s want one rule diagnostic", res.body)
	}
	diag := got.StaticDiagnostics[0]
	if diag.Code != "INVALID_MANGLE_RULE" || diag.RuleID != "overlay-bad-rule" ||
		diag.Predicate != "misspelled_pred" || diag.ItemKey == "" {
		t.Fatalf("unexpected rule diagnostic: %+v", diag)
	}
	if got.Truncated || len(got.FactStatusDiff) != 0 {
		t.Fatalf("rule diagnostic response must not claim a computed diff: %s", res.body)
	}
	if after := overlayViewBaseState(t, api); !bytes.Equal(overlayViewJSON(t, after), beforeJSON) {
		t.Fatal("eval changed base state on rule diagnostic")
	}

	goodID := createOverlayForTest(t, api)
	goodPath := overlayAPIPath + "/" + goodID
	draftRule := domain.RuleDef{
		ID: "overlay-draft-rule", OriginSpace: overlayViewSpace, Version: 1, Lifecycle: domain.LifecycleDraftLocal,
		MangleClause: "overlay_derived(X) :- overlay_signal(X).", HeadPredicate: "overlay_derived", HeadArity: 1,
	}
	validItems := append(overlayEvalRuleItems(), overlayEvalEvidence("alpha")...)
	validItems = append(validItems, domain.OverlayItem{Kind: domain.ItemRuleDef, RuleDef: &draftRule})
	overlayViewBatch(t, api, goodPath, 0, true, validItems)
	res = overlayViewRequest(t, api, http.MethodPost, goodPath+"/eval", adminHeaders(), map[string]any{"include_working": true})
	res.requireStatus(t, http.StatusOK)
	got = stage6Decode[overlayEvalWire](t, res.body)
	if len(got.StaticDiagnostics) != 0 {
		t.Fatalf("successful eval must expose empty diagnostics: %s", res.body)
	}
	foundWarning := false
	for _, warning := range got.Warnings {
		if warning.Code == "RULE_NOT_ACTIVE" && strings.Contains(warning.ItemKey, "overlay-draft-rule") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("expected RULE_NOT_ACTIVE warning for draft rule: %s", res.body)
	}
}

func TestOverlayEvalRetriesAcrossConcurrentBaseCommit(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, probe := newOverlayProbeAPI(t, store)
	admin := adminHeaders()
	createTestSpaces(t, api, admin, overlayViewSpace)
	seed := v2FactMutation(overlayViewSpace, "obs-base", "claim-base", "overlay_signal",
		domain.PolarityNegative, adminPrincipal, v2Person("person:baseline", "Baseline"))
	seed.Terms = []domain.TermDef{
		spaceTerm("person", domain.TermEntityKind, nil, false),
		spaceTerm("overlay_signal", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
	}
	for i := range seed.Terms {
		seed.Terms[i].OriginSpace = overlayViewSpace
	}
	v2ApplyMutation(t, api, admin, overlayViewSpace, "seed baseline", seed, http.StatusOK)
	overlayRegisterEntity(t, api, overlayViewSpace, "person:wiki-only", domain.VisibilityPublic)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
		overlayWikiItem("person:wiki-only", "Wiki-only edit", 0, false),
	})
	probe.mu.Lock()
	probe.afterRawState = func() {
		v2ApplyFact(t, api, admin, overlayViewSpace, "obs-concurrent", "claim-concurrent", "overlay_signal",
			domain.PolarityPositive, adminPrincipal, v2Person("person:concurrent", "Concurrent"))
	}
	probe.mu.Unlock()

	res := overlayViewRequest(t, api, http.MethodPost, path+"/eval", admin, map[string]any{"include_working": true})
	res.requireRouteRegistered(t)
	if res.status == http.StatusConflict {
		assertOverlayError(t, res.status, res.body, http.StatusConflict, "STALE_EPOCH")
		return
	}
	res.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayEvalWire](t, res.body)
	if len(got.FactStatusDiff) != 0 {
		t.Fatalf("wiki-only overlay reported a fact diff after concurrent commit: %s", res.body)
	}
	if got.Snapshot == nil || got.Snapshot.Facts[`overlay_signal("person:concurrent")`].Status != domain.StatusSupported {
		t.Fatalf("retried snapshot missing concurrent fact: %s", res.body)
	}
}

func TestOverlayEvalImportVisibilityMatchesBaseSnapshot(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	admin := adminHeaders()
	createTestSpaces(t, api, admin, overlayViewSpace, "/import-src")
	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	signal := spaceTerm("imported_signal", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	derived := spaceTerm("imported_derived", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	for _, term := range []*domain.TermDef{&kind, &signal, &derived} {
		term.OriginSpace = "/import-src"
		term.Visibility = domain.VisibilityPublic
	}
	rule := domain.RuleDef{
		ID: "imported-derive", OriginSpace: "/import-src", Version: 1, Lifecycle: domain.LifecycleActive,
		Visibility: domain.VisibilityPublic, MangleClause: "imported_derived(X) :- imported_signal(X).",
		HeadPredicate: "imported_derived", HeadArity: 1,
	}
	v2ApplyMutation(t, api, admin, "/import-src", "seed public import ontology",
		domain.WriteMutation{Terms: []domain.TermDef{kind, signal, derived}, Rules: []domain.RuleDef{rule}}, http.StatusOK)
	v2SetImports(t, api, admin, overlayViewSpace, []map[string]any{
		{"space_path": "/import-src", "mode": "ONTOLOGY_AND_RULES"},
	}, http.StatusOK)
	v2ApplyFact(t, api, admin, overlayViewSpace, "obs-local", "claim-local", "imported_signal",
		domain.PolarityPositive, adminPrincipal, v2Person("person:local", "Local"))
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id

	const localReader = "user:overlay-import-local"
	const authReader = "user:overlay-import-auth"
	overlayViewGrant(t, api, localReader, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, authReader, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, authReader, "/import-src", domain.PermRead)

	for _, tc := range []struct {
		name      string
		user      string
		derivedOK bool
	}{
		{name: "local_only_reader", user: localReader, derivedOK: false},
		{name: "authorized_reader", user: authReader, derivedOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := headersFor(protocol.PrincipalUser, tc.user)
			snapBody := v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", headers,
				map[string]any{"space_path": overlayViewSpace, "kind": space.QueryEvalSnapshot}, http.StatusOK)
			baseSnap := stage6Decode[space.QuerySpaceResp](t, snapBody).Snapshot
			evalRes := overlayViewRequest(t, api, http.MethodPost, path+"/eval", headers, map[string]any{})
			evalRes.requireRouteRegistered(t)
			evalRes.requireStatus(t, http.StatusOK)
			evalSnap := stage6Decode[overlayEvalWire](t, evalRes.body).Snapshot
			if baseSnap == nil || evalSnap == nil || !bytes.Equal(overlayViewJSON(t, baseSnap), overlayViewJSON(t, evalSnap)) {
				t.Fatalf("overlay eval snapshot diverged from QueryEvalSnapshot: base=%s eval=%s", snapBody, evalRes.body)
			}
			fact, hasFact := evalSnap.Facts[`imported_derived("person:local")`]
			if tc.derivedOK && (!hasFact || fact.Status != domain.StatusSupported) {
				t.Fatalf("authorized reader missing imported derivation: %s", evalRes.body)
			}
			if !tc.derivedOK && hasFact && fact.Status != domain.StatusUnknown {
				t.Fatalf("local-only reader received imported derivation: %s", evalRes.body)
			}
		})
	}
}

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
	overlayViewGrant(t, api, overlayViewReader, "/", domain.PermRead)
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
	res.requireRouteRegistered(t)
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
			res.requireRouteRegistered(t)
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
			res.requireRouteRegistered(t)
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
			privateResponse.requireRouteRegistered(t)
			assertOverlayMasked(t, privateResponse, missingResponse)
		})
	}
	t.Run("entity_owner_scope", func(t *testing.T) {
		privateResponse := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(overlayPrivate, ""), reader, nil)
		missingResponse := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(overlayMissing, ""), reader, nil)
		privateResponse.requireRouteRegistered(t)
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
		reject         func(map[string]any)
	}{
		{"mutation", "/api/v1/spaces/mutations", func() map[string]any {
			return map[string]any{"space_path": legacySpace, "summary": "legacy case header", "mutation": map[string]any{}}
		}, func(body map[string]any) { body["summary"] = "   " }},
		{"query", "/api/v1/spaces/query", func() map[string]any {
			return map[string]any{"space_path": legacySpace, "kind": space.QueryRawState}
		}, func(body map[string]any) { body["kind"] = "BOGUS_KIND" }},
		{"eval", "/api/v1/eval", func() map[string]any {
			return v2EvalReq("ROOTS", legacySpace, []string{"person:legacy"}, nil)
		}, func(body map[string]any) { body["mode"] = "BOGUS_MODE" }},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, value string
				omit, bad   bool
				rejected    bool
			}{
				{name: "omitted", omit: true},
				{name: "empty"},
				{name: "whitespace", value: " \t\n"},
				{name: "nonempty", value: " case-legacy "},
				{name: "malformed", value: "case-legacy", bad: true},
				{name: "decoded_rejection", value: "old", rejected: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := route.body()
					fields := body
					if mutation, ok := body["mutation"].(map[string]any); ok {
						fields = mutation
						mutation["observations"] = []domain.Observation{spaceTestObservation("obs-legacy-"+tc.name, legacySpace, "Legacy case evidence", adminPrincipal)}
					}
					if tc.rejected {
						route.reject(body)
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
					switch {
					case tc.bad:
						assertOverlayError(t, rec.Code, rec.Body.Bytes(), http.StatusBadRequest, "INVALID_INPUT")
					case tc.rejected:
						assertOverlayError(t, rec.Code, rec.Body.Bytes(), http.StatusBadRequest, "INVALID_INPUT")
						want = []string{"true"}
					default:
						overlayViewResponse{status: rec.Code, body: rec.Body.Bytes()}.requireStatus(t, http.StatusOK)
						if strings.TrimSpace(tc.value) != "" {
							want = []string{"true"}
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

func overlaySeedPredicate(t *testing.T, api *testAPI, space, name string, roles []domain.RoleDef) {
	t.Helper()
	term := spaceTerm(name, domain.TermPredicate, roles, false)
	term.OriginSpace = space
	v2ApplyMutation(t, api, adminHeaders(), space, "seed term "+name, domain.WriteMutation{Terms: []domain.TermDef{term}}, http.StatusOK)
}

func overlayGraphDiffRequest(
	t *testing.T,
	api *testAPI,
	overlayPath, query string,
	headers map[string]string,
) (overlayGraphWire, overlayViewResponse) {
	t.Helper()
	res := overlayViewRequest(t, api, http.MethodGet, overlayPath+"/graph-diff"+query, headers, nil)
	res.requireRouteRegistered(t)
	res.requireStatus(t, http.StatusOK)
	return stage6Decode[overlayGraphWire](t, res.body), res
}

func overlayGraphNodeByID(nodes []overlayGraphNodeWire, entityID string) (overlayGraphNodeWire, bool) {
	for _, node := range nodes {
		if node.EntityID == entityID {
			return node, true
		}
	}
	return overlayGraphNodeWire{}, false
}

func overlayGraphHasLink(edges []overlayGraphEdgeWire, linkID string) (overlayGraphEdgeWire, bool) {
	for _, edge := range edges {
		if edge.LinkID == linkID {
			return edge, true
		}
	}
	return overlayGraphEdgeWire{}, false
}

func TestOverlayGraphDefaultViewShowsPeerProposalAndRevocation(t *testing.T) {
	t.Parallel()
	const sourceID = "person:peer-default-source"
	for _, tc := range []struct {
		name       string
		revoke     bool
		linkID     string
		wantStatus string
		wantCand   bool
	}{
		{"proposal_only", false, "peer-default-propose", "ADDED", true},
		{"active_revocation_only", true, "peer-default-revoke", "REMOVED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api, path, reader := newOverlayPrivacyFixture(t)
			overlayRegisterEntity(t, api, overlayViewSpace, sourceID, domain.VisibilityPublic)
			v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-peer-source", "claim-peer-source", "flagged",
				domain.PolarityPositive, adminPrincipal, v2Person(sourceID, "Peer source"))
			var items []domain.OverlayItem
			if tc.revoke {
				basePeer := *overlayPeerItem(tc.linkID, sourceID, "/general", overlayPublic).PeerLinkPropose
				basePeer.EvidenceClaimID = "claim-peer-source"
				v2Call(t, api, http.MethodPost, "/api/v1/links", adminHeaders(), basePeer, http.StatusCreated)
				cat, _ := fetchCatalog(t, api, adminHeaders())
				link := cat.Catalog.PeerLinks[basePeer.LinkID]
				if link.Status != domain.PeerLinkActive {
					v2Call(t, api, http.MethodPost, "/api/v1/links/"+basePeer.LinkID+"/review", adminHeaders(),
						map[string]any{"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "seed active peer link"},
						http.StatusOK)
				}
				items = []domain.OverlayItem{{Kind: domain.ItemPeerLinkRevoke, PeerLinkRevoke: &domain.RevokePeerLinkReq{
					LinkID: basePeer.LinkID, Reason: "revoked in overlay",
				}}}
			} else {
				proposal := *overlayPeerItem(tc.linkID, sourceID, "/general", overlayPublic).PeerLinkPropose
				proposal.EvidenceClaimID = "claim-peer-source"
				items = []domain.OverlayItem{{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &proposal}}
			}
			overlayViewBatch(t, api, path, 0, true, items)
			got, res := overlayGraphDiffRequest(t, api, path, "?include_working=true", reader)
			sourceNode, ok := overlayGraphNodeByID(got.Nodes, sourceID)
			if !ok || sourceNode.Status != "MODIFIED" {
				t.Fatalf("default peer diff missing MODIFIED source: %s", res.body)
			}
			targetNode, ok := overlayGraphNodeByID(got.Nodes, overlayPublic)
			if !ok || targetNode.Status != "BASE_UNCHANGED" {
				t.Fatalf("default peer diff missing BASE_UNCHANGED endpoint context: %s", res.body)
			}
			edge, ok := overlayGraphHasLink(got.Edges, tc.linkID)
			if !ok || edge.From != sourceID || edge.To != overlayPublic || edge.Predicate != "took_part" ||
				edge.Status != tc.wantStatus || edge.IsCandidate != tc.wantCand {
				t.Fatalf("default peer diff edge=%+v ok=%t want %s link %s: %s", edge, ok, tc.wantStatus, tc.linkID, res.body)
			}
		})
	}
}

func TestOverlayGraphContextStaysAdjacentToChangesAndFocus(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	const (
		a1 = "person:ctx-a1"
		a2 = "person:ctx-a2"
		z1 = "person:ctx-z1"
		z2 = "person:ctx-z2"
	)
	overlaySeedPredicate(t, api, overlayViewSpace, "ctx_link", []domain.RoleDef{
		{Name: "from", EntityKind: "person"},
		{Name: "to", EntityKind: "person"},
	})
	for _, id := range []string{a1, a2, z1, z2} {
		overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
	}
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-ctx-a", "claim-ctx-a", "ctx_link",
		domain.PolarityPositive, adminPrincipal, v2Person(a1, "A1"), v2Person(a2, "A2"))
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-ctx-z", "claim-ctx-z", "ctx_link",
		domain.PolarityPositive, adminPrincipal, v2Person(z1, "Z1"), v2Person(z2, "Z2"))
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{overlayWikiItem(z1, "Z1 edit", 0, false)})

	got, res := overlayGraphDiffRequest(t, api, path, "?include_working=true&diff_only=false&max_nodes=2", reader)
	if got.Truncated || len(got.Nodes) != 2 || got.Nodes[0].EntityID != z1 || got.Nodes[1].EntityID != z2 {
		t.Fatalf("context graph nodes=%+v truncated=%t want [%s %s]: %s", got.Nodes, got.Truncated, z1, z2, res.body)
	}
	for _, node := range got.Nodes {
		if node.EntityID == a1 || node.EntityID == a2 {
			t.Fatalf("unrelated component leaked into context graph: %+v", node)
		}
	}
	for _, edge := range got.Edges {
		if edge.From == a1 || edge.From == a2 || edge.To == a1 || edge.To == a2 {
			t.Fatalf("unrelated component edge leaked into context graph: %+v", edge)
		}
	}
	foundEdge := false
	for _, edge := range got.Edges {
		if edge.From == z1 && edge.To == z2 && edge.Predicate == "ctx_link" && edge.Status == "BASE_UNCHANGED" {
			foundEdge = true
		}
	}
	if !foundEdge {
		t.Fatalf("context graph lost the changed node's adjacency edge: %s", res.body)
	}

	emptyID := createOverlayForTest(t, api)
	emptyPath := overlayAPIPath + "/" + emptyID
	focus, focusRes := overlayGraphDiffRequest(t, api, emptyPath,
		"?include_working=true&center_entity_id="+url.QueryEscape(a1)+"&max_nodes=2", reader)
	if focus.Truncated || len(focus.Nodes) != 2 || focus.Nodes[0].EntityID != a1 || focus.Nodes[1].EntityID != a2 {
		t.Fatalf("focus context nodes=%+v truncated=%t want [%s %s]: %s", focus.Nodes, focus.Truncated, a1, a2, focusRes.body)
	}
	for _, node := range focus.Nodes {
		if node.Status != "BASE_UNCHANGED" {
			t.Fatalf("focus context node status=%s want BASE_UNCHANGED: %+v", node.Status, node)
		}
	}
}

func TestOverlayGraphHidesPeerTargetWhenNoLongerViewerReadable(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	const sourceID = "person:peer-vis-source"
	overlayRegisterEntity(t, api, overlayViewSpace, sourceID, domain.VisibilityPublic)
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-peer-vis", "claim-peer-vis", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(sourceID, "Peer visibility source"))
	proposal := *overlayPeerItem("peer-visibility", sourceID, "/general", overlayPublic).PeerLinkPropose
	proposal.EvidenceClaimID = "claim-peer-vis"
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &proposal}})

	before, beforeRes := overlayGraphDiffRequest(t, api, path, "?include_working=true&diff_only=false", reader)
	if edge, ok := overlayGraphHasLink(before.Edges, "peer-visibility"); !ok || edge.To != overlayPublic {
		t.Fatalf("public peer target missing from graph: %s", beforeRes.body)
	}

	v2Call(t, api, http.MethodPut, "/api/v1/entities/"+url.PathEscape(overlayPublic)+"/settings", adminHeaders(),
		map[string]any{"space_path": "/general", "visibility": "PRIVATE"}, http.StatusOK)
	after, afterRes := overlayGraphDiffRequest(t, api, path, "?include_working=true&diff_only=false", reader)
	if bytes.Contains(afterRes.body, []byte(overlayPublic)) || bytes.Contains(afterRes.body, []byte("peer-visibility")) {
		t.Fatalf("graph leaked non-referenceable peer target: %s", afterRes.body)
	}
	if sourceNode, ok := overlayGraphNodeByID(after.Nodes, sourceID); !ok || sourceNode.Status != "MODIFIED" {
		t.Fatalf("graph lost the visible source change after target became private: %s", afterRes.body)
	}
}

func TestOverlayGraphDegreeAndFoldingUseAuthorizedAdjacency(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	createTestSpaces(t, api, adminHeaders(), overlayViewSpace)
	const (
		authorized = "user:degree-authorized"
		restricted = "user:degree-restricted"
		hub        = "person:degree-hub"
		external   = "person:degree-ext"
	)
	overlayRegisterEntity(t, api, "/general", external, domain.VisibilityPublic)
	overlayViewGrant(t, api, authorized, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, restricted, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, authorized, "/general", domain.PermRead)

	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	term := spaceTerm("degree_link", domain.TermPredicate, []domain.RoleDef{
		{Name: "from", EntityKind: "person"},
		{Name: "to", EntityKind: "person"},
	}, false)
	kind.OriginSpace, term.OriginSpace = overlayViewSpace, overlayViewSpace
	items := []domain.OverlayItem{
		{Kind: domain.ItemTermDef, TermDef: &kind},
		{Kind: domain.ItemTermDef, TermDef: &term},
		overlayEntity(hub),
	}
	mut := domain.WriteMutation{
		Observations: []domain.Observation{spaceTestObservation("obs-degree", overlayViewSpace, "Degree fixture", adminPrincipal)},
		Mentions:     []domain.ScopedMention{spaceTestMention(hub, "obs-degree", "person", "Hub")},
	}
	for i := 0; i < 49; i++ {
		local := fmt.Sprintf("person:degree-local-%02d", i)
		items = append(items, overlayEntity(local))
		mut.Mentions = append(mut.Mentions, spaceTestMention(local, "obs-degree", "person", local))
		mut.Claims = append(mut.Claims, spaceTestClaim(fmt.Sprintf("claim-degree-%02d", i), "obs-degree", "degree_link",
			[]string{hub, local}, domain.PolarityPositive, adminPrincipal))
	}
	mut.Mentions = append(mut.Mentions, spaceTestMention(external, "obs-degree", "person", "External"))
	mut.Claims = append(mut.Claims, spaceTestClaim("claim-degree-ext", "obs-degree", "degree_link",
		[]string{hub, external}, domain.PolarityPositive, adminPrincipal))
	items = append(items, overlayEvidenceItems(mut)...)
	overlayViewBatch(t, api, path, 0, true, items)

	for _, tc := range []struct {
		name       string
		headers    map[string]string
		wantDegree int
		wantFold   bool
	}{
		{"restricted_reader", headersFor(protocol.PrincipalUser, restricted), 49, false},
		{"authorized_reader", headersFor(protocol.PrincipalUser, authorized), 50, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, res := overlayGraphDiffRequest(t, api, path,
				"?include_working=true&center_entity_id="+url.QueryEscape(hub)+"&max_nodes=5", tc.headers)
			node, ok := overlayGraphNodeByID(got.Nodes, hub)
			if !ok || node.TotalDegree != tc.wantDegree || node.FoldedSuperNode != tc.wantFold || !got.Truncated {
				t.Fatalf("hub node=%+v ok=%t truncated=%t want degree=%d folded=%t: %s",
					node, ok, got.Truncated, tc.wantDegree, tc.wantFold, res.body)
			}
			if !tc.wantFold && bytes.Contains(res.body, []byte(external)) {
				t.Fatalf("restricted graph disclosed unreadable cross-space neighbor: %s", res.body)
			}
		})
	}
}

func TestOverlayGraphClaimCountsReflectEffectiveClaims(t *testing.T) {
	t.Parallel()
	const (
		personA = "person:claim-a"
		personX = "person:claim-x"
		personY = "person:claim-y"
	)
	t.Run("observation_retraction_counts_distinct_claims", func(t *testing.T) {
		t.Parallel()
		store := newOverlayStore(t)
		api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
		stage6Setup(t, api, overlayViewSpace)
		for _, id := range []string{personA, personX, personY} {
			overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
		}
		term := spaceTerm("count_link", domain.TermPredicate, []domain.RoleDef{
			{Name: "from", EntityKind: "person"},
			{Name: "to", EntityKind: "person"},
		}, false)
		term.OriginSpace = overlayViewSpace
		v2ApplyMutation(t, api, adminHeaders(), overlayViewSpace, "seed two claims", domain.WriteMutation{
			Terms:        []domain.TermDef{term},
			Observations: []domain.Observation{spaceTestObservation("obs-count", overlayViewSpace, "Two claims", adminPrincipal)},
			Mentions: []domain.ScopedMention{
				spaceTestMention(personA, "obs-count", "person", "A"),
				spaceTestMention(personX, "obs-count", "person", "X"),
				spaceTestMention(personY, "obs-count", "person", "Y"),
			},
			Claims: []domain.Claim{
				spaceTestClaim("claim-count-1", "obs-count", "count_link", []string{personA, personX}, domain.PolarityPositive, adminPrincipal),
				spaceTestClaim("claim-count-2", "obs-count", "count_link", []string{personA, personY}, domain.PolarityPositive, adminPrincipal),
			},
		}, http.StatusOK)
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		tomb := domain.Tombstone{ID: "tomb-count-obs", TargetKind: domain.TargetObservation, TargetID: "obs-count",
			Reason: "retract observation", Author: adminPrincipal}
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{{Kind: domain.ItemTombstone, Tombstone: &tomb}})
		got, res := overlayGraphDiffRequest(t, api, path,
			"?include_working=true&center_entity_id="+url.QueryEscape(personA)+"&diff_only=false", adminHeaders())
		node, ok := overlayGraphNodeByID(got.Nodes, personA)
		if !ok || node.RetractedClaims != 2 || node.AddedClaims != 0 {
			t.Fatalf("node=%+v ok=%t want retracted_claims=2: %s", node, ok, res.body)
		}
	})

	t.Run("self_relation_counts_one_added_claim", func(t *testing.T) {
		t.Parallel()
		store := newOverlayStore(t)
		api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
		stage6Setup(t, api, overlayViewSpace)
		overlayRegisterEntity(t, api, overlayViewSpace, personA, domain.VisibilityPublic)
		overlaySeedPredicate(t, api, overlayViewSpace, "self_link", []domain.RoleDef{
			{Name: "from", EntityKind: "person"},
			{Name: "to", EntityKind: "person"},
		})
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		mut := domain.WriteMutation{
			Observations: []domain.Observation{spaceTestObservation("obs-self", overlayViewSpace, "Self relation", adminPrincipal)},
			Mentions:     []domain.ScopedMention{spaceTestMention(personA, "obs-self", "person", "A")},
			Claims: []domain.Claim{spaceTestClaim("claim-self", "obs-self", "self_link", []string{personA, personA},
				domain.PolarityPositive, adminPrincipal)},
		}
		overlayViewBatch(t, api, path, 0, true, overlayEvidenceItems(mut))
		got, res := overlayGraphDiffRequest(t, api, path,
			"?include_working=true&center_entity_id="+url.QueryEscape(personA)+"&diff_only=false", adminHeaders())
		node, ok := overlayGraphNodeByID(got.Nodes, personA)
		if !ok || node.AddedClaims != 1 || node.RetractedClaims != 0 {
			t.Fatalf("node=%+v ok=%t want added_claims=1: %s", node, ok, res.body)
		}
	})

	t.Run("scalar_literal_matching_entity_id_leaves_entity_unchanged", func(t *testing.T) {
		t.Parallel()
		store := newOverlayStore(t)
		api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
		stage6Setup(t, api, overlayViewSpace)
		overlayRegisterEntity(t, api, overlayViewSpace, personA, domain.VisibilityPublic)
		overlayRegisterEntity(t, api, overlayViewSpace, personX, domain.VisibilityPublic)
		overlaySeedPredicate(t, api, overlayViewSpace, "label_only", []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "label", EntityKind: "string"},
		})
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		mut := domain.WriteMutation{
			Observations: []domain.Observation{spaceTestObservation("obs-scalar", overlayViewSpace, "Scalar literal", adminPrincipal)},
			Mentions: []domain.ScopedMention{
				spaceTestMention(personA, "obs-scalar", "person", "A"),
				spaceTestMention(personX, "obs-scalar", "person", "literal matching X"),
			},
			Claims: []domain.Claim{spaceTestClaim("claim-scalar", "obs-scalar", "label_only", []string{personA, personX},
				domain.PolarityPositive, adminPrincipal)},
		}
		overlayViewBatch(t, api, path, 0, true, overlayEvidenceItems(mut))
		got, res := overlayGraphDiffRequest(t, api, path,
			"?include_working=true&center_entity_id="+url.QueryEscape(personX)+"&diff_only=false", adminHeaders())
		node, ok := overlayGraphNodeByID(got.Nodes, personX)
		if !ok || node.Status != "BASE_UNCHANGED" || node.AddedClaims != 0 || node.RetractedClaims != 0 {
			t.Fatalf("scalar target node=%+v ok=%t want BASE_UNCHANGED with zero claims: %s", node, ok, res.body)
		}
		for _, edge := range got.Edges {
			if edge.From == personX || edge.To == personX {
				t.Fatalf("scalar literal created entity edge: %+v", edge)
			}
		}
	})

	t.Run("retracting_claim_tombstone_restores_claim_and_edge", func(t *testing.T) {
		t.Parallel()
		store := newOverlayStore(t)
		api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
		stage6Setup(t, api, overlayViewSpace)
		for _, id := range []string{personA, personX} {
			overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
		}
		overlaySeedPredicate(t, api, overlayViewSpace, "restore_link", []domain.RoleDef{
			{Name: "from", EntityKind: "person"},
			{Name: "to", EntityKind: "person"},
		})
		v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs-restore", "claim-restore", "restore_link",
			domain.PolarityPositive, adminPrincipal, v2Person(personA, "A"), v2Person(personX, "X"))
		v2ApplyMutation(t, api, adminHeaders(), overlayViewSpace, "retract base claim", domain.WriteMutation{
			Tombstones: []domain.Tombstone{{
				ID: "tomb-restore-claim", TargetKind: domain.TargetClaim, TargetID: "claim-restore",
				Reason: "retracted in base", Author: adminPrincipal,
			}},
		}, http.StatusOK)
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		restore := domain.Tombstone{ID: "tomb-restore-tombstone", TargetKind: domain.TargetTombstone,
			TargetID: "tomb-restore-claim", Reason: "restore claim", Author: adminPrincipal}
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{{Kind: domain.ItemTombstone, Tombstone: &restore}})
		got, res := overlayGraphDiffRequest(t, api, path,
			"?include_working=true&center_entity_id="+url.QueryEscape(personA), adminHeaders())
		node, ok := overlayGraphNodeByID(got.Nodes, personA)
		if !ok || node.AddedClaims != 1 {
			t.Fatalf("restored node=%+v ok=%t want added_claims=1: %s", node, ok, res.body)
		}
		foundEdge := false
		for _, edge := range got.Edges {
			if edge.From == personA && edge.To == personX && edge.Predicate == "restore_link" && edge.Status == "ADDED" {
				foundEdge = true
			}
		}
		if !foundEdge {
			t.Fatalf("restored claim edge missing from default diff: %s", res.body)
		}
	})
}

func TestOverlayGraphBaseAdjacencyParityAfterImportRemoval(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	admin := adminHeaders()
	createTestSpaces(t, api, admin, overlayViewSpace, "/import-graph")
	const (
		personA = "person:parity-a"
		personB = "person:parity-b"
	)
	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	related := spaceTerm("related_imported", domain.TermPredicate, []domain.RoleDef{
		{Name: "from", EntityKind: "person"},
		{Name: "to", EntityKind: "person"},
	}, false)
	for _, term := range []*domain.TermDef{&kind, &related} {
		term.OriginSpace = "/import-graph"
		term.Visibility = domain.VisibilityPublic
	}
	v2ApplyMutation(t, api, admin, "/import-graph", "seed public import ontology",
		domain.WriteMutation{Terms: []domain.TermDef{kind, related}}, http.StatusOK)
	v2SetImports(t, api, admin, overlayViewSpace, []map[string]any{
		{"space_path": "/import-graph", "mode": "ONTOLOGY_AND_RULES"},
	}, http.StatusOK)
	for _, id := range []string{personA, personB} {
		overlayRegisterEntity(t, api, overlayViewSpace, id, domain.VisibilityPublic)
	}
	v2ApplyFact(t, api, admin, overlayViewSpace, "obs-parity", "claim-parity", "related_imported",
		domain.PolarityPositive, adminPrincipal, v2Person(personA, "A"), v2Person(personB, "B"))
	v2SetImports(t, api, admin, overlayViewSpace, []map[string]any{}, http.StatusOK)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{overlayWikiItem(personA, "Wiki-only edit", 0, false)})

	got, res := overlayGraphDiffRequest(t, api, path, "?include_working=true&diff_only=false", admin)
	foundEdge := false
	for _, edge := range got.Edges {
		if edge.Status != "BASE_UNCHANGED" {
			t.Fatalf("wiki-only overlay changed a historical edge: %+v", edge)
		}
		if edge.From == personA && edge.To == personB && edge.Predicate == "related_imported" {
			foundEdge = true
		}
	}
	if !foundEdge {
		t.Fatalf("historical edge missing after import removal: %s", res.body)
	}
}

func TestOverlayGraphEntityRegistrationReplayStaysUnchanged(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	stage6Setup(t, api, overlayViewSpace)
	const entityID = "person:replay-a"
	overlayRegisterEntity(t, api, overlayViewSpace, entityID, domain.VisibilityPublic)
	cat, _ := fetchCatalog(t, api, adminHeaders())
	baseReg, ok := cat.Catalog.EntityRegistry[entityID]
	if !ok {
		t.Fatalf("base fixture missing registered entity %s", entityID)
	}
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	replay := baseReg
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{{Kind: domain.ItemEntityReg, EntityReg: &replay}})

	got, res := overlayGraphDiffRequest(t, api, path, "?include_working=true", adminHeaders())
	if len(got.Nodes) != 0 || got.TotalChangedEntities != 0 || got.Truncated {
		t.Fatalf("registration replay produced changed graph nodes: %s", res.body)
	}
	centered, centeredRes := overlayGraphDiffRequest(t, api, path,
		"?include_working=true&center_entity_id="+url.QueryEscape(entityID), adminHeaders())
	node, ok := overlayGraphNodeByID(centered.Nodes, entityID)
	if !ok || node.Status != "BASE_UNCHANGED" {
		t.Fatalf("replayed registration did not remain BASE_UNCHANGED as center: %s", centeredRes.body)
	}

	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{overlayWikiItem(entityID, "One wiki edit", 0, false)})
	edited, editedRes := overlayGraphDiffRequest(t, api, path,
		"?include_working=true&center_entity_id="+url.QueryEscape(entityID), adminHeaders())
	node, ok = overlayGraphNodeByID(edited.Nodes, entityID)
	if !ok || node.Status != "MODIFIED" || !node.WikiChanged {
		t.Fatalf("wiki edit did not classify entity MODIFIED: %s", editedRes.body)
	}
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
		first.requireRouteRegistered(t)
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
		visible.requireRouteRegistered(t)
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

type overlayCountingWikiStore struct {
	collab.Store
	mu    sync.Mutex
	reads []string
}

func (s *overlayCountingWikiStore) GetWikiDocument(ctx context.Context, entityID string, version uint64) (collab.WikiDocument, error) {
	s.mu.Lock()
	s.reads = append(s.reads, entityID)
	s.mu.Unlock()
	return s.Store.GetWikiDocument(ctx, entityID, version)
}

func (s *overlayCountingWikiStore) takeReads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads := slices.Clone(s.reads)
	s.reads = nil
	return reads
}

type overlayOnlyStore struct {
	collab.OverlayStore
}

func overlayCreateInSpace(t *testing.T, api *testAPI, spacePath, title string) string {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, overlayAPIPath, adminHeaders(), map[string]any{
		"space_path": spacePath, "title": title,
	}, http.StatusCreated)
	var created struct {
		OverlayID string `json:"overlay_id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.OverlayID == "" {
		t.Fatalf("decode created overlay %s: %v", raw, err)
	}
	return created.OverlayID
}

func TestOverlayEntityBaseCollisionAndMentionAuth(t *testing.T) {
	t.Parallel()
	baseStore := newOverlayStore(t)
	counting := &overlayCountingWikiStore{Store: baseStore}
	api, _ := newOverlayViewAPI(t, counting, overlayStoreFrom(baseStore))
	stage6Setup(t, api, overlayViewSpace, "/vault")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/vault", domain.PermRead|domain.PermWrite|domain.PermGovern)
	setTestVaultFence(t, api, adminHeaders(), "/vault", true)

	const (
		collideID = "person:auth-collide"
		mentionID = "person:auth-mention"
		newID     = "person:auth-overlay-new"
		reader    = "user:auth-overlay-only"
	)
	overlayViewGrant(t, api, reader, overlayViewSpace, domain.PermRead)
	readerHeaders := headersFor(protocol.PrincipalUser, reader)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)

	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	kind.OriginSpace = overlayViewSpace
	observation := spaceTestObservation("obs-auth-mention", overlayViewSpace, "Mention-only fixture", adminPrincipal)
	mention := spaceTestMention(mentionID, "obs-auth-mention", "person", "Mention Only")
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
		{Kind: domain.ItemTermDef, TermDef: &kind},
		overlayEntity(collideID),
		overlayEntity(newID),
		{Kind: domain.ItemObservation, Observation: &observation},
		{Kind: domain.ItemMention, Mention: &mention},
	})
	overlayRegisterEntity(t, api, "/vault", collideID, domain.VisibilityPrivate)
	overlayPublishBaseWiki(t, api, collideID, "Restricted colliding base page", 0)
	counting.takeReads()

	denied := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(collideID, "?include_working=true"), readerHeaders, nil)
	denied.requireRouteRegistered(t)
	assertOverlayError(t, denied.status, denied.body, http.StatusNotFound, "NOT_FOUND")
	if reads := counting.takeReads(); len(reads) != 0 {
		t.Fatalf("overlay entity route read Wiki for an authorized base collision: %v", reads)
	}
	missing := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute("person:auth-missing", "?include_working=true"), readerHeaders, nil)
	assertOverlayMasked(t, denied, missing)
	if reads := counting.takeReads(); len(reads) != 0 {
		t.Fatalf("missing entity read touched Wiki: %v", reads)
	}

	mentionRes := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(mentionID, "?include_working=true"), readerHeaders, nil)
	mentionRes.requireRouteRegistered(t)
	assertOverlayError(t, mentionRes.status, mentionRes.body, http.StatusNotFound, "NOT_FOUND")
	if reads := counting.takeReads(); len(reads) != 0 {
		t.Fatalf("mention-only ID read touched Wiki: %v", reads)
	}

	newRes := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(newID, "?include_working=true"), readerHeaders, nil)
	newRes.requireRouteRegistered(t)
	newRes.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayEntityWire](t, newRes.body)
	if got.Status != "ADDED" || got.Owner != overlayViewSpace || got.InOverlaySpace == nil || !*got.InOverlaySpace || got.Deleted {
		t.Fatalf("overlay-only registration must stay readable and ADDED: %s", newRes.body)
	}
}

func TestOverlayEntityUsesConfiguredWikiBackendAndNoCatalogWrites(t *testing.T) {
	t.Parallel()
	wikiStore := newOverlayStore(t)
	overlayBackend := newOverlayStore(t)
	overlayOnly := &overlayOnlyStore{OverlayStore: overlayStoreFrom(overlayBackend)}
	api, probe := newOverlayProbeAPIWithStores(t, wikiStore, overlayOnly)
	stage6Setup(t, api, overlayViewSpace)
	const (
		withDoc = "person:wiki-backend-doc"
		noDoc   = "person:wiki-backend-empty"
	)
	overlayRegisterEntity(t, api, overlayViewSpace, withDoc, domain.VisibilityPublic)
	overlayRegisterEntity(t, api, overlayViewSpace, noDoc, domain.VisibilityPublic)
	overlayPublishBaseWiki(t, api, withDoc, "Configured backend text", 0)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)

	wikiRaw := v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape(withDoc), adminHeaders(), nil, http.StatusOK)
	wikiDoc := stage6Decode[server.WikiReadResp](t, wikiRaw)
	probe.mu.Lock()
	probe.catalogWrites = 0
	probe.mu.Unlock()

	overlayRes := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(withDoc, "?include_working=true"), adminHeaders(), nil)
	overlayRes.requireRouteRegistered(t)
	overlayRes.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayEntityWire](t, overlayRes.body)
	if wikiDoc.Version != 1 || got.BaseVersion == nil || *got.BaseVersion != wikiDoc.Version ||
		got.BaseMarkdown != wikiDoc.ContentMarkdown || got.Content != wikiDoc.ContentMarkdown ||
		got.BaseMarkdown != "Configured backend text" {
		t.Fatalf("overlay base did not match configured Wiki backend: wiki=%+v overlay=%s", wikiDoc, overlayRes.body)
	}

	emptyRes := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(noDoc, "?include_working=true"), adminHeaders(), nil)
	emptyRes.requireStatus(t, http.StatusOK)
	empty := stage6Decode[overlayEntityWire](t, emptyRes.body)
	if empty.BaseVersion == nil || *empty.BaseVersion != 0 || empty.BaseMarkdown != "" || empty.Content != "" {
		t.Fatalf("registered entity without document must report version 0: %s", emptyRes.body)
	}
	probe.mu.Lock()
	writes := probe.catalogWrites
	probe.mu.Unlock()
	if writes != 0 {
		t.Fatalf("overlay entity reads emitted %d catalog writes", writes)
	}
}

func TestOverlayEntityOutsideReadUnchangedWithOwnerKind(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	stage6Setup(t, api, "/work")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/general", domain.PermRead|domain.PermWrite|domain.PermGovern)
	v2SetImports(t, api, adminHeaders(), "/general", v2RootImports(), http.StatusOK)

	const (
		outsideID = "person:outside-kind"
		reader    = "user:outside-kind-reader"
	)
	overlayRegisterEntity(t, api, "/general", outsideID, domain.VisibilityPublic)
	v2ApplyFact(t, api, adminHeaders(), "/general", "obs-outside-kind", "claim-outside-kind", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(outsideID, "Outside Person"))
	overlayPublishBaseWiki(t, api, outsideID, "Outside base page", 0)
	overlayViewGrant(t, api, reader, "/work", domain.PermRead)
	overlayViewGrant(t, api, reader, "/general", domain.PermRead)
	readerHeaders := headersFor(protocol.PrincipalUser, reader)
	overlayPath := overlayAPIPath + "/" + overlayCreateInSpace(t, api, "/work", "work overlay")

	assertOutside := func(t *testing.T, stage string) {
		t.Helper()
		res := overlayViewRequest(t, api, http.MethodGet,
			overlayPath+overlayEntityRoute(outsideID, "?include_working=true"), readerHeaders, nil)
		res.requireRouteRegistered(t)
		res.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEntityWire](t, res.body)
		if got.EntityKind != "person" || got.Status != "BASE_UNCHANGED" || got.Owner != "/general" ||
			got.InOverlaySpace == nil || *got.InOverlaySpace || got.BaseVersion == nil || *got.BaseVersion != 1 ||
			got.BaseMarkdown != "Outside base page" || got.Content != "Outside base page" || got.Deleted {
			t.Fatalf("%s: outside entity projected overlay changes or wrong owner kind: %s", stage, res.body)
		}
	}
	assertOutside(t, "before_local_claim")

	kind := spaceTerm("person", domain.TermEntityKind, nil, false)
	flagged := spaceTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)
	kind.OriginSpace, flagged.OriginSpace = "/work", "/work"
	localObs := spaceTestObservation("obs-work-local", "/work", "Local claim naming outside person", adminPrincipal)
	localMention := spaceTestMention(outsideID, "obs-work-local", "person", "Outside Person")
	localClaim := spaceTestClaim("claim-work-local", "obs-work-local", "flagged", []string{outsideID}, domain.PolarityPositive, adminPrincipal)
	overlayViewBatch(t, api, overlayPath, 0, true, []domain.OverlayItem{
		{Kind: domain.ItemTermDef, TermDef: &kind},
		{Kind: domain.ItemTermDef, TermDef: &flagged},
		{Kind: domain.ItemObservation, Observation: &localObs},
		{Kind: domain.ItemMention, Mention: &localMention},
		{Kind: domain.ItemClaim, Claim: &localClaim},
	})
	assertOutside(t, "after_local_claim")
}

func TestOverlayEntityRedactionUsesBaseWikiAndOverlayRetraction(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	stage6Setup(t, api, overlayViewSpace)
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/general", domain.PermRead|domain.PermWrite|domain.PermGovern)
	v2SetImports(t, api, adminHeaders(), "/general", v2RootImports(), http.StatusOK)

	const (
		outsideID  = "person:redact-outside"
		outsideObs = "obs-outside-active"
		localID    = "person:redact-local"
		localObs   = "obs-local-active"
		reader     = "user:redact-reader"
	)
	overlayRegisterEntity(t, api, "/general", outsideID, domain.VisibilityPublic)
	v2ApplyFact(t, api, adminHeaders(), "/general", outsideObs, "claim-outside-active", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(outsideID, "Outside Redact"))
	overlayPublishBaseWiki(t, api, outsideID, "Outside citation [[obs:"+outsideObs+"]]", 0)

	overlayRegisterEntity(t, api, overlayViewSpace, localID, domain.VisibilityPublic)
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, localObs, "claim-local-active", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(localID, "Local Redact"))
	overlayPublishBaseWiki(t, api, localID, "Base citation [[obs:"+localObs+"]]", 0)

	overlayViewGrant(t, api, reader, overlayViewSpace, domain.PermRead)
	overlayViewGrant(t, api, reader, "/general", domain.PermRead)
	readerHeaders := headersFor(protocol.PrincipalUser, reader)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)

	t.Run("outside_base_matches_normal_wiki", func(t *testing.T) {
		wikiRaw := v2Call(t, api, http.MethodGet, wikiAPI+url.PathEscape(outsideID), readerHeaders, nil, http.StatusOK)
		wikiDoc := stage6Decode[server.WikiReadResp](t, wikiRaw)
		if !strings.Contains(wikiDoc.ContentMarkdown, "[[obs:"+outsideObs+"]]") {
			t.Fatalf("normal Wiki must show the readable owner observation: %s", wikiRaw)
		}
		res := overlayViewRequest(t, api, http.MethodGet,
			path+overlayEntityRoute(outsideID, "?include_working=true"), readerHeaders, nil)
		res.requireRouteRegistered(t)
		res.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEntityWire](t, res.body)
		if got.BaseMarkdown != wikiDoc.ContentMarkdown || !strings.Contains(got.BaseMarkdown, "[[obs:"+outsideObs+"]]") {
			t.Fatalf("overlay base_markdown diverged from normal Wiki redaction: overlay=%s wiki=%s", res.body, wikiRaw)
		}
	})

	t.Run("overlay_observation_retraction_redacts_only_overlay", func(t *testing.T) {
		tomb := domain.Tombstone{
			ID: "tomb-local-obs", TargetKind: domain.TargetObservation, TargetID: localObs,
			Reason: "overlay retraction", Seq: 1, Author: adminPrincipal,
		}
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{{Kind: domain.ItemTombstone, Tombstone: &tomb}})
		res := overlayViewRequest(t, api, http.MethodGet,
			path+overlayEntityRoute(localID, "?include_working=true"), readerHeaders, nil)
		res.requireRouteRegistered(t)
		res.requireStatus(t, http.StatusOK)
		got := stage6Decode[overlayEntityWire](t, res.body)
		if !strings.Contains(got.BaseMarkdown, "[[obs:"+localObs+"]]") {
			t.Fatalf("base citation must remain visible after local overlay retraction: %s", res.body)
		}
		if strings.Contains(got.Content, "[[obs:"+localObs+"]]") || !strings.Contains(got.Content, "[[redacted_obs|[受限依据]]]") {
			t.Fatalf("overlay citation must be redacted after local observation retraction: %s", res.body)
		}
	})
}

func TestOverlayEntityDeletedWikiOnOverlayRegistrationIsRemoved(t *testing.T) {
	t.Parallel()
	api, path, reader := newOverlayPrivacyFixture(t)
	const entityID = "person:deleted-overlay-reg"
	entity := overlayEntity(entityID)
	entity.EntityReg.Visibility = domain.VisibilityPublic
	overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
		entity,
		overlayWikiItem(entityID, "", 0, true),
	})

	res := overlayViewRequest(t, api, http.MethodGet, path+overlayEntityRoute(entityID, "?include_working=true"), reader, nil)
	res.requireRouteRegistered(t)
	res.requireStatus(t, http.StatusOK)
	got := stage6Decode[overlayEntityWire](t, res.body)
	if got.Status != "REMOVED" || !got.Deleted || got.Owner != overlayViewSpace ||
		got.InOverlaySpace == nil || !*got.InOverlaySpace || got.BaseVersion == nil || *got.BaseVersion != 0 ||
		got.BaseMarkdown != "" || got.Content != "" {
		t.Fatalf("deleted wiki for overlay registration must be REMOVED with empty content/version 0: %s", res.body)
	}
}

func TestOverlayReadRoutesSharedGate(t *testing.T) {
	t.Parallel()
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	stage6Setup(t, api, overlayViewSpace)
	overlayViewGrant(t, api, adminPrincipal.IdentityID, overlayViewSpace, domain.PermRead|domain.PermWrite|domain.PermGovern)
	overlayRegisterEntity(t, api, overlayViewSpace, "person:gate-readable", domain.VisibilityPublic)
	id := createOverlayForTest(t, api)
	base := overlayAPIPath + "/" + id
	routes := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"eval", http.MethodPost, base + "/eval", map[string]any{"include_working": true}},
		{"graph_diff", http.MethodGet, base + "/graph-diff?include_working=true", nil},
		{"entity_read", http.MethodGet, base + overlayEntityRoute("person:gate-readable", "?include_working=true"), nil},
	}

	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders(), map[string]any{
		"agent_id": spaceTestAgentID, "max_perm": int(domain.PermAll), "allowed_prefixes": []string{overlayViewSpace},
	}, http.StatusOK)
	delegationStore, ok := store.(collab.DelegationStore)
	if !ok {
		t.Fatal("overlay store does not implement DelegationStore")
	}
	issue := func(prefix string, scopes []collab.DelegationScope, draftID string) map[string]string {
		t.Helper()
		now := time.Now().UTC()
		issued, err := delegationStore.CreateDelegation(t.Context(), collab.CreateDelegationRequest{
			OwnerUserID: adminPrincipal.IdentityID,
			AgentID:     spaceTestAgentID,
			Scopes:      scopes,
			DraftID:     draftID,
			SpacePrefix: prefix,
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("create delegation: %v", err)
		}
		headers := headersFor(protocol.PrincipalAgent, spaceTestAgentID)
		headers[server.HeaderDelegationToken] = issued.Token
		return headers
	}
	scopes := func(scope ...collab.DelegationScope) []collab.DelegationScope { return scope }
	for _, tc := range []struct {
		name    string
		headers map[string]string
		status  int
		code    string
	}{
		{"delegated_draft_read", issue(overlayViewSpace, scopes(collab.DelegationScopeDraftRead), ""), http.StatusOK, ""},
		{"wrong_prefix", issue("/other", scopes(collab.DelegationScopeDraftRead), ""), http.StatusForbidden, server.ErrCodeDelegationScopeDenied},
		{"missing_draft_read", issue(overlayViewSpace, scopes(collab.DelegationScopeDraftWrite), ""), http.StatusForbidden, server.ErrCodeDelegationScopeDenied},
		{"pinned_draft", issue(overlayViewSpace, scopes(collab.DelegationScopeDraftRead), "draft-pinned-read-gate"), http.StatusForbidden, server.ErrCodeDelegationDraftPinned},
	} {
		for _, route := range routes {
			t.Run(tc.name+"/"+route.name, func(t *testing.T) {
				res := overlayViewRequest(t, api, route.method, route.path, tc.headers, route.body)
				res.requireRouteRegistered(t)
				if tc.status == http.StatusOK {
					res.requireStatus(t, http.StatusOK)
					return
				}
				assertOverlayError(t, res.status, res.body, tc.status, tc.code)
			})
		}
	}

	noStoreAPI, _ := newOverlayViewAPI(t, nil, nil)
	for _, route := range routes {
		t.Run("no_store/"+route.name, func(t *testing.T) {
			res := overlayViewRequest(t, noStoreAPI, route.method, route.path, adminHeaders(), route.body)
			res.requireRouteRegistered(t)
			assertOverlayError(t, res.status, res.body, http.StatusServiceUnavailable, server.ErrCodeOverlayStoreUnavailable)
		})
	}
}
