package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type resolveURIInput struct {
	URI string `json:"uri" jsonschema:"Canonical or display erya:// URI to resolve"`
}

type exportJSONLDInput struct {
	EntityID string `json:"entity_id" jsonschema:"Target entity ID or local erya:// object URI"`
}

type unifiedURIResourceSet struct {
	api         *restPassthrough
	workspaceID domain.WorkspaceID
}

func registerUnifiedURIResources(s *mcp.Server, api *restPassthrough, wsID domain.WorkspaceID) *unifiedURIResourceSet {
	wsID = resolveWorkspaceID(wsID)
	urs := &unifiedURIResourceSet{
		api:         api,
		workspaceID: wsID,
	}

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "erya://{ws_id}/objects/{entity_id}",
		Name:        "erya-object",
		Description: "Canonical Erya object resource (erya://<ws_id>/objects/<entity_id>)",
		MIMEType:    "application/json",
	}, urs.readUnifiedURIResource)

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "erya://{ws_id}/spaces/{space_path}",
		Name:        "erya-space",
		Description: "Canonical Erya space resource (erya://<ws_id>/spaces/<encoded_space_path>)",
		MIMEType:    "application/json",
	}, urs.readUnifiedURIResource)

	s.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "erya://{ws_id}/manifests/{manifest_digest}",
		Name:        "erya-manifest",
		Description: "Immutable Erya semantic manifest resource (erya://<ws_id>/manifests/<sha256_digest>)",
		MIMEType:    "application/json",
	}, urs.readUnifiedURIResource)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_resolve",
		Description: "Resolve any canonical or display erya:// URI with workspace and permission enforcement",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in resolveURIInput) (*mcp.CallToolResult, any, error) {
		q := url.Values{"uri": {strings.TrimSpace(in.URI)}}
		return api.callTool(ctx, req.Extra, http.MethodGet, "/api/v1/resolve", q, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "erya_entity_export_jsonld",
		Description: "Export an entity as canonical JSON-LD 1.1 with opaque anti-correlation redaction",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in exportJSONLDInput) (*mcp.CallToolResult, any, error) {
		path := "/api/v1/entities/" + url.PathEscape(strings.TrimSpace(in.EntityID)) + "/export.jsonld"
		return api.callTool(ctx, req.Extra, http.MethodGet, path, nil, nil)
	})
	return urs
}

func (u *unifiedURIResourceSet) readUnifiedURIResource(
	ctx context.Context,
	req *mcp.ReadResourceRequest,
) (*mcp.ReadResourceResult, error) {
	if req == nil || req.Params == nil || strings.TrimSpace(req.Params.URI) == "" {
		return nil, errors.New("mcpserver: resource URI is required")
	}
	rawURI := strings.TrimSpace(req.Params.URI)
	ref, err := domain.ParseEryaURIForWorkspace(rawURI, u.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: invalid resource URI: %w", err)
	}
	canonicalURI, err := domain.FormatCanonicalURI(ref.Normalized())
	if err != nil {
		return nil, fmt.Errorf("mcpserver: format canonical URI: %w", err)
	}
	q := url.Values{"uri": {canonicalURI}}
	status, raw, err := u.api.invoke(ctx, req.Extra, http.MethodGet, "/api/v1/resolve", q, nil)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("mcpserver: read resource %s failed (%d): %s", canonicalURI, status, strings.TrimSpace(string(raw)))
	}
	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{{
			URI:      canonicalURI,
			MIMEType: "application/json",
			Text:     strings.TrimSpace(string(raw)),
		}},
	}, nil
}

func newUnifiedURISubscriptionAuthorizer(
	api *restPassthrough,
	wsID domain.WorkspaceID,
	next SubscriptionAuthorizer,
) SubscriptionAuthorizer {
	wsID = resolveWorkspaceID(wsID)
	return func(ctx context.Context, headers http.Header, uri string) error {
		if isUnifiedNonDraftURI(uri) {
			ref, err := domain.ParseEryaURIForWorkspace(uri, wsID)
			if err != nil {
				return fmt.Errorf("mcpserver: invalid subscription URI: %w", err)
			}
			canonicalURI, err := domain.FormatCanonicalURI(ref.Normalized())
			if err != nil {
				return fmt.Errorf("mcpserver: format canonical subscription URI: %w", err)
			}
			extra := &mcp.RequestExtra{Header: headers}
			q := url.Values{"uri": {canonicalURI}}
			status, raw, invErr := api.invoke(ctx, extra, http.MethodGet, "/api/v1/resolve", q, nil)
			if invErr != nil {
				return invErr
			}
			if status >= http.StatusBadRequest {
				return fmt.Errorf("mcpserver: resource subscription denied (%d): %s", status, strings.TrimSpace(string(raw)))
			}
		}
		if next != nil {
			return next(ctx, headers, uri)
		}
		return nil
	}
}

