package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	spawnSpaceLeasing = "/general/leasing"
	spawnEventID301   = "event:带看/301"
	spawnEventType    = "type:viewing"
	spawnProcessDefID = "process:lease"
	spawnRuleID       = "spawn-lease-from-viewing"
	spawnCustomerWang = "person:王先生"
	spawnProperty301  = "unit:301室"
	spawnSalesLiu     = "person:小刘"
)

func buildSpawnTestOntology() domain.EffectiveOntology {
	onto := ev012Ontology()
	onto.Terms["string"] = domain.TermDef{
		Name:      "string",
		Kind:      domain.TermEntityKind,
		Lifecycle: domain.LifecycleActive,
		Version:   1,
	}
	for name, arity := range map[string]int{
		"instance_of":        2,
		"event_occurred":     1,
		domain.RolePredicate: 3,
		"booking_confirmed":  1,
		"self_reported":      1,
	} {
		roles := []domain.RoleDef{
			{Name: "arg0", EntityKind: "string"},
			{Name: "arg1", EntityKind: "string"},
			{Name: "arg2", EntityKind: "string"},
		}
		onto.Terms[name] = domain.TermDef{
			Name:      name,
			Kind:      domain.TermPredicate,
			Roles:     roles[:arity],
			Lifecycle: domain.LifecycleActive,
			Version:   1,
		}
	}
	return onto
}

func appendSpawnObs(t *testing.T, ledger *domain.SpaceLedger, seq uint64, obsID, predicate string, polarity domain.Polarity, args ...string) {
	t.Helper()
	onto := buildSpawnTestOntology()
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:sales-liu"}
	next, err := domain.AppendObservation(*ledger, domain.Observation{
		ID:         obsID,
		SpacePath:  spawnSpaceLeasing,
		SourceID:   "src:" + obsID,
		SourceKind: domain.SourceFirsthandWitness,
		Excerpt:    predicate,
		Seq:        seq,
		Author:     author,
	})
	if err != nil {
		t.Fatalf("AppendObservation %s: %v", obsID, err)
	}
	next, err = domain.AppendClaim(next, onto, domain.Claim{
		ID:            "claim:" + obsID,
		ObsID:         obsID,
		Predicate:     predicate,
		ArgMentionIDs: args,
		Polarity:      polarity,
		Seq:           seq,
		Author:        author,
	})
	if err != nil {
		t.Fatalf("AppendClaim %s: %v", obsID, err)
	}
	*ledger = next
}

func buildSpawnTestManifest(t *testing.T, guards ...domain.RuleDef) domain.SemanticManifest {
	t.Helper()
	manifest := domain.SemanticManifest{
		ProcessDefID: spawnProcessDefID,
		Version:      3,
		RoleSpecs: []domain.RoleSpec{
			{Name: "customer", Required: true, MaxCardinality: 1},
			{Name: "property", Required: true, MaxCardinality: 1},
			{Name: "salesperson", Required: false, MaxCardinality: 1},
		},
		RuleVersions: make(map[string]uint64, len(guards)),
	}
	for _, g := range guards {
		manifest.RuleVersions[g.ID] = g.Version
		manifest.ExecutableDefinitions = append(manifest.ExecutableDefinitions, domain.ExecutableDefinition{
			DefinitionID: g.ID,
			Kind:         "guard",
			Predicate:    g.HeadPredicate,
			Rule:         &g,
			Version:      g.Version,
		})
	}
	built, err := domain.BuildSemanticManifest(manifest)
	if err != nil {
		t.Fatalf("BuildSemanticManifest: %v", err)
	}
	return built
}

func buildSupportedViewingLedger(t *testing.T) domain.SpaceLedger {
	t.Helper()
	ledger := domain.NewSpaceLedger()
	appendSpawnObs(t, &ledger, 1, "obs:ev-301", "instance_of", domain.PolarityPositive, spawnEventID301, spawnEventType)
	appendSpawnObs(t, &ledger, 2, "obs:role-cust", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", spawnCustomerWang)
	appendSpawnObs(t, &ledger, 3, "obs:role-prop", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "property", spawnProperty301)
	appendSpawnObs(t, &ledger, 4, "obs:role-sales", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "salesperson", spawnSalesLiu)
	appendSpawnObs(t, &ledger, 5, "obs:self-rep", "self_reported", domain.PolarityPositive, spawnEventID301)
	return ledger
}

func defaultSpawnRule() domain.SpawnRuleSpec {
	return domain.SpawnRuleSpec{
		RuleID:                spawnRuleID,
		ProcessDefID:          spawnProcessDefID,
		EventTypeID:           spawnEventType,
		KeyRoles:              []string{"customer", "property"},
		InitStateID:           "lead",
		DefinitionOriginSpace: spawnSpaceLeasing,
		InstanceOwnerSpace:    spawnSpaceLeasing,
	}
}

func evaluateLedgerSnapshot(t *testing.T, ledger domain.SpaceLedger) domain.EvalSnapshot {
	t.Helper()
	snap, err := domain.EvaluateSpace(buildSpawnTestOntology(), nil, ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("EvaluateSpace: %v", err)
	}
	return snap
}

func TestSpawnEvaluator_HappyPath_SupportedEventEmitsDecisionThenEvaluatesFirstTransition(t *testing.T) {
	t.Parallel()

	bookingGuard := domain.RuleDef{
		ID:            "guard:has_booking",
		HeadPredicate: "has_booking",
		HeadArity:     1,
		MangleClause:  "has_booking(E) :- confirmed_booking_confirmed(E).",
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   spawnSpaceLeasing,
		Version:       1,
	}
	spawnGuard := domain.RuleDef{
		ID:            "guard:can_spawn_viewing",
		HeadPredicate: "can_spawn_viewing",
		HeadArity:     1,
		MangleClause:  "can_spawn_viewing(E) :- confirmed_self_reported(E).",
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   spawnSpaceLeasing,
		Version:       1,
	}
	manifest := buildSpawnTestManifest(t, bookingGuard, spawnGuard)
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))

	rule := defaultSpawnRule()
	rule.GuardPredicate = spawnGuard.ID

	res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil {
		t.Fatalf("EvaluateSpawn: %v", err)
	}
	if res.Outcome != domain.SpawnOutcomeSpawn {
		t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeSpawn)
	}
	if res.EventStatus != domain.StatusSupported {
		t.Fatalf("EventStatus = %q, want SUPPORTED", res.EventStatus)
	}
	if res.GuardTruth != domain.GuardTruthTrue {
		t.Fatalf("GuardTruth = %q, want TRUE", res.GuardTruth)
	}
	if res.Decision == nil {
		t.Fatal("expected non-nil SpawnDecision")
	}
	if res.Decision.ManifestDigest != manifest.SemanticDigest {
		t.Fatalf("ManifestDigest = %q, want %q", res.Decision.ManifestDigest, manifest.SemanticDigest)
	}
	if res.Decision.InitStateID != "lead" {
		t.Fatalf("InitStateID = %q, want lead", res.Decision.InitStateID)
	}
	if len(res.Decision.RoleBindings) != 3 {
		t.Fatalf("RoleBindings len = %d, want 3", len(res.Decision.RoleBindings))
	}

	// Step 4A (CE-21): Process requires a confirmed booking to transition lead -> viewed.
	// Without booking evidence, instance MUST stay in initial state and NEVER fabricate booking history.
	postNoBooking, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *res.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "tr-viewing-requires-booking",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
			GuardRuleID: bookingGuard.ID,
		}},
		PerspectiveID: "leasing",
	})
	if err != nil {
		t.Fatalf("EvaluatePostSpawnFirstTransition (no booking): %v", err)
	}
	if postNoBooking.Advanced {
		t.Fatalf("expected Advanced=false when prerequisite booking is missing, got FinalStateID=%q", postNoBooking.FinalStateID)
	}
	if postNoBooking.FinalStateID != "lead" {
		t.Fatalf("FinalStateID = %q, want lead", postNoBooking.FinalStateID)
	}
	if len(postNoBooking.ProcessResult.Projections) != 0 {
		t.Fatalf("expected 0 projections without booking evidence, got %d", len(postNoBooking.ProcessResult.Projections))
	}

	// Step 4B: When the definition allows lead -> viewed directly on viewing without a booking prerequisite,
	// post-spawn first transition advances cleanly to "viewed".
	postDirect, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *res.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "tr-direct-viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
		}},
		PerspectiveID: "leasing",
	})
	if err != nil {
		t.Fatalf("EvaluatePostSpawnFirstTransition (direct): %v", err)
	}
	if !postDirect.Advanced || postDirect.FinalStateID != "viewed" {
		t.Fatalf("expected Advanced=true FinalStateID=viewed, got Advanced=%v FinalStateID=%q", postDirect.Advanced, postDirect.FinalStateID)
	}
	if len(postDirect.ProcessResult.Projections) != 1 {
		t.Fatalf("expected 1 projection, got %d", len(postDirect.ProcessResult.Projections))
	}
}

