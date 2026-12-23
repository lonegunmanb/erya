package domain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

type scMemReader = MemGraphReader

func newScReader() *MemGraphReader {
	return NewMemGraphReader()
}

func scHops(n int) *int {
	return &n
}

func scPublicSpace(path string) domain.SpaceNode {
	return domain.SpaceNode{
		Path:                    path,
		PackageVisibility:       domain.VisibilityPublic,
		DefaultObjectVisibility: domain.VisibilityPublic,
		UserGrants:              map[string]domain.PermissionMask{"user:viewer": domain.PermRead},
	}
}

func scVaultSpace(path string) domain.SpaceNode {
	return domain.SpaceNode{
		Path:                    path,
		VaultFence:              true,
		PackageVisibility:       domain.VisibilityPrivate,
		DefaultObjectVisibility: domain.VisibilityPrivate,
		UserGrants:              map[string]domain.PermissionMask{},
	}
}

func scEntity(owner, id string, vis domain.Visibility) domain.EntityMeta {
	return domain.EntityMeta{EntityID: id, OwnerSpacePath: owner, Visibility: vis}
}

func scCatalogWithEntities(
	spaces map[string]domain.SpaceNode,
	entities ...domain.EntityMeta,
) domain.CatalogState {
	cat := domain.CatalogState{
		Spaces:           spaces,
		AgentCeilings:    map[string]domain.AgentCeiling{},
		Symlinks:         map[string]domain.SymlinkDef{},
		EntityFootprints: map[string][]domain.FootprintEntry{},
		EntityRegistry:   map[string]domain.EntityMeta{},
		PeerLinks:        map[string]domain.PeerLink{},
		EntityFactIndex:  map[string][]domain.FactLocator{},
	}
	for _, entity := range entities {
		cat.EntityRegistry[entity.EntityID] = entity
		cat.EntityFootprints[entity.EntityID] = []domain.FootprintEntry{
			{SpacePath: entity.OwnerSpacePath, LinkKind: domain.FootprintNative},
		}
	}
	return cat
}

func scStateWithFootprint(
	t *testing.T,
	spacePath, rootID string,
	confirmed, candidates int,
) domain.SpaceState {
	t.Helper()
	layer := gpLayer()
	ledger := gpLedger(spacePath)
	gpAddMention(ledger, rootID)
	for i := 0; i < confirmed; i++ {
		neighbor := fmt.Sprintf("entity:neighbor-%05d", i)
		gpAddMention(ledger, neighbor)
		gpAddClaim(ledger, fmt.Sprintf("c-confirmed-%05d", i), "related", rootID, neighbor)
	}
	for i := 0; i < candidates; i++ {
		candidate := fmt.Sprintf("entity:candidate-%05d", i)
		gpAddMention(ledger, candidate)
		linkID := fmt.Sprintf("ml-candidate-%05d", i)
		ledger.MentionLinks[linkID] = domain.MentionLink{
			ID: linkID, ObsID: "obs:seed", LeftMentionID: rootID,
			RightMentionID: candidate, Kind: domain.MentionPossiblySame,
			Seq: 1, Author: gpAuthor(),
		}
	}
	state := gpState(t, spacePath, layer, ledger)
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
	state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
	return state
}

func scPredicateTerm(name string, arity int, vis domain.Visibility) domain.TermDef {
	roles := make([]domain.RoleDef, arity)
	for i := range roles {
		roles[i] = domain.RoleDef{Name: fmt.Sprintf("arg%d", i), EntityKind: "string"}
	}
	return domain.TermDef{
		Name:       name,
		Kind:       domain.TermPredicate,
		Roles:      roles,
		Lifecycle:  domain.LifecycleActive,
		Version:    1,
		Visibility: vis,
	}
}

func scRule(id, clause, head string, headArity int, vis domain.Visibility) domain.RuleDef {
	return domain.RuleDef{
		ID:            id,
		MangleClause:  clause,
		HeadPredicate: head,
		HeadArity:     headArity,
		Lifecycle:     domain.LifecycleActive,
		OriginSpace:   "/public",
		Version:       1,
		Visibility:    vis,
	}
}

func scLayer(terms []domain.TermDef, rules ...domain.RuleDef) domain.OntologyLayer {
	layer := domain.NewOntologyLayer()
	for _, term := range terms {
		layer.Terms[term.Name] = term
	}
	for _, rule := range rules {
		layer.Rules[rule.ID] = rule
	}
	return layer
}

func scLayerForSpace(path string, vis domain.Visibility) domain.OntologyLayer {
	terms := []domain.TermDef{
		scPredicateTerm("local_p", 1, vis),
		scPredicateTerm("local_q", 1, vis),
	}
	rule := scRule("r_local", "local_p(X) :- local_q(X).", "local_p", 1, vis)
	rule.OriginSpace = path
	return scLayer(terms, rule)
}

func scFact(predicate string, args []string, indexes []int, roots []string, origin, claim string) domain.SignedFactRecord {
	return domain.SignedFactRecord{
		Predicate:        predicate,
		Args:             args,
		EntityArgIndexes: indexes,
		Polarity:         domain.PolarityPositive,
		NamespacedRoots:  roots,
		OriginSpacePath:  origin,
		ClaimID:          claim,
	}
}

func scFindNode(nodes []domain.GraphNode, entityID string) (domain.GraphNode, bool) {
	for _, node := range nodes {
		if node.EntityID == entityID {
			return node, true
		}
	}
	return domain.GraphNode{}, false
}

func TestScopeCollector_CE01_DirectoryRearrangementInvariance(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	type layout struct {
		name     string
		spaces   map[string]domain.SpaceNode
		owners   map[string]string
		useLinks bool
	}
	layouts := []layout{
		{
			name: "one_directory",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
			},
			owners: map[string]string{"jordan": "/u", "account": "/u", "firm": "/u"},
		},
		{
			name: "two_directories",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
				"/u/people": scPublicSpace("/u/people"), "/u/org": scPublicSpace("/u/org"),
			},
			owners:   map[string]string{"jordan": "/u/people", "account": "/u/org", "firm": "/u/org"},
			useLinks: true,
		},
		{
			name: "three_directories",
			spaces: map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/u": scPublicSpace("/u"),
				"/u/people": scPublicSpace("/u/people"), "/u/org": scPublicSpace("/u/org"),
				"/u/firms": scPublicSpace("/u/firms"),
			},
			owners:   map[string]string{"jordan": "/u/people", "account": "/u/org", "firm": "/u/firms"},
			useLinks: true,
		},
	}
	type baseline struct {
		selected []string
		facts    []string
		digest   string
	}
	seen := make(map[int]baseline)
	for _, lay := range layouts {
		t.Run(lay.name, func(t *testing.T) {
			entities := []domain.EntityMeta{
				scEntity(lay.owners["jordan"], "jordan", domain.VisibilityPublic),
				scEntity(lay.owners["account"], "account", domain.VisibilityPublic),
				scEntity(lay.owners["firm"], "firm", domain.VisibilityPublic),
			}
			cat := scCatalogWithEntities(lay.spaces, entities...)
			linkJA, linkAF := "", ""
			if lay.useLinks {
				linkJA = "link-ja"
				cat.PeerLinks["link-ja"] = domain.PeerLink{
					LinkID:          "link-ja",
					SourceSpacePath: lay.owners["jordan"], SourceEntityID: "jordan",
					TargetSpacePath: lay.owners["account"], TargetEntityID: "account",
					Predicate: "related", EvidenceOriginSpace: "/u", EvidenceClaimID: "claim-ja",
					Version: 1, Status: domain.PeerLinkActive,
				}
				if lay.owners["account"] != lay.owners["firm"] {
					linkAF = "link-af"
					cat.PeerLinks["link-af"] = domain.PeerLink{
						LinkID:          "link-af",
						SourceSpacePath: lay.owners["account"], SourceEntityID: "account",
						TargetSpacePath: lay.owners["firm"], TargetEntityID: "firm",
						Predicate: "related", EvidenceOriginSpace: "/u", EvidenceClaimID: "claim-af",
						Version: 1, Status: domain.PeerLinkActive,
					}
				}
			}
			reader := newScReader()
			reader.EpochOntology["/u"] = MemOntologyEntry{Epoch: 7, Layer: scLayerForSpace("/u", domain.VisibilityPublic)}
			reader.NeighborEdges["jordan"] = []domain.EntityNeighborEdge{{
				EdgeID: "edge-jordan-account", NeighborEntityID: "account",
				NeighborSpacePath: lay.owners["account"], Predicate: "related",
				OriginSpacePath: "/u", ClaimID: "claim-ja", PeerLinkID: linkJA,
			}}
			reader.NeighborEdges["account"] = []domain.EntityNeighborEdge{{
				EdgeID: "edge-account-firm", NeighborEntityID: "firm",
				NeighborSpacePath: lay.owners["firm"], Predicate: "related",
				OriginSpacePath: "/u", ClaimID: "claim-af", PeerLinkID: linkAF,
			}, {
				EdgeID: "edge-account-jordan", NeighborEntityID: "jordan",
				NeighborSpacePath: lay.owners["jordan"], Predicate: "related",
				OriginSpacePath: "/u", ClaimID: "claim-ja", PeerLinkID: linkJA,
			}}
			reader.NeighborEdges["firm"] = []domain.EntityNeighborEdge{{
				EdgeID: "edge-firm-account", NeighborEntityID: "account",
				NeighborSpacePath: lay.owners["account"], Predicate: "related",
				OriginSpacePath: "/u", ClaimID: "claim-af", PeerLinkID: linkAF,
			}}
			factJA := scFact("related", []string{"jordan", "account"}, []int{0, 1}, []string{"/u#obs-ja"}, "/u", "claim-ja")
			factJA.PeerLinkID = linkJA
			factAF := scFact("related", []string{"account", "firm"}, []int{0, 1}, []string{"/u#obs-af"}, "/u", "claim-af")
			factAF.PeerLinkID = linkAF
			reader.EntityFacts["jordan"] = []domain.SignedFactRecord{factJA}
			reader.EntityFacts["account"] = []domain.SignedFactRecord{factAF}
			for _, hops := range []int{1, 2} {
				wantSelected := []string{"account", "jordan"}
				wantFacts := 1
				if hops == 2 {
					wantSelected = []string{"account", "firm", "jordan"}
					wantFacts = 2
				}
				got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
					Mode: domain.ScopeModeRoots, ViewerSpacePath: "/u",
					RootEntityIDs: []string{"jordan"},
					Budget:        domain.EvalBudget{MaxHops: scHops(hops)},
				})
				if err != nil {
					t.Fatalf("hops=%d CollectEvalScope: %v", hops, err)
				}
				if !slices.Equal(got.SelectedEntities, wantSelected) {
					t.Fatalf("hops=%d selected=%v want %v", hops, got.SelectedEntities, wantSelected)
				}
				if !got.Manifest.Complete || got.Usage.Truncated {
					t.Fatalf("hops=%d expected complete scope, manifest=%+v", hops, got.Manifest)
				}
				if len(got.Facts) != wantFacts {
					t.Fatalf("hops=%d facts=%d want %d", hops, len(got.Facts), wantFacts)
				}
				if _, ok := got.Ontology.Rules["r_local"]; !ok {
					t.Fatalf("expected local rule in ontology, got %+v", got.Ontology.Rules)
				}
				factLines := make([]string, 0, len(got.Facts))
				for _, fact := range got.Facts {
					semantic := fact
					semantic.PeerLinkID = ""
					factLines = append(factLines, memFactSignature(semantic))
				}
				base, ok := seen[hops]
				if !ok {
					seen[hops] = baseline{selected: slices.Clone(got.SelectedEntities), facts: factLines, digest: got.Manifest.InputDigest}
					continue
				}
				if !slices.Equal(base.selected, got.SelectedEntities) {
					t.Fatalf("hops=%d selected changed across layouts: %v vs %v", hops, base.selected, got.SelectedEntities)
				}
				if !slices.Equal(base.facts, factLines) {
					t.Fatalf("hops=%d facts changed across layouts", hops)
				}
				if base.digest != got.Manifest.InputDigest {
					t.Fatalf("hops=%d InputDigest changed across layouts: %s vs %s", hops, base.digest, got.Manifest.InputDigest)
				}
			}
		})
	}
}

func TestScopeCollector_CE02_ZeroHopsAndImportModes(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	t.Run("roots_and_ontology_only_never_scans_directory_facts", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
			"/lib-rules": scPublicSpace("/lib-rules"),
		}
		node := spaces["/public"]
		node.Imports = []domain.PackageImport{{
			SpacePath: "/lib-rules", Mode: domain.ImportOntologyAndRules,
		}}
		spaces["/public"] = node
		cat := scCatalogWithEntities(spaces, scEntity("/public", "root-attr", domain.VisibilityPublic))
		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
		reader.EpochOntology["/lib-rules"] = MemOntologyEntry{Epoch: 2, Layer: domain.NewOntologyLayer()}
		reader.EntityFacts["root-attr"] = []domain.SignedFactRecord{
			scFact("name", []string{"root-attr", "Jordan"}, []int{0}, []string{"/public#obs-root"}, "/public", "claim-root"),
		}
		for i := 0; i < 5000; i++ {
			reader.SpaceFacts["/public"] = append(reader.SpaceFacts["/public"], scFact(
				"noise", []string{"root-attr", fmt.Sprintf("v%d", i)}, []int{0},
				[]string{"/public#obs-noise"}, "/public", fmt.Sprintf("claim-noise-%d", i),
			))
		}
		for i := 0; i < 50; i++ {
			reader.SpaceFacts["/lib-rules"] = append(reader.SpaceFacts["/lib-rules"], scFact(
				"lib_noise", []string{"root-attr"}, []int{0}, []string{"/lib-rules#obs"}, "/lib-rules", "claim-lib",
			))
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"root-attr"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if !slices.Equal(got.SelectedEntities, []string{"root-attr"}) {
			t.Fatalf("selected=%v want root only", got.SelectedEntities)
		}
		if len(got.Facts) != 1 || got.Facts[0].Predicate != "name" {
			t.Fatalf("facts=%+v want only root attribute", got.Facts)
		}
		if len(reader.SpaceFactCalls) != 0 {
			t.Fatalf("ROOTS/ONTOLOGY_AND_RULES must not call ReadSpaceFacts: %v", reader.SpaceFactCalls)
		}
		if len(reader.NeighborCalls) != 0 {
			t.Fatalf("hops=0 must not read neighbors: %v", reader.NeighborCalls)
		}
		if !got.Manifest.Complete {
			t.Fatalf("manifest should be complete: %+v", got.Manifest)
		}
	})
	t.Run("ontology_rules_and_facts_recorded_without_bfs_expansion", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
			"/lib-facts": scPublicSpace("/lib-facts"),
		}
		node := spaces["/public"]
		node.Imports = []domain.PackageImport{{
			SpacePath:        "/lib-facts",
			Mode:             domain.ImportOntologyRulesAndFacts,
			PredicateAliases: map[string]string{"source_owns": "related"},
		}}
		spaces["/public"] = node
		cat := scCatalogWithEntities(
			spaces,
			scEntity("/public", "root", domain.VisibilityPublic),
			scEntity("/public", "hidden-neighbor", domain.VisibilityPublic),
			scEntity("/public", "far-away", domain.VisibilityPublic),
		)
		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
		reader.EpochOntology["/lib-facts"] = MemOntologyEntry{Epoch: 2, Layer: domain.NewOntologyLayer()}
		reader.NeighborEdges["hidden-neighbor"] = []domain.EntityNeighborEdge{{
			EdgeID: "edge-hidden-far", NeighborEntityID: "far-away",
			NeighborSpacePath: "/public", Predicate: "related",
			OriginSpacePath: "/public", ClaimID: "claim-hidden",
		}}
		reader.SpaceFacts["/lib-facts"] = []domain.SignedFactRecord{
			scFact("source_owns", []string{"root", "hidden-neighbor"}, []int{0, 1},
				[]string{"/lib-facts#obs-1"}, "/lib-facts", "claim-lib"),
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"root"},
			Budget:        domain.EvalBudget{MaxHops: scHops(2)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if !slices.Equal(got.SelectedEntities, []string{"root"}) {
			t.Fatalf("imported facts must not expand BFS seeds: selected=%v", got.SelectedEntities)
		}
		if len(got.Facts) != 1 || got.Facts[0].Predicate != "related" {
			t.Fatalf("expected aliased imported fact only, got %+v", got.Facts)
		}
		if !slices.Equal(got.ImportedFactSources, []string{"/lib-facts"}) {
			t.Fatalf("imported fact sources=%v", got.ImportedFactSources)
		}
		if len(reader.NeighborCalls) != 1 || !slices.Equal(reader.NeighborCalls[0].EntityIDs, []string{"root"}) {
			t.Fatalf("BFS should only query root, calls=%+v", reader.NeighborCalls)
		}
	})
	t.Run("directory_mode_loads_viewer_space_facts_only", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(
			spaces,
			scEntity("/public", "d-root", domain.VisibilityPublic),
			scEntity("/public", "d-other", domain.VisibilityPublic),
		)
		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
		reader.SpaceFacts["/public"] = []domain.SignedFactRecord{
			scFact("member", []string{"d-root", "d-other"}, []int{0, 1},
				[]string{"/public#obs-dir"}, "/public", "claim-dir"),
		}
		reader.NeighborEdges["d-root"] = []domain.EntityNeighborEdge{{
			EdgeID: "edge-d", NeighborEntityID: "d-other",
			NeighborSpacePath: "/public", Predicate: "member",
			OriginSpacePath: "/public", ClaimID: "claim-dir",
		}}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/public",
			Budget: domain.EvalBudget{MaxHops: scHops(0)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if !slices.Equal(got.SelectedEntities, []string{"d-other", "d-root"}) {
			t.Fatalf("directory selected=%v", got.SelectedEntities)
		}
		if len(got.Facts) != 1 || got.Facts[0].Predicate != "member" {
			t.Fatalf("directory facts=%+v", got.Facts)
		}
		if reader.SpaceFactCalls["/public"] != 1 {
			t.Fatalf("directory mode must read viewer space facts once, calls=%v", reader.SpaceFactCalls)
		}
		if len(reader.NeighborCalls) != 0 {
			t.Fatalf("directory hops=0 must not read neighbors: %+v", reader.NeighborCalls)
		}
	})
}

