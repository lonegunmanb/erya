package domain_test

import (
	"errors"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func predicateTerm(name string, lifecycle domain.ArtifactLifecycle, arity int) domain.TermDef {
	roles := make([]domain.RoleDef, arity)
	for i := range roles {
		roles[i] = domain.RoleDef{Name: string(rune('a' + i)), EntityKind: "string"}
	}
	return domain.TermDef{Name: name, Kind: domain.TermPredicate, Roles: roles, Lifecycle: lifecycle, Version: 1}
}

func entityTerm(name string, lifecycle domain.ArtifactLifecycle) domain.TermDef {
	return domain.TermDef{Name: name, Kind: domain.TermEntityKind, Lifecycle: lifecycle, Version: 1}
}

func ruleValidationTerms() map[string]domain.TermDef {
	return map[string]domain.TermDef{
		"removal":     predicateTerm("removal", domain.LifecycleActive, 2),
		"handed_over": predicateTerm("handed_over", domain.LifecycleActive, 2),
		"unaccounted": predicateTerm("unaccounted", domain.LifecycleActive, 2),
		"p":           predicateTerm("p", domain.LifecycleActive, 1),
		"q":           predicateTerm("q", domain.LifecycleActive, 1),
	}
}

func TestValidateMangleRule_StratifiedAndRejectsNegationCycles(t *testing.T) {
	t.Parallel()
	terms := ruleValidationTerms()

	head, arity, err := domain.ValidateMangleRuleClause("unaccounted(E, I) :- removal(E, I).", terms, nil)
	if err != nil {
		t.Fatalf("valid positive rule rejected: %v", err)
	}
	if head != "unaccounted" || arity != 2 {
		t.Fatalf("unexpected head=(%q,%d)", head, arity)
	}
	if _, _, err := domain.ValidateMangleRuleClause("unaccounted(E, I) :- removal(E, I), !handed_over(E, I).", terms, nil); err != nil {
		t.Fatalf("valid stratified negation rule rejected: %v", err)
	}
	if _, _, err := domain.ValidateMangleRuleClause("unaccounted(E, I) :- removal(E, I), !handed_over(E, I).", terms, []domain.RuleDef{
		{ID: "r1", MangleClause: "handed_over(E, I) :- unaccounted(E, I).", Lifecycle: domain.LifecycleActive},
	}); !errors.Is(err, domain.ErrInvalidMangleRule) {
		t.Fatalf("joint negation cycle accepted: err=%v", err)
	}

	invalid := map[string]struct {
		clause   string
		existing []domain.RuleDef
	}{
		"self negation": {clause: "p(X) :- !p(X)."},
		"mutual negation": {
			clause:   "p(X) :- !q(X).",
			existing: []domain.RuleDef{{ID: "q-rule", MangleClause: "q(X) :- !p(X).", Lifecycle: domain.LifecycleActive}},
		},
		"bodyless fact injection": {clause: `removal("R1", "B1").`},
		"undeclared predicate":    {clause: "mystery(X) :- removal(X, Y)."},
		"arity mismatch":          {clause: "unaccounted(E) :- removal(E, I)."},
		"multiple clauses":        {clause: "p(X) :- removal(X, Y). p(Y) :- handed_over(Y, X)."},
		"time now":                {clause: "p(X) :- removal(X, Y), X = fn:time:now()."},
		"empty clause":            {clause: ""},
	}
	for name, tc := range invalid {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := domain.ValidateMangleRuleClause(tc.clause, terms, tc.existing)
			if !errors.Is(err, domain.ErrInvalidMangleRule) {
				t.Fatalf("expected ErrInvalidMangleRule, got %v", err)
			}
		})
	}
}

func mustRegisterTerm(t *testing.T, ancestors []domain.OntologyLayer, local domain.OntologyLayer, term domain.TermDef) domain.OntologyLayer {
	t.Helper()
	next, err := domain.RegisterTerm(ancestors, local, term)
	if err != nil {
		t.Fatalf("RegisterTerm(%s): %v", term.Name, err)
	}
	return next
}

func mustRegisterRule(t *testing.T, ancestors []domain.OntologyLayer, local domain.OntologyLayer, rule domain.RuleDef) domain.OntologyLayer {
	t.Helper()
	next, err := domain.RegisterRule(ancestors, local, rule)
	if err != nil {
		t.Fatalf("RegisterRule(%s): %v", rule.ID, err)
	}
	return next
}

