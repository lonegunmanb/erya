package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// JSONLDContentType is the standard MIME media type for JSON-LD 1.1 documents.
	JSONLDContentType = "application/ld+json"

	rdfNamespace        = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	rdfsNamespace       = "http://www.w3.org/2000/01/rdf-schema#"
	eryaNamespace       = "https://erya.dev/ns#"
	predicateInstanceOf = "instance_of"
)

// JSONLDNodeRef represents a JSON-LD 1.1 node reference object ({"@id": "..."}).
type JSONLDNodeRef struct {
	ID       string `json:"@id"`
	Label    string `json:"rdfs:label,omitempty"`
	Redacted bool   `json:"erya:redacted,omitempty"`
}

// JSONLDRelation represents one exported outgoing relation in JSON-LD 1.1.
type JSONLDRelation struct {
	Predicate string        `json:"erya:predicate"`
	Target    JSONLDNodeRef `json:"erya:target"`
	LinkID    string        `json:"erya:linkId,omitempty"`
}

// JSONLDDocument is the canonical RDF 1.1 / JSON-LD 1.1 export of an Erya entity.
// Node identifiers (@id) always use the slug-free canonical_uri, erya:inSpace
// and rdf:type are emitted as JSON-LD node reference objects, rdfs:label holds
// the human-readable title, and erya:objectKind holds the technical ObjectKind.
type JSONLDDocument struct {
	Context    map[string]string `json:"@context"`
	ID         string            `json:"@id"`
	Type       []JSONLDNodeRef   `json:"rdf:type"`
	Label      string            `json:"rdfs:label"`
	ObjectKind domain.ObjectKind `json:"erya:objectKind"`
	InSpace    JSONLDNodeRef     `json:"erya:inSpace"`
	Relations  []JSONLDRelation  `json:"erya:relations,omitempty"`
}

// EntityExportRelationsProvider supplies outgoing entity relations and
// instance_of type links for JSON-LD export.
type EntityExportRelationsProvider interface {
	ListEntityRelations(
		ctx context.Context,
		cat domain.CatalogState,
		principal protocol.CallerPrincipal,
		entityID string,
	) ([]EntityRelationInput, error)
}

// JSONLDExporter exports authorized Erya entities as canonical JSON-LD 1.1
// documents with slug-free @id IRIs and opaque: anti-correlation-inference
// redaction on unauthorized linked targets.
type JSONLDExporter struct {
	resolver  *URIResolver
	relations EntityExportRelationsProvider
}

// NewJSONLDExporter constructs a JSONLDExporter backed by resolver and an
// optional relations provider.
func NewJSONLDExporter(resolver *URIResolver, relations EntityExportRelationsProvider) (*JSONLDExporter, error) {
	if resolver == nil {
		return nil, errors.New("server: uri resolver is required for jsonld exporter")
	}
	return &JSONLDExporter{resolver: resolver, relations: relations}, nil
}

// ExportEntity exports entityID (or a local erya:// object URI) as a JSON-LD 1.1
// document. Unauthorized or missing entities return the exact same
// indistinguishable NOT_FOUND error as URIResolver.Resolve.
func (e *JSONLDExporter) ExportEntity(
	ctx context.Context,
	authCtx AuthContext,
	entityIDOrURI string,
) (JSONLDDocument, error) {
	if e == nil || e.resolver == nil {
		return JSONLDDocument{}, &URIResolveError{
			Status:  http.StatusInternalServerError,
			Code:    "INTERNAL_ERROR",
			Message: "internal server error",
		}
	}
	rawURI, err := e.normalizeEntityTargetURI(entityIDOrURI)
	if err != nil {
		return JSONLDDocument{}, err
	}
	resolved, err := e.resolver.Resolve(ctx, authCtx, rawURI)
	if err != nil {
		return JSONLDDocument{}, err
	}
	if resolved.Kind != domain.ResourceKindObjects {
		return JSONLDDocument{}, &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidCollection,
			Message: "json-ld export requires an object resource",
		}
	}
	acting := authCtx.EffectiveActorPrincipal()
	cat, err := e.resolver.backend.GetCatalogSnapshot(ctx, acting)
	if err != nil {
		return JSONLDDocument{}, &URIResolveError{
			Status:  http.StatusInternalServerError,
			Code:    "INTERNAL_ERROR",
			Message: "internal server error",
			Err:     err,
		}
	}
	return e.buildDocument(ctx, acting, cat, resolved)
}

