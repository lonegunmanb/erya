package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const maxRequestBodyBytes = 4 << 20

type catalogServer struct {
	client *ActorClient
}

type createSpaceRequest struct {
	SpacePath    string            `json:"space_path"`
	ExplicitMode *domain.AgentMode `json:"explicit_mode,omitempty"`
	VaultFence   bool              `json:"vault_fence,omitempty"`
}

type setAgentModeRequest struct {
	SpacePath    string            `json:"space_path"`
	ExplicitMode *domain.AgentMode `json:"explicit_mode,omitempty"`
}

type setVaultFenceRequest struct {
	SpacePath  string `json:"space_path"`
	VaultFence bool   `json:"vault_fence"`
}

type grantPermissionRequest struct {
	SpacePath string                `json:"space_path"`
	SubjectID string                `json:"subject_id"`
	PermMask  domain.PermissionMask `json:"perm_mask"`
}

type setAgentCeilingRequest struct {
	AgentID         string                `json:"agent_id"`
	MaxPerm         domain.PermissionMask `json:"max_perm"`
	AllowedPrefixes []string              `json:"allowed_prefixes,omitempty"`
}

type getCatalogResponse struct {
	Catalog           domain.CatalogState `json:"catalog"`
	AllowedPrefixes   []string            `json:"allowed_prefixes"`
	DeniedVaultFences []string            `json:"denied_vault_fences"`
}

type commandErrorMask func(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	code string,
) string

func newCatalogHandlers(client *ActorClient) *catalogServer {
	return &catalogServer{client: client}
}

func (s *catalogServer) handleGetCatalog(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	resp, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	allowed, denied, err := domain.AllowedSearchScope(resp.Catalog, principal)
	if err != nil {
		writeInternalError(w)
		return
	}
	if allowed == nil {
		allowed = []string{}
	}
	if denied == nil {
		denied = []string{}
	}
	WriteJSON(w, http.StatusOK, getCatalogResponse{
		Catalog:           projectCatalogForCaller(resp.Catalog, allowed, denied),
		AllowedPrefixes:   allowed,
		DeniedVaultFences: denied,
	})
}

func (s *catalogServer) handleCreateSpace(w http.ResponseWriter, r *http.Request) {
	var req createSpaceRequest
	if !decodeOrFail(w, r, &req, "space_path") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind:         catalog.CmdCreateSpace,
		SpacePath:    req.SpacePath,
		ExplicitMode: req.ExplicitMode,
		VaultFence:   req.VaultFence,
	}, http.StatusCreated, func(cat domain.CatalogState, principal protocol.CallerPrincipal, code string) string {
		return maskCreateSpaceError(cat, principal, req, code)
	})
}

func (s *catalogServer) handleSetAgentMode(w http.ResponseWriter, r *http.Request) {
	var req setAgentModeRequest
	if !decodeOrFail(w, r, &req, "space_path") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind:         catalog.CmdSetAgentMode,
		SpacePath:    req.SpacePath,
		ExplicitMode: req.ExplicitMode,
	}, http.StatusOK, func(cat domain.CatalogState, principal protocol.CallerPrincipal, code string) string {
		return maskAgentModeError(cat, principal, req, code)
	})
}

func (s *catalogServer) handleSetVaultFence(w http.ResponseWriter, r *http.Request) {
	var req setVaultFenceRequest
	if !decodeOrFail(w, r, &req, "space_path", "vault_fence") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind:       catalog.CmdSetVaultFence,
		SpacePath:  req.SpacePath,
		VaultFence: req.VaultFence,
	}, http.StatusOK, func(cat domain.CatalogState, principal protocol.CallerPrincipal, code string) string {
		return maskVaultFenceError(cat, principal, req.SpacePath, code)
	})
}

func (s *catalogServer) handleGrantPermission(w http.ResponseWriter, r *http.Request) {
	var req grantPermissionRequest
	if !decodeOrFail(w, r, &req, "space_path", "subject_id", "perm_mask") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind:      catalog.CmdGrantPermission,
		SpacePath: req.SpacePath,
		SubjectID: req.SubjectID,
		PermMask:  req.PermMask,
	}, http.StatusOK, func(cat domain.CatalogState, principal protocol.CallerPrincipal, code string) string {
		return maskGrantPermissionError(cat, principal, req.SpacePath, code)
	})
}

