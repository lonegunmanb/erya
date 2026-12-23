package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestStage6_CI_Counterexamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"CE-01_directory_layout_and_hop_frontier", stage6DirectoryLayout},
		{"CE-02_zero_hops_and_explicit_imports", stage6ImportBoundary},
		{"CE-03_move_retract_and_reclaim_privacy", stage6MovePrivacy},
		{"CE-04_cross_directory_refutation_and_root_dedup", v2API_CE04_CrossDirRefutationDedupAndProvenance},
		{"CE-05_truncation_blocks_negative_inference", stage6BudgetSafety},
		{"CE-06_late_result_and_permission_revalidation", stage6LateResult},
		{"CE-07_link_approval_replay_and_PR_visibility", stage6Approval},
		{"CE-08_cost_paging_and_write_resilience", stage6CostAndWrite},
	} {
		t.Run(tc.name, tc.run)
	}
}

func newStage6API(tb testing.TB, backend search.ProjectionBackend) *testAPI {
	tb.Helper()
	return newStage6APIWithOptions(tb, server.Options{SearchBackend: backend})
}

func newStage6APIWithOptions(tb testing.TB, opts server.Options) *testAPI {
	tb.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(4 * time.Second); err != nil {
			tb.Error(err)
		}
		if err := cluster.Close(); err != nil {
			tb.Error(err)
		}
	})
	opts.EventPollInterval = 5 * time.Millisecond
	srv, err := server.NewServer(cluster.Invoker(), opts)
	if err != nil {
		tb.Fatal(err)
	}
	return &testAPI{cluster: cluster, handler: srv.Handler()}
}

func stage6Record(tb testing.TB, handler http.Handler, method, path string, headers map[string]string, body any) (int, []byte) {
	tb.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			tb.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func stage6Decode[T any](tb testing.TB, raw []byte) T {
	tb.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		tb.Fatalf("decode response: %v (body %s)", err, raw)
	}
	return value
}

func stage6Setup(t *testing.T, api *testAPI, paths ...string) {
	t.Helper()
	admin := adminHeaders()
	createTestSpaces(t, api, admin, paths...)
	v2SetupRootOntology(t, api, admin)
	for _, path := range paths {
		v2SetImports(t, api, admin, path, v2RootImports(), http.StatusOK)
	}
}

func stage6Public(t *testing.T, api *testAPI, path, id string) {
	t.Helper()
	v2Call(t, api, http.MethodPut, "/api/v1/entities/"+url.PathEscape(id)+"/settings", adminHeaders(),
		map[string]any{"space_path": path, "visibility": "PUBLIC"}, http.StatusOK)
}

func stage6Flag(t *testing.T, api *testAPI, path, label, entity string, pol domain.Polarity) {
	t.Helper()
	v2ApplyFact(t, api, adminHeaders(), path, "obs-"+label, "claim-"+label,
		"flagged", pol, adminPrincipal, v2Person(entity, label))
}

func stage6Snapshot(t *testing.T, result v2EvalEnvelope) *domain.EvalSnapshot {
	t.Helper()
	if result.Status != domain.EvalComplete || !result.Publishable || !result.Manifest.Complete || result.Snapshot == nil {
		t.Fatalf("expected complete publishable snapshot, got %+v", result.UnionEvalResult)
	}
	return result.Snapshot
}

func stage6DirectoryLayout(t *testing.T) {
	t.Parallel()
	admin := adminHeaders()
	var baseline [2]map[string][]string
	for _, layout := range [][]string{
		{"/a", "/a", "/a"}, {"/a", "/b", "/b"}, {"/a", "/b", "/c"},
	} {
		paths := slices.Compact(slices.Clone(layout))
		t.Run(fmt.Sprintf("%d_directories", len(paths)), func(t *testing.T) {
			api := newStage6API(t, nil)
			stage6Setup(t, api, append(slices.Clone(paths), "/moved")...)
			v2ApplyMutation(t, api, admin, "/", "relationships", domain.WriteMutation{Terms: []domain.TermDef{
				spaceTerm("trail", domain.TermPredicate, []domain.RoleDef{
					{Name: "from", EntityKind: "person"}, {Name: "to", EntityKind: "person"},
				}, false),
			}}, http.StatusOK)
			for i, entity := range []v2Arg{
				v2Person("person:jordan", "Jordan"), v2Person("person:account", "账户"), v2Person("person:firm", "事务所"),
			} {
				v2ApplyFact(t, api, admin, layout[i], "obs-"+entity.ID, "flag-"+entity.ID,
					"flagged", domain.PolarityPositive, adminPrincipal, entity)
				stage6Public(t, api, layout[i], entity.ID)
			}
			for _, edge := range []struct{ label, from, to, path string }{
				{"account", "person:jordan", "person:account", layout[0]},
				{"firm", "person:account", "person:firm", layout[1]},
			} {
				mut := v2FactMutation(edge.path, "obs-trail-"+edge.label, "claim-trail-"+edge.label, "trail",
					domain.PolarityPositive, adminPrincipal, v2Person(edge.from, edge.from), v2Person(edge.to, edge.to))
				state := mustQuerySpace(t, api, admin, map[string]any{"space_path": edge.path, "kind": "RAW_STATE"}).State
				mut.Mentions = slices.DeleteFunc(mut.Mentions, func(m domain.ScopedMention) bool {
					_, exists := state.Ledger.Mentions[m.ID]
					return exists
				})
				v2ApplyMutation(t, api, admin, edge.path, "trail to "+edge.label, mut, http.StatusOK)
			}
			for i, hops := range []int{1, 2} {
				result := v2RootsEval(t, api, admin, "/a", []string{"person:jordan"}, map[string]any{"max_hops": hops})
				snap := stage6Snapshot(t, result)
				stage6AssertGrounded(t, snap, `flagged("person:account")`, domain.StatusSupported, "obs-person:account")
				if hops == 1 {
					if _, ok := v2FactByKey(snap, `flagged("person:firm")`); ok {
						t.Fatal("firm reached in one hop")
					}
				} else {
					stage6AssertGrounded(t, snap, `flagged("person:firm")`, domain.StatusSupported, "obs-person:firm")
				}
				facts := v2FactRootsMap(snap)
				// Wire root IDs in union evaluation include the evidence space.
				for _, roots := range facts {
					for j, root := range roots {
						roots[j] = stage6ObservationID(root)
					}
				}
				if baseline[i] == nil {
					baseline[i] = facts
				} else if !maps.EqualFunc(facts, baseline[i], slices.Equal) {
					t.Fatalf("directory layout changed %d-hop roots: got %v, want %v", hops, facts, baseline[i])
				}
			}
			v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
				"entity_id": "person:account", "from_space_path": layout[1],
				"to_space_path": "/moved", "new_visibility": "PUBLIC",
			}, http.StatusOK)
			if err := api.cluster.WaitOutboxDrained(4 * time.Second); err != nil {
				t.Fatal(err)
			}
			for i, hops := range []int{1, 2} {
				result := v2RootsEval(t, api, admin, "/a", []string{"person:jordan"}, map[string]any{"max_hops": hops})
				snap := stage6Snapshot(t, result)
				stage6AssertGrounded(t, snap, `flagged("person:account")`, domain.StatusSupported, "obs-person:account")
				if hops == 1 {
					if _, ok := v2FactByKey(snap, `flagged("person:firm")`); ok {
						t.Fatal("firm reached in one hop after move")
					}
				} else {
					stage6AssertGrounded(t, snap, `flagged("person:firm")`, domain.StatusSupported, "obs-person:firm")
				}
				facts := v2FactRootsMap(snap)
				for _, roots := range facts {
					for j, root := range roots {
						roots[j] = stage6ObservationID(root)
					}
				}
				if !maps.EqualFunc(facts, baseline[i], slices.Equal) {
					t.Fatalf("entity move changed %d-hop roots: got %v, want %v", hops, facts, baseline[i])
				}
			}
		})
	}
}

