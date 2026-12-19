# Tasks — 016 Cognitive Events Diff & EventJournal Cursor State

- [x] Create spec, plan, tasks for Slice 016 with parallel sibling isolation notes.
- [x] Add `ErrInvalidJournalConfig` in isolated `errors_journal.go`.
- [x] Implement `events.go` event catalog and deterministic `DiffCognitiveEvents`.
- [x] Implement `journal.go` ring-buffer journal, idempotent append, gap fences,
      and VaultFence-filtered poll with cursor advancement.
- [x] Add red-first tests: pending vs committed vs retraction diff, idempotent
      outbox replay + ring eviction gap, VaultFence silent filtering, and
      `TestJournal_Adversarial` (epoch mismatch, future cursor, segment prefix
      boundary, clone isolation, zero-value normalization).
- [x] Run targeted `go test -race -count=1 ./internal/domain/...` and lint checks.
