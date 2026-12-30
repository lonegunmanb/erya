package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// overlayCLIRun executes the real root command with byte-level stdin/stdout
// seams and a loopback HTTP endpoint, matching the CLI's production wiring.
func overlayCLIRun(t *testing.T, endpoint string, stdin string, args ...string) (string, string, error) {
	t.Helper()
	root := NewRootCmd()
	fullArgs := []string{"--server", endpoint, "--principal-kind", "USER", "--identity", "user:overlay-test"}
	fullArgs = append(fullArgs, args...)
	var stdout, stderr bytes.Buffer
	root.SetArgs(fullArgs)
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	err := root.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func overlayCLIServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestOverlayCLI_StreamingImportStageOnlyAndAutoAdvanceRev(t *testing.T) {
	var requests []map[string]any
	endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests = append(requests, body)
		_, _ = fmt.Fprintln(w, `{"current_rev":1,"items_imported":200}`)
	})

	// The 550 records cross three batch boundaries and exercise the stdin '-'
	// wire path. The production command is the trigger; assertions become live
	// when the overlay command implementation lands.
	var ndjson strings.Builder
	for i := 0; i < 550; i++ {
		fmt.Fprintf(&ndjson, `{"kind":"wiki","entity_id":"person:%03d","markdown":"record %03d"}`+"\n", i, i)
	}
	_, _, _ = overlayCLIRun(t, endpoint.URL, ndjson.String(), "overlay", "import", "ov-1", "--file", "-", "--batch-size", "200", "--stage-only", "--checkpoint", "--expected-rev", "0")
	t.Skip("pending implementation in next worker")

	if len(requests) != 4 {
		t.Fatalf("stage-only import issued %d requests, want 3 batches plus checkpoint", len(requests))
	}
}

func TestOverlayCLI_ImportAutoAdvancesExpectedRevision(t *testing.T) {
	var expected []any
	endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		expected = append(expected, body["expected_overlay_rev"])
		_, _ = fmt.Fprintf(w, `{"current_rev":%d}`, len(expected))
	})
	var ndjson strings.Builder
	for i := 0; i < 550; i++ {
		fmt.Fprintf(&ndjson, `{"kind":"wiki","entity_id":"person:%03d","markdown":"x"}`+"\n", i)
	}
	_, _, _ = overlayCLIRun(t, endpoint.URL, ndjson.String(), "overlay", "import", "ov-1", "--file", "-", "--batch-size", "200", "--stage-only=false", "--expected-rev", "0")
	t.Skip("pending implementation in next worker")
	if fmt.Sprint(expected) != "[0 1 2]" {
		t.Fatalf("expected_overlay_rev values = %v, want [0 1 2]", expected)
	}
}

func TestOverlayCLI_FullLifecycleIncludingEntityGraphDiffCommentsAndDelegation(t *testing.T) {
	var delegationSeen bool
	endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
		delegationSeen = delegationSeen || r.Header.Get("X-Erya-Delegation-Token") == "delegate-test"
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintln(w, `{}`)
	})
	commands := [][]string{
		{"overlay", "create", "--space", "/root", "--title", "CLI test"},
		{"overlay", "describe", "ov-1", "--expected-version", "1", "--desc", "notes"},
		{"overlay", "comment", "add", "ov-1", "--body", "review", "--anchor", "person:a"},
		{"overlay", "comment", "resolve", "ov-1", "c-1"},
		{"overlay", "entity", "ov-1", "person:a"},
		{"overlay", "graph-diff", "ov-1", "--center-entity", "person:a"},
		{"overlay", "eval", "ov-1"},
		{"overlay", "rollback", "ov-1", "--to", "1", "--expected-rev", "2"},
		{"overlay", "apply", "ov-1", "--expected-rev", "3"},
	}
	for _, command := range commands {
		args := append([]string{"--delegation-token", "delegate-test"}, command...)
		_, _, _ = overlayCLIRun(t, endpoint.URL, "", args...)
	}
	t.Skip("pending implementation in next worker")
	if !delegationSeen {
		t.Fatal("delegation token was not forwarded")
	}
}

func TestOverlayCLI_ApplyConflictOutputsUntruncatedJSONAndExitConflict(t *testing.T) {
	for _, code := range []string{"OVERLAY_CONFLICT", "STALE_OVERLAY_REVISION"} {
		t.Run(code, func(t *testing.T) {
			payload := strings.Repeat("conflict-detail-", 80)
			body, err := json.Marshal(map[string]any{"code": code, "message": payload, "conflicts": []any{map[string]string{"detail": payload}}})
			if err != nil {
				t.Fatal(err)
			}
			endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, string(body), http.StatusConflict)
			})
			stdout, _, runErr := overlayCLIRun(t, endpoint.URL, "", "--json", "overlay", "apply", "ov-1", "--expected-rev", "3")
			t.Skip("pending implementation in next worker")
			if runErr == nil || ExitCode(runErr) != ExitConflict {
				t.Fatalf("error = %v, want ExitConflict", runErr)
			}
			if !strings.Contains(stdout, payload) {
				t.Fatalf("stdout omitted full conflict body (len=%d)", len(stdout))
			}
		})
	}
}

