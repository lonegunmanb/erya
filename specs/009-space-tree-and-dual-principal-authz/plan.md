# Implementation Plan: Space Tree Paths, Dual-Principal Authz and AgentMode

**Feature**: `009-space-tree-and-dual-principal-authz`
**SWU estimate**: 9 (single-slice gate `<= 12`)

## Summary

Create the `internal/domain` package ground layer with five files exactly as frozen by
`docs/stage2/009-space-tree-and-dual-principal-authz.md`: `errors.go`, `space_path.go`,
`catalog.go`, `authz.go`, and `authz_test.go`.

## Technical Context

- Go package: `internal/domain` (module `github.com/lonegunmanb/erya`).
- Reuses frozen `internal/protocol.CallerPrincipal` and
  `protocol.ErrInvalidPrincipal`.
- Pure standard library only: `errors`, `fmt`, `maps`, `slices`, `strings`.
- No new dependencies; no CGo; zero `sofa` imports; no forbidden HP001/HP002/HP004
  imports or calls.

## Constitution Compliance

- Spec-First artifacts created before production code.
- Value receivers only (`[HP005]`); no package-level mutable vars besides single
  `errors.New` sentinels (`[HP003]`); pure deterministic imports (`[HP001]`/`[HP002]`/
  `[HP004]`).
- Red-first tests plus one consolidated `TestSpaceAuthz_Adversarial` matrix.
- Deterministic sorted output with zero map-order nondeterminism.
- `funlen <= 80`, `gocognit <= 30`, `%w` error wrapping, zero deadcode.

## Design

### 1. `internal/domain/errors.go`

Six frozen single-variable `errors.New` sentinels:
`ErrInvalidSpacePath`, `ErrSpaceAlreadyExists`, `ErrSpaceNotFound`,
`ErrPermissionDenied`, `ErrGovernanceHumanOnly`, `ErrInvalidAgentMode`.

### 2. `internal/domain/space_path.go`

- `SpaceTarget{BasePath, CaseID}` + `ParseSpaceTarget`: raw syntax pre-checks
  (length, trim, backslash, `//`, trailing slash, `@` count), `@` split, base path
  segment validation (lower-alpha/digit first char, `a-z0-9_-` rest), case suffix
  validation (`case-` prefix, len `>= 6`, lowercase charset).
- `NormalizeSpacePath`: rejects case suffix.
- `AncestorChain`: progressive `/`-prefixed prefixes.
- `IsStrictAncestor`: validates both paths and checks `/`-bounded prefix.
- `LowestCommonAncestor`: validates non-empty input and reduces segment prefixes.

### 3. `internal/domain/catalog.go`

- Frozen `AgentMode` enum + `Valid()`, `PermissionMask` + `Has()`, `SpaceNode`,
  `AgentCeiling`, `CatalogState`.
- Value-receiver `Clone()` for each state type; map clones always ensure non-nil maps;
  `ExplicitAgentMode` pointer value is deep-copied.
- `NewBootstrapCatalogState`: validates admin principal and initializes `/` and
  `/general` with distinct mode pointers.

### 4. `internal/domain/authz.go`

- `EffectiveAgentMode`: parse target, require base exists, scan ancestor chain from
  `READ_ONLY` applying valid explicit modes.
- `EffectivePermissions`: mandatory principal validation, target existence, branch on
  principal kind; `resolveGrantAlongTree` resets to `PermNone` at non-root
  `VaultFence`; agent path requires ceiling prefix match and intersects with
  `ceiling.MaxPerm`, stripping `PermGovern`.
- `AllowedSearchScope` / `MatchSearchScope`: sorted spaces, minimal readable allowed
  prefixes, topmost unreadable denied directories (skipping descendants covered by an
  emitted deny under the deepest allowed ancestor while retaining readable-island
  fences), longest-match exclusion with `IsStrictAncestor`.
- Five governance mutators: human-only guard first, normalize/validate inputs, existence
  and permission checks (`PermGovern` on parent/target or root/prefixes), mutate a
  cloned catalog so input state is never altered. `SetAgentCeiling` authorizes the union
  of existing and proposed prefixes. Fence-enabling transitions add an explicit local
  human `PermGovern` grant for the acting governor to avoid lockout.

### 5. `internal/domain/authz_test.go`

External `domain_test` package:
- `TestSpacePath_NormalizeAncestorsAndLCA`
- `TestEffectivePermissions_DualPrincipalIntersectionAndVaultFence`
- `TestAllowedSearchScope_ExcludesVaultFenceSubtrees`
- `TestSpaceAuthz_Adversarial` (five-axis table matrix)

## Verification

Run targeted `go test -race -count=1 ./internal/domain/...`, `golangci-lint run
./internal/domain/...`, `go vet ./...`, `go run ./tools/hookspurity/cmd/hookspurity
./...`, and `deadcode -test -json ./...`. Leave full quality gate to Gatekeeper.