func TestScopeCollector_MultiAryRelationBoundary_NoHopNPlusOneLeak(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-A-B", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
		Predicate: "transfer", OriginSpacePath: "/public", ClaimID: "claim-AB",
	}}
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-B-C", NeighborEntityID: "ent-C", NeighborSpacePath: "/public",
		Predicate: "transfer", OriginSpacePath: "/public", ClaimID: "claim-BC",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("transfer", []string{"ent-A", "ent-B", "ent-C"}, []int{0, 1, 2},
			[]string{"/public#obs-transfer"}, "/public", "claim-transfer"),
		scFact("label", []string{"ent-A", "alpha"}, []int{0},
			[]string{"/public#obs-label"}, "/public", "claim-label"),
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("selected=%v want {A,B}", got.SelectedEntities)
	}
	for _, fact := range got.Facts {
		if fact.Predicate == "transfer" {
			t.Fatalf("boundary ternary fact leaked: %+v", fact)
		}
	}
	if len(got.Facts) != 1 || got.Facts[0].Predicate != "label" {
		t.Fatalf("facts=%+v want only label fact", got.Facts)
	}
	if len(reader.NeighborCalls) != 1 || !slices.Equal(reader.NeighborCalls[0].EntityIDs, []string{"ent-A"}) {
		t.Fatalf("BFS must not read hop N+1 neighbors: %+v", reader.NeighborCalls)
	}
}

func TestPreviewEntityGraphV2_OpaqueStubReplacesNodeAndEdgeIDs(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-public-root", domain.VisibilityPublic),
		scEntity("/vault", "ent-secret-42", domain.VisibilityPrivate),
		scEntity("/public", "ent-transitive-c", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-secret-7"] = domain.PeerLink{
		LinkID:          "link-secret-7",
		SourceSpacePath: "/public", SourceEntityID: "ent-public-root",
		TargetSpacePath: "/vault", TargetEntityID: "ent-secret-42",
		Predicate: "peers", EvidenceOriginSpace: "/vault", EvidenceClaimID: "claim-secret-9",
		Version: 3, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.NeighborEdges["ent-public-root"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-secret-1", NeighborEntityID: "ent-secret-42",
		NeighborSpacePath: "/vault", Predicate: "peers",
		OriginSpacePath: "/vault", ClaimID: "claim-secret-9", PeerLinkID: "link-secret-7",
	}}
	reader.NeighborEdges["ent-secret-42"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-secret-c", NeighborEntityID: "ent-transitive-c",
		NeighborSpacePath: "/public", Predicate: "peers",
		OriginSpacePath: "/public", ClaimID: "claim-secret-c",
	}}
	reader.EntityFacts["ent-public-root"] = []domain.SignedFactRecord{
		scFact("peers", []string{"ent-public-root", "ent-secret-42"}, []int{0, 1},
			[]string{"/vault#obs-secret"}, "/vault", "claim-secret-9"),
	}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-public-root", MaxHops: 2,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	opaque, ok := scFindNode(got.Nodes, "opaque:link-secret-7")
	if !ok {
		t.Fatalf("opaque stub node missing: %+v", got.Nodes)
	}
	if !opaque.Opaque || opaque.Label != "[REDACTED]" || len(opaque.VisibleSpaces) != 0 {
		t.Fatalf("opaque node leaks metadata: %+v", opaque)
	}
	if _, ok := scFindNode(got.Nodes, "ent-secret-42"); ok {
		t.Fatalf("secret entity leaked as node: %+v", got.Nodes)
	}
	if _, ok := scFindNode(got.Nodes, "ent-transitive-c"); ok {
		t.Fatalf("transitive entity leaked through opaque stub: %+v", got.Nodes)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v want one opaque edge", got.Edges)
	}
	edge := got.Edges[0]
	if edge.FromEntity != "ent-public-root" || edge.ToEntity != "opaque:link-secret-7" {
		t.Fatalf("edge not replaced with opaque handle: %+v", edge)
	}
	if edge.LinkID != "link-secret-7" || edge.SpacePath != "" {
		t.Fatalf("opaque edge leaked directory or lost link id: %+v", edge)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal preview: %v", err)
	}
	for _, secret := range []string{"ent-secret-42", "/vault", "claim-secret-9"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("preview response leaked %q: %s", secret, encoded)
		}
	}
	if len(reader.NeighborCalls) != 1 || !slices.Equal(reader.NeighborCalls[0].EntityIDs, []string{"ent-public-root"}) {
		t.Fatalf("preview must not expand through opaque stub: %+v", reader.NeighborCalls)
	}
}

func TestScopeCollector_EmptyRootsRejectedNeverExpandsToDirectory(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
	reader := newScReader()
	for i := 0; i < 5000; i++ {
		reader.SpaceFacts["/public"] = append(reader.SpaceFacts["/public"], scFact(
			"noise", []string{"root"}, []int{0}, []string{"/public#obs"}, "/public", fmt.Sprintf("c-%d", i),
		))
	}
	_, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("error=%v want ErrInvalidInput", err)
	}
	if len(reader.OntologyCalls) != 0 || len(reader.SpaceFactCalls) != 0 ||
		len(reader.NeighborCalls) != 0 || len(reader.FactCalls) != 0 {
		t.Fatalf("empty roots must not trigger reader I/O: ontology=%v spaceFacts=%v neighbors=%v facts=%v",
			reader.OntologyCalls, reader.SpaceFactCalls, reader.NeighborCalls, reader.FactCalls)
	}
}

func TestScopeCollector_InvalidModeOrNegativeOrExcessiveHops(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
	cases := []struct {
		name string
		req  domain.ScopeRequest
	}{
		{
			name: "unknown_mode",
			req: domain.ScopeRequest{
				Mode: "UNKNOWN", ViewerSpacePath: "/public", RootEntityIDs: []string{"root"},
			},
		},
		{
			name: "negative_hops",
			req: domain.ScopeRequest{
				Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public", RootEntityIDs: []string{"root"},
				Budget: domain.EvalBudget{MaxHops: scHops(-1)},
			},
		},
		{
			name: "excessive_hops",
			req: domain.ScopeRequest{
				Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public", RootEntityIDs: []string{"root"},
				Budget: domain.EvalBudget{MaxHops: scHops(domain.MaxExpandHops + 1)},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := newScReader()
			_, err := domain.CollectEvalScope(reader, cat, viewer, tc.req)
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("error=%v want ErrInvalidInput", err)
			}
			if len(reader.OntologyCalls) != 0 || len(reader.SpaceFactCalls) != 0 ||
				len(reader.NeighborCalls) != 0 || len(reader.FactCalls) != 0 {
				t.Fatalf("invalid request must not touch reader")
			}
		})
	}
}

func TestScopeCollector_UnconfirmedEdgesIgnored(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	entities := []domain.EntityMeta{
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
		scEntity("/public", "ent-D", domain.VisibilityPublic),
		scEntity("/public", "ent-E", domain.VisibilityPublic),
		scEntity("/public", "ent-F", domain.VisibilityPublic),
		scEntity("/public", "ent-G", domain.VisibilityPublic),
		scEntity("/public", "ent-V", domain.VisibilityPublic),
	}
	cat := scCatalogWithEntities(spaces, entities...)
	statuses := map[string]domain.PeerLinkStatus{
		"pl-possibly":       domain.PeerLinkStatus("POSSIBLY_SAME"),
		"pl-pending-source": domain.PeerLinkPendingSource,
		"pl-pending-target": domain.PeerLinkPendingTarget,
		"pl-rejected":       domain.PeerLinkRejected,
		"pl-revoked":        domain.PeerLinkRevoked,
	}
	targets := map[string]string{
		"pl-possibly": "ent-B", "pl-pending-source": "ent-C", "pl-pending-target": "ent-D",
		"pl-rejected": "ent-E", "pl-revoked": "ent-F",
	}
	for id, status := range statuses {
		cat.PeerLinks[id] = domain.PeerLink{
			LinkID: id, SourceSpacePath: "/public", SourceEntityID: "ent-A",
			TargetSpacePath: "/public", TargetEntityID: targets[id],
			Predicate: "related", Status: status, Version: 1,
		}
	}
	cat.EntityFactIndex["ent-G"] = []domain.FactLocator{{
		OriginSpacePath: "/public", ClaimID: "claim-negative", Predicate: "related",
		Polarity: domain.PolarityNegative, EntityArgIDs: []string{"ent-A", "ent-G"},
	}}
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{
		{EdgeID: "e-possibly", NeighborEntityID: "ent-B", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-possibly", PeerLinkID: "pl-possibly"},
		{EdgeID: "e-pending-s", NeighborEntityID: "ent-C", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-ps", PeerLinkID: "pl-pending-source"},
		{EdgeID: "e-pending-t", NeighborEntityID: "ent-D", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-pt", PeerLinkID: "pl-pending-target"},
		{EdgeID: "e-rejected", NeighborEntityID: "ent-E", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-rj", PeerLinkID: "pl-rejected"},
		{EdgeID: "e-revoked", NeighborEntityID: "ent-F", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-rv", PeerLinkID: "pl-revoked"},
		{EdgeID: "e-negative", NeighborEntityID: "ent-G", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-negative"},
		{EdgeID: "e-valid", NeighborEntityID: "ent-V", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-valid"},
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-V"}) {
		t.Fatalf("unconfirmed edges expanded BFS: selected=%v", got.SelectedEntities)
	}
}

func TestScopeCollector_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"unauthorized_and_nonexistent_root_indistinguishable", scAdvUnauthorizedRoot},
		{"opaque_stub_blocks_transitive_hop_leak", scAdvOpaqueBlocksTransitive},
		{"ce03_moved_to_private_cannot_be_read_from_old_locator", scAdvMovedPrivate},
		{"non_imported_neighbor_rules_never_loaded", scAdvNonImportedRules},
		{"budget_truncation_marks_manifest_incomplete", scAdvBudgetTruncation},
		{"cycle_in_relations_terminates_deterministically", scAdvCycle},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

func scAdvUnauthorizedRoot(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/vault", "ent-vault-secret", domain.VisibilityPrivate),
	)
	reader := newScReader()
	reqSecret := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-vault-secret"},
	}
	reqMissing := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-does-not-exist"},
	}
	_, errSecret := domain.CollectEvalScope(reader, cat, viewer, reqSecret)
	_, errMissing := domain.CollectEvalScope(reader, cat, viewer, reqMissing)
	if !errors.Is(errSecret, domain.ErrEntityNotFound) || !errors.Is(errMissing, domain.ErrEntityNotFound) {
		t.Fatalf("errors secret=%v missing=%v want ErrEntityNotFound", errSecret, errMissing)
	}
	if errSecret.Error() != errMissing.Error() {
		t.Fatalf("existence side channel: %q vs %q", errSecret.Error(), errMissing.Error())
	}
	if len(reader.OntologyCalls) != 0 || len(reader.SpaceFactCalls) != 0 ||
		len(reader.NeighborCalls) != 0 || len(reader.FactCalls) != 0 {
		t.Fatalf("unauthorized roots must fail before reader I/O")
	}
}

func scAdvOpaqueBlocksTransitive(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/vault", "ent-B", domain.VisibilityPrivate),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	cat.PeerLinks["pl-AB"] = domain.PeerLink{
		LinkID: "pl-AB", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/vault", TargetEntityID: "ent-B",
		Predicate: "related", EvidenceOriginSpace: "/public", EvidenceClaimID: "claim-AB",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-AB", NeighborEntityID: "ent-B", NeighborSpacePath: "/vault",
		Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-AB", PeerLinkID: "pl-AB",
	}}
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-BC", NeighborEntityID: "ent-C", NeighborSpacePath: "/public",
		Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-BC",
	}}
	collector, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(2)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(collector.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("collector leaked through private B: %v", collector.SelectedEntities)
	}
	previewReader := newScReader()
	previewReader.EpochOntology["/public"] = reader.EpochOntology["/public"]
	previewReader.NeighborEdges["ent-A"] = reader.NeighborEdges["ent-A"]
	previewReader.NeighborEdges["ent-B"] = reader.NeighborEdges["ent-B"]
	preview, err := domain.PreviewEntityGraphV2(previewReader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 2,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	for _, node := range preview.Nodes {
		if node.EntityID == "ent-B" || node.EntityID == "ent-C" {
			t.Fatalf("opaque boundary leaked transitive node: %+v", node)
		}
	}
	if _, ok := scFindNode(preview.Nodes, "opaque:pl-AB"); !ok {
		t.Fatalf("opaque stub missing: %+v", preview.Nodes)
	}
	if len(previewReader.NeighborCalls) != 1 || !slices.Equal(previewReader.NeighborCalls[0].EntityIDs, []string{"ent-A"}) {
		t.Fatalf("preview expanded through private B: %+v", previewReader.NeighborCalls)
	}
}

