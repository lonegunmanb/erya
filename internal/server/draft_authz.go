package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// DraftAction identifies the draft or publish operation being authorized.
type DraftAction string

const (
	DraftActionRead    DraftAction = "draft:read"
	DraftActionWrite   DraftAction = "draft:write"
	DraftActionDelete  DraftAction = "draft:delete"
	DraftActionPublish DraftAction = "wiki:publish"
)

const (
	defaultDelegationTTL = time.Hour
	draftEventBufferSize = 32
)

var (
	ErrDraftDelegationRequired = errors.New("server: personal delegation required for agent draft access")
	ErrDraftScopeDenied        = errors.New("server: delegation scope does not permit action")
	ErrDraftCeilingDenied      = errors.New("server: agent ceiling does not permit action")
	ErrDraftNotAccessible      = errors.New("server: draft not accessible")
)

// DelegationCreateReq creates a personal-bound delegation credential.
type DelegationCreateReq struct {
	AgentID            string                   `json:"agent_id"`
	Scopes             []collab.DelegationScope `json:"scopes"`
	DraftID            string                   `json:"draft_id,omitempty"`
	SpacePrefix        string                   `json:"space_prefix,omitempty"`
	ReadSpacePrefixes  []string                 `json:"read_space_prefixes,omitempty"`
	WriteSpacePrefixes []string                 `json:"write_space_prefixes,omitempty"`
	ParentDelegationID string                   `json:"parent_delegation_id,omitempty"`
	TTLSeconds         int64                    `json:"ttl_seconds,omitempty"`
	ExpiresAt          *time.Time               `json:"expires_at,omitempty"`
}

func (r DelegationCreateReq) MarshalJSON() ([]byte, error) {
	type delegationCreateWire struct {
		AgentID            string                   `json:"agent_id"`
		Scopes             []collab.DelegationScope `json:"scopes"`
		DraftID            string                   `json:"draft_id,omitempty"`
		SpacePrefix        string                   `json:"space_prefix,omitempty"`
		ReadSpacePrefixes  *[]string                `json:"read_space_prefixes,omitempty"`
		WriteSpacePrefixes *[]string                `json:"write_space_prefixes,omitempty"`
		ParentDelegationID string                   `json:"parent_delegation_id,omitempty"`
		TTLSeconds         int64                    `json:"ttl_seconds,omitempty"`
		ExpiresAt          *time.Time               `json:"expires_at,omitempty"`
	}
	wireReq := delegationCreateWire{
		AgentID:            r.AgentID,
		Scopes:             r.Scopes,
		DraftID:            r.DraftID,
		SpacePrefix:        r.SpacePrefix,
		ParentDelegationID: r.ParentDelegationID,
		TTLSeconds:         r.TTLSeconds,
		ExpiresAt:          r.ExpiresAt,
	}
	if r.ReadSpacePrefixes != nil {
		readPrefixes := r.ReadSpacePrefixes
		wireReq.ReadSpacePrefixes = &readPrefixes
	}
	if r.WriteSpacePrefixes != nil {
		writePrefixes := r.WriteSpacePrefixes
		wireReq.WriteSpacePrefixes = &writePrefixes
	}
	return json.Marshal(wireReq)
}

// DelegationsResp lists a user's personal delegation credentials.
type DelegationsResp struct {
	Delegations []collab.DelegationCredential `json:"delegations"`
}

