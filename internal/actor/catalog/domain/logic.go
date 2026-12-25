package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const defaultBootstrapAdminUserID = "user:admin"

var (
	// ErrObjectKindImmutable reports an attempt to change a registered entity's ObjectKind.
	ErrObjectKindImmutable = errors.New("catalog: entity object_kind is immutable after registration")
	// ErrManifestNotFound reports a missing immutable SemanticManifest version.
	ErrManifestNotFound = errors.New("catalog: semantic manifest not found")
	// ErrSnapshotNotFound reports a missing VerifiedSnapshot registration.
	ErrSnapshotNotFound = errors.New("catalog: verified snapshot not found")
)

// Logic is the pure domain adapter backing SpaceCatalogActor.
type Logic struct {
	BootstrapAdminUserID string
}

func manifestStorageKey(processDefID string, version uint64) string {
	return fmt.Sprintf("%s@%d", processDefID, version)
}

// RegisterEntity persists a new entity's immutable ObjectKind. Re-registering
// an existing entity is idempotent when the effective ObjectKind is unchanged.
func (l *Logic) RegisterEntity(dom catalog.CatalogDomain, req catalog.RegisterEntityReq) (catalog.CatalogDomain, *catalog.RegisterEntityResp, error) {
	if strings.TrimSpace(req.EntityID) == "" {
		return dom, nil, fmt.Errorf("%w: entity_id is required", domaincore.ErrInvalidInput)
	}
	if strings.TrimSpace(req.OwnerSpacePath) == "" {
		return dom, nil, fmt.Errorf("%w: owner_space_path is required", domaincore.ErrInvalidInput)
	}
	ownerPath, err := domaincore.NormalizeSpacePath(req.OwnerSpacePath)
	if err != nil {
		return dom, nil, err
	}
	kind, err := domaincore.NormalizeObjectKind(req.ObjectKind)
	if err != nil {
		return dom, nil, err
	}
	if req.Visibility != "" && !req.Visibility.Valid() {
		return dom, nil, fmt.Errorf("%w: invalid visibility %q", domaincore.ErrInvalidInput, req.Visibility)
	}
	base, err := l.bootstrap(dom)
	if err != nil {
		return dom, nil, err
	}
	// Bootstrap seeds empty Spaces with a fresh State; preserve the persisted
	// generation so the entity mutation still advances it for SaveAtomic.
	if dom.State.Generation > base.State.Generation {
		base.State.Generation = dom.State.Generation
	}
	if existing, ok := base.State.EntityRegistry[req.EntityID]; ok {
		if existing.EffectiveObjectKind() != kind {
			return dom, nil, fmt.Errorf("%w: %w: entity %q registered as %q, cannot change to %q",
				ErrObjectKindImmutable, domaincore.ErrInvalidInput, req.EntityID, existing.EffectiveObjectKind(), kind)
		}
		if existing.ObjectKind == "" {
			next := base.Clone()
			if next.State.EntityRegistry == nil {
				next.State.EntityRegistry = make(map[string]domaincore.EntityMeta)
			}
			meta := existing
			meta.ObjectKind = kind
			next.State.EntityRegistry[req.EntityID] = meta
			next.State.Generation++
			return next, &catalog.RegisterEntityResp{Entity: meta}, nil
		}
		return base, &catalog.RegisterEntityResp{Entity: existing}, nil
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = domaincore.VisibilityInternal
	}
	meta := domaincore.EntityMeta{
		EntityID:        req.EntityID,
		OwnerSpacePath:  ownerPath,
		Visibility:      visibility,
		AutoAcceptLinks: req.AutoAcceptLinks,
		ObjectKind:      kind,
	}
	next := base.Clone()
	if next.State.EntityRegistry == nil {
		next.State.EntityRegistry = make(map[string]domaincore.EntityMeta)
	}
	next.State.EntityRegistry[req.EntityID] = meta
	next.State.Generation++
	return next, &catalog.RegisterEntityResp{Entity: meta}, nil
}

