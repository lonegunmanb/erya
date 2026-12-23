package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestSession_IssuanceRequiresConfiguredAuthenticatorAndStandardHeaders(t *testing.T) {
	t.Parallel()
	defaultAPI := newStage6API(t, nil)
	headerSets := []map[string]string{
		adminHeaders(),
		{
			server.HeaderPrincipalKind: string(protocol.PrincipalUser),
			server.HeaderIdentityID:    "user:admin",
			"Authorization":            "Bearer unconfigured-token",
		},
	}
	for _, headers := range headerSets {
		response := recordBlobRequest(defaultAPI, blobRequest(t, http.MethodPost, sessionRoute, headers, nil))
		assertAPIError(t, response.Code, http.StatusUnauthorized, "UNAUTHORIZED", response.Body.Bytes())
		if response.Header().Get("Set-Cookie") != "" {
			t.Fatal("server without configured authenticator issued a session cookie")
		}
	}

	api, _ := newBlobSessionAPI(t, 0)
	rejected := []struct {
		name    string
		headers map[string]string
	}{
		{"missing_authorization", adminHeaders()},
		{"invalid_authorization", map[string]string{
			server.HeaderPrincipalKind: string(protocol.PrincipalUser),
			server.HeaderIdentityID:    "user:admin",
			"Authorization":            "Bearer invalid-token",
		}},
		{"missing_principal_headers", map[string]string{"Authorization": "Bearer " + blobTestToken}},
		{"missing_identity_id", map[string]string{
			server.HeaderPrincipalKind: string(protocol.PrincipalUser),
			"Authorization":            "Bearer " + blobTestToken,
		}},
		{"missing_principal_kind", map[string]string{
			server.HeaderIdentityID: "user:admin",
			"Authorization":         "Bearer " + blobTestToken,
		}},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			response := recordBlobRequest(api, blobRequest(t, http.MethodPost, sessionRoute, tc.headers, nil))
			assertAPIError(t, response.Code, http.StatusUnauthorized, "UNAUTHORIZED", response.Body.Bytes())
			if response.Header().Get("Set-Cookie") != "" {
				t.Fatalf("%s issued a session cookie", tc.name)
			}
		})
	}
	verified := recordBlobRequest(api, blobRequest(t, http.MethodPost, sessionRoute, blobHeaders("user:admin"), nil))
	assertBlobSuccess(t, verified)
	if cookie := blobResponseCookie(t, verified); cookie.Value == "" {
		t.Fatal("verified issuance did not set a session cookie")
	}
}

