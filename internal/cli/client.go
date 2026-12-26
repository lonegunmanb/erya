package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	maxResponseBytes    = 16 << 20
	maxErrorBodySnippet = 256
)

// Client is erya's fail-closed HTTP wire client for the control plane.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	opts       GlobalOptions
}

// NewClient validates configuration and builds a non-redirecting HTTP client.
func NewClient(cfg GlobalOptions) (*Client, error) {
	normalizedURL, err := ValidateServerURL(cfg.Server)
	if err != nil {
		return nil, err
	}
	baseURL, err := url.Parse(normalizedURL)
	if err != nil {
		return nil, usageError("invalid server URL")
	}
	if cfg.Timeout <= 0 {
		return nil, usageError("timeout must be greater than 0")
	}
	if err := validateClientHeaders(cfg); err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// HTTP/2 debug modes log outbound request headers, including Authorization,
	// directly to process stderr before this client can redact them.
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// Idle HTTP/1.1 connections can log unsolicited response bytes to process
	// stderr, bypassing CLI credential redaction.
	transport.DisableKeepAlives = true
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	transport.ResponseHeaderTimeout = cfg.Timeout
	httpClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{baseURL: baseURL, httpClient: httpClient, opts: cfg}, nil
}

func validateClientHeaders(cfg GlobalOptions) error {
	headers := []struct {
		name  string
		value string
	}{
		{"identity", cfg.Identity},
		{"on-behalf-of", cfg.OnBehalfOf},
		{"batch-id", cfg.BatchID},
	}
	for _, h := range headers {
		if err := ValidateHeaderValue(h.name, h.value); err != nil {
			return err
		}
	}
	return validateBearerToken(cfg.Token)
}

// DoJSON performs a bounded JSON request carrying the caller principal headers.
// The path is an absolute URL path whose percent-encoding is preserved, so
// callers may build dynamic segments with url.PathEscape.
func (c *Client) DoJSON(
	ctx context.Context,
	method, path string,
	query url.Values,
	reqBody, respDst any,
) error {
	return c.doWithHeaders(ctx, method, path, query, nil, reqBody, respDst, true)
}

// DoJSONWithHeaders performs a bounded JSON request with optional extra headers
// (such as X-Erya-Delegation-Token).
func (c *Client) DoJSONWithHeaders(
	ctx context.Context,
	method, path string,
	query url.Values,
	extraHeaders map[string]string,
	reqBody, respDst any,
) error {
	return c.doWithHeaders(ctx, method, path, query, extraHeaders, reqBody, respDst, true)
}

// DoHealth probes GET /healthz without X-Erya principal headers.
func (c *Client) DoHealth(ctx context.Context) error {
	var resp healthResponse
	if err := c.do(ctx, http.MethodGet, "/healthz", nil, nil, &resp, false); err != nil {
		return err
	}
	if resp.Status != "ok" {
		return generalError(
			nil,
			"unexpected health response status %q",
			sanitizeErrorText(resp.Status, c.opts.Token),
		)
	}
	return nil
}

func (c *Client) do(
	ctx context.Context,
	method, path string,
	query url.Values,
	reqBody, respDst any,
	includePrincipal bool,
) error {
	return c.doWithHeaders(ctx, method, path, query, nil, reqBody, respDst, includePrincipal)
}

func (c *Client) doWithHeaders(
	ctx context.Context,
	method, path string,
	query url.Values,
	extraHeaders map[string]string,
	reqBody, respDst any,
	includePrincipal bool,
) error {
	status, raw, err := c.doRawWithHeaders(ctx, method, path, query, extraHeaders, reqBody, includePrincipal)
	if err != nil {
		return err
	}
	return handleResponse(status, raw, respDst, c.opts.Token)
}

func (c *Client) doRawWithPrincipal(
	ctx context.Context,
	method, path string,
	query url.Values,
	reqBody any,
	includePrincipal bool,
) (int, []byte, error) {
	return c.doRawWithHeaders(ctx, method, path, query, nil, reqBody, includePrincipal)
}

