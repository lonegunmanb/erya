package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	leasingSpace    = "/leasing"
	leasingDef      = "process_def:leasing"
	leasingInstance = "process:leasing-case"
	leasingType     = "type:Viewing"
	leasingEvent    = "event:stage060-viewing"
	leasingGuard    = "eligible_viewing"
	leasingV1Clause = `eligible_viewing(E) :- confirmed_room(E, "301").`
	leasingV2Clause = `eligible_viewing(E) :- confirmed_room(E, "302").`
	leasingMarkdown = `# Leasing
[[process_meta:process_def:leasing|Leasing]]
[[state:pending*initial|Pending]]
[[state:viewed*terminal|Viewed]]
[[transition:view(pending->viewed)@on:type:Viewing#guard:eligible_viewing|View]]`
	leasingBinding = "[[process_bind:process_def:leasing@1|Leasing v1]]"
	leasingCutJSON = `{"target_def_version":2,"effective_at":"2026-12-25T14:40:00Z","known_at":"2026-12-25T14:45:00Z"}`
)

// Forward the missing in-memory transport cases to real Wave A actor turns.
type processPublishActorWire struct {
	relayInvoker
	cluster *actorhost.MemCluster
}

func (w processPublishActorWire) InvokeActor(ctx context.Context, actorType, id, method string, body []byte) ([]byte, error) {
	if actorType == "SpaceCatalogActor" && id == "global" {
		switch method {
		case "GetManifest":
			return processPublishActorCall(ctx, body, w.cluster.Catalog().GetManifest)
		case "RegisterManifest":
			return processPublishActorCall(ctx, body, w.cluster.Catalog().RegisterManifest)
		}
	}
	if actorType == "SpaceActor" && method == "QuerySchemaDependencies" {
		return processPublishActorCall(ctx, body, w.cluster.Space(id).QuerySchemaDependencies)
	}
	return w.relayInvoker.InvokeActor(ctx, actorType, id, method, body)
}

func processPublishActorCall[Req, Resp any](ctx context.Context, body []byte, call func(context.Context, Req) (Resp, error)) ([]byte, error) {
	var req Req
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	resp, err := call(ctx, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(resp)
}

func newProcessPublishFixture(t *testing.T) *wikiFixture {
	t.Helper()
	store, err := collab.OpenSQLiteStore(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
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
	srv, err := server.NewServer(processPublishActorWire{cluster.Invoker(), cluster}, server.Options{CollabStore: store})
	if err != nil {
		t.Fatal(err)
	}
	f := &wikiFixture{testAPI: &testAPI{cluster: cluster, handler: srv.Handler()}, store: &wikiStoreFaults{Store: store}}
	stage6Setup(t, f.testAPI, leasingSpace, "/vault")
	v2ApplyMutation(t, f.testAPI, adminHeaders(), "/", "Register fixture entity kinds", domain.WriteMutation{Terms: []domain.TermDef{spaceTerm("type", domain.TermEntityKind, nil, false), spaceTerm("process", domain.TermEntityKind, nil, false)}}, http.StatusOK)
	grantTestPermission(t, f.testAPI, adminHeaders(), leasingSpace, "user:alice", 3)
	grantTestPermission(t, f.testAPI, adminHeaders(), "/vault", "user:admin", 7)
	setTestVaultFence(t, f.testAPI, adminHeaders(), "/vault", true)
	processPublishRegister(t, f, leasingDef, leasingSpace, domain.ObjectKindProcessDefinition, domain.VisibilityPublic)
	processPublishRegister(t, f, leasingInstance, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPublic)
	processPublishRegister(t, f, leasingType, leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, leasingType, 0, "[[type_meta:type:Viewing|Viewing]]")
	return f
}

func processPublishRegister(t *testing.T, f *wikiFixture, id, owner string, kind domain.ObjectKind, visibility domain.Visibility) {
	t.Helper()
	resp, err := f.cluster.Catalog().RegisterEntity(t.Context(), catalog.RegisterEntityReq{EntityID: id, OwnerSpacePath: owner, ObjectKind: kind, Visibility: visibility})
	if err != nil || resp == nil || resp.Entity.ObjectKind != kind || resp.Entity.OwnerSpacePath != owner {
		t.Fatalf("register %s: response=%+v error=%v", id, resp, err)
	}
}

func processPublishManifest(t *testing.T, f *wikiFixture, version uint64) (*catalog.GetManifestResp, error) {
	t.Helper()
	return f.cluster.Catalog().GetManifest(t.Context(), catalog.GetManifestReq{ProcessDefID: leasingDef, Version: version})
}

func processPublishRule(name, clause, path string, version uint64, visibility domain.Visibility) domain.RuleDef {
	return domain.RuleDef{ID: name, HeadPredicate: name, HeadArity: 1, MangleClause: clause, Lifecycle: domain.LifecycleActive, OriginSpace: path, Version: version, Visibility: visibility}
}

func applyProcessPublishRules(t *testing.T, f *wikiFixture, path string, terms []domain.TermDef, rules ...domain.RuleDef) {
	t.Helper()
	v2ApplyMutation(t, f.testAPI, adminHeaders(), path, "Publish directory guard rules", domain.WriteMutation{Terms: terms, Rules: rules}, http.StatusOK)
	live := f.spaceState(t, path).Ontology.Rules
	for _, r := range rules {
		if got := live[r.ID]; got.Version != r.Version || got.MangleClause != r.MangleClause || got.Visibility != r.Visibility {
			t.Fatalf("live rule %s = %+v; want %+v", r.ID, got, r)
		}
	}
}

func seedLeasingGuard(t *testing.T, f *wikiFixture) {
	t.Helper()
	roles := []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "room", EntityKind: "string"}}
	terms := []domain.TermDef{spaceTerm("room", domain.TermPredicate, roles, false), spaceTerm("confirmed_room", domain.TermPredicate, roles, false), spaceTerm(leasingGuard, domain.TermPredicate, roles[:1], false)}
	applyProcessPublishRules(t, f, "/", terms, processPublishRule(leasingGuard, leasingV1Clause, "/", 1, domain.VisibilityPublic))
}

func requireFrozenProcessRule(t *testing.T, m domain.SemanticManifest, id string, wantVersion uint64, clauses ...string) {
	t.Helper()
	def, found := m.ResolveExecutableDefinition(id)
	if !found || def.Version != wantVersion || m.RuleVersions[id] != wantVersion {
		t.Fatalf("rule %s executable=%+v, manifest rule version=%d; want version %d", id, def, m.RuleVersions[id], wantVersion)
	}
	gotClause := def.Clause
	if def.Rule != nil {
		gotClause = def.Rule.MangleClause
	}
	if !slices.Contains(clauses, gotClause) {
		t.Fatalf("frozen rule %s clause = %q, want one of %q", id, gotClause, clauses)
	}
}

func TestProcessPublishAPI(t *testing.T) {
	t.Run("publish_leasing_freezes_immutable_manifest", func(t *testing.T) {
		t.Run("parent_type_and_title_only_rename", testProcessPublishFreeze)
		t.Run("imported_guard_transitive_closure", testProcessPublishImportedClosure)
	})
	t.Run("diff_upgrade_pinpoints_changed_guard_rule", testProcessPublishDiffUpgrade)
	t.Run("publish_blocked_on_pokayoke_errors_returns_400", testProcessPublishDiagnostics)
}

func testProcessPublishFreeze(t *testing.T) {
	f := newProcessPublishFixture(t)
	const parent = "type:LeasingActivity"
	processPublishRegister(t, f, parent, leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, parent, 0, "[[type_meta:"+parent+"|Leasing activity]]")
	subtype := v2FactMutation(leasingSpace, "obs-stage060-subtype", "claim-stage060-subtype", "subtype_of", domain.PolarityPositive, adminPrincipal, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing"}, v2Arg{ID: parent, Kind: "type", Surface: "Leasing activity"})
	subtype.Terms = []domain.TermDef{spaceTerm("subtype_of", domain.TermPredicate, []domain.RoleDef{{Name: "subtype", EntityKind: "type"}, {Name: "parent", EntityKind: "type"}}, false)}
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Set Viewing's parent type", subtype, http.StatusOK)
	if !domain.IsClaimActive(f.ledger(t, leasingSpace), "claim-stage060-subtype", 0) {
		t.Fatal("subtype fixture was not persisted")
	}
	if _, err := processPublishManifest(t, f, 1); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("manifest before publish: %v, want absent", err)
	}
	base := f.publish(t, leasingDef, 0, strings.Replace(leasingMarkdown, "#guard:"+leasingGuard, "", 1))
	initial, initialErr := processPublishManifest(t, f, 1)
	instance := f.publish(t, leasingInstance, 0, leasingBinding)
	if !strings.Contains(instance.ContentMarkdown, "process_def:leasing@1") {
		t.Fatalf("instance lost binding: %+v", instance)
	}
	translated := strings.NewReplacer("# Leasing", "# 店舗賃貸", "|Leasing]]", "|店舗賃貸]]").Replace(base.ContentMarkdown)
	renamed := f.publish(t, leasingDef, base.Version, translated)
	if !strings.HasPrefix(renamed.ContentMarkdown, "# 店舗賃貸") {
		t.Fatalf("title rename did not commit: %+v", renamed)
	}
	latest, latestErr := processPublishManifest(t, f, 0)
	original, originalErr := processPublishManifest(t, f, 1)
	if initialErr != nil || latestErr != nil || originalErr != nil || initial == nil || latest == nil || original == nil {
		t.Fatalf("catalog manifest: v1=%v latest=%v original=%v", initialErr, latestErr, originalErr)
	}
	m := initial.Manifest
	if m.ProcessDefID != leasingDef || m.Version != 1 || m.SemanticDigest == "" || m.TypeVersions[leasingType] != 1 || m.TypeVersions[parent] != 1 {
		t.Fatalf("incomplete frozen manifest: %+v", m)
	}
	if !reflect.DeepEqual(original.Manifest, m) || latest.Manifest.SemanticDigest != m.SemanticDigest {
		t.Fatalf("title-only edit changed frozen semantics: original=%+v latest=%+v", original.Manifest, latest.Manifest)
	}
}

const (
	leasingRulesPath     = "/leasing-rules"
	leasingHelper        = "qualifying_viewing"
	leasingInput         = "recorded_viewing_room"
	leasingInputAlias    = "imported_viewing_room"
	leasingImportedGuard = "eligible_viewing(E) :- qualifying_viewing(E)."
	leasingHelperV3      = `qualifying_viewing(E) :- recorded_viewing_room(E, "301").`
	leasingHelperV4      = `qualifying_viewing(E) :- recorded_viewing_room(E, "302").`
	leasingProviderV2    = `recorded_viewing_room(E, R) :- E = "` + leasingEvent + `", R = "301".`
)

