package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type overlayIngestEvent struct {
	kind     string
	path     string
	body     map[string]any
	title    string
	space    string
	filename string
	content  string
}

func writeOverlayIngestFixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
	return path
}

func overlayIngestErrorCode(t *testing.T, err error) (int, string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var cliErr *CLIError
	if !errors.As(err, &cliErr) {
		t.Fatalf("error %v is not *CLIError", err)
	}
	return cliErr.Code, cliErr.APICode
}

func TestOverlayIngestCLI_HappyPath(t *testing.T) {
	t.Run("cli_overlay_ingest_uploads_local_files_and_waits_for_overlay_id", func(t *testing.T) {
		reportPath := writeOverlayIngestFixture(t, "report.md", "# Report\nrevenue is 10\n")
		var mu sync.Mutex
		var events []overlayIngestEvent
		polls := 0
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			defer func() { _ = r.Body.Close() }()
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/blobs":
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Errorf("parse multipart upload: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				file, header, err := r.FormFile("file")
				if err != nil {
					t.Errorf("form file: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				content, err := io.ReadAll(file)
				_ = file.Close()
				if err != nil {
					t.Errorf("read uploaded file: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				events = append(events, overlayIngestEvent{
					kind:     "upload",
					path:     r.URL.Path,
					title:    r.FormValue("title"),
					space:    r.FormValue("space_path"),
					filename: header.Filename,
					content:  string(content),
				})
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"blob_id":"blob-1","space_path":%q,"filename":%q,"content_type":"text/markdown","size_bytes":%d}`,
					r.FormValue("space_path"), header.Filename, header.Size)
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode ingest submit: %v", err)
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				events = append(events, overlayIngestEvent{kind: "submit", path: r.URL.Path, body: body})
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprintln(w, `{"task_id":"task-1","space_path":"/research","idempotency_key":"","status":"QUEUED"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/overlays/ingest/task-1":
				mu.Lock()
				polls++
				current := polls
				events = append(events, overlayIngestEvent{kind: fmt.Sprintf("poll_%d", current), path: r.URL.Path})
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if current == 1 {
					_, _ = fmt.Fprintln(w, `{"task_id":"task-1","space_path":"/research","status":"RUNNING"}`)
					return
				}
				_, _ = fmt.Fprintln(w, `{"task_id":"task-1","space_path":"/research","status":"SUCCEEDED","overlay_id":"ov-ingest-1"}`)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		})

		stdout, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest",
			"--space", "/research",
			"--file", reportPath,
			"--url", "https://example.com/doc",
			"--title", "Research batch",
			"--mode", "batch",
			"--wait",
			"--poll-interval", "10ms",
			"--json",
		)
		if err != nil {
			t.Fatalf("overlay ingest: %v", err)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
		}
		if result["overlay_id"] != "ov-ingest-1" || result["status"] != "SUCCEEDED" {
			t.Fatalf("wait output = %#v", result)
		}
		approvalURL, _ := result["approval_url"].(string)
		if !strings.Contains(approvalURL, "/inbox?") || !strings.Contains(approvalURL, "overlay=ov-ingest-1") {
			t.Fatalf("approval_url = %q, want WebUI inbox link with overlay id", approvalURL)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(events) < 4 || events[0].kind != "upload" || events[1].kind != "submit" || events[2].kind != "poll_1" || events[3].kind != "poll_2" {
			t.Fatalf("event order = %+v, want upload -> submit -> poll_1 -> poll_2", events)
		}
		upload := events[0]
		if upload.space != "/research" || upload.title != "Research batch" || upload.filename != "report.md" || upload.content != "# Report\nrevenue is 10\n" {
			t.Fatalf("blob upload event = %+v", upload)
		}
		submit := events[1].body
		if submit["space_path"] != "/research" || submit["batch_title"] != "Research batch" || submit["mode"] != "TOPIC_BATCH" {
			t.Fatalf("ingest submit body = %#v", submit)
		}
		sources, ok := submit["sources"].([]any)
		if !ok || len(sources) != 2 {
			t.Fatalf("ingest sources = %#v, want 2 items", submit["sources"])
		}
		first := sources[0].(map[string]any)
		second := sources[1].(map[string]any)
		if first["blob_id"] != "blob-1" || first["filename"] != "report.md" || first["source_id"] != "source-1" {
			t.Fatalf("blob source = %#v", first)
		}
		if second["external_url"] != "https://example.com/doc" || second["source_id"] != "source-2" {
			t.Fatalf("url source = %#v", second)
		}
	})

	t.Run("cli_overlay_ingest_non_json_wait_prints_overlay_and_approval_url", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			defer func() { _ = r.Body.Close() }()
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprintln(w, `{"task_id":"task-plain","space_path":"/research","idempotency_key":"","status":"QUEUED"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/overlays/ingest/task-plain":
				_, _ = fmt.Fprintln(w, `{"task_id":"task-plain","space_path":"/research","status":"SUCCEEDED","overlay_id":"ov-plain"}`)
			default:
				http.NotFound(w, r)
			}
		})
		stdout, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc",
			"--wait", "--poll-interval", "5ms")
		if err != nil {
			t.Fatalf("overlay ingest: %v", err)
		}
		if !strings.Contains(stdout, "overlay_id: ov-plain") || !strings.Contains(stdout, "approval_url: ") || !strings.Contains(stdout, "/inbox?") {
			t.Fatalf("non-JSON wait output = %q", stdout)
		}
	})

	t.Run("cli_overlay_ingest_without_wait_returns_task_id", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/overlays/ingest" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintln(w, `{"task_id":"task-queued","space_path":"/research","idempotency_key":"","status":"QUEUED"}`)
		})
		stdout, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc", "--json")
		if err != nil {
			t.Fatalf("overlay ingest: %v", err)
		}
		if !strings.Contains(stdout, `"task_id":"task-queued"`) {
			t.Fatalf("submit output = %q", stdout)
		}
	})
}

func TestOverlayIngestCLI_WaitReturnsNonzeroOnFailedOrCanceledTask(t *testing.T) {
	for _, terminal := range []string{"FAILED", "CANCELED"} {
		t.Run("terminal_"+strings.ToLower(terminal), func(t *testing.T) {
			endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
				defer func() { _ = r.Body.Close() }()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
					w.WriteHeader(http.StatusAccepted)
					_, _ = fmt.Fprintln(w, `{"task_id":"task-fail","space_path":"/research","idempotency_key":"","status":"QUEUED"}`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/overlays/ingest/task-fail":
					_, _ = fmt.Fprintf(w, `{"task_id":"task-fail","space_path":"/research","status":%q,"error_summary":"failed with erya_dlg_secret_token_999 and bearer-token-secret"}`, terminal)
				default:
					http.NotFound(w, r)
				}
			})
			stdout, stderr, err := overlayCLIRun(t, endpoint.URL, "",
				"--token", "bearer-token-secret",
				"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc",
				"--wait", "--poll-interval", "5ms", "--json")
			if err == nil {
				t.Fatal("expected non-zero CLI error for terminal failure")
			}
			code, _ := overlayIngestErrorCode(t, err)
			if code != ExitIncomplete {
				t.Fatalf("exit code = %d, want %d (ExitIncomplete)", code, ExitIncomplete)
			}
			combined := stdout + stderr
			if strings.Contains(combined, "erya_dlg_secret_token_999") || strings.Contains(combined, "bearer-token-secret") {
				t.Fatalf("terminal output leaked credentials: %q", combined)
			}
			if !strings.Contains(combined, "[REDACTED]") || !strings.Contains(combined, terminal) {
				t.Fatalf("terminal output missing sanitized summary/status: %q", combined)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
				t.Fatalf("terminal JSON output invalid: %v\n%s", err, stdout)
			}
			if payload["status"] != terminal {
				t.Fatalf("terminal payload = %#v", payload)
			}
		})
	}
}

func TestOverlayIngestCLI_Propagates400SSRFAnd403DelegationErrors(t *testing.T) {
	t.Run("ssrf_400_forbidden_external_url", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintln(w, `{"code":"FORBIDDEN_EXTERNAL_URL","message":"external URL is not allowed"}`)
		})
		_, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "http://169.254.169.254/latest/meta-data/")
		code, apiCode := overlayIngestErrorCode(t, err)
		if code != ExitUsage || apiCode != "FORBIDDEN_EXTERNAL_URL" {
			t.Fatalf("error = code %d apiCode %q, want %d FORBIDDEN_EXTERNAL_URL", code, apiCode, ExitUsage)
		}
	})

	t.Run("delegation_403_forbidden", func(t *testing.T) {
		const delegationToken = "erya_dlg_delegation_secret_123"
		var requests atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/overlays/ingest" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			if got := r.Header.Get("X-Erya-Delegation-Token"); got != delegationToken {
				t.Errorf("delegation header = %q, want %q", got, delegationToken)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintln(w, `{"code":"FORBIDDEN","message":"delegation credentials are not permitted for ingest routes"}`)
		})
		stdout, stderr, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc",
			"--delegation-token", delegationToken, "--json")
		code, apiCode := overlayIngestErrorCode(t, err)
		if code != ExitAuth || apiCode != "FORBIDDEN" {
			t.Fatalf("error = code %d apiCode %q, want %d FORBIDDEN", code, apiCode, ExitAuth)
		}
		if strings.Contains(stdout+stderr, delegationToken) {
			t.Fatalf("delegation token leaked in output: %q", stdout+stderr)
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("URL-only delegated ingest issued %d requests, want 1", got)
		}
	})
}

func TestOverlayIngestCLI_DelegatedFileIngestRejectedBeforeUpload(t *testing.T) {
	const (
		delegationToken = "erya_dlg_delegation_secret_456"
		bearerToken     = "owner-bearer-secret"
	)
	newSpy := func(t *testing.T) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
		t.Helper()
		var blobCalls, ingestCalls atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/blobs":
				blobCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintln(w, `{"blob_id":"blob-orphan","space_path":"/research","filename":"report.md","content_type":"text/markdown","size_bytes":16}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest":
				ingestCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintln(w, `{"code":"FORBIDDEN","message":"delegation credentials are not permitted for ingest routes"}`)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		})
		return endpoint, &blobCalls, &ingestCalls
	}

	t.Run("delegated_file_ingest_rejects_before_blob_upload", func(t *testing.T) {
		reportPath := writeOverlayIngestFixture(t, "report.md", "# Report\nrevenue is 10\n")
		endpoint, blobCalls, ingestCalls := newSpy(t)
		stdout, stderr, err := overlayCLIRun(t, endpoint.URL, "",
			"--token", bearerToken,
			"overlay", "ingest",
			"--space", "/research",
			"--file", reportPath,
			"--delegation-token", delegationToken,
			"--json",
		)
		code, apiCode := overlayIngestErrorCode(t, err)
		if code != ExitAuth || apiCode != "FORBIDDEN" {
			t.Fatalf("error = code %d apiCode %q, want %d FORBIDDEN", code, apiCode, ExitAuth)
		}
		if got := blobCalls.Load(); got != 0 {
			t.Fatalf("delegated file ingest issued %d blob uploads, want 0", got)
		}
		if got := ingestCalls.Load(); got != 0 {
			t.Fatalf("delegated file ingest issued %d ingest submits, want 0", got)
		}
		if combined := stdout + stderr; strings.Contains(combined, delegationToken) || strings.Contains(combined, bearerToken) {
			t.Fatalf("delegated file ingest leaked credentials: %q", combined)
		}
	})

	t.Run("delegated_mixed_file_and_url_rejects_all_requests", func(t *testing.T) {
		reportPath := writeOverlayIngestFixture(t, "report.md", "# Report\nrevenue is 10\n")
		endpoint, blobCalls, ingestCalls := newSpy(t)
		_, _, err := overlayCLIRun(t, endpoint.URL, "",
			"--token", bearerToken,
			"overlay", "ingest",
			"--space", "/research",
			"--file", reportPath,
			"--url", "https://example.com/doc",
			"--delegation-token", delegationToken,
		)
		code, apiCode := overlayIngestErrorCode(t, err)
		if code != ExitAuth || apiCode != "FORBIDDEN" {
			t.Fatalf("error = code %d apiCode %q, want %d FORBIDDEN", code, apiCode, ExitAuth)
		}
		if got := blobCalls.Load(); got != 0 {
			t.Fatalf("delegated mixed ingest issued %d blob uploads, want 0", got)
		}
		if got := ingestCalls.Load(); got != 0 {
			t.Fatalf("delegated mixed ingest issued %d ingest submits, want 0", got)
		}
	})
}

