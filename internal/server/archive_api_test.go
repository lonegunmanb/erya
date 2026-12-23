package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	archiveSpaceRoute  = "/api/v1/spaces/archive"
	archiveEntityRoute = "/api/v1/entities/archive"
	archiveBinRoute    = "/api/v1/archive-bin"
	archiveRestore     = archiveBinRoute + "/restore"
)

func TestArchiveAPI_SpaceAndEntityArchiveRestore_PreservesManualTombstones(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		flag *bool
	}{
		{"restore_claims", new(true)},
		{"keep_claims_withdrawn", new(false)},
		{"flag_omitted", nil},
	} {
		t.Run(tc.name, func(t *testing.T) { archiveEntityRoundTrip(t, tc.flag) })
	}
	t.Run("directory_cascade_across_ledgers", archiveSpaceRoundTrip)
}

func archiveEntityRoundTrip(t *testing.T, flag *bool) {
	t.Helper()
	const src, dst, entity, other, linkID = "/archive-source", "/archive-peer", "person:archive-subject", "person:archive-peer", "link:archive"
	const c1, c2, c3, siblingClaim = "claim-archive-manual", "claim-archive-live", "claim-archive-previous", "claim-sibling-stays-live"
	const foreignBatch = "archive-previous"
	foreignID := "tb-archive-" + foreignBatch + "-" + c3
	api := newStage6API(t, archiveStaleProjection{hits: []search.SearchHit{archiveSearchHit(src, entity)}})
	stage6Setup(t, api, src, dst)
	stage6Flag(t, api, src, "archive-manual", entity, domain.PolarityPositive)
	archiveAddClaims(t, api, src, entity, c2, c3)
	stage6Retract(t, api, src, domain.TargetClaim, c1)
	v2ApplyMutation(t, api, adminHeaders(), src, "prior archive withdrawal", domain.WriteMutation{
		ArchiveTombstones: []domain.Tombstone{{ID: foreignID, TargetKind: domain.TargetClaim, TargetID: c3,
			ArchiveBatchID: foreignBatch, Author: adminPrincipal, Reason: "previous archive"}},
	}, http.StatusOK)
	stage6Flag(t, api, src, "sibling-stays-live", "person:archive-sibling", domain.PolarityPositive)
	stage6Flag(t, api, dst, "archive-peer", other, domain.PolarityPositive)
	stage6Public(t, api, dst, other)
	archiveLink(t, api, linkID, src, entity, dst, other, c2)

	baseline := archiveLedger(t, api, src)
	archiveClaimActivity(t, baseline, map[string]bool{c1: false, c2: true, c3: false, siblingClaim: true})
	archiveAssertSearch(t, api, entity)
	eval := v2EvalReq("ROOTS", src, []string{entity}, nil)
	stage6AssertGrounded(t, stage6Snapshot(t, v2Eval(t, api, adminHeaders(), eval, http.StatusOK)),
		`flagged("person:archive-subject")`, domain.StatusSupported, "obs-"+c2)

	body := archiveEntitiesBody(src, entity)
	archiveWriteOK(t, api, archiveEntityRoute, body)
	cat := archiveCatalog(t, api)
	batch := cat.EntityRegistry[entity].ArchiveBatchID
	if !cat.EntityRegistry[entity].Archived || batch == "" || cat.Spaces[src].Archived {
		t.Fatalf("direct entity archive did not leave its owner space active: %+v", cat.EntityRegistry[entity])
	}
	if cat.PeerLinks[linkID].Status != domain.PeerLinkRevoked {
		t.Fatalf("incident link status after archive = %s", cat.PeerLinks[linkID].Status)
	}
	archivedState := archiveSpaceState(t, api, src)
	archived := archivedState.Ledger
	tombID := archiveAssertTombstone(t, baseline, archived, batch, c2)
	archiveClaimActivity(t, archived, map[string]bool{c1: false, c2: false, c3: false, siblingClaim: true})

	// Simulate a retry after the first response is lost. Slice 044 can reject an
	// already archived entity, but the retry must not change the batch or ledger.
	status, raw := api.do(t, http.MethodPost, archiveEntityRoute, adminHeaders(), body)
	if (status < 200 || status >= 300) && status != http.StatusBadRequest && status != http.StatusConflict {
		t.Fatalf("archive retry: HTTP %d: %s", status, raw)
	}
	waitEventsOutboxDrained(t, api)
	if meta := archiveCatalog(t, api).EntityRegistry[entity]; meta.ArchiveBatchID != batch || !meta.Archived {
		t.Fatalf("archive replay changed the batch: %+v", meta)
	}
	if replay := archiveSpaceState(t, api, src); !reflect.DeepEqual(replay.Ledger, archived) || replay.NextRevID != archivedState.NextRevID {
		t.Fatal("archive replay changed the committed ledger or added a revision")
	}
	archiveAssertSearch(t, api)
	status, raw = api.do(t, http.MethodPost, "/api/v1/eval", adminHeaders(), eval)
	assertAPIError(t, status, http.StatusNotFound, "ENTITY_NOT_FOUND", raw)

	restore := map[string]any{"kind": "ENTITY", "id": entity}
	if flag != nil {
		restore["restore_local_claims"] = *flag
	}
	archiveWriteOK(t, api, archiveRestore, restore)
	cat = archiveCatalog(t, api)
	if meta, ok := cat.EntityRegistry[entity]; !ok || meta.Archived || meta.OwnerSpacePath != src {
		t.Fatalf("entity was not restored in place: %+v (present=%t)", meta, ok)
	}
	if cat.PeerLinks[linkID].Status != domain.PeerLinkRevoked {
		t.Fatalf("restore changed revoked link status to %s", cat.PeerLinks[linkID].Status)
	}
	ledger := archiveLedger(t, api, src)
	restoreClaims := flag != nil && *flag
	archiveClaimActivity(t, ledger, map[string]bool{c1: false, c2: restoreClaims, c3: false, siblingClaim: true})
	if restoreClaims {
		archiveAssertRetraction(t, archived, ledger, tombID)
	} else if !reflect.DeepEqual(ledger, archived) {
		t.Fatal("restore without restore_local_claims changed the ledger")
	}
	archiveAssertSearch(t, api, entity)
}

