package domain_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func ev011LedgerOntology() domain.EffectiveOntology {
	return domain.EffectiveOntology{
		Terms: map[string]domain.TermDef{
			"item": {
				Name: "item", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			},
			"person": {
				Name: "person", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
			},
			"located": {
				Name: "located", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
				Roles: []domain.RoleDef{
					{Name: "subject", EntityKind: "item"},
					{Name: "place", EntityKind: "string"},
				},
			},
			"received_money": {
				Name: "received_money", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleActive,
				Roles: []domain.RoleDef{
					{Name: "who", EntityKind: "person"},
					{Name: "what", EntityKind: "item"},
				},
			},
		},
	}
}

func ev011HumanPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
}

func ev011AgentPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:bot"}
}

func ev011MustStep(l domain.SpaceLedger, err error) domain.SpaceLedger {
	if err != nil {
		panic(err)
	}
	return l
}

func TestResolveIndependentRoots_ThreeOutletsOneWitnessAndCycleZero(t *testing.T) {
	t.Parallel()
	excerpt := "目击者说：“我亲眼看见黑衣男子把箱子放在 B1 寄存柜。”\n第二行。"
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_w1", SpacePath: "/general", SourceID: "witness-1",
		SourceKind: domain.SourceFirsthandWitness, Excerpt: excerpt, Seq: 1, Author: ev011HumanPrincipal(),
	}))
	outlets := []domain.Observation{
		{ID: "rep_newspaper", SpacePath: "/general", SourceID: "outlet-1", SourceKind: domain.SourceHearsayRepost,
			CitesObsIDs: []string{"obs_w1"}, Excerpt: "报纸头条：疑似同一箱子", Seq: 2, Author: ev011HumanPrincipal()},
		{ID: "rep_tv", SpacePath: "/general", SourceID: "outlet-2", SourceKind: domain.SourceHearsayRepost,
			CitesObsIDs: []string{"obs_w1"}, Excerpt: "电视报道：目击者称箱子在 B1", Seq: 3, Author: ev011HumanPrincipal()},
		{ID: "rep_web", SpacePath: "/general", SourceID: "outlet-3", SourceKind: domain.SourceHearsayRepost,
			CitesObsIDs: []string{"obs_w1"}, Excerpt: "网文转载：据目击者", Seq: 4, Author: ev011HumanPrincipal()},
	}
	for _, o := range outlets {
		l = ev011MustStep(domain.AppendObservation(l, o))
	}
	for _, o := range outlets {
		got := domain.ResolveIndependentRoots(l, o.ID, 0)
		if !slices.Equal(got, []string{"obs_w1"}) {
			t.Fatalf("roots(%s) = %v, want [obs_w1]", o.ID, got)
		}
	}
	if got := domain.ResolveIndependentRoots(l, "rep_newspaper", 1); got != nil {
		t.Fatalf("asOf 1 roots(rep_newspaper) = %v, want nil", got)
	}
	if got := domain.ResolveIndependentRoots(l, "rep_newspaper", 2); !slices.Equal(got, []string{"obs_w1"}) {
		t.Fatalf("asOf 2 roots(rep_newspaper) = %v, want [obs_w1]", got)
	}
	l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
		ID: "tb_w1", TargetKind: domain.TargetObservation, TargetID: "obs_w1",
		Reason: "witness recanted", Seq: 10, Author: ev011HumanPrincipal(),
	}))
	for _, o := range outlets {
		if got := domain.ResolveIndependentRoots(l, o.ID, 0); got != nil {
			t.Fatalf("after retraction roots(%s) = %v, want nil", o.ID, got)
		}
	}
	if got := l.Observations["obs_w1"].Excerpt; got != excerpt {
		t.Fatalf("immutable excerpt changed: %q", got)
	}
	if got := domain.ResolveIndependentRoots(l, "rep_newspaper", 9); !slices.Equal(got, []string{"obs_w1"}) {
		t.Fatalf("asOf 9 historical roots = %v, want [obs_w1]", got)
	}
	if got := domain.ResolveIndependentRoots(l, "rep_newspaper", 10); got != nil {
		t.Fatalf("asOf 10 roots = %v, want nil", got)
	}

	cycle := domain.NewSpaceLedger()
	cycle = ev011MustStep(domain.AppendObservation(cycle, domain.Observation{
		ID: "rep_a", SpacePath: "/general", SourceID: "outlet-a", SourceKind: domain.SourceHearsayRepost,
		CitesObsIDs: []string{"rep_b"}, Excerpt: "A 引用 B", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	cycle = ev011MustStep(domain.AppendObservation(cycle, domain.Observation{
		ID: "rep_b", SpacePath: "/general", SourceID: "outlet-b", SourceKind: domain.SourceHearsayRepost,
		CitesObsIDs: []string{"rep_a"}, Excerpt: "B 引用 A", Seq: 2, Author: ev011HumanPrincipal(),
	}))
	if got := domain.ResolveIndependentRoots(cycle, "rep_a", 0); got != nil {
		t.Fatalf("mutual cycle roots = %v, want nil", got)
	}
	if got := domain.ResolveIndependentRoots(cycle, "rep_b", 0); got != nil {
		t.Fatalf("mutual cycle roots = %v, want nil", got)
	}

	withRoot := domain.NewSpaceLedger()
	withRoot = ev011MustStep(domain.AppendObservation(withRoot, domain.Observation{
		ID: "obs_direct", SpacePath: "/general", SourceID: "cctv", SourceKind: domain.SourceDirectRecord,
		Excerpt: "监控记录", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	withRoot = ev011MustStep(domain.AppendObservation(withRoot, domain.Observation{
		ID: "rep_x", SpacePath: "/general", SourceID: "outlet-x", SourceKind: domain.SourceHearsayRepost,
		CitesObsIDs: []string{"rep_y"}, Excerpt: "X", Seq: 2, Author: ev011HumanPrincipal(),
	}))
	withRoot = ev011MustStep(domain.AppendObservation(withRoot, domain.Observation{
		ID: "rep_y", SpacePath: "/general", SourceID: "outlet-y", SourceKind: domain.SourceHearsayRepost,
		CitesObsIDs: []string{"rep_x", "obs_direct"}, Excerpt: "Y", Seq: 3, Author: ev011HumanPrincipal(),
	}))
	if got := domain.ResolveIndependentRoots(withRoot, "rep_x", 0); !slices.Equal(got, []string{"obs_direct"}) {
		t.Fatalf("cycle-with-root roots = %v, want [obs_direct]", got)
	}
	if got := domain.ResolveIndependentRoots(withRoot, "obs_direct", 0); !slices.Equal(got, []string{"obs_direct"}) {
		t.Fatalf("direct record roots = %v, want [obs_direct]", got)
	}
}

type ev011Signature struct {
	ActiveClaims   []string
	Obs2Roots      []string
	ResolutionJSON string
}

func ev011CaptureSignature(t *testing.T, l domain.SpaceLedger) ev011Signature {
	t.Helper()
	active := []string{}
	for _, id := range []string{"claim_1", "claim_2"} {
		if domain.IsClaimActive(l, id, 0) {
			active = append(active, id)
		}
	}
	res := domain.ResolveCanonicalMentions(l, 0)
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal resolution: %v", err)
	}
	return ev011Signature{
		ActiveClaims:   active,
		Obs2Roots:      domain.ResolveIndependentRoots(l, "obs_2", 0),
		ResolutionJSON: string(raw),
	}
}

func TestLedger_OutOfOrderArrivalCommutativity(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	ops := []struct {
		name  string
		apply func(domain.SpaceLedger) (domain.SpaceLedger, error)
	}{
		{"obs1", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendObservation(l, domain.Observation{
				ID: "obs_1", SpacePath: "/general", SourceID: "src-1", SourceKind: domain.SourceDirectRecord,
				Excerpt: "现场记录：黑色箱子在 B1。", Seq: 1, Author: ev011HumanPrincipal(),
			})
		}},
		{"obs2_repost", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendObservation(l, domain.Observation{
				ID: "obs_2", SpacePath: "/general", SourceID: "src-2", SourceKind: domain.SourceHearsayRepost,
				CitesObsIDs: []string{"obs_1"}, Excerpt: "转述：黑色箱子在 B1。", Seq: 2, Author: ev011HumanPrincipal(),
			})
		}},
		{"mention1", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.RegisterMention(l, onto, domain.ScopedMention{
				ID: "obs_1:black_box", ObsID: "obs_1", EntityKind: "item", SurfaceText: "黑色箱子",
				Seq: 3,
			})
		}},
		{"mention2", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.RegisterMention(l, onto, domain.ScopedMention{
				ID: "obs_2:black_box", ObsID: "obs_2", EntityKind: "item", SurfaceText: "黑色箱子",
				Seq: 4,
			})
		}},
		{"claim1", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendClaim(l, onto, domain.Claim{
				ID: "claim_1", ObsID: "obs_1", Predicate: "located",
				ArgMentionIDs: []string{"obs_1:black_box", "B1"}, Polarity: domain.PolarityPositive,
				Seq: 5, Author: ev011HumanPrincipal(),
			})
		}},
		{"claim2", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendClaim(l, onto, domain.Claim{
				ID: "claim_2", ObsID: "obs_1", Predicate: "located",
				ArgMentionIDs: []string{"obs_1:black_box", "B2"}, Polarity: domain.PolarityPositive,
				Seq: 6, Author: ev011HumanPrincipal(),
			})
		}},
		{"orphan_tombstone", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendTombstone(l, domain.Tombstone{
				ID: "tb_claim_2", TargetKind: domain.TargetClaim, TargetID: "claim_2",
				Reason: "retracted", Seq: 7, Author: ev011HumanPrincipal(),
			})
		}},
		{"same_as", func(l domain.SpaceLedger) (domain.SpaceLedger, error) {
			return domain.AppendMentionLink(l, domain.MentionLink{
				ID: "link_same", ObsID: "obs_1", LeftMentionID: "obs_1:black_box",
				RightMentionID: "obs_2:black_box", Kind: domain.MentionSameAs,
				Seq: 8, Author: ev011HumanPrincipal(),
			})
		}},
	}
	orders := [][]int{
		{0, 1, 2, 3, 4, 5, 6, 7},
		{7, 6, 5, 4, 3, 2, 1, 0},
		{6, 0, 2, 7, 4, 1, 3, 5},
		{3, 2, 1, 0, 7, 6, 5, 4},
		{7, 0, 6, 2, 4, 1, 3, 5},
		{5, 4, 6, 7, 1, 0, 3, 2},
	}
	var baseline ev011Signature
	var lastLedger domain.SpaceLedger
	for i, order := range orders {
		l := domain.NewSpaceLedger()
		for _, idx := range order {
			var err error
			l, err = ops[idx].apply(l)
			if err != nil {
				t.Fatalf("order %d op %s: %v", i, ops[idx].name, err)
			}
		}
		sig := ev011CaptureSignature(t, l)
		if i == 0 {
			baseline = sig
			lastLedger = l
			if !slices.Equal(sig.ActiveClaims, []string{"claim_1"}) {
				t.Fatalf("active claims = %v, want [claim_1]", sig.ActiveClaims)
			}
			if !slices.Equal(sig.Obs2Roots, []string{"obs_1"}) {
				t.Fatalf("obs_2 roots = %v, want [obs_1]", sig.Obs2Roots)
			}
		} else if !reflect.DeepEqual(sig, baseline) {
			t.Fatalf("order %d diverged:\n got=%+v\nwant=%+v", i, sig, baseline)
		}
	}
	var res domain.MentionResolution
	if err := json.Unmarshal([]byte(baseline.ResolutionJSON), &res); err != nil {
		t.Fatalf("unmarshal resolution: %v", err)
	}
	if res.CanonicalByMention["obs_2:black_box"] != "obs_1:black_box" {
		t.Fatalf("canonical merge = %q, want obs_1:black_box", res.CanonicalByMention["obs_2:black_box"])
	}
	if !slices.Equal(res.ClusterMembers["obs_1:black_box"], []string{"obs_1:black_box", "obs_2:black_box"}) {
		t.Fatalf("cluster members = %v", res.ClusterMembers["obs_1:black_box"])
	}
	if !domain.IsClaimActive(lastLedger, "claim_2", 6) || domain.IsClaimActive(lastLedger, "claim_2", 7) {
		t.Fatalf("historical claim_2 activity leaked across tombstone seq")
	}
	if domain.IsTombstoneEffective(lastLedger, "tb_claim_2", 6) || !domain.IsTombstoneEffective(lastLedger, "tb_claim_2", 7) {
		t.Fatalf("historical tombstone effectiveness incorrect")
	}
	if domain.IsObservationActive(lastLedger, "obs_2", 1) || !domain.IsObservationActive(lastLedger, "obs_2", 2) {
		t.Fatalf("observation asOf filtering incorrect")
	}
	if got := domain.ResolveIndependentRoots(lastLedger, "obs_2", 1); got != nil {
		t.Fatalf("future repost roots leaked: %v", got)
	}
	if got := domain.ResolveIndependentRoots(lastLedger, "obs_2", 2); !slices.Equal(got, []string{"obs_1"}) {
		t.Fatalf("asOf 2 repost roots = %v", got)
	}
	hist := domain.ResolveCanonicalMentions(lastLedger, 4)
	if hist.CanonicalByMention["obs_1:black_box"] != "obs_1:black_box" ||
		hist.CanonicalByMention["obs_2:black_box"] != "obs_2:black_box" ||
		len(hist.ClusterMembers) != 2 {
		t.Fatalf("asOf 4 mention resolution leaked future SAME_AS: %+v", hist)
	}
	hist3 := domain.ResolveCanonicalMentions(lastLedger, 3)
	if len(hist3.CanonicalByMention) != 1 || hist3.CanonicalByMention["obs_1:black_box"] != "obs_1:black_box" {
		t.Fatalf("asOf 3 mention resolution leaked future mention: %+v", hist3)
	}
}