func TestSpawnEvaluator_FiveStateMatrix_NonSupportedEventNeverSpawns(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	rule := defaultSpawnRule()

	cases := []struct {
		name              string
		buildSnapshot     func(t *testing.T) domain.EvalSnapshot
		wantStatus        domain.EpistemicStatus
		wantDisputedRoots []string
	}{
		{
			name: "CONTESTED_event_blocked",
			buildSnapshot: func(t *testing.T) domain.EvalSnapshot {
				ledger := buildSupportedViewingLedger(t)
				appendSpawnObs(t, &ledger, 6, "obs:refute-ev-301", "instance_of", domain.PolarityNegative, spawnEventID301, spawnEventType)
				return evaluateLedgerSnapshot(t, ledger)
			},
			wantStatus:        domain.StatusContested,
			wantDisputedRoots: []string{"obs:ev-301", "obs:refute-ev-301"},
		},
		{
			name: "REFUTED_event_blocked",
			buildSnapshot: func(t *testing.T) domain.EvalSnapshot {
				ledger := domain.NewSpaceLedger()
				appendSpawnObs(t, &ledger, 1, "obs:refute-only", "instance_of", domain.PolarityNegative, spawnEventID301, spawnEventType)
				appendSpawnObs(t, &ledger, 2, "obs:role-cust", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", spawnCustomerWang)
				appendSpawnObs(t, &ledger, 3, "obs:role-prop", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "property", spawnProperty301)
				return evaluateLedgerSnapshot(t, ledger)
			},
			wantStatus:        domain.StatusRefuted,
			wantDisputedRoots: []string{"obs:refute-only"},
		},
		{
			name: "WITHDRAWN_event_blocked",
			buildSnapshot: func(t *testing.T) domain.EvalSnapshot {
				ledger := buildSupportedViewingLedger(t)
				next, err := domain.AppendTombstone(ledger, domain.Tombstone{
					ID:         "tomb:ev-301",
					Seq:        6,
					TargetKind: domain.TargetObservation,
					TargetID:   "obs:ev-301",
					Author:     protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:sales-liu"},
					Reason:     "retracted",
				})
				if err != nil {
					t.Fatalf("AppendTombstone: %v", err)
				}
				return evaluateLedgerSnapshot(t, next)
			},
			wantStatus: domain.StatusWithdrawn,
		},
		{
			name: "UNKNOWN_event_blocked",
			buildSnapshot: func(t *testing.T) domain.EvalSnapshot {
				ledger := domain.NewSpaceLedger()
				appendSpawnObs(t, &ledger, 1, "obs:role-cust", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", spawnCustomerWang)
				appendSpawnObs(t, &ledger, 2, "obs:role-prop", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "property", spawnProperty301)
				return evaluateLedgerSnapshot(t, ledger)
			},
			wantStatus: domain.StatusUnknown,
		},
		{
			name: "SUPPORTED_but_unsafe_derivation_blocked",
			buildSnapshot: func(t *testing.T) domain.EvalSnapshot {
				snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
				key := domain.CanonicalFactKey("instance_of", []string{spawnEventID301, spawnEventType})
				snap.SafeFactKeys = map[string]bool{}
				snap.UnsafeRootsByFactKey = map[string][]string{key: {"obs:disputed-upstream"}}
				return snap
			},
			wantStatus:        domain.StatusContested,
			wantDisputedRoots: []string{"obs:disputed-upstream", "obs:ev-301"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			snap := tc.buildSnapshot(t)
			res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
				Rule:     rule,
				Manifest: manifest,
				Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
				Facts:    snap,
				Coverage: domain.CompleteInputCoverage(),
				Lookup:   domain.ActiveInstanceLookup{Complete: true},
			})
			if err != nil {
				t.Fatalf("EvaluateSpawn: %v", err)
			}
			if res.Outcome != domain.SpawnOutcomeBlockedEpistemic {
				t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeBlockedEpistemic)
			}
			if res.EventStatus != tc.wantStatus {
				t.Fatalf("EventStatus = %q, want %q", res.EventStatus, tc.wantStatus)
			}
			if res.Decision != nil {
				t.Fatalf("expected nil Decision for %s event, got %+v", tc.wantStatus, res.Decision)
			}
			if !slices.Equal(res.DisputedRootObsIDs, tc.wantDisputedRoots) {
				t.Fatalf("DisputedRootObsIDs = %v, want %v", res.DisputedRootObsIDs, tc.wantDisputedRoots)
			}
		})
	}
}

