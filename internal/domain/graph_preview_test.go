package domain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func gpLayer() domain.OntologyLayer {
	layer := domain.NewOntologyLayer()
	layer.Terms["entity"] = domain.TermDef{
		Name: "entity", Kind: domain.TermEntityKind,
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	}
	layer.Terms["related"] = domain.TermDef{
		Name: "related", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "left", EntityKind: "entity"}, {Name: "right", EntityKind: "entity"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	}
	layer.Terms["triple"] = domain.TermDef{
		Name: "triple", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "first", EntityKind: "entity"},
			{Name: "second", EntityKind: "entity"},
			{Name: "third", EntityKind: "entity"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	}
	layer.Terms["has_scalar"] = domain.TermDef{
		Name: "has_scalar", Kind: domain.TermPredicate,
		Roles:     []domain.RoleDef{{Name: "who", EntityKind: "entity"}, {Name: "label", EntityKind: "string"}},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/", Version: 1,
	}
	return layer
}

func gpAuthor() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func gpLedger(spacePath string) domain.SpaceLedger {
	return domain.SpaceLedger{
		Observations: map[string]domain.Observation{
			"obs:seed": {
				ID: "obs:seed", SpacePath: spacePath, SourceID: "seed",
				SourceKind: domain.SourceDirectRecord, Excerpt: "seed observation",
				Seq: 1, Author: gpAuthor(),
			},
		},
		Mentions:     make(map[string]domain.ScopedMention),
		Claims:       make(map[string]domain.Claim),
		MentionLinks: make(map[string]domain.MentionLink),
		Tombstones:   make(map[string]domain.Tombstone),
	}
}

func gpAddMention(ledger domain.SpaceLedger, id string) {
	ledger.Mentions[id] = domain.ScopedMention{
		ID: id, ObsID: "obs:seed", EntityKind: "entity",
		SurfaceText: id, Seq: 1,
	}
}

func gpAddClaim(ledger domain.SpaceLedger, id, predicate string, args ...string) {
	ledger.Claims[id] = domain.Claim{
		ID: id, ObsID: "obs:seed", Predicate: predicate,
		ArgMentionIDs: args, Polarity: domain.PolarityPositive,
		Seq: 1, Author: gpAuthor(),
	}
}

func gpState(t *testing.T, path string, layer domain.OntologyLayer, ledger domain.SpaceLedger) domain.SpaceState {
	t.Helper()
	state, err := domain.NewSpaceState(path)
	if err != nil {
		t.Fatalf("NewSpaceState(%q): %v", path, err)
	}
	state.Ontology = layer
	state.Ledger = ledger
	return state
}

func gpGrant(
	t *testing.T,
	cat domain.CatalogState,
	admin protocol.CallerPrincipal,
	spacePath, subject string,
	mask domain.PermissionMask,
) domain.CatalogState {
	t.Helper()
	next, err := domain.GrantPermission(cat, admin, spacePath, subject, mask)
	if err != nil {
		t.Fatalf("GrantPermission(%q, %q): %v", spacePath, subject, err)
	}
	return next
}

func gpFindNode(t *testing.T, nodes []domain.GraphNode, entityID string) domain.GraphNode {
	t.Helper()
	for _, node := range nodes {
		if node.EntityID == entityID {
			return node
		}
	}
	t.Fatalf("node %q not found in %+v", entityID, nodes)
	return domain.GraphNode{}
}

func gpBuildSuperNodeFixture(t *testing.T) (domain.CatalogState, map[string]domain.SpaceState, protocol.CallerPrincipal) {
	t.Helper()
	admin := gpAuthor()
	cat := mustBootstrap(t, "user:admin")
	cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", nil, false)
	cat = gpGrant(t, cat, admin, "/sales/pudong", "user:bob", domain.PermRead)
	layer := gpLayer()
	ledger := gpLedger("/sales/pudong")
	for _, id := range []string{"city:shanghai", "client:vip_1", "person:guarantor", "company:acme"} {
		gpAddMention(ledger, id)
	}
	gpAddClaim(ledger, "claim:city-vip", "related", "city:shanghai", "client:vip_1")
	for i := 0; i < 10000; i++ {
		property := fmt.Sprintf("property:%05d", i)
		gpAddClaim(ledger, fmt.Sprintf("claim:city-prop-%05d", i), "related", "city:shanghai", property)
	}
	gpAddClaim(ledger, "claim:vip-guarantor", "related", "client:vip_1", "person:guarantor")
	gpAddClaim(ledger, "claim:guarantor-company", "related", "person:guarantor", "company:acme")
	state := gpState(t, "/sales/pudong", layer, ledger)
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")
	state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
	cat = domain.SyncCatalogFootprint(cat, state)
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
	return cat, map[string]domain.SpaceState{"/sales/pudong": state}, bob
}

func TestPreviewEntityGraph_Under5msWith10000EdgeSuperNodeHub(t *testing.T) {
	cat, spaces, bob := gpBuildSuperNodeFixture(t)
	req := domain.GraphPreviewReq{
		EntityID: "client:vip_1", MaxHops: 2,
		SuperNodeDegreeThreshold: domain.DefaultSuperNodeDegreeThreshold,
	}
	const runs = 20
	var total time.Duration
	for i := 0; i < runs; i++ {
		start := time.Now()
		resp, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
		total += time.Since(start)
		if err != nil {
			t.Fatalf("PreviewEntityGraph: %v", err)
		}
		if i != 0 {
			continue
		}
		assertSuperNodePreview(t, resp)
	}
	avg := total / runs
	if avg >= 5*time.Millisecond {
		t.Fatalf("average preview latency %v exceeds 5ms budget", avg)
	}
}

func assertSuperNodePreview(t *testing.T, resp domain.GraphPreviewResp) {
	t.Helper()
	if resp.RootEntityID != "client:vip_1" {
		t.Fatalf("root = %q", resp.RootEntityID)
	}
	city := gpFindNode(t, resp.Nodes, "city:shanghai")
	if !city.FoldedSuperNode || city.TotalDegree != 10001 {
		t.Fatalf("city supernode = %+v", city)
	}
	if len(resp.Nodes) != 4 {
		t.Fatalf("expected 4 nodes, got %d: %+v", len(resp.Nodes), resp.Nodes)
	}
	for _, node := range resp.Nodes {
		if len(node.EntityID) >= 9 && node.EntityID[:9] == "property:" {
			t.Fatalf("unexpected property node %q", node.EntityID)
		}
	}
	for _, edge := range resp.Edges {
		if len(edge.ToEntity) >= 9 && edge.ToEntity[:9] == "property:" {
			t.Fatalf("unexpected property edge %+v", edge)
		}
	}
	root := gpFindNode(t, resp.Nodes, "client:vip_1")
	if root.TotalDegree != 2 {
		t.Fatalf("root degree = %d", root.TotalDegree)
	}
	if resp.RestrictedRefs != 0 || resp.HoistBlockedByRestrictedRefs {
		t.Fatalf("unexpected restricted refs: %+v", resp)
	}
	if len(resp.VisibleFootprints) != 1 || resp.VisibleFootprints[0].SpacePath != "/sales/pudong" {
		t.Fatalf("visible footprints = %+v", resp.VisibleFootprints)
	}
}

