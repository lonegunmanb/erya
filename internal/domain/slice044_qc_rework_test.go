package domain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func TestSlice044QC001_ArchivedSpaceSurvivesPathReuse(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, mutation := archiveDept(t, cat, owner)

	replacement := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:replacement"}
	archived.Spaces["/"].UserGrants[replacement.IdentityID] = domain.PermAll
	reused, err := domain.CreateSpace(archived, replacement, "/dept", nil, true)
	if err != nil {
		t.Fatalf("CreateSpace replacement at archived /dept: %v", err)
	}
	var original domain.SpaceNode
	var ok bool
	for _, node := range reused.ArchivedSpaces {
		if node.Path == "/dept" && node.ArchiveBatchID == mutation.ArchiveBatchID {
			original, ok = node, true
		}
	}
	if !ok || !original.Archived {
		t.Fatalf("archived original /dept lost or changed: %+v, present=%t", original, ok)
	}
	if original.UserGrants[owner.IdentityID] != domain.PermAll {
		t.Fatalf("archived original /dept lost owner governance: %+v", original.UserGrants)
	}
	active := reused.Spaces["/dept"]
	if active.Archived {
		t.Fatalf("replacement /dept is marked archived: %+v", active)
	}
	if _, inherited := active.UserGrants[owner.IdentityID]; inherited {
		t.Fatalf("replacement /dept inherited original owner governance: %+v", active.UserGrants)
	}

	// The archive bin must still list the original archived directory.
	rows, err := domain.QueryArchivedCatalogItems(reused, owner, domain.ArchiveKindSpace)
	if err != nil {
		t.Fatalf("QueryArchivedCatalogItems: %v", err)
	}
	var found bool
	for _, row := range rows {
		if row.Kind == domain.ArchiveKindSpace && row.ID == "/dept" && row.ArchiveBatchID == mutation.ArchiveBatchID {
			found = true
		}
	}
	if !found {
		t.Fatalf("archive listing lost original /dept row: %+v", rows)
	}

	// In-place restore of the original path conflicts with the active replacement.
	before := archiveJSON(t, reused)
	_, _, err = domain.RestoreArchived(reused, owner, domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/dept"})
	if !errors.Is(err, domain.ErrPathConflict) {
		t.Fatalf("in-place restore of reused path error = %v, want ErrPathConflict", err)
	}
	if after := archiveJSON(t, reused); after != before {
		t.Fatal("failed in-place restore mutated the catalog")
	}

	// In-place restore of an entity from the displaced batch must also conflict.
	_, _, err = domain.RestoreArchived(reused, owner, domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveDeptEntity})
	if !errors.Is(err, domain.ErrPathConflict) {
		t.Fatalf("in-place entity restore into reused path error = %v, want ErrPathConflict", err)
	}
	if after := archiveJSON(t, reused); after != before {
		t.Fatal("failed entity restore mutated the catalog")
	}

	// Redirecting an archived entity must authorize against the original owner
	// context, not the replacement governor who now owns the active /dept path.
	redirect := domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveDeptEntity, ToSpacePath: "/other"}
	_, _, err = domain.RestoreArchived(reused, replacement, redirect)
	if !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("replacement governor redirect error = %v, want ErrPermissionDenied", err)
	}
	if after := archiveJSON(t, reused); after != before {
		t.Fatal("unauthorized redirect mutated the catalog")
	}
	restored, _, err := domain.RestoreArchived(reused, owner, redirect)
	if err != nil {
		t.Fatalf("original owner redirect: %v", err)
	}
	meta := restored.EntityRegistry[archiveDeptEntity]
	if meta.Archived || meta.OwnerSpacePath != "/other" {
		t.Fatalf("redirected entity metadata = %+v, want active under /other", meta)
	}
}