func stage6ObservationID(root string) string {
	_, id, ok := strings.Cut(root, "#")
	if ok {
		return id
	}
	return root
}

func stage6AssertGrounded(t *testing.T, snap *domain.EvalSnapshot, key string, status domain.EpistemicStatus, roots ...string) {
	t.Helper()
	fact := v2RequireFact(t, snap, key)
	got := slices.Clone(fact.SupportingRootObsIDs)
	for i, id := range got {
		got[i] = stage6ObservationID(id)
	}
	if fact.Status != status || !slices.Equal(got, roots) {
		t.Fatalf("%s status/roots = %s %v, want %s %v", key, fact.Status, fact.SupportingRootObsIDs, status, roots)
	}
}

func stage6ImportBoundary(t *testing.T) {
	t.Parallel()
	delegator := &validatingV2NibDelegator{}
	api := newStage6APIWithOptions(t, server.Options{NibDelegator: delegator})
	admin := adminHeaders()
	stage6Setup(t, api, "/reader", "/package")
	// The local rule and the imported vip rule create two results from the
	// anchor, so a one-fact creation budget triggers replay in either mode.
	v2ApplyMutation(t, api, admin, "/reader", "add local rule", domain.WriteMutation{
		Terms: []domain.TermDef{spaceTerm("marked", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false)},
		Rules: []domain.RuleDef{{ID: "mark-flagged", MangleClause: "marked(X) :- flagged(X).", HeadPredicate: "marked",
			HeadArity: 1, Lifecycle: domain.LifecycleActive, OriginSpace: "/reader", Version: 1}},
	}, http.StatusOK)
	stage6Flag(t, api, "/reader", "anchor", "person:anchor", domain.PolarityPositive)
	stage6Flag(t, api, "/package", "imported", "person:imported", domain.PolarityPositive)
	v2Call(t, api, http.MethodPut, "/api/v1/entities/person:imported/settings", admin,
		map[string]any{"space_path": "/package", "visibility": "PUBLIC"}, http.StatusOK)
	roots := []string{"person:anchor"}
	zero := map[string]any{"max_hops": 0}
	baseline := v2RootsEval(t, api, admin, "/reader", roots, zero)
	v2ApplyMutation(t, api, admin, "/reader", "unrelated local facts",
		v2BulkFactsMutation("/reader", "obs-unrelated", 32, adminPrincipal), http.StatusOK)
	for _, mode := range []string{"ONTOLOGY_AND_RULES", "ONTOLOGY_RULES_AND_FACTS"} {
		imports := append(v2RootImports(), map[string]any{"space_path": "/package", "mode": mode})
		v2SetImports(t, api, admin, "/reader", imports, http.StatusOK)
		cat, _ := fetchCatalog(t, api, admin)
		got := cat.Catalog.Spaces["/reader"].Imports
		if len(got) != 2 || got[1].SpacePath != "/package" || string(got[1].Mode) != mode {
			t.Fatalf("explicit %s import missing from catalog: %v", mode, got)
		}
		result := v2RootsEval(t, api, admin, "/reader", roots, zero)
		snap := stage6Snapshot(t, result)
		if result.Manifest.ExpandHops != 0 || !slices.Equal(result.Manifest.RootEntityIDs, roots) || result.Usage.EntitiesVisited != 1 {
			t.Fatalf("import changed ROOTS expansion: manifest=%+v usage=%+v", result.Manifest, result.Usage)
		}
		stage6AssertGrounded(t, snap, `flagged("person:anchor")`, domain.StatusSupported, "obs-anchor")
		if _, ok := v2FactByKey(snap, `flagged("person:u0")`); ok {
			t.Fatal("zero-hop ROOTS loaded unrelated same-directory facts")
		}
		const importKey = `flagged("person:imported")`
		var wantSources []string
		if mode == "ONTOLOGY_RULES_AND_FACTS" {
			wantSources = []string{"/package"}
			fact := v2RequireFact(t, snap, importKey)
			if fact.Status != domain.StatusSupported || !slices.Equal(fact.SupportingRootObsIDs, []string{"/package#obs-imported"}) {
				t.Fatalf("explicit ROOTS import lost its independent source: %+v", fact)
			}
		} else if _, imported := v2FactByKey(snap, importKey); imported || result.Usage.FactsLoaded != baseline.Usage.FactsLoaded {
			t.Fatalf("ontology-only import loaded data: %+v", result.Usage)
		}
		stage6AssertReplaySources(t, api, delegator, roots, wantSources)
	}
	for _, tc := range []struct {
		name string
		hops any
		want int
	}{
		{"omitted", nil, domain.DefaultExpandHops}, {"zero", 0, 0}, {"maximum", domain.MaxExpandHops, domain.MaxExpandHops},
		{"negative", -1, -1}, {"above_maximum", domain.MaxExpandHops + 1, -1}, {"null", json.RawMessage("null"), -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var budget map[string]any
			if tc.hops != nil {
				budget = map[string]any{"max_hops": tc.hops}
			}
			req := v2EvalReq("ROOTS", "/reader", roots, budget)
			if tc.want < 0 {
				v2Call(t, api, http.MethodPost, "/api/v1/eval", admin, req, http.StatusBadRequest)
			} else if got := v2Eval(t, api, admin, req, http.StatusOK).Manifest.ExpandHops; got != tc.want {
				t.Fatalf("expand_hops=%d, want %d", got, tc.want)
			}
		})
	}
}

func stage6AssertReplaySources(t *testing.T, api *testAPI, delegator *validatingV2NibDelegator, roots, sources []string) {
	t.Helper()
	resetValidatingDelegator(delegator)
	result := v2RootsEval(t, api, adminHeaders(), "/reader", roots, map[string]any{"max_hops": 0, "max_created_facts": 1})
	if result.Status != domain.EvalDelegatedToNib || result.Publishable || result.Manifest.TruncatedBy != "max_created_facts" {
		t.Fatalf("expected replay after rule fanout, got %+v", result.UnionEvalResult)
	}
	delegator.mu.Lock()
	calls, payload := delegator.calls, delegator.last
	delegator.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected one replay handoff, got %d", calls)
	}
	input, err := domain.ResolveNibHandoffInput(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(input.ImportedFactSources, sources) || !slices.Equal(input.SelectedEntities, roots) {
		t.Fatalf("replay sources=%v want %v, selected entities=%v want %v",
			input.ImportedFactSources, sources, input.SelectedEntities, roots)
	}
}