func (c *Client) doRawWithHeaders(
	ctx context.Context,
	method, path string,
	query url.Values,
	extraHeaders map[string]string,
	reqBody any,
	includePrincipal bool,
) (int, []byte, error) {
	if includePrincipal {
		var err error
		path, query, err = c.normalizeRequestURIs(ctx, path, query)
		if err != nil {
			return 0, nil, err
		}
		if reqBody != nil {
			reqBody, err = c.normalizeRequestBodyURIs(ctx, reqBody)
			if err != nil {
				return 0, nil, err
			}
		}
	}
	target, err := c.resolveTargetURL(path, query)
	if err != nil {
		return 0, nil, err
	}
	bodyReader, hasBody, err := encodeRequestBody(reqBody)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return 0, nil, generalError(nil, "failed to build request")
	}
	if err := c.applyHeaders(req, hasBody, includePrincipal); err != nil {
		return 0, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(extraHeaders)) {
		value := extraHeaders[name]
		if value == "" {
			continue
		}
		if err := ValidateHeaderValue(name, value); err != nil {
			return 0, nil, err
		}
		req.Header.Set(name, value)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, generalError(nil, "request failed: %s", sanitizeErrorText(err.Error(), c.opts.Token))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBoundedBody(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}

// ValidateWiki posts Markdown to /api/v1/wiki/{id}/validate and returns the
// raw validation payload. Invalid syntax preserves the complete structured
// diagnostics JSON on the returned CLIError.
func (c *Client) ValidateWiki(ctx context.Context, entityID, markdown string) (json.RawMessage, error) {
	path := "/api/v1/wiki/" + url.PathEscape(entityID) + "/validate"
	status, raw, err := c.doRawWithPrincipal(
		ctx, http.MethodPost, path, nil, map[string]string{"content_markdown": markdown}, true,
	)
	if err != nil {
		return nil, err
	}
	if status >= 200 && status < 300 {
		trimmed := bytes.TrimSpace(raw)
		if err := validateWikiValidationPayload(trimmed); err != nil {
			return nil, generalError(nil, "validation response is not a JSON validation object: %s", err.Error())
		}
		return json.RawMessage(trimmed), nil
	}
	return nil, decodeWikiValidationError(status, raw, c.opts.Token)
}

func validateWikiValidationPayload(raw []byte) error {
	if len(raw) == 0 || raw[0] != '{' {
		return fmt.Errorf("expected one JSON object")
	}
	var payload struct {
		Publishable *bool           `json:"publishable"`
		Diagnostics json.RawMessage `json:"diagnostics"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if payload.Publishable == nil {
		return fmt.Errorf("missing publishable field")
	}
	diagnostics := bytes.TrimSpace(payload.Diagnostics)
	if len(diagnostics) == 0 || diagnostics[0] != '[' {
		return fmt.Errorf("missing diagnostics array")
	}
	return nil
}

// ReplayProcess calls POST /api/v1/processes/{id}/replay and returns the raw JSON response.
func (c *Client) ReplayProcess(ctx context.Context, instanceID string, req processReplayRequest) (json.RawMessage, error) {
	path := "/api/v1/processes/" + url.PathEscape(instanceID) + "/replay"
	var raw json.RawMessage
	if err := c.DoJSON(ctx, http.MethodPost, path, nil, req, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DiffUpgradeProcess calls POST /api/v1/processes/{id}/diff-upgrade and returns the raw JSON response.
func (c *Client) DiffUpgradeProcess(ctx context.Context, instanceID string, req processDiffUpgradeRequest) (json.RawMessage, error) {
	path := "/api/v1/processes/" + url.PathEscape(instanceID) + "/diff-upgrade"
	var raw json.RawMessage
	if err := c.DoJSON(ctx, http.MethodPost, path, nil, req, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// RegisterEntity calls POST /api/v1/entities to register immutable entity metadata.
func (c *Client) RegisterEntity(ctx context.Context, req catalog.RegisterEntityReq) (*catalog.RegisterEntityResp, error) {
	var resp catalog.RegisterEntityResp
	if err := c.DoJSON(ctx, http.MethodPost, entityRegisterPath, nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CreateDelegation calls POST /api/v1/auth/delegations to issue a personal delegation credential.
func (c *Client) CreateDelegation(ctx context.Context, req server.DelegationCreateReq) (*collab.IssuedDelegation, error) {
	var resp collab.IssuedDelegation
	if err := c.DoJSON(ctx, http.MethodPost, "/api/v1/auth/delegations", nil, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListDelegations calls GET /api/v1/auth/delegations to list the caller's delegations.
func (c *Client) ListDelegations(ctx context.Context) (*server.DelegationsResp, error) {
	var resp server.DelegationsResp
	if err := c.DoJSON(ctx, http.MethodGet, "/api/v1/auth/delegations", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RevokeDelegation calls DELETE /api/v1/auth/delegations/{id} to revoke a delegation credential.
func (c *Client) RevokeDelegation(ctx context.Context, delegationID string) (*collab.DelegationCredential, error) {
	path := "/api/v1/auth/delegations/" + url.PathEscape(delegationID)
	var resp collab.DelegationCredential
	if err := c.DoJSON(ctx, http.MethodDelete, path, nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func delegationHeaders(delegationToken string) map[string]string {
	if trimmed := strings.TrimSpace(delegationToken); trimmed != "" {
		return map[string]string{server.HeaderDelegationToken: trimmed}
	}
	return nil
}

// GetDraftByID calls GET /api/v1/drafts/{draftID} and returns the draft with diagnostics and outline.
func (c *Client) GetDraftByID(ctx context.Context, draftID, delegationToken string) (*server.DraftCollabResp, error) {
	path := "/api/v1/drafts/" + url.PathEscape(draftID)
	var resp server.DraftCollabResp
	if err := c.DoJSONWithHeaders(ctx, http.MethodGet, path, nil, delegationHeaders(delegationToken), nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetDraftByEntity calls GET /api/v1/drafts?entity_id=... and returns the draft with diagnostics and outline.
func (c *Client) GetDraftByEntity(ctx context.Context, entityID, delegationToken string) (*server.DraftCollabResp, error) {
	query := url.Values{"entity_id": {entityID}}
	var resp server.DraftCollabResp
	if err := c.DoJSONWithHeaders(ctx, http.MethodGet, "/api/v1/drafts", query, delegationHeaders(delegationToken), nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// PutDraftCAS calls PUT /api/v1/drafts/{draftID} (or PUT /api/v1/drafts?entity_id=...) with optimistic locking.
func (c *Client) PutDraftCAS(ctx context.Context, draftID, entityID string, req server.DraftCollabPutReq, delegationToken string) (*server.DraftCollabResp, error) {
	path := "/api/v1/drafts"
	var query url.Values
	if strings.TrimSpace(draftID) != "" {
		path = "/api/v1/drafts/" + url.PathEscape(draftID)
	} else {
		query = url.Values{"entity_id": {entityID}}
	}
	var resp server.DraftCollabResp
	if err := c.DoJSONWithHeaders(ctx, http.MethodPut, path, query, delegationHeaders(delegationToken), req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// PatchDraft calls POST /api/v1/drafts/{draftID}/patch to apply atomic semantic patch operations.
func (c *Client) PatchDraft(ctx context.Context, draftID string, req server.DraftSemanticPatchReq, delegationToken string) (*server.DraftCollabResp, error) {
	path := "/api/v1/drafts/" + url.PathEscape(draftID) + "/patch"
	var resp server.DraftCollabResp
	if err := c.DoJSONWithHeaders(ctx, http.MethodPost, path, nil, delegationHeaders(delegationToken), req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// DeleteDraftCAS calls DELETE /api/v1/drafts/{draftID}?expected_rev=... with optimistic locking.
func (c *Client) DeleteDraftCAS(ctx context.Context, draftID string, expectedRev uint64, delegationToken string) error {
	path := "/api/v1/drafts/" + url.PathEscape(draftID)
	query := url.Values{"expected_rev": {strconv.FormatUint(expectedRev, 10)}}
	return c.DoJSONWithHeaders(ctx, http.MethodDelete, path, query, delegationHeaders(delegationToken), nil, nil)
}

// DeleteDraftByEntityCAS calls DELETE /api/v1/drafts?entity_id=...&expected_rev=... with optimistic locking.
func (c *Client) DeleteDraftByEntityCAS(ctx context.Context, entityID string, expectedRev uint64, delegationToken string) error {
	query := url.Values{
		"entity_id":    {entityID},
		"expected_rev": {strconv.FormatUint(expectedRev, 10)},
	}
	return c.DoJSONWithHeaders(ctx, http.MethodDelete, "/api/v1/drafts", query, delegationHeaders(delegationToken), nil, nil)
}

// PublishDraft calls POST /api/v1/wiki/{entityID}/publish-draft with dual-CAS version checks.
func (c *Client) PublishDraft(ctx context.Context, entityID string, req server.WikiPublishDraftReq, delegationToken string) (*server.WikiPutResp, error) {
	path := "/api/v1/wiki/" + url.PathEscape(entityID) + "/publish-draft"
	var resp server.WikiPutResp
	if err := c.DoJSONWithHeaders(ctx, http.MethodPost, path, nil, delegationHeaders(delegationToken), req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func decodeWikiValidationError(status int, raw []byte, token string) error {
	var envelope struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Code == server.ErrCodeInvalidWikiSyntax {
		details := bytes.TrimSpace(envelope.Details)
		if len(details) > 0 && !bytes.Equal(details, []byte("null")) {
			var compact bytes.Buffer
			if err := json.Compact(&compact, details); err == nil {
				message := envelope.Message
				if message == "" {
					message = "invalid wiki syntax"
				}
				return &CLIError{
					Code:    exitCodeForHTTPStatus(status),
					APICode: sanitizeAPICode(envelope.Code, token),
					Message: sanitizeErrorText(message, token) + ": " + redactTokenText(compact.String(), token),
				}
			}
		}
	}
	return decodeAPIError(status, raw, token)
}

func (c *Client) resolveTargetURL(path string, query url.Values) (string, error) {
	if strings.ContainsAny(path, "?#") {
		return "", usageError("endpoint path must not include query or fragment")
	}
	combined := joinEscapedPath(c.baseURL.EscapedPath(), normalizePath(path))
	decodedPath, rawPath, err := parseEscapedPath(combined)
	if err != nil {
		return "", usageError("invalid endpoint path")
	}
	target := *c.baseURL
	target.Path = decodedPath
	target.RawPath = rawPath
	target.RawQuery = mergeQuery(target.Query(), query).Encode()
	target.Fragment = ""
	target.RawFragment = ""
	return target.String(), nil
}

func joinEscapedPath(basePath, endpointPath string) string {
	base := strings.TrimRight(basePath, "/")
	endpoint := strings.TrimLeft(endpointPath, "/")
	switch {
	case endpoint == "":
		if base == "" {
			return "/"
		}
		return base
	case base == "":
		return "/" + endpoint
	default:
		return base + "/" + endpoint
	}
}

func parseEscapedPath(escapedPath string) (string, string, error) {
	if escapedPath == "" {
		return "", "", nil
	}
	if !strings.HasPrefix(escapedPath, "/") {
		return "", "", usageError("path must be absolute")
	}
	parsed, err := url.Parse("http://path.invalid" + escapedPath)
	if err != nil {
		return "", "", err
	}
	if parsed.Host != "path.invalid" || parsed.User != nil || parsed.RawQuery != "" ||
		parsed.Fragment != "" || parsed.Opaque != "" {
		return "", "", usageError("invalid path")
	}
	return parsed.Path, parsed.RawPath, nil
}

func mergeQuery(base, extra url.Values) url.Values {
	merged := make(url.Values, len(base)+len(extra))
	for key, values := range base {
		merged[key] = append([]string(nil), values...)
	}
	for key, values := range extra {
		for _, value := range values {
			merged.Add(key, value)
		}
	}
	return merged
}

func encodeRequestBody(reqBody any) (io.Reader, bool, error) {
	if reqBody == nil {
		return nil, false, nil
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, false, generalError(nil, "failed to encode request body")
	}
	return bytes.NewReader(payload), true, nil
}

func (c *Client) applyHeaders(req *http.Request, hasBody, includePrincipal bool) error {
	headers := map[string]string{"Accept": "application/json"}
	if hasBody {
		headers["Content-Type"] = "application/json"
	}
	if c.opts.Token != "" {
		headers["Authorization"] = "Bearer " + c.opts.Token
	}
	if includePrincipal {
		headers[server.HeaderPrincipalKind] = c.opts.PrincipalKind
		headers[server.HeaderIdentityID] = c.opts.Identity
		if c.opts.OnBehalfOf != "" {
			headers[server.HeaderOnBehalfOf] = c.opts.OnBehalfOf
		}
		if c.opts.BatchID != "" {
			headers[server.HeaderBatchID] = c.opts.BatchID
		}
	}
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		value := headers[name]
		if err := ValidateHeaderValue(name, value); err != nil {
			return err
		}
		req.Header.Set(name, value)
	}
	return nil
}

func normalizePath(path string) string {
	if path == "" {
		return "/"
	}
	if strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}

func readBoundedBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return nil, generalError(nil, "failed to read response body")
	}
	if len(data) > maxResponseBytes {
		return nil, generalError(nil, "response body exceeds 16 MiB limit")
	}
	return data, nil
}

func handleResponse(status int, raw []byte, respDst any, token string) error {
	if status >= 300 && status < 400 {
		return generalError(nil, "unexpected redirect response (refused to follow)")
	}
	if status >= 200 && status < 300 {
		if respDst == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, respDst); err != nil {
			return generalError(nil, "failed to decode response body")
		}
		return nil
	}
	return decodeAPIError(status, raw, token)
}

func decodeAPIError(status int, raw []byte, token string) error {
	code := exitCodeForHTTPStatus(status)
	var envelope struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && (envelope.Code != "" || envelope.Message != "") {
		message := envelope.Message
		if message == "" {
			message = http.StatusText(status)
		}
		message = sanitizeErrorText(message, token)
		conflictDetails := formatPredicateConflictDetails(envelope.Details, token)
		if len(conflictDetails) == 0 {
			if details := formatErrorDetails(envelope.Details, token); details != "" {
				message = message + ": " + details
			}
		}
		return &CLIError{
			Code:    code,
			APICode: sanitizeAPICode(envelope.Code, token),
			Message: message,
			Details: conflictDetails,
		}
	}
	snippet := sanitizeSnippet(raw, token)
	return &CLIError{
		Code:    code,
		Message: fmt.Sprintf("server returned HTTP %d: %s", status, snippet),
	}
}

func formatErrorDetails(raw json.RawMessage, token string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return sanitizeErrorText(string(trimmed), token)
	}
	return sanitizeErrorText(compact.String(), token)
}

func formatPredicateConflictDetails(raw json.RawMessage, token string) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var payload struct {
		Conflicts []domain.PredicateConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil || len(payload.Conflicts) == 0 {
		return nil
	}
	lines := make([]string, 0, len(payload.Conflicts))
	for _, conflict := range payload.Conflicts {
		spaces := make([]string, len(conflict.Spaces))
		for i, space := range conflict.Spaces {
			spaces[i] = escapeTextValue(redactTokenText(space, token))
		}
		lines = append(lines, fmt.Sprintf(
			"conflict predicate=%s spaces=%s",
			escapeTextValue(redactTokenText(conflict.Predicate, token)),
			strings.Join(spaces, ","),
		))
	}
	return lines
}

func redactTokenText(text, token string) string {
	if token == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[REDACTED]")
}

func sanitizeSnippet(raw []byte, token string) string {
	return sanitizeErrorText(string(raw), token)
}

func sanitizeAPICode(code, token string) string {
	if code == "" || len(code) > 64 {
		return ""
	}
	if token != "" && strings.Contains(code, token) {
		return ""
	}
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if i == 0 {
			if ch < 'A' || ch > 'Z' {
				return ""
			}
			continue
		}
		if (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '_' {
			return ""
		}
	}
	return code
}

func sanitizeErrorText(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t':
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, text)
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) > maxErrorBodySnippet {
		cleaned = cleaned[:maxErrorBodySnippet] + "..."
	}
	return cleaned
}