func TestMentions_TwoBlackSuitcasesStayDistinctAndReversibleMerge(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_acc", SpacePath: "/general", SourceID: "accident-record",
		SourceKind: domain.SourceDirectRecord, Excerpt: "事故记录：现场有一只黑色箱子。",
		Seq: 1, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_lost", SpacePath: "/general", SourceID: "lost-and-found",
		SourceKind: domain.SourceDirectRecord, Excerpt: "失物登记：收到一只黑色箱子。",
		Seq: 2, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "obs_acc:black_box", ObsID: "obs_acc", EntityKind: "item", SurfaceText: "黑色的箱子", Seq: 3,
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "obs_lost:black_box", ObsID: "obs_lost", EntityKind: "item", SurfaceText: "黑色的箱子", Seq: 4,
	}))
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "link_possible", ObsID: "obs_acc", LeftMentionID: "obs_acc:black_box",
		RightMentionID: "obs_lost:black_box", Kind: domain.MentionPossiblySame,
		Seq: 5, Author: ev011HumanPrincipal(),
	}))
	res := domain.ResolveCanonicalMentions(l, 0)
	if res.CanonicalByMention["obs_acc:black_box"] != "obs_acc:black_box" ||
		res.CanonicalByMention["obs_lost:black_box"] != "obs_lost:black_box" ||
		len(res.ClusterMembers) != 2 {
		t.Fatalf("POSSIBLY_SAME merged suitcases: %+v", res)
	}
	wantPairs := [][2]string{{"obs_acc:black_box", "obs_lost:black_box"}}
	if !slices.Equal(res.PossiblySamePairs, wantPairs) {
		t.Fatalf("possibly same pairs = %v, want %v", res.PossiblySamePairs, wantPairs)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", res.Conflicts)
	}
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "link_same", ObsID: "obs_acc", LeftMentionID: "obs_acc:black_box",
		RightMentionID: "obs_lost:black_box", Kind: domain.MentionSameAs,
		Seq: 6, Author: ev011HumanPrincipal(),
	}))
	res = domain.ResolveCanonicalMentions(l, 0)
	if res.CanonicalByMention["obs_lost:black_box"] != "obs_acc:black_box" ||
		!slices.Equal(res.ClusterMembers["obs_acc:black_box"], []string{"obs_acc:black_box", "obs_lost:black_box"}) {
		t.Fatalf("SAME_AS did not merge: %+v", res)
	}
	l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
		ID: "tb_link_same", TargetKind: domain.TargetMentionLink, TargetID: "link_same",
		Reason: "wrong match", Seq: 7, Author: ev011HumanPrincipal(),
	}))
	res = domain.ResolveCanonicalMentions(l, 0)
	if res.CanonicalByMention["obs_acc:black_box"] != "obs_acc:black_box" ||
		res.CanonicalByMention["obs_lost:black_box"] != "obs_lost:black_box" ||
		len(res.ClusterMembers) != 2 || len(res.Conflicts) != 0 {
		t.Fatalf("retracting SAME_AS did not restore distinct entities: %+v", res)
	}
	if domain.IsMentionLinkActive(l, "link_same", 0) || !domain.IsMentionLinkActive(l, "link_same", 6) {
		t.Fatalf("mention link historical activity incorrect")
	}
	if !domain.IsMentionLinkActive(l, "link_possible", 0) {
		t.Fatalf("POSSIBLY_SAME link should remain active")
	}
}

