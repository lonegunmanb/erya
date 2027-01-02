package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
	"gopkg.in/yaml.v3"
)

const (
	slice062ProcessID = "process_def:leasing"
	slice062Instance  = "process:leasing/302"
	slice062Effective = "2026-12-21T14:35:07Z"
	slice062Known     = "2026-12-22T08:40:13Z"
	slice062Space     = "/notes"
	slice062Principal = "user:editor"
	slice062Meta      = "[[process_meta:process_def:leasing|Leasing]]"
	slice062Initial   = "[[state:pending*initial|Pending]]"
	slice062Terminal  = "[[state:viewed*terminal|Viewed]]"
	slice062Edge      = "[[transition:view(pending->viewed)@on:type:Viewing|View]]"
)

const (
	slice062HelperEnv     = "ERYA_SLICE062_HELPER_SUBPROCESS"
	slice062HelperArgsEnv = "ERYA_SLICE062_HELPER_ARGS"
)

func TestProcessCLI_SubprocessHelper(t *testing.T) {
	if os.Getenv(slice062HelperEnv) != "1" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv(slice062HelperArgsEnv)), &args); err != nil {
		fmt.Fprintf(os.Stderr, "decode helper args: %v\n", err)
		os.Exit(2)
	}
	err := ExecuteContext(context.Background(), args, os.Stdin, os.Stdout, os.Stderr)
	os.Exit(ExitCode(err))
}

func TestProcessCLI(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	t.Run("cli_wiki_export_edit_and_import_roundtrip", testSlice062WikiRoundtrip)
	t.Run("cli_process_replay_and_diff_json_output", testSlice062ProcessJSON)
	t.Run("cli_validate_syntax_error_exits_nonzero", testSlice062ValidateSyntaxError)
	t.Run("diagnostic_oracle", testSlice062DiagnosticOracle)
	t.Run("entity_create_kind", testSlice062EntityCreateKind)
}

func TestProcessCLI_Adversarial(t *testing.T) {
	// Probe 1 (Sibling Entrypoints): cli_import_mismatched_frontmatter_id_aborts reads source and destinations via wiki get around each import.
	// Probe 2 (Key/Quota Collision): cli_import_mismatched_frontmatter_id_aborts tests distinct IDs sharing a kind and revision and an occupied copy destination; no CLI quota is allocated.
	// Probe 3 (Independent Oracles): cli_import_mismatched_frontmatter_id_aborts records all mutation attempts at the HTTP boundary and reads back revisions.
	// Probe 4 (Fault-Rollback Purity): cli_import_mismatched_frontmatter_id_aborts requires zero writes for invalid metadata and rejected copies.
	// Probe 5 (Zero-Bypass External Seam): replay_coverage_and_streams/process_streams captures the erya binary's stdout, stderr, and exit status over real HTTP.
	t.Setenv("ERYA_JSON", "")
	t.Run("cli_import_mismatched_frontmatter_id_aborts", testSlice062ImportBinding)
	t.Run("replay_coverage_and_streams", testSlice062ReplayCoverage)
}

func slice062Args(endpoint string, args ...string) []string {
	return append([]string{"--server", endpoint, "--principal-kind", "USER", "--identity", slice062Principal,
		"--token=", "--on-behalf-of=", "--batch-id=", "--timeout=4s"}, args...)
}

// ExecuteContext and ExitCode are the entry and exit paths used by cmd/erya.
func runSlice062(t *testing.T, endpoint, stdin string, args ...string) runResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	err := ExecuteContext(ctx, slice062Args(endpoint, args...), strings.NewReader(stdin), &stdout, &stderr)
	return runResult{err: err, code: ExitCode(err), stdout: stdout.String(), stderr: stderr.String()}
}

func slice062Success(t *testing.T, result runResult) {
	t.Helper()
	if result.code != ExitOK || result.stderr != "" {
		t.Fatalf("expected success and empty stderr; exit=%d err=%v stdout=%q stderr=%q", result.code, result.err, result.stdout, result.stderr)
	}
}

func slice062JSONObject(t *testing.T, stdout string) {
	t.Helper()
	var object map[string]json.RawMessage
	// Unmarshal consumes the whole byte stream and rejects concatenated
	// objects, trailers, diagnostics, and array/scalar roots.
	if err := json.Unmarshal([]byte(stdout), &object); err != nil || object == nil {
		t.Fatalf("stdout is not one JSON object: %q (%v)", stdout, err)
	}
}

func slice062JSONEqual(t *testing.T, got string, want any) {
	t.Helper()
	slice062JSONObject(t, got)
	if err := wikiCLICompareJSON([]byte(got), want); err != nil {
		t.Fatal(err)
	}
}

func slice062File(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "編集 wiki.md")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type slice062Request struct {
	method, path, query, body string
}

type slice062HTTP struct {
	url   string
	mu    sync.Mutex
	calls []slice062Request
}

func newSlice062HTTP(t *testing.T, respond func(http.ResponseWriter, slice062Request)) *slice062HTTP {
	t.Helper()
	wire := new(slice062HTTP)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := slice062Request{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(body)}
		wire.mu.Lock()
		wire.calls = append(wire.calls, call)
		wire.mu.Unlock()
		if r.Header.Get(server.HeaderPrincipalKind) != "USER" || r.Header.Get(server.HeaderIdentityID) != slice062Principal {
			t.Errorf("unexpected principal headers on %s %s", call.method, call.path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		respond(w, call)
	}))
	t.Cleanup(endpoint.Close)
	wire.url = endpoint.URL
	return wire
}

