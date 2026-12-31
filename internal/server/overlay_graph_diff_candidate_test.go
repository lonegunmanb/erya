package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/dapr/go-sdk/actor"

	catalogactor "github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	candidateMention104      = "mention:ambig-1"
	candidateTarget104       = "org:xinghai"
	candidateObs104          = "obs:ambig-1"
	candidateLink104         = "link:ambig-1"
	candidateSurface104      = "星海"
	candidateKind104         = "person" // The Stage 8 fixture has this entity kind in its root ontology.
	candidateSiblingClaim104 = "claim:sibling"
)

// Local wire types pin the REST field names without requiring new Go fields in production.
type candidateGraphNode104 struct {
	overlayGraphNodeWire
	Unregistered bool   `json:"is_unregistered_mention"`
	SurfaceText  string `json:"surface_text"`
	EntityKind   string `json:"entity_kind"`
}

type candidateGraph104 struct {
	Nodes                []candidateGraphNode104 `json:"nodes"`
	Edges                []overlayGraphEdgeWire  `json:"edges"`
	Truncated            bool                    `json:"truncated"`
	TotalChangedEntities int                     `json:"total_changed_entities"`
}

type candidateSpaceEnvelopeWire104 struct {
	Domain struct {
		State domain.SpaceState `json:"state"`
	} `json:"domain"`
	Outbox []json.RawMessage `json:"outbox"`
}

type candidateSpaceEnvelopeWrite104 struct {
	state  domain.SpaceState
	outbox int
}

// candidateSpaceEnvelopeCapture104 reads back the committed KeyActorEnvelope
// immediately after Save, before the actor's outbox-ack turn decodes and
// re-saves the domain with derived adjacency cleared.
type candidateSpaceEnvelopeCapture104 struct {
	actor.StateManagerContext
	mu     sync.Mutex
	writes []candidateSpaceEnvelopeWrite104
}

func (c *candidateSpaceEnvelopeCapture104) Save(ctx context.Context) error {
	if err := c.StateManagerContext.Save(ctx); err != nil {
		return err
	}
	var wire candidateSpaceEnvelopeWire104
	if err := c.Get(ctx, actorrt.KeyActorEnvelope, &wire); err != nil {
		return err
	}
	c.mu.Lock()
	c.writes = append(c.writes, candidateSpaceEnvelopeWrite104{state: wire.Domain.State, outbox: len(wire.Outbox)})
	c.mu.Unlock()
	return nil
}

func (c *candidateSpaceEnvelopeCapture104) reset() {
	c.mu.Lock()
	c.writes = nil
	c.mu.Unlock()
}

// mutationWrite104 selects the successful mutation save for wantRev and the
// expected sibling-claim state. A mutation turn stages the whole outbox before
// any ack turn can remove an item, so the mutation write has the largest outbox
// among the writes still carrying the candidate ledger records.
func (c *candidateSpaceEnvelopeCapture104) mutationWrite104(wantRev uint64, requireSiblingClaim bool) (candidateSpaceEnvelopeWrite104, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var (
		selected candidateSpaceEnvelopeWrite104
		found    bool
	)
	for _, write := range c.writes {
		if write.outbox == 0 || write.state.NextRevID != wantRev {
			continue
		}
		if write.state.Ledger.Mentions[candidateMention104].ID == "" || write.state.Ledger.MentionLinks[candidateLink104].ID == "" {
			continue
		}
		hasSiblingClaim := write.state.Ledger.Claims[candidateSiblingClaim104].ID != ""
		if hasSiblingClaim != requireSiblingClaim {
			continue
		}
		if !found || write.outbox > selected.outbox {
			selected = write
			found = true
		}
	}
	return selected, found
}

func (g candidateGraph104) node(id string) candidateGraphNode104 {
	for _, node := range g.Nodes {
		if node.EntityID == id {
			return node
		}
	}
	return candidateGraphNode104{}
}

func candidateItems104(mentionID, obsID, sourceSpace, surface string) []domain.OverlayItem {
	obs := spaceTestObservation(obsID, sourceSpace, surface, adminPrincipal)
	mention := spaceTestMention(mentionID, obsID, candidateKind104, surface)
	mention.SurfaceOnly = true
	return []domain.OverlayItem{{Kind: domain.ItemObservation, Observation: &obs}, {Kind: domain.ItemMention, Mention: &mention}}
}

func candidateLinkItem104(linkID, obsID, from, to string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemMentionLink, MentionLink: &domain.MentionLink{
		ID: linkID, ObsID: obsID, LeftMentionID: from, RightMentionID: to,
		Kind: domain.MentionPossiblySame, Author: adminPrincipal,
	}}
}

func candidateTombstone104(id string, kind domain.TombstoneTargetKind, targetID string) domain.OverlayItem {
	return domain.OverlayItem{Kind: domain.ItemTombstone, Tombstone: &domain.Tombstone{
		ID: id, TargetKind: kind, TargetID: targetID, Reason: "retract candidate evidence", Author: adminPrincipal,
	}}
}

func readCandidateGraph104(t *testing.T, api *testAPI, path, query string, headers map[string]string) (candidateGraph104, []byte) {
	t.Helper()
	res := overlayViewRequest(t, api, http.MethodGet, path+"/graph-diff?include_working=true"+query, headers, nil)
	res.requireRouteRegistered(t)
	res.requireStatus(t, http.StatusOK)
	graph := stage6Decode[candidateGraph104](t, res.body)
	seen := make(map[string]bool, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if node.EntityID == "" || seen[node.EntityID] {
			t.Fatalf("empty or duplicate node ID in graph: %s", res.body)
		}
		seen[node.EntityID] = true
	}
	return graph, res.body
}

func requireCandidateNode104(t *testing.T, node candidateGraphNode104, id, status, surface string) {
	t.Helper()
	if node.EntityID != id || node.Status != status || !node.Unregistered || node.SurfaceText != surface || node.EntityKind != candidateKind104 {
		t.Fatalf("node = %+v; want %s %s with is_unregistered_mention=true, surface_text=%q and entity_kind=%q", node, id, status, surface, candidateKind104)
	}
}

func candidateGraphEdges104(graph candidateGraph104, from, to string) []overlayGraphEdgeWire {
	var result []overlayGraphEdgeWire
	for _, edge := range graph.Edges {
		if edge.From == from && edge.To == to || edge.From == to && edge.To == from {
			result = append(result, edge)
		}
	}
	return result
}

func requireCandidateEdges104(t *testing.T, graph candidateGraph104, from, to, status string) {
	t.Helper()
	got := candidateGraphEdges104(graph, from, to)
	for _, ends := range [][2]string{{from, to}, {to, from}} {
		want := overlayGraphEdgeWire{From: ends[0], To: ends[1], Predicate: "$possibly_same", Status: status, IsCandidate: true}
		if len(got) != 2 || !slices.Contains(got, want) {
			t.Fatalf("graph edges between %q and %q = %+v, want both directions including %+v", from, to, got, want)
		}
	}
}

