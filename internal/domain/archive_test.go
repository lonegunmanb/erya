package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	archiveDeptEntity  = "entity:dept"
	archiveTeamEntity  = "entity:team"
	archiveUnitEntity  = "entity:unit"
	archiveOtherEntity = "entity:other"
)

func archiveFixture(t *testing.T) (domain.CatalogState, protocol.CallerPrincipal) {
	t.Helper()
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:archive-owner"}
	cat, err := domain.NewBootstrapCatalogState(owner.IdentityID)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/dept", "/dept/team", "/dept/team/unit", "/dept-sibling", "/other"} {
		// Each fence makes its governance grant independent from every ancestor.
		cat, err = domain.CreateSpace(cat, owner, path, nil, true)
		if err != nil {
			t.Fatalf("create %s: %v", path, err)
		}
		cat.Spaces[path].UserGrants[owner.IdentityID] = domain.PermAll
	}
	for id, path := range map[string]string{
		archiveDeptEntity: "/dept", archiveTeamEntity: "/dept/team", archiveUnitEntity: "/dept/team/unit",
		archiveOtherEntity: "/other", "entity:sibling": "/dept-sibling",
	} {
		cat.EntityRegistry[id] = domain.EntityMeta{EntityID: id, OwnerSpacePath: path, Visibility: domain.VisibilityPublic}
	}
	for _, link := range []domain.PeerLink{
		{LinkID: "link:outgoing", SourceSpacePath: "/dept/team/unit", SourceEntityID: archiveUnitEntity, TargetSpacePath: "/other", TargetEntityID: archiveOtherEntity},
		{LinkID: "link:incoming", SourceSpacePath: "/other", SourceEntityID: archiveOtherEntity, TargetSpacePath: "/dept", TargetEntityID: archiveDeptEntity},
		{LinkID: "link:unrelated", SourceSpacePath: "/other", SourceEntityID: archiveOtherEntity, TargetSpacePath: "/dept-sibling", TargetEntityID: "entity:sibling"},
	} {
		link.Status, link.Version = domain.PeerLinkActive, 1
		cat.PeerLinks[link.LinkID] = link
	}
	return cat.WithDerivedIndexes(), owner
}

func archiveDeptRequest() domain.ArchiveSpaceReq {
	return domain.ArchiveSpaceReq{SpacePath: "/dept", ConfirmPath: "/dept", Reason: "部門 retired"}
}

func archiveDept(t *testing.T, cat domain.CatalogState, owner protocol.CallerPrincipal) (domain.CatalogState, domain.ArchiveMutationResult) {
	t.Helper()
	next, result, err := domain.ArchiveSpace(cat, owner, archiveDeptRequest())
	if err != nil {
		t.Fatalf("archive /dept: %v", err)
	}
	return next, result
}

func TestArchiveDomain_CascadeArchiveAndTwoRestorePaths(t *testing.T) {
	t.Parallel()
	skipArchiveDomainPending(t)
	for _, tc := range []struct {
		name, destination string
		withParents       bool
	}{
		{name: "redirect", destination: "/other"},
		{name: "with_parents", destination: "/dept/team/unit", withParents: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cat, owner := archiveFixture(t)
			// Revoking a cross-space link is unilateral. The archiver may read the
			// other endpoint but cannot govern it.
			archiver := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:dept-manager"}
			for _, path := range []string{"/dept", "/dept/team", "/dept/team/unit"} {
				cat.Spaces[path].UserGrants[archiver.IdentityID] = domain.PermAll
			}
			cat.Spaces["/other"].UserGrants[archiver.IdentityID] = domain.PermRead
			before := archiveJSON(t, cat)
			archived, mutation := archiveDept(t, cat, archiver)
			if after := archiveJSON(t, cat); after != before {
				t.Fatal("archive mutated its input catalog")
			}
			assertCascadeArchive(t, archived, mutation, archiver)
			assertArchivedSpaceHidden(t, cat, archived, owner)

			req := domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, WithParents: tc.withParents}
			if !tc.withParents {
				req.ToSpacePath = tc.destination
			}
			restored, result, err := domain.RestoreArchived(archived, owner, req)
			if err != nil {
				t.Fatalf("restore %+v: %v", req, err)
			}
			assertArchiveEntityAccess(t, restored, owner, tc.destination, archiveUnitEntity, true)
			if meta := archiveEntityMetadata(t, restored, archiveUnitEntity); meta.Archived {
				t.Fatalf("restored entity is still marked archived: %+v", meta)
			}
			assertArchiveLinks(t, restored)
			assertArchiveLinks(t, archived)
			if stable := archiveEntityMetadata(t, archived, archiveUnitEntity); !stable.Archived {
				t.Fatal("restore changed the original archived snapshot")
			}
			for _, path := range []string{"/dept", "/dept/team", "/dept/team/unit"} {
				if node, ok := restored.Spaces[path]; !ok || node.Archived == tc.withParents {
					t.Errorf("restored Spaces[%q] = %+v, present=%t, want Archived=%t", path, node, ok, !tc.withParents)
				}
			}
			assertArchiveClaimScope(t, result, mutation.ArchiveBatchID, "/dept/team/unit", archiveUnitEntity)
		})
	}
}

