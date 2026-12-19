# Implementation Plan: Slice 001 — `tools/hookspurity` & `internal/protocol`

**Branch**: `001-hookspurity-and-protocol-primitives` | **Date**: 2026-12-19 | **Spec**: [`spec.md`](./spec.md)

**Input**: `docs/stage1/001-hookspurity-and-protocol-primitives.md` and upstream Stage 1/architecture documents.

## Summary

Implement the two Stage 1 Slice 001 deliverables with zero third-party dependencies in `internal/protocol` and `golang.org/x/tools/go/analysis` in `tools/hookspurity`:

1. A static analyzer `hookspurity.Analyzer` enforcing HP001–HP005 on `internal/domain` (including subpackages) and `internal/actor/<name>/domain`, skipping `_test.go` files, generated `go test` test-main files, and `*_test` packages while analyzing genuine `main`/`.test` packages, with fixtures exercised through real `analysistest.Run` and a singlechecker CLI at `tools/hookspurity/cmd/hookspurity`.
2. `internal/protocol` containing frozen dual-principal identity types, outbox/wake envelopes, publisher interface, the 4×3×4 deterministic outbox transition table, toxic-ack classifier, and comprehensive five-axis adversarial tests.

## Technical Context

**Language/Version**: Go 1.27.3 (module `github.com/lonegunmanb/erya`)

**Primary Dependencies**: Go standard library for `internal/protocol` (only `context`, `encoding/json`, `errors`, `fmt`, `strings`, `time`); `golang.org/x/tools` v0.54.0 for `tools/hookspurity` (`go/analysis`, `singlechecker`, `analysistest`).

**Storage**: N/A (pure in-memory types and static analysis).

**Testing**: Tier 1 deterministic tests using `analysistest.Run` with `testdata/src/erya/...` fixtures and table-driven protocol tests, run with `go test -race -count=1`.

**Target Platform**: Cross-platform Go (Linux/Windows/macOS).

**Project Type**: Library packages + developer CLI tool under `tools/`.

**Performance Goals**: Static analysis and pure value operations; no runtime benchmarks required for this slice.

**Constraints**: No top-level `cmd/`, zero `sofa` coupling, no extra files beyond the 11-file blueprint (plus specs and go.sum), exact frozen signatures/JSON tags/diagnostic strings, golangci-lint funlen/gocognit/deadcode hygiene.

**Scale/Scope**: SWU = 8; two packages, five analyzer rules, protocol table + classifier + tests.

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

- **I. Dynamic Ontology & Hierarchical Spaces**: N/A directly; no domain ontology changes (pass).
- **II. Immutable Evidence, Reversible Mentions**: N/A; protocol carries identity/envelopes only (pass).
- **III. Deterministic Low-Power Reasoning**: Directly enforced — `hookspurity` HP001–HP005 statically guards deterministic pure domain logic (pass).
- **IV. Honest Epistemic States, Dual-Principal Governance**: `CallerPrincipal` enforces human vs agent identity and guarantees agents never receive `IsHumanGovernanceAuthorized()` (pass).
- **V. Minimalism, Micro-Slicing & Adversarial Verification**: SWU <= 12; Red-First TDD with consolidated five-axis adversarial matrix (pass).
- **VI. Model-First Short-Turn Dapr Actors & TLA+**: N/A for this slice; no actors/formal specs yet (pass).
- **Architectural Boundaries**: `tools/hookspurity/cmd/hookspurity` only, no top-level `cmd/`, no `sofa` imports, stdlib-only `internal/protocol`, L3 untouched (pass).

## Project Structure

### Documentation (this feature)

```text
specs/001-hookspurity-and-protocol-primitives/
├── spec.md
├── plan.md
└── tasks.md
```

### Source Code (repository root)

```text
tools/
└── hookspurity/
    ├── analyzer.go
    ├── analyzer_test.go
    ├── testdata/src/erya/
    │   ├── internal/domain/valid.go
    │   ├── internal/actor/sample/domain/bad.go
    │   └── internal/other/skip.go
    └── cmd/hookspurity/main.go
internal/
└── protocol/
    ├── principal.go
    ├── envelope.go
    ├── table.go
    └── protocol_test.go
go.mod
go.sum
```

## Design Notes

### `tools/hookspurity`

- `isTargetDomainPkg` matches `internal/domain`, `*/internal/domain`, `*/internal/domain/*`, and `*/internal/actor/*/domain` using slash-normalized package paths, skipping `*_test` packages only; genuine packages named `main` or ending in `.test` remain targets.
- Per-file skip for `_test.go` via `pass.Fset.File(file.Pos()).Name()` and for generated `go test` synthetic test-main files via physical generated-source evidence (`_testmain.go` basename or non-`.go` go-build cache artifact in a `.test` main package), without treating banner comments inside genuine `.go` files as sufficient to skip, distinguishing them from genuine `main`/`.test` packages.
- Import classification is factored into a pure helper exported for table-driven tests of non-stdlib prefixes/suffixes (`github.com/dapr/...`, `/internal/actorrt`, `/internal/daprhost`, `/internal/relay`) and allowlists (`net/url`, `net/netip`, `log/slog`).
- HP001 scans imports (`sync`, `sync/atomic`, `golang.org/x/sync` prefix) and AST nodes (`go`, channel types, sends, receives).
- HP002 scans exact and prefix/suffix import blacklists.
- HP003 scans top-level `var` specs, exempting `_` and single `var ErrX = errors.New("literal")` resolved via `go/types` callee identity (supporting normal, aliased, and dot imports).
- HP004 inspects resolved `*types.Func` calls for forbidden `time.*` and all `math/rand`, `math/rand/v2`, `crypto/rand` calls.
- HP005 collects struct underlying types with at least one pointer-receiver method (including pointer-receiver methods on local aliases and pointer-denoting aliases, excluding non-struct named receiver types from field scanning), recursively checks fields via `go/types` across nested, alias, underlying, generic/instantiated, and imported value structs for map/slice/chan/signature/pointer/interface (exempting only exact `*slog.Logger` and true Go aliases thereof; distinct defined pointers and `slog.Logger` values report; foreign unexported mutable fields anchor at the owning domain field), and checks pointer-receiver bodies for receiver/field assignments, inc/dec, and address-of escapes using `go/types` receiver object identity rather than textual names.

### `internal/protocol`

- `CallerPrincipal.Validate` implements strict prefix/delegation/control-character/batch validation wrapping `ErrInvalidPrincipal`; `PrincipalSystem` requires the `system:` prefix (prefix-only, no non-empty suffix mandate) and empty `OnBehalfOfUser`; `IsHumanGovernanceAuthorized` is true iff validated `USER` with empty `OnBehalfOfUser`.
- `LookupOutboxTransition` fails closed on unknown boundary/state/verdict; acceptance/duplicate/stale settle and clear; retryable keeps `SETTLED` stable without clearing, otherwise moves to `PENDING_ACK`.
- `ValidateOutboxTable` exhaustively checks all 48 legal cells plus unknown fail-closed probes.
- `ClassifyAckVerdict` handles invoke errors first, parses both camelCase/snake_case JSON probe fields, prioritizes stale/poison codes, then duplicate, then accepted/ok, else retryable.
- `OutboxEnvelope`/`WakeEnvelope`/ack types use exact frozen JSON tags; tests assert serialized shape and round-trip.

## Complexity Tracking

No constitution violations. Analyzer logic split into small helpers to satisfy `funlen` (80 lines) and `gocognit` (30) limits.