func TestEvidenceLedger_Adversarial(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()

	t.Run("unregistered_scoped_mentions_never_collapse_to_empty", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
			ID: "claim_a", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"scope_a:box", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 2, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
			ID: "claim_b", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"scope_b:box", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 3, Author: ev011HumanPrincipal(),
		}))
		res := domain.ResolveCanonicalMentions(l, 0)
		if _, ok := res.CanonicalByMention[""]; ok {
			t.Fatalf("empty mention ID appeared in canonical map: %+v", res)
		}
		if res.CanonicalByMention["scope_a:box"] != "scope_a:box" ||
			res.CanonicalByMention["scope_b:box"] != "scope_b:box" {
			t.Fatalf("unregistered mentions collapsed: %+v", res)
		}
		for id, canonical := range res.CanonicalByMention {
			if id == "" || canonical == "" {
				t.Fatalf("empty ID/canonical leaked: %q -> %q", id, canonical)
			}
		}
		if !slices.Equal(res.ClusterMembers["scope_a:box"], []string{"scope_a:box"}) ||
			!slices.Equal(res.ClusterMembers["scope_b:box"], []string{"scope_b:box"}) {
			t.Fatalf("unexpected clusters: %+v", res.ClusterMembers)
		}
	})

	t.Run("triangle_conflict_reverts_independent_and_recovers", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		for i, id := range []string{"s:a", "s:b", "s:c"} {
			l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
				ID: id, ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
				Seq: uint64(2 + i),
			}))
		}
		l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
			ID: "l_ab", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:b",
			Kind: domain.MentionSameAs, Seq: 5, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
			ID: "l_bc", ObsID: "obs_1", LeftMentionID: "s:b", RightMentionID: "s:c",
			Kind: domain.MentionSameAs, Seq: 6, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
			ID: "l_ac", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:c",
			Kind: domain.MentionCannotLink, Seq: 7, Author: ev011HumanPrincipal(),
		}))
		res := domain.ResolveCanonicalMentions(l, 0)
		if len(res.Conflicts) != 1 {
			t.Fatalf("conflicts = %+v, want 1", res.Conflicts)
		}
		c := res.Conflicts[0]
		if !slices.Equal(c.Members, []string{"s:a", "s:b", "s:c"}) ||
			!slices.Equal(c.ViolatedLinkIDs, []string{"l_ac"}) {
			t.Fatalf("conflict = %+v", c)
		}
		for _, id := range []string{"s:a", "s:b", "s:c"} {
			if res.CanonicalByMention[id] != id {
				t.Fatalf("conflicting component %q canonical = %q, want itself", id, res.CanonicalByMention[id])
			}
		}
		l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
			ID: "tb_l_ab", TargetKind: domain.TargetMentionLink, TargetID: "l_ab",
			Reason: "wrong edge", Seq: 8, Author: ev011HumanPrincipal(),
		}))
		res = domain.ResolveCanonicalMentions(l, 0)
		if len(res.Conflicts) != 0 {
			t.Fatalf("conflict persisted after retraction: %+v", res.Conflicts)
		}
		if res.CanonicalByMention["s:a"] != "s:a" ||
			res.CanonicalByMention["s:b"] != "s:b" ||
			res.CanonicalByMention["s:c"] != "s:b" {
			t.Fatalf("post-recovery canonical = %+v", res.CanonicalByMention)
		}
		if !slices.Equal(res.ClusterMembers["s:b"], []string{"s:b", "s:c"}) {
			t.Fatalf("post-recovery clusters = %+v", res.ClusterMembers)
		}
	})

	t.Run("hoisted_anchor_preference_and_conflict", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: "s:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
			HoistedAnchor: "anchor_x", Seq: 2,
		}))
		l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: "s:b", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
			HoistedAnchor: "anchor_y", Seq: 3,
		}))
		l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
			ID: "l_ab", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:b",
			Kind: domain.MentionSameAs, Seq: 4, Author: ev011HumanPrincipal(),
		}))
		res := domain.ResolveCanonicalMentions(l, 0)
		if len(res.Conflicts) != 1 || !slices.Equal(res.Conflicts[0].Members, []string{"s:a", "s:b"}) {
			t.Fatalf("anchor conflict not reported: %+v", res.Conflicts)
		}
		if res.CanonicalByMention["s:a"] != "s:a" || res.CanonicalByMention["s:b"] != "s:b" {
			t.Fatalf("anchor conflict merged members: %+v", res.CanonicalByMention)
		}

		same := domain.NewSpaceLedger()
		same = ev011MustStep(domain.AppendObservation(same, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		same = ev011MustStep(domain.RegisterMention(same, onto, domain.ScopedMention{
			ID: "s:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
			HoistedAnchor: "anchor_shared", Seq: 2,
		}))
		same = ev011MustStep(domain.RegisterMention(same, onto, domain.ScopedMention{
			ID: "s:b", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
			HoistedAnchor: "anchor_shared", Seq: 3,
		}))
		same = ev011MustStep(domain.AppendMentionLink(same, domain.MentionLink{
			ID: "l_ab", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:b",
			Kind: domain.MentionSameAs, Seq: 4, Author: ev011HumanPrincipal(),
		}))
		res = domain.ResolveCanonicalMentions(same, 0)
		if len(res.Conflicts) != 0 ||
			res.CanonicalByMention["s:a"] != "anchor_shared" ||
			res.CanonicalByMention["s:b"] != "anchor_shared" ||
			!slices.Equal(res.ClusterMembers["anchor_shared"], []string{"s:a", "s:b"}) {
			t.Fatalf("shared hoisted anchor resolution = %+v", res)
		}
	})

	t.Run("tamper_rejected_and_idempotent_replay", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		obs := domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "原文不可篡改", Seq: 5, Author: ev011HumanPrincipal(),
		}
		l = ev011MustStep(domain.AppendObservation(l, obs))
		tampered := obs
		tampered.Excerpt = "被篡改的原文"
		tampered.Seq = 6
		if _, err := domain.AppendObservation(l, tampered); !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("tampered observation err = %v, want ErrConflictingID", err)
		}
		if l.Observations["obs_1"].Excerpt != "原文不可篡改" {
			t.Fatalf("original excerpt mutated: %q", l.Observations["obs_1"].Excerpt)
		}
		replay := obs
		replay.Seq = 99
		replayed, err := domain.AppendObservation(l, replay)
		if err != nil {
			t.Fatalf("idempotent replay error = %v", err)
		}
		if replayed.Observations["obs_1"].Seq != 5 {
			t.Fatalf("idempotent replay overwrote seq: %d", replayed.Observations["obs_1"].Seq)
		}
		m1 := domain.ScopedMention{ID: "obs_1:box", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2}
		l = ev011MustStep(domain.RegisterMention(l, onto, m1))
		mTampered := m1
		mTampered.EntityKind = "person"
		if _, err := domain.RegisterMention(l, onto, mTampered); !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("tampered mention err = %v, want ErrConflictingID", err)
		}
		c1 := domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 3, Author: ev011HumanPrincipal(),
		}
		l = ev011MustStep(domain.AppendClaim(l, onto, c1))
		cTampered := c1
		cTampered.Polarity = domain.PolarityNegative
		if _, err := domain.AppendClaim(l, onto, cTampered); !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("tampered claim err = %v, want ErrConflictingID", err)
		}
		link := domain.MentionLink{
			ID: "l_1", ObsID: "obs_1", LeftMentionID: "obs_1:box", RightMentionID: "obs_1:box",
			Kind: domain.MentionPossiblySame, Seq: 4, Author: ev011HumanPrincipal(),
		}
		l = ev011MustStep(domain.AppendMentionLink(l, link))
		linkTampered := link
		linkTampered.Kind = domain.MentionCannotLink
		if _, err := domain.AppendMentionLink(l, linkTampered); !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("tampered link err = %v, want ErrConflictingID", err)
		}
		tb := domain.Tombstone{
			ID: "tb_1", TargetKind: domain.TargetClaim, TargetID: "claim_1",
			Reason: "wrong", Seq: 7, Author: ev011HumanPrincipal(),
		}
		l = ev011MustStep(domain.AppendTombstone(l, tb))
		tbTampered := tb
		tbTampered.TargetID = "obs_1"
		if _, err := domain.AppendTombstone(l, tbTampered); !errors.Is(err, domain.ErrConflictingID) {
			t.Fatalf("tampered tombstone err = %v, want ErrConflictingID", err)
		}
	})

	t.Run("nested_retraction_restores_and_reretracts", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
			ID: "tb_1", TargetKind: domain.TargetClaim, TargetID: "claim_1",
			Reason: "first retraction", Seq: 3, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 2, Author: ev011HumanPrincipal(),
		}))
		if domain.IsClaimActive(l, "claim_1", 0) {
			t.Fatalf("orphan tombstone arriving first failed to retract claim")
		}
		if !domain.IsTombstoneEffective(l, "tb_1", 0) {
			t.Fatalf("tb_1 should be effective")
		}
		l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
			ID: "tb_2", TargetKind: domain.TargetTombstone, TargetID: "tb_1",
			Reason: "second retraction", Seq: 4, Author: ev011HumanPrincipal(),
		}))
		if domain.IsTombstoneEffective(l, "tb_1", 0) || !domain.IsClaimActive(l, "claim_1", 0) {
			t.Fatalf("retracting tombstone failed to restore claim")
		}
		l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
			ID: "tb_3", TargetKind: domain.TargetTombstone, TargetID: "tb_2",
			Reason: "third retraction", Seq: 5, Author: ev011HumanPrincipal(),
		}))
		if !domain.IsTombstoneEffective(l, "tb_1", 0) || domain.IsClaimActive(l, "claim_1", 0) {
			t.Fatalf("retracting second tombstone failed to re-retract claim")
		}
		if !domain.IsClaimActive(l, "claim_1", 4) || domain.IsClaimActive(l, "claim_1", 5) {
			t.Fatalf("historical nested retraction asOf incorrect")
		}
	})

	t.Run("observation_retraction_cascades_claims_and_links", func(t *testing.T) {
		l := domain.NewSpaceLedger()
		l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "证人原文", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: "obs_1:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子A", Seq: 2,
		}))
		l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: "obs_1:b", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子B", Seq: 3,
		}))
		l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"obs_1:a", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 4, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
			ID: "l_1", ObsID: "obs_1", LeftMentionID: "obs_1:a", RightMentionID: "obs_1:b",
			Kind: domain.MentionSameAs, Seq: 5, Author: ev011HumanPrincipal(),
		}))
		l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
			ID: "tb_obs", TargetKind: domain.TargetObservation, TargetID: "obs_1",
			Reason: "retracted witness", Seq: 6, Author: ev011HumanPrincipal(),
		}))
		if domain.IsObservationActive(l, "obs_1", 0) ||
			domain.IsClaimActive(l, "claim_1", 0) ||
			domain.IsMentionLinkActive(l, "l_1", 0) {
			t.Fatalf("observation retraction did not cascade")
		}
		if l.Observations["obs_1"].Excerpt != "证人原文" {
			t.Fatalf("excerpt lost after retraction: %q", l.Observations["obs_1"].Excerpt)
		}
		if !domain.IsClaimActive(l, "claim_1", 5) || !domain.IsMentionLinkActive(l, "l_1", 5) {
			t.Fatalf("historical activity before tombstone incorrect")
		}
	})

	t.Run("validation_sentinels", func(t *testing.T) {
		base := domain.NewSpaceLedger()
		base = ev011MustStep(domain.AppendObservation(base, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		base = ev011MustStep(domain.RegisterMention(base, onto, domain.ScopedMention{
			ID: "obs_1:box", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2,
		}))
		type errCase struct {
			name string
			run  func() error
			want error
		}
		cases := []errCase{
			{"obs_empty_excerpt", func() error {
				_, err := domain.AppendObservation(domain.NewSpaceLedger(), domain.Observation{
					ID: "o", SpacePath: "/general", SourceID: "s",
					SourceKind: domain.SourceDirectRecord, Excerpt: "   ", Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidObservation},
			{"obs_bad_kind", func() error {
				_, err := domain.AppendObservation(domain.NewSpaceLedger(), domain.Observation{
					ID: "o", SpacePath: "/general", SourceID: "s",
					SourceKind: domain.SourceKind("RUMOR"), Excerpt: "x", Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidObservation},
			{"obs_bad_path", func() error {
				_, err := domain.AppendObservation(domain.NewSpaceLedger(), domain.Observation{
					ID: "o", SpacePath: "/General/../x", SourceID: "s",
					SourceKind: domain.SourceDirectRecord, Excerpt: "x", Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidObservation},
			{"obs_bad_author", func() error {
				_, err := domain.AppendObservation(domain.NewSpaceLedger(), domain.Observation{
					ID: "o", SpacePath: "/general", SourceID: "s",
					SourceKind: domain.SourceDirectRecord, Excerpt: "x",
				})
				return err
			}, domain.ErrInvalidObservation},
			{"mention_bad_id", func() error {
				_, err := domain.RegisterMention(domain.NewSpaceLedger(), onto, domain.ScopedMention{
					ID: "no_scope", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
				})
				return err
			}, domain.ErrInvalidMention},
			{"mention_unknown_kind", func() error {
				_, err := domain.RegisterMention(base, onto, domain.ScopedMention{
					ID: "obs_1:car", ObsID: "obs_1", EntityKind: "vehicle", SurfaceText: "车",
				})
				return err
			}, domain.ErrInvalidMention},
			{"mention_empty_obs", func() error {
				_, err := domain.RegisterMention(base, onto, domain.ScopedMention{
					ID: "obs_1:box2", ObsID: "", EntityKind: "item", SurfaceText: "箱子",
				})
				return err
			}, domain.ErrInvalidMention},
			{"claim_unknown_predicate", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "missing",
					ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.PolarityPositive,
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_bad_arity", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "located",
					ArgMentionIDs: []string{"obs_1:box"}, Polarity: domain.PolarityPositive,
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_empty_scalar", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "located",
					ArgMentionIDs: []string{"obs_1:box", "  "}, Polarity: domain.PolarityPositive,
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_unscoped_entity", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "located",
					ArgMentionIDs: []string{"box", "B1"}, Polarity: domain.PolarityPositive,
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_mention_kind_mismatch", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "received_money",
					ArgMentionIDs: []string{"obs_1:box", "obs_1:box"}, Polarity: domain.PolarityPositive,
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_bad_polarity", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "located",
					ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.Polarity("MAYBE"),
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidClaim},
			{"claim_bad_author", func() error {
				_, err := domain.AppendClaim(base, onto, domain.Claim{
					ID: "c", ObsID: "obs_1", Predicate: "located",
					ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.PolarityPositive,
				})
				return err
			}, domain.ErrInvalidClaim},
			{"link_bad_kind", func() error {
				_, err := domain.AppendMentionLink(base, domain.MentionLink{
					ID: "l", ObsID: "obs_1", LeftMentionID: "obs_1:box", RightMentionID: "obs_1:box",
					Kind: domain.MentionLinkKind("UNKNOWN"), Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidMentionLink},
			{"link_bad_endpoint", func() error {
				_, err := domain.AppendMentionLink(base, domain.MentionLink{
					ID: "l", ObsID: "obs_1", LeftMentionID: "bad", RightMentionID: "obs_1:box",
					Kind: domain.MentionSameAs, Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidMentionLink},
			{"link_bad_author", func() error {
				_, err := domain.AppendMentionLink(base, domain.MentionLink{
					ID: "l", ObsID: "obs_1", LeftMentionID: "obs_1:box", RightMentionID: "obs_1:box",
					Kind: domain.MentionSameAs,
				})
				return err
			}, domain.ErrInvalidMentionLink},
			{"tombstone_bad_kind", func() error {
				_, err := domain.AppendTombstone(base, domain.Tombstone{
					ID: "tb", TargetKind: domain.TombstoneTargetKind("OTHER"), TargetID: "obs_1",
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidTombstone},
			{"tombstone_empty_target", func() error {
				_, err := domain.AppendTombstone(base, domain.Tombstone{
					ID: "tb", TargetKind: domain.TargetObservation, TargetID: "",
					Author: ev011HumanPrincipal(),
				})
				return err
			}, domain.ErrInvalidTombstone},
			{"tombstone_bad_author", func() error {
				_, err := domain.AppendTombstone(base, domain.Tombstone{
					ID: "tb", TargetKind: domain.TargetObservation, TargetID: "obs_1",
				})
				return err
			}, domain.ErrInvalidTombstone},
		}
		for _, tc := range cases {
			if err := tc.run(); !errors.Is(err, tc.want) {
				t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
			}
		}
		_ = ev011AgentPrincipal()
	})

	t.Run("clone_nil_map_and_slice_isolation", func(t *testing.T) {
		var zero domain.SpaceLedger
		cloned := zero.Clone()
		if cloned.Observations == nil || cloned.Mentions == nil || cloned.Claims == nil ||
			cloned.MentionLinks == nil || cloned.Tombstones == nil {
			t.Fatalf("Clone did not initialize all maps")
		}
		appended := ev011MustStep(domain.AppendObservation(zero, domain.Observation{
			ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
			CitesObsIDs: []string{"root_0"}, Excerpt: "原文", Seq: 1, Author: ev011HumanPrincipal(),
		}))
		if zero.Observations != nil {
			t.Fatalf("append mutated input ledger")
		}
		copyLedger := appended.Clone()
		obs := copyLedger.Observations["obs_1"]
		obs.CitesObsIDs[0] = "mutated"
		if appended.Observations["obs_1"].CitesObsIDs[0] != "root_0" {
			t.Fatalf("Clone aliased CitesObsIDs slice")
		}
	})
}

func TestEvidenceLedger_JSONWireShape(t *testing.T) {
	t.Parallel()
	obs := domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		CitesObsIDs: []string{"obs_0"}, Excerpt: "中文原文\n第二行", Seq: 1, Author: ev011HumanPrincipal(),
	}
	raw, err := json.Marshal(obs)
	if err != nil {
		t.Fatalf("marshal observation: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal observation: %v", err)
	}
	for _, key := range []string{"id", "space_path", "source_id", "source_kind", "cites_obs_ids", "excerpt", "seq", "author"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("observation JSON missing %q: %s", key, raw)
		}
	}
	if obj["excerpt"] != "中文原文\n第二行" {
		t.Fatalf("excerpt JSON = %v", obj["excerpt"])
	}
	claimRaw, err := json.Marshal(domain.Claim{
		ID: "c1", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"obs_1:box", "B1"}, Polarity: domain.PolarityPositive,
		Author: ev011HumanPrincipal(),
	})
	if err != nil {
		t.Fatalf("marshal claim: %v", err)
	}
	var claimObj map[string]any
	if err := json.Unmarshal(claimRaw, &claimObj); err != nil {
		t.Fatalf("unmarshal claim: %v", err)
	}
	for _, key := range []string{"id", "obs_id", "predicate", "arg_mention_ids", "polarity", "seq", "author"} {
		if _, ok := claimObj[key]; !ok {
			t.Fatalf("claim JSON missing %q: %s", key, claimRaw)
		}
	}
	ledgerRaw, err := json.Marshal(domain.SpaceLedger{MentionLinks: map[string]domain.MentionLink{}})
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	if string(ledgerRaw) != "{}" {
		t.Fatalf("empty ledger JSON = %s, want {}", ledgerRaw)
	}
}

func TestResolveCanonicalMentions_HistoricalAnchorCutoff(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "s:b", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 3,
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "s:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
		HoistedAnchor: "anchor_a", Seq: 10,
	}))
	l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
		ID: "claim_1", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"s:a", "B1"}, Polarity: domain.PolarityPositive,
		Seq: 2, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "l_ab", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:b",
		Kind: domain.MentionSameAs, Seq: 4, Author: ev011HumanPrincipal(),
	}))

	for _, asOf := range []uint64{5, 9} {
		res := domain.ResolveCanonicalMentions(l, asOf)
		if res.CanonicalByMention["s:a"] != "s:a" || res.CanonicalByMention["s:b"] != "s:a" {
			t.Fatalf("asOf %d leaked future hoisted anchor: %+v", asOf, res.CanonicalByMention)
		}
		if _, ok := res.ClusterMembers["anchor_a"]; ok {
			t.Fatalf("asOf %d produced future anchor cluster: %+v", asOf, res.ClusterMembers)
		}
		if !slices.Equal(res.ClusterMembers["s:a"], []string{"s:a", "s:b"}) {
			t.Fatalf("asOf %d clusters = %+v", asOf, res.ClusterMembers)
		}
	}
	res := domain.ResolveCanonicalMentions(l, 10)
	if res.CanonicalByMention["s:a"] != "anchor_a" || res.CanonicalByMention["s:b"] != "anchor_a" {
		t.Fatalf("asOf 10 did not adopt anchor: %+v", res.CanonicalByMention)
	}
	if !slices.Equal(res.ClusterMembers["anchor_a"], []string{"s:a", "s:b"}) {
		t.Fatalf("asOf 10 cluster = %+v", res.ClusterMembers)
	}
}

func TestEvidenceLedger_ColonDelimitedScalarLiteralNotMention(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "现场记录：箱子在 room:B1。", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "obs_1:box", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2,
	}))
	l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
		ID: "claim_1", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"obs_1:box", "room:B1"}, Polarity: domain.PolarityPositive,
		Seq: 3, Author: ev011HumanPrincipal(),
	}))
	assertScalarExcluded := func(t *testing.T, ledger domain.SpaceLedger) {
		t.Helper()
		res := domain.ResolveCanonicalMentions(ledger, 0)
		if _, ok := res.CanonicalByMention["room:B1"]; ok {
			t.Fatalf("scalar literal leaked into mentions: %+v", res.CanonicalByMention)
		}
		if _, ok := res.ClusterMembers["room:B1"]; ok {
			t.Fatalf("scalar literal leaked into clusters: %+v", res.ClusterMembers)
		}
		if len(res.CanonicalByMention) != 1 || res.CanonicalByMention["obs_1:box"] != "obs_1:box" {
			t.Fatalf("unexpected canonical mentions: %+v", res.CanonicalByMention)
		}
	}
	assertScalarExcluded(t, l)
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	var restored domain.SpaceLedger
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal ledger: %v", err)
	}
	if !slices.Equal(restored.Claims["claim_1"].ScalarArgIndexes, []int{1}) {
		t.Fatalf("scalar_arg_indexes not persisted: %+v", restored.Claims["claim_1"].ScalarArgIndexes)
	}
	if !slices.Equal(restored.Claims["claim_1"].ArgMentionIDs, []string{"obs_1:box", "room:B1"}) {
		t.Fatalf("claim args mutated across JSON: %v", restored.Claims["claim_1"].ArgMentionIDs)
	}
	assertScalarExcluded(t, restored)
}

func TestEvidenceLedger_RoleKindValidationOrderIndependent(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	base := domain.NewSpaceLedger()
	base = ev011MustStep(domain.AppendObservation(base, domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
	}))

	t.Run("mention_first_rejects_mismatched_claim", func(t *testing.T) {
		l := ev011MustStep(domain.RegisterMention(base, onto, domain.ScopedMention{
			ID: "s:person", ObsID: "obs_1", EntityKind: "person", SurfaceText: "D", Seq: 2,
		}))
		_, err := domain.AppendClaim(l, onto, domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"s:person", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 3, Author: ev011HumanPrincipal(),
		})
		if !errors.Is(err, domain.ErrInvalidClaim) {
			t.Fatalf("err = %v, want ErrInvalidClaim", err)
		}
	})

	t.Run("claim_first_rejects_mismatched_mention", func(t *testing.T) {
		l := ev011MustStep(domain.AppendClaim(base, onto, domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"s:person", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 2, Author: ev011HumanPrincipal(),
		}))
		_, err := domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: "s:person", ObsID: "obs_1", EntityKind: "person", SurfaceText: "D", Seq: 3,
		})
		if !errors.Is(err, domain.ErrInvalidMention) || !errors.Is(err, domain.ErrInvalidClaim) {
			t.Fatalf("err = %v, want both ErrInvalidMention and ErrInvalidClaim", err)
		}
	})

	t.Run("json_restored_claim_rejects_mismatched_mention", func(t *testing.T) {
		l := ev011MustStep(domain.AppendClaim(base, onto, domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"s:person", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 2, Author: ev011HumanPrincipal(),
		}))
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatalf("marshal ledger: %v", err)
		}
		var restored domain.SpaceLedger
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatalf("unmarshal ledger: %v", err)
		}
		_, err = domain.RegisterMention(restored, onto, domain.ScopedMention{
			ID: "s:person", ObsID: "obs_1", EntityKind: "person", SurfaceText: "D", Seq: 3,
		})
		if !errors.Is(err, domain.ErrInvalidMention) || !errors.Is(err, domain.ErrInvalidClaim) {
			t.Fatalf("err = %v, want both ErrInvalidMention and ErrInvalidClaim", err)
		}
	})

	t.Run("matching_kind_accepts_both_orders", func(t *testing.T) {
		mention := domain.ScopedMention{
			ID: "s:box", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2,
		}
		claim := domain.Claim{
			ID: "claim_1", ObsID: "obs_1", Predicate: "located",
			ArgMentionIDs: []string{"s:box", "B1"}, Polarity: domain.PolarityPositive,
			Seq: 3, Author: ev011HumanPrincipal(),
		}
		first := ev011MustStep(domain.RegisterMention(base, onto, mention))
		first = ev011MustStep(domain.AppendClaim(first, onto, claim))
		second := ev011MustStep(domain.AppendClaim(base, onto, claim))
		second = ev011MustStep(domain.RegisterMention(second, onto, mention))
		if !domain.IsClaimActive(first, "claim_1", 0) || !domain.IsClaimActive(second, "claim_1", 0) {
			t.Fatalf("matching order variants failed activation")
		}
	})
}

