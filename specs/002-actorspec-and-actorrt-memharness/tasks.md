# Tasks: Slice 002 — `internal/actorspec` & `internal/actorrt`

**Input**: Design documents from `/specs/002-actorspec-and-actorrt-memharness/`

**Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/002-actorspec-and-actorrt-memharness.md`

## Phase 1: Setup

- [x] T001 Create Spec-First artifacts under `specs/002-actorspec-and-actorrt-memharness/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Add `github.com/dapr/go-sdk` v1.16.0 to `go.mod` / `go.sum` and keep module tidy.

## Phase 2: Compile-Time Markers (`internal/actorspec`)

- [x] T003 Create `internal/actorspec/markers.go` with the exact frozen zero-runtime marker source (stdlib `cmp`, `time` only).

## Phase 3: Runtime Envelope & Pure Functions (`internal/actorrt`)

- [x] T004 Create `internal/actorrt/envelope.go`: `KeyActorEnvelope`, error sentinels, `PersistedEnvelope`, `CloneDomain`, `SortedKeys`, immutable `Set*`/`Seq*`/`Map*` pure functions.

## Phase 4: Runtime & Memory Harness (`internal/actorrt`)

- [x] T005 Create `internal/actorrt/runtime.go`: `ReminderScheduler`, `FallbackHandler`, `Config`, `Runtime`, `NewRuntime`, `Config`, `LoadEnvelope`, `StageOutbox`, `SaveAtomic`, `FlushHeadOutbox`, `AckOutbox`, `PublishWake`.
- [x] T006 Create `internal/actorrt/mem_harness.go`: `MemStateManager` (8 `actor.StateManagerContext` methods + `FailNextSave`/`SaveCount`), `MemReminderScheduler`, `MemHarness` public API.
- [x] T007 Create `internal/actorrt/trace_nop.go` (`//go:build !with_tla`) and `internal/actorrt/trace_tla.go` (`//go:build with_tla`) with `EmitTransitionTrace`, `SetTraceWriter`, and `ERYA_TLA_TRACE_FILE` NDJSON output.

## Phase 5: Tests & Verification

- [x] T008 Write `internal/actorrt/runtime_test.go` with `TestActorRuntime_SaveFailureFlushesStagedDirtyState`, `TestActorRuntime_FlushRegistersAckReminderBeforePublish`, `TestActorRuntime_SimulateDeactivateAndNilMapRepair`, consolidated `TestActorRuntime_Adversarial`, and `MemStateManager`/`MemReminderScheduler`/`MemHarness` coverage.
- [x] T009 Write `internal/actorrt/trace_tla_test.go` (`//go:build with_tla`) covering NDJSON format, env-file fallback, and concurrent write safety.
- [x] T010 Run `gofmt -w ./internal/actorspec ./internal/actorrt`, `go vet ./...`, `go test -race -count=1 -v ./internal/actorrt/...`, and `go test -tags with_tla -race -count=1 -v ./internal/actorrt/...`.
- [x] T011 Run repository quality gate `go run ./scripts/check-go-quality.go` and confirm zero lint/deadcode/test failures.
- [x] T012 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T013 Repair QC Round 1 Dapr SDK cache defects: invalidate warm tracker entry after failed `Get`/`Save` without persisted writes (`invalidateEnvelopeCache`), detach returned envelopes, and propagate fallback `AckOutbox` save errors.
- [x] T014 Add `internal/actorrt/dapr_cache_test.go` real pinned Dapr SDK v1.16.0 cache regressions for failed save/no phantom publish/retry, transient read recovery, rejected ACK queue preservation, and MemHarness fallback save-failure retry.
- [x] T015 Re-run `go test -race`, `with_tla` tests, `golangci-lint`, and `go run ./scripts/check-go-quality.go`; refresh summary test evidence.
- [x] T016 Repair QC Round 2: preserve typed Control/Domain returned by `Get` (detach only Outbox slice/payload bytes), keeping the explicit `CloneDomain` contract, cache invalidation, and fallback error propagation.
- [x] T017 Move all Dapr cache helpers/tests into the blueprint-allowed `internal/actorrt/runtime_test.go`, delete `dapr_cache_test.go`, and add table-driven `TestSlice002QCRound2Overlay` covering omitted map preservation (MemHarness + cold Dapr), warm ACK uint64 token preservation, and typed-nil optional domain load.
- [x] T018 Re-run targeted, race, `with_tla`, and lint checks; refresh summary references/dispositions.
