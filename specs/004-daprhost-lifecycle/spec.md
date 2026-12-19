# Feature Specification: Slice 004 — `internal/daprhost` Local SQLite / PostgreSQL `scheduler + daprd` Lifecycle Host

**Feature Branch**: `004-daprhost-lifecycle` | **Created**: 2026-12-19 | **Status**: Implemented

**Input**: `docs/stage1/004-daprhost-lifecycle.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Deterministic Loopback Component & Config Rendering (`components.go`) (Priority: P1)
As an `erya` host author, `NewManager` must render deterministic Dapr manifests under `<StateDir>/components/` plus `<StateDir>/config.yaml` for zero-external-container SQLite defaults (`state.sqlite` + `pubsub.in-memory` + `nameresolution.sqlite` with `cleanupInterval: "0s"`) and PostgreSQL v2 (`state.postgresql`, `version: v2`), failing closed on invalid options (empty `AppID`/`StateDir`, unknown backend, PostgreSQL without DSN).
**Independent Test**: Tier 1 `TestRenderComponents_SQLiteAndCleanupIntervalZero` and `TestRenderComponents_PostgreSQLV2`, plus `TestDaprHost_Adversarial` manifest permission/relative path subtests.
**Acceptance Scenarios**:
1. Default/SQLite: `config.yaml` contains `component: "sqlite"`, `cleanupInterval: "0s"`, and `spec.features` enabling `ActorStateTTL`; `statestore.yaml` contains `type: state.sqlite`, `version: v1`, `actorStateStore` value `"true"`, `busyTimeout` value `"5s"`, connection string `<slashStateDir>/erya-state.db`.
2. PostgreSQL with DSN: `statestore.yaml` contains `type: state.postgresql`, `version: v2`, DSN, `actorStateStore` `"true"`; empty DSN fails closed.
3. `pubsub.yaml` contains `name: eryapubsub`, `type: pubsub.in-memory`, `version: v1`; paths use `filepath.ToSlash`.
4. Manifests are created atomically with mode `0600` (pre-existing `0644` files are hardened); relative `StateDir`/binary overrides resolve against the caller working directory.

### User Story 2 - Client Actor State Manager Bridge (`state_adapter.go`) (Priority: P1)
`NewActorStateManager(c daprclient.Client, actorType, actorID string) actor.StateManagerContext` implements all 8 `actor.StateManagerContext` methods (`Add`, `Get`, `Set`, `SetWithTTL`, `Remove`, `Contains`, `Save`, `Flush`) so `actorrt.SaveAtomic` can stage/save/flush actor state directly.
**Independent Test**: Tier 1 `TestActorStateManager_StagedSaveAndFlush` with stub `daprclient.Client`.
**Acceptance Scenarios**:
1. Staged `Set` visible to `Contains`/`Get` before `Save`; `Save` calls `SaveStateTransactionally` with deterministic sorted `upsert`/`delete` operations and clears staged entries only after a successful save (repeated `Save` is a no-op, no replay).
2. Failed `SaveStateTransactionally` returns error and retains staged entries until retry or `Flush(ctx)` clears them.
3. A staged `Remove` is authoritative for `Add` of the same key (converted to an upsert without consulting remote state).
4. All 8 methods covered; empty keys, negative TTL, duplicate `Add`, nil client, empty actor identifiers fail closed.

### User Story 3 - Loopback `scheduler + daprd` Process Manager (`manager.go`) (Priority: P1)
`Manager` resolves binaries, reserves free `127.0.0.1` ports, generates 32-byte hex `APP_API_TOKEN`/`DAPR_API_TOKEN` when absent, starts `scheduler` then `daprd` with exact Dapr v1.19 args, waits for health probes and authenticated gRPC client readiness, monitors `Watch()`, and cleanly stops releasing SQLite/etcd locks.
**Independent Test**: Tier 1 `TestDaprHost_Adversarial` and `TestDaprHost_RelativePathsResolved`; Tier 2 `//go:build integration` `TestDaprHostIntegration_SQLiteStartAuthStateAndCleanStop`, `TestDaprHostIntegration_ActorStateTransactionsAndTTL`, `TestDaprHostIntegration_AppPortDelayedConfigReadiness`, `TestDaprHostIntegration_RelativeStatePaths`.
**Acceptance Scenarios**:
1. Auto tokens are 64 lowercase hex chars and distinct; provided tokens preserved.
2. Pre-start `Stop(ctx)` is idempotent nil; duplicate `Start` rejected.
3. Started manager exposes loopback ports/addresses/tokens/components dir/watch channel; `Stop` terminates `daprd` then `scheduler`, closes client, resets state, releases locks.
4. For `AppPort > 0`, `Start` waits for authenticated `/v1.0/metadata` actor runtime readiness (`runtimeStatus == RUNNING` and `hostReady == true`) so it does not return before the app `/dapr/config` callback and actor placement registration complete.
5. Real `scheduler + daprd` integration verifies TTL transactions expire after their TTL while non-TTL keys persist, and relative state paths work from a nested caller directory.

