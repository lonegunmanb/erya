package domain_test

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	lease055A = "lease:301"
	lease055B = "lease:302"
	view055A  = "event:带看/301"
	view055B  = "event:带看/301/second"
	view055   = "viewing"
	sales055  = "sales"
	pay055    = "payment"
)

type process055Instance struct {
	id     string
	states map[string]string
}
type process055Delivery struct{ id, kind string }
type process055Rule struct {
	id, dimension, from, to, eventKind string
	match, comparison, external        string
}
type process055Input struct {
	manifest      domain.SemanticManifest
	partOf        domain.PartOfView
	facts         domain.EvalSnapshot
	coverage      domain.InputCoverage
	instances     []process055Instance
	deliveries    []process055Delivery
	rules         []process055Rule
	perspectiveID string
	exclusions    []domain.StaticExclusionProof
}

// These fields describe test observations, not a required production API shape.
type process055Result struct {
	projections      []domain.TransitionProjection
	truth            map[string]domain.GuardTruth
	candidates       []string
	confirmed        []domain.BaselineFact
	disputedClaimIDs []string
	conflict         bool
}

func evaluateProcess055(t *testing.T, input process055Input) process055Result {
	t.Helper()
	if len(input.deliveries) == 0 || len(input.rules) == 0 || len(input.instances) == 0 || input.manifest.SemanticDigest == "" {
		t.Fatal("process fixture is missing a delivery, transition, instance, or frozen manifest")
	}
	instances := make([]domain.ProcessInstance, 0, len(input.instances))
	for _, instance := range input.instances {
		instances = append(instances, domain.ProcessInstance{ID: instance.id, States: instance.states})
	}
	events := make([]domain.ProcessEvent, 0, len(input.deliveries))
	for _, delivery := range input.deliveries {
		events = append(events, domain.ProcessEvent{ID: delivery.id, Kind: delivery.kind})
	}
	transitions := make([]domain.ProcessTransitionSpec, 0, len(input.rules))
	for _, rule := range input.rules {
		transitions = append(transitions, domain.ProcessTransitionSpec{
			ID:          rule.id,
			Dimension:   rule.dimension,
			FromState:   rule.from,
			ToState:     rule.to,
			EventKind:   rule.eventKind,
			MatchClause: rule.match,
			Comparison:  rule.comparison,
			GuardRuleID: rule.external,
		})
	}
	got, err := domain.EvaluateProcess(domain.ProcessEvalInput{
		Manifest:         input.manifest,
		Facts:            input.facts,
		PartOf:           input.partOf,
		Coverage:         input.coverage,
		Instances:        instances,
		Events:           events,
		Transitions:      transitions,
		PerspectiveID:    input.perspectiveID,
		StaticExclusions: input.exclusions,
	})
	if err != nil {
		t.Fatalf("evaluate process: %v", err)
	}
	disputed := make([]string, 0, len(got.DisputedRootObsIDs))
	for _, root := range got.DisputedRootObsIDs {
		disputed = append(disputed, "claim:"+strings.TrimPrefix(root, "obs:"))
	}
	return process055Result{
		projections:      got.Projections,
		truth:            got.GuardTruth,
		candidates:       got.HeldCandidates,
		confirmed:        got.ConfirmedFacts,
		disputedClaimIDs: disputed,
		conflict:         got.Conflict,
	}
}

func process055ViewingRule() process055Rule {
	return process055Rule{id: "first-viewing", dimension: sales055, from: "scheduled", to: "viewed", eventKind: view055, match: "#match:customer,property"}
}

func process055Lease(id string) process055Instance {
	return process055Instance{id: id, states: map[string]string{sales055: "scheduled", pay055: "unpaid"}}
}

func process055Roles(subject, property, salesperson string) []domain.RoleFact {
	return []domain.RoleFact{
		domain.NewRoleFact(subject, "customer", "person:王先生"),
		domain.NewRoleFact(subject, "property", property),
		domain.NewRoleFact(subject, "salesperson", salesperson),
	}
}

func process055Memberships(t *testing.T, parent string, events ...string) domain.PartOfView {
	t.Helper()
	var edges []domain.PartOfEdge
	for _, event := range events {
		edges = append(edges, domain.PartOfEdge{ChildID: event, ParentID: parent, PerspectiveID: "leasing", Basis: "booked visit"})
	}
	view, err := domain.BuildPartOfView(edges)
	if err != nil {
		t.Fatalf("build part_of view: %v", err)
	}
	for _, event := range events {
		if got := view.Ancestors("leasing", event); !slices.Equal(got, []string{parent}) {
			t.Fatalf("part_of(%q) = %v, want only %q", event, got, parent)
		}
	}
	return view
}

func process055RuleDef(head, clause string) domain.RuleDef {
	return domain.RuleDef{ID: "rule:" + head, HeadPredicate: head, HeadArity: 1, MangleClause: clause, Lifecycle: domain.LifecycleActive, OriginSpace: "/general", Version: 1}
}

func process055Manifest(t *testing.T, guards ...domain.RuleDef) domain.SemanticManifest {
	t.Helper()
	manifest := domain.SemanticManifest{
		ProcessDefID: "process:lease", Version: 7,
		RoleSpecs: []domain.RoleSpec{
			{Name: "customer", Required: true, MaxCardinality: 1},
			{Name: "property", Required: true, MaxCardinality: 1},
			{Name: "salesperson", Required: true, MaxCardinality: 1},
		},
		RuleVersions: make(map[string]uint64, len(guards)),
	}
	for _, guard := range guards {
		manifest.RuleVersions[guard.ID] = guard.Version
		manifest.ExecutableDefinitions = append(manifest.ExecutableDefinitions, domain.ExecutableDefinition{
			DefinitionID: guard.ID, Kind: "guard", Predicate: guard.HeadPredicate, Rule: &guard, Version: guard.Version,
		})
	}
	manifest, err := domain.BuildSemanticManifest(manifest)
	if err != nil {
		t.Fatalf("build frozen manifest: %v", err)
	}
	return manifest
}

func process055PinnedGuard(t *testing.T, manifest domain.SemanticManifest, want domain.RuleDef) domain.RuleDef {
	t.Helper()
	pinned, ok := manifest.ResolveExecutableDefinition(want.ID)
	if !ok || pinned.Rule == nil || pinned.Rule.ID != want.ID || pinned.Version != want.Version ||
		pinned.Rule.MangleClause != want.MangleClause || pinned.Rule.HeadPredicate != want.HeadPredicate {
		t.Fatalf("manifest did not pin guard %q at version %d: %+v", want.ID, want.Version, pinned)
	}
	return *pinned.Rule
}

func process055Ontology(rules ...domain.RuleDef) domain.EffectiveOntology {
	onto := ev012Ontology(rules...)
	for name, arity := range map[string]int{
		"role": 3, "completed": 2, "left_eligible": 2, "right_eligible": 2, "verification": 2, "confirmed_completed": 1,
	} {
		roles := []domain.RoleDef{{Name: "subject", EntityKind: "string"}, {Name: "value", EntityKind: "string"}, {Name: "target", EntityKind: "string"}}
		onto.Terms[name] = domain.TermDef{Name: name, Kind: domain.TermPredicate, Roles: roles[:arity], Lifecycle: domain.LifecycleActive, Version: 1}
	}
	return onto
}

func process055Snapshot(t *testing.T, manifest domain.SemanticManifest, onto domain.EffectiveOntology, ledger domain.SpaceLedger, roles []domain.RoleFact, seq uint64) domain.EvalSnapshot {
	t.Helper()
	var baseline []domain.BaselineFact
	if len(roles) > 0 {
		if err := domain.ValidateRoleFacts(manifest.TypeHierarchy, roles, manifest.RoleSpecs); err != nil {
			t.Fatalf("validate role/3 fixture: %v", err)
		}
		for _, role := range roles {
			baseline = append(baseline, domain.BaselineFact{Predicate: role.Predicate(), Args: role.Args(), RootObsIDs: []string{"obs:booking:" + role.Subject}, OriginSpace: "/general"})
		}
	}
	snap, err := domain.EvaluateSpace(onto, baseline, ledger, domain.EvalOptions{AsOfSeq: seq})
	if err != nil {
		t.Fatalf("trigger real ledger/Mangle evaluation: %v", err)
	}
	for _, role := range roles {
		process055RequireStatus(t, snap, domain.StatusSupported, role.Predicate(), role.Args()...)
	}
	return snap
}

