package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func visRole(name, entityKind string) domain.RoleDef {
	return domain.RoleDef{Name: name, EntityKind: entityKind}
}

func visPredicateTerm(name, origin string, visibility domain.Visibility, roles ...domain.RoleDef) domain.TermDef {
	return domain.TermDef{
		Name:        name,
		Kind:        domain.TermPredicate,
		Roles:       roles,
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: origin,
		Version:     1,
		Visibility:  visibility,
	}
}

func visEntityTerm(name, origin string, visibility domain.Visibility) domain.TermDef {
	return domain.TermDef{
		Name:        name,
		Kind:        domain.TermEntityKind,
		Lifecycle:   domain.LifecycleActive,
		OriginSpace: origin,
		Version:     1,
		Visibility:  visibility,
	}
}

func visRule(
	id string,
	clause string,
	head string,
	arity int,
	origin string,
	visibility domain.Visibility,
) domain.RuleDef {
	return domain.RuleDef{
		ID:            id,
		MangleClause:  clause,
		HeadPredicate: head,
		HeadArity:     arity,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   origin,
		Version:       1,
		Visibility:    visibility,
	}
}

func visLayer(terms []domain.TermDef, rules []domain.RuleDef) domain.OntologyLayer {
	layer := domain.NewOntologyLayer()
	for _, term := range terms {
		layer.Terms[term.Name] = term
	}
	for _, rule := range rules {
		layer.Rules[rule.ID] = rule
	}
	return layer
}

func mustVisSetVisibility(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	pkg domain.Visibility,
	obj domain.Visibility,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetSpaceVisibility(cat, actor, path, pkg, obj)
	if err != nil {
		t.Fatalf("SetSpaceVisibility(%q) error: %v", path, err)
	}
	return next
}

func mustVisSetImports(
	t *testing.T,
	cat domain.CatalogState,
	actor protocol.CallerPrincipal,
	path string,
	imports []domain.PackageImport,
) domain.CatalogState {
	t.Helper()
	next, err := domain.SetSpaceImports(cat, actor, path, imports)
	if err != nil {
		t.Fatalf("SetSpaceImports(%q) error: %v", path, err)
	}
	return next
}

func TestEffectiveObjectVisibility_Full3x3Matrix(t *testing.T) {
	cases := []struct {
		pkg  domain.Visibility
		obj  domain.Visibility
		want domain.Visibility
	}{
		{domain.VisibilityPublic, domain.VisibilityPublic, domain.VisibilityPublic},
		{domain.VisibilityPublic, domain.VisibilityInternal, domain.VisibilityInternal},
		{domain.VisibilityPublic, domain.VisibilityPrivate, domain.VisibilityPrivate},
		{domain.VisibilityInternal, domain.VisibilityPublic, domain.VisibilityPublic},
		{domain.VisibilityInternal, domain.VisibilityInternal, domain.VisibilityInternal},
		{domain.VisibilityInternal, domain.VisibilityPrivate, domain.VisibilityPrivate},
		{domain.VisibilityPrivate, domain.VisibilityPublic, domain.VisibilityPrivate},
		{domain.VisibilityPrivate, domain.VisibilityInternal, domain.VisibilityPrivate},
		{domain.VisibilityPrivate, domain.VisibilityPrivate, domain.VisibilityPrivate},
	}
	for _, tc := range cases {
		got := domain.EffectiveObjectVisibility(tc.pkg, tc.obj)
		if got != tc.want {
			t.Errorf("EffectiveObjectVisibility(%s, %s) = %s, want %s", tc.pkg, tc.obj, got, tc.want)
		}
	}
	if got := domain.EffectiveObjectVisibility("", ""); got != domain.VisibilityInternal {
		t.Errorf("empty visibility = %s, want INTERNAL", got)
	}
	if got := domain.EffectiveObjectVisibility(domain.VisibilityPublic, "BOGUS"); got != domain.VisibilityPrivate {
		t.Errorf("unknown object visibility = %s, want PRIVATE", got)
	}
	if !domain.VisibilityPublic.Valid() || domain.Visibility("BOGUS").Valid() {
		t.Error("Visibility.Valid matrix failed")
	}
	if !domain.ImportOntologyAndRules.Valid() ||
		!domain.ImportOntologyRulesAndFacts.Valid() ||
		domain.ImportMode("BOGUS").Valid() {
		t.Error("ImportMode.Valid matrix failed")
	}
}

