package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

const (
	blobRoute       = "/api/v1/blobs"
	sessionRoute    = "/api/v1/auth/session"
	blobTestToken   = "slice043-fixture-token"
	blobPDF         = "%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n"
	blobWAV         = "RIFF\x28\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x40\x1f\x00\x00\x01\x00\x08\x00data\x04\x00\x00\x00\x81\x82\x83\x84"
	blobDefaultTTL  = 8 * time.Hour
	blobContentType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
)

func TestSessionCookie_AuthorizesBrowserWSAndBlobRange_NotMutations(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	wav := uploadBlobBytes(t, api, admin, "/media", "sound.wav", "Interview", []byte(blobWAV))
	cookie := issueBlobSession(t, api, admin, false, blobDefaultTTL)
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusSwitchingProtocols)
	checkBlobWebSocket(t, web, admin, nil, "", http.StatusSwitchingProtocols)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, blobURL(wav.BlobID), nil)
	request.AddCookie(cookie)
	request.Header.Set("Range", "bytes=0-15")
	response := recordBlobRequest(api, request)
	assertBlobStatus(t, response, http.StatusPartialContent)
	if want := fmt.Sprintf("bytes 0-15/%d", len(blobWAV)); response.Header().Get("Content-Range") != want {
		t.Fatalf("Content-Range = %q, want %q", response.Header().Get("Content-Range"), want)
	}
	if response.Body.String() != blobWAV[:16] || !strings.HasPrefix(response.Header().Get("Content-Type"), "audio/") {
		t.Fatalf("audio range = %q, content type = %q", response.Body.String(), response.Header().Get("Content-Type"))
	}
	assertBlobSecurityHeaders(t, response)
	if strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("audio range forced a download")
	}
	requireBlobCookieWriteDenied(t, api, cookie, http.MethodPost, "/api/v1/spaces/mutations", strings.NewReader("{}"), "application/json")
}

func TestSession_IssuanceRequiresHeadersAndHonorsSecureTTL(t *testing.T) {
	t.Parallel()
	const ttl = 25 * time.Minute
	api, _ := newBlobSessionAPI(t, ttl)
	for _, principalOnly := range []bool{false, true} {
		headers := map[string]string{"Authorization": "Bearer " + blobTestToken}
		if principalOnly {
			headers = adminHeaders()
		}
		request := blobRequest(t, http.MethodPost, sessionRoute, headers, nil)
		response := recordBlobRequest(api, request)
		assertAPIError(t, response.Code, http.StatusUnauthorized, "UNAUTHORIZED", response.Body.Bytes())
		if response.Header().Get("Set-Cookie") != "" {
			t.Fatal("failed authentication issued a session")
		}
	}
	issueBlobSession(t, api, blobHeaders("user:admin"), true, ttl)
}

func TestSession_ExpiryRejectsPreviouslyAuthorizedCookie(t *testing.T) {
	t.Parallel()
	const ttl = 2 * time.Second
	api, _ := newBlobSessionAPI(t, ttl)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	asset := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "", []byte(blobPDF))
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)
	cookie := issueBlobSession(t, api, admin, false, ttl)
	// Start at receipt so the full configured lifetime has elapsed before retrying.
	expiry := time.NewTimer(ttl)
	defer expiry.Stop()
	assertBlobDownload(t, fetchBlobWithCookie(t, api, asset.BlobID, cookie), []byte(blobPDF), "application/pdf", "report.pdf", true)
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusSwitchingProtocols)
	select {
	case <-expiry.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	// Send the original cookie explicitly to exercise server side expiry.
	denied := fetchBlobWithCookie(t, api, asset.BlobID, cookie)
	assertAPIError(t, denied.Code, http.StatusUnauthorized, "UNAUTHORIZED", denied.Body.Bytes())
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusUnauthorized)
}