func process055RequireStatus(t *testing.T, snap domain.EvalSnapshot, want domain.EpistemicStatus, predicate string, args ...string) domain.GroundedFact {
	t.Helper()
	got := domain.QueryFactStatus(snap, predicate, args...)
	if got.Status != want {
		t.Fatalf("%s%q = %s, want %s", predicate, args, got.Status, want)
	}
	return got
}

func process055Claim(t *testing.T, ledger domain.SpaceLedger, onto domain.EffectiveOntology, id, event, predicate, value string, polarity domain.Polarity, seq uint64) domain.SpaceLedger {
	t.Helper()
	obs := "obs:" + id
	ledger = ev012Observation(t, ledger, obs, domain.SourceFirsthandWitness, nil, seq)
	return ev012Claim(t, ledger, onto, "claim:"+id, obs, predicate, []string{event, value}, polarity, seq)
}

func process055WantProjection(t *testing.T, projections []domain.TransitionProjection, manifest domain.SemanticManifest, instance, event string, rule process055Rule) {
	t.Helper()
	if len(projections) != 1 {
		t.Fatalf("got %d projections, want exactly one for %s/%s: %+v", len(projections), instance, rule.id, projections)
	}
	p := projections[0]
	if err := p.Validate(); err != nil {
		t.Fatalf("emitted invalid projection: %v", err)
	}
	if p.InstanceID != instance || p.ProcessDefVersion != manifest.Version || p.Dimension != rule.dimension ||
		p.RuleID != rule.id || p.EventID != event || p.PrevStateID != rule.from || p.NextStateID != rule.to || p.GuardTruth != domain.GuardTrue {
		t.Fatalf("unexpected projection %+v, want %s/%s %s: %s -> %s via %s", p, instance, event, rule.dimension, rule.from, rule.to, rule.id)
	}
}

func process055InputForView(t *testing.T, manifest domain.SemanticManifest, facts domain.EvalSnapshot, rules ...process055Rule) process055Input {
	t.Helper()
	return process055Input{
		manifest: manifest, facts: facts, partOf: process055Memberships(t, lease055A, view055A),
		coverage: domain.CompleteInputCoverage(), instances: []process055Instance{process055Lease(lease055A)},
		deliveries: []process055Delivery{{view055A, view055}}, rules: rules,
	}
}

func TestProcessEval_substitute_salesperson_with_explicit_match_succeeds(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	for _, tc := range []struct {
		name, viewingCustomer, viewingProperty, siblingProperty string
		advance                                                 bool
	}{
		{"matching_roles_unit_isolation", "person:王先生", "unit:301", "unit:302", true},
		{"linked_lease_property_mismatch", "person:王先生", "unit:302", "unit:302", false},
		{"linked_lease_customer_mismatch", "person:赵女士", "unit:301", "unit:302", false},
		{"unique_part_of_breaks_role_tie", "person:王先生", "unit:301", "unit:301", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roles := slices.Concat(
				process055Roles(lease055A, "unit:301", "person:小刘"),
				process055Roles(lease055B, tc.siblingProperty, "person:小刘"),
				[]domain.RoleFact{
					domain.NewRoleFact(view055A, "customer", tc.viewingCustomer),
					domain.NewRoleFact(view055A, "property", tc.viewingProperty),
					domain.NewRoleFact(view055A, "salesperson", "person:小王"),
				},
			)
			facts := process055Snapshot(t, manifest, process055Ontology(), domain.NewSpaceLedger(), roles, 0)
			rule := process055ViewingRule()
			in := process055InputForView(t, manifest, facts, rule)
			in.instances = append(in.instances, process055Lease(lease055B))
			got := evaluateProcess055(t, in)
			if tc.advance {
				process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
			} else if len(got.projections) != 0 {
				t.Fatalf("viewing with a mismatched #match role advanced a lease: %+v", got.projections)
			}
		})
	}
}

func TestProcessEval_transition_dedup_and_second_viewing_no_refire(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	roles := slices.Concat(
		process055Roles(lease055A, "unit:301", "person:小刘"),
		process055Roles(view055A, "unit:301", "person:小王"),
		process055Roles(view055B, "unit:301", "person:小王"),
	)
	facts := process055Snapshot(t, manifest, process055Ontology(), domain.NewSpaceLedger(), roles, 0)
	rule := process055ViewingRule()
	in := process055InputForView(t, manifest, facts, rule)
	in.partOf = process055Memberships(t, lease055A, view055A, view055B)
	in.deliveries = append(in.deliveries, process055Delivery{view055A, view055}, process055Delivery{view055B, view055})
	got := evaluateProcess055(t, in)
	process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	replay := evaluateProcess055(t, in)
	process055WantProjection(t, replay.projections, manifest, lease055A, view055A, rule)
	if replay.projections[0].DedupKey() != got.projections[0].DedupKey() {
		t.Fatal("replaying the same history changed the dedup key")
	}
}

func TestProcessEval_multi_dimension_independent_progress(t *testing.T) {
	t.Parallel()
	const signing, payment = "event:signed", "event:deposit"
	manifest := process055Manifest(t)
	roles := slices.Concat(
		process055Roles(lease055A, "unit:301", "person:小刘"),
		process055Roles(signing, "unit:301", "person:小刘"),
		process055Roles(payment, "unit:301", "person:小刘"),
	)
	sign := process055Rule{id: "sign-lease", dimension: sales055, from: "scheduled", to: "signed", eventKind: "signature"}
	pay := process055Rule{id: "receive-deposit", dimension: pay055, from: "unpaid", to: "deposit-paid", eventKind: "deposit"}
	for _, order := range []struct {
		name string
		ids  [2]string
	}{
		{"signing_then_payment", [2]string{signing, payment}},
		{"payment_then_signing", [2]string{payment, signing}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			facts := process055Snapshot(t, manifest, process055Ontology(), domain.NewSpaceLedger(), roles, 0)
			kinds := map[string]string{signing: "signature", payment: "deposit"}
			partOf := process055Memberships(t, lease055A, order.ids[:]...)
			var deliveries []process055Delivery
			for _, id := range order.ids {
				if kinds[id] == "" {
					t.Fatalf("delivery %q has no event kind", id)
				}
				deliveries = append(deliveries, process055Delivery{id, kinds[id]})
			}
			if order.ids[0] == order.ids[1] {
				t.Fatalf("ordered fixture repeats delivery %q", order.ids[0])
			}
			in := process055Input{manifest: manifest, facts: facts, partOf: partOf, deliveries: deliveries,
				coverage: domain.CompleteInputCoverage(), instances: []process055Instance{process055Lease(lease055A)}, rules: []process055Rule{sign, pay}}
			got := evaluateProcess055(t, in)
			if len(got.projections) != 2 {
				t.Fatalf("events %v must advance two dimensions: %+v", deliveries, got.projections)
			}
			projections := slices.Clone(got.projections)
			slices.SortFunc(projections, func(a, b domain.TransitionProjection) int {
				return cmp.Compare(a.Dimension, b.Dimension)
			})
			process055WantProjection(t, projections[1:], manifest, lease055A, signing, sign)
			process055WantProjection(t, projections[:1], manifest, lease055A, payment, pay)
			if projections[0].DedupKey() == projections[1].DedupKey() {
				t.Fatal("independent transitions share a dedup key")
			}
		})
	}
}

func TestProcessEval_ambiguous_two_leases_without_partof_holds_candidates(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	roles := slices.Concat(
		process055Roles(lease055A, "unit:301", "person:小刘"),
		process055Roles(lease055B, "unit:301", "person:小张"),
		process055Roles(view055A, "unit:301", "person:小王"),
	)
	facts := process055Snapshot(t, manifest, process055Ontology(), domain.NewSpaceLedger(), roles, 0)
	in := process055Input{manifest: manifest, facts: facts, partOf: process055Memberships(t, ""),
		coverage: domain.CompleteInputCoverage(), instances: []process055Instance{process055Lease(lease055B), process055Lease(lease055A)},
		deliveries: []process055Delivery{{view055A, view055}}, rules: []process055Rule{process055ViewingRule()}}
	if parents := in.partOf.Memberships(view055A); len(parents) != 0 {
		t.Fatalf("viewing unexpectedly has part_of: %v", parents)
	}
	got := evaluateProcess055(t, in)
	if len(got.projections) != 0 {
		t.Fatalf("ambiguous viewing advanced a lease: %+v", got.projections)
	}
	process055WantCandidates(t, got.candidates, lease055A, lease055B)
}

func process055WantCandidates(t *testing.T, got []string, want ...string) {
	t.Helper()
	ordered := slices.Clone(got)
	slices.Sort(ordered)
	slices.Sort(want)
	if !slices.Equal(ordered, want) {
		t.Fatalf("retained candidates = %v, want %v", ordered, want)
	}
}