func seedProcessPublishImportedClosure(t *testing.T, f *wikiFixture) (domain.OntologyLayer, domain.PackageImport) {
	t.Helper()
	createTestSpaces(t, f.testAPI, adminHeaders(), leasingRulesPath)
	v2SetImports(t, f.testAPI, adminHeaders(), leasingRulesPath, v2RootImports(), http.StatusOK)
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{"space_path": leasingRulesPath, "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC"}, http.StatusOK)
	roles := []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "room", EntityKind: "string"}}
	terms := []domain.TermDef{spaceTerm(leasingInput, domain.TermPredicate, roles, false), spaceTerm(leasingHelper, domain.TermPredicate, roles[:1], false), spaceTerm(leasingGuard, domain.TermPredicate, roles[:1], false)}
	for i := range terms {
		terms[i].OriginSpace, terms[i].Visibility = leasingRulesPath, domain.VisibilityPublic
	}
	provider := processPublishRule(leasingInput, leasingProviderV2, leasingRulesPath, 2, domain.VisibilityPublic)
	provider.HeadArity = 2
	applyProcessPublishRules(t, f, leasingRulesPath, terms, provider,
		processPublishRule(leasingHelper, leasingHelperV3, leasingRulesPath, 3, domain.VisibilityPublic),
		processPublishRule(leasingGuard, leasingImportedGuard, leasingRulesPath, 1, domain.VisibilityPublic))
	imports := append(v2RootImports(), map[string]any{"space_path": leasingRulesPath, "mode": "ONTOLOGY_AND_RULES", "predicate_aliases": map[string]string{leasingInput: leasingInputAlias}})
	v2SetImports(t, f.testAPI, adminHeaders(), leasingSpace, imports, http.StatusOK)
	snapshot, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	for _, imp := range snapshot.Catalog.Spaces[leasingSpace].Imports {
		if imp.SpacePath == leasingRulesPath && imp.PredicateAliases[leasingInput] == leasingInputAlias {
			return f.spaceState(t, leasingRulesPath).Ontology, imp
		}
	}
	t.Fatal("live import alias did not persist")
	return domain.OntologyLayer{}, domain.PackageImport{}
}

func testProcessPublishImportedClosure(t *testing.T) {
	f := newProcessPublishFixture(t)
	onto, _ := seedProcessPublishImportedClosure(t, f)
	if _, err := processPublishManifest(t, f, 1); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("unexpected catalog manifest before publish: %v", err)
	}
	def := f.publish(t, leasingDef, 0, leasingMarkdown)
	if def.Version != 1 || !strings.Contains(def.ContentMarkdown, "#guard:"+leasingGuard) {
		t.Fatalf("guarded Wiki definition did not publish: %+v", def)
	}
	frozen, frozenErr := processPublishManifest(t, f, 1)
	applyProcessPublishRules(t, f, leasingRulesPath, nil, processPublishRule(leasingHelper, leasingHelperV4, leasingRulesPath, 4, domain.VisibilityPublic))
	after, afterErr := processPublishManifest(t, f, 1)
	if frozenErr != nil || afterErr != nil || frozen == nil || after == nil {
		t.Fatalf("read frozen manifest before and after the helper update: %v / %v", frozenErr, afterErr)
	}
	m := frozen.Manifest
	requireFrozenProcessRule(t, m, leasingGuard, 1, leasingImportedGuard)
	// The catalog may store the source clause plus alias or the resolved clause.
	requireFrozenProcessRule(t, m, leasingHelper, 3, leasingHelperV3, strings.Replace(leasingHelperV3, leasingInput, leasingInputAlias, 1))
	requireFrozenProcessRule(t, m, leasingInput, 2, leasingProviderV2, strings.Replace(leasingProviderV2, leasingInput, leasingInputAlias, 1))
	requireFrozenProcessSignature(t, m.PredicateSignatures[leasingHelper], onto.Terms[leasingHelper].Roles)
	signature, ok := m.PredicateSignatures[leasingInputAlias]
	if !ok {
		signature = m.PredicateSignatures[leasingInput]
	}
	requireFrozenProcessSignature(t, signature, onto.Terms[leasingInput].Roles)
	if !slices.ContainsFunc(m.Imports, func(i domain.ManifestImportAlias) bool {
		return i.TargetSpacePath == leasingRulesPath && i.PredicateAliases[leasingInput] == leasingInputAlias
	}) {
		t.Fatalf("frozen manifest lost import %s -> %s: %+v", leasingInput, leasingInputAlias, m.Imports)
	}
	if m.SemanticDigest == "" || !reflect.DeepEqual(m, after.Manifest) {
		t.Fatalf("live helper v4 changed the frozen v1 process manifest: before=%+v after=%+v", m, after.Manifest)
	}
}

func testProcessPublishImportedProvider(t *testing.T) {
	f := newProcessPublishFixture(t)
	onto, imp := seedProcessPublishImportedClosure(t, f)
	m := domain.SemanticManifest{
		ProcessDefID: leasingDef, Version: 1,
		Imports:             []domain.ManifestImportAlias{{Alias: "leasing-rules", TargetSpacePath: imp.SpacePath, PredicateAliases: imp.PredicateAliases}},
		RuleVersions:        make(map[string]uint64),
		PredicateSignatures: make(map[string]domain.PredicateSignature),
	}
	for _, id := range []string{leasingGuard, leasingHelper, leasingInput} {
		rule := onto.Rules[id]
		term := onto.Terms[id]
		kind := "rule"
		if id == leasingGuard {
			kind = "guard"
		}
		m.RuleVersions[id] = rule.Version
		m.ExecutableDefinitions = append(m.ExecutableDefinitions, domain.ExecutableDefinition{DefinitionID: id, Kind: kind, Version: rule.Version, Rule: &rule})
		m.PredicateSignatures[id] = domain.PredicateSignature{Predicate: id, Arity: len(term.Roles), Roles: term.Roles}
	}

	register := func(candidate domain.SemanticManifest) error {
		// Compute the digest without validating so the negative case reaches the real actor.
		var err error
		candidate.SemanticDigest, err = candidate.ComputeSemanticDigest()
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.cluster.Catalog().RegisterManifest(t.Context(), catalog.RegisterManifestReq{Manifest: candidate})
		return err
	}
	missing := m.Clone()
	delete(missing.RuleVersions, leasingInput)
	missing.ExecutableDefinitions = slices.DeleteFunc(missing.ExecutableDefinitions, func(d domain.ExecutableDefinition) bool {
		return d.DefinitionID == leasingInput
	})
	var dep *domain.MissingDependencyError
	if err := register(missing); !errors.Is(err, domain.ErrMissingDependency) || !errors.As(err, &dep) || dep.Kind != "rule" || dep.ID != leasingInput {
		t.Fatalf("manifest without provider: got %v, want ErrMissingDependency for %s", err, leasingInput)
	}
	if _, err := processPublishManifest(t, f, 1); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("failed registration left a manifest behind: %v", err)
	}
	if err := register(m); err != nil {
		t.Fatalf("catalog rejected the Wiki fixture's complete dependency closure: %v", err)
	}
	stored, err := processPublishManifest(t, f, 1)
	if err != nil || stored == nil {
		t.Fatalf("read registered complete manifest: %v", err)
	}
	requireFrozenProcessRule(t, stored.Manifest, leasingInput, 2, leasingProviderV2)
}

func requireFrozenProcessSignature(t *testing.T, sig domain.PredicateSignature, roles []domain.RoleDef) {
	t.Helper()
	var kinds []string
	for _, r := range roles {
		kinds = append(kinds, r.EntityKind)
	}
	if sig.Arity != len(roles) || (!slices.Equal(sig.ArgTypes, kinds) && !slices.Equal(sig.Roles, roles)) {
		t.Fatalf("frozen predicate signature=%+v; want arguments %+v", sig, roles)
	}
}

func seedLeasingReplayEvidence(t *testing.T, f *wikiFixture) {
	t.Helper()
	processPublishRegister(t, f, leasingEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	terms := []domain.TermDef{
		spaceTerm("part_of", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instance", EntityKind: "process"}}, false),
		spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false),
		spaceTerm("effective_at", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instant", EntityKind: "string"}}, false),
	}
	const obs = "obs-stage060-viewing"
	m := domain.WriteMutation{Terms: terms, Observations: []domain.Observation{spaceTestObservation(obs, leasingSpace, "Viewing of room 301", adminPrincipal)}}
	for _, a := range []v2Arg{{ID: leasingEvent, Kind: "event", Surface: "Viewing 301"}, {ID: leasingInstance, Kind: "process", Surface: "Lease"}, {ID: leasingType, Kind: "type", Surface: "Viewing"}} {
		m.Mentions = append(m.Mentions, spaceTestMention(a.ID, obs, a.Kind, a.Surface))
	}
	add := func(id, pred, object string) {
		m.Claims = append(m.Claims, spaceTestClaim(id, obs, pred, []string{leasingEvent, object}, domain.PolarityPositive, adminPrincipal))
	}
	add("stage060-part-of", "part_of", leasingInstance)
	add("stage060-instance-of", "instance_of", leasingType)
	add("stage060-room", "room", "301")
	m.Claims[len(m.Claims)-1].ScalarArgIndexes = []int{1}
	add("stage060-effective-at", "effective_at", "2026-12-25T14:35:00Z")
	m.Claims[len(m.Claims)-1].ScalarArgIndexes = []int{1}
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Record a single viewing", m, http.StatusOK)
	ledger := f.ledger(t, leasingSpace)
	effective := time.Date(2026, time.December, 25, 14, 35, 0, 0, time.UTC)
	known := effective.Add(time.Minute)
	interval, err := domain.NewDurationInterval(effective, effective)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := fetchCatalog(t, f.testAPI, adminHeaders())
	actor := f.cluster.Space(leasingSpace)
	loadedObs := ledger.Observations[obs]
	ack, err := actor.IngestObservation(t.Context(), space.IngestObservationReq{Observation: loadedObs, Catalog: &snapshot.Catalog, EffectiveInterval: &interval, KnownAt: &known})
	if err != nil || ack == nil || !ack.Accepted || ack.Seq != loadedObs.Seq {
		t.Fatalf("timestamp observation: %+v %v", ack, err)
	}
	for _, claim := range m.Claims {
		got, ok := ledger.Claims[claim.ID]
		if !ok || !slices.Equal(got.ArgMentionIDs, claim.ArgMentionIDs) || !domain.IsClaimActive(ledger, claim.ID, 0) {
			t.Fatalf("replay fixture claim %s missing or wrong: %+v", claim.ID, got)
		}
		ack, err := actor.IngestClaim(t.Context(), space.IngestClaimReq{Claim: got, Catalog: &snapshot.Catalog, EffectiveInterval: &interval, KnownAt: &known})
		if err != nil || ack == nil || !ack.Accepted || ack.Seq != got.Seq {
			t.Fatalf("timestamp %s: %+v %v", claim.ID, ack, err)
		}
	}
}

func processPublishRaw(t *testing.T, f *wikiFixture, method, path string, headers map[string]string, body string) (int, []byte) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, r)
	return rec.Code, rec.Body.Bytes()
}

func processPublishDiffPath(id string) string {
	return "/api/v1/processes/" + url.PathEscape(id) + "/diff-upgrade"
}
func processPublishValidatePath(id string) string { return wikiAPI + url.PathEscape(id) + "/validate" }