func newStage6Search(t *testing.T) (*testAPI, *search.Indexer) {
	t.Helper()
	backend, err := search.OpenSQLiteFTS5(t.Context(), filepath.Join(t.TempDir(), "stage6.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	})
	api := newStage6API(t, backend)
	source, err := server.NewJournalSource(api.cluster.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := search.NewIndexer(source, backend, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	return api, indexer
}

func stage6Index(t *testing.T, api *testAPI, idx *search.Indexer) {
	t.Helper()
	waitEventsOutboxDrained(t, api)
	if _, _, err := idx.SyncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func stage6Retract(t *testing.T, api *testAPI, path string, kind domain.TombstoneTargetKind, id string) {
	t.Helper()
	v2ApplyMutation(t, api, adminHeaders(), path, "retract "+id, domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb-" + id, TargetKind: kind, TargetID: id, Reason: "source recanted", Author: adminPrincipal,
	}}}, http.StatusOK)
}

func stage6NoLeak(t *testing.T, raw []byte, forbidden ...string) {
	t.Helper()
	for _, value := range forbidden {
		if bytes.Contains(raw, []byte(value)) {
			t.Fatalf("response exposed %q: %s", value, raw)
		}
	}
}

func stage6MovePrivacy(t *testing.T) {
	t.Parallel()
	api, indexer := newStage6Search(t)
	admin := adminHeaders()
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	stage6Setup(t, api, "/origin", "/destination", "/vault")
	grantTestPermission(t, api, admin, "/", "user:bob", 1)
	grantTestPermission(t, api, admin, "/vault", "user:admin", 7)
	setTestVaultFence(t, api, admin, "/vault", true)
	const entity, key = "person:mover", `flagged("person:mover")`
	stage6Flag(t, api, "/origin", "moverkeyword", entity, domain.PolarityPositive)
	stage6Flag(t, api, "/origin", "controlkeyword", "person:control", domain.PolarityPositive)
	move := func(from, to, visibility string) {
		t.Helper()
		v2Call(t, api, http.MethodPost, "/api/v1/entities/move", admin, map[string]any{
			"entity_id": entity, "from_space_path": from, "to_space_path": to, "new_visibility": visibility,
		}, http.StatusOK)
	}
	req := v2EvalReq("ROOTS", "/origin", []string{entity}, map[string]any{"max_hops": 1})
	before := v2Eval(t, api, bob, req, http.StatusOK)
	stage6AssertGrounded(t, stage6Snapshot(t, before), key, domain.StatusSupported, "obs-moverkeyword")
	move("/origin", "/destination", "PUBLIC")
	after := v2Eval(t, api, bob, req, http.StatusOK)
	stage6AssertGrounded(t, stage6Snapshot(t, after), key, domain.StatusSupported, "obs-moverkeyword")
	stage6Retract(t, api, "/origin", domain.TargetClaim, "claim-moverkeyword")
	retracted := v2Eval(t, api, bob, req, http.StatusOK)
	if fact, ok := v2FactByKey(stage6Snapshot(t, retracted), key); ok {
		t.Fatalf("old source retraction left grounded fact: %+v", fact)
	}

	// A separate live proof gives the old index an entity row to redact.
	// Keep the search term out of the independently readable source text.
	v2ApplyFact(t, api, admin, "/destination", "obs-current", "claim-current", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(entity, "moverkeywordcurrent"))
	stage6Index(t, api, indexer)
	query := url.Values{"q": {"moverkeywordcurrent"}}
	if hits := mustSearch(t, api, bob, query).Hits; len(hits) == 0 {
		t.Fatal("index never exposed the readable entity")
	}
	cached := v2Eval(t, api, bob, req, http.StatusOK)
	stage6AssertGrounded(t, stage6Snapshot(t, cached), key, domain.StatusSupported, "obs-current")
	previewReq := map[string]any{"entity_id": entity}
	previewRaw := v2Call(t, api, http.MethodPost, "/api/v1/entities/preview", bob, previewReq, http.StatusOK)
	preview := stage6Decode[domain.GraphPreviewResp](t, previewRaw)
	if preview.RootEntityID != entity || !slices.ContainsFunc(preview.StandaloneClaims, func(claim domain.GraphClaimNode) bool {
		return claim.ClaimID == "claim-current" && slices.Contains(claim.RootObsIDs, "/destination#obs-current")
	}) {
		t.Fatalf("preview did not expose the readable entity and its live proof: %s", previewRaw)
	}
	stage6Revalidate(t, api, bob, req, cached, []string{entity}, domain.VerdictValid)
	const vault = "/vault"
	forbidden := []string{entity, "moverkeyword", "obs-current", "claim-current", "obs-moverkeyword", "claim-moverkeyword"}
	privateDetails := append(slices.Clone(forbidden), vault)
	move("/destination", vault, "PRIVATE")
	assertRedacted := func() {
		t.Helper()
		status, raw := searchAs(t, api, bob, query)
		if status != http.StatusOK || len(stage6Decode[search.SearchResponse](t, raw).Hits) != 0 {
			t.Fatalf("search after private move status=%d body=%s", status, raw)
		}
		stage6NoLeak(t, raw, privateDetails...)
		cat, catalogRaw := fetchCatalog(t, api, bob)
		stage6NoLeak(t, catalogRaw, forbidden...)
		// The catalog envelope reports denied fence paths for the CLI.
		if _, visible := cat.Catalog.Spaces[vault]; visible {
			t.Fatal("catalog exposed metadata for the fenced vault")
		}
		if _, ok := cat.Catalog.EntityRegistry["person:control"]; !ok {
			t.Fatal("catalog lost a readable sibling")
		}
	}
	assertRedacted() // The SQLite index still holds the pre-move rows here.
	stage6Index(t, api, indexer)
	assertRedacted()
	if hits := mustSearch(t, api, bob, url.Values{"q": {"controlkeyword"}}).Hits; len(hits) == 0 {
		t.Fatal("search lost a readable sibling")
	}
	for _, probe := range []struct {
		path string
		body any
	}{
		{"/api/v1/eval", req},
		{"/api/v1/entities/preview", previewReq},
	} {
		raw := v2Call(t, api, http.MethodPost, probe.path, bob, probe.body, http.StatusNotFound)
		stage6NoLeak(t, raw, privateDetails...)
	}
	raw := stage6Revalidate(t, api, bob, req, cached, []string{entity}, domain.VerdictPermissionDenied)
	stage6NoLeak(t, raw, privateDetails...)
	if fields := stage6Decode[map[string]json.RawMessage](t, raw); len(fields) != 2 || !bytes.Equal(fields["valid"], []byte("false")) {
		t.Fatalf("denial must carry only verdict and valid, got %s", raw)
	}
}

func stage6BudgetSafety(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	stage6Setup(t, api, "/source", "/zz-refutation")
	const entity = "person:budget"
	for _, label := range []string{"support", "candidate"} {
		mut := v2FactMutation("/source", "obs-"+label, "claim-"+label, "flagged",
			domain.PolarityPositive, adminPrincipal, v2Person(entity, "Budget"))
		if label == "candidate" {
			mut.Mentions = nil
			mut.Claims[0].Predicate = "candidate"
			for _, name := range []string{"candidate", "hold", "clear"} {
				mut.Terms = append(mut.Terms, spaceTerm(name, domain.TermPredicate,
					[]domain.RoleDef{{Name: "who", EntityKind: "person"}}, false))
			}
			mut.Rules = []domain.RuleDef{{ID: "negative-safety", MangleClause: "clear(X) :- candidate(X), !hold(X).",
				HeadPredicate: "clear", HeadArity: 1, Lifecycle: domain.LifecycleActive, OriginSpace: "/source", Version: 1}}
		}
		v2ApplyMutation(t, api, admin, "/source", label, mut, http.StatusOK)
	}
	// The blocker and the sole signed refutation arrive in a later-scanned directory.
	v2ApplyMutation(t, api, admin, "/", "shared hold concept", domain.WriteMutation{Terms: []domain.TermDef{
		spaceTerm("hold", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
	}}, http.StatusOK)
	roots := []string{entity}
	fullBudget := map[string]any{"max_hops": 1, "max_facts_read": 100}
	tightBudget := map[string]any{"max_hops": 1, "max_facts_read": 3}
	before := v2RootsEval(t, api, admin, "/source", roots, tightBudget)
	stage6AssertGrounded(t, stage6Snapshot(t, before), `clear("person:budget")`, domain.StatusSupported, "obs-candidate")
	block := v2FactMutation("/zz-refutation", "obs-refutation", "claim-refutation", "flagged",
		domain.PolarityNegative, adminPrincipal, v2Person(entity, "Budget"))
	block.Claims = append(block.Claims, spaceTestClaim("claim-hold", "obs-refutation", "hold", roots, domain.PolarityPositive, adminPrincipal))
	v2ApplyMutation(t, api, admin, "/zz-refutation", "add refutation and hold", block, http.StatusOK)
	limited := v2RootsEval(t, api, admin, "/source", roots, tightBudget)
	if limited.Status != domain.EvalIncompleteBudgetExceeded || limited.Publishable || limited.Manifest.Complete ||
		limited.Snapshot != nil || limited.DelegationTaskID != "" || !limited.Usage.Truncated {
		t.Fatalf("truncated scope exposed a publishable conclusion: %+v", limited.UnionEvalResult)
	}
	full := stage6Snapshot(t, v2RootsEval(t, api, admin, "/source", roots, fullBudget))
	flag := v2RequireFact(t, full, `flagged("person:budget")`)
	if flag.Status != domain.StatusContested || !slices.Equal(flag.RefutingRootObsIDs, []string{"/zz-refutation#obs-refutation"}) {
		t.Fatalf("complete scope lost the sole refutation: %+v", flag)
	}
	if clear, ok := v2FactByKey(full, `clear("person:budget")`); ok {
		t.Fatalf("hold should block negative inference, got %+v", clear)
	}
}

func stage6Revalidate(t *testing.T, api *testAPI, headers map[string]string, req map[string]any,
	prior v2EvalEnvelope, roots []string, want domain.RevalidationVerdict,
) []byte {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/eval/revalidate", headers, map[string]any{
		"current_request": req, "async_result": v2AsyncResultMap(prior.Manifest, roots, prior.Snapshot),
	}, http.StatusOK)
	v := stage6Decode[v2RevalidateEnvelope](t, raw)
	if v.Verdict != want || v.Valid != (want == domain.VerdictValid) {
		t.Fatalf("revalidate want %s, got %s", want, raw)
	}
	return raw
}

func stage6LateResult(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	stage6Setup(t, api, "/reader", "/evidence", "/independent")
	grantTestPermission(t, api, admin, "/", "user:bob", 1)
	grantTestPermission(t, api, admin, "/evidence", "user:admin", 7)
	stage6Flag(t, api, "/evidence", "initial", "person:late", domain.PolarityPositive)
	roots := []string{"person:late"}
	req := v2EvalReq("ROOTS", "/evidence", roots, map[string]any{"max_hops": 1})
	initial := v2Eval(t, api, bob, req, http.StatusOK)
	stage6AssertGrounded(t, stage6Snapshot(t, initial), `flagged("person:late")`, domain.StatusSupported, "obs-initial")
	stage6Revalidate(t, api, bob, req, initial, roots, domain.VerdictValid)
	stage6Flag(t, api, "/reader", "late-refutation", "person:late", domain.PolarityNegative)
	stage6Revalidate(t, api, bob, req, initial, roots, domain.VerdictStaleMustReeval)
	fresh := v2Eval(t, api, bob, req, http.StatusOK)
	stage6AssertGrounded(t, stage6Snapshot(t, fresh), `flagged("person:late")`, domain.StatusContested, "obs-initial")
	setTestVaultFence(t, api, admin, "/evidence", true)
	createTestSpaces(t, api, admin, "/independent/interleaved")
	raw := stage6Revalidate(t, api, bob, req, fresh, roots, domain.VerdictPermissionDenied)
	stage6NoLeak(t, raw, "obs-initial", "claim-initial", "/evidence", "snapshot")
}

func stage6Approval(t *testing.T) {
	t.Parallel()
	t.Run("semantic_version_and_source_approval", v2API_CE07_LinksEvidenceAndRetraction)
	t.Run("default_visibility_after_approving_same_as", stage6ReviewVisibility)
	t.Run("opaque_link_ids", stage6LinkIDs)
}

func stage6ReviewVisibility(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	alice := headersFor(protocol.PrincipalUser, "user:alice")
	stage6Setup(t, api, "/review", "/unrelated")
	grantTestPermission(t, api, admin, "/review", "user:alice", 3)
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/visibility", admin, map[string]any{
		"space_path": "/review", "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
	}, http.StatusOK)
	stage6Flag(t, api, "/review", "direct", "person:direct", domain.PolarityPositive)
	cat, _ := fetchCatalog(t, api, admin)
	if got := cat.Catalog.EntityRegistry["person:direct"].Visibility; got != domain.VisibilityPublic {
		t.Fatalf("owner's directly committed entity visibility = %s", got)
	}
	const canonical, alias = "person:canonical", "person:zalias"
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
	mut := v2FactMutation("/review", "obs-alias", "claim-alias", "flagged", domain.PolarityPositive,
		author, v2Person(alias, "别名"))
	mut.Mentions = append(mut.Mentions, spaceTestMention(canonical, "obs-alias", "person", "规范名"))
	mut.MentionLinks = []domain.MentionLink{{ID: "same-as", ObsID: "obs-alias", LeftMentionID: alias,
		RightMentionID: canonical, Kind: domain.MentionSameAs, Author: author}}
	pending := mustApplyMutation(t, api, alice, map[string]any{
		"space_path": "/review", "summary": "propose canonical entity", "mutation": mut,
	}, http.StatusAccepted)
	if pending.Result.Pending == nil || pending.Result.Outcome != domain.OutcomeQueuedForReview {
		t.Fatalf("expected PR queue, got %+v", pending.Result)
	}
	cat, _ = fetchCatalog(t, api, admin)
	if _, exists := cat.Catalog.EntityRegistry[canonical]; exists {
		t.Fatal("queued entity reached catalog before approval")
	}
	stage6Flag(t, api, "/unrelated", "interleaved", "person:unrelated", domain.PolarityPositive)
	review := v2Call(t, api, http.MethodPost, "/api/v1/spaces/pending/"+url.PathEscape(pending.Result.Pending.ID)+"/review", admin,
		map[string]any{"space_path": "/review", "approve": true, "comment": "checked alias and source"}, http.StatusOK)
	approved := stage6Decode[space.ReviewPendingResp](t, review)
	if !approved.Accepted || approved.Result.Outcome != domain.OutcomeCommitted || approved.Result.Revision == nil ||
		approved.Result.Revision.ApprovedBy == nil || approved.Result.Revision.ApprovedBy.Comment != "checked alias and source" {
		t.Fatalf("expected an annotated approved revision, got %s", review)
	}
	waitEventsOutboxDrained(t, api)
	cat, _ = fetchCatalog(t, api, admin)
	if meta := cat.Catalog.EntityRegistry[canonical]; meta.OwnerSpacePath != "/review" || meta.Visibility != domain.VisibilityPublic {
		t.Fatalf("approved SAME_AS entity missed default PUBLIC: %+v", meta)
	}
	if _, exists := cat.Catalog.EntityRegistry[alias]; exists {
		t.Fatal("approval published a separate entity for the alias")
	}
	if meta := cat.Catalog.EntityRegistry["person:unrelated"]; meta.Visibility != domain.VisibilityInternal {
		t.Fatalf("approval changed unrelated entity visibility: %+v", meta)
	}
	snap := stage6Snapshot(t, v2RootsEval(t, api, admin, "/review", []string{canonical}, nil))
	stage6AssertGrounded(t, snap, `flagged("person:canonical")`, domain.StatusSupported, "obs-alias")
}