func TestSlice044QC016_CreateUnderArchivedParentRejected(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, _ := archiveDept(t, cat, owner)
	before := archiveJSON(t, archived)
	_, err := domain.CreateSpace(archived, owner, "/dept/team/newchild", nil, true)
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("create under archived ancestor error = %v, want ErrInvalidInput", err)
	}
	if after := archiveJSON(t, archived); after != before {
		t.Fatal("rejected create mutated the catalog")
	}

	// A split chain with an active node under an archived ancestor must not
	// accept a WithParents restore that remains hidden.
	split := archived.Clone()
	node := split.Spaces["/dept/team"]
	node.Archived = false
	node.ArchivedAtSeq = 0
	node.ArchivedBy = ""
	node.ArchiveBatchID = ""
	node.ArchiveMode = ""
	split.Spaces["/dept/team"] = node
	splitBefore := archiveJSON(t, split)
	_, _, err = domain.RestoreArchived(split, owner, domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindSpace, ID: "/dept/team/unit", WithParents: true,
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("WithParents restore under hidden archived ancestor error = %v, want ErrInvalidInput", err)
	}
	if after := archiveJSON(t, split); after != splitBefore {
		t.Fatal("rejected WithParents restore mutated the catalog")
	}
}

func TestSlice044QC004_MoveRejectsArchivedState(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, _ := archiveDept(t, cat, owner)
	before := archiveJSON(t, archived)

	if _, _, err := domain.MoveEntity(archived, owner, domain.MoveEntityReq{
		EntityID: archiveOtherEntity, FromSpacePath: "/other", ToSpacePath: "/dept",
	}); err == nil {
		t.Fatal("MoveEntity accepted an archived destination")
	}
	if after := archiveJSON(t, archived); after != before {
		t.Fatal("failed move to archived destination mutated the catalog")
	}
	if _, _, err := domain.MoveEntity(archived, owner, domain.MoveEntityReq{
		EntityID: archiveDeptEntity, FromSpacePath: "/dept", ToSpacePath: "/other",
	}); err == nil {
		t.Fatal("MoveEntity accepted an archived entity/source")
	}
	if after := archiveJSON(t, archived); after != before {
		t.Fatal("failed move of archived entity mutated the catalog")
	}
	if meta := archived.EntityRegistry[archiveDeptEntity]; !meta.Archived || meta.OwnerSpacePath != "/dept" {
		t.Fatalf("archived entity ownership changed: %+v", meta)
	}
}

func TestSlice044QC005_PeerLinkRejectsArchivedAutoAcceptTarget(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	meta := cat.EntityRegistry[archiveOtherEntity]
	meta.AutoAcceptLinks = true
	cat.EntityRegistry[archiveOtherEntity] = meta
	archived, _, err := domain.ArchiveEntities(cat, owner, domain.ArchiveEntitiesReq{
		SpacePath: "/other", EntityIDs: []string{archiveOtherEntity}, Reason: "retired",
	})
	if err != nil {
		t.Fatalf("ArchiveEntities: %v", err)
	}
	before := archiveJSON(t, archived)
	_, link, err := domain.ProposePeerLink(archived, owner, domain.ProposePeerLinkReq{
		LinkID: "link:qc005", SourceSpacePath: "/dept/team/unit", SourceEntityID: archiveUnitEntity,
		TargetSpacePath: "/other", TargetEntityID: archiveOtherEntity, Predicate: "related",
		EvidenceOriginSpace: "/dept/team/unit", EvidenceClaimID: "claim:evidence",
	})
	if err == nil {
		t.Fatalf("ProposePeerLink accepted archived auto-accept target: %+v", link)
	}
	if link.Status == domain.PeerLinkActive {
		t.Fatalf("archived endpoint yielded ACTIVE link: %+v", link)
	}
	if after := archiveJSON(t, archived); after != before {
		t.Fatal("rejected proposal mutated the catalog")
	}
}

