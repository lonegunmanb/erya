package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type delegationRouteRule struct {
	Method  string
	Pattern string
	Scope   collab.DelegationScope
}

var delegationRESTAllowlist = []delegationRouteRule{
	{http.MethodPost, "/api/v1/auth/delegations", ""},
	{http.MethodPost, "/api/v1/auth/delegations/{delegationID}/revoke", ""},
	{http.MethodPost, "/api/v1/blobs", collab.DelegationScopeDraftWrite},
	{http.MethodGet, "/api/v1/blobs/{blobID}", collab.DelegationScopeDraftRead},
	{http.MethodGet, "/api/v1/blobs/{blobID}/meta", collab.DelegationScopeDraftRead},
	{http.MethodGet, "/api/v1/catalog", collab.DelegationScopeDraftRead},
	{http.MethodPost, "/api/v1/spaces/query", collab.DelegationScopeDraftRead},
	{http.MethodPost, "/api/v1/spaces/observations", collab.DelegationScopeObservationWrite},
	{http.MethodGet, "/api/v1/events/poll", collab.DelegationScopeEventsPoll},
	{http.MethodGet, "/api/v1/observations/{obsID}", collab.DelegationScopeObservationWrite},
	{http.MethodGet, "/api/v1/observations/{obsID}", collab.DelegationScopeDraftRead},
	{http.MethodGet, "/api/v1/search", collab.DelegationScopeDraftRead},
	{http.MethodGet, "/api/v1/wiki/{entityID}", collab.DelegationScopeDraftRead},
	{http.MethodPost, "/api/v1/overlays", collab.DelegationScopeDraftWrite},
	{http.MethodGet, "/api/v1/overlays/{overlayID}", collab.DelegationScopeDraftRead},
	{http.MethodGet, "/api/v1/overlays/{overlayID}/items", collab.DelegationScopeDraftRead},
	{http.MethodPut, "/api/v1/overlays/{overlayID}/working", collab.DelegationScopeDraftWrite},
	{http.MethodDelete, "/api/v1/overlays/{overlayID}/working", collab.DelegationScopeDraftWrite},
	{http.MethodPost, "/api/v1/overlays/{overlayID}/checkpoint", collab.DelegationScopeDraftWrite},
	{http.MethodPatch, "/api/v1/overlays/{overlayID}/description", collab.DelegationScopeDraftWrite},
	{http.MethodGet, "/api/v1/overlays/{overlayID}/comments", collab.DelegationScopeDraftRead},
	{http.MethodPost, "/api/v1/overlays/{overlayID}/comments", collab.DelegationScopeDraftWrite},
	{http.MethodPost, "/api/v1/overlays/{overlayID}/eval", collab.DelegationScopeDraftRead},
	{http.MethodPost, "/api/v1/overlays/{overlayID}/submit-review", collab.DelegationScopeDraftWrite},
}

var delegationDraftAllowlist = []delegationRouteRule{
	{http.MethodPost, "/api/v1/auth/delegations", ""},
	{http.MethodPost, "/api/v1/auth/delegations/{delegationID}/revoke", ""},
	{http.MethodGet, "/api/v1/drafts", ""},
	{http.MethodGet, "/api/v1/drafts/{draftID}", ""},
	{http.MethodPut, "/api/v1/drafts", ""},
	{http.MethodPut, "/api/v1/drafts/{draftID}", ""},
	{http.MethodDelete, "/api/v1/drafts", ""},
	{http.MethodDelete, "/api/v1/drafts/{draftID}", ""},
	{http.MethodPost, "/api/v1/drafts/{draftID}/deltas", ""},
	{http.MethodGet, "/api/v1/drafts/{draftID}/deltas", ""},
	{http.MethodGet, "/api/v1/drafts/{draftID}/receipts/{opID}", ""},
	{http.MethodPost, "/api/v1/drafts/{draftID}/patch", ""},
}

var errDelegationSpaceScope = errors.New("server: delegation scope does not cover target space")

type restDelegationAwareAuthenticator struct {
	base  PrincipalAuthenticator
	store collab.DelegationStore
	nowFn func() time.Time
}

