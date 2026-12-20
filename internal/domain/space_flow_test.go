package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func sfRootLayer(t *testing.T) domain.OntologyLayer {
	t.Helper()
	layer := domain.NewOntologyLayer()
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "property", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "prefers", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "private_call", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "vip", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "public_note", Kind: domain.TermPredicate,
		Roles:          []domain.RoleDef{{Name: "who", EntityKind: "person"}, {Name: "what", EntityKind: "string"}},
		PublicBaseline: true, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "rumor", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "about", EntityKind: "property"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "notice", Kind: domain.TermPredicate,
		Roles:          []domain.RoleDef{{Name: "about", EntityKind: "property"}, {Name: "text", EntityKind: "string"}},
		PublicBaseline: true, Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterRule(t, nil, layer, domain.RuleDef{
		ID: "vip_from_prefers", MangleClause: "vip(X) :- prefers(X, Y).",
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	return layer
}

func sfNewState(t *testing.T, path string) domain.SpaceState {
	t.Helper()
	state, err := domain.NewSpaceState(path)
	if err != nil {
		t.Fatalf("NewSpaceState(%q): %v", path, err)
	}
	return state
}

func sfApply(
	t *testing.T,
	cat domain.CatalogState,
	ancestors []domain.OntologyLayer,
	state domain.SpaceState,
	actor protocol.CallerPrincipal,
	summary string,
	mut domain.WriteMutation,
) (domain.SpaceState, domain.ApplyResult) {
	t.Helper()
	next, res, err := domain.ApplySpaceMutation(cat, ancestors, state, actor, "", summary, mut)
	if err != nil {
		t.Fatalf("ApplySpaceMutation(%q): %v", summary, err)
	}
	return next, res
}

func sfSeedHoistChild(
	t *testing.T,
	cat domain.CatalogState,
	layers []domain.OntologyLayer,
	spacePath string,
	admin protocol.CallerPrincipal,
) domain.SpaceState {
	t.Helper()
	state := sfNewState(t, spacePath)
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-private-call", SpacePath: spacePath, SourceID: "src-call",
			SourceKind: domain.SourceDirectRecord,
			Excerpt:    "私密通话：客户张三提到家庭住址与私人行程", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-private-call",
			EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{
			{
				ID: "claim-public", ObsID: "obs-private-call", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "vegetarian"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
			{
				ID: "claim-private", ObsID: "obs-private-call", Predicate: "private_call",
				ArgMentionIDs: []string{"person:zhang", "secret"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
		},
	}
	next, _ := sfApply(t, cat, layers, state, admin, "种子证据", mut)
	return next
}

func sfFindBaselineFact(facts []domain.BaselineFact, predicate string, args ...string) (domain.BaselineFact, bool) {
	for _, fact := range facts {
		if fact.Predicate == predicate && slices.Equal(fact.Args, args) {
			return fact, true
		}
	}
	return domain.BaselineFact{}, false
}

func TestHoist_MonotonicUpwardSelectiveAttributesAndForbidsDemotion(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/sales", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/xuhui", newModePtr(domain.AgentModeAutopilot), false)
	layers := []domain.OntologyLayer{sfRootLayer(t)}

	child := sfSeedHoistChild(t, cat, layers, "/sales/pudong", admin)
	ancestor := sfNewState(t, "/sales")
	req := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang",
		GlobalAnchorID:    "anchor:client_zhang",
		SelectedClaimIDs:  []string{"claim-public"},
		Summary:           "公开偏好摘要：客户偏好素食",
	}
	nextChild, nextAncestor, res, err := domain.PlanAndApplyHoist(cat, layers, child, ancestor, admin, req)
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	if res.Outcome != domain.OutcomeCommitted || res.AncestorPending != nil {
		t.Fatalf("unexpected hoist result: %+v", res)
	}
	if got := nextChild.Ledger.Mentions["person:zhang"].HoistedAnchor; got != req.GlobalAnchorID {
		t.Fatalf("child mention HoistedAnchor = %q, want %q", got, req.GlobalAnchorID)
	}
	if got := nextChild.Ledger.Observations["obs-private-call"].Excerpt; !strings.Contains(got, "私密通话") {
		t.Fatalf("child private excerpt mutated: %q", got)
	}
	if _, ok := nextChild.Ledger.Claims["claim-private"]; !ok {
		t.Fatal("child lost unselected private claim")
	}
	if _, ok := nextAncestor.Ledger.Observations["obs-private-call"]; ok {
		t.Fatal("private child observation leaked into ancestor")
	}
	foundSummary := false
	for _, obs := range nextAncestor.Ledger.Observations {
		if strings.Contains(obs.Excerpt, "私密通话") {
			t.Fatalf("ancestor observation leaked private excerpt: %+v", obs)
		}
		if obs.Excerpt == req.Summary {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("ancestor missing sanitized summary observation: %+v", nextAncestor.Ledger.Observations)
	}
	if len(nextAncestor.Ledger.Claims) != 1 {
		t.Fatalf("ancestor claim count = %d, want 1 selective claim: %+v", len(nextAncestor.Ledger.Claims), nextAncestor.Ledger.Claims)
	}
	for _, claim := range nextAncestor.Ledger.Claims {
		if claim.Predicate == "private_call" {
			t.Fatalf("private claim leaked into ancestor: %+v", claim)
		}
		if claim.Predicate != "prefers" || !slices.Equal(claim.ArgMentionIDs, []string{req.GlobalAnchorID, "vegetarian"}) {
			t.Fatalf("unexpected hoisted claim: %+v", claim)
		}
	}
	exported, ok := sfFindBaselineFact(res.ExportedFacts, "prefers", req.GlobalAnchorID, "vegetarian")
	if !ok || len(exported.RootObsIDs) == 0 {
		t.Fatalf("exported facts missing anchored prefers: %+v", res.ExportedFacts)
	}
	if _, ok := sfFindBaselineFact(res.ExportedFacts, "private_call", req.GlobalAnchorID, "secret"); ok {
		t.Fatal("private claim exported in baseline")
	}
	if _, ok := sfFindBaselineFact(nextChild.InheritedBaseline, "prefers", req.GlobalAnchorID, "vegetarian"); !ok {
		t.Fatalf("child InheritedBaseline not refreshed: %+v", nextChild.InheritedBaseline)
	}

	sibling := sfNewState(t, "/sales/xuhui")
	siblingBaseline, err := domain.BuildChildBaselineSnapshot(layers, nextAncestor)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot: %v", err)
	}
	if _, ok := sfFindBaselineFact(siblingBaseline, "prefers", req.GlobalAnchorID, "vegetarian"); !ok {
		t.Fatalf("sibling baseline lacks hoisted fact: %+v", siblingBaseline)
	}
	sibling.InheritedBaseline = siblingBaseline
	siblingOnto := domain.ResolveEffectiveOntology(layers, sibling.Ontology, nil, "")
	siblingSnap, err := domain.EvaluateSpace(siblingOnto, domain.EffectiveBaselineFacts(sibling), sibling.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate sibling: %v", err)
	}
	if got := domain.QueryFactStatus(siblingSnap, "vip", req.GlobalAnchorID).Status; got != domain.StatusSupported {
		t.Fatalf("sibling derived vip status = %s, want SUPPORTED", got)
	}

	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextAncestor, nextChild, admin, req); !errors.Is(err, domain.ErrDemotionForbidden) {
		t.Fatalf("downward hoist error = %v, want ErrDemotionForbidden", err)
	}
	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextChild, nextChild, admin, req); !errors.Is(err, domain.ErrDemotionForbidden) {
		t.Fatalf("same-space hoist error = %v, want ErrDemotionForbidden", err)
	}
	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextChild, sibling, admin, req); !errors.Is(err, domain.ErrInvalidHoistTarget) {
		t.Fatalf("non-ancestor hoist error = %v, want ErrInvalidHoistTarget", err)
	}
	badReq := req
	badReq.GlobalAnchorID = ""
	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextChild, nextAncestor, admin, badReq); !errors.Is(err, domain.ErrInvalidHoistTarget) {
		t.Fatalf("malformed hoist request error = %v, want ErrInvalidHoistTarget", err)
	}
	missingEntity := req
	missingEntity.CanonicalEntityID = "person:missing"
	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextChild, nextAncestor, admin, missingEntity); !errors.Is(err, domain.ErrInvalidMention) {
		t.Fatalf("missing entity error = %v, want ErrInvalidMention", err)
	}
	missingClaim := req
	missingClaim.SelectedClaimIDs = []string{"claim-does-not-exist"}
	if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, nextChild, nextAncestor, admin, missingClaim); !errors.Is(err, domain.ErrInvalidClaim) {
		t.Fatalf("missing claim error = %v, want ErrInvalidClaim", err)
	}
}