func scAdvMovedPrivate(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/public/old": scPublicSpace("/public/old"), "/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/vault", "ent-moved", domain.VisibilityPrivate),
	)
	cat.EntityFootprints["ent-moved"] = []domain.FootprintEntry{{
		SpacePath: "/public/old", LinkKind: domain.FootprintNative,
	}}
	locator := domain.FactLocator{
		OriginSpacePath: "/vault", ClaimID: "claim-moved", Predicate: "status",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"ent-moved"},
	}
	cat.EntityFactIndex["ent-moved"] = []domain.FactLocator{locator}
	readable, err := domain.CanReadFactLocator(cat, viewer, "/public", locator)
	if err != nil {
		t.Fatalf("CanReadFactLocator: %v", err)
	}
	if readable {
		t.Fatalf("old locator after move to PRIVATE/VaultFence must be unreadable")
	}
	reader := newScReader()
	for _, viewerSpace := range []string{"/public", "/public/old"} {
		_, err = domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: viewerSpace,
			RootEntityIDs: []string{"ent-moved"},
		})
		if !errors.Is(err, domain.ErrEntityNotFound) {
			t.Fatalf("viewer %q error=%v want ErrEntityNotFound", viewerSpace, err)
		}
	}
	if len(reader.OntologyCalls) != 0 || len(reader.FactCalls) != 0 {
		t.Fatalf("moved private entity must be blocked before reader I/O")
	}
}

func scAdvNonImportedRules(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/lib": scPublicSpace("/lib"), "/ext": scPublicSpace("/ext"),
	}
	publicNode := spaces["/public"]
	publicNode.Imports = []domain.PackageImport{{
		SpacePath: "/lib", Mode: domain.ImportOntologyAndRules,
	}}
	spaces["/public"] = publicNode
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/ext", "ent-B", domain.VisibilityPublic),
	)
	cat.PeerLinks["pl-ext"] = domain.PeerLink{
		LinkID: "pl-ext", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/ext", TargetEntityID: "ent-B",
		Predicate: "links", EvidenceOriginSpace: "/public", EvidenceClaimID: "claim-ext",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{
		Epoch: 1, Layer: scLayer(
			[]domain.TermDef{scPredicateTerm("local_p", 1, domain.VisibilityPublic), scPredicateTerm("local_q", 1, domain.VisibilityPublic)},
			scRule("r_local", "local_p(X) :- local_q(X).", "local_p", 1, domain.VisibilityPublic),
		),
	}
	reader.EpochOntology["/lib"] = MemOntologyEntry{
		Epoch: 2, Layer: scLayer(
			[]domain.TermDef{scPredicateTerm("lib_p", 1, domain.VisibilityPublic), scPredicateTerm("lib_q", 1, domain.VisibilityPublic)},
			scRule("r_lib", "lib_p(X) :- lib_q(X).", "lib_p", 1, domain.VisibilityPublic),
		),
	}
	reader.EpochOntology["/ext"] = MemOntologyEntry{
		Epoch: 3, Layer: scLayer(
			[]domain.TermDef{scPredicateTerm("ext_p", 1, domain.VisibilityPublic), scPredicateTerm("ext_q", 1, domain.VisibilityPublic)},
			scRule("r_ext", "ext_p(X) :- ext_q(X).", "ext_p", 1, domain.VisibilityPublic),
		),
	}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ext", NeighborEntityID: "ent-B", NeighborSpacePath: "/ext",
		Predicate: "links", OriginSpacePath: "/public", ClaimID: "claim-ext", PeerLinkID: "pl-ext",
	}}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("active peer link neighbor not visited: %v", got.SelectedEntities)
	}
	if _, ok := got.Ontology.Rules["r_local"]; !ok {
		t.Fatalf("local rule missing: %+v", got.Ontology.Rules)
	}
	if _, ok := got.Ontology.Rules["r_lib"]; !ok {
		t.Fatalf("imported rule missing: %+v", got.Ontology.Rules)
	}
	if _, ok := got.Ontology.Rules["r_ext"]; ok {
		t.Fatalf("non-imported neighbor rule leaked: %+v", got.Ontology.Rules)
	}
	for _, rule := range got.Ontology.Rules {
		if strings.Contains(rule.MangleClause, "ext_p") {
			t.Fatalf("external rule leaked: %+v", rule)
		}
	}
	if reader.OntologyCalls["/ext"] != 0 {
		t.Fatalf("external ontology must not be read: %v", reader.OntologyCalls)
	}
}

func scAdvBudgetTruncation(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/lib1": scPublicSpace("/lib1"), "/lib2": scPublicSpace("/lib2"),
	}
	publicNode := spaces["/public"]
	publicNode.Imports = []domain.PackageImport{
		{SpacePath: "/lib1", Mode: domain.ImportOntologyRulesAndFacts},
		{SpacePath: "/lib2", Mode: domain.ImportOntologyRulesAndFacts},
	}
	spaces["/public"] = publicNode
	cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-root", domain.VisibilityPublic))
	reader := newScReader()
	for _, path := range []string{"/public", "/lib1", "/lib2"} {
		reader.EpochOntology[path] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	}
	for i := 0; i < 50; i++ {
		reader.SpaceFacts["/lib1"] = append(reader.SpaceFacts["/lib1"], scFact(
			"many", []string{"ent-root", fmt.Sprintf("v%d", i)}, []int{0},
			[]string{"/lib1#obs"}, "/lib1", fmt.Sprintf("c-lib1-%d", i),
		))
		reader.SpaceFacts["/lib2"] = append(reader.SpaceFacts["/lib2"], scFact(
			"many", []string{"ent-root", fmt.Sprintf("w%d", i)}, []int{0},
			[]string{"/lib2#obs"}, "/lib2", fmt.Sprintf("c-lib2-%d", i),
		))
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-root"},
		Budget:        domain.EvalBudget{MaxFactsRead: 5, MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if got.Manifest.Complete {
		t.Fatalf("manifest must be incomplete on truncation: %+v", got.Manifest)
	}
	if got.Manifest.TruncatedBy != "max_facts_read" || !got.Usage.Truncated {
		t.Fatalf("manifest=%+v usage=%+v want max_facts_read truncation", got.Manifest, got.Usage)
	}
	if len(got.Facts) > 5 {
		t.Fatalf("facts=%d exceeded MaxFactsRead=5", len(got.Facts))
	}
	if reader.SpaceFactCalls["/lib1"] != 1 || reader.SpaceFactCalls["/lib2"] != 0 {
		t.Fatalf("truncation must stop extra I/O scans: %v", reader.SpaceFactCalls)
	}
}

func scCycleReader(reverse bool) *scMemReader {
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/other"] = MemOntologyEntry{Epoch: 2, Layer: domain.NewOntologyLayer()}
	edgesA := []domain.EntityNeighborEdge{
		{EdgeID: "e-ab", NeighborEntityID: "ent-B", NeighborSpacePath: "/other", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-ab", PeerLinkID: "pl-ab"},
		{EdgeID: "e-ac", NeighborEntityID: "ent-C", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-ac"},
	}
	edgesB := []domain.EntityNeighborEdge{
		{EdgeID: "e-bc", NeighborEntityID: "ent-C", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/other", ClaimID: "claim-bc", PeerLinkID: "pl-bc"},
		{EdgeID: "e-ba", NeighborEntityID: "ent-A", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/other", ClaimID: "claim-ab", PeerLinkID: "pl-ab"},
	}
	edgesC := []domain.EntityNeighborEdge{
		{EdgeID: "e-ca", NeighborEntityID: "ent-A", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-ac"},
		{EdgeID: "e-cb", NeighborEntityID: "ent-B", NeighborSpacePath: "/other", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-bc", PeerLinkID: "pl-bc"},
	}
	factsA := []domain.SignedFactRecord{
		scFact("attr", []string{"ent-A", "a"}, []int{0}, []string{"/public#obs-a"}, "/public", "claim-fa"),
	}
	factsB := []domain.SignedFactRecord{
		scFact("attr", []string{"ent-B", "b"}, []int{0}, []string{"/other#obs-b"}, "/other", "claim-fb"),
	}
	factsC := []domain.SignedFactRecord{
		scFact("attr", []string{"ent-C", "c"}, []int{0}, []string{"/public#obs-c"}, "/public", "claim-fc"),
	}
	if reverse {
		slices.Reverse(edgesA)
		slices.Reverse(edgesB)
		slices.Reverse(edgesC)
		slices.Reverse(factsA)
		slices.Reverse(factsB)
		slices.Reverse(factsC)
	}
	reader.NeighborEdges["ent-A"] = edgesA
	reader.NeighborEdges["ent-B"] = edgesB
	reader.NeighborEdges["ent-C"] = edgesC
	reader.EntityFacts["ent-A"] = factsA
	reader.EntityFacts["ent-B"] = factsB
	reader.EntityFacts["ent-C"] = factsC
	return reader
}

func scAdvCycle(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/other": scPublicSpace("/other"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/other", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	cat.PeerLinks["pl-ab"] = domain.PeerLink{
		LinkID: "pl-ab", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/other", TargetEntityID: "ent-B",
		Predicate: "related", Version: 1, Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["pl-bc"] = domain.PeerLink{
		LinkID: "pl-bc", SourceSpacePath: "/other", SourceEntityID: "ent-B",
		TargetSpacePath: "/public", TargetEntityID: "ent-C",
		Predicate: "related", Version: 1, Status: domain.PeerLinkActive,
	}
	req := domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(domain.MaxExpandHops)},
	}
	first, err := domain.CollectEvalScope(scCycleReader(false), cat, viewer, req)
	if err != nil {
		t.Fatalf("first CollectEvalScope: %v", err)
	}
	second, err := domain.CollectEvalScope(scCycleReader(true), cat, viewer, req)
	if err != nil {
		t.Fatalf("second CollectEvalScope: %v", err)
	}
	wantSelected := []string{"ent-A", "ent-B", "ent-C"}
	if !slices.Equal(first.SelectedEntities, wantSelected) || !slices.Equal(second.SelectedEntities, wantSelected) {
		t.Fatalf("cycle selected first=%v second=%v want %v", first.SelectedEntities, second.SelectedEntities, wantSelected)
	}
	if !first.Manifest.Complete || !second.Manifest.Complete {
		t.Fatalf("cycle scope should terminate complete")
	}
	if first.Manifest.InputDigest != second.Manifest.InputDigest {
		t.Fatalf("cycle InputDigest nondeterministic: %s vs %s", first.Manifest.InputDigest, second.Manifest.InputDigest)
	}
	firstFacts := make([]string, 0, len(first.Facts))
	for _, fact := range first.Facts {
		firstFacts = append(firstFacts, memFactSignature(fact))
	}
	secondFacts := make([]string, 0, len(second.Facts))
	for _, fact := range second.Facts {
		secondFacts = append(secondFacts, memFactSignature(fact))
	}
	if !slices.Equal(firstFacts, secondFacts) {
		t.Fatalf("cycle facts nondeterministic: %v vs %v", firstFacts, secondFacts)
	}
}

func TestPreviewEntityGraphV2_IncludeNonActiveLinks(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(
		spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/vault", "ent-B", domain.VisibilityPrivate),
	)
	cat.PeerLinks["pl-pending"] = domain.PeerLink{
		LinkID: "pl-pending", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/vault", TargetEntityID: "ent-B",
		Predicate: "related", Version: 3, Status: domain.PeerLinkPendingTarget,
	}
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-pending", NeighborEntityID: "ent-B", NeighborSpacePath: "/vault",
		Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-pending", PeerLinkID: "pl-pending",
	}}
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-b", NeighborEntityID: "ent-A", NeighborSpacePath: "/public",
		Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-back",
	}}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 2, IncludeNonActiveLinks: true,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v want single pending edge", got.Edges)
	}
	edge := got.Edges[0]
	if edge.LinkID != "pl-pending" || edge.LinkVersion != 3 ||
		edge.LinkStatus != domain.PeerLinkPendingTarget || edge.PendingSide != domain.PeerReviewTarget {
		t.Fatalf("pending edge metadata=%+v", edge)
	}
	if _, ok := scFindNode(got.Nodes, "opaque:pl-pending"); !ok {
		t.Fatalf("pending unreadable endpoint must be opaque: %+v", got.Nodes)
	}
	if len(reader.NeighborCalls) != 1 || !slices.Equal(reader.NeighborCalls[0].EntityIDs, []string{"ent-A"}) {
		t.Fatalf("non-active edge expanded next hop: %+v", reader.NeighborCalls)
	}
}

func TestScopeCollector_ReaderErrorsAbortImmediately(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
	sentinel := errors.New("reader unavailable")
	for _, method := range []string{
		"ReadSpaceEpochAndOntology",
		"BatchReadEntityNeighbors",
		"BatchReadEntityFacts",
	} {
		t.Run(method, func(t *testing.T) {
			reader := newScReader()
			reader.FailOn(method, sentinel)
			_, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
				Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
				RootEntityIDs: []string{"root"},
				Budget:        domain.EvalBudget{MaxHops: scHops(1)},
			})
			if !errors.Is(err, sentinel) {
				t.Fatalf("error=%v want sentinel", err)
			}
		})
	}
}

