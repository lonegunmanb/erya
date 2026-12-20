package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type spaceServer struct {
	client *ActorClient
}

type applyMutationRequest struct {
	SpacePath            string               `json:"space_path"`
	ViaSymlinkLinkID     string               `json:"via_symlink_link_id,omitempty"`
	ExpectedSymlinkEpoch uint64               `json:"expected_symlink_epoch,omitempty"`
	Summary              string               `json:"summary"`
	Mutation             domain.WriteMutation `json:"mutation"`
}

type reviewPendingRequest struct {
	SpacePath string `json:"space_path"`
	Approve   bool   `json:"approve"`
	Comment   string `json:"comment"`
}

type rollbackBotRequest struct {
	SpacePath string                `json:"space_path"`
	Req       domain.BotRollbackReq `json:"req"`
}

type querySpaceRequest struct {
	SpacePath     string             `json:"space_path"`
	Kind          space.QueryKind    `json:"kind"`
	CaseID        string             `json:"case_id,omitempty"`
	EvalOpts      domain.EvalOptions `json:"eval_opts,omitempty"`
	FromRevID     uint64             `json:"from_rev_id,omitempty"`
	ToRevID       uint64             `json:"to_rev_id,omitempty"`
	CandidateRule *domain.RuleDef    `json:"candidate_rule,omitempty"`
	MaskAfterSeq  uint64             `json:"mask_after_seq,omitempty"`
}

type hoistRequest struct {
	ChildSpacePath    string                `json:"child_space_path"`
	AncestorSpacePath string                `json:"ancestor_space_path"`
	OpID              string                `json:"op_id"`
	Hoist             domain.HoistEntityReq `json:"hoist"`
}

func newSpaceHandlers(client *ActorClient) *spaceServer {
	return &spaceServer{client: client}
}

func resolvePendingID(r *http.Request) string {
	raw := chi.URLParam(r, "pendingID")
	if r.URL.RawPath == "" {
		return raw
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return raw
	}
	return decoded
}

func (s *spaceServer) handleApplyMutation(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req applyMutationRequest
	if !decodeOrFail(w, r, &req, "space_path", "summary", "mutation") {
		return
	}
	releaseLease, ok := s.acquireWriteThroughLease(w, r, principal, req)
	if !ok {
		return
	}
	if releaseLease != nil {
		defer releaseLease()
	}
	snap, ok := s.snapshotFor(w, r, principal)
	if !ok {
		return
	}
	actorReq, err := s.buildApplyMutationReq(r.Context(), snap.Catalog, principal, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	resp, err := s.client.ApplySpaceMutation(r.Context(), actorReq)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	status := http.StatusOK
	if resp.Result.Outcome == domain.OutcomeQueuedForReview {
		status = http.StatusAccepted
	}
	WriteJSON(w, status, resp)
}

func (s *spaceServer) buildApplyMutationReq(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req applyMutationRequest,
) (space.ApplyMutationReq, error) {
	target, link, err := resolveMutationTarget(cat, principal, req)
	if err != nil {
		return space.ApplyMutationReq{}, err
	}
	ancestors, err := s.client.CollectAncestorOntologies(ctx, cat, target)
	if err != nil {
		return space.ApplyMutationReq{}, err
	}
	out := space.ApplyMutationReq{
		SpacePath:          target,
		Catalog:            cat,
		AncestorOntologies: ancestors,
		Principal:          principal,
		Summary:            req.Summary,
		Mutation:           req.Mutation,
	}
	if link != nil {
		if req.ViaSymlinkLinkID != "" {
			out.ViaSymlink = link.ViaSpacePath
		}
		out.NotifyViaSpace = link.ViaSpacePath
		out.NotifyLinkID = link.LinkID
	}
	return out, nil
}

func resolveMutationTarget(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req applyMutationRequest,
) (string, *domain.SymlinkDef, error) {
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return "", nil, err
	}
	if req.ViaSymlinkLinkID != "" {
		resolved, resolveErr := domain.ResolveWriteThroughTarget(
			cat, norm, req.ViaSymlinkLinkID, req.ExpectedSymlinkEpoch, principal,
		)
		if resolveErr != nil {
			return "", nil, resolveErr
		}
		return resolved.HostSpacePath, &resolved, nil
	}
	return norm, firstActiveLinkForHost(cat, norm), nil
}