func TestSplitLeafSpace_TombstonesTravelWithTargetsZeroResurrection(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/residential", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/commercial", newModePtr(domain.AgentModeAutopilot), false)
	rootLayer := sfRootLayer(t)
	ancestors := []domain.OntologyLayer{rootLayer}
	srcOnto := domain.ResolveEffectiveOntology(ancestors, domain.NewOntologyLayer(), nil, "")

	src := sfNewState(t, "/general")
	ledger := src.Ledger
	ledger, err := domain.AppendObservation(ledger, domain.Observation{
		ID: "obs-res", SpacePath: "/general", SourceID: "src-res",
		SourceKind: domain.SourceDirectRecord, Excerpt: "住宅观察", Seq: 5, Author: admin,
	})
	if err != nil {
		t.Fatalf("append obs-res: %v", err)
	}
	ledger, err = domain.AppendObservation(ledger, domain.Observation{
		ID: "obs-com", SpacePath: "/general", SourceID: "src-com",
		SourceKind: domain.SourceDirectRecord, Excerpt: "商业谣言源", Seq: 6, Author: admin,
	})
	if err != nil {
		t.Fatalf("append obs-com: %v", err)
	}
	ledger, err = domain.AppendObservation(ledger, domain.Observation{
		ID: "obs-com2", SpacePath: "/general", SourceID: "src-com2",
		SourceKind: domain.SourceDirectRecord, Excerpt: "商业第二条谣言", Seq: 6, Author: admin,
	})
	if err != nil {
		t.Fatalf("append obs-com2: %v", err)
	}
	mentions := []domain.ScopedMention{
		{ID: "property:west_res", ObsID: "obs-res", EntityKind: "property", SurfaceText: "西区住宅", Seq: 5},
		{ID: "property:west_com", ObsID: "obs-com", EntityKind: "property", SurfaceText: "西区商业", Seq: 6},
		{ID: "property:rumor_prop", ObsID: "obs-com", EntityKind: "property", SurfaceText: "商业物业", Seq: 6},
		{ID: "property:rumor_alias", ObsID: "obs-com", EntityKind: "property", SurfaceText: "商业物业别名", Seq: 6},
		{ID: "property:rumor_prop2", ObsID: "obs-com2", EntityKind: "property", SurfaceText: "商业二号物业", Seq: 6},
	}
	for _, mention := range mentions {
		ledger, err = domain.RegisterMention(ledger, srcOnto, mention)
		if err != nil {
			t.Fatalf("register mention %s: %v", mention.ID, err)
		}
	}
	claims := []domain.Claim{
		{ID: "claim-rumor", ObsID: "obs-com", Predicate: "rumor", ArgMentionIDs: []string{"property:rumor_prop"}, Polarity: domain.PolarityPositive, Seq: 6, Author: admin},
		{ID: "claim-rumor2", ObsID: "obs-com2", Predicate: "rumor", ArgMentionIDs: []string{"property:rumor_prop2"}, Polarity: domain.PolarityPositive, Seq: 6, Author: admin},
	}
	for _, claim := range claims {
		ledger, err = domain.AppendClaim(ledger, srcOnto, claim)
		if err != nil {
			t.Fatalf("append claim %s: %v", claim.ID, err)
		}
	}
	links := []domain.MentionLink{
		{ID: "link-shared", ObsID: "obs-res", LeftMentionID: "property:west_res", RightMentionID: "property:west_com", Kind: domain.MentionSameAs, Seq: 7, Author: admin},
		{ID: "link-weak", ObsID: "obs-res", LeftMentionID: "property:west_res", RightMentionID: "property:rumor_prop", Kind: domain.MentionPossiblySame, Seq: 8, Author: admin},
		{ID: "link-local", ObsID: "obs-com", LeftMentionID: "property:rumor_prop", RightMentionID: "property:rumor_alias", Kind: domain.MentionPossiblySame, Seq: 8, Author: admin},
	}
	for _, link := range links {
		ledger, err = domain.AppendMentionLink(ledger, link)
		if err != nil {
			t.Fatalf("append link %s: %v", link.ID, err)
		}
	}
	tombstones := []domain.Tombstone{
		{ID: "tb-rumor", TargetKind: domain.TargetClaim, TargetID: "claim-rumor", Reason: "商业谣言撤回", Seq: 9, Author: admin},
		{ID: "tb-z-rumor2", TargetKind: domain.TargetClaim, TargetID: "claim-rumor2", Reason: "临时撤回", Seq: 10, Author: admin},
		{ID: "tb-a-retract2", TargetKind: domain.TargetTombstone, TargetID: "tb-z-rumor2", Reason: "撤销撤回", Seq: 11, Author: admin},
	}
	for _, tombstone := range tombstones {
		ledger, err = domain.AppendTombstone(ledger, tombstone)
		if err != nil {
			t.Fatalf("append tombstone %s: %v", tombstone.ID, err)
		}
	}
	src.Ledger = ledger

	shared := sfNewState(t, "/")
	noticeMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-notice", SpacePath: "/", SourceID: "src-notice",
			SourceKind: domain.SourceDirectRecord, Excerpt: "公共公告", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "property:announced", ObsID: "obs-notice",
			EntityKind: "property", SurfaceText: "公告物业",
		}},
		Claims: []domain.Claim{{
			ID: "claim-notice", ObsID: "obs-notice", Predicate: "notice",
			ArgMentionIDs: []string{"property:announced", "shared"},
			Polarity:      domain.PolarityPositive, Author: admin,
		}},
	}
	shared, _ = sfApply(t, cat, ancestors, shared, admin, "公共公告", noticeMut)

	targets := map[string]domain.SpaceState{
		"/residential": sfNewState(t, "/residential"),
		"/commercial":  sfNewState(t, "/commercial"),
	}
	plan := domain.LeafSplitPlan{
		TargetSpacePaths: []string{"/residential", "/commercial"},
		RouteBySourceID:  map[string]string{"src-res": "/residential", "src-com": "/commercial", "src-com2": "/commercial"},
	}
	res, err := domain.SplitLeafSpace(cat, ancestors, src, targets, shared, admin, plan)
	if err != nil {
		t.Fatalf("SplitLeafSpace: %v", err)
	}
	residential := res.TargetStates["/residential"]
	commercial := res.TargetStates["/commercial"]
	if _, ok := residential.Ledger.Observations["obs-res"]; !ok {
		t.Fatal("residential missing obs-res")
	}
	if _, ok := residential.Ledger.Observations["obs-com"]; ok {
		t.Fatal("residential unexpectedly has obs-com")
	}
	if _, ok := commercial.Ledger.Observations["obs-com"]; !ok {
		t.Fatal("commercial missing obs-com")
	}
	if got := commercial.Ledger.Observations["obs-com"].SpacePath; got != "/commercial" {
		t.Fatalf("migrated observation SpacePath = %q, want /commercial", got)
	}
	if _, ok := commercial.Ledger.Tombstones["tb-rumor"]; !ok {
		t.Fatal("tombstone tb-rumor did not travel to /commercial")
	}
	if _, ok := residential.Ledger.Tombstones["tb-rumor"]; ok {
		t.Fatal("tombstone tb-rumor leaked to /residential")
	}
	if !slices.Contains(res.MovedTombstoneIDs, "tb-rumor") ||
		!slices.Contains(res.MovedTombstoneIDs, "tb-z-rumor2") ||
		!slices.Contains(res.MovedTombstoneIDs, "tb-a-retract2") {
		t.Fatalf("MovedTombstoneIDs = %v, want all three tombstones", res.MovedTombstoneIDs)
	}
	if !slices.Contains(res.PrunedWeakLinkIDs, "link-weak") {
		t.Fatalf("PrunedWeakLinkIDs = %v, want link-weak", res.PrunedWeakLinkIDs)
	}
	if _, ok := residential.Ledger.MentionLinks["link-weak"]; ok {
		t.Fatal("pruned weak link leaked to residential")
	}
	if _, ok := commercial.Ledger.MentionLinks["link-weak"]; ok {
		t.Fatal("pruned weak link leaked to commercial")
	}
	if _, ok := commercial.Ledger.MentionLinks["link-local"]; !ok {
		t.Fatal("same-target link-local missing from commercial")
	}
	if _, ok := residential.Ledger.MentionLinks["link-shared"]; ok {
		t.Fatal("cross-target SAME_AS link should live only in shared ancestor")
	}
	if len(res.HoistedAnchors) != 1 || !strings.HasPrefix(res.HoistedAnchors[0], "anchor:split:") {
		t.Fatalf("HoistedAnchors = %v, want one anchor:split anchor", res.HoistedAnchors)
	}
	anchor := res.HoistedAnchors[0]
	sharedMention, ok := res.SharedAncestor.Ledger.Mentions[anchor]
	if !ok || sharedMention.HoistedAnchor != anchor {
		t.Fatalf("shared ancestor missing hoisted anchor mention %q: %+v", anchor, res.SharedAncestor.Ledger.Mentions)
	}
	if got := residential.Ledger.Mentions["property:west_res"].HoistedAnchor; got != anchor {
		t.Fatalf("residential mention anchor = %q, want %q", got, anchor)
	}
	if got := commercial.Ledger.Mentions["property:west_com"].HoistedAnchor; got != anchor {
		t.Fatalf("commercial mention anchor = %q, want %q", got, anchor)
	}
	if _, ok := sfFindBaselineFact(residential.InheritedBaseline, "notice", "property:announced", "shared"); !ok {
		t.Fatalf("residential baseline not refreshed from shared ancestor: %+v", residential.InheritedBaseline)
	}
	if _, ok := sfFindBaselineFact(commercial.InheritedBaseline, "notice", "property:announced", "shared"); !ok {
		t.Fatalf("commercial baseline not refreshed from shared ancestor: %+v", commercial.InheritedBaseline)
	}
	if commercial.NextSeq < 12 {
		t.Fatalf("commercial NextSeq = %d, want >= 12 after tombstone seq 11", commercial.NextSeq)
	}
	if residential.NextSeq < 6 {
		t.Fatalf("residential NextSeq = %d, want >= 6 after obs seq 5", residential.NextSeq)
	}
	onto := domain.ResolveEffectiveOntology(ancestors, commercial.Ontology, nil, "")
	snap, err := domain.EvaluateSpace(onto, domain.EffectiveBaselineFacts(commercial), commercial.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate commercial: %v", err)
	}
	if got := domain.QueryFactStatus(snap, "rumor", "property:rumor_prop").Status; got != domain.StatusWithdrawn {
		t.Fatalf("withdrawn rumor status = %s, want WITHDRAWN (zero resurrection)", got)
	}
	if got := domain.QueryFactStatus(snap, "rumor", "property:rumor_prop2").Status; got != domain.StatusSupported {
		t.Fatalf("nested retracted-then-restored rumor status = %s, want SUPPORTED", got)
	}
}

