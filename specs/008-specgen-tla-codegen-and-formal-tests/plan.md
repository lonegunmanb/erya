# Implementation Plan: Specgen TLA+ Codegen and Formal Tests

**Feature**: `008-specgen-tla-codegen-and-formal-tests`
**SWU estimate**: 12 (single-slice gate)

## Summary

Add a self-contained TLA+ backend to `tools/specgen` (`gen_tla.go`), extend the
`specgen` CLI with TLA output/verify flags, add the cross-platform Go proof gate
(`scripts/verify-tla.go`), and provide unit/adversarial plus real-container
formal tests (`gen_tla_test.go`, `formal_negative_control_test.go`).

## Technical Context

- Go package: `tools/specgen` (module `github.com/lonegunmanb/erya`).
- Consumes frozen `ActorSpecIR` types from `tools/specgen/ir.go`.
- Uses `internal/tlcrunner.Options` / `Verify` for lock-aware model checking.
- Pinned TLA+ tool: `tools/tla/tla2tools.jar` (SHA-256
  `d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5`).
- No new third-party dependencies; no CGo; no `sofa` imports.

## Constitution Compliance

- Spec-First artifacts created before production code.
- Red-first TDD and a single consolidated `TestGenTLA_Adversarial` matrix.
- Deterministic code generation with zero map-iteration nondeterminism.
- Deadcode/lint cleanliness; no unreachable helper functions.
- Formal model changes remain verified with the real `tlcrunner` path and
  cache discipline (never force by default).

## Design

### 1. `tools/specgen/gen_tla.go`

- Validate IR/module name and derive defaults from `ir.SpecName`.
- Render header/extends and domain definitions for declared bounds:
  string sets as finite sets, int bounds as constants.
- Compute state variables deterministically:
  - snake_case ctrl fields (`phase`, `in_flight`, `queue`, ...).
  - `outbox`, `network`, `reminders`.
  - per non-query action: stage `pc` (when >1 stage), wake boolean when needed,
    request fields, stage-crossing locals/effects results.
- Emit `Init`, one action clause per stage/trigger/continuation, environment
  actions (`RetryHeadOutbox`, `AckHeadOutbox`, `SettleNetworkMsg`,
  `FireReminder_*`), `Next`, `Spec`, `TypeOK`, user invariants and liveness.
- Translate expressions symbolically: enum literals, comparisons, boolean
  operators, sequence ops (`Len`/`Append`/`Tail`/`Head`/membership), sets,
  `PinID` identity, `nil` error handling, switch outcomes with branch guards.
- Action path execution respects early `Return` termination, `CutGuard`,
  `WakeSelf`, reminders, effects call stage boundaries, outbox growth preconditions
  (`MaxOutbox`) counted per feasible symbolic path so mutually exclusive branches
  each require only their own slots, and bounded sequence preconditions.
- `.cfg` emits only `SPECIFICATION`, `INVARIANT`s and `PROPERTY`s; no `CONSTRAINT`.

### 2. `tools/specgen/cmd/specgen/main.go`

- Add flags `--tla-out`, `--verify`, `--lock-file` (default
  `verification/tla/generated/proofs.lock.json`), `--jar` (default
  `tools/tla/tla2tools.jar`), `--force`.
- Keep Go generation active whenever `--go-out` is set; allow TLA-only mode with
  `--tla-out`.
- `--check` performs non-mutating drift checks for every requested output kind.
- `--verify` requires `--tla-out` and calls `tlcrunner.Verify`, surfacing errors
  with non-zero exit. On success prints cache/state summary.
- Preserve old flag compatibility, including accepting `--tla-out` alongside
  `--go-out`.

### 3. `scripts/verify-tla.go`

- `--force` / `-force` boolean flag, default false.
- Verify pinned jar; invoke `scripts/fetch-tla2tools.go` if absent.
- Gather `tools/specgen/testdata/*_spec.go` and `contracts/actors/*_spec.go`.
- Build specgen CLI, generate `--check` into `verification/tla/generated`, then
  invoke `--verify --lock-file verification/tla/generated/proofs.lock.json`,
  appending `--force` only when requested.

### 4. Tests

- `tools/specgen/gen_tla_test.go`:
  - structural `.tla`/`.cfg` generation tests for the reference spec;
  - `--check` drift detection test;
  - consolidated `TestGenTLA_Adversarial` covering all codegen invariants.
- `tools/specgen/formal_negative_control_test.go`:
  - `TestFormal_PositiveSpecPassesTLCAndHitsLockCache` (real TLC + lock cache);
  - `TestFormal_NegativeControlsMustFailTLC` with four independent IR mutations.
