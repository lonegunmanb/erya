# Feature Specification: Slice 007 — Containerized TLC Runner & `proofs.lock.json` Lock Cache

**Feature Branch**: `007-tlc-runner-and-lock-cache`

**Created**: 2026-12-19

**Status**: Implemented

**Input**: `docs/stage1/007-tlc-runner-and-lock-cache.md`, `docs/stage1/README.md`, `docs/architecture-contract.md` §1/§4, `.specify/memory/constitution.md` v0.1.0.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - Idempotent Pinned `tla2tools.jar` Fetch (Priority: P1)

As an `erya` developer on a host without local Java, I need an idempotent script that downloads the official TLA+ v1.7.1 `tla2tools.jar` into `tools/tla/tla2tools.jar` and strictly verifies its SHA-256 so the containerized TLC runner can trust the toolchain.

**Why this priority**: Every TLC verification must run against the exact pinned official jar; a corrupted or tampered jar must never be retained or used.

**Independent Test**: `scripts/fetch-tla2tools.ps1` verifies an existing correct jar with zero network access, downloads missing jars, and deletes/throws on hash mismatch. `.gitignore` excludes `tools/tla/tla2tools.jar`.

**Acceptance Scenarios**:

1. **Given** `tools/tla/tla2tools.jar` already exists with the pinned SHA-256, **When** the script runs, **Then** it prints `"tla2tools.jar already verified (SHA-256 OK)"` and exits `0` with zero network requests.
2. **Given** the jar is missing, **When** the script runs, **Then** it downloads to `tla2tools.jar.tmp`, verifies SHA-256, and atomically moves it to `tools/tla/tla2tools.jar`.
3. **Given** a download whose SHA-256 does not match the pinned hash, **When** the script runs, **Then** it force-deletes the temporary file and throws a non-zero error.

### User Story 2 - LF-Normalized Fingerprint & Zero-Second Lock Cache (Priority: P1)

As an `erya` CI maintainer, I need deterministic LF-normalized fingerprints over `.tla`/`.cfg` plus the jar SHA-256 and a sorted `proofs.lock.json` lock cache so unchanged proofs return in milliseconds with zero container process startup across Windows and Linux.

**Why this priority**: Cross-platform CRLF differences must not bust caches, and default verification must never spawn TLC when the locked fingerprint still matches.

**Independent Test**: `go test ./internal/tlcrunner -run TestComputeFingerprint_CRLFNormalization` and the lock-hit regression in `TestVerify_RealContainerPassAndZeroSecondLockHit`.

**Acceptance Scenarios**:

1. **Given** semantically identical `.tla`/`.cfg` files encoded with LF vs CRLF, **When** `ComputeFingerprint` runs, **Then** both produce the identical 64-character lowercase SHA-256, and changing one byte in either input changes the fingerprint.
2. **Given** a valid lock entry matching the current fingerprint and `Force == false`, **When** `Verify` runs even with a nonexistent `RuntimeBin`, **Then** it returns `CacheHit == true` and `nil` error without spawning any subprocess.
3. **Given** `Force == true`, **When** `Verify` runs with a matching lock entry, **Then** the lock cache is bypassed and TLC execution is attempted.

### User Story 3 - Containerized TLC Execution & Fail-Closed Verification (Priority: P1)

As an `erya` formal-verification toolchain consumer, I need `Verify` to run real `tlc2.TLC` via Docker/Podman (or local Java fallback), validate the pinned jar, reject invariant/temporal/deadlock failures, and atomically update `proofs.lock.json` only after 100% success.

**Why this priority**: Slice `008` directly calls `Verify` to validate generated TLA+ models; false-positive success or host-directory pollution would poison formal verification.

**Independent Test**: Real container TLC runs against `testdata/CounterPass` (passes and writes lock) and `testdata/CounterBug` (fails on `CountInRange`, writes no lock).

**Acceptance Scenarios**:

1. **Given** `CounterPass.tla/.cfg`, **When** `Verify` runs for the first time, **Then** `CacheHit == false`, `DistinctStates > 0`, and `proofs.lock.json` records the proof entry.
2. **Given** `CounterBug.tla/.cfg` violating `CountInRange`, **When** `Verify` runs, **Then** it returns a non-nil error naming `CountInRange` and does not write the lock file.
3. **Given** a tampered or missing jar, **When** `Verify` runs, **Then** it fails closed before executing any container.
4. **Given** Windows-style paths with drive letters, **When** constructing container arguments, **Then** bind mounts use `--mount type=bind,source=...,target=...,readonly` with slash-normalized sources, never `-v`.

### Edge Cases

- Missing `.tla`/`.cfg` files, empty `SpecName`/`SpecDir`/`JarPath`, unsupported explicit runtime values, or malformed/unsupported-version `proofs.lock.json` must return clear errors.
- `Workers <= 0` defaults to `1`; empty `JavaImage` defaults to `DefaultJavaImage`; empty `LockFile` disables lock reads/writes.
- Exit code `0` from TLC is insufficient: output must contain `"Model checking completed. No error has been found."` and must not contain `"Error:"`, invariant violation, temporal violation, or deadlock markers.
- Lock writes use a `.tmp` file followed by atomic rename, preserve other spec entries, and serialize map keys deterministically in alphabetical order.
- Container TLC state metadata is isolated to `/tmp/tlc-states` with `-cleanup`, keeping host spec directories read-only.

## Requirements *(mandatory)*

- **FR-001**: Provide `scripts/fetch-tla2tools.ps1` downloading pinned TLA+ v1.7.1 `tla2tools.jar` with SHA-256 `d532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5`, idempotent verify, temp-download, mismatch delete+throw, and add `tools/tla/tla2tools.jar` to `.gitignore`.
- **FR-002**: Provide `internal/tlcrunner/lock.go` with frozen `ProofEntry`, `ProofLock`, `ComputeFingerprint`, LF normalization, and deterministic sorted `proofs.lock.json` read/write.
- **FR-003**: Provide `internal/tlcrunner/runner.go` with frozen `PinnedTLA2ToolsSHA256`, `DefaultJavaImage`, `Options`, `Result`, `Verify`, runtime detection (`ERYA_TLC_RUNTIME` / `RuntimeBin` / docker → podman → java), exact `--mount` container command, local Java fallback, dual TLC success/failure output checks, state parsing, pinned jar validation, and atomic lock updates only on success.
- **FR-004**: Provide `testdata/CounterPass.tla/.cfg` (valid, with `INVARIANT` and `PROPERTY`) and `testdata/CounterBug.tla/.cfg` (violating `CountInRange`).
- **FR-005**: Provide `runner_test.go` (package `tlcrunner_test`) with `TestComputeFingerprint_CRLFNormalization`, `TestVerify_RealContainerPassAndZeroSecondLockHit`, `TestVerify_RealContainerCatchesInvariantViolation`, and consolidated `TestTLCRunner_Adversarial`.
- **FR-006**: Keep changes strictly within `internal/tlcrunner/**`, `scripts/fetch-tla2tools.ps1`, `.gitignore`, `go.mod`/`go.sum`, and `specs/007-tlc-runner-and-lock-cache/**`; zero `sofa` coupling and no top-level `cmd/` additions.

## Success Criteria *(mandatory)*

- **SC-001**: `go test -race -count=1 -v ./internal/tlcrunner/...` passes including real container TLC positive/negative and adversarial matrix.
- **SC-002**: `gofmt` and `go vet ./...` pass cleanly.
- **SC-003**: Cache hits spawn zero subprocesses and CRLF/LF inputs share one fingerprint.
- **SC-004**: Tampered jars and failed proofs fail closed without writing `proofs.lock.json`.
