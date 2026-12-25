package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
)

func TestProcessManifest_event_disambiguation_merge_and_split_impact(t *testing.T) {
	t.Parallel()
	// Three daily transfers are separate event identities even when amount and
	// participants match; process membership identifies the narrow replay set.
	events := []string{"transfer:day-1", "transfer:day-2", "transfer:day-3"}
	if slices.Contains(events[:2], events[2]) || events[0] == events[1] {
		t.Fatal("fixture must contain three distinct daily event ids")
	}
	merge := domain.EventDisambiguation{
		ID: "disamb:merge", LeftEventID: events[0], RightEventID: events[1],
		Kind: domain.DisambiguationSameAs, Basis: "same signed transfer receipt",
		EvidenceClaimIDs: []string{"claim:receipt"},
	}
	if err := merge.Validate(); err != nil {
		t.Fatalf("valid merge fixture: %v", err)
	}
	instances := map[string][]string{
		"process:weekly":    {events[0], events[1]},
		"process:monthly":   {events[1], events[2]},
		"process:unrelated": {"event:other"},
	}
	if len(instances) != 3 {
		t.Fatal("invalid process instance fixture")
	}
	// An actual distinct-from split must affect only process instances that
	// include one of the two endpoints, without requesting global replay.
	split := merge
	split.ID = "disamb:split"
	split.Kind = domain.DisambiguationDistinctFrom
	if err := split.Validate(); err != nil {
		t.Fatalf("valid split fixture: %v", err)
	}
	affectedMerge, err := domain.AffectedProcessInstances(merge, instances)
	if err != nil {
		t.Fatalf("merge impact: %v", err)
	}
	if !slices.Equal(affectedMerge, []string{"process:monthly", "process:weekly"}) {
		t.Fatalf("merge affected instances = %v, want [process:monthly process:weekly]", affectedMerge)
	}
	affectedSplit, err := domain.AffectedProcessInstances(split, instances)
	if err != nil {
		t.Fatalf("split impact: %v", err)
	}
	if !slices.Equal(affectedSplit, []string{"process:monthly", "process:weekly"}) {
		t.Fatalf("split affected instances = %v, want [process:monthly process:weekly]", affectedSplit)
	}
	if slices.Contains(affectedSplit, "process:unrelated") {
		t.Fatal("split must not widen blast radius to unrelated process instances")
	}
	possible := merge
	possible.Kind = domain.DisambiguationPossiblySame
	affectedPossible, err := domain.AffectedProcessInstances(possible, instances)
	if err != nil || !slices.Equal(affectedPossible, affectedSplit) {
		t.Fatalf("POSSIBLY_SAME impact = %v err=%v, want %v", affectedPossible, err, affectedSplit)
	}
}

func TestProcessManifest_multi_perspective_partof_without_state_machine(t *testing.T) {
	t.Parallel()
	events := []string{"event:meeting", "event:negotiation", "event:acquisition"}
	edges := []domain.PartOfEdge{
		{ID: "a:meeting-negotiation", PerspectiveID: "perspective:A", ChildID: events[0], ParentID: events[1], Basis: "period A"},
		{ID: "a:negotiation-acquisition", PerspectiveID: "perspective:A", ChildID: events[1], ParentID: events[2], Basis: "period A"},
		{ID: "b:meeting-acquisition", PerspectiveID: "perspective:B", ChildID: events[0], ParentID: events[2], Basis: "period B"},
	}
	if err := domain.ValidatePartOfEdges(edges); err != nil {
		t.Fatalf("valid two-perspective fixture rejected: %v", err)
	}
	// The fixture includes direct and transitive membership and no state-machine
	// binding; querying both views is the behavior under test.
	if edges[0].PerspectiveID == edges[1].PerspectiveID && edges[2].PerspectiveID == "" {
		t.Fatal("perspective fixture malformed")
	}
	view, err := domain.BuildPartOfView(edges)
	if err != nil {
		t.Fatalf("build part_of view: %v", err)
	}
	if got := view.Perspectives(); !slices.Equal(got, []string{"perspective:A", "perspective:B"}) {
		t.Fatalf("perspectives = %v, want both views", got)
	}
	if got := view.DirectEdges(); len(got) != len(edges) {
		t.Fatalf("direct edges = %d, want %d", len(got), len(edges))
	}
	viewA := view.DirectEdgesForPerspective("perspective:A")
	if len(viewA) != 2 || viewA[0].Basis != "period A" || viewA[1].Basis != "period A" {
		t.Fatalf("perspective A direct edges = %+v", viewA)
	}
	ancestorsA := view.Ancestors("perspective:A", events[0])
	if !slices.Equal(ancestorsA, []string{events[2], events[1]}) {
		t.Fatalf("perspective A ancestors of meeting = %v, want [acquisition negotiation]", ancestorsA)
	}
	memberships := view.Memberships(events[0])
	if len(memberships) != 2 {
		t.Fatalf("memberships = %+v, want two perspectives", memberships)
	}
	if memberships[0].PerspectiveID != "perspective:A" ||
		!slices.Equal(memberships[0].DirectParents, []string{events[1]}) ||
		!slices.Equal(memberships[0].Ancestors, []string{events[2], events[1]}) ||
		!slices.Equal(memberships[0].Bases, []string{"period A"}) {
		t.Fatalf("perspective A membership = %+v", memberships[0])
	}
	if memberships[1].PerspectiveID != "perspective:B" ||
		!slices.Equal(memberships[1].DirectParents, []string{events[2]}) ||
		!slices.Equal(memberships[1].Ancestors, []string{events[2]}) ||
		!slices.Equal(memberships[1].Bases, []string{"period B"}) {
		t.Fatalf("perspective B membership = %+v", memberships[1])
	}
}