func TestSlice044QC006_ArchiveRevokesEvidenceOriginLinks(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	cat.PeerLinks["link:evidence"] = domain.PeerLink{
		LinkID: "link:evidence", SourceSpacePath: "/other", SourceEntityID: archiveOtherEntity,
		TargetSpacePath: "/dept-sibling", TargetEntityID: "entity:sibling",
		EvidenceOriginSpace: "/dept/team/unit", EvidenceClaimID: "claim:evidence",
		Status: domain.PeerLinkActive, Version: 1,
	}
	archived, result := archiveDept(t, cat, owner)
	if !slices.Contains(result.RevokedLinkIDs, "link:evidence") {
		t.Fatalf("RevokedLinkIDs = %v, want link:evidence", result.RevokedLinkIDs)
	}
	link := archived.PeerLinks["link:evidence"]
	if link.Status != domain.PeerLinkRevoked {
		t.Fatalf("evidence-origin link status = %q, want REVOKED", link.Status)
	}
	if link.RevokedBySpace != "/dept/team/unit" {
		t.Fatalf("evidence-origin link RevokedBySpace = %q, want /dept/team/unit", link.RevokedBySpace)
	}
	restored, _, err := domain.RestoreArchived(archived, owner, domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/dept"})
	if err != nil {
		t.Fatalf("restore /dept: %v", err)
	}
	if got := restored.PeerLinks["link:evidence"].Status; got != domain.PeerLinkRevoked {
		t.Fatalf("restore reactivated evidence-origin link: %q", got)
	}
}

func TestSlice044QC007_SpaceRestoreRejectsDestination(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, _ := archiveDept(t, cat, owner)
	before := archiveJSON(t, archived)
	_, _, err := domain.RestoreArchived(archived, owner, domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindSpace, ID: "/dept", ToSpacePath: "/other",
	})
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("space restore with destination error = %v, want ErrInvalidInput", err)
	}
	if after := archiveJSON(t, archived); after != before {
		t.Fatal("rejected space redirect mutated the catalog")
	}
}

func TestSlice044QC009_ArchiveRoundTripsExactEntityIDs(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	const spaced = "entity:spaced "
	const trimmed = "entity:spaced"
	for _, id := range []string{spaced, trimmed} {
		cat.EntityRegistry[id] = domain.EntityMeta{EntityID: id, OwnerSpacePath: "/dept", Visibility: domain.VisibilityPublic}
	}
	archived, result, err := domain.ArchiveEntities(cat, owner, domain.ArchiveEntitiesReq{
		SpacePath: "/dept", EntityIDs: []string{spaced, trimmed}, Reason: "retired",
	})
	if err != nil {
		t.Fatalf("ArchiveEntities exact IDs: %v", err)
	}
	wantIDs := []string{spaced, trimmed}
	slices.Sort(wantIDs)
	if !slices.Equal(result.AffectedEntityIDs, wantIDs) {
		t.Fatalf("AffectedEntityIDs = %q, want %q", result.AffectedEntityIDs, wantIDs)
	}
	for _, id := range []string{spaced, trimmed} {
		if meta := archived.EntityRegistry[id]; !meta.Archived {
			t.Fatalf("entity %q not archived: %+v", id, meta)
		}
	}
	restored, _, err := domain.RestoreArchived(archived, owner, domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindEntity, ID: spaced,
	})
	if err != nil {
		t.Fatalf("restore exact whitespace ID: %v", err)
	}
	if meta := restored.EntityRegistry[spaced]; meta.Archived {
		t.Fatalf("whitespace ID still archived: %+v", meta)
	}
	if meta := restored.EntityRegistry[trimmed]; !meta.Archived {
		t.Fatalf("trimmed sibling was restored instead: %+v", meta)
	}
	if _, _, err := domain.ArchiveEntities(archived, owner, domain.ArchiveEntitiesReq{
		SpacePath: "/dept", EntityIDs: []string{"   "}, Reason: "retired",
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("all-blank entity ID error = %v, want ErrInvalidInput", err)
	}
}

