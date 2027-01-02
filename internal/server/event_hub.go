package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// StreamFrameKind identifies a control or data frame in the native event stream.
type StreamFrameKind string

const (
	FrameEvent           StreamFrameKind = "event"
	FrameGap             StreamFrameKind = "gap"
	FrameHeartbeat       StreamFrameKind = "heartbeat"
	FrameDraftUpdated    StreamFrameKind = "draft_updated"
	FrameDraftDeleted    StreamFrameKind = "draft_deleted"
	FrameAwarenessUpdate StreamFrameKind = "awareness_update"
	FrameAwarenessAck    StreamFrameKind = "awareness_ack"
	FrameAwarenessError  StreamFrameKind = "awareness_error"
)

const maxAwarenessWSFrameBytes = 64 * 1024

const (
	defaultEventPollInterval = 50 * time.Millisecond
	eventHeartbeatInterval   = 15 * time.Second
)

// StreamFrame is the unified wire envelope for SSE, NDJSON, and WebSocket events.
type StreamFrame struct {
	Kind         StreamFrameKind       `json:"kind"`
	JournalEpoch uint64                `json:"journal_epoch"`
	NextCursor   uint64                `json:"next_cursor"`
	Record       *domain.JournalRecord `json:"record,omitempty"`
	GapReason    domain.GapReason      `json:"gap_reason,omitempty"`
}

// StreamParams are parsed subscription parameters shared by all event transports.
type StreamParams struct {
	AfterCursor   uint64
	ExpectedEpoch uint64
	SpacePrefix   string
	SpacePrefixes []string
	EventTypes    []domain.EventType
	Limit         int
	TailOnly      bool
	FormatNDJSON  bool
}

// ParseStreamParams validates event subscription query parameters.
func ParseStreamParams(r *http.Request) (StreamParams, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return StreamParams{}, fmt.Errorf("invalid query string: %w", err)
	}
	var params StreamParams
	if params.AfterCursor, err = parseUintParam(query.Get("after_cursor")); err != nil {
		return StreamParams{}, fmt.Errorf("invalid after_cursor: %w", err)
	}
	if params.ExpectedEpoch, err = parseUintParam(query.Get("expected_epoch")); err != nil {
		return StreamParams{}, fmt.Errorf("invalid expected_epoch: %w", err)
	}
	prefixes, err := parseSpacePrefixes(query)
	if err != nil {
		return StreamParams{}, err
	}
	params.SpacePrefixes = prefixes
	if len(prefixes) > 0 {
		params.SpacePrefix = prefixes[0]
	}
	if params.Limit, err = parseLimitParam(query.Get("limit")); err != nil {
		return StreamParams{}, err
	}
	if raw := query.Get("tail_only"); raw != "" {
		if params.TailOnly, err = strconv.ParseBool(raw); err != nil {
			return StreamParams{}, fmt.Errorf("invalid tail_only: %w", err)
		}
	}
	if raw := query.Get("types"); raw != "" {
		params.EventTypes = parseEventTypes(raw)
	}
	params.FormatNDJSON = wantsNDJSON(r, query.Get("format"))
	return params, nil
}

func parseSpacePrefixes(query url.Values) ([]string, error) {
	type prefixEntry struct {
		raw       string
		allowList bool
	}
	entries := make([]prefixEntry, 0, 1+len(query["space_prefix"])+len(query["space_prefixes"]))
	if space := query.Get("space"); space != "" {
		entries = append(entries, prefixEntry{raw: space})
	}
	for _, raw := range query["space_prefix"] {
		entries = append(entries, prefixEntry{raw: raw, allowList: true})
	}
	for _, raw := range query["space_prefixes"] {
		entries = append(entries, prefixEntry{raw: raw, allowList: true})
	}
	seen := make(map[string]struct{}, len(entries))
	out := make([]string, 0, len(entries))
	add := func(raw string) error {
		norm, err := domain.NormalizeSpacePath(raw)
		if err != nil {
			return fmt.Errorf("%w: invalid space prefix %q: %w", domain.ErrInvalidJournalConfig, raw, err)
		}
		if _, duplicate := seen[norm]; duplicate {
			return nil
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
		return nil
	}
	for _, entry := range entries {
		if !entry.allowList {
			if err := add(entry.raw); err != nil {
				return nil, err
			}
			continue
		}
		if strings.TrimSpace(entry.raw) == "" {
			continue
		}
		for _, part := range strings.Split(entry.raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				return nil, fmt.Errorf("%w: empty space prefix in %q", domain.ErrInvalidJournalConfig, entry.raw)
			}
			if err := add(part); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if len(out) > domain.MaxJournalPollSpacePrefixes {
		return nil, fmt.Errorf("%w: space prefixes exceed maximum of %d",
			domain.ErrInvalidJournalConfig, domain.MaxJournalPollSpacePrefixes)
	}
	return out, nil
}

func parseEventTypes(raw string) []domain.EventType {
	parts := strings.Split(raw, ",")
	out := make([]domain.EventType, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, domain.EventType(trimmed))
		}
	}
	return out
}