func TestSymlink_WriteThroughGuardDesensitizedProjectionAndUnlinkRetract(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	for _, path := range []string{"/china", "/china/pudong", "/china/other", "/overseas", "/overseas/sg", "/overseas/ro"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	layer := sfRootLayer(t)
	var err error
	layer, err = domain.UpsertPrincipleCard(layer, admin, domain.PrincipleCard{
		ID: "principle-symlink", Title: "软链接投影",
		AllowedPurposes: []string{"symlink_projection"},
		MaxTier:         domain.SensitivityNamedIdentity,
		Lifecycle:       domain.PrincipleApproved, ApprovedByUser: admin.IdentityID,
	})
	if err != nil {
		t.Fatalf("UpsertPrincipleCard: %v", err)
	}

	host := sfNewState(t, "/china/pudong")
	host.Ontology = layer.Clone()
	hostMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-host", SpacePath: "/china/pudong", SourceID: "src-host",
			SourceKind: domain.SourceDirectRecord, Excerpt: "境内主空间证据", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-host", EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{
			{
				ID: "claim-note", ObsID: "obs-host", Predicate: "public_note",
				ArgMentionIDs: []string{"person:zhang", "safe"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
			{
				ID: "claim-pref", ObsID: "obs-host", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "vegetarian"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
			{
				ID: "claim-private", ObsID: "obs-host", Predicate: "private_call",
				ArgMentionIDs: []string{"person:zhang", "secret"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
		},
	}
	host, _ = sfApply(t, cat, nil, host, admin, "主空间证据", hostMut)

	linkDef := domain.SymlinkDef{
		LinkID: "link-zhang", ViaSpacePath: "/overseas/sg", HostSpacePath: "/china/pudong",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note", "prefers"}, Epoch: 1,
	}
	if _, err := domain.RegisterSymlink(cat, agentPrincipal("agent:extractor", "user:alice"), linkDef); !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent RegisterSymlink error = %v, want ErrGovernanceHumanOnly", err)
	}
	cat, err = domain.RegisterSymlink(cat, admin, linkDef)
	if err != nil {
		t.Fatalf("RegisterSymlink: %v", err)
	}
	if _, err := domain.RegisterSymlink(cat, admin, linkDef); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("duplicate RegisterSymlink error = %v, want ErrInvalidSymlink", err)
	}
	if _, err := domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
		LinkID: "link-bad", ViaSpacePath: "/overseas/sg", HostSpacePath: "/china/pudong",
		EntityID: "person:other", Mode: domain.SymlinkMode("BAD"),
	}); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("malformed mode error = %v, want ErrInvalidSymlink", err)
	}
	if _, err := domain.ResolveWriteThroughTarget(cat, "/overseas/sg", "link-missing", 1, admin); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("unknown link error = %v, want ErrInvalidSymlink", err)
	}
	if _, err := domain.ResolveWriteThroughTarget(cat, "/overseas/sg", "link-zhang", 99, admin); !errors.Is(err, domain.ErrStaleSymlinkEpoch) {
		t.Fatalf("stale epoch error = %v, want ErrStaleSymlinkEpoch", err)
	}
	resolved, err := domain.ResolveWriteThroughTarget(cat, "/overseas/sg", "link-zhang", 1, admin)
	if err != nil || resolved.HostSpacePath != "/china/pudong" || resolved.Mode != domain.SymlinkRW {
		t.Fatalf("ResolveWriteThroughTarget valid = %+v, err=%v", resolved, err)
	}
	if _, err := domain.ResolveWriteThroughTarget(cat, "/overseas/sg", "link-zhang", 1, userPrincipal("user:bob")); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("unauthorized write-through error = %v, want ErrPermissionDenied", err)
	}

	roDef := domain.SymlinkDef{
		LinkID: "link-ro", ViaSpacePath: "/overseas/ro", HostSpacePath: "/china/other",
		EntityID: "person:other", Mode: domain.SymlinkRO, Epoch: 1,
	}
	cat, err = domain.RegisterSymlink(cat, admin, roDef)
	if err != nil {
		t.Fatalf("RegisterSymlink RO: %v", err)
	}
	if _, err := domain.ResolveWriteThroughTarget(cat, "/overseas/ro", "link-ro", 1, admin); !errors.Is(err, domain.ErrSymlinkReadOnly) {
		t.Fatalf("RO write-through error = %v, want ErrSymlinkReadOnly", err)
	}

	hostOnto := domain.ResolveEffectiveOntology(nil, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-zhang"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	if _, ok := sfFindBaselineFact(facts, "public_note", "person:zhang", "safe"); !ok {
		t.Fatalf("projection missing whitelisted public_note: %+v", facts)
	}
	if _, ok := sfFindBaselineFact(facts, "prefers", "person:zhang", "vegetarian"); !ok {
		t.Fatalf("projection missing whitelisted principle-permitted prefers: %+v", facts)
	}
	if _, ok := sfFindBaselineFact(facts, "private_call", "person:zhang", "secret"); ok {
		t.Fatalf("projection leaked private_call: %+v", facts)
	}
	defaultLink := cat.Symlinks["link-zhang"]
	defaultLink.AllowedPredicates = nil
	defaultFacts, err := domain.BuildSymlinkProjection(hostOnto, host, defaultLink)
	if err != nil {
		t.Fatalf("BuildSymlinkProjection default: %v", err)
	}
	if len(defaultFacts) != 1 || defaultFacts[0].Predicate != "public_note" {
		t.Fatalf("default projection = %+v, want only PublicBaseline public_note", defaultFacts)
	}
	strictLink := defaultLink
	strictLink.AllowedPredicates = []string{"prefers"}
	noPrincipleOnto := domain.ResolveEffectiveOntology(nil, sfRootLayer(t), nil, "")
	strictFacts, err := domain.BuildSymlinkProjection(noPrincipleOnto, host, strictLink)
	if err != nil {
		t.Fatalf("BuildSymlinkProjection no principle: %v", err)
	}
	if len(strictFacts) != 0 {
		t.Fatalf("non-public whitelisted predicate passed without principle card: %+v", strictFacts)
	}
	inactive := defaultLink
	inactive.Active = false
	if _, err := domain.BuildSymlinkProjection(hostOnto, host, inactive); !errors.Is(err, domain.ErrStaleSymlinkEpoch) {
		t.Fatalf("inactive projection error = %v, want ErrStaleSymlinkEpoch", err)
	}

	via := sfNewState(t, "/overseas/sg")
	via.Ontology = layer.Clone()
	via = domain.ApplySymlinkProjection(via, "link-zhang", facts)
	if _, ok := via.SymlinkProjections["link-zhang"]; !ok {
		t.Fatal("ApplySymlinkProjection did not store facts")
	}
	viaOnto := domain.ResolveEffectiveOntology(nil, via.Ontology, nil, "")
	snap, err := domain.EvaluateSpace(viaOnto, domain.EffectiveBaselineFacts(via), via.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate via after projection: %v", err)
	}
	if got := domain.QueryFactStatus(snap, "vip", "person:zhang").Status; got != domain.StatusSupported {
		t.Fatalf("via derived vip status = %s, want SUPPORTED", got)
	}
	if got := domain.QueryFactStatus(snap, "private_call", "person:zhang", "secret").Status; got != domain.StatusUnknown {
		t.Fatalf("via leaked private_call status = %s, want UNKNOWN", got)
	}
	via.Receipts = map[string]domain.JudgmentReceipt{
		"receipt-1": {
			ID: "receipt-1", Summary: "基于软链接投影的判断",
			DependedFactKeys: []string{domain.CanonicalFactKey("vip", []string{"person:zhang"})},
		},
	}
	if _, _, _, err := domain.UnlinkSymlink(cat, viaOnto, via, agentPrincipal("agent:extractor", "user:alice"), "link-zhang"); !errors.Is(err, domain.ErrGovernanceHumanOnly) {
		t.Fatalf("agent UnlinkSymlink error = %v, want ErrGovernanceHumanOnly", err)
	}
	if _, _, _, err := domain.UnlinkSymlink(cat, viaOnto, via, admin, "link-missing"); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("unknown UnlinkSymlink error = %v, want ErrInvalidSymlink", err)
	}
	if _, _, _, err := domain.UnlinkSymlink(cat, viaOnto, via, userPrincipal("user:bob"), "link-zhang"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("unauthorized UnlinkSymlink error = %v, want ErrPermissionDenied", err)
	}
	nextCat, nextVia, flagged, err := domain.UnlinkSymlink(cat, viaOnto, via, admin, "link-zhang")
	if err != nil {
		t.Fatalf("UnlinkSymlink: %v", err)
	}
	if nextCat.Symlinks["link-zhang"].Active || nextCat.Symlinks["link-zhang"].Epoch != 2 {
		t.Fatalf("unlinked symlink state = %+v, want inactive epoch 2", nextCat.Symlinks["link-zhang"])
	}
	if _, ok := nextVia.SymlinkProjections["link-zhang"]; ok {
		t.Fatal("UnlinkSymlink did not clear projection")
	}
	if !slices.Contains(flagged, "receipt-1") {
		t.Fatalf("UnlinkSymlink flagged = %v, want receipt-1", flagged)
	}
	if !nextVia.Receipts["receipt-1"].NeedsReview || nextVia.Receipts["receipt-1"].ReviewReason == "" {
		t.Fatalf("receipt not flagged for review: %+v", nextVia.Receipts["receipt-1"])
	}
	afterSnap, err := domain.EvaluateSpace(viaOnto, domain.EffectiveBaselineFacts(nextVia), nextVia.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate via after unlink: %v", err)
	}
	if got := domain.QueryFactStatus(afterSnap, "vip", "person:zhang").Status; got != domain.StatusUnknown {
		t.Fatalf("via vip after unlink = %s, want UNKNOWN", got)
	}
	if _, err := domain.ResolveWriteThroughTarget(nextCat, "/overseas/sg", "link-zhang", 2, admin); !errors.Is(err, domain.ErrStaleSymlinkEpoch) {
		t.Fatalf("unlinked write-through error = %v, want ErrStaleSymlinkEpoch", err)
	}
	cleared := domain.ApplySymlinkProjection(nextVia, "link-zhang", nil)
	if len(cleared.SymlinkProjections) != 0 {
		t.Fatalf("ApplySymlinkProjection nil did not clear: %+v", cleared.SymlinkProjections)
	}
}