func TestProcessEval_contested_completion_blocked_from_guard(t *testing.T) {
	t.Parallel()
	raw := process055RuleDef("raw_completion", `raw_completion(E) :- completed(E, "true").`)
	safe := process055RuleDef("viewing_allowed", `viewing_allowed(E) :- confirmed_completed(E).`)
	manifest := process055Manifest(t, safe)
	onto := process055Ontology(raw)
	ledger := domain.NewSpaceLedger()
	ledger = process055Claim(t, ledger, onto, "sales-reports", view055A, "completed", "true", domain.PolarityPositive, 1)
	ledger = process055Claim(t, ledger, onto, "customer-denies", view055A, "completed", "true", domain.PolarityNegative, 2)
	withdrawn, err := domain.AppendTombstone(ledger, domain.Tombstone{
		ID: "retract-sales", TargetKind: domain.TargetClaim, TargetID: "claim:sales-reports", Reason: "sales record withdrawn", Seq: 3, Author: ev012Principal(),
	})
	if err != nil {
		t.Fatalf("append withdrawal: %v", err)
	}
	withdrawn, err = domain.AppendTombstone(withdrawn, domain.Tombstone{
		ID: "retract-customer", TargetKind: domain.TargetClaim, TargetID: "claim:customer-denies", Reason: "customer record withdrawn", Seq: 3, Author: ev012Principal(),
	})
	if err != nil {
		t.Fatalf("append withdrawal: %v", err)
	}
	refuted := process055Claim(t, domain.NewSpaceLedger(), onto, "only-denial", view055A, "completed", "true", domain.PolarityNegative, 1)
	unknown := ev012Observation(t, domain.NewSpaceLedger(), "obs:unverified-repost", domain.SourceHearsayRepost, []string{"obs:unavailable"}, 1)
	unknown = ev012Claim(t, unknown, onto, "claim:repost", "obs:unverified-repost", "completed", []string{view055A, "true"}, domain.PolarityPositive, 1)
	roles := slices.Concat(process055Roles(lease055A, "unit:301", "person:小刘"), process055Roles(view055A, "unit:301", "person:小王"))
	for _, tc := range []struct {
		status   domain.EpistemicStatus
		ledger   domain.SpaceLedger
		seq      uint64
		coverage domain.InputCoverage
	}{
		{domain.StatusSupported, ledger, 1, domain.CompleteInputCoverage()},
		{domain.StatusContested, ledger, 2, domain.CompleteInputCoverage()},
		{domain.StatusRefuted, refuted, 2, domain.CompleteInputCoverage()},
		{domain.StatusWithdrawn, withdrawn, 3, domain.CompleteInputCoverage()},
		{domain.StatusUnknown, unknown, 2, domain.CompleteInputCoverage()},
		{domain.StatusSupported, ledger, 1, domain.IncompleteInputCoverage("permission-clipped view")},
	} {
		name := string(tc.status)
		if !tc.coverage.Complete {
			name += "_INCOMPLETE"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fact := process055Snapshot(t, manifest, onto, tc.ledger, roles, tc.seq)
			grounded := process055RequireStatus(t, fact, tc.status, "completed", view055A, "true")
			if tc.status == domain.StatusContested && (len(grounded.SupportingRootObsIDs) != 1 || len(grounded.RefutingRootObsIDs) != 1) {
				t.Fatalf("fixture lacks both sides of the completion dispute: %+v", grounded)
			}
			if tc.status == domain.StatusSupported {
				// Positive control for the legacy raw pathway and the temporal cut.
				process055RequireStatus(t, fact, domain.StatusSupported, "raw_completion", view055A)
			}
			rule := process055ViewingRule()
			rule.external = safe.ID
			in := process055InputForView(t, manifest, fact, rule)
			in.coverage = tc.coverage
			got := evaluateProcess055(t, in)
			wantConfirmed := tc.status == domain.StatusSupported && tc.coverage.Complete
			var confirmed bool
			for _, atom := range got.confirmed {
				if atom.Predicate != "confirmed_completed" {
					continue
				}
				if !wantConfirmed || !slices.Equal(atom.Args, []string{view055A}) || confirmed {
					t.Fatalf("unexpected confirmed completion atom: %+v", atom)
				}
				confirmed = true
			}
			if confirmed != wantConfirmed {
				t.Fatalf("confirmed_completed(%q) present = %t, want %t: %+v", view055A, confirmed, wantConfirmed, got.confirmed)
			}
			if wantConfirmed {
				process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
			} else if len(got.projections) != 0 {
				t.Fatalf("unsafe completion advanced the process: %+v", got.projections)
			}
			if tc.status == domain.StatusContested {
				if got.truth[rule.id] != domain.GuardContested {
					t.Fatalf("disputed guard truth = %q, want CONTESTED", got.truth[rule.id])
				}
				process055WantCandidates(t, got.disputedClaimIDs, "claim:sales-reports", "claim:customer-denies")
			}
		})
	}
	t.Run("legacy_raw_rule_as_only_guard", func(t *testing.T) {
		t.Parallel()
		rawManifest := process055Manifest(t, raw)
		pinned := process055PinnedGuard(t, rawManifest, raw)
		facts := process055Snapshot(t, rawManifest, process055Ontology(pinned), ledger, roles, 2)
		dispute := process055RequireStatus(t, facts, domain.StatusContested, "completed", view055A, "true")
		if !slices.Equal(dispute.SupportingRootObsIDs, []string{"obs:sales-reports"}) ||
			!slices.Equal(dispute.RefutingRootObsIDs, []string{"obs:customer-denies"}) {
			t.Fatalf("raw guard fixture lost either side of the dispute: %+v", dispute)
		}
		hit := process055RequireStatus(t, facts, domain.StatusSupported, pinned.HeadPredicate, view055A)
		if !slices.Equal(hit.TriggeredRuleIDs, []string{pinned.ID}) {
			t.Fatalf("legacy raw guard was not the source of the Mangle hit: %+v", hit)
		}
		rule := process055ViewingRule()
		rule.external = pinned.ID
		in := process055InputForView(t, rawManifest, facts, rule)
		got := evaluateProcess055(t, in)
		// Rejecting the unsafe guard is also valid; it must never be TRUE or apply.
		if got.truth[rule.id] == domain.GuardTrue || len(got.projections) != 0 {
			t.Fatalf("raw contested completion passed the guard: truth=%q projections=%+v", got.truth[rule.id], got.projections)
		}
	})
}

func TestProcessEval_Adversarial(t *testing.T) {
	t.Parallel()
	const (
		yes       = domain.GuardTrue
		no        = domain.GuardFalse
		unknown   = domain.GuardUnknown
		contested = domain.GuardContested
	)
	manifest := process055Manifest(t)
	left := process055ViewingRule()
	left.id, left.to, left.comparison = "left", "viewed-left", `left_eligible(E, "true")`
	right := process055ViewingRule()
	right.id, right.to, right.comparison = "right", "viewed-right", `right_eligible(E, "true")`
	left.match, right.match = "", ""
	for _, tc := range []struct {
		left, right domain.GuardTruth
		outcome     string
	}{
		{yes, yes, "conflict"}, {yes, no, "left"}, {yes, unknown, "held"}, {yes, contested, "held"},
		{no, yes, "right"}, {no, no, "none"}, {no, unknown, "none"}, {no, contested, "none"},
		{unknown, yes, "held"}, {unknown, no, "none"}, {unknown, unknown, "none"}, {unknown, contested, "none"},
		{contested, yes, "held"}, {contested, no, "none"}, {contested, unknown, "none"}, {contested, contested, "none"},
	} {
		t.Run(string(tc.left)+"_"+string(tc.right), func(t *testing.T) {
			t.Parallel()
			for _, order := range []struct {
				name  string
				rules [2]process055Rule
			}{
				{"left_first", [2]process055Rule{left, right}},
				{"right_first", [2]process055Rule{right, left}},
			} {
				t.Run(order.name, func(t *testing.T) {
					t.Parallel()
					onto := process055Ontology()
					ledger := process055BooleanEvidence(t, domain.NewSpaceLedger(), onto, "left_eligible", tc.left)
					ledger = process055BooleanEvidence(t, ledger, onto, "right_eligible", tc.right)
					facts := process055Snapshot(t, manifest, onto, ledger, nil, 2)
					process055RequireBooleanEvidence(t, facts, "left_eligible", tc.left)
					process055RequireBooleanEvidence(t, facts, "right_eligible", tc.right)
					in := process055InputForView(t, manifest, facts, order.rules[:]...)
					got := evaluateProcess055(t, in)
					process055WantCompetition(t, got, manifest, left, right, tc.left, tc.right, tc.outcome)
				})
			}
		})
	}
	t.Run("unconditional_vs_external_mangle", testProcess055ExternalGuard)
}