func archiveSpaceRoundTrip(t *testing.T) {
	t.Helper()
	const parent, child = "/archive-dept", "/archive-dept/team"
	const parentEntity, childEntity = "person:archive-dept", "person:archive-team"
	const parentClaim, childClaim = "claim-archive-dept", "claim-archive-team"
	api := newStage6API(t, nil)
	stage6Setup(t, api, parent, child)
	stage6Flag(t, api, parent, "archive-dept", parentEntity, domain.PolarityPositive)
	stage6Flag(t, api, child, "archive-team", childEntity, domain.PolarityPositive)
	parentBefore, childBefore := archiveLedger(t, api, parent), archiveLedger(t, api, child)
	archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(parent))
	cat := archiveCatalog(t, api)
	batch := cat.Spaces[parent].ArchiveBatchID
	if batch == "" || !cat.Spaces[parent].Archived || !cat.Spaces[child].Archived || cat.Spaces[child].ArchiveBatchID != batch ||
		!cat.EntityRegistry[parentEntity].Archived || !cat.EntityRegistry[childEntity].Archived {
		t.Fatal("directory archive did not cascade its batch through the subtree")
	}
	parentArchived, childArchived := archiveLedger(t, api, parent), archiveLedger(t, api, child)
	archiveAssertTombstone(t, parentBefore, parentArchived, batch, parentClaim)
	childTomb := archiveAssertTombstone(t, childBefore, childArchived, batch, childClaim)
	archiveClaimActivity(t, parentArchived, map[string]bool{parentClaim: false})
	archiveClaimActivity(t, childArchived, map[string]bool{childClaim: false})

	// Restoring a SPACE clears that directory record. Its cascaded ENTITY records
	// have their own restore operations and retain their original ledger batch.
	archiveWriteOK(t, api, archiveRestore, server.RestoreArchivedHTTPReq{Kind: domain.ArchiveKindSpace, ID: parent})
	cat = archiveCatalog(t, api)
	if cat.Spaces[parent].Archived || !cat.Spaces[child].Archived || !cat.EntityRegistry[parentEntity].Archived {
		t.Fatal("directory restore changed a separately archived child or entity")
	}
	archiveWriteOK(t, api, archiveRestore, server.RestoreArchivedHTTPReq{
		Kind: domain.ArchiveKindEntity, ID: childEntity, WithParents: true, RestoreLocalClaims: true,
	})
	cat = archiveCatalog(t, api)
	if cat.Spaces[child].Archived || cat.EntityRegistry[childEntity].Archived || !cat.EntityRegistry[parentEntity].Archived {
		t.Fatal("entity restore with parents did not isolate the requested entity and its ancestor chain")
	}
	childRestored := archiveLedger(t, api, child)
	archiveClaimActivity(t, childRestored, map[string]bool{childClaim: true})
	archiveAssertRetraction(t, childArchived, childRestored, childTomb)
	if got := archiveLedger(t, api, parent); !reflect.DeepEqual(got, parentArchived) {
		t.Fatal("restoring the child also changed the parent's archived ledger")
	}
}