func TestCanSpaceReferenceObject_TopDownInternalAndSiblingIsolation(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/a", "/a/b", "/a/b/c", "/sibling"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = mustVisSetVisibility(t, cat, admin, "/a", domain.VisibilityPublic, domain.VisibilityInternal)
	cat = mustVisSetVisibility(t, cat, admin, "/a/b", domain.VisibilityInternal, domain.VisibilityInternal)

	cases := []struct {
		name   string
		viewer string
		owner  string
		obj    domain.Visibility
		want   bool
	}{
		{"descendant reads internal", "/a/b/c", "/a", domain.VisibilityInternal, true},
		{"ancestor cannot read descendant internal", "/a", "/a/b", domain.VisibilityInternal, false},
		{"private hidden from descendant", "/a/b/c", "/a/b", domain.VisibilityPrivate, false},
		{"public object visible cross directory", "/sibling", "/a", domain.VisibilityPublic, true},
		{"internal hidden from sibling", "/sibling", "/a", domain.VisibilityInternal, false},
		{"same directory sees private", "/a/b", "/a/b", domain.VisibilityPrivate, true},
		{"root internal visible to descendant", "/a/b/c", "/", domain.VisibilityInternal, true},
	}
	for _, tc := range cases {
		got, err := domain.CanSpaceReferenceObject(cat, tc.viewer, tc.owner, tc.obj)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: CanSpaceReferenceObject = %v, want %v", tc.name, got, tc.want)
		}
	}
	if _, err := domain.CanSpaceReferenceObject(cat, "/missing", "/a", domain.VisibilityPublic); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Errorf("missing viewer error = %v, want ErrSpaceNotFound", err)
	}
}

