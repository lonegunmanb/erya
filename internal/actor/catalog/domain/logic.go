package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultBootstrapAdminUserID = "user:admin"
	coordOpNone                 = "none"
)

// Logic is the pure domain adapter backing SpaceCatalogActor.
type Logic struct {
	BootstrapAdminUserID string
}

var _ catalog.CatalogDomainLogic = (*Logic)(nil)

func (l *Logic) adminID() string {
	if l.BootstrapAdminUserID == "" {
		return defaultBootstrapAdminUserID
	}
	return l.BootstrapAdminUserID
}

func (l *Logic) bootstrap(dom catalog.CatalogDomain) (catalog.CatalogDomain, error) {
	if len(dom.State.Spaces) > 0 {
		return dom, nil
	}
	seeded, err := domaincore.NewBootstrapCatalogState(l.adminID())
	if err != nil {
		return dom, err
	}
	next := dom.Clone()
	next.State = seeded
	return next, nil
}

func (l *Logic) DecideCatalogCommand(ctrl catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, *catalog.CatalogCommandResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return dom, "", nil, err
	}
	next, outcome, ev, err := applyCatalogCommand(base, req)
	if err != nil {
		return base, catalog.CmdRejected, &catalog.CatalogCommandResp{
			Accepted:  false,
			ErrorCode: mapDomainErrCode(err),
			Epoch:     ctrl.Epoch,
		}, nil
	}
	next.LastEvent = &ev
	if outcome != catalog.CmdCommittedUnlink {
		next.LastUnlinked = nil
	}
	if err := appendCatalogJournalOutbox(&next, ev); err != nil {
		return dom, "", nil, err
	}
	if err := appendSymlinkFenceOutboxes(&next, outcome, next.State.Symlinks, next.LastUnlinked); err != nil {
		return dom, "", nil, err
	}
	return next, outcome, &catalog.CatalogCommandResp{
		Accepted: true,
		Epoch:    ctrl.Epoch + 1,
		Event:    &ev,
	}, nil
}

func applyCatalogCommand(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	switch req.Kind {
	case catalog.CmdCreateSpace:
		return applyCreateSpace(base, req)
	case catalog.CmdSetAgentMode:
		return applySetAgentMode(base, req)
	case catalog.CmdSetVaultFence:
		return applySetVaultFence(base, req)
	case catalog.CmdGrantPermission:
		return applyGrantPermission(base, req)
	case catalog.CmdSetAgentCeiling:
		return applySetAgentCeiling(base, req)
	case catalog.CmdRegisterSymlink:
		return applyRegisterSymlink(base, req)
	case catalog.CmdUnlinkSymlink:
		return unlinkSymlink(base, req)
	default:
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: unknown catalog command kind %q", domaincore.ErrInvalidSpacePath, req.Kind)
	}
}

func applyCreateSpace(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	state, err := domaincore.CreateSpace(base.State, req.Actor, req.SpacePath, req.ExplicitMode, req.VaultFence)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "create space "+path), nil
}

func applySetAgentMode(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	state, err := domaincore.SetSpaceAgentMode(base.State, req.Actor, req.SpacePath, req.ExplicitMode)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "set agent mode on "+path), nil
}

func applySetVaultFence(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	state, err := domaincore.SetVaultFence(base.State, req.Actor, req.SpacePath, req.VaultFence)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	summary := fmt.Sprintf("set vault fence=%t on %s", req.VaultFence, path)
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, summary), nil
}

func applyGrantPermission(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	state, err := domaincore.GrantPermission(base.State, req.Actor, req.SpacePath, req.SubjectID, req.PermMask)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "grant permission on "+path), nil
}

func applySetAgentCeiling(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.Ceiling == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: agent ceiling is required", domaincore.ErrInvalidAgentMode)
	}
	state, err := domaincore.SetAgentCeiling(base.State, req.Actor, *req.Ceiling)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "/")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "set agent ceiling on "+path), nil
}