func TestScopeCollector_QC001_IOBounds(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	t.Run("request_bound_limits_recorded_before_each_io", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "ent-A", domain.VisibilityPublic),
			scEntity("/public", "ent-B", domain.VisibilityPublic),
			scEntity("/public", "ent-C", domain.VisibilityPublic),
		)
		reader := newScReader()
		reader.SetSpaceOntology("/public", 5, scLayerForSpace("/public", domain.VisibilityPublic))
		reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{
			{EdgeID: "e1", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
				Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c-e1"},
			{EdgeID: "e2", NeighborEntityID: "ent-C", NeighborSpacePath: "/public",
				Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c-e2"},
		}
		reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
			scFact("attr", []string{"ent-A", "v"}, []int{0}, []string{"/public#obs-f"}, "/public", "c-f"),
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget: domain.EvalBudget{
				MaxHops: scHops(1), MaxEdgesRead: 3, MaxFactsRead: 3,
				MaxRowsScanned: 100, MaxPayloadBytes: 1 << 20,
			},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if !got.Manifest.Complete {
			t.Fatalf("expected complete snapshot under generous budget: %+v", got.Manifest)
		}
		byMethod := map[string]MemBudgetCall{}
		for _, call := range reader.BudgetCalls {
			byMethod[call.Method] = call
		}
		onto, ok := byMethod["ReadSpaceEpochAndOntologyBounded"]
		if !ok {
			t.Fatalf("ontology was not read through bounded reader: %+v", reader.BudgetCalls)
		}
		neigh, ok := byMethod["BatchReadEntityNeighborsBounded"]
		if !ok {
			t.Fatalf("neighbors were not read through bounded reader: %+v", reader.BudgetCalls)
		}
		facts, ok := byMethod["BatchReadEntityFactsBounded"]
		if !ok {
			t.Fatalf("facts were not read through bounded reader: %+v", reader.BudgetCalls)
		}
		if onto.Limits.MaxRows != 100 || onto.Limits.MaxPayloadBytes != 1<<20 {
			t.Fatalf("ontology limits not bound to remaining budget: %+v", onto.Limits)
		}
		if neigh.Limits.MaxRecords != 3 || neigh.Limits.MaxRows >= onto.Limits.MaxRows ||
			neigh.Limits.MaxPayloadBytes >= onto.Limits.MaxPayloadBytes {
			t.Fatalf("neighbor limits not bound before I/O: onto=%+v neigh=%+v", onto.Limits, neigh.Limits)
		}
		if facts.Limits.MaxRecords != 3 || facts.Limits.MaxPayloadBytes >= neigh.Limits.MaxPayloadBytes {
			t.Fatalf("fact limits not bound before I/O: neigh=%+v facts=%+v", neigh.Limits, facts.Limits)
		}
		if got.Usage.RowsRead < 3 || got.Usage.PayloadBytes <= 0 {
			t.Fatalf("ontology/edge payload rows not accounted: %+v", got.Usage)
		}
	})
	t.Run("ontology_payload_exhaustion_truncates", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-A", domain.VisibilityPublic))
		reader := newScReader()
		layer := scLayerForSpace("/public", domain.VisibilityPublic)
		reader.SetSpaceOntology("/public", 5, layer)
		encoded, _ := json.Marshal(layer)
		limit := len(encoded) - 1
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget: domain.EvalBudget{
				MaxHops: scHops(0), MaxPayloadBytes: limit,
			},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if got.Manifest.Complete || got.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Fatalf("manifest=%+v want max_payload_bytes truncation", got.Manifest)
		}
		if got.Usage.PayloadBytes <= limit {
			t.Fatalf("ontology payload not accounted: usage=%+v limit=%d", got.Usage, limit)
		}
	})
	t.Run("over_budget_response_facts_dropped", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-A", domain.VisibilityPublic))
		reader := newScReader()
		emptyLayer := domain.NewOntologyLayer()
		reader.SetSpaceOntology("/public", 1, emptyLayer)
		reader.IgnoreBudget = true
		reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
			scFact("big", []string{"ent-A", strings.Repeat("x", 600)}, []int{0},
				[]string{"/public#obs-big"}, "/public", "claim-big"),
		}
		encoded, _ := json.Marshal(emptyLayer)
		budget := len(encoded) + 100
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxPayloadBytes: budget},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if len(got.Facts) != 0 {
			t.Fatalf("over-budget facts must be dropped: %+v", got.Facts)
		}
		if got.Manifest.Complete || got.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Fatalf("manifest=%+v want max_payload_bytes", got.Manifest)
		}
		found := false
		for _, call := range reader.BudgetCalls {
			if call.Method == "BatchReadEntityFactsBounded" {
				found = true
				if call.Limits.MaxPayloadBytes != 100 {
					t.Fatalf("fact read byte limit=%d want remaining 100", call.Limits.MaxPayloadBytes)
				}
			}
		}
		if !found {
			t.Fatalf("fact bounded call missing: %+v", reader.BudgetCalls)
		}
	})
	t.Run("frozen_spi_fallback_drops_over_budget_facts", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-A", domain.VisibilityPublic))
		inner := newScReader()
		emptyLayer := domain.NewOntologyLayer()
		inner.SetSpaceOntology("/public", 1, emptyLayer)
		inner.EntityFacts["ent-A"] = []domain.SignedFactRecord{
			scFact("big", []string{"ent-A", strings.Repeat("x", 600)}, []int{0},
				[]string{"/public#obs-big"}, "/public", "claim-big"),
		}
		reader := frozenOnlyReader{inner: inner}
		encoded, _ := json.Marshal(emptyLayer)
		budget := len(encoded) + 100
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxPayloadBytes: budget},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if len(got.Facts) != 0 || got.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Fatalf("fallback must drop over-budget facts: facts=%+v manifest=%+v", got.Facts, got.Manifest)
		}
		if len(inner.BudgetCalls) != 0 {
			t.Fatalf("frozen reader must not receive bounded calls: %+v", inner.BudgetCalls)
		}
	})
}

func TestScopeCollector_QC001_RowOverBudgetResponseDropped(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	emptyLayer := domain.NewOntologyLayer()
	t.Run("facts", func(t *testing.T) {
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-A", domain.VisibilityPublic))
		reader := newScReader()
		reader.SetSpaceOntology("/public", 1, emptyLayer)
		reader.IgnoreBudget = true
		for i := 0; i < 3; i++ {
			reader.EntityFacts["ent-A"] = append(reader.EntityFacts["ent-A"], scFact(
				"attr", []string{"ent-A", fmt.Sprintf("v%d", i)}, []int{0},
				[]string{"/public#obs"}, "/public", fmt.Sprintf("claim-%d", i),
			))
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxRowsScanned: 2},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if len(got.Facts) != 0 || got.Manifest.TruncatedBy != "max_rows_scanned" {
			t.Fatalf("row-over-budget facts must be dropped: facts=%+v manifest=%+v", got.Facts, got.Manifest)
		}
	})
	t.Run("edges", func(t *testing.T) {
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "ent-A", domain.VisibilityPublic),
			scEntity("/public", "ent-B", domain.VisibilityPublic),
			scEntity("/public", "ent-C", domain.VisibilityPublic),
		)
		reader := newScReader()
		reader.SetSpaceOntology("/public", 1, emptyLayer)
		reader.IgnoreBudget = true
		reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{
			{EdgeID: "e1", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
				Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c1"},
			{EdgeID: "e2", NeighborEntityID: "ent-C", NeighborSpacePath: "/public",
				Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c2"},
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1), MaxRowsScanned: 1},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if got.Usage.EdgesRead != 0 || len(got.SelectedEntities) != 1 || got.Manifest.TruncatedBy != "max_rows_scanned" {
			t.Fatalf("row-over-budget edges must be dropped: usage=%+v selected=%v manifest=%+v",
				got.Usage, got.SelectedEntities, got.Manifest)
		}
	})
}

func TestScopeCollector_QC002_ExactLimitCompleteness(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	factReader := func(count int) (*MemGraphReader, domain.CatalogState) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-R", domain.VisibilityPublic))
		reader := newScReader()
		for i := 0; i < count; i++ {
			reader.EntityFacts["ent-R"] = append(reader.EntityFacts["ent-R"], scFact(
				"attr", []string{"ent-R", fmt.Sprintf("v%d", i)}, []int{0},
				[]string{"/public#obs-f"}, "/public", fmt.Sprintf("claim-f-%d", i),
			))
		}
		return reader, cat
	}
	run := func(reader *MemGraphReader, cat domain.CatalogState, roots []string, budget domain.EvalBudget) domain.CollectedScope {
		t.Helper()
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: roots, Budget: budget,
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		return got
	}
	t.Run("facts_under_exact_over", func(t *testing.T) {
		reader, cat := factReader(3)
		under := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 4})
		if !under.Manifest.Complete || len(under.Facts) != 3 {
			t.Fatalf("under-limit facts must be complete: %+v facts=%d", under.Manifest, len(under.Facts))
		}
		exact := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 3})
		if exact.Manifest.Complete || exact.Manifest.TruncatedBy != "max_facts_read" {
			t.Fatalf("exact-limit facts must be truncated: %+v", exact.Manifest)
		}
		readerOver, catOver := factReader(5)
		over := run(readerOver, catOver, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 3})
		if over.Manifest.Complete || over.Manifest.TruncatedBy != "max_facts_read" || len(over.Facts) > 3 {
			t.Fatalf("over-limit facts must be capped: %+v facts=%d", over.Manifest, len(over.Facts))
		}
	})
	t.Run("edges_under_exact_over", func(t *testing.T) {
		build := func(count int) (*MemGraphReader, domain.CatalogState) {
			spaces := map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
			}
			cat := scCatalogWithEntities(spaces,
				scEntity("/public", "ent-A", domain.VisibilityPublic),
				scEntity("/public", "ent-B", domain.VisibilityPublic),
				scEntity("/public", "ent-C", domain.VisibilityPublic),
			)
			reader := newScReader()
			targets := []string{"ent-B", "ent-C"}
			for i := 0; i < count; i++ {
				reader.NeighborEdges["ent-A"] = append(reader.NeighborEdges["ent-A"], domain.EntityNeighborEdge{
					EdgeID: fmt.Sprintf("edge-%d", i), NeighborEntityID: targets[i],
					NeighborSpacePath: "/public", Predicate: "rel",
					OriginSpacePath: "/public", ClaimID: fmt.Sprintf("claim-e-%d", i),
				})
			}
			return reader, cat
		}
		reader, cat := build(1)
		under := run(reader, cat, []string{"ent-A"}, domain.EvalBudget{MaxHops: scHops(1), MaxEdgesRead: 2})
		if !under.Manifest.Complete || under.Usage.EdgesRead != 1 {
			t.Fatalf("under-limit edges must be complete: %+v", under.Manifest)
		}
		exact := run(reader, cat, []string{"ent-A"}, domain.EvalBudget{MaxHops: scHops(1), MaxEdgesRead: 1})
		if exact.Manifest.Complete || exact.Manifest.TruncatedBy != "max_edges_read" {
			t.Fatalf("exact-limit edges must be truncated: %+v", exact.Manifest)
		}
		readerOver, catOver := build(2)
		over := run(readerOver, catOver, []string{"ent-A"}, domain.EvalBudget{MaxHops: scHops(1), MaxEdgesRead: 1})
		if over.Manifest.Complete || over.Manifest.TruncatedBy != "max_edges_read" {
			t.Fatalf("over-limit edges must be truncated: %+v", over.Manifest)
		}
	})
	t.Run("rows_under_exact_over", func(t *testing.T) {
		withOntology := func(count int) (*MemGraphReader, domain.CatalogState) {
			reader, cat := factReader(count)
			reader.SetSpaceOntology("/public", 1, scLayerForSpace("/public", domain.VisibilityPublic))
			return reader, cat
		}
		reader, cat := withOntology(3)
		under := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxRowsScanned: 5})
		if !under.Manifest.Complete || len(under.Facts) != 3 {
			t.Fatalf("under-limit rows must be complete: %+v facts=%d", under.Manifest, len(under.Facts))
		}
		exact := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxRowsScanned: 4})
		if exact.Manifest.Complete || exact.Manifest.TruncatedBy != "max_rows_scanned" {
			t.Fatalf("exact-limit rows must be truncated: %+v", exact.Manifest)
		}
		readerOver, catOver := withOntology(3)
		over := run(readerOver, catOver, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxRowsScanned: 2})
		if over.Manifest.Complete || over.Manifest.TruncatedBy != "max_rows_scanned" || len(over.Facts) > 1 {
			t.Fatalf("over-limit rows must be truncated: %+v facts=%d", over.Manifest, len(over.Facts))
		}
	})
	t.Run("payload_under_exact_over", func(t *testing.T) {
		makeReader := func() (*MemGraphReader, domain.CatalogState, int) {
			spaces := map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
			}
			cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-R", domain.VisibilityPublic))
			reader := newScReader()
			layer := domain.NewOntologyLayer()
			reader.SetSpaceOntology("/public", 1, layer)
			encoded, _ := json.Marshal(layer)
			return reader, cat, len(encoded)
		}
		reader, cat, size := makeReader()
		under := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxPayloadBytes: size + 1})
		if !under.Manifest.Complete {
			t.Fatalf("under-limit payload must be complete: %+v usage=%+v", under.Manifest, under.Usage)
		}
		exact := run(reader, cat, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxPayloadBytes: size})
		if exact.Manifest.Complete || exact.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Fatalf("exact-limit payload must be truncated: %+v", exact.Manifest)
		}
		readerOver, catOver, sizeOver := makeReader()
		over := run(readerOver, catOver, []string{"ent-R"}, domain.EvalBudget{MaxHops: scHops(0), MaxPayloadBytes: sizeOver - 1})
		if over.Manifest.Complete || over.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Fatalf("over-limit payload must be truncated: %+v", over.Manifest)
		}
	})
	t.Run("visited_under_exact_over", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "ent-A", domain.VisibilityPublic),
			scEntity("/public", "ent-B", domain.VisibilityPublic),
		)
		under := run(newScReader(), cat, []string{"ent-A"}, domain.EvalBudget{MaxHops: scHops(0), MaxVisitedEntities: 2})
		if !under.Manifest.Complete || len(under.SelectedEntities) != 1 {
			t.Fatalf("under-limit visited must be complete: %+v", under.Manifest)
		}
		exact := run(newScReader(), cat, []string{"ent-A"}, domain.EvalBudget{MaxHops: scHops(0), MaxVisitedEntities: 1})
		if exact.Manifest.Complete || exact.Manifest.TruncatedBy != "max_visited_entities" {
			t.Fatalf("exact-limit visited must be truncated: %+v", exact.Manifest)
		}
		over := run(newScReader(), cat, []string{"ent-A", "ent-B"}, domain.EvalBudget{MaxHops: scHops(0), MaxVisitedEntities: 1})
		if over.Manifest.Complete || over.Manifest.TruncatedBy != "max_visited_entities" || len(over.SelectedEntities) > 1 {
			t.Fatalf("over-limit visited must be truncated: %+v selected=%v", over.Manifest, over.SelectedEntities)
		}
	})
}

type stableFourMethodReader struct {
	inner *MemGraphReader
}

func (r stableFourMethodReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	return r.inner.ReadSpaceEpochAndOntology(spacePath, caseID)
}

func (r stableFourMethodReader) BatchReadEntityNeighbors(
	entityIDs []string,
	maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	return r.inner.BatchReadEntityNeighbors(entityIDs, maxEdges)
}

func (r stableFourMethodReader) BatchReadEntityFacts(
	entityIDs []string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.BatchReadEntityFacts(entityIDs, maxFacts)
}

func (r stableFourMethodReader) ReadSpaceFacts(
	spacePath, caseID string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.ReadSpaceFacts(spacePath, caseID, maxFacts)
}

func qc035Catalog() domain.CatalogState {
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/ext": scPublicSpace("/ext"),
	}
	return scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/ext", "ent-B", domain.VisibilityPublic),
	)
}

func TestScopeCollector_QC035_NeighborDiscoveryExactCap(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/ext"] = MemOntologyEntry{
		Epoch: 77, Layer: scLayerForSpace("/ext", domain.VisibilityPublic),
	}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ext", NeighborEntityID: "ent-B", NeighborSpacePath: "/ext",
		Predicate: "links", OriginSpacePath: "/ext", ClaimID: "claim-ext",
	}}
	got, err := domain.CollectEvalScope(stableFourMethodReader{inner: reader}, qc035Catalog(), viewer,
		domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1), MaxEdgesRead: 1},
		})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if len(reader.NeighborCalls) != 1 {
		t.Fatalf("neighbor calls=%d want one at exact edge cap: %+v", len(reader.NeighborCalls), reader.NeighborCalls)
	}
	if got.Usage.EdgesRead != 1 || !got.Usage.Truncated || got.Usage.TruncationReason != "max_edges_read" {
		t.Fatalf("usage=%+v want one edge and max_edges_read truncation", got.Usage)
	}
	if got.Manifest.Complete || got.Manifest.TruncatedBy != "max_edges_read" {
		t.Fatalf("manifest=%+v want incomplete max_edges_read", got.Manifest)
	}
	if reader.OntologyCalls["/ext"] != 0 {
		t.Fatalf("dependency epoch sampled after truncation: %v", reader.OntologyCalls)
	}
}

