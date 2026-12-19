//go:build with_tla

package actorrt

import (
	"encoding/json"
	"io"
	"os"
	"sync"
)

type transitionTraceRecord struct {
	ActorType string `json:"actor_type"`
	ActorID   string `json:"actor_id"`
	Action    string `json:"action"`
	Control   any    `json:"control"`
	OutboxLen int    `json:"outbox_len"`
}

var (
	traceMu     sync.Mutex
	traceWriter io.Writer
)

// SetTraceWriter sets the destination writer for NDJSON transition traces.
// Passing nil disables writer output and falls back to ERYA_TLA_TRACE_FILE.
func SetTraceWriter(w io.Writer) {
	traceMu.Lock()
	defer traceMu.Unlock()
	traceWriter = w
}

func EmitTransitionTrace(actorType, actorID, action string, control any, outboxLen int) {
	line, err := json.Marshal(transitionTraceRecord{
		ActorType: actorType,
		ActorID:   actorID,
		Action:    action,
		Control:   control,
		OutboxLen: outboxLen,
	})
	if err != nil {
		return
	}
	line = append(line, '\n')

	traceMu.Lock()
	defer traceMu.Unlock()
	if traceWriter != nil {
		_, _ = traceWriter.Write(line)
		return
	}
	path := os.Getenv("ERYA_TLA_TRACE_FILE")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = file.Write(line)
	_ = file.Close()
}
