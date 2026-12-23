package domain_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func v2SpaceClaimsMutation(
	spacePath, prefix string,
	n int,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	mut := domain.WriteMutation{}
	for i := 1; i <= n; i++ {
		obsID := fmt.Sprintf("obs:%s:%d", prefix, i)
		mentionID := fmt.Sprintf("person:%s%d", prefix, i)
		claimID := fmt.Sprintf("claim:%s:%d", prefix, i)
		mut.Observations = append(mut.Observations, domain.Observation{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "v2 excerpt " + obsID, Author: author,
		})
		mut.Mentions = append(mut.Mentions, domain.ScopedMention{
			ID: mentionID, ObsID: obsID, EntityKind: "person",
			SurfaceText: "v2 surface " + mentionID,
		})
		mut.Claims = append(mut.Claims, domain.Claim{
			ID: claimID, ObsID: obsID, Predicate: "flagged",
			ArgMentionIDs: []string{mentionID}, Polarity: domain.PolarityPositive,
			Author: author,
		})
	}
	return mut
}

func v2SpaceApplyMutation(
	t *testing.T,
	f *spaceFixture,
	spacePath, summary string,
	principal protocol.CallerPrincipal,
	mut domain.WriteMutation,
	maxFacts int,
) *space.ApplyMutationResp {
	t.Helper()
	resp := f.apply(space.ApplyMutationReq{
		SpacePath:          spacePath,
		Catalog:            f.cat,
		AncestorOntologies: f.layers,
		Principal:          principal,
		UseV2WriteGate:     true,
		WriteDiffMaxFacts:  maxFacts,
		Summary:            summary,
		Mutation:           mut,
	})
	return resp
}

func v2SpaceQuery(
	t *testing.T,
	f *spaceFixture,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	t.Helper()
	req.SpacePath = "/ops"
	req.AncestorOntologies = f.layers
	return f.actor("/ops").QuerySpace(context.Background(), req)
}

func TestSpaceActor_V2WriteGateAndQueryEntitySlice_HappyPath(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)

	// Owner (admin has PermGovern) writes directly through the v2 gate.
	direct := v2SpaceApplyMutation(
		t, f, "/ops", "owner direct write", f.admin,
		v2SpaceClaimsMutation("/ops", "v2q", 2, f.admin), 100,
	)
	if !direct.Accepted || direct.Result.Outcome != domain.OutcomeCommitted ||
		direct.Result.Revision == nil || direct.NeedsReeval {
		t.Fatalf("direct v2 write = %+v, want committed revision without reeval", direct)
	}
	second := v2SpaceApplyMutation(
		t, f, "/ops", "owner second write", f.admin,
		v2SpaceClaimsMutation("/ops", "v2q2", 1, f.admin), 100,
	)
	if !second.Accepted || second.Result.Outcome != domain.OutcomeCommitted ||
		second.Result.Revision == nil {
		t.Fatalf("second v2 write = %+v, want committed revision", second)
	}

	// Non-owner with read-only permission enters pending review, not the ledger.
	f.cat = mustGrantSpace(t, f.cat, f.admin, "/ops", "user:bob", domain.PermRead)
	bob := spaceUser("user:bob")
	pending := v2SpaceApplyMutation(
		t, f, "/ops", "non-owner pending write", bob,
		v2SpaceClaimsMutation("/ops", "v2bob", 1, bob), 100,
	)
	if !pending.Accepted || pending.Result.Outcome != domain.OutcomeQueuedForReview ||
		pending.Result.Pending == nil {
		t.Fatalf("non-owner v2 write = %+v, want queued pending", pending)
	}
	env := f.envelope("/ops")
	if _, ok := env.Domain.State.Ledger.Claims["claim:v2bob:1"]; ok {
		t.Fatal("pending v2 write leaked into ledger claims")
	}

	// QueryEntitySlice is bounded by MaxRows and reports Total/HasMore.
	slice, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:      space.QueryEntitySlice,
		EntityIDs: []string{"person:v2q1", "person:v2q2"},
		MaxRows:   1,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(max=1): %v", err)
	}
	if slice == nil || slice.RowsRead != 2 || !slice.HasMore || slice.Total < 2 ||
		slice.NextOffset != 1 || len(slice.Claims) != 1 {
		t.Fatalf("bounded slice = %+v, want scanned 2, page 1, NextOffset=1, HasMore Total>=2", slice)
	}
	full, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:      space.QueryEntitySlice,
		EntityIDs: []string{"person:v2q1", "person:v2q2"},
		MaxRows:   10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(max=10): %v", err)
	}
	if full == nil || len(full.Claims) != 2 || full.HasMore || full.RowsRead != 2 {
		t.Fatalf("full slice = %+v, want 2 claims without HasMore", full)
	}
	filtered, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:            space.QueryEntitySlice,
		EntityIDs:       []string{"person:v2q1", "person:v2q2"},
		AllowedClaimIDs: []string{"claim:v2q:2"},
		MaxRows:         10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(allowed): %v", err)
	}
	if filtered == nil || len(filtered.Claims) != 1 || filtered.Claims[0].ID != "claim:v2q:2" {
		t.Fatalf("allowed-claim slice = %+v, want only claim:v2q:2", filtered)
	}

	// Paginated active claims and revisions fail closed on invalid limits.
	active, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryActiveClaims, Limit: 1,
	})
	if err != nil {
		t.Fatalf("QueryActiveClaims: %v", err)
	}
	if active == nil || len(active.Claims) != 1 || active.Total != 3 || !active.HasMore ||
		active.RowsRead != 2 || active.NextOffset != 1 {
		t.Fatalf("active claims page = %+v, want scanned 2, 1 of 3, NextOffset=1", active)
	}
	revPage, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryRevisions, Offset: 0, Limit: 1,
	})
	if err != nil {
		t.Fatalf("QueryRevisions: %v", err)
	}
	if revPage == nil || len(revPage.Revisions) != 1 || revPage.Total != 2 ||
		!revPage.HasMore || revPage.RowsRead != 1 {
		t.Fatalf("revisions page = %+v, want 1 of 2 with HasMore", revPage)
	}

	// Retract one claim and verify tombstoned claims are returned only when requested.
	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb:v2q:2", TargetKind: domain.TargetClaim, TargetID: "claim:v2q:2",
		Reason: "retract v2 claim", Author: f.admin,
	}}}
	rr := v2SpaceApplyMutation(t, f, "/ops", "retract v2 claim", f.admin, retract, 100)
	if !rr.Accepted || rr.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("v2 retract = %+v, want committed", rr)
	}
	withTomb, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:                    space.QueryEntitySlice,
		EntityIDs:               []string{"person:v2q1", "person:v2q2"},
		IncludeTombstonedClaims: true,
		MaxRows:                 10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(tombstones): %v", err)
	}
	if withTomb == nil || len(withTomb.Claims) != 1 || withTomb.Claims[0].ID != "claim:v2q:1" ||
		len(withTomb.TombstonedClaims) != 1 || withTomb.TombstonedClaims[0] != "claim:v2q:2" {
		t.Fatalf("tombstoned slice = %+v, want active claim:v2q:1 and tombstoned claim:v2q:2", withTomb)
	}
}