func (wire *slice062HTTP) takeCalls() []slice062Request {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	calls := wire.calls
	wire.calls = nil
	return calls
}

func slice062CheckCall(t *testing.T, call slice062Request, method, path string, want any) {
	t.Helper()
	if call.method != method || call.path != path || call.query != "" {
		t.Fatalf("request = %s %s?%s, want %s %s", call.method, call.path, call.query, method, path)
	}
	slice062JSONEqual(t, call.body, want)
}

const slice062ProcessPath = "/api/v1/processes/process:leasing%2F302"

func slice062ReplayResponse(complete bool, reason string) json.RawMessage {
	coverageDetails := ""
	reached := 71
	if reason == "SOURCE_WATERMARKS_BEHIND" {
		reached = 70
	}
	if !complete {
		coverageDetails = fmt.Sprintf(`,"outcome":"INSUFFICIENT_COVERAGE","reason":%q`, reason)
	}
	return json.RawMessage(fmt.Sprintf(`{
		"state":"viewed", "projections":[], "held_candidates":[], "guard_truth":{"view":"TRUE"},
		"disputed_root_obs_ids":[], "conflict":false,
		"coverage_proof":{"window_closed":true,"source_watermarks":{"ledger":%d},"required_watermarks":{"ledger":71},
		"permissions_complete":%t,"not_truncated":%t},
		"input_coverage":{"complete":%t%s},
		"cost_metrics":{"rows_read":11,"schema_rows_read":3,"payload_bytes":391,"actor_wait_ms":2,"total_elapsed_ms":5}
	}`, reached, reason != "PERMISSIONS_INCOMPLETE", reason != "TRUNCATED", complete, coverageDetails))
}

func testSlice062ProcessJSON(t *testing.T) {
	replay := slice062ReplayResponse(true, "")
	diff := json.RawMessage(`{
		"changed_guards":[{"id":"eligible_viewing","old_version":5,"new_version":7}],
		"changed_roles":[], "changed_transitions":[],
		"replay":{"pinned":{"process_def_version":3,"state":"viewed","projections":[]},
		"target":{"process_def_version":19,"state":"pending","projections":[]}}
	}`)
	slice062JSONObject(t, string(replay))
	slice062JSONObject(t, string(diff))
	respond := func(w http.ResponseWriter, call slice062Request) {
		switch call.path {
		case slice062ProcessPath + "/replay":
			var req struct{ Dimension string }
			if err := json.Unmarshal([]byte(call.body), &req); err != nil {
				server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid replay request")
				return
			}
			if req.Dimension != "" && req.Dimension != "state" {
				server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "unsupported replay dimension")
				return
			}
			server.WriteJSON(w, http.StatusOK, replay)
		case slice062ProcessPath + "/diff-upgrade":
			server.WriteJSON(w, http.StatusOK, diff)
		default:
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "unexpected process route")
		}
	}
	wire := newSlice062HTTP(t, respond)
	for _, test := range []struct {
		name, path  string
		flags, body []string
		output      json.RawMessage
	}{
		{"replay", "/replay", []string{"--snapshot", "snapshot:old/71", "--dimension", "state"},
			[]string{`"verified_snapshot_id":"snapshot:old/71"`, `"dimension":"state"`}, replay},
		{"diff", "/diff-upgrade", []string{"--target-version", "19"}, []string{`"target_def_version":19`}, diff},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := []string{"process", test.name, slice062Instance, "--effective-at", slice062Effective, "--known-at", slice062Known, "--json"}
			wantBody := json.RawMessage(fmt.Sprintf(`{"effective_at":%q,"known_at":%q,%s}`, slice062Effective, slice062Known, strings.Join(test.body, ",")))
			result := runSlice062(t, wire.url, "", append(args, test.flags...)...)
			calls := wire.takeCalls()
			slice062Success(t, result)
			if len(calls) != 1 {
				t.Fatalf("process sent %d requests, want 1: %+v", len(calls), calls)
			}
			slice062CheckCall(t, calls[0], http.MethodPost, slice062ProcessPath+test.path, wantBody)
			slice062JSONEqual(t, result.stdout, test.output)
		})
	}
	t.Run("unsupported_dimension", func(t *testing.T) {
		path := slice062ProcessPath + "/replay"
		wantBody := json.RawMessage(fmt.Sprintf(`{"effective_at":%q,"known_at":%q,"verified_snapshot_id":"snapshot:old/71","dimension":"process"}`, slice062Effective, slice062Known))
		fixture := httptest.NewRecorder()
		respond(fixture, slice062Request{method: http.MethodPost, path: path, body: string(wantBody)})
		if fixture.Code != http.StatusBadRequest {
			t.Fatalf("fixture accepted unsupported dimension: HTTP %d", fixture.Code)
		}
		result := runSlice062(t, wire.url, "", "process", "replay", slice062Instance, "--effective-at", slice062Effective,
			"--known-at", slice062Known, "--snapshot", "snapshot:old/71", "--dimension", "process", "--json")
		calls := wire.takeCalls()
		switch len(calls) {
		case 0: // Local rejection is also valid.
		case 1:
			slice062CheckCall(t, calls[0], http.MethodPost, path, wantBody)
		default:
			t.Fatalf("unsupported dimension sent %d requests, want at most 1: %+v", len(calls), calls)
		}
		if result.code == ExitOK || !strings.Contains(strings.ToLower(result.stderr), "dimension") {
			t.Fatalf("unsupported dimension must fail with a diagnostic: %+v", result)
		}
	})
}

