# Slice 023 — Space Governance, RW Write-Through & Graph Preview API

## Summary

Expose the L1 space governance, RW symlink write-through, two-phase hoist, and
`<5ms` entity graph preview operations over the REST facade in `internal/server`
using only `relay.ActorInvoker`. All routes wire alongside the Slice 024 event
routes and must preserve direct host routing for RW symlinks, zero-leak
anti-probe security on graph preview, and two-phase hoist consistency.

## Functional Requirements

- **FR-023-01** `POST /api/v1/spaces/mutations` accepts
  `{space_path, via_symlink_link_id?, expected_symlink_epoch?, summary, mutation}`.
  With `via_symlink_link_id`, resolve through `domain.ResolveWriteThroughTarget`
  against the catalog snapshot and route directly to `SpaceActor(hostSpacePath)`
  with `ViaSymlink`/`NotifyViaSpace`/`NotifyLinkID` (never re-enter the via
  actor). Without it, route to `SpaceActor(normalized space_path)` and attach the
  first lexicographic active host link notification when present. HTTP 200 for
  committed (including `COMMITTED_WITH_PROJ`), 202 for `COMMITTED_QUEUED`.
- **FR-023-02** `POST /api/v1/spaces/pending/{pendingID}/review` accepts
  `{space_path, approve, comment}`; human-only governance (403 for agents),
  non-empty comment required, routes to `SpaceActor(space_path).ReviewPending`.
- **FR-023-03** `POST /api/v1/spaces/rollback-bot` accepts
  `{space_path, req}`; human-only (403 for agents), routes to
  `SpaceActor(space_path).RollbackBotBatch`.
- **FR-023-04** `POST /api/v1/spaces/query` accepts
  `{space_path, kind, case_id?, eval_opts?, from_rev_id?, to_rev_id?,
  candidate_rule?, mask_after_seq?}`; requires `PermRead` on the target space
  via catalog snapshot (403 otherwise), routes `QuerySpace`.
- **FR-023-05** `POST /api/v1/spaces/hoist` accepts
  `{child_space_path, ancestor_space_path, op_id, hoist}`; enforces strict
  ancestor relationship, coordinates via catalog `BeginCoordination` /
  `FinishCoordination`, builds ancestor mutation through
  `domain.BuildHoistAncestorMutation`, applies it to the ancestor actor, and
  never aborts coordination after the ancestor mutation committed (two-phase
  consistency).
- **FR-023-06** `POST /api/v1/entities/preview` accepts
  `domain.GraphPreviewReq`, queries RAW_STATE only for spaces where the caller
  holds `PermRead`, returns `404 NOT_FOUND` with zero `restricted_refs` when no
  containing space is readable, and otherwise calls
  `domain.PreviewEntityGraph` with a `<5ms` budget posture.
- **FR-023-07** Approved RW write-through projection: resolution and projection
  staging require an active human-approved RW symlink; unlink epoch fencing
  prevents a stale or same-epoch host projection from resurrecting an unlinked
  link.
