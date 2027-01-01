package mcpserver_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/mcpserver"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

func ingestMCPHeaders() http.Header {
	hdr := make(http.Header)
	hdr.Set("Authorization", "Bearer ingest-test-authorization")
	hdr.Set(server.HeaderPrincipalKind, string(protocol.PrincipalUser))
	hdr.Set(server.HeaderIdentityID, "user:ingest-owner")
	hdr.Set(server.HeaderBatchID, "batch-111b")
	return hdr
}

func ingestMCPJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode JSON %s: %v", raw, err)
	}
	return decoded
}

func TestMCPIngestToolsPassthroughSubmitStatusAndCancel(t *testing.T) {
	t.Parallel()
	const (
		submitResp = `{"task_id":"ingest_task_1","space_path":"/research","idempotency_key":"ingest:k1","status":"QUEUED"}`
		statusResp = `{"task_id":"ingest_task_1","space_path":"/research","status":"SUCCEEDED","overlay_id":"ov_1"}`
		cancelResp = `{"task_id":"ingest_task_1","space_path":"/research","status":"CANCELED"}`
	)
	var mu sync.Mutex
	var submitBody map[string]any
	spy := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON body")
				return
			}
			mu.Lock()
			submitBody = body
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(submitResp))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/overlays/ingest/ingest_task_1":
			_, _ = w.Write([]byte(statusResp))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest/ingest_task_1/cancel":
			_, _ = w.Write([]byte(cancelResp))
		default:
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "unexpected ingest route")
		}
	})
	srv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()
	hdr := ingestMCPHeaders()

	tools := overlayMCPTools(t, h, hdr)
	registered := make(map[string]bool, len(tools))
	for _, tool := range tools {
		registered[tool.Name] = true
	}
	for _, name := range []string{"overlay_ingest_submit", "overlay_ingest_status", "overlay_ingest_cancel"} {
		if !registered[name] {
			t.Fatalf("tools/list missing %s; got %v", name, registered)
		}
	}

	submitArgs := overlayArgs{
		"space_path":      "/research",
		"batch_title":     "Research batch",
		"mode":            "TOPIC_BATCH",
		"idempotency_key": "ingest:k1",
		"sources": []map[string]any{
			{"source_id": "source-1", "blob_id": "blob-1", "filename": "report.md"},
			{"source_id": "source-2", "external_url": "https://example.com/doc"},
		},
	}
	submit := overlayCall(t, h, hdr, "overlay_ingest_submit", submitArgs)
	if got := ingestMCPJSON(t, submit.text(t, false)); !reflect.DeepEqual(got, ingestMCPJSON(t, []byte(submitResp))) {
		t.Fatalf("submit passthrough changed response: %#v", got)
	}

	status := overlayCall(t, h, hdr, "overlay_ingest_status", overlayArgs{"task_id": "ingest_task_1"})
	if got := ingestMCPJSON(t, status.text(t, false)); !reflect.DeepEqual(got, ingestMCPJSON(t, []byte(statusResp))) {
		t.Fatalf("status passthrough changed response: %#v", got)
	}

	cancel := overlayCall(t, h, hdr, "overlay_ingest_cancel", overlayArgs{"task_id": "ingest_task_1"})
	if got := ingestMCPJSON(t, cancel.text(t, false)); !reflect.DeepEqual(got, ingestMCPJSON(t, []byte(cancelResp))) {
		t.Fatalf("cancel passthrough changed response: %#v", got)
	}

	calls := spy.snapshot()
	if len(calls) != 3 {
		t.Fatalf("REST calls = %d, want 3 (submit, status, cancel)", len(calls))
	}
	if calls[0].Method != http.MethodPost || calls[0].Path != "/api/v1/overlays/ingest" || calls[1].Method != http.MethodGet ||
		calls[1].Path != "/api/v1/overlays/ingest/ingest_task_1" || calls[2].Method != http.MethodPost ||
		calls[2].Path != "/api/v1/overlays/ingest/ingest_task_1/cancel" {
		t.Fatalf("REST call sequence = %+v", calls)
	}
	for i, call := range calls {
		for name := range hdr {
			if want := hdr.Get(name); call.Header.Get(name) != want {
				t.Errorf("call %d did not forward header %s: got %q want %q", i, name, call.Header.Get(name), want)
			}
		}
	}
	if calls[1].Body != "" || calls[2].Body != "" {
		t.Fatalf("status/cancel must not send a body: %q / %q", calls[1].Body, calls[2].Body)
	}
	mu.Lock()
	body := submitBody
	mu.Unlock()
	wantBody := map[string]any{
		"space_path":      "/research",
		"batch_title":     "Research batch",
		"mode":            "TOPIC_BATCH",
		"idempotency_key": "ingest:k1",
		"sources": []any{
			map[string]any{"source_id": "source-1", "blob_id": "blob-1", "filename": "report.md"},
			map[string]any{"source_id": "source-2", "external_url": "https://example.com/doc"},
		},
	}
	if !reflect.DeepEqual(body, wantBody) {
		t.Fatalf("submit REST body = %#v, want %#v", body, wantBody)
	}
}