func requireCandidateAdjacency104(t *testing.T, adj domain.AdjacencyIndex, from, to string) {
	t.Helper()
	for _, ends := range [][2]string{{from, to}, {to, from}} {
		want := domain.AdjacencyEdge{FromEntity: ends[0], ToEntity: ends[1], Predicate: "$possibly_same", IsCandidate: true}
		if !slices.Contains(adj.NeighborsByEntity[ends[0]], want) {
			t.Fatalf("fixture has no candidate adjacency %+v: %+v", want, adj.NeighborsByEntity[ends[0]])
		}
	}
}

func TestOverlayGraphCandidate_Lifecycle(t *testing.T) {
	t.Parallel()
	api, initialPath, reader := newOverlayPrivacyFixture(t)
	const secondTarget = "org:xinghai-alternate"
	for _, target := range []string{candidateTarget104, secondTarget} {
		overlayRegisterEntity(t, api, overlayViewSpace, target, domain.VisibilityPublic)
	}
	items := append(candidateItems104(candidateMention104, candidateObs104, overlayViewSpace, candidateSurface104),
		candidateLinkItem104(candidateLink104, candidateObs104, candidateMention104, candidateTarget104))
	base := overlayViewBaseState(t, api)
	_, present := base.Ledger.Mentions[candidateMention104]
	if present {
		t.Fatal("fixture candidate already exists in the base ledger")
	}
	root := overlayViewRootOntology104(t, api)
	synthetic := overlayViewSynthesize(t, base, root, overlayViewItemMap(t, items))
	requireCandidateAdjacency104(t, synthetic.Adjacency, candidateMention104, candidateTarget104)
	overlayViewBatch(t, api, initialPath, 0, true, items)
	seedCandidateComments104(t, api, initialPath)
	added, _ := readCandidateGraph104(t, api, initialPath, "", reader)

	t.Run("possibly_same_added_edge_propagates_is_candidate", func(t *testing.T) {
		node := added.node(candidateMention104)
		requireCandidateNode104(t, node, candidateMention104, "ADDED", candidateSurface104)
		requireCandidateEdges104(t, added, candidateMention104, candidateTarget104, "ADDED")
	})
	t.Run("registered_endpoints_still_need_added_candidate_flag", func(t *testing.T) {
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		obs := spaceTestObservation("obs:registered-pair", overlayViewSpace, "Possible match between registered entities", adminPrincipal)
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
			{Kind: domain.ItemObservation, Observation: &obs},
			candidateLinkItem104("link:registered-pair", obs.ID, candidateTarget104, secondTarget),
		})
		graph, _ := readCandidateGraph104(t, api, path, "", reader)
		for _, target := range []string{candidateTarget104, secondTarget} {
			if node := graph.node(target); node.Status != "MODIFIED" || node.Unregistered || node.SurfaceText != "" {
				t.Fatalf("formal endpoint has wrong status or candidate metadata: %+v", node)
			}
		}
		requireCandidateEdges104(t, graph, candidateTarget104, secondTarget, "ADDED")
	})
	t.Run("candidate_node_aggregates_entity_and_mention_prefix_unresolved_comments", func(t *testing.T) {
		node := added.node(candidateMention104)
		if node.CommentCount != 2 {
			t.Fatalf("node comment_count = %d, want 2 unresolved comments across the two prefixes", node.CommentCount)
		}
		if bystander := added.node(candidateTarget104); bystander.CommentCount != 0 {
			t.Fatalf("candidate comments leaked to its target: %+v", bystander)
		}
	})

	// Apply a real checkpoint, then exercise the same candidate across later overlays.
	appliedID := createOverlayForTest(t, api)
	applyCandidate104(t, api, appliedID, items)
	base = overlayViewBaseState(t, api)
	requireAppliedCandidate104(t, base, root)

	t.Run("base_applied_unregistered_mention_stays_context", func(t *testing.T) {
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{overlayWikiItem(candidateTarget104, "Xinghai update", 0, false)})
		graph, body := readCandidateGraph104(t, api, path, "&diff_only=false", reader)
		if edited := graph.node(candidateTarget104); edited.Status != "MODIFIED" || !edited.WikiChanged || edited.Unregistered {
			t.Fatalf("registered wiki change missing or misclassified: %s", body)
		}
		node := graph.node(candidateMention104)
		requireCandidateNode104(t, node, candidateMention104, "BASE_UNCHANGED", candidateSurface104)
		requireCandidateEdges104(t, graph, candidateMention104, candidateTarget104, "BASE_UNCHANGED")
	})
	t.Run("new_link_to_base_unregistered_mention_is_modified", func(t *testing.T) {
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		overlayViewBatch(t, api, path, 0, true, []domain.OverlayItem{
			candidateLinkItem104("link:second-candidate", candidateObs104, candidateMention104, secondTarget),
		})
		graph, _ := readCandidateGraph104(t, api, path, "", reader)
		node := graph.node(candidateMention104)
		requireCandidateNode104(t, node, candidateMention104, "MODIFIED", candidateSurface104)
		requireCandidateEdges104(t, graph, candidateMention104, secondTarget, "ADDED")
	})
	t.Run("possibly_same_removed_edge_propagates_is_candidate", func(t *testing.T) {
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		items := []domain.OverlayItem{candidateTombstone104("tomb:candidate-link", domain.TargetMentionLink, candidateLink104)}
		retracted := overlayViewSynthesize(t, base, root, overlayViewItemMap(t, items))
		if domain.NewLedgerActivityIndex(retracted.Ledger, 0).IsMentionLinkActive(candidateLink104) {
			t.Fatal("link tombstone did not deactivate the candidate edge")
		}
		overlayViewBatch(t, api, path, 0, true, items)
		graph, _ := readCandidateGraph104(t, api, path, "", reader)
		requireCandidateEdges104(t, graph, candidateMention104, candidateTarget104, "REMOVED")
		requireCandidateNode104(t, graph.node(candidateMention104), candidateMention104, "MODIFIED", candidateSurface104)
	})
	t.Run("retracted_observation_never_projects_an_active_added_candidate", func(t *testing.T) {
		path := overlayAPIPath + "/" + createOverlayForTest(t, api)
		const deadMention, deadObs = "mention:retracted", "obs:retracted"
		items := append(candidateItems104(deadMention, deadObs, overlayViewSpace, "已撤回"),
			candidateTombstone104("tomb:new-candidate-observation", domain.TargetObservation, deadObs),
			candidateTombstone104("tomb:base-candidate-observation", domain.TargetObservation, candidateObs104))
		synthetic := overlayViewSynthesize(t, base, root, overlayViewItemMap(t, items))
		activity := domain.NewLedgerActivityIndex(synthetic.Ledger, 0)
		if activity.IsObservationActive(deadObs) || activity.IsObservationActive(candidateObs104) {
			t.Fatal("fixture observations must both be retracted")
		}
		overlayViewBatch(t, api, path, 0, true, items)
		graph, body := readCandidateGraph104(t, api, path, "&diff_only=false&center_entity_id="+url.QueryEscape(deadMention), reader)
		if graph.node(deadMention).EntityID != "" || graph.node(candidateMention104).Status == "ADDED" {
			t.Fatalf("inactive observation produced a live candidate: %s", body)
		}
	})
}

