package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	// DelegationTokenHeader carries the short-lived space-scoped delegation token.
	DelegationTokenHeader = "X-Erya-Delegation-Token" //nolint:gosec // G101: HTTP header name, not a hardcoded secret.
	// DelegationTokenPrefix is the only token family an ingest worker may hold.
	DelegationTokenPrefix = "erya_dlg_" //nolint:gosec // G101: token prefix, not a hardcoded secret.

	defaultControlPlaneTimeout  = 60 * time.Second
	maxControlPlaneResponseSize = 32 << 20
	maxExternalFetchBytes       = 8 << 20
	defaultExternalFetchTimeout = 30 * time.Second
	defaultSearchLimit          = 10
)

var (
	// ErrControlPlane identifies control-plane request failures.
	ErrControlPlane = errors.New("ingest: control plane request failed")
	// ErrInvalidDelegationToken identifies a missing or foreign token.
	ErrInvalidDelegationToken = errors.New("ingest: invalid delegation token")
	// ErrExternalFetch identifies external URL fetch failures.
	ErrExternalFetch = errors.New("ingest: external fetch failed")
)

// HTTPStatusError preserves the HTTP status and error envelope of a failed
// control-plane response.
type HTTPStatusError struct {
	Method     string
	Path       string
	StatusCode int
	Code       string
	Message    string
	Details    json.RawMessage
}

func (e *HTTPStatusError) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := e.Message
	if message == "" {
		message = http.StatusText(e.StatusCode)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s %s: HTTP %d %s: %s", e.Method, e.Path, e.StatusCode, e.Code, message)
	}
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.StatusCode, message)
}

// IsClientError reports whether err is an HTTP 4xx status error.
func IsClientError(err error) bool {
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	return statusErr.StatusCode >= 400 && statusErr.StatusCode < 500
}

// IsNotFound reports whether err is an HTTP 404 status error.
func IsNotFound(err error) bool {
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	return statusErr.StatusCode == http.StatusNotFound
}

// Client is the worker-side erya control-plane REST client. It authenticates
// exclusively through the space-scoped erya_dlg_ delegation token and never
// talks to the main server token.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient constructs a delegation-token-only control-plane client.
func NewClient(baseURL, delegationToken string, httpClient *http.Client) (*Client, error) {
	token := strings.TrimSpace(delegationToken)
	if token == "" || !strings.HasPrefix(token, DelegationTokenPrefix) || len(token) == len(DelegationTokenPrefix) {
		return nil, fmt.Errorf("%w: token must start with %s and carry a non-empty suffix", ErrInvalidDelegationToken, DelegationTokenPrefix)
	}
	for _, r := range token {
		if r <= 0x20 || r == 0x7f {
			return nil, fmt.Errorf("%w: token contains whitespace or control characters", ErrInvalidDelegationToken)
		}
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid base URL: %w", ErrControlPlane, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("%w: base URL scheme must be http or https", ErrControlPlane)
	}
	if parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("%w: base URL must be an origin without userinfo, query, or fragment", ErrControlPlane)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultControlPlaneTimeout}
	}
	return &Client{
		baseURL: strings.TrimRight(parsed.String(), "/"),
		token:   token,
		http:    httpClient,
	}, nil
}

// BlobMeta is the server representation of an uploaded blob.
type BlobMeta struct {
	BlobID        string `json:"blob_id"`
	SpacePath     string `json:"space_path"`
	Visibility    string `json:"visibility"`
	Filename      string `json:"filename"`
	Title         string `json:"title"`
	ContentType   string `json:"content_type"`
	MediaCategory string `json:"media_category"`
	SizeBytes     int64  `json:"size_bytes"`
}

// CatalogResponse is the GET /api/v1/catalog response envelope.
type CatalogResponse struct {
	Catalog           domain.CatalogState `json:"catalog"`
	AllowedPrefixes   []string            `json:"allowed_prefixes"`
	DeniedVaultFences []string            `json:"denied_vault_fences"`
}

