package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// ErrCodeResourceNotFound is the unified error code returned for both
	// missing and unauthorized URI resolutions so callers cannot distinguish
	// between non-existent resources and forbidden ones.
	ErrCodeResourceNotFound = "NOT_FOUND"
	// ErrMsgResourceNotFound is the unified error message for missing and
	// unauthorized URI resolutions.
	ErrMsgResourceNotFound = "resource not found"

	// OpaqueTokenPrefix matches internal/domain/graph_preview.go's opaque: token convention.
	OpaqueTokenPrefix = "opaque:"
	// RedactedLabel is the display placeholder for opaque-redacted targets.
	RedactedLabel = "[REDACTED]"

	workspaceMetaFilename = "workspace_meta.json"
	blobMetaDBFilename    = "blobmeta.sqlite"
)

var (
	// ErrWorkspaceIDConflict is returned when a configured WorkspaceID does not
	// match the immutable WorkspaceID already persisted in StateDir.
	ErrWorkspaceIDConflict = errors.New("server: configured workspace_id conflicts with persisted workspace_id")
)

// WorkspaceMetadata is persisted in StateDir to preserve an immutable WorkspaceID
// across restarts, backups, and HA replicas.
type WorkspaceMetadata struct {
	WorkspaceID domain.WorkspaceID `json:"workspace_id"`
}

// InitOrLoadWorkspaceID initializes or loads the immutable WorkspaceID for a
// server instance. When ephemeral is true and configured is empty, a fresh
// 128-bit WorkspaceID is generated so unrelated ephemeral servers never share
// an authority. When stateDir is non-empty and ephemeral is false, the ID is
// atomically published without replacement to workspace_meta.json and verified
// on subsequent startups.
func InitOrLoadWorkspaceID(stateDir string, configured domain.WorkspaceID, ephemeral bool) (domain.WorkspaceID, error) {
	if configured != "" {
		if _, err := domain.ParseWorkspaceID(string(configured)); err != nil {
			return "", err
		}
	}
	if ephemeral {
		if configured != "" {
			return configured, nil
		}
		return generateWorkspaceID()
	}
	if strings.TrimSpace(stateDir) == "" {
		if configured != "" {
			return configured, nil
		}
		return mcpserver.DefaultWorkspaceID, nil
	}
	return initOrLoadPersistentWorkspaceID(stateDir, configured)
}

func generateWorkspaceID() (domain.WorkspaceID, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("server: generate workspace_id entropy: %w", err)
	}
	return domain.FormatWorkspaceIDFromEntropy(entropy), nil
}

func initOrLoadPersistentWorkspaceID(stateDir string, configured domain.WorkspaceID) (domain.WorkspaceID, error) {
	metaPath := filepath.Join(stateDir, workspaceMetaFilename)
	if existing, ok, err := readWorkspaceMetadata(metaPath); err != nil {
		return "", err
	} else if ok {
		return verifyWorkspaceIDMatch(configured, existing.WorkspaceID)
	}
	wsID := configured
	if wsID == "" {
		var err error
		wsID, err = generateWorkspaceID()
		if err != nil {
			return "", err
		}
	}
	published, err := publishWorkspaceMetadataNoReplace(stateDir, metaPath, WorkspaceMetadata{WorkspaceID: wsID})
	if err != nil {
		return "", err
	}
	if published {
		return wsID, nil
	}
	winner, ok, err := readWorkspaceMetadata(metaPath)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("server: workspace metadata missing after concurrent publish")
	}
	return verifyWorkspaceIDMatch(configured, winner.WorkspaceID)
}

func verifyWorkspaceIDMatch(configured, persisted domain.WorkspaceID) (domain.WorkspaceID, error) {
	if configured != "" && configured != persisted {
		return "", fmt.Errorf("%w: configured=%q persisted=%q", ErrWorkspaceIDConflict, configured, persisted)
	}
	return persisted, nil
}

func readWorkspaceMetadata(metaPath string) (WorkspaceMetadata, bool, error) {
	raw, err := os.ReadFile(metaPath) //nolint:gosec // metaPath is constructed from configured StateDir and constant filename.
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return WorkspaceMetadata{}, false, nil
		}
		return WorkspaceMetadata{}, false, fmt.Errorf("server: read workspace metadata: %w", err)
	}
	var meta WorkspaceMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return WorkspaceMetadata{}, false, fmt.Errorf("server: decode workspace metadata: %w", err)
	}
	if err := meta.WorkspaceID.Validate(); err != nil {
		return WorkspaceMetadata{}, false, fmt.Errorf("server: invalid persisted workspace_id: %w", err)
	}
	return meta, true, nil
}