func TestScopeCollector_QC035_FactDiscoveryExactCap(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/ext"] = MemOntologyEntry{
		Epoch: 77, Layer: scLayerForSpace("/ext", domain.VisibilityPublic),
	}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("note", []string{"ent-A", "external"}, []int{0},
			[]string{"/ext#obs-1"}, "/ext", "claim-fact"),
	}
	got, err := domain.CollectEvalScope(stableFourMethodReader{inner: reader}, qc035Catalog(), viewer,
		domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 1},
		})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if len(reader.FactCalls) != 1 {
		t.Fatalf("fact calls=%d want one at exact fact cap: %+v", len(reader.FactCalls), reader.FactCalls)
	}
	if !got.Usage.Truncated || got.Usage.TruncationReason != "max_facts_read" || got.Usage.FactsLoaded != 0 {
		t.Fatalf("usage=%+v want no retained facts and max_facts_read truncation", got.Usage)
	}
	if got.Manifest.Complete || got.Manifest.TruncatedBy != "max_facts_read" {
		t.Fatalf("manifest=%+v want incomplete max_facts_read", got.Manifest)
	}
	if reader.OntologyCalls["/ext"] != 0 {
		t.Fatalf("dependency epoch sampled after truncation: %v", reader.OntologyCalls)
	}
}

func TestScopeCollector_QC003_DependencyEpochs(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/ext": scPublicSpace("/ext"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/ext", "ent-B", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/ext"] = MemOntologyEntry{
		Epoch: 77, Layer: scLayerForSpace("/ext", domain.VisibilityPublic),
	}
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ext", NeighborEntityID: "ent-B", NeighborSpacePath: "/ext",
		Predicate: "links", OriginSpacePath: "/ext", ClaimID: "claim-ext",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("note", []string{"ent-A", "external"}, []int{0},
			[]string{"/ext#obs-1"}, "/ext", "claim-fact"),
	}
	reader.OnEpochRead = func(path string) {
		if path != "/ext" {
			return
		}
		reader.EpochOntology["/ext"] = MemOntologyEntry{
			Epoch: 78, Layer: scLayerForSpace("/ext", domain.VisibilityPublic),
		}
		reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
			scFact("note", []string{"ent-A", "external"}, []int{0},
				[]string{"/ext#obs-2"}, "/ext", "claim-fact-new"),
		}
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("selected=%v want A and external B", got.SelectedEntities)
	}
	if got.Manifest.SpaceEpochs["/ext"] != 78 {
		t.Fatalf("external dependency epoch must be sampled before final data: %+v", got.Manifest.SpaceEpochs)
	}
	if len(got.Facts) != 1 || got.Facts[0].ClaimID != "claim-fact-new" {
		t.Fatalf("facts must be re-read after dependency epoch sample: %+v", got.Facts)
	}
	if reader.OntologyCalls["/ext"] != 0 {
		t.Fatalf("dependency epoch read must not load external ontology: %v", reader.OntologyCalls)
	}
}

func TestScopeCollector_QC004_CatalogVersion(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	baseCat := func() domain.CatalogState {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
		cat.PeerLinks["pl-base"] = domain.PeerLink{
			LinkID: "pl-base", SourceSpacePath: "/public", SourceEntityID: "root",
			TargetSpacePath: "/public", TargetEntityID: "root",
			Predicate: "related", EvidenceOriginSpace: "/public", EvidenceClaimID: "c-base",
			Version: 1, Status: domain.PeerLinkActive,
		}
		return cat
	}
	run := func(mut func(*domain.CatalogState)) domain.CollectedScope {
		t.Helper()
		cat := baseCat()
		if mut != nil {
			mut(&cat)
		}
		got, err := domain.CollectEvalScope(newScReader(), cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"root"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		return got
	}
	base := run(nil).Manifest.CatalogEpoch
	if base == 0 {
		t.Fatalf("catalog epoch must be nonzero")
	}
	if deterministic := run(nil).Manifest.CatalogEpoch; deterministic != base {
		t.Fatalf("catalog epoch not deterministic: %d vs %d", deterministic, base)
	}
	generation := run(func(cat *domain.CatalogState) { cat.Generation = 424242 })
	if generation.Manifest.CatalogEpoch == base || generation.Manifest.CatalogEpoch == 0 {
		t.Fatalf("source Generation not mixed into catalog epoch: base=%d got=%d", base, generation.Manifest.CatalogEpoch)
	}
	linkBase := run(func(cat *domain.CatalogState) {
		cat.Generation = 424242
		cat.Symlinks["sl-unlink"] = domain.SymlinkDef{
			LinkID: "sl-unlink", ViaSpacePath: "/", HostSpacePath: "/public",
			EntityID: "root", Mode: domain.SymlinkRO, Epoch: 1, Active: true,
			ApprovedByUser: "user:owner",
		}
	})
	actorUnlinked := run(func(cat *domain.CatalogState) {
		cat.Generation = 424242
		cat.Symlinks["sl-unlink"] = domain.SymlinkDef{
			LinkID: "sl-unlink", ViaSpacePath: "/", HostSpacePath: "/public",
			EntityID: "root", Mode: domain.SymlinkRO, Epoch: 2, Active: false,
			ApprovedByUser: "user:owner",
		}
	})
	if actorUnlinked.Manifest.CatalogEpoch == linkBase.Manifest.CatalogEpoch {
		t.Fatalf("catalog unlink without generation bump must change CatalogEpoch: %d", linkBase.Manifest.CatalogEpoch)
	}
	mutations := map[string]func(*domain.CatalogState){
		"user_grants": func(cat *domain.CatalogState) {
			node := cat.Spaces["/public"]
			node.UserGrants["user:other"] = domain.PermRead
			cat.Spaces["/public"] = node
		},
		"agent_ceilings": func(cat *domain.CatalogState) {
			cat.AgentCeilings["agent-1"] = domain.AgentCeiling{
				AgentID: "agent-1", MaxPerm: domain.PermRead, AllowedPrefixes: []string{"/public"},
			}
		},
		"entity_fact_index": func(cat *domain.CatalogState) {
			cat.EntityFactIndex["ghost"] = []domain.FactLocator{{
				OriginSpacePath: "/public", ClaimID: "c-ghost", Predicate: "p",
				Polarity: domain.PolarityPositive, EntityArgIDs: []string{"ghost"},
			}}
		},
		"peer_link_evidence_origin": func(cat *domain.CatalogState) {
			link := cat.PeerLinks["pl-base"]
			link.EvidenceOriginSpace = "/"
			cat.PeerLinks["pl-base"] = link
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			got := run(mutate)
			if got.Manifest.CatalogEpoch == base {
				t.Fatalf("catalog change %q must invalidate epoch %d", name, base)
			}
		})
	}
}

func TestPreviewV2_QC030_OpaqueOwnerPathDoesNotLeak(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"), "/private": scPublicSpace("/private"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "root", domain.VisibilityPublic),
		scEntity("/private", "hidden", domain.VisibilityPrivate),
		scEntity("/private", "pending-hidden", domain.VisibilityPrivate),
	)
	cat.PeerLinks["link-hidden"] = domain.PeerLink{
		LinkID: "link-hidden", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/private", TargetEntityID: "hidden", Predicate: "related",
		EvidenceOriginSpace: "/private", EvidenceClaimID: "c-hidden", Version: 1, Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["pending-hidden-link"] = domain.PeerLink{
		LinkID: "pending-hidden-link", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/private", TargetEntityID: "pending-hidden", Predicate: "related",
		EvidenceOriginSpace: "/private", EvidenceClaimID: "c-pending", Version: 1, Status: domain.PeerLinkPendingTarget,
	}
	reader := newScReader()
	reader.NeighborEdges["root"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-hidden", NeighborEntityID: "hidden", NeighborSpacePath: "/private",
		Predicate: "related", OriginSpacePath: "/private", ClaimID: "c-hidden",
		PeerLinkID: "link-hidden",
	}}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "root", MaxHops: 1, IncludeNonActiveLinks: true,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) == 0 {
		t.Fatalf("expected opaque edges, got none")
	}
	for _, edge := range got.Edges {
		if strings.Contains(edge.SpacePath, "/private") {
			t.Fatalf("opaque edge discloses hidden directory: %+v", edge)
		}
		if edge.FromEntity == "hidden" || edge.ToEntity == "hidden" ||
			edge.FromEntity == "pending-hidden" || edge.ToEntity == "pending-hidden" {
			t.Fatalf("opaque edge discloses hidden endpoint ID: %+v", edge)
		}
	}
	for _, node := range got.Nodes {
		if node.EntityID == "hidden" || node.EntityID == "pending-hidden" {
			t.Fatalf("opaque preview exposes hidden node: %+v", node)
		}
		if strings.Contains(node.Label, "/private") {
			t.Fatalf("opaque node discloses hidden directory: %+v", node)
		}
	}
}

func TestScopeCollector_QC005_ManifestBudget(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	buildReader := func() *MemGraphReader {
		reader := newScReader()
		reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
			EdgeID: "edge-ab", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
			Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c-ab",
		}}
		reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
			scFact("attr", []string{"ent-A", "v"}, []int{0}, []string{"/public#obs-a"}, "/public", "c-a"),
		}
		return reader
	}
	reqBudget := domain.EvalBudget{
		MaxHops: scHops(1), MaxVisitedEntities: 25, MaxEdgesRead: 30,
		MaxFactsRead: 40, MaxRowsScanned: 500, MaxPayloadBytes: 200000, MaxCreatedFacts: 7,
	}
	got, err := domain.CollectEvalScope(buildReader(), cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"}, Budget: reqBudget,
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	b := got.Manifest.Budget
	if b.MaxHops == nil || *b.MaxHops != 1 || b.MaxVisitedEntities != 25 || b.MaxEdgesRead != 30 ||
		b.MaxFactsRead != 40 || b.MaxRowsScanned != 500 || b.MaxPayloadBytes != 200000 || b.MaxCreatedFacts != 7 {
		t.Fatalf("manifest budget not frozen: %+v", b)
	}
	*reqBudget.MaxHops = 0
	if *got.Manifest.Budget.MaxHops != 1 {
		t.Fatalf("manifest budget shares request pointer")
	}
	encoded, err := json.Marshal(got.Manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var decoded domain.SnapshotManifest
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if decoded.Budget.MaxHops == nil || *decoded.Budget.MaxHops != 1 ||
		decoded.Budget.MaxVisitedEntities != 25 || decoded.Budget.MaxEdgesRead != 30 ||
		decoded.Budget.MaxFactsRead != 40 || decoded.Budget.MaxRowsScanned != 500 ||
		decoded.Budget.MaxPayloadBytes != 200000 || decoded.Budget.MaxCreatedFacts != 7 {
		t.Fatalf("serialized manifest lost budget: %+v", decoded.Budget)
	}
	replay, err := domain.CollectEvalScope(buildReader(), cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"}, Budget: got.Manifest.Budget,
	})
	if err != nil {
		t.Fatalf("replay CollectEvalScope: %v", err)
	}
	if replay.Manifest.InputDigest != got.Manifest.InputDigest {
		t.Fatalf("replay digest=%s want %s", replay.Manifest.InputDigest, got.Manifest.InputDigest)
	}
	defaulted, err := domain.CollectEvalScope(buildReader(), cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
	})
	if err != nil {
		t.Fatalf("defaulted CollectEvalScope: %v", err)
	}
	db := defaulted.Manifest.Budget
	if db.MaxHops == nil || *db.MaxHops <= 0 || db.MaxVisitedEntities <= 0 || db.MaxEdgesRead <= 0 ||
		db.MaxFactsRead <= 0 || db.MaxRowsScanned <= 0 || db.MaxPayloadBytes <= 0 || db.MaxCreatedFacts <= 0 {
		t.Fatalf("defaulted budget not normalized in manifest: %+v", db)
	}
}

func TestScopeCollector_QC006_DigestInputEncoding(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
	runWith := func(facts []domain.SignedFactRecord) domain.CollectedScope {
		t.Helper()
		reader := newScReader()
		reader.EntityFacts["root"] = facts
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"root"},
			Budget:        domain.EvalBudget{MaxHops: scHops(0)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		return got
	}
	commaA := scFact("label", []string{"root", "x,y"}, []int{0}, []string{"/public#obs"}, "/public", "c1")
	commaB := scFact("label", []string{"root", "x", "y"}, []int{0}, []string{"/public#obs"}, "/public", "c1")
	both := runWith([]domain.SignedFactRecord{commaA, commaB})
	if len(both.Facts) != 2 {
		t.Fatalf("comma argument boundary collision dropped fact: %+v", both.Facts)
	}
	digestA := runWith([]domain.SignedFactRecord{commaA}).Manifest.InputDigest
	digestB := runWith([]domain.SignedFactRecord{commaB}).Manifest.InputDigest
	if digestA == digestB {
		t.Fatalf("distinct argument boundaries produced identical digest %s", digestA)
	}
	rootA := scFact("label", []string{"root", "v"}, []int{0}, []string{"/originA#obs"}, "/public", "c2")
	rootB := scFact("label", []string{"root", "v"}, []int{0}, []string{"/originB#obs"}, "/public", "c2")
	bothRoots := runWith([]domain.SignedFactRecord{rootA, rootB})
	if len(bothRoots.Facts) != 2 {
		t.Fatalf("namespaced root collision dropped distinct fact: %+v", bothRoots.Facts)
	}
	rootDigestA := runWith([]domain.SignedFactRecord{rootA}).Manifest.InputDigest
	rootDigestB := runWith([]domain.SignedFactRecord{rootB}).Manifest.InputDigest
	if rootDigestA == rootDigestB {
		t.Fatalf("distinct immutable root namespaces produced identical digest %s", rootDigestA)
	}
}

func TestScopeCollector_QC007_UnrelatedIndexScan(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	for i := 0; i < 500; i++ {
		cat.EntityFactIndex[fmt.Sprintf("unrelated-%d", i)] = []domain.FactLocator{{
			OriginSpacePath: "/public", ClaimID: "c1", Predicate: "rel",
			Polarity: domain.PolarityNegative, EntityArgIDs: []string{fmt.Sprintf("unrelated-%d", i)},
		}}
	}
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ab", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
		Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c1",
	}}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("unrelated global locator suppressed endpoint edge: %v", got.SelectedEntities)
	}
}

func TestScopeCollector_QC008_SourceQualifiedClaim(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/other": scPublicSpace("/other"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	cat.EntityFactIndex["ent-A"] = []domain.FactLocator{{
		OriginSpacePath: "/other", ClaimID: "c1", Predicate: "rel",
		Polarity: domain.PolarityNegative, EntityArgIDs: []string{"ent-A", "ent-X"},
	}}
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ab", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
		Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c1",
	}}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("other-space claim c1 suppressed public claim c1: %v", got.SelectedEntities)
	}
	preview, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(preview.Edges) != 1 || preview.Edges[0].EpistemicStatus == domain.StatusRefuted {
		t.Fatalf("preview suppressed edge on foreign claim c1: %+v", preview.Edges)
	}
	catSame := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	catSame.EntityFactIndex["ent-A"] = []domain.FactLocator{{
		OriginSpacePath: "/public", ClaimID: "c1", Predicate: "rel",
		Polarity: domain.PolarityNegative, EntityArgIDs: []string{"ent-A", "ent-B"},
	}}
	suppressed, err := domain.CollectEvalScope(newScReaderWithEdge(), catSame, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope suppressed: %v", err)
	}
	if !slices.Equal(suppressed.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("same-source negative locator must suppress edge: %v", suppressed.SelectedEntities)
	}
}

func newScReaderWithEdge() *MemGraphReader {
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "edge-ab", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
		Predicate: "rel", OriginSpacePath: "/public", ClaimID: "c1",
	}}
	return reader
}

