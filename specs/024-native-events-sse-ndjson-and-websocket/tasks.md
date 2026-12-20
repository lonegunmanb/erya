# Tasks — Slice 024 Native Cursor Event Subscriptions

- [x] T024-01 Write spec, plan, and tasks under `specs/024-native-events-sse-ndjson-and-websocket/`.
- [x] T024-02 Write red-first `internal/server/events_api_test.go` covering Poll/SSE/NDJSON,
      WebSocket live push + gap, and 5-axis `TestEventsAPI_Adversarial`.
- [x] T024-03 Confirm red baseline before implementation.
- [x] T024-04 Promote pure-Go `github.com/coder/websocket v1.8.15` as a direct dependency.
- [x] T024-05 Add `ActorClient.PollEvents` over `relay.ActorInvoker` in
      `internal/server/facade.go`.
- [x] T024-06 Implement `internal/server/event_hub.go` frames, params parser, tail alignment,
      and fresh-snapshot polling pump with scope-safe cursor progression.
- [x] T024-07 Implement `internal/server/handlers_events.go` poll, SSE/NDJSON stream, and
      WebSocket handlers with clean disconnect handling.
- [x] T024-08 Wire event routes and `EventPollInterval` option in `internal/server/server.go`.
- [x] T024-09 Run targeted tests with race detector and fix failures.
- [x] T024-10 Run full `go run ./scripts/check-go-quality.go` and fix lint/deadcode/test findings.
- [x] T024-11 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