func TestSetSpaceVisibilityAndImports_BothImportModes(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	general := cat.Spaces["/general"]
	if len(general.Imports) != 1 ||
		general.Imports[0].SpacePath != "/" ||
		general.Imports[0].Mode != domain.ImportOntologyAndRules {
		t.Fatalf("bootstrap /general imports = %+v", general.Imports)
	}
	if cat.EntityRegistry == nil {
		t.Fatal("bootstrap EntityRegistry is nil")
	}
	for _, path := range []string{"/a", "/b", "/c"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	before := cat.Spaces["/a"]
	cat = mustVisSetVisibility(t, cat, admin, "/a", domain.VisibilityInternal, domain.VisibilityPrivate)
	if cat.Spaces["/a"].PackageVisibility != domain.VisibilityInternal ||
		cat.Spaces["/a"].DefaultObjectVisibility != domain.VisibilityPrivate {
		t.Fatalf("visibility fields not updated: %+v", cat.Spaces["/a"])
	}
	if before.PackageVisibility != "" || before.DefaultObjectVisibility != "" {
		t.Fatal("SetSpaceVisibility mutated original catalog")
	}

	aliases := map[string]string{"holds": "holds_b"}
	input := []domain.PackageImport{
		{SpacePath: "/c"},
		{SpacePath: "/b", Mode: domain.ImportOntologyRulesAndFacts, PredicateAliases: aliases},
		{SpacePath: "/c", Mode: domain.ImportOntologyAndRules},
	}
	next := mustVisSetImports(t, cat, admin, "/a", input)
	if len(cat.Spaces["/a"].Imports) != 0 {
		t.Fatal("SetSpaceImports mutated original catalog")
	}
	got := next.Spaces["/a"].Imports
	if len(got) != 2 {
		t.Fatalf("deduped imports len = %d, want 2: %+v", len(got), got)
	}
	if got[0].SpacePath != "/b" || got[1].SpacePath != "/c" {
		t.Fatalf("imports not sorted: %+v", got)
	}
	if got[0].Mode != domain.ImportOntologyRulesAndFacts {
		t.Errorf("import /b mode = %s, want ONTOLOGY_RULES_AND_FACTS", got[0].Mode)
	}
	if got[1].Mode != domain.ImportOntologyAndRules {
		t.Errorf("import /c default mode = %s, want ONTOLOGY_AND_RULES", got[1].Mode)
	}
	if got[0].PredicateAliases["holds"] != "holds_b" {
		t.Errorf("import /b aliases = %+v", got[0].PredicateAliases)
	}

	aliases["holds"] = "tampered"
	input[0].SpacePath = "/tampered"
	if next.Spaces["/a"].Imports[0].PredicateAliases["holds"] != "holds_b" ||
		next.Spaces["/a"].Imports[1].SpacePath != "/c" {
		t.Fatal("SetSpaceImports did not isolate input slice/map")
	}

	cloned := next.Clone()
	cloned.Spaces["/a"].Imports[0].PredicateAliases["holds"] = "clone_tampered"
	if next.Spaces["/a"].Imports[0].PredicateAliases["holds"] != "holds_b" {
		t.Fatal("CatalogState.Clone did not deep-copy imports aliases")
	}
	next.EntityRegistry["entity:one"] = domain.EntityMeta{
		EntityID:       "entity:one",
		OwnerSpacePath: "/a",
		Visibility:     domain.VisibilityPublic,
	}
	clonedCatalog := next.Clone()
	clonedCatalog.EntityRegistry["entity:two"] = domain.EntityMeta{EntityID: "entity:two"}
	if _, ok := next.EntityRegistry["entity:two"]; ok {
		t.Fatal("CatalogState.Clone did not deep-copy EntityRegistry")
	}
}

func TestMergeImportedOntologies_AliasResolvesConflict(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/a", "/b", "/viewer"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = mustVisSetVisibility(t, cat, admin, "/a", domain.VisibilityPublic, domain.VisibilityPublic)
	cat = mustVisSetVisibility(t, cat, admin, "/b", domain.VisibilityPublic, domain.VisibilityPublic)

	layerA := visLayer([]domain.TermDef{
		visEntityTerm("person", "/a", domain.VisibilityPublic),
		visPredicateTerm("holds", "/a", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "person")),
		visPredicateTerm("a_internal", "/a", domain.VisibilityInternal, visRole("x", "person")),
		visPredicateTerm("a_private", "/a", domain.VisibilityPrivate, visRole("x", "person")),
	}, []domain.RuleDef{
		visRule("r-a", "derived_a(X) :- holds(X, Y).", "derived_a", 1, "/a", domain.VisibilityPublic),
		visRule("r-secret", "secret_out(X) :- holds(X, Y).", "secret_out", 1, "/a", domain.VisibilityPrivate),
	})
	layerB := visLayer([]domain.TermDef{
		visEntityTerm("person", "/b", domain.VisibilityPublic),
		visPredicateTerm("holds", "/b", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "person"), visRole("z", "person")),
	}, []domain.RuleDef{
		visRule("r-b", "holds_b_out(X, Y) :- holds(X, Y, Z).", "holds_b_out", 2, "/b", domain.VisibilityPublic),
		visRule("r-b-head", "holds(X, Y, Z) :- some_fact(X).", "holds", 3, "/b", domain.VisibilityPublic),
	})
	local := domain.NewOntologyLayer()
	local.Terms["local_pred"] = visPredicateTerm("local_pred", "/viewer", domain.VisibilityPublic, visRole("x", "person"))

	importA := domain.ImportedOntology{
		SpacePath: "/a",
		Import:    domain.PackageImport{SpacePath: "/a", Mode: domain.ImportOntologyAndRules},
		Layer:     layerA,
	}
	importBNoAlias := domain.ImportedOntology{
		SpacePath: "/b",
		Import:    domain.PackageImport{SpacePath: "/b", Mode: domain.ImportOntologyAndRules},
		Layer:     layerB,
	}
	_, err := domain.MergeImportedOntologies(cat, admin, "/viewer", local, []domain.ImportedOntology{importBNoAlias, importA})
	if !errors.Is(err, domain.ErrPredicateConflict) {
		t.Fatalf("unaliased conflict error = %v, want ErrPredicateConflict", err)
	}
	var conflictErr *domain.PredicateConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("conflict error type = %T, want *PredicateConflictError", err)
	}
	if len(conflictErr.Conflicts) != 1 || conflictErr.Conflicts[0].Predicate != "holds" ||
		!slices.Equal(conflictErr.Conflicts[0].Spaces, []string{"/a", "/b"}) {
		t.Fatalf("conflicts = %+v", conflictErr.Conflicts)
	}
	if conflictErr.Error() == "" || !errors.Is(conflictErr.Unwrap(), domain.ErrPredicateConflict) {
		t.Fatal("PredicateConflictError Error/Unwrap contract failed")
	}

	importBAlias := domain.ImportedOntology{
		SpacePath: "/b",
		Import: domain.PackageImport{
			SpacePath:        "/b",
			Mode:             domain.ImportOntologyAndRules,
			PredicateAliases: map[string]string{"holds": "holds_b"},
		},
		Layer: layerB,
	}
	merged, err := domain.MergeImportedOntologies(cat, admin, "/viewer", local, []domain.ImportedOntology{importBAlias, importA})
	if err != nil {
		t.Fatalf("MergeImportedOntologies with alias error: %v", err)
	}
	if _, ok := merged.Terms["holds"]; !ok {
		t.Fatal("merged ontology missing holds")
	}
	if _, ok := merged.Terms["holds_b"]; !ok {
		t.Fatal("merged ontology missing aliased holds_b")
	}
	if _, ok := merged.Terms["local_pred"]; !ok {
		t.Fatal("merged ontology missing local predicate")
	}
	if len(merged.Terms["holds"].Roles) != 2 || len(merged.Terms["holds_b"].Roles) != 3 {
		t.Fatalf("merged holds signatures wrong: holds=%d holds_b=%d", len(merged.Terms["holds"].Roles), len(merged.Terms["holds_b"].Roles))
	}
	if _, ok := merged.Terms["a_internal"]; ok {
		t.Fatal("cross-directory INTERNAL object was imported")
	}
	if _, ok := merged.Terms["a_private"]; ok {
		t.Fatal("cross-directory PRIVATE object was imported")
	}
	if _, ok := merged.Rules["r-secret"]; ok {
		t.Fatal("cross-directory PRIVATE rule was imported")
	}
	ruleB, ok := merged.Rules["r-b"]
	if !ok {
		t.Fatal("merged ontology missing r-b")
	}
	if !strings.Contains(ruleB.MangleClause, "holds_b(") || strings.Contains(ruleB.MangleClause, "holds(") {
		t.Fatalf("r-b clause not rewritten: %q", ruleB.MangleClause)
	}
	if ruleB.HeadPredicate != "holds_b_out" || ruleB.HeadArity != 2 {
		t.Fatalf("r-b head = %s/%d, want holds_b_out/2", ruleB.HeadPredicate, ruleB.HeadArity)
	}
	ruleBHead, ok := merged.Rules["r-b-head"]
	if !ok {
		t.Fatal("merged ontology missing r-b-head")
	}
	if ruleBHead.HeadPredicate != "holds_b" || ruleBHead.HeadArity != 3 ||
		!strings.Contains(ruleBHead.MangleClause, "holds_b(") {
		t.Fatalf("r-b-head not rewritten: head=%s/%d clause=%q",
			ruleBHead.HeadPredicate, ruleBHead.HeadArity, ruleBHead.MangleClause)
	}

	importBConflictAlias := domain.ImportedOntology{
		SpacePath: "/b",
		Import: domain.PackageImport{
			SpacePath:        "/b",
			Mode:             domain.ImportOntologyAndRules,
			PredicateAliases: map[string]string{"holds": "local_pred"},
		},
		Layer: layerB,
	}
	_, err = domain.MergeImportedOntologies(
		cat, admin, "/viewer", local, []domain.ImportedOntology{importBConflictAlias, importA},
	)
	if !errors.Is(err, domain.ErrPredicateConflict) {
		t.Fatalf("aliased conflict error = %v, want ErrPredicateConflict", err)
	}
	var aliasedConflict *domain.PredicateConflictError
	if !errors.As(err, &aliasedConflict) {
		t.Fatalf("aliased conflict type = %T, want *PredicateConflictError", err)
	}
	if len(aliasedConflict.Conflicts) != 1 ||
		aliasedConflict.Conflicts[0].Predicate != "local_pred" ||
		!slices.Equal(aliasedConflict.Conflicts[0].Spaces, []string{"/b", "/viewer"}) {
		t.Fatalf("aliased conflicts = %+v", aliasedConflict.Conflicts)
	}
}