func TestBlob_OOXMLMP4PDFUploadMetaDownloadAndCLI(t *testing.T) {
	t.Parallel()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/documents")
	before := blobDiskEntries(t, state)
	var pngFixture bytes.Buffer
	if err := png.Encode(&pngFixture, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, tc := range []struct {
		filename, contentType, category string
		data                            []byte
		attachment                      bool
	}{
		{"evidence.docx", blobContentType, domain.MediaDocument, blobZIP(t, true), true},
		{"evidence.mp4", "video/mp4", domain.MediaVideo, []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp42"), false},
		{"evidence.pdf", "application/pdf", domain.MediaDocument, []byte(blobPDF), true},
		{"evidence.png", "image/png", domain.MediaImage, pngFixture.Bytes(), true},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			const title = "资料与证据"
			uploaded := uploadBlobBytes(t, api, admin, "/documents", tc.filename, title, tc.data)
			if uploaded.SpacePath != "/documents" || uploaded.Filename != tc.filename || uploaded.Title != title ||
				uploaded.ContentType != tc.contentType || uploaded.MediaCategory != tc.category || uploaded.SizeBytes != int64(len(tc.data)) {
				t.Fatalf("upload metadata = %+v", uploaded)
			}
			path := blobURL(uploaded.BlobID)
			metaResp := recordBlobRequest(api, blobRequest(t, http.MethodGet, path+"/meta", admin, nil))
			assertBlobStatus(t, metaResp, http.StatusOK)
			got := stage6Decode[blob.BlobMeta](t, metaResp.Body.Bytes())
			if got != uploaded {
				t.Fatalf("metadata GET changed upload: got %+v, uploaded %+v", got, uploaded)
			}
			download := recordBlobRequest(api, blobRequest(t, http.MethodGet, path, admin, nil))
			assertBlobDownload(t, download, tc.data, tc.contentType, tc.filename, tc.attachment)
			// The wire round trip through all three CLI commands runs in TestBlobCLI_UploadMetaDownload.
			uploadBlobBytes(t, api, admin, "/documents", "copy-"+tc.filename, "Duplicate", tc.data)
			hashes = append(hashes, fmt.Sprintf("%x", sha256.Sum256(tc.data)))
		})
	}
	assertBlobDiskEntries(t, state, append(before, hashes...))
}

func TestBlob_OversizedOrInvalidRange_Returns413Or416(t *testing.T) {
	t.Parallel()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	grantTestPermission(t, api, admin, "/media", "user:bob", int(domain.PermRead))
	data := []byte(blobPDF)
	existing := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "", data)
	before := blobDiskEntries(t, state)
	for _, tc := range []struct {
		name, caller string
		limit        int
	}{
		{"writer_50_mib", "user:admin", 50 << 20},
		{"pr_author_10_mib", "user:bob", 10 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const remainingMargin = 1 << 20
			padding := &blobHTTPPadding{remaining: tc.limit + remainingMargin - len(blobPDF)}
			body, contentType := blobMultipart(t, "/media", "too-large.pdf", "", io.MultiReader(strings.NewReader(blobPDF), padding))
			request := blobRequest(t, http.MethodPost, blobRoute, blobHeaders(tc.caller), body)
			request.Header.Set("Content-Type", contentType)
			request.ContentLength = -1
			assertBlobStatus(t, recordBlobRequest(api, request), http.StatusRequestEntityTooLarge)
			if padding.remaining < remainingMargin-(64<<10) {
				t.Errorf("upload read %d bytes past its payload quota", remainingMargin-padding.remaining)
			}
			assertBlobDiskEntries(t, state, before)
		})
	}
	for _, rangeHeader := range []string{fmt.Sprintf("bytes=%d-", len(data)), "bytes=9-2", "bytes=invalid"} {
		t.Run(rangeHeader, func(t *testing.T) {
			request := blobRequest(t, http.MethodGet, blobURL(existing.BlobID), admin, nil)
			request.Header.Set("Range", rangeHeader)
			response := recordBlobRequest(api, request)
			assertBlobStatus(t, response, http.StatusRequestedRangeNotSatisfiable)
			assertBlobSecurityHeaders(t, response)
			if rangeHeader == fmt.Sprintf("bytes=%d-", len(data)) {
				if want := fmt.Sprintf("bytes */%d", len(data)); response.Header().Get("Content-Range") != want {
					t.Errorf("Content-Range = %q, want %q", response.Header().Get("Content-Range"), want)
				}
			}
			if bytes.Contains(response.Body.Bytes(), data) {
				t.Fatal("invalid range returned blob bytes")
			}
		})
	}
}