func TestScopeCollector_QC009_DirectoryMovedFacts(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/old": scPublicSpace("/old"), "/new": scPublicSpace("/new"),
	}
	cat := scCatalogWithEntities(spaces, scEntity("/new", "ent-A", domain.VisibilityPublic))
	cat.EntityFactIndex["ent-A"] = []domain.FactLocator{{
		OriginSpacePath: "/old", ClaimID: "c-old", Predicate: "old_p",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"ent-A"},
	}}
	reader := newScReader()
	reader.EpochOntology["/new"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/old"] = MemOntologyEntry{Epoch: 9, Layer: domain.NewOntologyLayer()}
	localFact := scFact("local_p", []string{"ent-A", "local"}, []int{0},
		[]string{"/new#obs-local"}, "/new", "c-local")
	oldFact := scFact("old_p", []string{"ent-A", "old"}, []int{0},
		[]string{"/old#obs-old"}, "/old", "c-old")
	reader.SpaceFacts["/new"] = []domain.SignedFactRecord{localFact}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{localFact, oldFact}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/new",
		Budget: domain.EvalBudget{MaxHops: scHops(0), MaxFactsRead: 4},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	preds := make([]string, 0, len(got.Facts))
	for _, fact := range got.Facts {
		preds = append(preds, fact.Predicate)
	}
	slices.Sort(preds)
	if !slices.Equal(preds, []string{"local_p", "old_p"}) {
		t.Fatalf("moved entity facts=%v want local and readable old-ledger fact", preds)
	}
	if got.Manifest.SpaceEpochs["/old"] != 9 {
		t.Fatalf("old ledger dependency epoch missing: %+v", got.Manifest.SpaceEpochs)
	}
	if got.Manifest.Complete || !got.Usage.Truncated {
		t.Fatalf("raw fact page reaching exact budget must mark incomplete: %+v usage=%+v", got.Manifest, got.Usage)
	}
}

func TestScopeCollector_QC010_RootsZeroHopRelation(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/lib": scPublicSpace("/lib"),
	}
	node := spaces["/public"]
	node.Imports = []domain.PackageImport{{SpacePath: "/lib", Mode: domain.ImportOntologyRulesAndFacts}}
	spaces["/public"] = node
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.EpochOntology["/lib"] = MemOntologyEntry{Epoch: 2, Layer: domain.NewOntologyLayer()}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("attr", []string{"ent-A", "v"}, []int{0}, []string{"/public#obs-attr"}, "/public", "c-attr"),
		scFact("related", []string{"ent-A", "ent-B"}, []int{0, 1},
			[]string{"/public#obs-rel"}, "/public", "c-rel"),
	}
	reader.SpaceFacts["/lib"] = []domain.SignedFactRecord{
		scFact("related", []string{"ent-A", "ent-B"}, []int{0, 1},
			[]string{"/lib#obs-imp"}, "/lib", "c-imp"),
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A", "ent-B"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A", "ent-B"}) {
		t.Fatalf("selected=%v", got.SelectedEntities)
	}
	claims := map[string]string{}
	for _, fact := range got.Facts {
		claims[fact.ClaimID] = fact.Predicate
	}
	if claims["c-rel"] != "" {
		t.Fatalf("zero-hop ROOTS admitted non-imported relation between roots: %+v", got.Facts)
	}
	if claims["c-attr"] != "attr" || claims["c-imp"] != "related" {
		t.Fatalf("zero-hop ROOTS lost unary/imported facts: %+v", got.Facts)
	}
}

func TestScopeCollector_QC011_LocalCandidateEdge(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{
		{EdgeID: "adj-b", NeighborEntityID: "ent-B", NeighborSpacePath: "/public",
			Predicate: "$possibly_same"},
		{EdgeID: "adj-c", NeighborEntityID: "ent-C", NeighborSpacePath: "/public",
			Predicate: "$possibly_same", OriginSpacePath: "/public", ClaimID: "claim-sim"},
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("local $possibly_same candidate expanded as confirmed neighbor: %v", got.SelectedEntities)
	}
	preview, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(preview.Edges) != 0 {
		t.Fatalf("preview expanded local candidate edge: %+v", preview.Edges)
	}
}

func TestScopeCollector_QC012_UntypedScalar(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "root", domain.VisibilityPublic),
		scEntity("/public", "legacy-123", domain.VisibilityPublic),
	)
	scalar := scFact("account_ref", []string{"legacy-123"}, nil, []string{"/public#obs"}, "/public", "c-scalar")
	t.Run("roots_fact_kept_without_seeding", func(t *testing.T) {
		reader := newScReader()
		reader.EntityFacts["root"] = []domain.SignedFactRecord{scalar}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"root"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if !slices.Equal(got.SelectedEntities, []string{"root"}) {
			t.Fatalf("scalar text seeded entity graph: %v", got.SelectedEntities)
		}
		if len(got.Facts) != 1 {
			t.Fatalf("untyped scalar fact dropped by registry matching: %+v", got.Facts)
		}
	})
	t.Run("directory_does_not_seed_from_scalar", func(t *testing.T) {
		reader := newScReader()
		reader.SpaceFacts["/public"] = []domain.SignedFactRecord{scalar}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/public",
			Budget: domain.EvalBudget{MaxHops: scHops(0)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		if slices.Contains(got.SelectedEntities, "legacy-123") {
			t.Fatalf("directory seeded untyped scalar as entity: %v", got.SelectedEntities)
		}
		if len(got.SelectedEntities) != 0 {
			t.Fatalf("selected=%v want empty", got.SelectedEntities)
		}
	})
	t.Run("preview_rejects_scalar_role_inference", func(t *testing.T) {
		reader := newScReader()
		reader.EntityFacts["root"] = []domain.SignedFactRecord{scalar}
		preview, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "root", MaxHops: 1,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		if _, ok := scFindNode(preview.Nodes, "legacy-123"); ok {
			t.Fatalf("preview inferred scalar as entity: %+v", preview.Nodes)
		}
		if len(preview.Observations) != 0 || len(preview.StandaloneClaims) != 0 {
			t.Fatalf("preview surfaced untyped scalar: obs=%+v claims=%+v", preview.Observations, preview.StandaloneClaims)
		}
	})
}

type frozenOnlyReader struct {
	inner *MemGraphReader
}

func (r frozenOnlyReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	return r.inner.ReadSpaceEpochAndOntology(spacePath, caseID)
}

func (r frozenOnlyReader) BatchReadEntityNeighbors(
	entityIDs []string, maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	return r.inner.BatchReadEntityNeighbors(entityIDs, maxEdges)
}

func (r frozenOnlyReader) BatchReadEntityFacts(
	entityIDs []string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.BatchReadEntityFacts(entityIDs, maxFacts)
}

func (r frozenOnlyReader) ReadSpaceFacts(
	spacePath, caseID string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.ReadSpaceFacts(spacePath, caseID, maxFacts)
}

func TestPreviewV2_QC013_OpaqueReferenceBinding(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "root", domain.VisibilityPublic),
		scEntity("/vault", "secret", domain.VisibilityPrivate),
	)
	cat.PeerLinks["link-a"] = domain.PeerLink{
		LinkID: "link-a", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/vault", TargetEntityID: "secret", Predicate: "other",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-a",
		Version: 1, Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["link-b"] = domain.PeerLink{
		LinkID: "link-b", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/vault", TargetEntityID: "secret", Predicate: "peers",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-b",
		Version: 2, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.NeighborEdges["root"] = []domain.EntityNeighborEdge{
		{EdgeID: "e-link", NeighborEntityID: "secret", Predicate: "peers",
			OriginSpacePath: "/public", ClaimID: "c-b", PeerLinkID: "link-b"},
		{EdgeID: "e-local", NeighborEntityID: "secret", Predicate: "local",
			OriginSpacePath: "/public", ClaimID: "c-local"},
	}
	req := domain.GraphPreviewReq{EntityID: "root", MaxHops: 1}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", req)
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if _, ok := scFindNode(got.Nodes, "opaque:link-a"); ok {
		t.Fatalf("unrelated lexically-first link leaked: %+v", got.Nodes)
	}
	var linked, local *domain.GraphEdge
	for i := range got.Edges {
		switch got.Edges[i].LinkID {
		case "link-b":
			linked = &got.Edges[i]
		case "":
			local = &got.Edges[i]
		}
	}
	if linked == nil || linked.ToEntity != "opaque:link-b" || linked.LinkVersion != 2 {
		t.Fatalf("linked opaque edge not bound to exact link: %+v", got.Edges)
	}
	if local != nil {
		t.Fatalf("local edge to unreadable neighbor without a real link must be omitted: %+v", *local)
	}
	if _, ok := scFindNode(got.Nodes, "opaque:link-b"); !ok {
		t.Fatalf("bound opaque node missing: %+v", got.Nodes)
	}
}

func TestPreviewV2_QC014_NonActiveRootNeighborhood(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
		scEntity("/public", "ent-D", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-ab"] = domain.PeerLink{
		LinkID: "link-ab", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/public", TargetEntityID: "ent-B", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-ab", Version: 1, Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["pending-ad"] = domain.PeerLink{
		LinkID: "pending-ad", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/public", TargetEntityID: "ent-D", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-ad", Version: 1, Status: domain.PeerLinkPendingTarget,
	}
	cat.PeerLinks["pending-bc"] = domain.PeerLink{
		LinkID: "pending-bc", SourceSpacePath: "/public", SourceEntityID: "ent-B",
		TargetSpacePath: "/public", TargetEntityID: "ent-C", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-bc", Version: 1, Status: domain.PeerLinkPendingTarget,
	}
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-ab", NeighborEntityID: "ent-B", Predicate: "related",
		OriginSpacePath: "/public", ClaimID: "c-ab", PeerLinkID: "link-ab",
	}}
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-bc", NeighborEntityID: "ent-C", Predicate: "related",
		OriginSpacePath: "/public", ClaimID: "c-bc", PeerLinkID: "pending-bc",
	}}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 2, IncludeNonActiveLinks: true,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	linkIDs := make([]string, 0, len(got.Edges))
	for _, edge := range got.Edges {
		linkIDs = append(linkIDs, edge.LinkID)
	}
	slices.Sort(linkIDs)
	if !slices.Equal(linkIDs, []string{"link-ab", "pending-ad"}) {
		t.Fatalf("projected link IDs=%v want root active+root pending only", linkIDs)
	}
	if _, ok := scFindNode(got.Nodes, "ent-C"); ok {
		t.Fatalf("pending link at non-root expanded neighbor C: %+v", got.Nodes)
	}
}

func TestPreviewV2_QC014_NonActiveBudget(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "root", domain.VisibilityPublic))
	for i := 0; i < domain.DefaultMaxEdgesRead+76; i++ {
		id := fmt.Sprintf("pending-%04d", i)
		cat.PeerLinks[id] = domain.PeerLink{
			LinkID: id, SourceSpacePath: "/public", SourceEntityID: "root",
			TargetSpacePath: "/public", TargetEntityID: fmt.Sprintf("ghost-%04d", i),
			Predicate: "related", EvidenceOriginSpace: "/public", EvidenceClaimID: "c-" + id,
			Version: 1, Status: domain.PeerLinkPendingTarget,
		}
	}
	got, err := domain.PreviewEntityGraphV2(newScReader(), cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "root", MaxHops: 1, IncludeNonActiveLinks: true,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != domain.DefaultMaxEdgesRead {
		t.Fatalf("projected edges=%d want bounded at %d", len(got.Edges), domain.DefaultMaxEdgesRead)
	}
}

func TestPreviewV2_QC014_HighFanoutOneSlotRemaining(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "entity:root", domain.VisibilityPublic),
		scEntity("/public", "entity:neighbor", domain.VisibilityPublic),
	)
	for i := 0; i < 5000; i++ {
		id := fmt.Sprintf("pending-%05d", i)
		cat.PeerLinks[id] = domain.PeerLink{
			LinkID: id, SourceSpacePath: "/public", SourceEntityID: "entity:root",
			TargetSpacePath: "/public", TargetEntityID: fmt.Sprintf("ghost-%05d", i),
			Predicate: "related", EvidenceOriginSpace: "/public", EvidenceClaimID: "c-" + id,
			Version: 1, Status: domain.PeerLinkPendingTarget,
		}
	}
	reader := newScReader()
	for i := 0; i < domain.DefaultMaxEdgesRead-1; i++ {
		reader.NeighborEdges["entity:root"] = append(reader.NeighborEdges["entity:root"], domain.EntityNeighborEdge{
			EdgeID: fmt.Sprintf("e-%05d", i), NeighborEntityID: "entity:neighbor",
			Predicate: "related", OriginSpacePath: "/public", ClaimID: fmt.Sprintf("c-active-%05d", i),
		})
	}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "entity:root", MaxHops: 1, IncludeNonActiveLinks: true,
		SuperNodeDegreeThreshold: domain.DefaultMaxEdgesRead - 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != domain.DefaultMaxEdgesRead {
		t.Fatalf("edges=%d want exactly one projected slot beyond %d active", len(got.Edges), domain.DefaultMaxEdgesRead-1)
	}
	projected := 0
	for _, edge := range got.Edges {
		if edge.IsCandidate {
			projected++
		}
	}
	if projected != 1 {
		t.Fatalf("projected pending edges=%d want 1 (high-fanout projection must stop at remaining budget)", projected)
	}
}

func TestPreviewV2_QC015_LinkDirectionAndSourceIdentity(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-1"] = domain.PeerLink{
		LinkID: "link-1", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/public", TargetEntityID: "ent-B", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c1", Version: 1, Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["link-2"] = domain.PeerLink{
		LinkID: "link-2", SourceSpacePath: "/public", SourceEntityID: "ent-B",
		TargetSpacePath: "/public", TargetEntityID: "ent-A", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c2", Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{
		{EdgeID: "e1", NeighborEntityID: "ent-B", Predicate: "related",
			OriginSpacePath: "/public", ClaimID: "c1", PeerLinkID: "link-1"},
		{EdgeID: "e2", NeighborEntityID: "ent-B", Predicate: "related",
			OriginSpacePath: "/public", ClaimID: "c2", PeerLinkID: "link-2"},
	}
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "e1-back", NeighborEntityID: "ent-A", Predicate: "related",
		OriginSpacePath: "/public", ClaimID: "c1", PeerLinkID: "link-1",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c1", "link-1", "/public#obs-1"),
		scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c2", "link-2", "/public#obs-2"),
		scFact("related", []string{"ent-A", "ent-B"}, []int{0, 1},
			[]string{"/public#obs-foreign"}, "/public", "c-foreign"),
	}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 2,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != 2 {
		t.Fatalf("bidirectional discovery must dedup to 2 links: %+v", got.Edges)
	}
	byLink := map[string]domain.GraphEdge{}
	for _, edge := range got.Edges {
		byLink[edge.LinkID] = edge
	}
	one, two := byLink["link-1"], byLink["link-2"]
	if one.FromEntity != "ent-A" || one.ToEntity != "ent-B" ||
		!slices.Equal(one.RootObsIDs, []string{"/public#obs-1"}) {
		t.Fatalf("link-1 direction/evidence=%+v", one)
	}
	if two.FromEntity != "ent-B" || two.ToEntity != "ent-A" ||
		!slices.Equal(two.RootObsIDs, []string{"/public#obs-2"}) {
		t.Fatalf("link-2 direction/evidence=%+v", two)
	}
	for _, obs := range got.Observations {
		if obs.ObsID == "/public#obs-foreign" {
			t.Fatalf("foreign claim evidence attached: %+v", got.Observations)
		}
	}
}

func scLinkFact(
	predicate string,
	args []string,
	origin, claim, linkID, root string,
) domain.SignedFactRecord {
	fact := scFact(predicate, args, []int{0, 1}, []string{root}, origin, claim)
	fact.PeerLinkID = linkID
	return fact
}

