# Implementation Plan — Slice 020 `specgen --compose` & `EryaCluster`

## 1. Spec-First Contract

1. Create frozen `contracts/actors/erya_cluster_compose.go` with `package actors` and the blueprint's `//erya:compose`, `//erya:member`, and `//erya:channel` declarations across `Space`, `SpaceCatalog`, and `EventJournal`.
2. Implement `tools/specgen/compose.go`: `go/scanner`-based Go line-comment directive parser with token line tracking, duplicate/member/channel checks, normalized TLA channel-ID collision checks, mandatory `EryaCluster` direct Space-to-journal and via-space projection channel requirements, quoted/value parsing, repo-root/compose-dir/cwd member path resolution, per-member `LoadAndValidate`, emit cross-check via `walkActionStmts` on `(boundary, to.ActorType, method)`, and non-query RPC target-method validation; all failures use `[SPEC007]` diagnostics.
3. Implement `tools/specgen/gen_compose_tla.go`: build a deterministic model with committed revision source `space_revision`, per-channel obligations (`obligated_ch_*`), outbox/acked/delivered state, `journal_cursor`, `via_epoch`; `CommitSpaceRevision` establishes all channel obligations, enqueue requires outstanding obligation plus cluster budget `TotalOutstanding = sum(outbox_*) < MaxInFlight`, progress actions (`ProgressSteps`) are separated from stutter actions and `QuiescentIdle`, weak fairness covers composite `ProgressSteps` plus per-channel deliver/ack, and safety/liveness properties plus zero-`CONSTRAINT` cfg expose pipeline convergence.
4. Extend `tools/specgen/cmd/specgen/main.go` with `--compose <path>`, module-derived TLA output names, `--check` drift checking, and `--verify` through `internal/tlcrunner` with lock-file cache support.
5. Modify pure-Go `scripts/verify-tla.go` (user-requested replacement for `scripts/verify-tla.ps1`) to discover actor specs and `contracts/actors/*_compose.go`, preflight module-name uniqueness case-insensitively across both sets before writing any artifact or lock entry, generate/check `EryaCluster.{tla,cfg}`, and verify incrementally against `proofs.lock.json`.
6. Generate `verification/tla/generated/EryaCluster.tla` and `.cfg` via `specgen --compose`; run `go run ./scripts/verify-tla.go` (no `--force`) to update `proofs.lock.json`.

## 2. Model & State-Space Design

- `CommitSpaceRevision` moves `space_revision` from 0 to 1 and creates one outstanding obligation (`obligated_ch_* = 1`) for every channel; enqueue requires `obligated > 0` and cluster budget `TotalOutstanding < MaxInFlight` where `TotalOutstanding` sums only outbox variables. Ack decrements outbox without reducing budget history, so all five channel handoffs of a normal commit remain reachable with `MaxInFlight=2`; the reachable joint graph has 513 distinct states.
- Deliver advances `delivered_ch_*` when `delivered < acked + outbox`; journal-boundary (`SPACE_TO_JOURNAL`) deliveries increment monotonic `journal_cursor`; projection-boundary (`SYMLINK_PROJECTION`) deliveries increment saturating `via_epoch`.
- Ack requires `acked < delivered` and moves one message from `outbox` to `acked`, preserving `acked <= delivered <= acked + outbox`.
- `ProgressSteps` contains only real transitions (commit/enqueue/deliver/ack); duplicate deliveries and transient retries are `StutterSteps`; `QuiescentIdle` is `~ENABLED ProgressSteps /\ UNCHANGED vars`.
- Weak fairness `WF_vars(ProgressSteps)` plus per-channel `WF_vars(Deliver_ch_*)`/`WF_vars(Ack_ch_*)` forces a committed revision to dispatch every obligation and settle, so `LiveCrossActorPipelineConverges` fails when projection or journal dispatch is disconnected, when an obligation is suppressed before enqueue, or when any channel settles with zero acknowledgments/deliveries rather than passing vacuously. Required direct journal and via-projection channels cannot be omitted from the source because validation fails closed before generation.

## 3. Tests & Adversarial Matrix

- `TestCompose_EryaClusterPassesRealTLCAndLockCache`: loads frozen compose, asserts member/channel counts, generated TLA obligation/progress/fairness symbols and cfg directives (zero `CONSTRAINT`), resolves an image-aware container runtime by default (`docker`/`podman` with `image inspect` for the pinned JRE image, explicit `ERYA_TLC_RUNTIME` override only), runs real TLC via `tlcrunner.Verify`, asserts distinct states/states generated/SHA, lock file written, second verify cache hit under 50ms with identical SHA.
- `TestCompose_GeneratedTLAMatchesCommittedSpec`: byte-drift guard against committed `verification/tla/generated/EryaCluster.{tla,cfg}`.
- `TestCompose_NegativeControlBrokenAckFailsTLC`: mutates generated TLA to allow premature ack (`acked <= delivered`), disconnect target delivery (`FALSE` guard), remove projection enqueue from `ProgressSteps`, suppress the Space-to-journal obligation (`obligated_ch_space_to_journal' = 0`), and suppress the projection obligation (`obligated_ch_host_to_via_proj' = 0`) while checking only `LiveCrossActorPipelineConverges`; asserts real TLC rejects all five with invariant/liveness violations.
- `TestCompose_IgnoresInactiveDirectives`: block-commented channel, block-commented unknown directive, and string-literal directive produce only the active channel.
- `TestCompose_EryaClusterRequiresDirectJournalAndProjectionChannels`: omitting either required channel declaration fails `LoadAndValidateCompose` with `[SPEC007]`, and filtering either channel from the IR fails `GenerateComposeTLA`.
- `TestPreflightModuleNames_RejectsCaseFoldedCollision`: exact `Space` duplicate and case-folded `space` alias both fail naming both source paths and write no artifacts.
- `TestCompose_Adversarial`: table matrix over unknown from/to members, from member missing `StmtEmit` for boundary/method, duplicate channel/member names, normalized channel-ID collision, malformed/unknown directives, invalid `max_in_flight`, missing compose directive, unknown field; asserts `[SPEC007]`, message fragment, and cited line.
- Module-name preflight checks: adding a compose module named `Space` or case-folded `space` makes `go run ./scripts/verify-tla.go` exit non-zero naming both source paths while leaving generated artifacts, `space.*`, and `proofs.lock.json` unchanged.
- Scope-isolation check: no files created or modified under `internal/actorhost/` or `specs/021-*`.

## 4. Verification Gates

1. `go test ./tools/specgen -run TestCompose -count=1`
2. `go run ./scripts/verify-tla.go` (incremental `proofs.lock.json`, never `--force` by default)
3. `go run ./scripts/check-go-quality.go`
4. Write `/.sofa/artifacts/summary.md` with required `## Production Wiring` and `## Rerun & Compat Tests` sections.