func testProcessPublishDiffUpgrade(t *testing.T) {
	f := newProcessPublishFixture(t)
	seedLeasingGuard(t, f)
	definition := f.publish(t, leasingDef, 0, leasingMarkdown)
	instance := f.publish(t, leasingInstance, 0, leasingBinding)
	seedLeasingReplayEvidence(t, f)
	old, oldErr := processPublishManifest(t, f, 1)
	rules := f.spaceState(t, "/").Ontology.Rules
	if rules[leasingGuard].Version != 1 {
		t.Fatalf("expected live v1 before upgrade: %+v", rules[leasingGuard])
	}
	evidence := f.ledger(t, leasingSpace)
	applyProcessPublishRules(t, f, "/", nil, processPublishRule(leasingGuard, leasingV2Clause, "/", 2, domain.VisibilityPublic))
	publishStatus, publishRaw := f.do(t, http.MethodPut, wikiAPI+leasingDef, adminHeaders(), server.WikiPutReq{BaseVersion: definition.Version, ContentMarkdown: leasingMarkdown})
	if publishStatus == http.StatusForbidden {
		// The baseline Wiki redactor cannot distinguish readable guards (QC-008).
		// Keep this read-only test independent of that separate Wiki PUT defect.
		assertAPIError(t, publishStatus, http.StatusForbidden, server.ErrCodePartialVisibilityEditForbidden, publishRaw)
		if oldErr == nil && old != nil {
			t.Log("Wiki owner edit hit QC-008; registering target through the catalog actor")
			registerLeasingDiffTarget(t, f, old.Manifest)
		}
	} else if publishStatus != http.StatusOK {
		t.Fatalf("definition v2 publish: %d %s", publishStatus, publishRaw)
	}
	path := processPublishDiffPath(leasingInstance)
	status, raw := processPublishRaw(t, f, http.MethodPost, path, adminHeaders(), leasingCutJSON)
	// Hold knowledge time fixed and change only the effective cut.
	earlyCut := strings.Replace(leasingCutJSON, "14:40:00Z", "14:34:00Z", 1)
	earlyStatus, earlyRaw := processPublishRaw(t, f, http.MethodPost, path, adminHeaders(), earlyCut)
	current, err := f.store.GetWikiDocument(t.Context(), leasingInstance, 0)
	if err != nil || !reflect.DeepEqual(instance, current) || !reflect.DeepEqual(evidence, f.ledger(t, leasingSpace)) {
		t.Fatalf("guard upgrade/diff mutated source evidence or instance binding: instance=%+v error=%v", current, err)
	}
	if status != http.StatusOK {
		t.Fatalf("diff-upgrade status=%d body=%s", status, raw)
	}
	assertLeasingDiff(t, raw)
	if earlyStatus != http.StatusOK {
		t.Fatalf("pre-event diff-upgrade status=%d body=%s", earlyStatus, earlyRaw)
	}
	if err := checkLeasingDiff(earlyRaw, false); err != nil {
		t.Fatalf("pre-event cut: %v; body=%s", err, earlyRaw)
	}
	liveOld, err1 := processPublishManifest(t, f, 1)
	next, err2 := processPublishManifest(t, f, 2)
	if oldErr != nil || err1 != nil || err2 != nil || old == nil || liveOld == nil || next == nil {
		t.Fatalf("missing versioned actor manifests: before=%v v1=%v v2=%v", oldErr, err1, err2)
	}
	if !reflect.DeepEqual(old.Manifest, liveOld.Manifest) || next.Manifest.SemanticDigest == old.Manifest.SemanticDigest {
		t.Fatalf("v2 overwrote v1 or reused its digest: v1=%+v v2=%+v", liveOld.Manifest, next.Manifest)
	}
	requireFrozenProcessRule(t, liveOld.Manifest, leasingGuard, 1, leasingV1Clause)
	requireFrozenProcessRule(t, next.Manifest, leasingGuard, 2, leasingV2Clause)
}

func registerLeasingDiffTarget(t *testing.T, f *wikiFixture, pinned domain.SemanticManifest) {
	t.Helper()
	requireFrozenProcessRule(t, pinned, leasingGuard, 1, leasingV1Clause)
	target := pinned.Clone()
	target.Version, target.RuleVersions[leasingGuard] = 2, 2
	for i := range target.ExecutableDefinitions {
		d := &target.ExecutableDefinitions[i]
		if d.DefinitionID != leasingGuard {
			continue
		}
		d.Version = 2
		if d.Rule == nil {
			d.Clause = leasingV2Clause
		} else {
			d.Rule.Version, d.Rule.MangleClause = 2, leasingV2Clause
		}
	}
	built, err := domain.BuildSemanticManifest(target)
	if err != nil {
		t.Fatalf("build target manifest: %v", err)
	}
	if _, err := f.cluster.Catalog().RegisterManifest(t.Context(), catalog.RegisterManifestReq{Manifest: built}); err != nil {
		t.Fatalf("register target manifest: %v", err)
	}
}

// Test-owned wire types keep the HTTP oracle independent of handler DTOs.
// The QC example names the changed guards and the two replay sides.
type processPublishDiffView struct {
	ChangedGuards []struct {
		ID         string `json:"id"`
		OldVersion uint64 `json:"old_version"`
		NewVersion uint64 `json:"new_version"`
	} `json:"changed_guards"`
	ChangedRoles       []processPublishRoleChange `json:"changed_roles"`
	ChangedTransitions []struct {
		ID     string `json:"id"`
		OldID  string `json:"old_id"`
		Change string `json:"change"`
	} `json:"changed_transitions"`
	Replay struct {
		Pinned *processPublishReplaySide `json:"pinned"`
		Target *processPublishReplaySide `json:"target"`
	} `json:"replay"`
}

type processPublishRoleChange struct {
	Name      string `json:"name"`
	OldTypeID string `json:"old_type_id"`
	NewTypeID string `json:"new_type_id"`
}

type processPublishReplaySide struct {
	Version     uint64                        `json:"process_def_version"`
	State       string                        `json:"state"`
	Projections []domain.TransitionProjection `json:"projections"`
}

func assertLeasingDiff(t *testing.T, raw []byte) {
	t.Helper()
	if err := checkLeasingDiff(raw, true); err != nil {
		t.Fatalf("%v; body=%s", err, raw)
	}
}

func checkLeasingDiff(raw []byte, eventEffective bool) error {
	var diff processPublishDiffView
	if err := json.Unmarshal(raw, &diff); err != nil {
		return err
	}
	if len(diff.ChangedGuards) != 1 || diff.ChangedGuards[0].ID != leasingGuard ||
		diff.ChangedGuards[0].OldVersion != 1 || diff.ChangedGuards[0].NewVersion != 2 {
		return fmt.Errorf("want only %s changing from pinned v1 to target v2: %+v", leasingGuard, diff.ChangedGuards)
	}
	pinned, target := diff.Replay.Pinned, diff.Replay.Target
	if pinned == nil || pinned.Version != 1 || target == nil || target.Version != 2 {
		return fmt.Errorf("want independent pinned v1 and target v2 replay results: pinned=%+v target=%+v", pinned, target)
	}
	if target.State != "pending" || len(target.Projections) != 0 {
		return fmt.Errorf("target v2 advanced on room 301: %+v", target)
	}
	if !eventEffective {
		if pinned.State != "pending" || len(pinned.Projections) != 0 {
			return fmt.Errorf("pinned v1 advanced before the event: %+v", pinned)
		}
		return nil
	}
	if pinned.State != "viewed" || len(pinned.Projections) != 1 {
		return fmt.Errorf("pinned v1 must advance exactly once to viewed: %+v", pinned)
	}
	step := pinned.Projections[0]
	if step.InstanceID != leasingInstance || step.ProcessDefVersion != 1 || step.EventID != leasingEvent ||
		step.RuleID != "view" || step.PrevStateID != "pending" || step.NextStateID != "viewed" {
		return fmt.Errorf("wrong pinned transition on room 301: %+v", step)
	}
	return nil
}

func testProcessPublishDiagnostics(t *testing.T) {
	f := newProcessPublishFixture(t)
	const terminalBase = `# Leasing
[[process_meta:process_def:leasing|Leasing]]
[[state:pending*initial|Pending]]
[[state:viewed*terminal|Viewed]]
[[transition:view(pending->viewed)@on:type:Viewing|View]]`
	const amount = "viewing_amount"
	terms := []domain.TermDef{spaceTerm(amount, domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "amount", EntityKind: "string"}}, false)}
	for _, name := range []string{"at_least_50", "at_least_100"} {
		terms = append(terms, spaceTerm(name, domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}}, false))
	}
	applyProcessPublishRules(t, f, "/", terms,
		processPublishRule("at_least_50", "at_least_50(E) :- viewing_amount(E, A), A >= 50.", "/", 1, domain.VisibilityPublic),
		processPublishRule("at_least_100", "at_least_100(E) :- viewing_amount(E, A), A >= 100.", "/", 1, domain.VisibilityPublic))
	f.publish(t, leasingDef, 0, terminalBase)
	cases := []struct {
		name, markdown, code, evidence string
		line, col                      int
	}{
		{"terminal_out_edge", terminalBase + "\n  [[transition:reopen(viewed->pending)@on:type:Viewing|Reopen]]", "TERMINAL_OUTEDGE", "reopen", 6, 3},
		{"overlapping_guard_intervals", `# Leasing
[[process_meta:process_def:leasing|Leasing]]
[[state:pending*initial|Pending]]
[[state:viewed*terminal|Viewed]]
[[state:declined*terminal|Declined]]
[[transition:view(pending->viewed)@on:type:Viewing#guard:at_least_50|View]]
  [[transition:decline(pending->declined)@on:type:Viewing#guard:at_least_100|Decline]]`, "GUARD_CONFLICT", "100", 7, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := f.ledger(t, leasingSpace)
			baseManifest, baseErr := processPublishManifest(t, f, 0)
			base, err := f.store.GetWikiDocument(t.Context(), leasingDef, 0)
			if err != nil || !strings.HasPrefix(base.ContentMarkdown, "# Leasing") {
				t.Fatalf("invalid published fixture: %+v %v", base, err)
			}
			if want := collab.AnalyzeWikiMarkdown(tc.markdown, collab.PokaYokeOptions{ResolveGuard: func(name string) (collab.GuardConstraint, bool) {
				switch name {
				case "at_least_50":
					return collab.GuardConstraint{Field: amount, Operator: ">=", Operand: "50"}, true
				case "at_least_100":
					return collab.GuardConstraint{Field: amount, Operator: ">=", Operand: "100"}, true
				default:
					return collab.GuardConstraint{}, false
				}
			}}); want.Publishable || !hasProcessPublishDiagnostic(want.Diagnostics, tc.code, tc.line, tc.col, tc.evidence) {
				t.Fatalf("broken diagnostic fixture: %+v", want)
			}
			t.Run("validate_preview", func(t *testing.T) {
				path := processPublishValidatePath(leasingDef)
				status, raw := f.do(t, http.MethodPost, path, adminHeaders(), map[string]string{"content_markdown": tc.markdown})
				assertProcessPublishReadOnly(t, f, []collab.WikiDocument{base}, before, baseManifest, baseErr)
				assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
				assertProcessPublishDiagnostic(t, raw, tc.code, tc.line, tc.col, tc.evidence)
			})
			t.Run("publish_rollback", func(t *testing.T) {
				status, raw := f.do(t, http.MethodPut, wikiAPI+leasingDef, adminHeaders(), server.WikiPutReq{BaseVersion: base.Version, ContentMarkdown: tc.markdown})
				assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
				assertProcessPublishDiagnostic(t, raw, tc.code, tc.line, tc.col, tc.evidence)
				assertProcessPublishReadOnly(t, f, []collab.WikiDocument{base}, before, baseManifest, baseErr)
			})
		})
	}
}