func TestSpawnEvaluator_IncompleteScopeForbidsAssumingNoActiveInstance(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
	rule := defaultSpawnRule()

	cases := []struct {
		name     string
		coverage domain.InputCoverage
		lookup   domain.ActiveInstanceLookup
		wantHint string
	}{
		{
			name:     "lookup_truncated",
			coverage: domain.CompleteInputCoverage(),
			lookup:   domain.ActiveInstanceLookup{Complete: true, Truncated: true},
			wantHint: "LOOKUP_TRUNCATED",
		},
		{
			name:     "lookup_redacted",
			coverage: domain.CompleteInputCoverage(),
			lookup:   domain.ActiveInstanceLookup{Complete: true, Redacted: true},
			wantHint: "LOOKUP_REDACTED",
		},
		{
			name:     "lookup_truncated_and_redacted",
			coverage: domain.CompleteInputCoverage(),
			lookup:   domain.ActiveInstanceLookup{Complete: true, Truncated: true, Redacted: true},
			wantHint: "LOOKUP_TRUNCATED_AND_REDACTED",
		},
		{
			name:     "lookup_incomplete_flag",
			coverage: domain.CompleteInputCoverage(),
			lookup:   domain.ActiveInstanceLookup{Complete: false, Reason: "BUDGET_EXHAUSTED"},
			wantHint: "BUDGET_EXHAUSTED",
		},
		{
			name:     "epistemic_input_coverage_incomplete",
			coverage: domain.IncompleteInputCoverage("PERMISSION_REDACTED"),
			lookup:   domain.ActiveInstanceLookup{Complete: true},
			wantHint: "PERMISSION_REDACTED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
				Rule:     rule,
				Manifest: manifest,
				Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
				Facts:    snap,
				Coverage: tc.coverage,
				Lookup:   tc.lookup,
			})
			if err != nil {
				t.Fatalf("EvaluateSpawn: %v", err)
			}
			if res.Outcome != domain.SpawnOutcomeDeferredIncompleteScope {
				t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeDeferredIncompleteScope)
			}
			if res.Decision != nil {
				t.Fatalf("incomplete scope MUST NOT emit SpawnDecision, got %+v", res.Decision)
			}
			if res.DeferredReason != tc.wantHint {
				t.Fatalf("DeferredReason = %q, want %q", res.DeferredReason, tc.wantHint)
			}
		})
	}
}

func TestSpawnEvaluator_ActiveInstanceLookup_ReuseAndAmbiguity(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	ledger := buildSupportedViewingLedger(t)
	appendSpawnObs(t, &ledger, 6, "obs:inst-cust", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "customer", spawnCustomerWang)
	appendSpawnObs(t, &ledger, 7, "obs:inst-prop", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "property", spawnProperty301)
	snap := evaluateLedgerSnapshot(t, ledger)
	rule := defaultSpawnRule()

	partOf, err := domain.BuildPartOfView([]domain.PartOfEdge{{
		ID:            "edge:1",
		PerspectiveID: "leasing",
		ChildID:       spawnEventID301,
		ParentID:      "lease:P1",
		Basis:         "existing lease",
	}})
	if err != nil {
		t.Fatalf("BuildPartOfView: %v", err)
	}

	t.Run("unique_active_match_reuses_and_reverifies", func(t *testing.T) {
		t.Parallel()
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete: true,
				Matches: []domain.ActiveProcessCandidate{{
					InstanceID:   "lease:P1",
					ProcessDefID: spawnProcessDefID,
					OwnerSpace:   spawnSpaceLeasing,
					States:       map[string]string{"sales": "scheduled"},
				}},
			},
			PartOf: partOf,
			Transitions: []domain.ProcessTransitionSpec{{
				ID:          "tr-viewing",
				Dimension:   "sales",
				FromState:   "scheduled",
				ToState:     "viewed",
				EventKind:   spawnEventType,
				MatchClause: "#match:customer,property",
			}},
			PerspectiveID: "leasing",
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeReuseActive {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeReuseActive)
		}
		if res.ReusedInstanceID != "lease:P1" {
			t.Fatalf("ReusedInstanceID = %q, want lease:P1", res.ReusedInstanceID)
		}
		if res.Decision != nil {
			t.Fatalf("reuse must not emit SpawnDecision, got %+v", res.Decision)
		}
		if res.ReuseEval == nil || len(res.ReuseEval.Projections) != 1 || res.ReuseEval.Projections[0].NextStateID != "viewed" {
			t.Fatalf("expected ReuseEval to advance lease:P1 to viewed, got %+v", res.ReuseEval)
		}
	})

	t.Run("multiple_active_matches_return_ambiguous", func(t *testing.T) {
		t.Parallel()
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete: true,
				Matches: []domain.ActiveProcessCandidate{
					{InstanceID: "lease:P2", ProcessDefID: spawnProcessDefID, OwnerSpace: spawnSpaceLeasing},
					{InstanceID: "lease:P1", ProcessDefID: spawnProcessDefID, OwnerSpace: spawnSpaceLeasing},
				},
			},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeAmbiguousActiveInstances {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeAmbiguousActiveInstances)
		}
		if !slices.Equal(res.CandidateInstanceIDs, []string{"lease:P1", "lease:P2"}) {
			t.Fatalf("CandidateInstanceIDs = %v, want [lease:P1 lease:P2]", res.CandidateInstanceIDs)
		}
		if res.Decision != nil {
			t.Fatalf("ambiguous lookup must not emit SpawnDecision")
		}
	})
}