func TestPreviewEntityGraph_ZeroSideChannelAndRestrictedRefsGate(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, "user:admin")
	cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/sales/pudong", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/internal", nil, false)
	cat = mustCreateSpace(t, cat, admin, "/internal/hr", nil, true)
	cat = gpGrant(t, cat, admin, "/sales/pudong", "user:bob", domain.PermRead)
	layer := gpLayer()
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")

	hrLedger := gpLedger("/internal/hr")
	for _, id := range []string{"secret:proj_x", "person:secret_owner", "person:candidate_z", "secret:s1"} {
		gpAddMention(hrLedger, id)
	}
	gpAddClaim(hrLedger, "claim:secret-owner", "related", "secret:proj_x", "person:secret_owner")
	gpAddClaim(hrLedger, "claim:cand-secret", "related", "person:candidate_z", "secret:s1")
	hrState := gpState(t, "/internal/hr", layer, hrLedger)
	hrState.Adjacency = domain.RebuildSpaceAdjacency(onto, hrState)

	salesLedger := gpLedger("/sales/pudong")
	for _, id := range []string{"person:candidate_z", "property:p1"} {
		gpAddMention(salesLedger, id)
	}
	gpAddClaim(salesLedger, "claim:cand-sales", "related", "person:candidate_z", "property:p1")
	salesState := gpState(t, "/sales/pudong", layer, salesLedger)
	salesState.Adjacency = domain.RebuildSpaceAdjacency(onto, salesState)

	cat = domain.SyncCatalogFootprint(cat, hrState)
	cat = domain.SyncCatalogFootprint(cat, salesState)
	spaces := map[string]domain.SpaceState{
		"/sales/pudong": salesState,
		"/internal/hr":  hrState,
	}
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}

	secretResp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "secret:proj_x"})
	if !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("secret preview err = %v, want ErrEntityNotFound", err)
	}
	if secretResp.RestrictedRefs != 0 || len(secretResp.Nodes) != 0 || len(secretResp.Edges) != 0 {
		t.Fatalf("secret preview leaked response: %+v", secretResp)
	}
	missingResp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "secret:does_not_exist"})
	if !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("missing preview err = %v, want ErrEntityNotFound", err)
	}
	if missingResp.RestrictedRefs != 0 {
		t.Fatalf("missing entity leaked restricted refs: %+v", missingResp)
	}

	resp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:candidate_z"})
	if err != nil {
		t.Fatalf("candidate preview: %v", err)
	}
	if resp.RestrictedRefs != 1 || !resp.HoistBlockedByRestrictedRefs {
		t.Fatalf("restricted gates wrong: restricted=%d blocked=%v", resp.RestrictedRefs, resp.HoistBlockedByRestrictedRefs)
	}
	if resp.Recommendation != domain.RecommendBlockedByPermissions {
		t.Fatalf("recommendation = %q", resp.Recommendation)
	}
	assertNoRestrictedSpaceLeak(t, resp)
	gpFindNode(t, resp.Nodes, "property:p1")
}

func assertNoRestrictedSpaceLeak(t *testing.T, resp domain.GraphPreviewResp) {
	t.Helper()
	for _, fp := range resp.VisibleFootprints {
		if fp.SpacePath == "/internal/hr" {
			t.Fatalf("leaked restricted footprint %+v", fp)
		}
	}
	for _, edge := range resp.Edges {
		if edge.SpacePath == "/internal/hr" || edge.ToEntity == "secret:s1" || edge.FromEntity == "secret:s1" {
			t.Fatalf("leaked restricted edge %+v", edge)
		}
	}
	for _, node := range resp.Nodes {
		if node.EntityID == "secret:s1" {
			t.Fatalf("leaked restricted node %+v", node)
		}
		for _, spacePath := range node.VisibleSpaces {
			if spacePath == "/internal/hr" {
				t.Fatalf("leaked restricted visible space %+v", node)
			}
		}
	}
}

func TestPreviewEntityGraph_LCAVsSymlinkAdvisor(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, "user:admin")
	for _, path := range []string{
		"/china", "/china/sh", "/china/sh/pudong", "/china/sh/xuhui",
		"/overseas", "/overseas/sg", "/overseas/sg/marina",
	} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/", "user:bob", domain.PermRead)
	layer := gpLayer()
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")

	makeState := func(path string, entities map[string]string) domain.SpaceState {
		ledger := gpLedger(path)
		for entity, partner := range entities {
			gpAddMention(ledger, entity)
			gpAddMention(ledger, partner)
			gpAddClaim(ledger, "claim:"+entity+":"+partner, "related", entity, partner)
		}
		state := gpState(t, path, layer, ledger)
		state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
		return state
	}
	pudong := makeState("/china/sh/pudong", map[string]string{
		"person:shared_sh":    "property:p_sh",
		"person:shared_world": "property:p_world",
	})
	xuhui := makeState("/china/sh/xuhui", map[string]string{
		"person:shared_sh": "property:x_sh",
	})
	marina := makeState("/overseas/sg/marina", map[string]string{
		"person:shared_world": "property:m_world",
	})
	cat = domain.SyncCatalogFootprint(cat, pudong)
	cat = domain.SyncCatalogFootprint(cat, xuhui)
	cat = domain.SyncCatalogFootprint(cat, marina)
	spaces := map[string]domain.SpaceState{
		"/china/sh/pudong":    pudong,
		"/china/sh/xuhui":     xuhui,
		"/overseas/sg/marina": marina,
	}
	bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}

	shResp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:shared_sh"})
	if err != nil {
		t.Fatalf("shared_sh preview: %v", err)
	}
	if shResp.Recommendation != domain.RecommendHoistToLCA || shResp.RecommendedLCA != "/china/sh" {
		t.Fatalf("shared_sh recommendation = %q lca=%q", shResp.Recommendation, shResp.RecommendedLCA)
	}
	if shResp.AffectedSiblingSpaces < 0 {
		t.Fatalf("negative affected siblings: %d", shResp.AffectedSiblingSpaces)
	}
	worldResp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:shared_world"})
	if err != nil {
		t.Fatalf("shared_world preview: %v", err)
	}
	if worldResp.Recommendation != domain.RecommendCreateSymlink || worldResp.RecommendedLCA != "/" {
		t.Fatalf("shared_world recommendation = %q lca=%q", worldResp.Recommendation, worldResp.RecommendedLCA)
	}
	if worldResp.AffectedSiblingSpaces < 3 {
		t.Fatalf("expected >=3 affected siblings, got %d", worldResp.AffectedSiblingSpaces)
	}
}