func TestArchiveAPI_KindClaimBoundedScanAndCLI(t *testing.T) {
	t.Parallel()
	const path, entity, limit = "/archive-pages", "person:archive-pages", 10
	api := newStage6API(t, nil)
	stage6Setup(t, api, path)
	stage6Flag(t, api, path, "archive-pages", entity, domain.PolarityPositive)

	var claims []string
	var tombstones []domain.Tombstone
	withdrawn := make(map[string]bool)
	// Active rows sort before and among the withdrawn rows, so the first actor
	// page cannot satisfy the HTTP limit. There are more withdrawn rows than fit.
	for i := range 2*limit + 2 {
		id := fmt.Sprintf("claim-%02d-archive-pages-measurement", i)
		claims = append(claims, id)
		if i%2 == 1 {
			withdrawn[id] = true
			tombstones = append(tombstones, domain.Tombstone{
				ID: "manual-" + id, TargetKind: domain.TargetClaim, TargetID: id, Author: adminPrincipal, Reason: "source withdrawn",
			})
		}
	}
	archiveAddClaims(t, api, path, entity, claims...)
	v2ApplyMutation(t, api, adminHeaders(), path, "withdraw alternate claims", domain.WriteMutation{Tombstones: tombstones}, http.StatusOK)

	for _, tc := range []struct {
		kind  string
		limit int
	}{{"CLAIM", limit}, {"ALL", limit}, {"CLAIM", 1}, {"CLAIM", limit + 1}} {
		t.Run(fmt.Sprintf("%s_limit_%d", tc.kind, tc.limit), func(t *testing.T) {
			spy := archiveScanInvoker{ActorInvoker: api.cluster.Invoker(), path: path}
			srv, err := server.NewServer(&spy, server.Options{})
			if err != nil {
				t.Fatal(err)
			}
			query := fmt.Sprintf("%s?kind=%s&limit=%d", archiveBinRoute, tc.kind, tc.limit)
			status, raw := stage6Record(t, srv.Handler(), http.MethodGet, query, adminHeaders(), nil)
			if status != http.StatusOK {
				t.Fatalf("GET %s: HTTP %d: %s", query, status, raw)
			}
			items := stage6Decode[server.ArchiveBinResp](t, raw).Items
			if len(items) != tc.limit || (tc.limit >= limit && len(raw) <= 512) {
				t.Fatalf("GET %s returned %d rows (%d bytes), want %d: %s", query, len(items), len(raw), tc.limit, raw)
			}
			seen := make(map[string]bool)
			for _, row := range items {
				if row.Kind != domain.ArchiveKindClaim || row.SpacePath != path || !withdrawn[row.ID] || seen[row.ID] {
					t.Fatalf("unexpected or duplicate archived claim: %+v", row)
				}
				seen[row.ID] = true
			}
			spy.assertPages(t, tc.limit, seen)
		})
	}
}

// Capture only calls made by the HTTP handler; fixture writes and diagnostics
// use the underlying cluster directly. The real actor supplies continuation.
type archiveScanInvoker struct {
	relay.ActorInvoker
	path       string
	mu         sync.Mutex
	queries    int
	rawQueries []string
	calls      []archiveScanCall
}

type archiveScanCall struct {
	req  space.QuerySpaceReq
	resp space.QuerySpaceResp
}

func (s *archiveScanInvoker) InvokeActor(ctx context.Context, actorType, id, method string, payload []byte) ([]byte, error) {
	if actorType != "SpaceActor" || method != "QuerySpace" {
		return s.ActorInvoker.InvokeActor(ctx, actorType, id, method, payload)
	}
	var call archiveScanCall
	if err := json.Unmarshal(payload, &call.req); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if call.req.Kind == space.QueryRawState {
		s.rawQueries = append(s.rawQueries, id)
		s.mu.Unlock()
		return nil, fmt.Errorf("unbounded RAW_STATE read for %s", id)
	}
	if id == s.path {
		s.queries++
		if s.queries > 32 {
			s.mu.Unlock()
			return nil, fmt.Errorf("archive scan did not finish at offset %d", call.req.Offset)
		}
	}
	s.mu.Unlock()
	raw, err := s.ActorInvoker.InvokeActor(ctx, actorType, id, method, payload)
	if err != nil || id != s.path {
		return raw, err
	}
	if err := json.Unmarshal(raw, &call.resp); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	return raw, nil
}

func (s *archiveScanInvoker) assertPages(t *testing.T, limit int, returned map[string]bool) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rawQueries) != 0 || s.queries != len(s.calls) {
		t.Fatalf("claim scan attempted unbounded queries for %v or failed queries to %s (%d attempts, %d replies)", s.rawQueries, s.path, s.queries, len(s.calls))
	}
	if len(s.calls) < 2 {
		t.Fatalf("mixed rows require continuation, got %d queries to %s", len(s.calls), s.path)
	}
	offset := 0
	seen := make(map[string]bool)
	for i, call := range s.calls {
		if call.req.Kind != space.QueryEntitySlice || !call.req.IncludeTombstonedClaims || call.req.MaxRows != limit || call.req.Offset != offset {
			t.Fatalf("page %d query = %+v, want ENTITY_SLICE with tombstoned claims, max_rows=%d, offset=%d", i, call.req, limit, offset)
		}
		for _, id := range call.resp.TombstonedClaims {
			seen[id] = true
		}
		if i+1 < len(s.calls) && (!call.resp.HasMore || call.resp.NextOffset <= offset) {
			t.Fatalf("page %d had no advancing continuation: offset=%d, next=%d, has_more=%t", i, offset, call.resp.NextOffset, call.resp.HasMore)
		}
		offset = call.resp.NextOffset
	}
	for id := range returned {
		if !seen[id] {
			t.Errorf("archive bin returned %q without reading it from an actor page", id)
		}
	}
}