func process055BooleanEvidence(t *testing.T, ledger domain.SpaceLedger, onto domain.EffectiveOntology, predicate string, truth domain.GuardTruth) domain.SpaceLedger {
	t.Helper()
	switch truth {
	case domain.GuardTrue:
		return process055Claim(t, ledger, onto, predicate+"-true", view055A, predicate, "true", domain.PolarityPositive, 1)
	case domain.GuardFalse:
		return process055Claim(t, ledger, onto, predicate+"-false", view055A, predicate, "false", domain.PolarityPositive, 1)
	case domain.GuardContested:
		ledger = process055Claim(t, ledger, onto, predicate+"-true", view055A, predicate, "true", domain.PolarityPositive, 1)
		return process055Claim(t, ledger, onto, predicate+"-denial", view055A, predicate, "true", domain.PolarityNegative, 2)
	case domain.GuardUnknown:
		return ledger
	default:
		t.Fatalf("unsupported test truth %q", truth)
		return ledger
	}
}

func process055RequireBooleanEvidence(t *testing.T, facts domain.EvalSnapshot, predicate string, truth domain.GuardTruth) {
	t.Helper()
	states := map[domain.GuardTruth]domain.EpistemicStatus{
		domain.GuardTrue: domain.StatusSupported, domain.GuardFalse: domain.StatusUnknown,
		domain.GuardUnknown: domain.StatusUnknown, domain.GuardContested: domain.StatusContested,
	}
	process055RequireStatus(t, facts, states[truth], predicate, view055A, "true")
	falseStatus := domain.StatusUnknown
	if truth == domain.GuardFalse {
		falseStatus = domain.StatusSupported
	}
	process055RequireStatus(t, facts, falseStatus, predicate, view055A, "false")
}

func process055WantCompetition(t *testing.T, got process055Result, manifest domain.SemanticManifest, left, right process055Rule, wantLeft, wantRight domain.GuardTruth, outcome string) {
	t.Helper()
	if got.truth[left.id] != wantLeft || got.truth[right.id] != wantRight {
		t.Fatalf("guard truths = %v, want %s=%s and %s=%s", got.truth, left.id, wantLeft, right.id, wantRight)
	}
	if got.conflict != (outcome == "conflict") {
		t.Fatalf("conflict = %t for %s/%s, want outcome %s", got.conflict, wantLeft, wantRight, outcome)
	}
	switch outcome {
	case "left":
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, left)
	case "right":
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, right)
	default:
		if len(got.projections) != 0 {
			t.Fatalf("outcome %s unexpectedly advanced: %+v", outcome, got.projections)
		}
		if outcome == "held" {
			process055WantCandidates(t, got.candidates, left.id, right.id)
		}
	}
}

func testProcess055ExternalGuard(t *testing.T) {
	t.Parallel()
	const sibling = "event:302"
	guard := process055RuleDef("external_eligible", `external_eligible(E) :- confirmed_completed(E).`)
	manifest := process055Manifest(t, guard)
	pinned := process055PinnedGuard(t, manifest, guard)
	onto := process055Ontology()
	unconditional := process055ViewingRule()
	unconditional.id, unconditional.match = "left", ""
	external := unconditional
	external.id, external.to, external.external = "right", "reviewed", pinned.ID
	public := process055Claim(t, domain.NewSpaceLedger(), onto, "seen-sibling", sibling, "completed", "true", domain.PolarityPositive, 1)
	clipped := process055VisibleCompletion(t, public, onto, false)
	privileged := process055VisibleCompletion(t, public, onto, true)
	for _, tc := range []struct {
		name     string
		ledger   domain.SpaceLedger
		ground   domain.EpistemicStatus
		coverage domain.InputCoverage
		truth    domain.GuardTruth
		outcome  string
	}{
		{"incomplete_non_derivation", clipped, domain.StatusUnknown, domain.IncompleteInputCoverage("visibility removed target evidence"), domain.GuardUnknown, "held"},
		{"omitted_coverage_non_derivation", clipped, domain.StatusUnknown, domain.InputCoverage{}, domain.GuardUnknown, "held"},
		{"complete_non_derivation", public, domain.StatusUnknown, domain.CompleteInputCoverage(), domain.GuardFalse, "left"},
		{"privileged_complete_match", privileged, domain.StatusSupported, domain.CompleteInputCoverage(), domain.GuardTrue, "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := process055Snapshot(t, manifest, onto, tc.ledger, nil, 0)
			publicFact := process055RequireStatus(t, facts, domain.StatusSupported, "completed", sibling, "true")
			targetFact := process055RequireStatus(t, facts, tc.ground, "completed", view055A, "true")
			process055CheckExternalMangle(t, pinned, publicFact, targetFact)
			in := process055InputForView(t, manifest, facts, unconditional, external)
			in.coverage = tc.coverage
			got := evaluateProcess055(t, in)
			process055WantCompetition(t, got, manifest, unconditional, external, domain.GuardTrue, tc.truth, tc.outcome)
		})
	}
}

func process055CheckExternalMangle(t *testing.T, guard domain.RuleDef, sibling, target domain.GroundedFact) {
	t.Helper()
	// Isolate the rule from the raw ledger: feed Mangle only the expected unary projection.
	baseline := []domain.BaselineFact{{Predicate: "confirmed_completed", Args: sibling.Args[:1], RootObsIDs: sibling.SupportingRootObsIDs, OriginSpace: "/general"}}
	if target.Status == domain.StatusSupported {
		if !slices.Equal(target.SupportingRootObsIDs, []string{"obs:restricted"}) {
			t.Fatalf("target completion is not grounded solely in the vault: %+v", target)
		}
		baseline = append(baseline, domain.BaselineFact{Predicate: "confirmed_completed", Args: []string{view055A}, RootObsIDs: target.SupportingRootObsIDs, OriginSpace: "/vault"})
	}
	control, err := domain.EvaluateSpace(process055Ontology(guard), baseline, domain.NewSpaceLedger(), domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate pinned guard against confirmed facts: %v", err)
	}
	process055RequireStatus(t, control, domain.StatusSupported, guard.HeadPredicate, sibling.Args[0])
	process055RequireStatus(t, control, target.Status, guard.HeadPredicate, view055A)
}

// The existing ACL defines the caller's fact set. The process evaluator
// receives those facts and the caller's coverage decision.
func process055VisibleCompletion(t *testing.T, ledger domain.SpaceLedger, onto domain.EffectiveOntology, privileged bool) domain.SpaceLedger {
	t.Helper()
	const vaultPath, viewerPath = "/vault", "/general"
	vault := scPublicSpace(vaultPath)
	vault.VaultFence = true
	vault.UserGrants = map[string]domain.PermissionMask{"user:auditor": domain.PermRead}
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), viewerPath: scPublicSpace(viewerPath), vaultPath: vault,
	})
	auditor := userPrincipal("user:auditor")
	caller := userPrincipal("user:viewer")
	if privileged {
		caller = auditor
	}
	readable, err := domain.CanCallerReadObject(cat, caller, viewerPath, vaultPath, domain.VisibilityPublic)
	if err != nil || readable != privileged {
		t.Fatalf("vault ACL: %v, %v; want readable=%t", readable, err, privileged)
	}
	if !readable {
		return ledger
	}
	updated, err := domain.AppendObservation(ledger, domain.Observation{
		ID: "obs:restricted", SpacePath: vaultPath, SourceID: "src:restricted", SourceKind: domain.SourceDirectRecord,
		Excerpt: "restricted viewing completion record", Seq: 2, Author: auditor,
	})
	updated = ev012Step(t, updated, err)
	return ev012Claim(t, updated, onto, "claim:restricted", "obs:restricted", "completed", []string{view055A, "true"}, domain.PolarityPositive, 2)
}