func assertCascadeArchive(t *testing.T, cat domain.CatalogState, result domain.ArchiveMutationResult, actor protocol.CallerPrincipal) {
	t.Helper()
	paths := []string{"/dept", "/dept/team", "/dept/team/unit"}
	ids := []string{archiveDeptEntity, archiveTeamEntity, archiveUnitEntity}
	if result.ArchiveBatchID == "" || !slices.Equal(result.AffectedSpacePaths, paths) ||
		!slices.Equal(result.AffectedEntityIDs, ids) || !slices.Equal(result.RevokedLinkIDs, []string{"link:incoming", "link:outgoing"}) {
		t.Fatalf("cascade result = %+v, want spaces %v, entities %v and both incident links", result, paths, ids)
	}
	for i, path := range paths {
		node := cat.Spaces[path]
		mode := domain.ArchiveModeCascade
		if i == 0 {
			mode = domain.ArchiveModeDirect
		}
		if !node.Archived || node.ArchiveBatchID != result.ArchiveBatchID || node.ArchivedAtSeq == 0 ||
			node.ArchivedBy != actor.IdentityID || node.ArchiveMode != mode {
			t.Errorf("archive metadata for %s = %+v, want %s in batch %s by %s", path, node, mode, result.ArchiveBatchID, actor.IdentityID)
		}
		meta := archiveEntityMetadata(t, cat, ids[i])
		if !meta.Archived || meta.ArchiveBatchID != result.ArchiveBatchID || meta.ArchivedAtSeq == 0 ||
			meta.ArchivedBy != actor.IdentityID || meta.ArchiveMode != domain.ArchiveModeCascade {
			t.Errorf("archive metadata for %s = %+v, want CASCADE in batch %s by %s", ids[i], meta, result.ArchiveBatchID, actor.IdentityID)
		}
		assertArchiveClaimScope(t, result, result.ArchiveBatchID, path, ids[i])
	}
	assertArchiveLinks(t, cat)
}

func assertArchiveLinks(t *testing.T, cat domain.CatalogState) {
	t.Helper()
	for id, want := range map[string]domain.PeerLinkStatus{
		"link:incoming": domain.PeerLinkRevoked, "link:outgoing": domain.PeerLinkRevoked, "link:unrelated": domain.PeerLinkActive,
	} {
		if got := cat.PeerLinks[id].Status; got != want {
			t.Errorf("PeerLinks[%q].Status = %q, want %q", id, got, want)
		}
	}
}

func assertArchiveClaimScope(t *testing.T, result domain.ArchiveMutationResult, batchID, path string, entityIDs ...string) {
	t.Helper()
	var matches int
	for _, scope := range result.ClaimScopes {
		if scope.ArchiveBatchID == batchID && scope.SpacePath == path && slices.Equal(scope.EntityIDs, entityIDs) {
			matches++
		}
	}
	if matches != 1 {
		t.Errorf("claim scopes = %+v, want one scope for batch %q at %s with %v", result.ClaimScopes, batchID, path, entityIDs)
	}
}