func TestArchiveAPI_RootConfirmMismatchOrPathConflict_Returns400Or409(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	createTestSpaces(t, api, adminHeaders(), "/occupied")
	for _, tc := range []struct{ name, path, confirm string }{
		{"root", "/", "/"}, {"confirmation_mismatch", "/occupied", "/other"}, {"dot_segment", "/occupied/../other", "/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := api.do(t, http.MethodPost, archiveSpaceRoute, adminHeaders(),
				server.ArchiveSpaceHTTPReq{SpacePath: tc.path, ConfirmPath: tc.confirm, Reason: "retired"})
			if status != http.StatusBadRequest {
				t.Fatalf("archive %q confirmed as %q: HTTP %d: %s", tc.path, tc.confirm, status, raw)
			}
		})
	}
	const path = "/occupied"
	archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(path))
	batch := archiveCatalog(t, api).Spaces[path].ArchiveBatchID
	createTestSpaces(t, api, adminHeaders(), path)
	status, raw := api.do(t, http.MethodPost, archiveRestore, adminHeaders(), server.RestoreArchivedHTTPReq{Kind: domain.ArchiveKindSpace, ID: path})
	assertAPIError(t, status, http.StatusConflict, "PATH_CONFLICT", raw)
	cat := archiveCatalog(t, api)
	if cat.Spaces[path].Archived || !slices.ContainsFunc(cat.ArchivedSpaces, func(node domain.SpaceNode) bool {
		return node.Path == path && node.Archived && node.ArchiveBatchID == batch
	}) {
		t.Fatal("failed restore did not preserve both the active replacement and the displaced archive")
	}
}

func TestArchiveAPI_NoPurgeEndpoint_Returns404Or405(t *testing.T) {
	t.Parallel()
	api := newStage6API(t, nil)
	status, raw := api.do(t, http.MethodDelete, archiveBinRoute, adminHeaders(), nil)
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("authenticated DELETE %s: HTTP %d: %s", archiveBinRoute, status, raw)
	}
}

func TestArchiveAPI_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"stale_search_and_active_catalog", archiveStaleReadProjections},
		{"restore_governance", archiveRestoreGovernance},
		{"mutations_require_human", archiveHumanOnly},
		{"archive_bin_vault_trimming", archiveBinPrivacy},
	} {
		t.Run(tc.name, tc.run)
	}
}

func archiveStaleReadProjections(t *testing.T) {
	t.Helper()
	const active, archivedSpace = "/archive-active", "/archive-inactive"
	const direct, sibling, spaceDoc = "person:archive-direct", "person:archive-sibling", "obs:archive-space-only"
	api := newStage6API(t, archiveStaleProjection{hits: []search.SearchHit{
		archiveSearchHit(active, direct), archiveSearchHit(active, sibling),
		// There is no entity on this hit. Dropping archived entities alone cannot hide it.
		{DocID: spaceDoc, SpacePath: archivedSpace, Kind: search.DocObservation, Title: "archive search match"},
	}})
	stage6Setup(t, api, active, archivedSpace)
	stage6Flag(t, api, active, "archive-direct", direct, domain.PolarityPositive)
	stage6Flag(t, api, active, "archive-sibling", sibling, domain.PolarityPositive)
	archiveAssertSearch(t, api, direct, sibling, spaceDoc)
	archiveAssertActiveCatalog(t, api, active, direct, sibling)

	// Set the persisted flags via the catalog actor while leaving the ledger and
	// projection stale. Read filtering must work before ledger synchronization.
	archiveSeedCatalogCommand(t, api, catalog.CatalogCommandReq{
		Kind: catalog.CmdArchiveEntities, ArchiveEntitiesReq: &domain.ArchiveEntitiesReq{
			SpacePath: active, EntityIDs: []string{direct}, Reason: "direct archive",
		},
	})
	archiveClaimActivity(t, archiveLedger(t, api, active), map[string]bool{"claim-archive-direct": true})
	archiveAssertSearch(t, api, sibling, spaceDoc)
	archiveAssertActiveCatalog(t, api, active, sibling)
	view, _ := fetchCatalog(t, api, adminHeaders())
	if _, exists := view.Catalog.EntityRegistry[direct]; exists {
		t.Errorf("active catalog exposed directly archived entity %q", direct)
	}

	archiveSeedSpace(t, api, archivedSpace)
	archiveAssertSearch(t, api, sibling)
}