func TestEffectiveOntology_TreeInheritanceAndDraftIsolation(t *testing.T) {
	t.Parallel()
	rootLayer := domain.NewOntologyLayer()
	rootLayer = mustRegisterTerm(t, nil, rootLayer, domain.TermDef{
		Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	rootLayer = mustRegisterTerm(t, nil, rootLayer, domain.TermDef{
		Name: "custodian", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	rootLayer = mustRegisterTerm(t, nil, rootLayer, domain.TermDef{
		Name: "flagged", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})

	pudongLocal := domain.NewOntologyLayer()
	inherited := domain.ResolveEffectiveOntology([]domain.OntologyLayer{rootLayer}, pudongLocal, nil, "")
	if _, ok := inherited.Terms["custodian"]; !ok {
		t.Fatal("root custodian did not inherit to /sales/pudong")
	}

	xuhuiLocal := domain.NewOntologyLayer()
	xuhuiLocal = mustRegisterTerm(t, []domain.OntologyLayer{rootLayer}, xuhuiLocal, domain.TermDef{
		Name: "custodian", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleDraftLocal, OriginSpace: "/sales/xuhui", Version: 1,
	})
	xuhuiLocal = mustRegisterRule(t, []domain.OntologyLayer{rootLayer}, xuhuiLocal, domain.RuleDef{
		ID:           "xuhui-draft-rule",
		MangleClause: "flagged(X) :- custodian(X).",
		Lifecycle:    domain.LifecycleDraftLocal, OriginSpace: "/sales/xuhui", Version: 1,
	})

	xuhuiEffective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{rootLayer}, xuhuiLocal, nil, "")
	if xuhuiEffective.Terms["custodian"].Lifecycle != domain.LifecycleDraftLocal {
		t.Fatal("xuhui local draft should be visible locally")
	}
	if _, ok := xuhuiEffective.Rules["xuhui-draft-rule"]; !ok {
		t.Fatal("xuhui local draft rule should be visible locally")
	}
	pudongBefore := domain.ResolveEffectiveOntology([]domain.OntologyLayer{rootLayer}, pudongLocal, nil, "")
	if pudongBefore.Terms["custodian"].Lifecycle != domain.LifecycleActive || pudongBefore.Terms["custodian"].OriginSpace != "/" {
		t.Fatalf("sibling draft polluted pudong term: %+v", pudongBefore.Terms["custodian"])
	}
	if _, ok := pudongBefore.Rules["xuhui-draft-rule"]; ok {
		t.Fatal("sibling draft rule polluted pudong")
	}

	salesLayer := domain.NewOntologyLayer()
	var err error
	salesLayer, err = domain.PromoteTermToSpace([]domain.OntologyLayer{rootLayer}, xuhuiLocal, salesLayer, "custodian", "/sales")
	if err != nil {
		t.Fatalf("PromoteTermToSpace: %v", err)
	}
	promotedTerm := salesLayer.Terms["custodian"]
	if promotedTerm.Lifecycle != domain.LifecycleActive || promotedTerm.BoundCaseID != "" || promotedTerm.OriginSpace != "/sales" || promotedTerm.Version != 2 {
		t.Fatalf("unexpected promoted term: %+v", promotedTerm)
	}
	salesLayer, err = domain.PromoteRuleToSpace([]domain.OntologyLayer{rootLayer}, xuhuiLocal, salesLayer, "xuhui-draft-rule", "/sales")
	if err != nil {
		t.Fatalf("PromoteRuleToSpace: %v", err)
	}
	promotedRule := salesLayer.Rules["xuhui-draft-rule"]
	if promotedRule.Lifecycle != domain.LifecycleActive || promotedRule.BoundCaseID != "" || promotedRule.OriginSpace != "/sales" || promotedRule.Version != 2 {
		t.Fatalf("unexpected promoted rule: %+v", promotedRule)
	}

	pudongAfter := domain.ResolveEffectiveOntology([]domain.OntologyLayer{rootLayer, salesLayer}, pudongLocal, nil, "")
	if pudongAfter.Terms["custodian"].OriginSpace != "/sales" {
		t.Fatalf("promoted term not visible to pudong: %+v", pudongAfter.Terms["custodian"])
	}
	if _, ok := pudongAfter.Rules["xuhui-draft-rule"]; !ok {
		t.Fatal("promoted rule not visible to pudong")
	}

	deprecatedLocal := mustRegisterTerm(t, []domain.OntologyLayer{rootLayer, salesLayer}, domain.NewOntologyLayer(), domain.TermDef{
		Name: "custodian", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleDeprecated, OriginSpace: "/sales/pudong", Version: 2,
	})
	masked := domain.ResolveEffectiveOntology([]domain.OntologyLayer{rootLayer, salesLayer}, deprecatedLocal, nil, "")
	if _, ok := masked.Terms["custodian"]; ok {
		t.Fatal("local DEPRECATED term failed to mask inherited term")
	}
}

func humanPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:lin"}
}

func ontologyAgentPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:assistant", OnBehalfOfUser: "user:lin"}
}

func finchCard() domain.PrincipleCard {
	return domain.PrincipleCard{
		ID:                    "finch-lost-handover",
		Title:                 "医院失物最小暴露原则",
		AllowedPurposes:       []string{"lost_property_handover_status"},
		MaxTier:               domain.SensitivityRedactedMeta,
		Lifecycle:             domain.PrincipleApproved,
		ApprovedByUser:        "user:lin",
		SourceDialogueExcerpt: "「如果是医院失物，先别报病人姓名，只问有没有交还；交接单有争议就转人工。」— 中文对话摘录",
		CounterexampleTriggers: []domain.CounterexampleTrigger{
			{ContextTag: "hospital_patient", ForbidAboveTier: domain.SensitivityAnonymousBool, Reason: "医院病人场景仅允许匿名布尔"},
			{ContextTag: "chain_of_custody_dispute", RequireEscalation: true, Reason: "交接单伪造争议需人工裁决"},
			{ContextTag: "forged_handover", RequireEscalation: true, Reason: "疑似伪造交接记录需人工裁决"},
		},
	}
}

func TestPrincipleCard_FinchHospitalDialogueAndOneShotIsolation(t *testing.T) {
	t.Parallel()
	layer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), finchCard())
	if err != nil {
		t.Fatalf("UpsertPrincipleCard: %v", err)
	}
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")

	normal, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
		Question: "这起车祸失物是否已交还？",
		Purpose:  "lost_property_handover_status",
		Options: []domain.AccessOption{
			{OptionID: "anonymous_bool", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: false},
			{OptionID: "handover_record", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityRedactedMeta, SufficientForGoal: true},
			{OptionID: "named_identity", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityNamedIdentity, SufficientForGoal: true},
		},
	})
	if err != nil {
		t.Fatalf("normal evaluation failed: %v", err)
	}
	if !normal.Permitted || normal.SelectedOptionID != "handover_record" || normal.MatchedPrincipleID != "finch-lost-handover" {
		t.Fatalf("unexpected normal decision: %+v", normal)
	}

	hospital, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
		Question:    "医院失物是否已交还？",
		Purpose:     "lost_property_handover_status",
		ContextTags: []string{"hospital_patient"},
		Options: []domain.AccessOption{
			{OptionID: "anonymous_returned", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true},
			{OptionID: "handover_record", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityRedactedMeta, SufficientForGoal: true},
		},
	})
	if err != nil {
		t.Fatalf("hospital evaluation failed: %v", err)
	}
	if !hospital.Permitted || hospital.SelectedOptionID != "anonymous_returned" {
		t.Fatalf("hospital trigger did not tighten to Tier 1 anonymous bool: %+v", hospital)
	}

	for _, tagCase := range []struct {
		tag  string
		text string
	}{
		{tag: "chain_of_custody_dispute", text: "交接单伪造争议"},
		{tag: "forged_handover", text: "疑似伪造"},
	} {
		tagCase := tagCase
		t.Run(tagCase.tag, func(t *testing.T) {
			t.Parallel()
			decision, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
				Question:    "这份交接记录可信吗？",
				Purpose:     "lost_property_handover_status",
				ContextTags: []string{tagCase.tag},
				Options: []domain.AccessOption{
					{OptionID: "anonymous_returned", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true},
				},
			})
			if err != nil {
				t.Fatalf("escalation trigger should return nil error: %v", err)
			}
			if decision.Permitted || !decision.RequiresEscalation || decision.MatchedPrincipleID != "finch-lost-handover" || decision.Reason == "" {
				t.Fatalf("expected escalation decision for %s, got %+v (%s)", tagCase.tag, decision, tagCase.text)
			}
		})
	}

	oneShotCard := domain.PrincipleCard{
		ID:              "case-a-one-shot",
		Title:           "Case A 单案一次性特许",
		AllowedPurposes: []string{"lost_property_handover_status"},
		MaxTier:         domain.SensitivityNamedIdentity,
		Lifecycle:       domain.PrincipleOneShotGrant,
		BoundCaseID:     "case-A",
		ApprovedByUser:  "user:lin",
	}
	oneShotLayer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), oneShotCard)
	if err != nil {
		t.Fatalf("upsert one-shot: %v", err)
	}
	oneShotOnto := domain.ResolveEffectiveOntology(nil, domain.NewOntologyLayer(), &oneShotLayer, "case-A")
	request := domain.AccessRequest{
		Question: "Case A 失物状态？",
		Purpose:  "lost_property_handover_status",
		Options: []domain.AccessOption{
			{OptionID: "named_identity", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityNamedIdentity, SufficientForGoal: true},
		},
	}
	if decision, err := domain.EvaluateAccessRequest(oneShotOnto, "case-A", request); err != nil || !decision.Permitted {
		t.Fatalf("Case A grant should authorize Case A: decision=%+v err=%v", decision, err)
	}
	if decision, err := domain.EvaluateAccessRequest(oneShotOnto, "case-B", request); !errors.Is(err, domain.ErrNoPermittedAccessOpt) || decision.Permitted {
		t.Fatalf("Case A grant leaked to Case B: decision=%+v err=%v", decision, err)
	}
	if decision, err := domain.EvaluateAccessRequest(oneShotOnto, "", request); !errors.Is(err, domain.ErrNoPermittedAccessOpt) || decision.Permitted {
		t.Fatalf("Case A grant leaked to case-less scope: decision=%+v err=%v", decision, err)
	}
}

