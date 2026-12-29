package domain

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const overlayTestPath = "/tasks"

func TestOverlayDomain_Adversarial(t *testing.T) {
	// Probe 1: terminal_and_pending_lifecycle interleaves sibling eligibility checks.
	// Probe 2: item_keys_and_working_buffer uses a shared raw ID across kinds.
	// Probe 3: apply_gate_delegates_to_v2_write_gate uses the existing gate as an oracle.
	// Probe 4: cross_space_boundaries and synthesize_overlay_space_state check input isolation.
	// Probe 5: materialize_revisions_and_compute_rollback_delta crosses the revision JSON codec.
	tests := []struct {
		name string
		run  func(*testing.T)
	}{
		{"materialize_revisions_and_compute_rollback_delta", testOverlayRollbackRoundtrip},
		{"item_keys_and_working_buffer", testOverlayWorkingBuffer},
		{"reject_nonascending_revisions", testOverlayRevisionOrder},
		{"clone_payloads_and_validate_id", testOverlayModel},
		{"build_apply_plan_orders_entity_kinds_and_separates_principles", testOverlayApplyPlan},
		{"synthesize_overlay_space_state_rebuilds_adjacency", testOverlaySynthesis},
		{"synthesis_preserves_historical_adjacency", testOverlayHistoricalAdjacency},
		{"cross_space_boundaries", testOverlayPlanBoundaries},
		{"soft_drift_zero_rev_safe", testOverlaySoftDrift},
		{"six_conflict_categories", testOverlayConflictMatrix},
		{"combined_conflicts_preserve_soft_drift", testOverlayCombinedConflicts},
		{"diff_has_independent_sorted_change_sets", testOverlayDiff},
		{"apply_gate_delegates_to_v2_write_gate", testOverlayApplyGate},
		{"terminal_and_pending_lifecycle", testOverlayLifecycle},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

// Keep the guard switchable so static analysis can check the pending assertions.
var overlayImplementationPending = true

func overlayPending(t *testing.T) {
	t.Helper()
	if overlayImplementationPending {
		t.Skip("pending implementation in next worker")
	}
}

func overlayJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func overlayAssertJSON(t *testing.T, got any, want []byte) {
	t.Helper()
	if actual := overlayJSON(t, got); !bytes.Equal(actual, want) {
		t.Fatalf("JSON = %s; want %s", actual, want)
	}
}

func overlayErrorIs(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got error %v, want %v", got, want)
	}
}

func overlaySpace(t *testing.T) SpaceState {
	t.Helper()
	space, err := NewSpaceState(overlayTestPath)
	if err != nil {
		t.Fatal(err)
	}
	return space
}

func overlayOwner() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:overlay-owner"}
}

func overlayCatalog(t *testing.T, mode AgentMode) CatalogState {
	t.Helper()
	owner := overlayOwner()
	catalog, err := NewBootstrapCatalogState(owner.IdentityID)
	if err == nil {
		catalog, err = CreateSpace(catalog, owner, overlayTestPath, &mode, false)
	}
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func overlayWiki(id, content string, version uint64) OverlayItem {
	return OverlayItem{Kind: ItemWikiDoc, WikiDoc: &OverlayWikiDoc{EntityID: id, ContentMarkdown: content, BaseVersion: version}}
}

// Keep distinct fixtures intact even when the key stub returns its zero value.
func overlayFixtureKey(item OverlayItem, fixtureID string) string {
	if key := item.ItemKey(); key != "" {
		return key
	}
	return string(item.Kind) + ":" + fixtureID
}

func overlayPut(items map[string]OverlayItem, item OverlayItem, fixtureID string) {
	items[overlayFixtureKey(item, fixtureID)] = item
}

func overlayUpsert(item OverlayItem, fixtureID string) OverlayItemOp {
	return OverlayItemOp{Kind: OverlayUpsert, ItemKey: overlayFixtureKey(item, fixtureID), Item: &item}
}

func overlayRevision(rev, parent, restored uint64, ops ...OverlayItemOp) OverlayRevisionDelta {
	return OverlayRevisionDelta{OverlayRevision: OverlayRevision{
		Rev: rev, ParentRev: parent, RestoredFromRev: restored, ItemCount: len(ops),
		CreatedAt: "2026-12-29T01:02:03Z", AuthorPrincipal: overlayOwner(), Summary: fmt.Sprintf("v%d", rev),
	}, Ops: ops}
}

func testOverlayRollbackRoundtrip(t *testing.T) {
	a := overlayUpsert(overlayWiki("task:a", "初稿", 2), "task:a")
	b := overlayUpsert(overlayWiki("task:b", "preserve on restore", 0), "task:b")
	c := overlayUpsert(overlayWiki("task:c", "added after v1", 0), "task:c")
	updated := overlayUpsert(overlayWiki("task:a", "v2 change", 2), "task:a")
	chain := []OverlayRevisionDelta{
		overlayRevision(1, 0, 0, a, b),
		overlayRevision(2, 1, 0, updated, c),
		overlayRevision(3, 2, 0, OverlayItemOp{Kind: OverlayDelete, ItemKey: b.ItemKey}),
	}
	history := overlayJSON(t, chain)
	var loaded []OverlayRevisionDelta
	if err := json.Unmarshal(history, &loaded); err != nil {
		t.Fatal(err)
	}
	overlayAssertJSON(t, loaded, history)
	v1, err1 := MaterializeOverlayItems(loaded[:1], nil)
	v3, err3 := MaterializeOverlayItems(loaded, nil)
	undo := ComputeRollbackDelta(v3, v1)
	v4chain := append(slices.Clone(loaded), overlayRevision(4, 3, 1, undo...))
	v4, err4 := MaterializeOverlayItems(v4chain, nil)
	redo := ComputeRollbackDelta(v4, v3)
	v5, err5 := MaterializeOverlayItems(append(v4chain, overlayRevision(5, 4, 3, redo...)), nil)
	overlayAssertJSON(t, loaded, history)
	// PENDING_IMPL: exact snapshots, ordered inverse operations, and preserved history.
	overlayPending(t)
	for _, err := range []error{err1, err3, err4, err5} {
		overlayErrorIs(t, err, nil)
	}
	wantV1 := overlayJSON(t, map[string]OverlayItem{a.ItemKey: *a.Item, b.ItemKey: *b.Item})
	wantV3 := overlayJSON(t, map[string]OverlayItem{a.ItemKey: *updated.Item, c.ItemKey: *c.Item})
	overlayAssertJSON(t, v1, wantV1)
	overlayAssertJSON(t, v3, wantV3)
	overlayAssertJSON(t, v4, wantV1)
	overlayAssertJSON(t, v5, wantV3)
	wantUndo := []OverlayItemOp{a, b, {Kind: OverlayDelete, ItemKey: c.ItemKey}}
	slices.SortFunc(wantUndo, func(a, b OverlayItemOp) int { return cmp.Compare(a.ItemKey, b.ItemKey) })
	overlayAssertJSON(t, undo, overlayJSON(t, wantUndo))
	for _, op := range undo {
		if op.Item != nil {
			op.Item.WikiDoc.ContentMarkdown = "editing rollback output must not change v1"
		}
	}
	overlayAssertJSON(t, v1, wantV1)
}

func testOverlayWorkingBuffer(t *testing.T) {
	const shared = "task:a"
	entity := OverlayItem{Kind: ItemEntityReg, EntityReg: &EntityMeta{EntityID: shared, OwnerSpacePath: overlayTestPath}}
	reg := overlayUpsert(entity, shared)
	wiki := overlayUpsert(overlayWiki(shared, "committed", 0), shared)
	other := overlayUpsert(overlayWiki("task:b", "remove", 0), "task:b")
	edit := overlayUpsert(overlayWiki(shared, "staged", 0), shared)
	chain := []OverlayRevisionDelta{overlayRevision(1, 0, 0, reg, wiki, other)}
	wantCommitted := overlayJSON(t, map[string]OverlayItem{reg.ItemKey: *reg.Item, wiki.ItemKey: *wiki.Item, other.ItemKey: *other.Item})
	wantWorking := overlayJSON(t, map[string]OverlayItem{reg.ItemKey: *reg.Item, edit.ItemKey: *edit.Item})
	staged, stagedErr := MaterializeOverlayItems(chain, []OverlayItemOp{edit, {Kind: OverlayDelete, ItemKey: other.ItemKey}})
	committed, committedErr := MaterializeOverlayItems(chain, nil)
	// PENDING_IMPL: distinct key namespaces, buffer precedence, and no shared slices or pointers.
	overlayPending(t)
	for _, err := range []error{stagedErr, committedErr} {
		overlayErrorIs(t, err, nil)
	}
	if entity.ItemKey() == "" || wiki.Item.ItemKey() == "" || entity.ItemKey() == wiki.Item.ItemKey() || wiki.Item.ItemKey() != edit.Item.ItemKey() {
		t.Fatal("item keys must distinguish kinds but remain stable across same-item edits")
	}
	overlayAssertJSON(t, staged, wantWorking)
	staged[edit.ItemKey].WikiDoc.ContentMarkdown = "changed after materializing"
	if edit.Item.WikiDoc.ContentMarkdown != "staged" {
		t.Fatal("working item aliases materialized item")
	}
	overlayAssertJSON(t, committed, wantCommitted)
}

func testOverlayRevisionOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		revs []uint64
	}{
		{"duplicate", []uint64{1, 1}}, {"descending", []uint64{2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := overlayUpsert(overlayWiki("task:a", "no partial result", 0), "task:a")
			first, second := overlayRevision(tc.revs[0], 0, 0, op), overlayRevision(tc.revs[1], tc.revs[0], 0)
			got, err := MaterializeOverlayItems([]OverlayRevisionDelta{first, second}, nil)
			// PENDING_IMPL: reject the whole malformed chain.
			overlayPending(t)
			if err == nil || len(got) != 0 {
				t.Fatalf("materialized revisions %v as %v with error %v", tc.revs, got, err)
			}
		})
	}
}

