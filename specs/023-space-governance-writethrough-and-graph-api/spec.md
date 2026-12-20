# Spec — Slice 023: Space Governance Write-Through & Graph API

## Goal

Expose the core Stage 4 L3 REST read/write surface on top of the existing
`relay.ActorInvoker` facade:

1. `POST /api/v1/spaces/mutations` — space evidence mutations, including L3
   direct host routing for `RW` symlink write-through.
2. `POST /api/v1/spaces/pending/{pendingID}/review` — human-reviewed pending
   revisions with required annotation comments.
3. `POST /api/v1/spaces/rollback-bot` — human-only batch rollback of a faulty
   Agent batch while preserving human-approved revisions by default.
4. `POST /api/v1/spaces/query` — read-permission-gated read-only inference
   (`EVAL_SNAPSHOT`, `REVISION_DIFF`, `REPLAY_RULE`, `RAW_STATE`).
5. `POST /api/v1/spaces/hoist` — L3-coordinated upward hoist with two-phase
   catalog coordination and symlink redirection.
6. `POST /api/v1/entities/preview` — zero-side-channel entity graph preview
   with an unconditional `404` (JSON code `ENTITY_NOT_FOUND`, per blueprint
   §3.1 item 6) when no containing space is readable.

## Frozen Requirements

- Zero CGo; only `relay.ActorInvoker` in `internal/server`.
- `via_symlink_link_id` writes validate via
  `domain.ResolveWriteThroughTarget(snap.Catalog, spacePath, linkID, epoch, principal)`
  and route directly to `SpaceActor(link.HostSpacePath)` with
  `ViaSymlink`/`NotifyViaSpace`/`NotifyLinkID`; never re-enter the via actor.
- Plain host writes notify the lexicographically first active symlink mounted on
  the host via a single `ApplySpaceMutation`.
- `POST /api/v1/spaces/query` requires `PermRead` checked against the catalog
  before touching `SpaceActor.QuerySpace`.
- Hoist is strictly upward (`IsStrictAncestor(ancestor, child)`); same-space or
  downward attempts return `403 DEMOTION_FORBIDDEN`; unrelated paths return
  `400 INVALID_INPUT`. Coordination always releases on failure/abort.
- Preview returns `404 {"code":"ENTITY_NOT_FOUND"}` with no restricted
  references when the caller cannot read any containing space.

## Wire Contracts

Request/response JSON shapes follow `docs/stage4/023-space-governance-writethrough-and-graph-api.md`
§3.1 and existing actor response structs.
