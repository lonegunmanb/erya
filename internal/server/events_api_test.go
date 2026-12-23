package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/server"
)

var eventsTestBatchCounter atomic.Uint64

func appendTestEvents(t *testing.T, api *testAPI, events ...domain.CognitiveEvent) {
	t.Helper()
	resp, err := api.cluster.Journal().AppendBatch(context.Background(), journal.AppendBatchReq{
		MessageID: fmt.Sprintf("events-api-%d", eventsTestBatchCounter.Add(1)),
		Events:    events,
	})
	if err != nil {
		t.Fatalf("append journal events: %v", err)
	}
	if !resp.Accepted {
		t.Fatalf("journal append rejected: %+v", resp)
	}
}

func eventsTestEvent(eventType domain.EventType, spacePath, summary string) domain.CognitiveEvent {
	return domain.CognitiveEvent{
		Type:      eventType,
		SpacePath: spacePath,
		Summary:   summary,
		Actor: protocol.CallerPrincipal{
			Kind:       protocol.PrincipalUser,
			IdentityID: "user:admin",
		},
	}
}

const testOutboxDrainTimeout = 30 * time.Second

func waitEventsOutboxDrained(t *testing.T, api *testAPI) {
	t.Helper()
	if err := api.cluster.WaitOutboxDrained(testOutboxDrainTimeout); err != nil {
		t.Fatalf("WaitOutboxDrained: %v", err)
	}
}

func baselineEventPoll(t *testing.T, api *testAPI, headers map[string]string) domain.JournalPollResp {
	t.Helper()
	status, raw := api.do(t, http.MethodGet, "/api/v1/events/poll?limit=1000", headers, nil)
	if status != http.StatusOK {
		t.Fatalf("baseline poll status = %d body=%s", status, raw)
	}
	var resp domain.JournalPollResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode baseline poll: %v body=%s", err, raw)
	}
	return resp
}

func decodePollResponse(t *testing.T, status int, raw []byte) domain.JournalPollResp {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("poll status = %d body=%s", status, raw)
	}
	var resp domain.JournalPollResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode poll response: %v body=%s", err, raw)
	}
	return resp
}

func openEventStream(
	t *testing.T,
	api *testAPI,
	ctx context.Context,
	path string,
	headers map[string]string,
) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api.server.URL+path, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := api.client.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	return resp
}

func readNDJSONFrame(t *testing.T, reader *bufio.Reader) server.StreamFrame {
	t.Helper()
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read NDJSON line: %v", err)
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		t.Fatalf("empty NDJSON line")
	}
	var frame server.StreamFrame
	if err := json.Unmarshal([]byte(trimmed), &frame); err != nil {
		t.Fatalf("decode NDJSON frame: %v line=%s", err, trimmed)
	}
	return frame
}

func readSSEFrame(t *testing.T, reader *bufio.Reader) (string, string, server.StreamFrame) {
	t.Helper()
	var id, event, data string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if data == "" {
				continue
			}
			var frame server.StreamFrame
			if err := json.Unmarshal([]byte(data), &frame); err != nil {
				t.Fatalf("decode SSE frame: %v data=%s", err, data)
			}
			return id, event, frame
		}
		switch {
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func wsURLFor(api *testAPI, path string) string {
	return "ws" + strings.TrimPrefix(api.server.URL, "http") + path
}

func websocketHeaders(headers map[string]string) http.Header {
	out := make(http.Header, len(headers))
	for key, value := range headers {
		out.Set(key, value)
	}
	return out
}

func dialEventWS(
	t *testing.T,
	api *testAPI,
	ctx context.Context,
	path string,
	headers map[string]string,
) *websocket.Conn {
	t.Helper()
	opts := &websocket.DialOptions{}
	if headers != nil {
		opts.HTTPHeader = websocketHeaders(headers)
	}
	conn, resp, err := websocket.Dial(ctx, wsURLFor(api, path), opts)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	return conn
}

func readWSFrame(t *testing.T, conn *websocket.Conn) server.StreamFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	msgType, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read websocket frame: %v", err)
	}
	if msgType != websocket.MessageText {
		t.Fatalf("websocket message type = %v, want text", msgType)
	}
	var frame server.StreamFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("decode websocket frame: %v raw=%s", err, raw)
	}
	return frame
}