// assertArchiveClaimScopesExact checks the orchestration handoff boundary: a
// restore must report precisely the original claim scope for the requested
// entity, without adding scopes for unrelated archived ancestors or siblings.
func assertArchiveClaimScopesExact(t *testing.T, result domain.ArchiveMutationResult, want []domain.ArchiveClaimScope) {
	t.Helper()
	if !slices.EqualFunc(result.ClaimScopes, want, func(got, expected domain.ArchiveClaimScope) bool {
		return got.ArchiveBatchID == expected.ArchiveBatchID &&
			got.SpacePath == expected.SpacePath &&
			slices.Equal(got.EntityIDs, expected.EntityIDs)
	}) {
		t.Errorf("claim scopes = %+v, want exactly %+v", result.ClaimScopes, want)
	}
}

func TestArchiveDomain_RootCannotArchiveOrConfirmMismatch(t *testing.T) {
	t.Parallel()
	skipArchiveDomainPending(t)
	for _, tc := range []struct {
		name string
		req  domain.ArchiveSpaceReq
		want error
	}{
		{"root", domain.ArchiveSpaceReq{SpacePath: "/", ConfirmPath: "/", Reason: "retired"}, domain.ErrRootCannotArchive},
		{"different_path", domain.ArchiveSpaceReq{SpacePath: "/dept", ConfirmPath: "/dept/team", Reason: "retired"}, domain.ErrInvalidInput},
		{"padded_confirmation", domain.ArchiveSpaceReq{SpacePath: "/dept", ConfirmPath: " /dept ", Reason: "retired"}, domain.ErrInvalidInput},
		{"missing_confirmation", domain.ArchiveSpaceReq{SpacePath: "/dept", Reason: "retired"}, domain.ErrInvalidInput},
		{"blank_reason", domain.ArchiveSpaceReq{SpacePath: "/dept", ConfirmPath: "/dept", Reason: " \t"}, domain.ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cat, owner := archiveFixture(t)
			before := archiveJSON(t, cat)
			next, _, err := domain.ArchiveSpace(cat, owner, tc.req)
			assertArchiveRejected(t, before, cat, next, err, tc.want)
		})
	}
}

func TestArchiveDomain_RestorePathConflict(t *testing.T) {
	t.Parallel()
	skipArchiveDomainPending(t)
	cat, owner := archiveFixture(t)
	archived, _ := archiveDept(t, cat, owner)
	mode := domain.AgentModeAutopilot
	occupied, err := domain.CreateSpace(archived, owner, "/dept", &mode, false)
	if err != nil {
		t.Fatalf("create a replacement at the archived path: %v", err)
	}
	if node, ok := occupied.Spaces["/dept"]; !ok || node.Archived || node.ExplicitAgentMode == nil || *node.ExplicitAgentMode != mode {
		t.Fatalf("missing active replacement: %+v", node)
	}
	before := archiveJSON(t, occupied)
	result, _, err := domain.RestoreArchived(occupied, owner, domain.RestoreArchivedReq{Kind: domain.ArchiveKindSpace, ID: "/dept"})
	assertArchiveRejected(t, before, occupied, result, err, domain.ErrPathConflict)
}

func TestArchiveDomain_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pending bool
		run     func(*testing.T)
	}{
		{"archive_requires_governance_on_target_and_active_descendants", true, testArchiveCascadeGovernance},
		{"cascade_keeps_previously_archived_fenced_descendant", true, testArchiveCascadeSkipsArchivedDescendant},
		{"restore_with_parents_checks_every_archived_ancestor_and_active_parent", true, testArchiveRestoreParentsGovernance},
		{"restore_with_parents_stops_at_requested_entity_and_required_ancestors", true, testArchiveRestoreParentsScope},
		{"restore_redirect_checks_both_endpoints", true, testArchiveRedirectGovernance},
		{"agent_cannot_archive_or_restore", true, testArchiveAgent},
		{"archived_space_cannot_leak_through_active_views", true, testArchivedSpaceHidden},
		{"archived_evidence_cannot_authorize_opaque_reference", true, testArchivedEvidenceHidden},
		{"archive_listing_requires_governance_on_each_row", true, testArchiveListingGovernance},
		{"direct_entity_archive_and_original_path_restore_keep_link_revoked", true, testArchiveDirectRoundTrip},
		{"direct_archive_and_original_path_restore_require_governance", true, testArchiveDirectGovernance},
		{"orphan_restore_is_rejected", true, testArchiveOrphanRestore},
		{"mixed_owner_batch_is_atomic", true, testArchiveMixedOwnerBatch},
		{"archive_tombstone_prefix_isolation", false, testArchiveTombstonePrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pending {
				skipArchiveDomainPending(t)
			}
			tc.run(t)
		})
	}
}