func TestSpaceActor_QueryEntitySlice_InvalidLimitRejected(t *testing.T) {
	f := newSpaceFixture(t)
	applyAdminMutation(t, f, "/ops", "obs:lim:1", "person:lim", "claim:lim:1", "flagged", "limit", "limit excerpt")

	bad := []space.QuerySpaceReq{
		{Kind: space.QueryEntitySlice, EntityIDs: []string{"person:lim"}, MaxRows: 0},
		{Kind: space.QueryEntitySlice, EntityIDs: []string{"person:lim"}, MaxRows: -1},
		{Kind: space.QueryEntitySlice, EntityIDs: nil, MaxRows: 5},
		{Kind: space.QueryEntitySlice, EntityIDs: []string{" "}, MaxRows: 5},
		{Kind: space.QueryRevisions, Limit: 0},
		{Kind: space.QueryRevisions, Offset: -1, Limit: 1},
		{Kind: space.QueryActiveClaims, Limit: 0},
		{Kind: space.QueryActiveClaims, Offset: -1, Limit: 1},
	}
	for _, req := range bad {
		resp, err := v2SpaceQuery(t, f, req)
		if err == nil || !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("query %+v = resp=%+v err=%v, want ErrInvalidInput", req, resp, err)
		}
	}
}

func TestActorV2_Adversarial(t *testing.T) {
	t.Run("ce08_write_diff_budget_exceeded_still_commits_fact_with_reeval_event", func(t *testing.T) {
		f := newSpaceFixture(t)
		f.pub.setAutoDispatch(true)
		f.pub.clear()

		mut := v2SpaceClaimsMutation("/ops", "ce08w", 4, f.admin)
		mut.Terms = []domain.TermDef{{
			Name: "triple_ce08", Kind: domain.TermPredicate,
			Roles: []domain.RoleDef{
				{Name: "a", EntityKind: "person"},
				{Name: "b", EntityKind: "person"},
				{Name: "c", EntityKind: "person"},
			},
			Lifecycle: domain.LifecycleActive, OriginSpace: "/ops", Version: 1,
		}}
		mut.Rules = []domain.RuleDef{{
			ID:           "rule-ce08-explode",
			MangleClause: "triple_ce08(X, Y, Z) :- flagged(X), flagged(Y), flagged(Z).",
			Lifecycle:    domain.LifecycleActive,
			OriginSpace:  "/ops",
			Version:      1,
		}}
		write := v2SpaceApplyMutation(
			t, f, "/ops", "budget exceeded write", f.admin, mut, 1,
		)
		if !write.Accepted || write.Result.Outcome != domain.OutcomeCommitted ||
			write.Result.Revision == nil || !write.NeedsReeval {
			t.Fatalf("budget-exceeded write = %+v, want committed with NeedsReeval", write)
		}
		env := f.envelope("/ops")
		for i := 1; i <= 4; i++ {
			if _, ok := env.Domain.State.Ledger.Claims[fmt.Sprintf("claim:ce08w:%d", i)]; !ok {
				t.Fatalf("claim %d missing from ledger after budget-exceeded commit", i)
			}
		}
		assertReevalEvent := func(events []domain.CognitiveEvent, wantTombstones bool) {
			t.Helper()
			var sawRevision, sawReeval bool
			for _, ev := range events {
				switch ev.Type {
				case domain.EventRevisionCommitted:
					sawRevision = true
				case domain.EventFactCommittedReevalPending:
					sawReeval = true
					if ev.HasTombstones != wantTombstones {
						t.Fatalf("reeval event HasTombstones=%v, want %v", ev.HasTombstones, wantTombstones)
					}
				}
			}
			if !sawRevision || !sawReeval {
				t.Fatalf("events missing revision/reeval: %+v", events)
			}
		}
		assertReevalEvent(write.Events, false)
		assertReevalEvent(env.Domain.LastEvents, false)
		if countBoundary(f.pub.snapshotOutbox(), "SPACE_TO_JOURNAL") == 0 {
			t.Fatal("budget-exceeded write did not stage journal outbox")
		}
		assertJournalReceipt := func(revID uint64, wantTombstones bool) {
			t.Helper()
			records := f.journalEnvelope().Domain.Records
			var sawRevision, sawReeval bool
			for _, record := range records {
				if record.Event.SpacePath != "/ops" || record.Event.RevID != revID {
					continue
				}
				switch record.Event.Type {
				case domain.EventRevisionCommitted:
					sawRevision = true
				case domain.EventFactCommittedReevalPending:
					sawReeval = true
					if record.Event.HasTombstones != wantTombstones {
						t.Fatalf("journal reeval HasTombstones=%v, want %v",
							record.Event.HasTombstones, wantTombstones)
					}
				}
			}
			if !sawRevision || !sawReeval {
				t.Fatalf("journal missing receipt for rev %d: revision=%v reeval=%v records=%+v",
					revID, sawRevision, sawReeval, records)
			}
		}
		assertJournalReceipt(write.Result.Revision.RevID, false)

		// Retraction under the same tiny budget still commits and flags tombstones.
		f.pub.clear()
		retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
			ID: "tomb:ce08w:1", TargetKind: domain.TargetClaim,
			TargetID: "claim:ce08w:1",
			Reason:   "retract under budget", Author: f.admin,
		}}}
		rr := v2SpaceApplyMutation(t, f, "/ops", "budget exceeded retract", f.admin, retract, 1)
		if !rr.Accepted || rr.Result.Outcome != domain.OutcomeCommitted ||
			rr.Result.Revision == nil || !rr.NeedsReeval {
			t.Fatalf("budget-exceeded retract = %+v, want committed with NeedsReeval", rr)
		}
		assertReevalEvent(rr.Events, true)
		retractEnv := f.envelope("/ops")
		assertReevalEvent(retractEnv.Domain.LastEvents, true)
		if countBoundary(f.pub.snapshotOutbox(), "SPACE_TO_JOURNAL") == 0 {
			t.Fatal("budget-exceeded retract did not stage journal outbox")
		}
		assertJournalReceipt(rr.Result.Revision.RevID, true)
	})

	t.Run("bot_rejected_on_v2_write_gate", func(t *testing.T) {
		f := newSpaceFixture(t)
		f.pub.setAutoDispatch(true)
		bot := spaceAgent("user:alice", "batch-v2-bot")

		ro := v2SpaceApplyMutation(
			t, f, "/ro", "bot read-only write", bot,
			v2SpaceClaimsMutation("/ro", "v2ro", 1, bot), 100,
		)
		if ro.Accepted || ro.ErrorCode != "AGENT_MODE_READ_ONLY" {
			t.Fatalf("bot read-only v2 write = %+v, want AGENT_MODE_READ_ONLY", ro)
		}
		if len(f.pub.snapshotOutbox()) != 0 {
			t.Fatal("read-only bot write staged outbox")
		}

		review := v2SpaceApplyMutation(
			t, f, "/ops", "bot review-required write", bot,
			v2SpaceClaimsMutation("/ops", "v2bot", 1, bot), 100,
		)
		if !review.Accepted || review.Result.Outcome != domain.OutcomeQueuedForReview ||
			review.Result.Pending == nil {
			t.Fatalf("bot review-required v2 write = %+v, want queued pending", review)
		}
		env := f.envelope("/ops")
		if _, ok := env.Domain.State.Ledger.Claims["claim:v2bot:1"]; ok {
			t.Fatal("bot pending write leaked into ledger claims")
		}
	})
}