func testOverlayModel(t *testing.T) {
	t.Run("id_validation", func(t *testing.T) {
		ids := []string{"ov_012345abcdef", "", "ov_012345abcde", "ov_012345abcdef0", "ov_012345abcdeg", "ov_012345abcdeé", "../ov_012345abcdef", "ov_012345abcdef\n"}
		got := make([]error, len(ids))
		for i, id := range ids {
			got[i] = ValidateOverlayID(id)
		}
		// PENDING_IMPL: accept only the exact overlay ID shape.
		overlayPending(t)
		overlayErrorIs(t, got[0], nil)
		for i, err := range got[1:] {
			if !errors.Is(err, ErrInvalidOverlayID) {
				t.Errorf("ValidateOverlayID(%q) = %v", ids[i+1], err)
			}
		}
	})
	t.Run("deep_clone", func(t *testing.T) {
		wiki := overlayWiki("task:a", "note", 2)
		wiki.WikiDoc.RetractLinks = []OverlayRetractLink{{Kind: "CLAIM", ClaimID: "claim:a", Reason: "superseded"}}
		term := overlayTaskPredicate()
		card := overlayPrinciple()
		items := []OverlayItem{wiki, {Kind: ItemTermDef, TermDef: &term}, {Kind: ItemPrincipleCard, PrincipleCard: &card},
			{Kind: ItemClaim, Claim: &Claim{ArgMentionIDs: []string{"obs:a"}, ScalarArgIndexes: []int{0}}},
			{Kind: ItemObservation, Observation: &Observation{CitesObsIDs: []string{"root"}}},
		}
		want := overlayJSON(t, items)
		clones := make([]OverlayItem, len(items))
		for i, item := range items {
			clones[i] = CloneOverlayItem(item)
		}
		// PENDING_IMPL: clone nested mutable data for every slice-bearing payload.
		overlayPending(t)
		overlayAssertJSON(t, clones, want)
		clones[0].WikiDoc.RetractLinks[0].Reason = "changed"
		clones[1].TermDef.Roles[0].EntityKind = "changed"
		clones[2].PrincipleCard.AllowedPurposes[0] = "changed"
		clones[3].Claim.ArgMentionIDs[0] = "changed"
		clones[3].Claim.ScalarArgIndexes[0] = 1
		clones[4].Observation.CitesObsIDs[0] = "changed"
		overlayAssertJSON(t, items, want)
	})
}

func overlayKind(name string) TermDef {
	return TermDef{Name: name, Kind: TermEntityKind, Lifecycle: LifecycleActive, OriginSpace: overlayTestPath}
}

func overlayTaskPredicate() TermDef {
	return TermDef{Name: "assigns", Kind: TermPredicate, Lifecycle: LifecycleActive, OriginSpace: overlayTestPath, Roles: []RoleDef{
		{Name: "source", EntityKind: "task"}, {Name: "target", EntityKind: "task"},
	}}
}

func overlayPrinciple() PrincipleCard {
	return PrincipleCard{ID: "minimum", Title: "Minimize exposure", Lifecycle: PrincipleCandidate,
		AllowedPurposes: []string{"review"}, MaxTier: SensitivityRedactedMeta}
}

func overlayObservation(id string) Observation {
	return Observation{ID: id, SpacePath: overlayTestPath, Excerpt: "task assignment", SourceID: "task-list", SourceKind: SourceDirectRecord, Author: overlayOwner()}
}

func overlayClaim(id, obsID string) Claim {
	return Claim{ID: id, ObsID: obsID, Predicate: "assigns", ArgMentionIDs: []string{obsID + ":a", obsID + ":b"}, Polarity: PolarityPositive, Author: overlayOwner()}
}