func TestSession_DeleteInvalidatesCookieImmediately(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	uploaded := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "", []byte(blobPDF))
	cookie := issueBlobSession(t, api, admin, false, blobDefaultTTL)
	other := issueBlobSession(t, api, admin, false, blobDefaultTTL)
	if cookie.Value == other.Value {
		t.Fatal("independently issued sessions have the same token")
	}
	assertBlobStatus(t, fetchBlobWithCookie(t, api, uploaded.BlobID, cookie), http.StatusOK)
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusSwitchingProtocols)

	requireBlobCookieWriteDenied(t, api, cookie, http.MethodDelete, sessionRoute, nil, "")
	assertBlobStatus(t, fetchBlobWithCookie(t, api, uploaded.BlobID, cookie), http.StatusOK)

	logout := blobRequest(t, http.MethodDelete, sessionRoute, admin, nil)
	logout.AddCookie(cookie)
	response := recordBlobRequest(api, logout)
	assertBlobSuccess(t, response)
	cleared := blobResponseCookie(t, response)
	if cleared.Name != cookie.Name || cleared.Path != cookie.Path || cleared.Value != "" ||
		(cleared.MaxAge >= 0 && (cleared.Expires.IsZero() || !cleared.Expires.Before(time.Now()))) {
		t.Fatalf("logout cookie did not clear the issued cookie: %+v", cleared)
	}
	denied := fetchBlobWithCookie(t, api, uploaded.BlobID, cookie)
	assertAPIError(t, denied.Code, http.StatusUnauthorized, "UNAUTHORIZED", denied.Body.Bytes())
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusUnauthorized)
	assertBlobStatus(t, fetchBlobWithCookie(t, api, uploaded.BlobID, other), http.StatusOK)
}

func TestBlobSession_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"cswsh_cross_origin_ws_with_valid_cookie_rejected", rejectBlobCrossOrigin},
		{"cookie_never_authenticates_mutating_endpoints", rejectBlobCookieMutations},
		{"xss_html_svg_spoofed_as_pdf_or_zip_blocked", rejectBlobSpoofs},
		{"vault_fence_and_dedup_isolation_404", checkBlobVaultIsolation},
		{"observation_external_url_scheme_and_host_allowlist", checkObservationURLAllowlist},
		{"pr_author_and_read_only_agent_upload_boundary", checkBlobUploadPermissions},
		{"archived_space_hides_existing_attachment", checkArchivedBlobSpace},
		{"filename_path_traversal_neutralized_via_openroot", checkBlobMultipartTraversal},
	} {
		t.Run(tc.name, tc.run)
	}
}

func rejectBlobCrossOrigin(t *testing.T) {
	t.Helper()
	api, _ := newBlobSessionAPI(t, 0)
	cookie := issueBlobSession(t, api, blobHeaders("user:admin"), false, blobDefaultTTL)
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)
	checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusSwitchingProtocols)
	for _, origin := range []string{"https://other.example", "https" + strings.TrimPrefix(web.URL, "http"), "http://127.0.0.1:1", "null"} {
		checkBlobWebSocket(t, web, nil, cookie, origin, http.StatusForbidden)
	}
}

func rejectBlobCookieMutations(t *testing.T) {
	t.Helper()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	cookie := issueBlobSession(t, api, admin, false, blobDefaultTTL)
	asset := uploadBlobBytes(t, api, admin, "/media", "report.pdf", "", []byte(blobPDF))
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/spaces/mutations"},
		{http.MethodPost, "/api/v1/entities/move"},
		{http.MethodPut, "/api/v1/spaces/mode"},
		{http.MethodPost, sessionRoute},
		{http.MethodGet, "/api/v1/catalog"},
		{http.MethodGet, blobURL(asset.BlobID) + "/meta"},
	} {
		requireBlobCookieWriteDenied(t, api, cookie, endpoint.method, endpoint.path, strings.NewReader("{}"), "application/json")
	}
	body, contentType := blobMultipart(t, "/media", "valid.pdf", "", strings.NewReader(blobPDF))
	requireBlobCookieWriteDenied(t, api, cookie, http.MethodPost, blobRoute, body, contentType)
}