func applyRegisterSymlink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.Symlink == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: symlink definition is required", domaincore.ErrInvalidSymlink)
	}
	state, err := domaincore.RegisterSymlink(base.State, req.Actor, *req.Symlink)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	linkID := req.Symlink.LinkID
	stored, ok := state.Symlinks[linkID]
	if !ok {
		stored = *req.Symlink
	}
	next := base.Clone()
	next.State = state
	path := eventPath(req.SpacePath, stored.ViaSpacePath)
	ev := domaincore.CognitiveEvent{
		Type:      domaincore.EventSymlinkChanged,
		SpacePath: path,
		TargetID:  stored.LinkID,
		Actor:     req.Actor,
		Summary:   "register symlink " + stored.LinkID,
	}
	return next, catalog.CmdCommittedSymlink, ev, nil
}

func unlinkSymlink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if !req.Actor.IsHumanGovernanceAuthorized() {
		return base, "", domaincore.CognitiveEvent{}, domaincore.ErrGovernanceHumanOnly
	}
	link, ok := base.State.Symlinks[req.LinkID]
	if !ok {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: link %q not found", domaincore.ErrInvalidSymlink, req.LinkID)
	}
	if req.ViaSpacePath != "" {
		normVia, err := domaincore.NormalizeSpacePath(req.ViaSpacePath)
		if err != nil || normVia != link.ViaSpacePath {
			return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: unlink via %q does not match stored link via %q", domaincore.ErrInvalidSpacePath, req.ViaSpacePath, link.ViaSpacePath)
		}
	}
	if err := authorizeUnlink(base.State, req.Actor, link); err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	updated := link
	updated.AllowedPredicates = slices.Clone(link.AllowedPredicates)
	updated.Active = false
	updated.Epoch++

	nextState := base.State.Clone()
	nextState.Symlinks[req.LinkID] = updated
	next := base.Clone()
	next.State = nextState
	linkCopy := updated
	linkCopy.AllowedPredicates = slices.Clone(updated.AllowedPredicates)
	next.LastUnlinked = &linkCopy
	ev := domaincore.CognitiveEvent{
		Type:      domaincore.EventSymlinkChanged,
		SpacePath: eventPath(firstNonEmpty(req.SpacePath, updated.HostSpacePath), updated.ViaSpacePath),
		TargetID:  updated.LinkID,
		Actor:     req.Actor,
		Summary:   "unlink symlink " + updated.LinkID,
	}
	return next, catalog.CmdCommittedUnlink, ev, nil
}

func authorizeUnlink(state domaincore.CatalogState, actor protocol.CallerPrincipal, link domaincore.SymlinkDef) error {
	for _, path := range []string{link.HostSpacePath, link.ViaSpacePath} {
		perm, err := domaincore.EffectivePermissions(state, actor, path)
		if err != nil {
			continue
		}
		if perm.Has(domaincore.PermGovern) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s lacks PermGovern on host or via of link %q", domaincore.ErrPermissionDenied, actor.IdentityID, link.LinkID)
}

func commandCommitted(base catalog.CatalogDomain, state domaincore.CatalogState) catalog.CatalogDomain {
	next := base.Clone()
	next.State = state
	return next
}

func configEvent(req catalog.CatalogCommandReq, path, summary string) domaincore.CognitiveEvent {
	return domaincore.CognitiveEvent{
		Type:      domaincore.EventSpaceConfigChanged,
		SpacePath: path,
		Actor:     req.Actor,
		Summary:   summary,
	}
}

func (l *Logic) DecideSyncFootprint(_ catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.SyncFootprintReq) (catalog.CatalogDomain, catalog.FootprintOutcome, *catalog.SyncFootprintResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return dom, "", nil, err
	}
	state := req.SpaceState
	if state.SpacePath == "" {
		state.SpacePath = req.SpacePath
	}
	norm, err := domaincore.NormalizeSpacePath(state.SpacePath)
	if err != nil {
		return dom, "", nil, err
	}
	state.SpacePath = norm
	next := base.Clone()
	next.State = domaincore.SyncCatalogFootprint(base.State, state)
	return next, catalog.FootprintUpdated, &catalog.SyncFootprintResp{Accepted: true}, nil
}

