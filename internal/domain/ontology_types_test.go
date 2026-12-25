package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestOntologyTypes_HappyPaths(t *testing.T) {
	t.Parallel()
	t.Run("object_kind_decoupled_from_id_prefix", func(t *testing.T) {
		t.Parallel()
		catalog := mustBootstrap(t, "user:admin")
		hierarchy := domain.NewTypeHierarchy()
		entries := []struct {
			id   string
			kind string
		}{
			{"type:inventory", "entity"},
			{"event:schema", "type"},
			{"person:看房/01", "event"},
			{"unit:lease_template", "process_definition"},
			{"event:lease_001", "process_instance"},
		}
		for _, entry := range entries {
			kind, err := domain.ParseObjectKind(entry.kind)
			if err != nil {
				t.Fatalf("parse %q: %v", entry.kind, err)
			}
			if string(kind) != entry.kind {
				t.Errorf("parse %q for %q = %q, want %q", entry.kind, entry.id, kind, entry.kind)
			}
			catalog.EntityRegistry[entry.id] = domain.EntityMeta{EntityID: entry.id, OwnerSpacePath: "/general", ObjectKind: kind}
			if err := hierarchy.AddInstanceOf(entry.id, "type:lease_record"); err != nil {
				t.Fatal(err)
			}
		}
		var restored domain.CatalogState
		var wire struct {
			Registry map[string]map[string]string `json:"entity_registry"`
		}
		encoded := ontology052JSON(t, catalog)
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &wire); err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			got := restored.EntityRegistry[entry.id]
			if got.EntityID != entry.id || string(got.EffectiveObjectKind()) != entry.kind {
				t.Errorf("catalog round trip for %q = ID %q and effective kind %q, want kind %q", entry.id, got.EntityID, got.EffectiveObjectKind(), entry.kind)
			}
			if gotKind := wire.Registry[entry.id]["object_kind"]; gotKind != entry.kind {
				t.Errorf("JSON object_kind for %q = %q, want %q", entry.id, gotKind, entry.kind)
			}
			if !hierarchy.IsA(got.EntityID, "type:lease_record") {
				t.Errorf("%q with kind %q lost its business classification", got.EntityID, got.ObjectKind)
			}
		}
	})
	t.Run("type_hierarchy_and_role3_validation", func(t *testing.T) {
		t.Parallel()
		hierarchy := ontology052Hierarchy(t)
		for id, direct := range map[string]string{"unit:301": "type:condo", "unit:302": "type:townhouse"} {
			want := []string{direct, "type:real_estate"}
			slices.Sort(want)
			if got := hierarchy.TypesOf(id); !slices.Equal(got, want) || !hierarchy.IsA(id, "type:real_estate") {
				t.Errorf("types of %s = %v, want %s and type:real_estate", id, got, direct)
			}
		}
		facts := []domain.RoleFact{
			domain.NewRoleFact("process:lease_001", "customer", "person:wang"),
			domain.NewRoleFact("event:view_01", "customer", "person:wang"),
		}
		var restored []domain.RoleFact
		encoded := ontology052JSON(t, facts)
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		const roleWire = `[{"subject":"process:lease_001","role_name":"customer","object":"person:wang"},{"subject":"event:view_01","role_name":"customer","object":"person:wang"}]`
		var fromWire []domain.RoleFact
		if err := json.Unmarshal([]byte(roleWire), &fromWire); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(restored, facts) || !slices.Equal(fromWire, facts) {
			t.Fatalf("role fact JSON = %s, decoded = %v, literal decoded = %v", encoded, restored, fromWire)
		}
		for _, field := range []string{`"subject":`, `"role_name":`, `"object":`} {
			if !bytes.Contains(encoded, []byte(field)) {
				t.Errorf("role fact JSON missing field %s: %s", field, encoded)
			}
		}
		specs := []domain.RoleSpec{ontology052CustomerSpec()}
		if err := domain.ValidateRoleFacts(hierarchy, restored, specs); err != nil {
			t.Fatalf("same customer role on a process and an event: %v", err)
		}
		replay := []domain.RoleFact{restored[1], restored[0], restored[1], restored[0]}
		if err := domain.ValidateRoleFacts(hierarchy, replay, specs); err != nil {
			t.Fatalf("reordering or replaying role facts exceeded cardinality: %v", err)
		}
		ontology052EvaluateRoles(t, restored)
	})
}