### Edge Cases
- Missing explicit binary override fails in `Start`; discovery order: explicit → executable dir → `~/.dapr/bin` → `exec.LookPath` (Windows `.exe`); relative overrides and `StateDir` resolve against the caller working directory.
- `ExternalSchedulerAddr` skips local scheduler; `AppPort > 0` appends `--app-port`, `--app-channel-address=127.0.0.1`, `--app-protocol=http`.
- Early child exit during health polling returns error with log output and rolls back processes.
- YAML values escape quotes/backslashes/newlines; Windows path separators normalized.

## Requirements *(mandatory)*
- **FR-001**: `components.go` defines `StoreBackend`, `StoreSQLite`, `StorePostgreSQL`, `StateStoreName = "statestore"`, `PubSubName = "eryapubsub"`, frozen `Options`, deterministic YAML/config rendering with no extra YAML dep.
- **FR-002**: `config.yaml`: `nameresolution.sqlite`, `cleanupInterval: "0s"`, connectionString `<slashStateDir>/dapr-nameresolution.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`, `mtls.enabled: false`, and `spec.features` with `ActorStateTTL` enabled.
- **FR-003**: SQLite `state.sqlite` v1 (`actorStateStore: "true"`, `busyTimeout: "5s"`); PostgreSQL `state.postgresql` v2 (`actorStateStore: "true"`, DSN required fail-closed).
- **FR-004**: `pubsub.yaml` `pubsub.in-memory` v1.
- **FR-005**: `state_adapter.go` `NewActorStateManager` all 8 methods, staged JSON cache, sorted transactional ops, successful `Save` clears staged (no replay), failed `Save`/`Flush(ctx)` clears semantics, staged `Remove` authoritative for `Add`.
- **FR-006**: `manager.go` frozen signatures: `NewManager`, `Start`, `Stop`, `Client`, `HTTPPort`, `GRPCPort`, `GRPCAddress`, `SchedulerAddress`, `AppAPIToken`, `DaprAPIToken`, `ComponentsDir`, `Watch`.
- **FR-007**: `NewManager` validates options/tokens, resolves absolute `StateDir`, creates state dir/components, writes manifests atomically mode `0600` (hardening pre-existing files); binary discovery deferred to `Start` so Tier 1 works without daprd; relative binary overrides resolve against caller cwd.
- **FR-008**: `Start` reserves 5 scheduler ports + 5 daprd ports on `127.0.0.1`; exact scheduler args (`--etcd-initial-cluster`, `--placement-enabled=true`) and exact daprd args (no `--placement-host-address`), env `DAPR_API_TOKEN`/`APP_API_TOKEN`, health checks `/healthz` (200) and `/v1.0/healthz/outbound` (200/204 with `dapr-api-token` header), authenticated actor runtime readiness (`/v1.0/metadata` `runtimeStatus == RUNNING` and `hostReady == true`) when `AppPort > 0`, `NewClientWithAddressContext` + `WithAuthToken` + `Wait`.
- **FR-009**: `Stop` idempotent, stops daprd then scheduler, waits exits/log closure, closes client, `Watch()` reports unexpected exits, no send after stop.
- **FR-010**: Tier 1 `daprhost_test.go` tests `TestRenderComponents_SQLiteAndCleanupIntervalZero`, `TestRenderComponents_PostgreSQLV2`, `TestActorStateManager_StagedSaveAndFlush`, `TestDaprHost_RelativePathsResolved`, `TestDaprHost_Adversarial` (including existing-manifest mode hardening, staged delete+add, no-replay save, portable YAML escaping); Tier 2 `daprhost_integration_test.go` (`//go:build integration`) tests `TestDaprHostIntegration_SQLiteStartAuthStateAndCleanStop` (no-AppPort, 401 unauthenticated `/v1.0/metadata`, authenticated SaveState/GetState, Stop then RemoveAll), `TestDaprHostIntegration_ActorStateTransactionsAndTTL` (activated actor, save no-replay, remove-then-add, 2s TTL expiry vs non-TTL persistence), `TestDaprHostIntegration_AppPortDelayedConfigReadiness` (delayed `/dapr/config`, Start blocks until ready, actor ping), and `TestDaprHostIntegration_RelativeStatePaths` (nested cwd relative StateDir).
- **FR-011**: Pass gofmt, go vet, race tests, executed real-binary integration tests, golangci-lint, quality gates.

## Success Criteria *(mandatory)*
- **SC-001**: SQLite `cleanupInterval: "0s"`, `ActorStateTTL` feature, manifest `0600` hardening, relative path resolution, and PostgreSQL v2 files verified.
- **SC-002**: State adapter staging/save/flush/no-replay/remove-then-add/all-methods verified.
- **SC-003**: Adversarial invalid options, duplicate Start, idempotent Stop, token length/uniqueness, accessors, nil/edge seams verified.
- **SC-004**: Real-Dapr integration tests execute and verify 401 auth rejection, SaveState/GetState round-trip, actor state TTL expiry and persistence, delayed app config readiness, relative paths, and clean directory removal after Stop.
- **SC-005**: `go test -race -count=1 ./internal/daprhost/...`, `go test -tags integration -race -count=1 ./internal/daprhost/...`, lint, deadcode, full quality gate pass.
