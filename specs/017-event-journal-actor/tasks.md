# Tasks — 017 EventJournalActor("global")

- [x] Create `specs/017-event-journal-actor/{spec,plan,tasks}.md`.
- [x] Create `contracts/actors/journal/event_journal_spec.go` with bounds
      `MsgIDs`, `MaxSeen`, `MaxEpoch`, `MaxCursor`, RPCs `AppendBatch`,
      `RotateEpoch`, `PollEvents`, and invariants `EpochAlwaysPositive`,
      `SeenRequiresPositiveCursor`.
- [x] Create `internal/actor/journal/types.go` with
      `type JournalDomain = domain.JournalState`.
- [x] Update `scripts/verify-tla.go` to recursively discover `*_spec.go` under
      `contracts/actors` and `tools/specgen/testdata`.
- [x] Run `specgen` to generate `domain_iface.gen.go`,
      `event_journal_actor.gen.go`, `EventJournal.tla`, and `EventJournal.cfg`.
- [x] Implement hookspurity-pure `internal/actor/journal/domain/logic.go`
      (`Logic{MaxCapacity int}`) reusing Stage 2 journal functions, including
      empty-state capacity initialization after generated domain cloning.
- [x] Write red-first tests in `internal/actor/journal/domain/logic_test.go`:
      `TestGeneratedGoMatchesSpec`,
      `TestEventJournalActor_AppendIdempotentAndClassifyAckVerdict`,
      `TestEventJournalActor_RotateEpochTriggersGapAndDeactivateRecovery`, and
      `TestEventJournalActor_Adversarial` (blank MessageID, distinct MessageID
      identity, VaultFence silent filtering, ring eviction gap).
- [x] Run `go run ./scripts/verify-tla.go` and update incremental
      `verification/tla/generated/proofs.lock.json` (`EventJournal` verified,
      624 distinct states after the QC no-op outcome addition).
- [x] Run `go run ./scripts/check-go-quality.go` to completion with all gates
      passing (gofmt, vet, build, golangci-lint, hookspurity, deadcode, full
      tests, on-demand TLA proofs).
- [x] Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
- [x] QC-001 rework: make control `SeenMsgIDs` authoritative in the adapter so
      delayed outbox replay after domain dedupe expiry returns terminal
      `AppendDuplicate`/`AckDuplicateNoOp` without appending events.
- [x] QC-002 rework: add explicit `AppendNoOp` outcome to the actor spec and
      regenerate Go/TLA; empty batches acknowledge without advancing control
      cursor or recording `SeenMsgIDs`, and settle across retries/restart.
- [x] Add red-first QC regressions
      `TestEventJournalActor_LateReplayAfterDedupeExpiry` and
      `TestEventJournalActor_EmptyBatchRetrySettlesAcrossRestart`, plus
      blank-ID empty-batch rejection coverage.
- [x] Re-run specgen, incremental `verify-tla.go` (`EventJournal`
      `distinctStates=624`), targeted tests, and `check-go-quality.go`
      (`ALL GATES PASSED`).