func (e *JSONLDExporter) normalizeEntityTargetURI(entityIDOrURI string) (string, error) {
	trimmed := strings.TrimSpace(entityIDOrURI)
	if trimmed == "" {
		return "", &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidPath,
			Message: "entity_id is required",
		}
	}
	if strings.Contains(trimmed, "://") {
		return trimmed, nil
	}
	ref := domain.CanonicalRef{
		WorkspaceID: e.resolver.workspaceID,
		Kind:        domain.ResourceKindObjects,
		EntityID:    trimmed,
	}
	uri, err := domain.FormatCanonicalURI(ref)
	if err != nil {
		var uriErr *domain.URIError
		if errors.As(err, &uriErr) {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    uriErr.Code,
				Message: uriErr.Reason,
				Err:     err,
			}
		}
		return "", &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_INPUT",
			Message: "invalid entity_id",
			Err:     err,
		}
	}
	return uri, nil
}

func (e *JSONLDExporter) buildDocument(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	cat domain.CatalogState,
	resolved ResolvedResource,
) (JSONLDDocument, error) {
	spaceURI, err := domain.FormatCanonicalURI(domain.CanonicalRef{
		WorkspaceID: resolved.WorkspaceID,
		Kind:        domain.ResourceKindSpaces,
		SpacePath:   resolved.OwnerSpacePath,
	})
	if err != nil {
		return JSONLDDocument{}, newIndistinguishableNotFoundError()
	}
	label := resolved.Title
	if label == "" {
		label = resolved.EntityID
	}
	types := []JSONLDNodeRef{
		{ID: eryaKindIRI(resolved.ObjectKind)},
	}
	rawRelations, err := e.collectRelations(ctx, cat, acting, resolved.EntityID)
	if err != nil {
		return JSONLDDocument{}, &URIResolveError{
			Status:  http.StatusInternalServerError,
			Code:    "INTERNAL_ERROR",
			Message: "internal server error",
			Err:     err,
		}
	}
	redacted := e.resolver.RedactRelatedEntityRefs(cat, acting, rawRelations)
	seenTypes := map[string]bool{types[0].ID: true}
	exportedRelations := make([]JSONLDRelation, 0, len(redacted))
	for _, rel := range redacted {
		if rel.Predicate == predicateInstanceOf && rel.Action == RelationVisible {
			if !seenTypes[rel.TargetCanonicalURI] {
				seenTypes[rel.TargetCanonicalURI] = true
				types = append(types, JSONLDNodeRef{ID: rel.TargetCanonicalURI})
			}
			continue
		}
		exportedRelations = append(exportedRelations, toJSONLDRelation(rel))
	}
	sort.Slice(exportedRelations, func(i, j int) bool {
		if exportedRelations[i].Predicate != exportedRelations[j].Predicate {
			return exportedRelations[i].Predicate < exportedRelations[j].Predicate
		}
		return exportedRelations[i].Target.ID < exportedRelations[j].Target.ID
	})
	return JSONLDDocument{
		Context: map[string]string{
			"rdf":  rdfNamespace,
			"rdfs": rdfsNamespace,
			"erya": eryaNamespace,
		},
		ID:         resolved.CanonicalURI,
		Type:       types,
		Label:      label,
		ObjectKind: resolved.ObjectKind,
		InSpace:    JSONLDNodeRef{ID: spaceURI},
		Relations:  exportedRelations,
	}, nil
}

func (e *JSONLDExporter) collectRelations(
	ctx context.Context,
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	entityID string,
) ([]EntityRelationInput, error) {
	if e.relations != nil {
		return e.relations.ListEntityRelations(ctx, cat, acting, entityID)
	}
	return collectPeerLinkRelations(cat, entityID), nil
}