func TestSpaceFlow_Adversarial(t *testing.T) {
	t.Parallel()
	admin := userPrincipal("user:admin")

	t.Run("nested_symlink_rejected", func(t *testing.T) {
		t.Parallel()
		cat := mustBootstrap(t, admin.IdentityID)
		for _, path := range []string{"/chain-a", "/chain-b", "/chain-c"} {
			cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
		}
		cat, err := domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
			LinkID: "link-a", HostSpacePath: "/chain-a", ViaSpacePath: "/chain-b",
			EntityID: "person:chain", Mode: domain.SymlinkRW,
		})
		if err != nil {
			t.Fatalf("register first symlink: %v", err)
		}
		if _, err := domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
			LinkID: "link-b", HostSpacePath: "/chain-b", ViaSpacePath: "/chain-c",
			EntityID: "person:chain", Mode: domain.SymlinkRW,
		}); !errors.Is(err, domain.ErrInvalidSymlink) {
			t.Fatalf("chained symlink error = %v, want ErrInvalidSymlink", err)
		}
	})

	t.Run("redirect_and_dissolve_symlink_after_hoist", func(t *testing.T) {
		t.Parallel()
		cat := mustBootstrap(t, admin.IdentityID)
		for _, path := range []string{"/china", "/china/pudong", "/overseas", "/overseas/sg"} {
			cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
		}
		cat, err := domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
			LinkID: "link-zhang", HostSpacePath: "/china/pudong", ViaSpacePath: "/overseas/sg",
			EntityID: "person:zhang", Mode: domain.SymlinkRW,
		})
		if err != nil {
			t.Fatalf("register symlink: %v", err)
		}
		redirected := domain.RedirectSymlinksAfterHoist(cat, "/china/pudong", "/china", "person:zhang", "anchor:zhang")
		got := redirected.Symlinks["link-zhang"]
		if !got.Active || got.HostSpacePath != "/china" || got.EntityID != "anchor:zhang" || got.Epoch != 2 {
			t.Fatalf("redirected symlink = %+v, want active /china anchor epoch 2", got)
		}
		dissolved := domain.RedirectSymlinksAfterHoist(cat, "/china/pudong", "/", "person:zhang", "anchor:zhang")
		got = dissolved.Symlinks["link-zhang"]
		if got.Active || got.Epoch != 2 {
			t.Fatalf("dissolved symlink = %+v, want inactive epoch 2", got)
		}
	})

	t.Run("agent_hoist_review_required_and_read_only", func(t *testing.T) {
		t.Parallel()
		cat, aliceAdmin := gov013BaseCatalog(t)
		cat = mustCreateSpace(t, cat, aliceAdmin, "/team", newModePtr(domain.AgentModeReviewRequired), false)
		cat = mustCreateSpace(t, cat, aliceAdmin, "/team/sub", newModePtr(domain.AgentModeAutopilot), false)
		cat = mustCreateSpace(t, cat, aliceAdmin, "/team/ro", newModePtr(domain.AgentModeReadOnly), false)
		layers := []domain.OntologyLayer{sfRootLayer(t)}
		child := sfSeedHoistChild(t, cat, layers, "/team/sub", aliceAdmin)
		parent := sfNewState(t, "/team")
		agent := agentPrincipal("agent:extractor", "user:alice")
		req := domain.HoistEntityReq{
			CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
			SelectedClaimIDs: []string{"claim-public"}, Summary: "待审上提摘要",
		}
		nextChild, nextParent, res, err := domain.PlanAndApplyHoist(cat, layers, child, parent, agent, req)
		if err != nil {
			t.Fatalf("agent review-required hoist: %v", err)
		}
		if res.Outcome != domain.OutcomeQueuedForReview || res.AncestorPending == nil {
			t.Fatalf("agent review-required result = %+v, want queued with pending", res)
		}
		if res.AncestorPending.FromSpace != "/team/sub" || nextParent.PendingQueue[0].FromSpace != "/team/sub" {
			t.Fatalf("queued hoist from_space = %q/%q, want /team/sub", res.AncestorPending.FromSpace, nextParent.PendingQueue[0].FromSpace)
		}
		if len(nextParent.PendingQueue) != 1 || len(nextParent.Ledger.Observations) != 0 || len(nextParent.Ledger.Claims) != 0 {
			t.Fatalf("queued ancestor state leaked ledger facts: %+v", nextParent)
		}
		if got := nextChild.Ledger.Mentions["person:zhang"].HoistedAnchor; got != "" {
			t.Fatalf("queued hoist mutated child HoistedAnchor = %q", got)
		}
		if len(res.ExportedFacts) != 0 {
			t.Fatalf("queued hoist exported facts: %+v", res.ExportedFacts)
		}
		roChild := sfSeedHoistChild(t, cat, layers, "/team/ro", aliceAdmin)
		if _, _, _, err := domain.PlanAndApplyHoist(cat, layers, roChild, parent, agent, req); !errors.Is(err, domain.ErrAgentModeReadOnly) {
			t.Fatalf("agent READ_ONLY child hoist error = %v, want ErrAgentModeReadOnly", err)
		}
	})

	t.Run("invalid_split_plans", func(t *testing.T) {
		t.Parallel()
		cat, actor := gov013BaseCatalog(t)
		rootLayer := sfRootLayer(t)
		ancestors := []domain.OntologyLayer{rootLayer}
		src := sfNewState(t, "/general")
		ledger, err := domain.AppendObservation(src.Ledger, domain.Observation{
			ID: "obs-s1", SpacePath: "/general", SourceID: "s1",
			SourceKind: domain.SourceDirectRecord, Excerpt: "拆分源", Seq: 1, Author: actor,
		})
		if err != nil {
			t.Fatalf("append split source obs: %v", err)
		}
		src.Ledger = ledger
		newTargets := func() map[string]domain.SpaceState {
			return map[string]domain.SpaceState{
				"/res-a": sfNewState(t, "/res-a"),
				"/res-b": sfNewState(t, "/res-b"),
			}
		}
		if _, err := domain.SplitLeafSpace(cat, ancestors, src, newTargets(), sfNewState(t, "/"), agentPrincipal("agent:extractor", "user:alice"), domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/res-a", "/res-b"}, RouteBySourceID: map[string]string{"s1": "/res-a"},
		}); !errors.Is(err, domain.ErrGovernanceHumanOnly) {
			t.Fatalf("agent split error = %v, want ErrGovernanceHumanOnly", err)
		}
		depLedger, err := domain.AppendObservation(src.Ledger, domain.Observation{
			ID: "obs-dep-bulletin", SpacePath: "/general", SourceID: "s2",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "跨目标引用",
			CitesObsIDs: []string{"obs-s1"}, Seq: 2, Author: actor,
		})
		if err != nil {
			t.Fatalf("append dependent split source obs: %v", err)
		}
		depSrc := src
		depSrc.Ledger = depLedger
		cases := []struct {
			name   string
			src    domain.SpaceState
			target map[string]domain.SpaceState
			shared domain.SpaceState
			plan   domain.LeafSplitPlan
		}{
			{
				name: "cross_destination_evidence_dependency", src: depSrc, target: newTargets(), shared: sfNewState(t, "/"),
				plan: domain.LeafSplitPlan{
					TargetSpacePaths: []string{"/res-a", "/res-b"},
					RouteBySourceID:  map[string]string{"s1": "/res-a", "s2": "/res-b"},
				},
			},
			{
				name: "fewer_than_two_targets", src: src, target: map[string]domain.SpaceState{"/res-a": sfNewState(t, "/res-a")},
				shared: sfNewState(t, "/"),
				plan:   domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a"}, DefaultTarget: "/res-a"},
			},
			{
				name: "duplicate_target", src: src, target: newTargets(), shared: sfNewState(t, "/"),
				plan: domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-a"}, DefaultTarget: "/res-a"},
			},
			{
				name: "missing_target_state", src: src, target: map[string]domain.SpaceState{"/res-a": sfNewState(t, "/res-a")},
				shared: sfNewState(t, "/"),
				plan:   domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-b"}, DefaultTarget: "/res-a"},
			},
			{
				name: "route_to_non_target", src: src, target: newTargets(), shared: sfNewState(t, "/"),
				plan: domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-b"}, RouteBySourceID: map[string]string{"s1": "/other"}},
			},
			{
				name: "default_to_non_target", src: src, target: newTargets(), shared: sfNewState(t, "/"),
				plan: domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-b"}, DefaultTarget: "/other"},
			},
			{
				name: "shared_ancestor_does_not_cover", src: src, target: newTargets(), shared: sfNewState(t, "/res-a"),
				plan: domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-b"}, DefaultTarget: "/res-a"},
			},
			{
				name: "unmapped_source", src: src, target: newTargets(), shared: sfNewState(t, "/"),
				plan: domain.LeafSplitPlan{TargetSpacePaths: []string{"/res-a", "/res-b"}},
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := domain.SplitLeafSpace(cat, ancestors, tc.src, tc.target, tc.shared, actor, tc.plan); !errors.Is(err, domain.ErrInvalidSplitPlan) {
					t.Fatalf("split error = %v, want ErrInvalidSplitPlan", err)
				}
			})
		}
	})
}

