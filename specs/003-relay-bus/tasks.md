# Tasks: Slice 003 — `internal/relay`

**Input**: Design documents from `/specs/003-relay-bus/`

**Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/003-relay-bus.md`, `internal/protocol` (001), `internal/actorrt` (002)

## Phase 1: Setup

- [x] T001 Create Spec-First artifacts under `specs/003-relay-bus/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Confirm `go.mod` requires no new dependencies (relay uses stdlib + `internal/protocol` only).

## Phase 2: Red-First Tests

- [x] T003 Write failing `internal/relay/relay_test.go` (package `relay_test`) with `TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy`, `TestRelay_PerTargetFIFOAndCrossTargetParallelism`, `TestRelay_WakeSingleFlightCoalescing`, and consolidated `TestRelay_Adversarial`; confirm red before implementation.

## Phase 3: Production Implementation

- [x] T004 Create `internal/relay/invoker.go`: `ErrReentrantTurnDeadlock`, `ActorInvoker`, `EnterTurnFunc`, `NewTurnLockedInvoker` with immutable held-turn slice context tracking.
- [x] T005 Create `internal/relay/bus.go`: `NoWakeDelay`, `BusOptions`, normalization defaults, `RelayBus`, `NewRelayBus`, `HandleOutbox` (validation, target invoke timeout, poison classification, `AckOutbox` writeback).
- [x] T006 Create `internal/relay/wake.go`: `WakeCoalescer`, `NewWakeCoalescer`, `Trigger`, `Close` with per-key single-flight coalescing, stop-interruptible delay, graceful drain.
- [x] T007 Create `internal/relay/inmem.go`: `ErrBusClosed`, `InMemoryBus`, `NewInMemoryBus`, `PublishOutbox`, `PublishWake`, `Close` implementing `protocol.Publisher` with per-target FIFO workers and `WakeCoalescer`.

## Phase 4: Verification & Summary

- [x] T008 Run `gofmt -w ./internal/relay`, `go vet ./internal/relay/...`, and targeted `go test -race -count=1 -v ./internal/relay/...` until green.
- [x] T009 Run `golangci-lint run ./internal/relay/...` and deadcode reachability check for `./internal/relay/...`; fix all findings.
- [x] T010 Write `/.sofa/artifacts/summary.md` with mandatory `## Production Wiring` and `## Rerun & Compat Tests` including exact paths/lines and test names/results.