func TestGraphPreview_Adversarial(t *testing.T) {
	admin := gpAuthor()
	layer := gpLayer()
	onto := domain.ResolveEffectiveOntology(nil, layer, nil, "")

	t.Run("possibly_same_candidate_edge", func(t *testing.T) {
		ledger := gpLedger("/sales/pudong")
		gpAddMention(ledger, "person:a")
		gpAddMention(ledger, "person:b")
		ledger.MentionLinks["link:1"] = domain.MentionLink{
			ID: "link:1", ObsID: "obs:seed", LeftMentionID: "person:a",
			RightMentionID: "person:b", Kind: domain.MentionPossiblySame,
			Seq: 1, Author: admin,
		}
		state := gpState(t, "/sales/pudong", layer, ledger)
		adj := domain.RebuildSpaceAdjacency(onto, state)
		if len(adj.NeighborsByEntity["person:a"]) != 1 {
			t.Fatalf("candidate adjacency = %+v", adj.NeighborsByEntity["person:a"])
		}
		state.Adjacency = adj
		cat := mustBootstrap(t, "user:admin")
		cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/sales/pudong", nil, false)
		cat = gpGrant(t, cat, admin, "/sales/pudong", "user:bob", domain.PermRead)
		cat = domain.SyncCatalogFootprint(cat, state)
		bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
		resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/sales/pudong": state}, bob,
			domain.GraphPreviewReq{EntityID: "person:a"})
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		foundCandidate := false
		for _, edge := range resp.Edges {
			if edge.IsCandidate && edge.Predicate == "$possibly_same" && edge.ToEntity == "person:b" {
				foundCandidate = true
			}
		}
		if !foundCandidate {
			t.Fatalf("candidate edge missing: %+v", resp.Edges)
		}
		gpFindNode(t, resp.Nodes, "person:b")
	})

	t.Run("ternary_roles_all_pairs_bidirectional", func(t *testing.T) {
		ledger := gpLedger("/sales/pudong")
		for _, id := range []string{"person:a", "person:b", "person:c"} {
			gpAddMention(ledger, id)
		}
		gpAddClaim(ledger, "claim:triple", "triple", "person:a", "person:b", "person:c")
		state := gpState(t, "/sales/pudong", layer, ledger)
		adj := domain.RebuildSpaceAdjacency(onto, state)
		for _, entity := range []string{"person:a", "person:b", "person:c"} {
			if adj.DegreeByEntity[entity] != 2 || len(adj.NeighborsByEntity[entity]) != 2 {
				t.Fatalf("entity %q neighbors = %+v degree=%d", entity, adj.NeighborsByEntity[entity], adj.DegreeByEntity[entity])
			}
		}
	})

	t.Run("scalar_roles_skipped", func(t *testing.T) {
		ledger := gpLedger("/sales/pudong")
		gpAddMention(ledger, "person:a")
		gpAddMention(ledger, "person:b")
		gpAddClaim(ledger, "claim:scalar", "has_scalar", "person:a", "south")
		gpAddClaim(ledger, "claim:related", "related", "person:a", "person:b")
		state := gpState(t, "/sales/pudong", layer, ledger)
		adj := domain.RebuildSpaceAdjacency(onto, state)
		if _, ok := adj.NeighborsByEntity["south"]; ok {
			t.Fatalf("scalar literal became entity node: %+v", adj)
		}
		if _, ok := adj.EntityKinds["south"]; ok {
			t.Fatalf("scalar literal got entity kind: %+v", adj.EntityKinds)
		}
		if adj.DegreeByEntity["person:a"] != 1 {
			t.Fatalf("person:a degree = %d", adj.DegreeByEntity["person:a"])
		}
	})

	t.Run("deterministic_repeated_calls", func(t *testing.T) {
		ledger := gpLedger("/sales/pudong")
		for _, id := range []string{"person:a", "person:b", "person:c"} {
			gpAddMention(ledger, id)
		}
		gpAddClaim(ledger, "claim:ab", "related", "person:a", "person:b")
		gpAddClaim(ledger, "claim:ac", "related", "person:a", "person:c")
		state := gpState(t, "/sales/pudong", layer, ledger)
		state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
		cat := mustBootstrap(t, "user:admin")
		cat = mustCreateSpace(t, cat, admin, "/sales", nil, false)
		cat = mustCreateSpace(t, cat, admin, "/sales/pudong", nil, false)
		cat = gpGrant(t, cat, admin, "/sales/pudong", "user:bob", domain.PermRead)
		cat = domain.SyncCatalogFootprint(cat, state)
		bob := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:bob"}
		spaces := map[string]domain.SpaceState{"/sales/pudong": state}
		first, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:a"})
		if err != nil {
			t.Fatalf("first preview: %v", err)
		}
		for i := 0; i < 5; i++ {
			next, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:a"})
			if err != nil {
				t.Fatalf("repeat preview: %v", err)
			}
			if !reflect.DeepEqual(first.Nodes, next.Nodes) || !reflect.DeepEqual(first.Edges, next.Edges) {
				t.Fatalf("non-deterministic preview:\nfirst=%+v\nnext=%+v", first, next)
			}
		}
		for i := 1; i < len(first.Nodes); i++ {
			if first.Nodes[i-1].EntityID > first.Nodes[i].EntityID {
				t.Fatalf("nodes not sorted: %+v", first.Nodes)
			}
		}
	})

	t.Run("footprint_sync_idempotent_and_prunes", func(t *testing.T) {
		ledger := gpLedger("/sales/pudong")
		gpAddMention(ledger, "person:a")
		gpAddClaim(ledger, "claim:ab", "related", "person:a", "person:b")
		state := gpState(t, "/sales/pudong", layer, ledger)
		state.Adjacency = domain.RebuildSpaceAdjacency(onto, state)
		cat := mustBootstrap(t, "user:admin")
		cat = domain.SyncCatalogFootprint(cat, state)
		cat = domain.SyncCatalogFootprint(cat, state)
		if got := len(cat.EntityFootprints["person:a"]); got != 1 {
			t.Fatalf("duplicate footprint entries: %d %+v", got, cat.EntityFootprints["person:a"])
		}
		empty := gpState(t, "/sales/pudong", layer, gpLedger("/sales/pudong"))
		cat = domain.SyncCatalogFootprint(cat, empty)
		if _, ok := cat.EntityFootprints["person:a"]; ok {
			t.Fatalf("stale footprint survived resync: %+v", cat.EntityFootprints["person:a"])
		}
	})

	t.Run("blank_entity_and_invalid_principal_fail_closed", func(t *testing.T) {
		cat, spaces, bob := gpBuildSuperNodeFixture(t)
		_, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "   "})
		if !errors.Is(err, domain.ErrEntityNotFound) {
			t.Fatalf("blank entity err = %v", err)
		}
		bad := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "bob"}
		_, err = domain.PreviewEntityGraph(cat, spaces, bad, domain.GraphPreviewReq{EntityID: "client:vip_1"})
		if !errors.Is(err, protocol.ErrInvalidPrincipal) {
			t.Fatalf("invalid principal err = %v", err)
		}
	})
}

func gpQCPublicLayer() domain.OntologyLayer {
	layer := gpLayer()
	for _, name := range []string{"related", "triple", "has_scalar"} {
		term := layer.Terms[name]
		term.PublicBaseline = true
		layer.Terms[name] = term
	}
	return layer
}

func gpQCNewState(t *testing.T, path string) domain.SpaceState {
	t.Helper()
	state, err := domain.NewSpaceState(path)
	if err != nil {
		t.Fatalf("NewSpaceState(%q): %v", path, err)
	}
	return state
}

func gpQCMutation(
	obsID, sourceID, spacePath string,
	mentions []domain.ScopedMention,
	claims []domain.Claim,
) domain.WriteMutation {
	obs := domain.Observation{
		ID: obsID, SpacePath: spacePath, SourceID: sourceID,
		SourceKind: domain.SourceDirectRecord, Excerpt: obsID, Author: gpAuthor(),
	}
	outMentions := make([]domain.ScopedMention, len(mentions))
	for i, mention := range mentions {
		mention.ObsID = obsID
		if mention.EntityKind == "" {
			mention.EntityKind = "entity"
		}
		if mention.SurfaceText == "" {
			mention.SurfaceText = mention.ID
		}
		outMentions[i] = mention
	}
	outClaims := make([]domain.Claim, len(claims))
	for i, claim := range claims {
		claim.ObsID = obsID
		if claim.ID == "" {
			claim.ID = fmt.Sprintf("claim:%s:%d", obsID, i)
		}
		claim.Polarity = domain.PolarityPositive
		if claim.Author.Kind == "" {
			claim.Author = gpAuthor()
		}
		outClaims[i] = claim
	}
	return domain.WriteMutation{
		Observations: []domain.Observation{obs}, Mentions: outMentions, Claims: outClaims,
	}
}

func gpQCApply(
	t *testing.T,
	cat domain.CatalogState,
	layers []domain.OntologyLayer,
	state domain.SpaceState,
	summary string,
	mut domain.WriteMutation,
) domain.SpaceState {
	t.Helper()
	next, _, err := domain.ApplySpaceMutation(cat, layers, state, gpAuthor(), "", summary, mut)
	if err != nil {
		t.Fatalf("ApplySpaceMutation(%q, %q): %v", state.SpacePath, summary, err)
	}
	return next
}

func gpQCLink(
	t *testing.T,
	cat domain.CatalogState,
	linkID, via, host, entity string,
	allowed []string,
) domain.CatalogState {
	t.Helper()
	next, err := domain.RegisterSymlink(cat, gpAuthor(), domain.SymlinkDef{
		LinkID: linkID, ViaSpacePath: via, HostSpacePath: host,
		EntityID: entity, Mode: domain.SymlinkRO, AllowedPredicates: allowed,
	})
	if err != nil {
		t.Fatalf("RegisterSymlink(%q): %v", linkID, err)
	}
	return next
}

func gpQCNodeMentions(ids ...string) []domain.ScopedMention {
	out := make([]domain.ScopedMention, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.ScopedMention{ID: id})
	}
	return out
}

func gpQCHasEdge(edges []domain.GraphEdge, space, from, to, predicate string) bool {
	for _, edge := range edges {
		if edge.SpacePath == space && edge.FromEntity == from &&
			edge.ToEntity == to && edge.Predicate == predicate {
			return true
		}
	}
	return false
}