func TestServerProxyAndHTTPS_OriginRules(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	uploaded := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "", []byte(blobPDF))
	web := httptest.NewTLSServer(api.handler)
	t.Cleanup(web.Close)
	client := web.Client()

	issueReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, web.URL+sessionRoute, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range admin {
		issueReq.Header.Set(name, value)
	}
	issueResp, err := client.Do(issueReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, issueResp.Body)
	_ = issueResp.Body.Close()
	if issueResp.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS session issue status = %d", issueResp.StatusCode)
	}
	cookies := issueResp.Cookies()
	if len(cookies) != 1 || cookies[0].Value == "" || !cookies[0].Secure {
		t.Fatalf("HTTPS session cookie not secure: %+v", cookies)
	}
	cookie := cookies[0]

	downloadReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, web.URL+blobURL(uploaded.BlobID), nil)
	if err != nil {
		t.Fatal(err)
	}
	downloadReq.AddCookie(cookie)
	downloadResp, err := client.Do(downloadReq)
	if err != nil {
		t.Fatal(err)
	}
	downloadBody, err := io.ReadAll(downloadResp.Body)
	_ = downloadResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if downloadResp.StatusCode != http.StatusOK || !bytes.Equal(downloadBody, []byte(blobPDF)) {
		t.Fatalf("HTTPS download status=%d body=%q", downloadResp.StatusCode, downloadBody)
	}
	for name, want := range map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "private, no-store",
		"Content-Security-Policy": "sandbox; default-src 'none'; media-src 'self'",
	} {
		if got := downloadResp.Header.Get(name); got != want {
			t.Fatalf("HTTPS download %s = %q, want %q", name, got, want)
		}
	}

	wsURL := "wss://" + strings.TrimPrefix(web.URL, "https://") + "/api/v1/ws"
	wsHeaders := make(http.Header)
	wsHeaders.Set("Cookie", (&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String())
	wsHeaders.Set("Origin", web.URL)
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: wsHeaders}, http.StatusSwitchingProtocols)
	badOrigin := wsHeaders.Clone()
	badOrigin.Set("Origin", "https://other.example")
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: badOrigin}, http.StatusForbidden)

	trustedAPI := newStage6APIWithOptions(t, server.Options{
		Authenticator:  newProxyAuthenticator(),
		PublicOrigin:   "https://browser.example",
		TrustedProxies: []string{"loopback"},
	})
	proxyIssue := blobRequest(t, http.MethodPost, "https://browser.example"+sessionRoute, proxyAdminHeaders(), nil)
	proxyIssue.RemoteAddr = "127.0.0.1:4555"
	proxyIssue.Header.Set("X-Forwarded-Proto", "https")
	proxyIssue.Header.Set("X-Forwarded-Host", "browser.example")
	proxyResp := recordBlobRequest(trustedAPI, proxyIssue)
	assertBlobSuccess(t, proxyResp)
	proxyCookie := blobResponseCookie(t, proxyResp)
	if !proxyCookie.Secure || !proxyCookie.HttpOnly || proxyCookie.Value == "" {
		t.Fatalf("trusted proxy session cookie attributes invalid: %+v", proxyCookie)
	}

	untrustedIssue := blobRequest(t, http.MethodPost, "https://browser.example"+sessionRoute, proxyAdminHeaders(), nil)
	untrustedIssue.RemoteAddr = "203.0.113.9:4555"
	untrustedIssue.Header.Set("X-Forwarded-Proto", "https")
	untrustedIssue.Header.Set("X-Forwarded-Host", "browser.example")
	untrustedResp := recordBlobRequest(trustedAPI, untrustedIssue)
	assertAPIError(t, untrustedResp.Code, http.StatusForbidden, "FORBIDDEN", untrustedResp.Body.Bytes())

	hostMismatch := blobRequest(t, http.MethodPost, "https://evil.example"+sessionRoute, proxyAdminHeaders(), nil)
	hostMismatch.RemoteAddr = "127.0.0.1:4555"
	mismatchResp := recordBlobRequest(trustedAPI, hostMismatch)
	assertAPIError(t, mismatchResp.Code, http.StatusForbidden, "FORBIDDEN", mismatchResp.Body.Bytes())

	proxyWeb := httptest.NewServer(trustedAPI.handler)
	t.Cleanup(proxyWeb.Close)
	proxyWSURL := "ws://" + strings.TrimPrefix(proxyWeb.URL, "http://") + "/api/v1/ws"
	proxyWSHeaders := make(http.Header)
	for name, value := range proxyAdminHeaders() {
		proxyWSHeaders.Set(name, value)
	}
	proxyWSHeaders.Set("Origin", "https://browser.example")
	proxyWSHeaders.Set("X-Forwarded-Proto", "https")
	proxyWSHeaders.Set("X-Forwarded-Host", "browser.example")
	assertWebSocketStatus(t, proxyWSURL, &websocket.DialOptions{Host: "browser.example", HTTPHeader: proxyWSHeaders}, http.StatusSwitchingProtocols)

	for _, origin := range []string{"https://evil.example", "http://browser.example"} {
		badProxyHeaders := proxyWSHeaders.Clone()
		badProxyHeaders.Set("Origin", origin)
		assertWebSocketStatus(t, proxyWSURL, &websocket.DialOptions{Host: "browser.example", HTTPHeader: badProxyHeaders}, http.StatusForbidden)
	}

	untrustedAPI := newStage6APIWithOptions(t, server.Options{
		Authenticator: newProxyAuthenticator(),
		PublicOrigin:  "https://browser.example",
	})
	untrustedWeb := httptest.NewServer(untrustedAPI.handler)
	t.Cleanup(untrustedWeb.Close)
	untrustedWSURL := "ws://" + strings.TrimPrefix(untrustedWeb.URL, "http://") + "/api/v1/ws"
	assertWebSocketStatus(t, untrustedWSURL, &websocket.DialOptions{Host: "browser.example", HTTPHeader: proxyWSHeaders}, http.StatusForbidden)
}