func TestHoist_SourceACLRequiredBeforeReadingEvidence(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/sales", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/vault", newModePtr(domain.AgentModeAutopilot), true)
	cat = mustGrant(t, cat, admin, "/sales/vault", "user:vault_writer", domain.PermRead|domain.PermWrite)
	cat = mustGrant(t, cat, admin, "/sales", "user:vault_writer", domain.PermRead|domain.PermWrite)
	cat = mustGrant(t, cat, admin, "/sales", "user:destination_editor", domain.PermRead|domain.PermWrite)
	layers := []domain.OntologyLayer{sfRootLayer(t)}
	writer := userPrincipal("user:vault_writer")
	child := sfSeedHoistChild(t, cat, layers, "/sales/vault", writer)
	ancestor := sfNewState(t, "/sales")
	req := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
		SelectedClaimIDs: []string{"claim-public"}, Summary: "来源权限校验",
	}
	if _, _, _, err := domain.PlanAndApplyHoist(
		cat, layers, child, ancestor, userPrincipal("user:destination_editor"), req,
	); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("destination-only editor hoist error = %v, want ErrPermissionDenied", err)
	}
	_, nextAncestor, res, err := domain.PlanAndApplyHoist(cat, layers, child, ancestor, writer, req)
	if err != nil {
		t.Fatalf("source writer hoist: %v", err)
	}
	if res.Outcome != domain.OutcomeCommitted || len(nextAncestor.Ledger.Claims) != 1 {
		t.Fatalf("source writer hoist result = %+v claims=%+v", res, nextAncestor.Ledger.Claims)
	}
}

func TestHoist_PreservesInterveningAncestorBaseline(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/sales", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong/branch", newModePtr(domain.AgentModeAutopilot), false)
	layers := []domain.OntologyLayer{sfRootLayer(t)}
	pudong := sfNewState(t, "/sales/pudong")
	officeMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-office", SpacePath: "/sales/pudong", SourceID: "src-office",
			SourceKind: domain.SourceDirectRecord, Excerpt: "浦东办公时间", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "property:office", ObsID: "obs-office", EntityKind: "property", SurfaceText: "浦东办公室",
		}},
		Claims: []domain.Claim{{
			ID: "claim-office", ObsID: "obs-office", Predicate: "notice",
			ArgMentionIDs: []string{"property:office", "09:00-18:00"},
			Polarity:      domain.PolarityPositive, Author: admin,
		}},
	}
	pudong, _ = sfApply(t, cat, layers, pudong, admin, "办公时间", officeMut)
	pudongFacts, err := domain.BuildChildBaselineSnapshot(layers, pudong)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot(pudong): %v", err)
	}
	if fact, ok := sfFindBaselineFact(pudongFacts, "notice", "property:office", "09:00-18:00"); !ok || fact.OriginSpace != "/sales/pudong" {
		t.Fatalf("pudong baseline fact = %+v ok=%v", fact, ok)
	}
	child := sfSeedHoistChild(t, cat, layers, "/sales/pudong/branch", admin)
	child.InheritedBaseline = pudongFacts
	ancestor := sfNewState(t, "/sales")
	req := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
		SelectedClaimIDs: []string{"claim-public"}, Summary: "跨级上提保留基线",
	}
	nextChild, _, _, err := domain.PlanAndApplyHoist(cat, layers, child, ancestor, admin, req)
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	if fact, ok := sfFindBaselineFact(nextChild.InheritedBaseline, "notice", "property:office", "09:00-18:00"); !ok || fact.OriginSpace != "/sales/pudong" {
		t.Fatalf("refresh dropped intervening baseline fact: %+v", nextChild.InheritedBaseline)
	}
	onto := domain.ResolveEffectiveOntology(layers, nextChild.Ontology, nil, "")
	snap, err := domain.EvaluateSpace(onto, domain.EffectiveBaselineFacts(nextChild), nextChild.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("EvaluateSpace: %v", err)
	}
	if got := domain.QueryFactStatus(snap, "notice", "property:office", "09:00-18:00").Status; got != domain.StatusSupported {
		t.Fatalf("office-hours status after hoist = %s, want SUPPORTED", got)
	}
}

func TestHoist_PreservesLocalRuleWithFixedLocalEntityID(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/sales", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", newModePtr(domain.AgentModeAutopilot), false)
	layer := sfRootLayer(t)
	layer = mustRegisterTerm(t, nil, layer, domain.TermDef{
		Name: "local_vip", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "person"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layer = mustRegisterRule(t, nil, layer, domain.RuleDef{
		ID: "local_fixed_entity_rule", MangleClause: "local_vip('person:zhang') :- private_call('person:zhang', Y).",
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	layers := []domain.OntologyLayer{layer}
	child := sfSeedHoistChild(t, cat, layers, "/sales/pudong", admin)
	eval := func(state domain.SpaceState) domain.EvalSnapshot {
		t.Helper()
		onto := domain.ResolveEffectiveOntology(layers, state.Ontology, nil, "")
		snap, err := domain.EvaluateSpace(onto, domain.EffectiveBaselineFacts(state), state.Ledger, domain.EvalOptions{})
		if err != nil {
			t.Fatalf("EvaluateSpace: %v", err)
		}
		return snap
	}
	if got := domain.QueryFactStatus(eval(child), "local_vip", "person:zhang").Status; got != domain.StatusSupported {
		t.Fatalf("local rule before hoist = %s, want SUPPORTED", got)
	}
	ancestor := sfNewState(t, "/sales")
	req := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
		SelectedClaimIDs: []string{"claim-public"}, Summary: "本地规则连续性",
	}
	nextChild, _, _, err := domain.PlanAndApplyHoist(cat, layers, child, ancestor, admin, req)
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	snap := eval(nextChild)
	if got := domain.QueryFactStatus(snap, "local_vip", "person:zhang").Status; got != domain.StatusSupported {
		t.Fatalf("local fixed-ID rule after hoist = %s, want SUPPORTED", got)
	}
	if got := domain.QueryFactStatus(snap, "private_call", "person:zhang", "secret").Status; got != domain.StatusSupported {
		t.Fatalf("private call local binding after hoist = %s, want SUPPORTED", got)
	}
	if got := domain.QueryFactStatus(snap, "vip", "anchor:client_zhang").Status; got != domain.StatusSupported {
		t.Fatalf("anchored vip after hoist = %s, want SUPPORTED", got)
	}
	if got := domain.QueryFactStatus(snap, "vip", "person:zhang").Status; got != domain.StatusSupported {
		t.Fatalf("local-alias vip after hoist = %s, want SUPPORTED", got)
	}
}

func TestHoist_RepeatedSelectionByCanonicalAnchor(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/sales", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", newModePtr(domain.AgentModeAutopilot), false)
	layers := []domain.OntologyLayer{sfRootLayer(t)}
	child := sfSeedHoistChild(t, cat, layers, "/sales/pudong", admin)
	ancestor := sfNewState(t, "/sales")
	first := domain.HoistEntityReq{
		CanonicalEntityID: "person:zhang", GlobalAnchorID: "anchor:client_zhang",
		Summary: "先只上提身份锚点",
	}
	nextChild, nextAncestor, res, err := domain.PlanAndApplyHoist(cat, layers, child, ancestor, admin, first)
	if err != nil {
		t.Fatalf("first hoist: %v", err)
	}
	if res.Outcome != domain.OutcomeCommitted {
		t.Fatalf("first hoist outcome = %+v", res)
	}
	mentions := domain.ResolveCanonicalMentions(nextChild.Ledger, 0)
	canonical := mentions.CanonicalByMention["person:zhang"]
	if canonical != first.GlobalAnchorID {
		t.Fatalf("canonical after first hoist = %q, want %q", canonical, first.GlobalAnchorID)
	}
	second := domain.HoistEntityReq{
		CanonicalEntityID: canonical, GlobalAnchorID: first.GlobalAnchorID,
		SelectedClaimIDs: []string{"claim-public"}, Summary: "第二次按锚点选择偏好",
	}
	nextChild2, nextAncestor2, res2, err := domain.PlanAndApplyHoist(cat, layers, nextChild, nextAncestor, admin, second)
	if err != nil {
		t.Fatalf("second hoist by canonical anchor: %v", err)
	}
	if res2.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second hoist outcome = %+v", res2)
	}
	if len(nextAncestor2.Ledger.Observations) != 2 || len(nextAncestor2.Ledger.Mentions) != 1 {
		t.Fatalf("ancestor rows after second hoist obs=%d mentions=%d", len(nextAncestor2.Ledger.Observations), len(nextAncestor2.Ledger.Mentions))
	}
	if _, ok := sfFindBaselineFact(nextChild2.InheritedBaseline, "prefers", first.GlobalAnchorID, "vegetarian"); !ok {
		t.Fatalf("second export missing anchored preference: %+v", nextChild2.InheritedBaseline)
	}
}

