package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/server"
)

const (
	eventsPollPath    = "/api/v1/events/poll"
	eventsStreamPath  = "/api/v1/events/stream"
	eventsScannerInit = 64 * 1024
	eventsScannerMax  = 4 * 1024 * 1024
)

var reservedEventQueryKeys = []string{
	"after_cursor", "expected_epoch", "space", "types", "limit", "tail_only", "format",
}

// WatchOptions controls the NDJSON event watch state machine.
type WatchOptions struct {
	AfterCursor         uint64
	ExpectedEpoch       uint64
	SpacePrefix         string
	EventTypes          []string
	Limit               int
	TailOnly            bool
	IncludeHeartbeats   bool
	Once                bool
	Count               int
	ExitOnGap           bool
	ReconnectBackoff    time.Duration
	MaxReconnectBackoff time.Duration
	MaxReconnects       int
}

type watchState struct {
	cursor              uint64
	epoch               uint64
	anchored            bool
	eventsSeen          int
	consecutiveFailures int
	backoff             time.Duration
	baseBackoff         time.Duration
	attempt             int
}

func (o WatchOptions) validate() error {
	if o.Limit < 0 {
		return usageError("--limit must be non-negative")
	}
	if o.Count < 0 {
		return usageError("--count must be non-negative")
	}
	if o.Once && o.Count > 0 {
		return usageError("--once and --count are mutually exclusive")
	}
	if o.MaxReconnects < 0 {
		return usageError("--max-reconnects must be non-negative")
	}
	if o.ReconnectBackoff <= 0 {
		return usageError("--reconnect-backoff must be greater than 0")
	}
	if o.MaxReconnectBackoff < o.ReconnectBackoff {
		return usageError("--max-reconnect-backoff must be at least --reconnect-backoff")
	}
	return nil
}

func (o WatchOptions) eventTarget() int {
	if o.Once {
		return 1
	}
	return o.Count
}

// WatchEvents streams NDJSON frames with cursor self-healing reconnects.
func WatchEvents(
	ctx context.Context,
	client *Client,
	opts WatchOptions,
	stdout, stderr io.Writer,
) error {
	if client == nil {
		return generalError(nil, "events watch requires a client")
	}
	if err := opts.validate(); err != nil {
		return err
	}
	if err := rejectReservedEventsURLQuery(client.baseURL.String()); err != nil {
		return err
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	state := &watchState{
		cursor:      opts.AfterCursor,
		epoch:       opts.ExpectedEpoch,
		anchored:    opts.AfterCursor > 0,
		backoff:     opts.ReconnectBackoff,
		baseBackoff: opts.ReconnectBackoff,
	}
	streamTransport := newStreamTransport(client.opts.Timeout)
	for {
		state.attempt++
		retry, err := streamOnce(ctx, streamTransport, client, opts, state, stdout, stderr)
		if err != nil {
			return err
		}
		if !retry {
			return nil
		}
		state.consecutiveFailures++
		if opts.MaxReconnects > 0 && state.consecutiveFailures > opts.MaxReconnects {
			return generalError(nil, "event stream reconnect limit exceeded")
		}
		if !waitBackoff(ctx, state.nextBackoff(opts.MaxReconnectBackoff)) {
			return nil
		}
	}
}

func (s *watchState) nextBackoff(max time.Duration) time.Duration {
	delay := s.backoff
	if delay > max {
		delay = max
	}
	next := delay
	if next < max {
		if next > max/2 {
			next = max
		} else {
			next *= 2
		}
	}
	s.backoff = next
	return delay
}

func waitBackoff(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func newStreamTransport(timeout time.Duration) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.DisableKeepAlives = true
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	transport.ResponseHeaderTimeout = timeout
	return transport
}

func applyStreamHeaders(req *http.Request, opts GlobalOptions) error {
	headers := map[string]string{
		"Accept":                   "application/x-ndjson",
		server.HeaderPrincipalKind: opts.PrincipalKind,
		server.HeaderIdentityID:    opts.Identity,
	}
	if opts.OnBehalfOf != "" {
		headers[server.HeaderOnBehalfOf] = opts.OnBehalfOf
	}
	if opts.BatchID != "" {
		headers[server.HeaderBatchID] = opts.BatchID
	}
	if opts.Token != "" {
		headers["Authorization"] = "Bearer " + opts.Token
	}
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		value := headers[name]
		if err := ValidateHeaderValue(name, value); err != nil {
			return err
		}
		req.Header.Set(name, value)
	}
	return nil
}