func overlayMention(obsID, side string) ScopedMention {
	return ScopedMention{ID: obsID + ":" + side, ObsID: obsID, EntityKind: "task", SurfaceText: side}
}

func overlayOntologyItems() map[string]OverlayItem {
	items := make(map[string]OverlayItem)
	kind, another, assigns := overlayKind("task"), overlayKind("project"), overlayTaskPredicate()
	anotherPredicate := overlayTaskPredicate()
	anotherPredicate.Name = "relates"
	for _, term := range []TermDef{assigns, kind, anotherPredicate, another} {
		overlayPut(items, OverlayItem{Kind: ItemTermDef, TermDef: &term}, term.Name)
	}
	card := overlayPrinciple()
	overlayPut(items, OverlayItem{Kind: ItemPrincipleCard, PrincipleCard: &card}, card.ID)
	return items
}

func testOverlayApplyPlan(t *testing.T) {
	const size = 500
	space, cat := overlaySpace(t), overlayCatalog(t, AgentModeAutopilot)
	items := overlayOntologyItems()
	kinds := []ObjectKind{ObjectKindEntity, ObjectKindType, ObjectKindEvent, ObjectKindProcessDefinition, ObjectKindProcessInstance}
	wantEntities := make(map[string]ObjectKind, size)
	wantObservations := make(map[string]bool, size)
	wantClaims := make(map[string]string, size)
	for i := range size {
		id := fmt.Sprintf("task:%03d", i)
		obsID := fmt.Sprintf("observation-%03d", i)
		entity := EntityMeta{EntityID: id, OwnerSpacePath: overlayTestPath, ObjectKind: kinds[i%len(kinds)]}
		obs, claim := overlayObservation(obsID), overlayClaim(id, obsID)
		left, right := overlayMention(obsID, "a"), overlayMention(obsID, "b")
		overlayPut(items, OverlayItem{Kind: ItemEntityReg, EntityReg: &entity}, id)
		overlayPut(items, OverlayItem{Kind: ItemObservation, Observation: &obs}, obsID)
		overlayPut(items, OverlayItem{Kind: ItemClaim, Claim: &claim}, id)
		overlayPut(items, OverlayItem{Kind: ItemMention, Mention: &left}, left.ID)
		overlayPut(items, OverlayItem{Kind: ItemMention, Mention: &right}, right.ID)
		wantEntities[id], wantObservations[obsID], wantClaims[id] = entity.ObjectKind, true, obsID
	}
	if len(items) != 5+5*size || len(space.Ontology.Terms) != 0 {
		t.Fatal("fixture needs 500 independent rows per major kind and a fresh ontology")
	}
	plan, err := BuildOverlayApplyPlan(overlayTestPath, space, cat, items)
	again, againErr := BuildOverlayApplyPlan(overlayTestPath, space, cat, maps.Clone(items))
	// PENDING_IMPL: deterministic term order, independent cards, and no dropped/duplicated batch rows.
	overlayPending(t)
	overlayErrorIs(t, err, nil)
	overlayErrorIs(t, againErr, nil)
	overlayAssertJSON(t, again, overlayJSON(t, plan))
	names := make([]string, 0, len(plan.Mutation.Terms))
	layer := space.Ontology
	for _, term := range plan.Mutation.Terms {
		names = append(names, term.Name)
		layer, err = RegisterTerm(nil, layer, term)
		if err != nil {
			t.Fatalf("emitted term %q cannot be registered in order: %v", term.Name, err)
		}
	}
	if !slices.Equal(names, []string{"project", "task", "assigns", "relates"}) {
		t.Fatalf("term order = %v", names)
	}
	overlayAssertJSON(t, plan.PrincipleCards, overlayJSON(t, []PrincipleCard{overlayPrinciple()}))
	for _, entity := range plan.Entities {
		if wantEntities[entity.EntityID] != entity.ObjectKind || entity.ObjectKind == "" {
			t.Fatalf("unexpected entity %v", entity)
		}
		delete(wantEntities, entity.EntityID)
	}
	for _, obs := range plan.Mutation.Observations {
		if !wantObservations[obs.ID] {
			t.Fatalf("unexpected observation %q", obs.ID)
		}
		delete(wantObservations, obs.ID)
	}
	for _, claim := range plan.Mutation.Claims {
		if claim.ObsID == "" || wantClaims[claim.ID] != claim.ObsID {
			t.Fatalf("unexpected claim %v", claim)
		}
		delete(wantClaims, claim.ID)
	}
	if len(wantEntities)+len(wantObservations)+len(wantClaims) != 0 || len(plan.Mutation.Mentions) != 2*size {
		t.Fatal("combined mutation dropped part of the batch")
	}
}

func testOverlaySynthesis(t *testing.T) {
	for _, nextSeq := range []uint64{0, 9} {
		t.Run(fmt.Sprintf("next_seq_%d", nextSeq), func(t *testing.T) {
			base := overlaySpace(t)
			base.NextSeq = nextSeq
			root := overlayObservation("baseline")
			root.CitesObsIDs = []string{"prior"}
			base.Ledger.Observations[root.ID] = root
			items := overlayOntologyItems()
			obs, claim := overlayObservation("new"), overlayClaim("claim:add", "new")
			left, right := overlayMention(obs.ID, "a"), overlayMention(obs.ID, "b")
			overlayPut(items, OverlayItem{Kind: ItemObservation, Observation: &obs}, obs.ID)
			overlayPut(items, OverlayItem{Kind: ItemClaim, Claim: &claim}, claim.ID)
			overlayPut(items, OverlayItem{Kind: ItemMention, Mention: &left}, left.ID)
			overlayPut(items, OverlayItem{Kind: ItemMention, Mention: &right}, right.ID)
			if len(base.Adjacency.NeighborsByEntity) != 0 || IsClaimActive(base.Ledger, claim.ID, 0) {
				t.Fatal("fixture already has the overlay relation")
			}
			before, input := overlayJSON(t, base), overlayJSON(t, items)
			got, err := SynthesizeOverlaySpaceState(base, nil, items)
			overlayAssertJSON(t, base, before)
			overlayAssertJSON(t, items, input)
			// PENDING_IMPL: merge and index the new edge, with seq floor and deep clone.
			overlayPending(t)
			overlayErrorIs(t, err, nil)
			seq := max(nextSeq, 1)
			if got.NextSeq != seq+1 || got.Ledger.Observations[obs.ID].Seq != seq || got.Ledger.Claims[claim.ID].Seq != seq {
				t.Fatalf("synthetic sequence: next=%d obs=%d claim=%d, want %d/%d/%d", got.NextSeq,
					got.Ledger.Observations[obs.ID].Seq, got.Ledger.Claims[claim.ID].Seq, seq+1, seq, seq)
			}
			if !IsClaimActive(got.Ledger, claim.ID, 0) || got.Ontology.Principles["minimum"].ID != "minimum" {
				t.Fatal("synthetic ledger or principle card missing")
			}
			forward := AdjacencyEdge{FromEntity: left.ID, ToEntity: right.ID, Predicate: "assigns", ToRoleIdx: 1}
			reverse := AdjacencyEdge{FromEntity: right.ID, ToEntity: left.ID, Predicate: "assigns", FromRoleIdx: 1}
			if !slices.Equal(got.Adjacency.NeighborsByEntity[left.ID], []AdjacencyEdge{forward}) ||
				!slices.Equal(got.Adjacency.NeighborsByEntity[right.ID], []AdjacencyEdge{reverse}) {
				t.Fatalf("synthesized adjacency = %v", got.Adjacency.NeighborsByEntity)
			}
			got.Ledger.Observations[root.ID].CitesObsIDs[0] = "changed"
			got.Ledger.Claims[claim.ID].ArgMentionIDs[0] = "changed"
			overlayAssertJSON(t, base, before)
			overlayAssertJSON(t, items, input)
		})
	}
}