// Invalid drafts return the normal HTTP error envelope with a usable preview
// in details. A pointer distinguishes explicit false from an omitted verdict.
type processPublishValidationDetails struct {
	Publishable  *bool                       `json:"publishable"`
	Diagnostics  []collab.PokaYokeDiagnostic `json:"diagnostics"`
	StateMachine collab.StateMachineIR       `json:"state_machine"`
}

func assertProcessPublishDiagnostic(t *testing.T, raw []byte, code string, line, col int, witness string) {
	t.Helper()
	if err := checkProcessPublishDiagnostic(raw, code, line, col, witness); err != nil {
		t.Fatalf("%v; body=%s", err, raw)
	}
}

func checkProcessPublishDiagnostic(raw []byte, code string, line, col int, witness string) error {
	var envelope v2ErrorEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if envelope.Code != server.ErrCodeInvalidWikiSyntax {
		return fmt.Errorf("wrong validation error code %q", envelope.Code)
	}
	var details processPublishValidationDetails
	if err := json.Unmarshal(envelope.Details, &details); err != nil {
		return err
	}
	if !hasProcessPublishDiagnostic(details.Diagnostics, code, line, col, witness) {
		return fmt.Errorf("missing %s at %d:%d with witness %q", code, line, col, witness)
	}
	return nil
}

func hasProcessPublishDiagnostic(diagnostics []collab.PokaYokeDiagnostic, code string, line, col int, witness string) bool {
	return slices.ContainsFunc(diagnostics, func(d collab.PokaYokeDiagnostic) bool {
		if d.Code != code || d.Severity != "error" || d.Position.Line != line || d.Position.Col != col {
			return false
		}
		if code == "TERMINAL_OUTEDGE" {
			return strings.HasSuffix(d.Message, fmt.Sprintf("has outgoing transition %q", witness))
		}
		if d.Counterexample != "" {
			return d.Counterexample == witness
		}
		return strings.HasSuffix(d.Message, fmt.Sprintf(" with counterexample %q", witness))
	})
}

func TestProcessPublishAPI_Adversarial(t *testing.T) {
	// Probe 1 (Sibling Entrypoints): partial_visibility_edit_forbidden (GET → PUT).
	// Probe 2 (Key/Quota Collision): object_kind_drives_role3 (same ID prefix, different registered kinds); N/A (no quota).
	// Probe 3 (Independent Oracles): redaction_parity and response_oracles (public results and rejected response mutations); imported_provider (catalog closure check).
	// Probe 4 (Fault-Rollback Purity): redaction_parity (principal switching) and partial_visibility_edit_forbidden (no write).
	// Probe 5 (Zero-Bypass External Seam): malformed_json (raw bytes through NewServer routes).
	t.Run("imported_provider", testProcessPublishImportedProvider)
	t.Run("partial_visibility_edit_forbidden", wikiPartialVisibility)
	t.Run("object_kind_drives_role3", testProcessPublishRoleKind)
	t.Run("redaction_parity", testProcessPublishRedaction)
	t.Run("response_oracles", testProcessPublishResponseOracles)
	t.Run("malformed_json", testProcessPublishMalformed)
}

func testProcessPublishResponseOracles(t *testing.T) {
	const guard = `{"id":"eligible_viewing","old_version":1,"new_version":2}`
	const pinned = `{"process_def_version":1,"state":"viewed","projections":[{"instance_id":"process:leasing-case","process_def_version":1,"rule_id":"view","event_id":"event:stage060-viewing","prev_state_id":"pending","next_state_id":"viewed"}]}`
	const target = `{"process_def_version":2,"state":"pending"}`
	const earlyPinned = `{"process_def_version":1,"state":"pending"}`
	diff := func(change, sides string) string {
		return `{"changed_guards":[` + change + `],"replay":{` + sides + `}}`
	}
	sides := `"pinned":` + pinned + `,"target":` + target
	for _, tc := range []struct {
		name, raw         string
		effective, wantOK bool
	}{
		{"post_event_control", diff(guard, sides), true, true},
		{"pre_event_control", diff(guard, `"pinned":`+earlyPinned+`,"target":`+target), false, true},
		{"pre_event_advanced", diff(guard, sides), false, false},
		{"reversed_versions", diff(`{"id":"eligible_viewing","old_version":2,"new_version":1}`, sides), true, false},
		{"swapped_replay_sides", diff(guard, `"pinned":`+earlyPinned+`,"target":`+strings.ReplaceAll(pinned, `"process_def_version":1`, `"process_def_version":2`)), true, false},
		{"target_missing", diff(guard, `"pinned":`+pinned), true, false},
		{"qc_reversed_and_mislabeled", diff(`{"id":"eligible_viewing","old_version":2,"new_version":1}`, `"pinned":`+earlyPinned+`,"target":{"process_def_version":1,"event_id":"event:stage060-viewing","state":"viewed"}`), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkLeasingDiff([]byte(tc.raw), tc.effective); (err == nil) != tc.wantOK {
				t.Fatalf("valid=%v, check returned %v; body=%s", tc.wantOK, err, tc.raw)
			}
		})
	}
	const noWitness = `{"code":"INVALID_WIKI_SYNTAX","details":{"diagnostics":[{"code":"GUARD_CONFLICT","severity":"error","position":{"line":7,"col":3},"message":"Guards at_least_50 and at_least_100 overlap"}]}}`
	const preview = `{"code":"INVALID_WIKI_SYNTAX","details":{"publishable":false,"diagnostics":[{"code":"GUARD_CONFLICT","severity":"error","position":{"line":9,"col":1}}],"state_machine":{"process_def_id":"process_def:leasing","nodes":[{"id":"pending","initial":true}],"roles":[{"name":"observer","type_id":"type:Viewing"}]}}}`
	for _, tc := range []struct {
		name, raw string
		check     func([]byte) error
		wantOK    bool
	}{
		{"guard_name_is_not_a_witness", noWitness, checkOverlapWitness, false},
		{"counterexample_control", strings.Replace(noWitness, `"message":`, `"counterexample":"100","message":`, 1), checkOverlapWitness, true},
		{"wrong_counterexample", strings.Replace(noWitness, `"message":`, `"counterexample":"1000","message":`, 1), checkOverlapWitness, false},
		{"status_only_diff", `{"status":"ok"}`, checkProcessPublishPublicRoleDelta, false},
		{"public_role_delta_control", `{"changed_roles":[{"name":"observer","new_type_id":"type:Viewing"}]}`, checkProcessPublishPublicRoleDelta, true},
		{"diagnostic_and_graph_control", preview, checkRedactedPreviewFixture, true},
		{"diagnostics_free_preview", strings.Replace(preview, `[{"code":"GUARD_CONFLICT","severity":"error","position":{"line":9,"col":1}}]`, `[]`, 1), checkRedactedPreviewFixture, false},
		{"preview_omits_verdict", strings.Replace(preview, `"publishable":false,`, "", 1), checkRedactedPreviewFixture, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.check([]byte(tc.raw)); (err == nil) != tc.wantOK {
				t.Fatalf("valid=%v, check returned %v; body=%s", tc.wantOK, err, tc.raw)
			}
		})
	}
}

func checkOverlapWitness(raw []byte) error {
	return checkProcessPublishDiagnostic(raw, "GUARD_CONFLICT", 7, 3, "100")
}

func checkRedactedPreviewFixture(raw []byte) error {
	return checkProcessPublishValidationView(raw, 9)
}