func TestEvidenceLedger_DuplicateReplayPrecedesOntologyValidation(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	obs := domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "原文", Seq: 1, Author: ev011HumanPrincipal(),
	}
	l = ev011MustStep(domain.AppendObservation(l, obs))
	mention := domain.ScopedMention{
		ID: "s:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2,
	}
	l = ev011MustStep(domain.RegisterMention(l, onto, mention))
	claim := domain.Claim{
		ID: "claim_1", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"s:a", "B1"}, Polarity: domain.PolarityPositive,
		Seq: 3, Author: ev011HumanPrincipal(),
	}
	l = ev011MustStep(domain.AppendClaim(l, onto, claim))
	link := domain.MentionLink{
		ID: "l_1", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:a",
		Kind: domain.MentionPossiblySame, Seq: 4, Author: ev011HumanPrincipal(),
	}
	l = ev011MustStep(domain.AppendMentionLink(l, link))
	tombstone := domain.Tombstone{
		ID: "tb_1", TargetKind: domain.TargetClaim, TargetID: "claim_1",
		Reason: "retract", Seq: 5, Author: ev011HumanPrincipal(),
	}
	l = ev011MustStep(domain.AppendTombstone(l, tombstone))

	emptyOnto := domain.EffectiveOntology{}
	deprecatedOnto := domain.EffectiveOntology{Terms: map[string]domain.TermDef{
		"item": {
			Name: "item", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleDeprecated,
		},
		"located": {
			Name: "located", Kind: domain.TermPredicate, Lifecycle: domain.LifecycleDeprecated,
			Roles: []domain.RoleDef{
				{Name: "subject", EntityKind: "item"},
				{Name: "place", EntityKind: "string"},
			},
		},
	}}

	obsReplay := obs
	obsReplay.Seq = 99
	replayed, err := domain.AppendObservation(l, obsReplay)
	if err != nil || replayed.Observations["obs_1"].Seq != 1 {
		t.Fatalf("observation replay = %q, seq %d", err, replayed.Observations["obs_1"].Seq)
	}
	mentionReplay := mention
	mentionReplay.Seq = 99
	replayed, err = domain.RegisterMention(l, emptyOnto, mentionReplay)
	if err != nil || replayed.Mentions["s:a"].Seq != 2 {
		t.Fatalf("mention replay = %v, seq %d", err, replayed.Mentions["s:a"].Seq)
	}
	claimReplay := claim
	claimReplay.Seq = 99
	replayed, err = domain.AppendClaim(l, deprecatedOnto, claimReplay)
	if err != nil || replayed.Claims["claim_1"].Seq != 3 {
		t.Fatalf("claim replay = %v, seq %d", err, replayed.Claims["claim_1"].Seq)
	}
	linkReplay := link
	linkReplay.Seq = 99
	replayed, err = domain.AppendMentionLink(l, linkReplay)
	if err != nil || replayed.MentionLinks["l_1"].Seq != 4 {
		t.Fatalf("link replay = %v, seq %d", err, replayed.MentionLinks["l_1"].Seq)
	}
	tombstoneReplay := tombstone
	tombstoneReplay.Seq = 99
	replayed, err = domain.AppendTombstone(l, tombstoneReplay)
	if err != nil || replayed.Tombstones["tb_1"].Seq != 5 {
		t.Fatalf("tombstone replay = %v, seq %d", err, replayed.Tombstones["tb_1"].Seq)
	}

	badMention := mention
	badMention.EntityKind = "person"
	if _, err := domain.RegisterMention(l, emptyOnto, badMention); !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("tampered mention err = %v, want ErrConflictingID", err)
	}
	badClaim := claim
	badClaim.Polarity = domain.PolarityNegative
	if _, err := domain.AppendClaim(l, emptyOnto, badClaim); !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("tampered claim err = %v, want ErrConflictingID", err)
	}
	badLink := link
	badLink.Kind = domain.MentionCannotLink
	if _, err := domain.AppendMentionLink(l, badLink); !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("tampered link err = %v, want ErrConflictingID", err)
	}
	badTombstone := tombstone
	badTombstone.TargetID = "obs_1"
	if _, err := domain.AppendTombstone(l, badTombstone); !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("tampered tombstone err = %v, want ErrConflictingID", err)
	}

	if _, err := domain.RegisterMention(l, deprecatedOnto, domain.ScopedMention{
		ID: "s:new", ObsID: "obs_1", EntityKind: "item", SurfaceText: "新箱子", Seq: 6,
	}); !errors.Is(err, domain.ErrInvalidMention) {
		t.Fatalf("new mention on deprecated ontology err = %v, want ErrInvalidMention", err)
	}
	if _, err := domain.AppendClaim(l, deprecatedOnto, domain.Claim{
		ID: "claim_new", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"s:a", "B1"}, Polarity: domain.PolarityPositive,
		Seq: 6, Author: ev011HumanPrincipal(),
	}); !errors.Is(err, domain.ErrInvalidClaim) {
		t.Fatalf("new claim on deprecated ontology err = %v, want ErrInvalidClaim", err)
	}
}