func TestOverlayGraphCandidate_UnlinkedActiveAndRetracted(t *testing.T) {
	t.Parallel()
	api, _, reader := newOverlayPrivacyFixture(t)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	const mentionID, obsID = "mention:unmatched", "obs:unmatched"
	items := candidateItems104(mentionID, obsID, overlayViewSpace, "未匹配提及")
	overlayViewBatch(t, api, path, 0, true, items)
	active, body := readCandidateGraph104(t, api, path, "", reader)
	requireCandidateNode104(t, active.node(mentionID), mentionID, "ADDED", "未匹配提及")
	if len(active.Edges) != 0 || active.node(mentionID).TotalDegree != 0 || active.TotalChangedEntities != 1 || active.Truncated {
		t.Fatalf("standalone active mention graph = %s", body)
	}
	overlayViewBatch(t, api, path, 1, true, []domain.OverlayItem{
		candidateTombstone104("tomb:unmatched-source", domain.TargetObservation, obsID),
	})
	dead, deadBody := readCandidateGraph104(t, api, path, "", reader)
	centered, centeredBody := readCandidateGraph104(t, api, path, "&center_entity_id="+url.QueryEscape(mentionID), reader)
	if dead.node(mentionID).EntityID != "" || centered.node(mentionID).EntityID != "" {
		t.Fatalf("retracted standalone mention remains visible: default=%s centered=%s", deadBody, centeredBody)
	}

	// Keep candidate-link evidence live while retracting only the mention's source observation.
	linkedPath := overlayAPIPath + "/" + createOverlayForTest(t, api)
	const linkedMention, linkedObs, evidenceObs, linkedTarget = "mention:retracted-source", "obs:retracted-source", "obs:live-link", "org:xinghai"
	overlayRegisterEntity(t, api, overlayViewSpace, linkedTarget, domain.VisibilityPublic)
	linkedItems := candidateItems104(linkedMention, linkedObs, overlayViewSpace, "已撤回提及")
	liveObservation := spaceTestObservation(evidenceObs, overlayViewSpace, "独立链接证据", adminPrincipal)
	linkedItems = append(linkedItems,
		domain.OverlayItem{Kind: domain.ItemObservation, Observation: &liveObservation},
		candidateLinkItem104("link:live-evidence", evidenceObs, linkedMention, linkedTarget),
		candidateTombstone104("tomb:linked-mention-source", domain.TargetObservation, linkedObs),
	)
	overlayViewBatch(t, api, linkedPath, 0, true, linkedItems)
	linked, linkedBody := readCandidateGraph104(t, api, linkedPath, "&center_entity_id="+url.QueryEscape(linkedMention), reader)
	if linked.node(linkedMention).EntityID != "" || len(candidateGraphEdges104(linked, linkedMention, linkedTarget)) != 0 {
		t.Fatalf("a retracted mention source must hide the candidate even when its link evidence remains active: %s", linkedBody)
	}
}

func overlayViewRootOntology104(t *testing.T, api *testAPI) []domain.OntologyLayer {
	t.Helper()
	raw := v2Call(t, api, http.MethodPost, "/api/v1/spaces/query", adminHeaders(),
		map[string]any{"space_path": "/", "kind": space.QueryOntology}, http.StatusOK)
	root := stage6Decode[space.QuerySpaceResp](t, raw).Ontology
	if root == nil {
		t.Fatal("missing root ontology")
	}
	return []domain.OntologyLayer{*root}
}

func applyCandidate104(t *testing.T, api *testAPI, id string, items []domain.OverlayItem) {
	t.Helper()
	path := overlayAPIPath + "/" + id
	overlayViewBatch(t, api, path, 0, false, items)
	v2Call(t, api, http.MethodPost, path+"/submit-review", adminHeaders(), map[string]any{"expected_overlay_rev": 1}, http.StatusOK)
	status, raw := triggerOverlayApply(t, api, id, 1)
	if status != http.StatusOK {
		t.Fatalf("Apply candidate failed: %d %s", status, raw)
	}
	applied := stage6Decode[struct {
		Status     domain.OverlayStatus `json:"status"`
		RevisionID uint64               `json:"applied_revision_id"`
	}](t, raw)
	if applied.Status != domain.OverlayApplied || applied.RevisionID == 0 {
		t.Fatalf("candidate overlay was not committed: %s", raw)
	}
	waitEventsOutboxDrained(t, api)
}

func seedCandidateComments104(t *testing.T, api *testAPI, path string) {
	t.Helper()
	for _, tc := range []struct {
		anchor string
		closed bool
	}{
		{"entity:" + candidateMention104, false},
		{"mention:" + candidateMention104, false},
		{"mention:" + candidateMention104, true},
		{"", false},
	} {
		raw := v2Call(t, api, http.MethodPost, path+"/comments", adminHeaders(), map[string]any{
			"target_kind": collab.CommentTargetOverlay, "space_path": overlayViewSpace, "body": "Check the identification.", "anchor_ref": tc.anchor,
		}, http.StatusCreated)
		comment := stage6Decode[collab.ReviewComment](t, raw)
		if comment.AnchorRef != tc.anchor || comment.CommentID == "" || comment.Resolved {
			t.Fatalf("invalid comment fixture: %s", raw)
		}
		if tc.closed {
			raw := v2Call(t, api, http.MethodPost, path+"/comments/"+url.PathEscape(comment.CommentID)+"/resolve", adminHeaders(),
				map[string]any{"resolved": true}, http.StatusOK)
			if resolved := stage6Decode[collab.ReviewComment](t, raw); !resolved.Resolved || resolved.CommentID != comment.CommentID {
				t.Fatalf("comment was not resolved: %s", raw)
			}
		}
	}
}

func requireAppliedCandidate104(t *testing.T, base *domain.SpaceState, ancestors []domain.OntologyLayer) {
	t.Helper()
	mention := base.Ledger.Mentions[candidateMention104]
	if mention.ID != candidateMention104 || mention.ObsID != candidateObs104 || !mention.SurfaceOnly || mention.SurfaceText != candidateSurface104 {
		t.Fatalf("persisted ledger lost the unmerged surface mention: %+v", mention)
	}
	link := base.Ledger.MentionLinks[candidateLink104]
	if link.Kind != domain.MentionPossiblySame || link.LeftMentionID != candidateMention104 || link.RightMentionID != candidateTarget104 ||
		!domain.NewLedgerActivityIndex(base.Ledger, 0).IsMentionLinkActive(candidateLink104) {
		t.Fatalf("persisted ledger lost the active candidate link: %+v", link)
	}
	onto := domain.ResolveEffectiveOntology(ancestors, base.Ontology, nil, "")
	requireCandidateAdjacency104(t, domain.RebuildSpaceAdjacency(onto, *base), candidateMention104, candidateTarget104)
}