func TestProcessEval_ProductionSnapshotAndTransitionWire(t *testing.T) {
	t.Parallel()
	guard := process055RuleDef("verified_viewing", `verified_viewing(E) :- verification(E, "ok").`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology(guard)
	ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "wire-evidence", view055A, "verification", "ok", domain.PolarityPositive, 1)
	roles := slices.Concat(process055Roles(lease055A, "unit:301", "person:小刘"), process055Roles(view055A, "unit:301", "person:小王"))
	snap := process055Snapshot(t, manifest, onto, ledger, roles, 1)
	fact := process055RequireStatus(t, snap, domain.StatusSupported, guard.HeadPredicate, view055A)
	if !slices.Equal(fact.SupportingRootObsIDs, []string{"obs:wire-evidence"}) || !slices.Equal(fact.TriggeredRuleIDs, []string{guard.ID}) {
		t.Fatalf("Mangle lost the independent root or rule provenance: %+v", fact)
	}
	p := domain.TransitionProjection{
		InstanceID: lease055A, ProcessDefID: manifest.ProcessDefID, ProcessDefVersion: manifest.Version,
		Dimension: sales055, RuleID: guard.ID, EventID: fact.Args[0], PrevStateID: "scheduled", NextStateID: "viewed",
		GuardTruth: domain.GuardTrue, InputCoverage: domain.CompleteInputCoverage(), SupportingClaimIDs: []string{"claim:wire-evidence"},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("invalid projection fixture: %v", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal projection: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode projection fields: %v", err)
	}
	for key, want := range map[string]string{
		"instance_id": `"lease:301"`, "process_def_id": `"process:lease"`, "process_def_version": `7`,
		"dimension": `"sales"`, "rule_id": `"rule:verified_viewing"`, "event_id": `"event:带看/301"`,
		"prev_state_id": `"scheduled"`, "next_state_id": `"viewed"`, "guard_truth": `"TRUE"`,
		"input_coverage": `{"complete":true}`, "supporting_claim_ids": `["claim:wire-evidence"]`,
	} {
		if got := string(fields[key]); got != want {
			t.Fatalf("projection JSON %s = %s, want %s", key, got, want)
		}
	}
	var decoded domain.TransitionProjection
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode projection: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded invalid projection: %v", err)
	}
	if decoded.DedupKey() != p.DedupKey() || !slices.Equal(decoded.SupportingClaimIDs, p.SupportingClaimIDs) {
		t.Fatalf("wire round trip changed transition identity or claim basis: %+v", decoded)
	}
	process055CheckDedupFields(t, decoded)
}

func process055CheckDedupFields(t *testing.T, p domain.TransitionProjection) {
	t.Helper()
	for field, change := range map[string]func(*domain.TransitionProjection){
		"instance":       func(p *domain.TransitionProjection) { p.InstanceID = lease055B },
		"version":        func(p *domain.TransitionProjection) { p.ProcessDefVersion++ },
		"dimension":      func(p *domain.TransitionProjection) { p.Dimension = pay055 },
		"rule":           func(p *domain.TransitionProjection) { p.RuleID = "alternate" },
		"event":          func(p *domain.TransitionProjection) { p.EventID = view055B },
		"previous state": func(p *domain.TransitionProjection) { p.PrevStateID = "viewed" },
	} {
		changed := p
		change(&changed)
		if changed.DedupKey() == p.DedupKey() {
			t.Errorf("dedup key discarded the %s", field)
		}
	}
	changed := p
	changed.NextStateID = "corrected"
	changed.SupportingClaimIDs = nil
	if changed.DedupKey() != p.DedupKey() {
		t.Fatal("next state or the evidence basis changed the dedup identity")
	}
}

func process055SnapshotWithDisputedRole(
	t *testing.T,
	manifest domain.SemanticManifest,
	onto domain.EffectiveOntology,
	safeRoles []domain.RoleFact,
	disputed domain.RoleFact,
	seq uint64,
) domain.EvalSnapshot {
	t.Helper()
	baseline := make([]domain.BaselineFact, 0, len(safeRoles)+1)
	for _, role := range safeRoles {
		baseline = append(baseline, domain.BaselineFact{
			Predicate: role.Predicate(), Args: role.Args(), RootObsIDs: []string{"obs:booking:" + role.Subject}, OriginSpace: "/general",
		})
	}
	baseline = append(baseline, domain.BaselineFact{
		Predicate: disputed.Predicate(), Args: disputed.Args(), RootObsIDs: []string{"obs:booking:" + disputed.Subject}, OriginSpace: "/general",
	})
	ledger := ev012Observation(t, domain.NewSpaceLedger(), "obs:role-dispute", domain.SourceFirsthandWitness, nil, seq)
	ledger = ev012Claim(t, ledger, onto, "claim:role-dispute", "obs:role-dispute", disputed.Predicate(), disputed.Args(), domain.PolarityNegative, seq)
	snap, err := domain.EvaluateSpace(onto, baseline, ledger, domain.EvalOptions{AsOfSeq: seq})
	if err != nil {
		t.Fatalf("evaluate disputed role snapshot: %v", err)
	}
	for _, role := range safeRoles {
		process055RequireStatus(t, snap, domain.StatusSupported, role.Predicate(), role.Args()...)
	}
	process055RequireStatus(t, snap, domain.StatusContested, disputed.Predicate(), disputed.Args()...)
	return snap
}

func TestProcessEval_RegressionQC001ComparisonCoverage(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	onto := process055Ontology()
	for _, value := range []string{"true", "false"} {
		t.Run("clipped_"+value, func(t *testing.T) {
			t.Parallel()
			ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "visible-completion", view055A, "completed", value, domain.PolarityPositive, 1)
			facts := process055Snapshot(t, manifest, onto, ledger, nil, 1)
			rule := process055ViewingRule()
			rule.match, rule.comparison = "", `completed(E,"true")`
			in := process055InputForView(t, manifest, facts, rule)
			in.coverage = domain.IncompleteInputCoverage("permissions clipped")
			if value == "false" {
				fallback := rule
				fallback.id, fallback.comparison, fallback.to = "fallback", "", "closed"
				in.rules = append(in.rules, fallback)
			}
			got := evaluateProcess055(t, in)
			if got.truth[rule.id] != domain.GuardUnknown {
				t.Fatalf("clipped comparison truth = %q, want UNKNOWN", got.truth[rule.id])
			}
			if len(got.projections) != 0 {
				t.Fatalf("clipped comparison advanced: %+v", got.projections)
			}
			if value == "false" {
				process055WantCandidates(t, got.candidates, rule.id, "fallback")
			}
		})
	}
	t.Run("complete_positive_control", func(t *testing.T) {
		t.Parallel()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "visible-completion", view055A, "completed", "true", domain.PolarityPositive, 1)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 1)
		rule := process055ViewingRule()
		rule.match, rule.comparison = "", `completed(E,"true")`
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		if got.truth[rule.id] != domain.GuardTrue {
			t.Fatalf("complete comparison truth = %q, want TRUE", got.truth[rule.id])
		}
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
	t.Run("complete_negative_control", func(t *testing.T) {
		t.Parallel()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "visible-completion", view055A, "completed", "false", domain.PolarityPositive, 1)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 1)
		rule := process055ViewingRule()
		rule.match, rule.comparison = "", `completed(E,"true")`
		fallback := rule
		fallback.id, fallback.comparison, fallback.to = "fallback", "", "closed"
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule, fallback))
		if got.truth[rule.id] != domain.GuardFalse {
			t.Fatalf("complete negative comparison truth = %q, want FALSE", got.truth[rule.id])
		}
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, fallback)
	})
}

func TestProcessEval_RegressionQC002ScalarComparisons(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	onto := process055Ontology()
	for _, tc := range []struct {
		name, predicate, expression, value string
		extraValues                        []string
		want                               domain.GuardTruth
	}{
		{name: "enum_mismatch", predicate: "verification", expression: `verification(E,"ok")`, value: "denied", want: domain.GuardFalse},
		{name: "enum_match", predicate: "verification", expression: `verification(E,"ok")`, value: "ok", want: domain.GuardTrue},
		{name: "absent_value", predicate: "verification", expression: `verification(E,"ok")`, value: "", want: domain.GuardUnknown},
		{name: "numeric_90", predicate: "verification", expression: `verification(E) >= 100`, value: "90", want: domain.GuardFalse},
		{name: "numeric_100", predicate: "verification", expression: `verification(E) >= 100`, value: "100", want: domain.GuardTrue},
		{name: "numeric_120", predicate: "verification", expression: `verification(E) >= 100`, value: "120", want: domain.GuardTrue},
		{name: "boolean_inconsistent", predicate: "completed", expression: `completed(E,"true")`, value: "false", extraValues: []string{"true"}, want: domain.GuardContested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ledger := domain.NewSpaceLedger()
			if tc.value != "" {
				ledger = process055Claim(t, ledger, onto, "value", view055A, tc.predicate, tc.value, domain.PolarityPositive, 1)
			}
			seq := uint64(2)
			for _, extra := range tc.extraValues {
				ledger = process055Claim(t, ledger, onto, "extra-"+extra, view055A, tc.predicate, extra, domain.PolarityPositive, seq)
				seq++
			}
			facts := process055Snapshot(t, manifest, onto, ledger, nil, seq)
			rule := process055ViewingRule()
			rule.match, rule.comparison = "", tc.expression
			got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
			if got.truth[rule.id] != tc.want {
				t.Fatalf("comparison truth = %q, want %q (projections=%+v)", got.truth[rule.id], tc.want, got.projections)
			}
			if tc.want == domain.GuardTrue {
				process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
			} else if len(got.projections) != 0 {
				t.Fatalf("non-TRUE comparison advanced: %+v", got.projections)
			}
		})
	}
}