func TestResolveCanonicalMentions_SharedAnchorCannotLinkConflict(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	members := []string{"s:a", "s:b", "s:c", "s:d"}
	for i, id := range members {
		l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
			ID: id, ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子",
			HoistedAnchor: "anchor_shared", Seq: uint64(2 + i),
		}))
	}
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "l_ab", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:b",
		Kind: domain.MentionSameAs, Seq: 6, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "l_cd", ObsID: "obs_1", LeftMentionID: "s:c", RightMentionID: "s:d",
		Kind: domain.MentionSameAs, Seq: 7, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "l_ac", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:c",
		Kind: domain.MentionCannotLink, Seq: 8, Author: ev011HumanPrincipal(),
	}))
	res := domain.ResolveCanonicalMentions(l, 0)
	if len(res.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want 1", res.Conflicts)
	}
	if !slices.Equal(res.Conflicts[0].Members, members) ||
		!slices.Equal(res.Conflicts[0].ViolatedLinkIDs, []string{"l_ac"}) {
		t.Fatalf("conflict = %+v", res.Conflicts[0])
	}
	if _, ok := res.ClusterMembers["anchor_shared"]; ok {
		t.Fatalf("CANNOT_LINK bypassed via shared anchor: %+v", res.ClusterMembers)
	}
	for _, id := range members {
		if res.CanonicalByMention[id] != id || !slices.Equal(res.ClusterMembers[id], []string{id}) {
			t.Fatalf("conflicting member %q not independent: %+v / %+v", id, res.CanonicalByMention, res.ClusterMembers)
		}
	}

	l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
		ID: "tb_ac", TargetKind: domain.TargetMentionLink, TargetID: "l_ac",
		Reason: "wrong exclusion", Seq: 9, Author: ev011HumanPrincipal(),
	}))
	res = domain.ResolveCanonicalMentions(l, 0)
	if len(res.Conflicts) != 0 {
		t.Fatalf("conflict persisted after retraction: %+v", res.Conflicts)
	}
	for _, id := range members {
		if res.CanonicalByMention[id] != "anchor_shared" {
			t.Fatalf("member %q canonical = %q, want anchor_shared", id, res.CanonicalByMention[id])
		}
	}
	if !slices.Equal(res.ClusterMembers["anchor_shared"], members) {
		t.Fatalf("shared anchor cluster = %+v", res.ClusterMembers)
	}
}

