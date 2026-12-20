# Slice 023 — Space Governance, RW Write-Through, Two-Phase Hoist & Graph Preview API

## Summary

Expose the core Stage 4 business write/read/preview surface over REST:
space evidence mutations with L3 direct host routing for RW symlink write-through,
Wikipedia-style human review and bot-batch rollback, authorized read-only space queries,
two-phase monotonic hoist orchestration, and zero-side-channel `<5ms` entity graph preview.

## Functional Requirements

- **FR-023-01** Export `domain.BuildHoistAncestorMutation` reusing the existing hoist
  ancestor mutation construction, keeping `PlanAndApplyHoist` behavior unchanged.
- **FR-023-02** Extend `internal/server/facade.go` with typed `ActorClient` methods:
  `BeginCoordination`, `FinishCoordination`, `ApplySpaceMutation`, `ReviewPending`,
  `RollbackBotBatch`, `QuerySpace`, and `CollectAncestorOntologies` (root-to-parent
  ontology layers for every existing strict ancestor). `internal/server` depends only on
  `relay.ActorInvoker`.
- **FR-023-03** `POST /api/v1/spaces/mutations`:
  - Normal writes collect ancestor ontologies and catalog snapshot and route to
    `SpaceActor(req.SpacePath).ApplyMutation`.
  - With `via_symlink_link_id`, resolve via
    `domain.ResolveWriteThroughTarget`, preserving `ErrSymlinkReadOnly -> 403`,
    `ErrStaleSymlinkEpoch -> 409`, `ErrAgentModeReadOnly -> 403`, and route directly to
    host `SpaceActor(link.HostSpacePath)` with `ViaSymlink`/`NotifyViaSpace`/`NotifyLinkID`
    set (never re-enter `SpaceActor(B) -> SpaceActor(A)`).
  - Plain host writes whose path has an active host symlink pick the lexicographically
    first active link by LinkID and attach `NotifyViaSpace`/`NotifyLinkID` once.
  - Response `200` (`COMMITTED`) / `202` (`QUEUED_FOR_REVIEW`) with
    `space.ApplyMutationResp`; rejected mutations map `ErrorCode` to API errors.
- **FR-023-04** `POST /api/v1/spaces/pending/{pendingID}/review`: human-only governance
  (AGENT -> `403 GOVERNANCE_HUMAN_ONLY`), non-empty comment required (`400
  REVIEW_COMMENT_REQUIRED`), returns `200` + `space.ReviewPendingResp`.
- **FR-023-05** `POST /api/v1/spaces/rollback-bot`: human-only governance, returns `200` +
  `space.RollbackBotResp`, preserving human-approved revisions.
- **FR-023-06** `POST /api/v1/spaces/query`: enforce
  `domain.EffectivePermissions(cat, principal, spacePath).Has(PermRead)` before dispatch
  (`403 PERMISSION_DENIED`); validate query kind; execute
  `EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`; return `200` +
  `space.QuerySpaceResp`.
- **FR-023-07** `POST /api/v1/spaces/hoist`: normalize paths; same-path or downward hoist
  -> `403 DEMOTION_FORBIDDEN`; parallel non-ancestor -> `400 INVALID_INPUT`.
  `BeginCoordination(op_id)`; `Started == false` -> `409 COORDINATION_BUSY`; defer
  `FinishCoordination(Abort: true)` unless committed path completes. Validate via
  `domain.PlanAndApplyHoist`, build ancestor mutation via
  `domain.BuildHoistAncestorMutation`, commit to ancestor; `202` if queued for review,
  otherwise `FinishCoordination(Abort: false, OldHostPath, NewHostPath, OldEntityID,
  NewAnchorID)` and return `200`.
- **FR-023-08** `POST /api/v1/entities/preview`: read `Catalog.EntityFootprints[entity_id]`,
  filter to spaces where caller has `PermRead`; when no readable space contains the entity
  return `404 {"code":"ENTITY_NOT_FOUND"}` with zero `restricted_refs` leakage; load
  `RAW_STATE` only for readable spaces and return `200` + `domain.PreviewEntityGraph`
  (`restricted_refs` counts visible restricted refs).
- **FR-023-09** Register all six routes inside the authenticated `/api/v1` chi group.

## Non-Functional & Safety Requirements

- Stage 4 iron rules: zero CGo/pinned pure-Go deps, unified `relay.ActorInvoker` only,
  direct host routing for RW symlinks, zero-leak anti-probe preview, strict scope (no
  `cmd/erya`, MCP, or `web/`), `funlen <= 80`, `gocognit <= 30`, `errorlint`, zero
  unreachable functions (`deadcode -test`).
- Frozen file list: `internal/domain/hoist.go`, `internal/server/facade.go`,
  `internal/server/handlers_space.go`, `internal/server/handlers_graph.go`,
  `internal/server/server.go`, `internal/server/space_api_test.go`, plus required
  `specs/023-.../{spec,plan,tasks}.md`.

## Acceptance

- `TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP`: full HTTP workflow with
  ontology/rule registration, review-required agent queue (`202`), empty-comment rejection,
  human approval (`200`), `EVAL_SNAPSHOT` four-person `took_part`, hearsay 3:1 folding
  `CONTESTED`, witness retraction -> `REFUTED` with independent grounding preserved, then
  autopilot bot batch write and human `rollback-bot` preserving the approved revision.
- `TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage`: RW write-through to
  `/china/pudong` routed via direct host and projected to `/overseas/sg` after outbox drain;
  `RO` write-through `403 SYMLINK_READ_ONLY`; stale epoch `409 STALE_EPOCH`; preview of
  vault-fenced-only entity `404 ENTITY_NOT_FOUND` with zero `restricted_refs`; cross-space
  entity `200` with `restricted_refs == 1` and no `/internal/hr` leak.
- `TestSpaceAPI_HoistUpwardAndSymlinkRedirect`: two-phase upward hoist commits sanitized
  ancestor mutation, blocks private claim/excerpt leakage, redirects symlink host, and
  leaves child untouched.
- `TestSpaceAPI_Adversarial`: no-read query `403`, hoist demotion/same-path `403`,
  non-ancestor `400`, empty review comment `400`, non-human review/rollback `403`, invalid
  query kind and missing required fields `400`, blank entity preview zero-leak `404`.
- Full gate: `go run ./scripts/check-go-quality.go`.