func TestOntology_Adversarial(t *testing.T) {
	t.Parallel()
	root := domain.NewOntologyLayer()
	root = mustRegisterTerm(t, nil, root, entityTerm("person", domain.LifecycleActive))
	root = mustRegisterTerm(t, nil, root, domain.TermDef{
		Name: "removal", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "a", EntityKind: "person"}, {Name: "b", EntityKind: "string"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})

	t.Run("agent cannot self approve", func(t *testing.T) {
		t.Parallel()
		card := finchCard()
		_, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), ontologyAgentPrincipal(), card)
		if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
			t.Fatalf("expected ErrGovernanceHumanOnly, got %v", err)
		}
	})
	t.Run("agent may only submit candidate", func(t *testing.T) {
		t.Parallel()
		card := finchCard()
		card.Lifecycle = domain.PrincipleCandidate
		layer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), ontologyAgentPrincipal(), card)
		if err != nil {
			t.Fatalf("agent candidate submission rejected: %v", err)
		}
		onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
		if _, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
			Question: "能放行吗？",
			Purpose:  "lost_property_handover_status",
			Options:  []domain.AccessOption{{OptionID: "anonymous", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true}},
		}); !errors.Is(err, domain.ErrNoPermittedAccessOpt) {
			t.Fatalf("CANDIDATE card produced access: err=%v", err)
		}
	})
	t.Run("child cannot change inherited predicate arity", func(t *testing.T) {
		t.Parallel()
		child := domain.NewOntologyLayer()
		_, err := domain.RegisterTerm([]domain.OntologyLayer{root}, child, domain.TermDef{
			Name: "removal", Kind: domain.TermPredicate,
			Roles:     []domain.RoleDef{{Name: "a", EntityKind: "person"}},
			Lifecycle: domain.LifecycleActive, OriginSpace: "/sales", Version: 2,
		})
		if !errors.Is(err, domain.ErrTermArityConflict) {
			t.Fatalf("expected ErrTermArityConflict, got %v", err)
		}
	})
	t.Run("other registration guards", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			term domain.TermDef
			want error
		}{
			{name: "uppercase identifier", term: domain.TermDef{Name: "BadName", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a"}}, Lifecycle: domain.LifecycleActive}, want: domain.ErrInvalidTermIdentifier},
			{name: "unknown kind", term: domain.TermDef{Name: "good", Kind: domain.TermKind("WEIRD"), Lifecycle: domain.LifecycleActive}, want: domain.ErrInvalidTermIdentifier},
			{name: "unknown entity role", term: domain.TermDef{Name: "good", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a", EntityKind: "ghost"}}, Lifecycle: domain.LifecycleActive}, want: domain.ErrUnknownEntityKind},
			{name: "entity kind with roles", term: domain.TermDef{Name: "good", Kind: domain.TermEntityKind, Roles: []domain.RoleDef{{Name: "a"}}, Lifecycle: domain.LifecycleActive}, want: domain.ErrTermArityConflict},
			{name: "deprecated inherited mask is allowed", term: domain.TermDef{Name: "removal", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a", EntityKind: "person"}, {Name: "b", EntityKind: "string"}}, Lifecycle: domain.LifecycleDeprecated}, want: nil},
		}
		for _, tc := range cases {
			_, err := domain.RegisterTerm([]domain.OntologyLayer{root}, domain.NewOntologyLayer(), tc.term)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("%s: unexpected err %v", tc.name, err)
				}
				continue
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, err)
			}
		}
	})
	t.Run("fail closed requests and options", func(t *testing.T) {
		t.Parallel()
		layer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), finchCard())
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
		if _, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{Question: "  ", Purpose: "lost_property_handover_status"}); !errors.Is(err, domain.ErrMissingInquiryPurpose) {
			t.Fatalf("empty question not fail-closed: %v", err)
		}
		if _, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{Question: "q?", Purpose: " "}); !errors.Is(err, domain.ErrMissingInquiryPurpose) {
			t.Fatalf("empty purpose not fail-closed: %v", err)
		}
		deniedCases := map[string][]domain.AccessOption{
			"empty":            nil,
			"purpose mismatch": {{OptionID: "a", Purpose: "other", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true}},
			"insufficient":     {{OptionID: "a", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: false}},
			"above max tier":   {{OptionID: "a", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityNamedIdentity, SufficientForGoal: true}},
		}
		for name, options := range deniedCases {
			if _, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
				Question: "q?", Purpose: "lost_property_handover_status", Options: options,
			}); !errors.Is(err, domain.ErrNoPermittedAccessOpt) {
				t.Fatalf("%s: expected ErrNoPermittedAccessOpt, got %v", name, err)
			}
		}
	})
	t.Run("deterministic min exposure and input permutation", func(t *testing.T) {
		t.Parallel()
		layer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), finchCard())
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
		optionsA := []domain.AccessOption{
			{OptionID: "tier2-b", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityRedactedMeta, SufficientForGoal: true},
			{OptionID: "tier2-a", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityRedactedMeta, SufficientForGoal: true},
			{OptionID: "tier3", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityNamedIdentity, SufficientForGoal: true},
		}
		optionsB := []domain.AccessOption{optionsA[2], optionsA[1], optionsA[0]}
		for _, options := range [][]domain.AccessOption{optionsA, optionsB} {
			decision, err := domain.EvaluateAccessRequest(onto, "", domain.AccessRequest{
				Question: "q?", Purpose: "lost_property_handover_status", Options: options,
			})
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if decision.SelectedOptionID != "tier2-a" {
				t.Fatalf("non-deterministic option choice: %+v", decision)
			}
		}
	})
	t.Run("one shot needs case binding", func(t *testing.T) {
		t.Parallel()
		card := domain.PrincipleCard{
			ID: "bad-one-shot", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityRedactedMeta, Lifecycle: domain.PrincipleOneShotGrant,
		}
		if _, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), card); !errors.Is(err, domain.ErrInvalidPrincipleCard) {
			t.Fatalf("expected ErrInvalidPrincipleCard, got %v", err)
		}
	})
	t.Run("ancestor draft and case-bound entries never inherit", func(t *testing.T) {
		t.Parallel()
		ancestor := domain.NewOntologyLayer()
		ancestor.Terms["draft_only"] = entityTerm("draft_only", domain.LifecycleDraftLocal)
		ancestor.Terms["case_only"] = domain.TermDef{Name: "case_only", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, BoundCaseID: "case-A"}
		ancestor.Principles["p1"] = domain.PrincipleCard{ID: "p1", Lifecycle: domain.PrincipleOneShotGrant, BoundCaseID: "case-A", AllowedPurposes: []string{"x"}, MaxTier: domain.SensitivityAnonymousBool}
		effective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{ancestor}, domain.NewOntologyLayer(), nil, "")
		if len(effective.Terms) != 0 || len(effective.Principles) != 0 {
			t.Fatalf("ancestor draft/case entries leaked: %+v", effective)
		}
	})
	t.Run("case overlay isolation", func(t *testing.T) {
		t.Parallel()
		overlay := domain.NewOntologyLayer()
		overlay.Terms["case_term"] = domain.TermDef{Name: "case_term", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A"}
		overlay.Principles["case_card"] = domain.PrincipleCard{
			ID: "case_card", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleOneShotGrant, BoundCaseID: "case-A",
		}
		effectiveA := domain.ResolveEffectiveOntology(nil, domain.NewOntologyLayer(), &overlay, "case-A")
		effectiveB := domain.ResolveEffectiveOntology(nil, domain.NewOntologyLayer(), &overlay, "case-B")
		if _, ok := effectiveA.Terms["case_term"]; !ok {
			t.Fatal("active case overlay term missing for case-A")
		}
		if len(effectiveB.Terms) != 0 || len(effectiveB.Principles) != 0 {
			t.Fatalf("case-A overlay leaked into case-B: %+v", effectiveB)
		}
		if _, ok := effectiveB.Principles["case_card"]; ok {
			t.Fatal("case-A overlay principle leaked into case-B")
		}
	})
	t.Run("clone deep copies maps and slices", func(t *testing.T) {
		t.Parallel()
		original := domain.OntologyLayer{}
		cloned := original.Clone()
		if cloned.Terms == nil || cloned.Rules == nil || cloned.Principles == nil {
			t.Fatal("Clone must return non-nil maps")
		}
		card := finchCard()
		original.Principles = map[string]domain.PrincipleCard{"finch-lost-handover": card}
		original.Terms = map[string]domain.TermDef{"person": {
			Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			Roles: []domain.RoleDef{{Name: "a"}}, OriginSpace: "/", PublicBaseline: true,
		}}
		cloned = original.Clone()
		clonedCard := cloned.Principles["finch-lost-handover"]
		clonedCard.AllowedPurposes[0] = "mutated"
		clonedCard.CounterexampleTriggers[0].Reason = "mutated"
		clonedTerm := cloned.Terms["person"]
		clonedTerm.Roles[0].Name = "mutated"
		if original.Principles["finch-lost-handover"].AllowedPurposes[0] == "mutated" ||
			original.Principles["finch-lost-handover"].CounterexampleTriggers[0].Reason == "mutated" ||
			original.Terms["person"].Roles[0].Name == "mutated" {
			t.Fatal("Clone shared slices with original")
		}
	})
	t.Run("promotion rejects non-draft entries", func(t *testing.T) {
		t.Parallel()
		local := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), entityTerm("active_only", domain.LifecycleActive))
		if _, err := domain.PromoteTermToSpace(nil, local, domain.NewOntologyLayer(), "active_only", "/sales"); !errors.Is(err, domain.ErrInvalidTermIdentifier) {
			t.Fatalf("expected promotion rejection, got %v", err)
		}
	})
}