func v2SpaceQueryAt(
	t *testing.T,
	f *spaceFixture,
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	t.Helper()
	req.SpacePath = spacePath
	req.AncestorOntologies = f.layers
	return f.actor(spacePath).QuerySpace(context.Background(), req)
}

func v2SpaceEntityMutation(
	spacePath, entityID, claimID, predicate string,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	obsID := "obs:" + claimID
	return domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "v2 excerpt " + obsID, Author: author,
		}},
		Mentions: []domain.ScopedMention{{
			ID: entityID, ObsID: obsID, EntityKind: "person", SurfaceText: "v2 surface " + entityID,
		}},
		Claims: []domain.Claim{{
			ID: claimID, ObsID: obsID, Predicate: predicate,
			ArgMentionIDs: []string{entityID}, Polarity: domain.PolarityPositive, Author: author,
		}},
	}
}

func v2ExplodingMutation(
	spacePath, prefix string,
	n int,
	author protocol.CallerPrincipal,
) domain.WriteMutation {
	mut := v2SpaceClaimsMutation(spacePath, prefix, n, author)
	predicate := "triple_" + prefix
	mut.Terms = []domain.TermDef{{
		Name: predicate, Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "a", EntityKind: "person"},
			{Name: "b", EntityKind: "person"},
			{Name: "c", EntityKind: "person"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: spacePath, Version: 1,
	}}
	mut.Rules = []domain.RuleDef{{
		ID:           "rule-" + prefix,
		MangleClause: fmt.Sprintf("%s(X, Y, Z) :- flagged(X), flagged(Y), flagged(Z).", predicate),
		Lifecycle:    domain.LifecycleActive,
		OriginSpace:  spacePath,
		Version:      1,
	}}
	return mut
}