func TestSession_CustomHeaderAuthOnReadRoutesAndBrowserFallback(t *testing.T) {
	t.Parallel()
	const gatewayHeader = "X-Gateway-Principal"
	auth := authenticatorFunc(func(r *http.Request) (protocol.CallerPrincipal, error) {
		if r.Header.Get(gatewayHeader) != "signed-admin" {
			return protocol.CallerPrincipal{}, errors.New("missing gateway credential")
		}
		return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}, nil
	})
	api := newStage6APIWithOptions(t, server.Options{Authenticator: auth})
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)
	checkBlobWebSocket(t, web, map[string]string{gatewayHeader: "signed-admin"}, nil, "", http.StatusSwitchingProtocols)
	checkBlobWebSocket(t, web, map[string]string{gatewayHeader: "invalid"}, nil, "", http.StatusUnauthorized)
	checkBlobWebSocket(t, web, nil, nil, "", http.StatusUnauthorized)

	authenticated := recordBlobRequest(api, blobRequest(
		t, http.MethodGet, blobURL("absent-fixture"), map[string]string{gatewayHeader: "signed-admin"}, nil,
	))
	assertAPIError(t, authenticated.Code, http.StatusNotFound, "NOT_FOUND", authenticated.Body.Bytes())
	unauthenticated := recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL("absent-fixture"), nil, nil))
	assertAPIError(t, unauthenticated.Code, http.StatusUnauthorized, "UNAUTHORIZED", unauthenticated.Body.Bytes())

	bearerAPI, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, bearerAPI, admin, "/media")
	uploaded := uploadBlobBytes(t, bearerAPI, admin, "/media", "report.pdf", "", []byte(blobPDF))
	cookie := issueBlobSession(t, bearerAPI, admin, false, blobDefaultTTL)
	badCredentials := map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    "user:admin",
		"Authorization":            "Bearer invalid-token",
	}
	strictReq := blobRequest(t, http.MethodGet, blobURL(uploaded.BlobID), badCredentials, nil)
	strictReq.AddCookie(cookie)
	strictResp := recordBlobRequest(bearerAPI, strictReq)
	assertAPIError(t, strictResp.Code, http.StatusUnauthorized, "UNAUTHORIZED", strictResp.Body.Bytes())

	bearerWeb := httptest.NewServer(bearerAPI.handler)
	t.Cleanup(bearerWeb.Close)
	checkBlobWebSocket(t, bearerWeb, badCredentials, cookie, bearerWeb.URL, http.StatusUnauthorized)
}

func TestBlob_UploadMetadataOrderAndMalformedFraming(t *testing.T) {
	t.Parallel()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	data := []byte(blobPDF)
	for _, tc := range []struct {
		name  string
		parts []qc1UploadPart
	}{
		{
			name: "file_title_space_path",
			parts: []qc1UploadPart{
				{field: "file", filename: "recording.pdf", data: data},
				{field: "title", value: "After File"},
				{field: "space_path", value: "/media"},
			},
		},
		{
			name: "space_path_file_title",
			parts: []qc1UploadPart{
				{field: "space_path", value: "/media"},
				{field: "file", filename: "recording.pdf", data: data},
				{field: "title", value: "After File"},
			},
		},
		{
			name: "file_space_path_title",
			parts: []qc1UploadPart{
				{field: "file", filename: "recording.pdf", data: data},
				{field: "space_path", value: "/media"},
				{field: "title", value: "After File"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := qc1Multipart(t, tc.parts...)
			request := blobRequest(t, http.MethodPost, blobRoute, admin, body)
			request.Header.Set("Content-Type", contentType)
			response := recordBlobRequest(api, request)
			assertBlobSuccess(t, response)
			meta := stage6Decode[blob.BlobMeta](t, response.Body.Bytes())
			if meta.SpacePath != "/media" || meta.Title != "After File" || meta.Filename != "recording.pdf" {
				t.Fatalf("upload metadata lost fields: %+v", meta)
			}
		})
	}

	beforeMalformed := blobDiskEntries(t, state)
	const malformedBoundary = "qc1malformedboundary"
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "--%s\r\nContent-Disposition: form-data; name=\"space_path\"\r\n\r\n/media\r\n", malformedBoundary)
	fmt.Fprintf(&raw, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"truncated.pdf\"\r\nContent-Type: application/pdf\r\n\r\n", malformedBoundary)
	raw.Write([]byte("%PDF-1.7\n% distinct malformed fixture\n%%EOF\n"))
	fmt.Fprintf(&raw, "\r\n--%s\r\nContent-Disposition: form-data; name=\"title\"\r\n", malformedBoundary)
	malformed := blobRequest(t, http.MethodPost, blobRoute, admin, &raw)
	malformed.Header.Set("Content-Type", "multipart/form-data; boundary="+malformedBoundary)
	malformedResp := recordBlobRequest(api, malformed)
	assertAPIError(t, malformedResp.Code, http.StatusBadRequest, "INVALID_INPUT", malformedResp.Body.Bytes())
	assertBlobDiskEntries(t, state, beforeMalformed)
}