func TestOntology_QCCaseOverlayRegistrationAndLifecycle(t *testing.T) {
	t.Parallel()
	root := domain.NewOntologyLayer()
	root = mustRegisterTerm(t, nil, root, predicateTerm("s", domain.LifecycleActive, 1))
	root = mustRegisterTerm(t, nil, root, predicateTerm("p", domain.LifecycleActive, 1))
	root = mustRegisterTerm(t, nil, root, predicateTerm("q", domain.LifecycleActive, 1))

	t.Run("same-case dependencies and joint stratification", func(t *testing.T) {
		t.Parallel()
		caseOverlay := domain.NewOntologyLayer()
		var err error
		caseOverlay, err = domain.RegisterTerm([]domain.OntologyLayer{root}, caseOverlay, domain.TermDef{
			Name: "container", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A", Version: 1,
		})
		if err != nil {
			t.Fatalf("register case-A entity draft: %v", err)
		}
		caseOverlay, err = domain.RegisterTerm([]domain.OntologyLayer{root}, caseOverlay, domain.TermDef{
			Name: "held_in", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "c", EntityKind: "container"}},
			Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A", Version: 1,
		})
		if err != nil {
			t.Fatalf("register case-A predicate depending on same-case entity: %v", err)
		}
		caseOverlay, err = domain.RegisterTerm([]domain.OntologyLayer{root}, caseOverlay, domain.TermDef{
			Name: "case_pred", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "x", EntityKind: "string"}},
			Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A", Version: 1,
		})
		if err != nil {
			t.Fatalf("register case-A predicate: %v", err)
		}
		caseOverlay, err = domain.RegisterRule([]domain.OntologyLayer{root}, caseOverlay, domain.RuleDef{
			ID: "case-pred-rule", MangleClause: "p(X) :- case_pred(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
		})
		if err != nil {
			t.Fatalf("case-A rule should see same-case predicate: %v", err)
		}
		caseOverlay, err = domain.RegisterRule([]domain.OntologyLayer{root}, caseOverlay, domain.RuleDef{
			ID: "case-neg-p", MangleClause: "p(X) :- s(X), !q(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
		})
		if err != nil {
			t.Fatalf("register first case-A rule: %v", err)
		}
		_, err = domain.RegisterRule([]domain.OntologyLayer{root}, caseOverlay, domain.RuleDef{
			ID: "case-neg-q", MangleClause: "q(X) :- s(X), !p(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
		})
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("same-case negation cycle accepted: %v", err)
		}

		_, err = domain.RegisterTerm([]domain.OntologyLayer{root}, caseOverlay, domain.TermDef{
			Name: "case_b_entity", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-B", Version: 1,
		})
		if err != nil {
			t.Fatalf("register case-B entity draft: %v", err)
		}
		_, err = domain.RegisterTerm([]domain.OntologyLayer{root}, caseOverlay, domain.TermDef{
			Name: "bad_cross_case", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "x", EntityKind: "case_b_entity"}},
			Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A", Version: 1,
		})
		if !errors.Is(err, domain.ErrUnknownEntityKind) {
			t.Fatalf("case-B entity admitted into case-A validation: %v", err)
		}
	})

	t.Run("case overlay lifecycle contract and inconsistent writes", func(t *testing.T) {
		t.Parallel()
		overlay := domain.NewOntologyLayer()
		overlay.Terms["case_draft_term"] = domain.TermDef{Name: "case_draft_term", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A"}
		overlay.Terms["case_active_term"] = domain.TermDef{Name: "case_active_term", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, BoundCaseID: "case-A"}
		overlay.Terms["case_pred"] = domain.TermDef{Name: "case_pred", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "x"}}, Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A"}
		overlay.Rules["case_draft_rule"] = domain.RuleDef{ID: "case_draft_rule", MangleClause: "p(X) :- case_pred(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A"}
		overlay.Rules["case_active_rule"] = domain.RuleDef{ID: "case_active_rule", MangleClause: "p(X) :- s(X).", Lifecycle: domain.LifecycleActive, BoundCaseID: "case-A"}
		overlay.Principles["case_approved"] = domain.PrincipleCard{
			ID: "case_approved", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleApproved, BoundCaseID: "case-A",
		}
		overlay.Principles["case_grant"] = domain.PrincipleCard{
			ID: "case_grant", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleOneShotGrant, BoundCaseID: "case-A",
		}
		effective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{root}, domain.NewOntologyLayer(), &overlay, "case-A")
		if _, ok := effective.Terms["case_draft_term"]; !ok {
			t.Fatal("case draft term omitted")
		}
		if _, ok := effective.Terms["case_active_term"]; ok {
			t.Fatal("case-bound ACTIVE term admitted into case overlay")
		}
		if _, ok := effective.Rules["case_draft_rule"]; !ok {
			t.Fatal("case draft rule omitted")
		}
		if _, ok := effective.Rules["case_active_rule"]; ok {
			t.Fatal("case-bound ACTIVE rule admitted into case overlay")
		}
		if _, ok := effective.Principles["case_approved"]; ok {
			t.Fatal("case-bound APPROVED card admitted into case overlay")
		}
		if _, ok := effective.Principles["case_grant"]; !ok {
			t.Fatal("matching ONE_SHOT_GRANT omitted from case overlay")
		}

		approvedOnly := domain.NewOntologyLayer()
		approvedOnly.Principles["case_approved"] = overlay.Principles["case_approved"]
		approvedOnto := domain.ResolveEffectiveOntology(nil, domain.NewOntologyLayer(), &approvedOnly, "case-A")
		request := domain.AccessRequest{
			Question: "Case A status?", Purpose: "lost_property_handover_status",
			Options: []domain.AccessOption{{OptionID: "named", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityNamedIdentity, SufficientForGoal: true}},
		}
		if decision, err := domain.EvaluateAccessRequest(approvedOnto, "case-A", request); !errors.Is(err, domain.ErrNoPermittedAccessOpt) || decision.Permitted {
			t.Fatalf("case-bound APPROVED card authorized without one-shot grant: %+v err=%v", decision, err)
		}
		if decision, err := domain.EvaluateAccessRequest(effective, "case-A", request); err != nil || !decision.Permitted {
			t.Fatalf("matching one-shot grant denied: %+v err=%v", decision, err)
		}

		_, err := domain.RegisterTerm(nil, domain.NewOntologyLayer(), domain.TermDef{
			Name: "bad_active_case", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, BoundCaseID: "case-A",
		})
		if !errors.Is(err, domain.ErrInvalidTermIdentifier) {
			t.Fatalf("case-bound ACTIVE term write accepted: %v", err)
		}
		_, err = domain.RegisterRule([]domain.OntologyLayer{root}, domain.NewOntologyLayer(), domain.RuleDef{
			ID: "bad-active-case-rule", MangleClause: "p(X) :- s(X).", Lifecycle: domain.LifecycleActive, BoundCaseID: "case-A",
		})
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("case-bound ACTIVE rule write accepted: %v", err)
		}
		_, err = domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), domain.PrincipleCard{
			ID: "bad-approved-case", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleApproved, BoundCaseID: "case-A",
		})
		if !errors.Is(err, domain.ErrInvalidPrincipleCard) {
			t.Fatalf("case-bound APPROVED card write accepted: %v", err)
		}
	})
}

