# Spec — 017 EventJournalActor("global")

## Overview

Slice 017 implements the model-first `EventJournalActor("global")`: the durable
sink for `erya`'s unified cognitive and governance event stream. It is driven
by `SPACE_TO_JOURNAL` outbox acknowledgements from `SpaceCatalogActor` and
`SpaceActor`, and it is intentionally completed before slices 018/019 so those
slices can exercise a real journal actor end to end.

## Archived Contract

- Frozen actor specification: `contracts/actors/journal/event_journal_spec.go`
  (package `journal`).
- Actor metadata: `name=EventJournal`, `actor_type=EventJournalActor`,
  `ctrl=JournalCtrl`, `domain_state=JournalDomain`, `boundary=SPACE_TO_JOURNAL`.
- Bounded TLA+ domains: `MsgIDs={"m1","m2"}`, `MaxSeen=2`, `MaxEpoch=3`,
  `MaxCursor=4`.
- Control state (`JournalCtrl`): `Epoch` (default 1), `Cursor` (default 0),
  `SeenMsgIDs` (sequence).
- RPCs:
  - `AppendBatch(AppendBatchReq) AppendBatchResp` — idempotent batch append.
  - `RotateEpoch(RotateEpochReq) RotateEpochResp` — epoch rotation.
  - `PollEvents(PollEventsReq) PollEventsResp` — read-only permission-trimmed
    journal query.
- Safety invariants:
  - `EpochAlwaysPositive`: `Epoch >= 1`.
  - `SeenRequiresPositiveCursor`: non-empty `SeenMsgIDs` implies `Cursor >= 1`.

## Functional Requirements

- **FR-017-1 (Idempotent Append):** `AppendBatch` accepts a `MessageID` and
  event batch. Replaying the same `MessageID` returns `Accepted=true`,
  `Duplicate=true`, the original `FirstCursor` when retained (otherwise `0`),
  and the current `JournalEpoch` without advancing the journal cursor or
  appending records. The actor's `SeenMsgIDs` control state is authoritative
  for already-acknowledged messages, so delayed replays still settle
  idempotently after the Stage 2 domain dedupe entry has expired, including
  after epoch rotation and actor restart.
- **FR-017-1a (Empty Batch No-Op):** `AppendBatch` with a valid `MessageID`
  and an empty `Events` slice returns `Accepted=true`, `Duplicate=false`,
  `FirstCursor=0`, and the current `JournalEpoch`, represented by the explicit
  `AppendNoOp` outcome. It records no `SeenMsgIDs`, does not advance control
  `Cursor`, and appends no journal records; repeated delivery settles the same
  way across restarts. Blank `MessageID` is still rejected first.
- **FR-017-2 (RelayBus Ack Alignment):** `AppendBatchResp` exposes snake-case
  JSON fields `accepted`, optional `duplicate`, `first_cursor`, and
  `journal_epoch` so `protocol.ClassifyAckVerdict(SPACE_TO_JOURNAL, raw, nil)`
  maps first delivery to `AckAccepted` and duplicate delivery to
  `AckDuplicateNoOp`.
- **FR-017-3 (Epoch Rotation & Gap Detection):** `RotateEpoch` advances both
  control `Epoch` and domain `JournalEpoch` monotonically. Polling with the old
  `ExpectedEpoch` returns `GapDetected=true` with `GapEpochMismatch`.
- **FR-017-4 (Pure Domain Adapter):** `internal/actor/journal/domain.Logic`
  implements the generated `journal.JournalDomainLogic` using Stage 2
  `domain.AppendJournalBatch`, `domain.PollJournal`, and `domain.JournalState`.
  It holds only the read-only scalar `MaxCapacity` and passes
  `tools/hookspurity` (`HP001`–`HP005`).
- **FR-017-5 (VaultFence Filtering):** `PollEvents` delegates to
  `domain.PollJournal` with the supplied `CatalogState` and subscriber, so
  unauthorized VaultFence space events are silently filtered while the visible
  cursor still advances.
- **FR-017-6 (Capacity Eviction):** When the journal exceeds `MaxCapacity`,
  the ring evicts oldest records; a poll from an evicted cursor returns
  `GapCursorEvicted` with `NextCursor = OldestCursor - 1`.
- **FR-017-7 (Restart Durability):** `MemHarness.SimulateDeactivate("global")`
  followed by re-activation preserves journal records, epoch, cursor, and
  idempotency table.
- **FR-017-8 (Input Validation):** Blank `MessageID` returns an error wrapping
  `domain.ErrInvalidJournalConfig` and leaves journal state unchanged.
- **FR-017-9 (Generation Discipline):** `domain_iface.gen.go`,
  `event_journal_actor.gen.go`, `verification/tla/generated/EventJournal.tla`,
  and `EventJournal.cfg` are produced only by `tools/specgen`; a byte-level
  `TestGeneratedGoMatchesSpec` drift guard protects the generated Go files.
- **FR-017-10 (Formal Verification):** `EventJournal.tla` is verified by TLC
  through `scripts/verify-tla.go`, and `proofs.lock.json` is updated with the
  verified fingerprint.

## Non-Goals

- No REST, WebSocket, CLI, or MCP server wiring in this slice.
- No new journal semantics duplicated outside `internal/domain`.
- No `github.com/lonegunmanb/sofa/...` imports and no CGo.

## Acceptance Criteria

1. `go test -count=1 ./internal/actor/journal/...` passes, including the four
   required tests, the adversarial matrix, and the QC regressions for
   late replay after dedupe expiry and empty-batch retry settlement.
2. `go run ./scripts/verify-tla.go` verifies `EventJournal` and `WorkerTicket`
   (incremental cache where unchanged).
3. `go run ./scripts/check-go-quality.go` reports `ALL GATES PASSED`.