func stage6LinkIDs(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	stage6Setup(t, api, "/source", "/target")
	stage6Flag(t, api, "/source", "link-evidence", "person:source", domain.PolarityPositive)
	stage6Flag(t, api, "/target", "link-target", "person:target", domain.PolarityPositive)
	stage6Public(t, api, "/source", "person:source")
	stage6Public(t, api, "/target", "person:target")
	for _, tc := range []struct {
		name, id string
		status   int
	}{
		{"empty", "", http.StatusBadRequest}, {"blank", " \t ", http.StatusBadRequest},
		{"plain", "peer", http.StatusCreated}, {"whitespace", " peer ", http.StatusCreated},
		{"utf8_and_reserved", "审批/../案?号#%2F", http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v2Call(t, api, http.MethodPost, "/api/v1/links", admin, map[string]any{
				"link_id": tc.id, "source_space_path": "/source", "source_entity_id": "person:source",
				"target_space_path": "/target", "target_entity_id": "person:target", "predicate": "flagged",
				"evidence_origin_space": "/source", "evidence_claim_id": "claim-link-evidence",
			}, tc.status)
			if tc.status != http.StatusCreated {
				return
			}
			cat, _ := fetchCatalog(t, api, admin)
			link := cat.Catalog.PeerLinks[tc.id]
			if link.Status != domain.PeerLinkPendingTarget {
				t.Fatalf("opaque ID %q lost or routed to wrong link: %+v", tc.id, link)
			}
			v2Call(t, api, http.MethodPost, "/api/v1/links/"+url.PathEscape(tc.id)+"/review", admin,
				map[string]any{"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "checked"}, http.StatusOK)
			cat, _ = fetchCatalog(t, api, admin)
			if got := cat.Catalog.PeerLinks[tc.id]; got.LinkID != tc.id || got.Status != domain.PeerLinkActive || got.Version != link.Version || got.ReviewComment != "checked" {
				t.Fatalf("review did not activate exact opaque ID %q: %+v", tc.id, got)
			}
		})
	}
}

func stage6CostAndWrite(t *testing.T) {
	t.Parallel()
	t.Run("rows_and_multi_page_payload", stage6CostAndPaging)
	t.Run("commit_survives_diff_budget", stage6DiffBudget)
}

func stage6CostAndPaging(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	stage6Setup(t, api, "/cost", "/unrelated")
	stage6Flag(t, api, "/cost", "cost-root", "person:cost", domain.PolarityPositive)
	request := v2EvalReq("ROOTS", "/cost", []string{"person:cost"}, map[string]any{"max_hops": 1})
	read := func() server.EvalCostMetrics {
		t.Helper()
		raw := v2Call(t, api, http.MethodPost, "/api/v1/eval", admin, request, http.StatusOK)
		result := stage6Decode[v2EvalEnvelope](t, raw)
		stage6AssertGrounded(t, stage6Snapshot(t, result), `flagged("person:cost")`, domain.StatusSupported, "obs-cost-root")
		metrics := rawJSONObject(t, rawJSONObject(t, raw)["cost_metrics"])
		for _, field := range []string{"rows_read", "payload_bytes", "actor_wait_ms", "total_elapsed_ms"} {
			if value := metrics[field]; len(value) == 0 || bytes.Equal(value, []byte("null")) || stage6Decode[int64](t, value) < 0 {
				t.Fatalf("bad or missing cost metric %s: %s", field, raw)
			}
		}
		m := result.CostMetrics
		if m.RowsRead == 0 || m.PayloadBytes == 0 || m.TotalElapsedMs >= 5000 || m.ActorWaitMs > m.TotalElapsedMs {
			t.Fatalf("invalid cost accounting: %+v", m)
		}
		return m
	}
	base := read()
	stage6Flag(t, api, "/unrelated", "otherdir", "person:otherdir", domain.PolarityPositive)
	other := read()
	if base.RowsRead != other.RowsRead || base.PayloadBytes != other.PayloadBytes {
		t.Fatalf("unrelated directory grew roots read: before %+v, after %+v", base, other)
	}
	const bulkCount, pageSize = 250, 125 // 251 claims including root, over three pages.
	v2ApplyMutation(t, api, admin, "/cost", "unrelated in the same directory",
		v2BulkFactsMutation("/cost", "obs-cost-bulk", bulkCount, adminPrincipal), http.StatusOK)
	after := read()
	if base.RowsRead != after.RowsRead {
		t.Fatalf("same directory grew indexed rows: before %+v, after %+v", base, after)
	}
	stage6CheckPages(t, api, bulkCount+1, pageSize)
}

func stage6CheckPages(t *testing.T, api *testAPI, total, limit int) {
	t.Helper()
	var ids []string
	for offset := 0; offset < total; offset += limit {
		raw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", adminHeaders(), map[string]any{
			"space_path": "/cost", "kind": "ACTIVE_CLAIMS", "limit": limit, "offset": offset,
		}, http.StatusOK)
		page := stage6Decode[space.QuerySpaceResp](t, raw)
		want := min(limit, total-offset)
		more := offset+want < total
		if len(page.Claims) != want || page.Total != total || page.HasMore != more || (more && page.NextOffset != offset+want) {
			t.Fatalf("paging offset %d: count=%d total=%d more=%v next=%d", offset, len(page.Claims), page.Total, page.HasMore, page.NextOffset)
		}
		if more && len(raw) <= 512 {
			t.Fatalf("full page payload unexpectedly short: %d bytes", len(raw))
		}
		for _, claim := range page.Claims {
			ids = append(ids, claim.ID)
		}
	}
	want := []string{"claim-cost-root"}
	for i := range total - 1 {
		want = append(want, fmt.Sprintf("claim-bulk-%d", i))
	}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("paged IDs have gaps, repeats or order changes: got %v", ids)
	}
}