func toJSONLDRelation(rel RedactedEntityRelation) JSONLDRelation {
	if rel.Action == RelationOpaque {
		return JSONLDRelation{
			Predicate: rel.Predicate,
			LinkID:    rel.LinkID,
			Target: JSONLDNodeRef{
				ID:       rel.OpaqueToken,
				Label:    RedactedLabel,
				Redacted: true,
			},
		}
	}
	return JSONLDRelation{
		Predicate: rel.Predicate,
		LinkID:    rel.LinkID,
		Target: JSONLDNodeRef{
			ID: rel.TargetCanonicalURI,
		},
	}
}

func eryaKindIRI(kind domain.ObjectKind) string {
	switch kind.Effective() {
	case domain.ObjectKindType:
		return eryaNamespace + "Type"
	case domain.ObjectKindEvent:
		return eryaNamespace + "Event"
	case domain.ObjectKindProcessDefinition:
		return eryaNamespace + "ProcessDefinition"
	case domain.ObjectKindProcessInstance:
		return eryaNamespace + "ProcessInstance"
	default:
		return eryaNamespace + "Entity"
	}
}

// collectPeerLinkRelations collects active outgoing peer links for entityID so
// directed edges are never inverted into reverse assertions on the target.
func collectPeerLinkRelations(cat domain.CatalogState, entityID string) []EntityRelationInput {
	linkIDs := make([]string, 0)
	for linkID, link := range cat.PeerLinks {
		if link.Status != domain.PeerLinkActive || link.SourceEntityID != entityID {
			continue
		}
		linkIDs = append(linkIDs, linkID)
	}
	sort.Strings(linkIDs)
	out := make([]EntityRelationInput, 0, len(linkIDs))
	for _, linkID := range linkIDs {
		link := cat.PeerLinks[linkID]
		out = append(out, EntityRelationInput{
			SourceEntityID: entityID,
			TargetEntityID: link.TargetEntityID,
			Predicate:      link.Predicate,
			LinkID:         link.LinkID,
		})
	}
	return out
}

// serverExportRelationsProvider loads both outgoing active peer links and
// active local instance_of ledger facts for production JSON-LD export.
type serverExportRelationsProvider struct {
	client *ActorClient
}

func newServerExportRelationsProvider(client *ActorClient) *serverExportRelationsProvider {
	return &serverExportRelationsProvider{client: client}
}

func (p *serverExportRelationsProvider) ListEntityRelations(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) ([]EntityRelationInput, error) {
	out := collectPeerLinkRelations(cat, entityID)
	if p == nil || p.client == nil {
		return out, nil
	}
	spaces := entityReadableLedgerSpaces(cat, principal, entityID)
	for _, spacePath := range spaces {
		state, err := p.client.rawState(ctx, spacePath)
		if err != nil || state == nil {
			continue
		}
		claimIDs := make([]string, 0, len(state.Ledger.Claims))
		for claimID := range state.Ledger.Claims {
			claimIDs = append(claimIDs, claimID)
		}
		sort.Strings(claimIDs)
		for _, claimID := range claimIDs {
			claim := state.Ledger.Claims[claimID]
			if claim.Predicate != predicateInstanceOf || claim.Polarity != domain.PolarityPositive {
				continue
			}
			if len(claim.ArgMentionIDs) != 2 || claim.ArgMentionIDs[0] != entityID {
				continue
			}
			if !domain.IsClaimActive(state.Ledger, claimID, 0) {
				continue
			}
			out = append(out, EntityRelationInput{
				SourceEntityID: entityID,
				TargetEntityID: claim.ArgMentionIDs[1],
				Predicate:      predicateInstanceOf,
			})
		}
	}
	return out, nil
}

func entityReadableLedgerSpaces(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) []string {
	seen := make(map[string]bool)
	addSpace := func(path string) {
		if path == "" || seen[path] {
			return
		}
		node, ok := cat.Spaces[path]
		if !ok || node.Archived {
			return
		}
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err != nil || !perm.Has(domain.PermRead) {
			return
		}
		seen[path] = true
	}
	if meta, ok := activeReadableEntityMeta(cat, principal, entityID); ok {
		addSpace(meta.OwnerSpacePath)
	}
	for _, fp := range cat.EntityFootprints[entityID] {
		addSpace(fp.SpacePath)
	}
	spaces := make([]string, 0, len(seen))
	for path := range seen {
		spaces = append(spaces, path)
	}
	sort.Strings(spaces)
	return spaces
}

