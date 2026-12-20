# Plan — Slice 023 Space Governance, RW Write-Through & Graph Preview API

## 1. Spec-First Contract

- Inputs: `docs/stage4/README.md`, `docs/stage4/023-space-governance-writethrough-and-graph-api.md`,
  `docs/architecture-contract.md` §2.2/§2.3/§3.2/§3.3, Stage 4 iron rules.
- Frozen file list (6 code changes + planning exception):
  - Modify `internal/domain/hoist.go` (export `BuildHoistAncestorMutation` via shared helper).
  - Modify `internal/server/facade.go` (typed actor client methods for space governance).
  - Create `internal/server/handlers_space.go` (5 space handlers).
  - Create `internal/server/handlers_graph.go` (zero-leak entity preview handler).
  - Modify `internal/server/server.go` (register 6 routes).
  - Create `internal/server/space_api_test.go` (`package server_test`).
  - Planning-document exception: `specs/023-.../{spec.md,plan.md,tasks.md}`.

## 2. Design

### 2.1 Domain Hoist Helper (`internal/domain/hoist.go`)

- Extract shared `prepareHoistMutation` used by both `PlanAndApplyHoist` and exported
  `BuildHoistAncestorMutation(cat, child, ancestor, principal, req)` so L3 can commit the
  ancestor sanitized mutation without duplicating filtering/validation logic.

### 2.2 Facade (`internal/server/facade.go`)

- `ActorClient` gains catalog coordination (`BeginCoordination`, `FinishCoordination`) and
  space actor methods (`ApplySpaceMutation`, `ReviewPending`, `RollbackBotBatch`,
  `QuerySpace`) dispatching through `relay.ActorInvoker` to `SpaceCatalogActor/global` and
  `SpaceActor/<normalizedSpacePath>`.
- `CollectAncestorOntologies` walks the strict ancestor chain excluding the leaf, skips
  absent catalog spaces, and appends each existing strict ancestor's RAW_STATE ontology
  layer in root-to-parent order.

### 2.3 Space Handlers (`internal/server/handlers_space.go`)

- `handleApplyMutation`: validate/normalize body, fetch catalog snapshot, build request via
  `buildMutationRequest` (RW symlink precheck + direct host routing / active host link
  notification), collect ancestors, attach catalog, dispatch, map rejected codes, and
  return `200`/`202`.
- `handleReviewPending` / `handleRollbackBot`: human-governance gate, comment/body
  validation, snapshot + ancestors, actor dispatch, error-code mapping.
- `handleQuerySpace`: validate query kind, pre-check read permission via
  `domain.EffectivePermissions(...).Has(PermRead)` -> `403 PERMISSION_DENIED`, then
  dispatch with ancestor ontologies and map query failures.
- `handleHoist`: path relationship checks (`DEMOTION_FORBIDDEN`/`INVALID_INPUT`),
  `BeginCoordination`, deferred abort finish, `executeHoist` (`PlanAndApplyHoist` +
  `BuildHoistAncestorMutation` + ancestor commit + `FinishCoordination` redirect), and
  `202`/`200` response mapping.

### 2.4 Graph Preview Handler (`internal/server/handlers_graph.go`)

- `handlePreviewEntityGraph`: decode required `entity_id`, fetch catalog snapshot, filter
  `EntityFootprints[entity_id]` by caller read permission; zero readable spaces ->
  `404 ENTITY_NOT_FOUND` (no `restricted_refs`). Load RAW_STATE only for readable spaces,
  call `domain.PreviewEntityGraph`, and write `200`.

### 2.5 Router (`internal/server/server.go`)

- Register `POST /api/v1/spaces/mutations`, `POST /api/v1/spaces/pending/{pendingID}/review`,
  `POST /api/v1/spaces/rollback-bot`, `POST /api/v1/spaces/query`,
  `POST /api/v1/spaces/hoist`, and `POST /api/v1/entities/preview` inside the existing
  authenticated `/api/v1` group.

## 3. Tests & Adversarial Matrix (`space_api_test.go`, `package server_test`)

- `TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP`: real `httptest` + `MemCluster`
  end-to-end HTTP flow covering four-numbers derivation/roots, hearsay 3:1 `CONTESTED`,
  witness retraction `REFUTED` with independent grounding preserved, review queue/approval,
  and bot-batch rollback preserving approved revisions.
- `TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage`: direct RW host
  write-through + projection delivery after outbox drain, RO `403`, stale epoch `409`,
  preview zero-leak `404` for vault-fenced-only entity, and `200` with
  `restricted_refs == 1` for cross-space entity.
- `TestSpaceAPI_HoistUpwardAndSymlinkRedirect`: upward hoist writes sanitized ancestor
  claim/summary, blocks private claim/excerpt leakage, derives ancestor rule fact, leaves
  child intact, and redirects host symlink.
- `TestSpaceAPI_Adversarial`: no-read query `403`, demotion/same-path hoist `403`,
  non-ancestor hoist `400`, empty review comment `400`, AGENT governance `403`, invalid
  query kind/missing fields `400`, blank entity preview zero-leak `404`.

## 4. Verification Gates

1. `go test -race -count=1 ./internal/server/... ./internal/domain/...`
2. `go run ./scripts/check-go-quality.go`