func TestSpaceActor_QueryEntitySlice_BoundedScanWithManyUnrelatedRows(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)

	mut := v2SpaceClaimsMutation("/ops", "noise", 120, f.admin)
	target := v2SpaceEntityMutation("/ops", "person:target", "claim:target", "flagged", f.admin)
	mut.Observations = append(mut.Observations, target.Observations...)
	mut.Mentions = append(mut.Mentions, target.Mentions...)
	mut.Claims = append(mut.Claims, target.Claims...)
	write := v2SpaceApplyMutation(t, f, "/ops", "many unrelated rows", f.admin, mut, 5000)
	if !write.Accepted || write.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("many-row write = %+v, want committed", write)
	}

	slice, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:      space.QueryEntitySlice,
		EntityIDs: []string{"person:target"},
		MaxRows:   10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(target): %v", err)
	}
	if len(slice.Claims) != 1 || slice.Claims[0].ID != "claim:target" {
		t.Fatalf("target slice = %+v, want claim:target", slice)
	}
	if slice.RowsRead != 1 {
		t.Fatalf("target slice scanned %d candidates, want bounded 1", slice.RowsRead)
	}

	absent, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind:      space.QueryEntitySlice,
		EntityIDs: []string{"person:absent"},
		MaxRows:   10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(absent): %v", err)
	}
	if absent.RowsRead != 0 || len(absent.Claims) != 0 {
		t.Fatalf("absent slice = %+v, want zero candidates scanned", absent)
	}

	active, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryActiveClaims, Limit: 1,
	})
	if err != nil {
		t.Fatalf("QueryActiveClaims(limit=1): %v", err)
	}
	if len(active.Claims) != 1 || active.Total != 121 || !active.HasMore {
		t.Fatalf("active claims page = %+v, want 1 of 121 with HasMore", active)
	}
	if active.RowsRead > 2 {
		t.Fatalf("active claims scanned %d rows for limit 1, want <= 2", active.RowsRead)
	}
}

func TestSpaceActor_QueryEntitySlice_ContinuationAcrossKinds(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)

	mut := domain.WriteMutation{
		Mentions: []domain.ScopedMention{{
			ID: "person:cont", ObsID: "obs:cont:1", EntityKind: "person", SurfaceText: "cont",
		}},
	}
	for i := 1; i <= 3; i++ {
		obsID := fmt.Sprintf("obs:cont:%d", i)
		mut.Observations = append(mut.Observations, domain.Observation{
			ID: obsID, SpacePath: "/ops", SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "cont " + obsID, Author: f.admin,
		})
		mut.Claims = append(mut.Claims, domain.Claim{
			ID: fmt.Sprintf("claim:cont:%d", i), ObsID: obsID, Predicate: "flagged",
			ArgMentionIDs: []string{"person:cont"}, Polarity: domain.PolarityPositive, Author: f.admin,
		})
	}
	commit := v2SpaceApplyMutation(t, f, "/ops", "continuation claims", f.admin, mut, 100)
	if !commit.Accepted || commit.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("continuation claims = %+v, want committed", commit)
	}
	retract := domain.WriteMutation{Tombstones: []domain.Tombstone{{
		ID: "tomb:cont:2", TargetKind: domain.TargetClaim, TargetID: "claim:cont:2",
		Reason: "retract cont", Author: f.admin,
	}}}
	rr := v2SpaceApplyMutation(t, f, "/ops", "retract continuation claim", f.admin, retract, 100)
	if !rr.Accepted || rr.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("retract continuation claim = %+v, want committed", rr)
	}

	seen := map[string]int{}
	offset := 0
	for page := 0; page < 10; page++ {
		resp, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
			Kind: space.QueryEntitySlice, EntityIDs: []string{"person:cont"},
			IncludeTombstonedClaims: true, MaxRows: 1, Offset: offset,
		})
		if err != nil {
			t.Fatalf("page offset %d: %v", offset, err)
		}
		for _, claim := range resp.Claims {
			seen[claim.ID]++
		}
		for _, id := range resp.TombstonedClaims {
			seen[id]++
		}
		if !resp.HasMore {
			break
		}
		if resp.NextOffset <= offset {
			t.Fatalf("NextOffset did not advance: offset=%d next=%d", offset, resp.NextOffset)
		}
		offset = resp.NextOffset
	}
	for _, id := range []string{"claim:cont:1", "claim:cont:2", "claim:cont:3"} {
		if seen[id] != 1 {
			t.Fatalf("claim %s seen %d times, want once (all=%v)", id, seen[id], seen)
		}
	}

	facts := make([]domain.BaselineFact, 0, 3)
	for i := 1; i <= 3; i++ {
		facts = append(facts, domain.BaselineFact{
			Predicate: "public_flag", Args: []string{"person:cont"},
			RootObsIDs: []string{fmt.Sprintf("obs:proj:%d", i)}, OriginSpace: "/china",
			EntityRoleIndexes: []int{0}, EntityRoleKinds: []string{"person"},
		})
	}
	proj := receiveProjection(t, f, 1, facts, false)
	if !proj.Accepted {
		t.Fatalf("ReceiveProjection: %+v", proj)
	}
	mountClaim := v2SpaceApplyMutation(
		t, f, "/overseas/sg", "mount claim", f.admin,
		v2SpaceEntityMutation("/overseas/sg", "person:cont", "claim:cont:mount", "flagged", f.admin),
		100,
	)
	if !mountClaim.Accepted || mountClaim.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("mount claim = %+v, want committed", mountClaim)
	}
	seenClaims := map[string]int{}
	seenFacts := map[string]int{}
	offset = 0
	for page := 0; page < 10; page++ {
		resp, err := v2SpaceQueryAt(t, f, "/overseas/sg", space.QuerySpaceReq{
			Kind: space.QueryEntitySlice, EntityIDs: []string{"person:cont"},
			IncludeSpaceFacts: true, MaxRows: 1, Offset: offset,
		})
		if err != nil {
			t.Fatalf("mount page offset %d: %v", offset, err)
		}
		for _, claim := range resp.Claims {
			seenClaims[claim.ID]++
		}
		for _, fact := range resp.SpaceFacts {
			seenFacts[fact.RootObsIDs[0]]++
		}
		if !resp.HasMore {
			break
		}
		if resp.NextOffset <= offset {
			t.Fatalf("mount NextOffset did not advance: offset=%d next=%d", offset, resp.NextOffset)
		}
		offset = resp.NextOffset
	}
	if seenClaims["claim:cont:mount"] != 1 {
		t.Fatalf("mount claim seen %d times, want once", seenClaims["claim:cont:mount"])
	}
	for i := 1; i <= 3; i++ {
		key := fmt.Sprintf("obs:proj:%d", i)
		if seenFacts[key] != 1 {
			t.Fatalf("projected fact %s seen %d times, want once", key, seenFacts[key])
		}
	}
}