func rejectBlobSpoofs(t *testing.T) {
	t.Helper()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	before := blobDiskEntries(t, state)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"html.pdf", []byte("<!DOCTYPE html><title>fixture</title>")},
		{"drawing.pdf", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		{"archive.docx", blobZIP(t, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := recordBlobRequest(api, blobUploadRequest(t, admin, "/media", tc.name, "", tc.data))
			assertBlobStatus(t, response, http.StatusBadRequest)
			assertBlobDiskEntries(t, state, before)
		})
	}
}

func checkBlobVaultIsolation(t *testing.T) {
	t.Helper()
	api, state := newBlobSessionAPI(t, 0)
	admin, bob := blobHeaders("user:admin"), blobHeaders("user:bob")
	createTestSpaces(t, api, admin, "/vault", "/public")
	grantTestPermission(t, api, admin, "/", "user:bob", int(domain.PermRead))
	setTestVaultFence(t, api, admin, "/vault", true)
	grantTestPermission(t, api, admin, "/vault", "user:admin", int(domain.PermAll))
	before := blobDiskEntries(t, state)
	data := []byte(blobPDF)
	public := uploadBlobBytes(t, api, admin, "/public", "public.pdf", "", data)
	vault := uploadBlobBytes(t, api, admin, "/vault", "vault.pdf", "Vault fixture", data)
	if public.BlobID == vault.BlobID {
		t.Fatalf("public and vault uploads share attachment ID %q", public.BlobID)
	}
	assertBlobDiskEntries(t, state, append(before, fmt.Sprintf("%x", sha256.Sum256(data))))
	assertBlobDownload(t, recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(public.BlobID), bob, nil)), data, "application/pdf", "public.pdf", true)
	assertBlobDownload(t, recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(vault.BlobID), admin, nil)), data, "application/pdf", "vault.pdf", true)
	bobCookie := issueBlobSession(t, api, bob, false, blobDefaultTTL)
	publicRequest := blobRequest(t, http.MethodGet, blobURL(public.BlobID), nil, nil)
	publicRequest.AddCookie(bobCookie)
	assertBlobStatus(t, recordBlobRequest(api, publicRequest), http.StatusOK)
	vaultRequest := blobRequest(t, http.MethodGet, blobURL(vault.BlobID), nil, nil)
	vaultRequest.AddCookie(bobCookie)
	cookieDenied := recordBlobRequest(api, vaultRequest)
	assertAPIError(t, cookieDenied.Code, http.StatusNotFound, "NOT_FOUND", cookieDenied.Body.Bytes())
	for _, suffix := range []string{"", "/meta"} {
		request := blobRequest(t, http.MethodGet, blobURL(vault.BlobID)+suffix, bob, nil)
		request.Header.Set("Range", "bytes=0-15")
		denied := recordBlobRequest(api, request)
		assertAPIError(t, denied.Code, http.StatusNotFound, "NOT_FOUND", denied.Body.Bytes())
		missing := recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL("absent-fixture-id")+suffix, bob, nil))
		assertAPIError(t, missing.Code, http.StatusNotFound, "NOT_FOUND", missing.Body.Bytes())
		if denied.Body.String() != missing.Body.String() || denied.Header().Get("Content-Range") != "" ||
			denied.Header().Get("Content-Disposition") != "" {
			t.Fatalf("denied %s revealed vault attachment metadata: %v %s", suffix, denied.Header(), denied.Body.String())
		}
		assertBlobSecurityHeaders(t, denied)
		assertBlobSecurityHeaders(t, missing)
	}
}

func checkArchivedBlobSpace(t *testing.T) {
	t.Helper()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	const path = "/archive-fixture"
	createTestSpaces(t, api, admin, path)
	uploaded := uploadBlobBytes(t, api, admin, path, "archive.pdf", "", []byte(blobPDF))
	assertBlobStatus(t, recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(uploaded.BlobID), admin, nil)), http.StatusOK)
	waitEventsOutboxDrained(t, api)
	// Seed the archived catalog state without depending on the Slice 045 archive route.
	state := api.cluster.Catalog().GetStateManager()
	var env actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := state.Get(t.Context(), actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatal(err)
	}
	node := env.Domain.State.Spaces[path]
	node.Archived = true
	env.Domain.State.Spaces[path] = node
	if err := state.Set(t.Context(), actorrt.KeyActorEnvelope, env); err != nil {
		t.Fatal(err)
	}
	if err := state.Save(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/meta"} {
		response := recordBlobRequest(api, blobRequest(t, http.MethodGet, blobURL(uploaded.BlobID)+suffix, admin, nil))
		assertAPIError(t, response.Code, http.StatusNotFound, "NOT_FOUND", response.Body.Bytes())
	}
}

