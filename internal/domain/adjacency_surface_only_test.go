package domain

import (
	"slices"
	"testing"
)

func TestAdjacencySurfaceOnly(t *testing.T) {
	t.Parallel()
	const (
		candidate = "mention:ambig-1"
		formal    = "org:xinghai"
		other     = "mention:ambig-2"
	)
	for _, tc := range []struct {
		name          string
		left, right   string
		link          bool
		claim         bool
		retractClaim  bool
		registered    string
		wantNative    []string
		wantUnindexed []string
	}{
		{name: "standalone_surface_mention", left: candidate, wantUnindexed: []string{candidate}},
		{name: "surface_endpoint_on_left", left: candidate, right: formal, link: true, wantNative: []string{formal}, wantUnindexed: []string{candidate}},
		{name: "surface_endpoint_on_right", left: formal, right: candidate, link: true, wantNative: []string{formal}, wantUnindexed: []string{candidate}},
		{name: "both_endpoints_surface_only", left: candidate, right: other, link: true, wantUnindexed: []string{candidate, other}},
		{name: "registered_surface_endpoint_on_left", left: candidate, right: other, link: true, registered: candidate, wantNative: []string{candidate}, wantUnindexed: []string{other}},
		{name: "registered_surface_endpoint_on_right", left: other, right: candidate, link: true, registered: candidate, wantNative: []string{candidate}, wantUnindexed: []string{other}},
		{name: "active_claim_still_produces_native_footprint", left: candidate, right: formal, link: true, claim: true, wantNative: []string{candidate, formal}},
		{name: "retracted_claim_does_not_justify_native_footprint", left: candidate, right: formal, link: true, claim: true, retractClaim: true, wantNative: []string{formal}, wantUnindexed: []string{candidate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := surfaceOnlyAdjacencyState(t, tc.left, tc.right, tc.link, tc.claim, tc.retractClaim)
			onto := ResolveEffectiveOntology(nil, state.Ontology, nil, "")
			adj := RebuildSpaceAdjacency(onto, state)
			if tc.link {
				for _, ends := range [][2]string{{tc.left, tc.right}, {tc.right, tc.left}} {
					want := AdjacencyEdge{FromEntity: ends[0], ToEntity: ends[1], Predicate: "$possibly_same", IsCandidate: true}
					if got := adj.NeighborsByEntity[ends[0]]; !slices.Equal(got, []AdjacencyEdge{want}) {
						t.Fatalf("adjacency at %q = %+v, want exactly %+v", ends[0], got, want)
					}
				}
			} else if len(adj.NeighborsByEntity) != 0 {
				t.Fatalf("standalone mention invented an edge: %+v", adj.NeighborsByEntity)
			}
			state.Adjacency = adj
			cat, err := NewBootstrapCatalogState(surfaceAuthor103().IdentityID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.registered != "" {
				// Formal registration is an independent reason to retain the native mention footprint.
				cat.EntityRegistry[tc.registered] = EntityMeta{EntityID: tc.registered, OwnerSpacePath: state.SpacePath, Visibility: VisibilityPublic, ObjectKind: ObjectKindEntity}
			}
			registeredBefore := cat.EntityRegistry[tc.registered]
			next := SyncCatalogFootprint(cat, state)
			if tc.registered != "" && next.EntityRegistry[tc.registered] != registeredBefore {
				t.Fatalf("registered metadata changed: got %+v, want %+v", next.EntityRegistry[tc.registered], registeredBefore)
			}
			for _, id := range tc.wantNative {
				if got := next.EntityFootprints[id]; !slices.Contains(got, FootprintEntry{
					SpacePath: state.SpacePath, LinkKind: FootprintNative,
				}) {
					t.Errorf("%q lost its native footprint: %+v", id, got)
				}
				if got := next.EntityRegistry[id]; got.EntityID != id || got.OwnerSpacePath != state.SpacePath {
					t.Errorf("%q lost its registry entry: %+v", id, got)
				}
			}
			if tc.claim {
				want := !tc.retractClaim
				if got := len(next.EntityFactIndex[candidate]); (got == 1) != want || got > 1 {
					t.Errorf("candidate fact index has %d entries, want one iff claim is active (%t)", got, want)
				}
			}
			for _, id := range tc.wantUnindexed {
				t.Run(id, func(t *testing.T) {
					_, shell := next.EntityRegistry[id]
					footprints := next.EntityFootprints[id]
					if shell || len(footprints) != 0 || len(next.EntityFactIndex[id]) != 0 {
						t.Fatalf("surface-only mention %q polluted the catalog: registry=%t footprints=%+v facts=%+v", id, shell, footprints, next.EntityFactIndex[id])
					}
				})
			}
		})
	}
}

func surfaceOnlyAdjacencyState(t *testing.T, left, right string, link, claim, retractClaim bool) SpaceState {
	t.Helper()
	obs := surfaceObservation103()
	state, err := NewSpaceState(obs.SpacePath)
	if err != nil {
		t.Fatal(err)
	}
	items := make(map[string]OverlayItem)
	add := func(item OverlayItem) { items[item.ItemKey()] = item }
	add(OverlayItem{Kind: ItemObservation, Observation: &obs})
	add(OverlayItem{Kind: ItemTermDef, TermDef: &TermDef{Name: "company", Kind: TermEntityKind, OriginSpace: state.SpacePath, Lifecycle: LifecycleActive}})
	for _, id := range []string{left, right} {
		if id != "" {
			mention := surfaceMention103(id, 0, id != "org:xinghai")
			add(OverlayItem{Kind: ItemMention, Mention: &mention})
		}
	}
	if link {
		add(OverlayItem{Kind: ItemMentionLink, MentionLink: &MentionLink{
			ID: "link:candidate", ObsID: obs.ID, LeftMentionID: left, RightMentionID: right, Kind: MentionPossiblySame, Author: obs.Author,
		}})
	}
	if claim {
		add(OverlayItem{Kind: ItemTermDef, TermDef: &TermDef{
			Name: "observed_company", Kind: TermPredicate, Roles: []RoleDef{{Name: "company", EntityKind: "company"}},
			OriginSpace: state.SpacePath, Lifecycle: LifecycleActive,
		}})
		add(OverlayItem{Kind: ItemClaim, Claim: &Claim{
			ID: "claim:company", ObsID: obs.ID, Predicate: "observed_company", ArgMentionIDs: []string{left},
			Polarity: PolarityPositive, Author: obs.Author,
		}})
	}
	if retractClaim {
		add(OverlayItem{Kind: ItemTombstone, Tombstone: &Tombstone{
			ID: "tomb:claim", TargetKind: TargetClaim, TargetID: "claim:company", Reason: "withdrawn", Author: obs.Author,
		}})
	}
	state, err = SynthesizeOverlaySpaceState(state, nil, items)
	if err != nil {
		t.Fatalf("synthesize footprint fixture: %v", err)
	}
	return state
}

func TestAdjacencySurfaceOnlyCanonicalAliasRegistration(t *testing.T) {
	t.Parallel()
	const (
		unregistered = "mention:a"
		registered   = "mention:z"
		peer         = "org:peer"
	)
	for _, tc := range []struct {
		name     string
		withLink bool
	}{
		{name: "standalone_merge"},
		{name: "linked_merge", withLink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := surfaceOnlyAliasMergeState(t, unregistered, registered, peer, tc.withLink)
			onto := ResolveEffectiveOntology(nil, state.Ontology, nil, "")
			canon := ResolveCanonicalMentions(state.Ledger, 0)
			for _, id := range []string{unregistered, registered} {
				if got := canon.CanonicalByMention[id]; got != unregistered {
					t.Fatalf("canonical(%q) = %q, want %q", id, got, unregistered)
				}
			}
			state.Adjacency = RebuildSpaceAdjacency(onto, state)
			if tc.withLink {
				requireSurfaceOnlyCandidateAdjacency(t, state.Adjacency, unregistered, peer)
			} else if len(state.Adjacency.NeighborsByEntity) != 0 {
				t.Fatalf("standalone merge invented adjacency: %+v", state.Adjacency.NeighborsByEntity)
			}
			cat, err := NewBootstrapCatalogState(surfaceAuthor103().IdentityID)
			if err != nil {
				t.Fatal(err)
			}
			registeredMeta := EntityMeta{
				EntityID: registered, OwnerSpacePath: state.SpacePath,
				Visibility: VisibilityPublic, ObjectKind: ObjectKindEntity,
			}
			cat.EntityRegistry[registered] = registeredMeta
			for sync := 0; sync < 2; sync++ {
				cat = SyncCatalogFootprint(cat, state)
				if entry, ok := cat.EntityRegistry[unregistered]; ok {
					t.Fatalf("sync %d minted a registry shell for unregistered canonical alias %q: %+v", sync, unregistered, entry)
				}
				if footprints := cat.EntityFootprints[unregistered]; len(footprints) != 0 {
					t.Fatalf("sync %d minted a native footprint for unregistered canonical alias %q: %+v", sync, unregistered, footprints)
				}
				if got := cat.EntityRegistry[registered]; got != registeredMeta {
					t.Fatalf("sync %d changed registered raw alias metadata: got %+v, want %+v", sync, got, registeredMeta)
				}
				if tc.withLink {
					requireSurfaceOnlyCandidateAdjacency(t, state.Adjacency, unregistered, peer)
				}
			}
		})
	}
}