// Remove this marker once the archive mutations and active-view filters land.
func skipArchiveDomainPending(t *testing.T) {
	t.Helper()
	t.Skip("pending implementation in next worker")
}

func testArchiveCascadeGovernance(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"/dept", "/dept/team", "/dept/team/unit"} {
		t.Run(strings.TrimPrefix(missing, "/"), func(t *testing.T) {
			t.Parallel()
			cat, owner := archiveFixture(t)
			cat.Spaces[missing].UserGrants[owner.IdentityID] = domain.PermRead | domain.PermWrite
			before := archiveJSON(t, cat)
			next, _, err := domain.ArchiveSpace(cat, owner, archiveDeptRequest())
			assertArchiveRejected(t, before, cat, next, err, domain.ErrPermissionDenied)
		})
	}
}

func testArchiveCascadeSkipsArchivedDescendant(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	childReq := domain.ArchiveSpaceReq{SpacePath: "/dept/team/unit", ConfirmPath: "/dept/team/unit", Reason: "unit retired"}
	staged, first, err := domain.ArchiveSpace(cat, owner, childReq)
	if err != nil {
		t.Fatalf("archive fenced descendant: %v", err)
	}
	manager := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:dept-manager"}
	for _, path := range []string{"/dept", "/dept/team"} {
		staged.Spaces[path].UserGrants[manager.IdentityID] = domain.PermGovern
	}
	archived, second := archiveDept(t, staged, manager)
	if !slices.Equal(second.AffectedSpacePaths, []string{"/dept", "/dept/team"}) {
		t.Errorf("second archive affected paths = %v", second.AffectedSpacePaths)
	}
	if child := archived.Spaces[childReq.SpacePath]; !child.Archived || child.ArchiveBatchID != first.ArchiveBatchID {
		t.Errorf("previously archived descendant = %+v, want original batch %q", child, first.ArchiveBatchID)
	}
}

func testArchiveRestoreParentsGovernance(t *testing.T) {
	t.Parallel()
	req := domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, WithParents: true}
	assertArchiveRestoreGovernance(t, archiveDeptRequest(), req, []string{"/", "/dept", "/dept/team", "/dept/team/unit"})
	// When archiving only the nested subtree, /dept is the nearest active
	// parent. A root-only permission check would miss that boundary.
	archiveTeam := domain.ArchiveSpaceReq{SpacePath: "/dept/team", ConfirmPath: "/dept/team", Reason: "team retired"}
	assertArchiveRestoreGovernance(t, archiveTeam, req, []string{"/dept", "/dept/team", "/dept/team/unit"})
}

func testArchiveRestoreParentsScope(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	const sibling = "/dept/team/sibling"
	cat, err := domain.CreateSpace(cat, owner, sibling, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	archived, archiveResult, err := domain.ArchiveSpace(cat, owner, domain.ArchiveSpaceReq{
		SpacePath: "/dept/team", ConfirmPath: "/dept/team", Reason: "team retired",
	})
	if err != nil {
		t.Fatal(err)
	}
	if archiveResult.ArchiveBatchID == "" {
		t.Fatal("archive result has no batch ID")
	}
	operator := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:restore-operator"}
	wantPaths := []string{"/dept/team", "/dept/team/unit"}
	for _, path := range []string{"/dept", wantPaths[0], wantPaths[1]} {
		archived.Spaces[path].UserGrants[operator.IdentityID] = domain.PermGovern
	}
	restored, result, err := domain.RestoreArchived(archived, operator, domain.RestoreArchivedReq{
		Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, WithParents: true,
	})
	if err != nil {
		t.Fatalf("restore with governance on the archived chain and nearest active parent: %v", err)
	}
	if !slices.Equal(result.AffectedSpacePaths, wantPaths) || !slices.Equal(result.AffectedEntityIDs, []string{archiveUnitEntity}) {
		t.Errorf("restore result = %+v, want only %v and %q", result, wantPaths, archiveUnitEntity)
	}
	for _, path := range wantPaths {
		if node, ok := restored.Spaces[path]; !ok || node.Archived {
			t.Errorf("required ancestor %s = %+v, present=%t, want active", path, node, ok)
		}
	}
	if !restored.Spaces[sibling].Archived || !archiveEntityMetadata(t, restored, archiveTeamEntity).Archived {
		t.Error("restore changed the archived sibling space or unrelated archived entity")
	}
	assertArchiveEntityAccess(t, restored, owner, "/dept/team/unit", archiveUnitEntity, true)
	assertArchiveClaimScopesExact(t, result, []domain.ArchiveClaimScope{{
		ArchiveBatchID: archiveResult.ArchiveBatchID,
		SpacePath:      "/dept/team/unit",
		EntityIDs:      []string{archiveUnitEntity},
	}})
}

func testArchiveRedirectGovernance(t *testing.T) {
	t.Parallel()
	req := domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, ToSpacePath: "/other"}
	assertArchiveRestoreGovernance(t, archiveDeptRequest(), req, []string{"/dept/team/unit", "/other"})
}