func stage6DiffBudget(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	admin := adminHeaders()
	stage6Setup(t, api, "/write")
	cat, _ := fetchCatalog(t, api, admin)
	client, err := server.NewActorClient(api.cluster.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	onto, err := client.CollectImportedOntologies(t.Context(), cat.Catalog, adminPrincipal, "/write")
	if err != nil {
		t.Fatal(err)
	}
	mut := v2BulkFactsMutation("/write", "obs-diff", 4, adminPrincipal)
	mut.Terms = []domain.TermDef{spaceTerm("pairs", domain.TermPredicate, []domain.RoleDef{
		{Name: "a", EntityKind: "person"}, {Name: "b", EntityKind: "person"},
	}, false)}
	mut.Rules = []domain.RuleDef{{ID: "write-fanout", MangleClause: "pairs(X, Y) :- flagged(X), flagged(Y).",
		HeadPredicate: "pairs", HeadArity: 2, Lifecycle: domain.LifecycleActive, OriginSpace: "/write", Version: 1}}
	write, err := client.ApplySpaceMutation(t.Context(), "/write", space.ApplyMutationReq{
		SpacePath: "/write", Catalog: cat.Catalog, AncestorOntologies: onto, Principal: adminPrincipal,
		WriteDiffMaxFacts: 1, Summary: "write over diff budget", Mutation: mut,
	})
	if err != nil || !write.Accepted || write.Result.Outcome != domain.OutcomeCommitted || write.Result.Revision == nil || !write.NeedsReeval {
		t.Fatalf("over-budget write = %+v, err=%v", write, err)
	}
	waitEventsOutboxDrained(t, api)
	query := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/write", "kind": "ACTIVE_CLAIMS"})
	if len(query.Claims) != 4 || query.Claims[0].ID != "claim-bulk-0" {
		t.Fatalf("committed claims missing from actor query: %+v", query.Claims)
	}
	records := baselineEventPoll(t, api, admin).Records
	if !slices.ContainsFunc(records, func(record domain.JournalRecord) bool {
		return record.Event.Type == "erya.space.fact_committed_reeval_pending" &&
			record.Event.SpacePath == "/write" && record.Event.RevID == write.Result.Revision.RevID
	}) {
		t.Fatalf("journal missing reevaluation event for revision %d", write.Result.Revision.RevID)
	}
}

func TestStage6Retirement_RemovedV1RoutesReturn404(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/symlinks"},
		{http.MethodDelete, "/api/v1/symlinks/x"},
		{http.MethodPost, "/api/v1/spaces/hoist"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			admin := adminHeaders()
			missing := v2Call(t, api, route.method, "/api/v1/unknown-route", admin, nil, http.StatusNotFound)
			got := v2Call(t, api, route.method, route.path, admin, nil, http.StatusNotFound)
			if !bytes.Equal(got, missing) {
				t.Fatalf("matched a route handler: got %q, want router 404 %q", got, missing)
			}
		})
	}
}

