# Tasks: Space Tree Paths, Dual-Principal Authz and AgentMode

**Feature**: `009-space-tree-and-dual-principal-authz`

## Spec-First

- [x] T001 Create `specs/009-space-tree-and-dual-principal-authz/spec.md`, `plan.md`, `tasks.md` before production code.

## Red-First Tests

- [x] T002 Create failing `internal/domain/authz_test.go` with path/LCA, dual-principal/VaultFence, search scope, and consolidated `TestSpaceAuthz_Adversarial` cases.

## Production Implementation

- [x] T003 Implement `internal/domain/errors.go` with the six frozen error sentinels.
- [x] T004 Implement `internal/domain/space_path.go` with strict raw validation, `@case-*` parsing, ancestor chain, strict ancestor, and LCA.
- [x] T005 Implement `internal/domain/catalog.go` with `AgentMode`, `PermissionMask`, `SpaceNode`, `AgentCeiling`, `CatalogState` value clones, and bootstrap constructor.
- [x] T006 Implement `internal/domain/authz.go` with mode inheritance, dual-principal intersection + `VaultFence`, search scope diff/match, and five human-only governance mutators.

## Verification And Artifacts

- [x] T007 Run `gofmt`, `go vet ./...`, targeted `go test -race -count=1 ./internal/domain/...`, and `golangci-lint run ./internal/domain/...`.
- [x] T008 Run `go run ./tools/hookspurity/cmd/hookspurity ./...` and `deadcode -test -json ./...` checks.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.

## QC Hardening (Red → Green)

- [x] T010 Fix `topmostDeniedPrefixes` to skip any descendant already covered by an emitted deny under the deepest allowed prefix while keeping readable-island fences; add deep-tree regression test.
- [x] T011 Harden `SetAgentCeiling` to authorize both existing affected and proposed prefixes, allow empty replacement only when the actor governs all existing prefixes, and reject ungoverned scope/shared-MaxPerm changes; add regression tests.
- [x] T012 Ensure `CreateSpace(..., vaultFence=true)` and `SetVaultFence(..., true)` leave an explicit local human `PermGovern` grant without altering inherited-grant reset semantics; add recovery regression tests.
- [x] T013 Re-run domain tests, vet, hookspurity, and golangci-lint after QC fixes.
