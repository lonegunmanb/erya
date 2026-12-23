package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestWebUIEmbed_ServesSPAAndPreservesAPIAndWS(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")

	index := recordWebUIRequest(t, api.handler, http.MethodGet, "/", nil)
	if index.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d (body=%q)", index.Code, http.StatusOK, index.Body.String())
	}
	assertWebUIHeaders(t, index)
	if got := index.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("GET / Content-Type = %q, want text/html; charset=utf-8", got)
	}
	indexBody := index.Body.String()
	if !strings.Contains(indexBody, `<div id="app"`) || !strings.Contains(indexBody, "ERYA") {
		t.Fatalf("GET / body does not look like the WebUI shell: %q", indexBody)
	}

	directLoads := []string{
		"/wiki/ent:1",
		"/wiki/",
		"/wiki/notes.json",
		"/wiki/entity.html",
		"/wiki/a.b.c/",
		"/wiki/org%3Ateam%2Fnotes.json",
		"/wiki/org%3Ateam%2Fnotes.json/",
		"/Wiki/",
		"/WIKI/ent:1",
		"/inbox/",
		"/graph/",
		"/spaces/",
	}
	for _, target := range directLoads {
		spa := recordWebUIRequest(t, api.handler, http.MethodGet, target, nil)
		if spa.Code != http.StatusOK || spa.Body.String() != indexBody {
			t.Fatalf("GET %s = status %d body %q, want SPA index", target, spa.Code, spa.Body.String())
		}
		assertWebUIHeaders(t, spa)
		if got := spa.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("GET %s Content-Type = %q, want text/html; charset=utf-8", target, got)
		}
	}

	health := recordWebUIRequest(t, api.handler, http.MethodGet, "/healthz", nil)
	if health.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", health.Code, http.StatusOK)
	}
	if got := health.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET /healthz Content-Type = %q, want application/json", got)
	}
	if strings.Contains(strings.ToLower(health.Body.String()), "<html") {
		t.Fatalf("GET /healthz served HTML: %q", health.Body.String())
	}

	catalog := recordWebUIRequest(t, api.handler, http.MethodGet, "/api/v1/catalog", admin)
	if catalog.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/catalog status = %d, want %d (body=%q)", catalog.Code, http.StatusOK, catalog.Body.String())
	}
	if got := catalog.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("GET /api/v1/catalog Content-Type = %q, want application/json", got)
	}

	cookie := issueBlobSession(t, api, admin, false, blobDefaultTTL)
	if strings.Contains(cookie.Value, "token") || cookie.Value == "" {
		t.Fatalf("unexpected session cookie value %q", cookie.Value)
	}
	web := httptest.NewServer(api.handler)
	t.Cleanup(web.Close)

	wsURL := web.URL + "/api/v1/ws"
	if strings.Contains(strings.ToLower(wsURL), "token") || strings.Contains(strings.ToLower(wsURL), "authorization") {
		t.Fatalf("websocket URL must not carry bearer tokens: %q", wsURL)
	}
	dialCtx, cancelDial := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelDial()
	conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Cookie": {cookie.String()},
			"Origin": {web.URL},
		},
	})
	if err != nil {
		t.Fatalf("dial same-origin cookie websocket: %v (resp=%v)", err, resp)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if resp == nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket handshake status = %v, want 101", resp)
	}
	if strings.Contains(resp.Header.Get("Set-Cookie"), cookie.Value) {
		t.Fatal("websocket handshake must not echo the session cookie")
	}

	createTestSpaces(t, api, admin, "/realtime")

	readCtx, cancelRead := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelRead()
	var observed bool
	for !observed {
		_, payload, readErr := conn.Read(readCtx)
		if readErr != nil {
			t.Fatalf("read websocket frame: %v", readErr)
		}
		var frame struct {
			Kind         string `json:"kind"`
			JournalEpoch uint64 `json:"journal_epoch"`
			NextCursor   uint64 `json:"next_cursor"`
			Record       *struct {
				Event struct {
					Type      string `json:"type"`
					SpacePath string `json:"space_path"`
				} `json:"event"`
			} `json:"record"`
		}
		if err := json.Unmarshal(payload, &frame); err != nil {
			t.Fatalf("decode websocket frame %q: %v", payload, err)
		}
		if frame.Kind == "event" && frame.Record != nil && frame.Record.Event.SpacePath == "/realtime" {
			if frame.NextCursor == 0 {
				t.Fatalf("event frame missing next_cursor: %q", payload)
			}
			if frame.Record.Event.Type == "" {
				t.Fatalf("event frame missing event type: %q", payload)
			}
			observed = true
		}
	}
}