// RegisterManifest stores a frozen SemanticManifest under (process_def_id,
// version). Replays with the exact same SemanticDigest succeed idempotently;
// digest mismatches for an existing version fail closed with a conflict error.
func (l *Logic) RegisterManifest(dom catalog.CatalogDomain, req catalog.RegisterManifestReq) (catalog.CatalogDomain, *catalog.RegisterManifestResp, error) {
	manifest := req.Manifest.Clone()
	if strings.TrimSpace(manifest.ProcessDefID) != "" && manifest.Version > 0 {
		key := manifestStorageKey(manifest.ProcessDefID, manifest.Version)
		if existing, ok := dom.Manifests[key]; ok {
			if existing.SemanticDigest != manifest.SemanticDigest {
				return dom, nil, fmt.Errorf("%w: semantic manifest %s@%d already registered with digest %q, cannot overwrite with %q",
					domaincore.ErrSnapshotConflict, manifest.ProcessDefID, manifest.Version, existing.SemanticDigest, manifest.SemanticDigest)
			}
			if err := manifest.Validate(); err != nil {
				return dom, nil, err
			}
			return dom, &catalog.RegisterManifestResp{Manifest: existing.Clone(), Idempotent: true}, nil
		}
	}
	if err := manifest.Validate(); err != nil {
		return dom, nil, err
	}
	key := manifestStorageKey(manifest.ProcessDefID, manifest.Version)
	next := dom.Clone()
	if next.Manifests == nil {
		next.Manifests = make(map[string]domaincore.SemanticManifest)
	}
	next.Manifests[key] = manifest.Clone()
	next.State.Generation++
	return next, &catalog.RegisterManifestResp{Manifest: manifest.Clone()}, nil
}

// GetManifest returns the immutable manifest for an exact version, or the
// highest registered version when req.Version is zero.
func (l *Logic) GetManifest(dom catalog.CatalogDomain, req catalog.GetManifestReq) (*catalog.GetManifestResp, error) {
	if strings.TrimSpace(req.ProcessDefID) == "" {
		return nil, fmt.Errorf("%w: process_def_id is required", domaincore.ErrInvalidInput)
	}
	if req.Version == 0 {
		var latest *domaincore.SemanticManifest
		for _, manifest := range dom.Manifests {
			if manifest.ProcessDefID != req.ProcessDefID {
				continue
			}
			if latest == nil || manifest.Version > latest.Version {
				candidate := manifest
				latest = &candidate
			}
		}
		if latest == nil {
			return nil, fmt.Errorf("%w: %w: %s", ErrManifestNotFound, domaincore.ErrEntityNotFound, req.ProcessDefID)
		}
		return &catalog.GetManifestResp{Manifest: latest.Clone()}, nil
	}
	manifest, ok := dom.Manifests[manifestStorageKey(req.ProcessDefID, req.Version)]
	if !ok {
		return nil, fmt.Errorf("%w: %w: %s@%d", ErrManifestNotFound, domaincore.ErrEntityNotFound, req.ProcessDefID, req.Version)
	}
	return &catalog.GetManifestResp{Manifest: manifest.Clone()}, nil
}