func assertArchiveRestoreGovernance(t *testing.T, archiveReq domain.ArchiveSpaceReq, req domain.RestoreArchivedReq, required []string) {
	t.Helper()
	for _, missing := range required {
		name := strings.TrimPrefix(archiveReq.SpacePath, "/") + "/missing" + missing
		if missing == "/" {
			name += "root_active_parent"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cat, owner := archiveFixture(t)
			archived, _, err := domain.ArchiveSpace(cat, owner, archiveReq)
			if err != nil {
				t.Fatalf("archive %s: %v", archiveReq.SpacePath, err)
			}
			// Grant another human each required permission except the selected one.
			// Read and write alone must never count as authority to restore.
			caller := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:restore-operator"}
			for _, path := range required {
				mask := domain.PermAll
				if path == missing {
					mask = domain.PermRead | domain.PermWrite
				}
				archived.Spaces[path].UserGrants[caller.IdentityID] = mask
			}
			before := archiveJSON(t, archived)
			next, _, err := domain.RestoreArchived(archived, caller, req)
			assertArchiveRejected(t, before, archived, next, err, domain.ErrPermissionDenied)
		})
	}
}

func testArchiveAgent(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	bot := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: "agent:archive-bot", OnBehalfOfUser: owner.IdentityID}
	cat.AgentCeilings[bot.IdentityID] = domain.AgentCeiling{AgentID: bot.IdentityID, MaxPerm: domain.PermAll, AllowedPrefixes: []string{"/"}}
	before := archiveJSON(t, cat)
	next, _, err := domain.ArchiveSpace(cat, bot, archiveDeptRequest())
	assertArchiveRejected(t, before, cat, next, err, domain.ErrGovernanceHumanOnly)
	next, _, err = domain.ArchiveEntities(cat, bot, domain.ArchiveEntitiesReq{SpacePath: "/dept", EntityIDs: []string{archiveDeptEntity}, Reason: "retired"})
	assertArchiveRejected(t, before, cat, next, err, domain.ErrGovernanceHumanOnly)
	archived, _ := archiveDept(t, cat, owner)
	before = archiveJSON(t, archived)
	next, _, err = domain.RestoreArchived(archived, bot, domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, ToSpacePath: "/other"})
	assertArchiveRejected(t, before, archived, next, err, domain.ErrGovernanceHumanOnly)
}

func testArchivedSpaceHidden(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	// Seed persisted space flags directly so this test isolates read-side filters.
	archived := cat.Clone()
	for _, path := range []string{"/dept", "/dept/team", "/dept/team/unit"} {
		node := archived.Spaces[path]
		node.Archived = true
		archived.Spaces[path] = node
	}
	assertArchivedSpaceHidden(t, cat, archived, owner)
}