// SpaceQueryResponse carries the subset of POST /api/v1/spaces/query used by
// the ingest executor.
type SpaceQueryResponse struct {
	State    *domain.SpaceState    `json:"state,omitempty"`
	Ontology *domain.OntologyLayer `json:"ontology,omitempty"`
}

// WikiRead is the subset of GET /api/v1/wiki/{entityID} needed to build base
// wiki snapshots.
type WikiRead struct {
	EntityID        string `json:"entity_id"`
	OwnerSpacePath  string `json:"owner_space_path"`
	Version         uint64 `json:"version"`
	ContentMarkdown string `json:"content_markdown"`
}

// SearchHit is one search projection hit.
type SearchHit struct {
	DocID     string  `json:"doc_id"`
	SpacePath string  `json:"space_path"`
	Kind      string  `json:"kind"`
	EntityID  string  `json:"entity_id"`
	Title     string  `json:"title"`
	Snippet   string  `json:"snippet"`
	RevID     uint64  `json:"rev_id"`
	Score     float64 `json:"score"`
}

// SearchResponse is the GET /api/v1/search response envelope.
type SearchResponse struct {
	Hits []SearchHit `json:"hits"`
}

// OverlayDetail mirrors the server overlay representation with derived state.
type OverlayDetail struct {
	domain.OverlayMeta
	RevisionCount     int  `json:"revision_count"`
	HasWorkingChanges bool `json:"has_working_changes"`
	WorkingItemCount  int  `json:"working_item_count"`
	ItemCount         int  `json:"item_count"`
}

// CreateOverlayRequest is the POST /api/v1/overlays request body.
type CreateOverlayRequest struct {
	IdempotencyKey      string `json:"idempotency_key"`
	SpacePath           string `json:"space_path"`
	Title               string `json:"title"`
	DescriptionMarkdown string `json:"description_markdown"`
}

// Comment is the overlay review comment representation needed for dedupe.
type Comment struct {
	CommentID string `json:"comment_id"`
	AnchorRef string `json:"anchor_ref"`
	Body      string `json:"body"`
	Resolved  bool   `json:"resolved"`
}

// EvalWarning is a non-blocking overlay eval warning.
type EvalWarning struct {
	Code    string `json:"code"`
	ItemKey string `json:"item_key"`
	Message string `json:"message"`
}

// EvalDiagnostic is a blocking overlay eval diagnostic.
type EvalDiagnostic struct {
	Code      string `json:"code"`
	ItemKey   string `json:"item_key"`
	RuleID    string `json:"rule_id,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Message   string `json:"message"`
}

// EvalResponse is the POST /api/v1/overlays/{id}/eval response body.
type EvalResponse struct {
	Warnings          []EvalWarning    `json:"warnings"`
	StaticDiagnostics []EvalDiagnostic `json:"static_diagnostics"`
	Truncated         bool             `json:"truncated"`
	TruncationReason  string           `json:"truncation_reason"`
}

type errorEnvelope struct {
	Error *struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	} `json:"error"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Details json.RawMessage `json:"details"`
}

// GetBlob downloads a local attachment by blob ID.
func (c *Client) GetBlob(ctx context.Context, blobID string) ([]byte, error) {
	blobID = strings.TrimSpace(blobID)
	if blobID == "" {
		return nil, fmt.Errorf("%w: blob_id is required", ErrControlPlane)
	}
	return c.doRaw(ctx, http.MethodGet, "/api/v1/blobs/"+url.PathEscape(blobID), nil, nil)
}