func gpQCHasSpace(entry domain.FootprintEntry, space string) bool {
	return entry.SpacePath == space
}

func TestGraphPreview_QCProjectedRelationEdges(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/via", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host relation",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	cat = gpQCLink(t, cat, "link-host", "/via", "/host", "person:a", []string{"related"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-host"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	via := domain.ApplySymlinkProjection(gpQCNewState(t, "/via"), "link-host", facts)
	cat = domain.SyncCatalogFootprint(cat, via)
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/via": via}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("projected preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/via", "person:a", "person:b", "related") {
		t.Fatalf("projected relation edge missing: %+v", resp.Edges)
	}
	root := gpFindNode(t, resp.Nodes, "person:a")
	neighbor := gpFindNode(t, resp.Nodes, "person:b")
	if root.TotalDegree == 0 || neighbor.TotalDegree == 0 {
		t.Fatalf("projected relation degrees missing: %+v", resp.Nodes)
	}
}

func TestGraphPreview_QCInheritedBaselineRelationEdges(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/area", "/area/desk"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/area/desk", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	ancestor := gpQCApply(t, cat, layers, gpQCNewState(t, "/area"), "ancestor relation",
		gpQCMutation("obs:area", "src-area", "/area", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	baseline, err := domain.BuildChildBaselineSnapshot(layers, ancestor)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot: %v", err)
	}
	desk := gpQCNewState(t, "/area/desk")
	desk.InheritedBaseline = baseline
	cat = domain.SyncCatalogFootprint(cat, desk)
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/area/desk": desk}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("inherited preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/area/desk", "person:a", "person:b", "related") {
		t.Fatalf("inherited relation edge missing: %+v", resp.Edges)
	}
	root := gpFindNode(t, resp.Nodes, "person:a")
	if root.TotalDegree == 0 {
		t.Fatalf("inherited relation degree missing: %+v", resp.Nodes)
	}
}

func TestGraphPreview_QCProjectedScalarNotFootprint(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via", "/intake", "/intake/child"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	scalarMut := func(obsID, spacePath string) domain.WriteMutation {
		return gpQCMutation(obsID, "src-"+obsID, spacePath, gpQCNodeMentions("person:a"),
			[]domain.Claim{{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}}})
	}
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host scalar", scalarMut("obs:host", "/host"))
	cat = gpQCLink(t, cat, "link-host", "/via", "/host", "person:a", []string{"has_scalar"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-host"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	via := domain.ApplySymlinkProjection(gpQCNewState(t, "/via"), "link-host", facts)
	cat = domain.SyncCatalogFootprint(cat, via)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("projected scalar string became footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	if len(cat.EntityFootprints["person:a"]) == 0 {
		t.Fatalf("projected entity footprint missing")
	}
	ancestor := gpQCApply(t, cat, layers, gpQCNewState(t, "/intake"), "intake scalar",
		scalarMut("obs:intake", "/intake"))
	baseline, err := domain.BuildChildBaselineSnapshot(layers, ancestor)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot: %v", err)
	}
	child := gpQCNewState(t, "/intake/child")
	child.InheritedBaseline = baseline
	cat = domain.SyncCatalogFootprint(cat, child)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("inherited scalar string became footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	if len(cat.EntityFootprints["person:a"]) == 0 {
		t.Fatalf("inherited entity footprint missing")
	}
}

func TestGraphPreview_QCUnlinkResyncsViaFootprint(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/via", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	via := gpQCApply(t, cat, layers, gpQCNewState(t, "/via"), "native via",
		gpQCMutation("obs:via", "src-via", "/via", gpQCNodeMentions("person:keeper"), nil))
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host relation",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	cat = gpQCLink(t, cat, "link-host", "/via", "/host", "person:a", []string{"related"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-host"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	via = domain.ApplySymlinkProjection(via, "link-host", facts)
	cat = domain.SyncCatalogFootprint(cat, via)
	bob := userPrincipal("user:bob")
	if _, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/via": via}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"}); err != nil {
		t.Fatalf("preview before unlink: %v", err)
	}
	viaOnto := domain.ResolveEffectiveOntology(layers, via.Ontology, nil, "")
	nextCat, nextVia, _, err := domain.UnlinkSymlink(cat, viaOnto, via, admin, "link-host")
	if err != nil {
		t.Fatalf("UnlinkSymlink: %v", err)
	}
	if entries := nextCat.EntityFootprints["person:a"]; len(entries) != 0 {
		t.Fatalf("stale via footprint after unlink: %+v", entries)
	}
	if len(nextCat.EntityFootprints["person:keeper"]) == 0 {
		t.Fatalf("unrelated native footprint lost after unlink")
	}
	_, err = domain.PreviewEntityGraph(nextCat, map[string]domain.SpaceState{"/via": nextVia}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("preview after unlink err = %v, want ErrEntityNotFound", err)
	}
}