func TestPreviewV2_QC015_LocalFactOrdersEdgeDirection(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-local", NeighborEntityID: "ent-B", Predicate: "local_rel",
		OriginSpacePath: "/public", ClaimID: "c-local",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("local_rel", []string{"ent-B", "ent-A"}, []int{0, 1},
			[]string{"/public#obs-order"}, "/public", "c-local"),
	}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v want one", got.Edges)
	}
	edge := got.Edges[0]
	if edge.FromEntity != "ent-B" || edge.ToEntity != "ent-A" ||
		!slices.Equal(edge.RootObsIDs, []string{"/public#obs-order"}) {
		t.Fatalf("local fact ordered roles must orient edge: %+v", edge)
	}
}

func TestPreviewV2_QC015_LocalDenialFromNeighborNotAttached(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.NeighborEdges["ent-B"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-local", NeighborEntityID: "ent-A", Predicate: "local_rel",
		OriginSpacePath: "/public", ClaimID: "c-local",
	}}
	denial := scFact("local_rel", []string{"ent-B", "ent-A"}, []int{0, 1},
		[]string{"/public#obs-denial"}, "/public", "c-local")
	denial.Polarity = domain.PolarityNegative
	reader.EntityFacts["ent-B"] = []domain.SignedFactRecord{denial}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-B", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v want one local edge", got.Edges)
	}
	edge := got.Edges[0]
	if edge.EpistemicStatus == domain.StatusRefuted ||
		slices.Contains(edge.RefutingRootObsIDs, "/public#obs-denial") ||
		slices.Contains(edge.RootObsIDs, "/public#obs-denial") {
		t.Fatalf("denial attached to temporary neighbor-discovered orientation: %+v", edge)
	}
}

func TestPreviewV2_QC015_PeerLinkReversedRefutationNotAttached(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-rel"] = domain.PeerLink{
		LinkID: "link-rel", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/public", TargetEntityID: "ent-B", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-rel",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-rel", NeighborEntityID: "ent-B", Predicate: "related",
		OriginSpacePath: "/public", ClaimID: "c-rel", PeerLinkID: "link-rel",
	}}
	support := scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c-rel", "link-rel", "/public#obs-pos")
	reverse := scLinkFact("related", []string{"ent-B", "ent-A"}, "/public", "c-rev", "link-rel", "/public#obs-rev")
	reverse.Polarity = domain.PolarityNegative
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{support, reverse}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges=%+v want one", got.Edges)
	}
	edge := got.Edges[0]
	if edge.EpistemicStatus != domain.StatusSupported ||
		!slices.Equal(edge.SupportingRootObsIDs, []string{"/public#obs-pos"}) ||
		len(edge.RefutingRootObsIDs) != 0 ||
		slices.Contains(edge.RootObsIDs, "/public#obs-rev") {
		t.Fatalf("reversed PeerLinkID refutation attached: %+v", edge)
	}
}

func TestPreviewV2_QC016_ContestedStatus(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-rel"] = domain.PeerLink{
		LinkID: "link-rel", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/public", TargetEntityID: "ent-B", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-rel",
		Version: 1, Status: domain.PeerLinkActive,
	}
	support := scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c-rel", "link-rel", "/public#obs-pos")
	refute := scFact("related", []string{"ent-A", "ent-B"}, []int{0, 1},
		[]string{"/public#obs-neg"}, "/public", "c-refute")
	refute.Polarity = domain.PolarityNegative
	for _, facts := range [][]domain.SignedFactRecord{{support, refute}, {refute, support}} {
		reader := newScReader()
		reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
			EdgeID: "e-rel", NeighborEntityID: "ent-B", Predicate: "related",
			OriginSpacePath: "/public", ClaimID: "c-rel", PeerLinkID: "link-rel",
		}}
		reader.EntityFacts["ent-A"] = facts
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "ent-A", MaxHops: 1,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		if len(got.Edges) != 1 {
			t.Fatalf("edges=%+v want one contested edge", got.Edges)
		}
		edge := got.Edges[0]
		if edge.EpistemicStatus != domain.StatusContested ||
			!slices.Equal(edge.SupportingRootObsIDs, []string{"/public#obs-pos"}) ||
			!slices.Equal(edge.RefutingRootObsIDs, []string{"/public#obs-neg"}) ||
			!slices.Equal(edge.RootObsIDs, []string{"/public#obs-neg", "/public#obs-pos"}) {
			t.Fatalf("contested aggregation=%+v", edge)
		}
	}
	t.Run("reverse_refutation_not_attached", func(t *testing.T) {
		reader := newScReader()
		reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
			EdgeID: "e-rel", NeighborEntityID: "ent-B", Predicate: "related",
			OriginSpacePath: "/public", ClaimID: "c-rel", PeerLinkID: "link-rel",
		}}
		reverse := scFact("related", []string{"ent-B", "ent-A"}, []int{0, 1},
			[]string{"/public#obs-rev"}, "/public", "c-rev")
		reverse.Polarity = domain.PolarityNegative
		reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{reverse}
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "ent-A", MaxHops: 1,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		for _, edge := range got.Edges {
			if slices.Equal(edge.RefutingRootObsIDs, []string{"/public#obs-rev"}) ||
				slices.Equal(edge.RootObsIDs, []string{"/public#obs-rev"}) {
				t.Fatalf("reverse refutation attached to forward edge: %+v", edge)
			}
		}
	})
}

func TestPreviewV1_QC036_CandidateHubFolding(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "entity:root", domain.VisibilityPublic))
	state := scStateWithFootprint(t, "/public", "entity:root", 0, 60)
	cat = domain.SyncCatalogFootprint(cat, state)
	got, err := domain.PreviewEntityGraph(
		cat,
		map[string]domain.SpaceState{"/public": state},
		viewer,
		domain.GraphPreviewReq{EntityID: "entity:root", MaxHops: 1},
	)
	if err != nil {
		t.Fatalf("PreviewEntityGraph: %v", err)
	}
	if len(got.Edges) != domain.DefaultSuperNodeDegreeThreshold {
		t.Fatalf("candidate hub edges=%d want bounded threshold %d", len(got.Edges),
			domain.DefaultSuperNodeDegreeThreshold)
	}
	node, ok := scFindNode(got.Nodes, "entity:root")
	if !ok || !node.FoldedSuperNode || node.TotalDegree != 60 {
		t.Fatalf("candidate hub node=%+v want folded with total degree 60", node)
	}
}

func TestPreviewV2_QC017_SuperNodeFolding(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	t.Run("root_hub_returns_bounded_and_full_degree", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
		entities := []domain.EntityMeta{scEntity("/public", "entity:root", domain.VisibilityPublic)}
		for i := 0; i < 8; i++ {
			entities = append(entities, scEntity("/public", fmt.Sprintf("entity:nb-%d", i), domain.VisibilityPublic))
		}
		cat := scCatalogWithEntities(spaces, entities...)
		state := scStateWithFootprint(t, "/public", "entity:root", 1000, 0)
		cat = domain.SyncCatalogFootprint(cat, state)
		reader := newScReader()
		for i := 0; i < 8; i++ {
			reader.NeighborEdges["entity:root"] = append(reader.NeighborEdges["entity:root"], domain.EntityNeighborEdge{
				EdgeID: fmt.Sprintf("e-%d", i), NeighborEntityID: fmt.Sprintf("entity:nb-%d", i),
				Predicate: "rel", OriginSpacePath: "/public", ClaimID: fmt.Sprintf("c-%d", i),
			})
		}
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "entity:root", MaxHops: 2, SuperNodeDegreeThreshold: 5,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		if len(got.Edges) != 5 {
			t.Fatalf("hub edges=%d want bounded threshold 5", len(got.Edges))
		}
		node, ok := scFindNode(got.Nodes, "entity:root")
		if !ok || !node.FoldedSuperNode || node.TotalDegree != 1000 {
			t.Fatalf("root hub node=%+v want folded with indexed degree 1000", node)
		}
	})
	t.Run("non_root_hub_not_expanded", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "entity:root", domain.VisibilityPublic),
			scEntity("/public", "entity:hub", domain.VisibilityPublic),
		)
		state := scStateWithFootprint(t, "/public", "entity:hub", 1000, 0)
		cat = domain.SyncCatalogFootprint(cat, state)
		reader := newScReader()
		reader.NeighborEdges["entity:root"] = []domain.EntityNeighborEdge{{
			EdgeID: "e-root-hub", NeighborEntityID: "entity:hub", Predicate: "rel",
			OriginSpacePath: "/public", ClaimID: "c-root-hub",
		}}
		reader.NeighborEdges["entity:hub"] = []domain.EntityNeighborEdge{{
			EdgeID: "e-hub-out", NeighborEntityID: "ghost", Predicate: "rel",
			OriginSpacePath: "/public", ClaimID: "c-hub-out",
		}}
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "entity:root", MaxHops: 2, SuperNodeDegreeThreshold: 5,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		if len(got.Edges) != 1 || len(reader.NeighborCalls) != 1 {
			t.Fatalf("hub expanded: edges=%+v calls=%+v", got.Edges, reader.NeighborCalls)
		}
		node, ok := scFindNode(got.Nodes, "entity:hub")
		if !ok || !node.FoldedSuperNode || node.TotalDegree != 1000 {
			t.Fatalf("hub node=%+v want folded with indexed degree 1000", node)
		}
	})
	t.Run("candidate_only_hub_reports_zero_and_does_not_fold", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
		cat := scCatalogWithEntities(spaces, scEntity("/public", "entity:root", domain.VisibilityPublic))
		state := scStateWithFootprint(t, "/public", "entity:root", 0, 200)
		candidateSeen := false
		for _, edge := range state.Adjacency.NeighborsByEntity["entity:root"] {
			if edge.IsCandidate || edge.Predicate == "$possibly_same" {
				candidateSeen = true
			}
		}
		if !candidateSeen {
			t.Fatalf("fixture must include candidate adjacency rows: %+v", state.Adjacency.NeighborsByEntity["entity:root"])
		}
		cat = domain.SyncCatalogFootprint(cat, state)
		reader := newScReader()
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "entity:root", MaxHops: 2, SuperNodeDegreeThreshold: 5,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		node, ok := scFindNode(got.Nodes, "entity:root")
		if !ok || node.FoldedSuperNode || node.TotalDegree != 0 {
			t.Fatalf("candidate-only hub node=%+v want unfolded degree 0", node)
		}
		if len(got.Edges) != 0 {
			t.Fatalf("candidate-only hub edges=%+v want none", got.Edges)
		}
	})
	t.Run("cross_directory_hub_sums_local_and_peer_degree", func(t *testing.T) {
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"), "/hub": scPublicSpace("/hub"),
		}
		entities := []domain.EntityMeta{scEntity("/public", "entity:hub-root", domain.VisibilityPublic)}
		for i := 0; i < 50; i++ {
			entities = append(entities, scEntity("/hub", fmt.Sprintf("entity:peer-%d", i), domain.VisibilityPublic))
		}
		cat := scCatalogWithEntities(spaces, entities...)
		for i := 0; i < 50; i++ {
			linkID := fmt.Sprintf("peer-link-%d", i)
			cat.PeerLinks[linkID] = domain.PeerLink{
				LinkID: linkID, SourceSpacePath: "/public", SourceEntityID: "entity:hub-root",
				TargetSpacePath: "/hub", TargetEntityID: fmt.Sprintf("entity:peer-%d", i),
				Predicate: "related", EvidenceOriginSpace: "/public",
				EvidenceClaimID: fmt.Sprintf("c-peer-%d", i), Version: 1,
				Status: domain.PeerLinkActive,
			}
		}
		state := scStateWithFootprint(t, "/public", "entity:hub-root", 30, 100)
		cat = domain.SyncCatalogFootprint(cat, state)
		got, err := domain.PreviewEntityGraphV2(newScReader(), cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "entity:hub-root", MaxHops: 2, SuperNodeDegreeThreshold: 60,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		node, ok := scFindNode(got.Nodes, "entity:hub-root")
		if !ok || !node.FoldedSuperNode || node.TotalDegree != 80 {
			t.Fatalf("cross-directory hub node=%+v want folded total degree 80", node)
		}
	})
}

func TestPreviewV2_QC033_PerEntityIncidentDegree(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"), "/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "root", domain.VisibilityPublic),
		scEntity("/public", "peer", domain.VisibilityPublic),
		scEntity("/vault", "hidden", domain.VisibilityPrivate),
	)
	cat.PeerLinks["link-visible"] = domain.PeerLink{
		LinkID: "link-visible", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/public", TargetEntityID: "peer", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-visible", Version: 1,
		Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["link-hidden"] = domain.PeerLink{
		LinkID: "link-hidden", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/vault", TargetEntityID: "hidden", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-hidden", Version: 1,
		Status: domain.PeerLinkActive,
	}
	cat.PeerLinks["link-pending"] = domain.PeerLink{
		LinkID: "link-pending", SourceSpacePath: "/public", SourceEntityID: "root",
		TargetSpacePath: "/public", TargetEntityID: "peer", Predicate: "related",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "c-pending", Version: 1,
		Status: domain.PeerLinkPendingTarget,
	}
	raw, err := json.Marshal(cat)
	if err != nil {
		t.Fatalf("marshal catalog: %v", err)
	}
	var decoded domain.CatalogState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}
	for name, snapshot := range map[string]domain.CatalogState{
		"literal_unindexed": cat,
		"json_decoded":      decoded,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := domain.PreviewEntityGraphV2(newScReader(), snapshot, viewer, "/public", domain.GraphPreviewReq{
				EntityID: "root", MaxHops: 1,
			})
			if err != nil {
				t.Fatalf("PreviewEntityGraphV2: %v", err)
			}
			node, ok := scFindNode(got.Nodes, "root")
			if !ok || node.TotalDegree != 1 {
				t.Fatalf("root node=%+v want total degree 1 from active readable peer link only", node)
			}
		})
	}
}

func TestScopeCollector_QC018_BoundEvidenceWithdrawal(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"), "/org": scPublicSpace("/org"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/org", "ent-B", domain.VisibilityPublic),
	)
	cat.PeerLinks["link-live"] = domain.PeerLink{
		LinkID: "link-live", SourceSpacePath: "/public", SourceEntityID: "ent-A",
		TargetSpacePath: "/org", TargetEntityID: "ent-B", Predicate: "related",
		EvidenceOriginSpace: "/org", EvidenceClaimID: "c-live",
		Version: 1, Status: domain.PeerLinkActive,
	}
	reader := newScReader()
	reader.RegisterLedgerClaim("/org", "c-live", "obs-live")
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-live", NeighborEntityID: "ent-B", NeighborSpacePath: "/org", Predicate: "related",
		OriginSpacePath: "/org", ClaimID: "c-live", PeerLinkID: "link-live",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scLinkFact("related", []string{"ent-A", "ent-B"}, "/org", "c-live", "link-live", "/org#obs-live"),
	}
	run := func() domain.CollectedScope {
		t.Helper()
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-A"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope: %v", err)
		}
		return got
	}
	live := run()
	if !slices.Equal(live.SelectedEntities, []string{"ent-A", "ent-B"}) || len(live.Facts) != 1 {
		t.Fatalf("live scope selected=%v facts=%+v", live.SelectedEntities, live.Facts)
	}
	reader.WithdrawClaim("/org", "c-live")
	if domain.IsClaimActive(reader.Ledgers["/org"], "c-live", 0) {
		t.Fatalf("withdrawn claim must be tombstoned in the origin ledger")
	}
	if len(reader.NeighborEdges["ent-A"]) == 0 || len(reader.EntityFacts["ent-A"]) == 0 {
		t.Fatalf("withdrawal must not erase stored reader rows")
	}
	withdrawn := run()
	if !slices.Equal(withdrawn.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("withdrawn claim still expanded: %v", withdrawn.SelectedEntities)
	}
	if len(withdrawn.Facts) != 0 {
		t.Fatalf("withdrawn claim facts leaked: %+v", withdrawn.Facts)
	}
}