func TestStage6Retirement_FourActEpistemicAndEventsSearchZeroRegression(t *testing.T) {
	t.Parallel()
	api, indexer := newStage6Search(t)
	admin := adminHeaders()
	const path = "/casebook"
	stage6Setup(t, api, path)
	waitEventsOutboxDrained(t, api)
	before := baselineEventPoll(t, api, admin)

	// Act 1: Commit two independent observations.
	stage6Flag(t, api, path, "accidentwitness", "person:witness", domain.PolarityPositive)
	control := mustApplyMutation(t, api, admin, map[string]any{
		"space_path": path, "summary": "independent evidence", "mutation": v2FactMutation(path, "obs-accidentcontrol",
			"claim-accidentcontrol", "flagged", domain.PolarityPositive, adminPrincipal, v2Person("person:control", "accidentcontrol")),
	}, http.StatusOK)
	if control.Result.Revision == nil || control.Result.Revision.CommittedAtSeq == 0 {
		t.Fatalf("missing persisted historical cut: %+v", control.Result.Revision)
	}
	// Act 2: Query the real Mangle rule and trace each result to its evidence.
	query := map[string]any{"space_path": path, "kind": "EVAL_SNAPSHOT"}
	initial := mustQuerySpace(t, api, admin, query).Snapshot
	stage6AssertGrounded(t, initial, `vip("person:witness")`, domain.StatusSupported, "obs-accidentwitness")
	stage6AssertGrounded(t, initial, `vip("person:control")`, domain.StatusSupported, "obs-accidentcontrol")

	// Act 3: Retract one observation, then read both the current and historical cuts.
	stage6Retract(t, api, path, domain.TargetObservation, "obs-accidentwitness")
	after := mustQuerySpace(t, api, admin, query).Snapshot
	if after == nil {
		t.Fatal("retraction query omitted the snapshot")
	}
	if belief := domain.QueryFactStatus(*after, "vip", "person:witness"); belief.Status != domain.StatusUnknown && belief.Status != domain.StatusWithdrawn {
		t.Fatalf("live belief after recantation = %+v", belief)
	}
	stage6AssertGrounded(t, after, `vip("person:control")`, domain.StatusSupported, "obs-accidentcontrol")
	query["eval_opts"] = domain.EvalOptions{AsOfSeq: control.Result.Revision.CommittedAtSeq}
	history := mustQuerySpace(t, api, admin, query).Snapshot
	stage6AssertGrounded(t, history, `vip("person:witness")`, domain.StatusSupported, "obs-accidentwitness")

	// Act 4: Project journal updates into SQLite and reconnect the real CLI watch.
	stage6Index(t, api, indexer)
	hits := mustSearch(t, api, admin, url.Values{"q": {"accidentcontrol"}}).Hits
	if len(hits) == 0 || hits[0].SpacePath != path {
		t.Fatalf("SQLite global search missed the independent observation: %+v", hits)
	}
	stage6WatchReconnections(t, api, before, path)
}

// The first connection ends after flushing one real server frame. Rejecting
// any subsequent write makes the disconnect independent of the server poll size.
type stage6DisconnectWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	wrote  bool
}