func (s *catalogServer) handleSetAgentCeiling(w http.ResponseWriter, r *http.Request) {
	var req setAgentCeilingRequest
	if !decodeOrFail(w, r, &req, "agent_id", "max_perm", "allowed_prefixes") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind: catalog.CmdSetAgentCeiling,
		Ceiling: &domain.AgentCeiling{
			AgentID:         req.AgentID,
			MaxPerm:         req.MaxPerm,
			AllowedPrefixes: req.AllowedPrefixes,
		},
	}, http.StatusOK, nil)
}

func (s *catalogServer) handleRegisterSymlink(w http.ResponseWriter, r *http.Request) {
	var def domain.SymlinkDef
	if !decodeOrFail(w, r, &def,
		"link_id", "via_space_path", "host_space_path", "entity_id", "mode") {
		return
	}
	s.dispatchCatalogCommand(w, r, catalog.CatalogCommandReq{
		Kind:         catalog.CmdRegisterSymlink,
		SpacePath:    def.HostSpacePath,
		ViaSpacePath: def.ViaSpacePath,
		Symlink:      &def,
	}, http.StatusCreated, func(cat domain.CatalogState, principal protocol.CallerPrincipal, code string) string {
		return maskRegisterSymlinkError(cat, principal, def, code)
	})
}

func (s *catalogServer) handleUnlinkSymlink(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	linkID := resolveUnlinkLinkID(r)
	link, ok := snapshot.Catalog.Symlinks[linkID]
	if !ok {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "symlink not found")
		return
	}
	resp, err := s.client.ApplyCatalogCommand(r.Context(), catalog.CatalogCommandReq{
		Kind:         catalog.CmdUnlinkSymlink,
		Actor:        principal,
		SpacePath:    link.HostSpacePath,
		ViaSpacePath: link.ViaSpacePath,
		LinkID:       linkID,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		if !callerCanUnlink(snapshot.Catalog, principal, link) &&
			!symlinkObservable(snapshot.Catalog, principal, link) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "symlink not found")
			return
		}
		if !principal.IsHumanGovernanceAuthorized() {
			writeCommandRejected(w, "GOVERNANCE_HUMAN_ONLY")
			return
		}
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	if err := s.fenceHostUnlink(r.Context(), principal, link); err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *catalogServer) dispatchCatalogCommand(
	w http.ResponseWriter,
	r *http.Request,
	req catalog.CatalogCommandReq,
	successStatus int,
	mask commandErrorMask,
) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	req.Actor = principal
	var cat domain.CatalogState
	if mask != nil && principal.IsHumanGovernanceAuthorized() {
		snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
		if err != nil {
			writeInternalError(w)
			return
		}
		cat = snapshot.Catalog
	} else {
		mask = nil
	}
	resp, err := s.client.ApplyCatalogCommand(r.Context(), req)
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		code := resp.ErrorCode
		if mask != nil {
			code = mask(cat, principal, code)
		}
		writeCommandRejected(w, code)
		return
	}
	WriteJSON(w, successStatus, resp)
}

func principalFromRequest(w http.ResponseWriter, r *http.Request) (protocol.CallerPrincipal, bool) {
	principal, ok := PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
		return protocol.CallerPrincipal{}, false
	}
	return principal, true
}

func decodeOrFail(w http.ResponseWriter, r *http.Request, dst any, required ...string) bool {
	if err := decodeValidatedBody(w, r, dst, required); err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return false
	}
	return true
}

func decodeValidatedBody(w http.ResponseWriter, r *http.Request, dst any, required []string) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("request body must be a JSON object")
	}
	for name, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return errors.New("field " + name + " must not be null")
		}
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return errors.New("missing required field " + name)
		}
	}
	return json.Unmarshal(body, dst)
}

func projectCatalogForCaller(
	cat domain.CatalogState,
	allowed, denied []string,
) domain.CatalogState {
	projected := domain.CatalogState{
		Spaces:           make(map[string]domain.SpaceNode),
		AgentCeilings:    make(map[string]domain.AgentCeiling),
		Symlinks:         make(map[string]domain.SymlinkDef),
		EntityFootprints: make(map[string][]domain.FootprintEntry),
	}
	for path, node := range cat.Spaces {
		if domain.MatchSearchScope(path, allowed, denied) {
			projected.Spaces[path] = node.Clone()
		}
	}
	for agentID, ceiling := range cat.AgentCeilings {
		if visible, ok := projectCeilingForCaller(ceiling, allowed, denied); ok {
			projected.AgentCeilings[agentID] = visible
		}
	}
	for linkID, link := range cat.Symlinks {
		if domain.MatchSearchScope(link.HostSpacePath, allowed, denied) &&
			domain.MatchSearchScope(link.ViaSpacePath, allowed, denied) {
			projected.Symlinks[linkID] = link
		}
	}
	for entityID, entries := range cat.EntityFootprints {
		visible := make([]domain.FootprintEntry, 0, len(entries))
		for _, entry := range entries {
			if domain.MatchSearchScope(entry.SpacePath, allowed, denied) {
				visible = append(visible, entry)
			}
		}
		if len(visible) > 0 {
			projected.EntityFootprints[entityID] = visible
		}
	}
	return projected
}