func newRestDelegationAwareAuthenticator(
	base PrincipalAuthenticator,
	store collab.DelegationStore,
	nowFn func() time.Time,
) PrincipalAuthenticator {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &restDelegationAwareAuthenticator{base: base, store: store, nowFn: nowFn}
}

func (a *restDelegationAwareAuthenticator) Authenticate(r *http.Request) (protocol.CallerPrincipal, error) {
	if isMCPInternalDelegationDispatch(r) {
		token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken))
		authCtx, status, _, _ := verifyDelegationOnlyToken(r.Context(), a.store, token, a.nowFn().UTC())
		if status != 0 {
			return protocol.CallerPrincipal{}, &authRejectionError{
				Status:  http.StatusUnauthorized,
				Code:    "UNAUTHORIZED",
				Message: "authentication failed",
			}
		}
		return authCtx.ActualPrincipal, nil
	}
	if isPureDelegationRequest(r) {
		token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken))
		authCtx, status, _, _ := verifyDelegationOnlyToken(r.Context(), a.store, token, a.nowFn().UTC())
		if status != 0 {
			return protocol.CallerPrincipal{}, &authRejectionError{
				Status:  http.StatusUnauthorized,
				Code:    "UNAUTHORIZED",
				Message: "authentication failed",
			}
		}
		if err := authorizeDelegationRESTRoute(r.Method, delegationRoutePath(r), authCtx.Delegation); err != nil {
			return protocol.CallerPrincipal{}, &authRejectionError{
				Status:  http.StatusForbidden,
				Code:    ErrCodeForbidden,
				Message: "delegation credential is not permitted for this route",
			}
		}
		return authCtx.ActualPrincipal, nil
	}
	if a.base != nil {
		return a.base.Authenticate(r)
	}
	return headerAuthenticator{}.Authenticate(r)
}

func isMCPInternalDelegationDispatch(r *http.Request) bool {
	ok, _ := r.Context().Value(mcpInternalDelegationDispatchKey{}).(bool)
	return ok
}

func isPureDelegationRequest(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get(HeaderDelegationToken)) == "" {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return false
	}
	for _, name := range []string{HeaderPrincipalKind, HeaderIdentityID, HeaderOnBehalfOf, HeaderBatchID} {
		if strings.TrimSpace(r.Header.Get(name)) != "" {
			return false
		}
	}
	return true
}