func TestSpaceActor_QueryEntitySlice_AllowlistWireSemantics(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	write := v2SpaceApplyMutation(
		t, f, "/ops", "allowlist", f.admin,
		v2SpaceClaimsMutation("/ops", "allow", 2, f.admin), 100,
	)
	if !write.Accepted || write.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("allowlist write = %+v, want committed", write)
	}
	entities := []string{"person:allow1", "person:allow2"}

	omitted, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryEntitySlice, EntityIDs: entities, MaxRows: 10,
	})
	if err != nil {
		t.Fatalf("omitted allowlist query: %v", err)
	}
	if len(omitted.Claims) != 2 {
		t.Fatalf("omitted allowlist claims = %+v, want unrestricted 2", omitted.Claims)
	}

	wire, err := json.Marshal(space.QuerySpaceReq{
		Kind: space.QueryEntitySlice, EntityIDs: entities,
		AllowedClaimIDs: []string{}, MaxRows: 10,
	})
	if err != nil {
		t.Fatalf("marshal empty allowlist: %v", err)
	}
	if !strings.Contains(string(wire), `"allowed_claim_ids":[]`) {
		t.Fatalf("wire request omitted explicit empty allowlist: %s", wire)
	}
	var decoded space.QuerySpaceReq
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("unmarshal empty allowlist: %v", err)
	}
	if decoded.AllowedClaimIDs == nil {
		t.Fatal("explicit empty allowlist decoded as nil")
	}
	empty, err := v2SpaceQuery(t, f, decoded)
	if err != nil {
		t.Fatalf("explicit empty allowlist query: %v", err)
	}
	if len(empty.Claims) != 0 {
		t.Fatalf("explicit empty allowlist returned %d claims, want none", len(empty.Claims))
	}

	omittedWire, err := json.Marshal(space.QuerySpaceReq{
		Kind: space.QueryEntitySlice, EntityIDs: entities, MaxRows: 10,
	})
	if err != nil {
		t.Fatalf("marshal omitted allowlist: %v", err)
	}
	if !strings.Contains(string(omittedWire), `"allowed_claim_ids":null`) {
		t.Fatalf("wire request did not preserve omitted allowlist: %s", omittedWire)
	}
	var decodedOmitted space.QuerySpaceReq
	if err := json.Unmarshal(omittedWire, &decodedOmitted); err != nil {
		t.Fatalf("unmarshal omitted allowlist: %v", err)
	}
	if decodedOmitted.AllowedClaimIDs != nil {
		t.Fatalf("omitted allowlist decoded non-nil: %#v", decodedOmitted.AllowedClaimIDs)
	}

	malformed := [][]string{{""}, {" "}, {" claim:allow:1"}, {"claim:allow:1 "}}
	for _, ids := range malformed {
		_, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
			Kind: space.QueryEntitySlice, EntityIDs: entities,
			AllowedClaimIDs: ids, MaxRows: 10,
		})
		if err == nil || !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("malformed allowlist %q = err %v, want ErrInvalidInput", ids, err)
		}
	}
}

func TestSpaceActor_QueryEntitySlice_BaselineScalarLiteralNotMatched(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	layer, err := domain.RegisterTerm(nil, f.layers[0], domain.TermDef{
		Name: "label_ref", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "who", EntityKind: "person"},
			{Name: "label", EntityKind: "string"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	})
	if err != nil {
		t.Fatalf("RegisterTerm(label_ref): %v", err)
	}
	f.layers = []domain.OntologyLayer{layer}

	facts := []domain.BaselineFact{{
		Predicate:         "label_ref",
		Args:              []string{"person:target", "person:other"},
		RootObsIDs:        []string{"obs:scalar:1"},
		OriginSpace:       "/china",
		EntityRoleIndexes: []int{0, 1},
		EntityRoleKinds:   []string{"person", "string"},
	}}
	proj := receiveProjection(t, f, 1, facts, false)
	if !proj.Accepted {
		t.Fatalf("ReceiveProjection: %+v", proj)
	}

	other, err := v2SpaceQueryAt(t, f, "/overseas/sg", space.QuerySpaceReq{
		Kind: space.QueryEntitySlice, EntityIDs: []string{"person:other"},
		IncludeSpaceFacts: true, MaxRows: 10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(scalar literal): %v", err)
	}
	if len(other.SpaceFacts) != 0 || other.Total != 0 {
		t.Fatalf("scalar literal matched entity slice: %+v", other)
	}

	target, err := v2SpaceQueryAt(t, f, "/overseas/sg", space.QuerySpaceReq{
		Kind: space.QueryEntitySlice, EntityIDs: []string{"person:target"},
		IncludeSpaceFacts: true, MaxRows: 10,
	})
	if err != nil {
		t.Fatalf("QueryEntitySlice(entity role): %v", err)
	}
	if len(target.SpaceFacts) != 1 || target.SpaceFacts[0].Predicate != "label_ref" {
		t.Fatalf("entity role fact = %+v, want label_ref fact", target.SpaceFacts)
	}
}

func TestSpaceActor_QueryPagination_OverflowClamped(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	write := v2SpaceApplyMutation(
		t, f, "/ops", "overflow one", f.admin,
		v2SpaceClaimsMutation("/ops", "ov", 2, f.admin), 100,
	)
	if !write.Accepted || write.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("overflow write = %+v, want committed", write)
	}
	second := v2SpaceApplyMutation(
		t, f, "/ops", "overflow two", f.admin,
		v2SpaceClaimsMutation("/ops", "ov2", 1, f.admin), 100,
	)
	if !second.Accepted || second.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("second overflow write = %+v, want committed", second)
	}

	rev, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryRevisions, Offset: 1, Limit: math.MaxInt,
	})
	if err != nil {
		t.Fatalf("QueryRevisions(MaxInt): %v", err)
	}
	if len(rev.Revisions) != 1 || rev.HasMore {
		t.Fatalf("revisions overflow page = %+v, want 1 of 2 without HasMore", rev)
	}
	active, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryActiveClaims, Offset: 1, Limit: math.MaxInt,
	})
	if err != nil {
		t.Fatalf("QueryActiveClaims(MaxInt): %v", err)
	}
	if len(active.Claims) != 2 || active.HasMore || active.Total != 3 {
		t.Fatalf("active claims overflow page = %+v, want 2 of 3 without HasMore", active)
	}
	beyond, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
		Kind: space.QueryRevisions, Offset: math.MaxInt, Limit: 1,
	})
	if err != nil {
		t.Fatalf("QueryRevisions(offset MaxInt): %v", err)
	}
	if len(beyond.Revisions) != 0 || beyond.HasMore {
		t.Fatalf("beyond revisions page = %+v, want empty without HasMore", beyond)
	}
}

