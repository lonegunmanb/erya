package domain_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
)

type spySpawnSideEffectObserver struct {
	mu       sync.Mutex
	attempts int
	onRead   func()
}

func (s *spySpawnSideEffectObserver) SpawnAttemptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onRead != nil {
		s.onRead()
	}
	return s.attempts
}

type spawnReconcileFixture struct {
	onto        domain.EffectiveOntology
	manifest    domain.SemanticManifest
	transitions []domain.ProcessTransitionSpec
	record      domain.SpawnRecord
	manualRecs  []domain.ManualProcessRecord
	tEffective  time.Time
	tReported   time.Time
	tCorrected  time.Time
}

func newSpawnReconcileFixture(t *testing.T) spawnReconcileFixture {
	t.Helper()
	tEffective := time.Date(2026, 12, 24, 14, 35, 0, 0, time.UTC)
	tReported := time.Date(2026, 12, 24, 14, 40, 0, 0, time.UTC)
	tCorrected := time.Date(2026, 12, 25, 9, 10, 0, 0, time.UTC)

	onto := process055Ontology()
	for _, name := range []string{"instance_of", "part_of"} {
		onto.Terms[name] = domain.TermDef{
			Name:      name,
			Kind:      domain.TermPredicate,
			Lifecycle: domain.LifecycleActive,
			Version:   1,
			Roles: []domain.RoleDef{
				{Name: "subject", EntityKind: "string"},
				{Name: "target", EntityKind: "string"},
			},
		}
	}

	manifest := domain.SemanticManifest{
		ProcessDefID:   "proc:leasing",
		Version:        1,
		SemanticDigest: "sha256:leasing-v1-digest",
		RoleSpecs: []domain.RoleSpec{
			{Name: "customer", Required: true},
			{Name: "property", Required: true},
		},
		ExecutableDefinitions: []domain.ExecutableDefinition{
			{
				DefinitionID: "transition:view-to-viewed",
				Clause:       "transition(viewing, init, viewed_301).",
			},
		},
	}

	transitions := []domain.ProcessTransitionSpec{
		{
			ID:          "view-to-viewed",
			Dimension:   "state",
			FromState:   "init",
			ToState:     "viewed_301",
			EventKind:   "viewing",
			MatchClause: "#match:customer,property",
		},
	}

	origin, err := domain.NewSameSpaceOrigin("/sales/mall")
	if err != nil {
		t.Fatalf("NewSameSpaceOrigin: %v", err)
	}
	decision := domain.SpawnDecision{
		RuleID:                "spawn:on-viewing",
		ProcessDefID:          "proc:leasing",
		ProcessDefVersion:     1,
		ManifestDigest:        manifest.SemanticDigest,
		Origin:                origin,
		TriggerEventID:        "ev:view-1",
		TriggerEventKind:      "viewing",
		NormalizedBusinessKey: `"customer"="person:wang"&"property"="unit:301"`,
		NormalizedSpawnKey:    `spawn:"/sales/mall"|"proc:leasing"|"customer"="person:wang"&"property"="unit:301"`,
		InitStateID:           "init",
		RoleBindings: []domain.SpawnRoleBinding{
			{
				RoleName:             "customer",
				TargetID:             "person:wang",
				SupportingRootObsIDs: []string{"obs-view-1"},
				SourceEventID:        "ev:view-1",
			},
			{
				RoleName:             "property",
				TargetID:             "unit:301",
				SupportingRootObsIDs: []string{"obs-view-1"},
				SourceEventID:        "ev:view-1",
			},
		},
		SupportingRootObsIDs: []string{"obs-view-1"},
	}
	record, err := domain.NewSpawnRecordFromDecision("proc:p1", "spawnop:001", decision, tReported, 10)
	if err != nil {
		t.Fatalf("NewSpawnRecordFromDecision: %v", err)
	}

	manualRecs := []domain.ManualProcessRecord{
		{
			ID:        "manual-quote-1",
			Kind:      "quote",
			Summary:   "经理人工报价：月租 ¥12,000",
			AuthorID:  "user:manager",
			RootObsID: "obs-manual-quote-1",
		},
		{
			ID:        "manual-neg-1",
			Kind:      "negotiation",
			Summary:   "议价记录：免租期 2 个月",
			AuthorID:  "user:manager",
			RootObsID: "obs-manual-neg-1",
		},
	}

	return spawnReconcileFixture{
		onto:        onto,
		manifest:    manifest,
		transitions: transitions,
		record:      record,
		manualRecs:  manualRecs,
		tEffective:  tEffective,
		tReported:   tReported,
		tCorrected:  tCorrected,
	}
}