func firstActiveLinkForHost(cat domain.CatalogState, hostPath string) *domain.SymlinkDef {
	links := make([]domain.SymlinkDef, 0)
	for _, link := range cat.Symlinks {
		if link.Active && link.HostSpacePath == hostPath {
			links = append(links, link)
		}
	}
	if len(links) == 0 {
		return nil
	}
	slices.SortFunc(links, func(a, b domain.SymlinkDef) int {
		return strings.Compare(a.LinkID, b.LinkID)
	})
	return &links[0]
}

func (s *spaceServer) snapshotFor(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
) (*catalog.GetCatalogResp, bool) {
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return nil, false
	}
	return snap, true
}

func (s *spaceServer) handleReviewPending(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	pendingID := resolvePendingID(r)
	if pendingID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid pending id")
		return
	}
	var req reviewPendingRequest
	if !decodeOrFail(w, r, &req, "space_path", "approve", "comment") {
		return
	}
	snap, ok := s.snapshotFor(w, r, principal)
	if !ok {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snap.Catalog, norm)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	notifyVia, hoist := s.pendingNotificationAndHoist(r.Context(), norm, pendingID)
	resp, err := s.client.ReviewPending(r.Context(), space.ReviewPendingReq{
		SpacePath:          norm,
		Catalog:            snap.Catalog,
		AncestorOntologies: ancestors,
		Reviewer:           principal,
		PendingID:          pendingID,
		NotifyViaSpace:     notifyVia,
		Approve:            req.Approve,
		Comment:            req.Comment,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	if req.Approve && hoist != nil && resp.Result.Outcome == domain.OutcomeCommitted {
		if err := s.completeHoistRedirect(
			r.Context(), pendingID, principal, hoist.FromSpace, norm, hoist.EntityID, hoist.AnchorID,
		); err != nil {
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) handleRollbackBot(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req rollbackBotRequest
	if !decodeOrFail(w, r, &req, "space_path", "req") {
		return
	}
	snap, ok := s.snapshotFor(w, r, principal)
	if !ok {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snap.Catalog, norm)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	resp, err := s.client.RollbackBotBatch(r.Context(), space.RollbackBotReq{
		SpacePath:          norm,
		Catalog:            snap.Catalog,
		AncestorOntologies: ancestors,
		Admin:              principal,
		Req:                req.Req,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) handleQuerySpace(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req querySpaceRequest
	if !decodeOrFail(w, r, &req, "space_path", "kind") {
		return
	}
	if !validQueryKind(req.Kind) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query kind")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	snap, ok := s.snapshotFor(w, r, principal)
	if !ok {
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, norm)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !perm.Has(domain.PermRead) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "space read permission required")
		return
	}
	if status, code, ok := s.validateQueryExpectations(r.Context(), norm, req); !ok {
		WriteError(w, status, code, "query validation failed")
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snap.Catalog, norm)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	resp, err := s.client.QuerySpace(r.Context(), space.QuerySpaceReq{
		SpacePath:          norm,
		Kind:               req.Kind,
		AncestorOntologies: ancestors,
		CaseID:             req.CaseID,
		EvalOpts:           req.EvalOpts,
		FromRevID:          req.FromRevID,
		ToRevID:            req.ToRevID,
		CandidateRule:      req.CandidateRule,
		MaskAfterSeq:       req.MaskAfterSeq,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) validateQueryExpectations(
	ctx context.Context,
	spacePath string,
	req querySpaceRequest,
) (int, string, bool) {
	if req.Kind == space.QueryReplayRule && req.CandidateRule == nil {
		return http.StatusBadRequest, "INVALID_MANGLE_RULE", false
	}
	if req.Kind != space.QueryRevisionDiff {
		return 0, "", true
	}
	raw, err := s.rawState(ctx, spacePath)
	if err != nil {
		return 0, "", true
	}
	revisions := make(map[uint64]struct{}, len(raw.Revisions))
	for _, rev := range raw.Revisions {
		revisions[rev.RevID] = struct{}{}
	}
	if _, ok := revisions[req.ToRevID]; !ok {
		return http.StatusNotFound, "REVISION_NOT_FOUND", false
	}
	if req.FromRevID != 0 {
		if _, ok := revisions[req.FromRevID]; !ok {
			return http.StatusNotFound, "REVISION_NOT_FOUND", false
		}
	}
	return 0, "", true
}

func validQueryKind(kind space.QueryKind) bool {
	switch kind {
	case space.QueryRawState, space.QueryEvalSnapshot, space.QueryRevisionDiff, space.QueryReplayRule:
		return true
	default:
		return false
	}
}

func (s *spaceServer) handleHoist(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req hoistRequest
	if !decodeOrFail(w, r, &req, "child_space_path", "ancestor_space_path", "op_id", "hoist") {
		return
	}
	child, ancestor, err := validateHoistPaths(req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if strings.TrimSpace(req.OpID) == "" || req.OpID == "none" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "op_id is required")
		return
	}
	begin, err := s.client.BeginCoordination(r.Context(), catalog.BeginCoordReq{
		OpID: req.OpID, Actor: principal, SpacePath: ancestor,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !begin.Started {
		WriteError(w, http.StatusConflict, "COORDINATION_BUSY", "coordination is busy")
		return
	}
	opCtx, cancel := detachedOperationContext(r.Context(), hoistOperationTimeout)
	defer cancel()
	committed := false
	defer func() {
		if !committed {
			_, _ = s.client.FinishCoordination(opCtx, catalog.FinishCoordReq{OpID: req.OpID, Abort: true})
		}
	}()
	s.executeHoist(opCtx, w, principal, req, child, ancestor, &committed)
}

func validateHoistPaths(req hoistRequest) (string, string, error) {
	child, err := domain.NormalizeSpacePath(req.ChildSpacePath)
	if err != nil {
		return "", "", err
	}
	ancestor, err := domain.NormalizeSpacePath(req.AncestorSpacePath)
	if err != nil {
		return "", "", err
	}
	if child == ancestor || domain.IsStrictAncestor(child, ancestor) {
		return "", "", domain.ErrDemotionForbidden
	}
	if !domain.IsStrictAncestor(ancestor, child) {
		return "", "", domain.ErrInvalidHoistTarget
	}
	return child, ancestor, nil
}

func (s *spaceServer) executeHoist(
	ctx context.Context,
	w http.ResponseWriter,
	principal protocol.CallerPrincipal,
	req hoistRequest,
	child, ancestor string,
	committed *bool,
) {
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	childState, err := s.rawState(ctx, child)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ancestorState, err := s.rawState(ctx, ancestor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	parents, err := s.client.CollectAncestorOntologies(ctx, snap.Catalog, ancestor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if _, _, _, err := domain.PlanAndApplyHoist(
		snap.Catalog, parents, childState, ancestorState, principal, req.Hoist,
	); err != nil {
		writeDomainError(w, err)
		return
	}
	mutation, err := domain.BuildHoistAncestorMutation(childState, ancestorState, principal, req.Hoist)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	hoistIntent := &domain.PendingHoistIntent{
		FromSpace: child, EntityID: req.Hoist.CanonicalEntityID, AnchorID: req.Hoist.GlobalAnchorID,
	}
	resp, err := s.client.ApplySpaceMutation(ctx, space.ApplyMutationReq{
		SpacePath: ancestor, Catalog: snap.Catalog, AncestorOntologies: parents,
		Principal: principal, Summary: req.Hoist.Summary, Mutation: mutation,
		Hoist: hoistIntent,
	})
	if err != nil {
		recovered, ok := s.recoverHoistOutcome(ctx, ancestor, ancestorState, req.Hoist.Summary, mutation)
		if !ok {
			writeDomainError(w, err)
			return
		}
		resp = recovered
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	if resp.Result.Outcome == domain.OutcomeQueuedForReview {
		WriteJSON(w, http.StatusAccepted, resp)
		return
	}
	finish, err := s.client.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID: req.OpID, OldHostPath: child, NewHostPath: ancestor,
		OldEntityID: req.Hoist.CanonicalEntityID, NewAnchorID: req.Hoist.GlobalAnchorID,
	})
	if err != nil || finish == nil || !finish.Finished {
		writeInternalError(w)
		return
	}
	*committed = true
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) rawState(ctx context.Context, spacePath string) (domain.SpaceState, error) {
	resp, err := s.client.QuerySpace(ctx, space.QuerySpaceReq{SpacePath: spacePath, Kind: space.QueryRawState})
	if err != nil {
		return domain.SpaceState{}, err
	}
	if resp == nil || resp.State == nil {
		return domain.SpaceState{}, errors.New("server: missing raw state")
	}
	return *resp.State, nil
}

func writeSpaceRejected(w http.ResponseWriter, code string) {
	status := statusForErrorCode(code)
	if status == http.StatusInternalServerError {
		writeInternalError(w)
		return
	}
	WriteError(w, status, code, "space operation rejected")
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidSpacePath):
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
	case errors.Is(err, domain.ErrSpaceNotFound):
		WriteError(w, http.StatusNotFound, "SPACE_NOT_FOUND", "space not found")
	case errors.Is(err, domain.ErrPermissionDenied), errors.Is(err, domain.ErrGovernanceHumanOnly):
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
	case errors.Is(err, domain.ErrAgentModeReadOnly):
		WriteError(w, http.StatusForbidden, "AGENT_MODE_READ_ONLY", "space is read-only for agents")
	case errors.Is(err, domain.ErrSymlinkReadOnly):
		WriteError(w, http.StatusForbidden, "SYMLINK_READ_ONLY", "symlink is read-only")
	case errors.Is(err, domain.ErrDemotionForbidden):
		WriteError(w, http.StatusForbidden, "DEMOTION_FORBIDDEN", "downward hoist is forbidden")
	case errors.Is(err, domain.ErrEntityNotFound):
		WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found")
	case errors.Is(err, domain.ErrPendingNotFound):
		WriteError(w, http.StatusNotFound, "PENDING_NOT_FOUND", "pending revision not found")
	case errors.Is(err, domain.ErrRevisionNotFound):
		WriteError(w, http.StatusNotFound, "REVISION_NOT_FOUND", "revision not found")
	case errors.Is(err, domain.ErrStaleSymlinkEpoch):
		WriteError(w, http.StatusConflict, "STALE_EPOCH", "stale symlink epoch")
	case errors.Is(err, domain.ErrReviewCommentEmpty):
		WriteError(w, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", "review comment is required")
	case errors.Is(err, domain.ErrEmptyMutation):
		WriteError(w, http.StatusBadRequest, "EMPTY_MUTATION", "mutation is empty")
	case errors.Is(err, domain.ErrInvalidMangleRule):
		WriteError(w, http.StatusBadRequest, "INVALID_MANGLE_RULE", "invalid mangle rule")
	case errors.Is(err, domain.ErrInvalidSymlink):
		WriteError(w, http.StatusBadRequest, "INVALID_SYMLINK", "invalid symlink")
	case errors.Is(err, domain.ErrInvalidHoistTarget), errors.Is(err, domain.ErrInvalidMention),
		errors.Is(err, domain.ErrInvalidClaim), errors.Is(err, domain.ErrInvalidObservation),
		errors.Is(err, domain.ErrInvalidMentionLink), errors.Is(err, domain.ErrInvalidTombstone),
		errors.Is(err, domain.ErrConflictingID), errors.Is(err, domain.ErrInvalidTermIdentifier),
		errors.Is(err, domain.ErrUnknownEntityKind), errors.Is(err, domain.ErrTermArityConflict),
		errors.Is(err, domain.ErrInvalidPrincipleCard), errors.Is(err, domain.ErrMissingInquiryPurpose),
		errors.Is(err, domain.ErrNoPermittedAccessOpt), errors.Is(err, domain.ErrInvalidSplitPlan),
		errors.Is(err, domain.ErrInvalidAgentMode), errors.Is(err, domain.ErrEvalFactLimitExceeded):
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request")
	default:
		writeInternalError(w)
	}
}