// publishWorkspaceMetadataNoReplace writes meta to a private temp file and
// links it into metaPath without replacing an existing file. It returns
// (true, nil) if this call published metaPath, or (false, nil) if another
// concurrent starter already published metaPath first.
func publishWorkspaceMetadataNoReplace(stateDir, metaPath string, meta WorkspaceMetadata) (bool, error) {
	if err := os.MkdirAll(stateDir, 0o750); err != nil {
		return false, fmt.Errorf("server: create state dir for workspace metadata: %w", err)
	}
	payload, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return false, fmt.Errorf("server: encode workspace metadata: %w", err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(stateDir, "workspace_meta_*.tmp")
	if err != nil {
		return false, fmt.Errorf("server: create temp workspace metadata: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("server: chmod temp workspace metadata: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("server: write temp workspace metadata: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("server: close temp workspace metadata: %w", err)
	}
	if err := os.Link(tmpPath, metaPath); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("server: commit workspace metadata: %w", err)
	}
	return true, nil
}

// URIResolveError is the structured error returned by URIResolver and JSONLDExporter.
type URIResolveError struct {
	Status  int
	Code    string
	Message string
	Err     error
}

func (e *URIResolveError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

func (e *URIResolveError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func newIndistinguishableNotFoundError() *URIResolveError {
	return &URIResolveError{
		Status:  http.StatusNotFound,
		Code:    ErrCodeResourceNotFound,
		Message: ErrMsgResourceNotFound,
	}
}

// WriteURIResolveError writes a URIResolveError using the standard APIError envelope.
func WriteURIResolveError(w http.ResponseWriter, err error) {
	var resolveErr *URIResolveError
	if errors.As(err, &resolveErr) && resolveErr != nil && resolveErr.Status > 0 {
		WriteError(w, resolveErr.Status, resolveErr.Code, resolveErr.Message)
		return
	}
	writeInternalError(w)
}

// URIResolverBackend supplies read-only access to catalog, wiki, draft,
// manifest, observation, and blob metadata for unified URI resolution.
type URIResolverBackend interface {
	GetCatalogSnapshot(ctx context.Context, principal protocol.CallerPrincipal) (domain.CatalogState, error)
	GetWikiDocument(ctx context.Context, entityID string, version uint64) (collab.WikiDocument, error)
	GetUserDraftByID(ctx context.Context, draftID string) (collab.UserDraft, error)
	ListUserDrafts(ctx context.Context, ownerUserID string) ([]collab.UserDraft, error)
	GetManifestByDigest(ctx context.Context, cat domain.CatalogState, digest string) (domain.SemanticManifest, bool, error)
	LookupObservation(ctx context.Context, cat domain.CatalogState, principal protocol.CallerPrincipal, obsID string) (domain.Observation, bool, error)
	LookupBlobsBySHA256(ctx context.Context, sha256Hex string) ([]blob.BlobMeta, error)
}

// ResolvedDraftSummary describes one authorized active draft returned by
// resolving erya://<ws_id>/drafts/active.
type ResolvedDraftSummary struct {
	DraftID      string `json:"draft_id"`
	EntityID     string `json:"entity_id"`
	DraftRev     uint64 `json:"draft_rev"`
	CanonicalURI string `json:"canonical_uri"`
	DisplayURI   string `json:"display_uri"`
}

// ResolvedResource is the normalized, authorization-verified resolution payload
// returned by URIResolver.Resolve.
type ResolvedResource struct {
	Kind            domain.ResourceKind    `json:"kind"`
	WorkspaceID     domain.WorkspaceID     `json:"workspace_id"`
	CanonicalURI    string                 `json:"canonical_uri"`
	DisplayURI      string                 `json:"display_uri"`
	CanonicalRef    domain.CanonicalRef    `json:"canonical_ref"`
	EntityID        string                 `json:"entity_id,omitempty"`
	OwnerSpacePath  string                 `json:"owner_space_path,omitempty"`
	ObjectKind      domain.ObjectKind      `json:"object_kind,omitempty"`
	Title           string                 `json:"title,omitempty"`
	SpacePath       string                 `json:"space_path,omitempty"`
	DraftID         string                 `json:"draft_id,omitempty"`
	OwnerUserID     string                 `json:"owner_user_id,omitempty"`
	DraftRev        uint64                 `json:"draft_rev,omitempty"`
	ActiveDrafts    []ResolvedDraftSummary `json:"active_drafts,omitempty"`
	ManifestDigest  string                 `json:"manifest_digest,omitempty"`
	ProcessDefID    string                 `json:"process_def_id,omitempty"`
	ManifestVersion uint64                 `json:"manifest_version,omitempty"`
	ObservationID   string                 `json:"observation_id,omitempty"`
	BlobSHA256      string                 `json:"blob_sha256,omitempty"`
	BlobID          string                 `json:"blob_id,omitempty"`
	ContentType     string                 `json:"content_type,omitempty"`
	SizeBytes       int64                  `json:"size_bytes,omitempty"`
	Version         string                 `json:"version,omitempty"`
	Fragment        string                 `json:"fragment,omitempty"`
}

// RelationRedactionAction describes how a relation target was handled during
// anti-correlation-inference redaction.
type RelationRedactionAction string

const (
	// RelationVisible means the caller is authorized to read the target entity.
	RelationVisible RelationRedactionAction = "VISIBLE"
	// RelationOpaque means the target entity is unauthorized, but an active
	// PeerLink allows knowing the relation exists via an opaque:<linkID> token.
	RelationOpaque RelationRedactionAction = "OPAQUE"
	// RelationPruned means neither the target nor the relation may be revealed.
	RelationPruned RelationRedactionAction = "PRUNED"
)

// EntityRelationInput describes one directed relation from a readable source
// entity to a target entity, optionally backed by a PeerLink.
type EntityRelationInput struct {
	SourceEntityID string
	TargetEntityID string
	Predicate      string
	LinkID         string
	TargetTitle    string
}

// RedactedEntityRelation is the authorization-filtered relation view produced
// by URIResolver.RedactRelatedEntityRef / RedactRelatedEntityRefs.
type RedactedEntityRelation struct {
	Action             RelationRedactionAction `json:"action"`
	Predicate          string                  `json:"predicate"`
	LinkID             string                  `json:"link_id,omitempty"`
	TargetEntityID     string                  `json:"target_entity_id,omitempty"`
	TargetCanonicalURI string                  `json:"target_canonical_uri,omitempty"`
	TargetDisplayURI   string                  `json:"target_display_uri,omitempty"`
	OpaqueToken        string                  `json:"opaque_token,omitempty"`
	Opaque             bool                    `json:"opaque,omitempty"`
	Label              string                  `json:"label,omitempty"`
}

// URIResolver resolves erya:// URIs across all seven collections with strict
// workspace verification, indistinguishable missing/unauthorized denial, and
// opaque: anti-correlation-inference redaction.
type URIResolver struct {
	workspaceID domain.WorkspaceID
	backend     URIResolverBackend
}

// NewURIResolver constructs a URIResolver bound to localWS and backend.
func NewURIResolver(localWS domain.WorkspaceID, backend URIResolverBackend) (*URIResolver, error) {
	if err := localWS.Validate(); err != nil {
		return nil, err
	}
	if backend == nil {
		return nil, errors.New("server: uri resolver backend is required")
	}
	return &URIResolver{workspaceID: localWS, backend: backend}, nil
}

// WorkspaceID returns the local WorkspaceID enforced by this resolver.
func (r *URIResolver) WorkspaceID() domain.WorkspaceID {
	if r == nil {
		return ""
	}
	return r.workspaceID
}

// Resolve parses rawURI, verifies workspace authority, enforces collection-level
// authorization, and returns a normalized ResolvedResource.
func (r *URIResolver) Resolve(ctx context.Context, authCtx AuthContext, rawURI string) (ResolvedResource, error) {
	if r == nil || r.backend == nil {
		return ResolvedResource{}, &URIResolveError{
			Status:  http.StatusInternalServerError,
			Code:    "INTERNAL_ERROR",
			Message: "internal server error",
		}
	}
	ref, err := r.parseLocalURI(rawURI)
	if err != nil {
		return ResolvedResource{}, err
	}
	acting := authCtx.EffectiveActorPrincipal()
	if err := acting.Validate(); err != nil {
		return ResolvedResource{}, &URIResolveError{
			Status:  http.StatusUnauthorized,
			Code:    "UNAUTHORIZED",
			Message: "authentication failed",
		}
	}
	cat, err := r.backend.GetCatalogSnapshot(ctx, acting)
	if err != nil {
		return ResolvedResource{}, &URIResolveError{
			Status:  http.StatusInternalServerError,
			Code:    "INTERNAL_ERROR",
			Message: "internal server error",
			Err:     err,
		}
	}
	return r.resolveByKind(ctx, authCtx, acting, cat, ref)
}

func (r *URIResolver) parseLocalURI(rawURI string) (domain.CanonicalRef, error) {
	trimmed := strings.TrimSpace(rawURI)
	if trimmed == "" {
		return domain.CanonicalRef{}, &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidPath,
			Message: "uri is required",
		}
	}
	ref, err := domain.ParseEryaURIForWorkspace(trimmed, r.workspaceID)
	if err != nil {
		var uriErr *domain.URIError
		if errors.As(err, &uriErr) {
			return domain.CanonicalRef{}, &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    uriErr.Code,
				Message: uriErr.Reason,
				Err:     err,
			}
		}
		return domain.CanonicalRef{}, &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_URI",
			Message: "invalid erya URI",
			Err:     err,
		}
	}
	return ref.Normalized(), nil
}

func (r *URIResolver) resolveByKind(
	ctx context.Context,
	authCtx AuthContext,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	switch ref.Kind {
	case domain.ResourceKindObjects:
		return r.resolveObject(ctx, acting, cat, ref)
	case domain.ResourceKindSpaces:
		return r.resolveSpace(acting, cat, ref)
	case domain.ResourceKindDrafts:
		return r.resolveDraft(ctx, authCtx, acting, cat, ref)
	case domain.ResourceKindActiveDraft:
		return r.resolveActiveDrafts(ctx, authCtx, acting, cat, ref)
	case domain.ResourceKindManifests:
		return r.resolveManifest(ctx, acting, cat, ref)
	case domain.ResourceKindObservations:
		return r.resolveObservation(ctx, acting, cat, ref)
	case domain.ResourceKindBlobs:
		return r.resolveBlob(ctx, acting, cat, ref)
	default:
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
}

func (r *URIResolver) resolveObject(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	meta, ok := activeReadableEntityMeta(cat, acting, ref.EntityID)
	if !ok {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	var requestedVersion uint64
	if ref.Version != "" {
		ver, ok := parseNumericVersion(ref.Version)
		if !ok || ver == 0 {
			return ResolvedResource{}, newIndistinguishableNotFoundError()
		}
		requestedVersion = ver
	}
	title := ""
	doc, err := r.backend.GetWikiDocument(ctx, ref.EntityID, requestedVersion)
	if err != nil {
		if requestedVersion > 0 {
			return ResolvedResource{}, newIndistinguishableNotFoundError()
		}
	} else {
		if requestedVersion > 0 && doc.Version != requestedVersion {
			return ResolvedResource{}, newIndistinguishableNotFoundError()
		}
		redacted, _ := collab.RedactWikiMarkdown(doc.ContentMarkdown, collab.RedactionContext{
			EntityID: ref.EntityID,
			Policy: uriRedactionPolicy{
				ctx:     ctx,
				cat:     cat,
				acting:  acting,
				backend: r.backend,
			},
		})
		title = extractMarkdownTitle(redacted)
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	displayURI, err := domain.FormatDisplayURI(ref, title)
	if err != nil {
		displayURI = canonicalURI
	}
	return ResolvedResource{
		Kind:           domain.ResourceKindObjects,
		WorkspaceID:    ref.WorkspaceID,
		CanonicalURI:   canonicalURI,
		DisplayURI:     displayURI,
		CanonicalRef:   ref,
		EntityID:       meta.EntityID,
		OwnerSpacePath: meta.OwnerSpacePath,
		ObjectKind:     meta.EffectiveObjectKind(),
		Title:          title,
		Version:        ref.Version,
		Fragment:       ref.Fragment,
	}, nil
}

type uriRedactionPolicy struct {
	ctx     context.Context
	cat     domain.CatalogState
	acting  protocol.CallerPrincipal
	backend URIResolverBackend
}

func (p uriRedactionPolicy) CanReadEntity(entityID string) bool {
	_, ok := activeReadableEntityMeta(p.cat, p.acting, entityID)
	return ok
}

func (p uriRedactionPolicy) CanReadObservation(observationID string) bool {
	if p.backend == nil {
		return false
	}
	obs, ok, err := p.backend.LookupObservation(p.ctx, p.cat, p.acting, observationID)
	if err != nil || !ok {
		return false
	}
	node, exists := p.cat.Spaces[obs.SpacePath]
	if !exists || node.Archived {
		return false
	}
	perm, err := domain.EffectivePermissions(p.cat, p.acting, obs.SpacePath)
	return err == nil && perm.Has(domain.PermRead)
}

func (p uriRedactionPolicy) CanSeeActiveLink(linkID string) bool {
	link, ok := p.cat.PeerLinks[linkID]
	if !ok || link.Status != domain.PeerLinkActive {
		return false
	}
	return p.CanReadEntity(link.SourceEntityID) && p.CanReadEntity(link.TargetEntityID)
}

func (r *URIResolver) resolveSpace(
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	node, exists := cat.Spaces[ref.SpacePath]
	if !exists || node.Archived {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	perm, err := domain.EffectivePermissions(cat, acting, ref.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:         domain.ResourceKindSpaces,
		WorkspaceID:  ref.WorkspaceID,
		CanonicalURI: canonicalURI,
		DisplayURI:   canonicalURI,
		CanonicalRef: ref,
		SpacePath:    ref.SpacePath,
		Version:      ref.Version,
		Fragment:     ref.Fragment,
	}, nil
}

func (r *URIResolver) resolveDraft(
	ctx context.Context,
	authCtx AuthContext,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	draft, ok := r.lookupDraftByID(ctx, authCtx, ref.DraftID)
	if !ok {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	if _, live := activeReadableEntityMeta(cat, acting, draft.EntityID); !live {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	if ref.Version != "" {
		ver, valid := parseNumericVersion(ref.Version)
		if !valid || ver == 0 || ver != draft.DraftRev {
			return ResolvedResource{}, newIndistinguishableNotFoundError()
		}
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:         domain.ResourceKindDrafts,
		WorkspaceID:  ref.WorkspaceID,
		CanonicalURI: canonicalURI,
		DisplayURI:   canonicalURI,
		CanonicalRef: ref,
		DraftID:      draft.DraftID,
		EntityID:     draft.EntityID,
		OwnerUserID:  draft.OwnerUserID,
		DraftRev:     draft.DraftRev,
		Version:      ref.Version,
		Fragment:     ref.Fragment,
	}, nil
}

func (r *URIResolver) lookupDraftByID(
	ctx context.Context,
	authCtx AuthContext,
	draftID string,
) (collab.UserDraft, bool) {
	if draft, err := r.backend.GetUserDraftByID(ctx, draftID); err == nil {
		return draft, true
	}
	if authCtx.OwnerUserID == "" {
		return collab.UserDraft{}, false
	}
	drafts, err := r.backend.ListUserDrafts(ctx, authCtx.OwnerUserID)
	if err != nil {
		return collab.UserDraft{}, false
	}
	for _, draft := range drafts {
		if draft.DraftID == draftID {
			return draft, true
		}
	}
	return collab.UserDraft{}, false
}

func (r *URIResolver) resolveActiveDrafts(
	ctx context.Context,
	authCtx AuthContext,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	if authCtx.OwnerUserID == "" || authCtx.ActualPrincipal.Kind == protocol.PrincipalSystem {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent &&
		(authCtx.Delegation == nil || authCtx.DelegationID == "") {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	drafts, err := r.backend.ListUserDrafts(ctx, authCtx.OwnerUserID)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	summaries := make([]ResolvedDraftSummary, 0, len(drafts))
	for _, draft := range drafts {
		if _, live := activeReadableEntityMeta(cat, acting, draft.EntityID); !live {
			continue
		}
		if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
			continue
		}
		draftRef := domain.CanonicalRef{
			WorkspaceID: ref.WorkspaceID,
			Kind:        domain.ResourceKindDrafts,
			DraftID:     draft.DraftID,
		}
		uri, err := domain.FormatCanonicalURI(draftRef)
		if err != nil {
			continue
		}
		summaries = append(summaries, ResolvedDraftSummary{
			DraftID:      draft.DraftID,
			EntityID:     draft.EntityID,
			DraftRev:     draft.DraftRev,
			CanonicalURI: uri,
			DisplayURI:   uri,
		})
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].DraftID != summaries[j].DraftID {
			return summaries[i].DraftID < summaries[j].DraftID
		}
		return summaries[i].EntityID < summaries[j].EntityID
	})
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:         domain.ResourceKindActiveDraft,
		WorkspaceID:  ref.WorkspaceID,
		CanonicalURI: canonicalURI,
		DisplayURI:   canonicalURI,
		CanonicalRef: ref,
		OwnerUserID:  authCtx.OwnerUserID,
		ActiveDrafts: summaries,
	}, nil
}

func (r *URIResolver) resolveManifest(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	manifest, ok, err := r.backend.GetManifestByDigest(ctx, cat, ref.ManifestDigest)
	if err != nil || !ok {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	if _, readable := activeReadableEntityMeta(cat, acting, manifest.ProcessDefID); !readable {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:            domain.ResourceKindManifests,
		WorkspaceID:     ref.WorkspaceID,
		CanonicalURI:    canonicalURI,
		DisplayURI:      canonicalURI,
		CanonicalRef:    ref,
		ManifestDigest:  manifest.SemanticDigest,
		ProcessDefID:    manifest.ProcessDefID,
		ManifestVersion: manifest.Version,
		Version:         ref.Version,
		Fragment:        ref.Fragment,
	}, nil
}

func (r *URIResolver) resolveObservation(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	obs, ok, err := r.backend.LookupObservation(ctx, cat, acting, ref.ObservationID)
	if err != nil || !ok {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	node, exists := cat.Spaces[obs.SpacePath]
	if !exists || node.Archived {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	perm, err := domain.EffectivePermissions(cat, acting, obs.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:          domain.ResourceKindObservations,
		WorkspaceID:   ref.WorkspaceID,
		CanonicalURI:  canonicalURI,
		DisplayURI:    canonicalURI,
		CanonicalRef:  ref,
		ObservationID: obs.ID,
		SpacePath:     obs.SpacePath,
		Version:       ref.Version,
		Fragment:      ref.Fragment,
	}, nil
}

func (r *URIResolver) resolveBlob(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	ref domain.CanonicalRef,
) (ResolvedResource, error) {
	candidates, err := r.backend.LookupBlobsBySHA256(ctx, ref.BlobSHA256)
	if err != nil || len(candidates) == 0 {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	var authorized *blob.BlobMeta
	for i := range candidates {
		meta := candidates[i]
		node, exists := cat.Spaces[meta.SpacePath]
		if !exists || node.Archived {
			continue
		}
		readable, err := domain.CanCallerReadObject(cat, acting, meta.SpacePath, meta.SpacePath, meta.Visibility)
		if err != nil || !readable {
			continue
		}
		authorized = &meta
		break
	}
	if authorized == nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		return ResolvedResource{}, newIndistinguishableNotFoundError()
	}
	return ResolvedResource{
		Kind:         domain.ResourceKindBlobs,
		WorkspaceID:  ref.WorkspaceID,
		CanonicalURI: canonicalURI,
		DisplayURI:   canonicalURI,
		CanonicalRef: ref,
		BlobSHA256:   ref.BlobSHA256,
		BlobID:       authorized.BlobID,
		SpacePath:    authorized.SpacePath,
		ContentType:  authorized.ContentType,
		SizeBytes:    authorized.SizeBytes,
		Version:      ref.Version,
		Fragment:     ref.Fragment,
	}, nil
}

// RedactRelatedEntityRef applies CE-19 anti-correlation-inference redaction to
// a single relation pointing to TargetEntityID. It NEVER emits a minimal
// canonical erya:// URI for an unauthorized target:
//   - Authorized target -> RelationVisible with canonical + display URI.
//   - Unauthorized target with an active PeerLink connecting source and target
//     -> RelationOpaque with opaque:<link_id> (distinct per link, zero stable ID).
//   - Unauthorized target without a visible active PeerLink -> RelationPruned.
func (r *URIResolver) RedactRelatedEntityRef(
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	rel EntityRelationInput,
) RedactedEntityRelation {
	if _, ok := activeReadableEntityMeta(cat, acting, rel.SourceEntityID); !ok {
		return RedactedEntityRelation{Action: RelationPruned}
	}
	if _, ok := activeReadableEntityMeta(cat, acting, rel.TargetEntityID); ok {
		targetRef := domain.CanonicalRef{
			WorkspaceID: r.workspaceID,
			Kind:        domain.ResourceKindObjects,
			EntityID:    rel.TargetEntityID,
		}
		canonicalURI, err := domain.FormatCanonicalURI(targetRef)
		if err != nil {
			return RedactedEntityRelation{Action: RelationPruned}
		}
		displayURI, err := domain.FormatDisplayURI(targetRef, rel.TargetTitle)
		if err != nil {
			displayURI = canonicalURI
		}
		return RedactedEntityRelation{
			Action:             RelationVisible,
			Predicate:          rel.Predicate,
			LinkID:             rel.LinkID,
			TargetEntityID:     rel.TargetEntityID,
			TargetCanonicalURI: canonicalURI,
			TargetDisplayURI:   displayURI,
		}
	}
	if link, ok := visibleActivePeerLink(cat, rel.LinkID, rel.SourceEntityID, rel.TargetEntityID); ok {
		return RedactedEntityRelation{
			Action:      RelationOpaque,
			Predicate:   rel.Predicate,
			LinkID:      link.LinkID,
			OpaqueToken: OpaqueTokenPrefix + link.LinkID,
			Opaque:      true,
			Label:       RedactedLabel,
		}
	}
	return RedactedEntityRelation{Action: RelationPruned}
}

// RedactRelatedEntityRefs filters and redacts a slice of relations, pruning
// any relation that is neither target-readable nor backed by an active PeerLink.
func (r *URIResolver) RedactRelatedEntityRefs(
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	relations []EntityRelationInput,
) []RedactedEntityRelation {
	out := make([]RedactedEntityRelation, 0, len(relations))
	for _, rel := range relations {
		redacted := r.RedactRelatedEntityRef(cat, acting, rel)
		if redacted.Action == RelationPruned {
			continue
		}
		out = append(out, redacted)
	}
	return out
}

// handleResolve serves GET /api/v1/resolve?uri=<erya-uri>.
func (r *URIResolver) handleResolve(w http.ResponseWriter, req *http.Request) {
	authCtx, ok := AuthContextFromContext(req.Context())
	if !ok {
		principal, pOK := principalFromRequest(w, req)
		if !pOK {
			return
		}
		authCtx = baselineAuthContext(principal, authCtx.Now)
	}
	query, ok := parseRequestQuery(w, req)
	if !ok {
		return
	}
	rawURI := query.Get("uri")
	resolved, err := r.Resolve(req.Context(), authCtx, rawURI)
	if err != nil {
		WriteURIResolveError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resolved)
}

func activeReadableEntityMeta(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) (domain.EntityMeta, bool) {
	meta, ok := cat.EntityRegistry[entityID]
	if !ok || meta.EntityID == "" || meta.Archived {
		return domain.EntityMeta{}, false
	}
	node, exists := cat.Spaces[meta.OwnerSpacePath]
	if !exists || node.Archived {
		return domain.EntityMeta{}, false
	}
	readable, err := domain.CanCallerReadObject(cat, principal, meta.OwnerSpacePath, meta.OwnerSpacePath, meta.Visibility)
	if err != nil || !readable {
		return domain.EntityMeta{}, false
	}
	return meta, true
}

func visibleActivePeerLink(
	cat domain.CatalogState,
	linkID, sourceEntityID, targetEntityID string,
) (domain.PeerLink, bool) {
	if linkID == "" {
		return domain.PeerLink{}, false
	}
	link, ok := cat.PeerLinks[linkID]
	if !ok || link.Status != domain.PeerLinkActive {
		return domain.PeerLink{}, false
	}
	forward := link.SourceEntityID == sourceEntityID && link.TargetEntityID == targetEntityID
	reverse := link.SourceEntityID == targetEntityID && link.TargetEntityID == sourceEntityID
	if !forward && !reverse {
		return domain.PeerLink{}, false
	}
	return link, true
}

func parseNumericVersion(raw string) (uint64, bool) {
	clean := strings.TrimPrefix(raw, "v")
	if clean == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(clean, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func extractMarkdownTitle(markdown string) string {
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		}
	}
	return ""
}

// serverURIResolverBackend adapts the production ActorClient, collab.Store, and
// blob.BlobStore to URIResolverBackend.
type serverURIResolverBackend struct {
	client      *ActorClient
	collabStore collab.Store
	blobStore   blob.BlobStore
	stateDir    string
}

func newServerURIResolverBackend(
	client *ActorClient,
	collabStore collab.Store,
	blobStore blob.BlobStore,
	stateDir string,
) *serverURIResolverBackend {
	return &serverURIResolverBackend{
		client:      client,
		collabStore: collabStore,
		blobStore:   blobStore,
		stateDir:    strings.TrimSpace(stateDir),
	}
}

func (b *serverURIResolverBackend) GetCatalogSnapshot(
	ctx context.Context,
	principal protocol.CallerPrincipal,
) (domain.CatalogState, error) {
	if b.client == nil {
		return domain.CatalogState{}, errors.New("server: nil actor client")
	}
	snap, err := b.client.GetCatalogSnapshotPreservingArchived(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return domain.CatalogState{}, err
	}
	return snap.Catalog, nil
}

func (b *serverURIResolverBackend) GetWikiDocument(
	ctx context.Context,
	entityID string,
	version uint64,
) (collab.WikiDocument, error) {
	if b.collabStore == nil {
		return collab.WikiDocument{}, collab.ErrNotFound
	}
	return b.collabStore.GetWikiDocument(ctx, entityID, version)
}

func (b *serverURIResolverBackend) GetUserDraftByID(
	ctx context.Context,
	draftID string,
) (collab.UserDraft, error) {
	if b.collabStore == nil {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	type draftByIDGetter interface {
		GetUserDraftByID(ctx context.Context, draftID string) (collab.UserDraft, error)
	}
	getter, ok := b.collabStore.(draftByIDGetter)
	if !ok {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	return getter.GetUserDraftByID(ctx, draftID)
}

func (b *serverURIResolverBackend) ListUserDrafts(
	ctx context.Context,
	ownerUserID string,
) ([]collab.UserDraft, error) {
	if b.collabStore == nil {
		return nil, collab.ErrNotFound
	}
	return b.collabStore.ListUserDrafts(ctx, ownerUserID)
}

func (b *serverURIResolverBackend) GetManifestByDigest(
	ctx context.Context,
	cat domain.CatalogState,
	digest string,
) (domain.SemanticManifest, bool, error) {
	if b.client == nil {
		return domain.SemanticManifest{}, false, nil
	}
	procIDs := make([]string, 0)
	for entityID, meta := range cat.EntityRegistry {
		if meta.Archived || meta.EffectiveObjectKind() != domain.ObjectKindProcessDefinition {
			continue
		}
		procIDs = append(procIDs, entityID)
	}
	sort.Strings(procIDs)
	for _, procID := range procIDs {
		if manifest, ok := b.findProcessManifestByDigest(ctx, procID, digest); ok {
			return manifest, true, nil
		}
	}
	return domain.SemanticManifest{}, false, nil
}

func (b *serverURIResolverBackend) findProcessManifestByDigest(
	ctx context.Context,
	procID, digest string,
) (domain.SemanticManifest, bool) {
	latestResp, err := b.client.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: procID})
	if err != nil || latestResp == nil {
		return domain.SemanticManifest{}, false
	}
	if latestResp.Manifest.SemanticDigest == digest {
		return latestResp.Manifest, true
	}
	for v := latestResp.Manifest.Version; v > 1; v-- {
		resp, err := b.client.GetManifest(ctx, catalog.GetManifestReq{
			ProcessDefID: procID,
			Version:      v - 1,
		})
		if err != nil || resp == nil {
			continue
		}
		if resp.Manifest.SemanticDigest == digest {
			return resp.Manifest, true
		}
	}
	return domain.SemanticManifest{}, false
}

func (b *serverURIResolverBackend) LookupObservation(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	obsID string,
) (domain.Observation, bool, error) {
	if b.client == nil {
		return domain.Observation{}, false, nil
	}
	spaces := make([]string, 0, len(cat.Spaces))
	for path, node := range cat.Spaces {
		if node.Archived {
			continue
		}
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		spaces = append(spaces, path)
	}
	sort.Strings(spaces)
	var matched domain.Observation
	matches := 0
	for _, spacePath := range spaces {
		state, err := b.client.rawState(ctx, spacePath)
		if err != nil || state == nil {
			continue
		}
		if obs, ok := state.Ledger.Observations[obsID]; ok && domain.IsObservationActive(state.Ledger, obsID, 0) {
			matched = obs
			matches++
			if matches > 1 {
				return domain.Observation{}, false, nil
			}
		}
	}
	if matches == 1 {
		return matched, true, nil
	}
	return domain.Observation{}, false, nil
}

func (b *serverURIResolverBackend) LookupBlobsBySHA256(
	ctx context.Context,
	sha256Hex string,
) ([]blob.BlobMeta, error) {
	if b.blobStore == nil {
		return nil, nil
	}
	type sha256Lister interface {
		ListBySHA256(ctx context.Context, sha256Hex string) ([]blob.BlobMeta, error)
	}
	if lister, ok := b.blobStore.(sha256Lister); ok {
		return lister.ListBySHA256(ctx, sha256Hex)
	}
	type sha256Statter interface {
		StatBySHA256(ctx context.Context, sha256Hex string) (blob.BlobMeta, error)
	}
	if statter, ok := b.blobStore.(sha256Statter); ok {
		meta, err := statter.StatBySHA256(ctx, sha256Hex)
		if err != nil {
			if errors.Is(err, blob.ErrBlobNotFound) {
				return nil, nil
			}
			return nil, err
		}
		return []blob.BlobMeta{meta}, nil
	}
	if b.stateDir != "" {
		rows, foundDB, err := queryBlobMetaBySHA256(ctx, filepath.Join(b.stateDir, blobMetaDBFilename), sha256Hex)
		if err != nil {
			return nil, err
		}
		if foundDB {
			return rows, nil
		}
	}
	meta, err := b.blobStore.Stat(ctx, sha256Hex)
	if err != nil {
		if errors.Is(err, blob.ErrBlobNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return []blob.BlobMeta{meta}, nil
}

func queryBlobMetaBySHA256(ctx context.Context, dbPath, sha256Hex string) ([]blob.BlobMeta, bool, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA query_only = ON`); err != nil {
		return nil, true, err
	}
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 5000`); err != nil {
		return nil, true, err
	}
	rows, err := db.QueryContext(ctx, `SELECT blob_id, space_path, visibility, filename, title, content_type, media_category, size_bytes, created_at_ns
		FROM blobs WHERE sha256 = ? ORDER BY created_at_ns ASC, blob_id ASC`, sha256Hex)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]blob.BlobMeta, 0)
	for rows.Next() {
		var (
			meta        blob.BlobMeta
			visibility  string
			createdAtNs int64
		)
		if err := rows.Scan(
			&meta.BlobID,
			&meta.SpacePath,
			&visibility,
			&meta.Filename,
			&meta.Title,
			&meta.ContentType,
			&meta.MediaCategory,
			&meta.SizeBytes,
			&createdAtNs,
		); err != nil {
			return nil, true, err
		}
		meta.Visibility = domain.Visibility(visibility)
		meta.CreatedAt = time.Unix(0, createdAtNs).UTC()
		out = append(out, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	return out, true, nil
}
