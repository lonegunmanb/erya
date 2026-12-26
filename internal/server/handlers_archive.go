package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultArchiveBinLimit = 20
	maxArchiveBinLimit     = 200
	archiveSyncPageSize    = 200
	archiveSyncMaxPages    = 64
)

type archiveServer struct {
	client *ActorClient
}

func newArchiveHandlers(client *ActorClient) *archiveServer {
	return &archiveServer{client: client}
}

func (s *archiveServer) handleArchiveSpace(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req ArchiveSpaceHTTPReq
	if !decodeOrFail(w, r, &req, "space_path", "confirm_path", "reason") {
		return
	}
	domainReq := domain.ArchiveSpaceReq(req)
	resp, err := s.client.ApplyCatalogCommand(r.Context(), catalog.CatalogCommandReq{
		Kind:            catalog.CmdArchiveSpace,
		Actor:           principal,
		SpacePath:       req.SpacePath,
		ArchiveSpaceReq: &domainReq,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	if resp.Result != nil {
		if err := s.syncArchiveTombstones(r.Context(), principal, resp.Result, req.Reason); err != nil {
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *archiveServer) handleArchiveEntities(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req ArchiveEntitiesHTTPReq
	if !decodeOrFail(w, r, &req, "space_path", "entity_ids", "reason") {
		return
	}
	domainReq := domain.ArchiveEntitiesReq(req)
	resp, err := s.client.ApplyCatalogCommand(r.Context(), catalog.CatalogCommandReq{
		Kind:               catalog.CmdArchiveEntities,
		Actor:              principal,
		SpacePath:          req.SpacePath,
		ArchiveEntitiesReq: &domainReq,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	if resp.Result != nil {
		if err := s.syncArchiveTombstones(r.Context(), principal, resp.Result, req.Reason); err != nil {
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *archiveServer) handleRestoreArchived(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req RestoreArchivedHTTPReq
	if !decodeOrFail(w, r, &req, "kind", "id") {
		return
	}
	domainReq := domain.RestoreArchivedReq{
		Kind:        req.Kind,
		ID:          req.ID,
		ToSpacePath: req.ToSpacePath,
		WithParents: req.WithParents,
	}
	resp, err := s.client.ApplyCatalogCommand(r.Context(), catalog.CatalogCommandReq{
		Kind:               catalog.CmdRestoreArchived,
		Actor:              principal,
		RestoreArchivedReq: &domainReq,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	if req.RestoreLocalClaims && resp.Result != nil {
		result := resp.Result
		if req.Kind == domain.ArchiveKindSpace {
			scopes, err := s.spaceRestoreClaimScopes(r.Context(), principal, resp.Result.ArchiveBatchID)
			if err != nil {
				writeInternalError(w)
				return
			}
			copied := *resp.Result
			copied.ClaimScopes = scopes
			result = &copied
		}
		if err := s.restoreArchiveClaims(r.Context(), principal, result); err != nil {
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *archiveServer) spaceRestoreClaimScopes(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	batchID string,
) ([]domain.ArchiveClaimScope, error) {
	if batchID == "" {
		return nil, nil
	}
	snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return nil, err
	}
	return archiveClaimScopesForBatch(snapshot.Catalog, batchID), nil
}

func archiveClaimScopesForBatch(cat domain.CatalogState, batchID string) []domain.ArchiveClaimScope {
	idsByPath := make(map[string][]string)
	for entityID, meta := range cat.EntityRegistry {
		if !meta.Archived || meta.ArchiveBatchID != batchID || meta.OwnerSpacePath == "" {
			continue
		}
		idsByPath[meta.OwnerSpacePath] = append(idsByPath[meta.OwnerSpacePath], entityID)
	}
	paths := make([]string, 0, len(idsByPath))
	for path := range idsByPath {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	scopes := make([]domain.ArchiveClaimScope, 0, len(paths))
	for _, path := range paths {
		ids := idsByPath[path]
		sort.Strings(ids)
		scopes = append(scopes, domain.ArchiveClaimScope{
			ArchiveBatchID: batchID,
			SpacePath:      path,
			EntityIDs:      ids,
		})
	}
	return scopes
}

func (s *archiveServer) handleArchiveBin(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if !principal.IsHumanGovernanceAuthorized() {
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human governance required")
		return
	}
	values, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	kind := domain.ArchiveKind(strings.ToUpper(strings.TrimSpace(values.Get("kind"))))
	if kind == "" {
		kind = domain.ArchiveKindAll
	}
	switch kind {
	case domain.ArchiveKindAll, domain.ArchiveKindSpace, domain.ArchiveKindEntity, domain.ArchiveKindClaim:
	default:
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid archive kind")
		return
	}
	limit, err := parseArchiveBinLimit(values.Get("limit"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid archive limit")
		return
	}
	query := strings.TrimSpace(values.Get("q"))
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	cat := snapshot.Catalog
	items := make([]domain.ArchivedCatalogItem, 0)
	if kind == domain.ArchiveKindAll || kind == domain.ArchiveKindSpace || kind == domain.ArchiveKindEntity {
		rows, err := domain.QueryArchivedCatalogItems(cat, principal, kind)
		if err != nil {
			if errors.Is(err, domain.ErrInvalidInput) {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid archive query")
				return
			}
			writeInternalError(w)
			return
		}
		for _, row := range rows {
			if archiveRowMatchesQuery(row, query) {
				items = append(items, row)
			}
		}
	}
	if kind == domain.ArchiveKindAll || kind == domain.ArchiveKindClaim {
		claims, err := s.scanArchivedClaims(r.Context(), cat, principal, query, limit)
		if err != nil {
			writeInternalError(w)
			return
		}
		items = append(items, claims...)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].SpacePath != items[j].SpacePath {
			return items[i].SpacePath < items[j].SpacePath
		}
		return items[i].ID < items[j].ID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	WriteJSON(w, http.StatusOK, ArchiveBinResp{Items: items})
}

func parseArchiveBinLimit(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultArchiveBinLimit, nil
	}
	limit, err := strconv.Atoi(trimmed)
	if err != nil || limit <= 0 {
		return 0, errors.New("archive bin limit must be a positive integer")
	}
	if limit > maxArchiveBinLimit {
		limit = maxArchiveBinLimit
	}
	return limit, nil
}

func archiveRowMatchesQuery(row domain.ArchivedCatalogItem, query string) bool {
	if query == "" {
		return true
	}
	needle := strings.ToLower(query)
	return strings.Contains(strings.ToLower(row.ID), needle) ||
		strings.Contains(strings.ToLower(row.SpacePath), needle) ||
		strings.Contains(strings.ToLower(row.Label), needle)
}

func (s *archiveServer) scanArchivedClaims(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	query string,
	limit int,
) ([]domain.ArchivedCatalogItem, error) {
	paths, err := governedSpacePaths(cat, principal)
	if err != nil {
		return nil, err
	}
	rows := make([]domain.ArchivedCatalogItem, 0)
	seen := make(map[string]bool)
	for _, path := range paths {
		if len(rows) >= limit {
			break
		}
		entityIDs := entityIDsForSpace(cat, path)
		if len(entityIDs) == 0 {
			continue
		}
		offset := 0
		for page := 0; page < archiveSyncMaxPages; page++ {
			resp, err := s.client.QuerySpace(ctx, path, space.QuerySpaceReq{
				SpacePath:               path,
				Kind:                    space.QueryEntitySlice,
				EntityIDs:               entityIDs,
				IncludeTombstonedClaims: true,
				MaxRows:                 limit,
				Offset:                  offset,
			})
			if err != nil {
				return nil, err
			}
			if resp == nil {
				break
			}
			for _, claimID := range resp.TombstonedClaims {
				row := domain.ArchivedCatalogItem{
					Kind:      domain.ArchiveKindClaim,
					ID:        claimID,
					SpacePath: path,
				}
				key := path + "\x00" + claimID
				if seen[key] || !archiveRowMatchesQuery(row, query) {
					continue
				}
				seen[key] = true
				rows = append(rows, row)
				if len(rows) >= limit {
					return rows, nil
				}
			}
			if !resp.HasMore || resp.NextOffset <= offset {
				break
			}
			offset = resp.NextOffset
		}
	}
	return rows, nil
}

func governedSpacePaths(cat domain.CatalogState, principal protocol.CallerPrincipal) ([]string, error) {
	set := make(map[string]bool)
	for path, node := range cat.Spaces {
		if node.Archived {
			continue
		}
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err == nil && perm.Has(domain.PermGovern) {
			set[path] = true
		}
	}
	archivedRows, err := domain.QueryArchivedCatalogItems(cat, principal, domain.ArchiveKindSpace)
	if err != nil {
		return nil, err
	}
	for _, row := range archivedRows {
		set[row.SpacePath] = true
	}
	paths := make([]string, 0, len(set))
	for path := range set {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func entityIDsForSpace(cat domain.CatalogState, path string) []string {
	ids := make([]string, 0)
	for entityID, meta := range cat.EntityRegistry {
		if meta.OwnerSpacePath == path {
			ids = append(ids, entityID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (s *archiveServer) syncArchiveTombstones(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	result *domain.ArchiveMutationResult,
	reason string,
) error {
	for _, scope := range result.ClaimScopes {
		if scope.SpacePath == "" || len(scope.EntityIDs) == 0 {
			continue
		}
		claims, err := s.queryActiveEntityClaims(ctx, scope.SpacePath, scope.EntityIDs)
		if err != nil {
			return err
		}
		tombstones := make([]domain.Tombstone, 0, len(claims))
		seen := make(map[string]bool)
		for _, claim := range claims {
			id := domain.ArchiveTombstoneID(scope.ArchiveBatchID, claim.ID)
			if seen[id] {
				continue
			}
			seen[id] = true
			tombstones = append(tombstones, domain.Tombstone{
				ID:             id,
				TargetKind:     domain.TargetClaim,
				TargetID:       claim.ID,
				Reason:         reason,
				Author:         principal,
				ArchiveBatchID: scope.ArchiveBatchID,
			})
		}
		if len(tombstones) == 0 {
			continue
		}
		if err := s.applyLedgerSync(
			ctx,
			principal,
			scope.SpacePath,
			"archive claims "+scope.ArchiveBatchID,
			domain.WriteMutation{ArchiveTombstones: tombstones},
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *archiveServer) queryActiveEntityClaims(
	ctx context.Context,
	spacePath string,
	entityIDs []string,
) ([]domain.Claim, error) {
	claims := make([]domain.Claim, 0)
	offset := 0
	for page := 0; page < archiveSyncMaxPages; page++ {
		resp, err := s.client.QuerySpace(ctx, spacePath, space.QuerySpaceReq{
			SpacePath: spacePath,
			Kind:      space.QueryEntitySlice,
			EntityIDs: entityIDs,
			MaxRows:   archiveSyncPageSize,
			Offset:    offset,
		})
		if err != nil {
			return nil, err
		}
		if resp == nil {
			break
		}
		claims = append(claims, resp.Claims...)
		if !resp.HasMore || resp.NextOffset <= offset {
			break
		}
		offset = resp.NextOffset
	}
	return claims, nil
}

func (s *archiveServer) restoreArchiveClaims(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	result *domain.ArchiveMutationResult,
) error {
	for _, scope := range result.ClaimScopes {
		if scope.SpacePath == "" || len(scope.EntityIDs) == 0 {
			continue
		}
		resp, err := s.client.QuerySpace(ctx, scope.SpacePath, space.QuerySpaceReq{
			SpacePath: scope.SpacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil {
			return err
		}
		if resp == nil || resp.State == nil {
			continue
		}
		ledger := resp.State.Ledger
		canon := domain.ResolveCanonicalMentions(ledger, 0)
		retractions := make([]domain.Tombstone, 0)
		for tombID, tomb := range ledger.Tombstones {
			if !domain.IsArchiveTombstone(tomb) || tomb.ArchiveBatchID != scope.ArchiveBatchID {
				continue
			}
			claim, ok := ledger.Claims[tomb.TargetID]
			if !ok || !serverClaimTouchesEntities(claim, canon, scope.EntityIDs) {
				continue
			}
			if serverTombstoneRetracted(ledger, tombID) {
				continue
			}
			retractions = append(retractions, domain.Tombstone{
				ID:         "tb-restore-" + tombID,
				TargetKind: domain.TargetTombstone,
				TargetID:   tombID,
				Reason:     "restore archive batch " + scope.ArchiveBatchID,
				Author:     principal,
			})
		}
		if len(retractions) == 0 {
			continue
		}
		sort.Slice(retractions, func(i, j int) bool { return retractions[i].TargetID < retractions[j].TargetID })
		if err := s.applyLedgerSync(
			ctx,
			principal,
			scope.SpacePath,
			"restore archive claims "+scope.ArchiveBatchID,
			domain.WriteMutation{Tombstones: retractions},
		); err != nil {
			return err
		}
	}
	return nil
}

func serverClaimTouchesEntities(
	claim domain.Claim,
	canon domain.MentionResolution,
	entityIDs []string,
) bool {
	want := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		want[id] = true
		if canonical := canon.CanonicalByMention[id]; canonical != "" {
			want[canonical] = true
		}
	}
	for i, raw := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		id := raw
		if canonical := canon.CanonicalByMention[raw]; canonical != "" {
			id = canonical
		}
		if want[id] {
			return true
		}
	}
	return false
}

func serverTombstoneRetracted(ledger domain.SpaceLedger, tombID string) bool {
	for _, tomb := range ledger.Tombstones {
		if tomb.TargetKind == domain.TargetTombstone && tomb.TargetID == tombID {
			return true
		}
	}
	return false
}

func (s *archiveServer) applyLedgerSync(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	spacePath, summary string,
	mutation domain.WriteMutation,
) error {
	snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return err
	}
	ontos, err := s.client.CollectImportedOntologies(ctx, snapshot.Catalog, principal, spacePath)
	if err != nil {
		return err
	}
	resp, err := s.client.ApplySpaceMutation(ctx, spacePath, space.ApplyMutationReq{
		SpacePath:          spacePath,
		Catalog:            snapshot.Catalog,
		AncestorOntologies: ontos,
		Principal:          principal,
		Summary:            summary,
		Mutation:           mutation,
	})
	if err != nil {
		return err
	}
	if resp == nil || !resp.Accepted {
		code := ""
		if resp != nil {
			code = resp.ErrorCode
		}
		return fmt.Errorf("archive sync mutation rejected: %s", code)
	}
	return nil
}
