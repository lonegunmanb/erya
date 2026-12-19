# Plan — 016 Cognitive Events Diff & EventJournal Cursor State

## Production files
- Create `internal/domain/errors_journal.go`: `ErrInvalidJournalConfig` sentinel
  (kept isolated from `errors.go` for parallel-sibling merge safety with `s015`).
- Create `internal/domain/events.go`: `EventType`, `CognitiveEvent`,
  `DiffCognitiveEvents` and pure helpers.
- Create `internal/domain/journal.go`: `GapReason`, `JournalRecord`, `JournalState`
  with `Clone()`, `JournalPollReq`, `JournalPollResp`, `NewJournalState`,
  `AppendJournalBatch`, `PollJournal`, and normalization helpers.
- Create `internal/domain/journal_test.go` (`package domain_test`) with required
  tests and `TestJournal_Adversarial`.

## Constraints
- Value receivers only; no pointer-receiver methods on domain data structs.
- No package-level mutable vars/maps/regex; only sentinel `errors.New` literals.
- Pure imports only; no `sofa`, no CGo, no `time.Now`, no mutable globals.
- `funlen <= 80`, `gocognit <= 30`, `errorlint` (`%w` + `errors.Is`), zero deadcode.
- Do not modify `errors.go`, `catalog.go`, `space_state.go`; do not create
  `adjacency.go`/`graph_preview.go`.