func TestSlice044QC010_ManualTombstoneRejectsArchiveNamespace(t *testing.T) {
	t.Parallel()
	author := ev011HumanPrincipal()
	archiveID := domain.ArchiveTombstoneID("batch1", "claim-1")
	manualCases := []domain.Tombstone{
		{ID: archiveID, TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "manual", Seq: 1, Author: author},
		{ID: "tb-archive-manual", TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "manual", Seq: 1, Author: author},
		{ID: "tb-manual", TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "manual", Seq: 1, Author: author, ArchiveBatchID: "batch1"},
	}
	for _, tombstone := range manualCases {
		l := domain.NewSpaceLedger()
		if _, err := domain.AppendTombstone(l, tombstone); !errors.Is(err, domain.ErrInvalidTombstone) {
			t.Errorf("AppendTombstone(%+v) error = %v, want ErrInvalidTombstone", tombstone, err)
		}
	}
	valid := domain.Tombstone{
		ID: archiveID, TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "archived",
		Seq: 2, Author: author, ArchiveBatchID: "batch1",
	}
	l, err := domain.AppendArchiveTombstone(domain.NewSpaceLedger(), valid)
	if err != nil {
		t.Fatalf("AppendArchiveTombstone valid: %v", err)
	}
	if stored, ok := l.Tombstones[archiveID]; !ok || !domain.IsArchiveTombstone(stored) {
		t.Fatalf("archive tombstone missing or lacks provenance: %+v, present=%t", stored, ok)
	}
	invalid := []domain.Tombstone{
		{ID: "tb-archive-batch1-other", TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "archived", Seq: 2, Author: author, ArchiveBatchID: "batch1"},
		{ID: archiveID, TargetKind: domain.TargetObservation, TargetID: "claim-1", Reason: "archived", Seq: 2, Author: author, ArchiveBatchID: "batch1"},
		{ID: archiveID, TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "archived", Seq: 2, Author: author},
	}
	for _, tombstone := range invalid {
		if _, err := domain.AppendArchiveTombstone(domain.NewSpaceLedger(), tombstone); !errors.Is(err, domain.ErrInvalidTombstone) {
			t.Errorf("AppendArchiveTombstone invalid %+v error = %v, want ErrInvalidTombstone", tombstone, err)
		}
	}
	legacy := domain.Tombstone{ID: "tb-archive-batch1-claim-1", TargetKind: domain.TargetClaim, TargetID: "claim-1", Reason: "legacy", Seq: 1, Author: author}
	if domain.IsArchiveTombstone(legacy) {
		t.Fatal("legacy manual withdrawal reusing archive prefix must not have archive provenance")
	}
}