func archiveRestoreGovernance(t *testing.T) {
	t.Helper()
	const outer, middle, owner, destination = "/dept", "/dept/team", "/dept/team/unit", "/destination"
	const callerID, entity, claimID = "user:restore-operator", "person:archive-governance", "claim-archive-governance"
	for _, tc := range []struct {
		name, missing string
		withParents   bool
		required      []string
	}{
		{"redirect_missing_origin", owner, false, []string{owner, destination}},
		{"redirect_missing_destination", destination, false, []string{owner, destination}},
		{"with_parents_missing_archived_ancestor", middle, true, []string{outer, middle, owner}},
		{"with_parents_missing_nearest_active_parent", outer, true, []string{outer, middle, owner}},
		{"with_parents_missing_archived_owner", owner, true, []string{outer, middle, owner}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newStage6API(t, nil)
			// Fences make all grants independent so a grant on the active parent
			// cannot silently grant governance on the targeted archived ancestor.
			for _, path := range []string{outer, middle, owner, destination} {
				archiveCreateFencedSpace(t, api, path)
			}
			stage6Setup(t, api)
			v2SetImports(t, api, adminHeaders(), owner, v2RootImports(), http.StatusOK)
			for _, path := range tc.required {
				mask := domain.PermAll
				if path == tc.missing {
					mask = domain.PermRead | domain.PermWrite
				}
				grantTestPermission(t, api, adminHeaders(), path, callerID, int(mask))
			}
			stage6Flag(t, api, owner, "archive-governance", entity, domain.PolarityPositive)
			archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(middle))
			before := archiveCatalog(t, api)
			ledger := archiveLedger(t, api, owner)
			archiveClaimActivity(t, ledger, map[string]bool{claimID: false})
			req := server.RestoreArchivedHTTPReq{Kind: domain.ArchiveKindEntity, ID: entity,
				WithParents: tc.withParents, RestoreLocalClaims: true}
			if !tc.withParents {
				req.ToSpacePath = destination
			}
			status, raw := api.do(t, http.MethodPost, archiveRestore, headersFor(protocol.PrincipalUser, callerID), req)
			assertAPIError(t, status, http.StatusForbidden, "PERMISSION_DENIED", raw)
			archiveAssertUnchanged(t, api, before, owner, ledger)
			// The same request against the same record is legal for the governor.
			archiveWriteOK(t, api, archiveRestore, req)
			archiveClaimActivity(t, archiveLedger(t, api, owner), map[string]bool{claimID: true})
		})
	}
}

func archiveHumanOnly(t *testing.T) {
	t.Helper()
	const dir, active, agentID = "/agent-archive-space", "/agent-archive-entities", "agent:archive-operator"
	const victim, archived = "person:agent-archive", "person:agent-restore"
	api := newStage6API(t, nil)
	stage6Setup(t, api, dir, active)
	stage6Flag(t, api, active, "agent-archive", victim, domain.PolarityPositive)
	stage6Flag(t, api, active, "agent-restore", archived, domain.PolarityPositive)
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders(), map[string]any{
		"agent_id": agentID, "max_perm": domain.PermAll, "allowed_prefixes": []string{dir, active},
	}, http.StatusOK)
	agent := headersFor(protocol.PrincipalAgent, agentID)
	agent[server.HeaderOnBehalfOf] = adminPrincipal.IdentityID
	for _, tc := range []struct {
		name, route, path string
		body              any
	}{
		{"space", archiveSpaceRoute, dir, archiveSpaceBody(dir)},
		{"entity", archiveEntityRoute, active, archiveEntitiesBody(active, victim)},
		{"restore", archiveRestore, active, server.RestoreArchivedHTTPReq{
			Kind: domain.ArchiveKindEntity, ID: archived, RestoreLocalClaims: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.route == archiveRestore {
				archiveWriteOK(t, api, archiveEntityRoute, archiveEntitiesBody(active, archived))
			}
			before, ledger := archiveCatalog(t, api), archiveLedger(t, api, tc.path)
			status, raw := api.do(t, http.MethodPost, tc.route, agent, tc.body)
			assertAPIError(t, status, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", raw)
			archiveAssertUnchanged(t, api, before, tc.path, ledger)
			archiveWriteOK(t, api, tc.route, tc.body)
		})
	}
}

