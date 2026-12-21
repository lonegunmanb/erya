package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/lonegunmanb/erya/internal/server"
)

const (
	maxResponseBytes    = 16 << 20
	maxErrorBodySnippet = 256
)

// Client is erya's fail-closed HTTP wire client for the control plane.
type Client struct {
	baseURL    string
	httpClient *http.Client
	opts       GlobalOptions
}

// NewClient validates configuration and builds a non-redirecting HTTP client.
func NewClient(cfg GlobalOptions) (*Client, error) {
	baseURL, err := ValidateServerURL(cfg.Server)
	if err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		return nil, usageError("timeout must be greater than 0")
	}
	if err := validateClientHeaders(cfg); err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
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
		{"token", cfg.Token},
	}
	for _, h := range headers {
		if err := ValidateHeaderValue(h.name, h.value); err != nil {
			return err
		}
	}
	return nil
}

// DoJSON performs a bounded JSON request carrying the caller principal headers.
func (c *Client) DoJSON(
	ctx context.Context,
	method, path string,
	query url.Values,
	reqBody, respDst any,
) error {
	return c.do(ctx, method, path, query, reqBody, respDst, true)
}

// DoHealth probes GET /healthz without X-Erya principal headers.
func (c *Client) DoHealth(ctx context.Context) error {
	var resp healthResponse
	if err := c.do(ctx, http.MethodGet, "/healthz", nil, nil, &resp, false); err != nil {
		return err
	}
	if resp.Status != "ok" {
		return generalError(nil, "unexpected health response status %q", resp.Status)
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
	target := c.baseURL + normalizePath(path)
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	bodyReader, hasBody, err := encodeRequestBody(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return generalError(err, "failed to build request")
	}
	if err := c.applyHeaders(req, hasBody, includePrincipal); err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return generalError(err, "request failed: %s", sanitizeErrorText(err.Error(), c.opts.Token))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBoundedBody(resp.Body)
	if err != nil {
		return err
	}
	return handleResponse(resp.StatusCode, raw, respDst, c.opts.Token)
}

func encodeRequestBody(reqBody any) (io.Reader, bool, error) {
	if reqBody == nil {
		return nil, false, nil
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, false, generalError(err, "failed to encode request body")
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
	for name, value := range headers {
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
		return nil, generalError(err, "failed to read response body")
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
			return generalError(err, "failed to decode response body")
		}
		return nil
	}
	return decodeAPIError(status, raw, token)
}

func decodeAPIError(status int, raw []byte, token string) error {
	code := exitCodeForHTTPStatus(status)
	var envelope struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && (envelope.Code != "" || envelope.Message != "") {
		message := envelope.Message
		if message == "" {
			message = http.StatusText(status)
		}
		message = sanitizeErrorText(message, token)
		return &CLIError{Code: code, APICode: envelope.Code, Message: message}
	}
	snippet := sanitizeSnippet(raw)
	return &CLIError{
		Code:    code,
		Message: fmt.Sprintf("server returned HTTP %d: %s", status, snippet),
	}
}

func sanitizeSnippet(raw []byte) string {
	if len(raw) > maxErrorBodySnippet {
		raw = raw[:maxErrorBodySnippet]
	}
	return sanitizeErrorText(string(raw), "")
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