func TestSpawnEvaluator_CreationGuardBlocksFalseAndContested(t *testing.T) {
	t.Parallel()

	spawnGuard := domain.RuleDef{
		ID:            "guard:needs_self_report",
		HeadPredicate: "needs_self_report",
		HeadArity:     1,
		MangleClause:  "needs_self_report(E) :- confirmed_self_reported(E).",
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   spawnSpaceLeasing,
		Version:       1,
	}
	manifest := buildSpawnTestManifest(t, spawnGuard)
	rule := defaultSpawnRule()
	rule.GuardPredicate = spawnGuard.ID

	t.Run("guard_false_blocks_spawn", func(t *testing.T) {
		t.Parallel()
		ledger := domain.NewSpaceLedger()
		appendSpawnObs(t, &ledger, 1, "obs:ev-301", "instance_of", domain.PolarityPositive, spawnEventID301, spawnEventType)
		appendSpawnObs(t, &ledger, 2, "obs:role-cust", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", spawnCustomerWang)
		appendSpawnObs(t, &ledger, 3, "obs:role-prop", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "property", spawnProperty301)
		snap := evaluateLedgerSnapshot(t, ledger)

		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeBlockedGuard || res.GuardTruth != domain.GuardTruthFalse {
			t.Fatalf("got Outcome=%q GuardTruth=%q, want BLOCKED_GUARD/FALSE", res.Outcome, res.GuardTruth)
		}
		if res.Decision != nil {
			t.Fatalf("expected nil Decision when guard is FALSE")
		}
	})

	t.Run("guard_contested_blocks_spawn_with_disputed_roots", func(t *testing.T) {
		t.Parallel()
		ledger := buildSupportedViewingLedger(t)
		appendSpawnObs(t, &ledger, 6, "obs:refute-self-rep", "self_reported", domain.PolarityNegative, spawnEventID301)
		snap := evaluateLedgerSnapshot(t, ledger)

		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeBlockedGuard || res.GuardTruth != domain.GuardTruthContested {
			t.Fatalf("got Outcome=%q GuardTruth=%q, want BLOCKED_GUARD/CONTESTED", res.Outcome, res.GuardTruth)
		}
		if len(res.DisputedRootObsIDs) == 0 {
			t.Fatal("expected disputed root obs ids for contested creation guard")
		}
	})
}

// TestSpawnEvaluator_Adversarial covers the 5 mechanical adversarial probes:
// - Probe 1 (Sibling Entrypoints & Concurrent Interleaving): concurrent_read_only_interleaving
// - Probe 2 (Shared Container, Key-Space & Multi-Value Collision): multi_value_role_and_missing_key_rejected, delimiter_injection_and_cross_space_isolation
// - Probe 3 (Independent Oracles & Lifecycle Survival): immutability_and_json_roundtrip_oracle
// - Probe 4 (Fault-Rollback Purity & Replay): idempotent_replay_and_cross_space_policy
// - Probe 5 (Zero-Bypass External Seam & Boundary Inputs): boundary_hostile_zero_values_and_role_five_state
func TestSpawnEvaluator_Adversarial(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	rule := defaultSpawnRule()

	t.Run("multi_value_role_and_missing_key_rejected", func(t *testing.T) {
		t.Parallel()

		// Multi-value customer role on the same event must be rejected with zero dirty key.
		multiLedger := buildSupportedViewingLedger(t)
		appendSpawnObs(t, &multiLedger, 6, "obs:role-cust-2", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", "person:李女士")
		multiSnap := evaluateLedgerSnapshot(t, multiLedger)

		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    multiSnap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn (multi-value customer): %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeBlockedRoleDisambiguation {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, domain.SpawnOutcomeBlockedRoleDisambiguation)
		}
		if !slices.Equal(res.AmbiguousRoles, []string{"customer"}) {
			t.Fatalf("AmbiguousRoles = %v, want [customer]", res.AmbiguousRoles)
		}
		if res.NormalizedSpawnKey != "" || res.NormalizedBusinessKey != "" || res.Decision != nil {
			t.Fatalf("multi-value role must never emit business/spawn key or decision: %+v", res)
		}

		// Missing property role must be rejected with zero dirty key.
		missingLedger := domain.NewSpaceLedger()
		appendSpawnObs(t, &missingLedger, 1, "obs:ev-301", "instance_of", domain.PolarityPositive, spawnEventID301, spawnEventType)
		appendSpawnObs(t, &missingLedger, 2, "obs:role-cust", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "customer", spawnCustomerWang)
		missingSnap := evaluateLedgerSnapshot(t, missingLedger)

		resMissing, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    missingSnap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn (missing property): %v", err)
		}
		if resMissing.Outcome != domain.SpawnOutcomeBlockedRoleDisambiguation {
			t.Fatalf("Outcome = %q, want %q", resMissing.Outcome, domain.SpawnOutcomeBlockedRoleDisambiguation)
		}
		if !slices.Equal(resMissing.MissingRoles, []string{"property"}) {
			t.Fatalf("MissingRoles = %v, want [property]", resMissing.MissingRoles)
		}
		if resMissing.NormalizedSpawnKey != "" || resMissing.Decision != nil {
			t.Fatalf("missing key role must never emit spawn key or decision: %+v", resMissing)
		}
	})

	t.Run("delimiter_injection_and_cross_space_isolation", func(t *testing.T) {
		t.Parallel()

		k1, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, []string{"customer", "property"}, map[string]string{
			"customer": "a&property=b",
			"property": "c",
		})
		if err != nil {
			t.Fatalf("ComputeNormalizedSpawnKey k1: %v", err)
		}
		k2, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, []string{"customer", "property"}, map[string]string{
			"customer": "a",
			"property": "b&c",
		})
		if err != nil {
			t.Fatalf("ComputeNormalizedSpawnKey k2: %v", err)
		}
		if k1 == k2 {
			t.Fatalf("delimiter injection collided spawn keys: %q == %q", k1, k2)
		}

		// Reordered #key roles must normalize to identical key.
		kOrderA, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, []string{"property", "customer"}, map[string]string{
			"customer": spawnCustomerWang,
			"property": spawnProperty301,
		})
		if err != nil {
			t.Fatalf("ComputeNormalizedSpawnKey order A: %v", err)
		}
		kOrderB, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, []string{"customer", "property"}, map[string]string{
			"customer": spawnCustomerWang,
			"property": spawnProperty301,
		})
		if err != nil {
			t.Fatalf("ComputeNormalizedSpawnKey order B: %v", err)
		}
		if kOrderA != kOrderB {
			t.Fatalf("reordered #key drifted: %q != %q", kOrderA, kOrderB)
		}

		// Active candidate from another space or another process definition must NOT block/reuse in owner space.
		snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete: true,
				Matches: []domain.ActiveProcessCandidate{
					{InstanceID: "lease:other-space", ProcessDefID: spawnProcessDefID, OwnerSpace: "/general/sales"},
					{InstanceID: "lease:other-def", ProcessDefID: "process:other", OwnerSpace: spawnSpaceLeasing},
				},
			},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn cross-space candidate filter: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeSpawn {
			t.Fatalf("Outcome = %q, want SPAWN (foreign space/def candidates must be ignored)", res.Outcome)
		}
	})

	t.Run("immutability_and_json_roundtrip_oracle", func(t *testing.T) {
		t.Parallel()

		snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
		beforeBytes, err := json.Marshal(snap)
		if err != nil {
			t.Fatalf("marshal before snapshot: %v", err)
		}
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil || res.Decision == nil {
			t.Fatalf("EvaluateSpawn: err=%v res=%+v", err, res)
		}
		_, err = domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
			Decision:          *res.Decision,
			SpawnedInstanceID: "lease:P99",
			Dimension:         "sales",
			Manifest:          manifest,
			Facts:             snap,
			Coverage:          domain.CompleteInputCoverage(),
			Transitions: []domain.ProcessTransitionSpec{{
				ID:          "tr-1",
				Dimension:   "sales",
				FromState:   "lead",
				ToState:     "viewed",
				EventKind:   spawnEventType,
				MatchClause: "#match:customer,property",
			}},
		})
		if err != nil {
			t.Fatalf("EvaluatePostSpawnFirstTransition: %v", err)
		}
		afterBytes, err := json.Marshal(snap)
		if err != nil {
			t.Fatalf("marshal after snapshot: %v", err)
		}
		if string(beforeBytes) != string(afterBytes) {
			t.Fatalf("EvaluateSpawn/EvaluatePostSpawnFirstTransition mutated caller EvalSnapshot")
		}

		// Real JSON wire serialization round-trip of SpawnDecision.
		wire, err := json.Marshal(res.Decision)
		if err != nil {
			t.Fatalf("marshal SpawnDecision: %v", err)
		}
		var decoded domain.SpawnDecision
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatalf("unmarshal SpawnDecision: %v", err)
		}
		if decoded.NormalizedSpawnKey != res.Decision.NormalizedSpawnKey || decoded.ManifestDigest != res.Decision.ManifestDigest {
			t.Fatalf("JSON round-trip lost SpawnDecision fields: got %+v want %+v", decoded, *res.Decision)
		}
	})

	t.Run("idempotent_replay_and_cross_space_policy", func(t *testing.T) {
		t.Parallel()

		snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
		ruleReordered := defaultSpawnRule()
		ruleReordered.KeyRoles = []string{"property", "customer"}

		resA, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn A: %v", err)
		}
		resB, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     ruleReordered,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn B: %v", err)
		}
		if resA.NormalizedSpawnKey != resB.NormalizedSpawnKey {
			t.Fatalf("reordered #key replay drifted: %q != %q", resA.NormalizedSpawnKey, resB.NormalizedSpawnKey)
		}

		// Trailing slash space path is rejected fail-closed.
		badSpaceRule := defaultSpawnRule()
		badSpaceRule.InstanceOwnerSpace = "/general/leasing/"
		if _, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     badSpaceRule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		}); err == nil {
			t.Fatal("expected error for malformed trailing-slash owner space")
		}

		// Cross-space trigger denied by default in v1.
		crossRule := defaultSpawnRule()
		crossRule.InstanceOwnerSpace = "/general/branch-b"
		_, err = domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     crossRule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if !errors.Is(err, domain.ErrSpawnCrossSpaceDenied) {
			t.Fatalf("expected ErrSpawnCrossSpaceDenied, got %v", err)
		}

		// Event kind mismatch yields NO_MATCH without error.
		noMatch, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: "type:payment"},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil || noMatch.Outcome != domain.SpawnOutcomeNoMatch {
			t.Fatalf("expected NO_MATCH, got outcome=%q err=%v", noMatch.Outcome, err)
		}
	})

	t.Run("boundary_hostile_zero_values_and_role_five_state", func(t *testing.T) {
		t.Parallel()

		// Zero-value input fails closed with typed error.
		if _, err := domain.EvaluateSpawn(domain.SpawnEvalInput{}); !errors.Is(err, domain.ErrInvalidSpawnEvalInput) {
			t.Fatalf("expected ErrInvalidSpawnEvalInput for zero input, got %v", err)
		}

		// Contested #key role blocks with BLOCKED_EPISTEMIC and preserves disputed roots.
		contestedRoleLedger := buildSupportedViewingLedger(t)
		appendSpawnObs(t, &contestedRoleLedger, 6, "obs:refute-cust", domain.RolePredicate, domain.PolarityNegative, spawnEventID301, "customer", spawnCustomerWang)
		contestedRoleSnap := evaluateLedgerSnapshot(t, contestedRoleLedger)

		resRole, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    contestedRoleSnap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn contested role: %v", err)
		}
		if resRole.Outcome != domain.SpawnOutcomeBlockedEpistemic || resRole.RoleStatuses["customer"] != domain.StatusContested {
			t.Fatalf("expected BLOCKED_EPISTEMIC with customer=CONTESTED, got %+v", resRole)
		}
		if len(resRole.DisputedRootObsIDs) == 0 {
			t.Fatal("expected disputed roots for contested customer role")
		}
	})

	t.Run("concurrent_read_only_interleaving", func(t *testing.T) {
		t.Parallel()

		snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
		const workers = 8
		keys := make([]string, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
					Rule:     rule,
					Manifest: manifest,
					Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
					Facts:    snap,
					Coverage: domain.CompleteInputCoverage(),
					Lookup:   domain.ActiveInstanceLookup{Complete: true},
				})
				if err != nil {
					t.Errorf("worker %d EvaluateSpawn: %v", idx, err)
					return
				}
				if res.Outcome != domain.SpawnOutcomeSpawn || res.Decision == nil {
					t.Errorf("worker %d unexpected outcome: %+v", idx, res)
					return
				}
				keys[idx] = res.Decision.NormalizedSpawnKey
				_, err = domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
					Decision:          *res.Decision,
					SpawnedInstanceID: "lease:concurrent",
					Dimension:         "sales",
					Manifest:          manifest,
					Facts:             snap,
					Coverage:          domain.CompleteInputCoverage(),
					Transitions: []domain.ProcessTransitionSpec{{
						ID:          "tr-direct",
						Dimension:   "sales",
						FromState:   "lead",
						ToState:     "viewed",
						EventKind:   spawnEventType,
						MatchClause: "#match:customer,property",
					}},
				})
				if err != nil {
					t.Errorf("worker %d EvaluatePostSpawnFirstTransition: %v", idx, err)
				}
			}(i)
		}
		wg.Wait()
		for i := 1; i < workers; i++ {
			if keys[i] != keys[0] || keys[0] == "" {
				t.Fatalf("concurrent spawn keys diverged: %v", keys)
			}
		}
	})
}

