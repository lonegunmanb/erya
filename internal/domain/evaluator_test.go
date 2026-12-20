package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func ev012Ontology(rules ...domain.RuleDef) domain.EffectiveOntology {
	scalar := func(name string, arity int) domain.TermDef {
		roles := make([]domain.RoleDef, arity)
		for i := range roles {
			roles[i] = domain.RoleDef{Name: string(rune('a' + i)), EntityKind: "string"}
		}
		return domain.TermDef{Name: name, Kind: domain.TermPredicate, Roles: roles, Lifecycle: domain.LifecycleActive, Version: 1}
	}
	terms := map[string]domain.TermDef{
		"person":             {Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, Version: 1},
		"removal":            scalar("removal", 2),
		"actor":              scalar("actor", 2),
		"passed_by":          scalar("passed_by", 2),
		"took_part":          scalar("took_part", 2),
		"custody_authorized": scalar("custody_authorized", 2),
		"received_money":     scalar("received_money", 2),
		"risk":               scalar("risk", 1),
		"incident":           scalar("incident", 1),
		"exposure":           scalar("exposure", 1),
		"derived":            scalar("derived", 1),
		"marker":             scalar("marker", 1),
	}
	ruleMap := make(map[string]domain.RuleDef, len(rules))
	for _, rule := range rules {
		if rule.Lifecycle == "" {
			rule.Lifecycle = domain.LifecycleActive
		}
		ruleMap[rule.ID] = rule
	}
	return domain.EffectiveOntology{Terms: terms, Rules: ruleMap, Principles: map[string]domain.PrincipleCard{}}
}

func ev012Principal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
}

func ev012Step(t *testing.T, l domain.SpaceLedger, err error) domain.SpaceLedger {
	t.Helper()
	if err != nil {
		t.Fatalf("ledger step failed: %v", err)
	}
	return l
}

func ev012Observation(t *testing.T, l domain.SpaceLedger, id string, kind domain.SourceKind, cites []string, seq uint64) domain.SpaceLedger {
	t.Helper()
	nl, err := domain.AppendObservation(l, domain.Observation{
		ID: id, SpacePath: "/general", SourceID: "src-" + id, SourceKind: kind,
		CitesObsIDs: cites, Excerpt: "证据：" + id + "\n第二行", Seq: seq, Author: ev012Principal(),
	})
	return ev012Step(t, nl, err)
}

func ev012Mention(t *testing.T, l domain.SpaceLedger, onto domain.EffectiveOntology, id, obsID string, seq uint64) domain.SpaceLedger {
	t.Helper()
	nl, err := domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: id, ObsID: obsID, EntityKind: "person", SurfaceText: id, Seq: seq,
	})
	return ev012Step(t, nl, err)
}

func ev012Claim(t *testing.T, l domain.SpaceLedger, onto domain.EffectiveOntology, id, obsID, predicate string, args []string, polarity domain.Polarity, seq uint64) domain.SpaceLedger {
	t.Helper()
	nl, err := domain.AppendClaim(l, onto, domain.Claim{
		ID: id, ObsID: obsID, Predicate: predicate, ArgMentionIDs: args,
		Polarity: polarity, Seq: seq, Author: ev012Principal(),
	})
	return ev012Step(t, nl, err)
}