func TestGraphPreview_QCInheritedForwardReferenceFootprint(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/team", "/team/child"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/team/child", "user:bob", domain.PermRead)
	layer := gpLayer()
	child := gpQCApply(t, cat, []domain.OntologyLayer{layer}, gpQCNewState(t, "/team/child"),
		"forward references", gpQCMutation("obs:child", "src-child", "/team/child",
			gpQCNodeMentions("place:standalone"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:x", "person:y"}}}))
	if child.Adjacency.DegreeByEntity["person:x"] == 0 {
		t.Fatalf("materialized adjacency missing forward refs: %+v", child.Adjacency)
	}
	cat = domain.SyncCatalogFootprint(cat, child)
	for _, id := range []string{"person:x", "person:y", "place:standalone"} {
		if len(cat.EntityFootprints[id]) == 0 {
			t.Fatalf("native footprint missing %q: %+v", id, cat.EntityFootprints)
		}
	}
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/team/child": child}, bob,
		domain.GraphPreviewReq{EntityID: "person:x"})
	if err != nil {
		t.Fatalf("forward-reference preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/team/child", "person:x", "person:y", "related") {
		t.Fatalf("forward-reference edge missing: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCAnchorOnlyHoistFootprint(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/sales", "/sales/desk"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/sales/desk", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	child := gpQCApply(t, cat, layers, gpQCNewState(t, "/sales/desk"), "child relation",
		gpQCMutation("obs:desk", "src-desk", "/sales/desk", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	ancestor := gpQCNewState(t, "/sales")
	ancestor.Ontology = layer
	nextChild, _, _, err := domain.PlanAndApplyHoist(cat, nil, child, ancestor, admin,
		domain.HoistEntityReq{GlobalAnchorID: "anchor:a", CanonicalEntityID: "person:a", Summary: "hoist"})
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	if got := nextChild.Ledger.Mentions["person:a"].HoistedAnchor; got != "anchor:a" {
		t.Fatalf("child mention HoistedAnchor = %q", got)
	}
	resolution := domain.ResolveCanonicalMentions(nextChild.Ledger, 0)
	if got := resolution.CanonicalByMention["person:a"]; got != "anchor:a" {
		t.Fatalf("CanonicalByMention[person:a] = %q, want anchor:a", got)
	}
	cat = domain.SyncCatalogFootprint(cat, nextChild)
	if len(cat.EntityFootprints["anchor:a"]) == 0 {
		t.Fatalf("canonical anchor footprint missing: %+v", cat.EntityFootprints)
	}
	if _, ok := cat.EntityFootprints["person:a"]; ok {
		t.Fatalf("raw child id stayed in footprints: %+v", cat.EntityFootprints["person:a"])
	}
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/sales/desk": nextChild}, bob,
		domain.GraphPreviewReq{EntityID: "anchor:a"})
	if err != nil {
		t.Fatalf("canonical preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/sales/desk", "anchor:a", "person:b", "related") {
		t.Fatalf("canonical hoist edge missing: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCIntermediateOntologyHoist(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/region", "/region/branch", "/region/branch/desk"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/region/branch/desk", "user:bob", domain.PermRead)
	regionLayer := gpQCPublicLayer()
	related := regionLayer.Terms["related"]
	related.OriginSpace = "/region"
	regionLayer.Terms["related"] = related
	branchLayer := domain.NewOntologyLayer()
	assigned := related
	assigned.Name = "assigned"
	assigned.OriginSpace = "/region/branch"
	branchLayer.Terms["assigned"] = assigned
	layers := []domain.OntologyLayer{regionLayer, branchLayer}
	child := gpQCApply(t, cat, layers, gpQCNewState(t, "/region/branch/desk"), "mixed relations",
		gpQCMutation("obs:desk", "src-desk", "/region/branch/desk",
			gpQCNodeMentions("person:a", "person:c", "person:d"),
			[]domain.Claim{
				{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:c"}},
				{Predicate: "assigned", ArgMentionIDs: []string{"person:a", "person:d"}},
			}))
	ancestor := gpQCNewState(t, "/region")
	ancestor.Ontology = regionLayer
	nextChild, nextAncestor, _, err := domain.PlanAndApplyHoist(cat, nil, child, ancestor, admin,
		domain.HoistEntityReq{GlobalAnchorID: "anchor:a", CanonicalEntityID: "person:a", Summary: "hoist"})
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	cat = domain.SyncCatalogFootprint(cat, nextChild)
	branchState := gpQCNewState(t, "/region/branch")
	branchState.Ontology = branchLayer
	spaces := map[string]domain.SpaceState{
		"/region": nextAncestor, "/region/branch": branchState, "/region/branch/desk": nextChild,
	}
	resp, err := domain.PreviewEntityGraph(cat, spaces, userPrincipal("user:bob"),
		domain.GraphPreviewReq{EntityID: "anchor:a"})
	if err != nil {
		t.Fatalf("intermediate hoist preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/region/branch/desk", "anchor:a", "person:c", "related") {
		t.Fatalf("root predicate edge missing after hoist: %+v", resp.Edges)
	}
	if !gpQCHasEdge(resp.Edges, "/region/branch/desk", "anchor:a", "person:d", "assigned") {
		t.Fatalf("intermediate predicate edge missing after hoist: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCIntermediateOntologyLeafSplit(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{
		"/region", "/region/branch1", "/region/branch2",
		"/region/branch1/a", "/region/branch2/b",
	} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	regionLayer := gpQCPublicLayer()
	related := regionLayer.Terms["related"]
	related.OriginSpace = "/region"
	regionLayer.Terms["related"] = related
	branch1Layer := domain.NewOntologyLayer()
	assigned := related
	assigned.Name = "assigned"
	assigned.OriginSpace = "/region/branch1"
	branch1Layer.Terms["assigned"] = assigned
	shared := gpQCNewState(t, "/region")
	shared.Ontology = regionLayer
	branch1State := gpQCNewState(t, "/region/branch1")
	branch1State.Ontology = branch1Layer
	branch2State := gpQCNewState(t, "/region/branch2")
	source := gpQCNewState(t, "/general")
	srcOnto := domain.ResolveEffectiveOntology([]domain.OntologyLayer{regionLayer, branch1Layer}, source.Ontology, nil, "")
	ledger := source.Ledger
	var err error
	for _, obs := range []domain.Observation{
		{ID: "obs:a", SpacePath: "/general", SourceID: "src-a", SourceKind: domain.SourceDirectRecord, Excerpt: "a", Author: admin},
		{ID: "obs:b", SpacePath: "/general", SourceID: "src-b", SourceKind: domain.SourceDirectRecord, Excerpt: "b", Author: admin},
	} {
		ledger, err = domain.AppendObservation(ledger, obs)
		if err != nil {
			t.Fatalf("AppendObservation(%q): %v", obs.ID, err)
		}
	}
	for _, mention := range []domain.ScopedMention{
		{ID: "person:a", ObsID: "obs:a", EntityKind: "entity", SurfaceText: "a"},
		{ID: "person:c", ObsID: "obs:a", EntityKind: "entity", SurfaceText: "c"},
		{ID: "person:d", ObsID: "obs:a", EntityKind: "entity", SurfaceText: "d"},
		{ID: "person:z", ObsID: "obs:b", EntityKind: "entity", SurfaceText: "z"},
	} {
		ledger, err = domain.RegisterMention(ledger, srcOnto, mention)
		if err != nil {
			t.Fatalf("RegisterMention(%q): %v", mention.ID, err)
		}
	}
	for _, claim := range []domain.Claim{
		{ID: "claim:ac", ObsID: "obs:a", Predicate: "related", ArgMentionIDs: []string{"person:a", "person:c"}, Polarity: domain.PolarityPositive, Author: admin},
		{ID: "claim:ad", ObsID: "obs:a", Predicate: "assigned", ArgMentionIDs: []string{"person:a", "person:d"}, Polarity: domain.PolarityPositive, Author: admin},
		{ID: "claim:zc", ObsID: "obs:b", Predicate: "related", ArgMentionIDs: []string{"person:z", "person:c"}, Polarity: domain.PolarityPositive, Author: admin},
	} {
		ledger, err = domain.AppendClaim(ledger, srcOnto, claim)
		if err != nil {
			t.Fatalf("AppendClaim(%q): %v", claim.ID, err)
		}
	}
	source.Ledger = ledger
	targets := map[string]domain.SpaceState{
		"/region/branch1/a": gpQCNewState(t, "/region/branch1/a"),
		"/region/branch2/b": gpQCNewState(t, "/region/branch2/b"),
	}
	res, err := domain.SplitLeafSpace(cat, []domain.OntologyLayer{regionLayer, branch1Layer},
		source, targets, shared, admin, domain.LeafSplitPlan{
			TargetSpacePaths: []string{"/region/branch1/a", "/region/branch2/b"},
			RouteBySourceID: map[string]string{
				"src-a": "/region/branch1/a",
				"src-b": "/region/branch2/b",
			},
		})
	if err != nil {
		t.Fatalf("SplitLeafSpace: %v", err)
	}
	target1 := res.TargetStates["/region/branch1/a"]
	cat = domain.SyncCatalogFootprint(cat, target1)
	spaces := map[string]domain.SpaceState{
		"/region": res.SharedAncestor, "/region/branch1": branch1State,
		"/region/branch2": branch2State,
	}
	for path, state := range res.TargetStates {
		spaces[path] = state
	}
	resp, err := domain.PreviewEntityGraph(cat, spaces, admin,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("intermediate split preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/region/branch1/a", "person:a", "person:c", "related") {
		t.Fatalf("root predicate edge missing after split: %+v", resp.Edges)
	}
	if !gpQCHasEdge(resp.Edges, "/region/branch1/a", "person:a", "person:d", "assigned") {
		t.Fatalf("intermediate predicate edge missing after split: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCNeighborVisibleSpacesIncludeZeroDegree(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/desk", "/registry"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	bob := userPrincipal("user:bob")
	for _, path := range []string{"/desk", "/registry"} {
		cat = gpGrant(t, cat, admin, path, bob.IdentityID, domain.PermRead)
	}
	layer := gpLayer()
	layers := []domain.OntologyLayer{layer}
	desk := gpQCApply(t, cat, layers, gpQCNewState(t, "/desk"), "desk relation",
		gpQCMutation("obs:desk", "src-desk", "/desk", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	registry := gpQCApply(t, cat, layers, gpQCNewState(t, "/registry"), "registry mention",
		gpQCMutation("obs:reg", "src-reg", "/registry", gpQCNodeMentions("person:b"), nil))
	cat = domain.SyncCatalogFootprint(cat, desk)
	cat = domain.SyncCatalogFootprint(cat, registry)
	spaces := map[string]domain.SpaceState{"/desk": desk, "/registry": registry}
	resp, err := domain.PreviewEntityGraph(cat, spaces, bob, domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("neighbor visible spaces preview: %v", err)
	}
	neighbor := gpFindNode(t, resp.Nodes, "person:b")
	if len(neighbor.VisibleSpaces) != 2 {
		t.Fatalf("neighbor visible spaces = %+v, want /desk and /registry", neighbor.VisibleSpaces)
	}
	var hasDesk, hasRegistry bool
	for _, entry := range cat.EntityFootprints["person:b"] {
		hasDesk = hasDesk || gpQCHasSpace(entry, "/desk")
		hasRegistry = hasRegistry || gpQCHasSpace(entry, "/registry")
	}
	if !hasDesk || !hasRegistry {
		t.Fatalf("fixture footprints incomplete: %+v", cat.EntityFootprints["person:b"])
	}
}

func TestGraphPreview_QCUnrelatedDirectoriesDoNotDominate(t *testing.T) {
	cat, spaces, bob := gpBuildSuperNodeFixture(t)
	admin := gpAuthor()
	cat = gpGrant(t, cat, admin, "/", bob.IdentityID, domain.PermRead)
	for i := 0; i < 12000; i++ {
		path := fmt.Sprintf("/office/%05d", i)
		cat.Spaces[path] = domain.SpaceNode{Path: path}
	}
	req := domain.GraphPreviewReq{EntityID: "client:vip_1"}
	if _, err := domain.PreviewEntityGraph(cat, spaces, bob, req); err != nil {
		t.Fatalf("warmup preview: %v", err)
	}
	const iterations = 20
	start := time.Now()
	for i := 0; i < iterations; i++ {
		resp, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
		if err != nil {
			t.Fatalf("preview %d: %v", i, err)
		}
		if len(resp.Nodes) == 0 {
			t.Fatalf("preview %d returned no nodes", i)
		}
	}
	avg := time.Since(start) / iterations
	if avg >= 5*time.Millisecond {
		t.Fatalf("average preview latency with unrelated spaces = %v, want <5ms", avg)
	}
}

func TestGraphPreview_QCLazyRebuildCoversInheritedAndProjectedFacts(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via", "/area", "/area/desk"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/via", "user:bob", domain.PermRead)
	cat = gpGrant(t, cat, admin, "/area/desk", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}

	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host fact",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b", "person:x", "person:y"),
			[]domain.Claim{
				{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}},
				{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}},
			}))
	cat = gpQCLink(t, cat, "link-host", "/via", "/host", "person:a", []string{"related", "has_scalar"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-host"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	viaNative := gpQCApply(t, cat, layers, gpQCNewState(t, "/via"), "via native",
		gpQCMutation("obs:via", "src-via", "/via", gpQCNodeMentions("person:x", "person:y"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:x", "person:y"}}}))
	// Simulate a stale non-empty materialized index alongside the projection.
	viaNative.SymlinkProjections = map[string][]domain.BaselineFact{"link-host": facts}
	cat = domain.SyncCatalogFootprint(cat, viaNative)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("projected scalar became footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/via": viaNative}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("projected stale preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/via", "person:a", "person:b", "related") {
		t.Fatalf("projected relation missing on stale adjacency: %+v", resp.Edges)
	}
	if got := gpFindNode(t, resp.Nodes, "person:a").TotalDegree; got == 0 {
		t.Fatalf("projected root degree zero")
	}
	resp, err = domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/via": viaNative}, bob,
		domain.GraphPreviewReq{EntityID: "person:x"})
	if err != nil {
		t.Fatalf("projected native preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/via", "person:x", "person:y", "related") {
		t.Fatalf("native relation lost on lazy rebuild: %+v", resp.Edges)
	}

	ancestor := gpQCApply(t, cat, layers, gpQCNewState(t, "/area"), "ancestor fact",
		gpQCMutation("obs:area", "src-area", "/area", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{
				{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}},
				{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}},
			}))
	baseline, err := domain.BuildChildBaselineSnapshot(layers, ancestor)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot: %v", err)
	}
	desk := gpQCApply(t, cat, layers, gpQCNewState(t, "/area/desk"), "desk native",
		gpQCMutation("obs:desk", "src-desk", "/area/desk", gpQCNodeMentions("person:x", "person:y"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:x", "person:y"}}}))
	// Stale non-empty adjacency from desk native must not hide inherited facts.
	desk.InheritedBaseline = baseline
	cat = domain.SyncCatalogFootprint(cat, desk)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("inherited scalar became footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	resp, err = domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/area/desk": desk}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("inherited stale preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/area/desk", "person:a", "person:b", "related") {
		t.Fatalf("inherited relation missing on stale adjacency: %+v", resp.Edges)
	}
	if got := gpFindNode(t, resp.Nodes, "person:a").TotalDegree; got == 0 {
		t.Fatalf("inherited root degree zero")
	}
	resp, err = domain.PreviewEntityGraph(cat, map[string]domain.SpaceState{"/area/desk": desk}, bob,
		domain.GraphPreviewReq{EntityID: "person:x"})
	if err != nil {
		t.Fatalf("inherited native preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/area/desk", "person:x", "person:y", "related") {
		t.Fatalf("native relation lost after inherited rebuild: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCScalarPredicateDefinedInAncestorOntology(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/root", "/host", "/via", "/intake", "/intake/child"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	rootLayer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{rootLayer}
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host scalar",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a"),
			[]domain.Claim{{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}}}))
	if len(host.Ontology.Terms) != 0 {
		t.Fatalf("fixture expected predicate term in ancestor layer, got %+v", host.Ontology.Terms)
	}
	cat = gpQCLink(t, cat, "link-root", "/via", "/host", "person:a", []string{"has_scalar"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-root"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	via := domain.ApplySymlinkProjection(gpQCNewState(t, "/via"), "link-root", facts)
	cat = domain.SyncCatalogFootprint(cat, via)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("ancestor-defined scalar leaked into SYMLINK_RO footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	if len(cat.EntityFootprints["person:a"]) == 0 {
		t.Fatalf("projected entity footprint missing")
	}
	ancestor := gpQCApply(t, cat, layers, gpQCNewState(t, "/intake"), "intake scalar",
		gpQCMutation("obs:intake", "src-intake", "/intake", gpQCNodeMentions("person:a"),
			[]domain.Claim{{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}}}))
	baseline, err := domain.BuildChildBaselineSnapshot(layers, ancestor)
	if err != nil {
		t.Fatalf("BuildChildBaselineSnapshot: %v", err)
	}
	child := gpQCNewState(t, "/intake/child")
	child.InheritedBaseline = baseline
	cat = domain.SyncCatalogFootprint(cat, child)
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("ancestor-defined scalar leaked into HOISTED_BASELINE footprint: %+v", cat.EntityFootprints["ticket:318"])
	}
	if len(cat.EntityFootprints["person:a"]) == 0 {
		t.Fatalf("inherited entity footprint missing")
	}
}

func TestGraphPreview_QCHubPreviewsStayFastAfterAnchorOnlyHoist(t *testing.T) {
	cat, spaces, bob := gpBuildSuperNodeFixture(t)
	admin := gpAuthor()
	child := spaces["/sales/pudong"]
	ancestor := gpQCNewState(t, "/sales")
	ancestor.Ontology = gpLayer()
	nextChild, _, _, err := domain.PlanAndApplyHoist(cat, nil, child, ancestor, admin,
		domain.HoistEntityReq{
			GlobalAnchorID: "anchor:vip_1", CanonicalEntityID: "client:vip_1",
			Summary: "hoist vip identity",
		})
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	cat = domain.SyncCatalogFootprint(cat, nextChild)
	spaces = map[string]domain.SpaceState{"/sales/pudong": nextChild}
	req := domain.GraphPreviewReq{
		EntityID:                 "anchor:vip_1",
		MaxHops:                  2,
		SuperNodeDegreeThreshold: domain.DefaultSuperNodeDegreeThreshold,
	}
	if _, err := domain.PreviewEntityGraph(cat, spaces, bob, req); err != nil {
		t.Fatalf("warmup preview after hoist: %v", err)
	}
	const iterations = 20
	start := time.Now()
	for i := 0; i < iterations; i++ {
		resp, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
		if err != nil {
			t.Fatalf("preview after hoist %d: %v", i, err)
		}
		if gpFindNode(t, resp.Nodes, "city:shanghai").FoldedSuperNode != true {
			t.Fatalf("hub did not fold after hoist: %+v", resp.Nodes)
		}
	}
	avg := time.Since(start) / iterations
	if avg >= 5*time.Millisecond {
		t.Fatalf("average post-hoist preview latency = %v, want <5ms", avg)
	}
}

func TestGraphPreview_QCMaterializedInheritedHubStaysFastAfterHoist(t *testing.T) {
	cat, spaces, bob := gpBuildSuperNodeFixture(t)
	admin := gpAuthor()
	child := spaces["/sales/pudong"]
	ledger := gpLedger("/sales")
	gpAddMention(ledger, "city:shanghai")
	for i := 0; i < 10000; i++ {
		property := fmt.Sprintf("property:%05d", i)
		gpAddClaim(ledger, fmt.Sprintf("claim:city-prop-%05d", i), "related", "city:shanghai", property)
	}
	ancestor := gpState(t, "/sales", gpQCPublicLayer(), ledger)
	ancestor.NextSeq = 2
	nextChild, _, _, err := domain.PlanAndApplyHoist(cat, nil, child, ancestor, admin,
		domain.HoistEntityReq{
			GlobalAnchorID: "anchor:vip_1", CanonicalEntityID: "client:vip_1",
			Summary: "hoist vip identity with inherited hub",
		})
	if err != nil {
		t.Fatalf("PlanAndApplyHoist: %v", err)
	}
	if len(nextChild.InheritedBaseline) < 10000 {
		t.Fatalf("inherited baseline count = %d, want >=10000", len(nextChild.InheritedBaseline))
	}
	if nextChild.Adjacency.DegreeByEntity["city:shanghai"] < 10000 {
		t.Fatalf("materialized hub degree = %d, want >=10000", nextChild.Adjacency.DegreeByEntity["city:shanghai"])
	}
	cat = domain.SyncCatalogFootprint(cat, nextChild)
	spaces = map[string]domain.SpaceState{"/sales/pudong": nextChild}
	req := domain.GraphPreviewReq{
		EntityID:                 "anchor:vip_1",
		MaxHops:                  2,
		SuperNodeDegreeThreshold: domain.DefaultSuperNodeDegreeThreshold,
	}
	if _, err := domain.PreviewEntityGraph(cat, spaces, bob, req); err != nil {
		t.Fatalf("warmup materialized baseline preview: %v", err)
	}
	const iterations = 20
	start := time.Now()
	for i := 0; i < iterations; i++ {
		resp, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
		if err != nil {
			t.Fatalf("materialized baseline preview %d: %v", i, err)
		}
		if !gpFindNode(t, resp.Nodes, "city:shanghai").FoldedSuperNode {
			t.Fatalf("materialized inherited hub did not fold: %+v", resp.Nodes)
		}
	}
	avg := time.Since(start) / iterations
	if avg >= 5*time.Millisecond {
		t.Fatalf("average materialized inherited hub preview latency = %v, want <5ms", avg)
	}
}

func TestGraphPreview_QCDurableSymlinkSnapshotRetainsFootprint(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/via", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host facts",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{
				{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}},
				{Predicate: "has_scalar", ArgMentionIDs: []string{"person:a", "ticket:318"}},
			}))
	cat = gpQCLink(t, cat, "link-durable", "/via", "/host", "person:a", []string{"related", "has_scalar"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-durable"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	via := domain.ApplySymlinkProjection(gpQCNewState(t, "/via"), "link-durable", facts)
	viaEntity := domain.TermDef{
		Name: "via_entity", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
		OriginSpace: "/via", Version: 1,
	}
	viaPredicate := domain.TermDef{
		Name: "via_local", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "left", EntityKind: "via_entity"},
			{Name: "right", EntityKind: "via_entity"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/via", Version: 1,
	}
	viaMut := gpQCMutation("obs:via", "src-via", "/via", gpQCNodeMentions("via:a", "via:b"),
		[]domain.Claim{{Predicate: "via_local", ArgMentionIDs: []string{"via:a", "via:b"}}})
	viaMut.Terms = []domain.TermDef{viaEntity, viaPredicate}
	for i := range viaMut.Mentions {
		viaMut.Mentions[i].EntityKind = "via_entity"
	}
	via = gpQCApply(t, cat, nil, via, "materialize via index", viaMut)

	reloadedHost := gpJSONRoundTripSpace(t, host)
	reloadedVia := gpJSONRoundTripSpace(t, via)
	cat = domain.SyncCatalogFootprint(cat, reloadedVia)
	foundFootprint := false
	for _, entry := range cat.EntityFootprints["person:a"] {
		if entry.SpacePath == "/via" && entry.LinkKind == domain.FootprintSymlinkRO {
			foundFootprint = true
		}
	}
	if !foundFootprint {
		t.Fatalf("durable symlink footprint missing after JSON reload: %+v", cat.EntityFootprints["person:a"])
	}
	if _, ok := cat.EntityFootprints["ticket:318"]; ok {
		t.Fatalf("durable scalar role leaked into footprints: %+v", cat.EntityFootprints["ticket:318"])
	}
	bob := userPrincipal("user:bob")
	resp, err := domain.PreviewEntityGraph(cat,
		map[string]domain.SpaceState{"/via": reloadedVia, "/host": reloadedHost}, bob,
		domain.GraphPreviewReq{EntityID: "person:a"})
	if err != nil {
		t.Fatalf("durable symlink preview: %v", err)
	}
	if !gpQCHasEdge(resp.Edges, "/via", "person:a", "person:b", "related") {
		t.Fatalf("durable symlink edge missing: %+v", resp.Edges)
	}
}

func TestGraphPreview_QCLegacySymlinkSnapshotSurvivesLocalWrite(t *testing.T) {
	admin := gpAuthor()
	cat := mustBootstrap(t, admin.IdentityID)
	for _, path := range []string{"/host", "/via"} {
		cat = mustCreateSpace(t, cat, admin, path, nil, false)
	}
	cat = gpGrant(t, cat, admin, "/via", "user:bob", domain.PermRead)
	layer := gpQCPublicLayer()
	layers := []domain.OntologyLayer{layer}
	host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "host facts",
		gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
	cat = gpQCLink(t, cat, "link-legacy", "/via", "/host", "person:a", []string{"related"})
	hostOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
	facts, err := domain.BuildSymlinkProjection(hostOnto, host, cat.Symlinks["link-legacy"])
	if err != nil {
		t.Fatalf("BuildSymlinkProjection: %v", err)
	}
	viaEntity := domain.TermDef{
		Name: "via_entity", Kind: domain.TermEntityKind, Lifecycle: domain.LifecycleActive,
		OriginSpace: "/via", Version: 1,
	}
	viaPredicate := domain.TermDef{
		Name: "via_local", Kind: domain.TermPredicate,
		Roles: []domain.RoleDef{
			{Name: "left", EntityKind: "via_entity"},
			{Name: "right", EntityKind: "via_entity"},
		},
		Lifecycle: domain.LifecycleActive, OriginSpace: "/via", Version: 1,
	}
	initMut := gpQCMutation("obs:via-init", "src-via", "/via", gpQCNodeMentions("person:a"), nil)
	initMut.Terms = []domain.TermDef{viaEntity, viaPredicate}
	initMut.Mentions[0].EntityKind = "via_entity"
	via := gpQCApply(t, cat, nil, gpQCNewState(t, "/via"), "register local identity", initMut)
	via = domain.ApplySymlinkProjection(via, "link-legacy", facts)
	cat = domain.SyncCatalogFootprint(cat, via)

	legacyVia := gpStripBaselineRoleMetadata(t, via)
	legacyVia = gpJSONRoundTripSpace(t, legacyVia)
	reloadedHost := gpJSONRoundTripSpace(t, host)
	bob := userPrincipal("user:bob")
	spaces := map[string]domain.SpaceState{"/via": legacyVia, "/host": reloadedHost}
	req := domain.GraphPreviewReq{EntityID: "person:a"}
	before, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
	if err != nil {
		t.Fatalf("legacy preview before write: %v", err)
	}
	if !gpQCHasEdge(before.Edges, "/via", "person:a", "person:b", "related") {
		t.Fatalf("legacy projected edge missing before write: %+v", before.Edges)
	}

	writeMut := gpQCMutation("obs:via-write", "src-via", "/via", gpQCNodeMentions("person:c"),
		[]domain.Claim{{Predicate: "via_local", ArgMentionIDs: []string{"person:a", "person:c"}}})
	writeMut.Mentions[0].EntityKind = "via_entity"
	nextVia := gpQCApply(t, cat, nil, legacyVia, "local relation", writeMut)
	nextVia = gpJSONRoundTripSpace(t, nextVia)
	cat = domain.SyncCatalogFootprint(cat, nextVia)
	spaces["/via"] = nextVia
	after, err := domain.PreviewEntityGraph(cat, spaces, bob, req)
	if err != nil {
		t.Fatalf("legacy preview after write: %v", err)
	}
	if !gpQCHasEdge(after.Edges, "/via", "person:a", "person:c", "via_local") {
		t.Fatalf("local edge missing after legacy write: %+v", after.Edges)
	}
	if !gpQCHasEdge(after.Edges, "/via", "person:a", "person:b", "related") {
		t.Fatalf("legacy projected edge dropped after local write: %+v", after.Edges)
	}
}

func gpStripBaselineRoleMetadata(t *testing.T, state domain.SpaceState) domain.SpaceState {
	t.Helper()
	cleared := state.Clone()
	for linkID, facts := range cleared.SymlinkProjections {
		stripped := make([]domain.BaselineFact, len(facts))
		for i, fact := range facts {
			fact.EntityRoleIndexes = nil
			fact.EntityRoleKinds = nil
			stripped[i] = fact
		}
		cleared.SymlinkProjections[linkID] = stripped
	}
	return cleared
}

func gpJSONRoundTripSpace(t *testing.T, state domain.SpaceState) domain.SpaceState {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal SpaceState: %v", err)
	}
	var out domain.SpaceState
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal SpaceState: %v", err)
	}
	return out
}

func gpHasBaselinePredicate(facts []domain.BaselineFact, predicate string) bool {
	for _, fact := range facts {
		if fact.Predicate == predicate {
			return true
		}
	}
	return false
}

func TestGraphPreview_QCExcludedOntologyTermsStayOutOfGlobalExports(t *testing.T) {
	t.Run("case_draft_term", func(t *testing.T) {
		admin := gpAuthor()
		cat := mustBootstrap(t, admin.IdentityID)
		for _, path := range []string{"/host", "/via"} {
			cat = mustCreateSpace(t, cat, admin, path, nil, false)
		}
		layer := gpQCPublicLayer()
		layers := []domain.OntologyLayer{layer}
		caseTerm := domain.TermDef{
			Name: "case_draft", Kind: domain.TermPredicate,
			Roles: []domain.RoleDef{
				{Name: "left", EntityKind: "entity"},
				{Name: "right", EntityKind: "entity"},
			},
			Lifecycle: domain.LifecycleDraftLocal, BoundCaseID: "case-A",
			OriginSpace: "/host", PublicBaseline: true, Version: 1,
		}
		mut := gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
			[]domain.Claim{{Predicate: "case_draft", ArgMentionIDs: []string{"person:a", "person:b"}}})
		mut.CaseID = "case-A"
		mut.Terms = []domain.TermDef{caseTerm}
		host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "case draft", mut)
		rev := host.Revisions[len(host.Revisions)-1]
		if rev.EffectiveOntology == nil {
			t.Fatal("case mutation revision lacks effective ontology")
		}
		if _, ok := rev.EffectiveOntology.Terms["case_draft"]; !ok {
			t.Fatalf("fixture revision lacks case_draft: %+v", rev.EffectiveOntology.Terms)
		}
		baseline, err := domain.BuildChildBaselineSnapshot(layers, host)
		if err != nil {
			t.Fatalf("BuildChildBaselineSnapshot: %v", err)
		}
		if gpHasBaselinePredicate(baseline, "case_draft") {
			t.Fatalf("case draft fact exported in child baseline: %+v", baseline)
		}
		cat = gpQCLink(t, cat, "link-case", "/via", "/host", "person:a", nil)
		callerOnto := domain.ResolveEffectiveOntology(layers, host.Ontology, nil, "")
		before := len(callerOnto.Terms)
		facts, err := domain.BuildSymlinkProjection(callerOnto, host, cat.Symlinks["link-case"])
		if err != nil {
			t.Fatalf("BuildSymlinkProjection: %v", err)
		}
		if gpHasBaselinePredicate(facts, "case_draft") {
			t.Fatalf("case draft fact exported in symlink projection: %+v", facts)
		}
		if _, ok := callerOnto.Terms["case_draft"]; ok || len(callerOnto.Terms) != before {
			t.Fatalf("caller ontology mutated: %+v", callerOnto.Terms)
		}
	})

	t.Run("deprecated_ancestor_predicate", func(t *testing.T) {
		admin := gpAuthor()
		cat := mustBootstrap(t, admin.IdentityID)
		for _, path := range []string{"/host", "/via"} {
			cat = mustCreateSpace(t, cat, admin, path, nil, false)
		}
		layer := gpQCPublicLayer()
		layers := []domain.OntologyLayer{layer}
		host := gpQCApply(t, cat, layers, gpQCNewState(t, "/host"), "public relation",
			gpQCMutation("obs:host", "src-host", "/host", gpQCNodeMentions("person:a", "person:b"),
				[]domain.Claim{{Predicate: "related", ArgMentionIDs: []string{"person:a", "person:b"}}}))
		deprecated := domain.NewOntologyLayer()
		deprecatedTerm := layer.Terms["related"]
		deprecatedTerm.Lifecycle = domain.LifecycleDeprecated
		deprecated.Terms["related"] = deprecatedTerm
		deprecatedLayers := []domain.OntologyLayer{deprecated}
		baseline, err := domain.BuildChildBaselineSnapshot(deprecatedLayers, host)
		if err != nil {
			t.Fatalf("BuildChildBaselineSnapshot: %v", err)
		}
		if gpHasBaselinePredicate(baseline, "related") {
			t.Fatalf("deprecated predicate exported in child baseline: %+v", baseline)
		}
		activeBaseline, err := domain.BuildChildBaselineSnapshot(layers, host)
		if err != nil {
			t.Fatalf("BuildChildBaselineSnapshot(active): %v", err)
		}
		if !gpHasBaselinePredicate(activeBaseline, "related") {
			t.Fatalf("active predicate missing from baseline fixture: %+v", activeBaseline)
		}
		inheritedAncestor := host
		inheritedAncestor.InheritedBaseline = activeBaseline
		inheritedBaseline, err := domain.BuildChildBaselineSnapshot(deprecatedLayers, inheritedAncestor)
		if err != nil {
			t.Fatalf("BuildChildBaselineSnapshot(inherited): %v", err)
		}
		if gpHasBaselinePredicate(inheritedBaseline, "related") {
			t.Fatalf("deprecated inherited predicate exported in child baseline: %+v", inheritedBaseline)
		}
		cat = gpQCLink(t, cat, "link-deprecated", "/via", "/host", "person:a", nil)
		callerOnto := domain.ResolveEffectiveOntology(deprecatedLayers, host.Ontology, nil, "")
		before := len(callerOnto.Terms)
		facts, err := domain.BuildSymlinkProjection(callerOnto, host, cat.Symlinks["link-deprecated"])
		if err != nil {
			t.Fatalf("BuildSymlinkProjection: %v", err)
		}
		if gpHasBaselinePredicate(facts, "related") {
			t.Fatalf("deprecated predicate exported in symlink projection: %+v", facts)
		}
		if _, ok := callerOnto.Terms["related"]; ok || len(callerOnto.Terms) != before {
			t.Fatalf("caller ontology mutated: %+v", callerOnto.Terms)
		}
	})
}