func projectCeilingForCaller(
	ceiling domain.AgentCeiling,
	allowed, denied []string,
) (domain.AgentCeiling, bool) {
	if len(ceiling.AllowedPrefixes) == 0 {
		return ceiling.Clone(), true
	}
	visible := make([]string, 0, len(ceiling.AllowedPrefixes))
	for _, prefix := range ceiling.AllowedPrefixes {
		if domain.MatchSearchScope(prefix, allowed, denied) {
			visible = append(visible, prefix)
		}
	}
	if len(visible) == 0 {
		return domain.AgentCeiling{}, false
	}
	cloned := ceiling.Clone()
	cloned.AllowedPrefixes = visible
	return cloned, true
}

func maskCreateSpaceError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req createSpaceRequest,
	code string,
) string {
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return code
	}
	if req.ExplicitMode != nil && !req.ExplicitMode.Valid() {
		return code
	}
	parent := directParentPath(norm)
	if !spaceObservable(cat, principal, parent) {
		_, anchorGoverned := nearestObservableSpaceGoverned(cat, principal, parent)
		if anchorGoverned {
			return maskSpaceNotFoundCodes(code)
		}
		return maskSpacePermissionCodes(code)
	}
	if !callerGovernsNearestExisting(cat, principal, parent) {
		return maskSpacePermissionCodes(code)
	}
	return code
}

func maskSpacePermissionCodes(code string) string {
	switch code {
	case "SPACE_ALREADY_EXISTS", "NOT_FOUND", "SPACE_NOT_FOUND",
		"PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "INVALID_INPUT",
		"INVALID_SPACE_PATH":
		return "PERMISSION_DENIED"
	default:
		return code
	}
}

func maskSpaceNotFoundCodes(code string) string {
	switch code {
	case "SPACE_ALREADY_EXISTS", "NOT_FOUND", "SPACE_NOT_FOUND",
		"PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "INVALID_INPUT",
		"INVALID_SPACE_PATH":
		return "NOT_FOUND"
	default:
		return code
	}
}

func maskAgentModeError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req setAgentModeRequest,
	code string,
) string {
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return code
	}
	if req.ExplicitMode == nil {
		if norm == "/" {
			if !spaceObservable(cat, principal, "/") {
				return maskUnobservableTreeSpaceError(code)
			}
			return code
		}
	} else if !req.ExplicitMode.Valid() {
		return code
	}
	return maskHiddenExistingSpaceError(cat, principal, norm, code)
}

func maskVaultFenceError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath, code string,
) string {
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return code
	}
	return maskHiddenExistingSpaceError(cat, principal, norm, code)
}

func maskGrantPermissionError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath, code string,
) string {
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return code
	}
	return maskHiddenExistingSpaceError(cat, principal, norm, code)
}

func maskHiddenExistingSpaceError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	norm, code string,
) string {
	if !spaceObservable(cat, principal, "/") {
		return maskUnobservableTreeSpaceError(code)
	}
	if _, ok := cat.Spaces[norm]; !ok {
		return code
	}
	if spaceObservable(cat, principal, norm) {
		return code
	}
	return "NOT_FOUND"
}

func maskUnobservableTreeSpaceError(code string) string {
	switch code {
	case "PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "NOT_FOUND", "SPACE_NOT_FOUND",
		"SPACE_ALREADY_EXISTS", "INVALID_INPUT", "INVALID_SPACE_PATH":
		return "PERMISSION_DENIED"
	default:
		return code
	}
}