func archiveBinPrivacy(t *testing.T) {
	t.Helper()
	const vault, public, unmatched = "/vault/secret-room", "/public-secret", "/unmatched"
	const vaultEntity, publicEntity = "person:secret-vault-record", "person:secret-public-record"
	const vaultClaim, publicClaim = "claim-secret-vault-record", "claim-secret-public-record"
	const vaultValue = "secret vault interview: café 零"
	api := newStage6API(t, nil)
	archiveCreateFencedSpace(t, api, "/vault")
	stage6Setup(t, api, vault, public, unmatched)
	grantTestPermission(t, api, adminHeaders(), public, "user:bob", int(domain.PermAll))
	grantTestPermission(t, api, adminHeaders(), unmatched, "user:bob", int(domain.PermAll))
	mutation := v2FactMutation(vault, "obs-vault-interview", vaultClaim, "flagged",
		domain.PolarityPositive, adminPrincipal, v2Person(vaultEntity, vaultValue))
	mutation.Observations[0].Excerpt = vaultValue
	v2ApplyMutation(t, api, adminHeaders(), vault, "confidential evidence", mutation, http.StatusOK)
	stage6Flag(t, api, public, "secret-public-record", publicEntity, domain.PolarityPositive)
	for _, path := range []string{vault, public, unmatched} {
		archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(path))
	}
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	for _, kind := range []domain.ArchiveKind{domain.ArchiveKindAll, domain.ArchiveKindSpace, domain.ArchiveKindEntity, domain.ArchiveKindClaim} {
		t.Run(string(kind), func(t *testing.T) {
			query := archiveBinRoute + "?kind=" + string(kind) + "&q=secret"
			govRaw := v2Call(t, api, http.MethodGet, query, adminHeaders(), nil, http.StatusOK)
			bobRaw := v2Call(t, api, http.MethodGet, query, bob, nil, http.StatusOK)
			var govWant, bobWant []archiveRowKey
			for _, row := range []struct {
				kind          domain.ArchiveKind
				public, vault string
			}{
				{domain.ArchiveKindSpace, public, vault},
				{domain.ArchiveKindEntity, publicEntity, vaultEntity},
				{domain.ArchiveKindClaim, publicClaim, vaultClaim},
			} {
				if kind == domain.ArchiveKindAll || kind == row.kind {
					key := archiveRowKey{row.kind, public, row.public}
					bobWant = append(bobWant, key)
					govWant = append(govWant, key, archiveRowKey{row.kind, vault, row.vault})
				}
			}
			archiveAssertRows(t, govRaw, govWant)
			archiveAssertRows(t, bobRaw, bobWant)
			stage6NoLeak(t, bobRaw, "/vault", vaultEntity, vaultClaim, "vault interview", "obs-vault-interview")
		})
	}
}

type archiveRowKey struct {
	kind     domain.ArchiveKind
	path, id string
}

func archiveAssertRows(t *testing.T, raw []byte, want []archiveRowKey) {
	t.Helper()
	rows := stage6Decode[server.ArchiveBinResp](t, raw).Items
	if len(rows) != len(want) {
		t.Fatalf("archive bin rows = %+v, want %+v", rows, want)
	}
	remaining := slices.Clone(want)
	for _, row := range rows {
		key := archiveRowKey{row.Kind, row.SpacePath, row.ID}
		i := slices.Index(remaining, key)
		if i < 0 {
			t.Fatalf("unexpected or duplicate archive bin row %+v, want %+v", row, want)
		}
		remaining = slices.Delete(remaining, i, i+1)
	}
}

func archiveAssertUnchanged(t *testing.T, api *testAPI, before domain.CatalogState, path string, ledger domain.SpaceLedger) {
	t.Helper()
	waitEventsOutboxDrained(t, api)
	if got := archiveCatalog(t, api); !reflect.DeepEqual(got, before) {
		t.Fatal("rejected archive mutation changed the catalog")
	}
	if got := archiveLedger(t, api, path); !reflect.DeepEqual(got, ledger) {
		t.Fatalf("rejected archive mutation changed the ledger in %s", path)
	}
}

func archiveAssertActiveCatalog(t *testing.T, api *testAPI, path string, ids ...string) {
	t.Helper()
	view, _ := fetchCatalog(t, api, adminHeaders())
	if node, ok := view.Catalog.Spaces[path]; !ok || node.Archived {
		t.Fatalf("expected a visible active space at %s: %+v", path, node)
	}
	for _, id := range ids {
		if meta, ok := view.Catalog.EntityRegistry[id]; !ok || meta.Archived || meta.OwnerSpacePath != path {
			t.Fatalf("active catalog missing %s in %s: %+v", id, path, meta)
		}
	}
}

