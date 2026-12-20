# Feature Specification: Wikipedia-Style Governance, Three-Gear AgentMode, PendingRevision Queue, Revision Diff and Bot Batch Rollback

**Feature**: `013-wikipedia-governance-revisions-and-bot-rollback`
**Stage**: Stage 2 — L1 Pure Deterministic Epistemic, Space Tree & Wikipedia Governance Kernel
**Dependencies**: `010-dynamic-ontology-and-principle-cards`, `011-immutable-evidence-ledger-and-mentions`, `012-mangle-provenance-evaluator-and-blast-radius`

## Overview

Slice 013 adds the Wikipedia-style collaborative governance layer over the deterministic epistemic kernel:
a per-space `SpaceState` aggregate, three-gear `AgentMode` write gating (`READ_ONLY`, `REVIEW_REQUIRED`,
`AUTOPILOT`) with the cross-directory two-gate rule, a human-only `PendingRevision` review queue with
annotation audit, immutable `Revision` history, revision-to-revision `RevisionDiff`, and one-click
`RollbackAgentBatch` that reversibly withdraws faulty agent batches while protecting human-approved edits.

## User Scenarios

1. **Three-gear modes and human annotation** — an agent mutation in `AUTOPILOT` commits an immutable bot
   revision (`IsBot: true`, `BatchID`); in `REVIEW_REQUIRED` it is shadow-validated and queued as
   `PENDING` without consuming state; humans commit directly regardless of mode; only a human with
   `PermWrite`/`PermGovern` can approve or reject a queued revision with a non-empty annotation.
2. **Cross-directory two-gate rule** — a mutation targeting a space via `RO`/`RW` symlink checks the entry
   directory gate (`viaSymlink`) and the host space gate (`state.SpacePath`), denying `READ_ONLY` at either
   gate and requiring `PermWrite` on both.
3. **Revision diff and bot batch rollback** — `DiffSpaceRevisions` reports before/after status and root-set
   deltas for facts; `RollbackAgentBatch` tombstones observations, claims and links from matching bot
   revisions, skips human-approved revisions unless `IncludeHumanApproved` is set, reruns evaluation and
   reconciliation, and appends a non-bot rollback audit revision.

## Functional Requirements

- **FR-1 (sentinels)**: Add `ErrAgentModeReadOnly`, `ErrEmptyMutation`, `ErrReviewCommentEmpty`,
  `ErrPendingNotFound` and `ErrRevisionNotFound` to `internal/domain/errors.go`.
- **FR-2 (revision types)**: `internal/domain/revision.go` freezes `WriteMutation` (value-receiver `IsEmpty`),
  `PendingStatus` constants, `ReviewAnnotation`, `PendingRevision`, `Revision` (including an optional
  `EffectiveOntology` snapshot captured at commit), `FactStatusDiff` and `RevisionDiff` with deep-clone
  helpers.
- **FR-3 (space state)**: `internal/domain/space_state.go` freezes `SpaceState`, `NewSpaceState` (normalized
  path, non-nil maps, 1-indexed `NextSeq`/`NextRevID`/`NextPendingID`), value-receiver `Clone`, and
  `EffectiveBaselineFacts` (inherited baseline then sorted symlink projections).
- **FR-4 (apply & review)**: `ApplySpaceMutation` validates empty mutation, dual-gate permissions and modes,
  shadow-validates ontology/rules/evidence before enqueueing, commits atomically for humans/`AUTOPILOT`,
  stamps every newly appended evidence record with the server-assigned commit sequence regardless of any
  caller payload `Seq`, and queues `PendingRevision` for `REVIEW_REQUIRED`; `ReviewPendingRevision` is
  human-only, requires a non-empty annotation, and supports approve/reject with audit annotations.
- **FR-5 (diff & rollback)**: `DiffSpaceRevisions` resolves revision IDs (0 = empty baseline), evaluates
  each historical side against the ontology snapshot effective at that revision, and returns sorted fact
  status/root deltas; `RollbackAgentBatch` validates human authority and agent identity, selects
  matching bot revisions by `BatchID` and/or `From`/`To` revision range, skips human-approved revisions unless
  requested, appends deterministic tombstones for newly withdrawn items, records an audit revision when
  tombstones are created, and returns flagged receipts and reopened inquiries.

## Success Criteria

- `TestGovernance_ThreeGearAgentModesAndHumanAnnotation`,
  `TestGovernance_CrossDirectoryTwoGateRule`, `TestGovernance_RevisionDiffAndBotBatchRollback` and
  `TestGovernance_Adversarial` pass with `-race -count=1`.
- `internal/domain` remains pure (HP001–HP005), formatted, `go vet`/`golangci-lint` clean, zero deadcode.
