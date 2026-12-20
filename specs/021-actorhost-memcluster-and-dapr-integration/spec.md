# Slice 021 — ActorHost: MemCluster & Dapr Integration

## Summary

Deliver the unified `internal/actorhost` package that wires the three Stage 3 Actors
(`SpaceCatalogActor`, `SpaceActor`, `EventJournalActor`) into:

1. Deterministic outbox payload transformers (`CatalogOutboxTransformer`, `SpaceOutboxTransformer`).
2. A Tier 1 in-memory `MemCluster` running all three Actors over real `actorrt.MemHarness`,
   real `relay.InMemoryBus`, and `relay.NewTurnLockedInvoker`.
3. A Tier 2 `DaprActorHost` running the Actors as real Dapr Actors over `daprhost.Manager`
   with SQLite persistence, token-authenticated HTTP actor callbacks, a Dapr actor invoker,
   and a Dapr reminder scheduler.

## Functional Requirements

- **FR-021-01** `Session` / `MemCluster` frozen constructor:
  `NewMemCluster(bootstrapAdminUserID string) (*MemCluster, error)` with accessors
  `Catalog() *catalog.SpaceCatalogActor`, `Space(spacePath string) *space.SpaceActor`,
  `Journal() *journal.EventJournalActor`, `WaitOutboxDrained(timeout time.Duration) error`,
  and `Close() error`.
- **FR-021-02** `CatalogOutboxTransformer(ctrl catalog.CatalogCtrl, dom catalog.CatalogDomain,
  env protocol.OutboxEnvelope) protocol.OutboxEnvelope`:
  - `AppendBatch` marshals a single-event `journal.AppendBatchReq{MessageID: env.MessageID,
    Events: []domain.CognitiveEvent{*dom.LastEvent}}` when `dom.LastEvent != nil`.
  - `ReceiveProjection` (unlink broadcast) marshals
    `space.ReceiveProjReq{SpacePath: env.TargetActorID, Unlinked: true, LinkID: ...,
    Epoch: ...}` when `dom.LastUnlinked != nil`.
- **FR-021-03** `SpaceOutboxTransformer(ctrl space.SpaceCtrl, dom space.SpaceDomain,
  env protocol.OutboxEnvelope) protocol.OutboxEnvelope`:
  - `AppendBatch`: marshals `journal.AppendBatchReq{MessageID: env.MessageID, Events: dom.LastEvents}`.
  - `SyncFootprint`: marshals `catalog.SyncFootprintReq{SpacePath: dom.State.SpacePath,
    SpaceState: dom.State.Clone()}`.
  - `ReceiveProjection`: reads `dom.PendingProjections[env.TargetActorID][linkID]`
    (deterministically selecting when multiple links exist, never
    `domain.EffectiveBaselineFacts`), and marshals
    `space.ReceiveProjReq{SpacePath: env.TargetActorID, LinkID: ..., Epoch: ctrl.RevisionEpoch,
    Facts: ...}` using post-save `ctrl.RevisionEpoch`.
- **FR-021-04** `HostOptions` + `StartDaprActorHost(ctx, opts) (*DaprActorHost, error)`
  with defaults (`AppID "erya-actorhost"`, `Store daprhost.StoreSQLite`,
  `BootstrapAdminUserID "user:admin"`), fail-closed on empty `StateDir`.
  `Manager() *daprhost.Manager`, `Invoker() relay.ActorInvoker`, `Stop(ctx) error`.
- **FR-021-05** Dapr HTTP actor host: real `daprhost.Manager`, callback listener on
  `127.0.0.1:0`, constant-time `dapr-api-token` verification against `mgr.AppAPIToken()`,
  three actor type factories registered on the Dapr HTTP service with transformer configs.
- **FR-021-06** Dapr adapters: `relay.ActorInvoker` over the Dapr client actor invoke API and
  reminder scheduler over Dapr actor reminder APIs.
- **FR-021-07** Deterministic completion: `WaitOutboxDrained` polls persisted actor
  envelopes/projection queues until empty strictly within timeout (no blind sleeps) and
  exposes zero reentrant turn-lock deadlocks.

## Non-Functional & Safety Requirements

- Zero `sofa` imports and zero CGo; no edits to sibling Slice 020 paths
  (`tools/specgen/`, `contracts/actors/erya_cluster_compose.go`, `scripts/verify-tla.go`,
  `verification/tla/generated/`).
- Errors wrapped with `%w`; `golangci-lint` (`funlen <= 80`, `gocognit <= 30`, `errorlint`),
  `deadcode`, `hookspurity`, and `go run ./scripts/check-go-quality.go` pass.
- No hand edits to `*.gen.go` or TLA outputs.

## Acceptance

- Tier 1: `go test -race -count=1 ./internal/actorhost/...` including
  `TestMemCluster_EndToEndCognitivePipelineAndSymlinkProjection` and
  `TestActorHost_Adversarial`.
- Tier 2: `go test -tags integration -count=1 -v ./internal/actorhost/...` including
  `TestDaprActorHost_SQLitePersistenceAcrossRestart`.
- Full gate: `go run ./scripts/check-go-quality.go`.
