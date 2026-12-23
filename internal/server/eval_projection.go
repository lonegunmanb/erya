package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
)

const baselineProjectionSentinelClaim = "__erya_preview_baseline_projection__"

type projectionScanState struct {
	edges       *[]domain.EntityNeighborEdge
	seen        map[string]bool
	requested   map[string]bool
	limits      domain.ReadLimits
	rowsUsed    int
	payloadUsed int
	rowsAdd     int
	payloadAdd  int
}

// appendProjectedBaselineEdgesBounded reads readable inherited/symlink baseline
// projections touching entityIDs through bounded ENTITY_SLICE pages with
// IncludeSpaceFacts and translates authorized projected facts into neighbor
// edges. Unreadable origins or entity arguments are omitted rather than leaked.
func (r *actorBoundedGraphReader) appendProjectedBaselineEdgesBounded(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	entityIDs []string,
	limits domain.ReadLimits,
	rowsUsed, payloadUsed int,
) (int, int, bool, error) {
	origins := r.readableProjectionOrigins(entityIDs)
	if len(origins) == 0 {
		return 0, 0, false, nil
	}
	state := &projectionScanState{
		edges:       edges,
		seen:        seen,
		requested:   entityIDSet(entityIDs),
		limits:      limits,
		rowsUsed:    rowsUsed,
		payloadUsed: payloadUsed,
	}
	for _, sp := range origins {
		truncated, err := state.scanOrigin(r, sp, entityIDs)
		if truncated || err != nil {
			return state.rowsAdd, state.payloadAdd, truncated, err
		}
	}
	return state.rowsAdd, state.payloadAdd, false, nil
}

func entityIDSet(entityIDs []string) map[string]bool {
	set := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		set[id] = true
	}
	return set
}

func (s *projectionScanState) pageMax() (int, bool) {
	if len(*s.edges) >= s.limits.MaxRecords ||
		s.rowsUsed+s.rowsAdd >= s.limits.MaxRows ||
		s.payloadUsed+s.payloadAdd >= s.limits.MaxPayloadBytes {
		return 0, true
	}
	rowRemain := s.limits.MaxRows - s.rowsUsed - s.rowsAdd
	recordRemain := s.limits.MaxRecords - len(*s.edges)
	if rowRemain <= 1 || recordRemain <= 0 {
		return 0, true
	}
	pageMax := min(maxEvalPageRows, recordRemain, rowRemain-1)
	if pageMax <= 0 {
		return 0, true
	}
	return pageMax, false
}

func (s *projectionScanState) queryPage(
	r *actorBoundedGraphReader,
	sp string,
	entityIDs []string,
	pageMax, offset int,
) (*space.QuerySpaceResp, SpaceQueryAccounting, error) {
	return r.querySliceMeasured(sp, space.QuerySpaceReq{
		EntityIDs:         entityIDs,
		AllowedClaimIDs:   []string{baselineProjectionSentinelClaim},
		IncludeSpaceFacts: true,
		MaxRows:           pageMax,
		Offset:            offset,
	})
}

func (s *projectionScanState) consumePage(
	r *actorBoundedGraphReader,
	sp string,
	resp *space.QuerySpaceResp,
	acct SpaceQueryAccounting,
) bool {
	s.rowsAdd += resp.RowsRead
	s.payloadAdd += acct.WireBytes
	if s.rowsUsed+s.rowsAdd > s.limits.MaxRows ||
		s.payloadUsed+s.payloadAdd > s.limits.MaxPayloadBytes {
		return true
	}
	return r.appendProjectedBaselineEdges(
		s.edges, s.seen, sp, resp.SpaceFacts, s.requested, s.limits.MaxRecords,
	)
}

func (s *projectionScanState) scanOrigin(
	r *actorBoundedGraphReader,
	sp string,
	entityIDs []string,
) (bool, error) {
	offset := 0
	for {
		pageMax, stop := s.pageMax()
		if stop {
			return true, nil
		}
		resp, acct, err := s.queryPage(r, sp, entityIDs, pageMax, offset)
		if err != nil {
			if errorsIsBudget(err) {
				return true, nil
			}
			return false, err
		}
		if s.consumePage(r, sp, resp, acct) {
			return true, nil
		}
		if !resp.HasMore {
			return false, nil
		}
		if resp.NextOffset <= offset {
			return true, nil
		}
		offset = resp.NextOffset
		if budgetExhausted(len(*s.edges), s.rowsUsed+s.rowsAdd, s.payloadUsed+s.payloadAdd, s.limits) {
			return true, nil
		}
	}
}

func (r *actorBoundedGraphReader) readableProjectionOrigins(entityIDs []string) []string {
	seen := make(map[string]bool)
	for _, entityID := range entityIDs {
		for _, entry := range r.cat.EntityFootprints[entityID] {
			r.addReadableProjectionOrigin(seen, entry.SpacePath)
		}
		for _, link := range r.cat.Symlinks {
			if link.EntityID == entityID {
				r.addReadableProjectionOrigin(seen, link.ViaSpacePath)
			}
		}
	}
	origins := make([]string, 0, len(seen))
	for origin := range seen {
		origins = append(origins, origin)
	}
	sort.Strings(origins)
	return origins
}