func ev012StoryBase(t *testing.T) (domain.EffectiveOntology, domain.SpaceLedger) {
	t.Helper()
	onto := ev012Ontology(domain.RuleDef{
		ID: "r_took_part", MangleClause: "took_part(P, I) :- removal(E, I), actor(E, P).",
		Lifecycle: domain.LifecycleActive, OriginSpace: "/general", Version: 1,
	})
	l := domain.NewSpaceLedger()
	l = ev012Observation(t, l, "obs_removal", domain.SourceDirectRecord, nil, 1)
	l = ev012Observation(t, l, "obs_actor", domain.SourceFirsthandWitness, nil, 2)
	for _, id := range []string{"m:r1", "m:a", "m:b", "m:c", "m:d", "m:e"} {
		l = ev012Mention(t, l, onto, id, "obs_actor", 2)
	}
	l = ev012Claim(t, l, onto, "c_removal", "obs_removal", "removal", []string{"m:r1", "B1"}, domain.PolarityPositive, 1)
	l = ev012Claim(t, l, onto, "c_actor_a", "obs_actor", "actor", []string{"m:r1", "m:a"}, domain.PolarityPositive, 2)
	l = ev012Claim(t, l, onto, "c_actor_b", "obs_actor", "actor", []string{"m:r1", "m:b"}, domain.PolarityPositive, 2)
	l = ev012Claim(t, l, onto, "c_actor_c", "obs_actor", "actor", []string{"m:r1", "m:c"}, domain.PolarityPositive, 2)
	l = ev012Claim(t, l, onto, "c_actor_d", "obs_actor", "actor", []string{"m:r1", "m:d"}, domain.PolarityPositive, 2)
	l = ev012Claim(t, l, onto, "c_passed_e", "obs_actor", "passed_by", []string{"m:r1", "m:e"}, domain.PolarityPositive, 2)
	return onto, l
}

