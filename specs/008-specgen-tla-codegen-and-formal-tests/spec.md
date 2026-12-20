# Feature Specification: Specgen TLA+ Codegen and Formal Tests

**Feature**: `008-specgen-tla-codegen-and-formal-tests`
**Stage**: Stage 1 — L0 Formal & Actor Runtime Toolchain
**Status**: Implemented

## Overview

Slice 008 extends `tools/specgen` so the frozen `ActorSpecIR` can be rendered into a
model-checkable TLA+ specification (`<Actor>.tla` + `<Actor>.cfg`), wired through the
`specgen` CLI together with `internal/tlcrunner.Verify`, and gated by
`scripts/verify-tla.go`. It also establishes the real-container evidence harness:
the reference Worker/Ticket actor must pass TLC and hit `proofs.lock.json` on the
second run, while four targeted IR mutations must be rejected by TLC with the
expected invariant, temporal-property, or deadlock failure.

## User Scenarios

1. **Generate TLA+ from an actor spec** — A developer runs
   `specgen --spec testdata/worker_ticket_spec.go --tla-out <dir>` and receives a
   deterministic `<SpecName>.tla` and `<SpecName>.cfg` whose state variables,
   guards, assignments, bounds, invariants and liveness properties faithfully
   encode the source `ActorSpecIR`.
2. **Detect generated drift** — `specgen --spec ... --tla-out <dir> --check`
   exits zero when generated files match and non-zero (without rewriting files)
   when either file is missing or has even a single-byte mutation.
3. **Run TLC and cache proofs** — `specgen --spec ... --tla-out <dir> --verify
   --lock-file <path>` invokes `internal/tlcrunner.Verify`, writes the lock cache
   only on success, and reports a cache hit on the second run.
4. **Gate formal proofs from Go script/quality script** — `scripts/verify-tla.go`
   defaults to `--force` false, ensures the pinned `tla2tools.jar` exists,
   regenerates checks every actor spec, and runs verification using the lock
   cache unless `--force` / `-force` is supplied.
5. **Negative controls** — Breaking cross-slice concurrency safety, removing a
   wake-self trigger, making a stage guard always false, or assigning an invalid
   ctrl-field enum each cause TLC to fail with the corresponding diagnostic.

## Functional Requirements

- **FR-1**: `tools/specgen/gen_tla.go` exposes exactly:
  - `type TLAGenOptions struct { ModuleName string }`
  - `func GenerateTLA(ir *ActorSpecIR, opts TLAGenOptions) (tlaBytes []byte, cfgBytes []byte, err error)`
- **FR-2**: `ModuleName` defaults to `ir.SpecName`; nil IR, empty spec name, and
  invalid module identifiers fail closed with errors.
- **FR-3**: Generated `.tla` includes `MODULE`, `EXTENDS`, bound definitions,
  state variables, `Init`, `Next`, `Spec`, `TypeOK`, every declared invariant,
  and every liveness property rendered as `P ~> Q`.
- **FR-4**: Generated `.cfg` contains only `SPECIFICATION Spec`, `INVARIANT TypeOK`,
  declared `INVARIANT`s and `PROPERTY`s; it MUST NOT contain the `CONSTRAINT`
  keyword.
- **FR-5**: `next_outbox_seq` and other non-actor-runtime implementation details
  MUST NOT appear in generated `.tla`.
- **FR-6**: Query actions (`Query: true`) are excluded from `Next` and from state
  variable/action-pc emission.
- **FR-7**: Bounded queues, sets, outbox limits, ctrl field assignments, and
  effects calls are modeled as guards/state transitions consistent with the six
  Slice 008 modeling rules.
- **FR-8**: `specgen` CLI accepts `--tla-out <dir>`, `--verify`,
  `--lock-file <path>`, `--jar <path>`, `--force` (default false), while
  preserving existing `--spec`, `--go-out`, `--check` behavior.
- **FR-9**: `scripts/verify-tla.go` accepts `--force` / `-force` (default false), invokes
  `scripts/fetch-tla2tools.go` when the pinned jar is missing, scans reference
  specs (`tools/specgen/testdata/*_spec.go`) and any `contracts/actors/*_spec.go`,
  runs generation with `--check`, and runs verification with the shared
  `verification/tla/generated/proofs.lock.json`.
- **FR-10**: `TestFormal_PositiveSpecPassesTLCAndHitsLockCache` passes TLC for the
  reference spec (`DistinctStates > 10`, `CacheHit == false`), then verifies a
  second run reports `CacheHit == true`.
- **FR-11**: `TestFormal_NegativeControlsMustFailTLC` exercises four IR mutations
  and asserts TLC fails with the required error classes.

## Success Criteria

- `gofmt`, `go vet ./...`, `go test -race -count=1 ./...`, and
  `tools/hookspurity` pass.
- Real TLC verification succeeds for the reference spec and produces the lock
  cache; repeated verification hits cache in under 50 ms.
- All four negative controls fail TLC for the expected reasons.
- Consolidated `TestGenTLA_Adversarial` table covers rule enforcement (no
  `CONSTRAINT`, no `next_outbox_seq`, `--check` single-byte drift detection,
  invalid inputs, query exclusion, deterministic output).

## Out of Scope

- No changes to the frozen `ActorSpecIR` fields or parser behavior.
- No WebUI or L3 server/CLI/MCP work.
- No `cmd/` binaries or `sofa` imports.