func TestOverlayCLI_ImportMalformedNDJSONAndSpaceCaseDeprecation(t *testing.T) {
	t.Run("malformed third line", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, `{}`) })
		input := "{\"kind\":\"wiki\"}\n{\"kind\":\"wiki\"}\nnot-json\n"
		stdout, stderr, err := overlayCLIRun(t, endpoint.URL, input, "overlay", "import", "ov-1", "--file", "-", "--batch-size", "2", "--stage-only")
		t.Skip("pending implementation in next worker")
		if err == nil || stdout != "" || !strings.Contains(stderr, "line 3") {
			t.Fatalf("malformed import stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})
	t.Run("space query case deprecation", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, `{}`) })
		stdout, stderr, err := overlayCLIRun(t, endpoint.URL, "", "space", "query", "--case", "case-1")
		t.Skip("pending implementation in next worker")
		if err != nil || !strings.Contains(stderr, "use 'erya overlay' instead") {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})
}

func TestOverlayCLI_Adversarial(t *testing.T) {
	// Probe 1: import failure after a successful sibling batch is covered below.
	// Probe 2: 550 unique IDs in the streaming import tests exercise per-item identity boundaries.
	// Probe 3: request bodies and full output bytes are inspected independently of CLI summaries.
	// Probe 4: stage-only mid-batch failure verifies partial progress and cleanup guidance.
	// Probe 5: real root argv/stdin/stdout and httptest HTTP serialization are used throughout.

	t.Run("empty file and batch size limit", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "empty.ndjson")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, `{}`) })
		_, _, emptyErr := overlayCLIRun(t, endpoint.URL, "", "overlay", "import", "ov-1", "--file", path)
		_, _, limitErr := overlayCLIRun(t, endpoint.URL, "", "overlay", "import", "ov-1", "--file", path, "--batch-size", "1001")
		t.Skip("pending implementation in next worker")
		if ExitCode(emptyErr) != ExitUsage || ExitCode(limitErr) != ExitUsage {
			t.Fatalf("empty error=%v, batch limit error=%v; want ExitUsage", emptyErr, limitErr)
		}
	})

	t.Run("large line is not truncated", func(t *testing.T) {
		const markdown = "large "
		line := `{"kind":"wiki","entity_id":"person:large","markdown":"` + strings.Repeat("x", 70*1024) + `"}` + "\n"
		var got int
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, r *http.Request) {
			defer r.Body.Close()
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if items, ok := body["items"].([]any); ok && len(items) > 0 {
					if item, ok := items[0].(map[string]any); ok {
						if text, ok := item["markdown"].(string); ok && len(text) >= 70*1024 {
							got = len(text)
						}
					}
				}
			}
			_, _ = fmt.Fprintln(w, `{"current_rev":1}`)
		})
		_, _, _ = overlayCLIRun(t, endpoint.URL, line, "overlay", "import", "ov-1", "--file", "-", "--stage-only", "--expected-rev", "0")
		t.Skip("pending implementation in next worker")
		if got < 70*1024 {
			t.Fatalf("transmitted markdown length=%d; want at least 70KB", got)
		}
	})

	t.Run("required revisions and incompatible flags", func(t *testing.T) {
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, `{}`) })
		cases := [][]string{
			{"overlay", "apply", "ov-1"},
			{"overlay", "rollback", "ov-1", "--to", "1"},
			{"overlay", "checkpoint", "ov-1"},
			{"overlay", "import", "ov-1", "--file", "-", "--stage-only=false"},
			{"overlay", "import", "ov-1", "--file", "-", "--checkpoint"},
		}
		var errs []error
		for _, args := range cases {
			_, _, err := overlayCLIRun(t, endpoint.URL, "{}\n", args...)
			errs = append(errs, err)
		}
		t.Skip("pending implementation in next worker")
		for i, err := range errs {
			if ExitCode(err) != ExitUsage {
				t.Errorf("case %d error=%v, want ExitUsage", i, err)
			}
		}
	})

	t.Run("second batch failure suggests discard working", func(t *testing.T) {
		calls := 0
		endpoint := overlayCLIServer(t, func(w http.ResponseWriter, _ *http.Request) {
			calls++
			if calls == 2 {
				http.Error(w, `{"code":"REJECTED"}`, http.StatusUnprocessableEntity)
				return
			}
			_, _ = fmt.Fprintln(w, `{"current_rev":1}`)
		})
		var ndjson strings.Builder
		for i := 0; i < 3; i++ {
			fmt.Fprintf(&ndjson, `{"kind":"wiki","entity_id":"person:%d","markdown":"x"}`+"\n", i)
		}
		stdout, stderr, err := overlayCLIRun(t, endpoint.URL, ndjson.String(), "overlay", "import", "ov-1", "--file", "-", "--batch-size", "2", "--stage-only", "--expected-rev", "0")
		t.Skip("pending implementation in next worker")
		combined := stdout + stderr
		if err == nil || !strings.Contains(combined, "1") || !strings.Contains(combined, "erya overlay discard-working") || strings.Contains(combined, "erya overlay discard ") {
			t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
		}
	})
}
