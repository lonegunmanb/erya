# Tasks: Slice 004 — `internal/daprhost` Lifecycle Host

**Input**: `/specs/004-daprhost-lifecycle/` | **Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/004-daprhost-lifecycle.md`

## Phase 1: Setup & Spec-First Artifacts
- [x] T001 Create Spec-First artifacts under `specs/004-daprhost-lifecycle/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Confirm `go.mod`/`go.sum` already include `github.com/dapr/go-sdk v1.16.0` (no new YAML dependency).

## Phase 2: Red-First Tests
- [x] T003 Write `internal/daprhost/daprhost_test.go` first with `TestRenderComponents_SQLiteAndCleanupIntervalZero`, `TestRenderComponents_PostgreSQLV2`, `TestActorStateManager_StagedSaveAndFlush`, and consolidated `TestDaprHost_Adversarial`; confirm red.
- [x] T004 Write `internal/daprhost/daprhost_integration_test.go` (`//go:build integration`) with `TestDaprHostIntegration_SQLiteStartAuthStateAndCleanStop`.

## Phase 3: Production Implementation
- [x] T005 Create `internal/daprhost/components.go`: `StoreBackend`, constants, `Options`, validation, token generation, deterministic SQLite/PostgreSQL v2 component YAML and `config.yaml` (`cleanupInterval: "0s"`) rendering.
- [x] T006 Create `internal/daprhost/state_adapter.go`: `NewActorStateManager` implementing all 8 `actor.StateManagerContext` methods with staged cache, transactional `Save`, and `Flush`.
- [x] T007 Create `internal/daprhost/manager.go`: binary discovery, loopback port reservation, `scheduler` + `daprd` launch with exact Dapr 1.19 flags/tokens, health polling, authenticated client readiness, `Watch()`, idempotent `Stop`, and all frozen accessors.

## Phase 3b: QC Rework (Correctness, Security, Real-Dapr Coverage)
- [x] T007a Enable Dapr v1.19 `ActorStateTTL` feature in `config.yaml` while preserving SQLite resolver and `cleanupInterval: "0s"`.
- [x] T007b Harden manifest writes: atomic temp file mode `0600` + rename so pre-existing permissive files cannot expose DSNs; cover with Unix mode assertions.
- [x] T007c Resolve relative `StateDir` and binary/component/config paths against caller cwd in `normalizeOptions`/`resolveBinary`, keeping child `cmd.Dir` and YAML paths consistent; add unit and real-Dapr relative-path tests.
- [x] T007d Fix `state_adapter.go`: clear staged cache only after successful `Save` (no replay); treat staged `Remove` as authoritative for subsequent `Add` (convert to upsert without remote read); add Tier 1 and real-Dapr transaction tests including TTL expiry vs non-TTL persistence.
- [x] T007e Fix `manager.go` AppPort readiness: poll authenticated `/v1.0/metadata` until `actorRuntime.runtimeStatus == "RUNNING"` and `hostReady == true` so `Start` waits for `/dapr/config` callback and placement registration; add delayed-config real-Dapr test with actor ping.
- [x] T007f Make YAML escaping test portable (space + multibyte dir fixture, quote/backslash/newline via DSN scalar) and expand Tier 2 integration tests for auth/persistence, actor-state transactions/TTL, delayed config readiness, and relative paths; execute with real binaries.

## Phase 4: Verification & Artifacts
- [x] T008 Run `gofmt -w ./internal/daprhost`, `go vet ./...`, `go test -race -count=1 -v ./internal/daprhost/...`, and executed real-binary integration `go test -tags integration -race -count=1 -v ./internal/daprhost/...`.
- [x] T009 Run `golangci-lint run ./internal/daprhost/...` and repository quality gate `go run ./scripts/check-go-quality.go`.
- [x] T010 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T011 Update `tasks.md` marking all tasks `[x]`.
- [x] T012 Rework QC-001..QC-008 findings verifying exact frozen field names, executed integration evidence, and accurate summary wording.