func TestOverlayGraphCandidate_Adversarial(t *testing.T) {
	t.Parallel()
	// Probe 1: same_owner_concurrent_projection_and_comment_write overlaps two previews with comment resolution on one server.
	// Probe 2: bounded_candidate_nodes_and_supernode crosses the node quota; source_scope_and_private_peer uses a shared mention/entity ID.
	// Probe 3: apply_with_open_review_does_not_register_a_shell checks committed actor state and catalog separately; the bulk case counts real snapshot loads.
	// Probe 4: source_scope_and_private_peer switches principals and checks denial before materialization; no graph writes need rollback.
	// Probe 5: all rows cross the production router and JSON wire; Apply also crosses SQLite and the actor outbox.
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"apply_with_open_review_does_not_register_a_shell", testCandidateApplyFootprint104},
		{"bounded_candidate_nodes_and_supernode", testCandidateNodeBudget104},
		{"source_scope_and_private_peer", testCandidateScope104},
		{"same_owner_concurrent_projection_and_comment_write", testCandidateSameOwnerConcurrent104},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func testCandidateApplyFootprint104(t *testing.T) {
	store := newOverlayStore(t)
	api, _ := newOverlayViewAPI(t, store, overlayStoreFrom(store))
	stage6Setup(t, api, overlayViewSpace)
	overlayRegisterEntity(t, api, overlayViewSpace, candidateTarget104, domain.VisibilityPublic)
	id := createOverlayForTest(t, api)
	path := overlayAPIPath + "/" + id
	seedCandidateComments104(t, api, path)
	waitEventsOutboxDrained(t, api)
	before, _ := fetchCatalog(t, api, adminHeaders())
	if _, exists := before.Catalog.EntityRegistry[candidateMention104]; exists {
		t.Fatal("fixture already has a registry entry for the ambiguous mention")
	}
	items := append(candidateItems104(candidateMention104, candidateObs104, overlayViewSpace, candidateSurface104),
		candidateLinkItem104(candidateLink104, candidateObs104, candidateMention104, candidateTarget104))
	spaceActor := api.cluster.Space(overlayViewSpace)
	capture := &candidateSpaceEnvelopeCapture104{StateManagerContext: spaceActor.GetStateManager()}
	spaceActor.SetStateManager(capture)
	applyCandidate104(t, api, id, items)
	root := overlayViewRootOntology104(t, api)
	applyState := overlayViewBaseState(t, api)
	requireAppliedCandidate104(t, applyState, root)
	requireSerializedMutationAdjacency104(t, capture, root, applyState.NextRevID, false)
	requireReloadedCandidate104(t, api, root, false, "")
	first, _ := fetchCatalog(t, api, adminHeaders())
	if first.Catalog.Generation <= before.Catalog.Generation || len(first.Catalog.EntityFootprints[candidateTarget104]) == 0 {
		t.Fatalf("catalog did not synchronize the applied space: generation %d -> %d; formal target footprint=%+v",
			before.Catalog.Generation, first.Catalog.Generation, first.Catalog.EntityFootprints[candidateTarget104])
	}

	const sibling = "person:sibling-after-apply"
	capture.reset()
	v2ApplyFact(t, api, adminHeaders(), overlayViewSpace, "obs:sibling", candidateSiblingClaim104, "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(sibling, "Sibling mutation after Apply"))
	waitEventsOutboxDrained(t, api)
	siblingState := overlayViewBaseState(t, api)
	requireAppliedCandidate104(t, siblingState, root)
	requireSerializedMutationAdjacency104(t, capture, root, siblingState.NextRevID, true)
	requireReloadedCandidate104(t, api, root, true, sibling)
	second, _ := fetchCatalog(t, api, adminHeaders())
	if second.Catalog.Generation <= first.Catalog.Generation || len(second.Catalog.EntityFootprints[sibling]) == 0 {
		t.Fatalf("sibling mutation did not resync the catalog: generation %d -> %d; sibling footprint=%+v",
			first.Catalog.Generation, second.Catalog.Generation, second.Catalog.EntityFootprints[sibling])
	}
	for _, cat := range []domain.CatalogState{first.Catalog, second.Catalog} {
		if entry, found := cat.EntityRegistry[candidateMention104]; found || len(cat.EntityFootprints[candidateMention104]) != 0 {
			t.Fatalf("catalog generation %d registered an ambiguous mention: entity=%+v footprints=%+v", cat.Generation, entry, cat.EntityFootprints[candidateMention104])
		}
		if got := cat.EntityRegistry[candidateTarget104]; got != before.Catalog.EntityRegistry[candidateTarget104] {
			t.Fatalf("catalog generation %d changed the formal target's metadata: %+v", cat.Generation, got)
		}
	}
}

func requireReloadedCandidate104(t *testing.T, api *testAPI, ancestors []domain.OntologyLayer, siblingWritten bool, siblingID string) {
	t.Helper()
	// MemCluster accessors invalidate published snapshots; these are independent reads of committed envelopes.
	var spaceEnv actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := api.cluster.Space(overlayViewSpace).GetStateManager().Get(t.Context(), actorrt.KeyActorEnvelope, &spaceEnv); err != nil {
		t.Fatalf("reload committed space envelope: %v", err)
	}
	state := spaceEnv.Domain.State
	mention := state.Ledger.Mentions[candidateMention104]
	link := state.Ledger.MentionLinks[candidateLink104]
	if mention.ID != candidateMention104 || !mention.SurfaceOnly || link.Kind != domain.MentionPossiblySame ||
		!domain.NewLedgerActivityIndex(state.Ledger, 0).IsMentionLinkActive(candidateLink104) {
		t.Fatalf("reloaded ledger lost candidate records: mention=%+v link=%+v", mention, link)
	}
	onto := domain.ResolveEffectiveOntology(ancestors, state.Ontology, nil, "")
	// SpaceDomain intentionally clears derived adjacency when it decodes, and the
	// outbox-ack turn re-saves that decoded state. The mutation-turn wire write is
	// independently asserted by requireSerializedMutationAdjacency104; here we
	// verify the durable ledger survives and still derives the candidate edge.
	requireCandidateAdjacency104(t, domain.RebuildSpaceAdjacency(onto, state), candidateMention104, candidateTarget104)
	var rawEnvelope json.RawMessage
	if err := api.cluster.Space(overlayViewSpace).GetStateManager().Get(t.Context(), actorrt.KeyActorEnvelope, &rawEnvelope); err != nil {
		t.Fatalf("read raw committed space envelope: %v", err)
	}
	var wire candidateSpaceEnvelopeWire104
	if err := json.Unmarshal(rawEnvelope, &wire); err != nil {
		t.Fatalf("decode raw committed space envelope: %v", err)
	}
	storedState := wire.Domain.State
	storedMention := storedState.Ledger.Mentions[candidateMention104]
	storedLink := storedState.Ledger.MentionLinks[candidateLink104]
	if storedMention.ID != candidateMention104 || !storedMention.SurfaceOnly || storedLink.Kind != domain.MentionPossiblySame ||
		!domain.NewLedgerActivityIndex(storedState.Ledger, 0).IsMentionLinkActive(candidateLink104) {
		t.Fatalf("serialized committed ledger lost candidate records: mention=%+v link=%+v", storedMention, storedLink)
	}
	storedOnto := domain.ResolveEffectiveOntology(ancestors, storedState.Ontology, nil, "")
	requireCandidateAdjacency104(t, domain.RebuildSpaceAdjacency(storedOnto, storedState), candidateMention104, candidateTarget104)
	var catalogEnv actorrt.PersistedEnvelope[catalogactor.CatalogCtrl, catalogactor.CatalogDomain]
	if err := api.cluster.Catalog().GetStateManager().Get(t.Context(), actorrt.KeyActorEnvelope, &catalogEnv); err != nil {
		t.Fatalf("reload committed catalog envelope: %v", err)
	}
	cat := catalogEnv.Domain.State
	if _, found := cat.EntityRegistry[candidateMention104]; found || len(cat.EntityFootprints[candidateMention104]) != 0 {
		t.Fatalf("reloaded catalog contains candidate shell or footprint: %+v %+v", cat.EntityRegistry[candidateMention104], cat.EntityFootprints[candidateMention104])
	}
	if siblingWritten {
		if len(cat.EntityFootprints[siblingID]) == 0 {
			t.Fatalf("reloaded catalog lost sibling footprint %q", siblingID)
		}
		if _, found := cat.EntityRegistry[candidateMention104]; found {
			t.Fatalf("sibling mutation registered candidate shell: %+v", cat.EntityRegistry[candidateMention104])
		}
	}
}

func requireSerializedMutationAdjacency104(t *testing.T, capture *candidateSpaceEnvelopeCapture104, ancestors []domain.OntologyLayer, wantRev uint64, requireSiblingClaim bool) {
	t.Helper()
	write, found := capture.mutationWrite104(wantRev, requireSiblingClaim)
	if !found {
		t.Fatalf("no serialized space mutation envelope captured for revision %d with sibling claim=%v", wantRev, requireSiblingClaim)
	}
	state := write.state
	mention := state.Ledger.Mentions[candidateMention104]
	link := state.Ledger.MentionLinks[candidateLink104]
	if mention.ID != candidateMention104 || !mention.SurfaceOnly || link.Kind != domain.MentionPossiblySame ||
		!domain.NewLedgerActivityIndex(state.Ledger, 0).IsMentionLinkActive(candidateLink104) {
		t.Fatalf("serialized mutation ledger lost candidate records: mention=%+v link=%+v", mention, link)
	}
	onto := domain.ResolveEffectiveOntology(ancestors, state.Ontology, nil, "")
	storedAdj := state.Adjacency
	rebuiltAdj := domain.RebuildSpaceAdjacency(onto, state)
	requireCandidateAdjacency104(t, storedAdj, candidateMention104, candidateTarget104)
	requireCandidateAdjacency104(t, rebuiltAdj, candidateMention104, candidateTarget104)
	for _, entityID := range []string{candidateMention104, candidateTarget104} {
		if !slices.Equal(storedAdj.NeighborsByEntity[entityID], rebuiltAdj.NeighborsByEntity[entityID]) {
			t.Fatalf("serialized mutation neighbors at %q = %+v; independently rebuilt = %+v",
				entityID, storedAdj.NeighborsByEntity[entityID], rebuiltAdj.NeighborsByEntity[entityID])
		}
	}
}

type candidateLoadBarrier104 struct {
	collab.OverlayStore
	arrived chan struct{}
	release chan struct{}
}

func (s *candidateLoadBarrier104) LoadOverlayMaterializedItems(ctx context.Context, id string, rev uint64, includeWorking bool) (map[string]domain.OverlayItem, error) {
	if includeWorking {
		s.arrived <- struct{}{}
		<-s.release
	}
	return s.OverlayStore.LoadOverlayMaterializedItems(ctx, id, rev, includeWorking)
}

func testCandidateSameOwnerConcurrent104(t *testing.T) {
	store := newOverlayStore(t)
	barrier := &candidateLoadBarrier104{OverlayStore: overlayStoreFrom(store), arrived: make(chan struct{}, 2), release: make(chan struct{})}
	api, _ := newOverlayViewAPI(t, store, barrier)
	stage6Setup(t, api, overlayViewSpace)
	const target = "org:concurrent-target"
	overlayRegisterEntity(t, api, overlayViewSpace, target, domain.VisibilityPublic)
	ids := []string{createOverlayForTest(t, api), createOverlayForTest(t, api)}
	mentions := []string{"mention:concurrent-a", "mention:concurrent-b"}
	comments := make([]string, 2)
	for i := range ids {
		path := overlayAPIPath + "/" + ids[i]
		obs := fmt.Sprintf("obs:concurrent-%d", i)
		items := append(candidateItems104(mentions[i], obs, overlayViewSpace, mentions[i]), candidateLinkItem104(fmt.Sprintf("link:concurrent-%d", i), obs, mentions[i], target))
		overlayViewBatch(t, api, path, 0, true, items)
		count := i + 1
		for range count {
			raw := v2Call(t, api, http.MethodPost, path+"/comments", adminHeaders(), map[string]any{
				"target_kind": collab.CommentTargetOverlay, "space_path": overlayViewSpace, "body": "Resolve candidate review.", "anchor_ref": "mention:" + mentions[i],
			}, http.StatusCreated)
			comment := stage6Decode[collab.ReviewComment](t, raw)
			comments[i] = comment.CommentID
		}
	}
	base := overlayViewJSON(t, overlayViewBaseState(t, api))
	type candidateConcurrentResult104 struct {
		index int
		graph candidateGraph104
		body  []byte
		err   error
	}
	results := make(chan candidateConcurrentResult104, len(ids))
	for i := range ids {
		go func(i int) {
			result := candidateConcurrentResult104{index: i}
			status, raw := stage6Record(t, api.handler, http.MethodGet, overlayAPIPath+"/"+ids[i]+"/graph-diff?include_working=true", adminHeaders(), nil)
			if status != http.StatusOK {
				result.err = fmt.Errorf("overlay %d graph-diff status %d: %s", i, status, raw)
				results <- result
				return
			}
			if err := json.Unmarshal(raw, &result.graph); err != nil {
				result.err = fmt.Errorf("overlay %d decode graph: %w (body %s)", i, err, raw)
				results <- result
				return
			}
			result.body = raw
			results <- result
		}(i)
	}
	early := make([]candidateConcurrentResult104, 0, len(ids))
	arrived := 0
	for arrived+len(early) < len(ids) {
		select {
		case <-barrier.arrived:
			arrived++
		case result := <-results:
			early = append(early, result)
		}
	}
	// Resolve a mention comment on the same server while graph reads are in flight.
	v2Call(t, api, http.MethodPost, overlayAPIPath+"/"+ids[0]+"/comments/"+url.PathEscape(comments[0])+"/resolve", adminHeaders(), map[string]any{"resolved": true}, http.StatusOK)
	close(barrier.release)
	for len(early) < len(ids) {
		early = append(early, <-results)
	}
	byIndex := make([]candidateConcurrentResult104, len(ids))
	seen := make([]bool, len(ids))
	for _, result := range early {
		if result.index < 0 || result.index >= len(ids) || seen[result.index] {
			t.Fatalf("duplicate or invalid concurrent response index %d", result.index)
		}
		seen[result.index] = true
		if result.err != nil {
			t.Fatal(result.err)
		}
		byIndex[result.index] = result
	}
	for i, result := range byIndex {
		if !seen[i] {
			t.Fatalf("missing concurrent response for request %d", i)
		}
		other := 1 - i
		if !bytes.Contains(result.body, []byte(mentions[i])) || bytes.Contains(result.body, []byte(mentions[other])) {
			t.Fatalf("concurrent request %d returned another overlay's graph: %s", i, result.body)
		}
		node := result.graph.node(mentions[i])
		if node.EntityID != mentions[i] {
			t.Fatalf("concurrent request %d missing candidate %s: %s", i, mentions[i], result.body)
		}
		if i == 0 {
			if node.CommentCount < 0 || node.CommentCount > 1 {
				t.Fatalf("concurrent request %d has invalid snapshot count %d: %s", i, node.CommentCount, result.body)
			}
		} else if node.CommentCount != 2 {
			t.Fatalf("concurrent request %d snapshot count = %d, want 2: %s", i, node.CommentCount, result.body)
		}
	}
	if after := overlayViewJSON(t, overlayViewBaseState(t, api)); !bytes.Equal(after, base) {
		t.Fatal("concurrent graph reads/comment resolution mutated the base ledger")
	}
	freshA, _ := readCandidateGraph104(t, api, overlayAPIPath+"/"+ids[0], "", adminHeaders())
	freshB, _ := readCandidateGraph104(t, api, overlayAPIPath+"/"+ids[1], "", adminHeaders())
	if freshA.node(mentions[0]).CommentCount != 0 || freshB.node(mentions[1]).CommentCount != 2 {
		t.Fatalf("post-resolution counts = %d/%d, want 0/2", freshA.node(mentions[0]).CommentCount, freshB.node(mentions[1]).CommentCount)
	}
}

func testCandidateNodeBudget104(t *testing.T) {
	const size, limit = 300, 50
	idAt := func(i int) string { return fmt.Sprintf("mention:ambig-%03d", i) }
	hub := idAt(size - 1)
	obs := spaceTestObservation("obs:bulk-candidates", overlayViewSpace, "Many ambiguous mentions", adminPrincipal)
	items := []domain.OverlayItem{{Kind: domain.ItemObservation, Observation: &obs}}
	for i := range size {
		id := idAt(i)
		mention := spaceTestMention(id, obs.ID, candidateKind104, candidateSurface104)
		mention.SurfaceOnly = true
		items = append(items, domain.OverlayItem{Kind: domain.ItemMention, Mention: &mention})
		if id != hub {
			items = append(items, candidateLinkItem104("link:"+id, obs.ID, id, hub))
		}
	}
	store := &overlayBulkGraphStore{
		meta:  domain.OverlayMeta{OverlayID: "ov_a00000000104", SpacePath: overlayViewSpace, Status: domain.OverlayDraft, AuthorPrincipal: adminPrincipal},
		items: overlayViewItemMap(t, items),
	}
	api, invoker := newOverlayViewAPI(t, nil, store)
	stage6Setup(t, api, overlayViewSpace)
	base := overlayViewBaseState(t, api)
	synthetic := overlayViewSynthesize(t, base, overlayViewRootOntology104(t, api), store.items)
	if len(synthetic.Ledger.Mentions) != size || len(synthetic.Adjacency.NeighborsByEntity[hub]) != size-1 {
		t.Fatalf("fixture must contain %d candidate mentions and a hub with %d neighbors", size, size-1)
	}
	path := overlayAPIPath + "/" + store.meta.OverlayID
	query := fmt.Sprintf("&center_entity_id=%s&max_nodes=%d", url.QueryEscape(hub), limit)
	invoker.reset()
	graph, first := readCandidateGraph104(t, api, path, query, adminHeaders())
	overlayEvalReadOnly(t, invoker, true)
	if after := overlayViewBaseState(t, api); !bytes.Equal(overlayViewJSON(t, after), overlayViewJSON(t, base)) {
		t.Fatal("candidate preview mutated the base actor state")
	}
	invoker.reset()
	_, second := readCandidateGraph104(t, api, path, query, adminHeaders())
	overlayEvalReadOnly(t, invoker, true)
	if !bytes.Equal(first, second) {
		t.Fatal("repeated graph previews must return identical JSON and node order")
	}
	if len(store.loads) != 2 || store.loads[0].rev != 0 || store.loads[1].rev != 0 || !store.loads[0].includeWorking || !store.loads[1].includeWorking {
		t.Fatalf("want one latest working snapshot load per request, got %+v", store.loads)
	}
	if len(graph.Nodes) != limit || !graph.Truncated || graph.TotalChangedEntities != size {
		t.Fatalf("nodes=%d truncated=%t total=%d, want %d/true/%d", len(graph.Nodes), graph.Truncated, graph.TotalChangedEntities, limit, size)
	}
	requireCandidateNode104(t, graph.Nodes[0], hub, "ADDED", candidateSurface104)
	if center := graph.Nodes[0]; !center.FoldedSuperNode || center.TotalDegree != size-1 {
		t.Fatalf("focused candidate hub must retain its full degree and folding flag: %+v", center)
	}
	if len(graph.Edges) != 2*(limit-1) {
		t.Fatalf("selected graph contains %d edges; want exactly two per retained hub neighbor", len(graph.Edges))
	}
	for i, node := range graph.Nodes[1:] {
		requireCandidateNode104(t, node, idAt(i), "ADDED", candidateSurface104)
		if node.FoldedSuperNode || node.TotalDegree != 1 {
			t.Fatalf("candidate spoke has the wrong degree or folding flag: %+v", node)
		}
		requireCandidateEdges104(t, graph, hub, node.EntityID, "ADDED")
	}
}

func testCandidateScope104(t *testing.T) {
	const (
		privateID      = "org:secret"
		privateSurface = "秘密目标"
		foreignID      = "mention:foreign"
		foreignSurface = "外部观测"
	)
	items := candidateItems104(candidateMention104, candidateObs104, overlayViewSpace, candidateSurface104)
	items = append(items, candidateLinkItem104("link:private", candidateObs104, candidateMention104, privateID))
	// This ID is also in the catalog as a PRIVATE entity. An overlay mention must not override it.
	items = append(items, candidateItems104(privateID, "obs:private-collision", overlayViewSpace, privateSurface)...)
	// The read seam must still reject mismatched source spaces if a materialized snapshot contains one.
	items = append(items, candidateItems104(foreignID, "obs:foreign", "/vault", foreignSurface)...)
	store := &overlayBulkGraphStore{
		meta:  domain.OverlayMeta{OverlayID: "ov_a00000000204", SpacePath: overlayViewSpace, Status: domain.OverlayDraft, AuthorPrincipal: adminPrincipal},
		items: overlayViewItemMap(t, items),
	}
	api, _ := newOverlayViewAPI(t, nil, store)
	stage6Setup(t, api, overlayViewSpace, "/vault")
	overlayViewGrant(t, api, adminPrincipal.IdentityID, "/vault", domain.PermRead|domain.PermWrite|domain.PermGovern)
	setTestVaultFence(t, api, adminHeaders(), "/vault", true)
	overlayRegisterEntity(t, api, "/vault", privateID, domain.VisibilityPrivate)
	overlayViewGrant(t, api, overlayViewReader, "/", domain.PermRead)
	overlayViewGrant(t, api, overlayViewReader, overlayViewSpace, domain.PermRead)
	reader := headersFor(protocol.PrincipalUser, overlayViewReader)
	denied := headersFor(protocol.PrincipalUser, "user:graph-no-space-read")
	base := overlayViewBaseState(t, api)
	synthetic := overlayViewSynthesize(t, base, overlayViewRootOntology104(t, api), store.items)
	requireCandidateAdjacency104(t, synthetic.Adjacency, candidateMention104, privateID)
	foreign := synthetic.Ledger.Mentions[foreignID]
	if foreign.ID != foreignID || synthetic.Ledger.Observations[foreign.ObsID].SpacePath != "/vault" ||
		!domain.NewLedgerActivityIndex(synthetic.Ledger, 0).IsObservationActive(foreign.ObsID) {
		t.Fatal("fixture lacks an active foreign observation and its mention")
	}
	path := overlayAPIPath + "/" + store.meta.OverlayID
	graph, first := readCandidateGraph104(t, api, path, "&diff_only=false", reader)
	for _, hidden := range []string{privateID, privateSurface, "link:private", foreignID, foreignSurface, "/vault"} {
		if bytes.Contains(first, []byte(hidden)) {
			t.Fatalf("graph leaked %q: %s", hidden, first)
		}
	}
	// The administrator can read /vault; its observation still cannot source a node in this overlay.
	adminGraph, adminBody := readCandidateGraph104(t, api, path, "&center_entity_id="+url.QueryEscape(foreignID), adminHeaders())
	if adminGraph.node(foreignID).EntityID != "" || bytes.Contains(adminBody, []byte(foreignSurface)) {
		t.Fatalf("read access to a foreign observation bypassed the overlay's source-space check: %s", adminBody)
	}
	loads := len(store.loads)
	blocked := overlayViewRequest(t, api, http.MethodGet, path+"/graph-diff?include_working=true", denied, nil)
	blocked.requireRouteRegistered(t)
	assertOverlayError(t, blocked.status, blocked.body, http.StatusNotFound, "NOT_FOUND")
	if len(store.loads) != loads || bytes.Contains(blocked.body, []byte(candidateMention104)) || bytes.Contains(blocked.body, []byte(candidateSurface104)) {
		t.Fatalf("denied request accessed or exposed the working graph: %s", blocked.body)
	}
	_, second := readCandidateGraph104(t, api, path, "&diff_only=false", reader)
	if !bytes.Equal(first, second) {
		t.Fatal("a denied request changed the next authorized preview")
	}
	if len(graph.Edges) != 0 {
		t.Fatalf("private candidate edge appeared in the viewer graph: %s", first)
	}
	node := graph.node(candidateMention104)
	requireCandidateNode104(t, node, candidateMention104, "ADDED", candidateSurface104)
	if len(graph.Nodes) != 1 || graph.TotalChangedEntities != 1 || node.TotalDegree != 0 || node.FoldedSuperNode || graph.Truncated {
		t.Fatalf("private or foreign records influenced visible graph counts: %s", first)
	}
}

func TestOverlayGraphCandidate_UnreadableCenterProjection(t *testing.T) {
	t.Parallel()
	api, _, reader := newOverlayPrivacyFixture(t)
	const (
		privateID          = "org:center-secret"
		publicID           = "org:center-public"
		appliedMention     = "mention:center-linked"
		appliedObs         = "obs:center-linked"
		appliedLinkPrivate = "link:center-private"
		appliedLinkPublic  = "link:center-public"
		appliedSurface     = "中心候选"
		unrelatedMention   = "mention:center-unrelated"
		unrelatedObs       = "obs:center-unrelated"
		nonexistentCenter  = "mention:center-absent"
	)
	overlayRegisterEntity(t, api, "/vault", privateID, domain.VisibilityPrivate)
	overlayRegisterEntity(t, api, overlayViewSpace, publicID, domain.VisibilityPublic)
	appliedItems := candidateItems104(appliedMention, appliedObs, overlayViewSpace, appliedSurface)
	appliedItems = append(appliedItems,
		candidateLinkItem104(appliedLinkPrivate, appliedObs, appliedMention, privateID),
		candidateLinkItem104(appliedLinkPublic, appliedObs, appliedMention, publicID),
	)
	applyCandidate104(t, api, createOverlayForTest(t, api), appliedItems)

	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	overlayViewBatch(t, api, path, 0, true, candidateItems104(unrelatedMention, unrelatedObs, overlayViewSpace, "无关候选"))

	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "bounded_truncation", query: "&diff_only=false&max_nodes=1&center_entity_id="},
		{name: "full_graph", query: "&diff_only=false&center_entity_id="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privateGraph, privateBody := readCandidateGraph104(t, api, path, tc.query+url.QueryEscape(privateID), reader)
			unknownGraph, unknownBody := readCandidateGraph104(t, api, path, tc.query+url.QueryEscape(nonexistentCenter), reader)
			if !bytes.Equal(privateBody, unknownBody) {
				t.Fatalf("unreadable center projection differs from unknown center:\nprivate=%s\nunknown=%s", privateBody, unknownBody)
			}
			if privateGraph.Truncated != unknownGraph.Truncated || privateGraph.TotalChangedEntities != unknownGraph.TotalChangedEntities ||
				len(privateGraph.Nodes) != len(unknownGraph.Nodes) || len(privateGraph.Edges) != len(unknownGraph.Edges) {
				t.Fatalf("unreadable center counts differ from unknown center: private=%+v unknown=%+v", privateGraph, unknownGraph)
			}
			for _, hidden := range []string{appliedMention, appliedSurface, privateID, appliedLinkPrivate} {
				if bytes.Contains(privateBody, []byte(hidden)) {
					t.Fatalf("unreadable center projection leaked %q: %s", hidden, privateBody)
				}
			}
			if privateGraph.node(appliedMention).EntityID != "" || len(candidateGraphEdges104(privateGraph, appliedMention, privateID)) != 0 {
				t.Fatalf("unreadable center expanded hidden candidate neighbors: %s", privateBody)
			}
		})
	}

	readable, readableBody := readCandidateGraph104(t, api, path, "&diff_only=false&center_entity_id="+url.QueryEscape(publicID), reader)
	requireCandidateNode104(t, readable.node(appliedMention), appliedMention, "BASE_UNCHANGED", appliedSurface)
	requireCandidateEdges104(t, readable, appliedMention, publicID, "BASE_UNCHANGED")
	if readable.node(publicID).EntityID != publicID || len(candidateGraphEdges104(readable, appliedMention, privateID)) != 0 ||
		bytes.Contains(readableBody, []byte(privateID)) {
		t.Fatalf("readable center did not expand with private peer hidden: %s", readableBody)
	}
}

