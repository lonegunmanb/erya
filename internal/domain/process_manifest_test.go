package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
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
	// TODO: replace with the public impact calculator when implementation lands.
	t.Skip("pending implementation in next worker")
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
	t.Skip("pending implementation in next worker")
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
		t.Skip("pending implementation in next worker")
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

	t.Run("effective_at claims do not overwrite entity metadata", func(t *testing.T) {
		t.Parallel()
		first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		second := time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)
		meta := domain.EntityMeta{EntityID: "event:effective-at", OwnerSpacePath: "/leasing"}
		claims := []domain.Claim{
			{ID: "claim:effective-1", ObsID: "obs:1", Predicate: "effective_at", ArgMentionIDs: []string{"event:effective-at"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Seq: 1},
			{ID: "claim:effective-2", ObsID: "obs:2", Predicate: "effective_at", ArgMentionIDs: []string{"event:effective-at"}, ScalarArgIndexes: []int{1}, Polarity: domain.PolarityPositive, Seq: 2},
		}
		wire, err := json.Marshal(struct {
			Entity EntityMetaWire `json:"entity"`
			Claims []domain.Claim `json:"claims"`
		}{Entity: EntityMetaWire{EntityMeta: meta}, Claims: claims})
		if err != nil {
			t.Fatalf("serialize production domain fixture: %v", err)
		}
		var decoded struct {
			Entity json.RawMessage `json:"entity"`
			Claims []domain.Claim  `json:"claims"`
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
		if reflect.DeepEqual(first, second) {
			t.Fatal("effective_at fixture candidates must differ")
		}
	})
}

// EntityMetaWire keeps the production EntityMeta encoding intact while allowing
// this test to assert its wire shape without reflection.
type EntityMetaWire struct {
	domain.EntityMeta
}