func ontology052EvaluateRoles(t *testing.T, facts []domain.RoleFact) {
	t.Helper()
	layer := ontology052Predicates(t, map[string][]string{
		"role": {"subject", "role_name", "object"}, "has_customer": {"subject", "customer"},
	})
	const ruleID = "r_customer"
	layer = ontology052Rule(t, nil, layer, ruleID, `has_customer(S, O) :- role(S, "customer", O).`, "/general")
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
	ledger := ev012Observation(t, domain.NewSpaceLedger(), "obs_customer", domain.SourceDirectRecord, nil, 1)
	for i, fact := range facts {
		if fact.Predicate() != "role" || fact.Arity() != 3 {
			t.Fatalf("role projection = %s/%d, want role/3", fact.Predicate(), fact.Arity())
		}
		ledger = ev012Claim(t, ledger, onto, fmt.Sprintf("claim_customer_%d", i), "obs_customer",
			fact.Predicate(), fact.Args(), domain.PolarityPositive, 1)
	}
	snapshot, err := domain.EvaluateSpace(onto, nil, ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"process:lease_001", "event:view_01"} {
		fact := domain.QueryFactStatus(snapshot, "has_customer", subject, "person:wang")
		if fact.Status != domain.StatusSupported || !slices.Equal(fact.SupportingRootObsIDs, []string{"obs_customer"}) ||
			!slices.Equal(fact.TriggeredRuleIDs, []string{ruleID}) {
			t.Errorf("has_customer(%s, person:wang) = %+v", subject, fact)
		}
	}
}

func TestOntologyTypes_ErrorPaths(t *testing.T) {
	t.Parallel()
	t.Run("invalid_object_kind_and_role_cardinality_violation", func(t *testing.T) {
		t.Parallel()
		if _, err := domain.ParseObjectKind("process"); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("invalid kind returned %v, want ErrInvalidInput", err)
		}
		const process = "process:lease_001"
		const event = "event:view_01"
		hierarchy := ontology052Hierarchy(t)
		specs := []domain.RoleSpec{ontology052CustomerSpec()}
		wang := domain.NewRoleFact(process, "customer", "person:wang")
		for _, tc := range []struct {
			name     string
			subjects []string
			facts    []domain.RoleFact
			context  string
		}{
			{"incompatible target", []string{process}, []domain.RoleFact{domain.NewRoleFact(process, "customer", "unit:301")}, "unit:301"},
			{"two distinct customers", []string{process}, []domain.RoleFact{wang, domain.NewRoleFact(process, "customer", "person:li")}, process},
			{"required role missing from event alone", []string{process, event}, []domain.RoleFact{wang}, event},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := domain.ValidateRoleFactsForSubjects(hierarchy, tc.subjects, tc.facts, specs)
				if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "customer") || !strings.Contains(err.Error(), tc.context) {
					t.Errorf("role validation = %v, want ErrInvalidInput with customer and %q", err, tc.context)
				}
			})
		}
	})
	t.Run("subtype_cycle_detected_safely", func(t *testing.T) {
		t.Parallel()
		hierarchy := ontology052Hierarchy(t)
		if err := hierarchy.AddSubtypeOf("type:real_estate", "type:asset"); err != nil {
			t.Fatal(err)
		}
		before := ontology052JSON(t, hierarchy)
		for _, parent := range []string{"type:condo", "type:asset"} {
			if err := hierarchy.AddSubtypeOf("type:asset", parent); !errors.Is(err, domain.ErrTypeCycle) {
				t.Errorf("adding type:asset → %s returned %v, want ErrTypeCycle", parent, err)
			}
		}
		if after := ontology052JSON(t, hierarchy); !bytes.Equal(after, before) {
			t.Errorf("rejected edge changed the hierarchy: before=%s after=%s", before, after)
		}
		var decoded domain.TypeHierarchy
		const cyclic = `{"subtype_of":{"type:condo":["type:real_estate"],"type:real_estate":["type:asset"],"type:asset":["type:condo"]}}`
		err := json.Unmarshal([]byte(cyclic), &decoded)
		if err == nil {
			err = decoded.Validate()
		}
		if !errors.Is(err, domain.ErrTypeCycle) {
			t.Errorf("decoded cyclic hierarchy returned %v, want ErrTypeCycle", err)
		}
	})
}