func TestSlice044QC002_ArchivedDataExcludedFromReasoningAndGraph(t *testing.T) {
	t.Parallel()
	viewer := userPrincipal("user:viewer")
	t.Run("roots_reject_archived_entity_and_archived_facts", func(t *testing.T) {
		t.Parallel()
		spaces := map[string]domain.SpaceNode{"/": scPublicSpace("/"), "/public": scPublicSpace("/public")}
		archived := scEntity("/public", "ent-archived", domain.VisibilityPublic)
		archived.Archived = true
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "ent-active", domain.VisibilityPublic),
			archived,
		)
		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
		reader.EntityFacts["ent-archived"] = []domain.SignedFactRecord{
			scFact("name", []string{"ent-archived", "secret"}, []int{0}, []string{"/public#obs"}, "/public", "claim-archived"),
		}
		reader.EntityFacts["ent-active"] = []domain.SignedFactRecord{
			scFact("related", []string{"ent-active", "ent-archived"}, []int{0, 1}, []string{"/public#obs"}, "/public", "claim-arg"),
		}
		reader.NeighborEdges["ent-active"] = []domain.EntityNeighborEdge{{
			EdgeID: "edge-archived", NeighborEntityID: "ent-archived", NeighborSpacePath: "/public",
			Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-arg",
		}}
		_, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-archived"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1)},
		})
		if !errors.Is(err, domain.ErrEntityNotFound) {
			t.Fatalf("archived root error = %v, want ErrEntityNotFound", err)
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-active"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope active root: %v", err)
		}
		if !slices.Equal(got.SelectedEntities, []string{"ent-active"}) {
			t.Fatalf("archived neighbor selected: %+v", got.SelectedEntities)
		}
		if len(got.Facts) != 0 {
			t.Fatalf("archived fact argument retained: %+v", got.Facts)
		}
	})
	t.Run("directory_rejects_archived_viewer_and_imports", func(t *testing.T) {
		t.Parallel()
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		archived := scPublicSpace("/dept")
		archived.Archived = true
		spaces["/dept"] = archived
		public := spaces["/public"]
		public.Imports = []domain.PackageImport{{
			SpacePath: "/dept", Mode: domain.ImportOntologyAndRules,
		}}
		spaces["/public"] = public
		cat := scCatalogWithEntities(spaces, scEntity("/public", "ent-active", domain.VisibilityPublic))
		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: domain.NewOntologyLayer()}
		reader.EpochOntology["/dept"] = MemOntologyEntry{Epoch: 9, Layer: scLayerForSpace("/dept", domain.VisibilityPublic)}
		_, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeDirectory, ViewerSpacePath: "/dept",
			Budget: domain.EvalBudget{MaxHops: scHops(1)},
		})
		if !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("archived directory viewer error = %v, want ErrPermissionDenied", err)
		}
		got, err := domain.CollectEvalScope(reader, cat, viewer, domain.ScopeRequest{
			Mode: domain.ScopeModeRoots, ViewerSpacePath: "/public",
			RootEntityIDs: []string{"ent-active"},
			Budget:        domain.EvalBudget{MaxHops: scHops(1)},
		})
		if err != nil {
			t.Fatalf("CollectEvalScope with archived import: %v", err)
		}
		if epoch, ok := got.Manifest.SpaceEpochs["/dept"]; ok {
			t.Fatalf("archived import space epoch leaked: %d", epoch)
		}
	})
	t.Run("graph_rejects_archived_roots_and_suppresses_archived_edges", func(t *testing.T) {
		t.Parallel()
		spaces := map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), "/public": scPublicSpace("/public"),
		}
		archivedSpace := scPublicSpace("/dept")
		archivedSpace.Archived = true
		spaces["/dept"] = archivedSpace
		archivedMeta := scEntity("/public", "ent-archived", domain.VisibilityPublic)
		archivedMeta.Archived = true
		cat := scCatalogWithEntities(spaces,
			scEntity("/public", "ent-active", domain.VisibilityPublic),
			scEntity("/public", "ent-other", domain.VisibilityPublic),
			archivedMeta,
		)
		cat.EntityFootprints["ent-active"] = []domain.FootprintEntry{
			{SpacePath: "/public", LinkKind: domain.FootprintNative},
			{SpacePath: "/dept", LinkKind: domain.FootprintNative},
		}
		cat.PeerLinks["pl-revoked"] = domain.PeerLink{
			LinkID: "pl-revoked", SourceSpacePath: "/public", SourceEntityID: "ent-active",
			TargetSpacePath: "/public", TargetEntityID: "ent-archived",
			Predicate: "related", Status: domain.PeerLinkRevoked, Version: 2,
		}
		layer := gpLayer()
		ledger := gpLedger("/public")
		gpAddMention(ledger, "ent-active")
		gpAddMention(ledger, "ent-other")
		gpAddClaim(ledger, "claim-active-other", "related", "ent-active", "ent-other")
		state := gpState(t, "/public", layer, ledger)
		state.Adjacency = domain.RebuildSpaceAdjacency(domain.ResolveEffectiveOntology(nil, layer, nil, ""), state)
		states := map[string]domain.SpaceState{"/public": state}

		if _, err := domain.PreviewEntityGraph(cat, states, viewer, domain.GraphPreviewReq{EntityID: "ent-archived"}); !errors.Is(err, domain.ErrEntityNotFound) {
			t.Fatalf("legacy preview archived root error = %v, want ErrEntityNotFound", err)
		}
		legacy, err := domain.PreviewEntityGraph(cat, states, viewer, domain.GraphPreviewReq{EntityID: "ent-active"})
		if err != nil {
			t.Fatalf("legacy preview active root: %v", err)
		}
		for _, fp := range legacy.VisibleFootprints {
			if fp.SpacePath == "/dept" {
				t.Fatalf("legacy preview kept archived footprint: %+v", legacy.VisibleFootprints)
			}
		}

		reader := newScReader()
		reader.EpochOntology["/public"] = MemOntologyEntry{Epoch: 1, Layer: layer}
		reader.NeighborEdges["ent-active"] = []domain.EntityNeighborEdge{
			{EdgeID: "edge-archived", NeighborEntityID: "ent-archived", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-arg"},
			{EdgeID: "edge-archived-origin", NeighborEntityID: "ent-other", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/dept", ClaimID: "claim-dept"},
			{EdgeID: "edge-revoked", NeighborEntityID: "ent-archived", NeighborSpacePath: "/public", Predicate: "related", OriginSpacePath: "/public", ClaimID: "claim-rev", PeerLinkID: "pl-revoked"},
		}
		if _, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{EntityID: "ent-archived"}); !errors.Is(err, domain.ErrEntityNotFound) {
			t.Fatalf("v2 preview archived root error = %v, want ErrEntityNotFound", err)
		}
		v2, err := domain.PreviewEntityGraphV2(reader, cat, viewer, "/public", domain.GraphPreviewReq{
			EntityID: "ent-active", MaxHops: 2, IncludeNonActiveLinks: true,
		})
		if err != nil {
			t.Fatalf("v2 preview active root: %v", err)
		}
		if len(v2.Edges) != 0 {
			t.Fatalf("v2 preview retained archived/revoked edges: %+v", v2.Edges)
		}
		for _, node := range v2.Nodes {
			if node.EntityID == "ent-archived" {
				t.Fatalf("v2 preview retained archived node: %+v", v2.Nodes)
			}
		}
		for _, fp := range v2.VisibleFootprints {
			if fp.SpacePath == "/dept" {
				t.Fatalf("v2 preview kept archived footprint: %+v", v2.VisibleFootprints)
			}
		}
	})
}