func TestEvaluator_FourNumbersStoryEndToEnd(t *testing.T) {
	t.Parallel()
	onto, l := ev012StoryBase(t)
	snap, err := domain.EvaluateSpace(onto, nil, l, domain.EvalOptions{AsOfSeq: 5})
	if err != nil {
		t.Fatalf("evaluate act 1: %v", err)
	}
	for _, actor := range []string{"m:a", "m:b", "m:c", "m:d"} {
		fact := domain.QueryFactStatus(snap, "took_part", actor, "B1")
		if fact.Status != domain.StatusSupported {
			t.Fatalf("took_part(%s,B1) status=%s, want SUPPORTED", actor, fact.Status)
		}
		if !slices.Equal(fact.SupportingRootObsIDs, []string{"obs_actor", "obs_removal"}) {
			t.Fatalf("took_part(%s,B1) roots=%v", actor, fact.SupportingRootObsIDs)
		}
	}
	if got := domain.QueryFactStatus(snap, "took_part", "m:e", "B1").Status; got != domain.StatusUnknown {
		t.Fatalf("took_part(m:e,B1) status=%s, want UNKNOWN", got)
	}

	// Branch A: custody authorization supersedes the inquiry.
	branchA := ev012Observation(t, l, "obs_auth", domain.SourceDirectRecord, nil, 3)
	authKey := domain.CanonicalFactKey("custody_authorized", []string{"R1", "B1"})
	branchA = ev012Claim(t, branchA, onto, "c_auth", "obs_auth", "custody_authorized", []string{"R1", "B1"}, domain.PolarityPositive, 3)
	snapA, err := domain.EvaluateSpace(onto, nil, branchA, domain.EvalOptions{AsOfSeq: 5})
	if err != nil {
		t.Fatalf("evaluate branch A: %v", err)
	}
	inquiries := map[string]domain.Inquiry{"inq_box": {ID: "inq_box", Question: "箱子后来怎么样了？", SupersedingFactKeys: []string{authKey}, Status: domain.InquiryOpen}}
	nextInq, _, _, _, superseded := domain.ReconcileInquiriesAndReceipts(branchA, snapA, inquiries, nil)
	if !slices.Equal(superseded, []string{"inq_box"}) || nextInq["inq_box"].Status != domain.InquirySuperseded {
		t.Fatalf("inquiry not superseded: status=%s ids=%v", nextInq["inq_box"].Status, superseded)
	}

	// Branch B: three hearsay reposts of one witness vs one denying witness -> CONTESTED 1 vs 1.
	ontoB, lB := ev012StoryBase(t)
	lB = ev012Observation(t, lB, "obs_w1", domain.SourceFirsthandWitness, nil, 3)
	lB = ev012Observation(t, lB, "rep_1", domain.SourceHearsayRepost, []string{"obs_w1"}, 4)
	lB = ev012Observation(t, lB, "rep_2", domain.SourceHearsayRepost, []string{"obs_w1"}, 4)
	lB = ev012Observation(t, lB, "rep_3", domain.SourceHearsayRepost, []string{"obs_w1"}, 4)
	lB = ev012Observation(t, lB, "obs_w2", domain.SourceFirsthandWitness, nil, 5)
	lB = ev012Claim(t, lB, ontoB, "c_money_pos", "obs_w1", "received_money", []string{"m:d", "B1"}, domain.PolarityPositive, 3)
	lB = ev012Claim(t, lB, ontoB, "c_money_rep", "rep_1", "received_money", []string{"m:d", "B1"}, domain.PolarityPositive, 4)
	lB = ev012Claim(t, lB, ontoB, "c_money_neg", "obs_w2", "received_money", []string{"m:d", "B1"}, domain.PolarityNegative, 5)
	snapB, err := domain.EvaluateSpace(ontoB, nil, lB, domain.EvalOptions{AsOfSeq: 6})
	if err != nil {
		t.Fatalf("evaluate branch B: %v", err)
	}
	money := domain.QueryFactStatus(snapB, "received_money", "m:d", "B1")
	if money.Status != domain.StatusContested {
		t.Fatalf("received_money status=%s, want CONTESTED", money.Status)
	}
	if !slices.Equal(money.SupportingRootObsIDs, []string{"obs_w1"}) || !slices.Equal(money.RefutingRootObsIDs, []string{"obs_w2"}) {
		t.Fatalf("received_money roots support=%v refute=%v", money.SupportingRootObsIDs, money.RefutingRootObsIDs)
	}

	// Act 3: retract the witness; receipt flagged, took_part remains independently grounded.
	nl, err := domain.AppendTombstone(lB, domain.Tombstone{
		ID: "tb_w1", TargetKind: domain.TargetObservation, TargetID: "obs_w1", Reason: "witness recanted", Seq: 10, Author: ev012Principal(),
	})
	lB = ev012Step(t, nl, err)
	snapRetracted, err := domain.EvaluateSpace(ontoB, nil, lB, domain.EvalOptions{AsOfSeq: 11})
	if err != nil {
		t.Fatalf("evaluate retracted: %v", err)
	}
	moneyAfter := domain.QueryFactStatus(snapRetracted, "received_money", "m:d", "B1")
	if moneyAfter.Status != domain.StatusRefuted {
		t.Fatalf("retracted received_money status=%s, want REFUTED (denial remains)", moneyAfter.Status)
	}
	if len(moneyAfter.SupportingRootObsIDs) != 0 || !slices.Equal(moneyAfter.RefutingRootObsIDs, []string{"obs_w2"}) {
		t.Fatalf("retracted money roots support=%v refute=%v", moneyAfter.SupportingRootObsIDs, moneyAfter.RefutingRootObsIDs)
	}
	if got := domain.QueryFactStatus(snapRetracted, "took_part", "m:d", "B1").Status; got != domain.StatusSupported {
		t.Fatalf("took_part(m:d,B1) after retraction status=%s, want SUPPORTED", got)
	}
	tookKey := domain.CanonicalFactKey("took_part", []string{"m:d", "B1"})
	receipts := map[string]domain.JudgmentReceipt{"rcpt_w1": {
		ID: "rcpt_w1", Summary: "依赖 W1 的判断", DependedFactKeys: []string{tookKey}, DependedObsIDs: []string{"obs_w1"},
	}}
	_, nextReceipts, flagged, _, _ := domain.ReconcileInquiriesAndReceipts(lB, snapRetracted, nil, receipts)
	if !slices.Equal(flagged, []string{"rcpt_w1"}) || !nextReceipts["rcpt_w1"].NeedsReview || nextReceipts["rcpt_w1"].ReviewReason == "" {
		t.Fatalf("receipt not flagged: ids=%v receipt=%+v", flagged, nextReceipts["rcpt_w1"])
	}
}