func rejectEventsURLQueryCollisions(serverURL string, explicit url.Values) error {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return usageError("invalid server URL")
	}
	baseQuery := parsed.Query()
	for _, key := range reservedEventQueryKeys {
		if explicit.Has(key) && baseQuery.Has(key) {
			return usageError(
				"server URL query parameter %s conflicts with the explicit events argument",
				strconv.Quote(key),
			)
		}
	}
	return nil
}

func rejectReservedEventsURLQuery(serverURL string) error {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return usageError("invalid server URL")
	}
	baseQuery := parsed.Query()
	for _, key := range reservedEventQueryKeys {
		if baseQuery.Has(key) {
			return usageError(
				"server URL query parameter %s is reserved for events flags; pass the corresponding flag instead",
				strconv.Quote(key),
			)
		}
	}
	return nil
}

func buildStreamRequest(
	ctx context.Context,
	client *Client,
	opts WatchOptions,
	state *watchState,
) (*http.Request, error) {
	query := url.Values{}
	query.Set("format", "ndjson")
	if state.cursor > 0 {
		query.Set("after_cursor", strconv.FormatUint(state.cursor, 10))
	}
	if state.epoch > 0 {
		query.Set("expected_epoch", strconv.FormatUint(state.epoch, 10))
	}
	if opts.SpacePrefix != "" {
		query.Set("space", opts.SpacePrefix)
	}
	if len(opts.EventTypes) > 0 {
		query.Set("types", strings.Join(opts.EventTypes, ","))
	}
	if opts.Limit > 0 {
		query.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.TailOnly && (state.attempt == 1 || !state.anchored) {
		query.Set("tail_only", "true")
	}
	target, err := client.resolveTargetURL(eventsStreamPath, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, generalError(nil, "failed to build request")
	}
	if err := applyStreamHeaders(req, client.opts); err != nil {
		return nil, err
	}
	return req, nil
}

func streamOnce(
	ctx context.Context,
	transport *http.Transport,
	client *Client,
	opts WatchOptions,
	state *watchState,
	stdout, stderr io.Writer,
) (bool, error) {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := buildStreamRequest(connCtx, client, opts, state)
	if err != nil {
		return false, err
	}
	// RoundTrip exposes raw 3xx statuses without following redirects or parsing
	// a malformed Location header, so redirects are always terminal.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if streamContextDone(ctx) {
			return false, nil
		}
		writeStreamDiagnostic(stderr, client.opts.Token, "request failed: %s", err.Error())
		return true, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return handleStreamStatus(resp, client, stderr, cancel)
	}
	return scanStream(ctx, resp.Body, opts, state, stdout, stderr, client.opts.Token)
}

func handleStreamStatus(
	resp *http.Response,
	client *Client,
	stderr io.Writer,
	cancel context.CancelFunc,
) (bool, error) {
	status := resp.StatusCode
	if status >= 300 && status < 400 {
		return false, generalError(nil, "unexpected redirect response (refused to follow)")
	}
	if status >= 200 && status < 300 {
		return false, generalError(nil, "unexpected event stream HTTP status %d", status)
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		writeStreamDiagnostic(stderr, client.opts.Token, "server returned HTTP %d; reconnecting", status)
		return true, nil
	}
	return false, readFatalHTTPStatusError(resp, client.opts.Token, client.opts.Timeout, cancel)
}

func readFatalHTTPStatusError(
	resp *http.Response,
	token string,
	timeout time.Duration,
	cancel context.CancelFunc,
) error {
	timer := time.AfterFunc(errorBodyReadTimeout(timeout), cancel)
	raw, err := readBoundedBody(resp.Body)
	timer.Stop()
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return httpStatusFallbackError(resp.StatusCode, token)
	}
	return decodeAPIError(resp.StatusCode, raw, token)
}

func errorBodyReadTimeout(configured time.Duration) time.Duration {
	const maxErrorBodyRead = 2 * time.Second
	if configured <= 0 || configured > maxErrorBodyRead {
		return maxErrorBodyRead
	}
	return configured
}