func testSlice062ReplayCoverage(t *testing.T) {
	reasons := map[string]string{
		"snapshot:complete":    "",
		"snapshot:permissions": "PERMISSIONS_INCOMPLETE",
		"snapshot:budget":      "TRUNCATED",
		"snapshot:lagging":     "SOURCE_WATERMARKS_BEHIND",
	}
	respond := func(w http.ResponseWriter, call slice062Request) {
		if call.method != http.MethodPost || call.path != slice062ProcessPath+"/replay" {
			server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "unexpected replay route")
			return
		}
		var req struct {
			Snapshot string `json:"verified_snapshot_id"`
		}
		err := json.Unmarshal([]byte(call.body), &req)
		reason, ok := reasons[req.Snapshot]
		if err != nil || !ok {
			server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "expected a fixture snapshot")
			return
		}
		server.WriteJSON(w, http.StatusOK, slice062ReplayResponse(reason == "", reason))
	}
	wire := newSlice062HTTP(t, respond)
	checkReplay := func(t *testing.T, snapshot string, jsonMode bool, run func([]string) runResult) {
		t.Helper()
		wantBody := json.RawMessage(fmt.Sprintf(`{"effective_at":%q,"known_at":%q,"verified_snapshot_id":%q}`, slice062Effective, slice062Known, snapshot))
		fixture := httptest.NewRecorder()
		respond(fixture, slice062Request{method: http.MethodPost, path: slice062ProcessPath + "/replay", body: string(wantBody)})
		if fixture.Code != http.StatusOK {
			t.Fatalf("replay fixture must return HTTP 200, got %d", fixture.Code)
		}
		reason := reasons[snapshot]
		wantResponse := json.RawMessage(fixture.Body.Bytes())
		slice062JSONObject(t, string(wantResponse))
		args := []string{"process", "replay", slice062Instance, "--effective-at", slice062Effective, "--known-at", slice062Known, "--snapshot", snapshot}
		if jsonMode {
			args = append(args, "--json")
		}
		result := run(args)
		calls := wire.takeCalls()
		if len(calls) != 1 {
			t.Fatalf("replay sent %d requests, want 1: %+v", len(calls), calls)
		}
		slice062CheckCall(t, calls[0], http.MethodPost, slice062ProcessPath+"/replay", wantBody)
		if reason == "" {
			slice062Success(t, result)
		} else {
			slice062CheckIncompleteReplay(t, result, reason)
		}
		if jsonMode {
			slice062JSONEqual(t, result.stdout, wantResponse)
		}
	}
	for _, tt := range []struct {
		name, snapshot string
		jsonMode       bool
	}{
		{"permissions_incomplete_json", "snapshot:permissions", true},
		{"budget_truncation_json", "snapshot:budget", true},
		{"budget_truncation_default_text", "snapshot:budget", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkReplay(t, tt.snapshot, tt.jsonMode, func(args []string) runResult {
				return runSlice062(t, wire.url, "", args...)
			})
		})
	}
	t.Run("process_streams", func(t *testing.T) {
		// Re-exec the compiled test binary as a real OS subprocess (same entry/exit
		// contract as cmd/erya/main.go) to prove stdout/stderr pipes and exit codes
		// without paying a 17s `go build ../../cmd/erya` inside unit tests.
		for _, tt := range []struct{ name, snapshot string }{
			{"complete", "snapshot:complete"},
			{"lagging_watermark", "snapshot:lagging"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				checkReplay(t, tt.snapshot, true, func(args []string) runResult {
					return runSlice062Binary(t, wire.url, args)
				})
			})
		}
	})
}

func slice062CheckIncompleteReplay(t *testing.T, result runResult, reason string) {
	t.Helper()
	diagnostic := strings.ToLower(result.stderr)
	explainsIncomplete := strings.Contains(diagnostic, strings.ToLower(reason)) || strings.Contains(diagnostic, "coverage")
	if reason == "TRUNCATED" {
		explainsIncomplete = explainsIncomplete || strings.Contains(diagnostic, "truncat") || strings.Contains(diagnostic, "budget")
	}
	if result.code == ExitOK || !explainsIncomplete {
		t.Fatalf("%s must fail with a stderr diagnostic: %+v", reason, result)
	}
}