func (l *Logic) DecideBeginCoordination(ctrl catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.BeginCoordReq) (catalog.CatalogDomain, catalog.CoordBeginOutcome, *catalog.BeginCoordResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return dom, "", nil, err
	}
	switch {
	case ctrl.Phase == catalog.CoordCoordinating:
		return base, catalog.CoordBusy, &catalog.BeginCoordResp{Started: false, OpID: ctrl.InFlightOp, Epoch: ctrl.Epoch}, nil
	case ctrl.Phase != catalog.CoordIdle || ctrl.InFlightOp != coordOpNone:
		return dom, "", nil, fmt.Errorf("catalog: inconsistent coordination state phase=%q op=%q", ctrl.Phase, ctrl.InFlightOp)
	case strings.TrimSpace(req.OpID) == "" || req.OpID == coordOpNone:
		return dom, "", nil, fmt.Errorf("catalog: invalid op_id %q", req.OpID)
	default:
		return base, catalog.CoordStarted, &catalog.BeginCoordResp{Started: true, OpID: req.OpID, Epoch: ctrl.Epoch}, nil
	}
}

func (l *Logic) DecideFinishCoordination(ctrl catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.FinishCoordReq) (catalog.CatalogDomain, catalog.CoordFinishOutcome, *catalog.FinishCoordResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return dom, "", nil, err
	}
	if req.OpID != "" && req.OpID != ctrl.InFlightOp {
		return dom, "", nil, fmt.Errorf("%w: coordination op %q does not match in-flight op %q", domaincore.ErrStaleSymlinkEpoch, req.OpID, ctrl.InFlightOp)
	}
	if req.OpID == "" || req.Abort {
		return base, catalog.CoordAborted, &catalog.FinishCoordResp{Finished: true, Aborted: true, Epoch: ctrl.Epoch}, nil
	}
	next := base.Clone()
	var ev domaincore.CognitiveEvent
	if req.NewHostPath != "" {
		next.State = domaincore.RedirectSymlinksAfterHoist(next.State, req.OldHostPath, req.NewHostPath, req.OldEntityID, req.NewAnchorID)
		ev = domaincore.CognitiveEvent{
			Type:      domaincore.EventEntityHoisted,
			SpacePath: eventPath(req.NewHostPath, req.OldHostPath),
			TargetID:  firstNonEmpty(req.NewAnchorID, req.OldEntityID),
			Summary:   fmt.Sprintf("hoist %s from %s to %s", firstNonEmpty(req.OldEntityID, req.NewAnchorID), req.OldHostPath, req.NewHostPath),
		}
	} else {
		ev = domaincore.CognitiveEvent{
			Type:      domaincore.EventSpaceConfigChanged,
			SpacePath: eventPath(req.OldHostPath, "/"),
			TargetID:  req.OpID,
			Summary:   "commit coordination " + req.OpID,
		}
	}
	next.LastEvent = &ev
	next.LastUnlinked = nil
	if err := appendCatalogJournalOutbox(&next, ev); err != nil {
		return dom, "", nil, err
	}
	if req.NewHostPath == "" {
		return next, catalog.CoordCommitted, &catalog.FinishCoordResp{Finished: true, Epoch: ctrl.Epoch}, nil
	}
	if err := appendHoistRedirectFences(&next, req, base.State, next.State); err != nil {
		return dom, "", nil, err
	}
	return next, catalog.CoordCommittedRedirect, &catalog.FinishCoordResp{Finished: true, Epoch: ctrl.Epoch}, nil
}