func maskRegisterSymlinkError(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	def domain.SymlinkDef,
	code string,
) string {
	via, host, ok := normalizedSymlinkShape(def)
	if !ok {
		return code
	}
	viaObs := spaceObservable(cat, principal, via)
	hostObs := spaceObservable(cat, principal, host)
	if (viaObs && !spaceGoverned(cat, principal, via)) ||
		(hostObs && !spaceGoverned(cat, principal, host)) {
		return maskSymlinkPermissionCodes(code)
	}
	if !viaObs || !hostObs {
		_, viaGoverned := nearestObservableSpaceGoverned(cat, principal, via)
		_, hostGoverned := nearestObservableSpaceGoverned(cat, principal, host)
		if viaGoverned && hostGoverned {
			return maskSymlinkNotFoundCodes(code)
		}
		return maskSymlinkPermissionCodes(code)
	}
	return code
}

func maskSymlinkPermissionCodes(code string) string {
	switch code {
	case "PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "NOT_FOUND",
		"SPACE_NOT_FOUND", "INVALID_INPUT", "INVALID_SYMLINK",
		"SPACE_ALREADY_EXISTS":
		return "PERMISSION_DENIED"
	default:
		return code
	}
}

func maskSymlinkNotFoundCodes(code string) string {
	switch code {
	case "PERMISSION_DENIED", "GOVERNANCE_HUMAN_ONLY", "NOT_FOUND",
		"SPACE_NOT_FOUND", "INVALID_INPUT", "INVALID_SYMLINK",
		"SPACE_ALREADY_EXISTS":
		return "NOT_FOUND"
	default:
		return code
	}
}

func normalizedSymlinkShape(def domain.SymlinkDef) (string, string, bool) {
	if strings.TrimSpace(def.LinkID) == "" || strings.TrimSpace(def.EntityID) == "" {
		return "", "", false
	}
	if def.Mode != domain.SymlinkRO && def.Mode != domain.SymlinkRW {
		return "", "", false
	}
	via, err := domain.NormalizeSpacePath(def.ViaSpacePath)
	if err != nil {
		return "", "", false
	}
	host, err := domain.NormalizeSpacePath(def.HostSpacePath)
	if err != nil {
		return "", "", false
	}
	if via == host || domain.IsStrictAncestor(via, host) || domain.IsStrictAncestor(host, via) {
		return "", "", false
	}
	for _, predicate := range def.AllowedPredicates {
		if strings.TrimSpace(predicate) == "" {
			return "", "", false
		}
	}
	return via, host, true
}

func spaceObservable(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	path string,
) bool {
	if _, ok := cat.Spaces[path]; !ok {
		return false
	}
	perm, err := domain.EffectivePermissions(cat, principal, path)
	if err != nil {
		return false
	}
	return perm.Has(domain.PermRead) || perm.Has(domain.PermGovern)
}

func nearestObservableSpaceGoverned(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	path string,
) (bool, bool) {
	for {
		if _, exists := cat.Spaces[path]; exists && spaceObservable(cat, principal, path) {
			return true, spaceGoverned(cat, principal, path)
		}
		if path == "/" || path == "" {
			return false, false
		}
		path = directParentPath(path)
	}
}

func callerGovernsNearestExisting(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	path string,
) bool {
	for {
		if _, ok := cat.Spaces[path]; ok {
			return spaceGoverned(cat, principal, path)
		}
		if path == "/" || path == "" {
			return false
		}
		path = directParentPath(path)
	}
}

func spaceGoverned(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	path string,
) bool {
	perm, err := domain.EffectivePermissions(cat, principal, path)
	return err == nil && perm.Has(domain.PermGovern)
}

func callerCanUnlink(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	link domain.SymlinkDef,
) bool {
	return spaceGoverned(cat, principal, link.HostSpacePath) ||
		spaceGoverned(cat, principal, link.ViaSpacePath)
}

func symlinkObservable(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	link domain.SymlinkDef,
) bool {
	return spaceObservable(cat, principal, link.HostSpacePath) &&
		spaceObservable(cat, principal, link.ViaSpacePath)
}

func directParentPath(path string) string {
	if path == "/" {
		return "/"
	}
	idx := strings.LastIndexByte(path, '/')
	if idx <= 0 {
		return "/"
	}
	return path[:idx]
}

// resolveUnlinkLinkID extracts the route link ID with exactly one percent-decode.
// chi routes on r.URL.RawPath when present (still percent-encoded) and otherwise
// on the decoded r.URL.Path; Mirror that choice so mounted routers decode once.
func resolveUnlinkLinkID(r *http.Request) string {
	raw := chi.URLParam(r, "linkID")
	if r.URL.RawPath == "" {
		return raw
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return raw
	}
	return decoded
}