// RegisterVerifiedSnapshot registers a cross-directory VerifiedSnapshot bound
// to an already frozen SemanticManifest version. Replays of identical snapshots
// succeed idempotently; conflicting content under one snapshot ID fails closed.
func (l *Logic) RegisterVerifiedSnapshot(dom catalog.CatalogDomain, req catalog.RegisterVerifiedSnapshotReq) (catalog.CatalogDomain, *catalog.RegisterVerifiedSnapshotResp, error) {
	snapshot := req.Snapshot.Clone()
	if err := snapshot.Validate(); err != nil {
		return dom, nil, err
	}
	manifest, ok := dom.Manifests[manifestStorageKey(snapshot.ProcessDefID, snapshot.ManifestVersion)]
	if !ok {
		return dom, nil, &domaincore.MissingDependencyError{
			Kind:    "semantic_manifest",
			ID:      snapshot.ProcessDefID,
			Version: snapshot.ManifestVersion,
			Reason:  "verified snapshot references an unregistered semantic manifest version",
		}
	}
	if manifest.SemanticDigest != snapshot.SemanticDigest {
		return dom, nil, fmt.Errorf("%w: verified snapshot %q digest %q disagrees with registered manifest %s@%d digest %q",
			domaincore.ErrSnapshotConflict, snapshot.SnapshotID, snapshot.SemanticDigest,
			snapshot.ProcessDefID, snapshot.ManifestVersion, manifest.SemanticDigest)
	}
	if existing, ok := dom.VerifiedSnapshots[snapshot.SnapshotID]; ok {
		existingRaw, err := json.Marshal(existing)
		if err != nil {
			return dom, nil, err
		}
		incomingRaw, err := json.Marshal(snapshot)
		if err != nil {
			return dom, nil, err
		}
		if !bytes.Equal(existingRaw, incomingRaw) {
			return dom, nil, fmt.Errorf("%w: verified snapshot %q already registered with different content",
				domaincore.ErrSnapshotConflict, snapshot.SnapshotID)
		}
		return dom, &catalog.RegisterVerifiedSnapshotResp{Snapshot: existing.Clone(), Idempotent: true}, nil
	}
	next := dom.Clone()
	if next.VerifiedSnapshots == nil {
		next.VerifiedSnapshots = make(map[string]domaincore.VerifiedSnapshot)
	}
	next.VerifiedSnapshots[snapshot.SnapshotID] = snapshot.Clone()
	next.State.Generation++
	return next, &catalog.RegisterVerifiedSnapshotResp{Snapshot: snapshot.Clone()}, nil
}

// GetVerifiedSnapshot returns a registered VerifiedSnapshot by ID.
func (l *Logic) GetVerifiedSnapshot(dom catalog.CatalogDomain, req catalog.GetVerifiedSnapshotReq) (*catalog.GetVerifiedSnapshotResp, error) {
	if strings.TrimSpace(req.SnapshotID) == "" {
		return nil, fmt.Errorf("%w: snapshot_id is required", domaincore.ErrInvalidInput)
	}
	snapshot, ok := dom.VerifiedSnapshots[req.SnapshotID]
	if !ok {
		return nil, fmt.Errorf("%w: %w: %s", ErrSnapshotNotFound, domaincore.ErrEntityNotFound, req.SnapshotID)
	}
	return &catalog.GetVerifiedSnapshotResp{Snapshot: snapshot.Clone()}, nil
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
	if isArchiveCatalogCommand(req.Kind) {
		next, outcome, ev, result, aerr := applyArchiveCatalogCommand(base, req)
		if aerr != nil {
			return base, catalog.CmdRejected, &catalog.CatalogCommandResp{
				Accepted:  false,
				ErrorCode: commandErrorCode(req.Kind, aerr),
				Epoch:     ctrl.Epoch,
			}, nil
		}
		next.LastEvent = &ev
		if err := appendCatalogJournalOutbox(&next, ev); err != nil {
			return dom, "", nil, err
		}
		return next, outcome, &catalog.CatalogCommandResp{
			Accepted: true,
			Epoch:    ctrl.Epoch + 1,
			Event:    &ev,
			Result:   result,
		}, nil
	}
	next, outcome, ev, err := applyCatalogCommand(base, req)
	if err != nil {
		return base, catalog.CmdRejected, &catalog.CatalogCommandResp{
			Accepted:  false,
			ErrorCode: commandErrorCode(req.Kind, err),
			Epoch:     ctrl.Epoch,
		}, nil
	}
	next.LastEvent = &ev
	if err := appendCatalogJournalOutbox(&next, ev); err != nil {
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
	case catalog.CmdSetVisibility:
		return applySetVisibility(base, req)
	case catalog.CmdSetImports:
		return applySetImports(base, req)
	case catalog.CmdProposePeerLink:
		return applyProposePeerLink(base, req)
	case catalog.CmdModifyPeerLink:
		return applyModifyPeerLink(base, req)
	case catalog.CmdReviewPeerLink:
		return applyReviewPeerLink(base, req)
	case catalog.CmdRevokePeerLink:
		return applyRevokePeerLink(base, req)
	case catalog.CmdMoveEntity:
		return applyMoveEntity(base, req)
	case catalog.CmdUpdateEntitySettings:
		return applyUpdateEntitySettings(base, req)
	default:
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: unknown catalog command kind %q", domaincore.ErrInvalidSpacePath, req.Kind)
	}
}