func TestResolveCanonicalMentions_ConflictFallbackCollision(t *testing.T) {
	t.Parallel()
	onto := ev011LedgerOntology()
	type mentionSpec struct {
		id     string
		anchor string
	}
	type linkSpec struct {
		id, left, right string
		kind            domain.MentionLinkKind
	}
	cases := []struct {
		name      string
		mentions  []mentionSpec
		links     []linkSpec
		wantCanon map[string]string
		wantConf  []domain.ConflictCluster
	}{
		{
			name: "multi_anchor_conflict_external_anchor_reference",
			mentions: []mentionSpec{
				{id: "anchor:a"},
				{id: "obs:b", anchor: "anchor:h1"},
				{id: "obs:c", anchor: "anchor:h2"},
				{id: "obs:d", anchor: "anchor:a"},
			},
			links: []linkSpec{
				{id: "same-ab", left: "anchor:a", right: "obs:b", kind: domain.MentionSameAs},
				{id: "same-bc", left: "obs:b", right: "obs:c", kind: domain.MentionSameAs},
				{id: "cannot-ad", left: "anchor:a", right: "obs:d", kind: domain.MentionCannotLink},
			},
			wantCanon: map[string]string{
				"anchor:a": "anchor:a", "obs:b": "obs:b", "obs:c": "obs:c", "obs:d": "obs:d",
			},
			wantConf: []domain.ConflictCluster{
				{Members: []string{"anchor:a", "obs:b", "obs:c"}, ViolatedLinkIDs: []string{}},
			},
		},
		{
			name: "cannot_conflict_external_anchor_reference_before_fallback",
			mentions: []mentionSpec{
				{id: "anchor:a", anchor: "anchor:shared"},
				{id: "obs:b", anchor: "anchor:shared"},
				{id: "obs:c", anchor: "anchor:a"},
			},
			links: []linkSpec{
				{id: "cannot-ab", left: "anchor:a", right: "obs:b", kind: domain.MentionCannotLink},
				{id: "cannot-ac", left: "anchor:a", right: "obs:c", kind: domain.MentionCannotLink},
			},
			wantCanon: map[string]string{
				"anchor:a": "anchor:a", "obs:b": "obs:b", "obs:c": "obs:c",
			},
			wantConf: []domain.ConflictCluster{
				{Members: []string{"anchor:a", "obs:b"}, ViolatedLinkIDs: []string{"cannot-ab"}},
			},
		},
		{
			name: "cannot_conflict_external_anchor_reference_after_fallback",
			mentions: []mentionSpec{
				{id: "anchor:z", anchor: "anchor:0shared"},
				{id: "obs:b", anchor: "anchor:0shared"},
				{id: "obs:c", anchor: "anchor:z"},
			},
			links: []linkSpec{
				{id: "cannot-zb", left: "anchor:z", right: "obs:b", kind: domain.MentionCannotLink},
				{id: "cannot-zc", left: "anchor:z", right: "obs:c", kind: domain.MentionCannotLink},
			},
			wantCanon: map[string]string{
				"anchor:z": "anchor:z", "obs:b": "obs:b", "obs:c": "obs:c",
			},
			wantConf: []domain.ConflictCluster{
				{Members: []string{"anchor:z", "obs:b"}, ViolatedLinkIDs: []string{"cannot-zb"}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := domain.NewSpaceLedger()
			l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
				ID: "record", SpacePath: "/general", SourceID: "source-record",
				SourceKind: domain.SourceDirectRecord, Excerpt: "现场记录", Seq: 1,
				Author: ev011HumanPrincipal(),
			}))
			for _, m := range tc.mentions {
				l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
					ID: m.id, ObsID: "record", EntityKind: "item", SurfaceText: "箱子",
					HoistedAnchor: m.anchor, Seq: 2,
				}))
			}
			for _, link := range tc.links {
				l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
					ID: link.id, ObsID: "record", LeftMentionID: link.left,
					RightMentionID: link.right, Kind: link.kind, Seq: 5,
					Author: ev011HumanPrincipal(),
				}))
			}
			res := domain.ResolveCanonicalMentions(l, 0)
			if !reflect.DeepEqual(res.CanonicalByMention, tc.wantCanon) {
				t.Fatalf("canonical_by_mention = %+v, want %+v", res.CanonicalByMention, tc.wantCanon)
			}
			if !reflect.DeepEqual(res.Conflicts, tc.wantConf) {
				t.Fatalf("conflicts = %+v, want %+v", res.Conflicts, tc.wantConf)
			}
			if len(res.ClusterMembers) != len(tc.wantCanon) {
				t.Fatalf("cluster count = %d, want %d: %+v", len(res.ClusterMembers), len(tc.wantCanon), res.ClusterMembers)
			}
			for id := range tc.wantCanon {
				if !slices.Equal(res.ClusterMembers[id], []string{id}) {
					t.Fatalf("cluster %q = %v, want singleton", id, res.ClusterMembers[id])
				}
			}
			for _, link := range tc.links {
				if link.kind != domain.MentionCannotLink || link.left == link.right {
					continue
				}
				if res.CanonicalByMention[link.left] == res.CanonicalByMention[link.right] {
					t.Fatalf("active CANNOT_LINK %q bypassed: %s and %s both map to %s",
						link.id, link.left, link.right, res.CanonicalByMention[link.left])
				}
			}
			raw, err := json.Marshal(l)
			if err != nil {
				t.Fatalf("marshal ledger: %v", err)
			}
			var restored domain.SpaceLedger
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatalf("unmarshal ledger: %v", err)
			}
			if restoredRes := domain.ResolveCanonicalMentions(restored, 0); !reflect.DeepEqual(restoredRes, res) {
				t.Fatalf("resolution changed after JSON round trip: %+v != %+v", restoredRes, res)
			}
			if hist := domain.ResolveCanonicalMentions(l, 1); len(hist.CanonicalByMention) != 0 {
				t.Fatalf("asOf 1 leaked future mentions: %+v", hist)
			}
		})
	}
}

