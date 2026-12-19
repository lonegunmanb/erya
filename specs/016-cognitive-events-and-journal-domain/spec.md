# Feature 016 — Cognitive Events Diff & EventJournal Cursor State

## Summary
Stage 2 Slice 016 freezes the unified cognitive/governance event catalog (`events.go`)
and the pure deterministic `EventJournalActor` domain state (`journal.go`) in
`internal/domain`, feeding future CLI `erya events watch`, REST/WS `/api/v1/events`,
`SearchProjection`, and MCP SEP-3415 event delivery.

## Requirements
- Event catalog: `EventType` constants for belief changes, inquiry supersede/reopen,
  receipt flagging, revision commit, pending queue/review, bot batch rollback, entity
  hoist, symlink change, and space config change; `CognitiveEvent` payload with JSON tags.
- Pure `DiffCognitiveEvents`:
  - `OutcomeQueuedForReview` yields exactly one `EventPendingQueued`, never a belief event.
  - `OutcomeRejected` yields exactly one `EventPendingReviewed`, never a belief event.
  - Committed revision with `ApprovedBy != nil` yields `EventPendingReviewed` first,
    then `EventRevisionCommitted`, then deterministic lexicographic `EventBeliefChanged`
    for facts whose `Status` changed, then sorted superseded inquiries, reopened
    inquiries, and flagged receipts.
- `JournalState` with value-receiver `Clone()`, zero-value normalization
  (`JournalEpoch=1`, `MaxCapacity=DefaultJournalMaxCapacity`, `NextCursor=1`,
  `OldestCursor=1`, non-nil `SeenMessageFirst`).
- `NewJournalState` rejects zero epoch or non-positive capacity with
  `ErrInvalidJournalConfig`.
- `AppendJournalBatch` validates non-blank idempotency key, no-ops on empty events,
  returns `(j, firstCursor, true, nil)` on duplicate `IdempotencyKey`, allocates
  strictly monotonic cursors from 1, enforces ring capacity eviction updating
  `OldestCursor`, and prunes ancient `SeenMessageFirst` keys.
- `PollJournal` validates subscriber via `AllowedSearchScope`, fences
  `EPOCH_MISMATCH`, `CURSOR_IN_FUTURE`, `CURSOR_EVICTED`, filters records by
  `MatchSearchScope` (silent VaultFence/unauthorized trimming), strict path-segment
  `SpacePrefix`, and optional `EventTypes` whitelist while advancing `NextCursor`
  across filtered records.