func TestSpawnEvaluator_QC001_OccurrenceAdjudicationNotMaskedByType(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	rule := defaultSpawnRule()
	ledger := buildSupportedViewingLedger(t)
	appendSpawnObs(t, &ledger, 6, "obs:occurred", "event_occurred", domain.PolarityPositive, spawnEventID301)
	appendSpawnObs(t, &ledger, 7, "obs:denied-occurrence", "event_occurred", domain.PolarityNegative, spawnEventID301)
	snap := evaluateLedgerSnapshot(t, ledger)

	res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil {
		t.Fatalf("EvaluateSpawn: %v", err)
	}
	if res.Outcome != domain.SpawnOutcomeBlockedEpistemic || res.EventStatus != domain.StatusContested || res.Decision != nil {
		t.Fatalf("expected BLOCKED_EPISTEMIC/CONTESTED/nil decision, got outcome=%s status=%s decision=%v", res.Outcome, res.EventStatus, res.Decision != nil)
	}
	wantRoots := []string{"obs:denied-occurrence", "obs:occurred"}
	if !slices.Equal(res.DisputedRootObsIDs, wantRoots) {
		t.Fatalf("DisputedRootObsIDs = %v, want %v", res.DisputedRootObsIDs, wantRoots)
	}
}

func TestSpawnEvaluator_QC002_LookupAndCandidateKeyBinding(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	rule := defaultSpawnRule()
	ledger := buildSupportedViewingLedger(t)
	appendSpawnObs(t, &ledger, 6, "obs:inst301-cust", domain.RolePredicate, domain.PolarityPositive, "lease:301", "customer", spawnCustomerWang)
	appendSpawnObs(t, &ledger, 7, "obs:inst301-prop", domain.RolePredicate, domain.PolarityPositive, "lease:301", "property", spawnProperty301)
	snap := evaluateLedgerSnapshot(t, ledger)

	key301, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, rule.KeyRoles, map[string]string{
		"customer": spawnCustomerWang,
		"property": spawnProperty301,
	})
	if err != nil {
		t.Fatalf("ComputeNormalizedSpawnKey 301: %v", err)
	}
	key302, err := domain.ComputeNormalizedSpawnKey(spawnSpaceLeasing, spawnProcessDefID, rule.KeyRoles, map[string]string{
		"customer": spawnCustomerWang,
		"property": "unit:302室",
	})
	if err != nil {
		t.Fatalf("ComputeNormalizedSpawnKey 302: %v", err)
	}

	transitions := []domain.ProcessTransitionSpec{{
		ID:          "tr-viewing",
		Dimension:   "sales",
		FromState:   "lead",
		ToState:     "viewed",
		EventKind:   spawnEventType,
		MatchClause: "#match:customer,property",
	}}

	t.Run("stale_302_lookup_with_302_candidate_neither_reuses_nor_spawns", func(t *testing.T) {
		t.Parallel()
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete:        true,
				QueriedSpawnKey: key302,
				Matches: []domain.ActiveProcessCandidate{{
					InstanceID:    "lease:302",
					ProcessDefID:  spawnProcessDefID,
					OwnerSpace:    spawnSpaceLeasing,
					NormalizedKey: key302,
					States:        map[string]string{"sales": "lead"},
				}},
			},
			Transitions: transitions,
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeDeferredIncompleteScope || res.Decision != nil || res.ReusedInstanceID != "" {
			t.Fatalf("expected DEFERRED_INCOMPLETE_SCOPE with no reuse/spawn, got %+v", res)
		}
	})

	t.Run("candidate_key_mismatch_without_queried_key_neither_reuses_nor_spawns", func(t *testing.T) {
		t.Parallel()
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete: true,
				Matches: []domain.ActiveProcessCandidate{{
					InstanceID:    "lease:302",
					ProcessDefID:  spawnProcessDefID,
					OwnerSpace:    spawnSpaceLeasing,
					NormalizedKey: key302,
					States:        map[string]string{"sales": "lead"},
				}},
			},
			Transitions: transitions,
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeDeferredIncompleteScope || res.Decision != nil || res.ReusedInstanceID != "" {
			t.Fatalf("expected DEFERRED_INCOMPLETE_SCOPE on mismatched candidate key, got %+v", res)
		}
	})

	t.Run("stale_302_empty_lookup_does_not_spawn_301", func(t *testing.T) {
		t.Parallel()
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete:        true,
				QueriedSpawnKey: key302,
			},
		})
		if err != nil {
			t.Fatalf("EvaluateSpawn: %v", err)
		}
		if res.Outcome != domain.SpawnOutcomeDeferredIncompleteScope || res.Decision != nil {
			t.Fatalf("expected DEFERRED_INCOMPLETE_SCOPE for empty 302 lookup on 301 event, got %+v", res)
		}
	})

	t.Run("complete_301_lookup_reuses_sole_match_or_spawns_on_empty", func(t *testing.T) {
		t.Parallel()
		resReuse, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete:        true,
				QueriedSpawnKey: key301,
				Matches: []domain.ActiveProcessCandidate{{
					InstanceID:    "lease:301",
					ProcessDefID:  spawnProcessDefID,
					OwnerSpace:    spawnSpaceLeasing,
					NormalizedKey: key301,
					States:        map[string]string{"sales": "lead"},
				}},
			},
			Transitions: transitions,
		})
		if err != nil || resReuse.Outcome != domain.SpawnOutcomeReuseActive || resReuse.ReusedInstanceID != "lease:301" {
			t.Fatalf("expected REUSE_ACTIVE lease:301, got res=%+v err=%v", resReuse, err)
		}

		resSpawn, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: manifest,
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    snap,
			Coverage: domain.CompleteInputCoverage(),
			Lookup: domain.ActiveInstanceLookup{
				Complete:        true,
				QueriedSpawnKey: key301,
			},
		})
		if err != nil || resSpawn.Outcome != domain.SpawnOutcomeSpawn || resSpawn.Decision == nil {
			t.Fatalf("expected SPAWN on confirmed empty 301 lookup, got res=%+v err=%v", resSpawn, err)
		}
	})
}

