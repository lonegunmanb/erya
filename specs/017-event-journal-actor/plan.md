# Plan — 017 EventJournalActor("global")

## Architecture

- **Model-first source:** `contracts/actors/journal/event_journal_spec.go` is a
  standalone package containing the frozen DSL actor spec. `tools/specgen`
  parses it with `go/packages` and emits reflection-free Go plus TLA+.
- **Generated Go (`package journal`):**
  - `internal/actor/journal/domain_iface.gen.go`: control defaulting/cloning,
    request/response types, `JournalDomainLogic` interface, and
    `defaultJournalDomain()`.
  - `internal/actor/journal/event_journal_actor.gen.go`: turn-locked
    `EventJournalActor` with `AppendBatch`, `RotateEpoch`, `PollEvents`, and
    outbox acknowledgement support.
- **Domain alias:** `internal/actor/journal/types.go` declares
  `type JournalDomain = domain.JournalState` so generated code compiles against
  Stage 2 state without a duplicate model.
- **Pure adapter:** `internal/actor/journal/domain/logic.go` implements the
  generated interface with `Logic{MaxCapacity int}`. It delegates entirely to
  `domain.NewJournalState`, `domain.AppendJournalBatch`, and
  `domain.PollJournal`.
  - Because generated actor code deep-clones domain state before invoking
    logic, and `JournalState.Clone()` normalizes zero capacity to
    `DefaultJournalMaxCapacity`, the adapter treats an empty journal
    (`len(dom.Records) == 0`) as uninitialized when `MaxCapacity > 0` and
    initializes it with `max(dom.JournalEpoch, ctrl.Epoch, 1)` and the
    configured capacity. Persisted non-empty state always keeps its persisted
    capacity.
  - For non-empty batches, the adapter treats control `SeenMsgIDs` as the
    authoritative acknowledged-message record and returns `AppendDuplicate`
    without calling the domain append when the ID is present, so delayed
    replays remain terminal even after domain dedupe retention expiry.
  - For empty batches, the adapter validates through Stage 2
    `AppendJournalBatch` and returns the explicit `AppendNoOp` outcome, which
    the generated actor handles without mutating control cursor or
    `SeenMsgIDs`.
- **Formal verification:** `scripts/verify-tla.go` discovers specs recursively
  under `contracts/actors` (replacing the absent `verify-tla.ps1`), runs
  `specgen` generate + `--check`, and invokes TLC through the incremental lock
  file. No `--force` is used by default.

## Files

- Create `contracts/actors/journal/event_journal_spec.go`.
- Create `internal/actor/journal/types.go`.
- Create generated `internal/actor/journal/domain_iface.gen.go`.
- Create generated `internal/actor/journal/event_journal_actor.gen.go`.
- Create `internal/actor/journal/domain/logic.go`.
- Create `internal/actor/journal/domain/logic_test.go`.
- Create generated `verification/tla/generated/EventJournal.tla`.
- Create generated `verification/tla/generated/EventJournal.cfg`.
- Update generated `verification/tla/generated/proofs.lock.json`.
- Modify `scripts/verify-tla.go` (`discoverSpecs` recursively walks spec
  directories with `filepath.WalkDir` and sorts discovered files).

## Testing Strategy

1. `TestGeneratedGoMatchesSpec`: byte-compares `specgen.GenerateGo` output with
   both generated files on disk.
2. `TestEventJournalActor_AppendIdempotentAndClassifyAckVerdict`: uses real
   `actorrt.MemHarness`, activates `EventJournalActor("global")`, appends the
   same `MessageID` twice, asserts JSON shapes and `ClassifyAckVerdict`
   (`AckAccepted` then `AckDuplicateNoOp`), and verifies cursor stability.
3. `TestEventJournalActor_RotateEpochTriggersGapAndDeactivateRecovery`: checks
   epoch rotation, `GapEpochMismatch` for stale `ExpectedEpoch`, dedup and
   event recovery after `SimulateDeactivate`.
4. `TestEventJournalActor_LateReplayAfterDedupeExpiry`: capacity-2 harness
   commits an original batch plus six unrelated producer batches until the
   domain dedupe entry expires, rotates epoch, restarts the actor, and replays
   the original request; asserts `AckDuplicateNoOp`, unchanged control cursor
   and seven retained IDs, two retained records, and no re-recorded domain ID.
5. `TestEventJournalActor_EmptyBatchRetrySettlesAcrossRestart`: sends an empty
   batch, asserts `AckAccepted` with persisted control cursor 0 and no
   `SeenMsgIDs`, zero records, and `NextCursor=1`; restarts and resends the
   identical request, asserting the same terminal outcome and unchanged state.
6. `TestEventJournalActor_Adversarial`:
   - Blank/whitespace `MessageID` rejected with `ErrInvalidJournalConfig` and
     zero state mutation.
   - Distinct `MessageID`s with identical payloads are not collapsed.
   - VaultFence-protected events are silently filtered for an unauthorized
     subscriber while visible cursors `1,3,5` are preserved and `NextCursor=5`.
   - `MaxCapacity=2` ring eviction returns `GapCursorEvicted` (`NextCursor=2`)
     for cursor 1 and serves cursors 3–4 for cursor 2.

## Constraints & Gates

- Zero `sofa` coupling, zero CGo; no hand-edits to `*.gen.go` or generated TLA.
- `funlen <= 80`, `gocognit <= 30`, `errorlint`, zero deadcode.
- The frozen spec's single-case `RotateEpoch` switch carries a narrow
  `//nolint:gocritic` directive required by the specgen outcome-switch syntax;
  generated output is unchanged.
- Mandatory verification: `go run ./scripts/verify-tla.go` and
  `go run ./scripts/check-go-quality.go`.