func assertEventFrame(t *testing.T, frame server.StreamFrame, summary string, cursor uint64) {
	t.Helper()
	if frame.Kind != server.FrameEvent || frame.Record == nil {
		t.Fatalf("frame = %+v, want event with record", frame)
	}
	if frame.Record.Event.Summary != summary {
		t.Fatalf("frame summary = %q, want %q", frame.Record.Event.Summary, summary)
	}
	if frame.Record.Cursor != cursor {
		t.Fatalf("frame record cursor = %d, want %d", frame.Record.Cursor, cursor)
	}
	if frame.NextCursor != cursor {
		t.Fatalf("frame next_cursor = %d, want %d", frame.NextCursor, cursor)
	}
}

func TestEventsAPI_PollSSEAndNDJSONStream(t *testing.T) {
	api := newTestAPI(t, server.Options{EventPollInterval: 5 * time.Millisecond})
	admin := adminHeaders()
	mustLifecycleSetup(t, api, admin)
	waitEventsOutboxDrained(t, api)
	base := baselineEventPoll(t, api, admin)

	appendTestEvents(t, api,
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-1"),
		eventsTestEvent(domain.EventBeliefChanged, "/sales", "sales-2"),
		eventsTestEvent(domain.EventRevisionCommitted, "/general", "general-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-3"),
	)
	c1, c2, c4 := base.NextCursor+1, base.NextCursor+2, base.NextCursor+4

	t.Run("poll cursor paging and filters", func(t *testing.T) {
		status, raw := api.do(t, http.MethodGet,
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space=/sales&limit=2", base.NextCursor),
			admin, nil)
		page := decodePollResponse(t, status, raw)
		if len(page.Records) != 2 || page.NextCursor != c2 || !page.HasMore {
			t.Fatalf("page1 = %+v, want 2 sales records next=%d has_more", page, c2)
		}
		if page.Records[0].Cursor != c1 || page.Records[1].Cursor != c2 ||
			page.Records[0].Event.Summary != "sales-1" || page.Records[1].Event.Summary != "sales-2" {
			t.Fatalf("page1 records = %+v", page.Records)
		}

		status, raw = api.do(t, http.MethodGet,
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&space=/sales&limit=2", page.NextCursor),
			admin, nil)
		page = decodePollResponse(t, status, raw)
		if len(page.Records) != 1 || page.NextCursor != c4 || page.HasMore ||
			page.Records[0].Cursor != c4 || page.Records[0].Event.Summary != "sales-3" {
			t.Fatalf("page2 = %+v", page)
		}

		status, raw = api.do(t, http.MethodGet,
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d&types=%s", base.NextCursor, domain.EventBeliefChanged),
			admin, nil)
		typed := decodePollResponse(t, status, raw)
		if len(typed.Records) != 1 || typed.Records[0].Cursor != c2 ||
			typed.Records[0].Event.Type != domain.EventBeliefChanged {
			t.Fatalf("typed poll = %+v", typed)
		}
	})

	t.Run("ndjson stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx,
			fmt.Sprintf("/api/v1/events/stream?format=ndjson&after_cursor=%d&space=/sales", base.NextCursor),
			admin)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("ndjson status = %d body=%s", resp.StatusCode, raw)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/x-ndjson") {
			t.Fatalf("ndjson content-type = %q", ct)
		}
		reader := bufio.NewReader(resp.Body)
		assertEventFrame(t, readNDJSONFrame(t, reader), "sales-1", c1)
		assertEventFrame(t, readNDJSONFrame(t, reader), "sales-2", c2)
		assertEventFrame(t, readNDJSONFrame(t, reader), "sales-3", c4)
	})

	t.Run("sse stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx,
			fmt.Sprintf("/api/v1/events/stream?after_cursor=%d&space=/sales", base.NextCursor),
			admin)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("sse status = %d body=%s", resp.StatusCode, raw)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
			t.Fatalf("sse content-type = %q", ct)
		}
		reader := bufio.NewReader(resp.Body)
		id, event, frame := readSSEFrame(t, reader)
		if id != strconv.FormatUint(c1, 10) || event != "erya.event" {
			t.Fatalf("sse id=%q event=%q, want %d erya.event", id, event, c1)
		}
		assertEventFrame(t, frame, "sales-1", c1)
	})

	t.Run("tail only skips history", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx,
			"/api/v1/events/stream?tail_only=true&format=ndjson&space=/sales", admin)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("tail_only status = %d body=%s", resp.StatusCode, raw)
		}
		appendTestEvents(t, api, eventsTestEvent(domain.EventRevisionCommitted, "/sales", "after-tail"))
		reader := bufio.NewReader(resp.Body)
		frame := readNDJSONFrame(t, reader)
		assertEventFrame(t, frame, "after-tail", c4+1)
		if frame.Record.Cursor <= c4 {
			t.Fatalf("tail_only replayed old cursor %d (baseline %d)", frame.Record.Cursor, c4)
		}
	})
}