func TestSpawnEvaluator_QC003_FrozenManifestAndTransitionGuardInFirstTransition(t *testing.T) {
	t.Parallel()

	bookingGuard := domain.RuleDef{
		ID:            "has_booking",
		HeadPredicate: "has_booking",
		HeadArity:     1,
		Version:       1,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   spawnSpaceLeasing,
		MangleClause:  `has_booking(E) :- confirmed_booking_confirmed(E).`,
	}
	baseManifest := buildSpawnTestManifest(t, bookingGuard)
	baseManifest.ExecutableDefinitions = append(baseManifest.ExecutableDefinitions, domain.ExecutableDefinition{
		DefinitionID: "transition:viewing",
		Kind:         "transition",
		Predicate:    "transition",
		Clause:       `transition(viewing, lead, viewed, "type:viewing", "has_booking", "customer,property").`,
	})
	v3Manifest, err := domain.BuildSemanticManifest(baseManifest)
	if err != nil {
		t.Fatalf("BuildSemanticManifest v3: %v", err)
	}
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
	spawnRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: v3Manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || spawnRes.Decision == nil {
		t.Fatalf("EvaluateSpawn v3: res=%+v err=%v", spawnRes, err)
	}

	// Valid v3 transition with booking guard stays at lead when booking is missing.
	stayRes, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          v3Manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
			GuardRuleID: "has_booking",
		}},
	})
	if err != nil || stayRes.Advanced || stayRes.FinalStateID != "lead" || len(stayRes.ProcessResult.Projections) != 0 {
		t.Fatalf("expected stay at lead without booking, got res=%+v err=%v", stayRes, err)
	}

	// Newer v4 manifest must be rejected with zero projections.
	v4Draft := v3Manifest.Clone()
	v4Draft.Version++
	v4Manifest, err := domain.BuildSemanticManifest(v4Draft)
	if err != nil {
		t.Fatalf("BuildSemanticManifest v4: %v", err)
	}
	v4Res, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          v4Manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
			GuardRuleID: "has_booking",
		}},
	})
	if err == nil || v4Res.Advanced || len(v4Res.ProcessResult.Projections) != 0 {
		t.Fatalf("expected error and zero projections for v4 manifest drift, got res=%+v err=%v", v4Res, err)
	}

	// Same v3 manifest with a transition omitting the pinned booking guard must be rejected.
	omittedGuardRes, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          v3Manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
			GuardRuleID: "",
		}},
	})
	if err == nil || omittedGuardRes.Advanced || len(omittedGuardRes.ProcessResult.Projections) != 0 {
		t.Fatalf("expected error and zero projections when pinned guard omitted, got res=%+v err=%v", omittedGuardRes, err)
	}
}

func TestSpawnEvaluator_QC004_OmittedDimensionOrderIndependence(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
	spawnRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || spawnRes.Decision == nil {
		t.Fatalf("EvaluateSpawn: res=%+v err=%v", spawnRes, err)
	}

	transitions := []domain.ProcessTransitionSpec{
		{ID: "viewing", Dimension: "sales", FromState: "lead", ToState: "viewed", EventKind: spawnEventType, MatchClause: "#match:customer,property"},
		{ID: "payment", Dimension: "billing", FromState: "lead", ToState: "paid", EventKind: "type:payment"},
	}
	resA, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions:       transitions,
	})
	if err != nil {
		t.Fatalf("EvaluatePostSpawnFirstTransition order A: %v", err)
	}
	reversed := slices.Clone(transitions)
	slices.Reverse(reversed)
	resB, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions:       reversed,
	})
	if err != nil {
		t.Fatalf("EvaluatePostSpawnFirstTransition order B: %v", err)
	}
	if !resA.Advanced || !resB.Advanced || resA.Dimension != "sales" || resB.Dimension != "sales" || resA.FinalStateID != "viewed" || resB.FinalStateID != "viewed" {
		t.Fatalf("dimension order changed result: A=%s/%s B=%s/%s", resA.Dimension, resA.FinalStateID, resB.Dimension, resB.FinalStateID)
	}
}

