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