func TestOverlayIngestCLI_StatusAndCancelWireContract(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/overlays/ingest/task-9":
			_, _ = fmt.Fprintln(w, `{"task_id":"task-9","space_path":"/research","status":"RUNNING"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/overlays/ingest/task-9/cancel":
			_, _ = fmt.Fprintln(w, `{"task_id":"task-9","space_path":"/research","status":"CANCELED"}`)
		default:
			http.NotFound(w, r)
		}
	})
	statusOut, _, err := overlayCLIRun(t, endpoint.URL, "", "overlay", "ingest-status", "task-9", "--json")
	if err != nil {
		t.Fatalf("ingest-status: %v", err)
	}
	if !strings.Contains(statusOut, `"status":"RUNNING"`) {
		t.Fatalf("status output = %q", statusOut)
	}
	cancelOut, _, err := overlayCLIRun(t, endpoint.URL, "", "overlay", "ingest-cancel", "task-9", "--json")
	if err != nil {
		t.Fatalf("ingest-cancel: %v", err)
	}
	if !strings.Contains(cancelOut, `"status":"CANCELED"`) {
		t.Fatalf("cancel output = %q", cancelOut)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(requests, ",") != "GET /api/v1/overlays/ingest/task-9,POST /api/v1/overlays/ingest/task-9/cancel" {
		t.Fatalf("requests = %v", requests)
	}
	if got := overlayIngestTaskPath("task/9", "/cancel"); got != "/api/v1/overlays/ingest/task%2F9/cancel" {
		t.Fatalf("escaped task path = %q", got)
	}
}

func TestOverlayIngestCLI_Adversarial(t *testing.T) {
	t.Run("empty_input_fails_fast_without_network", func(t *testing.T) {
		var calls atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		for _, args := range [][]string{
			{"overlay", "ingest", "--space", "/research"},
			{"overlay", "ingest", "--url", "https://example.com/doc"},
		} {
			_, _, err := overlayCLIRun(t, endpoint.URL, "", args...)
			code, _ := overlayIngestErrorCode(t, err)
			if code != ExitUsage {
				t.Fatalf("args %v exit code = %d, want %d", args, code, ExitUsage)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("empty input issued %d network calls, want 0", got)
		}
	})

	t.Run("partial_upload_failure_aborts_before_ingest_submit", func(t *testing.T) {
		firstPath := writeOverlayIngestFixture(t, "first.md", "first")
		missingPath := filepath.Join(t.TempDir(), "missing.md")
		var blobCalls, ingestCalls atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/blobs":
				blobCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintln(w, `{"blob_id":"blob-first","space_path":"/research","filename":"first.md"}`)
			case "/api/v1/overlays/ingest":
				ingestCalls.Add(1)
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprintln(w, `{"task_id":"should-not-happen","status":"QUEUED"}`)
			default:
				http.NotFound(w, r)
			}
		})
		_, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--file", firstPath, "--file", missingPath)
		if err == nil {
			t.Fatal("expected error for missing second file")
		}
		if got := ingestCalls.Load(); got != 0 {
			t.Fatalf("partial upload failure issued %d ingest submit calls, want 0", got)
		}
		if got := blobCalls.Load(); got != 1 {
			t.Fatalf("blob upload calls = %d, want 1", got)
		}
	})

	t.Run("invalid_mode_and_poll_interval_rejected_without_network", func(t *testing.T) {
		var calls atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		_, _, err := overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc", "--mode", "bogus")
		code, _ := overlayIngestErrorCode(t, err)
		if code != ExitUsage {
			t.Fatalf("invalid mode exit code = %d, want %d", code, ExitUsage)
		}
		_, _, err = overlayCLIRun(t, endpoint.URL, "",
			"overlay", "ingest", "--space", "/research", "--url", "https://example.com/doc", "--poll-interval", "0s")
		code, _ = overlayIngestErrorCode(t, err)
		if code != ExitUsage {
			t.Fatalf("invalid poll interval exit code = %d, want %d", code, ExitUsage)
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("invalid flags issued %d network calls, want 0", got)
		}
	})

	t.Run("empty_task_id_rejected_without_network", func(t *testing.T) {
		var calls atomic.Int64
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		for _, sub := range []string{"ingest-status", "ingest-cancel"} {
			_, _, err := overlayCLIRun(t, endpoint.URL, "", "overlay", sub, "   ")
			code, _ := overlayIngestErrorCode(t, err)
			if code != ExitUsage {
				t.Fatalf("%s blank id exit code = %d, want %d", sub, code, ExitUsage)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("blank task id issued %d network calls, want 0", got)
		}
	})
}