func TestOverlayGraphCandidate_LinkObservationWithdrawal(t *testing.T) {
	t.Parallel()
	api, _, reader := newOverlayPrivacyFixture(t)
	const (
		mentionID  = "mention:link-source"
		mentionObs = "obs:link-source"
		linkObs    = "obs:link-evidence"
		linkID     = "link:evidence"
		targetID   = "org:xinghai"
		surface    = "链接候选"
	)
	overlayRegisterEntity(t, api, overlayViewSpace, targetID, domain.VisibilityPublic)
	mention := spaceTestMention(mentionID, mentionObs, candidateKind104, surface)
	mention.SurfaceOnly = true
	mentionSource := spaceTestObservation(mentionObs, overlayViewSpace, "候选来源", adminPrincipal)
	linkEvidence := spaceTestObservation(linkObs, overlayViewSpace, "独立链接证据", adminPrincipal)
	items := []domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &mentionSource},
		{Kind: domain.ItemMention, Mention: &mention},
		{Kind: domain.ItemObservation, Observation: &linkEvidence},
		candidateLinkItem104(linkID, linkObs, mentionID, targetID),
	}
	applyCandidate104(t, api, createOverlayForTest(t, api), items)
	base := overlayViewBaseState(t, api)
	root := overlayViewRootOntology104(t, api)
	activity := domain.NewLedgerActivityIndex(base.Ledger, 0)
	if base.Ledger.Mentions[mentionID].ID != mentionID || !activity.IsObservationActive(mentionObs) || !activity.IsMentionLinkActive(linkID) {
		t.Fatalf("applied fixture missing active mention source or link evidence: mention=%+v link=%+v",
			base.Ledger.Mentions[mentionID], base.Ledger.MentionLinks[linkID])
	}
	tombstone := candidateTombstone104("tomb:link-observation", domain.TargetObservation, linkObs)
	draftItems := []domain.OverlayItem{tombstone}
	synthetic := overlayViewSynthesize(t, base, root, overlayViewItemMap(t, draftItems))
	draftActivity := domain.NewLedgerActivityIndex(synthetic.Ledger, 0)
	if !draftActivity.IsObservationActive(mentionObs) || draftActivity.IsObservationActive(linkObs) || draftActivity.IsMentionLinkActive(linkID) {
		t.Fatal("tombstone must withdraw only the link observation while leaving the mention source active")
	}
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	overlayViewBatch(t, api, path, 0, true, draftItems)
	graph, body := readCandidateGraph104(t, api, path, "", reader)
	requireCandidateEdges104(t, graph, mentionID, targetID, "REMOVED")
	requireCandidateNode104(t, graph.node(mentionID), mentionID, "MODIFIED", surface)
	changed := 0
	for _, node := range graph.Nodes {
		if node.Status != "BASE_UNCHANGED" {
			changed++
		}
	}
	if changed == 0 || graph.TotalChangedEntities != changed {
		t.Fatalf("withdrawn link-observation candidate omitted from changed count: nodes=%d changed=%d total=%d body=%s",
			len(graph.Nodes), changed, graph.TotalChangedEntities, body)
	}
}

