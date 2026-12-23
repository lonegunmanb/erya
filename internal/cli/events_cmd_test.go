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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

var eventsCLIAppendSeq atomic.Int64

func runEventsCLIContext(ctx context.Context, serverURL string, args ...string) runResult {
	cmd := NewRootCmd()
	var stdout, stderr bytes.Buffer
	fullArgs := append([]string{"--server", serverURL}, args...)
	cmd.SetArgs(fullArgs)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	executed, err := cmd.ExecuteContextC(ctx)
	if err != nil {
		safe := sanitizeReturnedError(
			err, executed, cmd, collectTokenCandidates(fullArgs, ""),
		)
		_, _ = fmt.Fprintln(&stderr, "erya: "+safe.Error())
		err = safe
	}
	return runResult{
		err:    err,
		code:   ExitCode(err),
		stdout: stdout.String(),
		stderr: stderr.String(),
	}
}

func newEventsScriptedServer(
	t *testing.T,
	handler func(attempt int, w http.ResponseWriter, r *http.Request),
) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := int(hits.Add(1))
		handler(attempt, w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

func writeStreamFrameLine(w http.ResponseWriter, frame server.StreamFrame) {
	raw, err := json.Marshal(frame)
	if err != nil {
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	_, _ = w.Write(append(raw, '\n'))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func cliStreamEventFrame(cursor, epoch uint64, spacePath, summary string) server.StreamFrame {
	rec := &domain.JournalRecord{
		Cursor:         cursor,
		JournalEpoch:   epoch,
		IdempotencyKey: fmt.Sprintf("key-%d", cursor),
		Event: domain.CognitiveEvent{
			Type:      domain.EventRevisionCommitted,
			SpacePath: spacePath,
			Summary:   summary,
			Actor:     cliAdminPrincipal,
		},
	}
	return server.StreamFrame{
		Kind:         server.FrameEvent,
		JournalEpoch: epoch,
		NextCursor:   cursor,
		Record:       rec,
	}
}

func appendJournalEvents(t *testing.T, env *cliTestEnv, events ...domain.CognitiveEvent) {
	t.Helper()
	resp, err := env.cluster.Journal().AppendBatch(context.Background(), journal.AppendBatchReq{
		MessageID: fmt.Sprintf("cli-events-%d", eventsCLIAppendSeq.Add(1)),
		Events:    events,
	})
	if err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}
	if !resp.Accepted {
		t.Fatalf("AppendBatch was not accepted: %+v", resp)
	}
}

func cliJournalEvent(spacePath, summary string) domain.CognitiveEvent {
	return domain.CognitiveEvent{
		Type:      domain.EventRevisionCommitted,
		SpacePath: spacePath,
		Summary:   summary,
		Actor:     cliAdminPrincipal,
	}
}

func drainEventsOutbox(t *testing.T, env *cliTestEnv) {
	t.Helper()
	if err := env.cluster.WaitOutboxDrained(5 * time.Second); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

func eventsPollCursor(t *testing.T, env *cliTestEnv, identity string) uint64 {
	t.Helper()
	res := runCLIOnEnv(t, env, "",
		"--identity", identity, "--json", "events", "poll", "--limit", "1000",
	)
	requireCLIExit(t, res, ExitOK)
	return decodeCLIJSON[domain.JournalPollResp](t, res.stdout).NextCursor
}

func decodeNDJSONFrames(t *testing.T, output string) []server.StreamFrame {
	t.Helper()
	if output == "" {
		return nil
	}
	if !strings.HasSuffix(output, "\n") {
		t.Fatalf("NDJSON output must end with newline: %q", output)
	}
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	frames := make([]server.StreamFrame, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			t.Fatalf("unexpected blank NDJSON line in %q", output)
		}
		var frame server.StreamFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func waitStreamRequest(t *testing.T, arrived <-chan struct{}) {
	t.Helper()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream request")
	}
}

func waitWatchResult(t *testing.T, results <-chan runResult) runResult {
	t.Helper()
	select {
	case res := <-results:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for events watch")
		return runResult{}
	}
}

func writeEventMutation(t *testing.T, env *cliTestEnv, suffix, summary string) {
	t.Helper()
	pid := "person:" + suffix
	obsID := "obs-" + suffix
	payload, err := json.Marshal(domain.WriteMutation{
		Observations: []domain.Observation{
			cliObservation(obsID, "/eng", summary, cliAdminPrincipal),
		},
		Mentions: []domain.ScopedMention{
			cliMention(pid, obsID, "person", "Person "+suffix),
		},
		Claims: []domain.Claim{
			cliClaim("claim-"+suffix, obsID, "flagged", []string{pid},
				domain.PolarityPositive, cliAdminPrincipal),
		},
	})
	if err != nil {
		t.Fatalf("marshal mutation: %v", err)
	}
	res := runCLIOnEnv(t, env, string(payload),
		"--identity", "user:admin", "--json",
		"space", "mutate", "/eng",
		"--summary", summary,
		"--file", "-",
	)
	requireCLIExit(t, res, ExitOK)
}

func TestEventsPoll_HappyPath_TableAndJSON(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/eng", false)
	seedCLIOntology(t, env)
	cliImportRoot(t, env, admin, "/eng")
	writeEventMutation(t, env, "a", "first write")
	writeEventMutation(t, env, "b", "second write")
	drainEventsOutbox(t, env)

	jsonRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin", "--json",
		"events", "poll", "--space", "/eng", "--limit", "100",
	)
	requireCLIExit(t, jsonRes, ExitOK)
	if jsonRes.stderr != "" {
		t.Fatalf("json poll stderr = %q, want empty", jsonRes.stderr)
	}
	resp := decodeCLIJSON[domain.JournalPollResp](t, jsonRes.stdout)
	if len(resp.Records) < 2 {
		t.Fatalf("poll returned %d records, want at least 2", len(resp.Records))
	}
	if resp.NextCursor == 0 {
		t.Fatal("poll NextCursor = 0, want > 0")
	}
	var summaries []string
	prevCursor := uint64(0)
	for _, rec := range resp.Records {
		if rec.Event.SpacePath != "/eng" {
			t.Fatalf("record space = %q, want /eng", rec.Event.SpacePath)
		}
		if rec.Cursor <= prevCursor {
			t.Fatalf("cursor %d not strictly increasing after %d", rec.Cursor, prevCursor)
		}
		prevCursor = rec.Cursor
		summaries = append(summaries, rec.Event.Summary)
	}
	joined := strings.Join(summaries, "\n")
	if !strings.Contains(joined, "first write") || !strings.Contains(joined, "second write") {
		t.Fatalf("poll summaries missing writes: %q", joined)
	}

	textRes := runCLIOnEnv(t, env, "",
		"--identity", "user:admin",
		"events", "poll", "--space", "/eng",
	)
	requireCLIExit(t, textRes, ExitOK)
	if textRes.stderr != "" {
		t.Fatalf("text poll stderr = %q, want empty", textRes.stderr)
	}
	for _, token := range []string{"CURSOR", "TYPE", "SPACE", "SUMMARY", "/eng", "first write", "second write"} {
		if !strings.Contains(textRes.stdout, token) {
			t.Fatalf("text poll output missing %q:\n%s", token, textRes.stdout)
		}
	}
}

func TestEventsWatch_HappyPath_OnceAndCount_CleanNDJSON(t *testing.T) {
	arrived := make(chan struct{}, 8)
	env := newCLIEnvWithHandlerWrap(t, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == eventsStreamPath {
				select {
				case arrived <- struct{}{}:
				default:
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	createSpace(t, env, userHeaders("user:admin"), "/eng", false)
	drainEventsOutbox(t, env)
	baseline := eventsPollCursor(t, env, "user:admin")

	t.Run("count_three", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		results := make(chan runResult, 1)
		go func() {
			results <- runEventsCLIContext(ctx, env.baseURL(),
				"--identity", "user:admin",
				"events", "watch", "--space", "/eng",
				"--after-cursor", strconv.FormatUint(baseline, 10),
				"--count", "3", "--reconnect-backoff", "5ms",
			)
		}()
		waitStreamRequest(t, arrived)
		appendJournalEvents(t, env,
			cliJournalEvent("/eng", "event-1"),
			cliJournalEvent("/eng", "event-2"),
			cliJournalEvent("/eng", "event-3"),
		)
		res := waitWatchResult(t, results)
		requireCLIExit(t, res, ExitOK)
		frames := decodeNDJSONFrames(t, res.stdout)
		if len(frames) != 3 {
			t.Fatalf("frame count = %d, want 3; stdout=%q stderr=%q",
				len(frames), res.stdout, res.stderr)
		}
		for i, frame := range frames {
			if frame.Kind != server.FrameEvent {
				t.Fatalf("frame %d kind = %q, want event", i, frame.Kind)
			}
			if frame.Record == nil {
				t.Fatalf("frame %d has nil Record", i)
			}
			want := fmt.Sprintf("event-%d", i+1)
			if frame.Record.Event.Summary != want {
				t.Fatalf("frame %d summary = %q, want %q", i,
					frame.Record.Event.Summary, want)
			}
		}
		if strings.Contains(res.stdout, "heartbeat") || strings.Contains(res.stdout, "erya:") {
			t.Fatalf("stdout contains heartbeat or log text: %q", res.stdout)
		}
	})

	t.Run("once", func(t *testing.T) {
		baselineOnce := eventsPollCursor(t, env, "user:admin")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		results := make(chan runResult, 1)
		go func() {
			results <- runEventsCLIContext(ctx, env.baseURL(),
				"--identity", "user:admin",
				"events", "watch", "--space", "/eng",
				"--after-cursor", strconv.FormatUint(baselineOnce, 10),
				"--once", "--reconnect-backoff", "5ms",
			)
		}()
		waitStreamRequest(t, arrived)
		appendJournalEvents(t, env, cliJournalEvent("/eng", "once-event"))
		res := waitWatchResult(t, results)
		requireCLIExit(t, res, ExitOK)
		frames := decodeNDJSONFrames(t, res.stdout)
		if len(frames) != 1 || frames[0].Record == nil ||
			frames[0].Record.Event.Summary != "once-event" {
			t.Fatalf("once frames = %+v stdout=%q", frames, res.stdout)
		}
	})
}

func TestEventsWatch_IncludeHeartbeats_EmitsHeartbeatFrames(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Connection", "close")
		if attempt == 1 {
			writeStreamFrameLine(w, server.StreamFrame{
				Kind:         server.FrameHeartbeat,
				JournalEpoch: 7,
				NextCursor:   42,
			})
			return
		}
		writeStreamFrameLine(w, cliStreamEventFrame(43, 7, "/eng", "after-heartbeat"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--include-heartbeats",
		"--count", "1", "--reconnect-backoff", "5ms", "--max-reconnects", "3",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2; stdout=%q stderr=%q", len(frames), res.stdout, res.stderr)
	}
	if frames[0].Kind != server.FrameHeartbeat || frames[0].NextCursor != 42 ||
		frames[0].JournalEpoch != 7 {
		t.Fatalf("first frame = %+v, want heartbeat cursor=42 epoch=7", frames[0])
	}
	if frames[1].Kind != server.FrameEvent || frames[1].Record == nil {
		t.Fatalf("second frame = %+v, want event", frames[1])
	}
	if hits.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("recorded queries = %d, want at least 2", len(queries))
	}
	if queries[1].Get("after_cursor") != "42" || queries[1].Get("expected_epoch") != "7" {
		t.Fatalf("reconnect query = %v, want after_cursor=42 expected_epoch=7", queries[1])
	}
}

func TestEventsWatch_GracefulCancel_ExitsZero(t *testing.T) {
	arrived := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan runResult, 1)
	go func() {
		results <- runEventsCLIContext(ctx, ts.URL,
			"--identity", "user:admin",
			"events", "watch", "--reconnect-backoff", "5ms",
		)
	}()
	waitStreamRequest(t, arrived)
	cancel()
	res := waitWatchResult(t, results)
	requireCLIExit(t, res, ExitOK)
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
}

func TestEventsWatch_InvalidFlags_ReturnExitUsage(t *testing.T) {
	ts, hits := newCountingServer(t, http.StatusOK, "{}")
	cases := []struct {
		name string
		args []string
	}{
		{"once_and_count", []string{"events", "watch", "--once", "--count", "2"}},
		{"negative_count", []string{"events", "watch", "--count", "-1"}},
		{"negative_limit", []string{"events", "watch", "--limit", "-1"}},
		{"negative_max_reconnects", []string{"events", "watch", "--max-reconnects", "-1"}},
		{"zero_reconnect_backoff", []string{"events", "watch", "--reconnect-backoff", "0s"}},
		{"max_backoff_below_backoff", []string{
			"events", "watch", "--reconnect-backoff", "100ms", "--max-reconnect-backoff", "10ms",
		}},
		{"poll_negative_limit", []string{"events", "poll", "--limit", "-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			args := append([]string{"--identity", "user:admin"}, tc.args...)
			res := runEventsCLIContext(ctx, ts.URL, args...)
			requireCLIExit(t, res, ExitUsage)
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
			if res.stderr == "" {
				t.Fatal("stderr is empty, want usage diagnostic")
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid flags made %d network requests, want 0", hits.Load())
	}
}

func TestEventsWatch_401And403FailFastWithoutRetry(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		wantExit int
		body     string
	}{
		{"bad_request_400", http.StatusBadRequest, ExitUsage,
			`{"code":"INVALID_ARGUMENT","message":"bad"}`},
		{"unauthorized_401", http.StatusUnauthorized, ExitAuth,
			`{"code":"UNAUTHORIZED","message":"no"}`},
		{"forbidden_403", http.StatusForbidden, ExitAuth,
			`{"code":"PERMISSION_DENIED","message":"no"}`},
		{"not_found_404", http.StatusNotFound, ExitNotFound,
			`{"code":"NOT_FOUND","message":"missing"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, hits := newCountingServer(t, tc.status, tc.body)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			res := runEventsCLIContext(ctx, ts.URL,
				"--identity", "user:admin",
				"events", "watch", "--max-reconnects", "5", "--reconnect-backoff", "5ms",
			)
			requireCLIExit(t, res, tc.wantExit)
			if hits.Load() != 1 {
				t.Fatalf("attempts = %d, want 1 (no retries)", hits.Load())
			}
			if res.stdout != "" {
				t.Fatalf("stdout = %q, want empty", res.stdout)
			}
		})
	}
}

func TestEventsWatch_MaxReconnectsExceeded_ReturnsExitGeneral(t *testing.T) {
	ts, hits := newCountingServer(t, http.StatusServiceUnavailable,
		`{"code":"UNAVAILABLE","message":"down"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--max-reconnects", "2",
		"--reconnect-backoff", "5ms", "--max-reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitGeneral)
	if hits.Load() != 3 {
		t.Fatalf("attempts = %d, want 3 (initial + 2 reconnects)", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if res.stderr == "" {
		t.Fatal("stderr is empty, want reconnect diagnostics")
	}
}

func TestEventsCLI_Adversarial(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{"reconnect_preserves_cursor_epoch_and_clears_tail_only",
			adversarialReconnectPreservesCursorEpochAndClearsTailOnly},
		{"gap_frame_exit_on_gap_returns_exit_conflict",
			adversarialGapFrameExitOnGapReturnsExitConflict},
		{"tail_only_disconnect_before_first_frame_preserved",
			adversarialTailOnlyDisconnectBeforeFirstFramePreserved},
		{"vault_fence_events_silently_filtered",
			adversarialVaultFenceEventsSilentlyFiltered},
		{"malformed_ndjson_line_never_corrupts_stdout",
			adversarialMalformedNDJSONLineNeverCorruptsStdout},
		{"redirect_refused_on_stream_client",
			adversarialRedirectRefusedOnStreamClient},
		{"malformed_redirect_location_is_terminal",
			adversarialMalformedRedirectLocationIsTerminal},
		{"truncated_fatal_status_body_keeps_exit_code",
			adversarialTruncatedFatalStatusBodyKeepsExitCode},
		{"fatal_status_body_timeout_keeps_exit_code",
			adversarialFatalStatusBodyTimeoutKeepsExitCode},
		{"invalid_stream_frames_never_emit_or_anchor_tail_only",
			adversarialInvalidStreamFramesNeverEmitOrAnchorTailOnly},
		{"control_frames_require_present_next_cursor",
			adversarialControlFramesRequirePresentNextCursor},
		{"poll_truncated_fatal_status_body_keeps_exit_code",
			adversarialPollTruncatedFatalStatusBodyKeepsExitCode},
		{"reserved_server_url_query_rejected",
			adversarialReservedServerURLQueryRejected},
		{"gateway_query_parameters_preserved_on_reconnect",
			adversarialGatewayQueryParametersPreservedOnReconnect},
		{"large_event_frame_above_64k_handled",
			adversarialLargeEventFrameAbove64KHandled},
		{"token_never_leaked_in_reconnect_stderr",
			adversarialTokenNeverLeakedInReconnectStderr},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

func adversarialReconnectPreservesCursorEpochAndClearsTailOnly(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Connection", "close")
		if attempt == 1 {
			writeStreamFrameLine(w, cliStreamEventFrame(5, 2, "/eng", "first"))
			return
		}
		writeStreamFrameLine(w, cliStreamEventFrame(6, 2, "/eng", "second"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--tail-only", "--count", "2",
		"--reconnect-backoff", "5ms", "--max-reconnects", "5",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 2 || frames[0].Record == nil || frames[1].Record == nil {
		t.Fatalf("frames = %+v, want 2 event frames", frames)
	}
	if frames[0].Record.Event.Summary != "first" || frames[1].Record.Event.Summary != "second" {
		t.Fatalf("summaries = %q,%q; want first,second",
			frames[0].Record.Event.Summary, frames[1].Record.Event.Summary)
	}
	if strings.Contains(res.stdout, "erya:") || strings.Contains(res.stdout, "reconnecting") {
		t.Fatalf("stdout contains diagnostics: %q", res.stdout)
	}
	if hits.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("recorded queries = %d, want 2", len(queries))
	}
	if queries[0].Get("tail_only") != "true" {
		t.Fatalf("first query = %v, want tail_only=true", queries[0])
	}
	if queries[1].Get("after_cursor") != "5" || queries[1].Get("expected_epoch") != "2" {
		t.Fatalf("second query = %v, want after_cursor=5 expected_epoch=2", queries[1])
	}
	if queries[1].Get("tail_only") != "" {
		t.Fatalf("second query has tail_only=%q, want cleared", queries[1].Get("tail_only"))
	}
}

func adversarialGapFrameExitOnGapReturnsExitConflict(t *testing.T) {
	gap := server.StreamFrame{
		Kind:         server.FrameGap,
		JournalEpoch: 3,
		NextCursor:   100,
		GapReason:    domain.GapEpochMismatch,
	}
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeStreamFrameLine(w, gap)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--exit-on-gap", "--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitConflict)
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 1 || frames[0].Kind != server.FrameGap ||
		frames[0].NextCursor != 100 || frames[0].JournalEpoch != 3 {
		t.Fatalf("gap frames = %+v stdout=%q", frames, res.stdout)
	}
	if res.stderr == "" {
		t.Fatal("stderr is empty, want gap diagnostic")
	}
}

func adversarialTailOnlyDisconnectBeforeFirstFramePreserved(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Connection", "close")
		if attempt == 1 {
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		writeStreamFrameLine(w, cliStreamEventFrame(9, 4, "/eng", "after-reconnect"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--tail-only", "--count", "1",
		"--reconnect-backoff", "5ms", "--max-reconnects", "3",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 1 || frames[0].Record == nil ||
		frames[0].Record.Event.Summary != "after-reconnect" {
		t.Fatalf("frames = %+v, want after-reconnect", frames)
	}
	if hits.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("recorded queries = %d, want 2", len(queries))
	}
	if queries[0].Get("tail_only") != "true" || queries[1].Get("tail_only") != "true" {
		t.Fatalf("tail_only missing: q1=%v q2=%v", queries[0], queries[1])
	}
}

func adversarialVaultFenceEventsSilentlyFiltered(t *testing.T) {
	env := newCLIEnv(t, false)
	admin := userHeaders("user:admin")
	createSpace(t, env, admin, "/vault", true)
	createSpace(t, env, admin, "/public", false)
	grantPermission(t, env, admin, "/vault", "user:admin", 7)
	grantPermission(t, env, admin, "/", "user:bob", 3)
	drainEventsOutbox(t, env)
	baseline := eventsPollCursor(t, env, "user:bob")
	appendJournalEvents(t, env,
		cliJournalEvent("/vault", "vault-secret-summary"),
		cliJournalEvent("/public", "public-visible-summary"),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, env.baseURL(),
		"--identity", "user:bob",
		"events", "watch", "--count", "1",
		"--after-cursor", strconv.FormatUint(baseline, 10),
		"--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 1 || frames[0].Record == nil ||
		frames[0].Record.Event.SpacePath != "/public" ||
		frames[0].Record.Event.Summary != "public-visible-summary" {
		t.Fatalf("frames = %+v, want only /public event", frames)
	}
	for _, out := range []string{res.stdout, res.stderr} {
		if strings.Contains(out, "/vault") || strings.Contains(out, "vault-secret") {
			t.Fatalf("vault details leaked in output: %q", out)
		}
	}
}

func adversarialMalformedNDJSONLineNeverCorruptsStdout(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Connection", "close")
		_, _ = io.WriteString(w, "not-json\n")
		writeStreamFrameLine(w, cliStreamEventFrame(1, 1, "/eng", "valid-after-malformed"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--count", "1",
		"--max-reconnects", "2",
		"--reconnect-backoff", "5ms", "--max-reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitGeneral)
	if hits.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("malformed input leaked to stdout: %q", res.stdout)
	}
	if res.stderr == "" {
		t.Fatal("stderr is empty, want malformed-frame diagnostic")
	}
}

func adversarialRedirectRefusedOnStreamClient(t *testing.T) {
	var evilHits atomic.Int64
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(evil.Close)
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL, http.StatusFound)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"--token", "redirect-secret-555",
		"events", "watch", "--max-reconnects", "5", "--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitGeneral)
	if hits.Load() != 1 {
		t.Fatalf("main server attempts = %d, want 1", hits.Load())
	}
	if evilHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests, want 0", evilHits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if strings.Contains(res.stderr, "redirect-secret-555") ||
		(res.err != nil && strings.Contains(res.err.Error(), "redirect-secret-555")) {
		t.Fatalf("token leaked in redirect failure: %q / %v", res.stderr, res.err)
	}
}

func adversarialMalformedRedirectLocationIsTerminal(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/sign-in/%")
		w.WriteHeader(http.StatusFound)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--max-reconnects", "5",
		"--reconnect-backoff", "5ms", "--max-reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitGeneral)
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if !strings.Contains(res.stderr, "redirect") {
		t.Fatalf("stderr = %q, want redirect refusal diagnostic", res.stderr)
	}
}

func adversarialTruncatedFatalStatusBodyKeepsExitCode(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer does not support hijacking")
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_, _ = buf.WriteString(
			"HTTP/1.1 403 Forbidden\r\n" +
				"Content-Type: application/json\r\n" +
				"Content-Length: 200\r\n" +
				"Connection: close\r\n\r\n" +
				`{"code":"PERMISSION_DENIED","message":"truncated-secret-body`,
		)
		_ = buf.Flush()
		_ = conn.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--max-reconnects", "5",
		"--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitAuth)
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if strings.Contains(res.stderr, "truncated-secret-body") {
		t.Fatalf("truncated body leaked to stderr: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "403") {
		t.Fatalf("stderr = %q, want status-based fallback", res.stderr)
	}
}

func adversarialFatalStatusBodyTimeoutKeepsExitCode(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"--timeout", "100ms",
		"events", "watch", "--max-reconnects", "5",
		"--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitAuth)
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("fatal body drain took %s, want bounded timeout", elapsed)
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
}

func adversarialInvalidStreamFramesNeverEmitOrAnchorTailOnly(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Connection", "close")
		switch attempt {
		case 1:
			_, _ = io.WriteString(w, "null\n")
		case 2:
			_, _ = io.WriteString(w, `{"foo":"bar"}`+"\n")
		default:
			writeStreamFrameLine(w, cliStreamEventFrame(8, 3, "/eng", "after-invalid"))
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--tail-only", "--count", "1",
		"--reconnect-backoff", "5ms", "--max-reconnects", "5",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 1 || frames[0].Kind != server.FrameEvent || frames[0].Record == nil ||
		frames[0].Record.Event.Summary != "after-invalid" {
		t.Fatalf("frames = %+v, want only valid event frame", frames)
	}
	if hits.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 3 {
		t.Fatalf("queries = %d, want 3", len(queries))
	}
	for i, q := range queries {
		if q.Get("tail_only") != "true" {
			t.Fatalf("query[%d] = %v, want tail_only=true until valid frame", i, q)
		}
	}
}

func adversarialControlFramesRequirePresentNextCursor(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Connection", "close")
		switch attempt {
		case 1:
			_, _ = io.WriteString(w, `{"kind":"heartbeat","journal_epoch":7}`+"\n")
		case 2:
			_, _ = io.WriteString(w, `{"kind":"heartbeat","journal_epoch":7,"next_cursor":null}`+"\n")
		case 3:
			_, _ = io.WriteString(w,
				`{"kind":"gap","journal_epoch":7,"gap_reason":"EPOCH_MISMATCH"}`+"\n")
		case 4:
			_, _ = io.WriteString(w, `{"kind":"heartbeat","journal_epoch":7,"next_cursor":0}`+"\n")
		default:
			writeStreamFrameLine(w, cliStreamEventFrame(8, 7, "/eng", "after-explicit-zero"))
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--tail-only", "--include-heartbeats", "--count", "1",
		"--reconnect-backoff", "5ms", "--max-reconnects", "5",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 2 || frames[0].Kind != server.FrameHeartbeat ||
		frames[0].JournalEpoch != 7 || frames[0].NextCursor != 0 ||
		frames[1].Kind != server.FrameEvent || frames[1].Record == nil ||
		frames[1].Record.Event.Summary != "after-explicit-zero" {
		t.Fatalf("frames = %+v, want explicit-zero heartbeat then event", frames)
	}
	if hits.Load() != 5 {
		t.Fatalf("attempts = %d, want 5", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 5 {
		t.Fatalf("queries = %d, want 5", len(queries))
	}
	for i := 0; i < 4; i++ {
		if queries[i].Get("tail_only") != "true" {
			t.Fatalf("query[%d] = %v, want tail_only=true before valid cursor", i, queries[i])
		}
	}
	if queries[4].Get("tail_only") != "" || queries[4].Get("expected_epoch") != "7" ||
		queries[4].Has("after_cursor") {
		t.Fatalf("query[4] = %v, want anchored epoch=7 without after_cursor or tail_only", queries[4])
	}
}

func adversarialPollTruncatedFatalStatusBodyKeepsExitCode(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer does not support hijacking")
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_, _ = buf.WriteString(
			"HTTP/1.1 403 Forbidden\r\n" +
				"Content-Type: application/json\r\n" +
				"Content-Length: 200\r\n" +
				"Connection: close\r\n\r\n" +
				`{"code":"PERMISSION_DENIED","message":"poll-truncated-secret`,
		)
		_ = buf.Flush()
		_ = conn.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "poll",
	)
	requireCLIExit(t, res, ExitAuth)
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if strings.Contains(res.stderr, "poll-truncated-secret") {
		t.Fatalf("truncated body leaked to stderr: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "403") {
		t.Fatalf("stderr = %q, want status-based fallback", res.stderr)
	}
}

func adversarialReservedServerURLQueryRejected(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	for _, rawQuery := range []string{
		"after_cursor=42", "expected_epoch=7", "space=%2Feng",
		"types=erya.revision.committed", "limit=1", "tail_only=true", "format=ndjson",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res := runEventsCLIContext(ctx, ts.URL+"?"+rawQuery,
			"--identity", "user:admin",
			"events", "watch", "--count", "1",
		)
		cancel()
		requireCLIExit(t, res, ExitUsage)
		if res.stdout != "" {
			t.Fatalf("%s: stdout = %q, want empty", rawQuery, res.stdout)
		}
		if !strings.Contains(res.stderr, "reserved") {
			t.Fatalf("%s: stderr = %q, want reserved-query diagnostic", rawQuery, res.stderr)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("reserved query made %d network requests, want 0", hits.Load())
	}
}

func adversarialGatewayQueryParametersPreservedOnReconnect(t *testing.T) {
	var mu sync.Mutex
	var queries []url.Values
	ts, hits := newEventsScriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		w.Header().Set("Connection", "close")
		if attempt == 1 {
			writeStreamFrameLine(w, cliStreamEventFrame(5, 2, "/eng", "first"))
			return
		}
		writeStreamFrameLine(w, cliStreamEventFrame(6, 2, "/eng", "second"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL+"?gateway=corp&tenant=blue",
		"--identity", "user:admin",
		"events", "watch", "--tail-only", "--count", "2",
		"--reconnect-backoff", "5ms", "--max-reconnects", "5",
	)
	requireCLIExit(t, res, ExitOK)
	if hits.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 2 {
		t.Fatalf("queries = %d, want 2", len(queries))
	}
	for i, q := range queries {
		if q.Get("gateway") != "corp" || q.Get("tenant") != "blue" {
			t.Fatalf("query[%d] = %v, want gateway/tenant preserved", i, q)
		}
	}
	if queries[1].Get("after_cursor") != "5" || queries[1].Get("expected_epoch") != "2" {
		t.Fatalf("reconnect query = %v, want cursor/epoch qualified", queries[1])
	}
}

func adversarialLargeEventFrameAbove64KHandled(t *testing.T) {
	large := strings.Repeat("A", 128*1024)
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeStreamFrameLine(w, cliStreamEventFrame(1, 1, "/eng", large))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"events", "watch", "--count", "1", "--reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitOK)
	frames := decodeNDJSONFrames(t, res.stdout)
	if len(frames) != 1 || frames[0].Record == nil ||
		frames[0].Record.Event.Summary != large {
		t.Fatalf("large frame not round-tripped; frames=%d stdout_len=%d",
			len(frames), len(res.stdout))
	}
	if hits.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", hits.Load())
	}
}

func adversarialTokenNeverLeakedInReconnectStderr(t *testing.T) {
	ts, hits := newEventsScriptedServer(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"UNAVAILABLE","message":"watch-secret-777"}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := runEventsCLIContext(ctx, ts.URL,
		"--identity", "user:admin",
		"--token", "watch-secret-777",
		"events", "watch", "--max-reconnects", "2",
		"--reconnect-backoff", "5ms", "--max-reconnect-backoff", "5ms",
	)
	requireCLIExit(t, res, ExitGeneral)
	if hits.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", hits.Load())
	}
	if res.stdout != "" {
		t.Fatalf("stdout = %q, want empty", res.stdout)
	}
	if strings.Contains(res.stderr, "watch-secret-777") ||
		(res.err != nil && strings.Contains(res.err.Error(), "watch-secret-777")) {
		t.Fatalf("token leaked in reconnect diagnostics: %q / %v", res.stderr, res.err)
	}
}