func TestScopeCollector_QC018_StalePublicLocator(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/vault", "ent-moved", domain.VisibilityPrivate),
	)
	cat.EntityFactIndex["ent-moved"] = []domain.FactLocator{{
		OriginSpacePath: "/public", ClaimID: "claim-old", Predicate: "secret_attr",
		Polarity: domain.PolarityPositive, EntityArgIDs: []string{"ent-moved"},
	}}
	reader := newScReader()
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("local_attr", []string{"ent-A", "v"}, []int{0},
			[]string{"/public#obs-local"}, "/public", "c-local"),
		scFact("secret_attr", []string{"ent-A", "ent-moved"}, []int{0, 1},
			[]string{"/public#obs-stale"}, "/public", "claim-old"),
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if len(reader.FactCalls) == 0 {
		t.Fatalf("test must exercise reader fact collection")
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("selected=%v want readable seed only", got.SelectedEntities)
	}
	if len(got.Facts) != 1 || got.Facts[0].Predicate != "local_attr" {
		t.Fatalf("stale public locator fact leaked: %+v", got.Facts)
	}
}

func TestPreviewV2_QC020_ObservationBoundary(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	reader := newScReader()
	reader.NeighborEdges["ent-A"] = []domain.EntityNeighborEdge{{
		EdgeID: "e-ab", NeighborEntityID: "ent-B", Predicate: "related",
		OriginSpacePath: "/public", ClaimID: "claim-AB",
	}}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("related", []string{"ent-A", "ent-B"}, []int{0, 1},
			[]string{"/public#obs-AB"}, "/public", "claim-AB"),
		scFact("label", []string{"ent-A", "alpha"}, []int{0},
			[]string{"/public#obs-label"}, "/public", "claim-label"),
		scFact("note", []string{"ent-A", "n"}, []int{0},
			[]string{"/public#obs-AB"}, "/public", "claim-AB"),
	}
	reader.EntityFacts["ent-B"] = []domain.SignedFactRecord{
		scFact("related", []string{"ent-C", "ent-B"}, []int{0, 1},
			[]string{"/public#obs-CB"}, "/public", "claim-CB"),
		scFact("status", []string{"ent-B", "ok"}, []int{0},
			[]string{"/public#obs-B"}, "/public", "claim-B"),
	}
	got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
		EntityID: "ent-A", MaxHops: 1,
	})
	if err != nil {
		t.Fatalf("PreviewEntityGraphV2: %v", err)
	}
	if _, ok := scFindNode(got.Nodes, "ent-C"); ok {
		t.Fatalf("out-of-depth entity exposed as node: %+v", got.Nodes)
	}
	obsIDs := make([]string, 0, len(got.Observations))
	for _, obs := range got.Observations {
		if obs.ObsID == "/public#obs-CB" || obs.EntityID == "ent-C" {
			t.Fatalf("out-of-graph observation leaked: %+v", got.Observations)
		}
		obsIDs = append(obsIDs, obs.ObsID)
	}
	slices.Sort(obsIDs)
	want := []string{"/public#obs-AB", "/public#obs-B", "/public#obs-label"}
	if !slices.Equal(obsIDs, want) {
		t.Fatalf("observation ids=%v want %v", obsIDs, want)
	}
}

func TestScopeCollector_QC021_DirectorySeedAuthorization(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/vault", "ent-moved", domain.VisibilityPrivate),
	)
	reader := newScReader()
	reader.SpaceFacts["/public"] = []domain.SignedFactRecord{
		scFact("local_attr", []string{"ent-A", "v"}, []int{0},
			[]string{"/public#obs-local"}, "/public", "c-local"),
		scFact("secret_attr", []string{"ent-A", "ent-moved"}, []int{0, 1},
			[]string{"/public#obs-stale"}, "/public", "claim-old"),
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/public", CaseID: "case-qc21",
		Budget: domain.EvalBudget{MaxHops: scHops(1)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if !slices.Equal(got.SelectedEntities, []string{"ent-A"}) {
		t.Fatalf("selected=%v want readable seed only", got.SelectedEntities)
	}
	if len(got.Facts) != 1 || got.Facts[0].Predicate != "local_attr" {
		t.Fatalf("unreadable seed fact leaked: %+v", got.Facts)
	}
	for _, call := range reader.NeighborCalls {
		if slices.Contains(call.EntityIDs, "ent-moved") {
			t.Fatalf("neighbor read issued for unreadable seed: %+v", call)
		}
	}
}

func TestScopeCollector_QC022_ManifestAuthorizedDependencies(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		"/vault": scVaultSpace("/vault"),
	}
	cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-A", domain.VisibilityPublic))
	cat.EntityFootprints["ent-A"] = append(cat.EntityFootprints["ent-A"],
		domain.FootprintEntry{SpacePath: "/vault", LinkKind: domain.FootprintNative})
	reader := newScReader()
	reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
	reader.EpochOntology["/vault"] = MemOntologyEntry{Epoch: 99, Layer: domain.NewOntologyLayer()}
	reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{
		scFact("local_attr", []string{"ent-A", "v"}, []int{0},
			[]string{"/public#obs-local"}, "/public", "c-local"),
	}
	got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
		RootEntityIDs: []string{"ent-A"},
		Budget:        domain.EvalBudget{MaxHops: scHops(0)},
	})
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	if epoch, ok := got.Manifest.SpaceEpochs["/vault"]; ok {
		t.Fatalf("restricted footprint dependency leaked epoch=%d manifest=%+v", epoch, got.Manifest.SpaceEpochs)
	}
	if reader.OntologyCalls["/vault"] != 0 {
		t.Fatalf("restricted footprint ontology read: %+v", reader.OntologyCalls)
	}
}

func TestScopeCollector_QC023_LinkPredicateAndEvidenceBinding(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
	cat := scCatalogWithEntities(spaces,
		scEntity("/public", "ent-A", domain.VisibilityPublic),
		scEntity("/public", "ent-B", domain.VisibilityPublic),
		scEntity("/public", "ent-C", domain.VisibilityPublic),
	)
	baseLink := func() domain.PeerLink {
		return domain.PeerLink{
			LinkID: "link-qc23", SourceSpacePath: "/public", SourceEntityID: "ent-A",
			TargetSpacePath: "/public", TargetEntityID: "ent-B", Predicate: "related",
			EvidenceOriginSpace: "/public", EvidenceClaimID: "c1",
			Version: 2, Status: domain.PeerLinkActive,
		}
	}
	cases := []struct {
		name     string
		link     domain.PeerLink
		fact     domain.SignedFactRecord
		accepted bool
	}{
		{
			name: "predicate_changed_with_reused_claim",
			link: func() domain.PeerLink { l := baseLink(); l.Predicate = "new_rel"; return l }(),
			fact: func() domain.SignedFactRecord {
				f := scLinkFact("old_rel", []string{"ent-A", "ent-B"}, "/public", "c1", "link-qc23", "/public#obs")
				return f
			}(),
		},
		{
			name: "shared_endpoint_only",
			link: func() domain.PeerLink { l := baseLink(); l.TargetEntityID = "ent-C"; return l }(),
			fact: scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c1", "link-qc23", "/public#obs"),
		},
		{
			name: "missing_evidence",
			link: baseLink(),
			fact: func() domain.SignedFactRecord {
				f := scLinkFact("related", []string{"ent-A", "ent-B"}, "", "", "link-qc23", "/public#obs")
				return f
			}(),
		},
		{
			name: "mismatched_claim",
			link: baseLink(),
			fact: scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c2", "link-qc23", "/public#obs"),
		},
		{
			name:     "matching_binding",
			link:     baseLink(),
			fact:     scLinkFact("related", []string{"ent-A", "ent-B"}, "/public", "c1", "link-qc23", "/public#obs"),
			accepted: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat.PeerLinks["link-qc23"] = tc.link
			reader := newScReader()
			reader.EntityFacts["ent-A"] = []domain.SignedFactRecord{tc.fact}
			got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
				Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
				RootEntityIDs: []string{"ent-A", "ent-B"},
				Budget:        domain.EvalBudget{MaxHops: scHops(1)},
			})
			if err != nil {
				t.Fatalf("CollectEvalScope: %v", err)
			}
			if tc.accepted && len(got.Facts) != 1 {
				t.Fatalf("matching bound fact rejected: %+v", got.Facts)
			}
			if !tc.accepted && len(got.Facts) != 0 {
				t.Fatalf("invalid bound fact accepted: %+v", got.Facts)
			}
		})
	}
}

func qc025Catalog(withVault bool) domain.CatalogState {
	spaces := map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
	}
	entities := []domain.EntityMeta{
		scEntity("/public", "ent-payer", domain.VisibilityPublic),
		scEntity("/public", "ent-payee", domain.VisibilityPublic),
		scEntity("/public", "ent-bank", domain.VisibilityPublic),
	}
	if withVault {
		spaces["/vault"] = scVaultSpace("/vault")
		entities = append(entities, scEntity("/vault", "ent-secret", domain.VisibilityPrivate))
	}
	return scCatalogWithEntities(spaces, entities...)
}

func qc025Link() domain.PeerLink {
	return domain.PeerLink{
		LinkID: "link-qc25", SourceSpacePath: "/public", SourceEntityID: "ent-payer",
		TargetSpacePath: "/public", TargetEntityID: "ent-payee", Predicate: "transfer",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "claim-transfer",
		Version: 1, Status: domain.PeerLinkActive,
	}
}

func qc025Fact(predicate string, args []string, indexes []int) domain.SignedFactRecord {
	fact := scFact(predicate, args, indexes, []string{"/public#obs-transfer"}, "/public", "claim-transfer")
	fact.PeerLinkID = "link-qc25"
	return fact
}

func TestScopeCollector_QC025_MultiAryLinkFact(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	cases := []struct {
		name      string
		withVault bool
		roots     []string
		fact      domain.SignedFactRecord
		accepted  bool
	}{
		{
			name:     "matching_nary_binding",
			roots:    []string{"ent-payer", "ent-payee", "ent-bank"},
			fact:     qc025Fact("transfer", []string{"ent-payer", "ent-payee", "ent-bank", "100"}, []int{0, 1, 2}),
			accepted: true,
		},
		{
			name:  "missing_link_endpoint",
			roots: []string{"ent-payer", "ent-bank"},
			fact:  qc025Fact("transfer", []string{"ent-payer", "ent-bank"}, []int{0, 1}),
		},
		{
			name:  "extra_role_not_selected",
			roots: []string{"ent-payer", "ent-payee"},
			fact:  qc025Fact("transfer", []string{"ent-payer", "ent-payee", "ent-bank", "100"}, []int{0, 1, 2}),
		},
		{
			name:      "extra_role_unreadable",
			withVault: true,
			roots:     []string{"ent-payer", "ent-payee"},
			fact:      qc025Fact("transfer", []string{"ent-payer", "ent-payee", "ent-secret", "100"}, []int{0, 1, 2}),
		},
		{
			name:  "source_predicate_mismatch",
			roots: []string{"ent-payer", "ent-payee", "ent-bank"},
			fact:  qc025Fact("loan", []string{"ent-payer", "ent-payee", "ent-bank", "100"}, []int{0, 1, 2}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat := qc025Catalog(tc.withVault)
			cat.PeerLinks["link-qc25"] = qc025Link()
			reader := newScReader()
			reader.EntityFacts["ent-payer"] = []domain.SignedFactRecord{tc.fact}
			got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
				Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
				RootEntityIDs: tc.roots, Budget: domain.EvalBudget{MaxHops: scHops(1)},
			})
			if err != nil {
				t.Fatalf("CollectEvalScope: %v", err)
			}
			if tc.accepted {
				if len(got.Facts) != 1 || !slices.Equal(got.Facts[0].Args, tc.fact.Args) {
					t.Fatalf("n-ary bound fact not fully retained: %+v", got.Facts)
				}
				return
			}
			if len(got.Facts) != 0 {
				t.Fatalf("boundary-cut n-ary fact accepted: %+v", got.Facts)
			}
		})
	}
}

func TestPreviewV2_QC025_MultiAryLinkFactMembership(t *testing.T) {
	viewer := userPrincipal("user:viewer")
	const obs = "/public#obs-transfer"
	linkBank := domain.PeerLink{
		LinkID: "link-bank", SourceSpacePath: "/public", SourceEntityID: "ent-payer",
		TargetSpacePath: "/public", TargetEntityID: "ent-bank", Predicate: "holds",
		EvidenceOriginSpace: "/public", EvidenceClaimID: "claim-bank",
		Version: 1, Status: domain.PeerLinkActive,
	}
	baseNeighbor := domain.EntityNeighborEdge{
		EdgeID: "e-qc25", NeighborEntityID: "ent-payee", NeighborSpacePath: "/public",
		Predicate: "transfer", OriginSpacePath: "/public", ClaimID: "claim-transfer",
		PeerLinkID: "link-qc25",
	}
	fact := qc025Fact("transfer", []string{"ent-payer", "ent-payee", "ent-bank", "100"}, []int{0, 1, 2})
	t.Run("extra_role_in_graph_attaches_exact_link", func(t *testing.T) {
		cat := qc025Catalog(false)
		cat.PeerLinks["link-qc25"] = qc025Link()
		cat.PeerLinks["link-bank"] = linkBank
		reader := newScReader()
		reader.NeighborEdges["ent-payer"] = []domain.EntityNeighborEdge{baseNeighbor, {
			EdgeID: "e-bank", NeighborEntityID: "ent-bank", NeighborSpacePath: "/public",
			Predicate: "holds", OriginSpacePath: "/public", ClaimID: "claim-bank",
			PeerLinkID: "link-bank",
		}}
		reader.EntityFacts["ent-payer"] = []domain.SignedFactRecord{fact}
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "ent-payer", MaxHops: 1,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		found := false
		for _, edge := range got.Edges {
			if edge.LinkID != "link-qc25" {
				continue
			}
			found = true
			if edge.FromEntity != "ent-payer" || edge.ToEntity != "ent-payee" ||
				!slices.Contains(edge.RootObsIDs, obs) {
				t.Fatalf("n-ary link evidence not bound to exact link edge: %+v", edge)
			}
		}
		if !found {
			t.Fatalf("link-qc25 edge missing: %+v", got.Edges)
		}
	})
	t.Run("extra_role_outside_graph_rejected", func(t *testing.T) {
		cat := qc025Catalog(false)
		cat.PeerLinks["link-qc25"] = qc025Link()
		reader := newScReader()
		reader.NeighborEdges["ent-payer"] = []domain.EntityNeighborEdge{baseNeighbor}
		reader.EntityFacts["ent-payer"] = []domain.SignedFactRecord{fact}
		got, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "ent-payer", MaxHops: 1,
		})
		if err != nil {
			t.Fatalf("PreviewEntityGraphV2: %v", err)
		}
		for _, edge := range got.Edges {
			if slices.Contains(edge.RootObsIDs, obs) {
				t.Fatalf("n-ary fact leaked outside preview graph: %+v", edge)
			}
		}
		if len(got.Observations) != 0 {
			t.Fatalf("out-of-graph observation leaked: %+v", got.Observations)
		}
	})
}
