# Plan — Slice 021 ActorHost: MemCluster & Dapr Integration

## 1. Spec-First Contract

- Inputs: `docs/stage3/021-actorhost-memcluster-and-dapr-integration.md`,
  `docs/stage3/README.md`, Stage 3 iron rules.
- Exclusively new code under `internal/actorhost/`:
  `transformers.go`, `mem_cluster.go`, `dapr_host.go`, `dapr_adapters.go`,
  `cluster_test.go`, `dapr_integration_test.go`.
- Sibling isolation: do not modify `tools/specgen/`,
  `contracts/actors/erya_cluster_compose.go`, `scripts/verify-tla.go`, or
  `verification/tla/generated/`.

## 2. Design

### 2.1 Transformers (`transformers.go`)

- Pure functions converting persisted actor domain outbox intents into concrete JSON target
  request payloads inside `env.Payload` (idempotent on repeated save/flush).
- `CatalogOutboxTransformer`: handles `AppendBatch` and unlink `ReceiveProjection`.
- `SpaceOutboxTransformer`: handles `AppendBatch`, `SyncFootprint`, and projection
  `ReceiveProjection`; resolves `PendingProjections[target][linkID]` deterministically
  (explicit payload `link_id` when present, otherwise sorted link IDs) and uses
  `ctrl.RevisionEpoch` as epoch fence.

### 2.2 Tier 1 `MemCluster` (`mem_cluster.go`)

- Real `actorrt.MemHarness` for catalog (`"global"`), journal (`"global"`), and per-space
  actors; `relay.NewInMemoryBus` with wake waits disabled for determinism;
  `relay.NewTurnLockedInvoker` wrapping an actor router that dispatches JSON RPCs to actors.
- Active actor wrapper returns concrete actors from harnesses so callers use generated APIs.
- `WaitOutboxDrained` checks all active actors' persisted `actorrt.KeyActorEnvelope` outboxes
  and space projection queues (`SpaceCtrl.ProjectionQueue`) plus in-flight relay work until
  drained, polling on a short deterministic ticker bounded by timeout.

### 2.3 Tier 2 `DaprActorHost` (`dapr_host.go`, `dapr_adapters.go`)

- `StartDaprActorHost`: validate `StateDir`; bind loopback listener `127.0.0.1:0`; create
  `daprhost.Manager` with `AppPort`; wrap `chi.Mux` callback server with constant-time
  `dapr-api-token` auth; register three Dapr actor factories configured with transformers,
  Dapr invoker, and Dapr reminder scheduler; serve HTTP before `mgr.Start(ctx)`.
- `Invoker()` adapts Dapr SDK actor invoke; `Actors`/reminders adapt Dapr SDK reminder APIs.
- `Stop(ctx)`: graceful HTTP shutdown + manager stop, idempotent.
- Cold restart with same `StateDir` reuses SQLite state.

## 3. Tests & Adversarial Matrix

- `cluster_test.go` (`package actorhost_test`):
  - `TestMemCluster_EndToEndCognitivePipelineAndSymlinkProjection`: bootstrap catalog ->
    create spaces/symlink -> apply UTF-8 mutation (《四个号码出现之前》) -> drain outbox ->
    verify journal record/poll, catalog footprint sync, projected fact in `/overseas/sg`
    under RW symlink, and `QuerySpace` snapshot conclusion.
  - `TestActorHost_Adversarial`: consolidated table covering 5 axes: scope/permission
    isolation and link mode, fail-closed empty StateDir/nil fields, out-of-order/retraction
    and stale epoch, UTF-8/encoding/bounds, blast-radius sibling isolation + idempotent
    duplicate `AppendBatch` + zero turn-lock deadlocks.
- `dapr_integration_test.go` (`//go:build integration`):
  - `TestDaprActorHost_SQLitePersistenceAcrossRestart`: start real host, create space,
    append journal event through `Invoker`, stop, restart on same StateDir, verify catalog
    and journal state survived.

## 4. Verification Gates

1. `go test -race -count=1 ./internal/actorhost/...`
2. `go test -tags integration -count=1 -v ./internal/actorhost/...` (if Dapr binaries exist)
3. `go run ./tools/specgen/cmd/specgen` not needed (no spec changes), but full
   `go run ./scripts/check-go-quality.go` must pass.