func TestSetSpaceVisibility_InvalidEnumOrUnknownSpace(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	cat = mustCreateSpace(t, cat, admin, "/a", nil, false)

	if _, err := domain.SetSpaceVisibility(cat, admin, "/a", "BOGUS", domain.VisibilityPublic); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("invalid package visibility error = %v, want ErrInvalidInput", err)
	}
	if _, err := domain.SetSpaceVisibility(cat, admin, "/a", domain.VisibilityPublic, "BOGUS"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("invalid object visibility error = %v, want ErrInvalidInput", err)
	}
	if _, err := domain.SetSpaceVisibility(cat, admin, "/missing", domain.VisibilityPublic, domain.VisibilityPublic); !errors.Is(err, domain.ErrSpaceNotFound) {
		t.Errorf("unknown space error = %v, want ErrSpaceNotFound", err)
	}
	normalized := mustVisSetVisibility(t, cat, admin, "/a", "", "")
	if normalized.Spaces["/a"].PackageVisibility != domain.VisibilityInternal ||
		normalized.Spaces["/a"].DefaultObjectVisibility != domain.VisibilityInternal {
		t.Fatalf("empty visibility not normalized to INTERNAL: %+v", normalized.Spaces["/a"])
	}
}

func TestSetSpaceImports_SelfImportDuplicateOrInvalidMode(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/a", "/b"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	selfErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{SpacePath: "/a"}})
		return err
	}()
	if !errors.Is(selfErr, domain.ErrInvalidInput) {
		t.Errorf("self import error = %v, want ErrInvalidInput", selfErr)
	}
	pathErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{SpacePath: "not-a-path"}})
		return err
	}()
	if !errors.Is(pathErr, domain.ErrInvalidSpacePath) {
		t.Errorf("invalid import path error = %v, want ErrInvalidSpacePath", pathErr)
	}
	modeErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{SpacePath: "/b", Mode: "BOGUS"}})
		return err
	}()
	if !errors.Is(modeErr, domain.ErrInvalidInput) {
		t.Errorf("invalid import mode error = %v, want ErrInvalidInput", modeErr)
	}
	missingErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{SpacePath: "/missing"}})
		return err
	}()
	if !errors.Is(missingErr, domain.ErrSpaceNotFound) {
		t.Errorf("missing import target error = %v, want ErrSpaceNotFound", missingErr)
	}
	duplicateErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{
			{SpacePath: "/b", Mode: domain.ImportOntologyAndRules},
			{SpacePath: "/b", Mode: domain.ImportOntologyRulesAndFacts},
		})
		return err
	}()
	if !errors.Is(duplicateErr, domain.ErrInvalidInput) {
		t.Errorf("conflicting duplicate import error = %v, want ErrInvalidInput", duplicateErr)
	}
	aliasErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{
			SpacePath:        "/b",
			PredicateAliases: map[string]string{"": "target"},
		}})
		return err
	}()
	if !errors.Is(aliasErr, domain.ErrInvalidInput) {
		t.Errorf("invalid alias error = %v, want ErrInvalidInput", aliasErr)
	}
	for _, aliases := range []map[string]string{
		{"reads": "let"},
		{"let": "target"},
	} {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{
			SpacePath:        "/b",
			PredicateAliases: aliases,
		}})
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("reserved alias %v error = %v, want ErrInvalidInput", aliases, err)
		}
	}
	deterministicErr := func() error {
		_, err := domain.SetSpaceImports(cat, admin, "/a", []domain.PackageImport{{
			SpacePath:        "/b",
			PredicateAliases: map[string]string{"zeta": "", "alpha": ""},
		}})
		return err
	}()
	if deterministicErr == nil || !strings.Contains(deterministicErr.Error(), `"alpha"`) {
		t.Errorf("nondeterministic alias diagnostic = %v, want sorted first invalid pair alpha", deterministicErr)
	}
}

