# Slice 024 — Native Cursor Event Subscriptions (Poll, SSE/NDJSON Stream & WebSocket)

## Summary

Deliver the native cursor event subscription control plane over `relay.ActorInvoker`:
cursor polling (`GET /api/v1/events/poll`), streaming over SSE or single-line NDJSON
(`GET /api/v1/events/stream`), and full-duplex WebSocket event push (`GET /api/v1/ws`).
All channels enforce `tail_only`, gap control frames, and 100% silent
`AllowedSearchScope` / `VaultFence` filtering via fresh catalog snapshots on every poll.

## Functional Requirements

- **FR-024-01** Add pure-Go dependency `github.com/coder/websocket v1.8.15`.
- **FR-024-02** Extend `ActorClient` (`internal/server/facade.go`) with
  `PollEvents(ctx, journal.PollEventsReq) (*journal.PollEventsResp, error)` routed through
  `relay.ActorInvoker` to `EventJournalActor/global/PollEvents`.
- **FR-024-03** Create `internal/server/event_hub.go`:
  - `StreamFrameKind` constants `event`, `gap`, `heartbeat`.
  - `StreamFrame{Kind, JournalEpoch, NextCursor, Record *domain.JournalRecord, GapReason}`
    with JSON tags `kind`, `journal_epoch`, `next_cursor`, `record,omitempty`,
    `gap_reason,omitempty`.
  - `StreamParams{AfterCursor, ExpectedEpoch, SpacePrefix, EventTypes, Limit, TailOnly, FormatNDJSON}`.
  - `ParseStreamParams(*http.Request) (StreamParams, error)` parsing query parameters,
    validating `after_cursor`, `expected_epoch`, `limit`, `space` via
    `domain.NormalizeSpacePath`, comma-separated `types`, boolean `tail_only`, and selecting
    NDJSON from `format=ndjson` or `Accept: application/x-ndjson`.
  - `StreamEvents(ctx, ...)` public pump that fetches a fresh catalog snapshot each tick,
    invokes `PollEvents` with the caller principal, silently relies on domain scope
    filtering, aligns `tail_only` with an O(1) `AfterCursor = math.MaxUint64` tail probe
    without emitting a gap frame, emits `FrameGap` on `GapDetected` and advances cursor /
    epoch, emits `FrameEvent` per record, and exits immediately on `ctx.Done()` or write error.
- **FR-024-04** Create `internal/server/handlers_events.go`:
  - `GET /api/v1/events/poll` returns exact `domain.JournalPollResp`.
  - `GET /api/v1/events/stream` writes SSE (`text/event-stream`) with `id`, `event:
    erya.event`/`erya.gap`, and `data: <json>` lines, or single-line NDJSON
    (`application/x-ndjson`) when requested, flushing each frame.
  - `GET /api/v1/ws` authenticates, parses stream params before upgrade, accepts with
    `coder/websocket`, uses `CloseRead` to cancel the pump on peer disconnect, writes JSON
    `StreamFrame` messages, and closes cleanly with no leaked goroutine.
  - Invalid query parameters return `400 INVALID_INPUT`; unauthenticated WebSocket returns
    `401 UNAUTHORIZED` before upgrade.
- **FR-024-05** Create `internal/server/events_api_test.go` (`package server_test`) with
  `TestEventsAPI_PollSSEAndNDJSONStream`, `TestEventsAPI_WebSocketLivePushAndGapDetection`,
  and consolidated `TestEventsAPI_Adversarial` covering poll paging/filtering, SSE and NDJSON
  framing, `tail_only` no-replay, live WebSocket push, epoch-rotation gap frames, VaultFence
  silent filtering across all three channels with cursor progression, invalid params, and
  unauthenticated WebSocket rejection.
- **FR-024-06** Modify `internal/server/server.go` to add configurable
  `Options.EventPollInterval` (default `50ms`, tests use `5ms`) and mount the three
  event routes behind `PrincipalMiddleware`.

## Safety & Compatibility

- Zero CGo and no forbidden dependencies; `internal/server` depends only on
  `relay.ActorInvoker`.
- No `cmd/erya`, MCP server, or `web/` changes.
- All production functions obey `funlen <= 80`, `gocognit <= 30`, `errorlint`, `noctx`,
  `bodyclose`, and zero `deadcode -test` findings.
