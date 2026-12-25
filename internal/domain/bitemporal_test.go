package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	appointment056 = "event:appointment/301"
	viewing056     = "event:带看/301"
	lease056       = "lease:301"
	dimension056   = "leasing"
	pending056     = "pending_viewing"
	viewed056      = "viewed"
	roomClaim056   = "claim:room-301"
	roomRoot056    = "obs:room-301"
	vault056       = "/vault"
)

func date056(day, hour, minute int) time.Time {
	return time.Date(2026, time.December, day, hour, minute, 0, 0, time.UTC)
}

func duration056(t *testing.T, lo, hi time.Time) domain.EffectiveInterval {
	t.Helper()
	i, err := domain.NewDurationInterval(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func uncertain056(t *testing.T, lo, hi time.Time) domain.EffectiveInterval {
	t.Helper()
	i, err := domain.NewUncertainInterval(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func ontology056() domain.EffectiveOntology {
	onto := process055Ontology()
	for _, name := range []string{"effective_at", "employed", "followup_window", "followup_seen", "room"} {
		onto.Terms[name] = domain.TermDef{Name: name, Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive, Version: 1,
			Roles: []domain.RoleDef{{Name: "subject", EntityKind: "string"}, {Name: "value", EntityKind: "string"}}}
	}
	return onto
}

func coverage056() domain.CoverageProof {
	return domain.CoverageProof{
		WindowClosed: true, PermissionsComplete: true, NotTruncated: true,
		RequiredWatermarks: map[string]uint64{"crm": 72, "mail": 18},
		SourceWatermarks:   map[string]uint64{"crm": 72, "mail": 23},
	}
}

// The existing evaluator accepts a saved sequence cut. The timestamps here
// describe the fixture independently of the record delivery order.
type recorded056 struct {
	knownAt   time.Time
	effective domain.EffectiveInterval
	event     domain.ProcessEvent
}

type viewingFixture056 struct {
	manifest domain.SemanticManifest
	onto     domain.EffectiveOntology
	partOf   domain.PartOfView
	records  [3]recorded056
}

func newViewing056(t *testing.T) viewingFixture056 {
	t.Helper()
	when, booked := date056(24, 14, 35), date056(24, 13, 0)
	guard := process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, "301").`)
	return viewingFixture056{
		manifest: process055Manifest(t, guard), onto: ontology056(),
		partOf: process055Memberships(t, lease056, appointment056, viewing056),
		records: [3]recorded056{
			{booked, duration056(t, booked, booked), domain.ProcessEvent{ID: appointment056, Kind: "appointment"}},
			{date056(24, 14, 40), duration056(t, when, when), domain.ProcessEvent{ID: viewing056, Kind: "viewing"}},
			{date056(25, 9, 10), duration056(t, when, when), domain.ProcessEvent{}},
		},
	}
}

func claim056(t *testing.T, onto domain.EffectiveOntology, ledger domain.SpaceLedger, id, space, source, predicate string, args []string, polarity domain.Polarity, seq uint64) domain.SpaceLedger {
	t.Helper()
	obsID := "obs:" + id
	updated, err := domain.AppendObservation(ledger, domain.Observation{
		ID: obsID, SpacePath: space, SourceID: source, SourceKind: domain.SourceDirectRecord,
		Excerpt: "记录：" + id, Seq: seq, Author: ev012Principal(),
	})
	return ev012Claim(t, ev012Step(t, updated, err), onto, "claim:"+id, obsID, predicate, args, polarity, seq)
}

func retract056(t *testing.T, ledger domain.SpaceLedger, target, reason string, seq uint64) domain.SpaceLedger {
	t.Helper()
	updated, err := domain.AppendTombstone(ledger, domain.Tombstone{
		ID: "withdraw:" + target, TargetKind: domain.TargetClaim, TargetID: target,
		Reason: reason, Seq: seq, Author: ev012Principal(),
	})
	return ev012Step(t, updated, err)
}

func (f viewingFixture056) ingest(t *testing.T, order []int, canReadViewing bool) (domain.SpaceLedger, []domain.ProcessEvent) {
	t.Helper()
	ledger := domain.NewSpaceLedger()
	var deliveries []domain.ProcessEvent
	for _, index := range order {
		// Saved source cuts stay fixed. The correction can arrive before its target.
		seq := uint64(index + 1)
		if event := f.records[index].event; event.ID != "" {
			deliveries = append(deliveries, event)
		}
		switch index {
		case 0:
			ledger = claim056(t, f.onto, ledger, "appointment", "/general", "crm", "room", []string{appointment056, "301"}, domain.PolarityPositive, seq)
		case 1:
			if canReadViewing {
				ledger = claim056(t, f.onto, ledger, "room-301", vault056, "crm", "room", []string{viewing056, "301"}, domain.PolarityPositive, seq)
			}
		case 2:
			ledger = retract056(t, ledger, roomClaim056, "The room number should be 302", seq)
			if canReadViewing {
				ledger = claim056(t, f.onto, ledger, "room-302-correction", vault056, "crm", "room", []string{viewing056, "302"}, domain.PolarityPositive, seq)
			}
		}
	}
	return ledger, deliveries
}

func (f viewingFixture056) input(facts domain.EvalSnapshot, events []domain.ProcessEvent, proof domain.CoverageProof) domain.ProcessEvalInput {
	return domain.ProcessEvalInput{
		Manifest: f.manifest, Facts: facts, PartOf: f.partOf, Coverage: proof.ToInputCoverage(),
		Instances: []domain.ProcessInstance{{ID: lease056, States: map[string]string{dimension056: "inquiry"}}},
		Events:    events,
		Transitions: []domain.ProcessTransitionSpec{
			{ID: "appoint-301", Dimension: dimension056, FromState: "inquiry", ToState: pending056, EventKind: "appointment"},
			{ID: "view-301", Dimension: dimension056, FromState: pending056, ToState: viewed056, EventKind: "viewing", GuardRuleID: "rule:verified_room"},
		},
	}
}

func (f viewingFixture056) eventTimes() []domain.ProcessEventTime {
	out := make([]domain.ProcessEventTime, 0, len(f.records))
	for _, record := range f.records {
		if record.event.ID == "" {
			continue
		}
		out = append(out, domain.ProcessEventTime{EventID: record.event.ID, Effective: record.effective, KnownAt: record.knownAt})
	}
	return out
}

func (f viewingFixture056) ledgerRecords() []domain.BitemporalRecord {
	return []domain.BitemporalRecord{
		{RecordID: "obs:appointment", KnownAt: f.records[0].knownAt},
		{RecordID: "claim:appointment", KnownAt: f.records[0].knownAt},
		{RecordID: "obs:room-301", KnownAt: f.records[1].knownAt},
		{RecordID: "claim:room-301", KnownAt: f.records[1].knownAt},
		{RecordID: "withdraw:claim:room-301", KnownAt: f.records[2].knownAt},
		{RecordID: "obs:room-302-correction", KnownAt: f.records[2].knownAt},
		{RecordID: "claim:room-302-correction", KnownAt: f.records[2].knownAt},
	}
}

func (f viewingFixture056) replayInput(ledger domain.SpaceLedger, events []domain.ProcessEvent) domain.ProcessReplayInput {
	return domain.ProcessReplayInput{
		Manifest: f.manifest, Ontology: f.onto, Ledger: ledger,
		LedgerRecords: f.ledgerRecords(),
		PartOf:        f.partOf, Coverage: coverage056(),
		Instances: []domain.ProcessInstance{{ID: lease056, States: map[string]string{dimension056: "inquiry"}}},
		Events:    events, EventTimes: f.eventTimes(),
		Transitions: []domain.ProcessTransitionSpec{
			{ID: "appoint-301", Dimension: dimension056, FromState: "inquiry", ToState: pending056, EventKind: "appointment"},
			{ID: "view-301", Dimension: dimension056, FromState: pending056, ToState: viewed056, EventKind: "viewing", GuardRuleID: "rule:verified_room"},
		},
	}
}

func snapshot056(f viewingFixture056, ledger domain.SpaceLedger, knownAt time.Time) *domain.VerifiedSnapshot {
	dirs := make(map[string]uint64)
	note := func(space string, seq uint64) {
		if strings.TrimSpace(space) == "" {
			return
		}
		if seq > dirs[space] {
			dirs[space] = seq
		}
	}
	for _, obs := range ledger.Observations {
		note(obs.SpacePath, obs.Seq)
	}
	for _, claim := range ledger.Claims {
		if obs, ok := ledger.Observations[claim.ObsID]; ok {
			note(obs.SpacePath, claim.Seq)
		}
	}
	for _, mention := range ledger.Mentions {
		if obs, ok := ledger.Observations[mention.ObsID]; ok {
			note(obs.SpacePath, mention.Seq)
		}
	}
	for _, link := range ledger.MentionLinks {
		if obs, ok := ledger.Observations[link.ObsID]; ok {
			note(obs.SpacePath, link.Seq)
		}
	}
	for _, tombstone := range ledger.Tombstones {
		switch tombstone.TargetKind {
		case domain.TargetObservation:
			if obs, ok := ledger.Observations[tombstone.TargetID]; ok {
				note(obs.SpacePath, tombstone.Seq)
			}
		case domain.TargetClaim:
			if claim, ok := ledger.Claims[tombstone.TargetID]; ok {
				if obs, ok := ledger.Observations[claim.ObsID]; ok {
					note(obs.SpacePath, tombstone.Seq)
				}
			}
		}
	}
	versionVector := make(map[string]uint64, len(dirs))
	timeMapping := make(map[string]domain.SnapshotSequence, len(dirs))
	for dir, seq := range dirs {
		versionVector[dir] = seq
		timeMapping[dir] = domain.NewSnapshotSequence(seq)
	}
	return &domain.VerifiedSnapshot{
		SnapshotID: "snapshot:056", ProcessDefID: f.manifest.ProcessDefID,
		ManifestVersion: f.manifest.Version, SemanticDigest: f.manifest.SemanticDigest,
		KnownAt: knownAt, VersionVector: versionVector, TimeMapping: timeMapping,
		Coverage: coverage056(),
	}
}

func evaluate056(t *testing.T, onto domain.EffectiveOntology, ledger domain.SpaceLedger, seq uint64) domain.EvalSnapshot {
	t.Helper()
	facts, err := domain.EvaluateSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: seq})
	if err != nil {
		t.Fatalf("evaluate ledger at sequence %d: %v", seq, err)
	}
	return facts
}

func process056(t *testing.T, input domain.ProcessEvalInput) domain.ProcessEvalResult {
	t.Helper()
	got, err := domain.EvaluateProcess(input)
	if err != nil {
		t.Fatalf("evaluate frozen process: %v", err)
	}
	return got
}

func wantViewing056(t *testing.T, f viewingFixture056, process domain.ProcessEvalResult, wantViewed bool) {
	t.Helper()
	var rules []string
	for _, p := range process.Projections {
		if err := p.Validate(); err != nil {
			t.Fatalf("invalid production projection: %v", err)
		}
		if p.InstanceID != lease056 || p.ProcessDefVersion != f.manifest.Version || p.Dimension != dimension056 {
			t.Fatalf("projection escaped lease or frozen manifest: %+v", p)
		}
		switch p.RuleID {
		case "appoint-301":
			if p.EventID != appointment056 || p.NextStateID != pending056 || p.PrevStateID != "inquiry" {
				t.Fatalf("unexpected appointment transition: %+v", p)
			}
		case "view-301":
			if p.EventID != viewing056 || p.NextStateID != viewed056 || p.PrevStateID != pending056 {
				t.Fatalf("unexpected viewing transition: %+v", p)
			}
		}
		rules = append(rules, p.RuleID)
	}
	slices.Sort(rules)
	wantRules := []string{"appoint-301"}
	if wantViewed {
		wantRules = append(wantRules, "view-301")
	}
	if !slices.Equal(rules, wantRules) || process.Conflict {
		t.Fatalf("rules = %v, conflict = %t; want exactly %v without conflict", rules, process.Conflict, wantRules)
	}
}

func TestBitemporal_single_business_time_three_knowledge_answers(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1, 2}, true)
	effectiveAt := date056(24, 14, 35)
	for _, tc := range []struct {
		name       string
		knownAt    time.Time
		seq        uint64
		wantStatus domain.EpistemicStatus
		wantViewed bool
	}{
		{"not_yet_recorded", date056(24, 14, 35), 1, domain.StatusUnknown, false},
		{"viewing_known", date056(24, 14, 40), 2, domain.StatusSupported, true},
		{"next_day_correction", date056(25, 9, 10), 3, domain.StatusWithdrawn, false},
		{"yesterday_still_explains_viewed", date056(24, 14, 40), 2, domain.StatusSupported, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !f.records[1].effective.Contains(effectiveAt) || f.records[tc.seq-1].knownAt.After(tc.knownAt) ||
				(tc.seq < uint64(len(f.records)) && !f.records[tc.seq].knownAt.After(tc.knownAt)) {
				t.Fatalf("fixture cut %d does not represent effective_at=%v known_at=%v", tc.seq, effectiveAt, tc.knownAt)
			}
			facts := evaluate056(t, f.onto, ledger, tc.seq)
			fact := process055RequireStatus(t, facts, tc.wantStatus, "room", viewing056, "301")
			correctedStatus := domain.StatusUnknown
			if tc.wantStatus == domain.StatusWithdrawn {
				correctedStatus = domain.StatusSupported
			}
			process055RequireStatus(t, facts, correctedStatus, "room", viewing056, "302")
			var wantRoots []string
			if tc.wantViewed {
				wantRoots = []string{roomRoot056}
			}
			if !slices.Equal(fact.SupportingRootObsIDs, wantRoots) || len(fact.RefutingRootObsIDs) != 0 {
				t.Fatalf("knowledge cut lost its historical basis or manufactured a refutation: %+v", fact)
			}
			process := process056(t, f.input(facts, events, coverage056()))
			wantViewing056(t, f, process, tc.wantViewed)
			if tc.wantViewed {
				for _, p := range process.Projections {
					if p.RuleID == "view-301" {
						decoded, raw := roundTripJSON(t, p)
						if decoded.DedupKey() != p.DedupKey() || decoded.InputCoverage != p.InputCoverage ||
							!strings.Contains(raw, `"event_id":"event:带看/301"`) || !strings.Contains(raw, `"next_state_id":"viewed"`) {
							t.Fatalf("production transition changed across JSON: %s", raw)
						}
					}
				}
			}
		})
	}
	t.Run("same_known_at_before_viewing_business_time", func(t *testing.T) {
		before := effectiveAt.Add(-time.Nanosecond)
		if !f.records[0].effective.End.Before(before) || f.records[1].effective.Contains(before) {
			t.Fatal("fixture must keep the appointment and exclude the viewing at the earlier business cut")
		}
		facts := evaluate056(t, f.onto, ledger, 2)
		process055RequireStatus(t, facts, domain.StatusSupported, "room", viewing056, "301")
		got := process056(t, f.input(facts, events, coverage056()))
		wantViewing056(t, f, got, true)
		// Replay at (before, records[1].knownAt) must exclude the viewing.
		replay := f.replayInput(ledger, events)
		replay.EvalOptions = domain.EvalOptions{AsOfSeq: 2}
		replay.Cut = domain.BitemporalCut{EffectiveAt: before, KnownAt: f.records[1].knownAt}
		replay.Snapshot = snapshot056(f, ledger, replay.Cut.KnownAt)
		replayed, err := domain.ReplayProcess(replay)
		if err != nil {
			t.Fatalf("replay at effective=%v known=%v: %v", before, f.records[1].knownAt, err)
		}
		got = replayed
		wantViewing056(t, f, got, false)
	})
}

func TestBitemporal_non_overlapping_effective_intervals_no_false_contest(t *testing.T) {
	t.Parallel()
	year2020 := time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC)
	year2024 := year2020.AddDate(4, 0, 0)
	employed := duration056(t, year2020, year2020.AddDate(1, 0, 0).Add(-time.Nanosecond))
	resigned := duration056(t, year2024, year2024.AddDate(1, 0, 0).Add(-time.Nanosecond))
	if employed.Overlaps(resigned) {
		t.Fatal("employment history fixture must not overlap")
	}
	onto := ontology056()
	args := []string{"person:lin", "company:acme"}
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "employment-2020", "/general", "hr", "employed", args, domain.PolarityPositive, 1)
	ledger = claim056(t, onto, ledger, "resignation-2024", "/general", "hr", "employed", args, domain.PolarityNegative, 2)
	grouped := evaluate056(t, onto, ledger, 2)
	control := process055RequireStatus(t, grouped, domain.StatusContested, "employed", args...)
	if !slices.Equal(control.SupportingRootObsIDs, []string{"obs:employment-2020"}) ||
		!slices.Equal(control.RefutingRootObsIDs, []string{"obs:resignation-2024"}) {
		t.Fatalf("unfiltered control must exercise opposing independent roots for the same proposition: %+v", control)
	}
	for _, tc := range []struct {
		asOf time.Time
		want domain.EpistemicStatus
	}{{year2020.AddDate(0, 6, 0), domain.StatusSupported}, {year2024.AddDate(0, 6, 0), domain.StatusRefuted}} {
		t.Run(tc.asOf.Format("2006"), func(t *testing.T) {
			if employed.Contains(tc.asOf) == resigned.Contains(tc.asOf) {
				t.Fatal("cut must intersect exactly one interval")
			}
			// Replay needs both claims at the same known_at, with their distinct effective intervals.
			records := []domain.BitemporalRecord{
				{RecordID: "claim:employment-2020", Effective: &employed},
				{RecordID: "claim:resignation-2024", Effective: &resigned},
			}
			replayed, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: 2},
				domain.BitemporalCut{EffectiveAt: tc.asOf}, records)
			if err != nil {
				t.Fatalf("bitemporal replay at %v: %v", tc.asOf, err)
			}
			grouped = replayed
			process055RequireStatus(t, grouped, tc.want, "employed", args...)
		})
	}
}

func TestBitemporal_window_includes_state_effective_before_window(t *testing.T) {
	t.Parallel()
	year2020 := time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC)
	onto := ontology056()
	args := []string{"person:lin", "company:acme"}
	employed := duration056(t, year2020, year2020.AddDate(1, 0, 0).Add(-time.Nanosecond))
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "employment-window", "/general", "hr", "employed", args, domain.PolarityPositive, 1)
	records := []domain.BitemporalRecord{{RecordID: "claim:employment-window", Effective: &employed}}
	inside, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: 1},
		domain.BitemporalCut{EffectiveFrom: year2020.AddDate(0, 6, 0), EffectiveTo: year2020.AddDate(0, 6, 1)}, records)
	if err != nil {
		t.Fatalf("window replay: %v", err)
	}
	process055RequireStatus(t, inside, domain.StatusSupported, "employed", args...)
	outside, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: 1},
		domain.BitemporalCut{EffectiveFrom: year2020.AddDate(2, 0, 0), EffectiveTo: year2020.AddDate(2, 0, 1)}, records)
	if err != nil {
		t.Fatalf("window replay outside: %v", err)
	}
	process055RequireStatus(t, outside, domain.StatusUnknown, "employed", args...)
}

func TestBitemporal_coverage_proof_72h_no_followup(t *testing.T) {
	t.Parallel()
	const eventID = "event:72h-followup"
	opened := date056(24, 14, 35)
	deadline := opened.Add(72 * time.Hour)
	guard := process055RuleDef("no_agreed_followup", `no_agreed_followup(E) :- confirmed_followup_window(E), !confirmed_followup_seen(E, "crm"), !confirmed_followup_seen(E, "mail").`)
	manifest, onto := process055Manifest(t, guard), ontology056()
	partOf := process055Memberships(t, lease056, eventID)
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "window", "/general", "crm", "followup_window", []string{eventID, "true"}, domain.PolarityPositive, 1)
	ledger = claim056(t, onto, ledger, "phone-outside-agreement", "/general", "phone", "followup_seen", []string{eventID, "phone"}, domain.PolarityPositive, 2)
	ledger = claim056(t, onto, ledger, "mail-inside-agreement", "/general", "mail", "followup_seen", []string{eventID, "mail"}, domain.PolarityPositive, 3)
	for _, tc := range []struct {
		name      string
		cut       time.Time
		configure func(*domain.CoverageProof)
		seq       uint64
		coverage  domain.InputCoverage
		truth     domain.GuardTruth
	}{
		{"window_open", deadline.Add(-time.Nanosecond), nil, 2, domain.InputCoverage{Outcome: domain.CoverageOutcomePendingObservation, Reason: domain.CoverageReasonWindowOpen}, domain.GuardUnknown},
		{"crm_lagging", deadline, func(p *domain.CoverageProof) { p.SourceWatermarks["crm"] = 71 }, 2, domain.IncompleteInputCoverage(domain.CoverageReasonWatermarksBehind), domain.GuardUnknown},
		{"missing_agreed_source", deadline, func(p *domain.CoverageProof) { delete(p.SourceWatermarks, "crm") }, 2, domain.IncompleteInputCoverage(domain.CoverageReasonWatermarksMissing), domain.GuardUnknown},
		{"truncated", deadline, func(p *domain.CoverageProof) { p.NotTruncated = false }, 2, domain.IncompleteInputCoverage(domain.CoverageReasonTruncated), domain.GuardUnknown},
		{"incomplete_permissions", deadline, func(p *domain.CoverageProof) { p.PermissionsComplete = false }, 2, domain.IncompleteInputCoverage(domain.CoverageReasonPermissionsIncomplete), domain.GuardUnknown},
		{"complete_scoped_absence", deadline, nil, 2, domain.CompleteInputCoverage(), domain.GuardTrue},
		{"complete_mail_followup_defeats_absence", deadline, nil, 3, domain.CompleteInputCoverage(), domain.GuardFalse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proof := coverage056()
			proof.WindowClosed = !tc.cut.Before(deadline)
			if tc.configure != nil {
				tc.configure(&proof)
			}
			decoded, _ := roundTripJSON(t, proof)
			if got := decoded.ToInputCoverage(); got != tc.coverage {
				t.Fatalf("wire coverage = %+v; want %+v", got, tc.coverage)
			}
			facts := evaluate056(t, onto, ledger, tc.seq)
			process055RequireStatus(t, facts, domain.StatusSupported, "followup_seen", eventID, "phone")
			result := process056(t, domain.ProcessEvalInput{
				Manifest: manifest, PartOf: partOf, Facts: facts, Coverage: decoded.ToInputCoverage(),
				Instances:   []domain.ProcessInstance{{ID: lease056, States: map[string]string{dimension056: "awaiting_followup"}}},
				Events:      []domain.ProcessEvent{{ID: eventID, Kind: "check_followup"}},
				Transitions: []domain.ProcessTransitionSpec{{ID: "absence", Dimension: dimension056, FromState: "awaiting_followup", ToState: "no_followup_in_crm_or_mail", EventKind: "check_followup", GuardRuleID: guard.ID}},
			})
			if truth := result.GuardTruth["absence"]; truth != tc.truth {
				t.Fatalf("absence guard = %s; want %s", truth, tc.truth)
			}
			if tc.truth != domain.GuardTrue {
				if len(result.Projections) != 0 {
					t.Fatalf("unwarranted absence: %+v", result.Projections)
				}
				return
			}
			if len(result.Projections) != 1 || result.Projections[0].NextStateID != "no_followup_in_crm_or_mail" || result.Projections[0].InputCoverage != tc.coverage {
				t.Fatalf("want one source-scoped absence projection: %+v", result.Projections)
			}
			for _, source := range []string{"crm", "mail"} {
				process055RequireStatus(t, facts, domain.StatusUnknown, "followup_seen", eventID, source)
			}
		})
	}
}

func TestBitemporal_unorderable_events_reject_arrival_order_fallback(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	first := uncertain056(t, date056(24, 14, 20), date056(24, 14, 32))
	second := uncertain056(t, date056(24, 14, 30), date056(24, 14, 35))
	f.records[0].effective, f.records[1].effective = first, second
	f.records[0].knownAt = date056(24, 14, 33)
	for _, tc := range []struct {
		name          string
		order         []int
		controlViewed bool
	}{{"appointment_first", []int{0, 1}, true}, {"viewing_first", []int{1, 0}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, deliveries := f.ingest(t, tc.order, true)
			facts := evaluate056(t, f.onto, ledger, 2)
			process055RequireStatus(t, facts, domain.StatusSupported, "room", viewing056, "301")
			got, err := domain.EvaluateProcess(f.input(facts, deliveries, coverage056()))
			if err != nil {
				t.Fatalf("legacy process fixture failed: %v", err)
			}
			wantViewing056(t, f, got, tc.controlViewed)
			a, b := f.records[tc.order[0]].effective, f.records[tc.order[1]].effective
			if !a.Overlaps(b) {
				t.Fatal("fixture must overlap without a known event order")
			}
			if _, orderable := domain.CompareEffectiveIntervals(a, b); orderable {
				t.Fatalf("uncertain events unexpectedly orderable after %s", tc.name)
			}
			// The comparison rejects the tie. The replay entrypoint must propagate it.
			replay := f.replayInput(ledger, deliveries)
			replay.EvalOptions = domain.EvalOptions{AsOfSeq: 2}
			replay.Cut = domain.BitemporalCut{EffectiveAt: date056(24, 14, 40), KnownAt: date056(24, 14, 40)}
			replay.Snapshot = snapshot056(f, ledger, replay.Cut.KnownAt)
			got, err = domain.ReplayProcess(replay)
			if err == nil || len(got.Projections) != 0 {
				t.Fatalf("ambiguous business order must reject replay, got %+v, %v", got, err)
			}
		})
	}
}

func TestBitemporal_unlocatable_cross_space_snapshot_returns_explicit_error(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	base := domain.VerifiedSnapshot{
		SnapshotID: "snapshot:leasing", ProcessDefID: f.manifest.ProcessDefID, ManifestVersion: f.manifest.Version,
		SemanticDigest: f.manifest.SemanticDigest, KnownAt: date056(24, 14, 40), CatalogEpoch: 1,
		VersionVector: map[string]uint64{"/general": 2, vault056: 3},
		TimeMapping:   map[string]domain.SnapshotSequence{"/general": domain.NewSnapshotSequence(1), vault056: domain.NewSnapshotSequence(0)},
		Coverage:      coverage056(),
	}
	for _, tc := range []struct {
		name     string
		vaultCut string
		change   func(*domain.VerifiedSnapshot)
		wantErr  bool
	}{
		{"zero_is_a_located_cut", "0", nil, false},
		{"missing_directory_cut", "", func(s *domain.VerifiedSnapshot) { delete(s.TimeMapping, vault056) }, true},
		{"explicitly_unresolved_cut", "null", func(s *domain.VerifiedSnapshot) { s.TimeMapping[vault056] = domain.SnapshotSequence{} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := base.Clone()
			if tc.change != nil {
				tc.change(&snapshot)
			}
			decoded, raw := roundTripJSON(t, snapshot)
			if !decoded.KnownAt.Equal(base.KnownAt) || decoded.ManifestVersion != f.manifest.Version ||
				decoded.SemanticDigest != f.manifest.SemanticDigest || decoded.VersionVector[vault056] != 3 || !decoded.Coverage.Complete() {
				t.Fatalf("snapshot wire lost its cut, manifest, vector or coverage: %s", raw)
			}
			var wire struct {
				TimeMapping map[string]json.RawMessage `json:"time_mapping"`
			}
			if err := json.Unmarshal([]byte(raw), &wire); err != nil {
				t.Fatal(err)
			}
			if cut := string(wire.TimeMapping[vault056]); cut != tc.vaultCut {
				t.Fatalf("vault cut = %q, want %q: %s", cut, tc.vaultCut, raw)
			}
			err := decoded.Validate()
			if tc.wantErr {
				if !errors.Is(err, domain.ErrSnapshotUnlocatable) || !strings.Contains(err.Error(), "SNAPSHOT_UNLOCATABLE") {
					t.Fatalf("unlocated cross-space cut returned %v, want SNAPSHOT_UNLOCATABLE", err)
				}
			} else if err != nil {
				t.Fatalf("resolved sequence zero is valid: %v", err)
			}
		})
	}
}

func TestBitemporal_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"all_six_arrival_orders_converge", bitemporal056Permutations},
		{"permission_downgrade_is_not_withdrawal", bitemporal056Permissions},
		{"effective_time_candidates_recomputed_at_known_at", bitemporal056Candidates},
	} {
		t.Run(tc.name, tc.run)
	}
}

func replayWire056(t *testing.T, facts domain.EvalSnapshot, result domain.ProcessEvalResult) []byte {
	t.Helper()
	// Compare the observable causal facts as well as the actual projections.
	out, err := json.Marshal(struct {
		Facts       []domain.GroundedFact
		Projections []domain.TransitionProjection
	}{facts.OrderedFacts, result.Projections})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func bitemporal056Permutations(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	permutes := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	t.Run("after_withdrawal", func(t *testing.T) {
		var want []byte
		for _, order := range permutes {
			ledger, events := f.ingest(t, order, true)
			facts := evaluate056(t, f.onto, ledger, 3)
			fact := process055RequireStatus(t, facts, domain.StatusWithdrawn, "room", viewing056, "301")
			if len(fact.RefutingRootObsIDs) != 0 {
				t.Fatalf("arrival %v manufactured a negative root: %+v", order, fact)
			}
			// Duplicate delivery must not add a second transition.
			got := process056(t, f.input(facts, append(events, events...), coverage056()))
			wantViewing056(t, f, got, false)
			wire := replayWire056(t, facts, got)
			if want == nil {
				want = wire
			}
			if !bytes.Equal(wire, want) {
				t.Fatalf("arrival %v diverged at %v: got %s; want %s", order, f.records[2].knownAt, wire, want)
			}
		}
	})
	t.Run("historical_viewing_before_withdrawal", func(t *testing.T) {
		var results [][]byte
		for _, order := range permutes {
			ledger, events := f.ingest(t, order, true)
			facts := evaluate056(t, f.onto, ledger, 2)
			fact := process055RequireStatus(t, facts, domain.StatusSupported, "room", viewing056, "301")
			if !slices.Equal(fact.SupportingRootObsIDs, []string{roomRoot056}) {
				t.Fatalf("arrival %v changed yesterday's evidence: %+v", order, fact)
			}
			got := process056(t, f.input(facts, events, coverage056()))
			results = append(results, replayWire056(t, facts, got))
		}
		if bytes.Equal(results[0], results[len(results)-1]) {
			t.Fatal("legacy process results must expose arrival-order dependence for this fixture")
		}
		// Repeat the comparison through replay, which must disregard delivery order.
		results = results[:0]
		for _, order := range permutes {
			ledger, events := f.ingest(t, order, true)
			facts := evaluate056(t, f.onto, ledger, 2)
			replay := f.replayInput(ledger, events)
			replay.EvalOptions = domain.EvalOptions{AsOfSeq: 2}
			replay.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
			replay.Snapshot = snapshot056(f, ledger, replay.Cut.KnownAt)
			replayed, err := domain.ReplayProcess(replay)
			if err != nil {
				t.Fatalf("replay arrival %v: %v", order, err)
			}
			results = append(results, replayWire056(t, facts, replayed))
		}
		for i, got := range results {
			if !bytes.Equal(got, results[0]) {
				t.Fatalf("arrival %v diverged at %v: got %s; want %s", permutes[i], f.records[1].knownAt, got, results[0])
			}
		}
	})
}

func bitemporal056Permissions(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	vault := scPublicSpace(vault056)
	vault.VaultFence = true
	vault.UserGrants = map[string]domain.PermissionMask{"user:auditor": domain.PermRead}
	catalog := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/general": scPublicSpace("/general"), vault056: vault,
	})
	for _, tc := range []struct {
		principal string
		allowed   bool
	}{{"user:auditor", true}, {"user:viewer", false}, {"user:auditor", true}} {
		readable, err := domain.CanCallerReadObject(catalog, userPrincipal(tc.principal), "/general", vault056, domain.VisibilityPublic)
		if err != nil || readable != tc.allowed {
			t.Fatalf("vault ACL for %s = %t, %v; want %t", tc.principal, readable, err, tc.allowed)
		}
		ledger, events := f.ingest(t, []int{0, 1, 2}, readable)
		facts := evaluate056(t, f.onto, ledger, 2)
		want := domain.StatusUnknown
		if readable {
			want = domain.StatusSupported
		}
		fact := process055RequireStatus(t, facts, want, "room", viewing056, "301")
		process055RequireStatus(t, facts, domain.StatusSupported, "room", appointment056, "301")
		proof := coverage056()
		proof.PermissionsComplete = readable
		got := process056(t, f.input(facts, events, proof))
		wantViewing056(t, f, got, readable)
		if !readable && (len(fact.SupportingRootObsIDs) != 0 || len(fact.RefutingRootObsIDs) != 0 ||
			got.GuardTruth["view-301"] != domain.GuardUnknown || got.Projections[0].InputCoverage != domain.IncompleteInputCoverage(domain.CoverageReasonPermissionsIncomplete)) {
			t.Fatalf("permission downgrade leaked restricted evidence or manufactured a withdrawal: fact=%+v process=%+v", fact, got)
		}
	}
}

func bitemporal056Candidates(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	late, early := date056(24, 14, 35), date056(24, 14, 30)
	effectiveAt := date056(24, 14, 32)
	if !early.Before(effectiveAt) || !effectiveAt.Before(late) {
		t.Fatal("business cut must sit between the two evidence-backed candidates")
	}
	lateArgs, earlyArgs := []string{viewing056, late.Format(time.RFC3339)}, []string{viewing056, early.Format(time.RFC3339)}
	ledger = claim056(t, f.onto, ledger, "agent-time", vault056, "crm", "effective_at", lateArgs, domain.PolarityPositive, 2)
	ledger = claim056(t, f.onto, ledger, "desk-time", vault056, "mail", "effective_at", earlyArgs, domain.PolarityPositive, 3)
	ledger = retract056(t, ledger, "claim:agent-time", "reconciled to front desk timestamp", 4)
	type candidateCut struct {
		knownAt                 time.Time
		seq                     uint64
		lateStatus, earlyStatus domain.EpistemicStatus
	}
	cuts := []candidateCut{
		{date056(24, 14, 40), 2, domain.StatusSupported, domain.StatusUnknown},
		{date056(24, 14, 45), 3, domain.StatusSupported, domain.StatusSupported},
		{date056(24, 14, 50), 4, domain.StatusWithdrawn, domain.StatusSupported},
	}
	withCandidateTimes := func(replay domain.ProcessReplayInput) domain.ProcessReplayInput {
		replay.LedgerRecords = append(replay.LedgerRecords,
			domain.BitemporalRecord{RecordID: "obs:agent-time", KnownAt: cuts[0].knownAt},
			domain.BitemporalRecord{RecordID: "claim:agent-time", KnownAt: cuts[0].knownAt},
			domain.BitemporalRecord{RecordID: "obs:desk-time", KnownAt: cuts[1].knownAt},
			domain.BitemporalRecord{RecordID: "claim:desk-time", KnownAt: cuts[1].knownAt},
			domain.BitemporalRecord{RecordID: "withdraw:claim:agent-time", KnownAt: cuts[2].knownAt},
		)
		return replay
	}
	var got []domain.ProcessEvalResult
	for _, cut := range cuts {
		facts := evaluate056(t, f.onto, ledger, cut.seq)
		for _, candidate := range []struct {
			args   []string
			status domain.EpistemicStatus
			root   string
		}{{lateArgs, cut.lateStatus, "obs:agent-time"}, {earlyArgs, cut.earlyStatus, "obs:desk-time"}} {
			fact := process055RequireStatus(t, facts, candidate.status, "effective_at", candidate.args...)
			if candidate.status == domain.StatusSupported && !slices.Equal(fact.SupportingRootObsIDs, []string{candidate.root}) {
				t.Fatalf("candidate at known_at=%v lost its source: %+v", cut.knownAt, fact)
			}
		}
		process055RequireStatus(t, facts, domain.StatusSupported, "room", viewing056, "301")
		got = append(got, process056(t, f.input(facts, events, coverage056())))
	}
	wantViewing056(t, f, got[0], true)
	// Use the same effective_at with cuts[0] and cuts[2] through process replay.
	// The middle cut proves that both candidates coexist before a claim is withdrawn.
	for _, idx := range []int{0, 2} {
		cut := cuts[idx]
		replay := withCandidateTimes(f.replayInput(ledger, events))
		replay.EvalOptions = domain.EvalOptions{AsOfSeq: cut.seq}
		replay.Cut = domain.BitemporalCut{EffectiveAt: effectiveAt, KnownAt: cut.knownAt}
		replay.Snapshot = snapshot056(f, ledger, replay.Cut.KnownAt)
		replayed, err := domain.ReplayProcess(replay)
		if err != nil {
			t.Fatalf("replay at known_at=%v: %v", cut.knownAt, err)
		}
		got[idx] = replayed
	}
	wantViewing056(t, f, got[0], false)
	wantViewing056(t, f, got[2], true)
	// Both evidence-backed candidates coexist at the middle cut, forming an
	// uncertain interval that straddles the business cut and must fail closed.
	ambiguous := withCandidateTimes(f.replayInput(ledger, events))
	ambiguous.EvalOptions = domain.EvalOptions{AsOfSeq: cuts[1].seq}
	ambiguous.Cut = domain.BitemporalCut{EffectiveAt: effectiveAt, KnownAt: cuts[1].knownAt}
	ambiguous.Snapshot = snapshot056(f, ledger, ambiguous.Cut.KnownAt)
	ambiguousResult, ambiguousErr := domain.ReplayProcess(ambiguous)
	if !errors.Is(ambiguousErr, domain.ErrBitemporalOrderAmbiguous) || len(ambiguousResult.Projections) != 0 {
		t.Fatalf("multiple straddling candidates must fail closed, got %+v, %v", ambiguousResult, ambiguousErr)
	}
}

func TestSlice056QC001SnapshotCoordinates(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	input := f.replayInput(ledger, events)
	input.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	if _, err := domain.ReplayProcess(input); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
		t.Fatalf("cross-directory replay without a snapshot must be unlocatable, got %v", err)
	}
	snapshot := domain.VerifiedSnapshot{
		SnapshotID: "snapshot:leasing", ProcessDefID: f.manifest.ProcessDefID,
		ManifestVersion: f.manifest.Version, SemanticDigest: f.manifest.SemanticDigest,
		KnownAt:       input.Cut.KnownAt,
		VersionVector: map[string]uint64{"/general": 2, vault056: 3},
		TimeMapping:   map[string]domain.SnapshotSequence{"/general": domain.NewSnapshotSequence(1), vault056: domain.NewSnapshotSequence(0)},
		Coverage:      coverage056(),
	}
	located := input
	located.Snapshot = &snapshot
	got, err := domain.ReplayProcess(located)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, false)

	partial := input
	cloned := snapshot.Clone()
	delete(cloned.VersionVector, vault056)
	delete(cloned.TimeMapping, vault056)
	partial.Snapshot = &cloned
	if _, err := domain.ReplayProcess(partial); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
		t.Fatalf("incomplete snapshot must be unlocatable, got %v", err)
	}
	missingCut := input
	clonedCut := snapshot.Clone()
	delete(clonedCut.TimeMapping, vault056)
	missingCut.Snapshot = &clonedCut
	if _, err := domain.ReplayProcess(missingCut); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
		t.Fatalf("missing directory coordinate must be unlocatable, got %v", err)
	}
}

func TestSlice056QC002WindowSegmentation(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	args := []string{"person:lin", "company:acme"}
	ledger := claim056(t, f.onto, domain.NewSpaceLedger(), "employed", "/general", "hr", "employed", args, domain.PolarityPositive, 1)
	ledger = claim056(t, f.onto, ledger, "resigned", "/general", "hr", "employed", args, domain.PolarityNegative, 2)
	year := func(y int) time.Time { return time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC) }
	work := duration056(t, year(2020), year(2021).Add(-time.Nanosecond))
	quit := duration056(t, year(2024), year(2025).Add(-time.Nanosecond))
	records := []domain.BitemporalRecord{{RecordID: "claim:employed", Effective: &work}, {RecordID: "claim:resigned", Effective: &quit}}
	result, err := domain.EvaluateBitemporalWindow(f.onto, nil, ledger, domain.EvalOptions{AsOfSeq: 2},
		domain.BitemporalCut{EffectiveFrom: year(2020), EffectiveTo: year(2025)}, records)
	if err != nil {
		t.Fatal(err)
	}
	sawSupported, sawRefuted := false, false
	for _, segment := range result.Segments {
		switch domain.QueryFactStatus(segment.Snapshot, "employed", args...).Status {
		case domain.StatusSupported:
			sawSupported = true
		case domain.StatusRefuted:
			sawRefuted = true
		case domain.StatusContested:
			t.Fatalf("disjoint validity periods falsely contested: %+v", segment)
		}
	}
	if !sawSupported || !sawRefuted {
		t.Fatalf("window must retain distinct supported and refuted periods: supported=%v refuted=%v", sawSupported, sawRefuted)
	}
	if fact := domain.QueryFactStatus(result.Snapshot, "employed", args...); fact.Status == domain.StatusContested {
		t.Fatalf("merged disjoint window falsely contested: %+v", fact)
	}

	ledger = claim056(t, f.onto, ledger, "overlap-refute", "/general", "hr", "employed", args, domain.PolarityNegative, 3)
	overlap := duration056(t, time.Date(2020, 12, 31, 0, 0, 0, 0, time.UTC), time.Date(2021, 1, 2, 0, 0, 0, 0, time.UTC))
	records = append(records, domain.BitemporalRecord{RecordID: "claim:overlap-refute", Effective: &overlap})
	overlapped, err := domain.EvaluateBitemporalWindow(f.onto, nil, ledger, domain.EvalOptions{AsOfSeq: 3},
		domain.BitemporalCut{EffectiveFrom: year(2020), EffectiveTo: year(2025)}, records)
	if err != nil {
		t.Fatal(err)
	}
	sawContested, sawSupported := false, false
	for _, segment := range overlapped.Segments {
		status := domain.QueryFactStatus(segment.Snapshot, "employed", args...).Status
		switch status {
		case domain.StatusContested:
			sawContested = true
		case domain.StatusSupported:
			sawSupported = true
		}
	}
	if !sawContested || !sawSupported {
		t.Fatalf("only the overlapping period may be contested: contested=%v supported=%v", sawContested, sawSupported)
	}
}

func TestSlice056QC003ProcessWindow(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	input := f.replayInput(ledger, events)
	input.Cut = domain.BitemporalCut{EffectiveFrom: date056(24, 14, 0), EffectiveTo: f.records[1].effective.Start.Add(-time.Nanosecond), KnownAt: f.records[1].knownAt}
	input.Snapshot = snapshot056(f, ledger, input.Cut.KnownAt)
	got, err := domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, false)

	exact := input
	exact.Cut.EffectiveTo = f.records[1].effective.Start
	got, err = domain.ReplayProcess(exact)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)

	inverted := input
	inverted.Cut.EffectiveTo = inverted.Cut.EffectiveFrom.Add(-time.Nanosecond)
	mixed := input
	mixed.Cut.EffectiveAt = mixed.Cut.EffectiveTo
	for _, invalid := range []domain.ProcessReplayInput{inverted, mixed} {
		if _, err := domain.ReplayProcess(invalid); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("invalid cut combination accepted: %v", err)
		}
	}
}

func TestSlice056QC004GuardBusinessCut(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	base := f.replayInput(ledger, events)
	base.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	base.Snapshot = snapshot056(f, ledger, base.Cut.KnownAt)
	future := duration056(t, date056(24, 16, 0), date056(25, 16, 0))
	futureInput := base
	futureInput.LedgerRecords = append([]domain.BitemporalRecord(nil), base.LedgerRecords...)
	for i := range futureInput.LedgerRecords {
		if futureInput.LedgerRecords[i].RecordID == roomClaim056 {
			futureInput.LedgerRecords[i].Effective = &future
		}
	}
	got, err := domain.ReplayProcess(futureInput)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, false)

	active := duration056(t, f.records[1].effective.Start, date056(25, 16, 0))
	activeInput := base
	activeInput.LedgerRecords = append([]domain.BitemporalRecord(nil), base.LedgerRecords...)
	for i := range activeInput.LedgerRecords {
		if activeInput.LedgerRecords[i].RecordID == roomClaim056 {
			activeInput.LedgerRecords[i].Effective = &active
		}
	}
	got, err = domain.ReplayProcess(activeInput)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
}

func TestSlice056QC005CoverageProofGating(t *testing.T) {
	t.Parallel()
	const eventID = "event:72h-followup"
	guard := process055RuleDef("followup_absent", "followup_absent(E) :- confirmed_followup_window(E), !confirmed_followup_seen(E, \"crm\"), !confirmed_followup_seen(E, \"mail\").")
	manifest := process055Manifest(t, guard)
	onto := ontology056()
	at := date056(24, 14, 35)
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "window", "/general", "crm", "followup_window", []string{eventID, "true"}, domain.PolarityPositive, 1)
	complete := coverage056()
	open := coverage056()
	open.WindowClosed = false
	legacy := domain.CompleteInputCoverage()
	input := domain.ProcessReplayInput{
		Manifest: manifest, Ontology: onto, Ledger: ledger,
		Cut: domain.BitemporalCut{EffectiveAt: at, KnownAt: at}, PartOf: process055Memberships(t, lease056, eventID),
		Coverage: complete, Instances: []domain.ProcessInstance{{ID: lease056, States: map[string]string{dimension056: "awaiting"}}},
		Events:      []domain.ProcessEvent{{ID: eventID, Kind: "check"}},
		EventTimes:  []domain.ProcessEventTime{{EventID: eventID, Effective: duration056(t, at, at), KnownAt: at}},
		Transitions: []domain.ProcessTransitionSpec{{ID: "absence", Dimension: dimension056, FromState: "awaiting", ToState: "no_followup_in_crm_or_mail", EventKind: "check", GuardRuleID: guard.ID}},
	}
	legacyInput := input
	legacyInput.Coverage = open
	legacyInput.CoverageInput = &legacy
	got, err := domain.ReplayProcess(legacyInput)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projections) != 0 || got.GuardTruth["absence"] != domain.GuardUnknown {
		t.Fatalf("legacy complete coverage overrode open proof: %+v", got)
	}
	savedInput := input
	savedInput.Snapshot = &domain.VerifiedSnapshot{
		SnapshotID: "snapshot:72h", ProcessDefID: manifest.ProcessDefID, ManifestVersion: manifest.Version,
		SemanticDigest: manifest.SemanticDigest, KnownAt: at,
		VersionVector: map[string]uint64{"/general": 1},
		TimeMapping:   map[string]domain.SnapshotSequence{"/general": domain.NewSnapshotSequence(1)},
		Coverage:      open,
	}
	got, err = domain.ReplayProcess(savedInput)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projections) != 0 || got.GuardTruth["absence"] != domain.GuardUnknown {
		t.Fatalf("live complete coverage overrode saved open proof: %+v", got)
	}
	got, err = domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projections) != 1 || got.GuardTruth["absence"] == domain.GuardUnknown {
		t.Fatalf("complete proof at target cut must permit scoped absence conclusion: %+v", got)
	}
}

func TestSlice056QC006WithdrawnClaimTimeNoFallback(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	at := f.records[1].effective.Start
	ledger = claim056(t, f.onto, ledger, "agent-time", vault056, "crm", "effective_at", []string{viewing056, at.Format(time.RFC3339)}, domain.PolarityPositive, 2)
	ledger = retract056(t, ledger, "claim:agent-time", "the visit time is no longer verified", 3)
	input := f.replayInput(ledger, events)
	input.LedgerRecords = append(input.LedgerRecords, domain.BitemporalRecord{RecordID: "withdraw:claim:agent-time", KnownAt: date056(25, 9, 0)})
	input.Cut = domain.BitemporalCut{EffectiveAt: at, KnownAt: f.records[1].knownAt}
	input.Snapshot = snapshot056(f, ledger, input.Cut.KnownAt)
	before, err := domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, before, true)

	input.Cut.KnownAt = date056(25, 9, 0)
	input.Snapshot = snapshot056(f, ledger, input.Cut.KnownAt)
	after, err := domain.ReplayProcess(input)
	if errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, after, false)
	facts, err := domain.EvaluateBitemporalSpace(f.onto, nil, ledger, domain.EvalOptions{AsOfSeq: 3},
		domain.BitemporalCut{EffectiveAt: at, KnownAt: date056(25, 9, 0)}, input.LedgerRecords)
	if err != nil {
		t.Fatal(err)
	}
	fact := domain.QueryFactStatus(facts, "effective_at", viewing056, at.Format(time.RFC3339))
	if fact.Status == domain.StatusRefuted {
		t.Fatalf("withdrawn claim timing was manufactured into a refutation: %+v", fact)
	}
}

func TestSlice056QC007FrozenTransitionBinding(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest.ExecutableDefinitions = append(f.manifest.ExecutableDefinitions, domain.ExecutableDefinition{DefinitionID: "transition:appoint-301", Kind: "transition", Clause: "transition(appointment, inquiry, pending_viewing)."})
	var err error
	f.manifest, err = domain.BuildSemanticManifest(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	ledger, events := f.ingest(t, []int{0}, true)
	input := f.replayInput(ledger, events)
	at := f.records[0].knownAt
	input.Cut = domain.BitemporalCut{EffectiveAt: at, KnownAt: at}
	before, err := domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, before, false)
	input.Transitions[0].ToState = "cancelled"
	after, err := domain.ReplayProcess(input)
	if err != nil {
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("frozen transition mismatch returned unexpected error: %v", err)
		}
		return
	}
	wantViewing056(t, f, after, false)
	for _, p := range after.Projections {
		if p.RuleID == "appoint-301" && p.NextStateID == "cancelled" {
			t.Fatalf("frozen transition drifted to caller-supplied target: %+v", p)
		}
	}
}

func TestSlice056QC008TiedEventsAmbiguous(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	at := f.records[1].effective.Start
	f.records[0].effective = duration056(t, at, at)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	input := f.replayInput(ledger, events)
	input.Cut = domain.BitemporalCut{EffectiveAt: at, KnownAt: f.records[1].knownAt}
	input.Snapshot = snapshot056(f, ledger, input.Cut.KnownAt)
	for i := 0; i < 2; i++ {
		got, err := domain.ReplayProcess(input)
		if !errors.Is(err, domain.ErrBitemporalOrderAmbiguous) || len(got.Projections) != 0 {
			t.Fatalf("same business instant must fail closed: projections=%+v err=%v", got.Projections, err)
		}
		input.Events[0], input.Events[1] = input.Events[1], input.Events[0]
	}
	distinct := newViewing056(t)
	ledger, events = distinct.ingest(t, []int{0, 1}, true)
	first := distinct.replayInput(ledger, events)
	first.Cut = domain.BitemporalCut{EffectiveAt: distinct.records[1].effective.Start, KnownAt: distinct.records[1].knownAt}
	first.Snapshot = snapshot056(distinct, ledger, first.Cut.KnownAt)
	a, err := domain.ReplayProcess(first)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.Events[0], second.Events[1] = second.Events[1], second.Events[0]
	b, err := domain.ReplayProcess(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(replayWire056(t, domain.EvalSnapshot{}, a), replayWire056(t, domain.EvalSnapshot{}, b)) {
		t.Fatalf("distinct-time replay did not converge across delivery orders")
	}
}

func TestSlice056QC009AsOfSeqCutsEvents(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.records[0].knownAt = f.records[1].knownAt
	ledger, events := f.ingest(t, []int{0, 1}, true)
	obs := ledger.Observations[roomRoot056]
	obs.SpacePath = "/general"
	ledger.Observations[roomRoot056] = obs
	input := f.replayInput(ledger, events)
	input.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	input.EvalOptions.AsOfSeq = 1
	input.Transitions[1].GuardRuleID = ""
	got, err := domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, false)
	input.EvalOptions.AsOfSeq = 2
	got, err = domain.ReplayProcess(input)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
}

func TestSlice056QC010ReplayCausalBasis(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	at := f.records[1].effective.Start
	ledger = claim056(t, f.onto, ledger, "agent-time", vault056, "crm", "effective_at", []string{viewing056, at.Format(time.RFC3339)}, domain.PolarityPositive, 2)
	base := f.replayInput(ledger, events)
	base.Cut = domain.BitemporalCut{EffectiveAt: at, KnownAt: f.records[1].knownAt}
	base.EvalOptions.AsOfSeq = 2
	base.Snapshot = &domain.VerifiedSnapshot{
		SnapshotID: "before-correction", ProcessDefID: f.manifest.ProcessDefID,
		ManifestVersion: f.manifest.Version, SemanticDigest: f.manifest.SemanticDigest,
		KnownAt: base.Cut.KnownAt, VersionVector: map[string]uint64{"/general": 1, vault056: 1},
		TimeMapping: map[string]domain.SnapshotSequence{"/general": domain.NewSnapshotSequence(1), vault056: domain.NewSnapshotSequence(2)},
		Coverage:    coverage056(),
	}
	got, err := domain.ReplayProcess(base)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	for _, p := range got.Projections {
		if p.RuleID != "view-301" {
			continue
		}
		if !slices.Contains(p.SupportingClaimIDs, roomClaim056) || !slices.Contains(p.SupportingClaimIDs, "claim:agent-time") {
			t.Fatalf("view projection lacks timing/guard claim basis: %+v", p)
		}
		if slices.Contains(p.SupportingClaimIDs, "claim:appointment") {
			t.Fatalf("view projection cites unrelated appointment claim: %+v", p)
		}
	}
	permutations := [][]int{{0, 1}, {1, 0}}
	var baseline []byte
	for _, order := range permutations {
		in := base
		in.Events = []domain.ProcessEvent{events[order[0]], events[order[1]]}
		result, err := domain.ReplayProcess(in)
		if err != nil {
			t.Fatal(err)
		}
		wire := replayWire056(t, domain.EvalSnapshot{}, result)
		if baseline == nil {
			baseline = wire
		} else if !bytes.Equal(baseline, wire) {
			t.Fatalf("provenance replay did not converge across delivery order %v", order)
		}
	}

	withdrawnLedger, withdrawnEvents := f.ingest(t, []int{0, 1, 2}, true)
	withdrawnLedger = claim056(t, f.onto, withdrawnLedger, "agent-time", vault056, "crm", "effective_at", []string{viewing056, at.Format(time.RFC3339)}, domain.PolarityPositive, 2)
	note := domain.ProcessEvent{ID: "event:note/301", Kind: "note"}
	withdrawnEvents = append(withdrawnEvents, note)
	withdrawn := f.replayInput(withdrawnLedger, withdrawnEvents)
	withdrawn.EventTimes = append(withdrawn.EventTimes, domain.ProcessEventTime{EventID: note.ID, Effective: duration056(t, date056(24, 13, 30), date056(24, 13, 30)), KnownAt: f.records[2].knownAt})
	withdrawn.Cut = domain.BitemporalCut{EffectiveAt: at, KnownAt: f.records[2].knownAt}
	withdrawn.EvalOptions.AsOfSeq = 3
	withdrawn.Snapshot = &domain.VerifiedSnapshot{
		SnapshotID: "after-withdrawal", ProcessDefID: f.manifest.ProcessDefID,
		ManifestVersion: f.manifest.Version, SemanticDigest: f.manifest.SemanticDigest,
		KnownAt: withdrawn.Cut.KnownAt, VersionVector: map[string]uint64{"/general": 1, vault056: 1},
		TimeMapping: map[string]domain.SnapshotSequence{"/general": domain.NewSnapshotSequence(1), vault056: domain.NewSnapshotSequence(3)},
		Coverage:    coverage056(),
	}
	allPermutations := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	baseline = nil
	for _, order := range allPermutations {
		in := withdrawn
		in.Events = []domain.ProcessEvent{withdrawnEvents[order[0]], withdrawnEvents[order[1]], withdrawnEvents[order[2]]}
		result, err := domain.ReplayProcess(in)
		if err != nil {
			t.Fatalf("withdrawn replay permutation %v: %v", order, err)
		}
		wantViewing056(t, f, result, false)
		for _, p := range result.Projections {
			if p.RuleID == "view-301" {
				t.Fatalf("withdrawn guard still projected view: %+v", p)
			}
		}
		wire := replayWire056(t, domain.EvalSnapshot{}, result)
		if baseline == nil {
			baseline = wire
		} else if !bytes.Equal(baseline, wire) {
			t.Fatalf("withdrawn replay did not converge across permutation %v", order)
		}
	}
}

func TestSlice056QC011ConflictingDeliveries(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	base := f.replayInput(ledger, events)
	base.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	base.Snapshot = snapshot056(f, ledger, base.Cut.KnownAt)
	identical := base
	identical.Events = append(append([]domain.ProcessEvent(nil), events...), events[1])
	got, err := domain.ReplayProcess(identical)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	views := 0
	for _, p := range got.Projections {
		if p.RuleID == "view-301" {
			views++
		}
	}
	if views != 1 {
		t.Fatalf("identical duplicate viewing deliveries produced %d transitions, want 1", views)
	}

	conflicting := base
	conflicting.Events = append(append([]domain.ProcessEvent(nil), events...), domain.ProcessEvent{ID: viewing056, Kind: "site_inspection"})
	first, firstErr := domain.ReplayProcess(conflicting)
	conflicting.Events[1], conflicting.Events[2] = conflicting.Events[2], conflicting.Events[1]
	second, secondErr := domain.ReplayProcess(conflicting)
	if firstErr != nil || secondErr != nil {
		if firstErr == nil || secondErr == nil || firstErr.Error() != secondErr.Error() {
			t.Fatalf("conflicting deliveries produced order-sensitive errors: %v vs %v", firstErr, secondErr)
		}
		return
	}
	if !bytes.Equal(replayWire056(t, domain.EvalSnapshot{}, first), replayWire056(t, domain.EvalSnapshot{}, second)) {
		t.Fatalf("conflicting deliveries selected first payload: %d vs %d projections", len(first.Projections), len(second.Projections))
	}
}

func TestSlice056QC012UncertainIsNotDuration(t *testing.T) {
	t.Parallel()
	onto := ontology056()
	args := []string{viewing056, "301"}
	lo, hi := date056(24, 14, 30), date056(24, 14, 40)
	point := date056(24, 14, 35)
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "view-in-range", "/general", "crm", "room", args, domain.PolarityPositive, 1)
	duration := duration056(t, lo, hi)
	durationFacts, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: 1},
		domain.BitemporalCut{EffectiveAt: point, KnownAt: hi},
		[]domain.BitemporalRecord{{RecordID: "claim:view-in-range", Effective: &duration, KnownAt: hi}})
	if err != nil {
		t.Fatal(err)
	}
	if fact := domain.QueryFactStatus(durationFacts, "room", args...); fact.Status != domain.StatusSupported {
		t.Fatalf("duration interval must support point inside bounds: %+v", fact)
	}
	candidate := uncertain056(t, lo, hi)
	uncertainFacts, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{AsOfSeq: 1},
		domain.BitemporalCut{EffectiveAt: point, KnownAt: hi},
		[]domain.BitemporalRecord{{RecordID: "claim:view-in-range", Effective: &candidate, KnownAt: hi}})
	if errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if fact := domain.QueryFactStatus(uncertainFacts, "room", args...); fact.Status == domain.StatusSupported || fact.Status == domain.StatusRefuted {
		t.Fatalf("uncertain occurrence promoted to point certainty: %+v", fact)
	}
}

func TestSlice056QC013LedgerRecordNamespaces(t *testing.T) {
	t.Parallel()
	onto := ontology056()
	before, after := date056(24, 14, 35), date056(24, 14, 40)
	args := []string{viewing056, "301"}
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "witness", "/general", "crm", "room", args, domain.PolarityPositive, 1)
	ledger = ev012Claim(t, ledger, onto, "shared-external-key", "obs:witness", "room", args, domain.PolarityPositive, 2)
	updated, err := domain.AppendObservation(ledger, domain.Observation{ID: "shared-external-key", SpacePath: "/general", SourceID: "crm", SourceKind: domain.SourceDirectRecord, Excerpt: "follow-up note", Seq: 3, Author: ev012Principal()})
	ledger = ev012Step(t, updated, err)
	updated, err = domain.AppendTombstone(ledger, domain.Tombstone{ID: "shared-external-key", TargetKind: domain.TargetClaim, TargetID: "claim:witness", Reason: "same local key", Seq: 4, Author: ev012Principal()})
	ledger = ev012Step(t, updated, err)
	got, err := domain.FilterLedgerBitemporal(ledger, domain.BitemporalCut{KnownAt: before}, []domain.BitemporalRecord{{RecordID: "shared-external-key", KnownAt: after}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Claims["shared-external-key"]; !ok {
		t.Fatal("observation time cut removed unrelated claim with same external key")
	}
	if _, ok := got.Observations["shared-external-key"]; ok {
		t.Fatal("later observation leaked through historical cut")
	}

	tombstoneLedger := claim056(t, onto, domain.NewSpaceLedger(), "witness", "/general", "crm", "room", args, domain.PolarityPositive, 1)
	tombstoneLedger = ev012Claim(t, tombstoneLedger, onto, "shared-tomb", "obs:witness", "room", args, domain.PolarityPositive, 2)
	updated, err = domain.AppendTombstone(tombstoneLedger, domain.Tombstone{ID: "shared-tomb", TargetKind: domain.TargetClaim, TargetID: "claim:witness", Reason: "same local key", Seq: 3, Author: ev012Principal()})
	tombstoneLedger = ev012Step(t, updated, err)
	got, err = domain.FilterLedgerBitemporal(tombstoneLedger, domain.BitemporalCut{KnownAt: before},
		[]domain.BitemporalRecord{{RecordID: "shared-tomb", RecordKind: "tombstone", KnownAt: after}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Claims["shared-tomb"]; !ok {
		t.Fatal("tombstone time cut removed unrelated claim with same ID")
	}
	if _, ok := got.Tombstones["shared-tomb"]; ok {
		t.Fatal("later tombstone leaked through historical cut")
	}

	claimLedger := claim056(t, onto, domain.NewSpaceLedger(), "witness", "/general", "crm", "room", args, domain.PolarityPositive, 1)
	claimLedger = ev012Claim(t, claimLedger, onto, "shared-claim", "obs:witness", "room", args, domain.PolarityPositive, 2)
	updated, err = domain.AppendObservation(claimLedger, domain.Observation{ID: "shared-claim", SpacePath: "/general", SourceID: "crm", SourceKind: domain.SourceDirectRecord, Excerpt: "follow-up note", Seq: 3, Author: ev012Principal()})
	claimLedger = ev012Step(t, updated, err)
	got, err = domain.FilterLedgerBitemporal(claimLedger, domain.BitemporalCut{KnownAt: before},
		[]domain.BitemporalRecord{{RecordID: "shared-claim", RecordKind: "claim", KnownAt: after}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Claims["shared-claim"]; ok {
		t.Fatal("later claim leaked through historical cut")
	}
	if _, ok := got.Observations["shared-claim"]; !ok {
		t.Fatal("claim time cut removed unrelated observation with same ID")
	}
}

func TestSlice056QC014UnlocatedCorrection(t *testing.T) {
	t.Parallel()
	onto := ontology056()
	args := []string{viewing056, "301"}
	ledger := claim056(t, onto, domain.NewSpaceLedger(), "room-301", "/general", "crm", "room", args, domain.PolarityPositive, 1)
	ledger = retract056(t, ledger, roomClaim056, "Room number should be 302", 2)
	cut := domain.BitemporalCut{EffectiveAt: date056(24, 14, 35), KnownAt: date056(24, 14, 40)}
	records := []domain.BitemporalRecord{{RecordID: roomClaim056, KnownAt: cut.KnownAt}, {RecordID: roomRoot056, KnownAt: cut.KnownAt}}
	got, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{}, cut, records)
	if errors.Is(err, domain.ErrSnapshotUnlocatable) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if fact := domain.QueryFactStatus(got, "room", args...); fact.Status == domain.StatusWithdrawn {
		t.Fatalf("undated correction rewrote historical answer: %+v", fact)
	}

	dated := append(append([]domain.BitemporalRecord(nil), records...),
		domain.BitemporalRecord{RecordID: "withdraw:claim:room-301", KnownAt: date056(25, 9, 0)})
	yesterday, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{}, cut, dated)
	if err != nil {
		t.Fatal(err)
	}
	if fact := domain.QueryFactStatus(yesterday, "room", args...); fact.Status != domain.StatusSupported {
		t.Fatalf("dated tombstone rewrote yesterday: %+v", fact)
	}
	nextDay, err := domain.EvaluateBitemporalSpace(onto, nil, ledger, domain.EvalOptions{},
		domain.BitemporalCut{EffectiveAt: date056(24, 14, 35), KnownAt: date056(25, 9, 0)}, dated)
	if err != nil {
		t.Fatal(err)
	}
	fact := domain.QueryFactStatus(nextDay, "room", args...)
	if fact.Status != domain.StatusWithdrawn {
		t.Fatalf("dated tombstone must withdraw after known_at: %+v", fact)
	}
	if len(fact.RefutingRootObsIDs) != 0 {
		t.Fatalf("tombstone withdrawal must not manufacture negative evidence: %+v", fact)
	}
}

func TestSlice056QC018OneSidedWindowKeepsExplicitBound(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	args := []string{"person:lin", "company:acme"}
	ledger := claim056(t, f.onto, domain.NewSpaceLedger(), "past-employment", "/general", "hr", "employed", args, domain.PolarityPositive, 1)
	interval := duration056(t, date056(24, 13, 0), date056(24, 14, 0))
	records := []domain.BitemporalRecord{{RecordID: "claim:past-employment", Effective: &interval}}
	cases := []struct {
		name          string
		cut           domain.BitemporalCut
		wantSupported bool
	}{
		{name: "start-only after interval", cut: domain.BitemporalCut{EffectiveFrom: date056(24, 15, 0)}, wantSupported: false},
		{name: "end-only before interval", cut: domain.BitemporalCut{EffectiveTo: date056(24, 12, 0)}, wantSupported: false},
		{name: "start-only inclusive boundary", cut: domain.BitemporalCut{EffectiveFrom: date056(24, 14, 0)}, wantSupported: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.EvaluateBitemporalSpace(f.onto, nil, ledger, domain.EvalOptions{}, tc.cut, records)
			if err != nil {
				t.Fatal(err)
			}
			fact := domain.QueryFactStatus(got, "employed", args...)
			if supported := fact.Status == domain.StatusSupported; supported != tc.wantSupported {
				t.Fatalf("supported=%v want %v fact=%+v", supported, tc.wantSupported, fact)
			}
		})
	}
}

func TestSlice056QC019SnapshotBoundsEventDelivery(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	base := f.replayInput(ledger, events)
	base.Transitions[1].GuardRuleID = ""
	base.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	base.Snapshot = snapshot056(f, ledger, base.Cut.KnownAt)

	base.Snapshot.TimeMapping[vault056] = domain.NewSnapshotSequence(0)
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		in := base
		in.Events = []domain.ProcessEvent{base.Events[order[0]], base.Events[order[1]]}
		got, err := domain.ReplayProcess(in)
		if err != nil {
			t.Fatal(err)
		}
		wantViewing056(t, f, got, false)
		if len(got.Projections) != 1 || got.Projections[0].RuleID != "appoint-301" {
			t.Fatalf("vault seq 0 must project appointment only: %+v", got.Projections)
		}
	}

	base.Snapshot.TimeMapping[vault056] = domain.NewSnapshotSequence(2)
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		in := base
		in.Events = []domain.ProcessEvent{base.Events[order[0]], base.Events[order[1]]}
		got, err := domain.ReplayProcess(in)
		if err != nil {
			t.Fatal(err)
		}
		wantViewing056(t, f, got, true)
	}
}

func TestSlice056QC020SnapshotCutsNestedRetraction(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	ledger = retract056(t, ledger, roomClaim056, "room report withdrawn", 3)
	restore := domain.Tombstone{ID: "withdraw:restore-room", TargetKind: domain.TargetTombstone, TargetID: "withdraw:" + roomClaim056, Reason: "room report reverified", Seq: 4, Author: ev012Principal()}
	changed, err := domain.AppendTombstone(ledger, restore)
	if err != nil {
		t.Fatal(err)
	}
	in := f.replayInput(changed, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[2].knownAt}
	in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: restore.ID, KnownAt: in.Cut.KnownAt})
	in.Snapshot = snapshot056(f, changed, in.Cut.KnownAt)
	in.Snapshot.TimeMapping[vault056] = domain.NewSnapshotSequence(4)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	in.Snapshot.TimeMapping[vault056] = domain.NewSnapshotSequence(3)
	got, err = domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, false)
}

func TestSlice056QC021FrozenTransitionKindBound(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest.ExecutableDefinitions = append(f.manifest.ExecutableDefinitions, domain.ExecutableDefinition{DefinitionID: "transition:appoint-301", Kind: "transition", Clause: "transition(appointment, inquiry, pending_viewing)."})
	var err error
	f.manifest, err = domain.BuildSemanticManifest(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	ledger, events := f.ingest(t, []int{0}, true)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[0].effective.Start, KnownAt: f.records[0].knownAt}
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projections) != 1 || got.Projections[0].RuleID != "appoint-301" || got.Projections[0].NextStateID != "pending_viewing" {
		t.Fatalf("frozen appointment transition must fire for appointment: %+v", got.Projections)
	}
	in.Events[0].Kind = "appointment_cancelled"
	in.Transitions[0].EventKind = "appointment_cancelled"
	got, err = domain.ReplayProcess(in)
	if err != nil && !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatal(err)
	}
	for _, projection := range got.Projections {
		if projection.RuleID == "appoint-301" {
			t.Fatalf("frozen appointment transition fired on appointment_cancelled: %+v", projection)
		}
	}
}

func TestSlice056QC022ReplayProvenanceTracksWinningClaims(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	ledger = ev012Claim(t, ledger, f.onto, "claim:unrelated-employment", roomRoot056, "employed", []string{"person:lin", "company:acme"}, domain.PolarityPositive, 2)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		hasRoom, hasUnrelated := false, false
		for _, id := range projection.SupportingClaimIDs {
			if id == roomClaim056 {
				hasRoom = true
			}
			if id == "claim:unrelated-employment" {
				hasUnrelated = true
			}
		}
		if !hasRoom || hasUnrelated {
			t.Fatalf("viewing provenance must include room claim and exclude unrelated sibling: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}

func TestSlice056QC023ContainedUncertainEventInWindow(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.records[1].effective = uncertain056(t, date056(24, 14, 30), date056(24, 14, 40))
	ledger, events := f.ingest(t, []int{0, 1}, true)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveFrom: date056(24, 14, 0), EffectiveTo: date056(24, 15, 0), KnownAt: f.records[1].knownAt}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	in.Cut.EffectiveTo = date056(24, 14, 35)
	if _, err := domain.ReplayProcess(in); !errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
		t.Fatalf("expected ambiguity only at actual cutoff overlap: %v", err)
	}
}

func TestSlice056QC024SnapshotSkipsFutureKnownUnlocatedDelivery(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	ledger, events := f.ingest(t, []int{0}, true)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[0].effective.Start, KnownAt: f.records[0].knownAt}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	in.Snapshot.VersionVector[vault056] = 0
	in.Snapshot.TimeMapping[vault056] = domain.NewSnapshotSequence(0)
	in.Events = append(append([]domain.ProcessEvent(nil), events...), f.records[1].event)

	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatalf("future-known unlocated delivery must be skipped: %v", err)
	}
	if len(got.Projections) != 1 || got.Projections[0].RuleID != "appoint-301" {
		t.Fatalf("want appointment only, got %+v", got.Projections)
	}

	// The same delivery known at the snapshot cut has no saved coordinate and
	// could change the answer, so replay must fail closed.
	inCut := in
	inCut.EventTimes = append([]domain.ProcessEventTime(nil), in.EventTimes...)
	for i := range inCut.EventTimes {
		if inCut.EventTimes[i].EventID == viewing056 {
			inCut.EventTimes[i].KnownAt = in.Cut.KnownAt
		}
	}
	if _, err := domain.ReplayProcess(inCut); !errors.Is(err, domain.ErrSnapshotUnlocatable) {
		t.Fatalf("in-cut unlocated delivery must fail closed, got %v", err)
	}
}

func TestSlice056QC025NegatedGuardCitesRefutingClaim(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest = process055Manifest(t, process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, "302"), !confirmed_room(E, "301").`))
	ledger, events := f.ingest(t, []int{0, 1}, false)
	ledger = claim056(t, f.onto, ledger, "room-302", vault056, "crm", "room", []string{viewing056, "302"}, domain.PolarityPositive, 2)
	ledger = claim056(t, f.onto, ledger, "deny-room-301", vault056, "crm", "room", []string{viewing056, "301"}, domain.PolarityNegative, 2)
	ledger = claim056(t, f.onto, ledger, "unrelated-employment", vault056, "crm", "employed", []string{"person:lin", "company:acme"}, domain.PolarityPositive, 2)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	for _, id := range []string{
		"obs:room-302", "claim:room-302",
		"obs:deny-room-301", "claim:deny-room-301",
		"obs:unrelated-employment", "claim:unrelated-employment",
	} {
		in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
	}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		if !slices.Contains(projection.SupportingClaimIDs, "claim:room-302") {
			t.Fatalf("viewing provenance must cite positive room-302 claim: %v", projection.SupportingClaimIDs)
		}
		if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-room-301") {
			t.Fatalf("viewing provenance must cite explicit denial of room 301: %v", projection.SupportingClaimIDs)
		}
		if slices.Contains(projection.SupportingClaimIDs, "claim:unrelated-employment") {
			t.Fatalf("viewing provenance must exclude unrelated sibling claim: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}

func TestSlice056QC026ContainedUncertainEventRequiresStableGuard(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	earliest, latest := date056(24, 14, 30), date056(24, 14, 40)
	f.records[1].effective = uncertain056(t, earliest, latest)
	ledger, events := f.ingest(t, []int{0, 1}, true)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveFrom: date056(24, 14, 0), EffectiveTo: date056(24, 15, 0), KnownAt: f.records[1].knownAt}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)

	// Evidence valid throughout the possible occurrence interval authorizes the view.
	stable, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, stable, true)

	// Room evidence that expires before the latest possible occurrence cannot authorize it.
	partial := duration056(t, earliest, date056(24, 14, 32))
	expiring := in
	expiring.LedgerRecords = append([]domain.BitemporalRecord(nil), in.LedgerRecords...)
	for i := range expiring.LedgerRecords {
		if expiring.LedgerRecords[i].RecordID == roomClaim056 {
			expiring.LedgerRecords[i].Effective = &partial
		}
	}
	got, err := domain.ReplayProcess(expiring)
	if err != nil && !errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
		t.Fatal(err)
	}
	for _, projection := range got.Projections {
		if projection.RuleID == "view-301" {
			t.Fatalf("viewing may occur at 14:40 after guard expired at 14:32: %+v", got.Projections)
		}
	}

	// A window ending inside the uncertain interval still reports cutoff ambiguity.
	cutoff := in
	cutoff.Cut.EffectiveTo = date056(24, 14, 35)
	if _, err := domain.ReplayProcess(cutoff); !errors.Is(err, domain.ErrBitemporalOrderAmbiguous) {
		t.Fatalf("window ending inside uncertain interval must be ambiguous: %v", err)
	}
}