func surfaceOnlyAliasMergeState(t *testing.T, left, right, peer string, withLink bool) SpaceState {
	t.Helper()
	obs := surfaceObservation103()
	state, err := NewSpaceState(obs.SpacePath)
	if err != nil {
		t.Fatal(err)
	}
	items := make(map[string]OverlayItem)
	add := func(item OverlayItem) { items[item.ItemKey()] = item }
	add(OverlayItem{Kind: ItemObservation, Observation: &obs})
	add(OverlayItem{Kind: ItemTermDef, TermDef: &TermDef{
		Name: "company", Kind: TermEntityKind, OriginSpace: state.SpacePath, Lifecycle: LifecycleActive,
	}})
	for _, mc := range []struct {
		id          string
		surfaceOnly bool
	}{{left, true}, {right, true}, {peer, false}} {
		mention := surfaceMention103(mc.id, 0, mc.surfaceOnly)
		add(OverlayItem{Kind: ItemMention, Mention: &mention})
	}
	add(OverlayItem{Kind: ItemMentionLink, MentionLink: &MentionLink{
		ID: "link:same-as", ObsID: obs.ID, LeftMentionID: left, RightMentionID: right,
		Kind: MentionSameAs, Author: obs.Author,
	}})
	if withLink {
		add(OverlayItem{Kind: ItemMentionLink, MentionLink: &MentionLink{
			ID: "link:possibly-same", ObsID: obs.ID, LeftMentionID: right, RightMentionID: peer,
			Kind: MentionPossiblySame, Author: obs.Author,
		}})
	}
	state, err = SynthesizeOverlaySpaceState(state, nil, items)
	if err != nil {
		t.Fatalf("synthesize canonical alias fixture: %v", err)
	}
	return state
}