func testProcessPublishRoleKind(t *testing.T) {
	f := newProcessPublishFixture(t)
	const valid = "person:stage060-lease"
	const invalid = "person:stage060-ordinary"
	const object = "event:stage060-role-target"
	processPublishRegister(t, f, valid, leasingSpace, domain.ObjectKindProcessInstance, domain.VisibilityPublic)
	processPublishRegister(t, f, invalid, leasingSpace, domain.ObjectKindEntity, domain.VisibilityPublic)
	processPublishRegister(t, f, object, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	terms := []domain.TermDef{
		spaceTerm("role", domain.TermPredicate, []domain.RoleDef{{Name: "subject", EntityKind: "person"}, {Name: "name", EntityKind: "string"}, {Name: "object", EntityKind: "event"}}, false),
		spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "instance", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false),
	}
	m := v2FactMutation(leasingSpace, "obs-stage060-role", "claim-stage060-role-type", "instance_of", domain.PolarityPositive, adminPrincipal, v2Arg{ID: object, Kind: "event", Surface: "Role target"}, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing type"})
	m.Terms = terms
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Seed a typed role target", m, http.StatusOK)
	seedLeasingGuard(t, f)
	f.publish(t, leasingDef, 0, leasingMarkdown+"\n[[role:viewer->type:Viewing|Viewer]]")
	const claim = `[[claim:role(self, "viewer", event:stage060-role-target)]]`
	f.publish(t, valid, 0, leasingBinding+"\n"+claim)
	hasRole := func(subject string) bool {
		ledger := f.ledger(t, leasingSpace)
		for id, c := range ledger.Claims {
			if c.Predicate == "role" && slices.Equal(c.ArgMentionIDs, []string{subject, "viewer", object}) && domain.IsClaimActive(ledger, id, 0) {
				return true
			}
		}
		return false
	}
	if !hasRole(valid) || hasRole(invalid) {
		t.Fatal("positive role/3 fixture must write exactly the process subject")
	}
	f.publish(t, invalid, 0, "# Ordinary entity")
	status, raw := f.do(t, http.MethodPut, wikiAPI+invalid, adminHeaders(), server.WikiPutReq{BaseVersion: 1, ContentMarkdown: leasingBinding + "\n" + claim})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if hasRole(invalid) || !hasRole(valid) {
		t.Fatalf("rejected role write changed ledger state: %s", raw)
	}
}

func testProcessPublishMalformed(t *testing.T) {
	f := newProcessPublishFixture(t)
	f.publish(t, leasingDef, 0, "# Route fixture\n[[process_meta:process_def:leasing|Leasing]]\n[[state:pending*initial|Pending]]")
	f.publish(t, leasingInstance, 0, leasingBinding)
	for _, row := range []struct {
		name, path string
		bodies     []string
	}{
		{"validate", processPublishValidatePath(leasingDef), []string{`{`, `[]`, `{"content_markdown": 12}`, `{"content_markdown":"# 日本語"} {}`}},
		{"diff_upgrade", processPublishDiffPath(leasingInstance), []string{`{`, `[]`, `{"target_def_version": 1.0}`, `{"target_def_version":2,"effective_at":"not-a-timestamp","known_at":"2026-12-25T14:45:00Z"}`, `{"known_at": []}`}},
	} {
		for i, body := range row.bodies {
			t.Run(fmt.Sprintf("%s/%d", row.name, i), func(t *testing.T) {
				status, raw := processPublishRaw(t, f, http.MethodPost, row.path, adminHeaders(), body)
				env := v2DecodeError(t, raw)
				if status != http.StatusBadRequest || env.Code == "" || env.Message == "" {
					t.Fatalf("malformed request %q status=%d body=%s", body, status, raw)
				}
			})
		}
	}
}

func testProcessPublishRedaction(t *testing.T) {
	f := newProcessPublishFixture(t)
	const hiddenType = "type:stage060-confidential-inspection"
	const hiddenGuard = "stage060_confidential_guard"
	const hiddenInput = "stage060_confidential_evidence"
	processPublishRegister(t, f, hiddenType, "/vault", domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, hiddenType, 0, "[[type_meta:"+hiddenType+"|Confidential type]]")
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{"space_path": "/vault", "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC"}, http.StatusOK)
	v2SetImports(t, f.testAPI, adminHeaders(), leasingSpace, append(v2RootImports(), map[string]any{"space_path": "/vault", "mode": "ONTOLOGY_AND_RULES"}), http.StatusOK)
	role := []domain.RoleDef{{Name: "event", EntityKind: "event"}}
	terms := []domain.TermDef{spaceTerm(hiddenGuard, domain.TermPredicate, role, true), spaceTerm(hiddenInput, domain.TermPredicate, role, true), spaceTerm("confirmed_hidden", domain.TermPredicate, role, true)}
	for i := range terms {
		terms[i].OriginSpace = "/vault"
	}
	applyProcessPublishRules(t, f, "/vault", terms, processPublishRule(hiddenGuard, hiddenGuard+"(E) :- "+hiddenInput+"(E).", "/vault", 1, domain.VisibilityPublic))
	v1 := strings.Replace(leasingMarkdown, "#guard:"+leasingGuard, "", 1) + "\n[[role:viewer->type:Viewing|Viewer]]"
	def := f.publish(t, leasingDef, 0, v1)
	instance := f.publish(t, leasingInstance, 0, leasingBinding)
	applyProcessPublishRules(t, f, "/vault", nil, processPublishRule(hiddenGuard, hiddenGuard+"(E) :- "+hiddenInput+"(E), confirmed_hidden(E).", "/vault", 2, domain.VisibilityPublic))
	v2 := strings.NewReplacer("viewer->type:Viewing", "viewer->"+hiddenType, "@on:type:Viewing", "@on:type:Viewing#guard:"+hiddenGuard).Replace(v1) + "\n[[role:observer->type:Viewing|Observer]]"
	def = f.publish(t, leasingDef, def.Version, v2)
	v2Call(t, f.testAPI, http.MethodGet, wikiAPI+hiddenType, adminHeaders(), nil, http.StatusOK)
	v2Call(t, f.testAPI, http.MethodGet, wikiAPI+hiddenType, wikiEditor, nil, http.StatusNotFound)
	for _, id := range []string{leasingDef, leasingInstance} {
		v2Call(t, f.testAPI, http.MethodGet, wikiAPI+id, wikiEditor, nil, http.StatusOK)
	}
	before := f.ledger(t, leasingSpace)
	manifest, manifestErr := processPublishManifest(t, f, 0)
	draft := strings.Replace(v2, "@on:type:Viewing", "@on:"+hiddenType, 1) + "\n[[state:declined*terminal|Declined]]\n[[transition:decline(pending->declined)@on:" + hiddenType + "#guard:" + hiddenGuard + "|Decline]]"
	conflictLine := strings.Count(draft, "\n") + 1
	control := collab.AnalyzeWikiMarkdown(draft, collab.PokaYokeOptions{})
	if control.Publishable || !slices.ContainsFunc(control.Diagnostics, func(d collab.PokaYokeDiagnostic) bool {
		return d.Code == "GUARD_CONFLICT" && d.Severity == "error" && d.Position.Line == conflictLine && d.Position.Col == 1
	}) {
		t.Fatalf("invalid competing-guard fixture: %+v", control)
	}
	draftJSON, err := json.Marshal(map[string]any{"content_markdown": draft})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ name, path, body string }{
		{"validate", processPublishValidatePath(leasingDef), string(draftJSON)},
		{"diff_upgrade", processPublishDiffPath(leasingInstance), leasingCutJSON},
	} {
		t.Run(r.name, func(t *testing.T) {
			fullStatus, full := processPublishRaw(t, f, http.MethodPost, r.path, adminHeaders(), r.body)
			limitedStatus, limited := processPublishRaw(t, f, http.MethodPost, r.path, wikiEditor, r.body)
			againStatus, again := processPublishRaw(t, f, http.MethodPost, r.path, adminHeaders(), r.body)
			if fullStatus != againStatus || !bytes.Equal(full, again) {
				t.Fatalf("switching principal changed full view: first=%d %s last=%d %s", fullStatus, full, againStatus, again)
			}
			assertProcessPublishReadOnly(t, f, []collab.WikiDocument{def, instance}, before, manifest, manifestErr)
			if r.name == "validate" {
				assertAPIError(t, fullStatus, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, full)
				assertAPIError(t, limitedStatus, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, limited)
			} else if fullStatus != http.StatusOK || limitedStatus != http.StatusOK {
				t.Fatalf("diff-upgrade full=%d %s limited=%d %s", fullStatus, full, limitedStatus, limited)
			}
			for _, canary := range []string{hiddenGuard, hiddenType} {
				if !bytes.Contains(full, []byte(canary)) {
					t.Fatalf("full %s lacks control canary %q: %s", r.name, canary, full)
				}
			}
			view := stage6Decode[map[string]any](t, limited)
			if len(view) == 0 {
				t.Fatalf("restricted request returned empty view: %s", limited)
			}
			decoded, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			stage6NoLeak(t, decoded, hiddenGuard, hiddenType, strings.TrimPrefix(hiddenType, "type:"), hiddenInput, "/vault")
			for _, raw := range [][]byte{full, limited} {
				var err error
				if r.name == "validate" {
					err = checkProcessPublishValidationView(raw, conflictLine)
				} else {
					err = checkProcessPublishPublicRoleDelta(raw)
				}
				if err != nil {
					t.Fatalf("%v; body=%s", err, raw)
				}
			}
		})
	}
}

func assertProcessPublishReadOnly(t *testing.T, f *wikiFixture, documents []collab.WikiDocument, before domain.SpaceLedger, manifest *catalog.GetManifestResp, manifestErr error) {
	t.Helper()
	for _, d := range documents {
		after, err := f.store.GetWikiDocument(t.Context(), d.EntityID, 0)
		if err != nil || !reflect.DeepEqual(d, after) {
			t.Fatalf("read-only call mutated %s: %+v %v", d.EntityID, after, err)
		}
	}
	latest, latestErr := processPublishManifest(t, f, 0)
	var wantManifestErr error
	if manifestErr != nil {
		if !errors.Is(manifestErr, catalogdomain.ErrManifestNotFound) {
			t.Fatalf("invalid manifest pre-state: %v", manifestErr)
		}
		wantManifestErr = catalogdomain.ErrManifestNotFound
	}
	if !errors.Is(latestErr, wantManifestErr) {
		t.Fatalf("manifest lookup changed from %v to %v", manifestErr, latestErr)
	}
	if !reflect.DeepEqual(manifest, latest) || !reflect.DeepEqual(before, f.ledger(t, leasingSpace)) {
		t.Fatalf("read-only call mutated catalog or ledger: manifest before=%+v after=%+v errors=%v/%v", manifest, latest, manifestErr, latestErr)
	}
}

func checkProcessPublishValidationView(raw []byte, conflictLine int) error {
	var envelope v2ErrorEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if envelope.Code != server.ErrCodeInvalidWikiSyntax {
		return fmt.Errorf("wrong validation error code %q", envelope.Code)
	}
	var view processPublishValidationDetails
	if err := json.Unmarshal(envelope.Details, &view); err != nil {
		return err
	}
	if view.Publishable == nil || *view.Publishable {
		return errors.New("preview must explicitly report publishable=false")
	}
	if !slices.ContainsFunc(view.Diagnostics, func(d collab.PokaYokeDiagnostic) bool {
		return d.Code == "GUARD_CONFLICT" && d.Severity == "error" && d.Position.Line == conflictLine && d.Position.Col == 1
	}) {
		return errors.New("preview lost the blocking guard conflict or its source position")
	}
	if view.StateMachine.ProcessDefID != leasingDef || !slices.Contains(view.StateMachine.Nodes, collab.StateMachineNode{ID: "pending", Initial: true}) ||
		!slices.Contains(view.StateMachine.Roles, collab.StateMachineRole{Name: "observer", TypeID: leasingType}) {
		return errors.New("preview lost public process, state or role context")
	}
	return nil
}

func checkProcessPublishPublicRoleDelta(raw []byte) error {
	var view processPublishDiffView
	if err := json.Unmarshal(raw, &view); err != nil {
		return err
	}
	var public []processPublishRoleChange
	for _, role := range view.ChangedRoles {
		if role.Name == "observer" {
			public = append(public, role)
		}
	}
	if !slices.Equal(public, []processPublishRoleChange{{Name: "observer", NewTypeID: leasingType}}) {
		return fmt.Errorf("diff lost or changed public observer role delta: %+v", public)
	}
	return nil
}

func TestProcessPublishAPIRegressions(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"publish_saga_retry", testProcessPublishSagaRetry},
		{"dangling_bind", testProcessPublishDanglingBind},
		{"role_batch_cardinality", testProcessPublishRoleCardinality},
		{"missing_type_pin", testProcessPublishMissingTypePin},
		{"provider_collision", testProcessPublishProviderCollision},
		{"declared_initial_state", testProcessPublishDeclaredInitialState},
		{"replay_final_state", testProcessPublishReplayFinalState},
		{"match_roles_roundtrip", testProcessPublishMatchRolesRoundtrip},
		{"event_role_definition_type", testProcessPublishEventRoleType},
		{"live_type_membership_title_digest", testProcessPublishLiveTypeMembership},
		{"publish_error_redaction", testProcessPublishErrorRedaction},
		{"replay_visibility_provenance", testProcessPublishReplayVisibility},
		{"transition_diff_without_events", testProcessPublishTransitionDiff},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func testProcessPublishTransitionDiff(t *testing.T) {
	f := newProcessPublishFixture(t)
	md := strings.Replace(leasingMarkdown, "#guard:"+leasingGuard, "", 1)
	f.publish(t, leasingDef, 0, md)
	f.publish(t, leasingInstance, 0, leasingBinding)
	f.publish(t, leasingDef, 1, strings.Replace(md, "transition:view(", "transition:inspect(", 1))
	status, raw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), leasingCutJSON)
	if status != http.StatusOK {
		t.Fatalf("HTTP %d: %s", status, raw)
	}
	got := stage6Decode[processPublishDiffView](t, raw)
	if len(got.ChangedTransitions) != 2 {
		t.Fatalf("want removed view and added inspect transition diffs: %s", raw)
	}
	removed, added := false, false
	for _, change := range got.ChangedTransitions {
		switch change.Change {
		case "removed":
			removed = change.OldID == "view"
		case "added":
			added = change.ID == "inspect"
		}
	}
	if !removed || !added {
		t.Fatalf("transition diff must represent old view and new inspect: %s", raw)
	}
	for name, side := range map[string]*processPublishReplaySide{"pinned": got.Replay.Pinned, "target": got.Replay.Target} {
		if side == nil || len(side.Projections) != 0 || side.State != "pending" {
			t.Fatalf("%s replay must remain empty at a cut without events: %s", name, raw)
		}
	}
}

func processPublishStateIDs(manifest domain.SemanticManifest) []string {
	ids := make([]string, 0)
	for _, definition := range manifest.ExecutableDefinitions {
		if strings.HasPrefix(definition.DefinitionID, "state:") {
			ids = append(ids, definition.DefinitionID)
		}
	}
	return ids
}