func wantsNDJSON(r *http.Request, format string) bool {
	if strings.EqualFold(strings.TrimSpace(format), "ndjson") {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "application/x-ndjson")
}

func parseUintParam(raw string) (uint64, error) {
	if raw == "" {
		return 0, nil
	}
	return strconv.ParseUint(raw, 10, 64)
}

func parseLimitParam(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, errors.New("limit must be a non-negative integer")
	}
	return value, nil
}

func resolvePollInterval(interval time.Duration) time.Duration {
	if interval <= 0 {
		return defaultEventPollInterval
	}
	return interval
}

func alignTailOnly(
	ctx context.Context,
	client *ActorClient,
	principal protocol.CallerPrincipal,
	params StreamParams,
) (StreamParams, error) {
	if !params.TailOnly || params.AfterCursor != 0 {
		params.TailOnly = false
		return params, nil
	}
	snapshot, err := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return params, err
	}
	resp, err := client.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: snapshot.Catalog,
		Subscriber:      principal,
		Poll:            domain.JournalPollReq{AfterCursor: math.MaxUint64, Limit: 1},
	})
	if err != nil {
		return params, err
	}
	params.AfterCursor = resp.Result.NextCursor
	params.ExpectedEpoch = resp.Result.JournalEpoch
	params.TailOnly = false
	return params, nil
}

type eventStreamState struct {
	client    *ActorClient
	principal protocol.CallerPrincipal
	params    StreamParams
	cursor    uint64
	epoch     uint64
}

func (s *eventStreamState) poll(ctx context.Context) ([]StreamFrame, bool, error) {
	snapshot, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &s.principal})
	if err != nil {
		return nil, false, err
	}
	resp, err := s.client.PollEvents(ctx, journal.PollEventsReq{
		CatalogSnapshot: snapshot.Catalog,
		Subscriber:      s.principal,
		Poll: domain.JournalPollReq{
			AfterCursor:   s.cursor,
			ExpectedEpoch: s.epoch,
			SpacePrefix:   s.params.SpacePrefix,
			SpacePrefixes: s.params.SpacePrefixes,
			EventTypes:    s.params.EventTypes,
			Limit:         s.params.Limit,
		},
	})
	if err != nil {
		return nil, false, err
	}
	result := resp.Result
	if result.GapDetected {
		s.advance(result)
		frame := StreamFrame{
			Kind:         FrameGap,
			JournalEpoch: result.JournalEpoch,
			NextCursor:   result.NextCursor,
			GapReason:    result.GapReason,
		}
		return []StreamFrame{frame}, false, nil
	}
	frames := make([]StreamFrame, 0, len(result.Records))
	for _, rec := range result.Records {
		record := rec
		frames = append(frames, StreamFrame{
			Kind:         FrameEvent,
			JournalEpoch: record.JournalEpoch,
			NextCursor:   record.Cursor,
			Record:       &record,
		})
	}
	s.advance(result)
	return frames, result.HasMore, nil
}

func (s *eventStreamState) advance(result domain.JournalPollResp) {
	s.cursor = result.NextCursor
	s.epoch = result.JournalEpoch
}

// StreamEvents pumps filtered journal events until ctx is canceled or emit fails.
func StreamEvents(
	ctx context.Context,
	client *ActorClient,
	principal protocol.CallerPrincipal,
	params StreamParams,
	pollInterval time.Duration,
	emit func(StreamFrame) error,
) error {
	aligned, err := alignTailOnly(ctx, client, principal, params)
	if err != nil {
		return err
	}
	state := &eventStreamState{
		client:    client,
		principal: principal,
		params:    aligned,
		cursor:    aligned.AfterCursor,
		epoch:     aligned.ExpectedEpoch,
	}
	ticker := time.NewTicker(resolvePollInterval(pollInterval))
	defer ticker.Stop()
	lastEmit := time.Now()
	for {
		frames, hasMore, pollErr := state.poll(ctx)
		if pollErr != nil {
			return pollErr
		}
		if len(frames) > 0 {
			if err := emitFrames(emit, frames); err != nil {
				return err
			}
			lastEmit = time.Now()
		}
		if hasMore {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if time.Since(lastEmit) < eventHeartbeatInterval {
				continue
			}
			heartbeat := StreamFrame{
				Kind:         FrameHeartbeat,
				JournalEpoch: state.epoch,
				NextCursor:   state.cursor,
			}
			if err := emit(heartbeat); err != nil {
				return err
			}
			lastEmit = time.Now()
		}
	}
}