func overlayRule(path string) RuleDef {
	return RuleDef{ID: "derive-relates", MangleClause: "relates(X, Y) :- assigns(X, Y).", HeadPredicate: "relates", HeadArity: 2, Lifecycle: LifecycleActive, OriginSpace: path}
}

func overlayTombstone(id string, target TombstoneTargetKind, targetID string) Tombstone {
	return Tombstone{ID: id, TargetKind: target, TargetID: targetID, Reason: "superseded", Author: overlayOwner()}
}

func testOverlayPlanBoundaries(t *testing.T) {
	base, cat := overlaySpace(t), overlayCatalog(t, AgentModeAutopilot)
	base.Ledger.Observations["withdraw-me"] = overlayObservation("withdraw-me")
	cat.EntityRegistry["foreign:a"] = EntityMeta{EntityID: "foreign:a", OwnerSpacePath: "/other"}
	cat.EntityRegistry["archived:a"] = EntityMeta{EntityID: "archived:a", OwnerSpacePath: overlayTestPath, Archived: true}
	cat.PeerLinks["foreign"] = PeerLink{LinkID: "foreign", Status: PeerLinkActive, SourceSpacePath: "/other", TargetSpacePath: "/third"}
	cat.PeerLinks["incoming"] = PeerLink{LinkID: "incoming", Status: PeerLinkActive, SourceSpacePath: "/other", TargetSpacePath: overlayTestPath}
	observation := overlayObservation("foreign")
	observation.SpacePath = "/other"
	term := overlayKind("foreign_task")
	term.OriginSpace = "/other"
	rule := overlayRule("/other")
	reserved := overlayTombstone(ArchiveTombstonePrefix+"fake", TargetObservation, "withdraw-me")
	stamped := overlayTombstone("manual", TargetObservation, "withdraw-me")
	stamped.ArchiveBatchID = "fake-batch"
	card := overlayPrinciple()
	card.AllowedPurposes = nil
	for _, tc := range []struct {
		name, id string
		item     OverlayItem
	}{
		{"foreign_entity", "foreign:reg", OverlayItem{Kind: ItemEntityReg, EntityReg: &EntityMeta{EntityID: "foreign:reg", OwnerSpacePath: "/other"}}},
		{"foreign_observation", observation.ID, OverlayItem{Kind: ItemObservation, Observation: &observation}},
		{"foreign_wiki", "foreign:a", overlayWiki("foreign:a", "draft", 1)},
		{"archived_wiki", "archived:a", overlayWiki("archived:a", "draft", 1)},
		{"wiki_without_registration", "missing:a", overlayWiki("missing:a", "draft", 0)},
		{"foreign_term", term.Name, OverlayItem{Kind: ItemTermDef, TermDef: &term}},
		{"foreign_rule", rule.ID, OverlayItem{Kind: ItemRuleDef, RuleDef: &rule}},
		{"foreign_propose", "outside", OverlayItem{Kind: ItemPeerLinkPropose, PeerLinkPropose: &ProposePeerLinkReq{
			LinkID: "outside", SourceSpacePath: "/other", SourceEntityID: "foreign:a", TargetSpacePath: overlayTestPath, TargetEntityID: "local:a",
			Predicate: "assigns", EvidenceOriginSpace: "/other", EvidenceClaimID: "claim:a",
		}}},
		{"foreign_revoke", "foreign", OverlayItem{Kind: ItemPeerLinkRevoke, PeerLinkRevoke: &RevokePeerLinkReq{LinkID: "foreign", Reason: "superseded"}}},
		{"missing_revoke", "missing", OverlayItem{Kind: ItemPeerLinkRevoke, PeerLinkRevoke: &RevokePeerLinkReq{LinkID: "missing", Reason: "superseded"}}},
		{"reserved_tombstone_prefix", reserved.ID, OverlayItem{Kind: ItemTombstone, Tombstone: &reserved}},
		{"reserved_archive_batch", stamped.ID, OverlayItem{Kind: ItemTombstone, Tombstone: &stamped}},
		{"invalid_principle", card.ID, OverlayItem{Kind: ItemPrincipleCard, PrincipleCard: &card}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := overlayOntologyItems()
			// Give the invalid principle a distinct key so a valid card survives in the input.
			item := tc.item
			if item.Kind == ItemPrincipleCard {
				bad := *item.PrincipleCard
				bad.ID = "bad-principle"
				item.PrincipleCard = &bad
			}
			fixtureID := tc.id
			if item.Kind == ItemPrincipleCard {
				fixtureID = item.PrincipleCard.ID
			}
			overlayPut(items, item, fixtureID)
			beforeBase, beforeCat, beforeItems := overlayJSON(t, base), overlayJSON(t, cat), overlayJSON(t, items)
			_, err := BuildOverlayApplyPlan(overlayTestPath, base, cat, items)
			overlayAssertJSON(t, base, beforeBase)
			overlayAssertJSON(t, cat, beforeCat)
			overlayAssertJSON(t, items, beforeItems)
			// PENDING_IMPL: reject mixed valid and prohibited input as a batch.
			overlayPending(t)
			if err == nil {
				t.Fatal("plan accepted invalid item")
			}
			if item.Kind == ItemPrincipleCard {
				overlayErrorIs(t, err, ErrInvalidPrincipleCard)
			}
		})
	}
	t.Run("local_wiki_registration_and_incoming_revoke", func(t *testing.T) {
		items := overlayOntologyItems()
		reg := EntityMeta{EntityID: "local:a", OwnerSpacePath: overlayTestPath, ObjectKind: ObjectKindEntity}
		doc := overlayWiki(reg.EntityID, "draft", 0)
		revoke := RevokePeerLinkReq{LinkID: "incoming", Reason: "superseded"}
		rule := overlayRule(overlayTestPath)
		overlayPut(items, OverlayItem{Kind: ItemEntityReg, EntityReg: &reg}, reg.EntityID)
		overlayPut(items, doc, reg.EntityID)
		overlayPut(items, OverlayItem{Kind: ItemPeerLinkRevoke, PeerLinkRevoke: &revoke}, revoke.LinkID)
		overlayPut(items, OverlayItem{Kind: ItemRuleDef, RuleDef: &rule}, rule.ID)
		got, err := BuildOverlayApplyPlan(overlayTestPath, base, cat, items)
		// PENDING_IMPL: legitimate paired writes and target-side revokes belong in separate buckets.
		overlayPending(t)
		overlayErrorIs(t, err, nil)
		overlayAssertJSON(t, got.WikiDocs, overlayJSON(t, []OverlayWikiDoc{*doc.WikiDoc}))
		overlayAssertJSON(t, got.Entities, overlayJSON(t, []EntityMeta{reg}))
		overlayAssertJSON(t, got.PeerLinkRevokes, overlayJSON(t, []RevokePeerLinkReq{revoke}))
		overlayAssertJSON(t, got.Mutation.Rules, overlayJSON(t, []RuleDef{rule}))
	})
}