func TestOntologyTypes_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"restricted_parent_types_are_clipped", ontology052ClipsParents},
		{"legacy_empty_object_kind_defaults_to_entity", ontology052LegacyKind},
		{"multi_hop_subtype_diamond_is_unique_and_order_independent", ontology052Diamond},
		{"role_cardinality_isolated_by_role_name", ontology052RoleCardinality},
		{"two_object_type_intersection_is_on_demand", ontology052CommonTypes},
		{"subtype_only_objects_share_inferred_ancestors", ontology052SubtypeCommonTypes},
		{"cyclic_decode_preserves_existing_receiver", ontology052CyclicDecodePreservesReceiver},
		{"scoped_hierarchy_clips_unreadable_types", ontology052ScopedHierarchy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func ontology052RoleCardinality(t *testing.T) {
	t.Helper()
	const subject = "process:lease_001"
	hierarchy := ontology052Hierarchy(t)
	specs := []domain.RoleSpec{
		ontology052CustomerSpec(),
		{Name: "signer", TargetType: "type:person", MinCardinality: 1, MaxCardinality: 1},
	}
	facts := []domain.RoleFact{
		domain.NewRoleFact(subject, "customer", "person:wang"),
		domain.NewRoleFact(subject, "signer", "person:li"),
	}
	for _, tc := range []struct {
		name        string
		facts       []domain.RoleFact
		missingRole string
	}{
		{name: "one binding per role", facts: facts},
		{name: "customer cannot satisfy signer minimum", facts: facts[:1], missingRole: "signer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := domain.ValidateRoleFactsForSubjects(hierarchy, []string{subject}, tc.facts, specs)
			if tc.missingRole == "" {
				if err != nil {
					t.Errorf("one binding per role for %q: %v", subject, err)
				}
				return
			}
			if !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), tc.missingRole) || !strings.Contains(err.Error(), subject) {
				t.Errorf("role validation = %v, want ErrInvalidInput identifying missing %q for %q", err, tc.missingRole, subject)
			}
		})
	}
}

func ontology052CommonTypes(t *testing.T) {
	t.Helper()
	hierarchy := ontology052Hierarchy(t)
	if got := hierarchy.CommonTypes("unit:301", "unit:302"); !slices.Equal(got, []string{"type:real_estate"}) {
		t.Errorf("common types of condo and townhouse = %v, want [type:real_estate]", got)
	}
	if got := hierarchy.CommonTypes("unit:301", "person:wang"); len(got) != 0 {
		t.Errorf("common types of unit and person = %v, want none", got)
	}
	if got := hierarchy.CommonTypes("unit:301", ""); len(got) != 0 {
		t.Errorf("common types with blank object = %v, want none", got)
	}
	var empty domain.TypeHierarchy
	if got := empty.CommonTypes("unit:301", "unit:302"); len(got) != 0 {
		t.Errorf("common types on empty hierarchy = %v, want none", got)
	}
}

func ontology052SubtypeCommonTypes(t *testing.T) {
	t.Helper()
	hierarchy := domain.NewTypeHierarchy()
	for _, edge := range [][2]string{
		{"type:condo", "type:residence"},
		{"type:residence", "type:asset"},
		{"type:townhouse", "type:asset"},
	} {
		if err := hierarchy.AddSubtypeOf(edge[0], edge[1]); err != nil {
			t.Fatalf("add %s -> %s: %v", edge[0], edge[1], err)
		}
	}
	for _, object := range []string{"type:condo", "type:townhouse"} {
		if !hierarchy.IsA(object, "type:asset") {
			t.Errorf("IsA(%s, type:asset) = false, want true", object)
		}
	}
	for _, pair := range [][2]string{
		{"type:condo", "type:townhouse"},
		{"type:townhouse", "type:condo"},
	} {
		if got := hierarchy.CommonTypes(pair[0], pair[1]); !slices.Equal(got, []string{"type:asset"}) {
			t.Errorf("CommonTypes(%s, %s) = %v, want [type:asset]", pair[0], pair[1], got)
		}
	}
}

