package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// StreamFrameKind identifies a control or data frame in the native event stream.
type StreamFrameKind string

const (
	FrameEvent        StreamFrameKind = "event"
	FrameGap          StreamFrameKind = "gap"
	FrameHeartbeat    StreamFrameKind = "heartbeat"
	FrameDraftUpdated StreamFrameKind = "draft_updated"
	FrameDraftDeleted StreamFrameKind = "draft_deleted"
)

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
	EventTypes    []domain.EventType
	Limit         int
	TailOnly      bool
	FormatNDJSON  bool
}

// ParseStreamParams validates event subscription query parameters.
func ParseStreamParams(r *http.Request) (StreamParams, error) {
	query := r.URL.Query()
	var params StreamParams
	var err error
	if params.AfterCursor, err = parseUintParam(query.Get("after_cursor")); err != nil {
		return StreamParams{}, fmt.Errorf("invalid after_cursor: %w", err)
	}
	if params.ExpectedEpoch, err = parseUintParam(query.Get("expected_epoch")); err != nil {
		return StreamParams{}, fmt.Errorf("invalid expected_epoch: %w", err)
	}
	if err := parseSpaceParam(query.Get("space"), &params); err != nil {
		return StreamParams{}, err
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

func parseSpaceParam(raw string, params *StreamParams) error {
	if raw == "" {
		return nil
	}
	norm, err := domain.NormalizeSpacePath(raw)
	if err != nil {
		return fmt.Errorf("invalid space: %w", err)
	}
	params.SpacePrefix = norm
	return nil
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
	Changes             []collab.SpanChange `json:"changes,omitempty"`
	UpdatedAt           time.Time           `json:"updated_at"`
}

type draftCollabSub struct {
	authCtx AuthContext
	draftID string
	ch      chan DraftCollabFrame
}

// draftCollabHub fans out committed transient draft_updated / draft_deleted
// frames strictly to connections authorized for the target draft.
type draftCollabHub struct {
	mu   sync.RWMutex
	subs map[*draftCollabSub]struct{}
}

func newDraftCollabHub() *draftCollabHub {
	return &draftCollabHub{subs: make(map[*draftCollabSub]struct{})}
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