func TestEventsAPI_WebSocketLivePushAndGapDetection(t *testing.T) {
	api := newTestAPI(t, server.Options{EventPollInterval: 5 * time.Millisecond})
	admin := adminHeaders()
	mustLifecycleSetup(t, api, admin)
	waitEventsOutboxDrained(t, api)
	base := baselineEventPoll(t, api, admin)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := dialEventWS(t, api, ctx,
		fmt.Sprintf("/api/v1/ws?after_cursor=%d&expected_epoch=%d", base.NextCursor, base.JournalEpoch),
		admin)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()

	appendTestEvents(t, api, eventsTestEvent(domain.EventRevisionCommitted, "/sales", "ws-live"))
	live := readWSFrame(t, conn)
	assertEventFrame(t, live, "ws-live", base.NextCursor+1)
	if live.JournalEpoch != base.JournalEpoch {
		t.Fatalf("live frame epoch = %d, want %d", live.JournalEpoch, base.JournalEpoch)
	}

	rotated, err := api.cluster.Journal().RotateEpoch(context.Background(), journal.RotateEpochReq{Reason: "test"})
	if err != nil {
		t.Fatalf("RotateEpoch: %v", err)
	}
	if !rotated.Accepted || rotated.JournalEpoch <= base.JournalEpoch {
		t.Fatalf("rotate response = %+v, want epoch > %d", rotated, base.JournalEpoch)
	}
	gap := readWSFrame(t, conn)
	if gap.Kind != server.FrameGap || gap.GapReason != domain.GapEpochMismatch {
		t.Fatalf("gap frame = %+v, want EPOCH_MISMATCH", gap)
	}
	if gap.JournalEpoch != rotated.JournalEpoch || gap.Record != nil {
		t.Fatalf("gap frame = %+v, want epoch %d without record", gap, rotated.JournalEpoch)
	}

	appendTestEvents(t, api, eventsTestEvent(domain.EventRevisionCommitted, "/sales", "ws-after-gap"))
	afterGap := readWSFrame(t, conn)
	assertEventFrame(t, afterGap, "ws-after-gap", base.NextCursor+2)
	if afterGap.JournalEpoch != rotated.JournalEpoch {
		t.Fatalf("post-gap epoch = %d, want %d", afterGap.JournalEpoch, rotated.JournalEpoch)
	}
}