func ontology052CyclicDecodePreservesReceiver(t *testing.T) {
	t.Helper()
	hierarchy := domain.NewTypeHierarchy()
	if err := hierarchy.AddInstanceOf("entity:alice", "type:employee"); err != nil {
		t.Fatal(err)
	}
	before := ontology052JSON(t, hierarchy)
	const cyclic = `{"instance_of":{"entity:alice":["type:employee"]},"subtype_of":{"type:employee":["type:contractor"],"type:contractor":["type:employee"]}}`
	err := json.Unmarshal([]byte(cyclic), &hierarchy)
	if !errors.Is(err, domain.ErrTypeCycle) {
		t.Fatalf("cyclic decode error = %v, want ErrTypeCycle", err)
	}
	if after := ontology052JSON(t, hierarchy); !bytes.Equal(after, before) {
		t.Errorf("rejected cyclic decode changed receiver: before=%s after=%s", before, after)
	}
	if hierarchy.IsA("entity:alice", "type:contractor") {
		t.Error("alice matched type:contractor after rejected cyclic decode")
	}
}

func ontology052ScopedHierarchy(t *testing.T) {
	t.Helper()
	admin := userPrincipal("user:admin")
	reader := userPrincipal("user:reader")
	catalog := mustBootstrap(t, admin.IdentityID)
	catalog = mustCreateSpace(t, catalog, admin, "/private", nil, false)
	catalog = mustVisSetVisibility(t, catalog, admin, "/private", domain.VisibilityPrivate, domain.VisibilityPublic)
	catalog = mustGrant(t, catalog, admin, "/general", reader.IdentityID, domain.PermRead)

	const (
		unitA          = "unit:301"
		unitB          = "unit:302"
		publicParent   = "type:public_parent"
		privateParent  = "type:private_parent"
		hiddenAncestor = "type:hidden_ancestor"
		visibleRoot    = "type:visible_root"
	)
	owners := map[string]string{
		unitA:          "/general",
		unitB:          "/general",
		publicParent:   "/general",
		hiddenAncestor: "/general",
		visibleRoot:    "/general",
		privateParent:  "/private",
	}
	for id, owner := range owners {
		kind := domain.ObjectKindType
		if id == unitA || id == unitB {
			kind = domain.ObjectKindEntity
		}
		catalog.EntityRegistry[id] = domain.EntityMeta{EntityID: id, OwnerSpacePath: owner, ObjectKind: kind, Visibility: domain.VisibilityPublic}
	}
	raw := domain.NewTypeHierarchy()
	for _, edge := range [][2]string{
		{privateParent, hiddenAncestor},
		{publicParent, visibleRoot},
	} {
		if err := raw.AddSubtypeOf(edge[0], edge[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, unit := range []string{unitA, unitB} {
		for _, parent := range []string{publicParent, privateParent} {
			if err := raw.AddInstanceOf(unit, parent); err != nil {
				t.Fatal(err)
			}
		}
	}
	scoped, err := domain.ScopedTypeHierarchy(catalog, reader, "/general", raw)
	if err != nil {
		t.Fatalf("ScopedTypeHierarchy: %v", err)
	}
	want := []string{publicParent, visibleRoot}
	for _, unit := range []string{unitA, unitB} {
		if got := scoped.TypesOf(unit); !slices.Equal(got, want) {
			t.Errorf("scoped TypesOf(%s) = %v, want %v", unit, got, want)
		}
		if scoped.IsA(unit, privateParent) {
			t.Errorf("scoped IsA(%s, %s) = true, want false", unit, privateParent)
		}
		if scoped.IsA(unit, hiddenAncestor) {
			t.Errorf("scoped IsA(%s, %s) = true, want false (path only via clipped parent)", unit, hiddenAncestor)
		}
	}
	if got := scoped.CommonTypes(unitA, unitB); !slices.Equal(got, want) {
		t.Errorf("scoped CommonTypes(%s, %s) = %v, want %v", unitA, unitB, got, want)
	}
}

func ontology052ClipsParents(t *testing.T) {
	t.Helper()
	admin := userPrincipal("user:admin")
	reader := userPrincipal("user:reader")
	catalog := mustBootstrap(t, admin.IdentityID)
	catalog = mustCreateSpace(t, catalog, admin, "/private", nil, false)
	catalog = mustCreateSpace(t, catalog, admin, "/vault", nil, true)
	catalog = mustVisSetVisibility(t, catalog, admin, "/private", domain.VisibilityPrivate, domain.VisibilityPublic)
	catalog = mustVisSetVisibility(t, catalog, admin, "/vault", domain.VisibilityPublic, domain.VisibilityPublic)
	catalog = mustGrant(t, catalog, admin, "/general", reader.IdentityID, domain.PermRead)
	catalog = mustGrant(t, catalog, admin, "/vault", admin.IdentityID, domain.PermRead|domain.PermGovern)

	const unit, condo, publicParent = "unit:301", "type:condo", "type:real_estate"
	const privateParent, aclParent = "type:private_development", "type:acquisition_target"
	for id, owner := range map[string]string{unit: "/general", condo: "/general", publicParent: "/general", privateParent: "/private", aclParent: "/vault"} {
		kind := domain.ObjectKindType
		if id == unit {
			kind = domain.ObjectKindEntity
		}
		catalog.EntityRegistry[id] = domain.EntityMeta{EntityID: id, OwnerSpacePath: owner, ObjectKind: kind, Visibility: domain.VisibilityPublic}
	}
	layer := ontology052Predicates(t, map[string][]string{
		"is_a": {"entity", "type_id"}, "instance_of": {"entity", "type_id"}, "subtype_of": {"child", "parent"},
	})
	layer = ontology052Rule(t, nil, layer, "r_parent", `is_a(E, T) :- instance_of(E, S), subtype_of(S, T).`, "/general")
	graph := NewMemGraphReader()
	graph.EpochOntology["/general"] = MemOntologyEntry{Epoch: 1, Layer: layer}
	graph.SpaceFacts["/general"] = []domain.SignedFactRecord{
		scFact("instance_of", []string{unit, condo}, []int{0, 1}, []string{"obs_unit"}, "/general", "c_instance"),
		scFact("subtype_of", []string{condo, publicParent}, []int{0, 1}, []string{"obs_public"}, "/general", "c_public"),
		scFact("subtype_of", []string{condo, privateParent}, []int{0, 1}, []string{"obs_private"}, "/general", "c_private"),
		scFact("subtype_of", []string{condo, aclParent}, []int{0, 1}, []string{"obs_acl"}, "/general", "c_acl"),
	}
	openCatalog := mustVisSetVisibility(t, catalog, admin, "/private", domain.VisibilityPublic, domain.VisibilityPublic)
	request := domain.ScopeRequest{Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/general"}
	for _, tc := range []struct {
		name          string
		catalog       domain.CatalogState
		admin         bool
		visibleParent []string
	}{
		{"both accessible", openCatalog, true, []string{publicParent, privateParent, aclParent}},
		{"private package clips its public object", catalog, true, []string{publicParent, aclParent}},
		{"reader after vault access", catalog, false, []string{publicParent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := reader
			if tc.admin {
				caller = admin
			}
			scope, err := domain.CollectEvalScope(graph, tc.catalog, caller, request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := domain.EvaluateCollectedScope(scope, nil)
			if err != nil || result.Status != domain.EvalComplete || result.Snapshot == nil {
				t.Fatalf("evaluate collected scope = %s, snapshot present = %t, error = %v", result.Status, result.Snapshot != nil, err)
			}
			scopeWire, resultWire := ontology052JSON(t, scope), ontology052JSON(t, result)
			for _, parent := range []string{publicParent, privateParent, aclParent} {
				if slices.Contains(tc.visibleParent, parent) {
					if got := domain.QueryFactStatus(*result.Snapshot, "is_a", unit, parent).Status; got != domain.StatusSupported {
						t.Errorf("authorized parent %q status = %s", parent, got)
					}
					continue
				}
				if bytes.Contains(scopeWire, []byte(parent)) || bytes.Contains(resultWire, []byte(parent)) {
					t.Errorf("unreadable parent %q leaked into collected scope or evaluated facts", parent)
				}
			}
		})
	}
}

func ontology052LegacyKind(t *testing.T) {
	t.Helper()
	const legacy = `{"spaces":{},"entity_registry":{"event:legacy":{"entity_id":"event:legacy","owner_space_path":"/general"}}}`
	var catalog domain.CatalogState
	if err := json.Unmarshal([]byte(legacy), &catalog); err != nil {
		t.Fatal(err)
	}
	const id = "event:legacy"
	meta := catalog.EntityRegistry[id]
	if meta.EntityID != id || meta.ObjectKind != "" || meta.EffectiveObjectKind() != domain.ObjectKindEntity {
		t.Fatalf("legacy record = %+v (effective kind %q)", meta, meta.EffectiveObjectKind())
	}
	if encoded := ontology052JSON(t, catalog); bytes.Contains(encoded, []byte(`"object_kind"`)) {
		t.Errorf("rewriting legacy catalog materialized object_kind: %s", encoded)
	}
}

func ontology052Diamond(t *testing.T) {
	t.Helper()
	type edge struct{ child, parent string }
	child := "type:00_base"
	want := []string{child}
	var edges []edge
	for i := 1; i <= 12; i++ {
		left := fmt.Sprintf("type:%02d_left", i)
		right := fmt.Sprintf("type:%02d_right", i)
		top := fmt.Sprintf("type:%02d_top", i)
		edges = append(edges, edge{child, left}, edge{child, right}, edge{left, top}, edge{right, top})
		want = append(want, left, right, top)
		child = top
	}
	var first []byte
	for pass := range 2 {
		hierarchy := domain.NewTypeHierarchy()
		if err := hierarchy.AddInstanceOf("unit:301", "type:00_base"); err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			for range 2 { // Replayed relation writes must be idempotent.
				if err := hierarchy.AddSubtypeOf(e.child, e.parent); err != nil {
					t.Fatalf("add %s → %s: %v", e.child, e.parent, err)
				}
			}
		}
		if err := hierarchy.Validate(); err != nil {
			t.Fatalf("acyclic diamond rejected: %v", err)
		}
		if got := hierarchy.TypesOf("unit:301"); !slices.Equal(got, want) {
			t.Fatalf("diamond pass %d closure = %v, want %v", pass, got, want)
		}
		encoded := ontology052JSON(t, hierarchy)
		if pass == 0 {
			first = encoded
			slices.Reverse(edges)
			continue
		}
		if !bytes.Equal(first, encoded) {
			t.Errorf("reverse insertion changed the hierarchy JSON: forward=%s reverse=%s", first, encoded)
		}
		var decoded domain.TypeHierarchy
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := decoded.TypesOf("unit:301"); !slices.Equal(got, want) {
			t.Errorf("decoded diamond closure = %v, want %v", got, want)
		}
	}
}

func ontology052Hierarchy(t *testing.T) domain.TypeHierarchy {
	t.Helper()
	hierarchy := domain.NewTypeHierarchy()
	for _, pair := range [][2]string{{"type:condo", "type:real_estate"}, {"type:townhouse", "type:real_estate"}, {"type:tenant", "type:person"}} {
		if err := hierarchy.AddSubtypeOf(pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"unit:301", "type:condo"}, {"unit:302", "type:townhouse"}, {"person:wang", "type:tenant"}, {"person:li", "type:person"}} {
		if err := hierarchy.AddInstanceOf(pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	return hierarchy
}

func ontology052CustomerSpec() domain.RoleSpec {
	return domain.RoleSpec{Name: "customer", TargetType: "type:person", MinCardinality: 1, MaxCardinality: 1}
}

func ontology052Predicates(t *testing.T, predicates map[string][]string) domain.OntologyLayer {
	t.Helper()
	layer := domain.NewOntologyLayer()
	for name, args := range predicates {
		roles := make([]domain.RoleDef, 0, len(args))
		for _, arg := range args {
			roles = append(roles, visRole(arg, "string"))
		}
		next, err := domain.RegisterTerm(nil, layer, visPredicateTerm(name, "/general", domain.VisibilityPublic, roles...))
		if err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
		layer = next
	}
	return layer
}

func ontology052Rule(t *testing.T, ancestors []domain.OntologyLayer, layer domain.OntologyLayer, id, clause, origin string) domain.OntologyLayer {
	t.Helper()
	next, err := domain.RegisterRule(ancestors, layer, domain.RuleDef{
		ID: id, MangleClause: clause, OriginSpace: origin, Lifecycle: domain.LifecycleActive, Version: 1, Visibility: domain.VisibilityPublic,
	})
	if err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	return next
}

func ontology052JSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