// UploadBlob uploads an external-URL markdown attachment through the multipart
// POST /api/v1/blobs endpoint.
func (c *Client) UploadBlob(ctx context.Context, spacePath, title, filename string, data []byte) (BlobMeta, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" || !strings.HasSuffix(strings.ToLower(filename), ".md") {
		return BlobMeta{}, fmt.Errorf("%w: uploaded markdown filename must end with .md", ErrControlPlane)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("space_path", spacePath); err != nil {
		return BlobMeta{}, err
	}
	if err := writer.WriteField("title", title); err != nil {
		return BlobMeta{}, err
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return BlobMeta{}, err
	}
	if _, err := part.Write(data); err != nil {
		return BlobMeta{}, err
	}
	if err := writer.Close(); err != nil {
		return BlobMeta{}, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/v1/blobs", nil, bytes.NewReader(body.Bytes()))
	if err != nil {
		return BlobMeta{}, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	var meta BlobMeta
	if _, err := c.doRequest(req, &meta); err != nil {
		return BlobMeta{}, err
	}
	return meta, nil
}

// GetCatalog fetches the caller-visible catalog.
func (c *Client) GetCatalog(ctx context.Context) (CatalogResponse, error) {
	var resp CatalogResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/catalog", nil, nil, &resp); err != nil {
		return CatalogResponse{}, err
	}
	return resp, nil
}

// QuerySpace sends a POST /api/v1/spaces/query request.
func (c *Client) QuerySpace(ctx context.Context, spacePath, kind string) (SpaceQueryResponse, error) {
	body := map[string]string{"space_path": spacePath, "kind": kind}
	var resp SpaceQueryResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/spaces/query", nil, body, &resp); err != nil {
		return SpaceQueryResponse{}, err
	}
	return resp, nil
}

// GetSpaceOntology reads one space's local ontology layer.
func (c *Client) GetSpaceOntology(ctx context.Context, spacePath string) (domain.OntologyLayer, error) {
	resp, err := c.QuerySpace(ctx, spacePath, "ONTOLOGY")
	if err != nil {
		return domain.OntologyLayer{}, err
	}
	if resp.Ontology == nil {
		return domain.NewOntologyLayer(), nil
	}
	return resp.Ontology.Clone(), nil
}

// GetSpaceRawState reads one space's raw state snapshot.
func (c *Client) GetSpaceRawState(ctx context.Context, spacePath string) (domain.SpaceState, error) {
	resp, err := c.QuerySpace(ctx, spacePath, "RAW_STATE")
	if err != nil {
		return domain.SpaceState{}, err
	}
	if resp.State == nil {
		return domain.SpaceState{}, fmt.Errorf("%w: RAW_STATE response for %q has no state", ErrControlPlane, spacePath)
	}
	return resp.State.Clone(), nil
}

// GetWiki reads one entity's wiki snapshot.
func (c *Client) GetWiki(ctx context.Context, entityID string) (WikiRead, error) {
	var resp WikiRead
	path := "/api/v1/wiki/" + url.PathEscape(strings.TrimSpace(entityID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &resp); err != nil {
		return WikiRead{}, err
	}
	return resp, nil
}

// Search queries the search projection. q is mandatory.
func (c *Client) Search(ctx context.Context, query, space string, limit int) (SearchResponse, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchResponse{}, fmt.Errorf("%w: search query q is required", ErrControlPlane)
	}
	values := url.Values{}
	values.Set("q", query)
	if strings.TrimSpace(space) != "" {
		values.Set("space", space)
	}
	if limit > 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	var resp SearchResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/search", values, nil, &resp); err != nil {
		return SearchResponse{}, err
	}
	return resp, nil
}

// CreateOverlay creates or idempotently reuses an overlay. The boolean reports
// whether a new overlay was created (HTTP 201).
func (c *Client) CreateOverlay(ctx context.Context, req CreateOverlayRequest) (OverlayDetail, bool, error) {
	path := "/api/v1/overlays"
	httpReq, err := c.newJSONRequest(ctx, http.MethodPost, path, nil, req)
	if err != nil {
		return OverlayDetail{}, false, err
	}
	var detail OverlayDetail
	status, err := c.doRequest(httpReq, &detail)
	if err != nil {
		return OverlayDetail{}, false, err
	}
	return detail, status == http.StatusCreated, nil
}

// ClearWorking clears staged working operations on an overlay.
func (c *Client) ClearWorking(ctx context.Context, overlayID string) error {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/working"
	_, err := c.doRaw(ctx, http.MethodDelete, path, nil, nil)
	return err
}

