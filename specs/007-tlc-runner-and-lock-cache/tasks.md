# Tasks: Slice 007 — `internal/tlcrunner` & `proofs.lock.json`

**Input**: Design documents from `/specs/007-tlc-runner-and-lock-cache/`

**Prerequisites**: `spec.md`, `plan.md`, `docs/stage1/007-tlc-runner-and-lock-cache.md`

## Phase 1: Setup

- [x] T001 Create Spec-First artifacts under `specs/007-tlc-runner-and-lock-cache/` (`spec.md`, `plan.md`, `tasks.md`).
- [x] T002 Append `tools/tla/tla2tools.jar` to `.gitignore`.

## Phase 2: Pinned Toolchain Fetch

- [x] T003 Create `scripts/fetch-tla2tools.ps1` with pinned URL/SHA-256, idempotent local verification (zero network), `.tmp` download verification, mismatch delete+throw, and atomic move.

## Phase 3: TLC Runner & Lock Cache

- [x] T004 Implement `internal/tlcrunner/lock.go`: frozen `ProofEntry`, `ProofLock`, LF-normalized `ComputeFingerprint`, fail-closed lock loading, and deterministic atomic sorted writes.
- [x] T005 Implement `internal/tlcrunner/runner.go`: frozen constants/types, `DetectRuntime`, container `--mount` args, local Java fallback, pinned jar validation, dual TLC output checks, state parsing, lock cache hit/update, and `Verify`.
- [x] T006 Create fixtures `internal/tlcrunner/testdata/CounterPass.tla/.cfg` (with `INVARIANT` and `PROPERTY`) and `CounterBug.tla/.cfg` (violating `CountInRange`).
- [x] T007 Write Red-First `internal/tlcrunner/runner_test.go` with `TestComputeFingerprint_CRLFNormalization`, `TestVerify_RealContainerPassAndZeroSecondLockHit`, `TestVerify_RealContainerCatchesInvariantViolation`, and consolidated `TestTLCRunner_Adversarial` across all five axes.

## Phase 4: Verification

- [x] T008 Run `gofmt -w ./internal/tlcrunner`, `go vet ./...`, and `go test -race -count=1 -v ./internal/tlcrunner/...` with pinned jar and real container runtime.
- [x] T009 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and `## Rerun & Compat Tests`.