func (f spawnReconcileFixture) buildBaseLedger(t *testing.T) (domain.SpaceLedger, []domain.BitemporalRecord, domain.PartOfView) {
	t.Helper()
	ledger := domain.NewSpaceLedger()
	author := ev012Principal()
	spacePath := "/sales/mall"

	ledger.Observations["obs-view-1"] = domain.Observation{
		ID:         "obs-view-1",
		SpacePath:  spacePath,
		SourceID:   "src-xiaoliu",
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    "小刘带王总看 301",
		Author:     author,
		Seq:        1,
	}
	for _, id := range []string{"ev:view-1", "viewing", "person:wang", "unit:301", "unit:302", "proc:p1", "customer", "property"} {
		ledger.Mentions[id] = domain.ScopedMention{ID: id, ObsID: "obs-view-1", SurfaceText: id, Seq: 1}
	}
	ledger.Claims["c-ev-type"] = domain.Claim{
		ID: "c-ev-type", ObsID: "obs-view-1", Predicate: "instance_of",
		ArgMentionIDs: []string{"ev:view-1", "viewing"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 2,
	}
	ledger.Claims["c-ev-cust"] = domain.Claim{
		ID: "c-ev-cust", ObsID: "obs-view-1", Predicate: "role",
		ArgMentionIDs: []string{"ev:view-1", "customer", "person:wang"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 3,
	}
	ledger.Claims["c-ev-prop-301"] = domain.Claim{
		ID: "c-ev-prop-301", ObsID: "obs-view-1", Predicate: "role",
		ArgMentionIDs: []string{"ev:view-1", "property", "unit:301"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 4,
	}
	ledger.Claims["c-p1-cust"] = domain.Claim{
		ID: "c-p1-cust", ObsID: "obs-view-1", Predicate: "role",
		ArgMentionIDs: []string{"proc:p1", "customer", "person:wang"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 5,
	}
	ledger.Claims["c-p1-prop-301"] = domain.Claim{
		ID: "c-p1-prop-301", ObsID: "obs-view-1", Predicate: "role",
		ArgMentionIDs: []string{"proc:p1", "property", "unit:301"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 6,
	}
	ledger.Claims["c-part-of"] = domain.Claim{
		ID: "c-part-of", ObsID: "obs-view-1", Predicate: "part_of",
		ArgMentionIDs: []string{"ev:view-1", "proc:p1"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 7,
	}

	eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
	records := []domain.BitemporalRecord{
		{RecordID: "obs-view-1", RecordKind: "observation", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-ev-type", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-ev-cust", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-ev-prop-301", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-p1-cust", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-p1-prop-301", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
		{RecordID: "c-part-of", RecordKind: "claim", Effective: &eff, KnownAt: f.tReported},
	}

	partOf := process055Memberships(t, "proc:p1", "ev:view-1")
	return ledger, records, partOf
}

func (f spawnReconcileFixture) applyCorrection301To302(
	ledger *domain.SpaceLedger,
	records *[]domain.BitemporalRecord,
) {
	author := ev012Principal()
	ledger.Observations["obs-fix-302"] = domain.Observation{
		ID:         "obs-fix-302",
		SpacePath:  "/sales/mall",
		SourceID:   "src-xiaoliu",
		SourceKind: domain.SourceDirectRecord,
		Excerpt:    "更正：实际带看的是 302 室",
		Author:     author,
		Seq:        8,
	}
	ledger.Tombstones["ts-prop-301"] = domain.Tombstone{
		ID:         "ts-prop-301",
		TargetKind: domain.TargetClaim,
		TargetID:   "c-ev-prop-301",
		Reason:     "corrected 301 to 302",
		Author:     author,
		Seq:        9,
	}
	ledger.Claims["c-ev-prop-302"] = domain.Claim{
		ID: "c-ev-prop-302", ObsID: "obs-fix-302", Predicate: "role",
		ArgMentionIDs: []string{"ev:view-1", "property", "unit:302"}, Polarity: domain.PolarityPositive,
		Author: author, Seq: 10,
	}
	eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
	*records = append(*records,
		domain.BitemporalRecord{RecordID: "obs-fix-302", RecordKind: "observation", Effective: &eff, KnownAt: f.tCorrected},
		domain.BitemporalRecord{RecordID: "ts-prop-301", RecordKind: "tombstone", KnownAt: f.tCorrected},
		domain.BitemporalRecord{RecordID: "c-ev-prop-302", RecordKind: "claim", Effective: &eff, KnownAt: f.tCorrected},
	)
}

func TestSpawnReconcile_CorrectingUnit301To302PreservesManualQuotesAndRecomputesViewingState(t *testing.T) {
	t.Parallel()
	f := newSpawnReconcileFixture(t)
	ledger, records, partOf := f.buildBaseLedger(t)

	// Before correction: P1 is VALID and transitions to viewed_301.
	snapBefore, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("EvaluateSpace before correction: %v", err)
	}
	resBefore, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
		Record:        f.record,
		Facts:         snapBefore,
		Manifest:      f.manifest,
		PartOf:        partOf,
		Coverage:      domain.CompleteInputCoverage(),
		Dimension:     "state",
		Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
		Transitions:   f.transitions,
		PerspectiveID: "leasing",
		ManualRecords: f.manualRecs,
	})
	if err != nil {
		t.Fatalf("ReconcileSpawnOnEventChange before correction: %v", err)
	}
	if resBefore.BasisStatus != domain.SpawnBasisValid || !resBefore.BasisValid || resBefore.AutoAdvancePaused {
		t.Fatalf("before correction expected VALID unpaused, got status=%s valid=%v paused=%v",
			resBefore.BasisStatus, resBefore.BasisValid, resBefore.AutoAdvancePaused)
	}
	if resBefore.CurrentStates["state"] != "viewed_301" {
		t.Fatalf("before correction state = %q, want viewed_301", resBefore.CurrentStates["state"])
	}

	// After Xiao Liu corrects 301 -> 302:
	f.applyCorrection301To302(&ledger, &records)
	snapAfter, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("EvaluateSpace after correction: %v", err)
	}
	resAfter, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
		Record:        f.record,
		Facts:         snapAfter,
		Manifest:      f.manifest,
		PartOf:        partOf,
		Coverage:      domain.CompleteInputCoverage(),
		Dimension:     "state",
		Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
		Transitions:   f.transitions,
		PerspectiveID: "leasing",
		ManualRecords: f.manualRecs,
	})
	if err != nil {
		t.Fatalf("ReconcileSpawnOnEventChange after correction: %v", err)
	}

	// State 1: Immutable SpawnRecord preserves original 301 creation history.
	if resAfter.SpawnRecord.InstanceID != "proc:p1" || resAfter.SpawnRecord.TriggerEventID != "ev:view-1" {
		t.Fatalf("SpawnRecord mutated: %+v", resAfter.SpawnRecord)
	}
	if len(resAfter.SpawnRecord.RoleBindings) != 2 || resAfter.SpawnRecord.RoleBindings[1].TargetID != "unit:301" {
		t.Fatalf("SpawnRecord original role bindings mutated: %+v", resAfter.SpawnRecord.RoleBindings)
	}

	// State 2: SpawnBasisStatus marked NEEDS_VERIFICATION and auto-advance paused.
	if resAfter.BasisStatus != domain.SpawnBasisNeedsVerification || resAfter.BasisValid {
		t.Fatalf("after 301->302 expected NEEDS_VERIFICATION, got status=%s valid=%v", resAfter.BasisStatus, resAfter.BasisValid)
	}
	if !resAfter.AutoAdvancePaused {
		t.Fatalf("expected AutoAdvancePaused=true after 301->302 correction")
	}
	if resAfter.ChangedRoleTargets["property"] != "unit:302" {
		t.Fatalf("ChangedRoleTargets[property] = %q, want unit:302", resAfter.ChangedRoleTargets["property"])
	}
	if resAfter.RoleBindingStatuses["property"] != domain.StatusWithdrawn {
		t.Fatalf("RoleBindingStatuses[property] = %s, want WITHDRAWN", resAfter.RoleBindingStatuses["property"])
	}
	if err := domain.CheckSpawnAdvanceGate(resAfter.BasisStatus, true); !errors.Is(err, domain.ErrSpawnBasisVerificationRequired) {
		t.Fatalf("CheckSpawnAdvanceGate(dependent=true) = %v, want ErrSpawnBasisVerificationRequired", err)
	}
	if err := domain.CheckSpawnAdvanceGate(resAfter.BasisStatus, false); err != nil {
		t.Fatalf("CheckSpawnAdvanceGate(dependent=false) = %v, want nil (manual quotes allowed)", err)
	}

	// State 3: P1 and manager's manual quotes/negotiations are preserved, while "301 viewed" is cancelled.
	if !resAfter.InstancePreserved {
		t.Fatalf("expected InstancePreserved=true")
	}
	if len(resAfter.PreservedManualRecords) != 2 ||
		resAfter.PreservedManualRecords[0].ID != "manual-quote-1" ||
		resAfter.PreservedManualRecords[1].ID != "manual-neg-1" {
		t.Fatalf("manual quotes/negotiations not preserved: %+v", resAfter.PreservedManualRecords)
	}
	if resAfter.CurrentStates["state"] != "init" {
		t.Fatalf("after 301->302 correction state = %q, want init (301 viewed cancelled)", resAfter.CurrentStates["state"])
	}
}

func TestSpawnReconcile_TriggerEventRetractionRefutationAndContestationPauseAdvance(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		mutate     func(l *domain.SpaceLedger)
		wantStatus domain.EpistemicStatus
	}{
		{
			name: "withdrawn_trigger_event",
			mutate: func(l *domain.SpaceLedger) {
				l.Tombstones["ts-ev-type"] = domain.Tombstone{
					ID: "ts-ev-type", TargetKind: domain.TargetClaim, TargetID: "c-ev-type",
					Author: ev012Principal(), Seq: 20,
				}
			},
			wantStatus: domain.StatusWithdrawn,
		},
		{
			name: "contested_trigger_event",
			mutate: func(l *domain.SpaceLedger) {
				author := ev012Principal()
				l.Observations["obs-dispute"] = domain.Observation{
					ID: "obs-dispute", SpacePath: "/sales/mall", SourceID: "src-auditor", SourceKind: domain.SourceDirectRecord, Excerpt: "否认发生带看", Author: author, Seq: 20,
				}
				l.Claims["c-ev-type-neg"] = domain.Claim{
					ID: "c-ev-type-neg", ObsID: "obs-dispute", Predicate: "instance_of",
					ArgMentionIDs: []string{"ev:view-1", "viewing"}, Polarity: domain.PolarityNegative,
					Author: author, Seq: 21,
				}
			},
			wantStatus: domain.StatusContested,
		},
		{
			name: "refuted_trigger_event",
			mutate: func(l *domain.SpaceLedger) {
				author := ev012Principal()
				l.Tombstones["ts-ev-type"] = domain.Tombstone{
					ID: "ts-ev-type", TargetKind: domain.TargetClaim, TargetID: "c-ev-type",
					Author: author, Seq: 20,
				}
				l.Observations["obs-refute"] = domain.Observation{
					ID: "obs-refute", SpacePath: "/sales/mall", SourceID: "src-auditor", SourceKind: domain.SourceDirectRecord, Excerpt: "确认未发生带看", Author: author, Seq: 21,
				}
				l.Claims["c-ev-type-neg"] = domain.Claim{
					ID: "c-ev-type-neg", ObsID: "obs-refute", Predicate: "instance_of",
					ArgMentionIDs: []string{"ev:view-1", "viewing"}, Polarity: domain.PolarityNegative,
					Author: author, Seq: 22,
				}
			},
			wantStatus: domain.StatusRefuted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSpawnReconcileFixture(t)
			ledger, _, partOf := f.buildBaseLedger(t)
			tc.mutate(&ledger)

			snap, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
			if err != nil {
				t.Fatalf("EvaluateSpace: %v", err)
			}
			res, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
				Record:        f.record,
				Facts:         snap,
				Manifest:      f.manifest,
				PartOf:        partOf,
				Coverage:      domain.CompleteInputCoverage(),
				Dimension:     "state",
				Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
				Transitions:   f.transitions,
				PerspectiveID: "leasing",
				ManualRecords: f.manualRecs,
			})
			if err != nil {
				t.Fatalf("ReconcileSpawnOnEventChange: %v", err)
			}
			if res.TriggerEventStatus != tc.wantStatus {
				t.Fatalf("TriggerEventStatus = %s, want %s", res.TriggerEventStatus, tc.wantStatus)
			}
			if res.BasisStatus != domain.SpawnBasisNeedsVerification || !res.AutoAdvancePaused {
				t.Fatalf("expected NEEDS_VERIFICATION + paused, got %s paused=%v", res.BasisStatus, res.AutoAdvancePaused)
			}
			if !res.InstancePreserved || len(res.PreservedManualRecords) != 2 {
				t.Fatalf("instance and manual records must be preserved: preserved=%v manual=%d",
					res.InstancePreserved, len(res.PreservedManualRecords))
			}
			if res.CurrentStates["state"] != "init" {
				t.Fatalf("paused instance must not advance state, got %q", res.CurrentStates["state"])
			}
		})
	}
}