func TestBlob_GraphPreviewUsesBoundedProjectionWithoutRawState(t *testing.T) {
	t.Parallel()
	pendingObservationMediaValidation(t)
	api, counter := newCountingStage6API(t)
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:projection-fixture"
	stage6Setup(t, api, spacePath)
	mutation := v2FactMutation(spacePath, "obs-projection", "claim-projection", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "证据对象"))
	obs := &mutation.Observations[0]
	obs.Title = "Projected Title"
	obs.BlobID = "projected-blob"
	obs.ExternalURL = "https://example.test/projected"
	obs.MediaCategory = domain.MediaAudio
	obs.Timestamps = []domain.MediaTimestamp{{Label: "Start", OffsetSec: 0}, {Label: "End", OffsetSec: 5}}
	v2ApplyMutation(t, api, admin, spacePath, "projected evidence", mutation, http.StatusOK)

	unrelated := v2FactMutation(spacePath, "obs-unrelated-0", "claim-unrelated-0", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person("person:unrelated-0", "Other"))
	for i := 1; i < 12; i++ {
		extra := v2FactMutation(spacePath, fmt.Sprintf("obs-unrelated-%d", i), fmt.Sprintf("claim-unrelated-%d", i),
			"flagged", domain.PolarityPositive, adminPrincipal, v2Person(fmt.Sprintf("person:unrelated-%d", i), "Other"))
		unrelated.Observations = append(unrelated.Observations, extra.Observations...)
		unrelated.Mentions = append(unrelated.Mentions, extra.Mentions...)
		unrelated.Claims = append(unrelated.Claims, extra.Claims...)
	}
	v2ApplyMutation(t, api, admin, spacePath, "unrelated ledger", unrelated, http.StatusOK)
	before := counter.rawStateCount()
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("graph preview status = %d: %s", status, raw)
	}
	if delta := counter.rawStateCount() - before; delta != 0 {
		t.Fatalf("graph preview issued %d RAW_STATE queries", delta)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-projection" && node.SpacePath == spacePath {
			if node.Title != obs.Title || node.BlobID != obs.BlobID || node.ExternalURL != obs.ExternalURL ||
				node.MediaCategory != obs.MediaCategory || !slices.Equal(node.Timestamps, obs.Timestamps) {
				t.Fatalf("preview media hydration changed fields: %+v", node)
			}
			return
		}
	}
	t.Fatalf("claim's source missing from preview: %s", raw)
}

func TestBlob_GraphPreviewHydratesExactSourceWhenRenderedRootCollides(t *testing.T) {
	t.Parallel()
	pendingObservationMediaValidation(t)
	api := newStage6API(t, nil)
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:collision-fixture"
	stage6Setup(t, api, spacePath)
	mutation := v2FactMutation(spacePath, "interview", "claim-interview", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "证据对象"))
	local := &mutation.Observations[0]
	local.Excerpt = "local interview excerpt"
	local.Title = "Local Interview"
	local.BlobID = "local-blob"
	local.ExternalURL = "https://example.test/local"
	local.MediaCategory = domain.MediaAudio
	local.Timestamps = []domain.MediaTimestamp{{Label: "Local", OffsetSec: 1}}
	literal := domain.Observation{
		ID:            spacePath + "#interview",
		SpacePath:     spacePath,
		SourceID:      "unrelated-source",
		SourceKind:    domain.SourceDirectRecord,
		Excerpt:       "unrelated qualified excerpt",
		Author:        adminPrincipal,
		Title:         "Unrelated Qualified",
		BlobID:        "unrelated-blob",
		ExternalURL:   "https://example.test/unrelated",
		MediaCategory: domain.MediaVideo,
		Timestamps:    []domain.MediaTimestamp{{Label: "Unrelated", OffsetSec: 99}},
	}
	mutation.Observations = append(mutation.Observations, literal)
	v2ApplyMutation(t, api, admin, spacePath, "colliding rendered roots", mutation, http.StatusOK)
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("graph preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-interview" && node.SpacePath == spacePath {
			if node.Excerpt != local.Excerpt || node.Title != local.Title || node.BlobID != local.BlobID ||
				node.ExternalURL != local.ExternalURL || node.MediaCategory != local.MediaCategory ||
				!slices.Equal(node.Timestamps, local.Timestamps) {
				t.Fatalf("preview hydrated unrelated qualified observation: %+v", node)
			}
			return
		}
	}
	t.Fatalf("claim's source missing from preview: %s", raw)
}