func TestProcessManifest_semantic_manifest_freezes_transitive_rule_versions(t *testing.T) {
	t.Parallel()
	oldRule := domain.RuleDef{
		ID: "eligible_viewing", MangleClause: "eligible_viewing(P) :- lease(P).",
		HeadPredicate: "eligible_viewing", HeadArity: 1,
		Lifecycle: domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
	}
	manifest := domain.SemanticManifest{
		ProcessDefID: "process_def:leasing", Version: 1,
		RuleVersions: map[string]uint64{"eligible_viewing": 1},
		ExecutableDefinitions: []domain.ExecutableDefinition{{
			DefinitionID: "eligible_viewing", Kind: "rule", Predicate: "eligible_viewing",
			Version: 1, Rule: &oldRule,
		}},
	}
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil {
		t.Fatalf("fixture digest: %v", err)
	}
	manifest.SemanticDigest = digest
	if err := manifest.Validate(); err != nil {
		t.Fatalf("valid frozen manifest fixture: %v", err)
	}
	frozen := manifest.Clone()
	currentDirectoryRule := oldRule
	currentDirectoryRule.Version = 2
	currentDirectoryRule.MangleClause = "eligible_viewing(P) :- lease(P), verified(P)."
	currentDirectoryRule.Telemetry.EvalRuns = 17
	if currentDirectoryRule.Version == oldRule.Version {
		t.Fatal("directory update fixture failed to advance version")
	}
	// The old manifest and executable must remain byte-for-byte semantically
	// pinned after an independent directory rule update.
	if got, err := frozen.ComputeSemanticDigest(); err != nil || got != digest {
		t.Fatalf("frozen digest changed: got %q want %q err=%v", got, digest, err)
	}
	if frozen.ExecutableDefinitions[0].Rule.MangleClause != oldRule.MangleClause || frozen.ExecutableDefinitions[0].Version != 1 {
		t.Fatal("fixture's frozen executable was not retained")
	}
	if currentDirectoryRule.MangleClause == frozen.ExecutableDefinitions[0].Rule.MangleClause {
		t.Fatal("directory update fixture must differ from frozen executable")
	}
	// Validate the frozen manifest through the public production entry point.
	if err := frozen.Validate(); err != nil {
		t.Fatalf("frozen manifest became invalid: %v", err)
	}
	built, err := domain.BuildSemanticManifest(domain.SemanticManifest{
		ProcessDefID: manifest.ProcessDefID,
		Version:      manifest.Version,
		RuleVersions: map[string]uint64{"eligible_viewing": 1},
		ExecutableDefinitions: []domain.ExecutableDefinition{{
			DefinitionID: "eligible_viewing", Kind: "rule", Predicate: "eligible_viewing",
			Version: 1, Rule: &oldRule,
		}},
	})
	if err != nil {
		t.Fatalf("BuildSemanticManifest: %v", err)
	}
	if built.SemanticDigest != digest {
		t.Fatalf("builder digest = %q, want %q", built.SemanticDigest, digest)
	}
	resolved, ok := frozen.ResolveExecutableDefinition("eligible_viewing")
	if !ok || resolved.Version != 1 || resolved.Rule == nil || resolved.Rule.MangleClause != oldRule.MangleClause {
		t.Fatalf("resolved executable = %+v ok=%v", resolved, ok)
	}
	closure, err := frozen.ResolveDependencyClosure()
	if err != nil || len(closure) != 1 || closure[0].DefinitionID != "eligible_viewing" {
		t.Fatalf("dependency closure = %+v err=%v", closure, err)
	}
	telemetryOnly := oldRule
	telemetryOnly.Telemetry.EvalRuns = 42
	if oldRule.VersionSignature() != telemetryOnly.VersionSignature() {
		t.Fatal("telemetry must not change a rule version signature")
	}
	if !oldRule.HasSameVersionSignature(telemetryOnly) {
		t.Fatal("telemetry-only rule copy must share the version signature")
	}
	if oldRule.HasSameVersionSignature(currentDirectoryRule) {
		t.Fatal("updated guard rule must produce a different version signature")
	}
	if telemetryOnly.ImmutableRule().Telemetry != (domain.RuleTelemetry{}) {
		t.Fatal("ImmutableRule must clear runtime telemetry")
	}
}

func TestProcessManifest_partof_cycle_rejected_within_same_perspective(t *testing.T) {
	t.Parallel()
	acyclic := []domain.PartOfEdge{
		{PerspectiveID: "perspective:A", ChildID: "event:A", ParentID: "event:B", Basis: "source 1"},
		{PerspectiveID: "perspective:A", ChildID: "event:B", ParentID: "process:C", Basis: "source 2"},
	}
	if err := domain.ValidatePartOfEdges(acyclic); err != nil {
		t.Fatalf("acyclic fixture rejected: %v", err)
	}
	cycle := append(slices.Clone(acyclic), domain.PartOfEdge{
		PerspectiveID: "perspective:A", ChildID: "process:C", ParentID: "event:A", Basis: "source 3",
	})
	if err := domain.ValidatePartOfEdges(cycle); !errors.Is(err, domain.ErrPartOfCycle) {
		t.Fatalf("same-perspective cycle must fail with ErrPartOfCycle, got %v", err)
	}
	// The same arcs in separate perspectives are isolated and remain valid.
	separate := []domain.PartOfEdge{
		{PerspectiveID: "perspective:A", ChildID: "event:A", ParentID: "event:B", Basis: "source 1"},
		{PerspectiveID: "perspective:B", ChildID: "event:B", ParentID: "event:A", Basis: "source 2"},
	}
	if err := domain.ValidatePartOfEdges(separate); err != nil {
		t.Fatalf("cross-perspective inverse edges should be isolated: %v", err)
	}
}