func TestEventsAPI_Adversarial(t *testing.T) {
	api := newTestAPI(t, server.Options{EventPollInterval: 5 * time.Millisecond})
	admin := adminHeaders()
	mustLifecycleSetup(t, api, admin)
	waitEventsOutboxDrained(t, api)
	base := baselineEventPoll(t, api, admin)
	alice := headersFor(protocol.PrincipalUser, "user:alice")

	appendTestEvents(t, api,
		eventsTestEvent(domain.EventRevisionCommitted, "/internal/hr", "hr-secret-1"),
		eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-visible"),
		eventsTestEvent(domain.EventRevisionCommitted, "/internal/hr", "hr-secret-2"),
	)
	visibleCursor := base.NextCursor + 2
	hiddenAfterCursor := base.NextCursor + 3

	t.Run("axis1 vault fence silent on poll ndjson ws with cursor progression", func(t *testing.T) {
		status, raw := api.do(t, http.MethodGet,
			fmt.Sprintf("/api/v1/events/poll?after_cursor=%d", base.NextCursor), alice, nil)
		poll := decodePollResponse(t, status, raw)
		if len(poll.Records) != 1 || poll.Records[0].Event.Summary != "sales-visible" {
			t.Fatalf("alice poll records = %+v", poll.Records)
		}
		if poll.NextCursor != hiddenAfterCursor {
			t.Fatalf("alice poll next_cursor = %d, want %d (hidden cursor advanced)",
				poll.NextCursor, hiddenAfterCursor)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx,
			fmt.Sprintf("/api/v1/events/stream?format=ndjson&after_cursor=%d", base.NextCursor), alice)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("alice ndjson status = %d body=%s", resp.StatusCode, body)
		}
		reader := bufio.NewReader(resp.Body)
		first := readNDJSONFrame(t, reader)
		assertEventFrame(t, first, "sales-visible", visibleCursor)
		if first.Record.Event.SpacePath == "/internal/hr" {
			t.Fatalf("ndjson leaked fenced record: %+v", first)
		}

		appendTestEvents(t, api, eventsTestEvent(domain.EventRevisionCommitted, "/sales", "sales-after-hidden"))
		second := readNDJSONFrame(t, reader)
		assertEventFrame(t, second, "sales-after-hidden", hiddenAfterCursor+1)
		if second.Record.Event.SpacePath == "/internal/hr" {
			t.Fatalf("ndjson leaked fenced record: %+v", second)
		}

		wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer wsCancel()
		conn := dialEventWS(t, api, wsCtx,
			fmt.Sprintf("/api/v1/ws?after_cursor=%d", base.NextCursor), alice)
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
		wsFirst := readWSFrame(t, conn)
		assertEventFrame(t, wsFirst, "sales-visible", visibleCursor)
		wsSecond := readWSFrame(t, conn)
		assertEventFrame(t, wsSecond, "sales-after-hidden", hiddenAfterCursor+1)
		for _, frame := range []server.StreamFrame{wsFirst, wsSecond} {
			if frame.Record != nil && frame.Record.Event.SpacePath == "/internal/hr" {
				t.Fatalf("websocket leaked fenced record: %+v", frame)
			}
		}
	})

	t.Run("axis2 gap control frame cursor in future over stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx, "/api/v1/events/stream?format=ndjson&after_cursor=999999", admin)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("gap stream status = %d body=%s", resp.StatusCode, body)
		}
		reader := bufio.NewReader(resp.Body)
		frame := readNDJSONFrame(t, reader)
		if frame.Kind != server.FrameGap || frame.GapReason != domain.GapCursorInFuture {
			t.Fatalf("gap stream frame = %+v, want CURSOR_IN_FUTURE", frame)
		}
	})

	t.Run("axis4 invalid query params return 400", func(t *testing.T) {
		badCases := []struct {
			name   string
			method string
			path   string
		}{
			{name: "poll invalid after_cursor", method: http.MethodGet, path: "/api/v1/events/poll?after_cursor=abc"},
			{name: "poll invalid space", method: http.MethodGet, path: "/api/v1/events/poll?space=/../bad"},
			{name: "stream invalid after_cursor", method: http.MethodGet, path: "/api/v1/events/stream?after_cursor=abc"},
			{name: "stream invalid space", method: http.MethodGet, path: "/api/v1/events/stream?space=/../bad"},
		}
		for _, tc := range badCases {
			status, raw := api.do(t, tc.method, tc.path, admin, nil)
			assertAPIError(t, status, http.StatusBadRequest, "INVALID_INPUT", raw)
		}
		for _, path := range []string{"/api/v1/ws?after_cursor=abc", "/api/v1/ws?space=/../bad"} {
			_, resp, err := websocket.Dial(context.Background(), wsURLFor(api, path),
				&websocket.DialOptions{HTTPHeader: websocketHeaders(admin)})
			if resp == nil {
				t.Fatalf("dial %s err=%v, want HTTP 400 response", path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("dial %s status = %d, want 400", path, resp.StatusCode)
			}
		}
	})

	t.Run("axis1 unauthenticated websocket returns 401", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, resp, err := websocket.Dial(ctx, wsURLFor(api, "/api/v1/ws"), nil)
		if resp == nil {
			t.Fatalf("unauthenticated dial err=%v, want HTTP 401 response", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated websocket status = %d, want 401", resp.StatusCode)
		}
		raw, _ := io.ReadAll(resp.Body)
		var envelope apiErrorEnvelope
		if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code != "UNAUTHORIZED" {
			t.Fatalf("unauthenticated websocket body = %s err=%v", raw, err)
		}
	})

	t.Run("axis4 multibyte newline summary remains single-line ndjson", func(t *testing.T) {
		appendTestEvents(t, api, eventsTestEvent(domain.EventRevisionCommitted, "/sales", "中文摘要\n第二行"))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp := openEventStream(t, api, ctx,
			fmt.Sprintf("/api/v1/events/stream?format=ndjson&after_cursor=%d&space=/sales",
				hiddenAfterCursor+1), admin)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("multibyte stream status = %d body=%s", resp.StatusCode, body)
		}
		reader := bufio.NewReader(resp.Body)
		frame := readNDJSONFrame(t, reader)
		assertEventFrame(t, frame, "中文摘要\n第二行", hiddenAfterCursor+2)
	})
}