// DraftNotification is emitted over WebSocket when a draft changes.
type DraftNotification struct {
	Type                string    `json:"type"`
	DraftID             string    `json:"draft_id"`
	EntityID            string    `json:"entity_id"`
	OwnerUserID         string    `json:"owner_user_id"`
	LastEditorPrincipal string    `json:"last_editor_principal,omitempty"`
	DelegationID        string    `json:"delegation_id,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// AuthorizeDraftAccess enforces the triple-intersection invariant for all draft
// reads, writes, lists, deletes, HasUserDraft checks, and WebSocket notifications:
//
//	effective = owner_user_id private drafts
//	          ∩ verified delegation credential scope
//	          ∩ AgentCeiling & wikiCanReadEntity
func AuthorizeDraftAccess(
	authCtx AuthContext,
	cat domain.CatalogState,
	targetDraft collab.UserDraft,
	action DraftAction,
) error {
	if err := authCtx.ActualPrincipal.Validate(); err != nil {
		return ErrDraftNotAccessible
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalSystem {
		return ErrDraftDelegationRequired
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent {
		if authCtx.Delegation == nil || authCtx.OwnerUserID == "" || authCtx.DelegationID == "" {
			return ErrDraftDelegationRequired
		}
	}
	if authCtx.OwnerUserID == "" || targetDraft.OwnerUserID == "" || targetDraft.OwnerUserID != authCtx.OwnerUserID {
		return ErrDraftNotAccessible
	}
	ownerPrincipal := protocol.CallerPrincipal{
		Kind:       protocol.PrincipalUser,
		IdentityID: authCtx.OwnerUserID,
	}
	meta, ok := wikiReadableMeta(cat, ownerPrincipal, targetDraft.EntityID)
	if !ok {
		return ErrDraftNotAccessible
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalUser {
		return nil
	}
	return authorizeDelegatedAgentDraft(authCtx, cat, meta, targetDraft, action)
}

func authorizeDelegatedAgentDraft(
	authCtx AuthContext,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	targetDraft collab.UserDraft,
	action DraftAction,
) error {
	cred := authCtx.Delegation
	now := authCtx.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if cred == nil || !cred.IsActive(now) ||
		cred.OwnerUserID != authCtx.OwnerUserID ||
		cred.AgentID != authCtx.ActualPrincipal.IdentityID {
		return ErrDraftDelegationRequired
	}
	if cred.DraftID == "" && len(cred.EffectiveReadSpacePrefixes()) == 0 && len(cred.EffectiveWriteSpacePrefixes()) == 0 {
		return ErrDraftNotAccessible
	}
	if cred.DraftID != "" && (targetDraft.DraftID == "" || targetDraft.DraftID != cred.DraftID) {
		return ErrDraftNotAccessible
	}
	if action == DraftActionRead {
		if !delegationSpaceAllowsAction(*cred, meta.OwnerSpacePath, DraftActionRead) {
			return ErrDraftNotAccessible
		}
		requiredScope, ok := requiredDelegationScope(action)
		if !ok || !cred.HasScope(requiredScope) {
			return ErrDraftScopeDenied
		}
	} else {
		requiredScope, ok := requiredDelegationScope(action)
		if !ok || !cred.HasScope(requiredScope) {
			return ErrDraftScopeDenied
		}
		if !delegationSpaceAllowsAction(*cred, meta.OwnerSpacePath, action) {
			return ErrDraftScopeDenied
		}
	}
	return checkAgentCeilingForDraft(authCtx.EffectiveActorPrincipal(), cat, meta, targetDraft.EntityID, action)
}

func requiredDelegationScope(action DraftAction) (collab.DelegationScope, bool) {
	switch action {
	case DraftActionRead:
		return collab.DelegationScopeDraftRead, true
	case DraftActionWrite, DraftActionDelete:
		return collab.DelegationScopeDraftWrite, true
	case DraftActionPublish:
		return collab.DelegationScopeWikiPublish, true
	default:
		return "", false
	}
}

func delegationSpaceAllowsAction(cred collab.DelegationCredential, spacePath string, action DraftAction) bool {
	if spacePath == "" {
		return true
	}
	writeAction := action == DraftActionWrite || action == DraftActionDelete || action == DraftActionPublish
	prefixes := cred.EffectiveReadSpacePrefixes()
	if writeAction {
		prefixes = cred.EffectiveWriteSpacePrefixes()
	}
	if len(prefixes) == 0 {
		if cred.DraftID != "" && len(cred.ReadSpacePrefixes) == 0 && len(cred.WriteSpacePrefixes) == 0 && strings.TrimSpace(cred.SpacePrefix) == "" {
			return true
		}
		return false
	}
	for _, prefix := range prefixes {
		if spacePathWithinPrefix(prefix, spacePath) {
			return true
		}
	}
	return false
}

func checkAgentCeilingForDraft(
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	entityID string,
	action DraftAction,
) error {
	if !wikiCanReadEntity(cat, acting, entityID) {
		return ErrDraftCeilingDenied
	}
	ceiling, ok := cat.AgentCeilings[acting.IdentityID]
	if !ok || !agentCeilingCoversSpace(ceiling, meta.OwnerSpacePath) {
		return ErrDraftCeilingDenied
	}
	switch action {
	case DraftActionRead:
		if !ceiling.MaxPerm.Has(domain.PermRead) {
			return ErrDraftCeilingDenied
		}
	case DraftActionWrite, DraftActionDelete, DraftActionPublish:
		if !ceiling.MaxPerm.Has(domain.PermWrite) {
			return ErrDraftCeilingDenied
		}
	default:
		return ErrDraftCeilingDenied
	}
	return nil
}

func agentCeilingCoversSpace(ceiling domain.AgentCeiling, spacePath string) bool {
	for _, prefix := range ceiling.AllowedPrefixes {
		if spacePathWithinPrefix(prefix, spacePath) {
			return true
		}
	}
	return false
}

func spacePathWithinPrefix(prefix, spacePath string) bool {
	normPrefix, err := domain.NormalizeSpacePath(prefix)
	if err != nil {
		return false
	}
	normSpace, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return false
	}
	if normPrefix == "/" {
		return true
	}
	return normSpace == normPrefix || strings.HasPrefix(normSpace, normPrefix+"/")
}

// draftAuthzStore wraps collab.Store so wiki.handleGetWiki's HasUserDraft
// probe automatically routes through AuthorizeDraftAccess with zero leakage.
type draftAuthzStore struct {
	collab.Store
	client *ActorClient
	nowFn  func() time.Time
}

func newDraftAuthzStore(store collab.Store, client *ActorClient, nowFn func() time.Time) collab.Store {
	if store == nil {
		return nil
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &draftAuthzStore{Store: store, client: client, nowFn: nowFn}
}

func (s *draftAuthzStore) GetUserDraft(ctx context.Context, ownerUserID, entityID string) (collab.UserDraft, error) {
	authCtx, ok := AuthContextFromContext(ctx)
	if !ok {
		return s.Store.GetUserDraft(ctx, ownerUserID, entityID)
	}
	if authCtx.OwnerUserID == "" {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	authCtx.Now = s.nowFn().UTC()
	draft, err := s.Store.GetUserDraft(ctx, authCtx.OwnerUserID, entityID)
	if err != nil {
		return collab.UserDraft{}, err
	}
	if s.client == nil {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	actor := authCtx.EffectiveActorPrincipal()
	snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &actor})
	if err != nil || snap == nil {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	if err := AuthorizeDraftAccess(authCtx, snap.Catalog, draft, DraftActionRead); err != nil {
		return collab.UserDraft{}, collab.ErrNotFound
	}
	return draft, nil
}

type draftNotificationSub struct {
	authCtx AuthContext
	draftID string
	ch      chan DraftNotification
}

type draftEventHub struct {
	mu   sync.RWMutex
	subs map[*draftNotificationSub]struct{}
}

func newDraftEventHub() *draftEventHub {
	return &draftEventHub{subs: make(map[*draftNotificationSub]struct{})}
}

func (h *draftEventHub) subscribe(authCtx AuthContext, draftID string) *draftNotificationSub {
	sub := &draftNotificationSub{
		authCtx: authCtx,
		draftID: strings.TrimSpace(draftID),
		ch:      make(chan DraftNotification, draftEventBufferSize),
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

func (h *draftEventHub) unsubscribe(sub *draftNotificationSub) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

func (h *draftEventHub) publish(
	ctx context.Context,
	delegations collab.DelegationStore,
	cat domain.CatalogState,
	now time.Time,
	note DraftNotification,
) {
	h.mu.RLock()
	subs := make([]*draftNotificationSub, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.mu.RUnlock()
	targetDraft := collab.UserDraft{
		DraftID:     note.DraftID,
		OwnerUserID: note.OwnerUserID,
		EntityID:    note.EntityID,
	}
	for _, sub := range subs {
		if !h.subscriberAuthorized(ctx, delegations, cat, now, sub, targetDraft) {
			continue
		}
		select {
		case sub.ch <- note:
		default:
		}
	}
}

func (h *draftEventHub) subscriberAuthorized(
	ctx context.Context,
	delegations collab.DelegationStore,
	cat domain.CatalogState,
	now time.Time,
	sub *draftNotificationSub,
	targetDraft collab.UserDraft,
) bool {
	if sub.draftID != "" && sub.draftID != targetDraft.DraftID {
		return false
	}
	authCtx := sub.authCtx
	authCtx.Now = now
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent {
		if authCtx.Delegation == nil || delegations == nil {
			return false
		}
		latest, err := delegations.GetDelegation(ctx, authCtx.OwnerUserID, authCtx.DelegationID)
		if err != nil || !latest.IsActive(now) {
			return false
		}
		authCtx.Delegation = &latest
	}
	return AuthorizeDraftAccess(authCtx, cat, targetDraft, DraftActionRead) == nil
}

type draftAuthzHandlers struct {
	client            *ActorClient
	store             collab.Store
	lookup            collab.DraftLookupStore
	delegations       collab.DelegationStore
	origins           publicOriginConfig
	hub               *draftEventHub
	nowFn             func() time.Time
	serviceDelegation serviceDelegationConfig
}

func newDraftAuthzHandlers(
	client *ActorClient,
	store collab.Store,
	delegations collab.DelegationStore,
	origins publicOriginConfig,
	nowFn func() time.Time,
	serviceDelegation serviceDelegationConfig,
) *draftAuthzHandlers {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	var lookup collab.DraftLookupStore
	if store != nil {
		lookup, _ = store.(collab.DraftLookupStore)
	}
	if delegations == nil && store != nil {
		delegations, _ = store.(collab.DelegationStore)
	}
	return &draftAuthzHandlers{
		client:            client,
		store:             store,
		lookup:            lookup,
		delegations:       delegations,
		origins:           origins,
		hub:               newDraftEventHub(),
		nowFn:             nowFn,
		serviceDelegation: serviceDelegation,
	}
}

func (h *draftAuthzHandlers) authContext(w http.ResponseWriter, r *http.Request) (AuthContext, bool) {
	authCtx, ok := AuthContextFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return AuthContext{}, false
	}
	authCtx.Now = h.nowFn().UTC()
	return authCtx, true
}

func (h *draftAuthzHandlers) catalogSnapshot(ctx context.Context, authCtx AuthContext) (domain.CatalogState, bool) {
	if h.client == nil {
		return domain.CatalogState{}, false
	}
	actor := authCtx.EffectiveActorPrincipal()
	snap, err := h.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &actor})
	if err != nil || snap == nil {
		return domain.CatalogState{}, false
	}
	return snap.Catalog, true
}

func writeDraftAuthzError(w http.ResponseWriter, err error, notFoundMsg string) {
	switch {
	case errors.Is(err, ErrDraftDelegationRequired):
		WriteError(w, http.StatusForbidden, ErrCodeDelegationRequired, "personal delegation credential required for agent draft access")
	case errors.Is(err, ErrDraftScopeDenied):
		WriteError(w, http.StatusForbidden, ErrCodeDelegationScopeDenied, "delegation scope does not permit this operation")
	case errors.Is(err, ErrDraftCeilingDenied):
		WriteError(w, http.StatusForbidden, ErrCodeAgentCeilingDenied, "agent ceiling does not permit this operation")
	default:
		WriteError(w, http.StatusNotFound, "NOT_FOUND", notFoundMsg)
	}
}

func (h *draftAuthzHandlers) requireHumanUser(w http.ResponseWriter, r *http.Request) (AuthContext, bool) {
	authCtx, ok := h.authContext(w, r)
	if !ok {
		return AuthContext{}, false
	}
	if authCtx.ActualPrincipal.Kind != protocol.PrincipalUser || authCtx.Delegation != nil {
		WriteError(w, http.StatusForbidden, ErrCodeDelegationUserOnly, "only human users may manage personal delegation credentials")
		return AuthContext{}, false
	}
	return authCtx, true
}

func (h *draftAuthzHandlers) handleCreateDelegation(w http.ResponseWriter, r *http.Request) {
	selection, ok := h.selectDelegationMintPath(w, r)
	if !ok {
		return
	}
	if h.delegations == nil {
		writeInternalError(w)
		return
	}
	var req DelegationCreateReq
	if !decodeV2OrFail(w, r, &req, "agent_id", "scopes") {
		return
	}
	now := selection.authCtx.Now
	spacePrefix := strings.TrimSpace(req.SpacePrefix)
	if spacePrefix != "" {
		norm, normErr := domain.NormalizeSpacePath(spacePrefix)
		if normErr != nil {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid space_prefix")
			return
		}
		spacePrefix = norm
	}
	draftID := strings.TrimSpace(req.DraftID)
	switch selection.path {
	case delegationMintParentToken:
		h.handleDerivedDelegationMint(w, r, selection, req, now, spacePrefix, draftID)
	case delegationMintServiceRoot:
		h.handleServiceRootDelegationMint(w, r, selection, req, now, spacePrefix, draftID)
	default:
		h.handleHumanDelegationMint(w, r, selection, req, now, spacePrefix, draftID)
	}
}

func (h *draftAuthzHandlers) handleDerivedDelegationMint(
	w http.ResponseWriter,
	r *http.Request,
	selection delegationMintSelection,
	req DelegationCreateReq,
	now time.Time,
	spacePrefix, draftID string,
) {
	parent := selection.parent
	if parent == nil {
		WriteError(w, http.StatusUnauthorized, ErrCodeDelegationInvalid, "invalid delegation credential")
		return
	}
	requestedParent := strings.TrimSpace(req.ParentDelegationID)
	if requestedParent != "" && requestedParent != parent.DelegationID {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "parent_delegation_id must match the active delegation token")
		return
	}
	if draftID != "" && !h.verifyOwnedDraftForDelegation(w, r.Context(), selection.ownerUserID, draftID) {
		return
	}
	expiresAt, err := resolveDerivedDelegationExpiry(now, req.TTLSeconds, req.ExpiresAt, parent.ExpiresAt)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	issued, err := h.delegations.CreateDelegation(r.Context(), collab.CreateDelegationRequest{
		OwnerUserID:        selection.ownerUserID,
		AgentID:            req.AgentID,
		Scopes:             req.Scopes,
		DraftID:            draftID,
		SpacePrefix:        spacePrefix,
		ReadSpacePrefixes:  req.ReadSpacePrefixes,
		WriteSpacePrefixes: req.WriteSpacePrefixes,
		ParentDelegationID: parent.DelegationID,
		Now:                now,
		ExpiresAt:          expiresAt,
	})
	if err != nil {
		writeDelegationCreateError(w, err)
		return
	}
	h.logDelegationAudit(newDelegationAuditEvent("derived", selection.minter, issued, now))
	WriteJSON(w, http.StatusCreated, issued)
}

func (h *draftAuthzHandlers) handleServiceRootDelegationMint(
	w http.ResponseWriter,
	r *http.Request,
	selection delegationMintSelection,
	req DelegationCreateReq,
	now time.Time,
	spacePrefix, draftID string,
) {
	if strings.TrimSpace(req.ParentDelegationID) != "" {
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "service principal may only mint root delegations")
		return
	}
	if len(req.Scopes) == 0 {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "at least one scope is required")
		return
	}
	invalidScopes, deniedScopes := h.serviceDelegation.validateRequestedScopes(req.Scopes)
	if len(invalidScopes) > 0 {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "unsupported delegation scope")
		return
	}
	if len(deniedScopes) > 0 {
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation scope exceeds service ceiling")
		return
	}
	if err := validateServiceDelegationResourceRequest(req, spacePrefix, draftID); err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	expiresAt, err := resolveServiceDelegationExpiry(now, req.TTLSeconds, req.ExpiresAt, h.serviceDelegation.maxTTL)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	var draft *collab.UserDraft
	if draftID != "" {
		owned, ok := h.lookupOwnedDraft(w, r.Context(), selection.ownerUserID, draftID)
		if !ok {
			return
		}
		draft = &owned
	}
	if err := h.authorizeServiceDelegationForHuman(r.Context(), selection.ownerUserID, req, draft); err != nil {
		if errors.Is(err, errServiceDelegationHumanPermission) {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation exceeds on_behalf_of_user permissions")
			return
		}
		writeInternalError(w)
		return
	}
	issued, err := h.delegations.CreateDelegation(r.Context(), collab.CreateDelegationRequest{
		OwnerUserID:        selection.ownerUserID,
		AgentID:            req.AgentID,
		Scopes:             req.Scopes,
		DraftID:            draftID,
		SpacePrefix:        spacePrefix,
		ReadSpacePrefixes:  req.ReadSpacePrefixes,
		WriteSpacePrefixes: req.WriteSpacePrefixes,
		ParentDelegationID: "",
		Now:                now,
		ExpiresAt:          expiresAt,
	})
	if err != nil {
		writeDelegationCreateError(w, err)
		return
	}
	h.logDelegationAudit(newDelegationAuditEvent("service_minted", selection.minter, issued, now))
	WriteJSON(w, http.StatusCreated, issued)
}

func (h *draftAuthzHandlers) handleHumanDelegationMint(
	w http.ResponseWriter,
	r *http.Request,
	selection delegationMintSelection,
	req DelegationCreateReq,
	now time.Time,
	spacePrefix, draftID string,
) {
	expiresAt, err := resolveDelegationExpiry(now, req.TTLSeconds, req.ExpiresAt)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	if draftID != "" && !h.verifyOwnedDraftForDelegation(w, r.Context(), selection.ownerUserID, draftID) {
		return
	}
	issued, err := h.delegations.CreateDelegation(r.Context(), collab.CreateDelegationRequest{
		OwnerUserID:        selection.ownerUserID,
		AgentID:            req.AgentID,
		Scopes:             req.Scopes,
		DraftID:            draftID,
		SpacePrefix:        spacePrefix,
		ReadSpacePrefixes:  req.ReadSpacePrefixes,
		WriteSpacePrefixes: req.WriteSpacePrefixes,
		ParentDelegationID: strings.TrimSpace(req.ParentDelegationID),
		Now:                now,
		ExpiresAt:          expiresAt,
	})
	if err != nil {
		writeDelegationCreateError(w, err)
		return
	}
	if issued.Credential.ParentDelegationID != "" {
		h.logDelegationAudit(newDelegationAuditEvent("derived", selection.minter, issued, now))
	}
	WriteJSON(w, http.StatusCreated, issued)
}

type delegationMintPath int

const (
	delegationMintHuman delegationMintPath = iota
	delegationMintServiceRoot
	delegationMintParentToken
)

type delegationMintSelection struct {
	path        delegationMintPath
	authCtx     AuthContext
	ownerUserID string
	minter      string
	parent      *collab.DelegationCredential
}

func (h *draftAuthzHandlers) selectDelegationMintPath(
	w http.ResponseWriter,
	r *http.Request,
) (delegationMintSelection, bool) {
	authCtx, ok := h.authContext(w, r)
	if !ok {
		return delegationMintSelection{}, false
	}
	principal := authCtx.ActualPrincipal
	switch principal.Kind {
	case protocol.PrincipalSystem:
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "system principals may not mint delegations")
		return delegationMintSelection{}, false
	case protocol.PrincipalUser:
		if authCtx.Delegation != nil {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credentials may not mint delegations for users")
			return delegationMintSelection{}, false
		}
		owner := authCtx.OwnerUserID
		if owner == "" {
			owner = principal.IdentityID
		}
		return delegationMintSelection{
			path:        delegationMintHuman,
			authCtx:     authCtx,
			ownerUserID: owner,
			minter:      principal.IdentityID,
		}, true
	case protocol.PrincipalAgent:
		if authCtx.Delegation != nil {
			if !authCtx.Delegation.IsActive(authCtx.Now) {
				WriteError(w, http.StatusUnauthorized, ErrCodeDelegationExpired, "delegation credential is not active")
				return delegationMintSelection{}, false
			}
			cred := *authCtx.Delegation
			return delegationMintSelection{
				path:        delegationMintParentToken,
				authCtx:     authCtx,
				ownerUserID: cred.OwnerUserID,
				minter:      principal.IdentityID,
				parent:      &cred,
			}, true
		}
		if !h.serviceDelegation.isTrustedServicePrincipal(principal.IdentityID) {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "agent is not authorized to mint delegations")
			return delegationMintSelection{}, false
		}
		if strings.TrimSpace(principal.OnBehalfOfUser) == "" {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "trusted service principal requires on_behalf_of_user")
			return delegationMintSelection{}, false
		}
		owner := principal.OnBehalfOfUser
		if err := (protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: owner}).Validate(); err != nil {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "invalid on_behalf_of_user")
			return delegationMintSelection{}, false
		}
		return delegationMintSelection{
			path:        delegationMintServiceRoot,
			authCtx:     authCtx,
			ownerUserID: owner,
			minter:      principal.IdentityID,
		}, true
	default:
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "principal is not authorized to mint delegations")
		return delegationMintSelection{}, false
	}
}

func validateServiceDelegationResourceRequest(
	req DelegationCreateReq,
	spacePrefix, draftID string,
) error {
	if err := (protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: req.AgentID}).Validate(); err != nil {
		return errors.New("invalid agent_id")
	}
	hasExplicitPrefixes := req.ReadSpacePrefixes != nil || req.WriteSpacePrefixes != nil
	if spacePrefix != "" && hasExplicitPrefixes {
		return errors.New("space_prefix cannot be combined with read/write space prefixes")
	}
	if draftID == "" && len(req.ReadSpacePrefixes) == 0 && len(req.WriteSpacePrefixes) == 0 && spacePrefix == "" {
		return errors.New("draft_id, space_prefix, or read/write space prefixes are required")
	}
	for _, raw := range req.ReadSpacePrefixes {
		if _, ok := normalizeServiceDelegationPrefix(raw); !ok {
			return errors.New("invalid read_space_prefixes entry")
		}
	}
	for _, raw := range req.WriteSpacePrefixes {
		if _, ok := normalizeServiceDelegationPrefix(raw); !ok {
			return errors.New("invalid write_space_prefixes entry")
		}
	}
	return nil
}

func writeDelegationCreateError(w http.ResponseWriter, err error) {
	if errors.Is(err, collab.ErrInvalidDelegation) || errors.Is(err, collab.ErrDelegationRevoked) || errors.Is(err, collab.ErrDelegationExpired) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
		return
	}
	writeInternalError(w)
}

func resolveDelegationExpiry(now time.Time, ttlSeconds int64, explicit *time.Time) (time.Time, error) {
	if explicit != nil {
		if !explicit.UTC().After(now) {
			return time.Time{}, errors.New("expires_at must be in the future")
		}
		return explicit.UTC(), nil
	}
	if ttlSeconds < 0 {
		return time.Time{}, errors.New("ttl_seconds must be positive")
	}
	if ttlSeconds == 0 {
		return now.Add(defaultDelegationTTL), nil
	}
	return now.Add(time.Duration(ttlSeconds) * time.Second), nil
}

func (h *draftAuthzHandlers) verifyOwnedDraftForDelegation(
	w http.ResponseWriter,
	ctx context.Context,
	ownerUserID, draftID string,
) bool {
	_, ok := h.lookupOwnedDraft(w, ctx, ownerUserID, draftID)
	return ok
}

func (h *draftAuthzHandlers) lookupOwnedDraft(
	w http.ResponseWriter,
	ctx context.Context,
	ownerUserID, draftID string,
) (collab.UserDraft, bool) {
	if h.lookup == nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	draft, err := h.lookup.GetUserDraftByID(ctx, draftID)
	if errors.Is(err, collab.ErrNotFound) || (err == nil && draft.OwnerUserID != ownerUserID) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return collab.UserDraft{}, false
	}
	if err != nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	return draft, true
}

func (h *draftAuthzHandlers) handleListDelegations(w http.ResponseWriter, r *http.Request) {
	authCtx, ok := h.requireHumanUser(w, r)
	if !ok {
		return
	}
	if h.delegations == nil {
		writeInternalError(w)
		return
	}
	rows, err := h.delegations.ListDelegations(r.Context(), authCtx.OwnerUserID)
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, DelegationsResp{Delegations: rows})
}

func (h *draftAuthzHandlers) handleRevokeDelegation(w http.ResponseWriter, r *http.Request) {
	var (
		ownerUserID string
		now         time.Time
		ok          bool
	)
	if r.Method == http.MethodDelete {
		authCtx, authOK := h.requireHumanUser(w, r)
		if !authOK {
			return
		}
		ownerUserID, now = authCtx.OwnerUserID, authCtx.Now
	} else {
		authCtx, authOK := h.authContext(w, r)
		if !authOK {
			return
		}
		delegationID := strings.TrimSpace(chi.URLParam(r, "delegationID"))
		if delegationID == "" {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "delegation_id is required")
			return
		}
		ownerUserID, ok = h.authorizeDelegationRevocation(w, r, authCtx, delegationID)
		if !ok {
			return
		}
		now = authCtx.Now
	}
	delegationID := strings.TrimSpace(chi.URLParam(r, "delegationID"))
	if delegationID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "delegation_id is required")
		return
	}
	if h.delegations == nil {
		writeInternalError(w)
		return
	}
	revoked, err := h.delegations.RevokeDelegation(r.Context(), ownerUserID, delegationID, now)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "delegation not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, revoked)
}

func (h *draftAuthzHandlers) authorizeDelegationRevocation(
	w http.ResponseWriter,
	r *http.Request,
	authCtx AuthContext,
	delegationID string,
) (string, bool) {
	principal := authCtx.ActualPrincipal
	switch principal.Kind {
	case protocol.PrincipalSystem:
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "system principals may not revoke delegations")
		return "", false
	case protocol.PrincipalUser:
		if authCtx.Delegation != nil {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credentials may not revoke delegations for users")
			return "", false
		}
		owner := authCtx.OwnerUserID
		if owner == "" {
			owner = principal.IdentityID
		}
		return owner, true
	case protocol.PrincipalAgent:
		if authCtx.Delegation != nil {
			if !authCtx.Delegation.IsActive(authCtx.Now) {
				WriteError(w, http.StatusUnauthorized, ErrCodeDelegationExpired, "delegation credential is not active")
				return "", false
			}
			owner := authCtx.Delegation.OwnerUserID
			target, err := h.delegations.GetDelegation(r.Context(), owner, delegationID)
			if errors.Is(err, collab.ErrNotFound) {
				WriteError(w, http.StatusNotFound, "NOT_FOUND", "delegation not found")
				return "", false
			}
			if err != nil {
				writeInternalError(w)
				return "", false
			}
			if !h.delegationDescendsFrom(r.Context(), owner, target, authCtx.Delegation.DelegationID) {
				WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credential may only revoke itself or its descendants")
				return "", false
			}
			return owner, true
		}
		if !h.serviceDelegation.isTrustedServicePrincipal(principal.IdentityID) {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "agent is not authorized to revoke delegations")
			return "", false
		}
		if strings.TrimSpace(principal.OnBehalfOfUser) == "" {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "trusted service principal requires on_behalf_of_user")
			return "", false
		}
		owner := principal.OnBehalfOfUser
		if err := (protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: owner}).Validate(); err != nil {
			WriteError(w, http.StatusForbidden, ErrCodeForbidden, "invalid on_behalf_of_user")
			return "", false
		}
		return owner, true
	default:
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "principal is not authorized to revoke delegations")
		return "", false
	}
}

func (h *draftAuthzHandlers) delegationDescendsFrom(
	ctx context.Context,
	ownerUserID string,
	target collab.DelegationCredential,
	ancestorID string,
) bool {
	seen := make(map[string]struct{})
	current := target
	for {
		if current.DelegationID == ancestorID {
			return true
		}
		if current.ParentDelegationID == "" {
			return false
		}
		if _, cycle := seen[current.DelegationID]; cycle {
			return false
		}
		seen[current.DelegationID] = struct{}{}
		parent, err := h.delegations.GetDelegation(ctx, ownerUserID, current.ParentDelegationID)
		if err != nil {
			return false
		}
		current = parent
	}
}

func (h *draftAuthzHandlers) rejectUnbondedAgent(w http.ResponseWriter, authCtx AuthContext) bool {
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent && (authCtx.Delegation == nil || authCtx.OwnerUserID == "") {
		writeDraftAuthzError(w, ErrDraftDelegationRequired, "draft not found")
		return true
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalSystem {
		writeDraftAuthzError(w, ErrDraftDelegationRequired, "draft not found")
		return true
	}
	return false
}

func (h *draftAuthzHandlers) enforceAgentBonding(w http.ResponseWriter, r *http.Request) bool {
	authCtx, ok := AuthContextFromContext(r.Context())
	if !ok {
		return true
	}
	return !h.rejectUnbondedAgent(w, authCtx)
}

func (h *draftAuthzHandlers) wrapGetDrafts(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h != nil && !h.enforceAgentBonding(w, r) {
			return
		}
		if h == nil || h.store == nil {
			fallback(w, r)
			return
		}
		h.handleGetDrafts(w, r)
	}
}

func (h *draftAuthzHandlers) wrapPutDraft(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h != nil && !h.enforceAgentBonding(w, r) {
			return
		}
		if h == nil || h.store == nil {
			fallback(w, r)
			return
		}
		h.handlePutDraft(w, r)
	}
}

func (h *draftAuthzHandlers) wrapDeleteDraft(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h != nil && !h.enforceAgentBonding(w, r) {
			return
		}
		if h == nil || h.store == nil {
			fallback(w, r)
			return
		}
		h.handleDeleteDraft(w, r)
	}
}

func (h *draftAuthzHandlers) handleGetDrafts(w http.ResponseWriter, r *http.Request) {
	authCtx, ok := h.authContext(w, r)
	if !ok || h.rejectUnbondedAgent(w, authCtx) {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	cat, ok := h.catalogSnapshot(ctx, authCtx)
	if !ok {
		writeInternalError(w)
		return
	}
	if draftID := strings.TrimSpace(chi.URLParam(r, "draftID")); draftID != "" {
		h.serveSingleDraftByID(w, ctx, authCtx, cat, draftID)
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	if entityID := strings.TrimSpace(query.Get("entity_id")); entityID != "" {
		h.serveSingleDraftByEntity(w, ctx, authCtx, cat, entityID)
		return
	}
	rows, err := h.store.ListUserDrafts(ctx, authCtx.OwnerUserID)
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	filtered := make([]collab.UserDraft, 0, len(rows))
	for _, draft := range rows {
		if AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead) == nil {
			filtered = append(filtered, draft)
		}
	}
	WriteJSON(w, http.StatusOK, DraftsResp{Drafts: filtered})
}

func (h *draftAuthzHandlers) serveSingleDraftByID(
	w http.ResponseWriter,
	ctx context.Context,
	authCtx AuthContext,
	cat domain.CatalogState,
	draftID string,
) {
	if h.lookup == nil {
		writeInternalError(w)
		return
	}
	draft, err := h.lookup.GetUserDraftByID(ctx, draftID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	WriteJSON(w, http.StatusOK, draft)
}

func (h *draftAuthzHandlers) serveSingleDraftByEntity(
	w http.ResponseWriter,
	ctx context.Context,
	authCtx AuthContext,
	cat domain.CatalogState,
	entityID string,
) {
	draft, err := h.store.GetUserDraft(ctx, authCtx.OwnerUserID, entityID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	WriteJSON(w, http.StatusOK, draft)
}

func (h *draftAuthzHandlers) handlePutDraft(w http.ResponseWriter, r *http.Request) {
	authCtx, ok := h.authContext(w, r)
	if !ok || h.rejectUnbondedAgent(w, authCtx) {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	var req DraftPutReq
	if !decodeV2OrFail(w, r, &req, "content_markdown") {
		return
	}
	ctx := r.Context()
	cat, ok := h.catalogSnapshot(ctx, authCtx)
	if !ok {
		writeInternalError(w)
		return
	}
	target, ok := h.resolvePutDraftTarget(w, r, authCtx)
	if !ok {
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, target, DraftActionWrite); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	draftRecord := collab.UserDraft{
		OwnerUserID:         authCtx.OwnerUserID,
		EntityID:            target.EntityID,
		ContentMarkdown:     req.ContentMarkdown,
		Summary:             req.Summary,
		LastEditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:        authCtx.DelegationID,
		UpdatedAt:           authCtx.Now,
	}
	var (
		stored collab.UserDraft
		err    error
	)
	if target.DraftID != "" && h.lookup != nil {
		stored, err = h.lookup.UpdateUserDraftByID(ctx, target.DraftID, draftRecord)
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
	} else {
		stored, err = h.store.PutUserDraft(ctx, draftRecord)
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	h.hub.publish(ctx, h.delegations, cat, authCtx.Now, DraftNotification{
		Type:                "draft.updated",
		DraftID:             stored.DraftID,
		EntityID:            stored.EntityID,
		OwnerUserID:         stored.OwnerUserID,
		LastEditorPrincipal: stored.LastEditorPrincipal,
		DelegationID:        stored.DelegationID,
		UpdatedAt:           stored.UpdatedAt,
	})
	WriteJSON(w, http.StatusOK, stored)
}

func (h *draftAuthzHandlers) resolvePutDraftTarget(
	w http.ResponseWriter,
	r *http.Request,
	authCtx AuthContext,
) (collab.UserDraft, bool) {
	ctx := r.Context()
	if draftID := strings.TrimSpace(chi.URLParam(r, "draftID")); draftID != "" {
		if h.lookup == nil {
			writeInternalError(w)
			return collab.UserDraft{}, false
		}
		existing, err := h.lookup.GetUserDraftByID(ctx, draftID)
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return collab.UserDraft{}, false
		}
		if err != nil {
			writeInternalError(w)
			return collab.UserDraft{}, false
		}
		return existing, true
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return collab.UserDraft{}, false
	}
	entityID := strings.TrimSpace(query.Get("entity_id"))
	if entityID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "entity_id is required")
		return collab.UserDraft{}, false
	}
	existing, err := h.store.GetUserDraft(ctx, authCtx.OwnerUserID, entityID)
	if err == nil {
		return existing, true
	}
	if !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	return collab.UserDraft{
		OwnerUserID: authCtx.OwnerUserID,
		EntityID:    entityID,
	}, true
}

func (h *draftAuthzHandlers) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	authCtx, ok := h.authContext(w, r)
	if !ok || h.rejectUnbondedAgent(w, authCtx) {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	cat, ok := h.catalogSnapshot(ctx, authCtx)
	if !ok {
		writeInternalError(w)
		return
	}
	target, ok := h.resolveExistingDraftForDelete(w, r, authCtx)
	if !ok {
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, target, DraftActionDelete); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	var deleteErr error
	if target.DraftID != "" && h.lookup != nil {
		deleteErr = h.lookup.DeleteUserDraftByID(ctx, target.OwnerUserID, target.DraftID)
	} else {
		deleteErr = h.store.DeleteUserDraft(ctx, target.OwnerUserID, target.EntityID)
	}
	if deleteErr != nil {
		if errors.Is(deleteErr, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
		writeInternalError(w)
		return
	}
	h.hub.publish(ctx, h.delegations, cat, authCtx.Now, DraftNotification{
		Type:                "draft.deleted",
		DraftID:             target.DraftID,
		EntityID:            target.EntityID,
		OwnerUserID:         target.OwnerUserID,
		LastEditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:        authCtx.DelegationID,
		UpdatedAt:           authCtx.Now,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *draftAuthzHandlers) resolveExistingDraftForDelete(
	w http.ResponseWriter,
	r *http.Request,
	authCtx AuthContext,
) (collab.UserDraft, bool) {
	ctx := r.Context()
	if draftID := strings.TrimSpace(chi.URLParam(r, "draftID")); draftID != "" {
		if h.lookup == nil {
			writeInternalError(w)
			return collab.UserDraft{}, false
		}
		existing, err := h.lookup.GetUserDraftByID(ctx, draftID)
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return collab.UserDraft{}, false
		}
		if err != nil {
			writeInternalError(w)
			return collab.UserDraft{}, false
		}
		return existing, true
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return collab.UserDraft{}, false
	}
	entityID := strings.TrimSpace(query.Get("entity_id"))
	if entityID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "entity_id is required")
		return collab.UserDraft{}, false
	}
	existing, err := h.store.GetUserDraft(ctx, authCtx.OwnerUserID, entityID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return collab.UserDraft{}, false
	}
	if err != nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	return existing, true
}

// wrapGetWiki applies the delegated principal strictly inside the approved
// wiki read boundary so HasUserDraft and entity read checks use the verified
// delegation without mutating PrincipalFromContext for unrelated routes.
func (h *draftAuthzHandlers) wrapGetWiki(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if ok && authCtx.Delegation != nil {
			r = r.WithContext(context.WithValue(r.Context(), principalContextKey{}, authCtx.EffectiveActorPrincipal()))
		}
		next(w, r)
	}
}

// wrapPutWiki enforces strict separation between draft:write and wiki:publish
// whenever a delegated agent calls PUT /api/v1/wiki/{entityID}.
func (h *draftAuthzHandlers) wrapPutWiki(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if !ok || authCtx.Delegation == nil {
			next(w, r)
			return
		}
		authCtx.Now = h.nowFn().UTC()
		cat, ok := h.catalogSnapshot(r.Context(), authCtx)
		if !ok {
			writeInternalError(w)
			return
		}
		entityID, err := extractExportEntityIDParam(r)
		if err != nil {
			WriteURIResolveError(w, err)
			return
		}
		target := collab.UserDraft{
			OwnerUserID: authCtx.OwnerUserID,
			EntityID:    entityID,
		}
		if h.store != nil {
			if existing, err := h.store.GetUserDraft(r.Context(), authCtx.OwnerUserID, entityID); err == nil {
				target = existing
			}
		}
		if err := AuthorizeDraftAccess(authCtx, cat, target, DraftActionPublish); err != nil {
			writeDraftAuthzError(w, err, "wiki not found")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), principalContextKey{}, authCtx.EffectiveActorPrincipal()))
		next(w, r)
	}
}

// wrapWebSocket enforces draft notification authorization when a client
// subscribes to draft notifications (?channel=drafts or ?draft_id=...).
func (h *draftAuthzHandlers) wrapWebSocket(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, ok := parseRequestQuery(w, r)
		if !ok {
			return
		}
		channel := strings.TrimSpace(query.Get("channel"))
		draftID := strings.TrimSpace(query.Get("draft_id"))
		if channel != "drafts" && draftID == "" {
			next(w, r)
			return
		}
		h.handleDraftWebSocket(w, r, draftID)
	}
}

func (h *draftAuthzHandlers) handleDraftWebSocket(w http.ResponseWriter, r *http.Request, draftID string) {
	scheme, host, ok := resolveSameOriginWebSocket(r, h.origins)
	if !ok {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin websocket rejected")
		return
	}
	authCtx, ok := h.authorizeDraftWebSocket(w, r, draftID)
	if !ok {
		return
	}
	sub := h.hub.subscribe(authCtx, draftID)
	defer h.hub.unsubscribe(sub)
	acceptReq := websocketAcceptRequest(r, scheme, host)
	conn, err := websocket.Accept(w, acceptReq, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	wsCtx := conn.CloseRead(r.Context())
	h.deliverDraftNotifications(wsCtx, sub, func(ctx context.Context, payload []byte) error {
		return conn.Write(ctx, websocket.MessageText, payload)
	})
}

func (h *draftAuthzHandlers) deliverDraftNotifications(
	ctx context.Context,
	sub *draftNotificationSub,
	writeFrame func(ctx context.Context, payload []byte) error,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case note, ok := <-sub.ch:
			if !ok {
				return
			}
			allow, closeSub := h.authorizeQueuedNotification(ctx, sub, note)
			if closeSub {
				return
			}
			if !allow {
				continue
			}
			payload, marshalErr := json.Marshal(note)
			if marshalErr != nil {
				return
			}
			if writeErr := writeFrame(ctx, payload); writeErr != nil {
				return
			}
		}
	}
}

func (h *draftAuthzHandlers) authorizeQueuedNotification(
	ctx context.Context,
	sub *draftNotificationSub,
	note DraftNotification,
) (allow, closeSub bool) {
	if sub.draftID != "" && sub.draftID != note.DraftID {
		return false, false
	}
	now := h.nowFn().UTC()
	authCtx := sub.authCtx
	authCtx.Now = now
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent {
		if authCtx.Delegation == nil || h.delegations == nil {
			return false, true
		}
		latest, err := h.delegations.GetDelegation(ctx, authCtx.OwnerUserID, authCtx.DelegationID)
		if err != nil || !latest.IsActive(now) {
			return false, true
		}
		authCtx.Delegation = &latest
	}
	cat, ok := h.catalogSnapshot(ctx, authCtx)
	if !ok {
		return false, false
	}
	targetDraft := collab.UserDraft{
		DraftID:     note.DraftID,
		OwnerUserID: note.OwnerUserID,
		EntityID:    note.EntityID,
	}
	if AuthorizeDraftAccess(authCtx, cat, targetDraft, DraftActionRead) != nil {
		return false, false
	}
	return true, false
}

// DeliverBufferedDraftNotification drives the WebSocket notification delivery
// loop with a pre-buffered notification so callers and tests can verify
// delivery-time delegation and catalog reauthorization deterministically.
func (s *Server) DeliverBufferedDraftNotification(
	ctx context.Context,
	authCtx AuthContext,
	filterDraftID string,
	note DraftNotification,
	writeFrame func(ctx context.Context, payload []byte) error,
) {
	if s == nil || s.draftAuthz == nil {
		return
	}
	sub := &draftNotificationSub{
		authCtx: authCtx,
		draftID: strings.TrimSpace(filterDraftID),
		ch:      make(chan DraftNotification, 1),
	}
	sub.ch <- note
	close(sub.ch)
	s.draftAuthz.deliverDraftNotifications(ctx, sub, writeFrame)
}

func (h *draftAuthzHandlers) authorizeDraftWebSocket(w http.ResponseWriter, r *http.Request, draftID string) (AuthContext, bool) {
	authCtx, ok := h.authContext(w, r)
	if !ok || h.rejectUnbondedAgent(w, authCtx) {
		return AuthContext{}, false
	}
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent && !authCtx.Delegation.HasScope(collab.DelegationScopeDraftRead) {
		writeDraftAuthzError(w, ErrDraftScopeDenied, "draft not found")
		return AuthContext{}, false
	}
	if draftID == "" {
		return authCtx, true
	}
	cat, ok := h.catalogSnapshot(r.Context(), authCtx)
	if !ok || h.lookup == nil {
		writeInternalError(w)
		return AuthContext{}, false
	}
	draft, err := h.lookup.GetUserDraftByID(r.Context(), draftID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return AuthContext{}, false
	}
	if err != nil {
		writeInternalError(w)
		return AuthContext{}, false
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return AuthContext{}, false
	}
	return authCtx, true
}

func websocketAcceptRequest(r *http.Request, scheme, host string) *http.Request {
	if host == "" || (host == r.Host && (scheme != "https" || r.TLS != nil)) {
		return r
	}
	clone := r.Clone(r.Context())
	clone.Host = host
	if scheme == "https" && clone.TLS == nil {
		clone.TLS = &tls.ConnectionState{}
	}
	return clone
}