func TestWebUIEmbed_NonGetAndUnknownAPIRoutesNeverServeHTML(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	cases := []struct {
		name       string
		method     string
		target     string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{name: "GET unknown API path", method: http.MethodGet, target: "/api/v1/nope", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "POST unknown API path", method: http.MethodPost, target: "/api/v1/nope", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "DELETE catalog wrong method", method: http.MethodDelete, target: "/api/v1/catalog", wantStatus: http.StatusMethodNotAllowed, wantCode: "METHOD_NOT_ALLOWED"},
		{name: "PUT spaces wrong method", method: http.MethodPut, target: "/api/v1/spaces", wantStatus: http.StatusMethodNotAllowed, wantCode: "METHOD_NOT_ALLOWED"},
		{name: "DELETE ws wrong method", method: http.MethodDelete, target: "/api/v1/ws", wantStatus: http.StatusMethodNotAllowed, wantCode: "METHOD_NOT_ALLOWED"},
		{name: "GET API root", method: http.MethodGet, target: "/api", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "POST API root", method: http.MethodPost, target: "/api", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "GET healthz child", method: http.MethodGet, target: "/healthz/extra", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "POST healthz wrong method", method: http.MethodPost, target: "/healthz", wantStatus: http.StatusMethodNotAllowed, wantCode: "METHOD_NOT_ALLOWED"},
		{name: "GET unknown API with HTML accept", method: http.MethodGet, target: "/api/v1/nope", headers: map[string]string{"Accept": "text/html"}, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "DELETE unknown API", method: http.MethodDelete, target: "/api/v1/nope", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "GET unknown asset", method: http.MethodGet, target: "/assets/missing-file.js", wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordWebUIRequest(t, api.handler, tc.method, tc.target, tc.headers)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s status = %d, want %d (body=%q)", tc.method, tc.target, rec.Code, tc.wantStatus, rec.Body.String())
			}
			assertWebUIHeaders(t, rec)
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			body := rec.Body.String()
			lower := strings.ToLower(body)
			if strings.Contains(lower, "<html") || strings.Contains(body, `<div id="app"`) {
				t.Fatalf("response served HTML instead of strict JSON: %q", body)
			}
			var envelope struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode error envelope %q: %v", body, err)
			}
			if envelope.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q", envelope.Code, tc.wantCode)
			}
			if envelope.Message == "" {
				t.Errorf("error message is empty")
			}
		})
	}
}

