# Implementation Plan: Slice 013 Wikipedia Governance, Revisions and Bot Rollback

**Feature**: `013-wikipedia-governance-revisions-and-bot-rollback`

## Architecture

- Pure deterministic functions in package `domain` with value receivers only, no package-level mutable
  vars/regexes, no forbidden imports, and no wall-clock/random calls.
- `errors.go`: five new domain sentinels for mode denial, empty mutation, empty review comment, missing
  pending revision and missing revision.
- `revision.go`: frozen `WriteMutation`, `PendingRevision`, `Revision`, `FactStatusDiff`, `RevisionDiff`
  types and deep-clone helpers.
- `space_state.go`: frozen `SpaceState` aggregate, deterministic constructor, deep `Clone` with nil-safe
  maps/slices, and `EffectiveBaselineFacts` (inherited facts overridden by sorted symlink projections).
- `governance.go`: `ApplySpaceMutation` (dual-gate permissions/mode checks, shadow commit validation,
  human/autopilot direct commit or `PendingRevision` enqueue), `ReviewPendingRevision` (human-only
  approve/reject with audit annotations), `DiffSpaceRevisions` (revision resolution and deterministic fact
  diff), `RollbackAgentBatch` (selector validation, human-approved protection, tombstone creation,
  evaluation/reconciliation and audit revision), plus shared evaluation and commit helpers kept within
  `funlen <= 80` and `gocognit <= 30`.
- `governance_test.go` (`domain_test`): three behavior tests, end-to-end mode/rollback flows and a
  consolidated 5-axis adversarial matrix.

## Risk Controls

- Shadow validation always clones the input state before mutating ontology or ledger; failures never
  enqueue pending revisions or advance `NextSeq`/`NextPendingID`/`NextRevID`.
- All map writes initialize nil maps; clones preserve `nil` vs empty slice semantics and deep-copy pointers.
- Each committed `Revision` snapshots the effective ontology at its commit; revision diffs evaluate each
  historical side at `AsOfSeq = CommittedAtSeq` against that revision's ontology snapshot, and the empty
  baseline uses `NewSpaceLedger()` instead of `AsOfSeq: 0` on the live ledger.
- Newly appended evidence records always receive the atomic commit sequence, overriding any caller-supplied
  payload `Seq` so historical queries and diffs cannot be corrupted by future or stale values.
- `tools/hookspurity/analyzer_test.go` keeps overlay regression coverage strictly on non-CGo fixtures to
  preserve the zero-CGo boundary.
- Rollback skips any revision with an effective existing tombstone and records deterministic tombstone IDs
  and sorted output lists.