func TestSplitLeafSpace_CatalogLeafAndNearestCommonAncestor(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	for _, path := range []string{"/property", "/property/residential", "/property/commercial"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	rootLayer := sfRootLayer(t)
	ancestors := []domain.OntologyLayer{rootLayer}
	src := sfNewState(t, "/general")
	ledger, err := domain.AppendObservation(src.Ledger, domain.Observation{
		ID: "obs-split", SpacePath: "/general", SourceID: "src-split",
		SourceKind: domain.SourceDirectRecord, Excerpt: "目录与最近公共祖先校验", Seq: 1, Author: admin,
	})
	if err != nil {
		t.Fatalf("append source obs: %v", err)
	}
	src.Ledger = ledger
	leafTargets := func() map[string]domain.SpaceState {
		return map[string]domain.SpaceState{
			"/property/residential": sfNewState(t, "/property/residential"),
			"/property/commercial":  sfNewState(t, "/property/commercial"),
		}
	}
	cases := []struct {
		name    string
		targets map[string]domain.SpaceState
		shared  domain.SpaceState
		plan    domain.LeafSplitPlan
	}{
		{
			name: "target_missing_from_catalog",
			targets: map[string]domain.SpaceState{
				"/property/residential": sfNewState(t, "/property/residential"),
				"/ghost":                sfNewState(t, "/ghost"),
			},
			shared: sfNewState(t, "/"),
			plan:   domain.LeafSplitPlan{TargetSpacePaths: []string{"/property/residential", "/ghost"}, RouteBySourceID: map[string]string{"src-split": "/property/residential"}},
		},
		{
			name: "target_is_intermediate_directory",
			targets: map[string]domain.SpaceState{
				"/property":             sfNewState(t, "/property"),
				"/property/residential": sfNewState(t, "/property/residential"),
			},
			shared: sfNewState(t, "/"),
			plan:   domain.LeafSplitPlan{TargetSpacePaths: []string{"/property", "/property/residential"}, RouteBySourceID: map[string]string{"src-split": "/property"}},
		},
		{
			name: "target_state_path_mismatch",
			targets: map[string]domain.SpaceState{
				"/property/residential": sfNewState(t, "/property/commercial"),
				"/property/commercial":  sfNewState(t, "/property/commercial"),
			},
			shared: sfNewState(t, "/property"),
			plan:   domain.LeafSplitPlan{TargetSpacePaths: []string{"/property/residential", "/property/commercial"}, RouteBySourceID: map[string]string{"src-split": "/property/residential"}},
		},
		{
			name:    "shared_ancestor_above_lca",
			targets: leafTargets(),
			shared:  sfNewState(t, "/"),
			plan:    domain.LeafSplitPlan{TargetSpacePaths: []string{"/property/residential", "/property/commercial"}, RouteBySourceID: map[string]string{"src-split": "/property/residential"}},
		},
		{
			name:    "shared_ancestor_equals_target",
			targets: leafTargets(),
			shared:  sfNewState(t, "/property/residential"),
			plan:    domain.LeafSplitPlan{TargetSpacePaths: []string{"/property/residential", "/property/commercial"}, RouteBySourceID: map[string]string{"src-split": "/property/residential"}},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.SplitLeafSpace(cat, ancestors, src, tc.targets, tc.shared, admin, tc.plan); !errors.Is(err, domain.ErrInvalidSplitPlan) {
				t.Fatalf("split error = %v, want ErrInvalidSplitPlan", err)
			}
		})
	}
	valid, err := domain.SplitLeafSpace(cat, ancestors, src, leafTargets(), sfNewState(t, "/property"), admin, domain.LeafSplitPlan{
		TargetSpacePaths: []string{"/property/residential", "/property/commercial"},
		RouteBySourceID:  map[string]string{"src-split": "/property/residential"},
	})
	if err != nil {
		t.Fatalf("valid nearest-ancestor split: %v", err)
	}
	if valid.SharedAncestor.SpacePath != "/property" {
		t.Fatalf("shared ancestor = %q, want /property", valid.SharedAncestor.SpacePath)
	}
}

func TestSplitLeafSpace_FailsClosedOnDestinationIDCollision(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/residential", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/commercial", newModePtr(domain.AgentModeAutopilot), false)
	ancestors := []domain.OntologyLayer{sfRootLayer(t)}
	src := sfNewState(t, "/general")
	ledger, err := domain.AppendObservation(src.Ledger, domain.Observation{
		ID: "obs-dup", SpacePath: "/general", SourceID: "src-res",
		SourceKind: domain.SourceDirectRecord, Excerpt: "source version", Seq: 1, Author: admin,
	})
	if err != nil {
		t.Fatalf("append source obs: %v", err)
	}
	src.Ledger = ledger
	targetRes := sfNewState(t, "/residential")
	targetLedger, err := domain.AppendObservation(targetRes.Ledger, domain.Observation{
		ID: "obs-dup", SpacePath: "/residential", SourceID: "src-existing",
		SourceKind: domain.SourceDirectRecord, Excerpt: "existing target version", Seq: 1, Author: admin,
	})
	if err != nil {
		t.Fatalf("append target obs: %v", err)
	}
	targetRes.Ledger = targetLedger
	targets := map[string]domain.SpaceState{
		"/residential": targetRes,
		"/commercial":  sfNewState(t, "/commercial"),
	}
	_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
		TargetSpacePaths: []string{"/residential", "/commercial"},
		RouteBySourceID:  map[string]string{"src-res": "/residential"},
	})
	if !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("split collision error = %v, want ErrConflictingID", err)
	}
	if got := targets["/residential"].Ledger.Observations["obs-dup"].Excerpt; got != "existing target version" {
		t.Fatalf("target observation overwritten on failure: %q", got)
	}
}