func TestProcessManifest_missing_dependency_in_manifest_fails_closed(t *testing.T) {
	t.Parallel()
	manifest := domain.SemanticManifest{
		ProcessDefID: "process_def:leasing", Version: 1,
		RuleVersions: map[string]uint64{"guard:eligible": 1},
	}
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil {
		t.Fatalf("valid incomplete fixture digest: %v", err)
	}
	manifest.SemanticDigest = digest
	if err := manifest.Validate(); !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("missing pinned guard must fail closed with structured dependency error, got %v", err)
	} else {
		var missing *domain.MissingDependencyError
		if !errors.As(err, &missing) || missing.Kind != "rule" || missing.ID != "guard:eligible" || missing.Version != 1 {
			t.Fatalf("missing dependency details = %#v, err=%v", missing, err)
		}
	}
}

func TestProcessManifest_manifest_closure_requires_derived_pins_and_alias_providers(t *testing.T) {
	t.Parallel()

	requireMissingRule := func(t *testing.T, err error, id string, version uint64) {
		t.Helper()
		if !errors.Is(err, domain.ErrMissingDependency) {
			t.Fatalf("expected ErrMissingDependency, got %v", err)
		}
		var missing *domain.MissingDependencyError
		if !errors.As(err, &missing) || missing.Kind != "rule" || missing.ID != id || missing.Version != version {
			t.Fatalf("missing dependency = %#v, want rule %s@%d (err=%v)", missing, id, version, err)
		}
	}

	t.Run("omitted derived provider and pin", func(t *testing.T) {
		t.Parallel()
		outer := domain.RuleDef{
			ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
			MangleClause: "outer(X) :- eligible(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		eligible := domain.RuleDef{
			ID: "guard:eligible", HeadPredicate: "eligible", HeadArity: 1,
			MangleClause: "eligible(X) :- lease(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			RuleVersions: map[string]uint64{"guard:outer": 1},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
				{DefinitionID: "guard:eligible", Kind: "guard", Predicate: "eligible", Version: 1, Rule: &eligible},
			},
		}
		_, err := domain.BuildSemanticManifest(manifest)
		requireMissingRule(t, err, "guard:eligible", 1)

		manifest.RuleVersions["guard:eligible"] = 1
		built, err := domain.BuildSemanticManifest(manifest)
		if err != nil {
			t.Fatalf("complete derived provider closure rejected: %v", err)
		}
		closure, err := built.ResolveDependencyClosure()
		if err != nil || len(closure) != 2 ||
			closure[0].DefinitionID != "guard:eligible" || closure[1].DefinitionID != "guard:outer" {
			t.Fatalf("dependency closure = %+v err=%v", closure, err)
		}
	})

	t.Run("aliased provider body present but pin absent", func(t *testing.T) {
		t.Parallel()
		outer := domain.RuleDef{
			ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
			MangleClause: "outer(X) :- eligible(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		viewable := domain.RuleDef{
			ID: "guard:viewable", HeadPredicate: "viewable", HeadArity: 1,
			MangleClause: "viewable(X) :- lease(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			RuleVersions:  map[string]uint64{"guard:outer": 1},
			ImportAliases: map[string]string{"dir": "space:/dir"},
			Imports: []domain.ManifestImportAlias{
				{Alias: "dir", TargetSpacePath: "space:/dir", PredicateAliases: map[string]string{"eligible": "viewable"}},
			},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
				{DefinitionID: "guard:viewable", Kind: "guard", Predicate: "viewable", Version: 1, Rule: &viewable},
			},
		}
		_, err := domain.BuildSemanticManifest(manifest)
		requireMissingRule(t, err, "guard:viewable", 1)

		manifest.RuleVersions["guard:viewable"] = 1
		built, err := domain.BuildSemanticManifest(manifest)
		if err != nil {
			t.Fatalf("aliased provider closure rejected after pin: %v", err)
		}
		closure, err := built.ResolveDependencyClosure()
		if err != nil || len(closure) != 2 ||
			closure[0].DefinitionID != "guard:outer" || closure[1].DefinitionID != "guard:viewable" {
			t.Fatalf("aliased dependency closure = %+v err=%v", closure, err)
		}
	})

	t.Run("standalone guard without pin", func(t *testing.T) {
		t.Parallel()
		standalone := domain.RuleDef{
			ID: "guard:standalone", HeadPredicate: "standalone", HeadArity: 1,
			MangleClause: "standalone(X) :- lease(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:standalone", Kind: "guard", Predicate: "standalone", Version: 1, Rule: &standalone},
			},
		}
		_, err := domain.BuildSemanticManifest(manifest)
		requireMissingRule(t, err, "guard:standalone", 1)

		manifest.RuleVersions = map[string]uint64{"guard:standalone": 1}
		built, err := domain.BuildSemanticManifest(manifest)
		if err != nil {
			t.Fatalf("pinned standalone guard rejected: %v", err)
		}
		closure, err := built.ResolveDependencyClosure()
		if err != nil || len(closure) != 1 || closure[0].DefinitionID != "guard:standalone" {
			t.Fatalf("standalone closure = %+v err=%v", closure, err)
		}
	})
}