func processPublishRoleClaimID(t *testing.T, f *wikiFixture, subject, role, object string) string {
	t.Helper()
	ledger := f.ledger(t, leasingSpace)
	for id, claim := range ledger.Claims {
		if claim.Predicate == "role" && slices.Equal(claim.ArgMentionIDs, []string{subject, role, object}) &&
			domain.IsClaimActive(ledger, id, 0) {
			return id
		}
	}
	t.Fatalf("active role claim not found: subject=%s role=%s object=%s", subject, role, object)
	return ""
}

func processPublishRoleClaimCount(t *testing.T, f *wikiFixture, subject, role string) int {
	t.Helper()
	ledger := f.ledger(t, leasingSpace)
	count := 0
	for id, claim := range ledger.Claims {
		if claim.Predicate == "role" && len(claim.ArgMentionIDs) == 3 &&
			claim.ArgMentionIDs[0] == subject && claim.ArgMentionIDs[1] == role &&
			domain.IsClaimActive(ledger, id, 0) {
			count++
		}
	}
	return count
}

func processPublishReplayBaseTerms() []domain.TermDef {
	return []domain.TermDef{
		spaceTerm("part_of", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instance", EntityKind: "process"}}, false),
		spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false),
		spaceTerm("effective_at", domain.TermPredicate, []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "instant", EntityKind: "string"}}, false),
	}
}

func processPublishRoleTerm(subjectKind, objectKind string) domain.TermDef {
	return spaceTerm("role", domain.TermPredicate, []domain.RoleDef{
		{Name: "subject", EntityKind: subjectKind},
		{Name: "name", EntityKind: "string"},
		{Name: "object", EntityKind: objectKind},
	}, false)
}

func appendProcessPublishReplayEvent(
	m *domain.WriteMutation,
	spacePath, obsID, eventID, instanceID, typeID, effectiveAt string,
	extraMentions []domain.ScopedMention,
	extraClaims []domain.Claim,
) {
	m.Observations = append(m.Observations, spaceTestObservation(obsID, spacePath, "event "+eventID, adminPrincipal))
	mentions := []domain.ScopedMention{
		spaceTestMention(eventID, obsID, "event", eventID),
		spaceTestMention(instanceID, obsID, "process", "Instance"),
		spaceTestMention(typeID, obsID, "type", "Viewing"),
	}
	mentions = append(mentions, extraMentions...)
	seen := make(map[string]bool, len(m.Mentions))
	for _, mention := range m.Mentions {
		seen[mention.ID] = true
	}
	for _, mention := range mentions {
		if seen[mention.ID] {
			continue
		}
		seen[mention.ID] = true
		m.Mentions = append(m.Mentions, mention)
	}
	add := func(id, predicate string, args []string, scalar ...int) {
		claim := spaceTestClaim(id, obsID, predicate, args, domain.PolarityPositive, adminPrincipal)
		claim.ScalarArgIndexes = scalar
		m.Claims = append(m.Claims, claim)
	}
	add(obsID+"-part", "part_of", []string{eventID, instanceID})
	add(obsID+"-kind", "instance_of", []string{eventID, typeID})
	add(obsID+"-at", "effective_at", []string{eventID, effectiveAt}, 1)
	for _, claim := range extraClaims {
		claim.ObsID = obsID
		m.Claims = append(m.Claims, claim)
	}
}

func testProcessPublishSagaRetry(t *testing.T) {
	f := newProcessPublishFixture(t)
	srv, err := server.NewServer(f.cluster.Invoker(), server.Options{CollabStore: f.store})
	if err != nil {
		t.Fatal(err)
	}
	f.handler = srv.Handler()
	f.store.failPut.Store(true)
	failed := `[[process_meta:process_def:leasing|Lease]]
[[state:orphan*initial|Orphan]]`
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingDef, adminHeaders(), server.WikiPutReq{ContentMarkdown: failed})
	if status != http.StatusInternalServerError {
		t.Fatalf("expected simulated store failure, got %d %s", status, raw)
	}
	if got, err := processPublishManifest(t, f, 1); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("failed publication left manifest: %v (present=%v)", err, got != nil)
	}
	committed := `[[process_meta:process_def:leasing|Committed lease]]
[[state:committed*initial|Committed]]`
	doc := f.publish(t, leasingDef, 0, committed)
	if doc.Version != 1 {
		t.Fatalf("retry did not commit at v1: %+v", doc)
	}
	stored, err := processPublishManifest(t, f, 1)
	if err != nil || stored == nil {
		t.Fatalf("retry manifest missing: %v", err)
	}
	states := processPublishStateIDs(stored.Manifest)
	if !slices.Contains(states, "state:committed") || slices.Contains(states, "state:orphan") {
		t.Fatalf("v1 exposed wrong semantics after failed publish: %v", states)
	}
}

func testProcessPublishDanglingBind(t *testing.T) {
	f := newProcessPublishFixture(t)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]`)
	instance := f.publish(t, leasingInstance, 0, leasingBinding)
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingInstance, adminHeaders(), server.WikiPutReq{
		BaseVersion:     instance.Version,
		ContentMarkdown: `[[process_bind:process_def:leasing@2|Lease v2]]`,
	})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if !strings.Contains(string(raw), "UNKNOWN_PROCESS_MANIFEST") {
		t.Fatalf("dangling binding lacked diagnostic: %s", raw)
	}
	current, err := f.store.GetWikiDocument(t.Context(), leasingInstance, 0)
	if err != nil || current.ContentMarkdown != leasingBinding {
		t.Fatalf("rejected binding changed instance: %+v error=%v", current, err)
	}
	status, raw = f.do(t, http.MethodPut, wikiAPI+leasingInstance, adminHeaders(), server.WikiPutReq{
		BaseVersion:     instance.Version,
		ContentMarkdown: leasingBinding + "\n[[process_bind:process_def:leasing@1|Duplicate]]",
	})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if !strings.Contains(string(raw), "AMBIGUOUS_PROCESS_BIND") {
		t.Fatalf("ambiguous binding lacked diagnostic: %s", raw)
	}
	f.publish(t, leasingDef, 1, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[state:viewed*terminal|Viewed]]
[[transition:view(pending->viewed)@on:type:Viewing|View]]`)
	upgraded := f.publish(t, leasingInstance, 1, `[[process_bind:process_def:leasing@2|Lease v2]]`)
	if !strings.Contains(upgraded.ContentMarkdown, "@2") {
		t.Fatalf("valid upgrade did not persist: %+v", upgraded)
	}
	status, raw = processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), leasingCutJSON)
	if status != http.StatusOK {
		t.Fatalf("published upgrade did not resolve: %d %s", status, raw)
	}
}

func testProcessPublishRoleCardinality(t *testing.T) {
	f := newProcessPublishFixture(t)
	const first, second, obs = "event:stage060-role-first", "event:stage060-role-second", "obs-stage060-two-roles"
	for _, id := range []string{first, second} {
		processPublishRegister(t, f, id, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	}
	m := v2FactMutation(leasingSpace, obs, "claim-stage060-role-first", "instance_of", domain.PolarityPositive, adminPrincipal,
		v2Arg{ID: first, Kind: "event", Surface: "First"}, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing"})
	m.Terms = []domain.TermDef{
		processPublishRoleTerm("process", "event"),
		spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "instance", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false),
	}
	m.Mentions = append(m.Mentions, spaceTestMention(second, obs, "event", "Second"))
	m.Claims = append(m.Claims, spaceTestClaim("claim-stage060-role-second", obs, "instance_of", []string{second, leasingType}, domain.PolarityPositive, adminPrincipal))
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Seed role targets", m, http.StatusOK)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[role:viewer->type:Viewing|Viewer]]`)
	firstClaim := `[[claim:role(self, "viewer", event:stage060-role-first)]]`
	secondClaim := `[[claim:role(self, "viewer", event:stage060-role-second)]]`
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingInstance, adminHeaders(), server.WikiPutReq{
		ContentMarkdown: leasingBinding + "\n" + firstClaim + "\n" + secondClaim,
	})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if !strings.Contains(string(raw), "ROLE_CARDINALITY") {
		t.Fatalf("batch role violation lacked ROLE_CARDINALITY: %s", raw)
	}
	if _, err := f.store.GetWikiDocument(t.Context(), leasingInstance, 0); !errors.Is(err, collab.ErrNotFound) {
		t.Fatalf("rejected role batch wrote a Wiki document: %v", err)
	}
	if count := processPublishRoleClaimCount(t, f, leasingInstance, "viewer"); count != 0 {
		t.Fatalf("rejected role batch wrote %d ledger claims", count)
	}
	doc := f.publish(t, leasingInstance, 0, leasingBinding+"\n"+firstClaim)
	oldClaimID := processPublishRoleClaimID(t, f, leasingInstance, "viewer", first)
	status, raw = f.do(t, http.MethodPut, wikiAPI+leasingInstance, adminHeaders(), server.WikiPutReq{
		BaseVersion:     doc.Version,
		ContentMarkdown: leasingBinding + "\n" + secondClaim,
		RetractLinks: []collab.RetractLinkSpec{{
			Kind: collab.RetractClaim, ClaimID: oldClaimID, Reason: "replace viewer",
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("role replacement with explicit retraction failed: %d %s", status, raw)
	}
	if count := processPublishRoleClaimCount(t, f, leasingInstance, "viewer"); count != 1 {
		t.Fatalf("replacement left %d active viewer bindings", count)
	}
	processPublishRoleClaimID(t, f, leasingInstance, "viewer", second)
}

func testProcessPublishMissingTypePin(t *testing.T) {
	f := newProcessPublishFixture(t)
	const missing = "type:UnregisteredViewing"
	markdown := `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[role:viewer->` + missing + `|Viewer]]`
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingDef, adminHeaders(), server.WikiPutReq{ContentMarkdown: markdown})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if !strings.Contains(string(raw), "UNKNOWN_TYPE") {
		t.Fatalf("unregistered type lacked UNKNOWN_TYPE diagnostic: %s", raw)
	}
	if got, err := processPublishManifest(t, f, 1); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("missing type left manifest: %v (present=%v)", err, got != nil)
	}
	processPublishRegister(t, f, missing, leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, missing, 0, "[[type_meta:"+missing+"|Unregistered]]")
	f.publish(t, leasingDef, 0, markdown)
	stored, err := processPublishManifest(t, f, 1)
	if err != nil || stored == nil || stored.Manifest.TypeVersions[missing] != 1 {
		t.Fatalf("registered type pin missing: %+v error=%v", stored, err)
	}
}

func testProcessPublishProviderCollision(t *testing.T) {
	f := newProcessPublishFixture(t)
	createTestSpaces(t, f.testAPI, adminHeaders(), "/one", "/two")
	for _, path := range []string{"/one", "/two"} {
		v2SetImports(t, f.testAPI, adminHeaders(), path, v2RootImports(), http.StatusOK)
		v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{
			"space_path": path, "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
		}, http.StatusOK)
	}
	roles := []domain.RoleDef{{Name: "event", EntityKind: "event"}}
	oneTerms := []domain.TermDef{spaceTerm("first_fact", domain.TermPredicate, roles, false), spaceTerm("first_guard", domain.TermPredicate, roles, false)}
	twoTerms := []domain.TermDef{spaceTerm("second_fact", domain.TermPredicate, roles, false), spaceTerm("second_guard", domain.TermPredicate, roles, false)}
	for i := range oneTerms {
		oneTerms[i].OriginSpace, oneTerms[i].Visibility = "/one", domain.VisibilityPublic
		twoTerms[i].OriginSpace, twoTerms[i].Visibility = "/two", domain.VisibilityPublic
	}
	applyProcessPublishRules(t, f, "/one", oneTerms, processPublishRule("shared", "first_guard(E) :- first_fact(E).", "/one", 1, domain.VisibilityPublic))
	applyProcessPublishRules(t, f, "/two", twoTerms, processPublishRule("shared", "second_guard(E) :- second_fact(E).", "/two", 2, domain.VisibilityPublic))
	imports := append(v2RootImports(),
		map[string]any{"space_path": "/one", "mode": "ONTOLOGY_AND_RULES"},
		map[string]any{"space_path": "/two", "mode": "ONTOLOGY_AND_RULES"},
	)
	v2SetImports(t, f.testAPI, adminHeaders(), leasingSpace, imports, http.StatusOK)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[state:middle|Middle]]