func TestMergeImportedOntologies_ConflictingArityOrRoleKind_FailsClosed(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/a", "/b", "/viewer"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	layerA := visLayer([]domain.TermDef{
		visPredicateTerm("holds", "/a", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "person")),
		visPredicateTerm("assigns", "/a", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "doc")),
		visEntityTerm("node", "/a", domain.VisibilityPublic),
	}, nil)
	layerB := visLayer([]domain.TermDef{
		visPredicateTerm("holds", "/b", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "person"), visRole("z", "person")),
		visPredicateTerm("assigns", "/b", domain.VisibilityPublic, visRole("x", "person"), visRole("y", "org")),
		visPredicateTerm("node", "/b", domain.VisibilityPublic),
	}, nil)
	imports := []domain.ImportedOntology{
		{SpacePath: "/b", Import: domain.PackageImport{SpacePath: "/b"}, Layer: layerB},
		{SpacePath: "/a", Import: domain.PackageImport{SpacePath: "/a"}, Layer: layerA},
	}
	_, err := domain.MergeImportedOntologies(cat, admin, "/viewer", domain.NewOntologyLayer(), imports)
	if !errors.Is(err, domain.ErrPredicateConflict) {
		t.Fatalf("conflict error = %v, want ErrPredicateConflict", err)
	}
	var conflictErr *domain.PredicateConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("conflict error type = %T, want *PredicateConflictError", err)
	}
	gotPredicates := make([]string, len(conflictErr.Conflicts))
	for i, conflict := range conflictErr.Conflicts {
		gotPredicates[i] = conflict.Predicate
		if !slices.Equal(conflict.Spaces, []string{"/a", "/b"}) {
			t.Errorf("conflict spaces for %s = %v, want [/a /b]", conflict.Predicate, conflict.Spaces)
		}
	}
	if !slices.Equal(gotPredicates, []string{"assigns", "holds", "node"}) {
		t.Fatalf("conflict predicates = %v, want [assigns holds node]", gotPredicates)
	}
}