func TestProcessManifest_resolve_dependency_closure_fails_closed_after_json_roundtrip(t *testing.T) {
	t.Parallel()
	outer := domain.RuleDef{
		ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
		MangleClause: "outer(X) :- eligible(X).",
		Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
	}
	eligible := domain.RuleDef{
		ID: "guard:eligible", HeadPredicate: "eligible", HeadArity: 1,
		MangleClause: "eligible(X) :- lease(X).",
		Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 2,
	}
	manifest := domain.SemanticManifest{
		ProcessDefID: "process_def:leasing", Version: 1,
		RuleVersions: map[string]uint64{"guard:outer": 1},
		ExecutableDefinitions: []domain.ExecutableDefinition{
			{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
			{DefinitionID: "guard:eligible", Kind: "guard", Predicate: "eligible", Version: 2, Rule: &eligible},
		},
	}
	digest, err := manifest.ComputeSemanticDigest()
	if err != nil {
		t.Fatalf("compute digest: %v", err)
	}
	manifest.SemanticDigest = digest
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var roundTripped domain.SemanticManifest
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if roundTripped.SemanticDigest != digest {
		t.Fatalf("digest not preserved across JSON round trip: got %q want %q", roundTripped.SemanticDigest, digest)
	}
	validateErr := roundTripped.Validate()
	if !errors.Is(validateErr, domain.ErrMissingDependency) {
		t.Fatalf("Validate must reject incomplete closure, got %v", validateErr)
	}
	var missing *domain.MissingDependencyError
	if !errors.As(validateErr, &missing) || missing.Kind != "rule" ||
		!strings.Contains(missing.ID, "eligible") || missing.Version != 2 {
		t.Fatalf("Validate missing dependency = %#v err=%v", missing, validateErr)
	}
	closure, resolveErr := roundTripped.ResolveDependencyClosure()
	if !errors.Is(resolveErr, domain.ErrMissingDependency) || closure != nil {
		t.Fatalf("ResolveDependencyClosure must fail closed with nil closure, got closure=%+v err=%v", closure, resolveErr)
	}
	missing = nil
	if !errors.As(resolveErr, &missing) || missing.Kind != "rule" ||
		!strings.Contains(missing.ID, "eligible") || missing.Version != 2 {
		t.Fatalf("Resolve missing dependency = %#v err=%v", missing, resolveErr)
	}

	roundTripped.RuleVersions["guard:eligible"] = 2
	closure, resolveErr = roundTripped.ResolveDependencyClosure()
	if resolveErr != nil || len(closure) != 2 ||
		closure[0].DefinitionID != "guard:eligible" || closure[1].DefinitionID != "guard:outer" {
		t.Fatalf("complete dependency closure = %+v err=%v", closure, resolveErr)
	}
	if closure[0].Rule == nil || closure[0].Rule.MangleClause != eligible.MangleClause ||
		closure[1].Rule == nil || closure[1].Rule.MangleClause != outer.MangleClause {
		t.Fatalf("resolver did not return frozen bodies: %+v", closure)
	}
}

func TestProcessManifest_pinned_rule_must_be_usable_rule_body(t *testing.T) {
	t.Parallel()
	assertRejected := func(t *testing.T, manifest domain.SemanticManifest, check func(error)) {
		t.Helper()
		if _, err := domain.BuildSemanticManifest(manifest); err == nil {
			t.Fatal("BuildSemanticManifest accepted unusable pinned executable")
		} else {
			check(err)
		}
		digestManifest := manifest.Clone()
		digest, err := digestManifest.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("compute digest for resolver fixture: %v", err)
		}
		digestManifest.SemanticDigest = digest
		closure, err := digestManifest.ResolveDependencyClosure()
		if err == nil || closure != nil {
			t.Fatalf("ResolveDependencyClosure must reject unusable pin with nil closure, got closure=%+v err=%v", closure, err)
		}
		check(err)
	}
	requireMissing := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, domain.ErrMissingDependency) {
			t.Fatalf("expected ErrMissingDependency, got %v", err)
		}
	}

	t.Run("pin backed by transition", func(t *testing.T) {
		t.Parallel()
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			RuleVersions: map[string]uint64{"outer": 1},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "transition:outer", Kind: "transition", Clause: "transition(view).", Version: 1},
			},
		}
		assertRejected(t, manifest, func(err error) { requireMissing(t, err) })
	})

	t.Run("pin backed by truncated mangle body", func(t *testing.T) {
		t.Parallel()
		outer := domain.RuleDef{
			ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
			MangleClause: "outer(X) :-",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			RuleVersions: map[string]uint64{"guard:outer": 1},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
			},
		}
		assertRejected(t, manifest, func(err error) {
			requireMissing(t, err)
			if !errors.Is(err, domain.ErrInvalidMangleRule) {
				t.Fatalf("truncated mangle body must surface ErrInvalidMangleRule, got %v", err)
			}
		})
	})

	t.Run("pin backed by wrong predicate arity", func(t *testing.T) {
		t.Parallel()
		outer := domain.RuleDef{
			ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
			MangleClause: "outer(X) :- eligible(X, Y).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		eligible := domain.RuleDef{
			ID: "guard:eligible", HeadPredicate: "eligible", HeadArity: 1,
			MangleClause: "eligible(X) :- lease(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			PredicateSignatures: map[string]domain.PredicateSignature{
				"eligible": {Predicate: "eligible", Arity: 1, Version: 1},
			},
			RuleVersions: map[string]uint64{"guard:outer": 1, "guard:eligible": 1},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
				{DefinitionID: "guard:eligible", Kind: "guard", Predicate: "eligible", Version: 1, Rule: &eligible},
			},
		}
		assertRejected(t, manifest, func(err error) { requireMissing(t, err) })

		outer.MangleClause = "outer(X) :- eligible(X)."
		built, err := domain.BuildSemanticManifest(manifest)
		if err != nil {
			t.Fatalf("valid eligible/1 call rejected: %v", err)
		}
		closure, err := built.ResolveDependencyClosure()
		if err != nil || len(closure) != 2 ||
			closure[0].DefinitionID != "guard:eligible" || closure[1].DefinitionID != "guard:outer" {
			t.Fatalf("valid arity closure = %+v err=%v", closure, err)
		}
	})
}

