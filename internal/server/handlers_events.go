package server

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/domain"
)

type eventServer struct {
	client       *ActorClient
	pollInterval time.Duration
	origins      publicOriginConfig
}

func newEventServer(client *ActorClient, pollInterval time.Duration, origins publicOriginConfig) *eventServer {
	return &eventServer{client: client, pollInterval: pollInterval, origins: origins}
}

func (s *eventServer) handlePoll(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	params, ok := parseStreamParamsOrFail(w, r)
	if !ok {
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeEventTransportError(w, err)
		return
	}
	resp, err := s.client.PollEvents(r.Context(), journal.PollEventsReq{
		CatalogSnapshot: snapshot.Catalog,
		Subscriber:      principal,
		Poll: domain.JournalPollReq{
			AfterCursor:   params.AfterCursor,
			ExpectedEpoch: params.ExpectedEpoch,
			SpacePrefix:   params.SpacePrefix,
			SpacePrefixes: params.SpacePrefixes,
			EventTypes:    params.EventTypes,
			Limit:         params.Limit,
		},
	})
	if err != nil {
		writeEventTransportError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp.Result)
}

func (s *eventServer) handleStream(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	params, ok := parseStreamParamsOrFail(w, r)
	if !ok {
		return
	}
	aligned, err := alignTailOnly(r.Context(), s.client, principal, params)
	if err != nil {
		writeEventTransportError(w, err)
		return
	}
	flusher, _ := w.(http.Flusher)
	writeStreamHeaders(w, aligned.FormatNDJSON)
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	emit := streamEmitter(w, flusher, aligned.FormatNDJSON)
	if err := StreamEvents(r.Context(), s.client, principal, aligned, s.pollInterval, emit); err != nil {
		return
	}
}

func (s *eventServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	scheme, host, ok := resolveSameOriginWebSocket(r, s.origins)
	if !ok {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin websocket rejected")
		return
	}
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	params, ok := parseStreamParamsOrFail(w, r)
	if !ok {
		return
	}
	aligned, err := alignTailOnly(r.Context(), s.client, principal, params)
	if err != nil {
		writeEventTransportError(w, err)
		return
	}
	// The websocket library validates Origin against the request Host/TLS. A
	// trusted TLS-terminating proxy may rewrite Host to the upstream address, so
	// pass a cloned request carrying the already-validated public authority.
	acceptReq := r
	if host != "" && (host != r.Host || (scheme == "https" && r.TLS == nil)) {
		clone := r.Clone(r.Context())
		clone.Host = host
		if scheme == "https" && clone.TLS == nil {
			clone.TLS = &tls.ConnectionState{}
		}
		acceptReq = clone
	}
	conn, err := websocket.Accept(w, acceptReq, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	wsCtx := conn.CloseRead(r.Context())
	emit := func(frame StreamFrame) error {
		payload, marshalErr := json.Marshal(frame)
		if marshalErr != nil {
			return fmt.Errorf("server: encode websocket frame: %w", marshalErr)
		}
		return conn.Write(wsCtx, websocket.MessageText, payload)
	}
	_ = StreamEvents(wsCtx, s.client, principal, aligned, s.pollInterval, emit)
}

func resolveSameOriginWebSocket(r *http.Request, origins publicOriginConfig) (string, string, bool) {
	scheme, host, err := origins.resolve(r)
	if err != nil {
		return "", "", false
	}
	originHeaders := r.Header.Values("Origin")
	if len(originHeaders) == 0 {
		return scheme, host, true
	}
	if len(originHeaders) != 1 {
		return "", "", false
	}
	raw := strings.TrimSpace(originHeaders[0])
	if raw == "" || strings.EqualFold(raw, "null") {
		return "", "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", false
	}
	ok := strings.EqualFold(parsed.Scheme, scheme) && strings.EqualFold(parsed.Host, host)
	return scheme, host, ok
}

func parseStreamParamsOrFail(w http.ResponseWriter, r *http.Request) (StreamParams, bool) {
	params, err := ParseStreamParams(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query parameters")
		return StreamParams{}, false
	}
	return params, true
}

func writeEventTransportError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrInvalidJournalConfig) || errors.Is(err, domain.ErrInvalidSpacePath) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query parameters")
		return
	}
	if err != nil {
		writeInternalError(w)
	}
}

func writeStreamHeaders(w http.ResponseWriter, ndjson bool) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	if ndjson {
		w.Header().Set("Content-Type", "application/x-ndjson")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")
}

func streamEmitter(w http.ResponseWriter, flusher http.Flusher, ndjson bool) func(StreamFrame) error {
	return func(frame StreamFrame) error {
		var err error
		if ndjson {
			err = writeNDJSONFrame(w, frame)
		} else {
			err = writeSSEFrame(w, frame)
		}
		if err != nil {
			return fmt.Errorf("server: write event frame: %w", err)
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
}

func writeNDJSONFrame(w http.ResponseWriter, frame StreamFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(payload, '\n')); err != nil {
		return err
	}
	return nil
}

func writeSSEFrame(w http.ResponseWriter, frame StreamFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	eventName := "erya.event"
	switch frame.Kind {
	case FrameGap:
		eventName = "erya.gap"
	case FrameHeartbeat:
		eventName = "erya.heartbeat"
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.NextCursor, eventName, payload)
	return err
}