[[state:done*terminal|Done]]
[[transition:first(pending->middle)@on:type:Viewing#guard:first_guard|First]]
[[transition:second(middle->done)@on:type:Viewing#guard:second_guard|Second]]`)
	stored, err := processPublishManifest(t, f, 1)
	if err != nil || stored == nil {
		t.Fatalf("collision manifest missing: %v", err)
	}
	found := map[string]bool{}
	for _, definition := range stored.Manifest.ExecutableDefinitions {
		if definition.Kind != "guard" || definition.Rule == nil {
			continue
		}
		switch definition.Rule.HeadPredicate {
		case "first_guard":
			found["first"] = definition.Version == 1 && definition.Rule.MangleClause == "first_guard(E) :- first_fact(E)." &&
				stored.Manifest.RuleVersions[definition.DefinitionID] == 1
		case "second_guard":
			found["second"] = definition.Version == 2 && definition.Rule.MangleClause == "second_guard(E) :- second_fact(E)." &&
				stored.Manifest.RuleVersions[definition.DefinitionID] == 2
		}
	}
	if !found["first"] || !found["second"] || len(stored.Manifest.RuleVersions) < 2 {
		t.Fatalf("colliding provider rules did not freeze independently: found=%v versions=%v", found, stored.Manifest.RuleVersions)
	}
}

func testProcessPublishDeclaredInitialState(t *testing.T) {
	f := newProcessPublishFixture(t)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:review|Review]]
[[state:pending*initial|Pending]]
[[transition:a_back(review->pending)@on:type:Viewing|Back]]
[[transition:z_out(pending->review)@on:type:Viewing|Out]]`)
	f.publish(t, leasingInstance, 0, leasingBinding)
	body := strings.Replace(leasingCutJSON, `version":2`, `version":1`, 1)
	status, raw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), body)
	if status != http.StatusOK {
		t.Fatalf("HTTP %d: %s", status, raw)
	}
	got := stage6Decode[processPublishDiffView](t, raw)
	for name, side := range map[string]*processPublishReplaySide{"pinned": got.Replay.Pinned, "target": got.Replay.Target} {
		if side == nil || side.State != "pending" || len(side.Projections) != 0 {
			t.Fatalf("%s replay did not start at declared pending: %s", name, raw)
		}
	}
}

func testProcessPublishReplayFinalState(t *testing.T) {
	f := newProcessPublishFixture(t)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[state:review|Review]]
[[state:done*terminal|Done]]
[[transition:z_review(pending->review)@on:type:Viewing|Review]]
[[transition:a_finish(review->done)@on:type:Viewing|Finish]]`)
	f.publish(t, leasingInstance, 0, leasingBinding)
	const secondEvent, secondObs = "event:stage060-second-viewing", "obs-stage060-second-viewing"
	processPublishRegister(t, f, leasingEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	processPublishRegister(t, f, secondEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&m, leasingSpace, "obs-stage060-first-viewing", leasingEvent, leasingInstance, leasingType, "2026-12-25T14:35:00Z", nil, nil)
	appendProcessPublishReplayEvent(&m, leasingSpace, secondObs, secondEvent, leasingInstance, leasingType, "2026-12-25T14:37:00Z", nil, nil)
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Record two sequential viewings", m, http.StatusOK)
	body := strings.Replace(leasingCutJSON, `version":2`, `version":1`, 1)
	status, raw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), body)
	if status != http.StatusOK {
		t.Fatalf("HTTP %d: %s", status, raw)
	}
	got := stage6Decode[processPublishDiffView](t, raw)
	for name, side := range map[string]*processPublishReplaySide{"pinned": got.Replay.Pinned, "target": got.Replay.Target} {
		if side == nil || len(side.Projections) != 2 || side.State != "done" {
			t.Fatalf("%s replay did not finish in chronological order: %s", name, raw)
		}
	}
}

func testProcessPublishMatchRolesRoundtrip(t *testing.T) {
	f := newProcessPublishFixture(t)
	const personType, propertyType = "type:Person", "type:Property"
	const buyer, property = "entity:stage060-buyer", "entity:stage060-property"
	const partialEvent, fullEvent = "event:stage060-partial-match", "event:stage060-full-match"
	for _, typeID := range []string{personType, propertyType} {
		processPublishRegister(t, f, typeID, leasingSpace, domain.ObjectKindType, domain.VisibilityPublic)
		f.publish(t, typeID, 0, "[[type_meta:"+typeID+"|"+strings.TrimPrefix(typeID, "type:")+"]]")
	}
	for _, id := range []string{buyer, property} {
		processPublishRegister(t, f, id, leasingSpace, domain.ObjectKindEntity, domain.VisibilityPublic)
	}
	for _, id := range []string{partialEvent, fullEvent} {
		processPublishRegister(t, f, id, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	}
	m := domain.WriteMutation{Terms: append(processPublishReplayBaseTerms(), processPublishRoleTerm("string", "person"))}
	const partialObs, fullObs = "obs-stage060-partial-match", "obs-stage060-full-match"
	appendProcessPublishReplayEvent(&m, leasingSpace, partialObs, partialEvent, leasingInstance, leasingType, "2026-12-25T14:35:00Z",
		[]domain.ScopedMention{spaceTestMention(buyer, partialObs, "person", "Buyer")},
		[]domain.Claim{spaceTestClaim("claim-stage060-partial-buyer", partialObs, "role", []string{partialEvent, "buyer", buyer}, domain.PolarityPositive, adminPrincipal)},
	)
	appendProcessPublishReplayEvent(&m, leasingSpace, fullObs, fullEvent, leasingInstance, leasingType, "2026-12-25T14:37:00Z",
		[]domain.ScopedMention{
			spaceTestMention(buyer, fullObs, "person", "Buyer"),
			spaceTestMention(property, fullObs, "person", "Property"),
		},
		[]domain.Claim{
			spaceTestClaim("claim-stage060-full-buyer", fullObs, "role", []string{fullEvent, "buyer", buyer}, domain.PolarityPositive, adminPrincipal),
			spaceTestClaim("claim-stage060-full-property", fullObs, "role", []string{fullEvent, "property", property}, domain.PolarityPositive, adminPrincipal),
		},
	)
	m.Claims = append(m.Claims,
		spaceTestClaim("claim-stage060-instance-buyer", partialObs, "role", []string{leasingInstance, "buyer", buyer}, domain.PolarityPositive, adminPrincipal),
		spaceTestClaim("claim-stage060-instance-property", partialObs, "role", []string{leasingInstance, "property", property}, domain.PolarityPositive, adminPrincipal),
	)
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Seed multi-role match events", m, http.StatusOK)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[state:viewed*terminal|Viewed]]
[[role:buyer->type:Person|Buyer]]
[[role:property->type:Property|Property]]
[[transition:view(pending->viewed)@on:type:Viewing#match:buyer,property|View]]`)
	f.publish(t, leasingInstance, 0, leasingBinding)
	stored, err := processPublishManifest(t, f, 1)
	if err != nil || stored == nil {
		t.Fatalf("match-role manifest missing: %v", err)
	}
	foundClause := ""
	for _, definition := range stored.Manifest.ExecutableDefinitions {
		if definition.DefinitionID == "transition:view" {
			foundClause = definition.Clause
		}
	}
	if !strings.Contains(foundClause, `"buyer,property"`) {
		t.Fatalf("frozen transition lost multi-role matcher: %q", foundClause)
	}
	earlyCut := strings.NewReplacer(`version":2`, `version":1`, "14:40:00Z", "14:36:00Z").Replace(leasingCutJSON)
	status, raw := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), earlyCut)
	if status != http.StatusOK {
		t.Fatalf("partial match cut HTTP %d: %s", status, raw)
	}
	early := stage6Decode[processPublishDiffView](t, raw)
	if early.Replay.Pinned == nil || early.Replay.Pinned.State != "pending" || len(early.Replay.Pinned.Projections) != 0 {
		t.Fatalf("event matching only buyer advanced replay: %s", raw)
	}
	fullCut := strings.Replace(leasingCutJSON, `version":2`, `version":1`, 1)
	status, raw = processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), fullCut)
	if status != http.StatusOK {
		t.Fatalf("full match cut HTTP %d: %s", status, raw)
	}
	full := stage6Decode[processPublishDiffView](t, raw)
	if full.Replay.Pinned == nil || full.Replay.Pinned.State != "viewed" || len(full.Replay.Pinned.Projections) != 1 ||
		full.Replay.Pinned.Projections[0].EventID != fullEvent {
		t.Fatalf("event matching both roles did not advance replay: %s", raw)
	}
}