func testOverlaySoftDrift(t *testing.T) {
	for _, tc := range []struct {
		name       string
		next, base uint64
		drift      bool
	}{
		{"zero_value_no_underflow", 0, 0, false},
		{"first_revision_not_yet_used", 1, 0, false},
		{"next_id_is_not_current_revision", 8, 7, false},
		{"advanced_with_unrelated_ledger_write", 9, 7, true},
		{"older_base_counter", 8, 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			space := SpaceState{NextRevID: tc.next}
			if tc.drift {
				space.Ledger = NewSpaceLedger()
				space.Ledger.Observations["unrelated"] = overlayObservation("unrelated")
			}
			items := make(map[string]OverlayItem)
			overlayPut(items, overlayWiki("task:a", "edit", 2), "task:a")
			got := DetectOverlayConflicts(tc.base, space, CatalogState{}, map[string]uint64{"task:a": 2}, items)
			// PENDING_IMPL: soft drift compares committed revision IDs, and is not a conflict.
			overlayPending(t)
			if got.SoftDrift != tc.drift || len(got.Conflicts) != 0 {
				t.Fatalf("drift report = %+v, want soft drift %v and no conflicts", got, tc.drift)
			}
		})
	}
}

func overlayCheckConflict(t *testing.T, space SpaceState, cat CatalogState, wikiVersions map[string]uint64, item OverlayItem, id string, want OverlayConflictKind) {
	t.Helper()
	key := overlayFixtureKey(item, id)
	got := DetectOverlayConflicts(3, space, cat, wikiVersions, map[string]OverlayItem{key: item})
	// PENDING_IMPL: require the exact kind and key, and no false positives on controls.
	overlayPending(t)
	if want == "" {
		if len(got.Conflicts) != 0 {
			t.Fatalf("unexpected conflicts: %+v", got.Conflicts)
		}
		return
	}
	if len(got.Conflicts) != 1 || got.Conflicts[0].Kind != want || got.Conflicts[0].ItemKey != key {
		t.Fatalf("conflicts = %+v, want exactly %s on %q", got.Conflicts, want, key)
	}
}

func testOverlayConflictMatrix(t *testing.T) {
	t.Run("wiki_versions", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			base, live uint64
			want       OverlayConflictKind
		}{
			{"concurrent_edit", 2, 3, ConflictWikiVersion},
			{"concurrent_create", 0, 1, ConflictWikiVersion},
			{"concurrent_delete", 2, 0, ConflictWikiVersion},
			{"same_version", 2, 2, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				versions := make(map[string]uint64)
				if tc.live > 0 {
					versions["task:a"] = tc.live
				}
				overlayCheckConflict(t, SpaceState{NextRevID: 5}, CatalogState{}, versions, overlayWiki("task:a", "proposal", tc.base), "task:a", tc.want)
			})
		}
	})
	t.Run("entity_exists", func(t *testing.T) {
		for _, tc := range []struct {
			name, path string
			archived   bool
			kind       ObjectKind
			want       OverlayConflictKind
		}{
			{"foreign_owner", "/other", false, ObjectKindEntity, ConflictEntityExists},
			{"archived_same_owner", overlayTestPath, true, ObjectKindEntity, ConflictEntityExists},
			{"different_kind", overlayTestPath, false, ObjectKindType, ConflictEntityExists},
			{"same_effective_kind", overlayTestPath, false, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cat := overlayCatalog(t, AgentModeAutopilot)
				cat.EntityRegistry["task:a"] = EntityMeta{EntityID: "task:a", OwnerSpacePath: tc.path, Archived: tc.archived, ObjectKind: tc.kind}
				proposed := EntityMeta{EntityID: "task:a", OwnerSpacePath: overlayTestPath, ObjectKind: ObjectKindEntity}
				overlayCheckConflict(t, overlaySpace(t), cat, nil, OverlayItem{Kind: ItemEntityReg, EntityReg: &proposed}, proposed.EntityID, tc.want)
			})
		}
	})
	t.Run("ledger_ids", testOverlayLedgerConflicts)
	t.Run("missing_or_inactive_targets", testOverlayTargetConflicts)
	t.Run("peer_links", testOverlayPeerConflicts)
	t.Run("ontology", testOverlayOntologyConflicts)
}

func testOverlayLedgerConflicts(t *testing.T) {
	space := overlaySpace(t)
	obs, mention, claim := overlayObservation("obs"), overlayMention("obs", "a"), overlayClaim("claim", "obs")
	link := MentionLink{ID: "link", ObsID: obs.ID, LeftMentionID: "obs:a", RightMentionID: "obs:b", Kind: MentionPossiblySame, Author: overlayOwner()}
	tomb := overlayTombstone("tomb", TargetObservation, "older")
	space.Ledger.Observations[obs.ID] = obs
	space.Ledger.Mentions[mention.ID] = mention
	space.Ledger.Mentions["obs:b"] = overlayMention(obs.ID, "b")
	space.Ledger.Claims[claim.ID] = claim
	space.Ledger.MentionLinks[link.ID] = link
	space.Ledger.Tombstones[tomb.ID] = tomb
	space.Ledger.Observations["older"] = overlayObservation("older")
	space.Ontology.Terms["task"] = overlayKind("task")
	space.Ontology.Terms["assigns"] = overlayTaskPredicate()
	// Keep the replayed tombstone's target active to isolate the ledger ID check.
	restore := overlayTombstone("restore", TargetTombstone, tomb.ID)
	restore.Seq = 2
	tomb.Seq = 1
	space.Ledger.Tombstones[tomb.ID] = tomb
	space.Ledger.Tombstones[restore.ID] = restore
	if !IsObservationActive(space.Ledger, "older", 0) {
		t.Fatal("fixture requires an active withdrawal target")
	}
	for _, tc := range []struct {
		name, id string
		item     OverlayItem
		edit     func(OverlayItem)
	}{
		{"observation", obs.ID, OverlayItem{Kind: ItemObservation, Observation: &obs}, func(item OverlayItem) { item.Observation.Excerpt = "different" }},
		{"mention", mention.ID, OverlayItem{Kind: ItemMention, Mention: &mention}, func(item OverlayItem) { item.Mention.SurfaceText = "different" }},
		{"claim", claim.ID, OverlayItem{Kind: ItemClaim, Claim: &claim}, func(item OverlayItem) { item.Claim.ArgMentionIDs = []string{"obs:b", "obs:a"} }},
		{"mention_link", link.ID, OverlayItem{Kind: ItemMentionLink, MentionLink: &link}, func(item OverlayItem) { item.MentionLink.Kind = MentionCannotLink }},
		{"tombstone", tomb.ID, OverlayItem{Kind: ItemTombstone, Tombstone: &tomb}, func(item OverlayItem) { item.Tombstone.Reason = "different" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("matching_payload", func(t *testing.T) {
				overlayCheckConflict(t, space, CatalogState{}, nil, tc.item, tc.id, "")
			})
			t.Run("same_id_changed_payload", func(t *testing.T) {
				tc.edit(tc.item)
				overlayCheckConflict(t, space, CatalogState{}, nil, tc.item, tc.id, ConflictLedgerID)
			})
		})
	}
}