func TestProcessEval_RegressionQC003PartOfOwnership(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	onto := process055Ontology()
	roles := slices.Concat(
		process055Roles(lease055A, "unit:301", "person:one"),
		process055Roles(lease055B, "unit:301", "person:two"),
		process055Roles(view055A, "unit:301", "person:substitute"),
	)
	facts := process055Snapshot(t, manifest, onto, domain.NewSpaceLedger(), roles, 0)
	partOf, err := domain.BuildPartOfView([]domain.PartOfEdge{
		{ChildID: view055A, ParentID: lease055A, PerspectiveID: "agency"},
		{ChildID: view055A, ParentID: lease055B, PerspectiveID: "owner"},
	})
	if err != nil {
		t.Fatalf("build ambiguous part_of view: %v", err)
	}
	base := func() process055Input {
		in := process055InputForView(t, manifest, facts, process055ViewingRule())
		in.instances = append(in.instances, process055Lease(lease055B))
		in.partOf = partOf
		return in
	}
	t.Run("ambiguous_perspectives_hold_both", func(t *testing.T) {
		t.Parallel()
		got := evaluateProcess055(t, base())
		if len(got.projections) != 0 {
			t.Fatalf("ambiguous ownership advanced: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, lease055A, lease055B)
	})
	t.Run("perspective_resolves_agency", func(t *testing.T) {
		t.Parallel()
		in := base()
		in.perspectiveID = "agency"
		got := evaluateProcess055(t, in)
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, process055ViewingRule())
	})
	t.Run("perspective_resolves_owner", func(t *testing.T) {
		t.Parallel()
		in := base()
		in.perspectiveID = "owner"
		got := evaluateProcess055(t, in)
		process055WantProjection(t, got.projections, manifest, lease055B, view055A, process055ViewingRule())
	})
	t.Run("explicit_owner_outside_batch_never_advances_loaded", func(t *testing.T) {
		t.Parallel()
		in := process055InputForView(t, manifest, facts, process055ViewingRule())
		in.partOf = process055Memberships(t, lease055B, view055A)
		got := evaluateProcess055(t, in)
		if len(got.projections) != 0 {
			t.Fatalf("event owned by unevaluated %s advanced loaded instance: %+v", lease055B, got.projections)
		}
	})
	t.Run("single_direct_owner_advances", func(t *testing.T) {
		t.Parallel()
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, process055ViewingRule()))
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, process055ViewingRule())
	})
}

func TestProcessEval_RegressionQC004RoleMatchCompetition(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	onto := process055Ontology()
	needsMatch := process055ViewingRule()
	fallback := needsMatch
	fallback.id, fallback.match, fallback.to = "fallback", "", "unverified"
	t.Run("missing_event_roles_hold_both", func(t *testing.T) {
		t.Parallel()
		facts := process055Snapshot(t, manifest, onto, domain.NewSpaceLedger(), process055Roles(lease055A, "unit:301", "person:agent"), 0)
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, needsMatch, fallback))
		if len(got.projections) != 0 {
			t.Fatalf("unknown role eliminated competitor: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, needsMatch.id, fallback.id)
	})
	t.Run("grounded_role_mismatch_eliminates_conditional", func(t *testing.T) {
		t.Parallel()
		roles := slices.Concat(
			process055Roles(lease055A, "unit:301", "person:agent"),
			[]domain.RoleFact{
				domain.NewRoleFact(view055A, "customer", "person:王先生"),
				domain.NewRoleFact(view055A, "property", "unit:302"),
				domain.NewRoleFact(view055A, "salesperson", "person:substitute"),
			},
		)
		facts := process055Snapshot(t, manifest, onto, domain.NewSpaceLedger(), roles, 0)
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, needsMatch, fallback))
		if got.truth[needsMatch.id] != domain.GuardFalse {
			t.Fatalf("grounded role mismatch truth = %q, want FALSE", got.truth[needsMatch.id])
		}
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, fallback)
	})
	t.Run("disputed_role_holds_both", func(t *testing.T) {
		t.Parallel()
		safeRoles := slices.Concat(
			process055Roles(lease055A, "unit:301", "person:agent"),
			[]domain.RoleFact{
				domain.NewRoleFact(view055A, "property", "unit:301"),
				domain.NewRoleFact(view055A, "salesperson", "person:substitute"),
			},
		)
		facts := process055SnapshotWithDisputedRole(t, manifest, onto, safeRoles, domain.NewRoleFact(view055A, "customer", "person:王先生"), 1)
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, needsMatch, fallback))
		if len(got.projections) != 0 {
			t.Fatalf("disputed role eliminated competitor: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, needsMatch.id, fallback.id)
	})
}

func TestProcessEval_RegressionQC005EventIdentityAndOrder(t *testing.T) {
	t.Parallel()
	manifest := process055Manifest(t)
	t.Run("duplicate_delivery_consumes_one_transition", func(t *testing.T) {
		t.Parallel()
		first := process055ViewingRule()
		first.match = ""
		followUp := first
		followUp.id, followUp.from, followUp.to = "record-followup-viewing", "viewed", "viewed-twice"
		in := process055InputForView(t, manifest, domain.EvalSnapshot{}, first, followUp)
		in.deliveries = append(in.deliveries, in.deliveries[0])
		got := evaluateProcess055(t, in)
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, first)
	})
	t.Run("caller_order_beats_opaque_ids", func(t *testing.T) {
		t.Parallel()
		viewRule := process055ViewingRule()
		viewRule.match = ""
		signRule := viewRule
		signRule.id, signRule.eventKind, signRule.from, signRule.to = "sign", "sign", "viewed", "signed"
		in := process055InputForView(t, manifest, domain.EvalSnapshot{}, viewRule, signRule)
		in.deliveries = []process055Delivery{{"event:z-viewing", view055}, {"event:a-signing", "sign"}}
		in.partOf = process055Memberships(t, lease055A, in.deliveries[0].id, in.deliveries[1].id)
		got := evaluateProcess055(t, in)
		if len(got.projections) != 2 {
			t.Fatalf("ordered viewing-then-signing history produced %+v", got.projections)
		}
		var viewProj, signProj domain.TransitionProjection
		for _, p := range got.projections {
			switch p.RuleID {
			case viewRule.id:
				viewProj = p
			case signRule.id:
				signProj = p
			}
		}
		if viewProj.RuleID == "" || signProj.RuleID == "" {
			t.Fatalf("missing projection for viewing or signing: %+v", got.projections)
		}
		if signProj.PrevStateID != "viewed" || signProj.NextStateID != "signed" {
			t.Fatalf("signing did not follow viewing state: %+v", signProj)
		}
		if viewProj.DedupKey() == signProj.DedupKey() {
			t.Fatal("distinct ordered events share a dedup key")
		}
	})
}

