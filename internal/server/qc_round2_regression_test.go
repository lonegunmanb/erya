package server_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func TestQC002_TrustedProxyRewritingBackendHostAllowsBrowserWebSocket(t *testing.T) {
	t.Parallel()
	trustedAPI := newStage6APIWithOptions(t, server.Options{
		Authenticator:  newProxyAuthenticator(),
		PublicOrigin:   "https://browser.example",
		TrustedProxies: []string{"loopback"},
	})
	issue := blobRequest(t, http.MethodPost, "https://browser.example"+sessionRoute, proxyAdminHeaders(), nil)
	issue.RemoteAddr = "127.0.0.1:4555"
	issue.Header.Set("X-Forwarded-Proto", "https")
	issue.Header.Set("X-Forwarded-Host", "browser.example")
	issueResp := recordBlobRequest(trustedAPI, issue)
	assertBlobSuccess(t, issueResp)
	cookie := blobResponseCookie(t, issueResp)
	if !cookie.Secure || !cookie.HttpOnly || cookie.Value == "" {
		t.Fatalf("trusted proxy session cookie attributes invalid: %+v", cookie)
	}

	backend := httptest.NewServer(trustedAPI.handler)
	t.Cleanup(backend.Close)
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	reverseProxy := httputil.NewSingleHostReverseProxy(backendURL)
	originalDirector := reverseProxy.Director
	reverseProxy.Director = func(req *http.Request) {
		originalDirector(req)
		// Simulate a conventional reverse proxy that rewrites Host to the
		// upstream address while preserving the public authority in forwarding headers.
		req.Host = backendURL.Host
	}
	proxy := httptest.NewServer(reverseProxy)
	t.Cleanup(proxy.Close)

	wsURL := "ws://" + strings.TrimPrefix(proxy.URL, "http://") + "/api/v1/ws"
	headers := make(http.Header)
	for name, value := range proxyAdminHeaders() {
		headers.Set(name, value)
	}
	headers.Set("Origin", "https://browser.example")
	headers.Set("X-Forwarded-Proto", "https")
	headers.Set("X-Forwarded-Host", "browser.example")
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{
		Host:       "browser.example",
		HTTPHeader: headers,
	}, http.StatusSwitchingProtocols)

	cookieHeaders := make(http.Header)
	cookieHeaders.Set("Cookie", (&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String())
	cookieHeaders.Set("Origin", "https://browser.example")
	cookieHeaders.Set("X-Forwarded-Proto", "https")
	cookieHeaders.Set("X-Forwarded-Host", "browser.example")
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{
		Host:       "browser.example",
		HTTPHeader: cookieHeaders,
	}, http.StatusSwitchingProtocols)

	for _, origin := range []string{"https://evil.example", "http://browser.example", "https://browser.example:8443"} {
		badHeaders := headers.Clone()
		badHeaders.Set("Origin", origin)
		assertWebSocketStatus(t, wsURL, &websocket.DialOptions{
			Host:       "browser.example",
			HTTPHeader: badHeaders,
		}, http.StatusForbidden)
	}

	badForwarded := headers.Clone()
	badForwarded.Set("X-Forwarded-Host", "evil.example")
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{
		Host:       "browser.example",
		HTTPHeader: badForwarded,
	}, http.StatusForbidden)

	badForwardedProto := headers.Clone()
	badForwardedProto.Set("X-Forwarded-Proto", "ftp")
	assertWebSocketStatus(t, wsURL, &websocket.DialOptions{
		Host:       "browser.example",
		HTTPHeader: badForwardedProto,
	}, http.StatusForbidden)
}