// handleExportJSONLD serves GET /api/v1/entities/{entityID}/export.jsonld.
func (e *JSONLDExporter) handleExportJSONLD(w http.ResponseWriter, req *http.Request) {
	authCtx, ok := AuthContextFromContext(req.Context())
	if !ok {
		principal, pOK := principalFromRequest(w, req)
		if !pOK {
			return
		}
		authCtx = baselineAuthContext(principal, authCtx.Now)
	}
	entityID, err := extractExportEntityIDParam(req)
	if err != nil {
		WriteURIResolveError(w, err)
		return
	}
	doc, err := e.ExportEntity(req.Context(), authCtx, entityID)
	if err != nil {
		WriteURIResolveError(w, err)
		return
	}
	w.Header().Set("Content-Type", JSONLDContentType)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(doc)
}

// extractExportEntityIDParam extracts the matched entityID path segment from req.
// When chi routed using req.URL.RawPath (for example, an escaped legacy ID like
// org:mall%2Flease), the segment is strictly single-decoded. When chi routed
// using the already-decoded req.URL.Path, the segment is never decoded a second
// time and any residual percent-encoding (from double-encoded wire input like
// org:mall%252Flease) is rejected.
func extractExportEntityIDParam(req *http.Request) (string, error) {
	raw := chi.URLParam(req, "entityID")
	if req != nil && req.URL != nil && req.URL.RawPath != "" {
		return decodeExportEntityIDParam(raw)
	}
	if raw == "" {
		return "", &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidPath,
			Message: "entity_id is required",
		}
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x1F || raw[i] == 0x7F {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeControlChar,
				Message: "entity_id contains control character",
			}
		}
		if raw[i] == '\\' {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeEncodedSeparator,
				Message: "entity_id contains forbidden backslash",
			}
		}
		if raw[i] == '%' && i+2 < len(raw) && isExportHexByte(raw[i+1]) && isExportHexByte(raw[i+2]) {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeDoubleEncoding,
				Message: "double percent-encoding is forbidden",
			}
		}
	}
	return raw, nil
}

// decodeExportEntityIDParam strictly single-decodes a matched chi path segment
// so escaped legacy IDs such as org:mall%2Flease match canonical URI resolution
// while double-encoded inputs such as org:mall%252Flease are rejected.
func decodeExportEntityIDParam(raw string) (string, error) {
	if raw == "" {
		return "", &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidPath,
			Message: "entity_id is required",
		}
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x1F || raw[i] == 0x7F {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeControlChar,
				Message: "entity_id contains control character",
			}
		}
		if raw[i] == '\\' {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeEncodedSeparator,
				Message: "entity_id contains forbidden backslash",
			}
		}
		if raw[i] != '%' {
			out = append(out, raw[i])
			continue
		}
		if i+2 >= len(raw) || !isExportHexByte(raw[i+1]) || !isExportHexByte(raw[i+2]) {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeInvalidPercentEncoding,
				Message: "malformed percent-encoding in entity_id",
			}
		}
		b := (exportHexVal(raw[i+1]) << 4) | exportHexVal(raw[i+2])
		if b == '%' && i+4 < len(raw) && isExportHexByte(raw[i+3]) && isExportHexByte(raw[i+4]) {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeDoubleEncoding,
				Message: "double percent-encoding is forbidden",
			}
		}
		if b <= 0x1F || b == 0x7F {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeControlChar,
				Message: "percent-encoded control character is forbidden",
			}
		}
		if b == '\\' {
			return "", &URIResolveError{
				Status:  http.StatusBadRequest,
				Code:    domain.URIErrCodeEncodedSeparator,
				Message: "percent-encoded backslash is forbidden",
			}
		}
		out = append(out, b)
		i += 2
	}
	decoded := string(out)
	if !utf8.ValidString(decoded) {
		return "", &URIResolveError{
			Status:  http.StatusBadRequest,
			Code:    domain.URIErrCodeInvalidPercentEncoding,
			Message: "decoded entity_id is not valid UTF-8",
		}
	}
	return decoded, nil
}

func isExportHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func exportHexVal(b byte) byte {
	switch {
	case b >= '0' && b <= '9':
		return b - '0'
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10
	default:
		return b - 'A' + 10
	}
}
