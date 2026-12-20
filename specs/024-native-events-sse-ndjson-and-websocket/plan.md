# Plan — Slice 024 Native Cursor Event Subscriptions

## 1. Spec-First Contract

- Inputs: `docs/stage4/README.md`, `docs/stage4/024-native-events-sse-ndjson-and-websocket.md`,
  `.specify/memory/constitution.md`, `.specify/memory` governance, and Stage 4 iron rules.
- Frozen production changes:
  - Modify `go.mod` / `go.sum` (promote pure-Go `github.com/coder/websocket v1.8.15`).
  - Modify `internal/server/facade.go` (`ActorClient.PollEvents`).
  - Modify `internal/server/server.go` (`Options.EventPollInterval` and routes).
  - Create `internal/server/event_hub.go`.
  - Create `internal/server/handlers_events.go`.
  - Create `internal/server/events_api_test.go`.
- Workspace planning artifacts under `specs/024-native-events-sse-ndjson-and-websocket/`.

## 2. Design

### 2.1 Unified Invoker Facade

`ActorClient.invoke` keeps catalog requests on `SpaceCatalogActor/global`; a shared
`invokeActor` helper adds `PollEvents` routed to `EventJournalActor/global/PollEvents`.
The server package never references `MemCluster` or `DaprActorHost`.

### 2.2 Event Pump & Wire Frames

`StreamParams` is parsed once at the HTTP/WS boundary. For `tail_only=true && AfterCursor == 0`,
the handler performs the O(1) tail probe (`AfterCursor = math.MaxUint64`) before flushing
stream headers or accepting the WebSocket handshake, so clients cannot race ahead of tail
alignment; `StreamEvents` repeats the same alignment for direct callers. Every poll tick
fetches `GetCatalogSnapshot(Caller: &principal)` and passes `snap.Catalog` into
`PollEvents` with the authenticated principal and caller limits. `domain.PollJournal`
silently filters unauthorized and `VaultFence`-isolated records; the pump advances its local
cursor to `res.NextCursor` even when records are silently omitted, and emits `FrameGap` on
`GapDetected` before updating epoch and cursor.

### 2.3 HTTP/SSE/NDJSON/WebSocket Handlers

- Poll maps query params onto `domain.JournalPollReq` and writes `domain.JournalPollResp`.
- Stream selects NDJSON via `format=ndjson` or `Accept: application/x-ndjson`, otherwise SSE.
  SSE frames include `id: <next_cursor>`, `event: erya.event`/`erya.gap`, and JSON `data`.
  NDJSON writes one JSON `StreamFrame` per line. Both flush every frame.
- WebSocket parses params and performs tail alignment before `websocket.Accept`, then uses
  `conn.CloseRead(r.Context())` for peer-close cancellation and writes JSON `StreamFrame`
  payloads with `conn.Write(wsCtx, websocket.MessageText, payload)`.

### 2.4 Server Wiring

`Options.EventPollInterval` defaults to `50ms` when unset/non-positive. New routes
`/api/v1/events/poll`, `/api/v1/events/stream`, and `/api/v1/ws` mount inside the existing
authenticated `/api/v1` chi group.

## 3. Tests & Adversarial Matrix

- `TestEventsAPI_PollSSEAndNDJSONStream`: real `httptest.NewServer` + `MemCluster.Invoker()`;
  seeds journal events, verifies cursor paging and `space`/`types` filters, SSE framing,
  single-line NDJSON framing, and `tail_only=true` no-history replay plus live new event.
- `TestEventsAPI_WebSocketLivePushAndGapDetection`: real `coder/websocket.Dial`; verifies
  live `FrameEvent`, then `RotateEpoch` produces `FrameGap` with `EPOCH_MISMATCH`, followed by
  recovery to new epoch events.
- `TestEventsAPI_Adversarial`: VaultFence `/internal/hr` events silently omitted for
  `user:alice` over Poll, NDJSON, and WebSocket with cursor progression; invalid
  `after_cursor=abc` / `space=/../bad` return 400; unauthenticated `/api/v1/ws` returns 401;
  multi-byte/newline summary framing keeps NDJSON single-line.
- Red-first: tests written and observed failing before production implementation.

## 4. Verification Gates

1. `go test -race -count=1 ./internal/server/...`
2. `go run ./scripts/check-go-quality.go`