func TestOverlayGraphCandidate_ScalarLiteralDoesNotSuppressMention(t *testing.T) {
	t.Parallel()
	api, _, reader := newOverlayPrivacyFixture(t)
	overlaySeedPredicate(t, api, overlayViewSpace, "opaque_label", []domain.RoleDef{{Name: "text", EntityKind: "string"}})
	const (
		mentionID = "mention:scalar-collision"
		surface   = "同名候选"
	)
	obs := spaceTestObservation("obs:scalar-mention", overlayViewSpace, "真实候选", adminPrincipal)
	mention := spaceTestMention(mentionID, obs.ID, candidateKind104, surface)
	mention.SurfaceOnly = true
	claimObs := spaceTestObservation("obs:scalar-unrelated", overlayViewSpace, "无关字面量", adminPrincipal)
	claim := spaceTestClaim("claim:scalar-unrelated", claimObs.ID, "opaque_label", []string{mentionID}, domain.PolarityPositive, adminPrincipal)
	claim.ScalarArgIndexes = []int{0}
	claimItems := []domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &claimObs},
		{Kind: domain.ItemClaim, Claim: &claim},
	}
	items := append([]domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &obs},
		{Kind: domain.ItemMention, Mention: &mention},
	}, claimItems...)
	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	overlayViewBatch(t, api, path, 0, true, items)
	graph, body := readCandidateGraph104(t, api, path, "", reader)
	if len(graph.Nodes) != 1 || graph.TotalChangedEntities != 1 || len(graph.Edges) != 0 {
		t.Fatalf("scalar literal claim suppressed or polluted the real mention: %s", body)
	}
	requireCandidateNode104(t, graph.node(mentionID), mentionID, "ADDED", surface)

	withoutPath := overlayAPIPath + "/" + createOverlayForTest(t, api)
	overlayViewBatch(t, api, withoutPath, 0, true, claimItems)
	without, withoutBody := readCandidateGraph104(t, api, withoutPath, "", reader)
	if len(without.Nodes) != 0 || without.TotalChangedEntities != 0 || len(without.Edges) != 0 || without.node(mentionID).EntityID != "" {
		t.Fatalf("literal-only claim invented a candidate node after mention removal: %s", withoutBody)
	}
}