func TestEvidenceLedger_FrozenContracts(t *testing.T) {
	t.Parallel()
	if domain.SourceDirectRecord != "DIRECT_RECORD" ||
		domain.SourceFirsthandWitness != "FIRSTHAND_WITNESS" ||
		domain.SourceHearsayRepost != "HEARSAY_REPOST" {
		t.Fatalf("source kind constants drifted")
	}
	if domain.PolarityPositive != "POSITIVE" || domain.PolarityNegative != "NEGATIVE" {
		t.Fatalf("polarity constants drifted")
	}
	if domain.MentionPossiblySame != "POSSIBLY_SAME" ||
		domain.MentionSameAs != "SAME_AS" || domain.MentionCannotLink != "CANNOT_LINK" {
		t.Fatalf("mention link kind constants drifted")
	}
	if domain.TargetObservation != "OBSERVATION" || domain.TargetClaim != "CLAIM" ||
		domain.TargetMentionLink != "MENTION_LINK" || domain.TargetTombstone != "TOMBSTONE" {
		t.Fatalf("tombstone target constants drifted")
	}
	type frozenAPI struct {
		newLedger         func() domain.SpaceLedger
		clone             func(domain.SpaceLedger) domain.SpaceLedger
		appendObservation func(domain.SpaceLedger, domain.Observation) (domain.SpaceLedger, error)
		registerMention   func(domain.SpaceLedger, domain.EffectiveOntology, domain.ScopedMention) (domain.SpaceLedger, error)
		appendClaim       func(domain.SpaceLedger, domain.EffectiveOntology, domain.Claim) (domain.SpaceLedger, error)
		appendMentionLink func(domain.SpaceLedger, domain.MentionLink) (domain.SpaceLedger, error)
		appendTombstone   func(domain.SpaceLedger, domain.Tombstone) (domain.SpaceLedger, error)
		isTombstone       func(domain.SpaceLedger, string, uint64) bool
		isObservation     func(domain.SpaceLedger, string, uint64) bool
		isClaim           func(domain.SpaceLedger, string, uint64) bool
		isMentionLink     func(domain.SpaceLedger, string, uint64) bool
		resolveRoots      func(domain.SpaceLedger, string, uint64) []string
		resolveMentions   func(domain.SpaceLedger, uint64) domain.MentionResolution
	}
	api := frozenAPI{
		newLedger:         domain.NewSpaceLedger,
		clone:             domain.SpaceLedger.Clone,
		appendObservation: domain.AppendObservation,
		registerMention:   domain.RegisterMention,
		appendClaim:       domain.AppendClaim,
		appendMentionLink: domain.AppendMentionLink,
		appendTombstone:   domain.AppendTombstone,
		isTombstone:       domain.IsTombstoneEffective,
		isObservation:     domain.IsObservationActive,
		isClaim:           domain.IsClaimActive,
		isMentionLink:     domain.IsMentionLinkActive,
		resolveRoots:      domain.ResolveIndependentRoots,
		resolveMentions:   domain.ResolveCanonicalMentions,
	}
	if api.newLedger == nil || api.resolveMentions == nil {
		t.Fatalf("frozen API signatures did not compile")
	}

	onto := ev011LedgerOntology()
	l := domain.NewSpaceLedger()
	l = ev011MustStep(domain.AppendObservation(l, domain.Observation{
		ID: "obs_1", SpacePath: "/general", SourceID: "src", SourceKind: domain.SourceDirectRecord,
		Excerpt: "现场记录", Seq: 1, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.RegisterMention(l, onto, domain.ScopedMention{
		ID: "s:a", ObsID: "obs_1", EntityKind: "item", SurfaceText: "箱子", Seq: 2,
	}))
	l = ev011MustStep(domain.AppendClaim(l, onto, domain.Claim{
		ID: "claim_1", ObsID: "obs_1", Predicate: "located",
		ArgMentionIDs: []string{"s:a", "B1"}, Polarity: domain.PolarityPositive,
		Seq: 3, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendMentionLink(l, domain.MentionLink{
		ID: "l_1", ObsID: "obs_1", LeftMentionID: "s:a", RightMentionID: "s:a",
		Kind: domain.MentionPossiblySame, Seq: 4, Author: ev011HumanPrincipal(),
	}))
	l = ev011MustStep(domain.AppendTombstone(l, domain.Tombstone{
		ID: "tb_1", TargetKind: domain.TargetClaim, TargetID: "claim_1",
		Reason: "retract", Seq: 5, Author: ev011HumanPrincipal(),
	}))
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal ledger object: %v", err)
	}
	for _, key := range []string{"observations", "mentions", "claims", "mention_links", "tombstones"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("ledger JSON missing %q: %s", key, raw)
		}
	}
	var links map[string]map[string]any
	if err := json.Unmarshal(obj["mention_links"], &links); err != nil {
		t.Fatalf("unmarshal mention_links: %v", err)
	}
	linkObj, ok := links["l_1"]
	if !ok {
		t.Fatalf("mention_links lost l_1: %s", raw)
	}
	for _, key := range []string{"id", "obs_id", "left_mention_id", "right_mention_id", "kind", "seq", "author"} {
		if _, ok := linkObj[key]; !ok {
			t.Fatalf("mention link JSON missing %q: %s", key, raw)
		}
	}
	var restored domain.SpaceLedger
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal ledger: %v", err)
	}
	if !reflect.DeepEqual(restored.MentionLinks, l.MentionLinks) {
		t.Fatalf("mention links not preserved across JSON: got %+v want %+v", restored.MentionLinks, l.MentionLinks)
	}
}