func testProcessPublishEventRoleType(t *testing.T) {
	f := newProcessPublishFixture(t)
	seedLeasingGuard(t, f)
	f.publish(t, leasingDef, 0, leasingMarkdown+"\n[[role:viewer->type:Viewing|Viewer]]")
	f.publish(t, leasingInstance, 0, leasingBinding)
	seedLeasingReplayEvidence(t, f)
	roleTerm := processPublishRoleTerm("event", "event")
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Declare event role predicate", domain.WriteMutation{Terms: []domain.TermDef{roleTerm}}, http.StatusOK)
	const target = "event:stage060-untyped-viewer"
	processPublishRegister(t, f, target, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	claim := `[[claim:role(self, "viewer", event:stage060-untyped-viewer)]]`
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingEvent, adminHeaders(), server.WikiPutReq{ContentMarkdown: claim})
	assertAPIError(t, status, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, raw)
	if !strings.Contains(string(raw), "ROLE_TARGET_TYPE") && !strings.Contains(string(raw), "UNKNOWN_TYPE") && !strings.Contains(string(raw), "ROLE") {
		t.Fatalf("event role rejection lacked type diagnostic: %s", raw)
	}
	m := v2FactMutation(leasingSpace, "obs-stage060-untyped-viewer", "claim-stage060-untyped-viewer-kind", "instance_of", domain.PolarityPositive, adminPrincipal,
		v2Arg{ID: target, Kind: "event", Surface: "Untyped viewer"}, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing"})
	ledger := f.ledger(t, leasingSpace)
	m.Mentions = slices.DeleteFunc(m.Mentions, func(mention domain.ScopedMention) bool {
		_, exists := ledger.Mentions[mention.ID]
		return exists
	})
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Classify event role target", m, http.StatusOK)
	status, raw = f.do(t, http.MethodPut, wikiAPI+leasingEvent, adminHeaders(), server.WikiPutReq{ContentMarkdown: claim})
	if status != http.StatusOK {
		t.Fatalf("typed event role target was rejected: %d %s", status, raw)
	}
}

func testProcessPublishLiveTypeMembership(t *testing.T) {
	f := newProcessPublishFixture(t)
	const markdown = `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[role:viewer->type:Viewing|Viewer]]`
	f.publish(t, leasingDef, 0, markdown)
	initial, err := processPublishManifest(t, f, 1)
	if err != nil || initial == nil {
		t.Fatalf("initial manifest missing: %v", err)
	}
	const target = "event:stage060-new-viewer"
	processPublishRegister(t, f, target, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	m := v2FactMutation(leasingSpace, "obs-stage060-new-viewer", "claim-stage060-new-viewer-type", "instance_of", domain.PolarityPositive, adminPrincipal,
		v2Arg{ID: target, Kind: "event", Surface: "New viewer"}, v2Arg{ID: leasingType, Kind: "type", Surface: "Viewing"})
	m.Terms = []domain.TermDef{processPublishRoleTerm("process", "event"), spaceTerm("instance_of", domain.TermPredicate, []domain.RoleDef{{Name: "instance", EntityKind: "event"}, {Name: "type", EntityKind: "type"}}, false)}
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Classify a newly registered viewer", m, http.StatusOK)
	status, raw := f.do(t, http.MethodPut, wikiAPI+leasingInstance, adminHeaders(), server.WikiPutReq{
		ContentMarkdown: leasingBinding + "\n" + `[[claim:role(self, "viewer", event:stage060-new-viewer)]]`,
	})
	if status != http.StatusOK {
		t.Fatalf("new membership for pinned type was rejected: %d %s", status, raw)
	}
	f.publish(t, leasingDef, 1, strings.Replace(markdown, "|Lease]]", "|Lease renamed]]", 1))
	latest, err := processPublishManifest(t, f, 0)
	if err != nil || latest == nil || latest.Manifest.Version != 1 || latest.Manifest.SemanticDigest != initial.Manifest.SemanticDigest {
		t.Fatalf("title edit or live membership changed frozen schema: latest=%+v error=%v", latest, err)
	}
}

func testProcessPublishErrorRedaction(t *testing.T) {
	f := newProcessPublishFixture(t)
	const hiddenType = "type:stage060-confidential-inspection"
	const hiddenGuard = "stage060_confidential_guard"
	const hiddenInput = "stage060_confidential_evidence"
	processPublishRegister(t, f, hiddenType, "/vault", domain.ObjectKindType, domain.VisibilityPublic)
	f.publish(t, hiddenType, 0, "[[type_meta:"+hiddenType+"|Confidential type]]")
	v2Call(t, f.testAPI, http.MethodPut, "/api/v1/spaces/visibility", adminHeaders(), map[string]any{
		"space_path": "/vault", "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
	}, http.StatusOK)
	v2SetImports(t, f.testAPI, adminHeaders(), leasingSpace, append(v2RootImports(), map[string]any{
		"space_path": "/vault", "mode": "ONTOLOGY_AND_RULES",
	}), http.StatusOK)
	role := []domain.RoleDef{{Name: "event", EntityKind: "event"}}
	terms := []domain.TermDef{
		spaceTerm(hiddenGuard, domain.TermPredicate, role, true),
		spaceTerm(hiddenInput, domain.TermPredicate, role, true),
		spaceTerm("confirmed_hidden", domain.TermPredicate, role, true),
	}
	for i := range terms {
		terms[i].OriginSpace = "/vault"
	}
	applyProcessPublishRules(t, f, "/vault", terms, processPublishRule(hiddenGuard, hiddenGuard+"(E) :- "+hiddenInput+"(E).", "/vault", 1, domain.VisibilityPublic))
	v1 := strings.Replace(leasingMarkdown, "#guard:"+leasingGuard, "", 1) + "\n[[role:viewer->type:Viewing|Viewer]]"
	doc := f.publish(t, leasingDef, 0, v1)
	applyProcessPublishRules(t, f, "/vault", nil, processPublishRule(hiddenGuard, hiddenGuard+"(E) :- "+hiddenInput+"(E), confirmed_hidden(E).", "/vault", 2, domain.VisibilityPublic))
	v2 := strings.NewReplacer("viewer->type:Viewing", "viewer->"+hiddenType, "@on:type:Viewing", "@on:type:Viewing#guard:"+hiddenGuard).Replace(v1) + "\n[[role:observer->type:Viewing|Observer]]"
	draft := strings.Replace(v2, "@on:type:Viewing", "@on:"+hiddenType, 1) + "\n[[state:declined*terminal|Declined]]\n[[transition:decline(pending->declined)@on:" + hiddenType + "#guard:" + hiddenGuard + "|Decline]]"
	reqBody, err := json.Marshal(server.WikiPutReq{BaseVersion: doc.Version, ContentMarkdown: draft})
	if err != nil {
		t.Fatal(err)
	}
	fullStatus, full := processPublishRaw(t, f, http.MethodPut, wikiAPI+leasingDef, adminHeaders(), string(reqBody))
	limitedStatus, limited := processPublishRaw(t, f, http.MethodPut, wikiAPI+leasingDef, wikiEditor, string(reqBody))
	assertAPIError(t, fullStatus, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, full)
	assertAPIError(t, limitedStatus, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, limited)
	for _, canary := range []string{hiddenGuard, hiddenType} {
		if !bytes.Contains(full, []byte(canary)) {
			t.Fatalf("authorized publish error lacks canary %q: %s", canary, full)
		}
	}
	for _, canary := range []string{hiddenGuard, hiddenType, hiddenInput, "/vault"} {
		if bytes.Contains(limited, []byte(canary)) {
			t.Fatalf("limited publish error leaked %q: %s", canary, limited)
		}
	}
	current, err := f.store.GetWikiDocument(t.Context(), leasingDef, 0)
	if err != nil || current.Version != 1 || current.ContentMarkdown != v1 {
		t.Fatalf("rejected publish changed definition: %+v error=%v", current, err)
	}
	if got, err := processPublishManifest(t, f, 2); !errors.Is(err, catalogdomain.ErrManifestNotFound) {
		t.Fatalf("rejected publish registered v2: %v (present=%v)", err, got != nil)
	}
}

func testProcessPublishReplayVisibility(t *testing.T) {
	f := newProcessPublishFixture(t)
	const secretEntity = "entity:stage060-secret-witness"
	processPublishRegister(t, f, secretEntity, "/vault", domain.ObjectKindEntity, domain.VisibilityPrivate)
	rolesEvent := []domain.RoleDef{{Name: "event", EntityKind: "event"}}
	rolesWitness := []domain.RoleDef{{Name: "event", EntityKind: "event"}, {Name: "witness", EntityKind: "person"}}
	terms := []domain.TermDef{
		spaceTerm("public_fact", domain.TermPredicate, rolesEvent, false),
		spaceTerm("secret_fact", domain.TermPredicate, rolesWitness, false),
		spaceTerm("confirmed_public_fact", domain.TermPredicate, rolesEvent, false),
		spaceTerm("confirmed_secret_fact", domain.TermPredicate, rolesWitness, false),
		spaceTerm("public_guard", domain.TermPredicate, rolesEvent, false),
		spaceTerm("secret_guard", domain.TermPredicate, rolesEvent, false),
	}
	for i := range terms {
		terms[i].OriginSpace, terms[i].Visibility = leasingSpace, domain.VisibilityPublic
	}
	applyProcessPublishRules(t, f, leasingSpace, terms,
		processPublishRule("public_guard", "public_guard(E) :- confirmed_public_fact(E).", leasingSpace, 1, domain.VisibilityPublic),
		processPublishRule("secret_guard", "secret_guard(E) :- confirmed_secret_fact(E, X).", leasingSpace, 2, domain.VisibilityPublic),
	)
	f.publish(t, leasingDef, 0, `[[process_meta:process_def:leasing|Lease]]
[[state:pending*initial|Pending]]
[[state:middle|Middle]]
[[state:secret*terminal|Secret]]
[[transition:public_move(pending->middle)@on:type:Viewing#guard:public_guard|Public]]
[[transition:secret_move(middle->secret)@on:type:Viewing#guard:secret_guard|Secret]]`)
	f.publish(t, leasingInstance, 0, leasingBinding)
	const publicEvent, secretEvent = "event:stage060-public-viewing", "event:stage060-secret-viewing"
	const publicObs, secretObs = "obs-stage060-public-viewing", "obs-stage060-secret-viewing"
	processPublishRegister(t, f, publicEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	processPublishRegister(t, f, secretEvent, leasingSpace, domain.ObjectKindEvent, domain.VisibilityPublic)
	m := domain.WriteMutation{Terms: processPublishReplayBaseTerms()}
	appendProcessPublishReplayEvent(&m, leasingSpace, publicObs, publicEvent, leasingInstance, leasingType, "2026-12-25T14:35:00Z",
		nil,
		[]domain.Claim{spaceTestClaim("claim-stage060-public-fact", publicObs, "public_fact", []string{publicEvent}, domain.PolarityPositive, adminPrincipal)},
	)
	appendProcessPublishReplayEvent(&m, leasingSpace, secretObs, secretEvent, leasingInstance, leasingType, "2026-12-25T14:37:00Z",
		[]domain.ScopedMention{spaceTestMention(secretEntity, secretObs, "person", "Secret witness")},
		[]domain.Claim{spaceTestClaim("claim-stage060-secret-fact", secretObs, "secret_fact", []string{secretEvent, secretEntity}, domain.PolarityPositive, adminPrincipal)},
	)
	v2ApplyMutation(t, f.testAPI, adminHeaders(), leasingSpace, "Record public and restricted provenance", m, http.StatusOK)
	body := strings.Replace(leasingCutJSON, `version":2`, `version":1`, 1)
	fullStatus, full := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), adminHeaders(), body)
	limitedStatus, limited := processPublishRaw(t, f, http.MethodPost, processPublishDiffPath(leasingInstance), wikiEditor, body)
	if fullStatus != http.StatusOK || limitedStatus != http.StatusOK {
		t.Fatalf("diff-upgrade full=%d %s limited=%d %s", fullStatus, full, limitedStatus, limited)
	}
	fullView := stage6Decode[processPublishDiffView](t, full)
	if fullView.Replay.Pinned == nil || fullView.Replay.Pinned.State != "secret" || len(fullView.Replay.Pinned.Projections) != 2 {
		t.Fatalf("authorized replay lost restricted branch: %s", full)
	}
	for _, canary := range []string{"secret", secretEvent, "claim-stage060-secret-fact"} {
		if !bytes.Contains(full, []byte(canary)) {
			t.Fatalf("authorized replay lacks canary %q: %s", canary, full)
		}
	}
	limitedView := stage6Decode[processPublishDiffView](t, limited)
	if limitedView.Replay.Pinned == nil || limitedView.Replay.Pinned.State != "middle" || len(limitedView.Replay.Pinned.Projections) != 1 ||
		limitedView.Replay.Pinned.Projections[0].EventID != publicEvent {
		t.Fatalf("limited replay included restricted branch: %s", limited)
	}
	for _, canary := range []string{"secret", secretEvent, "claim-stage060-secret-fact", secretEntity} {
		if bytes.Contains(limited, []byte(canary)) {
			t.Fatalf("limited replay leaked %q: %s", canary, limited)
		}
	}
}