func archiveAssertSearch(t *testing.T, api *testAPI, want ...string) {
	t.Helper()
	raw := v2Call(t, api, http.MethodGet, "/api/v1/search?q=archive", adminHeaders(), nil, http.StatusOK)
	var ids []string
	for _, hit := range stage6Decode[search.SearchResponse](t, raw).Hits {
		ids = append(ids, hit.DocID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
		t.Errorf("search document IDs = %v, want %v", ids, want)
	}
}

type archiveStaleProjection struct {
	search.ProjectionBackend
	hits []search.SearchHit
}

func (p archiveStaleProjection) Query(context.Context, search.SearchQuery) (search.SearchResponse, error) {
	return search.SearchResponse{Hits: slices.Clone(p.hits)}, nil
}

func archiveSearchHit(path, entity string) search.SearchHit {
	return search.SearchHit{DocID: entity, SpacePath: path, Kind: search.DocEntity, EntityID: entity, Title: "archive search match"}
}

func archiveClient(t *testing.T, api *testAPI) *server.ActorClient {
	t.Helper()
	client, err := server.NewActorClient(api.cluster.Invoker())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func archiveCatalog(t *testing.T, api *testAPI) domain.CatalogState {
	t.Helper()
	resp, err := api.cluster.Catalog().GetCatalogSnapshot(t.Context(), catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("get catalog actor snapshot: %v", err)
	}
	return resp.Catalog
}

func archiveLedger(t *testing.T, api *testAPI, path string) domain.SpaceLedger {
	t.Helper()
	return archiveSpaceState(t, api, path).Ledger
}

func archiveSpaceState(t *testing.T, api *testAPI, path string) *domain.SpaceState {
	t.Helper()
	resp, err := archiveClient(t, api).QuerySpace(t.Context(), path, space.QuerySpaceReq{SpacePath: path, Kind: space.QueryRawState})
	if err != nil || resp.State == nil {
		t.Fatalf("inspect ledger for %s: response=%+v error=%v", path, resp, err)
	}
	return resp.State
}

func archiveSeedCatalogCommand(t *testing.T, api *testAPI, req catalog.CatalogCommandReq) {
	t.Helper()
	req.Actor = adminPrincipal
	resp, err := archiveClient(t, api).ApplyCatalogCommand(t.Context(), req)
	if err != nil || !resp.Accepted || resp.Result == nil || resp.Result.ArchiveBatchID == "" {
		t.Fatalf("seed %s: response=%+v error=%v", req.Kind, resp, err)
	}
	waitEventsOutboxDrained(t, api)
}

func archiveSeedSpace(t *testing.T, api *testAPI, path string) {
	t.Helper()
	req := domain.ArchiveSpaceReq(archiveSpaceBody(path))
	archiveSeedCatalogCommand(t, api, catalog.CatalogCommandReq{Kind: catalog.CmdArchiveSpace, ArchiveSpaceReq: &req})
}

func archiveCreateFencedSpace(t *testing.T, api *testAPI, path string) {
	t.Helper()
	mustAPICommand(t, api, http.MethodPost, "/api/v1/spaces", adminHeaders(), map[string]any{
		"space_path": path, "vault_fence": true,
	}, http.StatusCreated)
}

func archiveAddClaims(t *testing.T, api *testAPI, path, entity string, ids ...string) {
	t.Helper()
	var mut domain.WriteMutation
	for _, id := range ids {
		obs := "obs-" + id
		mut.Observations = append(mut.Observations, spaceTestObservation(obs, path, "report "+id, adminPrincipal))
		mut.Claims = append(mut.Claims, spaceTestClaim(id, obs, "flagged", []string{entity}, domain.PolarityPositive, adminPrincipal))
	}
	v2ApplyMutation(t, api, adminHeaders(), path, "add local evidence", mut, http.StatusOK)
}

func archiveLink(t *testing.T, api *testAPI, id, src, entity, dst, other, claimID string) {
	t.Helper()
	v2Call(t, api, http.MethodPost, "/api/v1/links", adminHeaders(), map[string]any{
		"link_id": id, "source_space_path": src, "source_entity_id": entity,
		"target_space_path": dst, "target_entity_id": other, "predicate": "flagged",
		"evidence_origin_space": src, "evidence_claim_id": claimID,
	}, http.StatusCreated)
	link := archiveCatalog(t, api).PeerLinks[id]
	v2Call(t, api, http.MethodPost, "/api/v1/links/"+id+"/review", adminHeaders(), map[string]any{
		"side": "TARGET", "expected_version": link.Version, "approve": true, "comment": "verified",
	}, http.StatusOK)
	if link := archiveCatalog(t, api).PeerLinks[id]; link.Status != domain.PeerLinkActive {
		t.Fatalf("fixture link %s = %s, want ACTIVE", id, link.Status)
	}
}

func archiveSpaceBody(path string) server.ArchiveSpaceHTTPReq {
	return server.ArchiveSpaceHTTPReq{SpacePath: path, ConfirmPath: path, Reason: "retired"}
}

func archiveEntitiesBody(path string, ids ...string) server.ArchiveEntitiesHTTPReq {
	return server.ArchiveEntitiesHTTPReq{SpacePath: path, EntityIDs: ids, Reason: "retired"}
}

func archiveWriteOK(t *testing.T, api *testAPI, route string, body any) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, route, adminHeaders(), body)
	if status < 200 || status >= 300 {
		t.Fatalf("POST %s: HTTP %d: %s", route, status, raw)
	}
	waitEventsOutboxDrained(t, api)
}

func archiveClaimActivity(t *testing.T, ledger domain.SpaceLedger, want map[string]bool) {
	t.Helper()
	idx := domain.NewLedgerActivityIndex(ledger, 0)
	for id, active := range want {
		if _, ok := ledger.Claims[id]; !ok || idx.IsClaimActive(id) != active {
			t.Errorf("claim %q: present=%t active=%t, want present=true active=%t", id, ok, idx.IsClaimActive(id), active)
		}
	}
}

func archiveAssertTombstone(t *testing.T, before, after domain.SpaceLedger, batch, claimID string) string {
	t.Helper()
	id := "tb-archive-" + batch + "-" + claimID
	if tomb, ok := after.Tombstones[id]; !ok || tomb.TargetKind != domain.TargetClaim || tomb.TargetID != claimID || tomb.ArchiveBatchID != batch {
		t.Fatalf("missing deterministic archive tombstone %q: %+v", id, tomb)
	}
	archiveAssertSingleAppend(t, before, after)
	return id
}