func (w *stage6DisconnectWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *stage6DisconnectWriter) Write(p []byte) (int, error) {
	if w.wrote {
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseWriter.Write(p)
	if err == nil && bytes.Contains(p, []byte(`"kind":"event"`)) {
		w.wrote = true
		w.Flush()
		w.cancel()
	}
	return n, err
}

func stage6WatchReconnections(t *testing.T, api *testAPI, before domain.JournalPollResp, path string) {
	t.Helper()
	var calls atomic.Int32
	resumed := make(chan url.Values, 1)
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			api.handler.ServeHTTP(&stage6DisconnectWriter{ResponseWriter: w, cancel: cancel}, r.WithContext(ctx))
		case 2:
			resumed <- r.URL.Query()
			api.handler.ServeHTTP(w, r)
		default:
			http.Error(w, "unexpected watch request", http.StatusBadRequest)
		}
	}))
	defer tcp.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var out, stderr bytes.Buffer
	cmd := cli.NewRootCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--server", tcp.URL, "--identity", "user:admin", "--principal-kind", "USER",
		"events", "watch", "--space", path, "--event", string(domain.EventRevisionCommitted),
		"--after-cursor", strconv.FormatUint(before.NextCursor, 10), "--expected-epoch", strconv.FormatUint(before.JournalEpoch, 10),
		"--count", "3", "--max-reconnects", "1", "--reconnect-backoff", "1ms", "--exit-on-gap"})
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("events watch: %v (stderr %q)", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || calls.Load() != 2 {
		t.Fatalf("watch got %d connections and NDJSON %q (stderr %q)", calls.Load(), out.String(), stderr.String())
	}
	prev := before.NextCursor
	resume := <-resumed
	for i, line := range lines {
		frame := stage6Decode[server.StreamFrame](t, []byte(line))
		if frame.Kind != server.FrameEvent || frame.Record == nil || frame.JournalEpoch != before.JournalEpoch ||
			frame.Record.Cursor != frame.NextCursor || frame.NextCursor <= prev || frame.Record.Event.SpacePath != path ||
			frame.Record.Event.Type != domain.EventRevisionCommitted {
			t.Fatalf("broken cursor continuity after %d: %s", prev, line)
		}
		if i == 0 && (resume.Get("after_cursor") != strconv.FormatUint(frame.NextCursor, 10) ||
			resume.Get("expected_epoch") != strconv.FormatUint(frame.JournalEpoch, 10)) {
			t.Fatalf("watch resumed with %v after frame %s", resume, line)
		}
		prev = frame.NextCursor
	}
}

func BenchmarkStage6_RootsEval_CostIsolation(b *testing.B) {
	const (
		sampleCount   = 5
		wireAllowance = 4 << 10
		maxEvalTime   = 5 * time.Second
	)
	var baseline stage6CostSample
	var baselineFirst stage6CostSample
	for _, count := range []int{100, 5000} {
		b.Run(fmt.Sprintf("unrelated=%d", count), func(b *testing.B) {
			api := newStage6API(b, nil)
			admin := adminHeaders()
			call := func(method, path string, body any, want int) []byte {
				b.Helper()
				status, raw := stage6Record(b, api.handler, method, path, admin, body)
				if status != want {
					b.Fatalf("%s %s status=%d want=%d: %s", method, path, status, want, raw)
				}
				return raw
			}
			const path = "/cost"
			call(http.MethodPost, "/api/v1/spaces", map[string]any{"space_path": path}, http.StatusCreated)
			call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
				"space_path": "/", "summary": "ontology", "mutation": domain.WriteMutation{Terms: []domain.TermDef{
					spaceTerm("person", domain.TermEntityKind, nil, false),
					spaceTerm("flagged", domain.TermPredicate, []domain.RoleDef{{Name: "who", EntityKind: "person"}}, false),
				}},
			}, http.StatusOK)
			call(http.MethodPut, "/api/v1/spaces/imports", map[string]any{"space_path": path, "imports": v2RootImports()}, http.StatusOK)
			call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
				"space_path": path, "summary": "selected root", "mutation": v2FactMutation(path, "obs-root", "claim-root",
					"flagged", domain.PolarityPositive, adminPrincipal, v2Person("person:selected", "Selected")),
			}, http.StatusOK)
			call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
				"space_path": path, "summary": "unrelated facts", "mutation": v2BulkFactsMutation(path, "obs-bulk", count, adminPrincipal),
			}, http.StatusOK)
			if err := api.cluster.WaitOutboxDrained(4 * time.Second); err != nil {
				b.Fatal(err)
			}
			// Omit the budget so both sizes exercise the production defaults.
			body := v2EvalReq("ROOTS", path, []string{"person:selected"}, nil)
			eval := func() []byte { return call(http.MethodPost, "/api/v1/eval", body, http.StatusOK) }
			check := func(raw []byte, elapsed time.Duration) server.EvalCostMetrics {
				b.Helper()
				result := stage6Decode[v2EvalEnvelope](b, raw)
				fact, ok := v2FactByKey(result.Snapshot, `flagged("person:selected")`)
				metrics := result.CostMetrics
				if !ok || fact.Status != domain.StatusSupported || !slices.Equal(fact.SupportingRootObsIDs, []string{"/cost#obs-root"}) ||
					result.Status != domain.EvalComplete || !result.Publishable || !result.Manifest.Complete ||
					metrics.RowsRead <= 0 || metrics.PayloadBytes <= 0 || elapsed >= maxEvalTime ||
					metrics.TotalElapsedMs >= maxEvalTime.Milliseconds() {
					b.Fatalf("default-budget ROOTS did not produce a complete publishable result in %s: status=%s publishable=%t truncated_by=%q rows=%d wire_bytes=%d elapsed=%s usage=%+v manifest_budget=%+v",
						maxEvalTime, result.Status, result.Publishable, result.Manifest.TruncatedBy,
						metrics.RowsRead, metrics.PayloadBytes, elapsed, result.Usage, result.Manifest.Budget)
				}
				return metrics
			}
			// Warm up before taking comparison samples.
			start := time.Now()
			raw := eval()
			check(raw, time.Since(start))
			// After an ordinary committed write and settled footprint sync, the
			// first ROOTS eval must stay scope bounded: committed snapshots are
			// published so the read does not reload and rebuild full state.
			call(http.MethodPost, "/api/v1/spaces/mutations", map[string]any{
				"space_path": path, "summary": "post-write unrelated fact",
				"mutation": v2FactMutation(path, "obs-postwrite", "claim-postwrite",
					"flagged", domain.PolarityPositive, adminPrincipal, v2Person("person:postwrite", "PostWrite")),
			}, http.StatusOK)
			if err := api.cluster.WaitOutboxDrained(4 * time.Second); err != nil {
				b.Fatal(err)
			}
			runtime.GC()
			var firstBefore, firstAfter runtime.MemStats
			runtime.ReadMemStats(&firstBefore)
			firstStart := time.Now()
			raw = eval()
			firstElapsed := time.Since(firstStart)
			runtime.ReadMemStats(&firstAfter)
			firstMetrics := check(raw, firstElapsed)
			firstSample := stage6CostSample{
				rows:       firstMetrics.RowsRead,
				wireBytes:  firstMetrics.PayloadBytes,
				allocBytes: firstAfter.TotalAlloc - firstBefore.TotalAlloc,
				allocs:     firstAfter.Mallocs - firstBefore.Mallocs,
				median:     firstElapsed,
			}
			var durations [sampleCount]time.Duration
			var sample stage6CostSample
			for i := range durations {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				start := time.Now()
				raw := eval()
				durations[i] = time.Since(start)
				runtime.ReadMemStats(&after)
				metrics := check(raw, durations[i])
				if i == 0 {
					sample.rows = metrics.RowsRead
				} else if metrics.RowsRead != sample.rows {
					b.Fatalf("indexed rows varied on identical requests: %d vs %d", sample.rows, metrics.RowsRead)
				}
				sample.wireBytes = max(sample.wireBytes, metrics.PayloadBytes)
				sample.allocBytes = max(sample.allocBytes, after.TotalAlloc-before.TotalAlloc)
				sample.allocs = max(sample.allocs, after.Mallocs-before.Mallocs)
			}
			slices.Sort(durations[:])
			sample.median = durations[sampleCount/2]
			if count == 100 {
				baseline = sample
				baselineFirst = firstSample
			} else {
				// Allocation bounds catch per-request copying of unrelated facts while
				// the median bound catches latency growth even when allocations are small.
				const (
					allocByteAllowance  = 64 << 10
					allocCountAllowance = 128
				)
				latencyLimit := 4*baseline.median + 2*time.Millisecond
				if sample.rows != baseline.rows || sample.wireBytes > baseline.wireBytes+wireAllowance ||
					sample.allocBytes > baseline.allocBytes+allocByteAllowance ||
					sample.allocs > baseline.allocs+allocCountAllowance || sample.median > latencyLimit {
					b.Fatalf("unrelated facts grew ROOTS cost: rows %d -> %d, wire bytes %d -> %d (limit %d), alloc bytes %d -> %d (limit %d), allocs %d -> %d (limit %d), median %s -> %s (limit %s)",
						baseline.rows, sample.rows, baseline.wireBytes, sample.wireBytes, baseline.wireBytes+wireAllowance,
						baseline.allocBytes, sample.allocBytes, baseline.allocBytes+allocByteAllowance,
						baseline.allocs, sample.allocs, baseline.allocs+allocCountAllowance,
						baseline.median, sample.median, latencyLimit)
				}
				firstLatencyLimit := 4*baselineFirst.median + 2*time.Millisecond
				if firstSample.rows != baselineFirst.rows || firstSample.rows != sample.rows ||
					firstSample.wireBytes > baselineFirst.wireBytes+wireAllowance ||
					firstSample.allocBytes > baselineFirst.allocBytes+allocByteAllowance ||
					firstSample.allocs > baselineFirst.allocs+allocCountAllowance ||
					firstSample.median > firstLatencyLimit {
					b.Fatalf("unrelated facts grew first ROOTS cost after committed write: rows %d -> %d (warm %d), wire bytes %d -> %d (limit %d), alloc bytes %d -> %d (limit %d), allocs %d -> %d (limit %d), elapsed %s -> %s (limit %s)",
						baselineFirst.rows, firstSample.rows, sample.rows,
						baselineFirst.wireBytes, firstSample.wireBytes, baselineFirst.wireBytes+wireAllowance,
						baselineFirst.allocBytes, firstSample.allocBytes, baselineFirst.allocBytes+allocByteAllowance,
						baselineFirst.allocs, firstSample.allocs, baselineFirst.allocs+allocCountAllowance,
						baselineFirst.median, firstSample.median, firstLatencyLimit)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				raw = eval()
			}
			last := check(raw, 0)
			b.ReportMetric(float64(last.RowsRead), "rows/op")
			b.ReportMetric(float64(last.PayloadBytes), "wire-B/op")
			b.ReportMetric(float64(last.ActorWaitMs), "actor-ms/op")
			b.ReportMetric(float64(last.TotalElapsedMs), "eval-ms/op")
			b.ReportMetric(float64(sample.median.Nanoseconds()), "sample-median-ns/op")
			b.ReportMetric(float64(sample.allocBytes), "sample-alloc-B/op")
			b.ReportMetric(float64(sample.allocs), "sample-allocs/op")
			b.ReportMetric(float64(firstSample.median.Nanoseconds()), "first-write-ns/op")
			b.ReportMetric(float64(firstSample.allocBytes), "first-write-alloc-B/op")
			b.ReportMetric(float64(firstSample.allocs), "first-write-allocs/op")
		})
	}
}