func assertArchivedSpaceHidden(t *testing.T, before, archived domain.CatalogState, owner protocol.CallerPrincipal) {
	t.Helper()
	for _, check := range []struct {
		viewer, origin string
		wantAfter      bool
	}{
		{"/other", "/dept", false},
		{"/dept/team/unit", "/other", false},
		{"/other", "/dept-sibling", true},
	} {
		if got, err := domain.CanCallerReadObject(before, owner, check.viewer, check.origin, domain.VisibilityPublic); err != nil || !got {
			t.Fatalf("before archive: %s reading %s = %t, %v", check.viewer, check.origin, got, err)
		}
		got, err := domain.CanCallerReadObject(archived, owner, check.viewer, check.origin, domain.VisibilityPublic)
		if got != check.wantAfter || (check.wantAfter && err != nil) {
			t.Errorf("after archive: %s reading %s = %t, %v, want %t", check.viewer, check.origin, got, err, check.wantAfter)
		}
	}
	allowed, denied, err := domain.AllowedSearchScope(archived, owner)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{"/dept": false, "/dept/team": false, "/dept/team/unit": false, "/dept-sibling": true, "/other": true} {
		if got := domain.MatchSearchScope(path, allowed, denied); got != want {
			t.Errorf("search matching %s = %t, want %t (allowed=%v, denied=%v)", path, got, want, allowed, denied)
		}
	}
	assertArchiveEntityAccess(t, archived, owner, "/other", archiveUnitEntity, false)
	assertArchiveEntityAccess(t, archived, owner, "/other", archiveOtherEntity, true)
}

func testArchivedEvidenceHidden(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	const targetID = "entity:sibling"
	target := cat.EntityRegistry[targetID]
	target.Visibility = domain.VisibilityPrivate
	cat.EntityRegistry[targetID] = target
	delete(cat.PeerLinks, "link:unrelated") // The fact is the only evidence connecting these entities.
	cat.EntityFactIndex[archiveOtherEntity] = []domain.FactLocator{{
		OriginSpacePath: "/dept", ClaimID: "claim:only-evidence", EntityArgIDs: []string{archiveOtherEntity, targetID},
	}}
	before, err := domain.ResolveEntityAccess(cat, owner, "/other", targetID, archiveOtherEntity)
	if err != nil || !before.Opaque || before.Stub == nil || before.Entity != nil {
		t.Fatalf("active evidence should authorize only an opaque stub, got %+v, %v", before, err)
	}

	archived := cat.Clone()
	origin := archived.Spaces["/dept"]
	origin.Archived = true
	archived.Spaces["/dept"] = origin
	// Both endpoints and the indexed fact stay in the catalog.
	if after, err := domain.ResolveEntityAccess(archived, owner, "/other", targetID, archiveOtherEntity); after != (domain.EntityAccess{}) {
		t.Fatalf("archived evidence exposed entity access %+v, %v", after, err)
	}
}

func testArchiveListingGovernance(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	const path = "/dept/team/unit"
	const batchID = "batch-listing"
	const seq = 12
	reader := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:archive-reader"}
	cat.Spaces["/dept/team"].UserGrants[reader.IdentityID] = domain.PermAll
	node := cat.Spaces[path]
	node.UserGrants[reader.IdentityID] = domain.PermRead
	node.Archived, node.ArchivedAtSeq = true, seq
	node.ArchivedBy, node.ArchiveBatchID, node.ArchiveMode = owner.IdentityID, batchID, domain.ArchiveModeDirect
	cat.Spaces[path] = node
	// Seed persisted metadata to test the listing independently of archive mutations.
	entity := cat.EntityRegistry[archiveUnitEntity]
	if err := json.Unmarshal([]byte(`{"archived":true,"archived_at_seq":12,"archived_by":"user:archive-owner","archive_batch_id":"batch-listing","archive_mode":"CASCADE"}`), &entity); err != nil {
		t.Fatal(err)
	}
	cat.EntityRegistry[archiveUnitEntity] = entity

	rows, err := domain.QueryArchivedCatalogItems(cat, owner, domain.ArchiveKindAll)
	if err != nil || len(rows) != 2 {
		t.Fatalf("governor archive listing = %+v, %v, want one space and one entity", rows, err)
	}
	want := map[domain.ArchiveKind]domain.ArchivedCatalogItem{
		domain.ArchiveKindSpace:  {Kind: domain.ArchiveKindSpace, ID: path, SpacePath: path, ArchivedAtSeq: seq, ArchiveMode: domain.ArchiveModeDirect},
		domain.ArchiveKindEntity: {Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, SpacePath: path, ArchivedAtSeq: seq, ArchiveMode: domain.ArchiveModeCascade},
	}
	for _, row := range rows {
		expected, ok := want[row.Kind]
		delete(want, row.Kind)
		expected.Label = row.Label // Display labels are optional.
		expected.ArchivedBy, expected.ArchiveBatchID = owner.IdentityID, batchID
		if !ok || row != expected {
			t.Errorf("governor archive listing row = %+v, want %+v", row, expected)
		}
	}
	rows, err = domain.QueryArchivedCatalogItems(cat, reader, domain.ArchiveKindAll)
	if err != nil || len(rows) != 0 {
		t.Errorf("archive listing for reader lacking governance at the vault = %+v, %v, want no rows", rows, err)
	}
}