func TestProcessEval_RegressionQC006ConfirmedProjectionIdentity(t *testing.T) {
	t.Parallel()
	t.Run("legacy_prefixed_claim_cannot_alias_guard", func(t *testing.T) {
		t.Parallel()
		guard := process055RuleDef("eligible", `eligible(E) :- confirmed_completed(E).`)
		manifest := process055Manifest(t, guard)
		onto := process055Ontology()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "yes", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "no", view055A, "completed", "true", domain.PolarityNegative, 2)
		ledger = ev012Observation(t, ledger, "obs:legacy", domain.SourceFirsthandWitness, nil, 3)
		ledger = ev012Claim(t, ledger, onto, "claim:legacy", "obs:legacy", "confirmed_completed", []string{view055A}, domain.PolarityPositive, 3)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 3)
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		if got.truth[rule.id] != domain.GuardContested {
			t.Fatalf("legacy confirmed_completed aliased guard truth = %q, want CONTESTED", got.truth[rule.id])
		}
		if len(got.projections) != 0 {
			t.Fatalf("legacy confirmed_completed satisfied disputed guard: %+v", got.projections)
		}
	})
	t.Run("role_arity_preserved", func(t *testing.T) {
		t.Parallel()
		guard := process055RuleDef("role_viewing", `role_viewing(E) :- confirmed_role(E, "property", "true").`)
		manifest := process055Manifest(t, guard)
		onto := process055Ontology()
		roles := process055Roles(view055A, "true", "person:substitute")
		facts := process055Snapshot(t, manifest, onto, domain.NewSpaceLedger(), roles, 0)
		safe := domain.AdjudicatedSafeFacts(facts, domain.CompleteInputCoverage())
		found := false
		for _, atom := range safe {
			if atom.Predicate == "confirmed_role" && slices.Equal(atom.Args, []string{view055A, "property", "true"}) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("role/3 projection lost arity: %+v", safe)
		}
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
}

func TestProcessEval_RegressionQC007DerivedContestedPremise(t *testing.T) {
	t.Parallel()
	raw := process055RuleDef("raw_completion", `raw_completion(E) :- completed(E, "true").`)
	guard := process055RuleDef("eligible", `eligible(E) :- confirmed_raw_completion(E).`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology(raw)
	onto.Terms["raw_completion"] = domain.TermDef{
		Name: "raw_completion", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{{Name: "subject", EntityKind: "string"}}, Lifecycle: domain.LifecycleActive, Version: 1,
	}
	t.Run("contested_premise_cannot_launder", func(t *testing.T) {
		t.Parallel()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "yes", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "no", view055A, "completed", "true", domain.PolarityNegative, 2)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 2)
		process055RequireStatus(t, facts, domain.StatusContested, "completed", view055A, "true")
		process055RequireStatus(t, facts, domain.StatusSupported, "raw_completion", view055A)
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		if got.truth[rule.id] == domain.GuardTrue || len(got.projections) != 0 {
			t.Fatalf("contested premise laundered through raw_completion: truth=%q projections=%+v", got.truth[rule.id], got.projections)
		}
	})
	t.Run("independent_safe_proof_advances", func(t *testing.T) {
		t.Parallel()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "safe", view055A, "completed", "true", domain.PolarityPositive, 1)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 1)
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
	t.Run("unrelated_dispute_does_not_block", func(t *testing.T) {
		t.Parallel()
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "safe", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "other-yes", view055B, "completed", "true", domain.PolarityPositive, 2)
		ledger = process055Claim(t, ledger, onto, "other-no", view055B, "completed", "true", domain.PolarityNegative, 2)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 2)
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
}

func TestProcessEval_RegressionQC008ExternalDisputeBinding(t *testing.T) {
	t.Parallel()
	unconditional := process055ViewingRule()
	unconditional.match = ""
	for _, tc := range []struct {
		name, body, helper, target string
		roles                      []domain.RoleFact
	}{
		{name: "alpha_renamed", body: `eligible(X) :- confirmed_completed(X).`, target: view055A},
		{
			name: "joined", body: `eligible(E) :- confirmed_role(E, "customer", C), confirmed_completed(C).`, target: "person:customer",
			roles: []domain.RoleFact{
				domain.NewRoleFact(view055A, "customer", "person:customer"),
				domain.NewRoleFact(view055A, "property", "unit:301"),
				domain.NewRoleFact(view055A, "salesperson", "person:substitute"),
			},
		},
		{name: "transitive", body: `eligible(E) :- helper_check(E).`, helper: `helper_check(E) :- confirmed_completed(E).`, target: view055A},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			guard := process055RuleDef("eligible", tc.body)
			guards := []domain.RuleDef{guard}
			if tc.helper != "" {
				guards = append(guards, process055RuleDef("helper_check", tc.helper))
			}
			manifest := process055Manifest(t, guards...)
			onto := process055Ontology()
			ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "yes", tc.target, "completed", "true", domain.PolarityPositive, 1)
			ledger = process055Claim(t, ledger, onto, "no", tc.target, "completed", "true", domain.PolarityNegative, 2)
			facts := process055Snapshot(t, manifest, onto, ledger, tc.roles, 2)
			external := unconditional
			external.id, external.to, external.external = "eligible", "approved", guard.ID
			got := evaluateProcess055(t, process055InputForView(t, manifest, facts, unconditional, external))
			process055WantCompetition(t, got, manifest, unconditional, external, domain.GuardTrue, domain.GuardContested, "held")
			process055WantCandidates(t, got.disputedClaimIDs, "claim:yes", "claim:no")
		})
	}
	t.Run("sibling_event_dispute_does_not_block", func(t *testing.T) {
		t.Parallel()
		guard := process055RuleDef("eligible", `eligible(E) :- confirmed_completed(E).`)
		manifest := process055Manifest(t, guard)
		onto := process055Ontology(guard)
		ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "target-yes", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "sibling-yes", view055B, "completed", "true", domain.PolarityPositive, 2)
		ledger = process055Claim(t, ledger, onto, "sibling-no", view055B, "completed", "true", domain.PolarityNegative, 2)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 2)
		rule := process055ViewingRule()
		rule.match, rule.external = "", guard.ID
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		if got.truth[rule.id] != domain.GuardTrue {
			t.Fatalf("sibling dispute leaked into target guard: %q", got.truth[rule.id])
		}
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
}

func TestProcessEval_RegressionQC009ExternalNegationDispute(t *testing.T) {
	t.Parallel()
	guard := process055RuleDef("eligible", `eligible(E) :- confirmed_verification(E, "ok"), !confirmed_completed(E).`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology()
	verified := func() domain.SpaceLedger {
		return process055Claim(t, domain.NewSpaceLedger(), onto, "verified", view055A, "verification", "ok", domain.PolarityPositive, 1)
	}
	rule := process055ViewingRule()
	rule.match, rule.external = "", guard.ID
	t.Run("contested_completion_not_negated", func(t *testing.T) {
		t.Parallel()
		ledger := verified()
		ledger = process055Claim(t, ledger, onto, "yes", view055A, "completed", "true", domain.PolarityPositive, 2)
		ledger = process055Claim(t, ledger, onto, "no", view055A, "completed", "true", domain.PolarityNegative, 3)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 3)
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		if got.truth[rule.id] != domain.GuardContested {
			t.Fatalf("negation consumed dispute: truth=%q", got.truth[rule.id])
		}
		if len(got.projections) != 0 {
			t.Fatalf("negation advanced on disputed completion: %+v", got.projections)
		}
	})
	t.Run("known_covered_absence_advances", func(t *testing.T) {
		t.Parallel()
		facts := process055Snapshot(t, manifest, onto, verified(), nil, 1)
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, rule)
	})
	t.Run("clipped_absence_unknown", func(t *testing.T) {
		t.Parallel()
		facts := process055Snapshot(t, manifest, onto, verified(), nil, 1)
		in := process055InputForView(t, manifest, facts, rule)
		in.coverage = domain.IncompleteInputCoverage("permission clipped")
		got := evaluateProcess055(t, in)
		if got.truth[rule.id] != domain.GuardUnknown {
			t.Fatalf("clipped negation truth = %q, want UNKNOWN", got.truth[rule.id])
		}
		if len(got.projections) != 0 {
			t.Fatalf("clipped negation advanced: %+v", got.projections)
		}
	})
	t.Run("clipped_dispute_conservative_unknown", func(t *testing.T) {
		t.Parallel()
		ledger := verified()
		ledger = process055Claim(t, ledger, onto, "yes", view055A, "completed", "true", domain.PolarityPositive, 2)
		ledger = process055Claim(t, ledger, onto, "no", view055A, "completed", "true", domain.PolarityNegative, 3)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 3)
		in := process055InputForView(t, manifest, facts, rule)
		in.coverage = domain.IncompleteInputCoverage("permission clipped")
		got := evaluateProcess055(t, in)
		if got.truth[rule.id] != domain.GuardUnknown {
			t.Fatalf("clipped dispute truth = %q, want UNKNOWN", got.truth[rule.id])
		}
		if len(got.projections) != 0 {
			t.Fatalf("clipped dispute advanced: %+v", got.projections)
		}
	})
}

