# Erya Constitution

## Core Principles

### I. Dynamic Ontology & Hierarchical Spaces
Erya (`尔雅`) MUST organize knowledge inside a hierarchical Space Directory Tree (`/` clean public root plus leaf business spaces such as `/general`, case overlays `@case-*`, and explicit multi-space mounts), maintaining ontology vocabulary, Mangle rules, and normative principle cards as versioned data inherited downward along the tree. Shared entities and concepts MAY be hoisted monotonically upward (`Child -> Ancestor`, promoting only the canonical anchor and explicitly selected public baseline attributes) and MUST NEVER be demoted downward (`Ancestor -> Child`) so sibling reasoning chains never break. Cross-branch sharing between distant spaces MUST use cycle-free `RO` / `RW` symlinks backed by single-owner write-through and projection push (never multi-master dual-copy sync), where unlinking acts as a clean retraction.

### II. Immutable Evidence, Reversible Mentions & Wikipedia-Grade Revisions
Raw observations, source citations, and witness/repost lineage MUST be append-only and never overwritten in place. Claims MUST anchor to `ScopedMention`s rather than destructively merged global entity IDs so uncertain matches remain distinct, mistaken merges remain reversible, and leaf spaces can be deterministically split/relocated without re-running LLMs (carrying retraction tombstones alongside moved targets). Every mutation MUST produce an attributed, diffable `Revision` supporting entity/space history inspection, watchlists, and one-click batch rollback (`Bot Rollback`) of faulty Agent batches via append-only `RETRACT` tombstones.

### III. Deterministic Low-Power Reasoning, Root Provenance & Fast Graph Preview
Erya's pure domain kernel (`internal/domain`) MUST execute deterministically with zero runtime LLM calls, zero external network or wall-clock I/O (enforced statically via `tools/hookspurity`), and zero heuristic probability multiplication (no Noisy-OR echo amplification). Every derived conclusion MUST trace via `mangle-go` provenance down to independent non-hearsay root observations (collapsing multi-outlet reposts of one witness into 1 root source and rejecting circular ungrounded claims). Erya MUST maintain bidirectional adjacency and cross-space footprint indices with super-node hub folding to serve `< 5ms` entity neighborhood and LCA hoist-impact previews.

### IV. Honest Epistemic States, Dual-Principal Governance & Directory `AgentMode`
Erya MUST explicitly distinguish `UNKNOWN`, `SUPPORTED`, `REFUTED`, and `CONTESTED`, and store open inquiries, watches, rule cost telemetry, and purpose-bound `PrincipleCard`s (minimum personal-data exposure, one-shot case grants, and counterexample boundaries) as first-class records. Every operation MUST carry a dual-principal identity `{ActorIdentity, OnBehalfOfUser}` distinguishing Human `User`s from `Agent Identity` (`[Bot]`):
- Delegated Agent effective permission MUST equal `Perm(User) ∩ CapabilityCeiling(Agent)`, respecting directory read inheritance and confidential vault inheritance-break fences.
- Every directory MUST enforce an inheritable, overridable 3-gear `AgentMode` (`READ_ONLY`, `REVIEW_REQUIRED` requiring human annotation/approval before taking effect, or `AUTOPILOT` with batch rollback); cross-directory hoists and `RW` symlink writes MUST obey the target host directory's `AgentMode`.
- Core principle approvals, directory `AgentMode` changes, one-shot grants, and cross-boundary `RW` authorizations MUST require an authorized Human `User` (zero Agent self-approval).

### V. Minimalism, Micro-Slicing & Adversarial Verification
Every capability MUST be decomposed into single-purpose micro-slices (`SWU <= 12` per `slice-sizing`) and follow Red-First TDD plus the 5-axis adversarial counterexample matrix (`adversarial-testing`). Order-arrival permutations of the same evidence set MUST converge to identical epistemic states, and global keyword search projections (`SearchProjection` SPI: SQLite FTS5 single-node, pluggable PostgreSQL Hybrid FTS+`pgvector` or combined full-text/vector engine in cluster mode) MUST enforce 100% silent pre-query security trimming with zero restricted-hit side-channel leakage.

### VI. Model-First Short-Turn Dapr Actors & TLA+ Temporal Safety
All stateful concurrency, ordering, lease-fencing, outbox-relay, symlink/hoist coordination, and cursor-handover subsystems MUST be implemented as Erya's own short-turn Dapr Actors (`<10ms` fast intake, single-key atomic `PersistedEnvelope{Control, Domain, Outbox, NextOutboxSeq}`, head-of-line `AckOutbox` relay, zero upward synchronous RPCs, and zero raw Actor-mutating goroutines). Every Actor control protocol MUST be authored model-first in `contracts/actors/*_spec.go`, dual-compiled by `tools/specgen` into reflection-free Go (`*_actor.gen.go`) and TLA+ (`verification/tla/generated/*.tla`), and exhaustively verified by TLC before merge.

## Architectural Boundaries

- **Self-Contained Stack (Zero `sofa` Coupling)**: Erya owns its independent Dapr Actors (`SpaceActor`, `SpaceCatalogActor`, `EventJournalActor`) and its independent control plane. Erya MUST NOT import `sofa` packages or couple to DAG workflow/sandbox/worker substrates.
- **Strict `cmd/` vs `tools/` Packaging**: `cmd/` MUST contain only the single user-facing shippable binary `cmd/erya`. Internal developer tools (`tools/specgen`, `tools/hookspurity`) MUST reside under `tools/` and never ship as user-facing `cmd/` binaries.
- **Unified Event Stream**: Cognitive and governance transitions emitted by Erya Actors MUST feed a single cursor-ordered, epoch-fenced event journal serving `erya events watch` (NDJSON CLI pipe), native REST/SSE/WebSocket event subscriptions (ready for `nerv` `signal` ingestion), the read-only `SearchProjection` indexer, and MCP SEP-3415 (`events/list`, `events/poll`, `events/stream`, and Standard Webhooks).
- **Out of Scope for Erya**: Non-deterministic natural-language extraction (performed upstream before ingestion), transient high-frequency stream debouncing (delegated to `nerv`), open-ended hypothesis generation (delegated to `Cortex`), and stochastic simulation (delegated to `Forecast`).

## Development Workflow & Quality Gates

- All slices MUST follow the Spec Kit SDD workflow (`spec.md` -> `plan.md` -> `tasks.md` -> Red-First TDD implementation) and pass `slice-sizing` (`SWU <= 12`).
- Control-plane surfaces MUST be delivered strictly in the order: **REST + WebSocket API -> `erya` CLI -> MCP Server (incl. SEP-3415) -> WebUI**.
- **Google Stitch UI Design Gate**: Zero `web/` frontend implementation may start until the user completes and approves the UI design with Google Stitch.
- Formal verification gates MUST use `verification/tla/generated/proofs.lock.json` fingerprint caching by default (never pass `--force` unless explicitly requested).

## Governance

This Constitution supersedes ad-hoc implementation shortcuts in `erya`. Amendments to core epistemic invariants, Actor/TLA+ safety rules, or architectural boundaries require an explicit specification update, rationale documentation, and semantic version bump (`MAJOR` for breaking invariant changes, `MINOR` for new principles or sections, `PATCH` for clarifications). All code reviews and automated checks MUST verify compliance with these six principles.

**Version**: 0.1.0 | **Ratified**: 2026-12-19 | **Last Amended**: 2026-12-19