func (l *Logic) QueryCatalogSnapshot(_ catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.GetCatalogReq) (*catalog.GetCatalogResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return nil, err
	}
	resp := &catalog.GetCatalogResp{Catalog: base.State.Clone()}
	caller := protocol.CallerPrincipal{}
	if req.Caller != nil {
		caller = *req.Caller
		allowed, denied, err := domaincore.AllowedSearchScope(base.State, caller)
		if err != nil {
			return nil, err
		}
		resp.AllowedPrefixes = allowed
		resp.DeniedVaultFences = denied
	}
	if req.CheckLinkID != "" {
		target, err := domaincore.ResolveWriteThroughTarget(base.State, req.CheckViaSpace, req.CheckLinkID, req.CheckLinkEpoch, caller)
		if err != nil {
			return nil, err
		}
		resp.WriteThroughTarget = &target
	}
	return resp, nil
}

func eventPath(primary, fallback string) string {
	path := primary
	if path == "" {
		path = fallback
	}
	if norm, err := domaincore.NormalizeSpacePath(path); err == nil {
		return norm
	}
	return path
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func appendSymlinkFenceOutboxes(
	dom *catalog.CatalogDomain,
	outcome catalog.CmdOutcome,
	symlinks map[string]domaincore.SymlinkDef,
	unlinked *domaincore.SymlinkDef,
) error {
	switch outcome {
	case catalog.CmdCommittedSymlink:
		for _, raw := range sortedLinkKeys(symlinks) {
			link := symlinks[raw]
			if !link.Active {
				continue
			}
			if err := appendCatalogOutbox(dom, "CATALOG_TO_SPACE", "SpaceActor", link.HostSpacePath, "ApplyLinkFence", space.LinkFenceReq{
				SpacePath: link.HostSpacePath,
				Links: []domaincore.LinkFenceState{{
					LinkID: link.LinkID, Epoch: link.Epoch, Active: true, HostSpacePath: link.HostSpacePath,
				}},
			}); err != nil {
				return err
			}
			return nil
		}
		return nil
	case catalog.CmdCommittedUnlink:
		if unlinked == nil {
			return fmt.Errorf("catalog: unlink committed without stored link")
		}
		projection := receiveProjectionUnlinkPayload{
			SpacePath: unlinked.ViaSpacePath,
			LinkID:    unlinked.LinkID,
			Epoch:     unlinked.Epoch,
			Unlinked:  true,
		}
		if err := appendCatalogOutbox(dom, "CATALOG_TO_SPACE", "SpaceActor", unlinked.ViaSpacePath, "ReceiveProjection", projection); err != nil {
			return err
		}
		return appendCatalogOutbox(dom, "CATALOG_TO_SPACE", "SpaceActor", unlinked.HostSpacePath, "ApplyLinkFence", space.LinkFenceReq{
			SpacePath: unlinked.HostSpacePath,
			Links: []domaincore.LinkFenceState{{
				LinkID: unlinked.LinkID, Epoch: unlinked.Epoch, Active: false, HostSpacePath: unlinked.HostSpacePath,
			}},
		})
	default:
		return nil
	}
}

func appendHoistRedirectFences(
	dom *catalog.CatalogDomain,
	req catalog.FinishCoordReq,
	before, after domaincore.CatalogState,
) error {
	oldHost := eventPath(req.OldHostPath, req.OldHostPath)
	newHost := eventPath(req.NewHostPath, req.NewHostPath)
	oldFences := make([]domaincore.LinkFenceState, 0)
	newFences := make([]domaincore.LinkFenceState, 0)
	for _, id := range sortedLinkKeys(before.Symlinks) {
		prev := before.Symlinks[id]
		if !prev.Active || prev.HostSpacePath != oldHost || prev.EntityID != req.OldEntityID {
			continue
		}
		updated, ok := after.Symlinks[id]
		if !ok {
			continue
		}
		oldFences = append(oldFences, domaincore.LinkFenceState{
			LinkID: id, Epoch: updated.Epoch, Active: false, HostSpacePath: oldHost,
		})
		if updated.Active && updated.HostSpacePath == newHost {
			newFences = append(newFences, domaincore.LinkFenceState{
				LinkID: id, Epoch: updated.Epoch, Active: true, HostSpacePath: newHost,
			})
		} else {
			newFences = append(newFences, domaincore.LinkFenceState{
				LinkID: id, Epoch: updated.Epoch, Active: false, HostSpacePath: newHost,
			})
		}
	}
	if err := appendCatalogOutbox(dom, "CATALOG_TO_SPACE", "SpaceActor", oldHost, "ApplyLinkFence", space.LinkFenceReq{
		SpacePath: oldHost, Links: oldFences,
	}); err != nil {
		return err
	}
	return appendCatalogOutbox(dom, "CATALOG_TO_SPACE", "SpaceActor", newHost, "ApplyLinkFence", space.LinkFenceReq{
		SpacePath: newHost, Links: newFences,
	})
}

func sortedLinkKeys(symlinks map[string]domaincore.SymlinkDef) []string {
	keys := make([]string, 0, len(symlinks))
	for id := range symlinks {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	return keys
}

type receiveProjectionUnlinkPayload struct {
	SpacePath string `json:"space_path"`
	LinkID    string `json:"link_id"`
	Epoch     uint64 `json:"epoch"`
	Unlinked  bool   `json:"unlinked,omitempty"`
}

func appendCatalogJournalOutbox(dom *catalog.CatalogDomain, ev domaincore.CognitiveEvent) error {
	return appendCatalogOutbox(dom, "SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", journal.AppendBatchReq{
		MessageID: "",
		Events:    []domaincore.CognitiveEvent{ev},
	})
}

func appendCatalogOutbox(dom *catalog.CatalogDomain, boundary, targetActor, targetID, method string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	dom.OutboxHistory = append(dom.OutboxHistory, catalog.CatalogOutboxPayload{
		Boundary:        boundary,
		TargetActorType: targetActor,
		TargetActorID:   targetID,
		TargetMethod:    method,
		Payload:         raw,
	})
	return nil
}

func applyCatalogOutboxEntry(env protocol.OutboxEnvelope, entry catalog.CatalogOutboxPayload) protocol.OutboxEnvelope {
	env.Boundary = protocol.HandoffBoundary(entry.Boundary)
	env.TargetActorType = entry.TargetActorType
	env.TargetActorID = entry.TargetActorID
	env.TargetMethod = entry.TargetMethod
	if entry.TargetMethod == "AppendBatch" {
		var req journal.AppendBatchReq
		if err := json.Unmarshal(entry.Payload, &req); err != nil {
			return env
		}
		req.MessageID = env.MessageID
		if raw, err := json.Marshal(req); err == nil {
			env.Payload = raw
		}
		return env
	}
	env.Payload = slices.Clone(entry.Payload)
	return env
}

// BuildCatalogOutboxTransformer attaches each staged message's immutable
// operation-specific payload from the durable catalog outbox history.
func BuildCatalogOutboxTransformer() func(catalog.CatalogCtrl, catalog.CatalogDomain, protocol.OutboxEnvelope) protocol.OutboxEnvelope {
	return func(_ catalog.CatalogCtrl, dom catalog.CatalogDomain, env protocol.OutboxEnvelope) protocol.OutboxEnvelope {
		for i := range dom.OutboxHistory {
			entry := dom.OutboxHistory[i]
			if entry.MessageID == env.MessageID && entry.TargetMethod == env.TargetMethod {
				return applyCatalogOutboxEntry(env, entry)
			}
		}
		return env
	}
}

func mapDomainErrCode(err error) string {
	switch {
	case errors.Is(err, domaincore.ErrGovernanceHumanOnly), errors.Is(err, domaincore.ErrPermissionDenied):
		return "PERMISSION_DENIED"
	case errors.Is(err, domaincore.ErrSpaceNotFound):
		return "NOT_FOUND"
	case errors.Is(err, domaincore.ErrInvalidSpacePath):
		return "INVALID_SPACE_PATH"
	case errors.Is(err, domaincore.ErrSpaceAlreadyExists):
		return "SPACE_ALREADY_EXISTS"
	case errors.Is(err, domaincore.ErrStaleSymlinkEpoch):
		return "STALE_EPOCH"
	default:
		return "INVALID_INPUT"
	}
}
