package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	overlayEvalDefaultMaxCreatedFacts = 10000
	overlayEvalHardMaxCreatedFacts    = 50000
	overlayEvalTruncationReason       = "EVAL_FACT_LIMIT_EXCEEDED"
	overlayBaseCoherenceAttempts      = 3
)

type overlayEvalReq struct {
	Rev             *uint64 `json:"rev"`
	IncludeWorking  *bool   `json:"include_working"`
	MaxCreatedFacts *int    `json:"max_created_facts"`
}

type overlayEvalResp struct {
	Snapshot          *domain.EvalSnapshot    `json:"snapshot"`
	FactStatusDiff    []domain.FactStatusDiff `json:"fact_status_diff"`
	Warnings          []overlayEvalWarning    `json:"warnings"`
	StaticDiagnostics []overlayEvalDiagnostic `json:"static_diagnostics"`
	Truncated         bool                    `json:"truncated"`
	TruncationReason  string                  `json:"truncation_reason"`
}

type overlayEvalWarning struct {
	Code    string `json:"code"`
	ItemKey string `json:"item_key"`
	Message string `json:"message"`
}

type overlayEvalDiagnostic struct {
	Code      string `json:"code"`
	ItemKey   string `json:"item_key"`
	RuleID    string `json:"rule_id,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Message   string `json:"message"`
}

type overlayReadParams struct {
	rev            uint64
	includeWorking bool
}

func parseOverlayQuery(r *http.Request) (url.Values, *overlayError) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid query string")
	}
	return query, nil
}

func overlayReadParamsFromQuery(query url.Values) (overlayReadParams, *overlayError) {
	var params overlayReadParams
	if raw := query.Get("rev"); raw != "" {
		rev, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return overlayReadParams{}, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid rev")
		}
		params.rev = rev
	}
	if raw := query.Get("include_working"); raw != "" {
		include, err := strconv.ParseBool(raw)
		if err != nil {
			return overlayReadParams{}, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid include_working")
		}
		params.includeWorking = include
	}
	return params, nil
}

func validateOverlayReadRevision(rev uint64, includeWorking bool, currentRev uint64) *overlayError {
	if rev > currentRev {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "rev exceeds current revision")
	}
	if rev > 0 && rev < currentRev && includeWorking {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "include_working requires the latest revision")
	}
	return nil
}

// overlayCollectEffectiveOntology mirrors wikiCollectEffectiveOntology but
// resolves imports using the requesting principal, matching the normal
// QueryEvalSnapshot read path.
func overlayCollectEffectiveOntology(
	ctx context.Context,
	client *ActorClient,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	ownerSpace string,
	ownerState *domain.SpaceState,
) ([]domain.OntologyLayer, *overlayError) {
	owner, err := domain.NormalizeSpacePath(ownerSpace)
	if err != nil {
		return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	if ownerState == nil {
		ownerState, err = client.rawState(ctx, owner)
		if err != nil || ownerState == nil {
			return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
	}
	local := wikiSpaceEffectiveLayer(access.catalog, owner, ownerState.Ontology)
	imports := make([]domain.ImportedOntology, 0)
	if node, ok := access.catalog.Spaces[owner]; ok {
		for _, imp := range node.Imports {
			target, normErr := domain.NormalizeSpacePath(imp.SpacePath)
			if normErr != nil {
				return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
			}
			if _, exists := access.catalog.Spaces[target]; !exists {
				continue
			}
			if !importReadable(access.catalog, principal, target) {
				continue
			}
			targetState, stateErr := client.rawState(ctx, target)
			if stateErr != nil || targetState == nil {
				return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
			}
			imports = append(imports, domain.ImportedOntology{
				SpacePath: target,
				Import:    imp,
				Layer:     wikiSpaceEffectiveLayer(access.catalog, target, targetState.Ontology),
			})
		}
	}
	merged, mergeErr := domain.MergeImportedOntologies(access.catalog, principal, owner, local, imports)
	if mergeErr != nil {
		return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	effective := domain.ResolveEffectiveOntology([]domain.OntologyLayer{merged}, domain.NewOntologyLayer(), nil, "")
	return []domain.OntologyLayer{{Terms: effective.Terms, Rules: effective.Rules, Principles: effective.Principles}}, nil
}

func overlayIsEvalFactLimit(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, domain.ErrEvalFactLimitExceeded) {
		return true
	}
	// Dapr transports actor errors as text; preserve the sentinel match across
	// that RPC boundary.
	return strings.Contains(err.Error(), domain.ErrEvalFactLimitExceeded.Error())
}

func (h *overlayHandlers) overlayBaseState(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
) (*domain.SpaceState, []domain.OntologyLayer, *overlayError) {
	for attempt := 0; attempt < overlayBaseCoherenceAttempts; attempt++ {
		resp, err := h.service.client.QuerySpace(ctx, access.meta.SpacePath, space.QuerySpaceReq{
			SpacePath: access.meta.SpacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil || resp == nil || resp.State == nil {
			return nil, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		state := resp.State
		ontos, oerr := overlayCollectEffectiveOntology(ctx, h.service.client, access, principal, access.meta.SpacePath, state)
		if oerr != nil {
			return nil, nil, oerr
		}
		epochResp, epochErr := h.service.client.QuerySpace(ctx, access.meta.SpacePath, space.QuerySpaceReq{
			SpacePath: access.meta.SpacePath,
			Kind:      space.QueryEpoch,
		})
		if epochErr != nil || epochResp == nil {
			return nil, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		if epochResp.Epoch == domain.SpaceEpoch(state.NextSeq, state.NextRevID) {
			return state, ontos, nil
		}
	}
	return nil, nil, overlayErr(http.StatusConflict, "STALE_EPOCH", "base space changed during overlay preview")
}

func parseOverlayEvalRequest(
	w http.ResponseWriter,
	r *http.Request,
	access overlayAccess,
) (overlayReadParams, overlayEvalReq, bool) {
	query, oerr := parseOverlayQuery(r)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return overlayReadParams{}, overlayEvalReq{}, false
	}
	params, oerr := overlayReadParamsFromQuery(query)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return overlayReadParams{}, overlayEvalReq{}, false
	}
	body, _, ok := readOverlayJSON(w, r)
	if !ok {
		return overlayReadParams{}, overlayEvalReq{}, false
	}
	var req overlayEvalReq
	if !unmarshalOverlayBody(w, body, &req) {
		return overlayReadParams{}, overlayEvalReq{}, false
	}
	if req.Rev != nil {
		params.rev = *req.Rev
	}
	if req.IncludeWorking != nil {
		params.includeWorking = *req.IncludeWorking
	}
	if oerr := validateOverlayReadRevision(params.rev, params.includeWorking, access.meta.CurrentRev); oerr != nil {
		writeOverlayFailure(w, oerr)
		return overlayReadParams{}, overlayEvalReq{}, false
	}
	return params, req, true
}

func overlayEvalFactCap(req overlayEvalReq) int {
	if req.MaxCreatedFacts == nil || *req.MaxCreatedFacts <= 0 {
		return overlayEvalDefaultMaxCreatedFacts
	}
	maxFacts := *req.MaxCreatedFacts
	if maxFacts > overlayEvalHardMaxCreatedFacts {
		maxFacts = overlayEvalHardMaxCreatedFacts
	}
	return maxFacts
}

func overlayEvalOptions(req overlayEvalReq) domain.EvalOptions {
	return domain.EvalOptions{MaxCreatedFacts: overlayEvalFactCap(req)}
}

type overlayEvalBase struct {
	state     *domain.SpaceState
	ontos     []domain.OntologyLayer
	snapshot  *domain.EvalSnapshot
	truncated bool
}

func (h *overlayHandlers) overlayEvalBase(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	opts domain.EvalOptions,
) (overlayEvalBase, *overlayError) {
	for attempt := 0; attempt < overlayBaseCoherenceAttempts; attempt++ {
		resp, err := h.service.client.QuerySpace(ctx, access.meta.SpacePath, space.QuerySpaceReq{
			SpacePath: access.meta.SpacePath,
			Kind:      space.QueryRawState,
		})
		if err != nil || resp == nil || resp.State == nil {
			return overlayEvalBase{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		state := resp.State
		ontos, oerr := overlayCollectEffectiveOntology(ctx, h.service.client, access, principal, access.meta.SpacePath, state)
		if oerr != nil {
			return overlayEvalBase{}, oerr
		}
		snapResp, snapErr := h.service.client.QuerySpace(ctx, access.meta.SpacePath, space.QuerySpaceReq{
			SpacePath:          access.meta.SpacePath,
			Kind:               space.QueryEvalSnapshot,
			AncestorOntologies: ontos,
			EvalOpts:           opts,
		})
		truncated := overlayIsEvalFactLimit(snapErr)
		if snapErr != nil && !truncated {
			return overlayEvalBase{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		if !truncated && (snapResp == nil || snapResp.Snapshot == nil) {
			return overlayEvalBase{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		epochResp, epochErr := h.service.client.QuerySpace(ctx, access.meta.SpacePath, space.QuerySpaceReq{
			SpacePath: access.meta.SpacePath,
			Kind:      space.QueryEpoch,
		})
		if epochErr != nil || epochResp == nil {
			return overlayEvalBase{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
		}
		if epochResp.Epoch != domain.SpaceEpoch(state.NextSeq, state.NextRevID) {
			continue
		}
		if truncated {
			return overlayEvalBase{state: state, ontos: ontos, truncated: true}, nil
		}
		return overlayEvalBase{state: state, ontos: ontos, snapshot: snapResp.Snapshot}, nil
	}
	return overlayEvalBase{}, overlayErr(http.StatusConflict, "STALE_EPOCH", "base space changed during overlay preview")
}

func evaluateOverlaySnapshot(
	baseState *domain.SpaceState,
	ontos []domain.OntologyLayer,
	items map[string]domain.OverlayItem,
	opts domain.EvalOptions,
) (*domain.EvalSnapshot, bool, []overlayEvalDiagnostic, *overlayError) {
	synthetic, err := domain.SynthesizeOverlaySpaceState(*baseState, ontos, items)
	if err != nil {
		if overlayCorrectableSynthesisError(err) {
			return nil, false, overlaySynthesisDiagnostics(*baseState, ontos, items, err), nil
		}
		return nil, false, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	onto := domain.ResolveEffectiveOntology(ontos, synthetic.Ontology, nil, "")
	overlaySnap, err := domain.EvaluateSpace(onto, nil, synthetic.Ledger, opts)
	if err != nil {
		if overlayIsEvalFactLimit(err) {
			return nil, true, nil, nil
		}
		if errors.Is(err, domain.ErrInvalidInput) {
			return nil, false, nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid overlay evaluation")
		}
		return nil, false, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	return &overlaySnap, false, nil, nil
}

func overlayCorrectableSynthesisError(err error) bool {
	return errors.Is(err, domain.ErrInvalidMangleRule) ||
		errors.Is(err, domain.ErrInvalidInput) ||
		errors.Is(err, domain.ErrInvalidMention) ||
		errors.Is(err, domain.ErrInvalidClaim) ||
		errors.Is(err, domain.ErrInvalidTombstone) ||
		errors.Is(err, domain.ErrUnknownEntityKind) ||
		errors.Is(err, domain.ErrConflictingID)
}

func overlaySynthesisDiagnostics(
	baseState domain.SpaceState,
	ontos []domain.OntologyLayer,
	items map[string]domain.OverlayItem,
	err error,
) []overlayEvalDiagnostic {
	key, item := overlayLocateSynthesisItem(baseState, ontos, items, err)
	diag := overlayEvalDiagnostic{
		Code:      overlaySynthesisDiagnosticCode(err),
		ItemKey:   key,
		Predicate: overlayFirstQuotedToken(err.Error()),
		Message:   err.Error(),
	}
	if item.RuleDef != nil {
		diag.RuleID = item.RuleDef.ID
		if diag.Predicate == "" {
			diag.Predicate = item.RuleDef.HeadPredicate
		}
	}
	return []overlayEvalDiagnostic{diag}
}

func overlaySynthesisDiagnosticCode(err error) string {
	switch {
	case errors.Is(err, domain.ErrInvalidMangleRule):
		return "INVALID_MANGLE_RULE"
	case errors.Is(err, domain.ErrInvalidMention):
		return "INVALID_MENTION"
	case errors.Is(err, domain.ErrInvalidClaim):
		return "INVALID_CLAIM"
	case errors.Is(err, domain.ErrInvalidTombstone):
		return "INVALID_TOMBSTONE"
	case errors.Is(err, domain.ErrUnknownEntityKind):
		return "UNKNOWN_ENTITY_KIND"
	default:
		return "INVALID_OVERLAY_STATE"
	}
}

func overlayFirstQuotedToken(message string) string {
	start := strings.IndexByte(message, '"')
	if start < 0 {
		return ""
	}
	rest := message[start+1:]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return ""
	}
	return rest[:end]
}

type overlayOrderedItem struct {
	key  string
	item domain.OverlayItem
}

func overlaySynthesisOrder(items map[string]domain.OverlayItem) []overlayOrderedItem {
	groups := make([][]overlayOrderedItem, 8)
	for _, key := range slices.Sorted(maps.Keys(items)) {
		item := items[key]
		rank := 7
		switch item.Kind {
		case domain.ItemTermDef:
			rank = 0
		case domain.ItemRuleDef:
			rank = 1
		case domain.ItemPrincipleCard:
			rank = 2
		case domain.ItemObservation:
			rank = 3
		case domain.ItemMention:
			rank = 4
		case domain.ItemClaim:
			rank = 5
		case domain.ItemMentionLink:
			rank = 6
		case domain.ItemTombstone:
			rank = 7
		}
		groups[rank] = append(groups[rank], overlayOrderedItem{key: key, item: item})
	}
	ordered := make([]overlayOrderedItem, 0, len(items))
	for _, group := range groups {
		ordered = append(ordered, group...)
	}
	return ordered
}

func overlayLocateSynthesisItem(
	baseState domain.SpaceState,
	ontos []domain.OntologyLayer,
	items map[string]domain.OverlayItem,
	err error,
) (string, domain.OverlayItem) {
	ordered := overlaySynthesisOrder(items)
	quoted := overlayFirstQuotedToken(err.Error())
	if quoted != "" {
		for _, entry := range ordered {
			if entry.item.RuleDef != nil &&
				(strings.Contains(entry.item.RuleDef.MangleClause, quoted) || entry.item.RuleDef.ID == quoted) {
				return entry.key, entry.item
			}
		}
	}
	prefix := make(map[string]domain.OverlayItem, len(ordered))
	const maxProbeItems = 256
	for i, entry := range ordered {
		if i >= maxProbeItems {
			break
		}
		prefix[entry.key] = entry.item
		if _, synthErr := domain.SynthesizeOverlaySpaceState(baseState, ontos, prefix); synthErr != nil {
			return entry.key, entry.item
		}
	}
	return "", domain.OverlayItem{}
}

func overlayEvalWarnings(items map[string]domain.OverlayItem) []overlayEvalWarning {
	warnings := make([]overlayEvalWarning, 0)
	for _, key := range slices.Sorted(maps.Keys(items)) {
		item := items[key]
		switch item.Kind {
		case domain.ItemRuleDef:
			if item.RuleDef == nil {
				warnings = append(warnings, overlayEvalWarning{
					Code: "EMPTY_OVERLAY_ITEM", ItemKey: key, Message: "staged rule has no payload and will be ignored",
				})
				continue
			}
			if item.RuleDef.Lifecycle != domain.LifecycleActive {
				warnings = append(warnings, overlayEvalWarning{
					Code: "RULE_NOT_ACTIVE", ItemKey: key,
					Message: "staged rule is not active and will not affect evaluation",
				})
			}
		case domain.ItemTermDef:
			if item.TermDef == nil {
				warnings = append(warnings, overlayEvalWarning{
					Code: "EMPTY_OVERLAY_ITEM", ItemKey: key, Message: "staged term has no payload and will be ignored",
				})
				continue
			}
			if item.TermDef.Lifecycle != domain.LifecycleActive {
				warnings = append(warnings, overlayEvalWarning{
					Code: "TERM_NOT_ACTIVE", ItemKey: key,
					Message: "staged term is not active and will not affect evaluation",
				})
			}
		}
	}
	return warnings
}

func (h *overlayHandlers) handleOverlayEval(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	overlayID := resolveRouteParam(r, "overlayID")
	access, oerr := h.service.loadOverlay(r.Context(), authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	params, req, ok := parseOverlayEvalRequest(w, r, access)
	if !ok {
		return
	}
	items, err := h.service.store.LoadOverlayMaterializedItems(r.Context(), overlayID, params.rev, params.includeWorking)
	if err != nil {
		writeOverlayFailure(w, overlayStoreFailure(err))
		return
	}
	opts := overlayEvalOptions(req)
	warnings := overlayEvalWarnings(items)
	base, oerr := h.overlayEvalBase(r.Context(), access, principal, opts)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if base.truncated {
		WriteJSON(w, http.StatusOK, overlayEvalResp{
			FactStatusDiff:    []domain.FactStatusDiff{},
			Warnings:          warnings,
			StaticDiagnostics: []overlayEvalDiagnostic{},
			Truncated:         true,
			TruncationReason:  overlayEvalTruncationReason,
		})
		return
	}
	if len(items) == 0 {
		WriteJSON(w, http.StatusOK, overlayEvalResp{
			Snapshot:          base.snapshot,
			FactStatusDiff:    []domain.FactStatusDiff{},
			Warnings:          warnings,
			StaticDiagnostics: []overlayEvalDiagnostic{},
		})
		return
	}
	overlaySnap, truncated, diagnostics, oerr := evaluateOverlaySnapshot(base.state, base.ontos, items, opts)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if len(diagnostics) > 0 {
		WriteJSON(w, http.StatusOK, overlayEvalResp{
			Snapshot:          base.snapshot,
			FactStatusDiff:    []domain.FactStatusDiff{},
			Warnings:          warnings,
			StaticDiagnostics: diagnostics,
		})
		return
	}
	if truncated {
		WriteJSON(w, http.StatusOK, overlayEvalResp{
			FactStatusDiff:    []domain.FactStatusDiff{},
			Warnings:          warnings,
			StaticDiagnostics: []overlayEvalDiagnostic{},
			Truncated:         true,
			TruncationReason:  overlayEvalTruncationReason,
		})
		return
	}
	WriteJSON(w, http.StatusOK, overlayEvalResp{
		Snapshot:          overlaySnap,
		FactStatusDiff:    overlayFactStatusDiff(base.snapshot.Facts, overlaySnap.Facts),
		Warnings:          warnings,
		StaticDiagnostics: []overlayEvalDiagnostic{},
	})
}

func overlayFactStatusDiff(before, after map[string]domain.GroundedFact) []domain.FactStatusDiff {
	keys := make(map[string]bool, len(before)+len(after))
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	ordered := slices.Sorted(maps.Keys(keys))
	changes := make([]domain.FactStatusDiff, 0)
	for _, key := range ordered {
		beforeFact, hasBefore := before[key]
		afterFact, hasAfter := after[key]
		beforeStatus := domain.StatusUnknown
		if hasBefore {
			beforeStatus = beforeFact.Status
		}
		afterStatus := domain.StatusUnknown
		if hasAfter {
			afterStatus = afterFact.Status
		}
		added, removed := overlayFactRootDelta(beforeFact, afterFact, hasBefore, hasAfter)
		if beforeStatus == afterStatus && len(added) == 0 && len(removed) == 0 {
			continue
		}
		changes = append(changes, domain.FactStatusDiff{
			FactKey:      key,
			BeforeStatus: beforeStatus,
			AfterStatus:  afterStatus,
			AddedRoots:   added,
			RemovedRoots: removed,
		})
	}
	return changes
}

func overlayFactRootDelta(
	before, after domain.GroundedFact,
	hasBefore, hasAfter bool,
) ([]string, []string) {
	beforeRoots := make(map[string]bool)
	if hasBefore {
		overlayAddFactRoots(beforeRoots, before)
	}
	afterRoots := make(map[string]bool)
	if hasAfter {
		overlayAddFactRoots(afterRoots, after)
	}
	var added, removed []string
	for root := range afterRoots {
		if !beforeRoots[root] {
			added = append(added, root)
		}
	}
	for root := range beforeRoots {
		if !afterRoots[root] {
			removed = append(removed, root)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func overlayAddFactRoots(dst map[string]bool, fact domain.GroundedFact) {
	for _, root := range fact.SupportingRootObsIDs {
		dst[root] = true
	}
	for _, root := range fact.RefutingRootObsIDs {
		dst[root] = true
	}
}

func overlayAnchorEntityID(anchorRef string) (string, bool) {
	entityID, ok := strings.CutPrefix(anchorRef, "entity:")
	if !ok || entityID == "" {
		return "", false
	}
	return entityID, true
}