func isArchiveCatalogCommand(kind catalog.CatalogCmdKind) bool {
	switch kind {
	case catalog.CmdArchiveSpace, catalog.CmdArchiveEntities, catalog.CmdRestoreArchived:
		return true
	default:
		return false
	}
}

func applyArchiveCatalogCommand(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, *domaincore.ArchiveMutationResult, error) {
	switch req.Kind {
	case catalog.CmdArchiveSpace:
		if req.ArchiveSpaceReq == nil {
			return base, "", domaincore.CognitiveEvent{}, nil, fmt.Errorf("%w: archive space request is required", domaincore.ErrInvalidInput)
		}
		state, result, err := domaincore.ArchiveSpace(base.State, req.Actor, *req.ArchiveSpaceReq)
		if err != nil {
			return base, "", domaincore.CognitiveEvent{}, nil, err
		}
		path := eventPath(req.ArchiveSpaceReq.SpacePath, req.SpacePath)
		ev := configEvent(req, path, "archive space "+path)
		ev.TargetID = result.ArchiveBatchID
		return commandCommitted(base, state), catalog.CmdCommitted, ev, &result, nil
	case catalog.CmdArchiveEntities:
		if req.ArchiveEntitiesReq == nil {
			return base, "", domaincore.CognitiveEvent{}, nil, fmt.Errorf("%w: archive entities request is required", domaincore.ErrInvalidInput)
		}
		state, result, err := domaincore.ArchiveEntities(base.State, req.Actor, *req.ArchiveEntitiesReq)
		if err != nil {
			return base, "", domaincore.CognitiveEvent{}, nil, err
		}
		path := eventPath(req.ArchiveEntitiesReq.SpacePath, req.SpacePath)
		ev := configEvent(req, path, "archive entities in "+path)
		ev.TargetID = result.ArchiveBatchID
		return commandCommitted(base, state), catalog.CmdCommitted, ev, &result, nil
	case catalog.CmdRestoreArchived:
		if req.RestoreArchivedReq == nil {
			return base, "", domaincore.CognitiveEvent{}, nil, fmt.Errorf("%w: restore archived request is required", domaincore.ErrInvalidInput)
		}
		state, result, err := domaincore.RestoreArchived(base.State, req.Actor, *req.RestoreArchivedReq)
		if err != nil {
			return base, "", domaincore.CognitiveEvent{}, nil, err
		}
		path := ""
		if req.RestoreArchivedReq.Kind == domaincore.ArchiveKindSpace {
			path = req.RestoreArchivedReq.ID
		} else if meta, ok := state.EntityRegistry[req.RestoreArchivedReq.ID]; ok {
			path = meta.OwnerSpacePath
		}
		if path == "" && len(result.ClaimScopes) > 0 {
			path = result.ClaimScopes[0].SpacePath
		}
		if path == "" {
			path = req.RestoreArchivedReq.ToSpacePath
		}
		if path == "" {
			path = req.SpacePath
		}
		if path == "" {
			path = "/"
		}
		path = eventPath(path, "/")
		ev := configEvent(req, path, "restore archived "+string(req.RestoreArchivedReq.Kind))
		ev.TargetID = req.RestoreArchivedReq.ID
		return commandCommitted(base, state), catalog.CmdCommitted, ev, &result, nil
	}
	return base, "", domaincore.CognitiveEvent{}, nil, domaincore.ErrInvalidInput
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

func applySetVisibility(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.PackageVisibility == "" && req.DefaultObjectVisibility == "" {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: visibility payload is required", domaincore.ErrInvalidInput)
	}
	state, err := domaincore.SetSpaceVisibility(base.State, req.Actor, req.SpacePath, req.PackageVisibility, req.DefaultObjectVisibility)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "set visibility on "+path), nil
}