func (r *actorBoundedGraphReader) addReadableProjectionOrigin(seen map[string]bool, spacePath string) {
	if spacePath == "" || seen[spacePath] {
		return
	}
	if _, exists := r.cat.Spaces[spacePath]; !exists {
		return
	}
	if !r.originReadable(spacePath) {
		return
	}
	seen[spacePath] = true
}

func (r *actorBoundedGraphReader) appendProjectedBaselineEdges(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	querySpacePath string,
	facts []domain.BaselineFact,
	requested map[string]bool,
	maxRecords int,
) bool {
	for _, fact := range facts {
		if len(*edges) >= maxRecords {
			return true
		}
		origin, entityIDs, ok := r.projectionFactPair(querySpacePath, fact, requested)
		if !ok {
			continue
		}
		if appendProjectionFactEdges(
			r, edges, seen, origin, fact, entityIDs, requested, maxRecords,
		) {
			return true
		}
	}
	return false
}

func (r *actorBoundedGraphReader) projectionFactPair(
	querySpacePath string,
	fact domain.BaselineFact,
	requested map[string]bool,
) (string, []string, bool) {
	if !projectionFactEligible(fact) {
		return "", nil, false
	}
	origin := fact.OriginSpace
	if origin == "" {
		origin = querySpacePath
	}
	if origin != querySpacePath && !r.originReadable(origin) {
		return "", nil, false
	}
	entityIDs, ok := r.readableProjectionEntities(fact)
	if !ok || len(entityIDs) < 2 || !containsRequestedEntity(entityIDs, requested) {
		return "", nil, false
	}
	return origin, entityIDs, true
}

func containsRequestedEntity(entityIDs []string, requested map[string]bool) bool {
	for _, id := range entityIDs {
		if requested[id] {
			return true
		}
	}
	return false
}

func appendProjectionFactEdges(
	r *actorBoundedGraphReader,
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	origin string,
	fact domain.BaselineFact,
	entityIDs []string,
	requested map[string]bool,
	maxRecords int,
) bool {
	claimID := baselineProjectionClaimID(origin, fact)
	for _, from := range entityIDs {
		if !requested[from] {
			continue
		}
		for _, to := range entityIDs {
			if to == from {
				continue
			}
			if len(*edges) >= maxRecords {
				return true
			}
			appendProjectionEdge(r, edges, seen, origin, fact.Predicate, claimID, from, to)
		}
	}
	return false
}

func appendProjectionEdge(
	r *actorBoundedGraphReader,
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	origin, predicate, claimID, from, to string,
) {
	edgeID := "projection|" + claimID + "|" + from + "|" + to
	if seen[edgeID] {
		return
	}
	seen[edgeID] = true
	neighborSpace := origin
	if meta, exists := r.cat.EntityRegistry[to]; exists && meta.OwnerSpacePath != "" {
		neighborSpace = meta.OwnerSpacePath
	}
	*edges = append(*edges, domain.EntityNeighborEdge{
		EdgeID:            edgeID,
		NeighborEntityID:  to,
		NeighborSpacePath: neighborSpace,
		Predicate:         predicate,
		OriginSpacePath:   origin,
		ClaimID:           claimID,
	})
}

func projectionFactEligible(fact domain.BaselineFact) bool {
	if strings.TrimSpace(fact.Predicate) == "" {
		return false
	}
	return !strings.HasPrefix(fact.Predicate, candidatePredicate)
}

func (r *actorBoundedGraphReader) readableProjectionEntities(
	fact domain.BaselineFact,
) ([]string, bool) {
	indexes := projectionRoleIndexes(fact)
	if len(indexes) < 2 {
		return nil, false
	}
	entityIDs := make([]string, 0, len(indexes))
	seen := make(map[string]bool, len(indexes))
	for _, idx := range indexes {
		if idx < 0 || idx >= len(fact.Args) {
			continue
		}
		arg := strings.TrimSpace(fact.Args[idx])
		if arg == "" || seen[arg] {
			continue
		}
		if !r.entityReadable(arg) {
			return nil, false
		}
		seen[arg] = true
		entityIDs = append(entityIDs, arg)
	}
	if len(entityIDs) < 2 {
		return nil, false
	}
	return entityIDs, true
}

func projectionRoleIndexes(fact domain.BaselineFact) []int {
	if len(fact.EntityRoleIndexes) > 0 {
		return fact.EntityRoleIndexes
	}
	indexes := make([]int, 0, len(fact.Args))
	for i, arg := range fact.Args {
		if strings.Contains(arg, ":") {
			indexes = append(indexes, i)
		}
	}
	if len(indexes) > 0 {
		return indexes
	}
	return nonScalarIndexes(len(fact.Args), nil)
}

func baselineProjectionClaimID(origin string, fact domain.BaselineFact) string {
	h := sha256.New()
	h.Write([]byte(origin))
	h.Write([]byte{0})
	h.Write([]byte(fact.Predicate))
	roots := append([]string(nil), fact.RootObsIDs...)
	sort.Strings(roots)
	for _, arg := range fact.Args {
		h.Write([]byte{0})
		h.Write([]byte(arg))
	}
	for _, root := range roots {
		h.Write([]byte{1})
		h.Write([]byte(root))
	}
	return "projection:" + hex.EncodeToString(h.Sum(nil)[:12])
}

func errorsIsBudget(err error) bool {
	return errors.Is(err, errQueryBudgetExhausted)
}