// StageWorking stages a block of overlay item operations.
func (c *Client) StageWorking(ctx context.Context, overlayID string, ops []domain.OverlayItemOp) (int, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/working"
	var resp struct {
		Staged int `json:"staged"`
	}
	if err := c.doJSON(ctx, http.MethodPut, path, nil, map[string]any{"ops": ops}, &resp); err != nil {
		return 0, err
	}
	return resp.Staged, nil
}

// Checkpoint commits all staged working operations into an atomic revision.
func (c *Client) Checkpoint(ctx context.Context, overlayID string, expectedRev uint64, summary string) (domain.OverlayRevision, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/checkpoint"
	body := map[string]any{
		"expected_overlay_rev": expectedRev,
		"summary":              summary,
	}
	var rev domain.OverlayRevision
	if err := c.doJSON(ctx, http.MethodPost, path, nil, body, &rev); err != nil {
		return domain.OverlayRevision{}, err
	}
	return rev, nil
}

// UpdateDescription replaces the overlay description with optimistic locking.
func (c *Client) UpdateDescription(ctx context.Context, overlayID string, expectedVersion uint64, markdown string) (OverlayDetail, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/description"
	body := map[string]any{
		"expected_description_version": expectedVersion,
		"description_markdown":         markdown,
	}
	var detail OverlayDetail
	if err := c.doJSON(ctx, http.MethodPatch, path, nil, body, &detail); err != nil {
		return OverlayDetail{}, err
	}
	return detail, nil
}