func isUnifiedNonDraftURI(uri string) bool {
	if !strings.HasPrefix(uri, domain.EryaURIScheme+"://") {
		return false
	}
	if strings.HasPrefix(uri, FormalEventsResourcePrefix) {
		return false
	}
	return !isDraftResourceURI(uri)
}

// uriNormalizationMiddleware normalizes erya:// URIs across MCP tools/call,
// resources/read, resources/subscribe, and resources/unsubscribe so all
// machine lookups and subscriptions key on slug-free canonical_uri and foreign
// workspace URIs fail closed immediately.
func uriNormalizationMiddleware(wsID domain.WorkspaceID, urs *unifiedURIResourceSet) mcp.Middleware {
	wsID = resolveWorkspaceID(wsID)
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if req == nil {
				return next(ctx, method, req)
			}
			if res, handled, err := interceptURIMethod(ctx, wsID, urs, method, req); handled || err != nil {
				return res, err
			}
			return next(ctx, method, req)
		}
	}
}

func interceptURIMethod(
	ctx context.Context,
	wsID domain.WorkspaceID,
	urs *unifiedURIResourceSet,
	method string,
	req mcp.Request,
) (mcp.Result, bool, error) {
	switch method {
	case "tools/call":
		res, handled := normalizeToolCallURIArgs(wsID, req)
		return res, handled, nil
	case "resources/read":
		if params, ok := req.GetParams().(*mcp.ReadResourceParams); ok && params != nil {
			return dispatchUnifiedResourceRead(ctx, wsID, urs, req, params)
		}
	case "resources/subscribe":
		if params, ok := req.GetParams().(*mcp.SubscribeParams); ok && params != nil {
			return nil, false, canonicalizeResourceURIParam(wsID, &params.URI)
		}
	case "resources/unsubscribe":
		if params, ok := req.GetParams().(*mcp.UnsubscribeParams); ok && params != nil {
			return nil, false, canonicalizeResourceURIParam(wsID, &params.URI)
		}
	}
	return nil, false, nil
}

func dispatchUnifiedResourceRead(
	ctx context.Context,
	wsID domain.WorkspaceID,
	urs *unifiedURIResourceSet,
	req mcp.Request,
	params *mcp.ReadResourceParams,
) (*mcp.ReadResourceResult, bool, error) {
	raw := strings.TrimSpace(params.URI)
	if !strings.HasPrefix(raw, domain.EryaURIScheme+"://") || strings.HasPrefix(raw, FormalEventsResourcePrefix) {
		return nil, false, nil
	}
	ref, err := domain.ParseEryaURIForWorkspace(raw, wsID)
	if err != nil {
		return nil, true, fmt.Errorf("mcpserver: invalid resource URI: %w", err)
	}
	canonical, err := domain.FormatCanonicalURI(ref.Normalized())
	if err != nil {
		return nil, true, fmt.Errorf("mcpserver: format canonical resource URI: %w", err)
	}
	params.URI = canonical
	if urs == nil {
		return nil, false, nil
	}
	switch ref.Kind {
	case domain.ResourceKindObjects, domain.ResourceKindSpaces, domain.ResourceKindManifests:
		readReq, _ := req.(*mcp.ReadResourceRequest)
		if readReq == nil {
			readReq = &mcp.ReadResourceRequest{Params: params}
		}
		res, rErr := urs.readUnifiedURIResource(ctx, readReq)
		return res, true, rErr
	default:
		return nil, false, nil
	}
}

func canonicalizeResourceURIParam(wsID domain.WorkspaceID, uriPtr *string) error {
	if uriPtr == nil {
		return nil
	}
	raw := strings.TrimSpace(*uriPtr)
	if !strings.HasPrefix(raw, domain.EryaURIScheme+"://") || strings.HasPrefix(raw, FormalEventsResourcePrefix) {
		return nil
	}
	ref, err := domain.ParseEryaURIForWorkspace(raw, wsID)
	if err != nil {
		return fmt.Errorf("mcpserver: invalid resource URI: %w", err)
	}
	canonical, err := domain.FormatCanonicalURI(ref.Normalized())
	if err != nil {
		return fmt.Errorf("mcpserver: format canonical resource URI: %w", err)
	}
	*uriPtr = canonical
	return nil
}