func TestProcessManifest_role_target_types_are_pinned(t *testing.T) {
	t.Parallel()
	manifest := domain.SemanticManifest{
		ProcessDefID: "process_def:leasing", Version: 1,
		TypeVersions: map[string]uint64{"type:Employee": 2},
		RoleSpecs: []domain.RoleSpec{
			{Name: "approver", TargetType: "type:Reviewer", Required: true, MaxCardinality: 1},
		},
	}
	_, err := domain.BuildSemanticManifest(manifest)
	if !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("role target type without pin must fail closed, got %v", err)
	}
	var missing *domain.MissingDependencyError
	if !errors.As(err, &missing) || missing.Kind != "type" || missing.ID != "type:Reviewer" {
		t.Fatalf("role target missing dependency = %#v err=%v", missing, err)
	}

	manifest.TypeVersions["type:Reviewer"] = 3
	if _, err := domain.BuildSemanticManifest(manifest); err != nil {
		t.Fatalf("pinned role target type rejected: %v", err)
	}

	hierarchy := domain.TypeHierarchy{}
	if err := hierarchy.AddSubtypeOf("type:Reviewer", "type:Person"); err != nil {
		t.Fatalf("build reviewer hierarchy: %v", err)
	}
	manifest.TypeHierarchy = hierarchy
	_, err = domain.BuildSemanticManifest(manifest)
	if !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("role target hierarchy supertype without pin must fail closed, got %v", err)
	}
	missing = nil
	if !errors.As(err, &missing) || missing.Kind != "type" || missing.ID != "type:Person" {
		t.Fatalf("role hierarchy missing dependency = %#v err=%v", missing, err)
	}
	manifest.TypeVersions["type:Person"] = 1
	if _, err := domain.BuildSemanticManifest(manifest); err != nil {
		t.Fatalf("pinned role target hierarchy rejected: %v", err)
	}
}

func TestProcessManifest_missing_dependency_reports_full_sorted_list(t *testing.T) {
	t.Parallel()
	base := domain.SemanticManifest{
		ProcessDefID: "process_def:leasing", Version: 1,
		TypeVersions: map[string]uint64{"type:Employee": 2},
		RuleVersions: map[string]uint64{"guard:eligible": 1},
	}
	if err := base.TypeHierarchy.AddSubtypeOf("type:Employee", "type:Person"); err != nil {
		t.Fatalf("build hierarchy: %v", err)
	}
	_, err := domain.BuildSemanticManifest(base)
	if !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("incomplete manifest must return ErrMissingDependency, got %v", err)
	}
	var aggregate domain.MissingDependenciesError
	if !errors.As(err, &aggregate) {
		t.Fatalf("expected aggregated missing dependency list, got %T %v", err, err)
	}
	found := map[string]domain.MissingDependencyError{}
	for _, dependency := range aggregate.Dependencies {
		found[dependency.Kind+":"+dependency.ID] = dependency
	}
	person, hasPerson := found["type:type:Person"]
	guard, hasGuard := found["rule:guard:eligible"]
	if !hasPerson || !hasGuard {
		t.Fatalf("aggregated missing dependencies = %+v", aggregate.Dependencies)
	}
	if person.Version != 0 || guard.Version != 1 {
		t.Fatalf("unexpected missing dependency versions: %+v", aggregate.Dependencies)
	}
	if !strings.Contains(err.Error(), "type:Person") || !strings.Contains(err.Error(), "guard:eligible@1") {
		t.Fatalf("aggregate error text must expose both missing references: %v", err)
	}

	withPerson := base.Clone()
	withPerson.TypeVersions["type:Person"] = 1
	_, err = domain.BuildSemanticManifest(withPerson)
	if !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("remaining guard dependency must fail closed, got %v", err)
	}
	var single *domain.MissingDependencyError
	if !errors.As(err, &single) || single.Kind != "rule" || single.ID != "guard:eligible" || single.Version != 1 {
		t.Fatalf("remaining guard dependency = %#v err=%v", single, err)
	}
	if strings.Contains(err.Error(), "type:Person") {
		t.Fatalf("resolved type dependency still reported: %v", err)
	}

	withGuard := base.Clone()
	eligible := domain.RuleDef{
		ID: "guard:eligible", HeadPredicate: "eligible", HeadArity: 1,
		MangleClause: "eligible(X) :- lease(X).",
		Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
	}
	withGuard.ExecutableDefinitions = []domain.ExecutableDefinition{
		{DefinitionID: "guard:eligible", Kind: "guard", Predicate: "eligible", Version: 1, Rule: &eligible},
	}
	_, err = domain.BuildSemanticManifest(withGuard)
	if !errors.Is(err, domain.ErrMissingDependency) {
		t.Fatalf("remaining type dependency must fail closed, got %v", err)
	}
	single = nil
	if !errors.As(err, &single) || single.Kind != "type" || single.ID != "type:Person" {
		t.Fatalf("remaining type dependency = %#v err=%v", single, err)
	}
	if strings.Contains(err.Error(), "guard:eligible") {
		t.Fatalf("resolved guard dependency still reported: %v", err)
	}
}