func testOverlayTargetConflicts(t *testing.T) {
	space := overlaySpace(t)
	retired := overlayObservation("retired")
	space.Ledger.Observations[retired.ID] = retired
	claim := overlayClaim("retired-claim", retired.ID)
	space.Ledger.Claims[claim.ID] = claim
	link := MentionLink{ID: "retired-link", ObsID: retired.ID, LeftMentionID: "retired:a", RightMentionID: "retired:b", Kind: MentionPossiblySame, Author: overlayOwner()}
	space.Ledger.MentionLinks[link.ID] = link
	withdraw := overlayTombstone("retire-observation", TargetObservation, retired.ID)
	withdraw.Seq = 1
	space.Ledger.Tombstones[withdraw.ID] = withdraw
	stale := overlayTombstone("already-undone", TargetClaim, claim.ID)
	stale.Seq = 2
	undo := overlayTombstone("undo", TargetTombstone, stale.ID)
	undo.Seq = 3
	space.Ledger.Tombstones[stale.ID], space.Ledger.Tombstones[undo.ID] = stale, undo
	if IsClaimActive(space.Ledger, claim.ID, 0) || IsMentionLinkActive(space.Ledger, link.ID, 0) || IsTombstoneEffective(space.Ledger, stale.ID, 0) {
		t.Fatal("fixture failed to retract dependent evidence")
	}
	for _, tc := range []struct {
		name string
		kind TombstoneTargetKind
		id   string
	}{
		{"missing_observation", TargetObservation, "missing"},
		{"inactive_observation", TargetObservation, retired.ID},
		{"cascaded_claim", TargetClaim, claim.ID},
		{"cascaded_mention_link", TargetMentionLink, link.ID},
		{"ineffective_tombstone", TargetTombstone, stale.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tomb := overlayTombstone("new-withdrawal", tc.kind, tc.id)
			overlayCheckConflict(t, space, CatalogState{}, nil, OverlayItem{Kind: ItemTombstone, Tombstone: &tomb}, tomb.ID, ConflictTargetMissing)
		})
	}
	t.Run("target_created_in_overlay", func(t *testing.T) {
		obs := overlayObservation("new-observation")
		tomb := overlayTombstone("new-withdrawal", TargetObservation, obs.ID)
		items := make(map[string]OverlayItem)
		overlayPut(items, OverlayItem{Kind: ItemTombstone, Tombstone: &tomb}, tomb.ID)
		overlayPut(items, OverlayItem{Kind: ItemObservation, Observation: &obs}, obs.ID)
		if IsObservationActive(space.Ledger, obs.ID, 0) {
			t.Fatal("target unexpectedly exists in base")
		}
		got := DetectOverlayConflicts(0, space, CatalogState{}, nil, items)
		// PENDING_IMPL: targets created in the same overlay must be accepted.
		overlayPending(t)
		if len(got.Conflicts) != 0 {
			t.Fatalf("in-overlay target conflicts = %+v", got.Conflicts)
		}
	})
}

func testOverlayPeerConflicts(t *testing.T) {
	cat := overlayCatalog(t, AgentModeAutopilot)
	cat.PeerLinks["active"] = PeerLink{LinkID: "active", SourceSpacePath: overlayTestPath, TargetSpacePath: "/other", Status: PeerLinkActive}
	cat.PeerLinks["revoked"] = PeerLink{LinkID: "revoked", SourceSpacePath: overlayTestPath, TargetSpacePath: "/other", Status: PeerLinkRevoked}
	t.Run("proposal_collision", func(t *testing.T) {
		req := ProposePeerLinkReq{LinkID: "active", SourceSpacePath: overlayTestPath, SourceEntityID: "task:a", TargetSpacePath: "/other", TargetEntityID: "task:b", Predicate: "assigns", EvidenceOriginSpace: overlayTestPath, EvidenceClaimID: "claim:a"}
		overlayCheckConflict(t, overlaySpace(t), cat, nil, OverlayItem{Kind: ItemPeerLinkPropose, PeerLinkPropose: &req}, req.LinkID, ConflictPeerLink)
	})
	for _, tc := range []struct {
		id   string
		want OverlayConflictKind
	}{
		{"active", ""}, {"missing", ConflictPeerLink}, {"revoked", ConflictPeerLink},
	} {
		t.Run("revoke_"+tc.id, func(t *testing.T) {
			req := RevokePeerLinkReq{LinkID: tc.id, Reason: "superseded"}
			overlayCheckConflict(t, overlaySpace(t), cat, nil, OverlayItem{Kind: ItemPeerLinkRevoke, PeerLinkRevoke: &req}, req.LinkID, tc.want)
		})
	}
}

