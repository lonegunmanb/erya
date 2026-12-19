# Feature Specification: Slice 003 — `internal/relay` Per-Key Ordered Relay Bus & Turn-Lock Deadlock Guard

**Feature Branch**: `003-relay-bus`

**Created**: 2026-12-19

**Status**: Implemented

**Input**: `docs/stage1/003-relay-bus.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Async Outbox Relay with Ack Writeback (`RelayBus`) (Priority: P1)

As an `erya` actor runtime (and Slice 006 generated-actor test harness), I need an `ActorInvoker` abstraction, a `RelayBus.HandleOutbox` that invokes the target actor method under `BusOptions.StepRPCTimeout`, classifies poison vs retryable responses via `protocol.ClassifyAckVerdict`, and asynchronously calls the sender's `AckOutbox` under `AckRPCTimeout` (detached from caller cancellation) so outbox settlement is deterministic and lossless without touching `daprd`.

**Why this priority**: Slices 004/006 and runtime actors rely on this frozen relay contract to deliver outbox envelopes and settle head-of-line acknowledgements.

**Independent Test**: `go test -race -count=1 -v ./internal/relay/...` exercising `TestRelay_Adversarial` and `NewRelayBus` directly; `gofmt`, `go vet ./...`, and `golangci-lint run ./internal/relay/...`.

**Acceptance Scenarios**:

1. **Given** a valid `OutboxEnvelope` and a target responding `{"accepted":true}`, **When** `HandleOutbox` runs, **Then** the target method is invoked once with the envelope payload and the sender receives `AckOutbox` with `AckOutboxReq{MessageID, Verdict: ACK_ACCEPTED}`.
2. **Given** a poison response such as `{"error_code":"AGENT_MODE_REJECTED"}`, **When** `HandleOutbox` runs, **Then** the returned verdict is `ACK_STALE_OR_DELETED` after exactly one target invocation (no internal retry loop) and the sender receives the same verdict.
3. **Given** a missing `MessageID`, `TargetActorType`, or `TargetMethod`, **When** `HandleOutbox` runs, **Then** it returns `ACK_STALE_OR_DELETED` without invoking any actor.
4. **Given** a partially specified sender (`SenderActorType`/`SenderActorID` empty), **When** `HandleOutbox` runs, **Then** no `AckOutbox` callback is attempted.

### User Story 2 - Per-Key FIFO & Single-Flight Wake (`InMemoryBus`) (Priority: P1)

As an actor test harness, I need `InMemoryBus` implementing `protocol.Publisher` with one serial FIFO worker per `(TargetActorType, TargetActorID)` key for outboxes (parallel across keys, non-blocking `PublishOutbox`) and a `WakeCoalescer` that runs at most one in-flight `InvokeActor` per `(TargetActorType, TargetActorID, TargetMethod)` wake key with at most one coalesced pending tail run, plus idempotent `Close()` that rejects new publications with `ErrBusClosed` and drains all workers.

**Why this priority**: Ensures deterministic same-actor ordering, cross-actor parallelism, and bounded wake storms under `-race` with zero goroutine leaks.

**Independent Test**: `TestRelay_PerTargetFIFOAndCrossTargetParallelism` and `TestRelay_WakeSingleFlightCoalescing` under `go test -race`.

**Acceptance Scenarios**:

1. **Given** 5 outbox messages queued for `(SpaceActor, "s1")` while `(SpaceActor, "s2")` is blocked in its target invocation, **When** `PublishOutbox` is called, **Then** `s1` messages are delivered strictly `1..5` with sender `AckOutbox` writebacks while `s2` remains blocked (no cross-key head-of-line blocking).
2. **Given** a blocked first `TryDispatch` wake invocation, **When** 50 `PublishWake` calls hammer the same wake key and the barrier is released, **Then** underlying `InvokeActor` calls equal exactly `2` (in-flight run + one coalesced tail run) with payload `{}`.
3. **Given** `Close()` is invoked while outbox work is in-flight/queued, **When** `Close()` returns, **Then** queued items are drained, subsequent `PublishOutbox`/`PublishWake` return `ErrBusClosed`, and repeated `Close()` is idempotent.

### User Story 3 - Synchronous Reentrant Turn Deadlock Guard (`NewTurnLockedInvoker`) (Priority: P1)

As an actor test author, I need `NewTurnLockedInvoker` to track held `(actorType, actorID)` turns in an immutable per-chain context slice and immediately fail synchronous self-calls (`A -> A`) or cycles (`A -> B -> A`) with `ErrReentrantTurnDeadlock`, while allowing `A -> B` and parallel sibling calls `A -> B` + `A -> C` safely under `-race`.

**Why this priority**: Enforces the async `WakeSelf`/`Emit` iron rule by catching deadlocking synchronous reentrancy at unit-test time.

**Independent Test**: `TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy` under `go test -race`.

**Acceptance Scenarios**:

1. **Given** a turn holding `ActorA/a1`, **When** `InvokeActor` targets `ActorA/a1`, **Then** `errors.Is(err, ErrReentrantTurnDeadlock)` is true and the base invoker is never called.
2. **Given** a chain `ActorA/a1 -> ActorB/b1 -> ActorA/a1`, **When** `b1` synchronously invokes `a1`, **Then** the error wraps `ErrReentrantTurnDeadlock` and the base invoker is never reached for `a1`.
3. **Given** a turn holding `ActorA/a1`, **When** parallel calls target `ActorB/b1` and `ActorB/c1`, **Then** all succeed without data races and child contexts do not leak sibling holds.

### Edge Cases

- `BusOptions` defaults: `StepRPCTimeout <= 0` → `protocol.DefaultStepRPCTimeout`; `AckRPCTimeout <= 0` → `protocol.DefaultFastActorRPCTimeout`; `DisableWakeWait` forces `WakeDelay = 0`; `WakeDelay < 0` (`NoWakeDelay`) → `0`; `WakeDelay == 0` → `protocol.DefaultRelayWakeDelay`.
- `HandleOutbox` ack writeback ignores `AckOutbox` errors and uses `context.WithoutCancel` before applying `AckRPCTimeout` so caller cancellation cannot abort settlement.
- Malformed/empty target responses classify as `ACK_RETRYABLE_ERROR`, still writing back the verdict.
- UTF-8 payloads and message IDs round-trip byte-for-byte through relay and ack serialization.
- Concurrent `PublishOutbox`/`PublishWake` with `Close()` must be race-free: publish either succeeds before close or returns `ErrBusClosed`.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: Provide `internal/relay/invoker.go` with `ErrReentrantTurnDeadlock`, `ActorInvoker`, `EnterTurnFunc`, and `NewTurnLockedInvoker` using immutable `[]string` held turns carried via private context key and `slices.Clone`.
- **FR-002**: Provide `internal/relay/bus.go` with `BusOptions` (including `NoWakeDelay`), `RelayBus`, `NewRelayBus`, option normalization defaults, and `HandleOutbox` performing validation, timeout-bounded target invoke, `protocol.ClassifyAckVerdict`, and `AckOutbox` writeback.
- **FR-003**: Provide `internal/relay/wake.go` with `WakeCoalescer`, `NewWakeCoalescer`, `Trigger`, and `Close` implementing per-key single-flight coalescing (`running`/`pending`, at most 2 invokes for a storm), optional stop-interruptible `WakeDelay`, `{}` payload, and graceful drain.
- **FR-004**: Provide `internal/relay/inmem.go` with `ErrBusClosed`, `InMemoryBus` implementing `protocol.Publisher` (`PublishOutbox`, `PublishWake`, `Close`), non-blocking per-target FIFO queues with one worker goroutine per target key, and idempotent drain-on-close.
- **FR-005**: Provide `internal/relay/relay_test.go` (package `relay_test`) with `TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy`, `TestRelay_PerTargetFIFOAndCrossTargetParallelism`, `TestRelay_WakeSingleFlightCoalescing`, and consolidated five-axis `TestRelay_Adversarial`.
- **FR-006**: Do not modify frozen Slice 001/002 signatures, add no new external dependencies, and stay strictly within `internal/relay/**`, `go.mod`/`go.sum`, and `specs/003-relay-bus/**`.
- **FR-007**: Pass `gofmt`, `go vet`, `golangci-lint` (`.golangci.yml`, including `funlen` ≤ 80 and `gocognit` < 30), deadcode reachability, and `go test -race -count=1 ./internal/relay/...`.

### Key Entities

- `ActorInvoker` / `EnterTurnFunc` — target invocation seam and turn-entry context marker.
- `RelayBus` / `BusOptions` — target delivery, poison classification, sender ack writeback.
- `WakeCoalescer` — single-flight per-wake-key state machine (`running`, `pending`).
- `InMemoryBus` — in-process `protocol.Publisher` with per-target FIFO queues and wake coalescing.

## Success Criteria *(mandatory)*

- **SC-001**: All exported signatures in `docs/stage1/003-relay-bus.md` match verbatim (`ActorInvoker`, `NewTurnLockedInvoker`, `BusOptions`, `RelayBus`, `HandleOutbox`, `InMemoryBus`, `NewInMemoryBus`, `PublishOutbox`, `PublishWake`, `Close`, `ErrBusClosed`, `ErrReentrantTurnDeadlock`, `NoWakeDelay`).
- **SC-002**: `go test -race -count=1 -v ./internal/relay/...` passes all required positive and consolidated five-axis adversarial tests with zero goroutine leaks.
- **SC-003**: `gofmt -l ./internal/relay` is empty, `go vet ./internal/relay/...` passes, and `golangci-lint run ./internal/relay/...` reports zero issues.
- **SC-004**: No files outside `internal/relay/**`, `go.mod`/`go.sum`, and `specs/003-relay-bus/**` are modified; zero `sofa` imports and zero top-level `cmd/` changes.