func TestSpawnEvaluator_QC005_CreationGuardRawRoleFactsPositiveNegatedContested(t *testing.T) {
	t.Parallel()

	t.Run("positive_raw_role_guard_evaluates_true", func(t *testing.T) {
		t.Parallel()
		g := domain.RuleDef{
			ID:            "eligible_leasing_start",
			HeadPredicate: "eligible_leasing_start",
			HeadArity:     1,
			Version:       1,
			Lifecycle:     domain.LifecycleActive,
			OriginSpace:   spawnSpaceLeasing,
			MangleClause:  `eligible_leasing_start(E) :- role(E, "customer", C), role(E, "property", P).`,
		}
		rule := defaultSpawnRule()
		rule.GuardPredicate = g.HeadPredicate
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: buildSpawnTestManifest(t, g),
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t)),
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil || res.GuardTruth != domain.GuardTruthTrue || res.Decision == nil {
			t.Fatalf("expected TRUE + SPAWN for positive raw role guard, got outcome=%s guard=%s decision=%v err=%v", res.Outcome, res.GuardTruth, res.Decision != nil, err)
		}
	})

	t.Run("negated_raw_role_guard_false_when_excluded_role_supported", func(t *testing.T) {
		t.Parallel()
		g := domain.RuleDef{
			ID:            "eligible_leasing_start",
			HeadPredicate: "eligible_leasing_start",
			HeadArity:     1,
			Version:       1,
			Lifecycle:     domain.LifecycleActive,
			OriginSpace:   spawnSpaceLeasing,
			MangleClause:  `eligible_leasing_start(E) :- confirmed_self_reported(E), !role(E, "salesperson", "person:小刘").`,
		}
		rule := defaultSpawnRule()
		rule.GuardPredicate = g.HeadPredicate
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: buildSpawnTestManifest(t, g),
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t)),
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil || res.Outcome != domain.SpawnOutcomeBlockedGuard || res.GuardTruth != domain.GuardTruthFalse || res.Decision != nil {
			t.Fatalf("expected BLOCKED_GUARD/FALSE for supported excluded salesperson, got outcome=%s guard=%s decision=%v err=%v", res.Outcome, res.GuardTruth, res.Decision != nil, err)
		}
	})

	t.Run("negated_raw_role_guard_contested_when_excluded_role_contested", func(t *testing.T) {
		t.Parallel()
		g := domain.RuleDef{
			ID:            "eligible_leasing_start",
			HeadPredicate: "eligible_leasing_start",
			HeadArity:     1,
			Version:       1,
			Lifecycle:     domain.LifecycleActive,
			OriginSpace:   spawnSpaceLeasing,
			MangleClause:  `eligible_leasing_start(E) :- confirmed_self_reported(E), !role(E, "salesperson", "person:小刘").`,
		}
		ledger := buildSupportedViewingLedger(t)
		appendSpawnObs(t, &ledger, 6, "obs:refute-sales", domain.RolePredicate, domain.PolarityNegative, spawnEventID301, "salesperson", spawnSalesLiu)
		rule := defaultSpawnRule()
		rule.GuardPredicate = g.HeadPredicate
		res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:     rule,
			Manifest: buildSpawnTestManifest(t, g),
			Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
			Facts:    evaluateLedgerSnapshot(t, ledger),
			Coverage: domain.CompleteInputCoverage(),
			Lookup:   domain.ActiveInstanceLookup{Complete: true},
		})
		if err != nil || res.Outcome != domain.SpawnOutcomeBlockedGuard || res.GuardTruth != domain.GuardTruthContested || res.Decision != nil {
			t.Fatalf("contested excluded role must not authorize spawn: outcome=%s guard=%s decision=%v err=%v", res.Outcome, res.GuardTruth, res.Decision != nil, err)
		}
		if len(res.DisputedRootObsIDs) == 0 {
			t.Fatal("expected disputed roots for contested excluded role")
		}
	})
}

func TestSpawnEvaluator_QC006_GuardPredicateResolutionAndAmbiguityRejection(t *testing.T) {
	t.Parallel()

	g1 := domain.RuleDef{
		ID:            "guard:leasing-policy-v1",
		HeadPredicate: "eligible_leasing_start",
		HeadArity:     1,
		Version:       1,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   spawnSpaceLeasing,
		MangleClause:  `eligible_leasing_start(E) :- confirmed_self_reported(E).`,
	}
	rule := defaultSpawnRule()
	rule.GuardPredicate = "eligible_leasing_start"
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))

	res, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: buildSpawnTestManifest(t, g1),
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || res.GuardTruth != domain.GuardTruthTrue || res.Decision == nil {
		t.Fatalf("expected predicate resolution to succeed, got outcome=%s guard=%s decision=%v err=%v", res.Outcome, res.GuardTruth, res.Decision != nil, err)
	}

	g2 := g1
	g2.ID = "guard:leasing-policy-v2"
	ambRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: buildSpawnTestManifest(t, g1, g2),
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if !errors.Is(err, domain.ErrSpawnInvalidGuard) || ambRes.Decision != nil {
		t.Fatalf("ambiguous guard predicate must fail closed with ErrSpawnInvalidGuard, got res=%+v err=%v", ambRes, err)
	}
}

func TestSpawnEvaluator_QC007_RuleManifestProcessDefIDBinding(t *testing.T) {
	t.Parallel()

	leasingManifest := buildSpawnTestManifest(t)
	purchaseManifest, err := domain.BuildSemanticManifest(domain.SemanticManifest{
		ProcessDefID: "process:purchase",
		Version:      1,
		RoleSpecs:    leasingManifest.RoleSpecs,
	})
	if err != nil {
		t.Fatalf("BuildSemanticManifest purchase: %v", err)
	}
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
	rule := defaultSpawnRule()

	badRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: purchaseManifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if !errors.Is(err, domain.ErrInvalidSpawnEvalInput) || badRes.Decision != nil || badRes.NormalizedSpawnKey != "" {
		t.Fatalf("mismatched rule/manifest must fail closed with no key or decision, got res=%+v err=%v", badRes, err)
	}

	okRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     rule,
		Manifest: leasingManifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || okRes.Outcome != domain.SpawnOutcomeSpawn || okRes.Decision == nil {
		t.Fatalf("paired leasing inputs must spawn, got res=%+v err=%v", okRes, err)
	}
}

func TestSpawnEvaluator_QC008_PostActivationIncompleteCoverageStaysAtInit(t *testing.T) {
	t.Parallel()

	manifest := buildSpawnTestManifest(t)
	snap := evaluateLedgerSnapshot(t, buildSupportedViewingLedger(t))
	spawnRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || spawnRes.Decision == nil {
		t.Fatalf("EvaluateSpawn: res=%+v err=%v", spawnRes, err)
	}

	transitions := []domain.ProcessTransitionSpec{{
		ID:          "tr-unguarded",
		Dimension:   "sales",
		FromState:   "lead",
		ToState:     "viewed",
		EventKind:   spawnEventType,
		MatchClause: "#match:customer,property",
	}}
	redactedRes, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.IncompleteInputCoverage("PERMISSION_REDACTED"),
		Transitions:       transitions,
	})
	if err != nil || redactedRes.Advanced || redactedRes.FinalStateID != "lead" || len(redactedRes.ProcessResult.Projections) != 0 {
		t.Fatalf("incomplete coverage must stay at lead with 0 projections, got res=%+v err=%v", redactedRes, err)
	}

	completeRes, err := domain.EvaluatePostSpawnFirstTransition(domain.PostSpawnTransitionInput{
		Decision:          *spawnRes.Decision,
		SpawnedInstanceID: "lease:P1",
		Dimension:         "sales",
		Manifest:          manifest,
		Facts:             snap,
		Coverage:          domain.CompleteInputCoverage(),
		Transitions:       transitions,
	})
	if err != nil || !completeRes.Advanced || completeRes.FinalStateID != "viewed" {
		t.Fatalf("complete coverage must advance to viewed, got res=%+v err=%v", completeRes, err)
	}
}