func testArchiveDirectRoundTrip(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	ids := []string{archiveDeptEntity, "entity:" + strings.Repeat("a", 180), "entity:" + strings.Repeat("b", 180), "entity:" + strings.Repeat("界", 64)}
	for _, id := range ids[1:] {
		cat.EntityRegistry[id] = domain.EntityMeta{EntityID: id, OwnerSpacePath: "/dept", Visibility: domain.VisibilityPublic}
	}
	slices.Sort(ids)
	// A surviving visible fact must not disclose an archived entity as an opaque stub.
	cat.EntityFactIndex[archiveOtherEntity] = []domain.FactLocator{{
		OriginSpacePath: "/other", ClaimID: "claim:reference", EntityArgIDs: []string{archiveOtherEntity, archiveDeptEntity},
	}}
	requested := slices.Clone(ids)
	slices.Reverse(requested)
	const incidentLink = "link:incoming"
	if cat.PeerLinks[incidentLink].Status != domain.PeerLinkActive {
		t.Fatal("direct archive requires an active incident link")
	}
	archived, result, err := domain.ArchiveEntities(cat, owner, domain.ArchiveEntitiesReq{
		SpacePath: "/dept", EntityIDs: requested, Reason: "retired",
	})
	if err != nil {
		t.Fatal(err)
	}
	if link, ok := archived.PeerLinks[incidentLink]; !ok || link.Status != domain.PeerLinkRevoked {
		t.Fatalf("incident link immediately after direct archive = %q, present=%t, want REVOKED", link.Status, ok)
	}
	if result.ArchiveBatchID == "" || !slices.Equal(result.AffectedEntityIDs, ids) ||
		!slices.Equal(result.RevokedLinkIDs, []string{incidentLink}) || archived.Spaces["/dept"].Archived {
		t.Fatalf("direct archive changed its space or lost batch entries: %+v", result)
	}
	assertArchiveClaimScope(t, result, result.ArchiveBatchID, "/dept", ids...)
	for _, id := range ids {
		meta := archiveEntityMetadata(t, archived, id)
		if !meta.Archived || meta.ArchiveMode != domain.ArchiveModeDirect || meta.ArchiveBatchID != result.ArchiveBatchID ||
			meta.ArchivedAtSeq == 0 || meta.ArchivedBy != owner.IdentityID {
			t.Errorf("direct archive metadata for %q = %+v", id, meta)
		}
		assertArchiveEntityAccess(t, archived, owner, "/dept", id, false)
	}
	if access, _ := domain.ResolveEntityAccess(archived, owner, "/other", archiveDeptEntity, archiveOtherEntity); access != (domain.EntityAccess{}) {
		t.Fatalf("archived entity exposed through a stale fact: %+v", access)
	}
	assertArchiveEntityAccess(t, archived, owner, "/dept/team", archiveTeamEntity, true)

	restored, _, err := domain.RestoreArchived(archived, owner, domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveDeptEntity})
	if err != nil {
		t.Fatal(err)
	}
	assertArchiveEntityAccess(t, restored, owner, "/dept", archiveDeptEntity, true)
	if got := restored.PeerLinks[incidentLink].Status; got != domain.PeerLinkRevoked {
		t.Errorf("direct restore changed revoked link status to %s", got)
	}
}