func TestAdjacencySurfaceOnlyClaimRetraction(t *testing.T) {
	t.Parallel()
	const (
		claimOnly = "mention:claim-only"
		explicit  = "mention:explicit"
		formal    = "org:xinghai"
	)
	cat, err := NewBootstrapCatalogState(surfaceAuthor103().IdentityID)
	if err != nil {
		t.Fatal(err)
	}
	explicitMeta := EntityMeta{
		EntityID: explicit, OwnerSpacePath: "/source",
		Visibility: VisibilityPublic, ObjectKind: ObjectKindEntity,
	}
	cat.EntityRegistry[explicit] = explicitMeta

	active := surfaceOnlyClaimRetractionState(t, claimOnly, explicit, formal, false)
	onto := ResolveEffectiveOntology(nil, active.Ontology, nil, "")
	active.Adjacency = RebuildSpaceAdjacency(onto, active)
	cat = SyncCatalogFootprint(cat, active)
	if _, ok := cat.EntityRegistry[claimOnly]; !ok {
		t.Fatal("active claim did not create the temporary registry shell fixture")
	}
	if len(cat.EntityFootprints[claimOnly]) == 0 || len(cat.EntityFactIndex[claimOnly]) == 0 {
		t.Fatalf("active claim missing candidate footprint or fact locator: footprints=%+v facts=%+v",
			cat.EntityFootprints[claimOnly], cat.EntityFactIndex[claimOnly])
	}
	if len(cat.EntityFootprints[explicit]) == 0 || len(cat.EntityFactIndex[explicit]) == 0 {
		t.Fatalf("active claim missing explicit endpoint footprint or fact locator: footprints=%+v facts=%+v",
			cat.EntityFootprints[explicit], cat.EntityFactIndex[explicit])
	}

	retracted := surfaceOnlyClaimRetractionState(t, claimOnly, explicit, formal, true)
	retracted.Adjacency = RebuildSpaceAdjacency(onto, retracted)
	requireSurfaceOnlyCandidateAdjacency(t, retracted.Adjacency, claimOnly, formal)
	requireSurfaceOnlyCandidateAdjacency(t, retracted.Adjacency, explicit, formal)
	for sync := 0; sync < 2; sync++ {
		cat = SyncCatalogFootprint(cat, retracted)
		for _, id := range []string{claimOnly, explicit} {
			if facts := cat.EntityFactIndex[id]; len(facts) != 0 {
				t.Fatalf("sync %d retained retracted-claim fact locators for %q: %+v", sync, id, facts)
			}
		}
		if footprints := cat.EntityFootprints[claimOnly]; len(footprints) != 0 {
			t.Fatalf("sync %d retained a sticky native footprint for claim-only candidate %q: %+v", sync, claimOnly, footprints)
		}
		if footprints := cat.EntityFootprints[explicit]; !slices.Contains(footprints, FootprintEntry{
			SpacePath: retracted.SpacePath, LinkKind: FootprintNative,
		}) {
			t.Fatalf("sync %d lost the explicitly registered endpoint footprint %q: %+v", sync, explicit, footprints)
		}
		if got := cat.EntityRegistry[explicit]; got != explicitMeta {
			t.Fatalf("sync %d changed explicitly registered metadata: got %+v, want %+v", sync, got, explicitMeta)
		}
	}
}

