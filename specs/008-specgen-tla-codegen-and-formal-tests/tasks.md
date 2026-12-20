# Tasks: Specgen TLA+ Codegen and Formal Tests

**Feature**: `008-specgen-tla-codegen-and-formal-tests`

## Spec-First

- [x] T001 Create `specs/008-specgen-tla-codegen-and-formal-tests/spec.md`, `plan.md`, `tasks.md` before production code.
- [x] T002 Verify `tools/tla/tla2tools.jar` exists with pinned SHA-256 and real `tlcrunner`/local runtime path.

## Red-First Tests

- [x] T003 Create failing `tools/specgen/gen_tla_test.go` structural + drift tests and consolidated `TestGenTLA_Adversarial`.
- [x] T004 Create failing `tools/specgen/formal_negative_control_test.go` with positive TLC + lock cache and four negative controls.

## Production Implementation

- [x] T005 Implement `tools/specgen/gen_tla.go` with frozen `TLAGenOptions` and `GenerateTLA` signature and all six modeling rules.
- [x] T006 Wire CLI flags `--tla-out`, `--verify`, `--lock-file`, `--jar`, `--force` in `tools/specgen/cmd/specgen/main.go`; preserve existing Go/check behavior.
- [x] T007 Create `scripts/verify-tla.go` with `--force` / `-force` default false, jar fetch fallback, ref/contracts spec scan, `--check`, and lock-cached `--verify`.

## Verification And Artifacts

- [x] T008 Run `gofmt`, `go vet ./...`, targeted `go test -race -count=1 ./tools/specgen/...` and `golangci-lint run ./tools/specgen/...`.
- [x] T009 Run `tools/hookspurity` and verify real TLC positive/negative tests pass.
- [x] T010 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
- [x] T011 Make `MaxOutbox` emit-capacity guards path-sensitive per conditional branch and add `TestGenTLA_Adversarial/conditionalEmitCapacityIsPathSensitive` (QC-001).