func TestSpaceActor_PendingReviewInOversizedLedger_NoCommitEvent(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	seed := v2SpaceApplyMutation(
		t, f, "/ops", "seed exploding rule", f.admin,
		v2ExplodingMutation("/ops", "pend", 4, f.admin), 1000,
	)
	if !seed.Accepted || seed.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed exploding rule = %+v, want committed", seed)
	}
	f.cat = mustGrantSpace(t, f.cat, f.admin, "/ops", "user:bob", domain.PermRead)
	bob := spaceUser("user:bob")
	f.pub.clear()
	journalBefore := len(f.journalEnvelope().Domain.Records)

	pending := v2SpaceApplyMutation(
		t, f, "/ops", "pending in oversized ledger", bob,
		v2SpaceClaimsMutation("/ops", "pendwrite", 1, bob), 1,
	)
	if !pending.Accepted || pending.Result.Outcome != domain.OutcomeQueuedForReview ||
		pending.Result.Pending == nil {
		t.Fatalf("pending in oversized ledger = %+v, want queued", pending)
	}
	assertNoCommitEvents := func(events []domain.CognitiveEvent) {
		t.Helper()
		for _, ev := range events {
			if ev.Type == domain.EventFactCommittedReevalPending {
				t.Fatalf("pending review emitted false reeval commit event: %+v", events)
			}
			if ev.Type == domain.EventRevisionCommitted {
				t.Fatalf("pending review emitted revision committed event: %+v", events)
			}
		}
		if countEvent(events, string(domain.EventPendingQueued)) != 1 {
			t.Fatalf("pending review events = %+v, want one EventPendingQueued", events)
		}
	}
	assertNoCommitEvents(pending.Events)
	env := f.envelope("/ops")
	assertNoCommitEvents(env.Domain.LastEvents)

	records := f.journalEnvelope().Domain.Records
	var sawPending bool
	for _, record := range records[journalBefore:] {
		if record.Event.Type == domain.EventFactCommittedReevalPending ||
			record.Event.Type == domain.EventRevisionCommitted {
			t.Fatalf("journal received false commit event: %+v", record)
		}
		if record.Event.Type == domain.EventPendingQueued {
			sawPending = true
		}
	}
	if !sawPending {
		t.Fatalf("journal missing pending queued receipt: %+v", records[journalBefore:])
	}
}