func restDelegationRouteGuard(
	store collab.DelegationStore,
	nowFn func() time.Time,
) func(http.Handler) http.Handler {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			routePath := delegationRoutePath(r)
			if !isPureDelegationRequest(r) || isMCPInternalDelegationDispatch(r) || !isAPIv1Path(routePath) {
				next.ServeHTTP(w, r)
				return
			}
			token := strings.TrimSpace(r.Header.Get(HeaderDelegationToken))
			authCtx, status, _, _ := verifyDelegationOnlyToken(r.Context(), store, token, nowFn().UTC())
			if status != 0 {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication failed")
				return
			}
			if err := authorizeDelegationRESTRoute(r.Method, routePath, authCtx.Delegation); err != nil {
				WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credential is not permitted for this route")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func delegationRoutePath(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

func isAPIv1Path(path string) bool {
	return path == "/api/v1" || strings.HasPrefix(path, "/api/v1/")
}

func authorizeDelegationRESTRoute(method, path string, cred *collab.DelegationCredential) error {
	if cred == nil {
		return errDelegationSpaceScope
	}
	if isDelegationHardDeniedPath(path) {
		return errDelegationSpaceScope
	}
	if cred.DraftID != "" {
		if delegationRouteMatches(delegationDraftAllowlist, method, path) {
			return nil
		}
		return errDelegationSpaceScope
	}
	for _, rule := range delegationRESTAllowlist {
		if rule.Method != method || !matchRoutePattern(rule.Pattern, path) {
			continue
		}
		if rule.Scope == "" || cred.HasScope(rule.Scope) {
			return nil
		}
	}
	return errDelegationSpaceScope
}

func isDelegationHardDeniedPath(path string) bool {
	return path == "/api/v1/overlays/ingest" || strings.HasPrefix(path, "/api/v1/overlays/ingest/")
}

func delegationRouteMatches(rules []delegationRouteRule, method, path string) bool {
	for _, rule := range rules {
		if rule.Method == method && matchRoutePattern(rule.Pattern, path) {
			return true
		}
	}
	return false
}

func matchRoutePattern(pattern, path string) bool {
	patternSegments := splitRouteSegments(pattern)
	pathSegments := splitRouteSegments(path)
	if len(patternSegments) != len(pathSegments) {
		return false
	}
	for i := range patternSegments {
		segment := patternSegments[i]
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			if pathSegments[i] == "" {
				return false
			}
			continue
		}
		if segment != pathSegments[i] {
			return false
		}
	}
	return true
}

func splitRouteSegments(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func delegationScopeRequiresWrite(scope string) bool {
	switch collab.DelegationScope(scope) {
	case collab.DelegationScopeDraftWrite, collab.DelegationScopeWikiPublish, collab.DelegationScopeObservationWrite:
		return true
	default:
		return false
	}
}

func isWriteHTTPMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func enforceDelegationSpaceScope(r *http.Request, targetSpacePath, requiredScope string) error {
	if r == nil {
		return nil
	}
	authCtx, ok := AuthContextFromContext(r.Context())
	if !ok || authCtx.Delegation == nil {
		return nil
	}
	cred := authCtx.Delegation
	pureDelegation := isPureDelegationRequest(r)
	if pureDelegation && cred.DraftID != "" {
		return errDelegationSpaceScope
	}
	writeOperation := delegationScopeRequiresWrite(requiredScope)
	if strings.TrimSpace(requiredScope) == "" {
		writeOperation = isWriteHTTPMethod(r.Method)
	}
	prefixes := cred.EffectiveReadSpacePrefixes()
	if writeOperation {
		prefixes = cred.EffectiveWriteSpacePrefixes()
	}
	switch {
	case len(prefixes) == 0:
		if !isLegacyDraftPinOnly(cred) {
			return errDelegationSpaceScope
		}
	case writeOperation:
		if !cred.CoversWriteSpace(targetSpacePath) {
			return errDelegationSpaceScope
		}
	default:
		if !cred.CoversReadSpace(targetSpacePath) {
			return errDelegationSpaceScope
		}
	}
	if requiredScope != "" && !cred.HasScope(collab.DelegationScope(requiredScope)) {
		return errDelegationSpaceScope
	}
	return nil
}

func isLegacyDraftPinOnly(cred *collab.DelegationCredential) bool {
	return cred != nil && cred.LegacyPrefixInput && cred.DraftID != "" &&
		len(cred.ReadSpacePrefixes) == 0 && len(cred.WriteSpacePrefixes) == 0 &&
		strings.TrimSpace(cred.SpacePrefix) == ""
}

func enforceDelegationCatalogAccess(r *http.Request, cred *collab.DelegationCredential) error {
	if cred == nil {
		return errDelegationSpaceScope
	}
	pureDelegation := isPureDelegationRequest(r)
	if pureDelegation && cred.DraftID != "" {
		return errDelegationSpaceScope
	}
	if len(cred.EffectiveReadSpacePrefixes()) == 0 {
		if pureDelegation || !isLegacyDraftPinOnly(cred) {
			return errDelegationSpaceScope
		}
	}
	if !cred.HasScope(collab.DelegationScopeDraftRead) {
		return errDelegationSpaceScope
	}
	return nil
}

func writeDelegationForbidden(w http.ResponseWriter) {
	WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credential is not permitted for this request")
}

func wrapDelegationScopedCatalog(next http.HandlerFunc) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if !ok || authCtx.Delegation == nil {
			next.ServeHTTP(w, r)
			return
		}
		cred := authCtx.Delegation
		if isLegacyDraftPinOnly(cred) && !isPureDelegationRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		if err := enforceDelegationCatalogAccess(r, cred); err != nil {
			writeDelegationForbidden(w)
			return
		}
		recorder := newBufferedResponseWriter()
		next.ServeHTTP(recorder, r)
		status := recorder.statusCode()
		body := recorder.body.Bytes()
		if status == http.StatusOK && len(body) > 0 {
			var resp getCatalogResponse
			if err := json.Unmarshal(body, &resp); err == nil {
				filterDelegationCatalogResponse(&resp, cred)
				if encoded, marshalErr := json.Marshal(resp); marshalErr == nil {
					body = encoded
				}
			}
		}
		copyHTTPHeaders(w.Header(), recorder.header)
		w.Header().Del("Content-Length")
		w.WriteHeader(status)
		if len(body) > 0 {
			_, _ = w.Write(body)
		}
	})
}

type bufferedResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: make(http.Header)}
}

func (w *bufferedResponseWriter) Header() http.Header {
	return w.header
}

func (w *bufferedResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *bufferedResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func (w *bufferedResponseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func copyHTTPHeaders(dst, src http.Header) {
	for key, values := range src {
		dst[key] = append([]string(nil), values...)
	}
}

func filterDelegationCatalogResponse(resp *getCatalogResponse, cred *collab.DelegationCredential) {
	if resp == nil || cred == nil {
		return
	}
	readPrefixes := cred.EffectiveReadSpacePrefixes()
	originalAllowed := append([]string(nil), resp.AllowedPrefixes...)
	originalDenied := append([]string(nil), resp.DeniedVaultFences...)
	originalEntities := resp.Catalog.EntityRegistry
	filtered := resp.Catalog.Clone()
	filtered.ArchivedSpaces = nil
	filterCatalogSpaces(&filtered, readPrefixes...)
	filterCatalogAgentCeilings(&filtered, cred, originalAllowed, originalDenied)
	filterCatalogEntityRegistry(&filtered, readPrefixes...)
	filterCatalogEntityFootprints(&filtered, readPrefixes...)
	filterCatalogPeerLinks(&filtered, readPrefixes...)
	filterCatalogFactIndex(&filtered, originalEntities, readPrefixes...)
	resp.Catalog = filtered.WithDerivedIndexes()
	resp.AllowedPrefixes = filterDelegationAllowedPrefixes(originalAllowed, originalDenied, readPrefixes...)
	resp.DeniedVaultFences = filterDelegationPrefixes(originalDenied, readPrefixes...)
}

func normalizeDelegationFilterPrefixes(prefixes []string) []string {
	out := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		if strings.TrimSpace(prefix) == "" {
			continue
		}
		norm, err := domain.NormalizeSpacePath(prefix)
		if err != nil {
			continue
		}
		out = append(out, norm)
	}
	return out
}

func spacePathCoveredByAnyDelegationPrefix(prefixes []string, spacePath string) bool {
	for _, prefix := range prefixes {
		if spacePathWithinPrefix(prefix, spacePath) {
			return true
		}
	}
	return false
}

func filterCatalogSpaces(cat *domain.CatalogState, prefixes ...string) {
	normalized := normalizeDelegationFilterPrefixes(prefixes)
	visible := make(map[string]domain.SpaceNode)
	for path, node := range cat.Spaces {
		if spacePathCoveredByAnyDelegationPrefix(normalized, path) {
			cloned := node.Clone()
			imports := make([]domain.PackageImport, 0, len(cloned.Imports))
			for _, imported := range cloned.Imports {
				if spacePathCoveredByAnyDelegationPrefix(normalized, imported.SpacePath) {
					imports = append(imports, imported)
				}
			}
			cloned.Imports = imports
			visible[path] = cloned
		}
	}
	cat.Spaces = visible
}

func filterCatalogAgentCeilings(
	cat *domain.CatalogState,
	cred *collab.DelegationCredential,
	originalAllowed, originalDenied []string,
) {
	readPrefixes := cred.EffectiveReadSpacePrefixes()
	visible := make(map[string]domain.AgentCeiling)
	for id, ceiling := range cat.AgentCeilings {
		if id != cred.AgentID && ceiling.AgentID != cred.AgentID {
			continue
		}
		cloned := ceiling.Clone()
		allowedBasis := cloned.AllowedPrefixes
		if len(allowedBasis) == 0 {
			if len(readPrefixes) == 0 {
				continue
			}
			allowedBasis = originalAllowed
		}
		cloned.AllowedPrefixes = filterDelegationAllowedPrefixes(allowedBasis, originalDenied, readPrefixes...)
		if len(cloned.AllowedPrefixes) == 0 {
			continue
		}
		visible[id] = cloned
	}
	cat.AgentCeilings = visible
}

func filterCatalogEntityRegistry(cat *domain.CatalogState, prefixes ...string) {
	normalized := normalizeDelegationFilterPrefixes(prefixes)
	visible := make(map[string]domain.EntityMeta)
	for id, meta := range cat.EntityRegistry {
		if spacePathCoveredByAnyDelegationPrefix(normalized, meta.OwnerSpacePath) {
			visible[id] = meta
		}
	}
	cat.EntityRegistry = visible
}

func filterCatalogEntityFootprints(cat *domain.CatalogState, prefixes ...string) {
	normalized := normalizeDelegationFilterPrefixes(prefixes)
	visible := make(map[string][]domain.FootprintEntry)
	for id, entries := range cat.EntityFootprints {
		if _, registered := cat.EntityRegistry[id]; !registered {
			continue
		}
		filteredEntries := make([]domain.FootprintEntry, 0, len(entries))
		for _, entry := range entries {
			if spacePathCoveredByAnyDelegationPrefix(normalized, entry.SpacePath) {
				filteredEntries = append(filteredEntries, entry)
			}
		}
		if len(filteredEntries) > 0 {
			visible[id] = filteredEntries
		}
	}
	cat.EntityFootprints = visible
}

func filterCatalogPeerLinks(cat *domain.CatalogState, prefixes ...string) {
	normalized := normalizeDelegationFilterPrefixes(prefixes)
	visible := make(map[string]domain.PeerLink)
	for linkID, link := range cat.PeerLinks {
		if !spacePathCoveredByAnyDelegationPrefix(normalized, link.SourceSpacePath) ||
			!spacePathCoveredByAnyDelegationPrefix(normalized, link.TargetSpacePath) {
			continue
		}
		if link.EvidenceOriginSpace != "" && !spacePathCoveredByAnyDelegationPrefix(normalized, link.EvidenceOriginSpace) {
			continue
		}
		if link.RevokedBySpace != "" && !spacePathCoveredByAnyDelegationPrefix(normalized, link.RevokedBySpace) {
			continue
		}
		visible[linkID] = link
	}
	cat.PeerLinks = visible
}

func filterCatalogFactIndex(
	cat *domain.CatalogState,
	originalEntities map[string]domain.EntityMeta,
	prefixes ...string,
) {
	normalized := normalizeDelegationFilterPrefixes(prefixes)
	visible := make(map[string][]domain.FactLocator)
	for entityID, locators := range cat.EntityFactIndex {
		if meta, known := originalEntities[entityID]; known && !spacePathCoveredByAnyDelegationPrefix(normalized, meta.OwnerSpacePath) {
			continue
		}
		filteredLocators := make([]domain.FactLocator, 0, len(locators))
		for _, locator := range locators {
			if !spacePathCoveredByAnyDelegationPrefix(normalized, locator.OriginSpacePath) {
				continue
			}
			filteredLocator := locator
			if len(locator.EntityArgIDs) > 0 {
				filteredLocator.EntityArgIDs = make([]string, 0, len(locator.EntityArgIDs))
				for _, argID := range locator.EntityArgIDs {
					if meta, known := originalEntities[argID]; known && !spacePathCoveredByAnyDelegationPrefix(normalized, meta.OwnerSpacePath) {
						continue
					}
					filteredLocator.EntityArgIDs = append(filteredLocator.EntityArgIDs, argID)
				}
			}
			filteredLocators = append(filteredLocators, filteredLocator)
		}
		if len(filteredLocators) > 0 {
			visible[entityID] = filteredLocators
		}
	}
	cat.EntityFactIndex = visible
}

func filterDelegationAllowedPrefixes(
	originalAllowed, originalDenied []string,
	delegationPrefixes ...string,
) []string {
	normalizedDelegations := normalizeDelegationFilterPrefixes(delegationPrefixes)
	filtered := make([]string, 0, len(originalAllowed))
	seen := make(map[string]struct{}, len(originalAllowed))
	for _, prefix := range originalAllowed {
		normPrefix, err := domain.NormalizeSpacePath(prefix)
		if err != nil {
			continue
		}
		for _, normDelegation := range normalizedDelegations {
			narrowed := ""
			switch {
			case spacePathWithinPrefix(normPrefix, normDelegation):
				narrowed = normDelegation
			case spacePathWithinPrefix(normDelegation, normPrefix):
				narrowed = normPrefix
			default:
				continue
			}
			if !domain.MatchSearchScope(narrowed, originalAllowed, originalDenied) {
				continue
			}
			if _, exists := seen[narrowed]; exists {
				continue
			}
			seen[narrowed] = struct{}{}
			filtered = append(filtered, narrowed)
		}
	}
	return filtered
}

func filterDelegationPrefixes(prefixes []string, delegationPrefixes ...string) []string {
	normalizedDelegations := normalizeDelegationFilterPrefixes(delegationPrefixes)
	filtered := make([]string, 0, len(prefixes))
	seen := make(map[string]struct{}, len(prefixes))
	for _, prefix := range prefixes {
		normPrefix, err := domain.NormalizeSpacePath(prefix)
		if err != nil {
			continue
		}
		for _, normDelegation := range normalizedDelegations {
			narrowed := ""
			switch {
			case spacePathWithinPrefix(normPrefix, normDelegation):
				narrowed = normDelegation
			case spacePathWithinPrefix(normDelegation, normPrefix):
				narrowed = normPrefix
			default:
				continue
			}
			if _, exists := seen[narrowed]; exists {
				continue
			}
			seen[narrowed] = struct{}{}
			filtered = append(filtered, narrowed)
		}
	}
	return filtered
}

func wrapDelegationScopedSpaceQuery(next http.HandlerFunc) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if !ok || authCtx.Delegation == nil || r.Body == nil {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
		if err != nil {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
			return
		}
		if len(raw) > maxRequestBodyBytes {
			WriteError(w, http.StatusRequestEntityTooLarge, ErrCodePayloadTooLarge, "request body too large")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		var req struct {
			SpacePath string `json:"space_path"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || strings.TrimSpace(req.SpacePath) == "" {
			next.ServeHTTP(w, r)
			return
		}
		if err := enforceDelegationSpaceScope(r, req.SpacePath, string(collab.DelegationScopeDraftRead)); err != nil {
			writeDelegationForbidden(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func wrapDelegationScopedSearch(next http.HandlerFunc) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if !ok || authCtx.Delegation == nil {
			next.ServeHTTP(w, r)
			return
		}
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		space := strings.TrimSpace(values.Get("space"))
		if space == "" {
			writeDelegationForbidden(w)
			return
		}
		if err := enforceDelegationSpaceScope(r, space, string(collab.DelegationScopeDraftRead)); err != nil {
			writeDelegationForbidden(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func wrapDelegationScopedWiki(client *ActorClient, next http.HandlerFunc) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCtx, ok := AuthContextFromContext(r.Context())
		if !ok || authCtx.Delegation == nil {
			next.ServeHTTP(w, r)
			return
		}
		cred := authCtx.Delegation
		if len(cred.EffectiveReadSpacePrefixes()) == 0 && !isPureDelegationRequest(r) {
			if !cred.HasScope(collab.DelegationScopeDraftRead) {
				writeDelegationForbidden(w)
				return
			}
		} else if err := enforceDelegationCatalogAccess(r, cred); err != nil {
			writeDelegationForbidden(w)
			return
		}
		if client == nil {
			if isPureDelegationRequest(r) {
				writeDelegationForbidden(w)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		entityID, err := extractExportEntityIDParam(r)
		if err != nil {
			WriteURIResolveError(w, err)
			return
		}
		principal := authCtx.EffectiveActorPrincipal()
		snap, err := client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
		if err != nil {
			writeInternalError(w)
			return
		}
		meta, exists := snap.Catalog.EntityRegistry[entityID]
		if !exists || strings.TrimSpace(meta.OwnerSpacePath) == "" {
			next.ServeHTTP(w, r)
			return
		}
		if err := enforceDelegationSpaceScope(r, meta.OwnerSpacePath, string(collab.DelegationScopeDraftRead)); err != nil {
			writeDelegationForbidden(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}