func TestOverlayGraphCandidate_ClaimDeltaUnregisteredMention(t *testing.T) {
	t.Parallel()
	api, _, reader := newOverlayPrivacyFixture(t)
	const (
		mentionID = "mention:claim-target"
		obsID     = "obs:claim-target"
		surface   = "待分类候选"
	)
	applyCandidate104(t, api, createOverlayForTest(t, api), candidateItems104(mentionID, obsID, overlayViewSpace, surface))
	overlaySeedPredicate(t, api, overlayViewSpace, "candidate_unary", []domain.RoleDef{{Name: "who", EntityKind: candidateKind104}})
	overlaySeedPredicate(t, api, overlayViewSpace, "candidate_label", []domain.RoleDef{{Name: "text", EntityKind: "string"}})

	path := overlayAPIPath + "/" + createOverlayForTest(t, api)
	obs := spaceTestObservation("obs:candidate-claim", overlayViewSpace, "新分类声明", adminPrincipal)
	entityClaim := spaceTestClaim("claim:candidate-unary", obs.ID, "candidate_unary", []string{mentionID}, domain.PolarityPositive, adminPrincipal)
	scalarClaim := spaceTestClaim("claim:candidate-label", obs.ID, "candidate_label", []string{mentionID}, domain.PolarityPositive, adminPrincipal)
	scalarClaim.ScalarArgIndexes = []int{0}
	items := []domain.OverlayItem{
		{Kind: domain.ItemObservation, Observation: &obs},
		{Kind: domain.ItemClaim, Claim: &entityClaim},
		{Kind: domain.ItemClaim, Claim: &scalarClaim},
	}
	overlayViewBatch(t, api, path, 0, true, items)
	graph, body := readCandidateGraph104(t, api, path, "", reader)
	node := graph.node(mentionID)
	requireCandidateNode104(t, node, mentionID, "MODIFIED", surface)
	if node.AddedClaims != 1 || node.RetractedClaims != 0 || len(graph.Nodes) != 1 || graph.TotalChangedEntities != 1 || len(graph.Edges) != 0 {
		t.Fatalf("unregistered candidate claim delta projection = %s", body)
	}
}