type stage6CostSample struct {
	rows       int
	wireBytes  int
	allocBytes uint64
	allocs     uint64
	median     time.Duration
}

func TestStage6_RetiredSymlinkWriteThroughFieldsRejected(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	stage6Setup(t, api, "/a", "/b")
	admin := adminHeaders()
	mutation := v2FactMutation("/a", "obs-retired", "claim-retired", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:retired", "retired"))
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{name: "via_symlink_link_id", field: "via_symlink_link_id", value: "legacy-link"},
		{name: "expected_symlink_epoch", field: "expected_symlink_epoch", value: uint64(7)},
		{name: "VIA_SYMLINK_LINK_ID", field: "VIA_SYMLINK_LINK_ID", value: "legacy-link"},
		{name: "Expected_Symlink_Epoch", field: "Expected_Symlink_Epoch", value: uint64(7)},
		{name: "Via_Symlink_Link_Id", field: "Via_Symlink_Link_Id", value: "legacy-link"},
		{name: "EXPECTED_SYMLINK_EPOCH", field: "EXPECTED_SYMLINK_EPOCH", value: uint64(7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{
				"space_path": "/a",
				"summary":    "legacy write-through mutation",
				"mutation":   mutation,
				tc.field:     tc.value,
			}
			status, raw := stage6Record(t, api.handler, http.MethodPost, "/api/v1/spaces/mutations", admin, body)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s, want 400", status, raw)
			}
			apiErr := stage6Decode[server.APIError](t, raw)
			if apiErr.Code != "RETIRED_V1_FIELD" {
				t.Fatalf("error code = %q body=%s, want RETIRED_V1_FIELD", apiErr.Code, raw)
			}
		})
	}
	for _, path := range []string{"/a", "/b"} {
		state := mustQuerySpace(t, api, admin, map[string]any{"space_path": path, "kind": "RAW_STATE"}).State
		if _, ok := state.Ledger.Observations["obs-retired"]; ok {
			t.Fatalf("%s recorded observation despite retired write-through field", path)
		}
		if _, ok := state.Ledger.Claims["claim-retired"]; ok {
			t.Fatalf("%s recorded claim despite retired write-through field", path)
		}
	}
	v2ApplyFact(t, api, admin, "/a", "obs-direct", "claim-direct", "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person("person:direct", "direct"))
	state := mustQuerySpace(t, api, admin, map[string]any{"space_path": "/a", "kind": "RAW_STATE"}).State
	if _, ok := state.Ledger.Claims["claim-direct"]; !ok {
		t.Fatal("normal v2 direct mutation no longer commits")
	}
}