// ListComments lists overlay review comments.
func (c *Client) ListComments(ctx context.Context, overlayID string) ([]Comment, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/comments"
	var resp struct {
		Comments []Comment `json:"comments"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Comments, nil
}

// AddComment creates one overlay review comment.
func (c *Client) AddComment(ctx context.Context, overlayID, anchorRef, body string) (Comment, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/comments"
	payload := map[string]any{
		"target_kind": "OVERLAY",
		"anchor_ref":  anchorRef,
		"body":        body,
	}
	var comment Comment
	if err := c.doJSON(ctx, http.MethodPost, path, nil, payload, &comment); err != nil {
		return Comment{}, err
	}
	return comment, nil
}

// EvalOverlay runs the overlay static self-check.
func (c *Client) EvalOverlay(ctx context.Context, overlayID string) (EvalResponse, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/eval"
	var resp EvalResponse
	if err := c.doJSON(ctx, http.MethodPost, path, nil, map[string]any{}, &resp); err != nil {
		return EvalResponse{}, err
	}
	return resp, nil
}

// SubmitReview submits an overlay for human review. It never applies.
func (c *Client) SubmitReview(ctx context.Context, overlayID string, expectedRev uint64) (OverlayDetail, error) {
	path := "/api/v1/overlays/" + url.PathEscape(overlayID) + "/submit-review"
	var detail OverlayDetail
	if err := c.doJSON(ctx, http.MethodPost, path, nil, map[string]any{"expected_overlay_rev": expectedRev}, &detail); err != nil {
		return OverlayDetail{}, err
	}
	return detail, nil
}

func (c *Client) newJSONRequest(ctx context.Context, method, path string, query url.Values, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := c.newRequest(ctx, method, path, query, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(DelegationTokenHeader, c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "erya-ingest/1")
	return req, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	req, err := c.newJSONRequest(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	_, err = c.doRequest(req, out)
	return err
}

func (c *Client) doRaw(ctx context.Context, method, path string, query url.Values, body io.Reader) ([]byte, error) {
	req, err := c.newRequest(ctx, method, path, query, body)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if _, err := c.doRequestRaw(req, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (c *Client) doRequest(req *http.Request, out any) (int, error) {
	return c.doRequestRaw(req, out)
}

func (c *Client) doRequestRaw(req *http.Request, out any) (int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %s %s: %w", ErrControlPlane, req.Method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	limited := io.LimitReader(resp.Body, maxControlPlaneResponseSize+1)
	raw, readErr := io.ReadAll(limited)
	if readErr != nil {
		return resp.StatusCode, fmt.Errorf("%w: read %s %s response: %w", ErrControlPlane, req.Method, req.URL.Path, readErr)
	}
	if len(raw) > maxControlPlaneResponseSize {
		return resp.StatusCode, fmt.Errorf("%w: %s %s response exceeds %d bytes", ErrControlPlane, req.Method, req.URL.Path, maxControlPlaneResponseSize)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, newHTTPStatusError(req, resp.StatusCode, raw)
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return resp.StatusCode, nil
	}
	if rawOut, ok := out.(*json.RawMessage); ok {
		*rawOut = append((*rawOut)[:0], raw...)
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return resp.StatusCode, fmt.Errorf("%w: decode %s %s response: %w", ErrControlPlane, req.Method, req.URL.Path, err)
	}
	return resp.StatusCode, nil
}

func newHTTPStatusError(req *http.Request, status int, raw []byte) *HTTPStatusError {
	statusErr := &HTTPStatusError{
		Method:     req.Method,
		Path:       req.URL.Path,
		StatusCode: status,
	}
	var envelope errorEnvelope
	if json.Unmarshal(raw, &envelope) == nil {
		switch {
		case envelope.Error != nil:
			statusErr.Code = envelope.Error.Code
			statusErr.Message = envelope.Error.Message
			statusErr.Details = envelope.Error.Details
		case envelope.Code != "" || envelope.Message != "":
			statusErr.Code = envelope.Code
			statusErr.Message = envelope.Message
			statusErr.Details = envelope.Details
		}
	}
	if statusErr.Message == "" {
		trimmed := strings.TrimSpace(string(raw))
		if len(trimmed) > 512 {
			trimmed = trimmed[:512]
		}
		statusErr.Message = trimmed
	}
	return statusErr
}

// ExternalFetchResult is the extracted text produced from one external URL.
type ExternalFetchResult struct {
	URL         string
	FinalURL    string
	Title       string
	ContentType string
	Markdown    string
}

// ExternalFetcher fetches external URLs exclusively through the 106b SSRF
// guard and pinned-IP safe HTTP client.
type ExternalFetcher struct {
	Resolver HostResolver
	Timeout  time.Duration
	// Client overrides the default 106b safe client. Tests use it to route the
	// already validated request to a local fixture without weakening validation.
	Client *http.Client
}

// NewExternalFetcher constructs a fetcher bound to the 106b safe client.
func NewExternalFetcher(resolver HostResolver, timeout time.Duration) *ExternalFetcher {
	return &ExternalFetcher{Resolver: resolver, Timeout: timeout}
}

// Fetch validates rawURL, downloads the response with the pinned-IP client,
// and converts HTML/subtitle/text content into markdown text.
func (f *ExternalFetcher) Fetch(ctx context.Context, rawURL string) (ExternalFetchResult, error) {
	resolver := f.Resolver
	if resolver == nil {
		resolver = defaultExternalResolver
	}
	if _, _, err := ValidateExternalURL(ctx, rawURL, resolver); err != nil {
		return ExternalFetchResult{}, err
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ExternalFetchResult{}, fmt.Errorf("%w: %w", ErrForbiddenExternalURL, err)
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = defaultExternalFetchTimeout
	}
	client := f.Client
	if client == nil {
		client = NewSafeHTTPClient(timeout, resolver)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return ExternalFetchResult{}, fmt.Errorf("%w: %w", ErrExternalFetch, err)
	}
	req.Header.Set("User-Agent", "erya-ingest/1")
	req.Header.Set("Accept", "text/html, application/xhtml+xml, text/plain, text/markdown, application/json;q=0.9, */*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrForbiddenExternalURL) {
			return ExternalFetchResult{}, err
		}
		return ExternalFetchResult{}, fmt.Errorf("%w: %w", ErrExternalFetch, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExternalFetchResult{}, fmt.Errorf("%w: HTTP %d from external URL", ErrExternalFetch, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxExternalFetchBytes+1))
	if err != nil {
		return ExternalFetchResult{}, fmt.Errorf("%w: read body: %w", ErrExternalFetch, err)
	}
	if len(raw) > maxExternalFetchBytes {
		return ExternalFetchResult{}, fmt.Errorf("%w: response exceeds %d bytes", ErrExternalFetch, maxExternalFetchBytes)
	}
	contentType := resp.Header.Get("Content-Type")
	title, markdown, err := extractFetchMarkdown(contentType, raw)
	if err != nil {
		return ExternalFetchResult{}, err
	}
	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return ExternalFetchResult{
		URL:         rawURL,
		FinalURL:    finalURL,
		Title:       title,
		ContentType: contentType,
		Markdown:    markdown,
	}, nil
}

// ExternalMarkdownFilename derives a deterministic .md attachment name.
func ExternalMarkdownFilename(rawURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawURL)))
	return "external-" + hex.EncodeToString(sum[:8]) + ".md"
}

func extractFetchMarkdown(contentType string, raw []byte) (string, string, error) {
	if !utf8.Valid(raw) {
		return "", "", fmt.Errorf("%w: external content is not valid UTF-8 text", ErrExternalFetch)
	}
	lowerType := strings.ToLower(contentType)
	trimmed := bytes.TrimSpace(raw)
	looksHTML := strings.Contains(lowerType, "text/html") ||
		strings.Contains(lowerType, "application/xhtml") ||
		(len(lowerType) == 0 && (bytes.HasPrefix(bytes.ToLower(trimmed), []byte("<!doctype html")) || bytes.HasPrefix(bytes.ToLower(trimmed), []byte("<html"))))
	if looksHTML {
		title, markdown := htmlToMarkdown(trimmed)
		if markdown == "" {
			return "", "", fmt.Errorf("%w: external HTML contained no readable text", ErrExternalFetch)
		}
		return title, markdown, nil
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", "", fmt.Errorf("%w: external content is empty", ErrExternalFetch)
	}
	if strings.Contains(lowerType, "text/vtt") || strings.Contains(lowerType, "subrip") || looksSubtitleCue(text) {
		text = stripSubtitleCues(text)
	}
	title := firstMarkdownHeading(text)
	return title, text, nil
}

func looksSubtitleCue(text string) bool {
	lines := strings.SplitN(text, "\n", 4)
	return len(lines) > 0 && (strings.HasPrefix(strings.TrimSpace(lines[0]), "WEBVTT") || strings.Contains(lines[0], "-->"))
}

func stripSubtitleCues(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "WEBVTT" || strings.HasPrefix(trimmed, "NOTE ") {
			continue
		}
		if _, _, ok := strings.Cut(trimmed, "-->"); ok {
			continue
		}
		if _, err := strconv.Atoi(trimmed); err == nil {
			continue
		}
		out = append(out, trimmed)
	}
	return strings.Join(out, "\n")
}

func firstMarkdownHeading(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			title := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if title != "" {
				return title
			}
		}
	}
	return ""
}

func htmlToMarkdown(raw []byte) (string, string) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", ""
	}
	title := ""
	var titleBuf strings.Builder
	var bodyBuf strings.Builder
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inTitle bool) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script", "style", "noscript", "svg", "iframe", "object", "template":
				return
			case "title":
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.TextNode {
						titleBuf.WriteString(c.Data)
					}
				}
				title = strings.TrimSpace(strings.Join(strings.Fields(titleBuf.String()), " "))
				return
			case "p", "div", "section", "article", "li", "tr", "br", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre":
				bodyBuf.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode && !inTitle {
			text := strings.TrimSpace(strings.Join(strings.Fields(n.Data), " "))
			if text != "" {
				bodyBuf.WriteString(text)
				bodyBuf.WriteByte(' ')
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inTitle || n.Type == html.ElementNode && strings.EqualFold(n.Data, "title"))
		}
	}
	walk(doc, false)
	lines := strings.Split(bodyBuf.String(), "\n")
	clean := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(strings.Join(strings.Fields(line), " "))
		if line != "" {
			clean = append(clean, line)
		}
	}
	body := strings.Join(clean, "\n\n")
	if title == "" {
		title = "External Document"
	}
	var markdown strings.Builder
	markdown.WriteString("# ")
	markdown.WriteString(title)
	markdown.WriteString("\n\n")
	markdown.WriteString(body)
	markdown.WriteByte('\n')
	return title, markdown.String()
}