func TestQC011_SecondServerColdPreviewHydratesCommittedMediaWithoutRawState(t *testing.T) {
	t.Parallel()
	api1, _ := newCountingStage6API(t)
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:cold-preview"
	stage6Setup(t, api1, spacePath)
	mutation := v2FactMutation(spacePath, "obs-cold", "claim-cold", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "冷启动证据"))
	obs := &mutation.Observations[0]
	obs.Title = strings.Repeat("标题", 40)
	obs.BlobID = "cold-blob-id"
	obs.ExternalURL = "https://example.test/cold"
	obs.MediaCategory = domain.MediaAudio
	obs.Timestamps = []domain.MediaTimestamp{{Label: "start", OffsetSec: 0}, {Label: "quote", OffsetSec: 9}}
	v2ApplyMutation(t, api1, admin, spacePath, "record cold media", mutation, http.StatusOK)

	counter2 := &rawStateCountingInvoker{inner: api1.cluster.Invoker()}
	srv2, err := server.NewServer(counter2, server.Options{EventPollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	api2 := &testAPI{cluster: api1.cluster, handler: srv2.Handler()}
	status, raw := api2.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("second server cold preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-cold" && node.SpacePath == spacePath {
			if node.Title != obs.Title || node.BlobID != obs.BlobID || node.ExternalURL != obs.ExternalURL ||
				node.MediaCategory != obs.MediaCategory || !slices.Equal(node.Timestamps, obs.Timestamps) {
				t.Fatalf("cold preview lost observation media: %+v", node)
			}
			if got := counter2.rawStateCount(); got != 0 {
				t.Fatalf("cold preview issued %d RAW_STATE reads, want 0", got)
			}
			return
		}
	}
	t.Fatalf("cold preview missing claim source: %s", raw)
}

func TestQC012_ReplayAndPendingReviewPreserveAuthoritativeMedia(t *testing.T) {
	t.Parallel()
	t.Run("idempotent_replay_keeps_original_media", func(t *testing.T) {
		t.Parallel()
		api := newStage6API(t, nil)
		admin := adminHeaders()
		const spacePath, entityID = "/media", "person:replay-media"
		stage6Setup(t, api, spacePath)
		mutation := v2FactMutation(spacePath, "obs-replay", "claim-replay", "flagged", domain.PolarityPositive,
			adminPrincipal, v2Person(entityID, "重放证据"))
		obs := &mutation.Observations[0]
		obs.Title = "Original title"
		obs.BlobID = "blob-original"
		obs.ExternalURL = "https://example.test/original"
		obs.MediaCategory = domain.MediaAudio
		obs.Timestamps = []domain.MediaTimestamp{{Label: "original", OffsetSec: 3}}
		v2ApplyMutation(t, api, admin, spacePath, "record original media", mutation, http.StatusOK)

		replay := mutation
		replayObs := &replay.Observations[0]
		replayObs.Title = "Replayed title"
		replayObs.BlobID = "blob-replayed"
		replayObs.ExternalURL = "https://example.test/replayed"
		replayObs.MediaCategory = domain.MediaVideo
		replayObs.Timestamps = []domain.MediaTimestamp{{Label: "replayed", OffsetSec: 99}}
		v2ApplyMutation(t, api, admin, spacePath, "replay with altered media", replay, http.StatusOK)

		status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
		if status != http.StatusOK {
			t.Fatalf("preview status = %d: %s", status, raw)
		}
		preview := stage6Decode[domain.GraphPreviewResp](t, raw)
		for _, node := range preview.Observations {
			if node.ClaimID == "claim-replay" && node.SpacePath == spacePath {
				if node.Title != "Original title" || node.BlobID != "blob-original" ||
					node.ExternalURL != "https://example.test/original" || node.MediaCategory != domain.MediaAudio ||
					!slices.Equal(node.Timestamps, []domain.MediaTimestamp{{Label: "original", OffsetSec: 3}}) {
					t.Fatalf("replay replaced authoritative media: %+v", node)
				}
				return
			}
		}
		t.Fatalf("replay preview missing claim source: %s", raw)
	})

	t.Run("pending_review_media_hydrates_only_after_approval", func(t *testing.T) {
		t.Parallel()
		api := newStage6API(t, nil)
		admin := adminHeaders()
		const spacePath, entityID = "/media", "person:pending-media"
		stage6Setup(t, api, spacePath)
		grantTestPermission(t, api, admin, spacePath, "user:alice", 3)
		v2Call(t, api, http.MethodPut, "/api/v1/spaces/visibility", admin, map[string]any{
			"space_path": spacePath, "package_visibility": "PUBLIC", "default_object_visibility": "PUBLIC",
		}, http.StatusOK)
		aliceHeaders := headersFor(protocol.PrincipalUser, "user:alice")
		alice := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:alice"}
		mutation := v2FactMutation(spacePath, "obs-pending-media", "claim-pending-media", "flagged", domain.PolarityPositive,
			alice, v2Person(entityID, "待审证据"))
		obs := &mutation.Observations[0]
		obs.Title = "Pending title"
		obs.BlobID = "pending-blob"
		obs.ExternalURL = "https://example.test/pending"
		obs.MediaCategory = domain.MediaImage
		obs.Timestamps = []domain.MediaTimestamp{{Label: "pending", OffsetSec: 1}}
		pending := mustApplyMutation(t, api, aliceHeaders, map[string]any{
			"space_path": spacePath,
			"summary":    "propose pending media",
			"mutation":   mutation,
		}, http.StatusAccepted)
		if pending.Result.Outcome != domain.OutcomeQueuedForReview || pending.Result.Pending == nil {
			t.Fatalf("expected pending review, got %+v", pending.Result)
		}

		status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
		if status == http.StatusOK {
			pendingPreview := stage6Decode[domain.GraphPreviewResp](t, raw)
			for _, node := range pendingPreview.Observations {
				if node.ClaimID != "claim-pending-media" || node.SpacePath != spacePath {
					continue
				}
				if node.Title != "" || node.BlobID != "" || node.ExternalURL != "" ||
					node.MediaCategory != "" || len(node.Timestamps) != 0 {
					t.Fatalf("unapproved pending media reached preview: %+v", node)
				}
			}
		} else if status != http.StatusNotFound {
			t.Fatalf("pending preview status = %d: %s", status, raw)
		}

		reviewPath := "/api/v1/spaces/pending/" + url.PathEscape(pending.Result.Pending.ID) + "/review"
		status, raw = api.do(t, http.MethodPost, reviewPath, admin, map[string]any{
			"space_path": spacePath, "approve": true, "comment": "checked media",
		})
		if status != http.StatusOK {
			t.Fatalf("review status = %d: %s", status, raw)
		}
		approvedRaw := raw
		approved := stage6Decode[space.ReviewPendingResp](t, raw)
		if !approved.Accepted || approved.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("review response = %+v, want accepted committed (raw %s)", approved, raw)
		}
		waitEventsOutboxDrained(t, api)

		status, raw = api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
		if status != http.StatusOK {
			t.Fatalf("approved preview status = %d (review %s): %s", status, approvedRaw, raw)
		}
		approvedPreview := stage6Decode[domain.GraphPreviewResp](t, raw)
		for _, node := range approvedPreview.Observations {
			if node.ClaimID == "claim-pending-media" && node.SpacePath == spacePath {
				if node.Title != obs.Title || node.BlobID != obs.BlobID ||
					node.ExternalURL != obs.ExternalURL || node.MediaCategory != obs.MediaCategory ||
					!slices.Equal(node.Timestamps, obs.Timestamps) {
					t.Fatalf("approved preview lost media: %+v", node)
				}
				return
			}
		}
		t.Fatalf("approved preview missing pending claim source: %s", raw)
	})
}