func normalizeToolCallURIArgs(wsID domain.WorkspaceID, req mcp.Request) (*mcp.CallToolResult, bool) {
	params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok || params == nil || len(params.Arguments) == 0 || params.Name == "erya_resolve" {
		return nil, false
	}
	var args map[string]any
	if err := json.Unmarshal(params.Arguments, &args); err != nil || args == nil {
		return nil, false
	}
	var changed bool
	var err error
	if params.Name == "wiki_get" {
		changed, err = normalizeWikiGetURIArgs(wsID, args)
		if err != nil {
			return uriToolErrorResult(err), true
		}
	}
	mapChanged, err := normalizeToolArgMap(wsID, args)
	if err != nil {
		return uriToolErrorResult(err), true
	}
	if changed || mapChanged {
		encoded, mErr := json.Marshal(args)
		if mErr == nil {
			params.Arguments = encoded
		}
	}
	return nil, false
}

func normalizeWikiGetURIArgs(wsID domain.WorkspaceID, args map[string]any) (bool, error) {
	raw, ok := args["entity_id"].(string)
	if !ok || !strings.Contains(raw, "://") {
		return false, nil
	}
	ref, err := domain.ParseEryaURIForWorkspace(strings.TrimSpace(raw), wsID)
	if err != nil {
		return false, err
	}
	if ref.Kind != domain.ResourceKindObjects {
		return false, &domain.URIError{
			Code:   domain.URIErrCodeInvalidCollection,
			Reason: fmt.Sprintf("expected %s URI, got %s", domain.ResourceKindObjects, ref.Kind),
		}
	}
	args["entity_id"] = ref.EntityID
	if ref.Version == "" {
		return true, nil
	}
	uriVer, err := strconv.ParseUint(ref.Version, 10, 64)
	if err != nil || uriVer == 0 {
		return false, &domain.URIError{
			Code:   domain.URIErrCodeInvalidQuery,
			Reason: "invalid URI version selector",
		}
	}
	if err := checkConflictingRevisionArg(args, "version", uriVer); err != nil {
		return false, err
	}
	if err := checkConflictingRevisionArg(args, "rev", uriVer); err != nil {
		return false, err
	}
	if _, hasVer := args["version"]; !hasVer {
		if _, hasRev := args["rev"]; !hasRev {
			args["version"] = uriVer
		}
	}
	return true, nil
}

func checkConflictingRevisionArg(args map[string]any, key string, uriVer uint64) error {
	val, exists := args[key]
	if !exists || val == nil {
		return nil
	}
	num, ok := parseJSONUint64(val)
	if !ok {
		return &domain.URIError{
			Code:   domain.URIErrCodeInvalidQuery,
			Reason: fmt.Sprintf("invalid %s argument", key),
		}
	}
	if num != uriVer {
		return &domain.URIError{
			Code:   domain.URIErrCodeInvalidQuery,
			Reason: fmt.Sprintf("URI ?version=%d conflicts with %s=%d", uriVer, key, num),
		}
	}
	return nil
}

func parseJSONUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 || n != float64(uint64(n)) {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	case json.Number:
		u, err := strconv.ParseUint(n.String(), 10, 64)
		return u, err == nil
	default:
		return 0, false
	}
}

// normalizeListenRequestBody canonicalizes and deduplicates resourceSubscriptions
// in MCP 2026-07-28 subscriptions/listen POST bodies before SDK registration so
// stale display-slug aliases collapse into one canonical subscription key and ack.
func normalizeListenRequestBody(r *http.Request, wsID domain.WorkspaceID) error {
	if r == nil || r.Method != http.MethodPost || r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPeekBodyBytes+1))
	if err != nil {
		return err
	}
	_ = r.Body.Close()
	if len(body) > maxPeekBodyBytes {
		r.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	rewritten, changed := rewriteListenBodyURIs(body, resolveWorkspaceID(wsID))
	if changed {
		r.Body = io.NopCloser(bytes.NewReader(rewritten))
		r.ContentLength = int64(len(rewritten))
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

func rewriteListenBodyURIs(body []byte, wsID domain.WorkspaceID) ([]byte, bool) {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return nil, false
	}
	if method, _ := root["method"].(string); method != "subscriptions/listen" {
		return nil, false
	}
	params, ok := root["params"].(map[string]any)
	if !ok || params == nil {
		return nil, false
	}
	notifs, ok := params["notifications"].(map[string]any)
	if !ok || notifs == nil {
		return nil, false
	}
	rawSubs, ok := notifs["resourceSubscriptions"].([]any)
	if !ok || len(rawSubs) == 0 {
		return nil, false
	}
	deduped := make([]any, 0, len(rawSubs))
	seen := make(map[string]struct{}, len(rawSubs))
	changed := false
	for _, item := range rawSubs {
		rawURI, ok := item.(string)
		if !ok {
			deduped = append(deduped, item)
			continue
		}
		target := canonicalizeListenURI(wsID, rawURI)
		if target != rawURI {
			changed = true
		}
		if _, exists := seen[target]; exists {
			changed = true
			continue
		}
		seen[target] = struct{}{}
		deduped = append(deduped, target)
	}
	if !changed {
		return nil, false
	}
	notifs["resourceSubscriptions"] = deduped
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false
	}
	return out, true
}