func TestOntology_QCInheritablePublicationAndDeprecation(t *testing.T) {
	t.Parallel()

	t.Run("active rule cannot rely on local draft predicate", func(t *testing.T) {
		t.Parallel()
		local := domain.NewOntologyLayer()
		local = mustRegisterTerm(t, nil, local, predicateTerm("draft_p", domain.LifecycleDraftLocal, 1))
		local = mustRegisterTerm(t, nil, local, predicateTerm("out", domain.LifecycleActive, 1))
		_, err := domain.RegisterRule(nil, local, domain.RuleDef{
			ID: "active-on-draft", MangleClause: "out(X) :- draft_p(X).", Lifecycle: domain.LifecycleActive,
		})
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("ACTIVE rule referencing local DRAFT_LOCAL predicate accepted: %v", err)
		}
	})

	t.Run("promoted predicate cannot rely on draft entity kind", func(t *testing.T) {
		t.Parallel()
		src := domain.NewOntologyLayer()
		src = mustRegisterTerm(t, nil, src, entityTerm("widget", domain.LifecycleDraftLocal))
		src = mustRegisterTerm(t, nil, src, domain.TermDef{
			Name: "uses_widget", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "w", EntityKind: "widget"}},
			Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A", Version: 1,
		})
		target := domain.NewOntologyLayer()
		target = mustRegisterTerm(t, nil, target, entityTerm("widget", domain.LifecycleDraftLocal))
		_, err := domain.PromoteTermToSpace(nil, src, target, "uses_widget", "/sales")
		if !errors.Is(err, domain.ErrUnknownEntityKind) {
			t.Fatalf("promoted predicate accepted draft entity kind dependency: %v", err)
		}
	})

	t.Run("local draft shadow cannot mask descendant active cycle", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		root = mustRegisterTerm(t, nil, root, predicateTerm("s", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("p", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("q", domain.LifecycleActive, 1))
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "base-neg", MangleClause: "p(X) :- s(X), !q(X).", Lifecycle: domain.LifecycleActive,
		})
		local := mustRegisterRule(t, []domain.OntologyLayer{root}, domain.NewOntologyLayer(), domain.RuleDef{
			ID: "base-neg", MangleClause: "p(X) :- s(X).", Lifecycle: domain.LifecycleDraftLocal,
		})
		_, err := domain.RegisterRule([]domain.OntologyLayer{root}, local, domain.RuleDef{
			ID: "new-neg", MangleClause: "q(X) :- s(X), !p(X).", Lifecycle: domain.LifecycleActive,
		})
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("ACTIVE publication accepted despite descendant negation cycle: %v", err)
		}
	})

	t.Run("reactivation after deprecation preserves frozen arity", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		root = mustRegisterTerm(t, nil, root, predicateTerm("received", domain.LifecycleActive, 1))
		local := mustRegisterTerm(t, []domain.OntologyLayer{root}, domain.NewOntologyLayer(), domain.TermDef{
			Name: "received", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a", EntityKind: "string"}},
			Lifecycle: domain.LifecycleDeprecated, Version: 2,
		})
		_, err := domain.RegisterTerm([]domain.OntologyLayer{root}, local, domain.TermDef{
			Name: "received", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a"}, {Name: "b"}},
			Lifecycle: domain.LifecycleActive, Version: 3,
		})
		if !errors.Is(err, domain.ErrTermArityConflict) {
			t.Fatalf("reactivation with different arity accepted: %v", err)
		}
	})

	t.Run("deprecated predicate does not strand inherited rules", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		root = mustRegisterTerm(t, nil, root, predicateTerm("source1", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("derived", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("other_in", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("other_out", domain.LifecycleActive, 1))
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "uses-source1", MangleClause: "derived(X) :- source1(X).", Lifecycle: domain.LifecycleActive,
		})
		child := mustRegisterTerm(t, []domain.OntologyLayer{root}, domain.NewOntologyLayer(), domain.TermDef{
			Name: "source1", Kind: domain.TermPredicate, Roles: []domain.RoleDef{{Name: "a", EntityKind: "string"}},
			Lifecycle: domain.LifecycleDeprecated, Version: 2,
		})
		effective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{root}, child, nil, "")
		if _, ok := effective.Terms["source1"]; ok {
			t.Fatal("deprecated predicate re-exposed in effective terms")
		}
		if _, ok := effective.Rules["uses-source1"]; ok {
			t.Fatal("rule referencing deprecated predicate remained available")
		}
		if _, err := domain.RegisterRule([]domain.OntologyLayer{root}, child, domain.RuleDef{
			ID: "unrelated", MangleClause: "other_out(X) :- other_in(X).", Lifecycle: domain.LifecycleActive,
		}); err != nil {
			t.Fatalf("unrelated rule blocked by stranded inherited rule: %v", err)
		}
	})

	t.Run("omitted lifecycle is never implicitly active", func(t *testing.T) {
		t.Parallel()
		if _, err := domain.RegisterTerm(nil, domain.NewOntologyLayer(), domain.TermDef{Name: "implicit", Kind: domain.TermEntityKind}); !errors.Is(err, domain.ErrInvalidTermIdentifier) {
			t.Fatalf("term with omitted lifecycle accepted: %v", err)
		}
		raw := domain.NewOntologyLayer()
		raw.Terms["unset"] = domain.TermDef{Name: "unset", Kind: domain.TermEntityKind}
		effective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{raw}, domain.NewOntologyLayer(), nil, "")
		if _, ok := effective.Terms["unset"]; ok {
			t.Fatal("unset lifecycle term entered effective view")
		}

		root := domain.NewOntologyLayer()
		root = mustRegisterTerm(t, nil, root, predicateTerm("p", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("q", domain.LifecycleActive, 1))
		if _, err := domain.RegisterRule([]domain.OntologyLayer{root}, domain.NewOntologyLayer(), domain.RuleDef{
			ID: "unset-reg", MangleClause: "p(X) :- q(X).",
		}); !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("rule with omitted lifecycle accepted: %v", err)
		}
		rawRule := domain.NewOntologyLayer()
		rawRule.Rules["unset-rule"] = domain.RuleDef{ID: "unset-rule", MangleClause: "p(X) :- q(X)."}
		effectiveRules := domain.ResolveEffectiveOntology([]domain.OntologyLayer{root}, rawRule, nil, "")
		if _, ok := effectiveRules.Rules["unset-rule"]; ok {
			t.Fatal("unset lifecycle rule entered effective view")
		}
	})
}