func checkBlobMultipartTraversal(t *testing.T) {
	t.Helper()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	before := blobDiskEntries(t, state)
	payload := []byte("%PDF-1.7\n% traversal fixture\n%%EOF\n")
	for _, filename := range []string{"../../escape.pdf", "/etc/passwd"} {
		response := recordBlobRequest(api, blobUploadRequest(t, admin, "/media", filename, "", payload))
		assertBlobSuccess(t, response)
		meta := stage6Decode[blob.BlobMeta](t, response.Body.Bytes())
		if meta.Filename != filepath.Base(filename) || strings.ContainsAny(meta.Filename, `/\`) || strings.Contains(meta.Filename, "..") {
			t.Fatalf("multipart filename %q stored as %q", filename, meta.Filename)
		}
	}
	want := append(slices.Clone(before), fmt.Sprintf("%x", sha256.Sum256(payload)))
	assertBlobDiskEntries(t, state, want)
	for _, escaped := range []string{filepath.Join(state, "escape.pdf"), filepath.Join(filepath.Dir(state), "escape.pdf")} {
		if _, err := os.Stat(escaped); err == nil {
			t.Fatalf("multipart traversal wrote outside blob directory: %s", escaped)
		}
	}
}

type qc1UploadPart struct {
	field, filename, value string
	data                   []byte
}

func qc1Multipart(t *testing.T, parts ...qc1UploadPart) (io.Reader, string) {
	t.Helper()
	body, contentType := qc1MultipartBytes(t, parts...)
	return bytes.NewReader(body), contentType
}

func qc1MultipartBytes(t *testing.T, parts ...qc1UploadPart) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, part := range parts {
		if part.filename != "" {
			partWriter, err := writer.CreateFormFile(part.field, part.filename)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := partWriter.Write(part.data); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := writer.WriteField(part.field, part.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}

func assertWebSocketStatus(t *testing.T, target string, opts *websocket.DialOptions, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, target, opts)
	if conn != nil {
		defer func() { _ = conn.CloseNow() }()
	}
	if response == nil {
		t.Fatalf("WS %s had no handshake response: %v", target, err)
	}
	if response.StatusCode != want {
		t.Fatalf("WS %s got %d, want %d: %v", target, response.StatusCode, want, err)
	}
	if want == http.StatusSwitchingProtocols {
		if conn == nil || err != nil {
			t.Fatalf("WS %s did not upgrade: %v", target, err)
		}
		return
	}
	if conn != nil || err == nil || response.Header.Get("Sec-WebSocket-Accept") != "" {
		t.Fatalf("WS %s rejection (%d) allowed an event channel: %v", target, want, err)
	}
}

func newProxyAuthenticator() server.PrincipalAuthenticator {
	return authenticatorFunc(func(r *http.Request) (protocol.CallerPrincipal, error) {
		if r.Header.Get("Authorization") != "Bearer proxy-token" {
			return protocol.CallerPrincipal{}, errors.New("invalid proxy token")
		}
		return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}, nil
	})
}

func proxyAdminHeaders() map[string]string {
	headers := adminHeaders()
	headers["Authorization"] = "Bearer proxy-token"
	return headers
}

type rawStateCountingInvoker struct {
	inner relay.ActorInvoker
	mu    sync.Mutex
	raw   int
}

func (c *rawStateCountingInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	if method == "QuerySpace" && bytes.Contains(payload, []byte("RAW_STATE")) {
		c.mu.Lock()
		c.raw++
		c.mu.Unlock()
	}
	return c.inner.InvokeActor(ctx, actorType, actorID, method, payload)
}

func (c *rawStateCountingInvoker) rawStateCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw
}

func newCountingStage6API(t *testing.T) (*testAPI, *rawStateCountingInvoker) {
	t.Helper()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(4 * time.Second); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	counter := &rawStateCountingInvoker{inner: cluster.Invoker()}
	srv, err := server.NewServer(counter, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return &testAPI{cluster: cluster, handler: srv.Handler()}, counter
}