func applySetImports(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.Imports == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: imports payload is required", domaincore.ErrInvalidInput)
	}
	state, err := domaincore.SetSpaceImports(base.State, req.Actor, req.SpacePath, req.Imports)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	path := eventPath(req.SpacePath, "")
	return commandCommitted(base, state), catalog.CmdCommitted, configEvent(req, path, "set imports on "+path), nil
}

func applyProposePeerLink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.ProposePeerLinkReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: propose peer link request is required", domaincore.ErrInvalidInput)
	}
	state, link, err := domaincore.ProposePeerLink(base.State, req.Actor, *req.ProposePeerLinkReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	return peerLinkCommitted(base, req, state, link, "propose peer link "+link.LinkID)
}

func applyModifyPeerLink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.ModifyPeerLinkReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: modify peer link request is required", domaincore.ErrInvalidInput)
	}
	state, link, err := domaincore.ModifyPeerLink(base.State, req.Actor, *req.ModifyPeerLinkReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	return peerLinkCommitted(base, req, state, link, "modify peer link "+link.LinkID)
}

func applyReviewPeerLink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.ReviewPeerLinkReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: review peer link request is required", domaincore.ErrInvalidInput)
	}
	state, link, err := domaincore.ReviewPeerLink(base.State, req.Actor, *req.ReviewPeerLinkReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	return peerLinkCommitted(base, req, state, link, "review peer link "+link.LinkID)
}

func applyRevokePeerLink(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.RevokePeerLinkReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: revoke peer link request is required", domaincore.ErrInvalidInput)
	}
	state, link, err := domaincore.RevokePeerLink(base.State, req.Actor, *req.RevokePeerLinkReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	return peerLinkCommitted(base, req, state, link, "revoke peer link "+link.LinkID)
}

func peerLinkCommitted(base catalog.CatalogDomain, req catalog.CatalogCommandReq, state domaincore.CatalogState, link domaincore.PeerLink, summary string) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	ev := domaincore.CognitiveEvent{
		Type:      domaincore.EventPeerLinkChanged,
		SpacePath: eventPath(req.SpacePath, link.SourceSpacePath),
		TargetID:  link.LinkID,
		Actor:     req.Actor,
		Summary:   summary,
	}
	return commandCommitted(base, state), catalog.CmdCommitted, ev, nil
}

func applyMoveEntity(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.MoveEntityReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: move entity request is required", domaincore.ErrInvalidInput)
	}
	state, result, err := domaincore.MoveEntity(base.State, req.Actor, *req.MoveEntityReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	ev := domaincore.CognitiveEvent{
		Type:      domaincore.EventEntityMoved,
		SpacePath: eventPath(req.SpacePath, result.ToSpacePath),
		TargetID:  result.EntityID,
		Actor:     req.Actor,
		Summary:   fmt.Sprintf("move entity %s from %s to %s", result.EntityID, result.FromSpacePath, result.ToSpacePath),
	}
	return commandCommitted(base, state), catalog.CmdCommitted, ev, nil
}