func TestSplitLeafSpace_RejectsUnsafeEvidenceDependencies(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	cat = mustCreateSpace(t, cat, admin, "/residential", newModePtr(domain.AgentModeAutopilot), false)
	cat = mustCreateSpace(t, cat, admin, "/commercial", newModePtr(domain.AgentModeAutopilot), false)
	rootLayer := sfRootLayer(t)
	ancestors := []domain.OntologyLayer{rootLayer}
	srcOnto := domain.ResolveEffectiveOntology(ancestors, domain.NewOntologyLayer(), nil, "")

	t.Run("cross_destination_citation_rejected_without_copy", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-res", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "住宅源记录", Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-res: %v", err)
		}
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-bulletin", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "商业公告引用住宅记录",
			CitesObsIDs: []string{"obs-res"}, Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-bulletin: %v", err)
		}
		src.Ledger = ledger
		targets := map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}
		_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-res": "/residential", "src-com": "/commercial"},
		})
		if !errors.Is(err, domain.ErrInvalidSplitPlan) {
			t.Fatalf("cross-destination citation error = %v, want ErrInvalidSplitPlan", err)
		}
		for destPath, dest := range targets {
			if len(dest.Ledger.Observations) != 0 {
				t.Fatalf("%s target mutated on rejected split: %+v", destPath, dest.Ledger.Observations)
			}
		}
	})

	t.Run("cross_destination_link_support_rejected_without_copy", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-res", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "住宅提及记录", Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-res: %v", err)
		}
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-com", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceDirectRecord, Excerpt: "商业核验记录", Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-com: %v", err)
		}
		for _, id := range []string{"property:a", "property:b"} {
			ledger, err = domain.RegisterMention(ledger, srcOnto, domain.ScopedMention{
				ID: id, ObsID: "obs-res", EntityKind: "property", SurfaceText: id, Seq: 1,
			})
			if err != nil {
				t.Fatalf("register mention %s: %v", id, err)
			}
		}
		ledger, err = domain.AppendMentionLink(ledger, domain.MentionLink{
			ID: "link-cross-support", ObsID: "obs-com",
			LeftMentionID: "property:a", RightMentionID: "property:b",
			Kind: domain.MentionSameAs, Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append cross-support link: %v", err)
		}
		src.Ledger = ledger
		targets := map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}
		_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-res": "/residential", "src-com": "/commercial"},
		})
		if !errors.Is(err, domain.ErrInvalidSplitPlan) {
			t.Fatalf("cross-destination link support error = %v, want ErrInvalidSplitPlan", err)
		}
		if _, ok := targets["/residential"].Ledger.Observations["obs-com"]; ok {
			t.Fatal("link support observation copied into residential on rejected split")
		}
	})

	t.Run("unresolved_citation_cannot_bind_destination_row", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger, err := domain.AppendObservation(src.Ledger, domain.Observation{
			ID: "obs-bulletin", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "等待后续导入的引用",
			CitesObsIDs: []string{"record-17"}, Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-bulletin: %v", err)
		}
		src.Ledger = ledger
		targetCommercial := sfNewState(t, "/commercial")
		targetLedger, err := domain.AppendObservation(targetCommercial.Ledger, domain.Observation{
			ID: "record-17", SpacePath: "/commercial", SourceID: "src-unrelated",
			SourceKind: domain.SourceDirectRecord, Excerpt: "无关目标记录", Seq: 3, Author: admin,
		})
		if err != nil {
			t.Fatalf("append target record-17: %v", err)
		}
		targetCommercial.Ledger = targetLedger
		targets := map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  targetCommercial,
		}
		_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-com": "/commercial"},
		})
		if !errors.Is(err, domain.ErrInvalidSplitPlan) {
			t.Fatalf("unresolved citation binding target row error = %v, want ErrInvalidSplitPlan", err)
		}
		if got := targets["/commercial"].Ledger.Observations["record-17"].Excerpt; got != "无关目标记录" {
			t.Fatalf("target record overwritten on failure: %q", got)
		}
	})

	t.Run("unresolved_citation_absent_from_target_stays_ungrounded", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger, err := domain.AppendObservation(src.Ledger, domain.Observation{
			ID: "obs-bulletin", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "等待后续导入的引用",
			CitesObsIDs: []string{"record-17"}, Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-bulletin: %v", err)
		}
		src.Ledger = ledger
		res, err := domain.SplitLeafSpace(cat, ancestors, src, map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-com": "/commercial"},
		})
		if err != nil {
			t.Fatalf("split with ungrounded missing citation: %v", err)
		}
		commercial := res.TargetStates["/commercial"]
		if got := domain.ResolveIndependentRoots(commercial.Ledger, "obs-bulletin", 10); got != nil {
			t.Fatalf("unresolved citation became grounded: %v", got)
		}
	})

	t.Run("unresolved_link_support_cannot_bind_destination_row", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-res", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "住宅提及记录", Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-res: %v", err)
		}
		for _, id := range []string{"property:a", "property:b"} {
			ledger, err = domain.RegisterMention(ledger, srcOnto, domain.ScopedMention{
				ID: id, ObsID: "obs-res", EntityKind: "property", SurfaceText: id, Seq: 1,
			})
			if err != nil {
				t.Fatalf("register mention %s: %v", id, err)
			}
		}
		ledger, err = domain.AppendMentionLink(ledger, domain.MentionLink{
			ID: "link-missing-support", ObsID: "record-17",
			LeftMentionID: "property:a", RightMentionID: "property:b",
			Kind: domain.MentionSameAs, Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append missing-support link: %v", err)
		}
		src.Ledger = ledger
		targetResidential := sfNewState(t, "/residential")
		targetLedger, err := domain.AppendObservation(targetResidential.Ledger, domain.Observation{
			ID: "record-17", SpacePath: "/residential", SourceID: "src-unrelated",
			SourceKind: domain.SourceDirectRecord, Excerpt: "无关住宅记录", Seq: 3, Author: admin,
		})
		if err != nil {
			t.Fatalf("append target record-17: %v", err)
		}
		targetResidential.Ledger = targetLedger
		targets := map[string]domain.SpaceState{
			"/residential": targetResidential,
			"/commercial":  sfNewState(t, "/commercial"),
		}
		_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-res": "/residential"},
		})
		if !errors.Is(err, domain.ErrInvalidSplitPlan) {
			t.Fatalf("unresolved link support binding target row error = %v, want ErrInvalidSplitPlan", err)
		}
	})

	t.Run("same_record_sequence_mismatch_rejected", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-support", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceDirectRecord, Excerpt: "同一来源记录", Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-support: %v", err)
		}
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-bulletin", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "依赖记录",
			CitesObsIDs: []string{"obs-support"}, Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-bulletin: %v", err)
		}
		src.Ledger = ledger
		targetCommercial := sfNewState(t, "/commercial")
		targetLedger, err := domain.AppendObservation(targetCommercial.Ledger, domain.Observation{
			ID: "obs-support", SpacePath: "/commercial", SourceID: "src-com",
			SourceKind: domain.SourceDirectRecord, Excerpt: "同一来源记录", Seq: 3, Author: admin,
		})
		if err != nil {
			t.Fatalf("append existing target obs-support: %v", err)
		}
		targetCommercial.Ledger = targetLedger
		targets := map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  targetCommercial,
		}
		_, err = domain.SplitLeafSpace(cat, ancestors, src, targets, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-com": "/commercial"},
		})
		if !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("sequence mismatch error = %v, want ErrConflictingID", err)
		}
		if got := targets["/commercial"].Ledger.Observations["obs-support"].Seq; got != 3 {
			t.Fatalf("target sequence changed on failed split: %d, want 3", got)
		}
	})

	t.Run("post_split_next_seq_exceeds_all_migrated_sequences", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-support", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceDirectRecord, Excerpt: "晚到证据", Seq: 7, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-support: %v", err)
		}
		src.Ledger = ledger
		res, err := domain.SplitLeafSpace(cat, ancestors, src, map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-com": "/commercial"},
		})
		if err != nil {
			t.Fatalf("SplitLeafSpace late evidence: %v", err)
		}
		commercial := res.TargetStates["/commercial"]
		if commercial.NextSeq <= 7 {
			t.Fatalf("commercial NextSeq = %d, want > 7", commercial.NextSeq)
		}
		next, _, err := domain.ApplySpaceMutation(cat, ancestors, commercial, admin, "", "split 后写入", domain.WriteMutation{
			Observations: []domain.Observation{{
				ID: "obs-after", SpacePath: "/commercial", SourceID: "src-after",
				SourceKind: domain.SourceDirectRecord, Excerpt: "split 后新记录", Author: admin,
			}},
		})
		if err != nil {
			t.Fatalf("ApplySpaceMutation after split: %v", err)
		}
		if got := next.Ledger.Observations["obs-after"].Seq; got <= 7 {
			t.Fatalf("post-split observation seq = %d, want > 7", got)
		}
	})

	t.Run("fenced_vault_dependency_fails_closed_without_leak", func(t *testing.T) {
		t.Parallel()
		fencedCat, fencedAdmin := gov013BaseCatalog(t)
		fencedCat = mustCreateSpace(t, fencedCat, fencedAdmin, "/residential", newModePtr(domain.AgentModeAutopilot), true)
		fencedCat = mustCreateSpace(t, fencedCat, fencedAdmin, "/commercial", newModePtr(domain.AgentModeAutopilot), false)
		fencedCat = mustGrant(t, fencedCat, fencedAdmin, "/commercial", "user:commercial_reader", domain.PermRead)
		reader := userPrincipal("user:commercial_reader")
		if perm, err := domain.EffectivePermissions(fencedCat, reader, "/residential"); err != nil || perm.Has(domain.PermRead) {
			t.Fatalf("commercial reader residential perm = %v, err=%v, want no read", perm, err)
		}
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-interview", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "私人访谈原文", Seq: 1, Author: fencedAdmin,
		})
		if err != nil {
			t.Fatalf("append obs-interview: %v", err)
		}
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-bulletin", SpacePath: "/general", SourceID: "src-com",
			SourceKind: domain.SourceHearsayRepost, Excerpt: "商业公告",
			CitesObsIDs: []string{"obs-interview"}, Seq: 2, Author: fencedAdmin,
		})
		if err != nil {
			t.Fatalf("append obs-bulletin: %v", err)
		}
		src.Ledger = ledger
		targets := map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}
		_, err = domain.SplitLeafSpace(fencedCat, ancestors, src, targets, sfNewState(t, "/"), fencedAdmin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-res": "/residential", "src-com": "/commercial"},
		})
		if !errors.Is(err, domain.ErrInvalidSplitPlan) {
			t.Fatalf("fenced dependency split error = %v, want ErrInvalidSplitPlan", err)
		}
		if _, ok := targets["/commercial"].Ledger.Observations["obs-interview"]; ok {
			t.Fatal("private interview raw excerpt copied into commercial ledger")
		}
	})

	t.Run("same_destination_support_retraction_governs_link", func(t *testing.T) {
		t.Parallel()
		src := sfNewState(t, "/general")
		ledger := src.Ledger
		var err error
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-res", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "住宅提及记录", Seq: 1, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-res: %v", err)
		}
		ledger, err = domain.AppendObservation(ledger, domain.Observation{
			ID: "obs-verify", SpacePath: "/general", SourceID: "src-res",
			SourceKind: domain.SourceDirectRecord, Excerpt: "住宅核验记录", Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append obs-verify: %v", err)
		}
		for _, id := range []string{"property:a", "property:b"} {
			ledger, err = domain.RegisterMention(ledger, srcOnto, domain.ScopedMention{
				ID: id, ObsID: "obs-res", EntityKind: "property", SurfaceText: id, Seq: 1,
			})
			if err != nil {
				t.Fatalf("register mention %s: %v", id, err)
			}
		}
		ledger, err = domain.AppendMentionLink(ledger, domain.MentionLink{
			ID: "link-same-dest", ObsID: "obs-verify",
			LeftMentionID: "property:a", RightMentionID: "property:b",
			Kind: domain.MentionSameAs, Seq: 2, Author: admin,
		})
		if err != nil {
			t.Fatalf("append same-destination link: %v", err)
		}
		src.Ledger = ledger
		res, err := domain.SplitLeafSpace(cat, ancestors, src, map[string]domain.SpaceState{
			"/residential": sfNewState(t, "/residential"),
			"/commercial":  sfNewState(t, "/commercial"),
		}, sfNewState(t, "/"), admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/residential", "/commercial"},
			RouteBySourceID:  map[string]string{"src-res": "/residential"},
		})
		if err != nil {
			t.Fatalf("same-destination support split: %v", err)
		}
		residential := res.TargetStates["/residential"]
		if !domain.IsMentionLinkActive(residential.Ledger, "link-same-dest", 2) {
			t.Fatal("same-destination link inactive after split")
		}
		retracted, _, err := domain.ApplySpaceMutation(cat, ancestors, residential, admin, "", "撤回核验记录", domain.WriteMutation{
			Tombstones: []domain.Tombstone{{
				ID: "tb-verify", TargetKind: domain.TargetObservation, TargetID: "obs-verify",
				Reason: "核验记录撤回", Author: admin,
			}},
		})
		if err != nil {
			t.Fatalf("retract split support observation: %v", err)
		}
		if domain.IsMentionLinkActive(retracted.Ledger, "link-same-dest", 3) {
			t.Fatal("same-destination link still active after support retraction")
		}
	})
}