func emitFrames(emit func(StreamFrame) error, frames []StreamFrame) error {
	for _, frame := range frames {
		if err := emit(frame); err != nil {
			return err
		}
	}
	return nil
}

// DraftCollabFrame is the transient L3 WebSocket frame pushed after a committed
// SQLite draft transaction. It is never written to L2 EventJournalActor.
type DraftCollabFrame struct {
	Kind                StreamFrameKind     `json:"kind"`
	Type                string              `json:"type,omitempty"`
	DraftID             string              `json:"draft_id"`
	EntityID            string              `json:"entity_id,omitempty"`
	OwnerUserID         string              `json:"owner_user_id,omitempty"`
	DraftRev            uint64              `json:"draft_rev"`
	EditorPrincipal     string              `json:"editor_principal,omitempty"`
	LastEditorPrincipal string              `json:"last_editor_principal,omitempty"`
	DelegationID        string              `json:"delegation_id,omitempty"`
	OperationID         string              `json:"operation_id,omitempty"`
	Changes             []collab.SpanChange `json:"changes"`
	UpdatedAt           time.Time           `json:"updated_at"`
}

type draftCollabSub struct {
	authCtx AuthContext
	draftID string
	ch      chan DraftCollabFrame
}

// draftCollabObserver receives committed draft frames for external bridges
// such as MCP resource update notifications.
type draftCollabObserver func(ctx context.Context, cat domain.CatalogState, now time.Time, frame DraftCollabFrame)

// draftCollabHub fans out committed transient draft_updated / draft_deleted
// frames strictly to connections authorized for the target draft.
type draftCollabHub struct {
	mu        sync.RWMutex
	subs      map[*draftCollabSub]struct{}
	observers []draftCollabObserver
}

func newDraftCollabHub() *draftCollabHub {
	return &draftCollabHub{subs: make(map[*draftCollabSub]struct{})}
}

func (h *draftCollabHub) addObserver(fn draftCollabObserver) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	h.observers = append(h.observers, fn)
	h.mu.Unlock()
}