func TestProcessEval_RegressionQC010PinnedGuardIsolation(t *testing.T) {
	t.Parallel()
	first := process055RuleDef("eligible", `eligible(E) :- confirmed_completed(E).`)
	other := process055RuleDef("eligible", `eligible(E) :- confirmed_verification(E, "ok").`)
	other.ID = "rule:eligible-for-review"
	manifest := process055Manifest(t, first, other)
	onto := process055Ontology()
	ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "review-only", view055A, "verification", "ok", domain.PolarityPositive, 1)
	facts := process055Snapshot(t, manifest, onto, ledger, nil, 1)
	ruleA := process055ViewingRule()
	ruleA.id, ruleA.match, ruleA.external = "completion-guard", "", first.ID
	ruleB := ruleA
	ruleB.id, ruleB.to, ruleB.external = "review-guard", "reviewed", other.ID
	t.Run("unmet_pinned_guard_stays_false", func(t *testing.T) {
		t.Parallel()
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, ruleA))
		if got.truth[ruleA.id] != domain.GuardFalse {
			t.Fatalf("unmet pinned guard truth = %q, want FALSE", got.truth[ruleA.id])
		}
		if len(got.projections) != 0 {
			t.Fatalf("unmet pinned guard advanced: %+v", got.projections)
		}
	})
	t.Run("satisfied_pinned_guard_advances_alone", func(t *testing.T) {
		t.Parallel()
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, ruleA, ruleB))
		if got.truth[ruleA.id] != domain.GuardFalse || got.truth[ruleB.id] != domain.GuardTrue {
			t.Fatalf("pinned guard truths = %v, want %s=FALSE %s=TRUE", got.truth, ruleA.id, ruleB.id)
		}
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, ruleB)
	})
}

func TestProcessEval_RegressionQC011StaticExclusion(t *testing.T) {
	t.Parallel()
	guard := process055RuleDef("eligible", `eligible(E) :- confirmed_completed(E).`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology(guard)
	facts := process055Snapshot(t, manifest, onto, domain.NewSpaceLedger(), nil, 0)
	left := process055ViewingRule()
	left.id, left.match = "left", ""
	right := left
	right.id, right.to, right.external = "right", "reviewed", guard.ID
	input := func() process055Input {
		in := process055InputForView(t, manifest, facts, left, right)
		in.coverage = domain.IncompleteInputCoverage("visibility clipped")
		return in
	}
	validProof := domain.StaticExclusionProof{
		ProcessDefID: manifest.ProcessDefID, ProcessDefVersion: manifest.Version,
		Dimension: sales055, EventID: view055A, BranchA: left.id, BranchB: right.id, Basis: "validated static mutex",
	}
	t.Run("unproven_competitor_holds", func(t *testing.T) {
		t.Parallel()
		got := evaluateProcess055(t, input())
		if got.truth[left.id] != domain.GuardTrue || got.truth[right.id] != domain.GuardUnknown {
			t.Fatalf("guard truths = %v, want left=TRUE right=UNKNOWN", got.truth)
		}
		if len(got.projections) != 0 {
			t.Fatalf("unproven competitor advanced: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, left.id, right.id)
	})
	t.Run("valid_exclusion_advances", func(t *testing.T) {
		t.Parallel()
		in := input()
		in.exclusions = []domain.StaticExclusionProof{validProof}
		got := evaluateProcess055(t, in)
		process055WantProjection(t, got.projections, manifest, lease055A, view055A, left)
	})
	t.Run("stale_version_exclusion_ignored", func(t *testing.T) {
		t.Parallel()
		stale := validProof
		stale.ProcessDefVersion = manifest.Version - 1
		in := input()
		in.exclusions = []domain.StaticExclusionProof{stale}
		got := evaluateProcess055(t, in)
		if len(got.projections) != 0 {
			t.Fatalf("stale exclusion advanced: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, left.id, right.id)
	})
	t.Run("unrelated_pair_exclusion_ignored", func(t *testing.T) {
		t.Parallel()
		unrelated := validProof
		unrelated.BranchB = "other-rule"
		in := input()
		in.exclusions = []domain.StaticExclusionProof{unrelated}
		got := evaluateProcess055(t, in)
		if len(got.projections) != 0 {
			t.Fatalf("unrelated exclusion advanced: %+v", got.projections)
		}
		process055WantCandidates(t, got.candidates, left.id, right.id)
	})
}

func TestProcessEval_RegressionQC013EmittedProjectionWire(t *testing.T) {
	t.Parallel()
	guard := process055RuleDef("verified_viewing", `verified_viewing(E) :- confirmed_verification(E, "ok").`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology()
	ledger := process055Claim(t, domain.NewSpaceLedger(), onto, "wire-evidence", view055A, "verification", "ok", domain.PolarityPositive, 1)
	roles := slices.Concat(process055Roles(lease055A, "unit:301", "person:小刘"), process055Roles(view055A, "unit:301", "person:小王"))
	facts := process055Snapshot(t, manifest, onto, ledger, roles, 1)
	rule := process055ViewingRule()
	rule.match, rule.external = "", guard.ID
	got := evaluateProcess055(t, process055InputForView(t, manifest, facts, rule))
	if len(got.projections) != 1 {
		t.Fatalf("emitted %d projections, want 1: %+v", len(got.projections), got.projections)
	}
	emitted := got.projections[0]
	raw, err := json.Marshal(emitted)
	if err != nil {
		t.Fatalf("marshal emitted projection: %v", err)
	}
	var decoded domain.TransitionProjection
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode emitted projection: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded invalid emitted projection: %v", err)
	}
	if decoded.DedupKey() != emitted.DedupKey() || decoded.GuardTruth != domain.GuardTrue || !decoded.InputCoverage.Complete {
		t.Fatalf("emitted projection lost identity or truth on the wire: %+v", decoded)
	}
	found := false
	for _, fact := range got.confirmed {
		if fact.Predicate == "confirmed_verification" && slices.Equal(fact.Args, []string{view055A, "ok"}) {
			if !slices.Equal(fact.RootObsIDs, []string{"obs:wire-evidence"}) {
				t.Fatalf("confirmed evidence basis roots = %v, want [obs:wire-evidence]", fact.RootObsIDs)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("emitted transition lacks its confirmed evidence basis: %+v", got.confirmed)
	}
}

func TestProcessEval_RegressionQC014MixedPolarityDispute(t *testing.T) {
	t.Parallel()
	guard := process055RuleDef("eligible", `eligible(E) :- confirmed_completed(E), !confirmed_verification(E, "ok").`)
	manifest := process055Manifest(t, guard)
	onto := process055Ontology()
	fallback := process055ViewingRule()
	fallback.match = ""
	guarded := process055ViewingRule()
	guarded.id, guarded.match, guarded.external, guarded.to = "guarded", "", guard.ID, "approved"
	t.Run("mixed_polarity_disputes_hold_fallback", func(t *testing.T) {
		t.Parallel()
		ledger := domain.NewSpaceLedger()
		ledger = process055Claim(t, ledger, onto, "done", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "not-done", view055A, "completed", "true", domain.PolarityNegative, 2)
		ledger = process055Claim(t, ledger, onto, "verified", view055A, "verification", "ok", domain.PolarityPositive, 3)
		ledger = process055Claim(t, ledger, onto, "not-verified", view055A, "verification", "ok", domain.PolarityNegative, 4)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 4)
		process055RequireStatus(t, facts, domain.StatusContested, "completed", view055A, "true")
		process055RequireStatus(t, facts, domain.StatusContested, "verification", view055A, "ok")
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, fallback, guarded))
		process055WantCompetition(t, got, manifest, fallback, guarded, domain.GuardTrue, domain.GuardContested, "held")
		process055WantCandidates(t, got.disputedClaimIDs, "claim:done", "claim:not-done", "claim:verified", "claim:not-verified")
	})
	t.Run("determinate_negated_premise_blocks_guard", func(t *testing.T) {
		t.Parallel()
		ledger := domain.NewSpaceLedger()
		ledger = process055Claim(t, ledger, onto, "done", view055A, "completed", "true", domain.PolarityPositive, 1)
		ledger = process055Claim(t, ledger, onto, "not-done", view055A, "completed", "true", domain.PolarityNegative, 2)
		ledger = process055Claim(t, ledger, onto, "verified", view055A, "verification", "ok", domain.PolarityPositive, 3)
		facts := process055Snapshot(t, manifest, onto, ledger, nil, 3)
		process055RequireStatus(t, facts, domain.StatusContested, "completed", view055A, "true")
		process055RequireStatus(t, facts, domain.StatusSupported, "verification", view055A, "ok")
		got := evaluateProcess055(t, process055InputForView(t, manifest, facts, fallback, guarded))
		process055WantCompetition(t, got, manifest, fallback, guarded, domain.GuardTrue, domain.GuardFalse, "left")
	})
}