func testOverlayOntologyConflicts(t *testing.T) {
	t.Run("term_arity", func(t *testing.T) {
		space := overlaySpace(t)
		term := overlayTaskPredicate()
		space.Ontology.Terms["task"] = overlayKind("task")
		space.Ontology.Terms[term.Name] = term
		term.Roles = term.Roles[:1]
		overlayCheckConflict(t, space, CatalogState{}, nil, OverlayItem{Kind: ItemTermDef, TermDef: &term}, term.Name, ConflictOntology)
	})
	t.Run("incompatible_rule", func(t *testing.T) {
		space := overlaySpace(t)
		assigns, relates := overlayTaskPredicate(), overlayTaskPredicate()
		relates.Name = "relates"
		space.Ontology.Terms["task"], space.Ontology.Terms[assigns.Name], space.Ontology.Terms[relates.Name] = overlayKind("task"), assigns, relates
		rule := overlayRule(overlayTestPath)
		space.Ontology.Rules[rule.ID] = rule
		rule.MangleClause = "relates(Y, X) :- assigns(X, Y)."
		overlayCheckConflict(t, space, CatalogState{}, nil, OverlayItem{Kind: ItemRuleDef, RuleDef: &rule}, rule.ID, ConflictOntology)
	})
	for _, tc := range []struct {
		status PrincipleLifecycle
		want   OverlayConflictKind
	}{
		{PrincipleApproved, ConflictOntology}, {PrincipleOneShotGrant, ConflictOntology},
		{PrincipleRevoked, ConflictOntology}, {PrincipleCandidate, ""},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			space := overlaySpace(t)
			old := overlayPrinciple()
			old.Lifecycle = tc.status
			if tc.status == PrincipleOneShotGrant {
				old.BoundCaseID = "demo-case"
			}
			space.Ontology.Principles[old.ID] = old
			newCard := overlayPrinciple()
			newCard.Title = "replacement candidate"
			overlayCheckConflict(t, space, CatalogState{}, nil, OverlayItem{Kind: ItemPrincipleCard, PrincipleCard: &newCard}, newCard.ID, tc.want)
		})
	}
}

func testOverlayDiff(t *testing.T) {
	from, to := make(map[string]OverlayItem), make(map[string]OverlayItem)
	groups := map[string][]string{"added": {}, "modified": {}, "removed": {}}
	for _, suffix := range []string{"z", "a"} {
		add := overlayWiki("task:add-"+suffix, "draft", 0)
		remove := overlayWiki("task:remove-"+suffix, "draft", 0)
		original := overlayWiki("task:edit-"+suffix, "draft", 2)
		edited := overlayWiki(original.WikiDoc.EntityID, "draft", 3)
		addKey := overlayFixtureKey(add, add.WikiDoc.EntityID)
		removeKey := overlayFixtureKey(remove, remove.WikiDoc.EntityID)
		editKey := overlayFixtureKey(original, original.WikiDoc.EntityID)
		to[addKey], from[removeKey], from[editKey], to[editKey] = add, remove, original, edited
		groups["added"] = append(groups["added"], addKey)
		groups["removed"] = append(groups["removed"], removeKey)
		groups["modified"] = append(groups["modified"], editKey)
	}
	same := overlayWiki("task:same", "unchanged", 2)
	sameKey := overlayFixtureKey(same, same.WikiDoc.EntityID)
	from[sameKey], to[sameKey] = same, overlayWiki("task:same", "unchanged", 2)
	got := DiffOverlayItemMaps(from, to)
	reverse := DiffOverlayItemMaps(to, from)
	// PENDING_IMPL: explicit key sets distinguish payload changes from pointer changes.
	overlayPending(t)
	for _, group := range groups {
		slices.Sort(group)
	}
	for _, tc := range []struct {
		diff           OverlayItemDiff
		added, removed []string
	}{
		{got, groups["added"], groups["removed"]}, {reverse, groups["removed"], groups["added"]},
	} {
		if !slices.Equal(tc.diff.Added, tc.added) || !slices.Equal(tc.diff.Removed, tc.removed) || !slices.Equal(tc.diff.Modified, groups["modified"]) || tc.diff.Summary == "" {
			t.Fatalf("diff = %+v; want added=%v modified=%v removed=%v and a summary", tc.diff, tc.added, groups["modified"], tc.removed)
		}
	}
}

func testOverlayApplyGate(t *testing.T) {
	owner := overlayOwner()
	reader := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:overlay-reader"}
	writer := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:overlay-writer"}
	outsider := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:outsider"}
	agent := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:overlay", OnBehalfOfUser: writer.IdentityID}
	meta := OverlayMeta{SpacePath: overlayTestPath, Status: OverlayDraft, CurrentRev: 4, AuthorPrincipal: reader}
	for _, tc := range []struct {
		name     string
		mode     AgentMode
		actor    protocol.CallerPrincipal
		decision WriteGateOutcome
		want     error
	}{
		{"autopilot_reader", AgentModeAutopilot, reader, WriteGatePending, ErrOverlayReviewRequired},
		{"review_required_non_owner", AgentModeReviewRequired, writer, WriteGatePending, ErrOverlayReviewRequired},
		{"review_required_owner", AgentModeReviewRequired, owner, WriteGateDirect, nil},
		{"review_required_agent", AgentModeReviewRequired, agent, WriteGatePending, ErrOverlayReviewRequired},
		{"read_only_agent", AgentModeReadOnly, agent, WriteGateReject, ErrAgentModeReadOnly},
		{"autopilot_delegated_agent", AgentModeAutopilot, agent, WriteGateDirect, nil},
		{"autopilot_no_permissions", AgentModeAutopilot, outsider, WriteGateReject, ErrPermissionDenied},
		{"invalid_principal", AgentModeAutopilot, protocol.CallerPrincipal{}, "", protocol.ErrInvalidPrincipal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := overlayCatalog(t, tc.mode)
			cat, err := GrantPermission(cat, owner, overlayTestPath, reader.IdentityID, PermRead)
			if err == nil {
				cat, err = GrantPermission(cat, owner, overlayTestPath, writer.IdentityID, PermRead|PermWrite)
			}
			if err == nil {
				cat, err = SetAgentCeiling(cat, owner, AgentCeiling{AgentID: agent.IdentityID, MaxPerm: PermRead | PermWrite, AllowedPrefixes: []string{overlayTestPath}})
			}
			if err != nil {
				t.Fatal(err)
			}
			decision, gateErr := EvaluateV2WriteGate(cat, tc.actor, overlayTestPath)
			if tc.decision == "" {
				overlayErrorIs(t, gateErr, tc.want)
			} else if gateErr != nil || decision.Outcome != tc.decision {
				t.Fatalf("V2 gate fixture: got %+v, %v; want %s", decision, gateErr, tc.decision)
			}
			got := EvaluateOverlayApplyGate(cat, meta, tc.actor, 4, 1)
			// PENDING_IMPL: reuse V2 write-gate outcomes without granting author privileges.
			overlayPending(t)
			overlayErrorIs(t, got, tc.want)
		})
	}
	t.Run("overlay_preconditions", func(t *testing.T) {
		cat := overlayCatalog(t, AgentModeAutopilot)
		archived, _, err := ArchiveSpace(cat, owner, ArchiveSpaceReq{SpacePath: overlayTestPath, ConfirmPath: overlayTestPath, Reason: "test"})
		if err != nil || !archived.Spaces[overlayTestPath].Archived {
			t.Fatalf("archive fixture: %v", err)
		}
		for _, tc := range []struct {
			name     string
			catalog  CatalogState
			expected uint64
			count    int
			want     error
		}{
			{"stale_review", cat, 3, 1, ErrStaleOverlayRevision},
			{"no_net_items", cat, 4, 0, ErrOverlayEmpty},
			{"archived_space", archived, 4, 1, ErrSpaceArchived},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := EvaluateOverlayApplyGate(tc.catalog, meta, owner, tc.expected, tc.count)
				// PENDING_IMPL: fail closed before applying to a stale or ineligible overlay.
				overlayPending(t)
				overlayErrorIs(t, got, tc.want)
			})
		}
	})
}