func generalLostPropertyCard() domain.PrincipleCard {
	return domain.PrincipleCard{
		ID: "general-lost-property", Title: "General lost property", AllowedPurposes: []string{"lost_property_handover_status"},
		MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleApproved, ApprovedByUser: "user:lin",
	}
}

func TestPrincipleCard_QCCandidateAndUnclassified(t *testing.T) {
	t.Parallel()

	disputeRequest := domain.AccessRequest{
		Question:    "Can handover be disclosed?",
		Purpose:     "lost_property_handover_status",
		ContextTags: []string{"chain_of_custody_dispute"},
		Options: []domain.AccessOption{
			{OptionID: "anonymous", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true},
		},
	}

	t.Run("agent candidate cannot overwrite local approved card", func(t *testing.T) {
		t.Parallel()
		layer := domain.NewOntologyLayer()
		var err error
		layer, err = domain.UpsertPrincipleCard(layer, humanPrincipal(), generalLostPropertyCard())
		if err != nil {
			t.Fatalf("upsert general card: %v", err)
		}
		layer, err = domain.UpsertPrincipleCard(layer, humanPrincipal(), finchCard())
		if err != nil {
			t.Fatalf("upsert hospital card: %v", err)
		}
		candidate := domain.PrincipleCard{
			ID: finchCard().ID, Title: "weakened candidate", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleCandidate, ApprovedByUser: "user:lin",
		}
		updated, err := domain.UpsertPrincipleCard(layer, ontologyAgentPrincipal(), candidate)
		if !errors.Is(err, domain.ErrGovernanceHumanOnly) {
			t.Fatalf("agent candidate overwrote approved local card: err=%v", err)
		}
		onto := domain.ResolveEffectiveOntology(nil, updated, nil, "")
		decision, err := domain.EvaluateAccessRequest(onto, "", disputeRequest)
		if err != nil || decision.Permitted || !decision.RequiresEscalation {
			t.Fatalf("approved escalation was weakened: decision=%+v err=%v", decision, err)
		}
	})

	t.Run("local candidate cannot shadow inherited approved card", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		var err error
		root, err = domain.UpsertPrincipleCard(root, humanPrincipal(), generalLostPropertyCard())
		if err != nil {
			t.Fatalf("upsert inherited general card: %v", err)
		}
		root, err = domain.UpsertPrincipleCard(root, humanPrincipal(), finchCard())
		if err != nil {
			t.Fatalf("upsert inherited hospital card: %v", err)
		}
		local := domain.NewOntologyLayer()
		candidate := domain.PrincipleCard{
			ID: finchCard().ID, Title: "child weakened candidate", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityNamedIdentity, Lifecycle: domain.PrincipleCandidate, ApprovedByUser: "user:lin",
		}
		local, err = domain.UpsertPrincipleCard(local, ontologyAgentPrincipal(), candidate)
		if err != nil {
			t.Fatalf("submit candidate in child layer: %v", err)
		}
		onto := domain.ResolveEffectiveOntology([]domain.OntologyLayer{root}, local, nil, "")
		decision, err := domain.EvaluateAccessRequest(onto, "", disputeRequest)
		if err != nil || decision.Permitted || !decision.RequiresEscalation {
			t.Fatalf("inherited approved escalation was shadowed: decision=%+v err=%v", decision, err)
		}
	})

	t.Run("unclassified sensitivity option is excluded", func(t *testing.T) {
		t.Parallel()
		layer, err := domain.UpsertPrincipleCard(domain.NewOntologyLayer(), humanPrincipal(), domain.PrincipleCard{
			ID: "tier1-only", AllowedPurposes: []string{"lost_property_handover_status"},
			MaxTier: domain.SensitivityAnonymousBool, Lifecycle: domain.PrincipleApproved, ApprovedByUser: "user:lin",
		})
		if err != nil {
			t.Fatalf("upsert tier1 card: %v", err)
		}
		onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
		request := domain.AccessRequest{
			Question: "q?", Purpose: "lost_property_handover_status",
			Options: []domain.AccessOption{
				{OptionID: "missing_sensitivity", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityTier(0), SufficientForGoal: true},
			},
		}
		if decision, err := domain.EvaluateAccessRequest(onto, "", request); !errors.Is(err, domain.ErrNoPermittedAccessOpt) || decision.Permitted {
			t.Fatalf("unclassified option permitted: decision=%+v err=%v", decision, err)
		}
		request.Options = append(request.Options, domain.AccessOption{
			OptionID: "valid_tier1", Purpose: "lost_property_handover_status", Sensitivity: domain.SensitivityAnonymousBool, SufficientForGoal: true,
		})
		decision, err := domain.EvaluateAccessRequest(onto, "", request)
		if err != nil || !decision.Permitted || decision.SelectedOptionID != "valid_tier1" {
			t.Fatalf("valid option not selected after excluding unclassified: decision=%+v err=%v", decision, err)
		}
	})
}