func canonicalizeListenURI(wsID domain.WorkspaceID, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, domain.EryaURIScheme+"://") || strings.HasPrefix(trimmed, FormalEventsResourcePrefix) {
		return raw
	}
	ref, err := domain.ParseEryaURIForWorkspace(trimmed, wsID)
	if err != nil {
		return raw
	}
	canonical, err := domain.FormatCanonicalURI(ref.Normalized())
	if err != nil {
		return raw
	}
	return canonical
}

func normalizeToolArgMap(wsID domain.WorkspaceID, m map[string]any) (bool, error) {
	objectKeys := []string{"entity_id", "source_entity_id", "target_entity_id"}
	spaceKeys := []string{
		"space", "space_path", "owner_space_path",
		"viewer_space_path", "source_space_path", "target_space_path",
		"from_space_path", "to_space_path",
	}
	changed, err := normalizeStringKeyGroup(wsID, m, objectKeys, domain.ResourceKindObjects)
	if err != nil {
		return false, err
	}
	draftChanged, err := normalizeStringKeyGroup(wsID, m, []string{"draft_id"}, domain.ResourceKindDrafts)
	if err != nil {
		return false, err
	}
	spaceChanged, err := normalizeStringKeyGroup(wsID, m, spaceKeys, domain.ResourceKindSpaces)
	if err != nil {
		return false, err
	}
	listChanged, err := normalizeStringListGroup(wsID, m, []string{"entity_ids", "root_entity_ids"}, domain.ResourceKindObjects)
	if err != nil {
		return false, err
	}
	changed = changed || draftChanged || spaceChanged || listChanged
	if body, ok := m["body"].(map[string]any); ok {
		subChanged, err := normalizeToolArgMap(wsID, body)
		if err != nil {
			return false, err
		}
		changed = changed || subChanged
	}
	return changed, nil
}

func normalizeStringKeyGroup(
	wsID domain.WorkspaceID,
	m map[string]any,
	keys []string,
	expected domain.ResourceKind,
) (bool, error) {
	changed := false
	for _, key := range keys {
		raw, ok := m[key].(string)
		if !ok || !strings.Contains(raw, "://") {
			continue
		}
		norm, err := normalizeLocalURIForKind(wsID, raw, expected)
		if err != nil {
			return false, err
		}
		m[key] = norm
		changed = true
	}
	return changed, nil
}

func normalizeStringListGroup(
	wsID domain.WorkspaceID,
	m map[string]any,
	listKeys []string,
	expected domain.ResourceKind,
) (bool, error) {
	changed := false
	for _, listKey := range listKeys {
		arr, ok := m[listKey].([]any)
		if !ok {
			continue
		}
		for i, item := range arr {
			raw, ok := item.(string)
			if !ok || !strings.Contains(raw, "://") {
				continue
			}
			norm, err := normalizeLocalURIForKind(wsID, raw, expected)
			if err != nil {
				return false, err
			}
			arr[i] = norm
			changed = true
		}
	}
	return changed, nil
}

func normalizeLocalURIForKind(wsID domain.WorkspaceID, raw string, expected domain.ResourceKind) (string, error) {
	ref, err := domain.ParseEryaURIForWorkspace(strings.TrimSpace(raw), wsID)
	if err != nil {
		return "", err
	}
	if ref.Kind != expected {
		return "", &domain.URIError{
			Code:   domain.URIErrCodeInvalidCollection,
			Reason: fmt.Sprintf("expected %s URI, got %s", expected, ref.Kind),
		}
	}
	return ref.ResourceID(), nil
}

func uriToolErrorResult(err error) *mcp.CallToolResult {
	code := "INVALID_URI"
	msg := err.Error()
	var uriErr *domain.URIError
	if errors.As(err, &uriErr) && uriErr != nil {
		code = uriErr.Code
		if uriErr.Reason != "" {
			msg = uriErr.Reason
		}
	}
	payload, _ := json.Marshal(restErrorEnvelope{
		Code:    code,
		Message: msg,
	})
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		IsError: true,
	}
}