func TestSymlink_SingleHostFanoutAndGuards(t *testing.T) {
	t.Parallel()
	admin := userPrincipal("user:admin")
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/other", "/sub-a", "/sub-b", "/sub-c", "/sub-d"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	link := domain.SymlinkDef{
		LinkID: "link-fanout-1", HostSpacePath: "/host", ViaSpacePath: "/sub-a",
		EntityID: "person:shared", Mode: domain.SymlinkRW, Epoch: 1,
	}
	cat, err := domain.RegisterSymlink(cat, admin, link)
	if err != nil {
		t.Fatalf("register first subscriber: %v", err)
	}
	fanout := link
	fanout.LinkID = "link-fanout-2"
	fanout.ViaSpacePath = "/sub-b"
	cat, err = domain.RegisterSymlink(cat, admin, fanout)
	if err != nil {
		t.Fatalf("single-host fanout to second subscriber: %v", err)
	}
	duplicate := link
	duplicate.LinkID = "link-duplicate"
	duplicate.ViaSpacePath = "/sub-b"
	if _, err := domain.RegisterSymlink(cat, admin, duplicate); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("duplicate mount error = %v, want ErrInvalidSymlink", err)
	}
	competing := link
	competing.LinkID = "link-competing"
	competing.HostSpacePath = "/other"
	competing.ViaSpacePath = "/sub-c"
	if _, err := domain.RegisterSymlink(cat, admin, competing); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("competing host error = %v, want ErrInvalidSymlink", err)
	}
	chain := link
	chain.LinkID = "link-chain"
	chain.HostSpacePath = "/sub-a"
	chain.ViaSpacePath = "/sub-d"
	if _, err := domain.RegisterSymlink(cat, admin, chain); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("relay chain error = %v, want ErrInvalidSymlink", err)
	}
}

func TestSymlink_ProjectionPolicyClassifiesActualPayload(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	for _, path := range []string{"/china", "/china/pudong", "/overseas", "/overseas/sg"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	layer := sfRootLayer(t)
	var err error
	layer, err = domain.UpsertPrincipleCard(layer, admin, domain.PrincipleCard{
		ID: "principle-anon-only", Title: "仅匿名布尔投影",
		AllowedPurposes: []string{"symlink_projection"},
		MaxTier:         domain.SensitivityAnonymousBool,
		Lifecycle:       domain.PrincipleApproved, ApprovedByUser: admin.IdentityID,
	})
	if err != nil {
		t.Fatalf("UpsertPrincipleCard: %v", err)
	}
	host := sfNewState(t, "/china/pudong")
	host.Ontology = layer.Clone()
	hostMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-host", SpacePath: "/china/pudong", SourceID: "src-host",
			SourceKind: domain.SourceDirectRecord, Excerpt: "主空间投影负载", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-host", EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{
			{
				ID: "claim-note", ObsID: "obs-host", Predicate: "public_note",
				ArgMentionIDs: []string{"person:zhang", "safe"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
			{
				ID: "claim-pref", ObsID: "obs-host", Predicate: "prefers",
				ArgMentionIDs: []string{"person:zhang", "vegetarian"},
				Polarity:      domain.PolarityPositive, Author: admin,
			},
		},
	}
	host, _ = sfApply(t, cat, nil, host, admin, "主空间证据", hostMut)
	cat, err = domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
		LinkID: "link-anon", HostSpacePath: "/china/pudong", ViaSpacePath: "/overseas/sg",
		EntityID: "person:zhang", Mode: domain.SymlinkRW,
		AllowedPredicates: []string{"public_note", "prefers"}, Epoch: 1,
	})
	if err != nil {
		t.Fatalf("RegisterSymlink: %v", err)
	}
	hostOnto := domain.ResolveEffectiveOntology(nil, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-anon"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	if _, ok := sfFindBaselineFact(facts, "prefers", "person:zhang", "vegetarian"); ok {
		t.Fatalf("anonymous-only policy emitted full named tuple: %+v", facts)
	}
	if _, ok := sfFindBaselineFact(facts, "public_note", "person:zhang", "safe"); !ok {
		t.Fatalf("public baseline projection missing: %+v", facts)
	}
}

func TestSymlink_MountedFactNotRepublishedAsNativeBaseline(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	for _, path := range []string{"/china", "/china/pudong", "/overseas", "/overseas/sg"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	layer := sfRootLayer(t)
	host := sfNewState(t, "/china/pudong")
	host.Ontology = layer.Clone()
	hostMut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs-host", SpacePath: "/china/pudong", SourceID: "src-host",
			SourceKind: domain.SourceDirectRecord, Excerpt: "主空间公共事实", Author: admin,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs-host", EntityKind: "person", SurfaceText: "张三",
		}},
		Claims: []domain.Claim{{
			ID: "claim-note", ObsID: "obs-host", Predicate: "public_note",
			ArgMentionIDs: []string{"person:zhang", "safe"},
			Polarity:      domain.PolarityPositive, Author: admin,
		}},
	}
	host, _ = sfApply(t, cat, nil, host, admin, "主空间证据", hostMut)
	cat, err := domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
		LinkID: "link-projected", HostSpacePath: "/china/pudong", ViaSpacePath: "/overseas/sg",
		EntityID: "person:zhang", Mode: domain.SymlinkRW, Epoch: 1,
	})
	if err != nil {
		t.Fatalf("RegisterSymlink: %v", err)
	}
	hostOnto := domain.ResolveEffectiveOntology(nil, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-projected"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	if _, ok := sfFindBaselineFact(facts, "public_note", "person:zhang", "safe"); !ok {
		t.Fatalf("host projection missing public_note: %+v", facts)
	}
	via := sfNewState(t, "/overseas/sg")
	via.Ontology = layer.Clone()
	via = domain.ApplySymlinkProjection(via, "link-projected", facts)
	snapshot, err := domain.BuildChildBaselineSnapshot([]domain.OntologyLayer{layer}, via)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot(via): %v", err)
	}
	if fact, ok := sfFindBaselineFact(snapshot, "public_note", "person:zhang", "safe"); ok {
		t.Fatalf("mounted projection republished as native baseline: %+v", fact)
	}
	viaOnto := domain.ResolveEffectiveOntology([]domain.OntologyLayer{layer}, via.Ontology, nil, "")
	snap, err := domain.EvaluateSpace(viaOnto, domain.EffectiveBaselineFacts(via), via.Ledger, domain.EvalOptions{})
	if err != nil {
		t.Fatalf("evaluate via: %v", err)
	}
	if got := domain.QueryFactStatus(snap, "public_note", "person:zhang", "safe").Status; got != domain.StatusSupported {
		t.Fatalf("mounted fact status for subscriber inference = %s, want SUPPORTED", got)
	}
}

func TestSymlink_ApprovedWriteThroughAndProjectionHardening(t *testing.T) {
	t.Parallel()
	cat, admin := gov013BaseCatalog(t)
	for _, path := range []string{"/china", "/china/pudong", "/overseas", "/overseas/sg"} {
		cat = mustCreateSpace(t, cat, admin, path, newModePtr(domain.AgentModeAutopilot), false)
	}
	cat.Symlinks["link-unapproved"] = domain.SymlinkDef{
		LinkID: "link-unapproved", HostSpacePath: "/china/pudong",
		ViaSpacePath: "/overseas/sg", EntityID: "person:zhang",
		Mode: domain.SymlinkRW, Active: true, Epoch: 1, ApprovedByUser: "",
	}
	if _, err := domain.ResolveWriteThroughTarget(
		cat, "/overseas/sg", "link-unapproved", 1, admin,
	); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("unapproved write-through error = %v, want ErrInvalidSymlink", err)
	}
	host := sfNewState(t, "/china/pudong")
	host.Ontology = sfRootLayer(t).Clone()
	hostOnto := domain.ResolveEffectiveOntology(nil, host.Ontology, nil, "")
	if _, err := domain.BuildSymlinkProjection(
		hostOnto, host, cat.Symlinks["link-unapproved"],
	); !errors.Is(err, domain.ErrInvalidSymlink) {
		t.Fatalf("unapproved projection error = %v, want ErrInvalidSymlink", err)
	}
	delete(cat.Symlinks, "link-unapproved")
	var err error
	cat, err = domain.RegisterSymlink(cat, admin, domain.SymlinkDef{
		LinkID: "link-approved", HostSpacePath: "/china/pudong",
		ViaSpacePath: "/overseas/sg", EntityID: "person:zhang",
		Mode: domain.SymlinkRW, AllowedPredicates: []string{"public_note"}, Epoch: 1,
	})
	if err != nil {
		t.Fatalf("RegisterSymlink: %v", err)
	}
	link, err := domain.ResolveWriteThroughTarget(cat, "/overseas/sg", "link-approved", 1, admin)
	if err != nil {
		t.Fatalf("ResolveWriteThroughTarget: %v", err)
	}
	if link.Epoch != 1 || link.ViaSpacePath != "/overseas/sg" || link.HostSpacePath != "/china/pudong" {
		t.Fatalf("resolved link = %+v", link)
	}
}