func TestSpaceActor_V2PendingOrigin_PersistedAndProjectsAfterApproval(t *testing.T) {
	f := newSpaceFixture(t)
	f.pub.setAutoDispatch(true)
	f.cat = mustGrantSpace(t, f.cat, f.admin, "/china", "user:bob", domain.PermWrite)
	f.cat = mustGrantSpace(t, f.cat, f.admin, "/overseas/sg", "user:bob", domain.PermWrite)
	bob := spaceUser("user:bob")
	mut := domain.WriteMutation{
		Observations: []domain.Observation{{
			ID: "obs:origin:1", SpacePath: "/china", SourceID: "src:origin:1",
			SourceKind: domain.SourceDirectRecord, Excerpt: "origin", Author: bob,
		}},
		Mentions: []domain.ScopedMention{{
			ID: "person:zhang", ObsID: "obs:origin:1", EntityKind: "person", SurfaceText: "张伟",
		}},
		Claims: []domain.Claim{{
			ID: "claim:origin:1", ObsID: "obs:origin:1", Predicate: "public_flag",
			ArgMentionIDs: []string{"person:zhang"}, Polarity: domain.PolarityPositive, Author: bob,
		}},
	}
	resp := f.apply(space.ApplyMutationReq{
		SpacePath: "/china", Catalog: f.cat, AncestorOntologies: f.layers,
		Principal: bob, ViaSymlink: "/overseas/sg",
		NotifyViaSpace: "/overseas/sg", NotifyLinkID: "link:sg",
		UseV2WriteGate: true, WriteDiffMaxFacts: 100,
		Summary: "pending write through symlink", Mutation: mut,
	})
	if !resp.Accepted || resp.Result.Outcome != domain.OutcomeQueuedForReview ||
		resp.Result.Pending == nil {
		t.Fatalf("v2 pending origin write = %+v, want queued", resp)
	}
	env := f.envelope("/china")
	if len(env.Domain.State.PendingQueue) != 1 {
		t.Fatalf("pending queue = %+v, want one", env.Domain.State.PendingQueue)
	}
	pending := env.Domain.State.PendingQueue[0]
	if pending.NotifyViaSpace != "/overseas/sg" || pending.NotifyLinkID != "link:sg" {
		t.Fatalf("v2 pending origin lost: %+v", pending)
	}

	f.pub.clear()
	review, err := f.actor("/china").ReviewPending(context.Background(), space.ReviewPendingReq{
		SpacePath: "/china", Catalog: f.cat, AncestorOntologies: f.layers,
		Reviewer: f.admin, PendingID: pending.ID, Approve: true, Comment: "approve origin",
		NotifyViaSpace: pending.NotifyViaSpace, NotifyLinkID: pending.NotifyLinkID,
	})
	if err != nil {
		t.Fatalf("ReviewPending(origin): %v", err)
	}
	if !review.Accepted || review.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("review origin = %+v, want committed", review)
	}
	after := f.envelope("/china")
	payload, ok := after.Domain.PendingProjections["/overseas/sg"]["link:sg"]
	if !ok || payload.LinkID != "link:sg" || len(payload.Facts) == 0 {
		t.Fatalf("pending projections after approval = %+v, want link:sg with facts",
			after.Domain.PendingProjections)
	}
	projections := projectionEnvelopes(f.pub.snapshotOutbox())
	if len(projections) != 1 {
		t.Fatalf("projection outbox after approval = %+v, want exactly one", projections)
	}
	var body space.ReceiveProjReq
	if err := json.Unmarshal(projections[0].Payload, &body); err != nil {
		t.Fatalf("decode projection payload: %v", err)
	}
	if body.SpacePath != "/overseas/sg" || body.LinkID != "link:sg" || len(body.Facts) == 0 {
		t.Fatalf("projection payload = %+v, want refreshed /overseas/sg link:sg", body)
	}
}

func v2SeedLargeSpaceState(
	t *testing.T,
	f *spaceFixture,
	spacePath string,
	tombstoneCount, activeCount int,
	facts []domain.BaselineFact,
) {
	t.Helper()
	f.pub.setAutoDispatch(true)
	seed := v2SpaceApplyMutation(
		t, f, spacePath, "seed large state", f.admin,
		v2SpaceEntityMutation(spacePath, "person:seed", "claim:seed", "flagged", f.admin), 100,
	)
	if !seed.Accepted || seed.Result.Outcome != domain.OutcomeCommitted {
		t.Fatalf("seed large state = %+v, want committed", seed)
	}
	env := f.envelope(spacePath)
	state := env.Domain.State.Clone()
	state.Ledger = domain.NewSpaceLedger()
	state.InheritedBaseline = facts
	total := tombstoneCount + activeCount
	for i := 0; i < total; i++ {
		obsID := fmt.Sprintf("obs:bulk:%05d", i)
		claimID := fmt.Sprintf("claim:bulk:%05d", i)
		state.Ledger.Observations[obsID] = domain.Observation{
			ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
			SourceKind: domain.SourceDirectRecord, Excerpt: "bulk " + obsID, Author: f.admin,
		}
		state.Ledger.Claims[claimID] = domain.Claim{
			ID: claimID, ObsID: obsID, Predicate: "flagged",
			ArgMentionIDs: []string{"person:bulk"}, Polarity: domain.PolarityPositive, Author: f.admin,
		}
		if i < tombstoneCount {
			tombID := fmt.Sprintf("tomb:bulk:%05d", i)
			state.Ledger.Tombstones[tombID] = domain.Tombstone{
				ID: tombID, TargetKind: domain.TargetClaim, TargetID: claimID,
				Reason: "bulk retract", Author: f.admin,
			}
		}
	}
	onto := domain.ResolveEffectiveOntology(f.layers, state.Ontology, nil, "")
	state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
	env.Domain.State = state
	f.saveEnvelope(spacePath, env)
}

func TestSpaceActor_QueryActiveClaims_ContinuationBeyondScanCapAndTombstonePrefix(t *testing.T) {
	t.Parallel()
	f := newSpaceFixture(t)
	const tombstoneCount = 500
	const activeCount = 4097
	v2SeedLargeSpaceState(t, f, "/ops", tombstoneCount, activeCount, nil)

	seen := map[string]int{}
	offset := 0
	pages := 0
	for {
		resp, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
			Kind: space.QueryActiveClaims, Offset: offset, Limit: 4096,
		})
		if err != nil {
			t.Fatalf("active claims offset %d: %v", offset, err)
		}
		pages++
		if pages > 5 {
			t.Fatalf("active claims pagination did not terminate at offset %d", offset)
		}
		if resp.Total != activeCount {
			t.Fatalf("active claims Total = %d, want %d", resp.Total, activeCount)
		}
		if resp.RowsRead > 4096 {
			t.Fatalf("active claims scanned %d rows, want bounded <= 4096", resp.RowsRead)
		}
		for _, claim := range resp.Claims {
			seen[claim.ID]++
		}
		if !resp.HasMore {
			break
		}
		if resp.NextOffset <= offset {
			t.Fatalf("active claims NextOffset did not advance: offset=%d next=%d", offset, resp.NextOffset)
		}
		offset = resp.NextOffset
	}
	if pages != 2 {
		t.Fatalf("active claims pages = %d, want 2", pages)
	}
	if len(seen) != activeCount {
		t.Fatalf("active claims unique seen = %d, want %d", len(seen), activeCount)
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("active claim %s seen %d times, want once", id, count)
		}
	}
	if seen["claim:bulk:00000"] != 0 || seen["claim:bulk:00499"] != 0 {
		t.Fatal("tombstoned prefix claim returned as active")
	}
	if seen["claim:bulk:00500"] != 1 || seen["claim:bulk:04596"] != 1 {
		t.Fatalf("active boundary claims missing: first=%d last=%d",
			seen["claim:bulk:00500"], seen["claim:bulk:04596"])
	}
}