func runSlice062Binary(t *testing.T, endpoint string, args []string) runResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	encodedArgs, err := json.Marshal(slice062Args(endpoint, args...))
	if err != nil {
		t.Fatalf("marshal helper args: %v", err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessCLI_SubprocessHelper$")
	cmd.Env = append(os.Environ(),
		slice062HelperEnv+"=1",
		slice062HelperArgsEnv+"="+string(encodedArgs),
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() || ctx.Err() != nil {
		t.Fatalf("erya did not exit normally: %v (stdout=%q, stderr=%q)", err, stdout.String(), stderr.String())
	}
	return runResult{err: err, code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

type slice062Page struct {
	kind, markdown string
	version        uint64
}

func slice062WikiPath(id string) string { return "/api/v1/wiki/" + url.PathEscape(id) }

func slice062Wiki(t *testing.T, pages map[string]slice062Page) *slice062HTTP {
	t.Helper()
	var mu sync.Mutex
	return newSlice062HTTP(t, func(w http.ResponseWriter, call slice062Request) {
		mu.Lock()
		defer mu.Unlock()
		if call.method == http.MethodGet && call.path == "/api/v1/catalog" {
			registry := make(map[string]any, len(pages))
			for id, page := range pages {
				registry[id] = map[string]any{"entity_id": id, "owner_space_path": slice062Space, "object_kind": page.kind}
			}
			server.WriteJSON(w, http.StatusOK, map[string]any{"catalog": map[string]any{"entity_registry": registry}})
			return
		}
		if tail, ok := strings.CutPrefix(call.path, "/api/v1/wiki/"); ok {
			if call.method == http.MethodPost && strings.HasSuffix(tail, "/validate") {
				slice062ValidateFixture(w, call.body)
				return
			}
			id, err := url.PathUnescape(tail)
			if err == nil && slice062ServePage(w, call, pages, id) {
				return
			}
		}
		// The catalog actor has a registration DTO. No REST creation route
		// is frozen in this checkout, so this fixture verifies the write's
		// identity and kind without requiring a particular URL.
		if call.method == http.MethodPost && strings.HasPrefix(call.path, "/api/v1/") {
			slice062RegisterFixture(w, call.body, pages)
			return
		}
		server.WriteError(w, http.StatusNotFound, "NOT_FOUND", "unknown fixture resource")
	})
}

func slice062RegisterFixture(w http.ResponseWriter, body string, pages map[string]slice062Page) {
	var registration struct {
		ID       string `json:"entity_id"`
		Kind     string `json:"object_kind"`
		Markdown string `json:"content_markdown"`
	}
	if err := json.Unmarshal([]byte(body), &registration); err != nil || registration.ID == "" || registration.Kind == "" {
		server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "fixture registration needs entity_id and object_kind")
		return
	}
	if _, exists := pages[registration.ID]; exists {
		server.WriteError(w, http.StatusConflict, "ALREADY_EXISTS", "fixture entity already exists")
		return
	}
	page := slice062Page{kind: registration.Kind, markdown: registration.Markdown}
	if page.markdown != "" {
		page.version = 1
	}
	pages[registration.ID] = page
	server.WriteJSON(w, http.StatusCreated, map[string]any{"entity": map[string]any{
		"entity_id": registration.ID, "object_kind": registration.Kind, "owner_space_path": slice062Space,
	}})
}

func slice062ServePage(w http.ResponseWriter, call slice062Request, pages map[string]slice062Page, id string) bool {
	page, exists := pages[id]
	if !exists {
		return false
	}
	switch call.method {
	case http.MethodGet:
		server.WriteJSON(w, http.StatusOK, server.WikiReadResp{EntityID: id, OwnerSpacePath: slice062Space,
			Version: page.version, ContentMarkdown: page.markdown})
	case http.MethodPut:
		var req server.WikiPutReq
		if err := json.Unmarshal([]byte(call.body), &req); err != nil {
			server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "fixture wiki write must be JSON")
			return true
		}
		// Accept every revision here. A server CAS rejection would conceal a
		// missing CLI preflight guard for a mismatched base_revision.
		page.markdown, page.version = req.ContentMarkdown, page.version+1
		pages[id] = page
		server.WriteJSON(w, http.StatusOK, server.WikiPutResp{Document: &collab.WikiDocument{
			EntityID: id, Version: page.version, ContentMarkdown: page.markdown,
		}})
	default:
		return false
	}
	return true
}

func slice062ValidateFixture(w http.ResponseWriter, body string) {
	var req struct {
		Markdown string `json:"content_markdown"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil || req.Markdown == "" {
		server.WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "fixture validation needs content_markdown")
		return
	}
	result := collab.AnalyzeWikiMarkdown(req.Markdown, collab.PokaYokeOptions{})
	if result.Diagnostics == nil {
		result.Diagnostics = []collab.PokaYokeDiagnostic{}
	}
	details := map[string]any{"publishable": result.Publishable, "diagnostics": result.Diagnostics, "state_machine": result.StateMachine}
	if !result.Publishable {
		server.WriteErrorWithDetails(w, http.StatusBadRequest, server.ErrCodeInvalidWikiSyntax, "invalid wiki syntax", details)
		return
	}
	server.WriteJSON(w, http.StatusOK, details)
}

func slice062ReadPage(t *testing.T, wire *slice062HTTP, id string, want slice062Page) {
	t.Helper()
	result := runSlice062(t, wire.url, "", "wiki", "get", id, "--json")
	slice062Success(t, result)
	var read server.WikiReadResp
	if err := json.Unmarshal([]byte(result.stdout), &read); err != nil || read.EntityID != id || read.Version != want.version || read.ContentMarkdown != want.markdown {
		t.Fatalf("wiki get %q = %q (%v), want version %d and Markdown %q", id, result.stdout, err, want.version, want.markdown)
	}
}

type slice062FrontMatter struct {
	ID           string `yaml:"id"`
	Kind         string `yaml:"kind"`
	BaseRevision uint64 `yaml:"base_revision"`
}

func slice062OfflineFile(meta slice062FrontMatter, body string) string {
	return fmt.Sprintf("---\nid: %q\nkind: %q\nbase_revision: %d\n---\n%s", meta.ID, meta.Kind, meta.BaseRevision, body)
}

func slice062SplitExport(t *testing.T, raw string) (string, slice062FrontMatter, string) {
	t.Helper()
	after, ok := strings.CutPrefix(raw, "---\n")
	header, body, closed := strings.Cut(after, "\n---\n")
	if !ok || !closed {
		t.Fatalf("export must start with delimited YAML Front Matter: %q", raw)
	}
	var meta slice062FrontMatter
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		t.Fatalf("export Front Matter is not valid YAML: %v (%q)", err, header)
	}
	return "---\n" + header + "\n---\n", meta, body
}

func testSlice062WikiRoundtrip(t *testing.T) {
	const source = "# Leasing\n\n" + slice062Meta + "\n\n" + slice062Initial + "\n\n" + slice062Terminal + "\n\n" + slice062Edge + "\n"
	const edited = "# 内見手続き\n\n" + slice062Meta + "\n\n" + slice062Edge + "\n\n" + slice062Terminal + "\n\n" + slice062Initial + "\n"
	page := slice062Page{"process_definition", source, 37}
	wire := slice062Wiki(t, map[string]slice062Page{slice062ProcessID: page})
	slice062ReadPage(t, wire, slice062ProcessID, page)
	baseline := collab.AnalyzeWikiMarkdown(source, collab.PokaYokeOptions{})
	offline := collab.AnalyzeWikiMarkdown(edited, collab.PokaYokeOptions{})
	if !baseline.Publishable || !offline.Publishable || baseline.SemanticDigest == "" || baseline.SemanticDigest != offline.SemanticDigest {
		t.Fatalf("offline changes must preserve semantics; original=%+v edited=%+v", baseline, offline)
	}
	wantMeta := slice062FrontMatter{slice062ProcessID, page.kind, page.version}
	wire.takeCalls()
	exported := runSlice062(t, wire.url, "", "wiki", "export", slice062ProcessID)
	exportCalls := wire.takeCalls()
	fileBytes := slice062OfflineFile(wantMeta, edited)
	if exported.code == ExitOK {
		header, meta, content := slice062SplitExport(t, exported.stdout)
		if meta != wantMeta || content != source {
			t.Fatalf("export = (%+v, %q), want (%+v, %q)", meta, content, wantMeta, source)
		}
		fileBytes = header + edited
	}
	file := slice062File(t, fileBytes)
	validated := runSlice062(t, wire.url, "", "wiki", "validate", slice062ProcessID, "--file", file, "--json")
	validationCalls := wire.takeCalls()
	imported := runSlice062(t, wire.url, "", "wiki", "import", slice062ProcessID, "--file", file)
	importCalls := wire.takeCalls()
	slice062Success(t, exported)
	if !slice062HasRead(exportCalls, slice062WikiPath(slice062ProcessID)) {
		t.Fatalf("wiki export did not read the selected page: %+v", exportCalls)
	}
	slice062Success(t, validated)
	slice062JSONObject(t, validated.stdout)
	var validation struct {
		Publishable bool                        `json:"publishable"`
		Diagnostics []collab.PokaYokeDiagnostic `json:"diagnostics"`
		Machine     collab.StateMachineIR       `json:"state_machine"`
	}
	if err := json.Unmarshal([]byte(validated.stdout), &validation); err != nil || !validation.Publishable || len(validation.Diagnostics) != 0 || validation.Machine.ProcessDefID != slice062ProcessID {
		t.Fatalf("validation output = %s (%v)", validated.stdout, err)
	}
	if len(validationCalls) != 1 {
		t.Fatalf("validate sent %d requests, want 1: %+v", len(validationCalls), validationCalls)
	}
	slice062CheckCall(t, validationCalls[0], http.MethodPost, slice062WikiPath(slice062ProcessID)+"/validate", map[string]string{"content_markdown": edited})
	slice062Success(t, imported)
	slice062CheckWikiWrite(t, importCalls, slice062ProcessID, edited, page.version)
	slice062ReadPage(t, wire, slice062ProcessID, slice062Page{page.kind, edited, page.version + 1})
}

func slice062HasRead(calls []slice062Request, path string) bool {
	for _, call := range calls {
		if call.method == http.MethodGet && call.path == path {
			return true
		}
	}
	return false
}

func slice062Writes(calls []slice062Request) []slice062Request {
	var writes []slice062Request
	for _, call := range calls {
		switch call.method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			continue
		case http.MethodPost:
			if strings.HasPrefix(call.path, "/api/v1/wiki/") && strings.HasSuffix(call.path, "/validate") {
				continue
			}
		}
		writes = append(writes, call)
	}
	return writes
}

func slice062CheckWikiWrite(t *testing.T, calls []slice062Request, id, markdown string, revision uint64) {
	t.Helper()
	writes := slice062Writes(calls)
	if len(writes) != 1 || writes[0].method != http.MethodPut || writes[0].path != slice062WikiPath(id) || writes[0].query != "" {
		t.Fatalf("wiki import must write exactly once to %q: %+v", id, writes)
	}
	var req struct {
		BaseVersion *uint64 `json:"base_version"`
		Markdown    string  `json:"content_markdown"`
	}
	if err := json.Unmarshal([]byte(writes[0].body), &req); err != nil || req.BaseVersion == nil || *req.BaseVersion != revision || req.Markdown != markdown {
		t.Fatalf("wiki write = %s (%v), want revision %d and Markdown %q", writes[0].body, err, revision, markdown)
	}
}

func testSlice062ImportBinding(t *testing.T) {
	const sourceID, siblingID, copyID = "wiki:内見/source", "wiki:内見/sibling", "wiki:内見/copy"
	source := slice062Page{"event", "# Original\n", 42}
	sibling := slice062Page{"event", "# Sibling\n", 42}
	wire := slice062Wiki(t, map[string]slice062Page{sourceID: source, siblingID: sibling})
	slice062ReadPage(t, wire, sourceID, source)
	slice062ReadPage(t, wire, siblingID, sibling)
	slice062ReadMissingPage(t, wire, copyID)
	const body = "# 内見の記録\n\n編集済み。\n"
	matching := slice062OfflineFile(slice062FrontMatter{sourceID, source.kind, source.version}, body)
	checkRejected := func(t *testing.T, destination, file string, options ...string) {
		t.Helper()
		wire.takeCalls()
		args := []string{"wiki", "import", destination, "--file", file, "--json"}
		result := runSlice062(t, wire.url, "", append(args, options...)...)
		if writes := slice062Writes(wire.takeCalls()); len(writes) != 0 {
			t.Fatalf("CE-09: rejected import attempted writes: %+v", writes)
		}
		slice062ReadPage(t, wire, sourceID, source)
		slice062ReadPage(t, wire, siblingID, sibling)
		slice062ReadMissingPage(t, wire, copyID)
		if result.code == ExitOK || result.stdout != "" || strings.TrimSpace(result.stderr) == "" {
			t.Fatalf("CE-09: rejected import must fail with stderr and no stdout: %+v", result)
		}
	}
	for _, test := range []struct {
		name string
		meta slice062FrontMatter
	}{
		{"id", slice062FrontMatter{siblingID, source.kind, source.version}},
		{"kind", slice062FrontMatter{sourceID, "type", source.version}},
		{"base_revision", slice062FrontMatter{sourceID, source.kind, source.version - 1}},
	} {
		t.Run("mismatched_"+test.name, func(t *testing.T) {
			checkRejected(t, sourceID, slice062File(t, slice062OfflineFile(test.meta, body)))
		})
	}
	for _, key := range []string{"id", "kind", "base_revision"} {
		t.Run("missing_"+key, func(t *testing.T) {
			before, value, found := strings.Cut(matching, "\n"+key+": ")
			_, after, ended := strings.Cut(value, "\n")
			if !found || !ended {
				t.Fatalf("matching fixture is missing header field %q", key)
			}
			checkRejected(t, sourceID, slice062File(t, before+"\n"+after))
		})
	}
	file := slice062File(t, matching)
	t.Run("copy_without_as_new", func(t *testing.T) {
		checkRejected(t, copyID, file)
	})
	t.Run("as_new_occupied", func(t *testing.T) {
		checkRejected(t, siblingID, file, "--as-new")
	})
	t.Run("as_new", func(t *testing.T) {
		wire.takeCalls()
		result := runSlice062(t, wire.url, "", "wiki", "import", copyID, "--file", file, "--as-new")
		writes := slice062Writes(wire.takeCalls())
		slice062ReadPage(t, wire, sourceID, source)
		slice062ReadPage(t, wire, siblingID, sibling)
		slice062Success(t, result)
		if len(writes) < 1 || len(writes) > 2 {
			t.Fatalf("--as-new should register a copy and write its Markdown once: %+v", writes)
		}
		slice062CheckRegistration(t, writes[0], copyID, source.kind)
		if len(writes) == 2 {
			slice062CheckWikiWrite(t, writes[1:], copyID, body, 0)
		}
		slice062ReadPage(t, wire, copyID, slice062Page{source.kind, body, 1})
	})
	t.Run("matching_frontmatter", func(t *testing.T) {
		wire.takeCalls()
		result := runSlice062(t, wire.url, "", "wiki", "import", sourceID, "--file", file)
		calls := wire.takeCalls()
		slice062Success(t, result)
		slice062CheckWikiWrite(t, calls, sourceID, body, source.version)
		slice062ReadPage(t, wire, sourceID, slice062Page{source.kind, body, source.version + 1})
	})
}

func slice062ReadMissingPage(t *testing.T, wire *slice062HTTP, id string) {
	t.Helper()
	if got := runSlice062(t, wire.url, "", "wiki", "get", id); got.code != ExitNotFound {
		t.Fatalf("wiki page %q must be absent: %+v", id, got)
	}
}

func testSlice062ValidateSyntaxError(t *testing.T) {
	const markdown = "# Leasing\n" + slice062Meta + "\n" + slice062Initial + "\n" + slice062Terminal + "\n" + slice062Edge +
		"\n  [[transition:reopen(viewed->pending)@on:type:Viewing|Reopen]]\n"
	fixture := collab.AnalyzeWikiMarkdown(markdown, collab.PokaYokeOptions{})
	if fixture.Publishable || len(fixture.Diagnostics) != 1 || fixture.Diagnostics[0].Axis != 3 || fixture.Diagnostics[0].Code != "TERMINAL_OUTEDGE" ||
		fixture.Diagnostics[0].Position.Line != 6 || fixture.Diagnostics[0].Position.Col != 3 {
		t.Fatalf("fixture must independently produce one axis 3 TERMINAL_OUTEDGE diagnostic at 6:3: %+v", fixture)
	}
	wire := newSlice062HTTP(t, func(w http.ResponseWriter, call slice062Request) {
		slice062ValidateFixture(w, call.body)
	})
	result := runSlice062(t, wire.url, "", "wiki", "validate", slice062ProcessID, "--file", slice062File(t, markdown), "--json")
	calls := wire.takeCalls()
	if len(calls) != 1 {
		t.Fatalf("validate sent %d requests, want 1: %+v", len(calls), calls)
	}
	slice062CheckCall(t, calls[0], http.MethodPost, slice062WikiPath(slice062ProcessID)+"/validate", map[string]string{"content_markdown": markdown})
	if result.code == ExitOK || result.stdout != "" || !slice062HasValidateDiagnostic(result.stderr) {
		t.Fatalf("invalid Markdown must exit nonzero with empty stdout and one axis 3 TERMINAL_OUTEDGE diagnostic at 6:3 on stderr: %+v", result)
	}
}

func slice062HasValidateDiagnostic(stderr string) bool {
	payload := strings.TrimPrefix(strings.TrimSpace(stderr), "erya: ")
	payload = strings.TrimPrefix(payload, server.ErrCodeInvalidWikiSyntax+": ")
	payload = strings.TrimPrefix(payload, "invalid wiki syntax: ")
	var result struct {
		Diagnostics []collab.PokaYokeDiagnostic `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(payload), &result); err != nil || len(result.Diagnostics) != 1 {
		return false
	}
	d := result.Diagnostics[0]
	return d.Axis == 3 && d.Code == "TERMINAL_OUTEDGE" && d.Position.Line == 6 && d.Position.Col == 3
}

func testSlice062DiagnosticOracle(t *testing.T) {
	const prefix = "erya: " + server.ErrCodeInvalidWikiSyntax + ": invalid wiki syntax: "
	const valid = `{"diagnostics":[{"axis":3,"code":"TERMINAL_OUTEDGE","position":{"line":6,"col":3}}]}`
	for _, tt := range []struct {
		name, payload string
		want          bool
	}{
		{"correct_record", valid, true},
		{"wrong_coordinates", `{"diagnostics":[{"axis":3,"code":"TERMINAL_OUTEDGE","position":{"line":60,"col":30}}]}`, false},
		{"separate_records", `{"diagnostics":[{"axis":3,"code":"TERMINAL_OUTEDGE"},{"position":{"line":6,"col":3}}]}`, false},
		{"wrong_axis", strings.Replace(valid, `"axis":3`, `"axis":2`, 1), false},
		{"unstructured", "axis 3 TERMINAL_OUTEDGE at 6:3", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := slice062HasValidateDiagnostic(prefix + tt.payload + "\n"); got != tt.want {
				t.Fatalf("diagnostic accepted=%t, want %t for %s", got, tt.want, tt.payload)
			}
		})
	}
}

func slice062CheckRegistration(t *testing.T, call slice062Request, id, kind string) {
	t.Helper()
	var request map[string]json.RawMessage
	var gotID, gotKind string
	if err := json.Unmarshal([]byte(call.body), &request); err != nil || call.method != http.MethodPost ||
		!strings.HasPrefix(call.path, "/api/v1/") || json.Unmarshal(request["entity_id"], &gotID) != nil ||
		json.Unmarshal(request["object_kind"], &gotKind) != nil || gotID != id || gotKind != kind {
		t.Fatalf("registration request = %+v, want entity_id=%q and object_kind=%q", call, id, kind)
	}
}

func testSlice062EntityCreateKind(t *testing.T) {
	wire := slice062Wiki(t, map[string]slice062Page{})
	for _, kind := range []string{"entity", "type", "event", "process_definition", "process_instance", "invalid_kind"} {
		t.Run(kind, func(t *testing.T) {
			// Every ID has the same legacy prefix, independent of the flag.
			id := "entry:" + kind
			if before := runSlice062(t, wire.url, "", "wiki", "get", id); before.code != ExitNotFound {
				t.Fatalf("create fixture already contains %q: %+v", id, before)
			}
			wire.takeCalls()
			result := runSlice062(t, wire.url, "", "entity", "create", id, "--space", slice062Space, "--kind", kind)
			writes := slice062Writes(wire.takeCalls())
			if kind == "invalid_kind" {
				if result.code == ExitOK || len(writes) != 0 {
					t.Fatalf("invalid --kind must fail without writing: %+v, writes: %+v", result, writes)
				}
				return
			}
			slice062Success(t, result)
			if len(writes) != 1 {
				t.Fatalf("entity create sent %d writes, want 1: %+v", len(writes), writes)
			}
			slice062CheckRegistration(t, writes[0], id, kind)
		})
	}
}

func TestProcessCLI_DiffOptionalCut(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	wire := newSlice062HTTP(t, func(w http.ResponseWriter, call slice062Request) {
		var cut struct {
			EffectiveAt string `json:"effective_at"`
			KnownAt     string `json:"known_at"`
		}
		if err := json.Unmarshal([]byte(call.body), &cut); err != nil || cut.EffectiveAt == "" || cut.KnownAt == "" {
			t.Errorf("diff must send resolved RFC3339 cut values: %s", call.body)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, err := time.Parse(time.RFC3339, cut.EffectiveAt); err != nil {
			t.Errorf("effective_at %q is not RFC3339: %v", cut.EffectiveAt, err)
		}
		if _, err := time.Parse(time.RFC3339, cut.KnownAt); err != nil {
			t.Errorf("known_at %q is not RFC3339: %v", cut.KnownAt, err)
		}
		server.WriteJSON(w, http.StatusOK, json.RawMessage(`{"changed_guards":[],"changed_roles":[],"changed_transitions":[],"replay":{"pinned":null,"target":null}}`))
	})
	before := time.Now().UTC().Add(-time.Second)
	for _, test := range []struct {
		name          string
		flags         []string
		wantEffective string
		wantKnown     string
		wantNow       bool
	}{
		{"neither_defaults_to_now", nil, "", "", true},
		{"effective_only_known_defaults_to_effective", []string{"--effective-at", slice062Effective}, slice062Effective, slice062Effective, false},
		{"known_only_effective_defaults_to_known", []string{"--known-at", slice062Known}, slice062Known, slice062Known, false},
		{"both_preserved", []string{"--effective-at", slice062Effective, "--known-at", slice062Known}, slice062Effective, slice062Known, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire.takeCalls()
			args := append([]string{"process", "diff", slice062Instance, "--target-version", "2", "--json"}, test.flags...)
			result := runSlice062(t, wire.url, "", args...)
			slice062Success(t, result)
			slice062JSONObject(t, result.stdout)
			calls := wire.takeCalls()
			if len(calls) != 1 {
				t.Fatalf("diff sent %d requests, want 1: %+v", len(calls), calls)
			}
			var cut struct {
				TargetDefVersion uint64 `json:"target_def_version"`
				EffectiveAt      string `json:"effective_at"`
				KnownAt          string `json:"known_at"`
			}
			if err := json.Unmarshal([]byte(calls[0].body), &cut); err != nil {
				t.Fatalf("decode diff request %s: %v", calls[0].body, err)
			}
			if cut.TargetDefVersion != 2 {
				t.Fatalf("target_def_version = %d, want 2", cut.TargetDefVersion)
			}
			if test.wantNow {
				after := time.Now().UTC().Add(time.Second)
				for name, value := range map[string]string{"effective_at": cut.EffectiveAt, "known_at": cut.KnownAt} {
					parsed, err := time.Parse(time.RFC3339, value)
					if err != nil || parsed.Before(before) || parsed.After(after) {
						t.Fatalf("%s default %q not within [%v, %v]: %v", name, value, before, after, err)
					}
				}
				return
			}
			if cut.EffectiveAt != test.wantEffective || cut.KnownAt != test.wantKnown {
				t.Fatalf("cut = (%q, %q), want (%q, %q)", cut.EffectiveAt, cut.KnownAt, test.wantEffective, test.wantKnown)
			}
		})
	}
	t.Run("replay_still_requires_both_time_flags", func(t *testing.T) {
		for _, flags := range [][]string{nil, {"--effective-at", slice062Effective}, {"--known-at", slice062Known}} {
			wire.takeCalls()
			args := append([]string{"process", "replay", slice062Instance, "--json"}, flags...)
			result := runSlice062(t, wire.url, "", args...)
			if result.code == ExitOK || len(wire.takeCalls()) != 0 {
				t.Fatalf("replay with flags %v must fail without a request: %+v", flags, result)
			}
		}
	})
}

func TestProcessCLI_DiffExplicitBlankCutRejected(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	wire := newSlice062HTTP(t, func(w http.ResponseWriter, _ slice062Request) {
		server.WriteJSON(w, http.StatusOK, json.RawMessage(`{"changed_guards":[],"changed_roles":[],"changed_transitions":[],"replay":{"pinned":null,"target":null}}`))
	})
	for _, test := range []struct {
		name  string
		flags []string
		flag  string
	}{
		{"blank_effective_at", []string{"--effective-at", "", "--known-at", slice062Known}, "--effective-at"},
		{"whitespace_known_at", []string{"--effective-at", slice062Effective, "--known-at", "  "}, "--known-at"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire.takeCalls()
			args := append([]string{"process", "diff", slice062Instance, "--target-version", "2", "--json"}, test.flags...)
			result := runSlice062(t, wire.url, "", args...)
			calls := wire.takeCalls()
			if result.code != ExitUsage || result.stdout != "" || !strings.Contains(result.stderr, test.flag) || len(calls) != 0 {
				t.Fatalf("explicit blank %s must fail before HTTP: exit=%d stdout=%q stderr=%q calls=%+v",
					test.flag, result.code, result.stdout, result.stderr, calls)
			}
		})
	}
}