func TestReplay_HistoricalReplayExplainsOriginalSpawnWithZeroSideEffects(t *testing.T) {
	t.Parallel()
	f := newSpawnReconcileFixture(t)
	ledger, records, partOf := f.buildBaseLedger(t)
	f.applyCorrection301To302(&ledger, &records)

	eff, err := domain.NewDurationInterval(f.tEffective, f.tEffective)
	if err != nil {
		t.Fatalf("NewDurationInterval: %v", err)
	}
	coverage := domain.CoverageProof{
		WindowClosed:        true,
		PermissionsComplete: true,
		NotTruncated:        true,
		SourceWatermarks:    map[string]uint64{"/sales/mall": 10},
		RequiredWatermarks:  map[string]uint64{"/sales/mall": 10},
	}

	baseReplayInput := func(knownAt time.Time, observer domain.SpawnSideEffectObserver) domain.ProcessReadOnlyReplayInput {
		return domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest:      f.manifest,
				Ontology:      f.onto,
				Ledger:        ledger,
				Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: knownAt},
				LedgerRecords: records,
				PartOf:        partOf,
				Coverage:      coverage,
				Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
				Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
				EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: eff, KnownAt: f.tReported}},
				Transitions:   f.transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord:        &f.record,
			ManualRecords:      f.manualRecs,
			SideEffectObserver: observer,
		}
	}

	// Cut 1: known_at = 14:40 (before correction) -> explains original 301 spawn as VALID, zero spawn side effects.
	spy := &spySpawnSideEffectObserver{}
	resBefore, err := domain.ReplayProcessReadOnly(baseReplayInput(f.tReported, spy))
	if err != nil {
		t.Fatalf("ReplayProcessReadOnly(before correction): %v", err)
	}
	if !resBefore.ReadOnly || resBefore.SpawnSideEffectsCount != 0 || spy.attempts != 0 {
		t.Fatalf("expected strict read-only zero side effects, got readOnly=%v count=%d spy=%d",
			resBefore.ReadOnly, resBefore.SpawnSideEffectsCount, spy.attempts)
	}
	if resBefore.SpawnRecord == nil || resBefore.SpawnRecord.TriggerEventID != "ev:view-1" {
		t.Fatalf("missing historical SpawnRecord explanation: %+v", resBefore.SpawnRecord)
	}
	if resBefore.SpawnBasisStatus != domain.SpawnBasisValid {
		t.Fatalf("known_at before correction SpawnBasisStatus = %s, want VALID", resBefore.SpawnBasisStatus)
	}
	if len(resBefore.Projections) != 1 || resBefore.Projections[0].NextStateID != "viewed_301" {
		t.Fatalf("known_at before correction projections = %+v, want transition to viewed_301", resBefore.Projections)
	}

	// Cut 2: known_at = next-day 09:10 (after 301->302 correction) -> SpawnRecord still explains origin,
	// SpawnBasisStatus is NEEDS_VERIFICATION, 301 viewed is cancelled, manual records preserved, zero spawn side effects.
	resAfter, err := domain.ReplayProcessReadOnly(baseReplayInput(f.tCorrected, spy))
	if err != nil {
		t.Fatalf("ReplayProcessReadOnly(after correction): %v", err)
	}
	if !resAfter.ReadOnly || resAfter.SpawnSideEffectsCount != 0 || spy.attempts != 0 {
		t.Fatalf("expected strict read-only zero side effects after correction")
	}
	if resAfter.SpawnRecord == nil || resAfter.SpawnRecord.RuleID != "spawn:on-viewing" {
		t.Fatalf("SpawnRecord explanation lost after correction: %+v", resAfter.SpawnRecord)
	}
	if resAfter.SpawnBasisStatus != domain.SpawnBasisNeedsVerification {
		t.Fatalf("known_at after correction SpawnBasisStatus = %s, want NEEDS_VERIFICATION", resAfter.SpawnBasisStatus)
	}
	if len(resAfter.Projections) != 0 {
		t.Fatalf("known_at after 301->302 correction should cancel 301 viewing projection, got %+v", resAfter.Projections)
	}
	if len(resAfter.PreservedManualRecords) != 2 {
		t.Fatalf("manual records not preserved in replay result: %+v", resAfter.PreservedManualRecords)
	}

	// ReplayReport attachment helper preserves zero side effects.
	var report domain.ReplayReport
	domain.AttachSpawnExplanation(&report, resAfter.SpawnRecord, resAfter.SpawnBasisStatus)
	if report.SpawnRecord == nil || report.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || report.SpawnSideEffectsCount != 0 {
		t.Fatalf("AttachSpawnExplanation produced unexpected report: %+v", report)
	}

	// Fail-closed check: if a buggy hook triggers a spawn attempt during replay, ReplayProcessReadOnly must fail closed.
	reads := 0
	hostileSpy := &spySpawnSideEffectObserver{}
	hostileSpy.onRead = func() {
		reads++
		if reads == 2 {
			hostileSpy.attempts++
		}
	}
	if _, err := domain.ReplayProcessReadOnly(baseReplayInput(f.tReported, hostileSpy)); !errors.Is(err, domain.ErrReplaySpawnSideEffectForbidden) {
		t.Fatalf("hostile side-effect spy err = %v, want ErrReplaySpawnSideEffectForbidden", err)
	}
}