func TestSpaceActor_QueryEntitySlice_ContinuationBeyondScanCapAndTombstonePrefix(t *testing.T) {
	t.Parallel()
	f := newSpaceFixture(t)
	const tombstoneCount = 2200
	const activeCount = 2000
	v2SeedLargeSpaceState(t, f, "/ops", tombstoneCount, activeCount, nil)

	seenTomb := map[string]int{}
	seenActive := map[string]int{}
	offset := 0
	pages := 0
	for {
		resp, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
			Kind: space.QueryEntitySlice, EntityIDs: []string{"person:bulk"},
			IncludeTombstonedClaims: true, MaxRows: 4096, Offset: offset,
		})
		if err != nil {
			t.Fatalf("entity slice offset %d: %v", offset, err)
		}
		pages++
		if pages > 5 {
			t.Fatalf("entity slice pagination did not terminate at offset %d", offset)
		}
		if resp.RowsRead > 4096 {
			t.Fatalf("entity slice scanned %d rows, want bounded <= 4096", resp.RowsRead)
		}
		for _, id := range resp.TombstonedClaims {
			seenTomb[id]++
		}
		for _, claim := range resp.Claims {
			seenActive[claim.ID]++
		}
		if !resp.HasMore {
			break
		}
		if resp.NextOffset <= offset {
			t.Fatalf("entity slice NextOffset did not advance: offset=%d next=%d", offset, resp.NextOffset)
		}
		offset = resp.NextOffset
	}
	if pages != 2 {
		t.Fatalf("entity slice pages = %d, want 2", pages)
	}
	if len(seenTomb) != tombstoneCount {
		t.Fatalf("tombstoned claims seen = %d, want %d", len(seenTomb), tombstoneCount)
	}
	if len(seenActive) != activeCount {
		t.Fatalf("active claims seen = %d, want %d", len(seenActive), activeCount)
	}
	for id, count := range seenTomb {
		if count != 1 {
			t.Fatalf("tombstoned claim %s seen %d times, want once", id, count)
		}
	}
	for id, count := range seenActive {
		if count != 1 {
			t.Fatalf("active claim %s seen %d times, want once", id, count)
		}
	}
	if seenActive["claim:bulk:04199"] != 1 {
		t.Fatalf("last active claim missing: %v", seenActive["claim:bulk:04199"])
	}
}

func TestSpaceActor_QueryEntitySlice_FactScanBudgetAdvancesCursor(t *testing.T) {
	t.Parallel()
	f := newSpaceFixture(t)
	facts := make([]domain.BaselineFact, 0, 5003)
	for i := 0; i < 5000; i++ {
		facts = append(facts, domain.BaselineFact{
			Predicate: "public_flag", Args: []string{"person:other"},
			RootObsIDs: []string{fmt.Sprintf("obs:noise:%04d", i)}, OriginSpace: "/china",
			EntityRoleIndexes: []int{0}, EntityRoleKinds: []string{"person"},
		})
	}
	for i := 1; i <= 3; i++ {
		facts = append(facts, domain.BaselineFact{
			Predicate: "public_flag", Args: []string{"person:bulk"},
			RootObsIDs: []string{fmt.Sprintf("obs:target:%d", i)}, OriginSpace: "/china",
			EntityRoleIndexes: []int{0}, EntityRoleKinds: []string{"person"},
		})
	}
	v2SeedLargeSpaceState(t, f, "/ops", 0, 0, facts)

	seen := map[string]int{}
	offset := 0
	pages := 0
	var first *space.QuerySpaceResp
	for {
		resp, err := v2SpaceQuery(t, f, space.QuerySpaceReq{
			Kind: space.QueryEntitySlice, EntityIDs: []string{"person:bulk"},
			IncludeSpaceFacts: true, MaxRows: 1, Offset: offset,
		})
		if err != nil {
			t.Fatalf("fact slice offset %d: %v", offset, err)
		}
		pages++
		if pages == 1 {
			first = resp
		}
		if pages > 6 {
			t.Fatalf("fact slice pagination did not terminate at offset %d", offset)
		}
		if resp.RowsRead > 4096 {
			t.Fatalf("fact slice scanned %d rows, want bounded <= 4096", resp.RowsRead)
		}
		for _, fact := range resp.SpaceFacts {
			seen[fact.RootObsIDs[0]]++
		}
		if !resp.HasMore {
			break
		}
		if resp.NextOffset <= offset {
			t.Fatalf("fact slice NextOffset did not advance: offset=%d next=%d", offset, resp.NextOffset)
		}
		offset = resp.NextOffset
	}
	if first == nil || len(first.SpaceFacts) != 0 || !first.HasMore ||
		first.RowsRead != 4096 || first.NextOffset != 4096 {
		t.Fatalf("first fact page = %+v, want bounded scan advancing cursor to 4096", first)
	}
	if pages != 4 {
		t.Fatalf("fact slice pages = %d, want 4", pages)
	}
	if len(seen) != 3 {
		t.Fatalf("target facts seen = %d, want 3", len(seen))
	}
	for i := 1; i <= 3; i++ {
		key := fmt.Sprintf("obs:target:%d", i)
		if seen[key] != 1 {
			t.Fatalf("target fact %s seen %d times, want once", key, seen[key])
		}
	}
}