func TestValidateMangleRule_HeadFunctionValidation(t *testing.T) {
	t.Parallel()
	terms := ruleValidationTerms()
	invalid := map[string]string{
		"unknown head function":        "unaccounted(E, fn:no_such_norm(I)) :- removal(E, I).",
		"nested unknown head function": "unaccounted(E, fn:string:concat(fn:no_such_norm(I), \"/x\")) :- removal(E, I).",
		"wrong arity head function":    "unaccounted(E, fn:time:add(I)) :- removal(E, I).",
		"time now in head":             "unaccounted(E, fn:time:now()) :- removal(E, I).",
	}
	for name, clause := range invalid {
		clause := clause
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := domain.ValidateMangleRuleClause(clause, terms, nil); !errors.Is(err, domain.ErrInvalidMangleRule) {
				t.Fatalf("expected ErrInvalidMangleRule, got %v", err)
			}
		})
	}
	valid := "unaccounted(E, fn:number:to_string(I)) :- removal(E, I)."
	if _, _, err := domain.ValidateMangleRuleClause(valid, terms, nil); err != nil {
		t.Fatalf("known head function rejected: %v", err)
	}

	root := domain.NewOntologyLayer()
	root = mustRegisterTerm(t, nil, root, predicateTerm("removal", domain.LifecycleActive, 2))
	root = mustRegisterTerm(t, nil, root, predicateTerm("unaccounted", domain.LifecycleActive, 2))
	_, err := domain.RegisterRule(nil, root, domain.RuleDef{
		ID: "bad-head-fn", MangleClause: "unaccounted(E, fn:no_such_norm(I)) :- removal(E, I).", Lifecycle: domain.LifecycleActive,
	})
	if !errors.Is(err, domain.ErrInvalidMangleRule) {
		t.Fatalf("RegisterRule accepted unknown head function: %v", err)
	}
}

