# Erya (`尔雅`)

> English | [中文版](./README.zh-CN.md)

**Erya** (`尔雅`, named after China's earliest classical dictionary and ontological lexicon) is **The Machine**'s dynamic ontology registry, grounded epistemic evidence ledger, and low-power [Mangle](https://codeberg.org/TauCeti/mangle-go) deductive reasoning service.

Unlike vector-only chat memory stores or static compile-time knowledge graphs, Erya is a **deterministic, zero-LLM epistemic state machine** built for multi-year human-and-agent collaboration: every claim is anchored to immutable source observations and reversible mentions, multi-outlet reposts collapse to their true independent root witnesses, retractions cleanly withdraw invalidated inferences while preserving unaffected facts and flagging dependent decisions for review, and spaces/permissions scale like an enterprise Wikipedia with hierarchical directories and formal TLA+-verified Dapr Actors.

> **Status**: **Stage 1** (`001`–`008`, L0), **Stage 2** (`009`–`016`, L1 kernel), **Stage 3** (`017`–`021`, L2 Dapr Actors & `internal/actorhost`), **Stage 4** (`022`–`026`, L3-1 REST/WS & SQLite FTS5), and **Stage 5** (`027`–`031`, L3-2 `cmd/erya` CLI & NDJSON `events watch`) are **complete**; **Stage 6** (`032`–`051`, v2 Five-Dimension Orthogonal Architecture Refactoring, Collaboration/Blob/Archive Enablers & Embedded Vue 3 WebUI) blueprints are frozen and ready for slice-by-slice Spec-Driven Development (Spec Kit).

---

## Core Capabilities

1. **Dynamic Ontology as Data (Zero Static HCL/Codegen Lock-in)**
   - Shared vocabulary (entity kinds, relation predicates, typed role signatures) and low-power Mangle Datalog rules live as versioned data inherited down a **Space Directory Tree** (`/` public root, `/general` default leaf space, domain subtrees, and `@case-*` overlays).
   - Draft concepts incubate locally within a case/space before promotion; rule match and wakeup costs are metered via masked-outcome historical replay.

2. **Grounded Provenance, Echo Collapse & Surgical Belief Revision**
   - Append-only `Observation` and `Claim` ledger anchored to `ScopedMention`s (preventing premature entity merges and allowing lossless splits via `CANNOT_LINK`).
   - Full Mangle derivation provenance (`mangle-go/provenance`) traces every derived fact down to independent non-hearsay root sources—collapsing `3` media reposts of `1` witness into **`1`** independent source, rejecting circular ungrounded rumors, and explicitly distinguishing `SUPPORTED`, `REFUTED`, `CONTESTED`, and `UNKNOWN`.
   - When a witness recants or an extraction error is retracted, Erya withdraws solely dependent derivations, preserves independently backed conclusions, flags affected `JudgmentReceipt`s and `Inquiry` cards for review, and answers historical `as-of` / diff audit queries.

3. **Hierarchical Space Tree, `RO`/`RW` Symlinks & `< 5ms` Entity Graph Preview**
   - **Monotonic Upward Hoisting (`Child -> Ancestor`)**: Shared entities and concepts can be hoisted upward anytime without breaking local reasoning chains, while downward demotion of public ancestor anchors is strictly forbidden. Early unorganized leaf spaces can be deterministically split/relocated with zero LLM re-extraction.
   - **Single-Owner Write-Through Symlinks**: Distant spaces can link concepts or entities via `RO` or `RW` symlinks (`ln -s` single-owner write-through + projection push, avoiding multi-master split-brain), with cycle prevention, mutual authorization, and `Unlink = Retract` cleanup.
   - **Sub-5ms Neighborhood & Hoist Advisor**: In-space bidirectional adjacency + cross-space footprint indices (with super-node hub degree folding) preview related entities, touched space nodes, `restricted_refs` counts, and Lowest Common Ancestor (LCA) hoist blast radius in milliseconds.

4. **Wikipedia-Style Human + Agent Governance & Hybrid Search**
   - **Dual-Principal Attribution (`{ActorIdentity, OnBehalfOfUser}`)**: Separates human `User`s from `[Bot]` `Agent Identity` (`Perm(User) ∩ CapabilityCeiling(Agent)`), reserving principle approval, directory mode changes, and cross-boundary grants strictly to authorized humans.
   - **3-Gear Directory `AgentMode`**: Each directory (and its inheriting subdirectories) runs in `READ_ONLY`, `REVIEW_REQUIRED` (queuing `PendingRevision`s until a human approves/rejects with an explanatory annotation), or `AUTOPILOT` (backed by full revision history, diffs, watchlists, and **one-click faulty-Agent batch rollback**).
   - **Security-Trimmed Global Search (`SearchProjection` SPI)**: Asynchronous read-only search projection over the event journal—embedded **SQLite FTS5** for single-node deployments, evolving to **PostgreSQL Hybrid (`tsvector`/BM25 + `pg_trgm` + `pgvector`)** or a combined full-text + vector engine in cluster mode—enforcing 100% silent pre-query space permission filtering.

5. **Model-First Dapr Actors & Unified Control Plane**
   - Concurrency- and ordering-critical protocols (`SpaceCatalogActor`, `SpaceActor`, `EventJournalActor`) are specified in restricted Go (`contracts/actors/*_spec.go`), dual-compiled by `tools/specgen` into reflection-free Go and TLA+, and verified by containerized TLC (`proofs.lock.json`).
   - Single shippable binary `cmd/erya` exposing **REST + WebSocket API**, **`erya` CLI** (including NDJSON `erya events watch` pipes), **MCP Server** (`/mcp` Streamable HTTP + `erya mcp stdio` + **SEP-3415 Events**), native cursor event streams ready for `nerv` `signal` ingestion, and an embedded **WebUI** (gated on Google Stitch UI design).

---

## Documentation Map

- [Constitution (`v0.1.0`)](./.specify/memory/constitution.md) — Binding epistemic, governance, formal verification, and minimalism principles.
- [Workspace Engineering Rules (`AGENTS.md`)](./AGENTS.md) — SDD workflow, `cmd/erya` vs `tools/` boundary, TDD & adversarial matrix gates.
- [Architecture Contract](./docs/architecture-contract.md) — Frozen L0–L3 architecture, Space Tree & Symlink rules, Wikipedia-style governance, Dapr Actor topology, and unified cognitive event catalogue.
- [Roadmap](./docs/roadmap.md) — Completed Stages 1–5, active Stage 6 v2 refactoring micro-slice table, and flexible directional roadmap.
- [Stage 1 Blueprints (`docs/stage1/`, Completed)](./docs/stage1/README.md) — Slices `001`–`008` (L0 purity linter, protocol envelopes, controlled Actor runtime, relay bus, `daprhost`, `specgen` Go/TLA+ dual compiler, and containerized TLC runner).
- [Stage 2 Blueprints (`docs/stage2/`, Completed)](./docs/stage2/README.md) — Slices `009`–`016` (L1 Space Tree & dual-principal authz, dynamic ontology & `PrincipleCard`s, `2P-Set` evidence ledger & reversible mentions, `mangle-go` + `provenance` 5-state evaluator, 3-gear `AgentMode` + `Bot Rollback`, upward `Hoist` / leaf split / `RO`/`RW` symlinks, `< 5ms` super-node-folded graph preview, and cognitive event journal state).
- [Stage 3 Blueprints (`docs/stage3/`, Completed)](./docs/stage3/README.md) — Slices `017`–`021` (L2 `EventJournalActor`, `SpaceCatalogActor`, `SpaceActor`, `specgen --compose` cross-Actor TLA+ verification, and `internal/actorhost` `MemCluster` + `daprhost` SQLite integration).
- [Stage 4 Blueprints (`docs/stage4/`, Completed)](./docs/stage4/README.md) — Slices `022`–`026` (L3-1 dual-principal HTTP auth & Catalog/Symlink REST API, Space mutations/governance/`RW` write-through/Hoist/`< 5ms` preview API, native `/events/{poll,stream}` + WebSocket `/ws`, zero-CGo SQLite FTS5 `SearchProjection` SPI, and async `JournalIndexer` + `/api/v1/search`).
- [Stage 5 Blueprints (`docs/stage5/`, Completed)](./docs/stage5/README.md) — Slices `027`–`031` (L3-2 `cmd/erya` binary, secure HTTP wire client, `erya server` daemon with Bearer guard & graceful shutdown, catalog/symlink/space/preview/search CLI commands, and self-healing NDJSON `erya events watch`).
- [Stage 6 Blueprints (`docs/stage6/`, Active)](./docs/stage6/README.md) — Babysitter-grade 3-wave, 20-slice specifications (`032`–`051`): Wave A (`032`–`039`) v2 five-dimension refactoring + 8 priority CI counterexamples + minimal TLA+ proofs; Wave B (`040`–`045`) API+CLI 4-primitive Wiki Markdown/redaction/drafts/comments/inbox, authenticated `Range` Blob Gateway + read-only browser session cookie, and anti-orphan soft-archive recycle bin; Wave C (`046`–`051`) embedded Vue 3 + TypeScript WebUI (`DESIGN.md` Deep Midnight Navy HUD + `new-01`..`new-04` workspaces).

---

## License

See [LICENSE](./LICENSE).
