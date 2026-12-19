# Feature Specification: Space Tree Paths, Dual-Principal Authz and AgentMode

**Feature**: `009-space-tree-and-dual-principal-authz`
**Stage**: Stage 2 — L1 Pure Deterministic Epistemic, Space Tree & Wikipedia Governance Kernel
**Status**: In Progress

## Overview

Slice 009 lays the foundation of `internal/domain` (zero I/O, zero concurrency, zero
wall-clock reads): canonical space path parsing (`@case-*` overlay aware), ancestor
chains and LCA computation, the value-only `CatalogState` space tree model bootstrapped
with `/` (`READ_ONLY`) and `/general` (`REVIEW_REQUIRED`), the three-level
`AgentMode` inheritance, dual-principal `User ∩ Agent` permission intersection with
`VaultFence` inheritance reset, human-only governance mutations, and anti-side-channel
`AllowedSearchScope` prefix-difference computation.

## User Scenarios

1. **Canonical paths and LCA** — Callers normalize space paths, reject traversal,
   uppercase, backslash, double-slash and malformed `@case-*` targets fail-closed, build
   ancestor chains (`/a/b -> ["/", "/a", "/a/b"]`), test strict ancestry, and compute
   the lowest common ancestor of multiple spaces.
2. **Bootstrap catalog** — `NewBootstrapCatalogState("user:admin")` validates the
   root admin identity and returns a catalog containing `/` with `READ_ONLY` +
   `PermAll` grant for the admin, `/general` with `REVIEW_REQUIRED`, and empty
   `AgentCeilings`; all maps are ready for mutation after `Clone()`.
3. **Dual-principal effective permissions** — A human user resolves grants top-down
   along the directory tree with `VaultFence` resetting inherited grants. A system
   principal receives `PermRead|PermWrite` only. An agent resolves
   `baseMask ∩ ceiling.MaxPerm` with `PermGovern` forcibly stripped; agents acting on
   behalf of a user intersect the user grant, while independent agents use grants keyed
   by their own `agent:<id>`. Ceiling `AllowedPrefixes` gate visibility.
4. **Search scope difference** — `AllowedSearchScope` returns the minimal readable
   prefixes plus the topmost unreadable directories under them. `MatchSearchScope`
   applies longest-match semantics so an explicitly re-granted space below a fenced
   subtree is searchable while the fenced subtree itself remains excluded.
5. **Human-only catalog governance** — `CreateSpace`, `SetSpaceAgentMode`,
   `SetVaultFence`, `GrantPermission`, and `SetAgentCeiling` reject any `AGENT` or
   `SYSTEM` principal with `ErrGovernanceHumanOnly`, validate inputs fail-closed, require
   `PermGovern` on the relevant target, and return cloned state without mutating input.

## Functional Requirements

- **FR-1**: `ParseSpaceTarget` validates raw input without pre-cleaning: reject
  empty/over-length (`> 256`), surrounding whitespace, `\`, `//`, dot segments, trailing
  `/` (root `/` excepted), uppercase or out-of-charset segments, multiple `@`, and
  malformed case suffixes (must start `case-`, len `>= 6`, charset `a-z0-9_-`).
- **FR-2**: `NormalizeSpacePath` rejects any `@case-*` suffix; `AncestorChain` returns
  `/` for root and progressive prefixes otherwise; `IsStrictAncestor` fails closed on
  invalid paths; `LowestCommonAncestor` rejects empty list and invalid inputs.
- **FR-3**: `CatalogState`, `SpaceNode`, `AgentCeiling` expose value-receiver `Clone()`
  methods returning non-nil maps; no pointer-receiver methods exist in `internal/domain`.
- **FR-4**: `NewBootstrapCatalogState` validates the admin via
  `protocol.CallerPrincipal{Kind: PrincipalUser, IdentityID: rootAdminUserID}.Validate()`
  and seeds `/` (`READ_ONLY`, `UserGrants{admin: PermAll}`) and `/general`
  (`REVIEW_REQUIRED`).
- **FR-5**: `EffectiveAgentMode` resolves base path existence, starts at `READ_ONLY`
  and applies explicit overrides top-down; invalid stored modes fail closed with
  `ErrInvalidAgentMode`.
- **FR-6**: `EffectivePermissions` validates principals, checks base path existence,
  resolves user grants with `VaultFence` reset (`mask = PermNone` before node OR), returns
  `PermRead|PermWrite` for `SYSTEM`, and intersects agent base grants with ceiling max
  permission and strips `PermGovern`. Ceiling prefix matching is `/`, exact, or
  `/`-bounded descendant.
- **FR-7**: `AllowedSearchScope` validates the principal and deterministically iterates
  sorted spaces, returning minimal readable prefixes and topmost unreadable directories
  under them. Descendants already covered by an emitted denied fence anchored below the
  deepest allowed prefix are skipped, while fences below a readable island are emitted as
  new denies. `MatchSearchScope` validates the queried path and excludes paths covered by
  a denied fence strictly below a matching allowed prefix.
- **FR-8**: All five governance mutators check
  `actor.IsHumanGovernanceAuthorized()` first and return `ErrGovernanceHumanOnly` for
  agents/systems. `CreateSpace` requires an existing parent with `PermGovern`, rejects
  duplicate spaces with `ErrSpaceAlreadyExists`, and invalid modes with
  `ErrInvalidAgentMode`. `SetVaultFence` rejects enabling on `/` with
  `ErrInvalidSpacePath`. Fence-enabling transitions (`CreateSpace(..., vaultFence=true)`
  and `SetVaultFence(..., true)`) leave an explicit local human `PermGovern` grant for
  the acting human governor (preserving any existing local grant bits) so the fence does
  not lock out governance while inherited grants remain reset. `GrantPermission` validates
  `user:<id>`/`agent:<id>` with `protocol.ErrInvalidPrincipal`. `SetAgentCeiling` validates
  `agent:<id>` and canonical prefixes, requires root govern or govern over the union of
  existing affected and proposed prefixes (empty replacement allowed only when the actor
  governs all existing affected prefixes), rejects ungoverned scope/shared-MaxPerm
  changes, and strips `PermGovern` from `MaxPerm`.
- **FR-9**: All domain errors wrap/use the six frozen sentinels in `errors.go`.

## Success Criteria

- `gofmt`, `go vet`, `golangci-lint`, `tools/hookspurity`, `deadcode`, and
  `go test -race -count=1 ./internal/domain/...` pass.
- Required TDD cases `TestSpacePath_NormalizeAncestorsAndLCA`,
  `TestEffectivePermissions_DualPrincipalIntersectionAndVaultFence`,
  `TestAllowedSearchScope_ExcludesVaultFenceSubtrees`, and
  `TestSpaceAuthz_Adversarial` pass.
- Consolidated five-axis adversarial matrix covers governance human-only rejection, root
  vault fence rejection, invalid subject/agent IDs, dangling parent creation, JSON/Clone
  nil-map safety, and path fail-closed inputs.

## Out of Scope

- No ontology/Mangle/ledger/evaluator/revision/symlink/graph/journal slices (`010`+).
- No Dapr actors, server/CLI/MCP wiring, `cmd/` binaries, or `sofa` coupling.