func TestBlob_ObservationMediaMetadataReachesGraphPreview(t *testing.T) {
	t.Parallel()
	pendingObservationMediaValidation(t)
	api := newStage6API(t, nil)
	admin := adminHeaders()
	const spacePath, entityID = "/media", "person:media-fixture"
	stage6Setup(t, api, spacePath)
	mutation := v2FactMutation(spacePath, "obs-media", "claim-media", "flagged", domain.PolarityPositive,
		adminPrincipal, v2Person(entityID, "证据对象"))
	obs := &mutation.Observations[0]
	obs.Title = strings.Repeat("长标题", 80)
	obs.BlobID = "attachment-fixture-id"
	obs.ExternalURL = "https://example.test/recording"
	obs.MediaCategory = domain.MediaAudio
	obs.Timestamps = []domain.MediaTimestamp{{Label: "开始", OffsetSec: 0}, {Label: "Interview", OffsetSec: 12}}
	v2ApplyMutation(t, api, admin, spacePath, "recorded evidence", mutation, http.StatusOK)
	status, raw := api.do(t, http.MethodPost, "/api/v1/entities/preview", admin, domain.GraphPreviewReq{EntityID: entityID})
	if status != http.StatusOK {
		t.Fatalf("graph preview status = %d: %s", status, raw)
	}
	preview := stage6Decode[domain.GraphPreviewResp](t, raw)
	for _, node := range preview.Observations {
		if node.ClaimID == "claim-media" && node.SpacePath == spacePath {
			if node.Title != obs.Title || node.BlobID != obs.BlobID || node.ExternalURL != obs.ExternalURL ||
				node.MediaCategory != obs.MediaCategory || !slices.Equal(node.Timestamps, obs.Timestamps) {
				t.Fatalf("preview changed observation media metadata: %+v", node)
			}
			return
		}
	}
	t.Fatalf("claim's source missing from preview: %s", raw)
}

func checkObservationURLAllowlist(t *testing.T) {
	t.Helper()
	pendingObservationMediaValidation(t)
	api := newStage6API(t, nil)
	const spacePath = "/media"
	createTestSpaces(t, api, adminHeaders(), spacePath)
	for _, tc := range []struct {
		name, externalURL string
		valid             bool
	}{
		{"omitted", "", true},
		{"http", "http://example.test/archive", true},
		{"https", "https://example.test/资料?q=1#record", true},
		{"javascript", "javascript:void(0)", false},
		{"data", "data:text/plain,fixture", false},
		{"file", "file:///fixture.txt", false},
		{"relative", "/local", false},
		{"hostless", "https:///path", false},
		{"invalid_escape", "https://example.test/%ZZ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := domain.Observation{
				ID: "url-" + tc.name, SpacePath: spacePath, SourceID: "source", SourceKind: domain.SourceDirectRecord,
				Excerpt: "Referenced evidence", Author: adminPrincipal, ExternalURL: tc.externalURL,
			}
			t.Run("append", func(t *testing.T) {
				checkObservationURLAppend(t, obs, tc.valid)
			})
			t.Run("mutation", func(t *testing.T) {
				checkObservationURLMutation(t, api, obs, tc.valid)
			})
		})
	}
}

func checkObservationURLAppend(t *testing.T, obs domain.Observation, valid bool) {
	t.Helper()
	ledger := domain.NewSpaceLedger()
	next, err := domain.AppendObservation(ledger, obs)
	if valid {
		if got, ok := next.Observations[obs.ID]; err != nil || !ok || got.ExternalURL != obs.ExternalURL {
			t.Fatalf("valid link %q did not reach the ledger: %+v, %v", obs.ExternalURL, got, err)
		}
		return
	}
	if !errors.Is(err, domain.ErrInvalidObservation) || len(next.Observations) != 0 || len(ledger.Observations) != 0 {
		t.Fatalf("invalid link %q wrote evidence: next=%v err=%v", obs.ExternalURL, next.Observations, err)
	}
}