func TestSpawnEvaluator_QC009_ReuseRequiresTransitionVerification(t *testing.T) {
	t.Parallel()

	base := buildSpawnTestManifest(t)
	base.ExecutableDefinitions = append(base.ExecutableDefinitions, domain.ExecutableDefinition{
		DefinitionID: "transition:viewing",
		Kind:         "transition",
		Predicate:    "transition",
		Clause:       `transition(viewing, lead, viewed, "type:viewing", "", "customer,property").`,
	})
	manifest, err := domain.BuildSemanticManifest(base)
	if err != nil {
		t.Fatalf("BuildSemanticManifest: %v", err)
	}
	ledger := buildSupportedViewingLedger(t)
	appendSpawnObs(t, &ledger, 6, "obs:inst-cust", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "customer", spawnCustomerWang)
	appendSpawnObs(t, &ledger, 7, "obs:inst-prop", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "property", spawnProperty301)
	snap := evaluateLedgerSnapshot(t, ledger)

	// Omitting transition context on a unique match must NOT return unchecked REUSE_ACTIVE.
	uncheckedRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup: domain.ActiveInstanceLookup{
			Complete: true,
			Matches: []domain.ActiveProcessCandidate{{
				InstanceID:   "lease:P1",
				ProcessDefID: spawnProcessDefID,
				OwnerSpace:   spawnSpaceLeasing,
				States:       map[string]string{"sales": "lead"},
			}},
		},
	})
	if err == nil && uncheckedRes.Outcome == domain.SpawnOutcomeReuseActive && uncheckedRes.ReuseEval == nil {
		t.Fatal("returned unchecked REUSE_ACTIVE without transition verification")
	}
	if uncheckedRes.Outcome != domain.SpawnOutcomeDeferredIncompleteScope {
		t.Fatalf("expected DEFERRED_INCOMPLETE_SCOPE when transition context omitted, got %+v", uncheckedRes)
	}

	// With valid transition context, reuse verifies and projects.
	partOf, err := domain.BuildPartOfView([]domain.PartOfEdge{{
		ID:            "edge:1",
		PerspectiveID: "leasing",
		ChildID:       spawnEventID301,
		ParentID:      "lease:P1",
	}})
	if err != nil {
		t.Fatalf("BuildPartOfView: %v", err)
	}
	verifiedRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup: domain.ActiveInstanceLookup{
			Complete: true,
			Matches: []domain.ActiveProcessCandidate{{
				InstanceID:   "lease:P1",
				ProcessDefID: spawnProcessDefID,
				OwnerSpace:   spawnSpaceLeasing,
				States:       map[string]string{"sales": "lead"},
			}},
		},
		PartOf:        partOf,
		PerspectiveID: "leasing",
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
		}},
	})
	if err != nil || verifiedRes.Outcome != domain.SpawnOutcomeReuseActive || verifiedRes.ReuseEval == nil || len(verifiedRes.ReuseEval.Projections) != 1 {
		t.Fatalf("expected verified REUSE_ACTIVE with 1 projection, got res=%+v err=%v", verifiedRes, err)
	}
}

func TestSpawnEvaluator_QC010_ReuseBeforeCreationOnlyRoleCardinality(t *testing.T) {
	t.Parallel()

	base := buildSpawnTestManifest(t)
	base.RoleSpecs[2].Required = true // salesperson is required, max_cardinality=1, non-key
	manifest, err := domain.BuildSemanticManifest(base)
	if err != nil {
		t.Fatalf("BuildSemanticManifest: %v", err)
	}

	ledger := buildSupportedViewingLedger(t)
	appendSpawnObs(t, &ledger, 6, "obs:substitute", domain.RolePredicate, domain.PolarityPositive, spawnEventID301, "salesperson", "person:替班")
	appendSpawnObs(t, &ledger, 7, "obs:inst-cust", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "customer", spawnCustomerWang)
	appendSpawnObs(t, &ledger, 8, "obs:inst-prop", domain.RolePredicate, domain.PolarityPositive, "lease:P1", "property", spawnProperty301)
	snap := evaluateLedgerSnapshot(t, ledger)

	partOf, err := domain.BuildPartOfView([]domain.PartOfEdge{{
		ID:            "edge:sub",
		PerspectiveID: "leasing",
		ChildID:       spawnEventID301,
		ParentID:      "lease:P1",
	}})
	if err != nil {
		t.Fatalf("BuildPartOfView: %v", err)
	}

	// With a uniquely owned matching lease and #match:customer,property, two salespeople must reuse and project.
	reuseRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup: domain.ActiveInstanceLookup{
			Complete: true,
			Matches: []domain.ActiveProcessCandidate{{
				InstanceID:   "lease:P1",
				ProcessDefID: spawnProcessDefID,
				OwnerSpace:   spawnSpaceLeasing,
				States:       map[string]string{"sales": "lead"},
			}},
		},
		PartOf:        partOf,
		PerspectiveID: "leasing",
		Transitions: []domain.ProcessTransitionSpec{{
			ID:          "viewing",
			Dimension:   "sales",
			FromState:   "lead",
			ToState:     "viewed",
			EventKind:   spawnEventType,
			MatchClause: "#match:customer,property",
		}},
	})
	if err != nil || reuseRes.Outcome != domain.SpawnOutcomeReuseActive || reuseRes.ReuseEval == nil || len(reuseRes.ReuseEval.Projections) != 1 {
		t.Fatalf("expected REUSE_ACTIVE with 1 projection despite 2 non-key salespeople, got res=%+v err=%v", reuseRes, err)
	}

	// Without an active match, the same event must be blocked from spawning due to ambiguous required salesperson role.
	noMatchRes, err := domain.EvaluateSpawn(domain.SpawnEvalInput{
		Rule:     defaultSpawnRule(),
		Manifest: manifest,
		Event:    domain.ProcessEvent{ID: spawnEventID301, Kind: spawnEventType},
		Facts:    snap,
		Coverage: domain.CompleteInputCoverage(),
		Lookup:   domain.ActiveInstanceLookup{Complete: true},
	})
	if err != nil || noMatchRes.Outcome != domain.SpawnOutcomeBlockedRoleDisambiguation || !slices.Equal(noMatchRes.AmbiguousRoles, []string{"salesperson"}) || noMatchRes.Decision != nil {
		t.Fatalf("expected BLOCKED_ROLE_DISAMBIGUATION for salesperson on no-match branch, got res=%+v err=%v", noMatchRes, err)
	}
}