func httpStatusFallbackError(status int, token string) error {
	message := http.StatusText(status)
	if message == "" {
		message = "request failed"
	}
	return &CLIError{
		Code:    exitCodeForHTTPStatus(status),
		Message: sanitizeErrorText(fmt.Sprintf("server returned HTTP %d: %s", status, message), token),
	}
}

func scanStream(
	ctx context.Context,
	body io.Reader,
	opts WatchOptions,
	state *watchState,
	stdout, stderr io.Writer,
	token string,
) (bool, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, eventsScannerInit), eventsScannerMax)
	for scanner.Scan() {
		if streamContextDone(ctx) {
			return false, nil
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var frame server.StreamFrame
		if !validStreamFrame(line, &frame) {
			writeStreamDiagnostic(stderr, token, "malformed NDJSON frame from server; reconnecting")
			return true, nil
		}
		done, err := handleFrame(opts, state, frame, stdout)
		if err != nil {
			return false, err
		}
		if done {
			return false, nil
		}
	}
	if streamContextDone(ctx) {
		return false, nil
	}
	if err := scanner.Err(); err != nil {
		writeStreamDiagnostic(stderr, token, "event stream read error: %s", err.Error())
	} else {
		writeStreamDiagnostic(stderr, token, "event stream closed by server; reconnecting")
	}
	return true, nil
}

func handleFrame(
	opts WatchOptions,
	state *watchState,
	frame server.StreamFrame,
	stdout io.Writer,
) (bool, error) {
	state.observe(opts, frame)
	if frame.Kind == server.FrameHeartbeat && !opts.IncludeHeartbeats {
		return false, nil
	}
	if err := writeStreamFrame(stdout, frame); err != nil {
		return false, generalError(err, "failed to write event frame")
	}
	if frame.Kind == server.FrameGap && opts.ExitOnGap {
		return false, &CLIError{
			Code:    ExitConflict,
			APICode: "JOURNAL_GAP",
			Message: "journal gap detected",
		}
	}
	if frame.Kind == server.FrameEvent {
		state.eventsSeen++
		target := opts.eventTarget()
		if target > 0 && state.eventsSeen >= target {
			return true, nil
		}
	}
	return false, nil
}

func (s *watchState) observe(opts WatchOptions, frame server.StreamFrame) {
	if frame.JournalEpoch > 0 {
		switch {
		case frame.JournalEpoch != s.epoch:
			s.epoch = frame.JournalEpoch
			s.cursor = frame.NextCursor
		case frame.NextCursor > s.cursor || (frame.Kind == server.FrameGap && !opts.ExitOnGap):
			s.cursor = frame.NextCursor
		}
	} else if frame.NextCursor > s.cursor {
		s.cursor = frame.NextCursor
	}
	s.anchored = true
	s.consecutiveFailures = 0
	s.backoff = s.baseBackoff
}

func writeStreamFrame(w io.Writer, frame server.StreamFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = w.Write(payload)
	return err
}

func writeStreamDiagnostic(stderr io.Writer, token, format string, args ...any) {
	message := sanitizeErrorText(fmt.Sprintf(format, args...), token)
	if message == "" {
		message = "event stream diagnostic"
	}
	_, _ = fmt.Fprintf(stderr, "erya: %s\n", message)
}

func streamContextDone(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func validStreamFrame(raw []byte, frame *server.StreamFrame) bool {
	if !streamFrameHasCursor(raw) {
		return false
	}
	if err := json.Unmarshal(raw, frame); err != nil {
		return false
	}
	switch frame.Kind {
	case server.FrameEvent:
		return frame.Record != nil &&
			frame.JournalEpoch > 0 &&
			frame.NextCursor > 0 &&
			frame.Record.Cursor == frame.NextCursor &&
			frame.Record.JournalEpoch == frame.JournalEpoch &&
			frame.Record.Event.Type != ""
	case server.FrameGap:
		return frame.JournalEpoch > 0 && frame.GapReason != ""
	case server.FrameHeartbeat:
		return frame.JournalEpoch > 0
	default:
		return false
	}
}

func streamFrameHasCursor(raw []byte) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return false
	}
	encoded, ok := fields["next_cursor"]
	if !ok || bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		return false
	}
	var cursor uint64
	return json.Unmarshal(encoded, &cursor) == nil
}