func TestQC022_UploadStagesUnderConfiguredStateDirWhenSystemTempUnavailable(t *testing.T) {
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	missingTemp := filepath.Join(t.TempDir(), "missing", "temp")
	t.Setenv("TMPDIR", missingTemp)
	t.Setenv("TMP", missingTemp)
	t.Setenv("TEMP", missingTemp)

	uploaded := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "Staged under state", []byte(blobPDF))
	if uploaded.ContentType != "application/pdf" || uploaded.MediaCategory != domain.MediaDocument {
		t.Fatalf("upload metadata = %+v", uploaded)
	}
	wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(blobPDF)))
	wantEntries := []string{wantHash}
	if got := blobDiskEntries(t, state); !slices.Equal(got, wantEntries) {
		t.Fatalf("blob entries after upload = %v, want %v", got, wantEntries)
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("space_path", "/media"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "truncated.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(blobPDF)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw := body.Bytes()
	truncated := append([]byte(nil), raw[:len(raw)-5]...)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, blobRoute, bytes.NewReader(truncated))
	request.Header.Set("Content-Type", writer.FormDataContentType())
	for name, value := range admin {
		request.Header.Set(name, value)
	}
	response := recordBlobRequest(api, request)
	assertBlobStatus(t, response, http.StatusBadRequest)
	if got := blobDiskEntries(t, state); !slices.Equal(got, wantEntries) {
		t.Fatalf("blob entries after malformed upload = %v, want %v (staging residue left?)", got, wantEntries)
	}
}

func TestQC005_PaddedClosingDelimiterAndEpilogueAccepted(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	const boundary = "qc5paddedboundary"
	var body bytes.Buffer
	fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"space_path\"\r\n\r\n/media\r\n", boundary)
	fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nPadded Close\r\n", boundary)
	fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"padded.pdf\"\r\nContent-Type: application/pdf\r\n\r\n", boundary)
	body.Write([]byte(blobPDF))
	fmt.Fprintf(&body, "\r\n--%s-- \t \r\nepilogue ignored\r\n", boundary)
	request := blobRequest(t, http.MethodPost, blobRoute, admin, &body)
	request.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	response := recordBlobRequest(api, request)
	assertBlobSuccess(t, response)
	meta := stage6Decode[blob.BlobMeta](t, response.Body.Bytes())
	if meta.Title != "Padded Close" || meta.Filename != "padded.pdf" || meta.SpacePath != "/media" {
		t.Fatalf("padded closing delimiter upload metadata = %+v", meta)
	}
}