func applyUpdateEntitySettings(base catalog.CatalogDomain, req catalog.CatalogCommandReq) (catalog.CatalogDomain, catalog.CmdOutcome, domaincore.CognitiveEvent, error) {
	if req.EntitySettingsReq == nil {
		return base, "", domaincore.CognitiveEvent{}, fmt.Errorf("%w: entity settings request is required", domaincore.ErrInvalidInput)
	}
	state, meta, err := domaincore.UpdateEntitySettings(base.State, req.Actor, *req.EntitySettingsReq)
	if err != nil {
		return base, "", domaincore.CognitiveEvent{}, err
	}
	ev := domaincore.CognitiveEvent{
		Type:      domaincore.EventSpaceConfigChanged,
		SpacePath: eventPath(req.SpacePath, meta.OwnerSpacePath),
		TargetID:  meta.EntityID,
		Actor:     req.Actor,
		Summary:   "update entity settings " + meta.EntityID,
	}
	return commandCommitted(base, state), catalog.CmdCommitted, ev, nil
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

func (l *Logic) QueryCatalogSnapshot(_ catalog.CatalogCtrl, dom catalog.CatalogDomain, req catalog.GetCatalogReq) (*catalog.GetCatalogResp, error) {
	base, err := l.bootstrap(dom)
	if err != nil {
		return nil, err
	}
	if req.GenerationOnly {
		return &catalog.GetCatalogResp{Generation: base.State.Generation}, nil
	}
	resp := &catalog.GetCatalogResp{Catalog: base.State, Generation: base.State.Generation}
	if req.Scoped {
		if req.EvidenceClaimID != "" {
			resp.Catalog, resp.ScopedEntityIDs = domaincore.ScopedCatalogStateForEvidence(
				base.State, req.EntityIDs, req.EvidenceOriginSpace, req.EvidenceClaimID,
			)
		} else {
			resp.Catalog, resp.ScopedEntityIDs = domaincore.ScopedCatalogState(base.State, req.EntityIDs)
		}
	}
	if req.Caller != nil {
		allowed, denied, err := domaincore.AllowedSearchScope(base.State, *req.Caller)
		if err != nil {
			return nil, err
		}
		resp.AllowedPrefixes = allowed
		resp.DeniedVaultFences = denied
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

func commandErrorCode(kind catalog.CatalogCmdKind, err error) string {
	if isLegacyCatalogCommand(kind) {
		return legacyCommandErrorCode(err)
	}
	return mapDomainErrCode(err)
}

// legacyCommandErrorCode keeps the legacy compatibility shim for pre-v2
// catalog commands so existing callers continue to observe PERMISSION_DENIED.
func legacyCommandErrorCode(err error) string {
	code := mapDomainErrCode(err)
	if code == "GOVERNANCE_HUMAN_ONLY" {
		return "PERMISSION_DENIED"
	}
	return code
}

func isLegacyCatalogCommand(kind catalog.CatalogCmdKind) bool {
	switch kind {
	case catalog.CmdCreateSpace, catalog.CmdSetAgentMode, catalog.CmdSetVaultFence,
		catalog.CmdGrantPermission, catalog.CmdSetAgentCeiling:
		return true
	default:
		return false
	}
}

func mapDomainErrCode(err error) string {
	switch {
	case errors.Is(err, domaincore.ErrGovernanceHumanOnly):
		return "GOVERNANCE_HUMAN_ONLY"
	case errors.Is(err, domaincore.ErrPermissionDenied):
		return "PERMISSION_DENIED"
	case errors.Is(err, domaincore.ErrEntityNotFound):
		return "ENTITY_NOT_FOUND"
	case errors.Is(err, domaincore.ErrStaleLinkVersion):
		return "STALE_LINK_VERSION"
	case errors.Is(err, domaincore.ErrPredicateConflict):
		return "PREDICATE_CONFLICT"
	case errors.Is(err, domaincore.ErrInvalidInput):
		return "INVALID_INPUT"
	case errors.Is(err, domaincore.ErrPeerLinkNotFound):
		return "NOT_FOUND"
	case errors.Is(err, domaincore.ErrSpaceNotFound):
		return "NOT_FOUND"
	case errors.Is(err, domaincore.ErrInvalidSpacePath):
		return "INVALID_SPACE_PATH"
	case errors.Is(err, domaincore.ErrSpaceAlreadyExists):
		return "SPACE_ALREADY_EXISTS"
	case errors.Is(err, domaincore.ErrPathConflict):
		return "PATH_CONFLICT"
	case errors.Is(err, domaincore.ErrRootCannotArchive):
		return "INVALID_INPUT"
	default:
		return "INVALID_INPUT"
	}
}