func TestEvaluator_DiamondProofCollapsesToSingleRoot(t *testing.T) {
	t.Parallel()
	onto := ev012Ontology(
		domain.RuleDef{ID: "r1", MangleClause: "risk(I) :- removal(E, I).", Lifecycle: domain.LifecycleActive, Version: 1},
		domain.RuleDef{ID: "r2", MangleClause: "risk(I) :- removal(E, I), actor(E, P).", Lifecycle: domain.LifecycleActive, Version: 1},
	)
	l := domain.NewSpaceLedger()
	l = ev012Observation(t, l, "obs_1", domain.SourceDirectRecord, nil, 1)
	l = ev012Claim(t, l, onto, "c_removal", "obs_1", "removal", []string{"R1", "A"}, domain.PolarityPositive, 1)
	l = ev012Claim(t, l, onto, "c_actor", "obs_1", "actor", []string{"R1", "P"}, domain.PolarityPositive, 1)
	snap, err := domain.EvaluateSpace(onto, nil, l, domain.EvalOptions{AsOfSeq: 1})
	if err != nil {
		t.Fatalf("evaluate diamond: %v", err)
	}
	risk := domain.QueryFactStatus(snap, "risk", "A")
	if risk.Status != domain.StatusSupported {
		t.Fatalf("risk(A) status=%s, want SUPPORTED", risk.Status)
	}
	if risk.ProofCount != 2 {
		t.Fatalf("risk(A) ProofCount=%d, want 2", risk.ProofCount)
	}
	if !slices.Equal(risk.SupportingRootObsIDs, []string{"obs_1"}) {
		t.Fatalf("risk(A) roots=%v, want single [obs_1]", risk.SupportingRootObsIDs)
	}
	if len(risk.TriggeredRuleIDs) != 2 || !slices.Equal(risk.TriggeredRuleIDs, []string{"r1", "r2"}) {
		t.Fatalf("risk(A) triggered rules=%v, want [r1 r2]", risk.TriggeredRuleIDs)
	}
}

func TestReplayCandidateRule_MasksFutureOutcomeZeroLeakage(t *testing.T) {
	t.Parallel()
	onto := ev012Ontology()
	l := domain.NewSpaceLedger()
	l = ev012Observation(t, l, "obs_inc", domain.SourceDirectRecord, nil, 1)
	l = ev012Observation(t, l, "obs_exp", domain.SourceDirectRecord, nil, 7)
	l = ev012Claim(t, l, onto, "c_inc", "obs_inc", "incident", []string{"X"}, domain.PolarityPositive, 5)
	l = ev012Claim(t, l, onto, "c_exp", "obs_exp", "exposure", []string{"X"}, domain.PolarityPositive, 7)
	candidate := domain.RuleDef{
		ID: "r_candidate", MangleClause: "derived(X) :- incident(X), exposure(X).",
		HeadPredicate: "derived", HeadArity: 1, Lifecycle: domain.LifecycleActive, OriginSpace: "/general", Version: 1,
		Telemetry: domain.RuleTelemetry{EvalRuns: 3, DerivedFactCount: 9},
	}
	report, snap, err := domain.ReplayCandidateRule(onto, nil, l, candidate, 5)
	if err != nil {
		t.Fatalf("replay masked: %v", err)
	}
	if report.MaskAfterSeq != 5 {
		t.Fatalf("MaskAfterSeq=%d, want 5", report.MaskAfterSeq)
	}
	if len(report.NewlyDerivedFacts) != 0 {
		t.Fatalf("future exposure leaked into masked replay: %v", report.NewlyDerivedFacts)
	}
	if report.RuleFireCount != 0 {
		t.Fatalf("RuleFireCount=%d, want 0 at mask 5", report.RuleFireCount)
	}
	if got := domain.QueryFactStatus(snap, "derived", "X").Status; got != domain.StatusUnknown {
		t.Fatalf("derived(X) at mask 5 status=%s, want UNKNOWN", got)
	}
	if _, exists := onto.Rules["r_candidate"]; exists {
		t.Fatalf("original EffectiveOntology mutated by replay")
	}
	if got := onto.Rules["r_candidate"].Telemetry; got.EvalRuns != 0 || got.DerivedFactCount != 0 {
		t.Fatalf("telemetry mutated: %+v", got)
	}
	reportFull, snapFull, err := domain.ReplayCandidateRule(onto, nil, l, candidate, 8)
	if err != nil {
		t.Fatalf("replay full: %v", err)
	}
	key := domain.CanonicalFactKey("derived", []string{"X"})
	if !slices.Equal(reportFull.NewlyDerivedFacts, []string{key}) {
		t.Fatalf("full replay newly derived=%v, want [%s]", reportFull.NewlyDerivedFacts, key)
	}
	if reportFull.RuleFireCount == 0 || domain.QueryFactStatus(snapFull, "derived", "X").Status != domain.StatusSupported {
		t.Fatalf("full replay did not derive: report=%+v status=%s", reportFull, domain.QueryFactStatus(snapFull, "derived", "X").Status)
	}
}

