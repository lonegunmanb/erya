# Implementation Plan: Slice 007 — `internal/tlcrunner` & Pinned TLC Toolchain

**Branch**: `007-tlc-runner-and-lock-cache` | **Date**: 2026-12-19 | **Spec**: [`spec.md`](./spec.md)

**Input**: `docs/stage1/007-tlc-runner-and-lock-cache.md`, `docs/stage1/README.md`, `docs/architecture-contract.md`, `.specify/memory/constitution.md`.

## Summary

Deliver the zero-local-Java containerized TLC runner and incremental lock cache:

1. `scripts/fetch-tla2tools.ps1` idempotently fetches and SHA-256-verifies pinned TLA+ v1.7.1 `tla2tools.jar`, with `.gitignore` excluding the binary.
2. `internal/tlcrunner` computes LF-normalized fingerprints, returns millisecond lock cache hits with zero subprocess startup, validates the pinned jar, runs `tlc2.TLC` via Docker/Podman `--mount` (Windows drive-letter safe) or local Java fallback, enforces dual exit-code + output checks, parses state counts, and atomically writes sorted `proofs.lock.json` only on success.
3. Static 15-line-class positive/negative TLA+ fixtures plus real-container tests and a consolidated 5-axis adversarial matrix.

## Technical Context

**Language/Version**: Go 1.27.3 (module `github.com/lonegunmanb/erya`)

**Primary Dependencies**: Go standard library only (`bufio`/`bytes`/`context`/`crypto/sha256`/`encoding/hex`/`encoding/json`/`errors`/`fmt`/`os`/`os/exec`/`path/filepath`/`regexp`/`strconv`/`strings`/`sync`/`time`).

**Storage**: `proofs.lock.json` (version 1 JSON, sorted map keys, atomic `.tmp` + rename); read-only bind mounts for container TLC with `/tmp/tlc-states` + `-cleanup`.

**Testing**: Tier 1 deterministic fingerprint/cache/adversarial tests; real container integration via `podman`/`docker` with `eclipse-temurin:21-jre-alpine` and pinned `tla2tools.jar` (local `java` fallback exercised when available).

**Target Platform**: Cross-platform Go (Windows/Linux/macOS) with Docker/Podman; local Java optional fallback.

**Constraints**: Scope strictly limited to `internal/tlcrunner/**`, `scripts/fetch-tla2tools.ps1`, `.gitignore`, `go.mod`/`go.sum`, and `specs/007-tlc-runner-and-lock-cache/**`. No `sofa` imports, no top-level `cmd/`.

**Scale/Scope**: SWU = 10; two Go files (`lock.go`, `runner.go`), four fixtures, one test file, one PowerShell script, `.gitignore`.

## Constitution Check

- **I–II**: N/A (tooling slice, no domain/ledger changes).
- **III**: Deterministic verification tooling; fingerprinting is deterministic and CI-reproducible.
- **IV–V**: Fail-closed verification, Red-First TDD, consolidated `TestTLCRunner_Adversarial` matrix across all five axes.
- **VI**: Model-first TLA+ verification enabler; defaults to lock cache with `Force == false`; no `--force` default.
- **Architectural Boundaries**: Zero `sofa` coupling; no top-level `cmd/`; tool artifacts under `tools/tla/`; L3 untouched.

## Project Structure

```text
specs/007-tlc-runner-and-lock-cache/
├── spec.md
├── plan.md
└── tasks.md

scripts/fetch-tla2tools.ps1
.gitignore                                  # append tools/tla/tla2tools.jar
internal/tlcrunner/
├── lock.go
├── runner.go
├── runner_test.go
└── testdata/
    ├── CounterPass.tla
    ├── CounterPass.cfg
    ├── CounterBug.tla
    └── CounterBug.cfg
```

## Design Notes

### `lock.go`

- `ComputeFingerprint` normalizes `\r\n` → `\n` for both inputs and hashes `"erya-tlc-v1\n" + jarSHA256 + "\n---TLA---\n" + normTLA + "\n---CFG---\n" + normCFG`.
- `proofs.lock.json` loading fails closed on malformed JSON or `Version != 1`; missing file starts as empty version-1 lock. Writes serialize `Version` then `Proofs` with deterministic `encoding/json` map-key ordering, indented, trailing newline, via sibling `.tmp` then `os.Rename` under a package mutex.
- `ProofEntry`/`ProofLock` JSON tags match the frozen contract exactly (`omitempty` on state counts).

### `runner.go`

- Verify order: validate options → read `.tla`/`.cfg` → hash actual jar and require pinned SHA-256 (fail closed) → compute fingerprint → lock cache check when `LockFile != "" && !Force` (returns before runtime detection, guaranteeing zero subprocesses) → detect runtime (`ERYA_TLC_RUNTIME`/`RuntimeBin` else `docker info` → `podman info` → `java -version`) → execute TLC → require exit 0 AND success marker AND no error/violation/deadlock markers → parse states → atomically update lock only on full success.
- Container args use exact `--mount type=bind,source=<slash-abs>,target=...,readonly`, `--workdir /work`, image `DefaultJavaImage` when empty, `-deadlock -cleanup -metadir /tmp/tlc-states -workers N -config <Spec>.cfg <Spec>.tla`.
- Local Java fallback uses absolute jar + spec workdir and a host temp `-metadir` cleaned up after execution.
- Error messages include raw TLC output so invariant names (e.g. `CountInRange`) surface to callers.

## Complexity Tracking

No violations. Helpers split to respect `funlen` (80 lines) and `gocognit` (30).
