package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func serveWebUIRequest(t *testing.T, handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertWebUISecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	checks := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	}
	for header, want := range checks {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("header %s = %q, want %q", header, got, want)
		}
	}
}

func decodeWebUIError(t *testing.T, rec *httptest.ResponseRecorder) apiError {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json (status=%d body=%q)", got, rec.Code, rec.Body.String())
	}
	var envelope apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (body=%q)", err, rec.Body.String())
	}
	return envelope
}

func TestWebUIEmbed_ServesIndexAndAssets(t *testing.T) {
	t.Parallel()
	handler := Handler()

	index := serveWebUIRequest(t, handler, http.MethodGet, "/", nil)
	if index.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", index.Code, http.StatusOK)
	}
	assertWebUISecurityHeaders(t, index)
	if got := index.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := index.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	body := index.Body.String()
	if !strings.Contains(body, `<div id="app"`) {
		t.Errorf("index body missing app mount: %q", body)
	}
	if !strings.Contains(body, "ERYA") {
		t.Errorf("index body missing ERYA branding: %q", body)
	}

	spa := serveWebUIRequest(t, handler, http.MethodGet, "/wiki/ent:1", nil)
	if spa.Code != http.StatusOK {
		t.Fatalf("GET /wiki/ent:1 status = %d, want %d", spa.Code, http.StatusOK)
	}
	assertWebUISecurityHeaders(t, spa)
	if spa.Body.String() != body {
		t.Errorf("SPA fallback body differs from index body")
	}

	head := serveWebUIRequest(t, handler, http.MethodHead, "/wiki/ent:1", nil)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD /wiki/ent:1 status = %d, want %d", head.Code, http.StatusOK)
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD body length = %d, want 0", head.Body.Len())
	}
	assertWebUISecurityHeaders(t, head)

	missingAsset := serveWebUIRequest(t, handler, http.MethodGet, "/assets/missing-abc.js", nil)
	if missingAsset.Code != http.StatusNotFound {
		t.Fatalf("GET missing asset status = %d, want %d", missingAsset.Code, http.StatusNotFound)
	}
	assertWebUISecurityHeaders(t, missingAsset)
	if got := decodeWebUIError(t, missingAsset); got.Code != "NOT_FOUND" {
		t.Errorf("missing asset error code = %q, want NOT_FOUND", got.Code)
	}
}

func TestWebUIEmbed_ServesStaticAssetsFromFS(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"index.html":          {Data: []byte(`<!doctype html><div id="app">shell</div>`)},
		"assets/app-1a2b.js":  {Data: []byte("console.log('erya')")},
		"assets/app-1a2b.css": {Data: []byte("body{color:#C2CCD9}")},
		"favicon.svg":         {Data: []byte("<svg></svg>")},
	}
	handler := newSPAHandler(fsys)

	tests := []struct {
		name       string
		target     string
		wantStatus int
		wantType   string
		wantBody   string
		wantCache  string
	}{
		{
			name:       "immutable javascript asset",
			target:     "/assets/app-1a2b.js",
			wantStatus: http.StatusOK,
			wantType:   "text/javascript; charset=utf-8",
			wantBody:   "console.log('erya')",
			wantCache:  "public, max-age=31536000, immutable",
		},
		{
			name:       "immutable css asset",
			target:     "/assets/app-1a2b.css",
			wantStatus: http.StatusOK,
			wantType:   "text/css; charset=utf-8",
			wantBody:   "body{color:#C2CCD9}",
			wantCache:  "public, max-age=31536000, immutable",
		},
		{
			name:       "svg asset",
			target:     "/favicon.svg",
			wantStatus: http.StatusOK,
			wantType:   "image/svg+xml",
			wantBody:   "<svg></svg>",
			wantCache:  "no-cache",
		},
		{
			name:       "client route falls back to index",
			target:     "/inbox",
			wantStatus: http.StatusOK,
			wantType:   "text/html; charset=utf-8",
			wantBody:   `<div id="app">shell</div>`,
			wantCache:  "no-cache",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveWebUIRequest(t, handler, http.MethodGet, tc.target, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			assertWebUISecurityHeaders(t, rec)
			if got := rec.Header().Get("Content-Type"); got != tc.wantType {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantType)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Errorf("Cache-Control = %q, want %q", got, tc.wantCache)
			}
			if !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Errorf("body = %q, want substring %q", rec.Body.String(), tc.wantBody)
			}
		})
	}

	missingJSON := serveWebUIRequest(t, handler, http.MethodGet, "/missing.json", nil)
	if missingJSON.Code != http.StatusNotFound {
		t.Fatalf("GET /missing.json status = %d, want %d", missingJSON.Code, http.StatusNotFound)
	}
	if got := decodeWebUIError(t, missingJSON); got.Code != "NOT_FOUND" {
		t.Errorf("missing JSON error code = %q, want NOT_FOUND", got.Code)
	}
}

func TestIsReservedPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want bool
	}{
		{"/api", true},
		{"/api/", true},
		{"/api/v1", true},
		{"/api/v1/catalog", true},
		{"/healthz", true},
		{"/healthz/", true},
		{"/healthz/live", true},
		{"/wiki/../api/v1", true},
		{"//api/v1", true},
		{"/", false},
		{"/wiki", false},
		{"/apiary", false},
		{"/healthzz", false},
		{"/wiki/api", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsReservedPath(tc.path); got != tc.want {
			t.Errorf("IsReservedPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestWebUIEmbed_Adversarial(t *testing.T) {
	t.Parallel()
	handler := Handler()

	cases := []struct {
		name       string
		method     string
		target     string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{name: "dotdot root traversal", method: http.MethodGet, target: "/../../etc/passwd", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "encoded dotdot traversal", method: http.MethodGet, target: "/%2e%2e/main.go", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "nested dotdot traversal", method: http.MethodGet, target: "/wiki/../../internal/server/server.go", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "backslash traversal", method: http.MethodGet, target: "/..%5cmain.go", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "encoded leading slash", method: http.MethodGet, target: "/%2fetc/passwd", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "dot segment", method: http.MethodGet, target: "/wiki/./inbox", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "traversal with html accept", method: http.MethodGet, target: "/../../etc/passwd", headers: map[string]string{"Accept": "text/html"}, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "api root", method: http.MethodGet, target: "/api", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "api unknown", method: http.MethodGet, target: "/api/v1/nope", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "api cleaned path", method: http.MethodGet, target: "/wiki/../api/v1/catalog", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "api with html accept", method: http.MethodGet, target: "/api/v1/catalog", headers: map[string]string{"Accept": "text/html"}, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "healthz exact", method: http.MethodGet, target: "/healthz", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "healthz child", method: http.MethodGet, target: "/healthz/extra", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "post client route", method: http.MethodPost, target: "/wiki", wantStatus: http.StatusMethodNotAllowed, wantCode: "METHOD_NOT_ALLOWED"},
		{name: "post reserved path", method: http.MethodPost, target: "/api/v1/nope", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "delete reserved path", method: http.MethodDelete, target: "/api/v1/catalog", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveWebUIRequest(t, handler, tc.method, tc.target, tc.headers)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			assertWebUISecurityHeaders(t, rec)
			body := rec.Body.String()
			if strings.Contains(strings.ToLower(body), "<html") || strings.Contains(body, `<div id="app"`) {
				t.Fatalf("reserved or unsafe path served HTML: %q", body)
			}
			if strings.Contains(body, "root:") || strings.Contains(body, "package main") {
				t.Fatalf("path traversal leaked host file content: %q", body)
			}
			envelope := decodeWebUIError(t, rec)
			if envelope.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q", envelope.Code, tc.wantCode)
			}
			if envelope.Message == "" {
				t.Errorf("error message is empty")
			}
		})
	}
}

func TestWebUIEmbed_DirectLoadWorkspaceRouteForms(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html><div id="app">shell</div>`)},
	}
	handler := newSPAHandler(fsys)
	spaTargets := []string{
		"/",
		"/wiki",
		"/wiki/",
		"/wiki/ent:1",
		"/wiki/ent:1/",
		"/wiki/notes.json",
		"/wiki/entity.html",
		"/wiki/a.b.c/",
		"/wiki/org%3Ateam%2Fnotes.json",
		"/wiki/org%3Ateam%2Fnotes.json/",
		"/Wiki",
		"/Wiki/",
		"/WIKI/ent:1",
		"/inbox",
		"/inbox/",
		"/Inbox/",
		"/graph",
		"/graph/",
		"/spaces",
		"/spaces/",
	}
	for _, target := range spaTargets {
		t.Run("spa "+target, func(t *testing.T) {
			rec := serveWebUIRequest(t, handler, http.MethodGet, target, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want %d (body=%q)", target, rec.Code, http.StatusOK, rec.Body.String())
			}
			assertWebUISecurityHeaders(t, rec)
			if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Errorf("GET %s Content-Type = %q, want text/html; charset=utf-8", target, got)
			}
			if !strings.Contains(rec.Body.String(), `<div id="app">shell</div>`) {
				t.Errorf("GET %s body = %q, want SPA shell", target, rec.Body.String())
			}
		})
	}

	notFoundTargets := []string{
		"/missing.json",
		"/missing.html",
		"/assets/missing-file.js",
		"/wiki/a/b.css",
		"/wiki//",
		"/wiki/a//",
		"/unknown/",
		"/unknown/path.json",
		"/wiki/a/b.css",
		"/wiki/org%3Ateam%2Fnotes.json/extra.css",
		"/wiki/%2e%2e",
	}
	for _, target := range notFoundTargets {
		t.Run("missing "+target, func(t *testing.T) {
			rec := serveWebUIRequest(t, handler, http.MethodGet, target, nil)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want %d (body=%q)", target, rec.Code, http.StatusNotFound, rec.Body.String())
			}
			assertWebUISecurityHeaders(t, rec)
			if got := decodeWebUIError(t, rec); got.Code != "NOT_FOUND" {
				t.Errorf("GET %s error code = %q, want NOT_FOUND", target, got.Code)
			}
		})
	}
}

func TestWebUIEmbed_MethodNotAllowedSetsAllow(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html><div id="app">shell</div>`)},
	}
	handler := newSPAHandler(fsys)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := serveWebUIRequest(t, handler, method, "/wiki/ent:1", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /wiki/ent:1 status = %d, want %d", method, rec.Code, http.StatusMethodNotAllowed)
		}
		assertWebUISecurityHeaders(t, rec)
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s Allow = %q, want %q", method, got, "GET, HEAD")
		}
		if got := decodeWebUIError(t, rec); got.Code != "METHOD_NOT_ALLOWED" {
			t.Errorf("%s error code = %q, want METHOD_NOT_ALLOWED", method, got.Code)
		}
	}
}