func checkObservationURLMutation(t *testing.T, api *testAPI, obs domain.Observation, valid bool) {
	t.Helper()
	admin := adminHeaders()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces/mutations", admin, map[string]any{
		"space_path": obs.SpacePath, "summary": "record linked evidence",
		"mutation": domain.WriteMutation{Observations: []domain.Observation{obs}},
	})
	state := mustQuerySpace(t, api, admin, map[string]any{"space_path": obs.SpacePath, "kind": "RAW_STATE"}).State
	got, exists := state.Ledger.Observations[obs.ID]
	if valid {
		if status != http.StatusOK || !exists || got.ExternalURL != obs.ExternalURL {
			t.Fatalf("valid link %q did not commit: status=%d, observation=%+v, response=%s", obs.ExternalURL, status, got, raw)
		}
		return
	}
	if exists {
		t.Errorf("rejected observation %q was committed with URL %q", obs.ID, got.ExternalURL)
	}
	assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
}

func pendingObservationMediaValidation(t *testing.T) {
	t.Helper()
}

func checkBlobUploadPermissions(t *testing.T) {
	t.Helper()
	api, state := newBlobSessionAPI(t, 0)
	admin, bob := blobHeaders("user:admin"), blobHeaders("user:bob")
	const path = "/media"
	createTestSpaces(t, api, admin, path)
	grantTestPermission(t, api, admin, path, "user:bob", int(domain.PermRead))
	grantTestPermission(t, api, admin, path, "user:alice", int(domain.PermRead|domain.PermWrite))
	staged := uploadBlobBytes(t, api, bob, path, "pr-source.pdf", "", []byte(blobPDF))
	if staged.SpacePath != path {
		t.Fatalf("staged evidence scope = %q", staged.SpacePath)
	}
	setMode := func(mode domain.AgentMode) {
		t.Helper()
		mustAPICommand(t, api, http.MethodPut, "/api/v1/spaces/mode", admin,
			map[string]any{"space_path": path, "explicit_mode": mode}, http.StatusOK)
	}
	mustAPICommand(t, api, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{"agent_id": spaceTestAgentID, "max_perm": int(domain.PermAll), "allowed_prefixes": []string{path}}, http.StatusOK)
	agent := agentHeaders(spaceTestBatchID)
	agent["Authorization"] = "Bearer " + blobTestToken
	setMode(domain.AgentModeAutopilot)
	uploaded := uploadBlobBytes(t, api, agent, path, "agent-source.pdf", "", []byte(blobPDF))
	if uploaded.SpacePath != path {
		t.Fatalf("agent evidence scope = %q", uploaded.SpacePath)
	}

	before := blobDiskEntries(t, state)
	assertBlobUploadForbidden(t, api, path, blobHeaders("user:no-directory-grant"), "% no directory grant")
	assertBlobDiskEntries(t, state, before)
	setMode(domain.AgentModeReadOnly)
	assertBlobUploadForbidden(t, api, path, agent, "% read only agent")
	assertBlobDiskEntries(t, state, before)
}

func assertBlobUploadForbidden(t *testing.T, api *testAPI, path string, headers map[string]string, pdfComment string) {
	t.Helper()
	// Give each denied request distinct, valid PDF bytes so dedup cannot hide a write.
	data := []byte(strings.Replace(blobPDF, "\n", "\n"+pdfComment+"\n", 1))
	response := recordBlobRequest(api, blobUploadRequest(t, headers, path, "denied.pdf", "", data))
	assertBlobStatus(t, response, http.StatusForbidden)
}

func newBlobSessionAPI(t *testing.T, ttl time.Duration) (*testAPI, string) {
	t.Helper()
	state := t.TempDir()
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	opts := server.Options{Authenticator: cli.NewBearerTokenAuthenticator(blobTestToken)}
	// Replace this adapter with typed assignments once Slice 043 adds the options.
	setBlobSessionOption(t, &opts, "BlobStore", store)
	if ttl > 0 {
		setBlobSessionOption(t, &opts, "SessionTTL", ttl)
	}
	return newStage6APIWithOptions(t, opts), state
}