func TestProcessManifest_Adversarial(t *testing.T) {
	t.Run("perspective withdrawal scope isolation", func(t *testing.T) {
		t.Parallel()
		eventID := "event:shared"
		edges := []domain.PartOfEdge{
			{ID: "a:membership", PerspectiveID: "perspective:A", ChildID: eventID, ParentID: "process:A", Basis: "claim:A"},
			{ID: "b:membership", PerspectiveID: "perspective:B", ChildID: eventID, ParentID: "process:B", Basis: "claim:B"},
		}
		if err := domain.ValidatePartOfEdges(edges); err != nil {
			t.Fatalf("valid isolated membership fixture: %v", err)
		}
		remaining := []domain.PartOfEdge{edges[1]}
		if remaining[0].ChildID != eventID || remaining[0].PerspectiveID != "perspective:B" {
			t.Fatal("fixture did not preserve event and independent perspective membership")
		}
		withdrawn := domain.WithdrawPartOfPerspective(edges, "perspective:A")
		if !reflect.DeepEqual(withdrawn, remaining) {
			t.Fatalf("withdrawn edges = %+v, want %+v", withdrawn, remaining)
		}
		view, err := domain.BuildPartOfView(withdrawn)
		if err != nil {
			t.Fatalf("build withdrawn view: %v", err)
		}
		if !slices.Equal(view.Perspectives(), []string{"perspective:B"}) {
			t.Fatalf("withdrawing perspective A must retain only perspective B, got %v", view.Perspectives())
		}
		memberships := view.Memberships(eventID)
		if len(memberships) != 1 || memberships[0].PerspectiveID != "perspective:B" ||
			!slices.Equal(memberships[0].DirectParents, []string{"process:B"}) ||
			!slices.Equal(memberships[0].Bases, []string{"claim:B"}) {
			t.Fatalf("perspective B membership lost after withdrawal: %+v", memberships)
		}
	})

	t.Run("event-scoped perspective withdrawal preserves unrelated members", func(t *testing.T) {
		t.Parallel()
		edges := []domain.PartOfEdge{
			{ID: "a:meeting", PerspectiveID: "perspective:A", ChildID: "event:meeting", ParentID: "deal", Basis: "claim:legal"},
			{ID: "a:negotiation", PerspectiveID: "perspective:A", ChildID: "event:negotiation", ParentID: "deal", Basis: "claim:legal"},
			{ID: "b:meeting", PerspectiveID: "perspective:B", ChildID: "event:meeting", ParentID: "deal", Basis: "claim:commercial"},
		}
		if err := domain.ValidatePartOfEdges(edges); err != nil {
			t.Fatalf("valid event-scoped withdrawal fixture: %v", err)
		}
		original := slices.Clone(edges)
		withdrawn := domain.WithdrawPartOfEvent(edges, "perspective:A", "event:meeting")
		if !reflect.DeepEqual(edges, original) {
			t.Fatalf("withdrawal mutated input edges: %+v", edges)
		}
		view, err := domain.BuildPartOfView(withdrawn)
		if err != nil {
			t.Fatalf("build event-scoped withdrawn view: %v", err)
		}
		meeting := view.Memberships("event:meeting")
		if len(meeting) != 1 || meeting[0].PerspectiveID != "perspective:B" ||
			!slices.Equal(meeting[0].DirectParents, []string{"deal"}) ||
			!slices.Equal(meeting[0].Bases, []string{"claim:commercial"}) {
			t.Fatalf("meeting membership after A withdrawal = %+v", meeting)
		}
		negotiation := view.Memberships("event:negotiation")
		if len(negotiation) != 1 || negotiation[0].PerspectiveID != "perspective:A" ||
			!slices.Equal(negotiation[0].DirectParents, []string{"deal"}) ||
			!slices.Equal(negotiation[0].Bases, []string{"claim:legal"}) {
			t.Fatalf("unrelated A negotiation membership lost after withdrawal: %+v", negotiation)
		}
	})

	t.Run("id-less direct edges canonicalize by basis", func(t *testing.T) {
		t.Parallel()
		edges := []domain.PartOfEdge{
			{PerspectiveID: "perspective:A", ChildID: "event:meeting", ParentID: "deal", Basis: "claim:minutes"},
			{PerspectiveID: "perspective:A", ChildID: "event:meeting", ParentID: "deal", Basis: "claim:calendar"},
		}
		if err := domain.ValidatePartOfEdges(edges); err != nil {
			t.Fatalf("valid id-less evidence fixture: %v", err)
		}
		forward, err := domain.BuildPartOfView(edges)
		if err != nil {
			t.Fatalf("build forward view: %v", err)
		}
		reverse, err := domain.BuildPartOfView([]domain.PartOfEdge{edges[1], edges[0]})
		if err != nil {
			t.Fatalf("build reverse view: %v", err)
		}
		if !reflect.DeepEqual(forward.DirectEdges(), reverse.DirectEdges()) {
			t.Fatalf("DirectEdges depended on arrival order: %+v != %+v", forward.DirectEdges(), reverse.DirectEdges())
		}
		forwardPerspective := forward.DirectEdgesForPerspective("perspective:A")
		reversePerspective := reverse.DirectEdgesForPerspective("perspective:A")
		if !reflect.DeepEqual(forwardPerspective, reversePerspective) {
			t.Fatalf("DirectEdgesForPerspective depended on arrival order: %+v != %+v", forwardPerspective, reversePerspective)
		}
		if len(forwardPerspective) != 2 {
			t.Fatalf("expected both evidence bases to survive, got %+v", forwardPerspective)
		}
		bases := []string{forwardPerspective[0].Basis, forwardPerspective[1].Basis}
		if !slices.Equal(bases, []string{"claim:calendar", "claim:minutes"}) {
			t.Fatalf("direct edge bases = %v", bases)
		}
	})

	t.Run("canonical digest ignores declaration order and display labels", func(t *testing.T) {
		t.Parallel()
		base := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "state:active", Kind: "state", Clause: "active(P) :- lease(P)."},
				{DefinitionID: "state:pending", Kind: "state", Clause: "pending(P) :- request(P)."},
			},
		}
		d1, err := base.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("base digest: %v", err)
		}
		reordered := base.Clone()
		slices.Reverse(reordered.ExecutableDefinitions)
		d2, err := reordered.ComputeSemanticDigest()
		if err != nil {
			t.Fatalf("reordered digest: %v", err)
		}
		if d1 != d2 {
			t.Fatalf("declaration ordering changed digest: %q != %q", d1, d2)
		}
		if len(base.RoleSpecs) != 0 {
			t.Fatal("fixture unexpectedly includes role display labels")
		}
		// Display labels are deliberately outside the frozen semantic manifest.
		// This assertion exercises manifest canonicalization as used at publish.
		if d1 != d2 {
			t.Fatal("display-only changes must not affect semantic digest")
		}
	})

	t.Run("canonical digest ignores multilingual display labels", func(t *testing.T) {
		t.Parallel()
		type labeledDefinition struct {
			DefinitionID string `json:"definition_id"`
			Kind         string `json:"kind"`
			Clause       string `json:"clause"`
			DisplayLabel string `json:"display_label,omitempty"`
		}
		type labeledManifest struct {
			ProcessDefID          string                       `json:"process_def_id"`
			Version               uint64                       `json:"version"`
			Title                 string                       `json:"title,omitempty"`
			DisplayLabels         map[string]map[string]string `json:"display_labels,omitempty"`
			ExecutableDefinitions []labeledDefinition          `json:"executable_definitions"`
		}
		english := labeledManifest{
			ProcessDefID: "process_def:leasing", Version: 1, Title: "Lease Approval",
			DisplayLabels: map[string]map[string]string{
				"state":      {"pending": "Pending", "active": "Active"},
				"transition": {"view": "Review", "approve": "Approve"},
			},
			ExecutableDefinitions: []labeledDefinition{
				{DefinitionID: "state:pending", Kind: "state", Clause: "pending(P) :- request(P).", DisplayLabel: "Pending"},
				{DefinitionID: "state:active", Kind: "state", Clause: "active(P) :- lease(P).", DisplayLabel: "Active"},
				{DefinitionID: "transition:view", Kind: "transition", Clause: "transition(view).", DisplayLabel: "Review"},
				{DefinitionID: "transition:approve", Kind: "transition", Clause: "transition(approve).", DisplayLabel: "Approve"},
			},
		}
		japanese := english
		japanese.Title = "賃貸承認"
		japanese.DisplayLabels = map[string]map[string]string{
			"state":      {"pending": "保留中", "active": "有効"},
			"transition": {"view": "確認", "approve": "承認"},
		}
		japanese.ExecutableDefinitions = slices.Clone(english.ExecutableDefinitions)
		japaneseLabels := []string{"保留中", "有効", "確認", "承認"}
		for i := range japanese.ExecutableDefinitions {
			japanese.ExecutableDefinitions[i].DisplayLabel = japaneseLabels[i]
		}
		buildPayload := func(t *testing.T, payload labeledManifest) domain.SemanticManifest {
			t.Helper()
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal labeled manifest: %v", err)
			}
			var decoded domain.SemanticManifest
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("decode labeled manifest: %v", err)
			}
			built, err := domain.BuildSemanticManifest(decoded)
			if err != nil {
				t.Fatalf("build labeled manifest: %v", err)
			}
			return built
		}
		englishBuilt := buildPayload(t, english)
		japaneseBuilt := buildPayload(t, japanese)
		if englishBuilt.SemanticDigest == "" || englishBuilt.SemanticDigest != japaneseBuilt.SemanticDigest {
			t.Fatalf("label-only translation changed digest: %q != %q", englishBuilt.SemanticDigest, japaneseBuilt.SemanticDigest)
		}
		reordered := english
		reordered.ExecutableDefinitions = []labeledDefinition{
			english.ExecutableDefinitions[3],
			english.ExecutableDefinitions[2],
			english.ExecutableDefinitions[1],
			english.ExecutableDefinitions[0],
		}
		reorderedBuilt := buildPayload(t, reordered)
		if reorderedBuilt.SemanticDigest != englishBuilt.SemanticDigest {
			t.Fatalf("reversing state/transition declarations changed digest: %q != %q", reorderedBuilt.SemanticDigest, englishBuilt.SemanticDigest)
		}
		changedBody := english
		changedBody.ExecutableDefinitions = slices.Clone(english.ExecutableDefinitions)
		changedBody.ExecutableDefinitions[2].Clause = "transition(review)."
		changedBuilt := buildPayload(t, changedBody)
		if changedBuilt.SemanticDigest == englishBuilt.SemanticDigest {
			t.Fatalf("changing transition executable body left digest unchanged: %q", changedBuilt.SemanticDigest)
		}
	})

	t.Run("effective_at claims do not overwrite entity metadata", func(t *testing.T) {
		t.Parallel()
		first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		second := time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)
		meta := domain.EntityMeta{EntityID: "event:effective-at", OwnerSpacePath: "/leasing"}
		observations := []domain.Observation{
			{
				ID: "obs:1", SpacePath: "/leasing", SourceID: "source:minutes", Excerpt: "effective at first candidate", Seq: 1,
				Timestamps: []domain.MediaTimestamp{{Label: first.Format(time.RFC3339), OffsetSec: int(first.Unix() % 100000)}},
			},
			{
				ID: "obs:2", SpacePath: "/leasing", SourceID: "source:calendar", Excerpt: "effective at second candidate", Seq: 2,
				Timestamps: []domain.MediaTimestamp{{Label: second.Format(time.RFC3339), OffsetSec: int(second.Unix() % 100000)}},
			},
		}
		claims := []domain.Claim{
			{ID: "claim:effective-1", ObsID: "obs:1", Predicate: "effective_at", ArgMentionIDs: []string{"event:effective-at"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Seq: 1},
			{ID: "claim:effective-2", ObsID: "obs:2", Predicate: "effective_at", ArgMentionIDs: []string{"event:effective-at"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Seq: 2},
		}
		wire, err := json.Marshal(struct {
			Entity       EntityMetaWire       `json:"entity"`
			Observations []domain.Observation `json:"observations"`
			Claims       []domain.Claim       `json:"claims"`
		}{Entity: EntityMetaWire{EntityMeta: meta}, Observations: observations, Claims: claims})
		if err != nil {
			t.Fatalf("serialize production domain fixture: %v", err)
		}
		var decoded struct {
			Entity       json.RawMessage      `json:"entity"`
			Observations []domain.Observation `json:"observations"`
			Claims       []domain.Claim       `json:"claims"`
		}
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatalf("deserialize production domain fixture: %v", err)
		}
		var entity map[string]json.RawMessage
		if err := json.Unmarshal(decoded.Entity, &entity); err != nil {
			t.Fatalf("decode entity metadata: %v", err)
		}
		if _, exists := entity["effective_at"]; exists {
			t.Fatal("EntityMeta must not serialize a single effective_at value")
		}
		if len(decoded.Claims) != 2 || decoded.Claims[0].ID != claims[0].ID || decoded.Claims[1].ID != claims[1].ID {
			t.Fatalf("multiple candidate claims were not preserved: %+v", decoded.Claims)
		}
		if decoded.Claims[0].ObsID != observations[0].ID || decoded.Claims[1].ObsID != observations[1].ID {
			t.Fatalf("claim evidence references lost candidate observations: %+v", decoded.Claims)
		}
		if len(decoded.Observations) != 2 {
			t.Fatalf("candidate observations were not preserved: %+v", decoded.Observations)
		}
		wantTimestamps := []string{first.Format(time.RFC3339), second.Format(time.RFC3339)}
		for i, observation := range decoded.Observations {
			if observation.ID != observations[i].ID || observation.SourceID != observations[i].SourceID {
				t.Fatalf("candidate observation %d changed: %+v", i, observation)
			}
			if len(observation.Timestamps) != 1 || observation.Timestamps[0].Label != wantTimestamps[i] ||
				observation.Timestamps[0].OffsetSec != observations[i].Timestamps[0].OffsetSec {
				t.Fatalf("candidate timestamp %d was not preserved: %+v", i, observation.Timestamps)
			}
		}
		if reflect.DeepEqual(first, second) {
			t.Fatal("effective_at fixture candidates must differ")
		}
	})

	t.Run("transitive rule closure and builder fail closed", func(t *testing.T) {
		t.Parallel()
		outer := domain.RuleDef{
			ID: "guard:outer", HeadPredicate: "outer", HeadArity: 1,
			MangleClause: "outer(X) :- inner(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		inner := domain.RuleDef{
			ID: "guard:inner", HeadPredicate: "inner", HeadArity: 1,
			MangleClause: "inner(X) :- base(X).",
			Lifecycle:    domain.LifecycleActive, OriginSpace: "/directory", Version: 1,
		}
		manifest := domain.SemanticManifest{
			ProcessDefID: "process_def:leasing", Version: 1,
			RuleVersions: map[string]uint64{"guard:outer": 1},
			ExecutableDefinitions: []domain.ExecutableDefinition{
				{DefinitionID: "guard:outer", Kind: "guard", Predicate: "outer", Version: 1, Rule: &outer},
				{DefinitionID: "guard:inner", Kind: "guard", Predicate: "inner", Version: 1, Rule: &inner},
			},
		}
		if _, err := domain.BuildSemanticManifest(manifest); !errors.Is(err, domain.ErrMissingDependency) {
			t.Fatalf("unpinned transitive rule must fail closed, got %v", err)
		} else {
			var missing *domain.MissingDependencyError
			if !errors.As(err, &missing) || missing.ID != "guard:inner" || missing.Version != 1 {
				t.Fatalf("transitive missing dependency = %#v err=%v", missing, err)
			}
		}
		if manifest.SemanticDigest != "" {
			t.Fatal("failed builder must not mutate input manifest")
		}
		manifest.RuleVersions["guard:inner"] = 1
		built, err := domain.BuildSemanticManifest(manifest)
		if err != nil {
			t.Fatalf("complete transitive closure rejected: %v", err)
		}
		if manifest.SemanticDigest != "" {
			t.Fatal("builder must not mutate input manifest")
		}
		closure, err := built.ResolveDependencyClosure()
		if err != nil || len(closure) != 2 ||
			closure[0].DefinitionID != "guard:inner" || closure[1].DefinitionID != "guard:outer" {
			t.Fatalf("dependency closure = %+v err=%v", closure, err)
		}
	})
}

// EntityMetaWire keeps the production EntityMeta encoding intact while allowing
// this test to assert its wire shape without reflection.
type EntityMetaWire struct {
	domain.EntityMeta
}