func TestOntology_QCRound2Regressions(t *testing.T) {
	t.Parallel()

	t.Run("ordinary predicate reactivation cannot restore negation cycle", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		for _, name := range []string{"source", "seed", "p", "q"} {
			root = mustRegisterTerm(t, nil, root, predicateTerm(name, domain.LifecycleActive, 1))
		}
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "ancestor-neg", MangleClause: "p(X) :- source(X), !q(X).", Lifecycle: domain.LifecycleActive,
		})
		ancestors := []domain.OntologyLayer{root}
		child := mustRegisterTerm(t, ancestors, domain.NewOntologyLayer(), predicateTerm("source", domain.LifecycleDeprecated, 1))
		child = mustRegisterRule(t, ancestors, child, domain.RuleDef{
			ID: "child-neg", MangleClause: "q(X) :- seed(X), !p(X).", Lifecycle: domain.LifecycleActive,
		})
		rejected, err := domain.RegisterTerm(ancestors, child, predicateTerm("source", domain.LifecycleActive, 1))
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("reactivation restored unstratified program: err=%v", err)
		}
		if rejected.Terms["source"].Lifecycle != domain.LifecycleDeprecated {
			t.Fatalf("rejected write mutated local layer: %+v", rejected.Terms["source"])
		}
		onto := domain.ResolveEffectiveOntology(ancestors, rejected, nil, "")
		if _, ok := onto.Terms["source"]; ok {
			t.Fatal("rejected reactivation made source effective")
		}
		if _, ok := onto.Rules["ancestor-neg"]; ok {
			t.Fatal("masked ancestor rule became effective after rejected reactivation")
		}
	})

	t.Run("case predicate restore cannot restore negation cycle", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		for _, name := range []string{"source", "seed", "p", "q"} {
			root = mustRegisterTerm(t, nil, root, predicateTerm(name, domain.LifecycleActive, 1))
		}
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "ancestor-neg", MangleClause: "p(X) :- source(X), !q(X).", Lifecycle: domain.LifecycleActive,
		})
		ancestors := []domain.OntologyLayer{root}
		mask := predicateTerm("source", domain.LifecycleDeprecated, 1)
		mask.BoundCaseID = "case-A"
		overlayLayer := mustRegisterTerm(t, ancestors, domain.NewOntologyLayer(), mask)
		overlayLayer = mustRegisterRule(t, ancestors, overlayLayer, domain.RuleDef{
			ID: "case-neg", MangleClause: "q(X) :- seed(X), !p(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
		})
		restore := predicateTerm("source", domain.LifecycleDraftLocal, 1)
		restore.BoundCaseID = "case-A"
		rejected, err := domain.RegisterTerm(ancestors, overlayLayer, restore)
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("case restore restored unstratified program: err=%v", err)
		}
		if rejected.Terms["source"].Lifecycle != domain.LifecycleDeprecated {
			t.Fatalf("rejected case write mutated local layer: %+v", rejected.Terms["source"])
		}
		onto := domain.ResolveEffectiveOntology(ancestors, domain.NewOntologyLayer(), &rejected, "case-A")
		if _, ok := onto.Terms["source"]; ok {
			t.Fatal("rejected case restore made source effective")
		}
		if _, ok := onto.Rules["ancestor-neg"]; ok {
			t.Fatal("masked ancestor rule returned after rejected case restore")
		}
	})

	t.Run("valid predicate reactivation remains available", func(t *testing.T) {
		t.Parallel()
		root := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), predicateTerm("source", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("seed", domain.LifecycleActive, 2))
		root = mustRegisterTerm(t, nil, root, predicateTerm("p", domain.LifecycleActive, 1))
		root = mustRegisterTerm(t, nil, root, predicateTerm("q", domain.LifecycleActive, 1))
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "ancestor-rule", MangleClause: "p(X) :- source(X).", Lifecycle: domain.LifecycleActive,
		})
		ancestors := []domain.OntologyLayer{root}
		child := mustRegisterTerm(t, ancestors, domain.NewOntologyLayer(), predicateTerm("source", domain.LifecycleDeprecated, 1))
		child = mustRegisterRule(t, ancestors, child, domain.RuleDef{
			ID: "child-rule", MangleClause: "q(X) :- seed(X, X).", Lifecycle: domain.LifecycleActive,
		})
		restored, err := domain.RegisterTerm(ancestors, child, predicateTerm("source", domain.LifecycleActive, 1))
		if err != nil {
			t.Fatalf("valid reactivation rejected: %v", err)
		}
		onto := domain.ResolveEffectiveOntology(ancestors, restored, nil, "")
		if _, ok := onto.Terms["source"]; !ok {
			t.Fatal("restored source missing from effective view")
		}
		if _, ok := onto.Rules["ancestor-rule"]; !ok {
			t.Fatal("restored source did not reactivate ancestor rule")
		}
	})

	t.Run("ordinary reactivation validates inheritable view despite local draft shadow", func(t *testing.T) {
		t.Parallel()
		root := domain.NewOntologyLayer()
		for _, name := range []string{"source", "seed", "p", "q"} {
			root = mustRegisterTerm(t, nil, root, predicateTerm(name, domain.LifecycleActive, 1))
		}
		root = mustRegisterRule(t, nil, root, domain.RuleDef{
			ID: "ancestor-neg", MangleClause: "p(X) :- source(X), !q(X).", Lifecycle: domain.LifecycleActive,
		})
		ancestors := []domain.OntologyLayer{root}
		child := mustRegisterRule(t, ancestors, domain.NewOntologyLayer(), domain.RuleDef{
			ID: "ancestor-neg", MangleClause: "p(X) :- source(X).", Lifecycle: domain.LifecycleDraftLocal,
		})
		child = mustRegisterTerm(t, ancestors, child, predicateTerm("source", domain.LifecycleDeprecated, 1))
		child = mustRegisterRule(t, ancestors, child, domain.RuleDef{
			ID: "child-neg", MangleClause: "q(X) :- seed(X), !p(X).", Lifecycle: domain.LifecycleActive,
		})
		rejected, err := domain.RegisterTerm(ancestors, child, predicateTerm("source", domain.LifecycleActive, 1))
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("reactivation created descendant negation cycle: err=%v", err)
		}
		if rejected.Terms["source"].Lifecycle != domain.LifecycleDeprecated {
			t.Fatalf("rejected write mutated local layer: %+v", rejected.Terms["source"])
		}
	})

	t.Run("invisible ancestor draft does not reserve child signature", func(t *testing.T) {
		t.Parallel()
		parent := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), predicateTerm("custodian", domain.LifecycleDraftLocal, 1))
		ancestors := []domain.OntologyLayer{parent}
		before := domain.ResolveEffectiveOntology(ancestors, domain.NewOntologyLayer(), nil, "")
		if _, ok := before.Terms["custodian"]; ok {
			t.Fatal("setup leak: ancestor draft visible to child")
		}
		child, err := domain.RegisterTerm(ancestors, domain.NewOntologyLayer(), predicateTerm("custodian", domain.LifecycleActive, 2))
		if err != nil {
			t.Fatalf("invisible ancestor draft blocked child signature: %v", err)
		}
		after := domain.ResolveEffectiveOntology(ancestors, child, nil, "")
		if got := len(after.Terms["custodian"].Roles); got != 2 {
			t.Fatalf("child arity=%d, want 2", got)
		}
	})

	t.Run("ancestor case draft does not reserve child signature", func(t *testing.T) {
		t.Parallel()
		caseDraft := predicateTerm("custodian", domain.LifecycleDraftLocal, 1)
		caseDraft.BoundCaseID = "case-A"
		parent := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), caseDraft)
		ancestors := []domain.OntologyLayer{parent}
		child, err := domain.RegisterTerm(ancestors, domain.NewOntologyLayer(), predicateTerm("custodian", domain.LifecycleActive, 2))
		if err != nil {
			t.Fatalf("ancestor case draft blocked child signature: %v", err)
		}
		if got := len(domain.ResolveEffectiveOntology(ancestors, child, nil, "").Terms["custodian"].Roles); got != 2 {
			t.Fatalf("child arity=%d, want 2", got)
		}
	})

	t.Run("inherited deprecation mask preserves child signature", func(t *testing.T) {
		t.Parallel()
		root := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), predicateTerm("received", domain.LifecycleActive, 1))
		parent := mustRegisterTerm(t, []domain.OntologyLayer{root}, domain.NewOntologyLayer(), predicateTerm("received", domain.LifecycleDeprecated, 1))
		ancestors := []domain.OntologyLayer{root, parent}
		if _, ok := domain.ResolveEffectiveOntology(ancestors, domain.NewOntologyLayer(), nil, "").Terms["received"]; ok {
			t.Fatal("setup leak: deprecation mask did not hide inherited predicate")
		}
		if _, err := domain.RegisterTerm(ancestors, domain.NewOntologyLayer(), predicateTerm("received", domain.LifecycleActive, 2)); !errors.Is(err, domain.ErrTermArityConflict) {
			t.Fatalf("deprecation mask lost inherited signature: err=%v", err)
		}
	})

	t.Run("child case term cannot depend on ancestor case draft entity kind", func(t *testing.T) {
		t.Parallel()
		entity := entityTerm("case_container", domain.LifecycleDraftLocal)
		entity.BoundCaseID = "case-A"
		parent := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), entity)
		ancestors := []domain.OntologyLayer{parent}
		predicate := predicateTerm("held_in", domain.LifecycleDraftLocal, 1)
		predicate.BoundCaseID = "case-A"
		predicate.Roles[0].EntityKind = entity.Name
		next, err := domain.RegisterTerm(ancestors, domain.NewOntologyLayer(), predicate)
		if !errors.Is(err, domain.ErrUnknownEntityKind) {
			t.Fatalf("ancestor case draft validated missing child dependency: err=%v next=%+v", err, next.Terms["held_in"])
		}
	})

	t.Run("child case rule cannot rely on ancestor case draft predicate", func(t *testing.T) {
		t.Parallel()
		root := mustRegisterTerm(t, nil, domain.NewOntologyLayer(), predicateTerm("out", domain.LifecycleActive, 1))
		parentPredicate := predicateTerm("case_input", domain.LifecycleDraftLocal, 1)
		parentPredicate.BoundCaseID = "case-A"
		parent := mustRegisterTerm(t, []domain.OntologyLayer{root}, domain.NewOntologyLayer(), parentPredicate)
		ancestors := []domain.OntologyLayer{root, parent}
		next, err := domain.RegisterRule(ancestors, domain.NewOntologyLayer(), domain.RuleDef{
			ID: "use-parent-case", MangleClause: "out(X) :- case_input(X).", Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
		})
		if !errors.Is(err, domain.ErrInvalidMangleRule) {
			t.Fatalf("ancestor case draft predicate validated child rule: err=%v rule=%+v", err, next.Rules["use-parent-case"])
		}
	})
}