func TestMCPIngestPropagatesStructuredErrors(t *testing.T) {
	t.Parallel()
	spy := newAPISpy(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(server.HeaderDelegationToken) != "" {
			server.WriteError(w, http.StatusForbidden, "FORBIDDEN", "delegation credentials are not permitted for ingest routes")
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
			server.WriteError(w, http.StatusBadRequest, "FORBIDDEN_EXTERNAL_URL", "external URL is not allowed")
		case r.URL.Path == "/api/v1/overlays/ingest/ingest_missing":
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "ingest task not found")
		default:
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "unexpected ingest route")
		}
	})
	srv, err := mcpserver.New(mcpserver.Options{APIHandler: spy})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()
	hdr := ingestMCPHeaders()

	t.Run("ssrf_400_forbidden_external_url_passthrough", func(t *testing.T) {
		before := spy.callCount.Load()
		res := overlayCall(t, h, hdr, "overlay_ingest_submit", overlayArgs{
			"space_path": "/research",
			"sources":    []map[string]any{{"external_url": "http://169.254.169.254/latest/meta-data/"}},
		})
		res.requireError(t, "FORBIDDEN_EXTERNAL_URL")
		calls := spy.snapshot()
		if int64(len(calls)) != before+1 {
			t.Fatalf("SSRF submit made %d REST calls, want 1", int64(len(calls))-before)
		}
		body := ingestMCPJSON(t, []byte(calls[len(calls)-1].Body))
		sources, _ := body["sources"].([]any)
		if len(sources) != 1 || sources[0].(map[string]any)["external_url"] != "http://169.254.169.254/latest/meta-data/" {
			t.Fatalf("SSRF source was not faithfully passed to REST: %#v", body)
		}
	})

	t.Run("delegation_403_forbidden_passthrough_for_all_tools", func(t *testing.T) {
		delegHdr := hdr.Clone()
		delegHdr.Set(server.HeaderDelegationToken, "erya_dlg_delegated_token")
		before := spy.callCount.Load()
		calls := []struct {
			tool string
			args overlayArgs
		}{
			{"overlay_ingest_submit", overlayArgs{"space_path": "/research", "sources": []map[string]any{{"external_url": "https://example.com/doc"}}}},
			{"overlay_ingest_status", overlayArgs{"task_id": "ingest_task_1"}},
			{"overlay_ingest_cancel", overlayArgs{"task_id": "ingest_task_1"}},
		}
		for _, call := range calls {
			res := overlayCall(t, h, delegHdr, call.tool, call.args)
			res.requireError(t, "FORBIDDEN")
		}
		recorded := spy.snapshot()
		if int64(len(recorded)) != before+3 {
			t.Fatalf("delegated calls = %d, want 3", int64(len(recorded))-before)
		}
		for i := before; i < before+3; i++ {
			if got := recorded[i].Header.Get(server.HeaderDelegationToken); got != "erya_dlg_delegated_token" {
				t.Fatalf("delegated call %d did not forward delegation header: %q", i, got)
			}
		}
	})

	t.Run("not_found_and_blank_task_id", func(t *testing.T) {
		res := overlayCall(t, h, hdr, "overlay_ingest_status", overlayArgs{"task_id": "ingest_missing"})
		res.requireError(t, "NOT_FOUND")
		before := spy.callCount.Load()
		for _, tool := range []string{"overlay_ingest_status", "overlay_ingest_cancel"} {
			for _, blank := range []string{"", "   "} {
				res := overlayCall(t, h, hdr, tool, overlayArgs{"task_id": blank})
				res.requireError(t, "INVALID_INPUT")
			}
		}
		if got := spy.callCount.Load(); got != before {
			t.Fatalf("blank task_id dispatched %d REST calls, want 0", got-before)
		}
	})
}