func setBlobSessionOption(t *testing.T, opts *server.Options, name string, value any) {
	t.Helper()
	field := reflect.ValueOf(opts).Elem().FieldByName(name)
	arg := reflect.ValueOf(value)
	if !field.IsValid() || !field.CanSet() || !arg.Type().AssignableTo(field.Type()) {
		t.Fatalf("connect Slice 043 test setup to server.Options.%s (%T)", name, value)
	}
	field.Set(arg)
}

func blobHeaders(identity string) map[string]string {
	headers := headersFor(protocol.PrincipalUser, identity)
	headers["Authorization"] = "Bearer " + blobTestToken
	return headers
}

func blobURL(id string) string { return blobRoute + "/" + url.PathEscape(id) }

func blobRequest(t *testing.T, method, path string, headers map[string]string, body io.Reader) *http.Request {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, path, body)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

func recordBlobRequest(api *testAPI, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response
}

func fetchBlobWithCookie(t *testing.T, api *testAPI, blobID string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := blobRequest(t, http.MethodGet, blobURL(blobID), nil, nil)
	request.AddCookie(cookie)
	return recordBlobRequest(api, request)
}

func assertBlobStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status = %d, want %d: %.512s", response.Code, want, response.Body.Bytes())
	}
}

func assertBlobSuccess(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code < 200 || response.Code >= 300 {
		t.Fatalf("status = %d, want 2xx: %.512s", response.Code, response.Body.Bytes())
	}
}

func issueBlobSession(t *testing.T, api *testAPI, headers map[string]string, secure bool, ttl time.Duration) *http.Cookie {
	t.Helper()
	path := sessionRoute
	if secure {
		path = "https://browser.example" + sessionRoute
	}
	request := blobRequest(t, http.MethodPost, path, headers, nil)
	before := time.Now()
	response := recordBlobRequest(api, request)
	after := time.Now()
	assertBlobSuccess(t, response)
	cookie := blobResponseCookie(t, response)
	if cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/api/v1" ||
		cookie.Secure != secure || cookie.Domain != "" {
		t.Fatalf("bad session cookie attributes (HTTP only=%t, SameSite=%v, Path=%q, Secure=%t, Domain=%q)",
			cookie.HttpOnly, cookie.SameSite, cookie.Path, cookie.Secure, cookie.Domain)
	}
	if strings.Contains(response.Body.String(), cookie.Value) {
		t.Fatal("session token appeared in the response body")
	}
	expires := stage6Decode[server.SessionResp](t, response.Body.Bytes()).ExpiresAt
	if expires.Before(before.Add(ttl-time.Second)) || expires.After(after.Add(ttl+time.Second)) {
		t.Fatalf("expires_at = %v, want issuance time plus %v", expires, ttl)
	}
	return cookie
}

func blobResponseCookie(t *testing.T, response *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	wire := http.Response{Header: response.Header()}
	cookies := wire.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("received %d cookies, want one session cookie", len(cookies))
	}
	return cookies[0]
}

func checkBlobWebSocket(t *testing.T, web *httptest.Server, headers map[string]string, cookie *http.Cookie, origin string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	requestHeaders := make(http.Header)
	for name, value := range headers {
		requestHeaders.Set(name, value)
	}
	if cookie != nil {
		requestHeaders.Set("Cookie", (&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String())
	}
	if origin != "" {
		requestHeaders.Set("Origin", origin)
	}
	conn, response, err := websocket.Dial(ctx, web.URL+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: requestHeaders})
	if conn != nil {
		defer func() { _ = conn.CloseNow() }()
	}
	if response == nil || response.StatusCode != want {
		if response == nil {
			t.Fatalf("WS Origin %q had no handshake response: %v", origin, err)
		}
		t.Fatalf("WS Origin %q got %d, want %d: %v", origin, response.StatusCode, want, err)
	}
	if want == http.StatusSwitchingProtocols {
		if conn == nil || err != nil {
			t.Fatalf("WS did not upgrade: %v", err)
		}
		return
	}
	if conn != nil || err == nil || response.Header.Get("Sec-WebSocket-Accept") != "" {
		t.Fatalf("WS rejection (%d) allowed an event channel: %v", want, err)
	}
}