func TestSlice056QC027NegatedGuardCitesOnlyTestedTuple(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest = process055Manifest(t, process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, "302"), !confirmed_room(E, "301").`))
	ledger, events := f.ingest(t, []int{0, 1}, false)
	ledger = claim056(t, f.onto, ledger, "room-302", vault056, "crm", "room", []string{viewing056, "302"}, domain.PolarityPositive, 2)
	ledger = claim056(t, f.onto, ledger, "deny-room-301", vault056, "crm", "room", []string{viewing056, "301"}, domain.PolarityNegative, 2)
	ledger = claim056(t, f.onto, ledger, "deny-room-999", vault056, "crm", "room", []string{viewing056, "999"}, domain.PolarityNegative, 2)
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	for _, id := range []string{
		"obs:room-302", "claim:room-302",
		"obs:deny-room-301", "claim:deny-room-301",
		"obs:deny-room-999", "claim:deny-room-999",
	} {
		in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
	}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		if !slices.Contains(projection.SupportingClaimIDs, "claim:room-302") {
			t.Fatalf("viewing provenance must cite positive room-302 claim: %v", projection.SupportingClaimIDs)
		}
		if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-room-301") {
			t.Fatalf("viewing provenance must cite explicit denial of room 301: %v", projection.SupportingClaimIDs)
		}
		if slices.Contains(projection.SupportingClaimIDs, "claim:deny-room-999") {
			t.Fatalf("viewing provenance must omit denial of untested room 999: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}

func TestSlice056QC028NegatedGuardCitesDenialForSuccessfulBinding(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest = process055Manifest(t, process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, R), !confirmed_followup_seen(E, R).`))
	ledger, events := f.ingest(t, []int{0, 1}, false)
	for _, fact := range []struct {
		id, predicate, room string
		polarity            domain.Polarity
	}{
		{"candidate-301", "room", "301", domain.PolarityPositive},
		{"candidate-302", "room", "302", domain.PolarityPositive},
		{"followup-301", "followup_seen", "301", domain.PolarityPositive},
		{"deny-followup-302", "followup_seen", "302", domain.PolarityNegative},
		{"deny-followup-999", "followup_seen", "999", domain.PolarityNegative},
	} {
		ledger = claim056(t, f.onto, ledger, fact.id, vault056, "crm", fact.predicate, []string{viewing056, fact.room}, fact.polarity, 2)
	}
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	for _, id := range []string{
		"obs:candidate-301", "claim:candidate-301",
		"obs:candidate-302", "claim:candidate-302",
		"obs:followup-301", "claim:followup-301",
		"obs:deny-followup-302", "claim:deny-followup-302",
		"obs:deny-followup-999", "claim:deny-followup-999",
	} {
		in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
	}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-302") {
			t.Fatalf("viewing provenance must cite denial of follow-up for room 302: %v", projection.SupportingClaimIDs)
		}
		if slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-999") {
			t.Fatalf("viewing provenance must omit denial of untested room 999: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}

func TestSlice056QC029GuardComparisonCitesDenial(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest = process055Manifest(t, process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, R), R = "302", !confirmed_followup_seen(E, R).`))
	ledger, events := f.ingest(t, []int{0, 1}, false)
	for _, fact := range []struct {
		id, predicate, room string
		polarity            domain.Polarity
	}{
		{"candidate-302", "room", "302", domain.PolarityPositive},
		{"deny-followup-302", "followup_seen", "302", domain.PolarityNegative},
		{"deny-followup-999", "followup_seen", "999", domain.PolarityNegative},
	} {
		ledger = claim056(t, f.onto, ledger, fact.id, vault056, "crm", fact.predicate, []string{viewing056, fact.room}, fact.polarity, 2)
	}
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	for _, id := range []string{
		"obs:candidate-302", "claim:candidate-302",
		"obs:deny-followup-302", "claim:deny-followup-302",
		"obs:deny-followup-999", "claim:deny-followup-999",
	} {
		in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
	}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-302") {
			t.Fatalf("viewing provenance must cite denial of follow-up for room 302: %v", projection.SupportingClaimIDs)
		}
		if slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-999") {
			t.Fatalf("viewing provenance must omit denial of untested room 999: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}

func TestSlice056QC031TypedHelperComparisonCitesDenial(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, limitClause string) (viewingFixture056, domain.ProcessEvalResult) {
		t.Helper()
		f := newViewing056(t)
		blocked := process055RuleDef("blocked_room", `blocked_room(E, "302") :- viewing_limit(E, N), N != 3.`)
		limit := process055RuleDef("viewing_limit", limitClause)
		blocked.HeadArity, limit.HeadArity = 2, 2
		f.manifest = process055Manifest(t,
			process055RuleDef("verified_room", `verified_room(E) :- confirmed_room(E, "302"), !blocked_room(E, "302"), !confirmed_followup_seen(E, "302").`),
			blocked, limit,
		)
		ledger, events := f.ingest(t, []int{0, 1}, false)
		for _, fact := range []struct {
			id, predicate, room string
			polarity            domain.Polarity
		}{
			{"candidate-302", "room", "302", domain.PolarityPositive},
			{"deny-followup-302", "followup_seen", "302", domain.PolarityNegative},
			{"deny-followup-999", "followup_seen", "999", domain.PolarityNegative},
		} {
			ledger = claim056(t, f.onto, ledger, fact.id, vault056, "crm", fact.predicate, []string{viewing056, fact.room}, fact.polarity, 2)
		}
		in := f.replayInput(ledger, events)
		in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
		for _, id := range []string{
			"obs:candidate-302", "claim:candidate-302",
			"obs:deny-followup-302", "claim:deny-followup-302",
			"obs:deny-followup-999", "claim:deny-followup-999",
		} {
			in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
		}
		in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
		got, err := domain.ReplayProcess(in)
		if err != nil {
			t.Fatal(err)
		}
		return f, got
	}
	t.Run("numeric_default_limit_permits_viewing", func(t *testing.T) {
		f, got := run(t, `viewing_limit(E, 3) :- confirmed_room(E, "302").`)
		wantViewing056(t, f, got, true)
		foundViewing := false
		for _, projection := range got.Projections {
			if projection.RuleID != "view-301" {
				continue
			}
			foundViewing = true
			if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-302") {
				t.Fatalf("viewing provenance must cite denial of follow-up for room 302: %v", projection.SupportingClaimIDs)
			}
			if slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-999") {
				t.Fatalf("viewing provenance must omit denial of untested room 999: %v", projection.SupportingClaimIDs)
			}
		}
		if !foundViewing {
			t.Fatalf("viewing projection missing: %+v", got.Projections)
		}
	})
	t.Run("numeric_non_default_limit_blocks_viewing", func(t *testing.T) {
		f, got := run(t, `viewing_limit(E, 4) :- confirmed_room(E, "302").`)
		wantViewing056(t, f, got, false)
	})
}

func TestSlice056QC030HelperStrataCarriesDenial(t *testing.T) {
	t.Parallel()
	f := newViewing056(t)
	f.manifest = process055Manifest(t,
		process055RuleDef("verified_room", `verified_room(E) :- room_eligible(E).`),
		process055RuleDef("room_eligible", `room_eligible(E) :- room_without_followup(E).`),
		process055RuleDef("room_without_followup", `room_without_followup(E) :- confirmed_room(E, "302"), !confirmed_followup_seen(E, "302").`),
	)
	ledger, events := f.ingest(t, []int{0, 1}, false)
	for _, fact := range []struct {
		id, predicate, room string
		polarity            domain.Polarity
	}{
		{"candidate-302", "room", "302", domain.PolarityPositive},
		{"deny-followup-302", "followup_seen", "302", domain.PolarityNegative},
		{"deny-followup-999", "followup_seen", "999", domain.PolarityNegative},
	} {
		ledger = claim056(t, f.onto, ledger, fact.id, vault056, "crm", fact.predicate, []string{viewing056, fact.room}, fact.polarity, 2)
	}
	in := f.replayInput(ledger, events)
	in.Cut = domain.BitemporalCut{EffectiveAt: f.records[1].effective.Start, KnownAt: f.records[1].knownAt}
	for _, id := range []string{
		"obs:candidate-302", "claim:candidate-302",
		"obs:deny-followup-302", "claim:deny-followup-302",
		"obs:deny-followup-999", "claim:deny-followup-999",
	} {
		in.LedgerRecords = append(in.LedgerRecords, domain.BitemporalRecord{RecordID: id, KnownAt: in.Cut.KnownAt})
	}
	in.Snapshot = snapshot056(f, ledger, in.Cut.KnownAt)
	got, err := domain.ReplayProcess(in)
	if err != nil {
		t.Fatal(err)
	}
	wantViewing056(t, f, got, true)
	foundViewing := false
	for _, projection := range got.Projections {
		if projection.RuleID != "view-301" {
			continue
		}
		foundViewing = true
		if !slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-302") {
			t.Fatalf("viewing provenance must cite denial of follow-up for room 302: %v", projection.SupportingClaimIDs)
		}
		if slices.Contains(projection.SupportingClaimIDs, "claim:deny-followup-999") {
			t.Fatalf("viewing provenance must omit denial of untested room 999: %v", projection.SupportingClaimIDs)
		}
	}
	if !foundViewing {
		t.Fatalf("viewing projection missing: %+v", got.Projections)
	}
}