func (h *draftCollabHub) subscribe(authCtx AuthContext, draftID string) *draftCollabSub {
	sub := &draftCollabSub{
		authCtx: authCtx,
		draftID: strings.TrimSpace(draftID),
		ch:      make(chan DraftCollabFrame, draftEventBufferSize),
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

func (h *draftCollabHub) unsubscribe(sub *draftCollabSub) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

func (h *draftCollabHub) publish(
	ctx context.Context,
	delegations collab.DelegationStore,
	cat domain.CatalogState,
	now time.Time,
	frame DraftCollabFrame,
) {
	if h == nil {
		return
	}
	h.mu.RLock()
	subs := make([]*draftCollabSub, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	observers := make([]draftCollabObserver, len(h.observers))
	copy(observers, h.observers)
	h.mu.RUnlock()
	targetDraft := collab.UserDraft{
		DraftID:     frame.DraftID,
		OwnerUserID: frame.OwnerUserID,
		EntityID:    frame.EntityID,
	}
	for _, sub := range subs {
		if !h.subscriberAuthorized(ctx, delegations, cat, now, sub, targetDraft) {
			continue
		}
		select {
		case sub.ch <- frame:
		default:
		}
	}
	for _, obs := range observers {
		obs(ctx, cat, now, frame)
	}
}

func (h *draftCollabHub) subscriberAuthorized(
	ctx context.Context,
	delegations collab.DelegationStore,
	cat domain.CatalogState,
	now time.Time,
	sub *draftCollabSub,
	targetDraft collab.UserDraft,
) bool {
	if sub.draftID != "" && sub.draftID != targetDraft.DraftID {
		return false
	}
	authCtx := sub.authCtx
	authCtx.Now = now
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent {
		if authCtx.Delegation == nil || delegations == nil {
			return false
		}
		latest, err := delegations.GetDelegation(ctx, authCtx.OwnerUserID, authCtx.DelegationID)
		if err != nil || !latest.IsActive(now) {
			return false
		}
		authCtx.Delegation = &latest
	}
	return AuthorizeDraftAccess(authCtx, cat, targetDraft, DraftActionRead) == nil
}

// awarenessWSResponse is sent back on /api/v1/ws only in reply to a client
// awareness_update frame so server-push-only clients see zero extra frames.
type awarenessWSResponse struct {
	Kind            StreamFrameKind `json:"kind"`
	EditorSessionID string          `json:"editor_session_id,omitempty"`
	DraftID         string          `json:"draft_id,omitempty"`
	Code            string          `json:"code,omitempty"`
	Message         string          `json:"message,omitempty"`
}

func (h *draftCollabHandlers) wrapWebSocketWithAwareness(awareness *AwarenessHub, fallback http.HandlerFunc) http.HandlerFunc {
	if awareness == nil {
		return h.wrapWebSocket(fallback)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.authz == nil || h.collab == nil {
			fallback(w, r)
			return
		}
		query, ok := parseRequestQuery(w, r)
		if !ok {
			return
		}
		channel := strings.TrimSpace(query.Get("channel"))
		draftID := strings.TrimSpace(query.Get("draft_id"))
		if channel != "drafts" && channel != "awareness" && draftID == "" {
			fallback(w, r)
			return
		}
		h.handleDraftWebSocketWithAwareness(w, r, draftID, awareness)
	}
}

func (h *draftCollabHandlers) handleDraftWebSocketWithAwareness(
	w http.ResponseWriter,
	r *http.Request,
	boundDraftID string,
	awareness *AwarenessHub,
) {
	scheme, host, ok := resolveSameOriginWebSocket(r, h.authz.origins)
	if !ok {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin websocket rejected")
		return
	}
	authCtx, ok := h.authz.authorizeDraftWebSocket(w, r, boundDraftID)
	if !ok {
		return
	}
	sub := h.hub.subscribe(authCtx, boundDraftID)
	defer h.hub.unsubscribe(sub)
	acceptReq := websocketAcceptRequest(r, scheme, host)
	conn, err := websocket.Accept(w, acceptReq, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxAwarenessWSFrameBytes)

	wsCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var writeMu sync.Mutex
	writeText := func(ctx context.Context, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.Write(ctx, websocket.MessageText, payload) //nolint:tmgocheck // writeMu serializes concurrent websocket frame writes on this connection
	}

	doneRead := make(chan struct{})
	go func() {
		defer close(doneRead)
		defer cancel()
		h.readAwarenessLoop(wsCtx, conn, authCtx, boundDraftID, awareness, writeText)
	}()

	h.deliverDraftCollabFrames(wsCtx, sub, writeText)
	cancel()
	<-doneRead
}

func (h *draftCollabHandlers) readAwarenessLoop(
	ctx context.Context,
	conn *websocket.Conn,
	authCtx AuthContext,
	boundDraftID string,
	awareness *AwarenessHub,
	writeText func(ctx context.Context, payload []byte) error,
) {
	activeSessions := make(map[string]uint64)
	defer func() {
		if awareness == nil {
			return
		}
		for sid, gen := range activeSessions {
			awareness.RemoveSessionGeneration(authCtx.OwnerUserID, sid, gen)
		}
	}()

	for {
		msgType, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if msgType != websocket.MessageText {
			continue
		}
		resp, shouldReply := h.handleAwarenessFrame(ctx, authCtx, boundDraftID, awareness, raw, activeSessions)
		if !shouldReply {
			continue
		}
		payload, marshalErr := json.Marshal(resp)
		if marshalErr != nil {
			return
		}
		if writeErr := writeText(ctx, payload); writeErr != nil {
			return
		}
	}
}

func (h *draftCollabHandlers) handleAwarenessFrame(
	ctx context.Context,
	authCtx AuthContext,
	boundDraftID string,
	awareness *AwarenessHub,
	raw []byte,
	activeSessions map[string]uint64,
) (awarenessWSResponse, bool) {
	var upd AwarenessUpdate
	if err := json.Unmarshal(raw, &upd); err != nil {
		return awarenessWSResponse{
			Kind:    FrameAwarenessError,
			Code:    "INVALID_INPUT",
			Message: "invalid awareness frame JSON",
		}, true
	}
	if !isAwarenessUpdateFrame(upd) {
		return awarenessWSResponse{}, false
	}
	if authCtx.ActualPrincipal.Kind != protocol.PrincipalUser {
		return awarenessWSResponse{
			Kind:            FrameAwarenessError,
			EditorSessionID: upd.EditorSessionID,
			Code:            "FORBIDDEN",
			Message:         "only human user sessions may publish awareness_update",
		}, true
	}
	sid := strings.TrimSpace(upd.EditorSessionID)
	if upd.Online != nil && !*upd.Online {
		if awareness != nil {
			awareness.RemoveSessionGeneration(authCtx.OwnerUserID, sid, activeSessions[sid])
		}
		delete(activeSessions, sid)
		return awarenessWSResponse{
			Kind:            FrameAwarenessAck,
			EditorSessionID: sid,
			DraftID:         strings.TrimSpace(upd.DraftID),
		}, true
	}
	if boundDraftID != "" {
		if strings.TrimSpace(upd.DraftID) == "" {
			upd.DraftID = boundDraftID
		} else if strings.TrimSpace(upd.DraftID) != boundDraftID {
			return awarenessWSResponse{
				Kind:            FrameAwarenessError,
				EditorSessionID: upd.EditorSessionID,
				DraftID:         upd.DraftID,
				Code:            "FORBIDDEN",
				Message:         "awareness_update draft_id does not match websocket subscription",
			}, true
		}
	}
	draft, errResp, ok := h.authorizeAwarenessDraft(ctx, authCtx, upd)
	if !ok {
		return errResp, true
	}
	fillMissingTargetFingerprint(&upd, draft)
	if awareness != nil {
		gen, err := awareness.UpdateOwned(authCtx.OwnerUserID, upd, activeSessions[sid])
		if err != nil {
			return awarenessWSResponse{
				Kind:            FrameAwarenessError,
				EditorSessionID: upd.EditorSessionID,
				DraftID:         upd.DraftID,
				Code:            "INVALID_INPUT",
				Message:         err.Error(),
			}, true
		}
		activeSessions[sid] = gen
	}
	return awarenessWSResponse{
		Kind:            FrameAwarenessAck,
		EditorSessionID: sid,
		DraftID:         draft.DraftID,
	}, true
}

func isAwarenessUpdateFrame(upd AwarenessUpdate) bool {
	return strings.EqualFold(strings.TrimSpace(upd.Kind), string(FrameAwarenessUpdate)) ||
		strings.EqualFold(strings.TrimSpace(upd.Type), string(FrameAwarenessUpdate))
}

func (h *draftCollabHandlers) authorizeAwarenessDraft(
	ctx context.Context,
	authCtx AuthContext,
	upd AwarenessUpdate,
) (collab.UserDraft, awarenessWSResponse, bool) {
	draftID := strings.TrimSpace(upd.DraftID)
	if draftID == "" {
		return collab.UserDraft{}, awarenessWSResponse{
			Kind:            FrameAwarenessError,
			EditorSessionID: upd.EditorSessionID,
			Code:            "INVALID_INPUT",
			Message:         "draft_id is required",
		}, false
	}
	draft, err := h.collab.GetUserDraftByID(ctx, draftID)
	if err != nil {
		return collab.UserDraft{}, awarenessWSResponse{
			Kind:            FrameAwarenessError,
			EditorSessionID: upd.EditorSessionID,
			DraftID:         draftID,
			Code:            "NOT_FOUND",
			Message:         "draft not found",
		}, false
	}
	cat, ok := h.authz.catalogSnapshot(ctx, authCtx)
	if !ok {
		return collab.UserDraft{}, awarenessWSResponse{
			Kind:            FrameAwarenessError,
			EditorSessionID: upd.EditorSessionID,
			DraftID:         draftID,
			Code:            "INTERNAL_ERROR",
			Message:         "catalog unavailable",
		}, false
	}
	authCtx.Now = h.authz.nowFn().UTC()
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
		return collab.UserDraft{}, awarenessWSResponse{
			Kind:            FrameAwarenessError,
			EditorSessionID: upd.EditorSessionID,
			DraftID:         draftID,
			Code:            "FORBIDDEN",
			Message:         "draft not accessible",
		}, false
	}
	return draft, awarenessWSResponse{}, true
}

func fillMissingTargetFingerprint(upd *AwarenessUpdate, draft collab.UserDraft) {
	if upd == nil || upd.FocusedTarget == nil || strings.TrimSpace(upd.FocusedTarget.Fingerprint) != "" {
		return
	}
	if upd.DraftRev == 0 || upd.DraftRev != draft.DraftRev {
		return
	}
	outline := collab.ExtractPrimitiveOutline(draft.ContentMarkdown)
	var matched *collab.PrimitiveOutlineEntry
	for i := range outline {
		entry := &outline[i]
		if entry.Kind == upd.FocusedTarget.Kind && entry.ID == upd.FocusedTarget.ID {
			if matched != nil {
				return
			}
			matched = entry
		}
	}
	if matched != nil {
		upd.FocusedTarget.Fingerprint = matched.Fingerprint
	}
}