func requireBlobCookieWriteDenied(t *testing.T, api *testAPI, cookie *http.Cookie, method, path string, body io.Reader, contentType string) {
	t.Helper()
	request := blobRequest(t, method, path, nil, body)
	request.AddCookie(cookie)
	request.Header.Set("Content-Type", contentType)
	response := recordBlobRequest(api, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("cookie-only %s %s = %d, want 401: %.512s", method, path, response.Code, response.Body.Bytes())
	}
	assertAPIError(t, response.Code, http.StatusUnauthorized, "UNAUTHORIZED", response.Body.Bytes())
}

func blobUploadRequest(t *testing.T, headers map[string]string, space, filename, title string, data []byte) *http.Request {
	t.Helper()
	body, contentType := blobMultipart(t, space, filename, title, bytes.NewReader(data))
	request := blobRequest(t, http.MethodPost, blobRoute, headers, body)
	request.Header.Set("Content-Type", contentType)
	return request
}

func uploadBlobBytes(t *testing.T, api *testAPI, headers map[string]string, space, filename, title string, data []byte) blob.BlobMeta {
	t.Helper()
	response := recordBlobRequest(api, blobUploadRequest(t, headers, space, filename, title, data))
	assertBlobSuccess(t, response)
	meta := stage6Decode[blob.BlobMeta](t, response.Body.Bytes())
	if meta.BlobID == "" || meta.CreatedAt.IsZero() {
		t.Fatalf("upload did not return an ID and creation time: %+v", meta)
	}
	return meta
}

// Build the MIME framing without buffering the file bytes.
func blobMultipart(t *testing.T, space, filename, title string, file io.Reader) (io.Reader, string) {
	t.Helper()
	var frame bytes.Buffer
	writer := multipart.NewWriter(&frame)
	if err := writer.WriteField("space_path", space); err != nil {
		t.Fatal(err)
	}
	if title != "" {
		if err := writer.WriteField("title", title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writer.CreateFormFile("file", filename); err != nil {
		t.Fatal(err)
	}
	prefix := frame.Len()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return io.MultiReader(bytes.NewReader(frame.Bytes()[:prefix]), file, bytes.NewReader(frame.Bytes()[prefix:])), writer.FormDataContentType()
}

func assertBlobDownload(t *testing.T, response *httptest.ResponseRecorder, want []byte, contentType, filename string, attachment bool) {
	t.Helper()
	assertBlobStatus(t, response, http.StatusOK)
	assertBlobSecurityHeaders(t, response)
	if got := response.Header().Get("Content-Type"); got != contentType || !bytes.Equal(response.Body.Bytes(), want) {
		t.Fatalf("download MIME=%q length=%d, want %q and original %d bytes", got, response.Body.Len(), contentType, len(want))
	}
	disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
	if attachment && (err != nil || disposition != "attachment" || params["filename"] != filename) {
		t.Fatalf("Content-Disposition = %q, want attachment for %q", response.Header().Get("Content-Disposition"), filename)
	}
	if !attachment && disposition == "attachment" {
		t.Fatal("playable media forced a download")
	}
}

func assertBlobSecurityHeaders(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	for _, header := range []struct{ name, value string }{
		{"X-Content-Type-Options", "nosniff"},
		{"Cache-Control", "private, no-store"},
		{"Content-Security-Policy", "sandbox; default-src 'none'; media-src 'self'"},
	} {
		if got := response.Header().Get(header.name); got != header.value {
			t.Errorf("%s = %q, want %q", header.name, got, header.value)
		}
	}
}

func blobDiskEntries(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func assertBlobDiskEntries(t *testing.T, state string, want []string) {
	t.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := blobDiskEntries(t, state); !slices.Equal(got, want) {
		t.Fatalf("blob entries = %v, want %v", got, want)
	}
}

func blobZIP(t *testing.T, office bool) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	entries := []struct{ name, body string }{{"readme.txt", "plain ZIP fixture"}}
	if office {
		entries = []struct{ name, body string }{
			{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
			{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body/></w:document>`},
		}
	}
	for _, entry := range entries {
		part, err := writer.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

type blobHTTPPadding struct{ remaining int }

func (p *blobHTTPPadding) Read(dst []byte) (int, error) {
	if p.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(dst), p.remaining)
	for i := range dst[:n] {
		dst[i] = '\n'
	}
	p.remaining -= n
	return n, nil
}
