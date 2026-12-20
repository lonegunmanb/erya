package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const finishCoordinationMaxAttempts = 3

type spaceServer struct {
	client *ActorClient
}

type spaceMutationRequest struct {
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

type spaceQueryRequest struct {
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

func (s *spaceServer) handleApplyMutation(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req spaceMutationRequest
	if !decodeOrFail(w, r, &req, "space_path", "summary", "mutation") {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space_path")
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{})
	if err != nil {
		writeInternalError(w)
		return
	}
	applyReq, err := buildMutationRequest(norm, principal, snapshot.Catalog, req)
	if err != nil {
		writeDomainRejection(w, err)
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snapshot.Catalog, applyReq.SpacePath)
	if err != nil {
		writeInternalError(w)
		return
	}
	applyReq.Catalog = snapshot.Catalog
	applyReq.AncestorOntologies = ancestors
	resp, err := s.client.ApplySpaceMutation(r.Context(), applyReq)
	if err != nil {
		writeInternalError(w)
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

func buildMutationRequest(
	normSpacePath string,
	principal protocol.CallerPrincipal,
	cat domain.CatalogState,
	req spaceMutationRequest,
) (space.ApplyMutationReq, error) {
	out := space.ApplyMutationReq{
		SpacePath: normSpacePath,
		Principal: principal,
		Summary:   req.Summary,
		Mutation:  req.Mutation,
	}
	if req.ViaSymlinkLinkID != "" {
		link, err := domain.ResolveWriteThroughTarget(
			cat, normSpacePath, req.ViaSymlinkLinkID, req.ExpectedSymlinkEpoch, principal,
		)
		if err != nil {
			return out, err
		}
		out.SpacePath = link.HostSpacePath
		out.ViaSymlink = link.ViaSpacePath
		out.ViaLinkID = link.LinkID
		out.ExpectedLinkEpoch = link.Epoch
		out.NotifyViaSpace = link.ViaSpacePath
		out.NotifyLinkID = link.LinkID
		return out, nil
	}
	if link, ok := firstActiveHostSymlink(cat, normSpacePath); ok {
		out.NotifyViaSpace = link.ViaSpacePath
		out.NotifyLinkID = link.LinkID
	}
	return out, nil
}

func firstActiveHostSymlink(cat domain.CatalogState, hostPath string) (domain.SymlinkDef, bool) {
	ids := make([]string, 0, len(cat.Symlinks))
	for id := range cat.Symlinks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		link := cat.Symlinks[id]
		if link.Active && link.HostSpacePath == hostPath {
			return link, true
		}
	}
	return domain.SymlinkDef{}, false
}

func (s *spaceServer) handleReviewPending(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req reviewPendingRequest
	if !decodeOrFail(w, r, &req, "space_path", "approve", "comment") {
		return
	}
	if !principal.IsHumanGovernanceAuthorized() {
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human reviewer required")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space_path")
		return
	}
	if strings.TrimSpace(req.Comment) == "" {
		WriteError(w, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", "review comment is required")
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{})
	if err != nil {
		writeInternalError(w)
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snapshot.Catalog, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.ReviewPending(r.Context(), space.ReviewPendingReq{
		SpacePath:          norm,
		Catalog:            snapshot.Catalog,
		AncestorOntologies: ancestors,
		Reviewer:           principal,
		PendingID:          chi.URLParam(r, "pendingID"),
		Approve:            req.Approve,
		Comment:            req.Comment,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	if resp.Result.Outcome == domain.OutcomeCommitted {
		if err := s.afterReviewApproval(r.Context(), principal, snapshot.Catalog, norm, resp.Result.Pending); err != nil {
			if errors.Is(err, errCoordinationBusy) {
				WriteError(w, http.StatusConflict, "COORDINATION_BUSY", "coordination already in progress")
				return
			}
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

var errCoordinationBusy = errors.New("server: coordination busy")

func (s *spaceServer) afterReviewApproval(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	preCatalog domain.CatalogState,
	hostPath string,
	pending *domain.PendingRevision,
) error {
	cat := preCatalog
	if pending != nil && pending.Hoist != nil {
		if err := s.completeQueuedHoist(ctx, principal, cat, pending.Hoist); err != nil {
			return err
		}
		snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			return err
		}
		cat = snapshot.Catalog
	}
	return s.refreshHostProjections(ctx, cat, hostPath)
}

func (s *spaceServer) completeQueuedHoist(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	preCatalog domain.CatalogState,
	meta *domain.PendingHoist,
) error {
	if meta.OpID == "" || meta.FromSpace == "" || meta.AncestorSpace == "" {
		return errors.New("server: queued hoist missing durable provenance")
	}
	coord, err := s.client.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: meta.OpID, Actor: principal, SpacePath: meta.FromSpace,
	})
	if err != nil {
		return err
	}
	if !coord.Started && coord.OpID != meta.OpID {
		return errCoordinationBusy
	}
	hoist := hoistRequest{
		OpID: meta.OpID,
		Hoist: domain.HoistEntityReq{
			CanonicalEntityID: meta.CanonicalEntityID,
			GlobalAnchorID:    meta.GlobalAnchorID,
		},
	}
	return s.finishHoistCoordination(
		context.WithoutCancel(ctx), preCatalog, hoist, meta.FromSpace, meta.AncestorSpace,
	)
}

func (s *spaceServer) refreshHostProjections(
	ctx context.Context,
	cat domain.CatalogState,
	hostPath string,
) error {
	ids := make([]string, 0)
	for id, link := range cat.Symlinks {
		if link.Active && link.HostSpacePath == hostPath {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) == 0 {
		return nil
	}
	ancestors, err := s.client.CollectAncestorOntologies(ctx, cat, hostPath)
	if err != nil {
		return err
	}
	for _, id := range ids {
		link := cat.Symlinks[id]
		resp, err := s.client.RefreshProjection(ctx, space.RefreshProjReq{
			SpacePath:          hostPath,
			Catalog:            cat,
			AncestorOntologies: ancestors,
			NotifyViaSpace:     link.ViaSpacePath,
			NotifyLinkID:       link.LinkID,
		})
		if err != nil {
			return err
		}
		if !resp.Accepted {
			return errors.New("server: projection refresh rejected: " + resp.ErrorCode)
		}
	}
	return nil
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
	if !principal.IsHumanGovernanceAuthorized() {
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human administrator required")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space_path")
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{})
	if err != nil {
		writeInternalError(w)
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snapshot.Catalog, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.RollbackBotBatch(r.Context(), space.RollbackBotReq{
		SpacePath:          norm,
		Catalog:            snapshot.Catalog,
		AncestorOntologies: ancestors,
		Admin:              principal,
		Req:                req.Req,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeSpaceRejected(w, resp.ErrorCode)
		return
	}
	if resp.Result.RollbackRevision != nil {
		if err := s.refreshHostProjections(r.Context(), snapshot.Catalog, norm); err != nil {
			writeInternalError(w)
			return
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) handleQuerySpace(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req spaceQueryRequest
	if !decodeOrFail(w, r, &req, "space_path", "kind") {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space_path")
		return
	}
	if !validQueryKind(req.Kind) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query kind")
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !callerCanRead(snapshot.Catalog, principal, norm) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "read permission required")
		return
	}
	ancestors, err := s.client.CollectAncestorOntologies(r.Context(), snapshot.Catalog, norm)
	if err != nil {
		writeInternalError(w)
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
		writeQueryFailure(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func validQueryKind(kind space.QueryKind) bool {
	switch kind {
	case space.QueryEvalSnapshot, space.QueryRevisionDiff, space.QueryReplayRule, space.QueryRawState:
		return true
	default:
		return false
	}
}

func callerCanRead(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) bool {
	perm, err := domain.EffectivePermissions(cat, principal, spacePath)
	return err == nil && perm.Has(domain.PermRead)
}

func writeQueryFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrInvalidMangleRule) {
		WriteError(w, http.StatusBadRequest, "INVALID_MANGLE_RULE", "invalid mangle rule")
		return
	}
	if errors.Is(err, domain.ErrRevisionNotFound) {
		WriteError(w, http.StatusNotFound, "REVISION_NOT_FOUND", "revision not found")
		return
	}
	writeInternalError(w)
}

func (s *spaceServer) handleHoist(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req hoistRequest
	if !decodeOrFail(w, r, &req,
		"child_space_path", "ancestor_space_path", "op_id", "hoist") {
		return
	}
	childPath, ancestorPath, ok := resolveHoistPaths(w, req.ChildSpacePath, req.AncestorSpacePath)
	if !ok {
		return
	}
	ctx := r.Context()
	coord, err := s.client.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: req.OpID, Actor: principal, SpacePath: childPath,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !coord.Started && coord.OpID != req.OpID {
		WriteError(w, http.StatusConflict, "COORDINATION_BUSY", "coordination already in progress")
		return
	}
	finished := false
	committed := false
	uncertain := false
	defer func() {
		if !finished && !committed && !uncertain {
			_, _ = s.client.FinishCoordination(context.WithoutCancel(ctx), catalog.FinishCoordReq{
				OpID: req.OpID, Abort: true,
			})
		}
	}()
	out := s.executeHoist(ctx, principal, childPath, ancestorPath, req)
	committed = out.committed
	uncertain = out.uncertain
	if out.errorCode != "" {
		writeSpaceRejected(w, out.errorCode)
		return
	}
	if out.status == http.StatusOK {
		finished = true
	}
	WriteJSON(w, out.status, out.resp)
}

func resolveHoistPaths(w http.ResponseWriter, childRaw, ancestorRaw string) (string, string, bool) {
	childPath, err := domain.NormalizeSpacePath(childRaw)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid child_space_path")
		return "", "", false
	}
	ancestorPath, err := domain.NormalizeSpacePath(ancestorRaw)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid ancestor_space_path")
		return "", "", false
	}
	if childPath == ancestorPath || domain.IsStrictAncestor(childPath, ancestorPath) {
		WriteError(w, http.StatusForbidden, "DEMOTION_FORBIDDEN", "downward hoist is forbidden")
		return "", "", false
	}
	if !domain.IsStrictAncestor(ancestorPath, childPath) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "ancestor must strictly contain child")
		return "", "", false
	}
	return childPath, ancestorPath, true
}

type hoistOutcome struct {
	resp      *space.ApplyMutationResp
	status    int
	errorCode string
	committed bool
	uncertain bool
}

func hoistFailed(code string) hoistOutcome {
	return hoistOutcome{errorCode: code}
}

func (s *spaceServer) executeHoist(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	childPath, ancestorPath string,
	req hoistRequest,
) hoistOutcome {
	snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		return hoistFailed("INTERNAL_ERROR")
	}
	childState, err := s.rawState(ctx, childPath)
	if err != nil {
		return hoistFailed("INTERNAL_ERROR")
	}
	ancestorState, err := s.rawState(ctx, ancestorPath)
	if err != nil {
		return hoistFailed("INTERNAL_ERROR")
	}
	if domain.HoistAppliedToState(ancestorState, req.Hoist, childPath) {
		return s.committedHoistOutcome(ctx, snapshot.Catalog, req, childPath, ancestorPath, nil)
	}
	ancestors, err := s.client.CollectAncestorOntologies(ctx, snapshot.Catalog, ancestorPath)
	if err != nil {
		return hoistFailed("INTERNAL_ERROR")
	}
	mut, code := prepareHoistMutation(
		snapshot.Catalog, ancestors, childState, ancestorState, principal, req.Hoist,
	)
	if code != "" {
		return hoistFailed(code)
	}
	resp, err := s.client.ApplySpaceMutation(ctx, space.ApplyMutationReq{
		SpacePath:          ancestorPath,
		Catalog:            snapshot.Catalog,
		AncestorOntologies: ancestors,
		Principal:          principal,
		Hoist: &domain.PendingHoist{
			OpID:              req.OpID,
			FromSpace:         childPath,
			AncestorSpace:     ancestorPath,
			CanonicalEntityID: req.Hoist.CanonicalEntityID,
			GlobalAnchorID:    req.Hoist.GlobalAnchorID,
		},
		Summary:  req.Hoist.Summary,
		Mutation: mut,
	})
	if err != nil {
		committed, known := s.reconcileHoistApplyState(ctx, ancestorPath, childPath, req.Hoist)
		if committed {
			return s.committedHoistOutcome(ctx, snapshot.Catalog, req, childPath, ancestorPath, nil)
		}
		if known {
			return hoistFailed("INTERNAL_ERROR")
		}
		return hoistOutcome{errorCode: "INTERNAL_ERROR", uncertain: true}
	}
	if !resp.Accepted {
		return hoistFailed(resp.ErrorCode)
	}
	if resp.Result.Outcome == domain.OutcomeQueuedForReview {
		return hoistOutcome{resp: resp, status: http.StatusAccepted}
	}
	if resp.Result.Outcome != domain.OutcomeCommitted {
		return hoistFailed("INTERNAL_ERROR")
	}
	return s.committedHoistOutcome(ctx, snapshot.Catalog, req, childPath, ancestorPath, resp)
}

func (s *spaceServer) reconcileHoistApplyState(
	ctx context.Context,
	ancestorPath, childPath string,
	hoist domain.HoistEntityReq,
) (committed, known bool) {
	state, err := s.rawState(ctx, ancestorPath)
	if err != nil {
		return false, false
	}
	if domain.HoistAppliedToState(state, hoist, childPath) {
		return true, true
	}
	return false, true
}

func (s *spaceServer) committedHoistOutcome(
	ctx context.Context,
	preCatalog domain.CatalogState,
	req hoistRequest,
	childPath, ancestorPath string,
	resp *space.ApplyMutationResp,
) hoistOutcome {
	if err := s.finishHoistCoordination(
		context.WithoutCancel(ctx), preCatalog, req, childPath, ancestorPath,
	); err != nil {
		return hoistOutcome{errorCode: "INTERNAL_ERROR", committed: true}
	}
	if resp == nil {
		resp = &space.ApplyMutationResp{
			Accepted: true,
			Result:   domain.ApplyResult{Outcome: domain.OutcomeCommitted},
		}
	}
	return hoistOutcome{resp: resp, status: http.StatusOK, committed: true}
}

func prepareHoistMutation(
	cat domain.CatalogState,
	ancestors []domain.OntologyLayer,
	childState, ancestorState domain.SpaceState,
	principal protocol.CallerPrincipal,
	hoist domain.HoistEntityReq,
) (domain.WriteMutation, string) {
	if _, _, _, err := domain.PlanAndApplyHoist(
		cat, ancestors, childState, ancestorState, principal, hoist,
	); err != nil {
		_, code := domainRejection(err)
		return domain.WriteMutation{}, code
	}
	mut, err := domain.BuildHoistAncestorMutation(cat, childState, ancestorState, principal, hoist)
	if err != nil {
		_, code := domainRejection(err)
		return domain.WriteMutation{}, code
	}
	return mut, ""
}

func (s *spaceServer) finishHoistCoordination(
	ctx context.Context,
	preCatalog domain.CatalogState,
	req hoistRequest,
	childPath, ancestorPath string,
) error {
	finishReq := catalog.FinishCoordReq{
		OpID:        req.OpID,
		OldHostPath: childPath,
		NewHostPath: ancestorPath,
		OldEntityID: req.Hoist.CanonicalEntityID,
		NewAnchorID: req.Hoist.GlobalAnchorID,
	}
	var lastErr error
	for attempt := 0; attempt < finishCoordinationMaxAttempts; attempt++ {
		resp, err := s.client.FinishCoordination(ctx, finishReq)
		if err == nil && resp != nil && resp.Finished && !resp.Aborted {
			return nil
		}
		lastErr = finishAttemptError(resp, err)
		if err == nil {
			continue
		}
		if errors.Is(err, actorrt.ErrGuardRejected) {
			if reconciled, recErr := s.reconcileHoistRedirect(
				ctx, preCatalog, childPath, ancestorPath, req.Hoist,
			); recErr == nil && reconciled {
				return nil
			}
		}
		if errors.Is(err, actorrt.ErrGuardRejected) || errors.Is(err, actorrt.ErrReminderExpired) {
			if s.reacquireHoistCoordination(ctx, req.OpID) {
				continue
			}
		}
	}
	reconciled, recErr := s.reconcileHoistRedirect(
		ctx, preCatalog, childPath, ancestorPath, req.Hoist,
	)
	if recErr == nil && reconciled {
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("server: hoist coordination finish incomplete")
	}
	return lastErr
}

func (s *spaceServer) reacquireHoistCoordination(ctx context.Context, opID string) bool {
	resp, err := s.client.BeginCoordination(ctx, catalog.BeginCoordReq{OpID: opID})
	if err != nil {
		return false
	}
	return resp.Started || resp.OpID == opID
}

func finishAttemptError(resp *catalog.FinishCoordResp, err error) error {
	if err != nil {
		return err
	}
	if resp == nil || !resp.Finished || resp.Aborted {
		return errors.New("server: hoist coordination finish incomplete")
	}
	return nil
}

func (s *spaceServer) reconcileHoistRedirect(
	ctx context.Context,
	preCatalog domain.CatalogState,
	oldHost, newHost string,
	hoist domain.HoistEntityReq,
) (bool, error) {
	affected := affectedHoistLinks(preCatalog, oldHost, hoist.CanonicalEntityID)
	if len(affected) == 0 {
		return false, nil
	}
	expected := domain.RedirectSymlinksAfterHoist(
		preCatalog, oldHost, newHost, hoist.CanonicalEntityID, hoist.GlobalAnchorID,
	)
	snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		return false, err
	}
	for _, id := range affected {
		want, wantOK := expected.Symlinks[id]
		got, gotOK := snapshot.Catalog.Symlinks[id]
		if !wantOK || !gotOK || !symlinkDefsEqual(want, got) {
			return false, nil
		}
	}
	return true, nil
}

func affectedHoistLinks(cat domain.CatalogState, oldHost, entityID string) []string {
	ids := make([]string, 0)
	for id, link := range cat.Symlinks {
		if link.Active && link.HostSpacePath == oldHost && link.EntityID == entityID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func symlinkDefsEqual(a, b domain.SymlinkDef) bool {
	return a.LinkID == b.LinkID &&
		a.ViaSpacePath == b.ViaSpacePath &&
		a.HostSpacePath == b.HostSpacePath &&
		a.EntityID == b.EntityID &&
		a.Mode == b.Mode &&
		slices.Equal(a.AllowedPredicates, b.AllowedPredicates) &&
		a.Epoch == b.Epoch &&
		a.Active == b.Active &&
		a.ApprovedByUser == b.ApprovedByUser
}

func (s *spaceServer) rawState(ctx context.Context, spacePath string) (domain.SpaceState, error) {
	resp, err := s.client.QuerySpace(ctx, space.QuerySpaceReq{
		SpacePath: spacePath,
		Kind:      space.QueryRawState,
	})
	if err != nil {
		return domain.SpaceState{}, err
	}
	if resp.State == nil {
		return domain.SpaceState{}, errors.New("server: missing raw space state")
	}
	return *resp.State, nil
}

func writeSpaceRejected(w http.ResponseWriter, code string) {
	status := statusForErrorCode(code)
	if status == http.StatusInternalServerError {
		writeInternalError(w)
		return
	}
	WriteError(w, status, code, "space request rejected")
}

func writeDomainRejection(w http.ResponseWriter, err error) {
	status, code := domainRejection(err)
	if status == http.StatusInternalServerError {
		writeInternalError(w)
		return
	}
	WriteError(w, status, code, "space request rejected")
}

func domainRejection(err error) (int, string) {
	switch {
	case errors.Is(err, domain.ErrInvalidSpacePath):
		return http.StatusBadRequest, "INVALID_SPACE_PATH"
	case errors.Is(err, domain.ErrSymlinkReadOnly):
		return http.StatusForbidden, "SYMLINK_READ_ONLY"
	case errors.Is(err, domain.ErrStaleSymlinkEpoch):
		return http.StatusConflict, "STALE_EPOCH"
	case errors.Is(err, domain.ErrAgentModeReadOnly):
		return http.StatusForbidden, "AGENT_MODE_READ_ONLY"
	case errors.Is(err, domain.ErrGovernanceHumanOnly), errors.Is(err, domain.ErrPermissionDenied):
		return http.StatusForbidden, "PERMISSION_DENIED"
	case errors.Is(err, domain.ErrDemotionForbidden):
		return http.StatusForbidden, "DEMOTION_FORBIDDEN"
	case errors.Is(err, domain.ErrSpaceNotFound):
		return http.StatusNotFound, "SPACE_NOT_FOUND"
	case errors.Is(err, domain.ErrPendingNotFound):
		return http.StatusNotFound, "PENDING_NOT_FOUND"
	case errors.Is(err, domain.ErrRevisionNotFound):
		return http.StatusNotFound, "REVISION_NOT_FOUND"
	case errors.Is(err, domain.ErrReviewCommentEmpty):
		return http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED"
	case errors.Is(err, domain.ErrEmptyMutation):
		return http.StatusBadRequest, "EMPTY_MUTATION"
	case errors.Is(err, domain.ErrInvalidSymlink):
		return http.StatusBadRequest, "INVALID_SYMLINK"
	case errors.Is(err, domain.ErrInvalidHoistTarget):
		return http.StatusBadRequest, "INVALID_INPUT"
	case errors.Is(err, domain.ErrInvalidMangleRule):
		return http.StatusBadRequest, "INVALID_MANGLE_RULE"
	case errors.Is(err, domain.ErrInvalidClaim), errors.Is(err, domain.ErrInvalidMention):
		return http.StatusBadRequest, "INVALID_INPUT"
	default:
		return http.StatusInternalServerError, "INTERNAL_ERROR"
	}
}