func TestProcessCLI_DiffTextDetails(t *testing.T) {
	t.Setenv("ERYA_JSON", "")
	const output = `{
		"changed_guards":[{"id":"eligible_viewing","old_version":5,"new_version":7}],
		"changed_roles":[{"name":"reviewer","old_type_id":"type:old_reviewer","new_type_id":"type:new_reviewer"}],
		"changed_transitions":[{"id":"approve","old_id":"approve_old","change":"modified","old_from_state":"pending","old_to_state":"viewed","old_event_kind":"type:OldEvent","old_guard_rule_id":"guard:old","old_match_clause":"#match:customer","new_from_state":"approved","new_to_state":"archived","new_event_kind":"type:NewEvent","new_guard_rule_id":"guard:new","new_match_clause":"#match:property"}],
		"replay":{"pinned":{"process_def_version":3,"state":"viewed","projections":[]},"target":{"process_def_version":19,"state":"pending","projections":[]}}
	}`
	wire := newSlice062HTTP(t, func(w http.ResponseWriter, _ slice062Request) {
		server.WriteJSON(w, http.StatusOK, json.RawMessage(output))
	})
	result := runSlice062(
		t, wire.url, "", "process", "diff", slice062Instance,
		"--target-version", "19", "--effective-at", slice062Effective, "--known-at", slice062Known,
	)
	slice062Success(t, result)
	for _, want := range []string{
		"guard eligible_viewing", "old_version=5", "new_version=7",
		"role reviewer", "old_type_id=type:old_reviewer", "new_type_id=type:new_reviewer",
		"transition approve", "change=modified", "old_id=approve_old",
		"old_from=pending", "old_to=viewed", "old_event=type:OldEvent", "old_guard=guard:old", "old_match=#match:customer",
		"new_from=approved", "new_to=archived", "new_event=type:NewEvent", "new_guard=guard:new", "new_match=#match:property",
		"pinned={", `"state":"viewed"`, "target={", `"state":"pending"`,
	} {
		if !strings.Contains(result.stdout, want) {
			t.Fatalf("default diff text output missing %q: %q", want, result.stdout)
		}
	}
}