// TestSpawnReconcile_Adversarial exercises the 5 mechanical adversarial probes:
// Probe 1 (Sibling Entrypoints & Concurrency): concurrent_reconcile_replay_and_clone_under_race
// Probe 2 (Shared Container, Key-Space & Independent-Basis Isolation): independent_supported_basis_prevents_false_pause_and_blocks_spoofed_or_cross_instance_bases
// Probe 3 (Independent Oracles & Lifecycle Survival): space_qualified_root_matching_and_zero_side_effect_oracle
// Probe 4 (Fault-Rollback Purity & Determinism): invalid_records_and_order_independent_cuts_fail_closed
// Probe 5 (Zero-Bypass Serialization & Boundary-Hostile Inputs): json_roundtrip_with_utf8_and_zero_timestamps
func TestSpawnReconcile_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("concurrent_reconcile_replay_and_clone_under_race", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, partOf := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)
		snap, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
		if err != nil {
			t.Fatalf("EvaluateSpace: %v", err)
		}
		eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		coverage := domain.CoverageProof{
			WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
			SourceWatermarks:   map[string]uint64{"/sales/mall": 10},
			RequiredWatermarks: map[string]uint64{"/sales/mall": 10},
		}

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, recErr := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
					Record:        f.record,
					Facts:         snap,
					Manifest:      f.manifest,
					PartOf:        partOf,
					Coverage:      domain.CompleteInputCoverage(),
					Dimension:     "state",
					Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
					Transitions:   f.transitions,
					PerspectiveID: "leasing",
					ManualRecords: f.manualRecs,
				})
				if recErr != nil {
					t.Errorf("concurrent reconcile err: %v", recErr)
					return
				}
				// Mutate returned slices/maps to prove deep-copy isolation.
				res.SpawnRecord.RoleBindings[0].TargetID = "mutated"
				res.PreservedManualRecords[0].Summary = "mutated"

				spy := &spySpawnSideEffectObserver{}
				rep, repErr := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
					ProcessReplayInput: domain.ProcessReplayInput{
						Manifest:      f.manifest,
						Ontology:      f.onto,
						Ledger:        ledger,
						Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tCorrected},
						LedgerRecords: records,
						PartOf:        partOf,
						Coverage:      coverage,
						Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
						Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
						EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: eff, KnownAt: f.tReported}},
						Transitions:   f.transitions,
						PerspectiveID: "leasing",
					},
					SpawnRecord:        &f.record,
					ManualRecords:      f.manualRecs,
					SideEffectObserver: spy,
				})
				if repErr != nil || rep.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || spy.attempts != 0 {
					t.Errorf("concurrent replay unexpected: status=%s spy=%d err=%v", rep.SpawnBasisStatus, spy.attempts, repErr)
				}
			}()
		}
		wg.Wait()
		if f.record.RoleBindings[0].TargetID != "person:wang" {
			t.Fatalf("original SpawnRecord was mutated by caller: %+v", f.record.RoleBindings)
		}
	})

	t.Run("independent_supported_basis_prevents_false_pause_and_blocks_spoofed_or_cross_instance_bases", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, _, _ := f.buildBaseLedger(t)
		author := ev012Principal()

		// Withdraw the original viewing event.
		ledger.Tombstones["ts-ev-type"] = domain.Tombstone{
			ID: "ts-ev-type", TargetKind: domain.TargetClaim, TargetID: "c-ev-type",
			Author: author, Seq: 20,
		}

		// Add spoofed/unsafe bases that MUST NOT rescue P1:
		// 1) A part_of for a DIFFERENT instance proc:p2 (key-space collision probe)
		// 2) A CONTESTED booking event on proc:p1
		// 3) A part_of on proc:p1 sharing ONLY the invalidated trigger obs-view-1
		ledger.Observations["obs-other-p2"] = domain.Observation{ID: "obs-other-p2", SpacePath: "/sales/mall", SourceID: "src-p2", SourceKind: domain.SourceDirectRecord, Excerpt: "p2 booking", Author: author, Seq: 21}
		ledger.Mentions["ev:book-p2"] = domain.ScopedMention{ID: "ev:book-p2", ObsID: "obs-other-p2", SurfaceText: "ev:book-p2", Seq: 21}
		ledger.Mentions["proc:p2"] = domain.ScopedMention{ID: "proc:p2", ObsID: "obs-other-p2", SurfaceText: "proc:p2", Seq: 21}
		ledger.Claims["c-p2-part"] = domain.Claim{
			ID: "c-p2-part", ObsID: "obs-other-p2", Predicate: "part_of",
			ArgMentionIDs: []string{"ev:book-p2", "proc:p2"}, Polarity: domain.PolarityPositive, Author: author, Seq: 22,
		}

		ledger.Observations["obs-contested-1"] = domain.Observation{ID: "obs-contested-1", SpacePath: "/sales/mall", SourceID: "src-c1", SourceKind: domain.SourceDirectRecord, Excerpt: "booking", Author: author, Seq: 23}
		ledger.Observations["obs-contested-2"] = domain.Observation{ID: "obs-contested-2", SpacePath: "/sales/mall", SourceID: "src-c2", SourceKind: domain.SourceDirectRecord, Excerpt: "not booking", Author: author, Seq: 24}
		ledger.Mentions["ev:book-contested"] = domain.ScopedMention{ID: "ev:book-contested", ObsID: "obs-contested-1", SurfaceText: "ev:book-contested", Seq: 23}
		ledger.Mentions["booking"] = domain.ScopedMention{ID: "booking", ObsID: "obs-contested-1", SurfaceText: "booking", Seq: 23}
		ledger.Claims["c-bc-part"] = domain.Claim{
			ID: "c-bc-part", ObsID: "obs-contested-1", Predicate: "part_of",
			ArgMentionIDs: []string{"ev:book-contested", "proc:p1"}, Polarity: domain.PolarityPositive, Author: author, Seq: 25,
		}
		ledger.Claims["c-bc-type-pos"] = domain.Claim{
			ID: "c-bc-type-pos", ObsID: "obs-contested-1", Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:book-contested", "booking"}, Polarity: domain.PolarityPositive, Author: author, Seq: 26,
		}
		ledger.Claims["c-bc-type-neg"] = domain.Claim{
			ID: "c-bc-type-neg", ObsID: "obs-contested-2", Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:book-contested", "booking"}, Polarity: domain.PolarityNegative, Author: author, Seq: 27,
		}

		ledger.Mentions["ev:same-root"] = domain.ScopedMention{ID: "ev:same-root", ObsID: "obs-view-1", SurfaceText: "ev:same-root", Seq: 28}
		ledger.Claims["c-same-root-part"] = domain.Claim{
			ID: "c-same-root-part", ObsID: "obs-view-1", Predicate: "part_of",
			ArgMentionIDs: []string{"ev:same-root", "proc:p1"}, Polarity: domain.PolarityPositive, Author: author, Seq: 28,
		}

		snapNoValidBackup, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
		if err != nil {
			t.Fatalf("EvaluateSpace: %v", err)
		}
		resNoBackup, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record: f.record,
			Facts:  snapNoValidBackup,
			IndependentBases: []domain.IndependentBasisRef{
				{BasisID: "contested-basis", EventID: "ev:book-contested"},
				{BasisID: "same-root-basis", EventID: "ev:same-root"},
				{BasisID: "self-trigger", EventID: "ev:view-1"},
			},
			ManualRecords: f.manualRecs,
		})
		if err != nil {
			t.Fatalf("ReconcileSpawnOnEventChange(no valid backup): %v", err)
		}
		if resNoBackup.BasisStatus != domain.SpawnBasisNeedsVerification || !resNoBackup.AutoAdvancePaused {
			t.Fatalf("spoofed/unsafe bases must not rescue P1, got status=%s paused=%v ids=%v",
				resNoBackup.BasisStatus, resNoBackup.AutoAdvancePaused, resNoBackup.IndependentSupportingIDs)
		}

		// Now add a genuine independent SUPPORTED booking basis on P1.
		ledger.Observations["obs-booking-2"] = domain.Observation{ID: "obs-booking-2", SpacePath: "/sales/mall", SourceID: "src-b2", SourceKind: domain.SourceDirectRecord, Excerpt: "客户独立签约预约", Author: author, Seq: 30}
		ledger.Mentions["ev:booking-2"] = domain.ScopedMention{ID: "ev:booking-2", ObsID: "obs-booking-2", SurfaceText: "ev:booking-2", Seq: 30}
		ledger.Claims["c-b2-type"] = domain.Claim{
			ID: "c-b2-type", ObsID: "obs-booking-2", Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:booking-2", "booking"}, Polarity: domain.PolarityPositive, Author: author, Seq: 31,
		}
		ledger.Claims["c-b2-part"] = domain.Claim{
			ID: "c-b2-part", ObsID: "obs-booking-2", Predicate: "part_of",
			ArgMentionIDs: []string{"ev:booking-2", "proc:p1"}, Polarity: domain.PolarityPositive, Author: author, Seq: 32,
		}

		snapWithBackup, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
		if err != nil {
			t.Fatalf("EvaluateSpace with independent backup: %v", err)
		}
		resWithBackup, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record:        f.record,
			Facts:         snapWithBackup,
			ManualRecords: f.manualRecs,
		})
		if err != nil {
			t.Fatalf("ReconcileSpawnOnEventChange with independent backup: %v", err)
		}
		if resWithBackup.BasisStatus != domain.SpawnBasisSupportedByOtherBasis || !resWithBackup.BasisValid || resWithBackup.AutoAdvancePaused {
			t.Fatalf("independent SUPPORTED basis must prevent false pause, got status=%s valid=%v paused=%v",
				resWithBackup.BasisStatus, resWithBackup.BasisValid, resWithBackup.AutoAdvancePaused)
		}
		if len(resWithBackup.IndependentSupportingIDs) != 1 || resWithBackup.IndependentSupportingIDs[0] != "ev:booking-2" {
			t.Fatalf("IndependentSupportingIDs = %v, want [ev:booking-2]", resWithBackup.IndependentSupportingIDs)
		}
		if err := domain.CheckSpawnAdvanceGate(resWithBackup.BasisStatus, true); err != nil {
			t.Fatalf("CheckSpawnAdvanceGate for SUPPORTED_BY_OTHER_BASIS = %v, want nil", err)
		}
	})

	t.Run("space_qualified_root_matching_and_zero_side_effect_oracle", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		// Construct a snapshot with a space-qualified root obs ID matching the trigger's wire obs ID.
		snap := domain.EvalSnapshot{
			Facts: map[string]domain.GroundedFact{
				domain.CanonicalFactKey("instance_of", []string{"ev:view-1", "viewing"}): {
					Predicate: "instance_of", Args: []string{"ev:view-1", "viewing"}, Status: domain.StatusWithdrawn,
				},
				domain.CanonicalFactKey("part_of", []string{"ev:derived-same-obs", "proc:p1"}): {
					Predicate: "part_of", Args: []string{"ev:derived-same-obs", "proc:p1"},
					Status:               domain.StatusSupported,
					SupportingRootObsIDs: []string{"/sales/mall\x00obs-view-1"},
				},
			},
		}
		res, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record: f.record,
			Facts:  snap,
		})
		if err != nil {
			t.Fatalf("ReconcileSpawnOnEventChange: %v", err)
		}
		if res.BasisStatus != domain.SpawnBasisNeedsVerification || !res.AutoAdvancePaused {
			t.Fatalf("space-qualified copy of invalidated root must not qualify as independent basis: %+v", res)
		}
	})

	t.Run("invalid_records_and_order_independent_cuts_fail_closed", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		badRecords := []domain.SpawnRecord{
			{},
			{InstanceID: "p1", RuleID: "r1", ProcessDefID: "d1", TriggerEventID: "e1"},
			{
				InstanceID: "p1", RuleID: "r1", ProcessDefID: "d1", TriggerEventID: "e1", ManifestDigest: "sha256:x",
				Origin: domain.ProcessInstanceOrigin{DefinitionOriginSpace: "/sales@case", InstanceOwnerSpace: "/sales"},
			},
			{
				InstanceID: "p1", RuleID: "r1", ProcessDefID: "d1", TriggerEventID: "e1", ManifestDigest: "sha256:x",
				RoleBindings: []domain.SpawnRoleBinding{{RoleName: "customer", TargetID: ""}},
			},
		}
		for i, bad := range badRecords {
			if _, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{Record: bad}); !errors.Is(err, domain.ErrInvalidSpawnRecord) {
				t.Fatalf("badRecords[%d] err = %v, want ErrInvalidSpawnRecord", i, err)
			}
		}
		if err := domain.CheckSpawnAdvanceGate(domain.SpawnBasisStatus("BOGUS"), true); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("CheckSpawnAdvanceGate(BOGUS) err = %v, want ErrInvalidInput", err)
		}

		// Order independence across repeated cuts: tCorrected -> tReported -> tCorrected.
		ledger, records, partOf := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)
		eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		coverage := domain.CoverageProof{
			WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
			SourceWatermarks:   map[string]uint64{"/sales/mall": 10},
			RequiredWatermarks: map[string]uint64{"/sales/mall": 10},
		}
		runCut := func(known time.Time) domain.SpawnBasisStatus {
			out, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
				ProcessReplayInput: domain.ProcessReplayInput{
					Manifest: f.manifest, Ontology: f.onto, Ledger: ledger,
					Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: known},
					LedgerRecords: records, PartOf: partOf, Coverage: coverage,
					Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
					Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
					EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: eff, KnownAt: f.tReported}},
					Transitions:   f.transitions,
					PerspectiveID: "leasing",
				},
				SpawnRecord: &f.record,
			})
			if err != nil {
				t.Fatalf("ReplayProcessReadOnly(%s): %v", known, err)
			}
			return out.SpawnBasisStatus
		}
		if s1, s2, s3 := runCut(f.tCorrected), runCut(f.tReported), runCut(f.tCorrected); s1 != domain.SpawnBasisNeedsVerification || s2 != domain.SpawnBasisValid || s3 != domain.SpawnBasisNeedsVerification {
			t.Fatalf("cuts not deterministic across order: %s, %s, %s", s1, s2, s3)
		}
	})

	t.Run("json_roundtrip_with_utf8_and_zero_timestamps", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		rec := f.record.Clone()
		rec.RecordedAt = time.Time{} // zero timestamp must omit cleanly via omitzero
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal SpawnRecord: %v", err)
		}
		var decoded domain.SpawnRecord
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal SpawnRecord: %v", err)
		}
		if err := decoded.Validate(); err != nil {
			t.Fatalf("decoded SpawnRecord invalid: %v", err)
		}
		if !decoded.RecordedAt.IsZero() || decoded.TriggerEventID != "ev:view-1" {
			t.Fatalf("unexpected decoded SpawnRecord: %+v", decoded)
		}

		var report domain.ReplayReport
		domain.AttachSpawnExplanation(&report, &decoded, domain.SpawnBasisNeedsVerification)
		repRaw, err := json.Marshal(report)
		if err != nil {
			t.Fatalf("marshal ReplayReport: %v", err)
		}
		var repDecoded domain.ReplayReport
		if err := json.Unmarshal(repRaw, &repDecoded); err != nil {
			t.Fatalf("unmarshal ReplayReport: %v", err)
		}
		if repDecoded.SpawnRecord == nil || repDecoded.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || repDecoded.SpawnSideEffectsCount != 0 {
			t.Fatalf("unexpected ReplayReport roundtrip: %+v", repDecoded)
		}
	})
}