func testOverlayLifecycle(t *testing.T) {
	cat := overlayCatalog(t, AgentModeAutopilot)
	for _, status := range []OverlayStatus{OverlayDraft, OverlayPendingReview, OverlayApplied, OverlayDiscarded} {
		t.Run(string(status), func(t *testing.T) {
			meta := OverlayMeta{SpacePath: overlayTestPath, Status: status, CurrentRev: 4}
			checks := []struct {
				name string
				run  func() error
				want error
			}{
				{"write_or_checkpoint", func() error { return ValidateOverlayWriteOrCheckpoint(meta) }, nil},
				{"rollback", func() error { return ValidateOverlayRollback(meta, 4, 1) }, nil},
				{"submit_review", func() error { return ValidateOverlaySubmitReview(meta) }, nil},
				{"discard", func() error { return ValidateOverlayDiscard(meta) }, nil},
				{"apply", func() error { return EvaluateOverlayApplyGate(cat, meta, overlayOwner(), 4, 1) }, nil},
			}
			for _, check := range checks {
				t.Run(check.name, func(t *testing.T) {
					got := check.run()
					// PENDING_IMPL: terminal states reject every write, pending permits edits but not resubmission.
					overlayPending(t)
					switch {
					case status == OverlayApplied, status == OverlayDiscarded:
						overlayErrorIs(t, got, ErrOverlayTerminal)
					case status == OverlayPendingReview && check.name == "submit_review":
						if got == nil {
							t.Fatal("accepted submit review for pending overlay")
						}
					default:
						overlayErrorIs(t, got, check.want)
					}
				})
			}
		})
	}
	t.Run("rollback_revision_guard", func(t *testing.T) {
		meta := OverlayMeta{Status: OverlayPendingReview, CurrentRev: 4}
		for _, tc := range []struct {
			name             string
			expected, target uint64
			stale            bool
		}{
			{"stale", 3, 1, true}, {"zero_target", 4, 0, false},
			{"current_target", 4, 4, false}, {"future_target", 4, 5, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := ValidateOverlayRollback(meta, tc.expected, tc.target)
				// PENDING_IMPL: a rollback requires current CAS and an earlier positive revision.
				overlayPending(t)
				if tc.stale {
					overlayErrorIs(t, got, ErrStaleOverlayRevision)
				} else if got == nil {
					t.Fatalf("accepted rollback target %d from %d", tc.target, meta.CurrentRev)
				}
			})
		}
	})
	t.Run("empty_plan", func(t *testing.T) {
		chain := []OverlayRevisionDelta{overlayRevision(1, 0, 0)}
		items, foldErr := MaterializeOverlayItems(chain, nil)
		_, err := BuildOverlayApplyPlan(overlayTestPath, overlaySpace(t), cat, items)
		// PENDING_IMPL: an empty folded map cannot produce an apply plan.
		overlayPending(t)
		overlayErrorIs(t, foldErr, nil)
		overlayErrorIs(t, err, ErrOverlayEmpty)
	})
}

func testOverlayCombinedConflicts(t *testing.T) {
	space, cat := overlaySpace(t), overlayCatalog(t, AgentModeAutopilot)
	space.NextRevID = 9
	obs := overlayObservation("obs")
	space.Ledger.Observations[obs.ID] = obs
	obs.Excerpt = "changed"
	entity := EntityMeta{EntityID: "task:archived", OwnerSpacePath: overlayTestPath}
	archived := entity
	archived.Archived = true
	cat.EntityRegistry[entity.EntityID] = archived
	items, wanted := make(map[string]OverlayItem), make(map[string]OverlayConflictKind)
	for _, tc := range []struct {
		item OverlayItem
		id   string
		kind OverlayConflictKind
	}{
		{overlayWiki("task:a", "edit", 2), "task:a", ConflictWikiVersion},
		{OverlayItem{Kind: ItemObservation, Observation: &obs}, obs.ID, ConflictLedgerID},
		{OverlayItem{Kind: ItemEntityReg, EntityReg: &entity}, entity.EntityID, ConflictEntityExists},
	} {
		key := overlayFixtureKey(tc.item, tc.id)
		items[key], wanted[key] = tc.item, tc.kind
	}
	got := DetectOverlayConflicts(7, space, cat, map[string]uint64{"task:a": 3}, items)
	// PENDING_IMPL: conflict detection must not short-circuit or erase the drift signal.
	overlayPending(t)
	if !got.SoftDrift || len(got.Conflicts) != len(wanted) {
		t.Fatalf("report = %+v; want soft drift and all three conflicts", got)
	}
	for _, conflict := range got.Conflicts {
		if kind, ok := wanted[conflict.ItemKey]; !ok || kind != conflict.Kind {
			t.Fatalf("unexpected or duplicate conflict %+v", conflict)
		}
		delete(wanted, conflict.ItemKey)
	}
}

func testOverlayHistoricalAdjacency(t *testing.T) {
	base := overlaySpace(t)
	historical := overlayTaskPredicate()
	historical.Name = "historical_assigns"
	effective := EffectiveOntology{Terms: map[string]TermDef{historical.Name: historical, "task": overlayKind("task")}}
	base.Revisions = []Revision{{EffectiveOntology: &effective}}
	oldObs, oldClaim := overlayObservation("old"), overlayClaim("claim:old", "old")
	oldClaim.Predicate = historical.Name
	base.Ledger.Observations[oldObs.ID], base.Ledger.Claims[oldClaim.ID] = oldObs, oldClaim
	for _, side := range []string{"a", "b"} {
		mention := overlayMention(oldObs.ID, side)
		base.Ledger.Mentions[mention.ID] = mention
	}
	// Leave the stored index empty; the historical predicate exists only in the revision snapshot.
	control := RebuildSpaceAdjacency(effective, base)
	if len(control.NeighborsByEntity["old:a"]) != 1 || len(base.Adjacency.NeighborsByEntity) != 0 {
		t.Fatal("expected a historical edge absent from the stored adjacency index")
	}
	before := overlayJSON(t, base)
	got, err := SynthesizeOverlaySpaceState(base, nil, overlayOntologyItems())
	overlayAssertJSON(t, base, before)
	// PENDING_IMPL: rebuild adjacency with missing terms from the footprint ontology.
	overlayPending(t)
	overlayErrorIs(t, err, nil)
	if !slices.Equal(got.Adjacency.NeighborsByEntity["old:a"], control.NeighborsByEntity["old:a"]) {
		t.Fatalf("historical edge missing from rebuilt adjacency: %+v", got.Adjacency.NeighborsByEntity)
	}
}