func ev012SnapshotJSON(t *testing.T, snap domain.EvalSnapshot) string {
	t.Helper()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return string(raw)
}

func TestEvaluator_Adversarial(t *testing.T) {
	t.Parallel()
	onto := ev012Ontology(domain.RuleDef{
		ID: "r_marker", MangleClause: `marker(I) :- removal(E, I).`,
		Lifecycle: domain.LifecycleActive, Version: 1,
	})

	// UTF-8 Chinese quotes/newline constant survives grounding and proof resolution.
	l := domain.NewSpaceLedger()
	l = ev012Observation(t, l, "obs_utf", domain.SourceDirectRecord, nil, 1)
	weird := "箱子“编号\nB1”"
	l = ev012Claim(t, l, onto, "c_utf", "obs_utf", "removal", []string{"R1", weird}, domain.PolarityPositive, 1)
	snap, err := domain.EvaluateSpace(onto, nil, l, domain.EvalOptions{AsOfSeq: 1})
	if err != nil {
		t.Fatalf("UTF-8 evaluate: %v", err)
	}
	marker := domain.QueryFactStatus(snap, "marker", weird)
	if marker.Status != domain.StatusSupported || !slices.Equal(marker.SupportingRootObsIDs, []string{"obs_utf"}) {
		t.Fatalf("UTF-8 marker=%+v", marker)
	}

	// Created-fact limit fails closed with sentinel and no panic.
	many := domain.NewSpaceLedger()
	many = ev012Observation(t, many, "obs_many", domain.SourceDirectRecord, nil, 1)
	for i := 0; i < 6; i++ {
		id := string(rune('a' + i))
		many = ev012Claim(t, many, onto, "c_"+id, "obs_many", "removal", []string{"R1", id}, domain.PolarityPositive, 1)
	}
	_, err = domain.EvaluateSpace(onto, nil, many, domain.EvalOptions{AsOfSeq: 1, MaxCreatedFacts: 2})
	if !errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		t.Fatalf("limit error=%v, want ErrEvalFactLimitExceeded", err)
	}

	// Out-of-order append permutations converge to identical snapshots.
	l1 := domain.NewSpaceLedger()
	l1 = ev012Observation(t, l1, "obs_1", domain.SourceDirectRecord, nil, 1)
	l1 = ev012Observation(t, l1, "obs_2", domain.SourceFirsthandWitness, nil, 2)
	l1 = ev012Claim(t, l1, onto, "c_1", "obs_1", "removal", []string{"R1", "X"}, domain.PolarityPositive, 1)
	l1 = ev012Claim(t, l1, onto, "c_2", "obs_2", "actor", []string{"R1", "P"}, domain.PolarityPositive, 2)
	l2 := domain.NewSpaceLedger()
	l2 = ev012Observation(t, l2, "obs_2", domain.SourceFirsthandWitness, nil, 2)
	l2 = ev012Observation(t, l2, "obs_1", domain.SourceDirectRecord, nil, 1)
	l2 = ev012Claim(t, l2, onto, "c_2", "obs_2", "actor", []string{"R1", "P"}, domain.PolarityPositive, 2)
	l2 = ev012Claim(t, l2, onto, "c_1", "obs_1", "removal", []string{"R1", "X"}, domain.PolarityPositive, 1)
	s1, err := domain.EvaluateSpace(onto, nil, l1, domain.EvalOptions{AsOfSeq: 2})
	if err != nil {
		t.Fatalf("perm1: %v", err)
	}
	s2, err := domain.EvaluateSpace(onto, nil, l2, domain.EvalOptions{AsOfSeq: 2})
	if err != nil {
		t.Fatalf("perm2: %v", err)
	}
	if ev012SnapshotJSON(t, s1) != ev012SnapshotJSON(t, s2) {
		t.Fatalf("snapshot not permutation invariant:\n%s\n%s", ev012SnapshotJSON(t, s1), ev012SnapshotJSON(t, s2))
	}

	// UNKNOWN stays UNKNOWN for zero-root hearsay cycle; retracted grounded fact becomes WITHDRAWN.
	l3 := domain.NewSpaceLedger()
	l3 = ev012Observation(t, l3, "cycle_a", domain.SourceHearsayRepost, []string{"cycle_b"}, 1)
	l3 = ev012Observation(t, l3, "cycle_b", domain.SourceHearsayRepost, []string{"cycle_a"}, 2)
	l3 = ev012Claim(t, l3, onto, "c_cycle", "cycle_a", "removal", []string{"R1", "CYCLE"}, domain.PolarityPositive, 1)
	l3 = ev012Observation(t, l3, "obs_withdraw", domain.SourceDirectRecord, nil, 2)
	l3 = ev012Claim(t, l3, onto, "c_withdraw", "obs_withdraw", "removal", []string{"R1", "GONE"}, domain.PolarityPositive, 2)
	nl3, err := domain.AppendTombstone(l3, domain.Tombstone{
		ID: "tb_withdraw", TargetKind: domain.TargetObservation, TargetID: "obs_withdraw", Reason: "withdrawn", Seq: 5, Author: ev012Principal(),
	})
	l3 = ev012Step(t, nl3, err)
	s3, err := domain.EvaluateSpace(onto, nil, l3, domain.EvalOptions{AsOfSeq: 10})
	if err != nil {
		t.Fatalf("withdraw evaluate: %v", err)
	}
	if got := domain.QueryFactStatus(s3, "removal", "R1", "CYCLE").Status; got != domain.StatusUnknown {
		t.Fatalf("zero-root cycle status=%s, want UNKNOWN", got)
	}
	gone := domain.QueryFactStatus(s3, "removal", "R1", "GONE")
	if gone.Status != domain.StatusWithdrawn {
		t.Fatalf("retracted grounded fact status=%s, want WITHDRAWN", gone.Status)
	}
	// Historical query isolates future tombstone.
	historical, err := domain.EvaluateSpace(onto, nil, l3, domain.EvalOptions{AsOfSeq: 4})
	if err != nil {
		t.Fatalf("historical evaluate: %v", err)
	}
	if got := domain.QueryFactStatus(historical, "removal", "R1", "GONE").Status; got != domain.StatusSupported {
		t.Fatalf("asOf 4 status=%s, want SUPPORTED", got)
	}
}