func TestSlice044QC003_LateFootprintProjectedIntoArchiveBatch(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, mutation := archiveDept(t, cat, owner)

	layer := gpLayer()
	ledger := gpLedger("/dept/team/unit")
	gpAddMention(ledger, "entity:late")
	gpAddMention(ledger, archiveUnitEntity)
	gpAddClaim(ledger, "claim-late", "related", "entity:late", archiveUnitEntity)
	state := gpState(t, "/dept/team/unit", layer, ledger)
	state.Adjacency = domain.RebuildSpaceAdjacency(domain.ResolveEffectiveOntology(nil, layer, nil, ""), state)

	synced := domain.SyncCatalogFootprint(archived, state)
	meta, ok := synced.EntityRegistry["entity:late"]
	if !ok {
		t.Fatal("delayed footprint did not register entity:late")
	}
	if !meta.Archived || meta.ArchiveBatchID != mutation.ArchiveBatchID || meta.OwnerSpacePath != "/dept/team/unit" {
		t.Fatalf("late entity metadata = %+v, want archived under batch %q", meta, mutation.ArchiveBatchID)
	}
	again := domain.SyncCatalogFootprint(synced, state)
	if m := again.EntityRegistry["entity:late"]; !m.Archived || m.ArchiveBatchID != mutation.ArchiveBatchID {
		t.Fatalf("later sync dropped archive metadata: %+v", m)
	}

	restored, _, err := domain.RestoreArchived(again, owner, domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindSpace, ID: "/dept",
	})
	if err != nil {
		t.Fatalf("restore space /dept: %v", err)
	}
	if m := restored.EntityRegistry["entity:late"]; !m.Archived {
		t.Fatalf("directory-only restore reactivated late entity: %+v", m)
	}
	if _, err := domain.ResolveEntityAccess(restored, owner, "/dept/team/unit", "entity:late"); !errors.Is(err, domain.ErrEntityNotFound) {
		t.Fatalf("late entity access after directory restore error = %v, want ErrEntityNotFound", err)
	}
}

func TestSlice044QC010_MutationRejectsManualArchiveTombstoneAndCommitsArchiveTombstone(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	state := gpState(t, "/other", gpLayer(), gpLedger("/other"))
	author := ev011HumanPrincipal()
	archiveID := domain.ArchiveTombstoneID("batch-mut", "claim-1")
	manual := domain.Tombstone{
		ID: archiveID, TargetKind: domain.TargetClaim, TargetID: "claim-1",
		Reason: "manual", Author: author,
	}
	if _, _, err := domain.ApplySpaceMutationV2(
		cat, nil, state, owner, "", "manual",
		domain.WriteMutation{Tombstones: []domain.Tombstone{manual}}, 0,
	); !errors.Is(err, domain.ErrInvalidTombstone) {
		t.Fatalf("WriteMutation manual archive-prefix tombstone error = %v, want ErrInvalidTombstone", err)
	}

	valid := domain.Tombstone{
		ID: archiveID, TargetKind: domain.TargetClaim, TargetID: "claim-1",
		Reason: "archived", Author: author, ArchiveBatchID: "batch-mut",
	}
	next, result, err := domain.ApplySpaceMutationV2(
		cat, nil, state, owner, "", "archive",
		domain.WriteMutation{ArchiveTombstones: []domain.Tombstone{valid}}, 0,
	)
	if err != nil {
		t.Fatalf("WriteMutation valid archive tombstone: %v", err)
	}
	if result.Outcome != domain.OutcomeCommitted || result.Revision == nil ||
		!slices.Contains(result.Revision.AddedTombstoneIDs, archiveID) {
		t.Fatalf("archive tombstone commit result = %+v, want committed revision adding %q", result, archiveID)
	}
	if stored, ok := next.Ledger.Tombstones[archiveID]; !ok || !domain.IsArchiveTombstone(stored) {
		t.Fatalf("archive tombstone missing or lacks provenance: %+v, present=%t", stored, ok)
	}
}
