//go:build with_tla

package actorrt_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/actorrt"
)

type traceRecord struct {
	ActorType string         `json:"actor_type"`
	ActorID   string         `json:"actor_id"`
	Action    string         `json:"action"`
	Control   map[string]any `json:"control"`
	OutboxLen int            `json:"outbox_len"`
}

func parseTraceLines(t *testing.T, raw string) []traceRecord {
	t.Helper()
	var records []traceRecord
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec traceRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func TestTransitionTrace_NDJSONWriter(t *testing.T) {
	var buf bytes.Buffer
	actorrt.SetTraceWriter(&buf)
	t.Cleanup(func() { actorrt.SetTraceWriter(nil) })

	actorrt.EmitTransitionTrace("space", "a1", "Save", map[string]any{"counter": float64(3)}, 2)

	records := parseTraceLines(t, buf.String())
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.ActorType != "space" || rec.ActorID != "a1" || rec.Action != "Save" || rec.OutboxLen != 2 {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Control["counter"] != float64(3) {
		t.Fatalf("control = %v", rec.Control)
	}
}

func TestTransitionTrace_EnvFileFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.ndjson")
	t.Setenv("ERYA_TLA_TRACE_FILE", path)
	actorrt.SetTraceWriter(nil)
	t.Cleanup(func() { actorrt.SetTraceWriter(nil) })

	actorrt.EmitTransitionTrace("journal", "a2", "First", map[string]any{"n": 1}, 0)
	actorrt.EmitTransitionTrace("journal", "a2", "Second", map[string]any{"n": 2}, 1)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read trace file: %v", err)
	}
	records := parseTraceLines(t, string(raw))
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if records[0].Action != "First" || records[1].Action != "Second" || records[1].OutboxLen != 1 {
		t.Fatalf("records = %+v", records)
	}
}

func TestTransitionTrace_ConcurrentWrites(t *testing.T) {
	var buf bytes.Buffer
	actorrt.SetTraceWriter(&buf)
	t.Cleanup(func() { actorrt.SetTraceWriter(nil) })

	const workers = 8
	const perWorker = 10
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				actorrt.EmitTransitionTrace("space", fmt.Sprintf("w%d", worker), "Step", map[string]any{"i": i}, i)
			}
		}(w)
	}
	wg.Wait()

	records := parseTraceLines(t, buf.String())
	if len(records) != workers*perWorker {
		t.Fatalf("records = %d, want %d", len(records), workers*perWorker)
	}
}