func TestVisibility_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "vault_fence_blocks_public_object",
			run: func(t *testing.T) {
				admin := userPrincipal("user:admin")
				cat := mustBootstrap(t, "user:admin")
				cat = mustCreateSpace(t, cat, admin, "/hr", nil, true)
				cat = mustVisSetVisibility(t, cat, admin, "/hr", domain.VisibilityPublic, domain.VisibilityPublic)
				ok, err := domain.CanCallerReadObject(cat, userPrincipal("user:bob"), "/general", "/hr", domain.VisibilityPublic)
				if err != nil {
					t.Fatalf("CanCallerReadObject error: %v", err)
				}
				if ok {
					t.Fatal("vault fence failed to block public object read")
				}
			},
		},
		{
			name: "private_package_caps_public_entity_and_imported_rule",
			run: func(t *testing.T) {
				admin := userPrincipal("user:admin")
				cat := mustBootstrap(t, "user:admin")
				cat = mustCreateSpace(t, cat, admin, "/secret", nil, false)
				cat = mustCreateSpace(t, cat, admin, "/other", nil, false)
				cat = mustVisSetVisibility(t, cat, admin, "/secret", domain.VisibilityPrivate, domain.VisibilityPublic)
				cat = mustVisSetImports(t, cat, admin, "/other", []domain.PackageImport{{SpacePath: "/secret"}})
				secretLayer := visLayer([]domain.TermDef{
					visEntityTerm("secret_entity", "/secret", domain.VisibilityPublic),
				}, []domain.RuleDef{
					visRule("secret_rule", "secret_out(X) :- secret_in(X).", "secret_out", 1, "/secret", domain.VisibilityPublic),
				})
				referenceable, err := domain.CanSpaceReferenceObject(cat, "/other", "/secret", domain.VisibilityPublic)
				if err != nil {
					t.Fatalf("CanSpaceReferenceObject error: %v", err)
				}
				if referenceable {
					t.Fatal("PRIVATE package cap failed to hide PUBLIC object")
				}
				imports := []domain.ImportedOntology{{
					SpacePath: "/secret",
					Import:    domain.PackageImport{SpacePath: "/secret", Mode: domain.ImportOntologyAndRules},
					Layer:     secretLayer,
				}}
				merged, err := domain.MergeImportedOntologies(cat, admin, "/other", domain.NewOntologyLayer(), imports)
				if err != nil {
					t.Fatalf("MergeImportedOntologies error: %v", err)
				}
				if len(merged.Terms) != 0 || len(merged.Rules) != 0 {
					t.Fatalf("PRIVATE package imported terms/rules: terms=%d rules=%d", len(merged.Terms), len(merged.Rules))
				}
			},
		},
		{
			name: "agent_ceiling_blocks_cross_dir_read",
			run: func(t *testing.T) {
				admin := userPrincipal("user:admin")
				cat := mustBootstrap(t, "user:admin")
				for _, path := range []string{"/sales", "/partners"} {
					cat = mustCreateSpace(t, cat, admin, path, nil, false)
				}
				cat = mustVisSetVisibility(t, cat, admin, "/partners", domain.VisibilityPublic, domain.VisibilityPublic)
				cat = mustSetCeiling(t, cat, admin, domain.AgentCeiling{
					AgentID:         "agent:bot-1",
					MaxPerm:         domain.PermRead,
					AllowedPrefixes: []string{"/sales"},
				})
				agent := agentPrincipal("agent:bot-1", "user:admin")
				ok, err := domain.CanCallerReadObject(cat, agent, "/sales", "/partners", domain.VisibilityPublic)
				if err != nil {
					t.Fatalf("CanCallerReadObject error: %v", err)
				}
				if ok {
					t.Fatal("agent ceiling failed to block cross-directory read")
				}
			},
		},
		{
			name: "bot_cannot_change_visibility_or_imports",
			run: func(t *testing.T) {
				cat := mustBootstrap(t, "user:admin")
				bot := agentPrincipal("agent:bot-1", "user:admin")
				if _, err := domain.SetSpaceVisibility(cat, bot, "/", domain.VisibilityPublic, domain.VisibilityPublic); !errors.Is(err, domain.ErrGovernanceHumanOnly) {
					t.Errorf("bot SetSpaceVisibility error = %v, want ErrGovernanceHumanOnly", err)
				}
				if _, err := domain.SetSpaceImports(cat, bot, "/", nil); !errors.Is(err, domain.ErrGovernanceHumanOnly) {
					t.Errorf("bot SetSpaceImports error = %v, want ErrGovernanceHumanOnly", err)
				}
			},
		},
		{
			name: "import_vault_fence_without_read_denied",
			run: func(t *testing.T) {
				admin := userPrincipal("user:admin")
				cat := mustBootstrap(t, "user:admin")
				cat = mustCreateSpace(t, cat, admin, "/vault", nil, true)
				cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
				cat = mustGrant(t, cat, admin, "/sales", "user:sales-owner", domain.PermAll)
				salesOwner := userPrincipal("user:sales-owner")
				_, err := domain.SetSpaceImports(cat, salesOwner, "/sales", []domain.PackageImport{{SpacePath: "/vault"}})
				if !errors.Is(err, domain.ErrSpaceNotFound) {
					t.Fatalf("unreadable import error = %v, want ErrSpaceNotFound", err)
				}
			},
		},
		{
			name: "prefix_collision_not_mistaken_for_descendant",
			run: func(t *testing.T) {
				admin := userPrincipal("user:admin")
				cat := mustBootstrap(t, "user:admin")
				cat = mustCreateSpace(t, cat, admin, "/a", nil, false)
				cat = mustCreateSpace(t, cat, admin, "/ab", nil, false)
				cat = mustVisSetVisibility(t, cat, admin, "/a", domain.VisibilityPublic, domain.VisibilityInternal)
				ok, err := domain.CanSpaceReferenceObject(cat, "/ab", "/a", domain.VisibilityInternal)
				if err != nil {
					t.Fatalf("CanSpaceReferenceObject error: %v", err)
				}
				if ok {
					t.Fatal("/ab was mistaken as descendant of /a")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

func TestMergeImportedOntologies_SamePackageAliasCollisionFailsClosed(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/pkg", "/viewer"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = mustVisSetVisibility(t, cat, admin, "/pkg", domain.VisibilityPublic, domain.VisibilityPublic)
	layer := visLayer([]domain.TermDef{
		visPredicateTerm("holds", "/pkg", domain.VisibilityPublic,
			visRole("x", "person"), visRole("y", "person")),
		visPredicateTerm("owns", "/pkg", domain.VisibilityPublic,
			visRole("x", "person"), visRole("y", "person"), visRole("z", "person")),
	}, nil)
	colliding := []domain.ImportedOntology{{
		SpacePath: "/pkg",
		Import: domain.PackageImport{
			SpacePath:        "/pkg",
			PredicateAliases: map[string]string{"holds": "owns"},
		},
		Layer: layer,
	}}
	_, err := domain.MergeImportedOntologies(cat, admin, "/viewer", domain.NewOntologyLayer(), colliding)
	if !errors.Is(err, domain.ErrPredicateConflict) {
		t.Fatalf("same-package alias collision error = %v, want ErrPredicateConflict", err)
	}
	var conflictErr *domain.PredicateConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("same-package alias collision type = %T, want *PredicateConflictError", err)
	}
	if len(conflictErr.Conflicts) != 1 ||
		conflictErr.Conflicts[0].Predicate != "owns" ||
		!slices.Equal(conflictErr.Conflicts[0].Spaces, []string{"/pkg"}) {
		t.Fatalf("same-package alias conflicts = %+v", conflictErr.Conflicts)
	}

	fresh := []domain.ImportedOntology{{
		SpacePath: "/pkg",
		Import: domain.PackageImport{
			SpacePath:        "/pkg",
			PredicateAliases: map[string]string{"holds": "holds_alias"},
		},
		Layer: layer,
	}}
	merged, err := domain.MergeImportedOntologies(cat, admin, "/viewer", domain.NewOntologyLayer(), fresh)
	if err != nil {
		t.Fatalf("same-package fresh alias error: %v", err)
	}
	if _, ok := merged.Terms["owns"]; !ok {
		t.Fatal("same-package fresh alias lost owns term")
	}
	if _, ok := merged.Terms["holds_alias"]; !ok {
		t.Fatal("same-package fresh alias missing holds_alias term")
	}
	if _, ok := merged.Terms["holds"]; ok {
		t.Fatal("same-package fresh alias kept original holds term")
	}
}

func TestMergeImportedOntologies_AliasRewritePreservesLiteralsAndTemporal(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/pkg", "/viewer"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = mustVisSetVisibility(t, cat, admin, "/pkg", domain.VisibilityPublic, domain.VisibilityPublic)
	originalClause := `alert(X) @[2024-01-15T10:30:45.123Z] :- reading(X, 1.0), label(X, "reading(1.0)"). # reading(0) stays`
	layer := visLayer([]domain.TermDef{
		visPredicateTerm("reading", "/pkg", domain.VisibilityPublic,
			visRole("x", "person"), visRole("y", "number")),
		visPredicateTerm("alert", "/pkg", domain.VisibilityPublic, visRole("x", "person")),
	}, []domain.RuleDef{
		visRule("r-float", originalClause, "alert", 1, "/pkg", domain.VisibilityPublic),
	})
	imports := []domain.ImportedOntology{{
		SpacePath: "/pkg",
		Import: domain.PackageImport{
			SpacePath:        "/pkg",
			PredicateAliases: map[string]string{"reading": "sensor_reading"},
		},
		Layer: layer,
	}}
	merged, err := domain.MergeImportedOntologies(cat, admin, "/viewer", domain.NewOntologyLayer(), imports)
	if err != nil {
		t.Fatalf("MergeImportedOntologies error: %v", err)
	}
	rule, ok := merged.Rules["r-float"]
	if !ok {
		t.Fatal("merged ontology missing r-float")
	}
	for _, want := range []string{
		"sensor_reading(X, 1.0)",
		"2024-01-15T10:30:45.123Z",
		`label(X, "reading(1.0)")`,
		"# reading(0) stays",
	} {
		if !strings.Contains(rule.MangleClause, want) {
			t.Fatalf("rewritten clause %q missing %q", rule.MangleClause, want)
		}
	}
	if strings.Contains(rule.MangleClause, ":- reading(") {
		t.Fatalf("rewritten clause still calls original predicate: %q", rule.MangleClause)
	}
	unit, err := parse.Unit(strings.NewReader(rule.MangleClause))
	if err != nil {
		t.Fatalf("rewritten clause failed parser: %v", err)
	}
	if len(unit.Clauses) != 1 || unit.Clauses[0].Head.Predicate.Symbol != "alert" {
		t.Fatalf("reparsed clauses = %+v", unit.Clauses)
	}
	clause := unit.Clauses[0]
	if len(clause.Premises) != 2 {
		t.Fatalf("reparsed premise count = %d, want 2", len(clause.Premises))
	}
	reading, ok := clause.Premises[0].(ast.Atom)
	if !ok || reading.Predicate.Symbol != "sensor_reading" || len(reading.Args) != 2 {
		t.Fatalf("reparsed reading premise = %#v", clause.Premises[0])
	}
	floatArg, ok := reading.Args[1].(ast.Constant)
	if !ok || floatArg.Type != ast.Float64Type {
		t.Fatalf("reparsed float arg = %#v (%T), want float constant", reading.Args[1], reading.Args[1])
	}
	value, err := floatArg.Float64Value()
	if err != nil || value != 1.0 {
		t.Fatalf("reparsed float arg value = %v, %v; want 1.0", value, err)
	}
	if rule.HeadPredicate != "alert" || rule.HeadArity != 1 {
		t.Fatalf("rewritten head = %s/%d, want alert/1", rule.HeadPredicate, rule.HeadArity)
	}

	reservedImports := []domain.ImportedOntology{{
		SpacePath: "/pkg",
		Import: domain.PackageImport{
			SpacePath:        "/pkg",
			PredicateAliases: map[string]string{"reading": "let"},
		},
		Layer: layer,
	}}
	_, err = domain.MergeImportedOntologies(cat, admin, "/viewer", domain.NewOntologyLayer(), reservedImports)
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("reserved alias merge error = %v, want ErrInvalidInput", err)
	}
}

func TestMergeImportedOntologies_PreservesDuplicateLocalRuleIDsAcrossPackages(t *testing.T) {
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{"/a", "/b", "/viewer"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	layerA := visLayer(nil, []domain.RuleDef{
		visRule("daily_summary", "daily_a(X) :- holds_a(X).", "daily_a", 1, "/a", domain.VisibilityPublic),
	})
	layerB := visLayer(nil, []domain.RuleDef{
		visRule("daily_summary", "daily_b(X) :- holds_b(X).", "daily_b", 1, "/b", domain.VisibilityPublic),
	})
	imports := []domain.ImportedOntology{
		{SpacePath: "/b", Import: domain.PackageImport{SpacePath: "/b"}, Layer: layerB},
		{SpacePath: "/a", Import: domain.PackageImport{SpacePath: "/a"}, Layer: layerA},
	}
	merged, err := domain.MergeImportedOntologies(
		cat, admin, "/viewer", domain.NewOntologyLayer(), imports,
	)
	if err != nil {
		t.Fatalf("MergeImportedOntologies duplicate IDs error: %v", err)
	}
	assertRuleHeadsPresent(t, merged.Rules, map[string]bool{"daily_a": false, "daily_b": false})

	local := domain.NewOntologyLayer()
	local.Rules["daily_summary"] = visRule(
		"daily_summary", "local_out(X) :- local_in(X).", "local_out", 1, "/viewer", domain.VisibilityPublic,
	)
	withLocal, err := domain.MergeImportedOntologies(cat, admin, "/viewer", local, imports)
	if err != nil {
		t.Fatalf("MergeImportedOntologies local precedence error: %v", err)
	}
	if withLocal.Rules["daily_summary"].HeadPredicate != "local_out" {
		t.Fatalf("local rule precedence lost: %+v", withLocal.Rules["daily_summary"])
	}
	assertRuleHeadsPresent(t, withLocal.Rules, map[string]bool{
		"daily_a":   false,
		"daily_b":   false,
		"local_out": false,
	})
}

func assertRuleHeadsPresent(t *testing.T, rules map[string]domain.RuleDef, heads map[string]bool) {
	t.Helper()
	for _, rule := range rules {
		if _, ok := heads[rule.HeadPredicate]; ok {
			heads[rule.HeadPredicate] = true
		}
	}
	for head, found := range heads {
		if !found {
			t.Errorf("rule head %q missing from merged rules: %+v", head, rules)
		}
	}
	if len(rules) != len(heads) {
		t.Errorf("merged rule count = %d, want %d: %+v", len(rules), len(heads), rules)
	}
}