func TestSpawnReconcile_QCRegressions(t *testing.T) {
	t.Parallel()

	// QC-001: kind/membership-only transition without #match guard must not project after 301->302 correction,
	// while an independent qualifying transition still projects and manual records remain preserved.
	t.Run("qc001_invalidated_kind_membership_transition_blocked_and_independent_transition_projects", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, _ := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)

		// Add an independent qualifying event (manual quote confirmation) effective at T+30m, known at tCorrected.
		tQuote := f.tEffective.Add(30 * time.Minute)
		quoteEff, _ := domain.NewDurationInterval(tQuote, tQuote)
		author := ev012Principal()
		ledger.Observations["obs-quote-ev"] = domain.Observation{
			ID: "obs-quote-ev", SpacePath: "/sales/mall", SourceID: "src-mgr",
			SourceKind: domain.SourceDirectRecord, Excerpt: "经理记录报价", Author: author, Seq: 15,
		}
		for _, id := range []string{"ev:quote-1", "quote_logged"} {
			ledger.Mentions[id] = domain.ScopedMention{ID: id, ObsID: "obs-quote-ev", SurfaceText: id, Seq: 15}
		}
		ledger.Claims["c-quote-type"] = domain.Claim{
			ID: "c-quote-type", ObsID: "obs-quote-ev", Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:quote-1", "quote_logged"}, Polarity: domain.PolarityPositive, Author: author, Seq: 16,
		}
		ledger.Claims["c-quote-part"] = domain.Claim{
			ID: "c-quote-part", ObsID: "obs-quote-ev", Predicate: "part_of",
			ArgMentionIDs: []string{"ev:quote-1", "proc:p1"}, Polarity: domain.PolarityPositive, Author: author, Seq: 17,
		}
		records = append(records,
			domain.BitemporalRecord{RecordID: "obs-quote-ev", RecordKind: "observation", Effective: &quoteEff, KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-quote-type", RecordKind: "claim", Effective: &quoteEff, KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-quote-part", RecordKind: "claim", Effective: &quoteEff, KnownAt: f.tCorrected},
		)

		partOf := process055Memberships(t, "proc:p1", "ev:view-1", "ev:quote-1")
		transitions := []domain.ProcessTransitionSpec{
			// Kind/membership-only transition (no #match guard).
			{ID: "view-to-viewed", Dimension: "state", FromState: "init", ToState: "viewed_301", EventKind: "viewing"},
			// Downstream step that would be fed if viewed_301 had wrongly projected.
			{ID: "viewed-to-closed", Dimension: "state", FromState: "viewed_301", ToState: "closed", EventKind: "quote_logged"},
			// Independent qualifying transition from init.
			{ID: "init-to-quoted", Dimension: "state", FromState: "init", ToState: "quoted", EventKind: "quote_logged"},
		}
		manifest := f.manifest
		manifest.ExecutableDefinitions = []domain.ExecutableDefinition{
			{DefinitionID: "transition:view-to-viewed", Clause: "transition(viewing, init, viewed_301)."},
			{DefinitionID: "transition:viewed-to-closed", Clause: "transition(quote_logged, viewed_301, closed)."},
			{DefinitionID: "transition:init-to-quoted", Clause: "transition(quote_logged, init, quoted)."},
		}
		viewEff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		coverage := domain.CoverageProof{
			WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
			SourceWatermarks:   map[string]uint64{"/sales/mall": 20},
			RequiredWatermarks: map[string]uint64{"/sales/mall": 20},
		}

		// Pre-correction cut at T: viewed_301 still projects.
		beforeRes, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest: manifest, Ontology: f.onto, Ledger: ledger, LedgerRecords: records,
				PartOf: partOf, Cut: domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tReported},
				Coverage:      coverage,
				Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
				Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
				EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: viewEff, KnownAt: f.tReported}},
				Transitions:   transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord:   &f.record,
			ManualRecords: f.manualRecs,
		})
		if err != nil {
			t.Fatalf("pre-correction replay: %v", err)
		}
		if beforeRes.SpawnBasisStatus != domain.SpawnBasisValid || len(beforeRes.Projections) != 1 || beforeRes.Projections[0].NextStateID != "viewed_301" {
			t.Fatalf("pre-correction expected VALID + viewed_301, got status=%s proj=%+v", beforeRes.SpawnBasisStatus, beforeRes.Projections)
		}

		// Post-correction cut at T (viewing only): NEEDS_VERIFICATION, zero projections, manual quote preserved.
		afterViewOnly, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest: manifest, Ontology: f.onto, Ledger: ledger, LedgerRecords: records,
				PartOf: partOf, Cut: domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tCorrected},
				Coverage:      coverage,
				Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
				Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
				EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: viewEff, KnownAt: f.tReported}},
				Transitions:   transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord:   &f.record,
			ManualRecords: f.manualRecs,
		})
		if err != nil {
			t.Fatalf("post-correction viewing-only replay: %v", err)
		}
		if afterViewOnly.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || len(afterViewOnly.Projections) != 0 {
			t.Fatalf("post-correction viewing-only expected NEEDS_VERIFICATION + 0 projections, got status=%s proj=%+v",
				afterViewOnly.SpawnBasisStatus, afterViewOnly.Projections)
		}
		if len(afterViewOnly.PreservedManualRecords) != 2 {
			t.Fatalf("manual quote records not preserved: %+v", afterViewOnly.PreservedManualRecords)
		}

		// Post-correction cut at T+30m (with independent quote event): viewed_301 must NOT project or feed viewed-to-closed,
		// while independent init-to-quoted STILL projects.
		afterWithQuote, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest: manifest, Ontology: f.onto, Ledger: ledger, LedgerRecords: records,
				PartOf: partOf, Cut: domain.BitemporalCut{EffectiveAt: tQuote, KnownAt: f.tCorrected},
				Coverage:  coverage,
				Instances: []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
				Events: []domain.ProcessEvent{
					{ID: "ev:view-1", Kind: "viewing"},
					{ID: "ev:quote-1", Kind: "quote_logged"},
				},
				EventTimes: []domain.ProcessEventTime{
					{EventID: "ev:view-1", Effective: viewEff, KnownAt: f.tReported},
					{EventID: "ev:quote-1", Effective: quoteEff, KnownAt: f.tCorrected},
				},
				Transitions:   transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord:   &f.record,
			ManualRecords: f.manualRecs,
		})
		if err != nil {
			t.Fatalf("post-correction with quote replay: %v", err)
		}
		if len(afterWithQuote.Projections) != 1 || afterWithQuote.Projections[0].NextStateID != "quoted" {
			t.Fatalf("expected only independent init->quoted projection (no viewed_301/closed), got %+v", afterWithQuote.Projections)
		}
	})

	// QC-002: replay at known_at 1s before creation hides SpawnRecord and SpawnBasisStatus; at creation returns them.
	t.Run("qc002_creation_visibility_gated_by_known_at_and_snapshot", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, partOf := f.buildBaseLedger(t)
		eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		baseIn := domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest: f.manifest, Ontology: f.onto, Ledger: ledger, LedgerRecords: records,
				PartOf: partOf, Cut: domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tReported.Add(-time.Second)},
				Coverage: domain.CoverageProof{
					WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
					SourceWatermarks: map[string]uint64{"/sales/mall": 10}, RequiredWatermarks: map[string]uint64{"/sales/mall": 10},
				},
				Instances:     []domain.ProcessInstance{{ID: "proc:p1", States: map[string]string{"state": "init"}}},
				Events:        []domain.ProcessEvent{{ID: "ev:view-1", Kind: "viewing"}},
				EventTimes:    []domain.ProcessEventTime{{EventID: "ev:view-1", Effective: eff, KnownAt: f.tReported}},
				Transitions:   f.transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord: &f.record,
		}

		before, err := domain.ReplayProcessReadOnly(baseIn)
		if err != nil {
			t.Fatalf("replay before creation: %v", err)
		}
		if before.SpawnRecord != nil || before.SpawnBasisStatus != "" || before.SpawnReconciliation != nil {
			t.Fatalf("future creation exposed before RecordedAt: rec=%+v status=%q", before.SpawnRecord, before.SpawnBasisStatus)
		}

		atCreationIn := baseIn
		atCreationIn.Cut.KnownAt = f.tReported
		atCreation, err := domain.ReplayProcessReadOnly(atCreationIn)
		if err != nil {
			t.Fatalf("replay at creation: %v", err)
		}
		if atCreation.SpawnRecord == nil || atCreation.SpawnBasisStatus != domain.SpawnBasisValid {
			t.Fatalf("at creation expected original record + VALID, got rec=%+v status=%q", atCreation.SpawnRecord, atCreation.SpawnBasisStatus)
		}
	})

	// QC-003: invalidated viewing at T and independent booking effective at T+1h with known_at after both.
	t.Run("qc003_basis_reconciliation_respects_effective_cut", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, partOf := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)

		tBooking := f.tEffective.Add(time.Hour)
		bookEff, _ := domain.NewDurationInterval(tBooking, tBooking)
		obs := ledger.Observations["obs-view-1"]
		obs.ID = "obs-backup-booking"
		obs.SourceID = "src-backup"
		obs.Seq = 11
		ledger.Observations[obs.ID] = obs
		for _, id := range []string{"ev:booking-later", "booking"} {
			ledger.Mentions[id] = domain.ScopedMention{ID: id, ObsID: obs.ID, SurfaceText: id, Seq: 11}
		}
		ledger.Claims["c-bk-type"] = domain.Claim{
			ID: "c-bk-type", ObsID: obs.ID, Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:booking-later", "booking"}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 12,
		}
		ledger.Claims["c-bk-part"] = domain.Claim{
			ID: "c-bk-part", ObsID: obs.ID, Predicate: "part_of",
			ArgMentionIDs: []string{"ev:booking-later", f.record.InstanceID}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 13,
		}
		records = append(records,
			domain.BitemporalRecord{RecordID: obs.ID, RecordKind: "observation", Effective: &bookEff, KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bk-type", RecordKind: "claim", Effective: &bookEff, KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bk-part", RecordKind: "claim", Effective: &bookEff, KnownAt: f.tCorrected},
		)

		viewEff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		runAtEffective := func(effCut time.Time) domain.SpawnBasisStatus {
			got, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
				ProcessReplayInput: domain.ProcessReplayInput{
					Manifest: f.manifest, Ontology: f.onto, Ledger: ledger, LedgerRecords: records,
					PartOf: partOf, Cut: domain.BitemporalCut{EffectiveAt: effCut, KnownAt: f.tCorrected},
					Coverage: domain.CoverageProof{
						WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
						SourceWatermarks: map[string]uint64{"/sales/mall": 15}, RequiredWatermarks: map[string]uint64{"/sales/mall": 15},
					},
					Instances:     []domain.ProcessInstance{{ID: f.record.InstanceID, States: map[string]string{"state": "init"}}},
					Events:        []domain.ProcessEvent{{ID: f.record.TriggerEventID, Kind: "viewing"}},
					EventTimes:    []domain.ProcessEventTime{{EventID: f.record.TriggerEventID, Effective: viewEff, KnownAt: f.tReported}},
					Transitions:   f.transitions,
					PerspectiveID: "leasing",
				},
				SpawnRecord: &f.record,
			})
			if err != nil {
				t.Fatalf("replay at effective=%s: %v", effCut, err)
			}
			return got.SpawnBasisStatus
		}

		if status := runAtEffective(f.tEffective); status != domain.SpawnBasisNeedsVerification {
			t.Fatalf("at T expected NEEDS_VERIFICATION (future booking excluded), got %s", status)
		}
		if status := runAtEffective(tBooking); status != domain.SpawnBasisSupportedByOtherBasis {
			t.Fatalf("at T+1h expected SUPPORTED_BY_OTHER_BASIS, got %s", status)
		}
	})

	// QC-004 & QC-005: explicit cross-instance fact and untyped bare part_of must NOT clear pause;
	// distinct space with same raw root ID MUST qualify; supported P1 booking clears pause.
	t.Run("qc004_qc005_independent_basis_association_occurrence_and_scoped_roots", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		add := func(s domain.EvalSnapshot, pred string, status domain.EpistemicStatus, root string, args ...string) {
			k := domain.CanonicalFactKey(pred, args)
			s.Facts[k] = domain.GroundedFact{FactKey: k, Predicate: pred, Args: args, Status: status, SupportingRootObsIDs: []string{root}}
		}

		// Cross-instance explicit booking on P2 must NOT rescue P1.
		snapP2 := domain.EvalSnapshot{Facts: map[string]domain.GroundedFact{}}
		add(snapP2, "part_of", domain.StatusSupported, "obs-book", "ev:booking", "proc:p2")
		add(snapP2, "instance_of", domain.StatusSupported, "obs-book", "ev:booking", "booking")
		gotP2, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record: f.record,
			Facts:  snapP2,
			IndependentBases: []domain.IndependentBasisRef{
				{EventID: "ev:booking", Predicate: "part_of", Args: []string{"ev:booking", "proc:p2"}},
			},
		})
		if err != nil {
			t.Fatalf("cross-instance reconcile: %v", err)
		}
		if gotP2.BasisStatus != domain.SpawnBasisNeedsVerification || !gotP2.AutoAdvancePaused {
			t.Fatalf("P2 booking must not rescue P1, got %s paused=%v", gotP2.BasisStatus, gotP2.AutoAdvancePaused)
		}

		// Bare part_of without affirmative supported occurrence on P1 must NOT rescue P1.
		snapUntyped := domain.EvalSnapshot{Facts: map[string]domain.GroundedFact{}}
		add(snapUntyped, "part_of", domain.StatusSupported, "obs-assign", "ev:booking", f.record.InstanceID)
		gotUntyped, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record: f.record,
			Facts:  snapUntyped,
		})
		if err != nil {
			t.Fatalf("untyped reconcile: %v", err)
		}
		if gotUntyped.BasisStatus != domain.SpawnBasisNeedsVerification || !gotUntyped.AutoAdvancePaused {
			t.Fatalf("bare part_of without occurrence support must not rescue P1, got %s paused=%v",
				gotUntyped.BasisStatus, gotUntyped.AutoAdvancePaused)
		}

		// QC-005: distinct space /sales/other with same raw root ID obs-view-1 MUST rescue P1.
		snapOtherSpace := domain.EvalSnapshot{Facts: map[string]domain.GroundedFact{}}
		otherRoot := "/sales/other\x00obs-view-1"
		add(snapOtherSpace, "part_of", domain.StatusSupported, otherRoot, "ev:booking", f.record.InstanceID)
		add(snapOtherSpace, "instance_of", domain.StatusSupported, otherRoot, "ev:booking", "booking")
		gotOtherSpace, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record: f.record,
			Facts:  snapOtherSpace,
		})
		if err != nil {
			t.Fatalf("other-space reconcile: %v", err)
		}
		if gotOtherSpace.BasisStatus != domain.SpawnBasisSupportedByOtherBasis || gotOtherSpace.AutoAdvancePaused {
			t.Fatalf("distinct scoped observation under /sales/other should rescue P1, got %s paused=%v",
				gotOtherSpace.BasisStatus, gotOtherSpace.AutoAdvancePaused)
		}
	})

	// QC-006: withdrawing original Viewing type and retyping same event as Booking must pause even when TriggerEventKind is empty.
	t.Run("qc006_retyped_trigger_event_pauses_even_without_explicit_trigger_kind", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, _, _ := f.buildBaseLedger(t)
		deleted := ledger.Claims["c-ev-type"]
		ledger.Tombstones["withdraw-viewing"] = domain.Tombstone{
			ID: "withdraw-viewing", TargetKind: domain.TargetClaim, TargetID: deleted.ID, Author: deleted.Author, Seq: 20,
		}
		note := ledger.Mentions["viewing"]
		note.ID = "booking"
		note.SurfaceText = "booking"
		ledger.Mentions[note.ID] = note
		retyped := deleted
		retyped.ID = "type-booking"
		retyped.ArgMentionIDs = []string{f.record.TriggerEventID, "booking"}
		retyped.Seq = 21
		ledger.Claims[retyped.ID] = retyped

		facts, err := domain.EvaluateSpace(f.onto, nil, ledger, domain.EvalOptions{})
		if err != nil {
			t.Fatalf("EvaluateSpace: %v", err)
		}
		rec := f.record
		rec.TriggerEventKind = ""
		got, err := domain.ReconcileSpawnOnEventChange(domain.SpawnReconcileInput{
			Record:   rec,
			Facts:    facts,
			Manifest: f.manifest,
		})
		if err != nil {
			t.Fatalf("ReconcileSpawnOnEventChange: %v", err)
		}
		if got.BasisStatus != domain.SpawnBasisNeedsVerification || !got.AutoAdvancePaused {
			t.Fatalf("retyped trigger event must pause with NEEDS_VERIFICATION, got %s paused=%v",
				got.BasisStatus, got.AutoAdvancePaused)
		}
	})

	// QC-011: replay P1 at quoted and P2 at init with kind-only init->viewed_301 and viewing owned only by P1.
	// Suppressing the invalidated (ev:view-1, P1) pair must NOT reassign ev:view-1 to P2,
	// while an independently owned event on P2 can still advance P2.
	t.Run("qc011_replay_gate_does_not_reassign_invalidated_trigger_to_other_instance", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, partOf := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)
		eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)

		transitions := append([]domain.ProcessTransitionSpec(nil), f.transitions...)
		transitions[0].MatchClause = ""

		in := domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest:      f.manifest,
				Ontology:      f.onto,
				Ledger:        ledger,
				LedgerRecords: records,
				PartOf:        partOf,
				Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tCorrected},
				Coverage: domain.CoverageProof{
					WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
					SourceWatermarks:   map[string]uint64{"/sales/mall": 10},
					RequiredWatermarks: map[string]uint64{"/sales/mall": 10},
				},
				Instances: []domain.ProcessInstance{
					{ID: f.record.InstanceID, States: map[string]string{"state": "quoted"}},
					{ID: "proc:p2", States: map[string]string{"state": "init"}},
				},
				Events:        []domain.ProcessEvent{{ID: f.record.TriggerEventID, Kind: "viewing"}},
				EventTimes:    []domain.ProcessEventTime{{EventID: f.record.TriggerEventID, Effective: eff, KnownAt: f.tReported}},
				Transitions:   transitions,
				PerspectiveID: "leasing",
			},
			SpawnRecord: &f.record,
		}

		got, err := domain.ReplayProcessReadOnly(in)
		if err != nil {
			t.Fatalf("ReplayProcessReadOnly: %v", err)
		}
		if got.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || len(got.Projections) != 0 {
			t.Fatalf("expected NEEDS_VERIFICATION and 0 projections (no rerouting to P2), got status=%s proj=%+v",
				got.SpawnBasisStatus, got.Projections)
		}

		// Add an independently owned viewing event for P2; P2 must still advance while P1 stays paused.
		tP2 := f.tEffective.Add(15 * time.Minute)
		effP2, _ := domain.NewDurationInterval(tP2, tP2)
		partWithP2, err := domain.BuildPartOfView([]domain.PartOfEdge{
			{ChildID: f.record.TriggerEventID, ParentID: f.record.InstanceID, PerspectiveID: "leasing", Basis: "p1 viewing"},
			{ChildID: "ev:p2-view", ParentID: "proc:p2", PerspectiveID: "leasing", Basis: "p2 viewing"},
		})
		if err != nil {
			t.Fatalf("BuildPartOfView: %v", err)
		}
		inWithP2 := in
		inWithP2.Cut.EffectiveAt = tP2
		inWithP2.PartOf = partWithP2
		inWithP2.Events = append(append([]domain.ProcessEvent(nil), in.Events...), domain.ProcessEvent{ID: "ev:p2-view", Kind: "viewing"})
		inWithP2.EventTimes = append(append([]domain.ProcessEventTime(nil), in.EventTimes...), domain.ProcessEventTime{EventID: "ev:p2-view", Effective: effP2, KnownAt: f.tCorrected})

		gotWithP2, err := domain.ReplayProcessReadOnly(inWithP2)
		if err != nil {
			t.Fatalf("ReplayProcessReadOnly(with P2 event): %v", err)
		}
		if gotWithP2.SpawnBasisStatus != domain.SpawnBasisNeedsVerification {
			t.Fatalf("P1 basis status = %s, want NEEDS_VERIFICATION", gotWithP2.SpawnBasisStatus)
		}
		if len(gotWithP2.Projections) != 1 || gotWithP2.Projections[0].InstanceID != "proc:p2" || gotWithP2.Projections[0].EventID != "ev:p2-view" {
			t.Fatalf("expected only P2's own event to project, got %+v", gotWithP2.Projections)
		}
	})

	// QC-012: booking claims without claim-level effective intervals but with ProcessEventTime at T+1h
	// must NOT rescue P1 at T, and MUST rescue and project at T+1h.
	t.Run("qc012_basis_reconciliation_enforces_resolved_event_time_cut", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, _ := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)

		tBooking := f.tEffective.Add(time.Hour)
		bookEff, _ := domain.NewDurationInterval(tBooking, tBooking)
		obs := ledger.Observations["obs-view-1"]
		obs.ID = "obs-booking-et"
		obs.SourceID = "src-booking-et"
		obs.Seq = 11
		ledger.Observations[obs.ID] = obs
		for _, id := range []string{"ev:booking-et", "booking"} {
			ledger.Mentions[id] = domain.ScopedMention{ID: id, ObsID: obs.ID, SurfaceText: id, Seq: 11}
		}
		ledger.Claims["c-bket-type"] = domain.Claim{
			ID: "c-bket-type", ObsID: obs.ID, Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:booking-et", "booking"}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 12,
		}
		ledger.Claims["c-bket-part"] = domain.Claim{
			ID: "c-bket-part", ObsID: obs.ID, Predicate: "part_of",
			ArgMentionIDs: []string{"ev:booking-et", f.record.InstanceID}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 13,
		}
		// Intentionally omit claim-level Effective interval; timing comes strictly from ProcessEventTime.
		records = append(records,
			domain.BitemporalRecord{RecordID: obs.ID, RecordKind: "observation", KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bket-type", RecordKind: "claim", KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bket-part", RecordKind: "claim", KnownAt: f.tCorrected},
		)

		viewEff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)
		in := domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest:      f.manifest,
				Ontology:      f.onto,
				Ledger:        ledger,
				LedgerRecords: records,
				PartOf:        process055Memberships(t, f.record.InstanceID, f.record.TriggerEventID, "ev:booking-et"),
				Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tCorrected},
				Coverage: domain.CoverageProof{
					WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
					SourceWatermarks: map[string]uint64{"/sales/mall": 15}, RequiredWatermarks: map[string]uint64{"/sales/mall": 15},
				},
				Instances: []domain.ProcessInstance{{ID: f.record.InstanceID, States: map[string]string{"state": "init"}}},
				Events: []domain.ProcessEvent{
					{ID: f.record.TriggerEventID, Kind: "viewing"},
					{ID: "ev:booking-et", Kind: "booking"},
				},
				EventTimes: []domain.ProcessEventTime{
					{EventID: f.record.TriggerEventID, Effective: viewEff, KnownAt: f.tReported},
					{EventID: "ev:booking-et", Effective: bookEff, KnownAt: f.tCorrected},
				},
				Transitions: append(append([]domain.ProcessTransitionSpec(nil), f.transitions...),
					domain.ProcessTransitionSpec{ID: "book", Dimension: "state", FromState: "init", ToState: "booked", EventKind: "booking"}),
				PerspectiveID: "leasing",
			},
			SpawnRecord: &f.record,
		}

		atT, err := domain.ReplayProcessReadOnly(in)
		if err != nil {
			t.Fatalf("replay at T: %v", err)
		}
		if atT.SpawnBasisStatus != domain.SpawnBasisNeedsVerification || len(atT.Projections) != 0 {
			t.Fatalf("at T expected NEEDS_VERIFICATION + 0 projections, got status=%s proj=%+v",
				atT.SpawnBasisStatus, atT.Projections)
		}

		inAtBooking := in
		inAtBooking.Cut.EffectiveAt = tBooking
		atBooking, err := domain.ReplayProcessReadOnly(inAtBooking)
		if err != nil {
			t.Fatalf("replay at T+1h: %v", err)
		}
		if atBooking.SpawnBasisStatus != domain.SpawnBasisSupportedByOtherBasis || len(atBooking.Projections) != 1 || atBooking.Projections[0].NextStateID != "booked" {
			t.Fatalf("at T+1h expected SUPPORTED_BY_OTHER_BASIS + booked projection, got status=%s proj=%+v",
				atBooking.SpawnBasisStatus, atBooking.Projections)
		}
	})

	// QC-013: invalidated trigger at the same effective instant as a supported, independently owned booking
	// on P1 must NOT cause BITEMPORAL_ORDER_AMBIGUOUS; two surviving events at the same instant must still error.
	t.Run("qc013_invalidated_trigger_does_not_block_independent_booking_order", func(t *testing.T) {
		t.Parallel()
		f := newSpawnReconcileFixture(t)
		ledger, records, _ := f.buildBaseLedger(t)
		f.applyCorrection301To302(&ledger, &records)
		eff, _ := domain.NewDurationInterval(f.tEffective, f.tEffective)

		obs := ledger.Observations["obs-view-1"]
		obs.ID = "obs-booking-same-ts"
		obs.SourceID = "src-booking-same-ts"
		obs.Seq = 11
		ledger.Observations[obs.ID] = obs
		for _, id := range []string{"ev:booking-same-ts", "booking"} {
			ledger.Mentions[id] = domain.ScopedMention{ID: id, ObsID: obs.ID, SurfaceText: id, Seq: 11}
		}
		ledger.Claims["c-bkst-type"] = domain.Claim{
			ID: "c-bkst-type", ObsID: obs.ID, Predicate: "instance_of",
			ArgMentionIDs: []string{"ev:booking-same-ts", "booking"}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 12,
		}
		ledger.Claims["c-bkst-part"] = domain.Claim{
			ID: "c-bkst-part", ObsID: obs.ID, Predicate: "part_of",
			ArgMentionIDs: []string{"ev:booking-same-ts", f.record.InstanceID}, Polarity: domain.PolarityPositive, Author: obs.Author, Seq: 13,
		}
		records = append(records,
			domain.BitemporalRecord{RecordID: obs.ID, RecordKind: "observation", KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bkst-type", RecordKind: "claim", KnownAt: f.tCorrected},
			domain.BitemporalRecord{RecordID: "c-bkst-part", RecordKind: "claim", KnownAt: f.tCorrected},
		)

		in := domain.ProcessReadOnlyReplayInput{
			ProcessReplayInput: domain.ProcessReplayInput{
				Manifest:      f.manifest,
				Ontology:      f.onto,
				Ledger:        ledger,
				LedgerRecords: records,
				PartOf:        process055Memberships(t, f.record.InstanceID, f.record.TriggerEventID, "ev:booking-same-ts"),
				Cut:           domain.BitemporalCut{EffectiveAt: f.tEffective, KnownAt: f.tCorrected},
				Coverage: domain.CoverageProof{
					WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
					SourceWatermarks: map[string]uint64{"/sales/mall": 15}, RequiredWatermarks: map[string]uint64{"/sales/mall": 15},
				},
				Instances: []domain.ProcessInstance{{ID: f.record.InstanceID, States: map[string]string{"state": "init"}}},
				Events: []domain.ProcessEvent{
					{ID: f.record.TriggerEventID, Kind: "viewing"},
					{ID: "ev:booking-same-ts", Kind: "booking"},
				},
				EventTimes: []domain.ProcessEventTime{
					{EventID: f.record.TriggerEventID, Effective: eff, KnownAt: f.tReported},
					{EventID: "ev:booking-same-ts", Effective: eff, KnownAt: f.tCorrected},
				},
				Transitions: append(append([]domain.ProcessTransitionSpec(nil), f.transitions...),
					domain.ProcessTransitionSpec{ID: "book", Dimension: "state", FromState: "init", ToState: "booked", EventKind: "booking"}),
				PerspectiveID: "leasing",
			},
			SpawnRecord: &f.record,
		}

		got, err := domain.ReplayProcessReadOnly(in)
		if err != nil {
			t.Fatalf("ReplayProcessReadOnly(same business time): %v", err)
		}
		if got.SpawnBasisStatus != domain.SpawnBasisSupportedByOtherBasis ||
			len(got.Projections) != 1 ||
			got.Projections[0].EventID != "ev:booking-same-ts" ||
			got.Projections[0].NextStateID != "booked" {
			t.Fatalf("expected SUPPORTED_BY_OTHER_BASIS + single booking->booked projection, got status=%s proj=%+v",
				got.SpawnBasisStatus, got.Projections)
		}

		// Two surviving events at the same effective instant must still fail with ErrBitemporalOrderAmbiguous.
		inAmbiguous := in
		inAmbiguous.PartOf = process055Memberships(t, f.record.InstanceID, f.record.TriggerEventID, "ev:booking-same-ts", "ev:booking-dup-ts")
		inAmbiguous.Events = append(append([]domain.ProcessEvent(nil), in.Events...), domain.ProcessEvent{ID: "ev:booking-dup-ts", Kind: "booking"})
		inAmbiguous.EventTimes = append(append([]domain.ProcessEventTime(nil), in.EventTimes...), domain.ProcessEventTime{EventID: "ev:booking-dup-ts", Effective: eff, KnownAt: f.tCorrected})
		if _, err := domain.ReplayProcessReadOnly(inAmbiguous); !errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
			t.Fatalf("two surviving events at same instant err = %v, want ErrBitemporalOrderAmbiguous", err)
		}
	})
}