func surfaceOnlyClaimRetractionState(t *testing.T, claimOnly, explicit, formal string, retract bool) SpaceState {
	t.Helper()
	obs := surfaceObservation103()
	state, err := NewSpaceState(obs.SpacePath)
	if err != nil {
		t.Fatal(err)
	}
	items := make(map[string]OverlayItem)
	add := func(item OverlayItem) { items[item.ItemKey()] = item }
	add(OverlayItem{Kind: ItemObservation, Observation: &obs})
	add(OverlayItem{Kind: ItemTermDef, TermDef: &TermDef{
		Name: "company", Kind: TermEntityKind, OriginSpace: state.SpacePath, Lifecycle: LifecycleActive,
	}})
	add(OverlayItem{Kind: ItemTermDef, TermDef: &TermDef{
		Name: "observed_company", Kind: TermPredicate, Roles: []RoleDef{{Name: "company", EntityKind: "company"}},
		OriginSpace: state.SpacePath, Lifecycle: LifecycleActive,
	}})
	for _, mc := range []struct {
		id          string
		surfaceOnly bool
	}{{claimOnly, true}, {explicit, true}, {formal, false}} {
		mention := surfaceMention103(mc.id, 0, mc.surfaceOnly)
		add(OverlayItem{Kind: ItemMention, Mention: &mention})
	}
	for _, tc := range []struct {
		id    string
		left  string
		claim string
	}{
		{id: "link:claim-only", left: claimOnly, claim: "claim:claim-only"},
		{id: "link:explicit", left: explicit, claim: "claim:explicit"},
	} {
		add(OverlayItem{Kind: ItemMentionLink, MentionLink: &MentionLink{
			ID: tc.id, ObsID: obs.ID, LeftMentionID: tc.left, RightMentionID: formal,
			Kind: MentionPossiblySame, Author: obs.Author,
		}})
		add(OverlayItem{Kind: ItemClaim, Claim: &Claim{
			ID: tc.claim, ObsID: obs.ID, Predicate: "observed_company", ArgMentionIDs: []string{tc.left},
			Polarity: PolarityPositive, Author: obs.Author,
		}})
		if retract {
			add(OverlayItem{Kind: ItemTombstone, Tombstone: &Tombstone{
				ID: "tomb:" + tc.claim, TargetKind: TargetClaim, TargetID: tc.claim,
				Reason: "withdrawn", Author: obs.Author,
			}})
		}
	}
	state, err = SynthesizeOverlaySpaceState(state, nil, items)
	if err != nil {
		t.Fatalf("synthesize claim retraction fixture: %v", err)
	}
	return state
}

func requireSurfaceOnlyCandidateAdjacency(t *testing.T, adj AdjacencyIndex, from, to string) {
	t.Helper()
	for _, ends := range [][2]string{{from, to}, {to, from}} {
		want := AdjacencyEdge{FromEntity: ends[0], ToEntity: ends[1], Predicate: "$possibly_same", IsCandidate: true}
		if got := adj.NeighborsByEntity[ends[0]]; !slices.Contains(got, want) {
			t.Fatalf("candidate adjacency at %q = %+v, want %+v", ends[0], got, want)
		}
	}
}