func TestWebUIEmbed_Adversarial(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)

	t.Run("path traversal never escapes embed root", func(t *testing.T) {
		traversals := []string{
			"/../../etc/passwd",
			"/%2e%2e/main.go",
			"/wiki/../../internal/server/server.go",
			"/..%5cmain.go",
			"/%2fetc/passwd",
			"/assets/../index.html",
		}
		for _, target := range traversals {
			rec := recordWebUIRequest(t, api.handler, http.MethodGet, target, nil)
			if rec.Code != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 (body=%q)", target, rec.Code, rec.Body.String())
			}
			assertWebUIHeaders(t, rec)
			body := rec.Body.String()
			if strings.Contains(body, "root:") || strings.Contains(body, "package main") {
				t.Fatalf("GET %s leaked host content: %q", target, body)
			}
			if strings.Contains(strings.ToLower(body), "<html") {
				t.Fatalf("GET %s served HTML instead of JSON: %q", target, body)
			}
		}
	})

	t.Run("security headers on all WebUI responses", func(t *testing.T) {
		targets := []string{"/", "/wiki/ent:1", "/inbox", "/spaces"}
		for _, target := range targets {
			rec := recordWebUIRequest(t, api.handler, http.MethodGet, target, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", target, rec.Code)
			}
			assertWebUIHeaders(t, rec)
			if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Errorf("GET %s Content-Type = %q, want text/html; charset=utf-8", target, got)
			}
		}
		badMethod := recordWebUIRequest(t, api.handler, http.MethodPost, "/wiki", nil)
		if badMethod.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /wiki status = %d, want 405", badMethod.Code)
		}
		assertWebUIHeaders(t, badMethod)
		if got := badMethod.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("POST /wiki Content-Type = %q, want application/json", got)
		}
	})

	t.Run("reserved roots never fall through to SPA", func(t *testing.T) {
		health := recordWebUIRequest(t, api.handler, http.MethodGet, "/healthz", nil)
		if health.Code != http.StatusOK {
			t.Fatalf("GET /healthz status = %d, want 200", health.Code)
		}
		if strings.Contains(strings.ToLower(health.Body.String()), "<html") {
			t.Fatalf("GET /healthz served HTML: %q", health.Body.String())
		}
		reserved := []string{"/api", "/api/", "/api/v1", "/healthz/", "/healthz/extra", "/wiki/../api/v1/catalog"}
		for _, target := range reserved {
			rec := recordWebUIRequest(t, api.handler, http.MethodGet, target, nil)
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("GET %s status = %d, want 404/405", target, rec.Code)
			}
			if strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
				t.Fatalf("reserved path %s served HTML: %q", target, rec.Body.String())
			}
			assertWebUIHeaders(t, rec)
		}
	})

	t.Run("browser session and websocket avoid token in URL", func(t *testing.T) {
		admin := blobHeaders("user:admin")
		issueRequest := blobRequest(t, http.MethodPost, sessionRoute, admin, nil)
		issueResponse := recordBlobRequest(api, issueRequest)
		assertBlobStatus(t, issueResponse, http.StatusOK)
		issueBody := issueResponse.Body.String()
		if strings.Contains(issueBody, blobTestToken) {
			t.Fatalf("session issuance response leaked bearer token: %q", issueBody)
		}
		cookie := issueBlobSession(t, api, admin, false, blobDefaultTTL)
		if strings.Contains(issueBody, cookie.Value) {
			t.Fatalf("session issuance response leaked session cookie: %q", issueBody)
		}
		web := httptest.NewServer(api.handler)
		t.Cleanup(web.Close)
		checkBlobWebSocket(t, web, nil, cookie, web.URL, http.StatusSwitchingProtocols)
		checkBlobWebSocket(t, web, nil, cookie, "https://evil.example", http.StatusForbidden)
	})
}

func TestWebUIEmbed_MethodNotAllowedPreservesAllowHeader(t *testing.T) {
	t.Parallel()
	api, _ := newBlobSessionAPI(t, 0)
	cases := []struct {
		name        string
		method      string
		target      string
		wantAllowed []string
	}{
		{name: "single verb catalog read route", method: http.MethodDelete, target: "/api/v1/catalog", wantAllowed: []string{"GET"}},
		{name: "two verb auth session route", method: http.MethodGet, target: "/api/v1/auth/session", wantAllowed: []string{"POST", "DELETE"}},
		{name: "escaped entity settings route", method: http.MethodGet, target: "/api/v1/entities/org%3Ateam%2Fnotes.json/settings", wantAllowed: []string{"PUT"}},
		{name: "health route", method: http.MethodPost, target: "/healthz", wantAllowed: []string{"GET"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordWebUIRequest(t, api.handler, tc.method, tc.target, nil)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want %d (body=%q)", tc.method, tc.target, rec.Code, http.StatusMethodNotAllowed, rec.Body.String())
			}
			assertWebUIHeaders(t, rec)
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			headers := rec.Header().Values("Allow")
			if len(headers) != 1 {
				t.Fatalf("Allow header values = %v, want exactly one combined value", headers)
			}
			var got []string
			for _, part := range strings.Split(headers[0], ",") {
				if method := strings.TrimSpace(part); method != "" {
					got = append(got, method)
				}
			}
			slices.Sort(got)
			want := append([]string(nil), tc.wantAllowed...)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("Allow = %v, want %v", got, want)
			}
			var envelope struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode error envelope %q: %v", rec.Body.String(), err)
			}
			if envelope.Code != "METHOD_NOT_ALLOWED" || envelope.Message == "" {
				t.Errorf("error envelope = %+v, want METHOD_NOT_ALLOWED with message", envelope)
			}
			if strings.Contains(strings.ToLower(rec.Body.String()), "<html") || strings.Contains(rec.Body.String(), `<div id="app"`) {
				t.Fatalf("HTML served on 405: %q", rec.Body.String())
			}
		})
	}
}

func recordWebUIRequest(t *testing.T, handler http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertWebUIHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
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