func testArchiveDirectGovernance(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	caller := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:archive-editor"}
	cat.Spaces["/dept"].UserGrants[caller.IdentityID] = domain.PermRead | domain.PermWrite
	archiveReq := domain.ArchiveEntitiesReq{SpacePath: "/dept", EntityIDs: []string{archiveDeptEntity}, Reason: "retired"}
	before := archiveJSON(t, cat)
	next, _, err := domain.ArchiveEntities(cat, caller, archiveReq)
	assertArchiveRejected(t, before, cat, next, err, domain.ErrPermissionDenied)

	archived, _, err := domain.ArchiveEntities(cat, owner, archiveReq)
	if err != nil {
		t.Fatal(err)
	}
	before = archiveJSON(t, archived)
	next, _, err = domain.RestoreArchived(archived, caller, domain.RestoreArchivedReq{Kind: domain.ArchiveKindEntity, ID: archiveDeptEntity})
	assertArchiveRejected(t, before, archived, next, err, domain.ErrPermissionDenied)
}

func testArchiveOrphanRestore(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	archived, _ := archiveDept(t, cat, owner)
	before := archiveJSON(t, archived)
	for _, to := range []string{"", "/dept"} {
		next, _, err := domain.RestoreArchived(archived, owner, domain.RestoreArchivedReq{
			Kind: domain.ArchiveKindEntity, ID: archiveUnitEntity, ToSpacePath: to,
		})
		assertArchiveRejected(t, before, archived, next, err, nil)
	}
}

func testArchiveMixedOwnerBatch(t *testing.T) {
	t.Parallel()
	cat, owner := archiveFixture(t)
	before := archiveJSON(t, cat)
	next, _, err := domain.ArchiveEntities(cat, owner, domain.ArchiveEntitiesReq{
		SpacePath: "/dept", EntityIDs: []string{archiveDeptEntity, archiveOtherEntity}, Reason: "retired",
	})
	assertArchiveRejected(t, before, cat, next, err, nil)
}

func testArchiveTombstonePrefix(t *testing.T) {
	t.Parallel()
	for _, claimID := range []string{"claim-1", " claim-1 ", "../claim", "a/b?#%", "", " ", "声明-一"} {
		if got, want := domain.ArchiveTombstoneID("batch1", claimID), "tb-archive-batch1-"+claimID; got != want {
			t.Errorf("ArchiveTombstoneID(batch1, %q) = %q, want %q", claimID, got, want)
		}
	}
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{domain.ArchiveTombstoneID("batch1", "claim-1"), true},
		{domain.ArchiveTombstoneID("batch10", "claim-1"), false},
		{"tb-manual-claim-1", false},
		{"tb-manual-tb-archive-batch1-claim-1", false},
		{"tb-restore-batch1-claim-1", false},
	} {
		if got := strings.HasPrefix(tc.id, "tb-archive-batch1-"); got != tc.want {
			t.Errorf("batch1 prefix on %q = %t, want %t", tc.id, got, tc.want)
		}
	}
}

func assertArchiveEntityAccess(t *testing.T, cat domain.CatalogState, owner protocol.CallerPrincipal, path, id string, visible bool) {
	t.Helper()
	got, err := domain.ResolveEntityAccess(cat, owner, path, id)
	if visible {
		if err != nil || got.Opaque || got.Stub != nil || got.Entity == nil || got.Entity.EntityID != id || got.Entity.OwnerSpacePath != path {
			t.Errorf("ResolveEntityAccess(%s, %q) = %+v, %v, want visible entity owned by %s", path, id, got, err, path)
		}
	} else if got != (domain.EntityAccess{}) {
		t.Errorf("ResolveEntityAccess(%s, %q) = %+v, %v, want no entity or opaque stub", path, id, got, err)
	}
}

type archiveEntityWireMetadata struct {
	domain.ArchivedCatalogItem
	Archived bool `json:"archived"`
}

func archiveEntityMetadata(t *testing.T, cat domain.CatalogState, id string) archiveEntityWireMetadata {
	t.Helper()
	meta, ok := cat.EntityRegistry[id]
	if !ok {
		t.Fatalf("entity %q was physically removed", id)
	}
	var wire archiveEntityWireMetadata
	if err := json.Unmarshal([]byte(archiveJSON(t, meta)), &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

func archiveJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func assertArchiveRejected(t *testing.T, before string, input, next domain.CatalogState, err, want error) {
	t.Helper()
	if err == nil || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("archive mutation error = %v, want rejection matching %v", err, want)
	}
	if archiveJSON(t, input) != before || archiveJSON(t, next) != before {
		t.Fatal("rejected archive mutation changed catalog state")
	}
}
