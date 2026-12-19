# Implementation Plan: Slice 003 — `internal/relay`

**Branch**: `003-relay-bus` | **Date**: 2026-12-19 | **Spec**: [`spec.md`](./spec.md)

**Input**: `docs/stage1/003-relay-bus.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4.

## Summary

Deliver `internal/relay` as the Stage 1 L0 cross-actor asynchronous relay layer (SWU = 9):

1. `invoker.go` — `ActorInvoker`, `EnterTurnFunc`, `ErrReentrantTurnDeadlock`, and `NewTurnLockedInvoker` tracking immutable held-turn slices in `context.Context`.
2. `bus.go` — `BusOptions` (including `NoWakeDelay`), `RelayBus`, and `HandleOutbox` (validation → timeout-bounded target invoke → `protocol.ClassifyAckVerdict` → detached `AckOutbox` callback).
3. `wake.go` — `WakeCoalescer` single-flight wake state machine (`Trigger` with `running`/`pending` per wake key, optional stop-interruptible delay, `Close` drain).
4. `inmem.go` — `InMemoryBus` implementing `protocol.Publisher` with per-target-key FIFO queues, one background worker per target key, `WakeCoalescer`, `ErrBusClosed`, and idempotent drain-on-`Close`.
5. `relay_test.go` — Red-first Tier 1 tests including the 4 mandated test functions and consolidated five-axis `TestRelay_Adversarial`.

## Technical Context

**Language/Version**: Go 1.27.3 (module `github.com/lonegunmanb/erya`)

**Primary Dependencies**: Go standard library (`context`, `encoding/json`, `errors`, `fmt`, `slices`, `sync`, `time`), `github.com/lonegunmanb/erya/internal/protocol`.

**Storage**: None; pure in-memory queues/state with `sync.Mutex`/`sync.WaitGroup`.

**Testing**: Tier 1 pure in-process tests with real `NewRelayBus`, `NewInMemoryBus`, `NewTurnLockedInvoker` under `-race`; no `daprd`, no external processes, no network.

**Target Platform**: Cross-platform Go (Linux/Windows/macOS).

**Constraints**: Exact frozen signatures from `docs/stage1/003-relay-bus.md`; zero `sofa` imports; no top-level `cmd/` changes; no edits to `internal/protocol` or `internal/actorrt`; `funlen` ≤ 80 lines and `gocognit` < 30; zero deadcode; file list fixed to 5 files in `internal/relay`.

**Scale/Scope**: SWU = 9; 4 production files + 1 test file.

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

- **I. Dynamic Ontology & Hierarchical Spaces**: N/A; L0 runtime relay primitive only (pass).
- **II. Immutable Evidence, Reversible Mentions**: Outbox envelopes delivered FIFO per target with head-of-line ack writeback; no silent drop on close (drain) (pass).
- **III. Deterministic Low-Power Reasoning**: Deterministic FIFO ordering and single-flight wake coalescing; no wall-clock dependency beyond explicit configurable timeouts/delays (pass).
- **IV. Honest Epistemic States, Dual-Principal Governance**: Envelopes passed through losslessly; poison responses settle to `AckStaleOrDeleted` via protocol table (pass).
- **V. Minimalism, Micro-Slicing & Adversarial Verification**: SWU = 9 ≤ 12; Red-first TDD + consolidated `TestRelay_Adversarial` covering all five axes (pass).
- **VI. Model-First Short-Turn Dapr Actors & TLA+**: `NewTurnLockedInvoker` enforces async-only `WakeSelf`/`Emit` iron law, catching synchronous reentrancy/cycles immediately; `NewInMemoryBus` decouples test harness from `daprd` (pass).
- **Architectural Boundaries**: Zero `sofa` coupling, zero top-level `cmd/`, scope limited to `internal/relay/**`, `go.mod`/`go.sum` (unchanged), and `specs/003-relay-bus/**` (pass).

## Project Structure

### Documentation (this feature)

```text
specs/003-relay-bus/
├── spec.md
├── plan.md
└── tasks.md
```

### Source Code (repository root)

```text
internal/
└── relay/
    ├── invoker.go
    ├── bus.go
    ├── wake.go
    ├── inmem.go
    └── relay_test.go
```

## Design Notes

### `invoker.go`

- Private `heldTurnsKey struct{}` carries `[]string` keys `actorType + "/" + actorID`.
- `NewTurnLockedInvoker` returns a `turnLockedInvoker` and an `EnterTurnFunc` that appends to `slices.Clone(held)` and returns a no-op release closure.
- `InvokeActor` checks `slices.Contains(held, targetKey)` before delegating; on hit returns `fmt.Errorf("%w: chain %v -> %s.%s", ErrReentrantTurnDeadlock, held, targetKey, method)` without calling `base`; otherwise appends `targetKey` to a cloned slice and injects into a child context before delegating.

### `bus.go`

- `const NoWakeDelay time.Duration = -1` lets callers explicitly disable wake delay (`<0` → `0`).
- `normalizeBusOptions`: Step/Ack defaults from protocol constants; `DisableWakeWait` or negative `WakeDelay` → `0`; zero `WakeDelay` → `protocol.DefaultRelayWakeDelay`.
- `HandleOutbox`: empty `MessageID`/`TargetActorType`/`TargetMethod` → `AckStaleOrDeleted` immediately; else timeout-bounded invoke, `protocol.ClassifyAckVerdict`, then if both sender fields non-empty marshal `AckOutboxReq` and call sender `AckOutbox` with `context.WithoutCancel(ctx)` + `AckRPCTimeout`, ignoring callback errors, then return verdict.

### `wake.go`

- `WakeCoalescer` keyed by `TargetActorType + "/" + TargetActorID + "/" + TargetMethod`, holding `*wakeEntry{running, pending}`.
- `Trigger`: closed → `ErrBusClosed`; running → set `pending = true` and return; else set `running = true, pending = false`, `wg.Add(1)`, launch one worker goroutine.
- Worker loop: stop-interruptible `WakeDelay` wait (stop channel); invoke target with timeout context derived from fresh `context.Background()` and payload `[]byte("{}")` (never inherits caller turn-lock values); under lock if closed or `!pending` clear entry/delete/exit, else clear `pending` and loop again.
- `Close`: idempotent under mutex, sets `closed`, closes `stopCh`, waits `wg.Wait()`.

### `inmem.go`

- `InMemoryBus` holds `RelayBus`, `WakeCoalescer`, `bgCtx = context.Background()`, mutex-protected `queues map[string]*outboxQueue` (`items []protocol.OutboxEnvelope`, `notify chan struct{}` cap 1), `stopCh`, `wg`, `closed`, `closeOnce`.
- `PublishOutbox`: under mutex reject closed (`ErrBusClosed`), get/create queue + spawn worker (`wg.Add(1)`) if absent, append item, non-blocking notify, unlock, return nil. Worker pops FIFO under mutex, calls `relay.HandleOutbox(bgCtx, item)` outside mutex; on empty+closed exits; else selects `notify`/`stopCh`. On close, remaining queued items drain before exit.
- `PublishWake`: under bus mutex reject closed (closes race window with `Close`), else call `wake.Trigger` while holding bus mutex.
- `Close`: `sync.Once` sets `closed`, closes `stopCh`, calls `wake.Close()`, waits outbox `wg.Wait()`; concurrent/repeated callers block until drain completes and return nil.

### Tests (`relay_test.go`, package `relay_test`)

- `TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy`: self-call `A->A`, cycle `A->B->A`, allowed `A->B`, and parallel sibling `A->B`/`A->C` under `-race`.
- `TestRelay_PerTargetFIFOAndCrossTargetParallelism`: blocked `s2` worker must not block `s1` 1..5 FIFO delivery + ordered sender `AckOutbox` writebacks before `s2` release.
- `TestRelay_WakeSingleFlightCoalescing`: blocked first `TryDispatch`, 50 concurrent `PublishWake`, release → exactly 2 invokes with `{}` payload.
- `TestRelay_Adversarial`: consolidated five-axis matrix — invalid envelope/sender-partial fail-closed, poison/malformed/retry classification with ack writeback fidelity, real `StepRPCTimeout` retryable, `Close` drain + `ErrBusClosed` + idempotency + concurrent publish race, UTF-8 payload/message ID fidelity, default/`DisableWakeWait`/`NoWakeDelay` normalization, direct `WakeCoalescer` closed behavior.

## Complexity Tracking

No constitution violations. Production functions kept small and split with unexported helpers to satisfy `funlen` ≤ 80 and `gocognit` < 30; all exported symbols are reached from production code or tests for zero deadcode.