func archiveAssertRetraction(t *testing.T, before, after domain.SpaceLedger, id string) {
	t.Helper()
	archiveAssertSingleAppend(t, before, after)
	for tid, tomb := range after.Tombstones {
		if _, known := before.Tombstones[tid]; !known && (tomb.TargetKind != domain.TargetTombstone || tomb.TargetID != id) {
			t.Fatalf("restore appended %+v, want a retraction of %q", tomb, id)
		}
	}
}

func archiveAssertSingleAppend(t *testing.T, before, after domain.SpaceLedger) {
	t.Helper()
	if len(after.Tombstones) != len(before.Tombstones)+1 {
		t.Fatalf("tombstone counts: before=%d, after=%d; want one append", len(before.Tombstones), len(after.Tombstones))
	}
	for id, old := range before.Tombstones {
		if got, exists := after.Tombstones[id]; !exists || !reflect.DeepEqual(got, old) {
			t.Fatalf("existing tombstone %q changed: got %+v, want %+v", id, got, old)
		}
	}
}

func TestArchiveAPI_SpaceRestore_LocalClaimsExactBatch(t *testing.T) {
	t.Parallel()
	const parent, child = "/restore-local-dept", "/restore-local-dept/team"
	const manualEntity, manualClaim = "person:restore-local-manual", "claim-restore-local-manual"
	const parentEntity, parentClaim = "person:restore-local-dept", "claim-restore-local-dept"
	const childEntity, childClaim = "person:restore-local-team", "claim-restore-local-team"
	const manualTomb = "tomb-" + manualClaim
	api := newStage6API(t, nil)
	stage6Setup(t, api, parent, child)
	stage6Flag(t, api, child, "restore-local-manual", manualEntity, domain.PolarityPositive)
	stage6Retract(t, api, child, domain.TargetClaim, manualClaim)
	stage6Flag(t, api, parent, "restore-local-dept", parentEntity, domain.PolarityPositive)
	stage6Flag(t, api, child, "restore-local-team", childEntity, domain.PolarityPositive)
	parentBefore, childBefore := archiveLedger(t, api, parent), archiveLedger(t, api, child)

	archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(parent))
	batch := archiveCatalog(t, api).Spaces[parent].ArchiveBatchID
	parentArchived, childArchived := archiveLedger(t, api, parent), archiveLedger(t, api, child)
	parentTomb := archiveAssertTombstone(t, parentBefore, parentArchived, batch, parentClaim)
	childTomb := archiveAssertTombstone(t, childBefore, childArchived, batch, childClaim)

	archiveWriteOK(t, api, archiveRestore, server.RestoreArchivedHTTPReq{
		Kind: domain.ArchiveKindSpace, ID: parent, RestoreLocalClaims: true,
	})
	cat := archiveCatalog(t, api)
	if cat.Spaces[parent].Archived || !cat.Spaces[child].Archived || !cat.EntityRegistry[parentEntity].Archived {
		t.Fatal("space restore must reactivate only the directory record")
	}
	parentRestored, childRestored := archiveLedger(t, api, parent), archiveLedger(t, api, child)
	archiveClaimActivity(t, parentRestored, map[string]bool{parentClaim: true})
	archiveClaimActivity(t, childRestored, map[string]bool{childClaim: true, manualClaim: false})
	archiveAssertRetraction(t, parentArchived, parentRestored, parentTomb)
	archiveAssertRetraction(t, childArchived, childRestored, childTomb)
	if _, ok := childRestored.Tombstones[manualTomb]; !ok {
		t.Fatal("space restore removed the manual tombstone")
	}
	for _, tomb := range childRestored.Tombstones {
		if tomb.TargetKind == domain.TargetTombstone && tomb.TargetID == manualTomb {
			t.Fatalf("space restore resurrected manually withdrawn claim: %+v", tomb)
		}
	}
}

func TestArchiveAPI_ArchiveBin_RejectsAgent(t *testing.T) {
	t.Parallel()
	const dir, entity, agentID = "/agent-archive-bin", "person:agent-archive-bin", "agent:archive-bin-reader"
	api := newStage6API(t, nil)
	stage6Setup(t, api, dir)
	stage6Flag(t, api, dir, "agent-archive-bin", entity, domain.PolarityPositive)
	archiveWriteOK(t, api, archiveSpaceRoute, archiveSpaceBody(dir))
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders(), map[string]any{
		"agent_id": agentID, "max_perm": domain.PermAll, "allowed_prefixes": []string{dir},
	}, http.StatusOK)
	agent := headersFor(protocol.PrincipalAgent, agentID)
	agent[server.HeaderOnBehalfOf] = adminPrincipal.IdentityID
	status, raw := api.do(t, http.MethodGet, archiveBinRoute+"?kind=ALL", agent, nil)
	assertAPIError(t, status, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", raw)
}
