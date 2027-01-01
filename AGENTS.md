# AGENTS.md — `erya` Workspace Rules

This repository implements **`erya` (`尔雅`)** (`github.com/lonegunmanb/erya`) — The Machine's dynamic ontology registry, hierarchical epistemic evidence ledger, and low-power Mangle reasoning service. All human and AI contributors MUST follow `.specify/memory/constitution.md` (`v0.1.0`) and the operational rules below.

## 1. Sources of Truth

1. **Engineering Governance**: `.specify/memory/constitution.md` (`v0.1.0` binding principles and quality gates).
2. **System Architecture & Frozen Contracts**: `docs/architecture-contract.md` (L0–L3 standalone layers, zero `sofa` coupling, Space Tree + upward hoisting + `RO`/`RW` write-through symlinks + `<5ms` entity graph preview, Wikipedia-style 3-gear directory `AgentMode` + revision history + batch Agent rollback + security-trimmed `SearchProjection` SPI, 3 Dapr Actors, Go-AST-to-Go/TLA+ dual codegen, unified cognitive event stream, and L3 delivery sequence).
3. **Stage Blueprints & Directional Roadmap**:
   - **Stage 1 (Completed — L0 Formal & Actor Runtime Toolchain)**: `docs/stage1/README.md` and `docs/stage1/001-*.md` through `docs/stage1/008-*.md`.
   - **Stage 2 (Completed — L1 Pure Deterministic Epistemic, Space Tree & Wikipedia Governance Kernel)**: `docs/stage2/README.md` and `docs/stage2/009-*.md` through `docs/stage2/016-*.md`.
   - **Stage 3 (Completed — L2 TLA+ Model-First Dapr Actors, `--compose` Verification & Cluster Host)**: `docs/stage3/README.md` and `docs/stage3/017-*.md` through `docs/stage3/021-*.md`.
   - **Stage 4 (Completed — L3-1 REST + WebSocket Control Plane, Native Cursor Event Streams & `SearchProjection` SPI)**: `docs/stage4/README.md` and `docs/stage4/022-*.md` through `docs/stage4/026-*.md`.
   - **Stage 5 (Completed — L3-2 `erya` CLI Binary, `erya server`, Governance/Space/Search Commands & NDJSON `erya events watch`)**: `docs/stage5/README.md` and `docs/stage5/027-*.md` through `docs/stage5/031-*.md`.
   - **Stage 6 (Completed — v2 Five-Dimension Orthogonal Architecture Refactoring, Collaboration/Blob/Archive Enablers & Embedded WebUI)**: `docs/stage6/README.md` and `docs/stage6/032-*.md` through `docs/stage6/051-*.md`.
   - **Stage 7 (Active — Ontology & Process Modeling, Delegated Private Draft Collaboration, MCP Control Plane, Canonical URI, Event Auto-Spawn & WebUI v3.0)**: `docs/stage7/README.md` and `docs/stage7/052-*.md` through `docs/stage7/085-*.md` (MUST be read and followed verbatim before running `/speckit-specify` or `/speckit-plan` on any Stage 7 slice; UI source of truth is frozen in `docs/design/webui/DESIGN.md` v3.0 and `docs/design/webui/screens/s7-01..05.html`, preserving all `new-01..04` interactions with zero embedded Agent chat/buttons).
   - **Future Directional Roadmap**: `docs/roadmap.md` (intentionally unnumbered after Stage 7 so urgent tasks or stages can be inserted flexibly; do NOT pre-create `docs/stage8/`+ directories until explicitly initiated).
4. **Active Feature Contracts**: `specs/<###-feature>/` (`spec.md`, `plan.md`, `research.md`, `data-model.md`, `contracts/`, `tasks.md`).

## 2. Pre-Task Investigation & Anti-Monolith Sizing (NON-NEGOTIABLE)

- **Investigate Before Deciding**: Always inspect upstream libraries (`codeberg.org/TauCeti/mangle-go`, `dapr/go-sdk`, `modelcontextprotocol/go-sdk`, `go-chi/chi/v5`, `spf13/cobra`, `golang.org/x/tools`) via `go doc` or `golang-gopls` before scoping a spec or writing code so existing library capabilities are used directly rather than re-invented.
- **Reject Oversized Slices (`slice-sizing` `SWU <= 12`)**: Refuse monolithic specs, plans, or tasks that bundle two Actors, mix TLA+ model changes with broad server/CLI wiring, or exceed `SWU = 12`. Split any `SWU > 12` scope before running `/speckit-specify` or writing code.

## 3. Directory, Packaging & L3 Ordering Rules (NON-NEGOTIABLE)

- **`cmd/` Contains ONLY `cmd/erya`**: `cmd/erya` is the sole user-facing shippable binary (`erya server`, `erya mcp stdio`, `erya events watch`, and domain subcommands).
- **Internal Tooling Lives Under `tools/`**: Developer-only tools (`tools/specgen`, `tools/hookspurity`, `tools/tla/tla2tools.jar`) MUST live under `tools/` and be invoked via `go run ./tools/...` or `go test`, never placed under `cmd/`.
- **`sofa` Dependency Boundary**: `erya` owns its independent Actors (`SpaceActor`, `SpaceCatalogActor`, `EventJournalActor`) and its independent control plane. Never import `github.com/lonegunmanb/sofa/internal/...` or `github.com/lonegunmanb/sofa/cmd/...`; only the independent, decoupled `github.com/lonegunmanb/sofa/nib/...` package tree may be imported.
- **Strict L3 Delivery Order & 4-Surface Parity (API / CLI / WebUI / MCP)**:
  1. **REST + WebSocket API (`internal/server`)** — Completed in Stage 4; evolved to v2 + Wave B in Stage 6.
  2. **`erya` CLI (`cmd/erya` + `internal/cli`)** — Completed in Stage 5; kept 1:1 in sync with every Stage 6 API addition (`038`, `041`–`043`, `045`).
  3. **Embedded WebUI (`web/` -> `internal/webui` `go:embed`) — Completed in Stage 6 Wave C (`046`–`051`)**: Upgraded in Stage 7 (`069`–`071`, `076`, `083`–`084`) with CodeMirror 6 `@codemirror/collab`, Live Preview Markdown rendering with 12 interactive Erya primitive capsules (code-fence exempt + raw toggle), read-only live state machine SVG, 4-axis diagnostics, transient Awareness (zero Agent chat/buttons), global `+ 新建词条` 5-`ObjectKind` modal, `🔑 委托凭据` drawer, bi-temporal replay bar, and `new-03` 5-`ObjectKind` UML/Lightning shapes (preserving 100% of `new-03` zero-crossing straight-edge drag & infinite expansion).
  4. **MCP Server + SEP-3415 Events (`internal/mcpserver` + `erya mcp stdio`)** — Active in Stage 7 Wave D (`067`–`068`), exposing the unified Stage 6 v2 + Stage 7 Wave B REST contract 1:1 alongside the 5 collaborative draft/publish Tools, `focus_ref` Awareness, and MCP `2026-07-28` `subscriptions/listen`.

## 4. Spec-Driven Development (GitHub Spec Kit)

- **No Spec, No Code**: Never write or modify production Go (or future Vue) code without an active feature specification and plan under `specs/<###-feature>/`.
- **Workspace Skills** (`.agents/skills/`):
  - `speckit-constitution`, `speckit-specify`, `speckit-clarify`, `speckit-plan`, `speckit-tasks`, `speckit-analyze`, `speckit-implement`, `speckit-converge`
  - `slice-sizing` — SWU quantitative effort estimation & split-gating
  - `adversarial-testing` — Red-First TDD & 5-axis epistemic counterexample matrix
  - `golang-gopls`, `golang-refactoring`, `golang-cli`, `golang-spf13-cobra`, `golang-spf13-viper`
- **Tooling Paths (Windows)**:
  - Specify CLI: `C:\Users\hezijie\.local\bin\specify.exe`
  - Helper scripts: `.specify/scripts/powershell/*.ps1`

## 5. Mandatory TDD, Adversarial Matrix, Global Quality Gate & Formal TLC Verification

- **Global Quality Gatekeeper (`go run ./scripts/check-go-quality.go`)**:
  - Every slice MUST pass `go run ./scripts/check-go-quality.go` before completion or commit.
  - This cross-platform Go gatekeeper runs LF-normalized `gofmt`, `go vet`, **`golangci-lint`** (`.golangci.yml`), `tools/hookspurity` (once Slice `001` lands), **`golang.org/x/tools/cmd/deadcode`** (`-test -json ./...`, failing closed on any unreachable function outside AST DSL markers), the **full Go test suite** (`go test -count=1 ./...` with `-race` auto-enabled whenever a CGO C compiler is present, plus `-tags=with_tla`), and **on-demand TLA+ proofs** (`scripts/verify-tla.go` using `proofs.lock.json` whenever formal specs/toolchain changed or `proofs.lock.json` is absent).
- **Red → Green → Refactor + Adversarial Matrix**: Every slice MUST write failing tests first and include a consolidated `Test<Feature>_Adversarial` table covering applicable axes from `.agents/skills/adversarial-testing/SKILL.md`.
- **Two-Tier Test Strategy & Test-Pyramid Discipline**:
  - **Tier 1 — Fast Deterministic Tests (`go test -race -count=1 ./...`)**: Zero external processes/network/containers; exercises `internal/domain` and generated Actors on `MemHarness` + `NewTurnLockedInvoker`.
  - **Complexity / `O(1)` / Combinatorial-Matrix Tests**: Tests proving `O(1)` fanout, bounded reads, budget exhaustion, or large combinatorial matrices MUST use lightweight in-memory mock/spy seams with explicit read/row/payload counters (and place large-scale throughput measurements in `Benchmark*`). Reserve full-stack SQLite/Actor fixtures (`wikiFixture` / `MemCluster`) for 1–2 crisp small-dataset E2E wiring smoke tests per boundary, and split or `t.Parallel()` independent subtests so no single `Test*` accumulates serial setup cost.
  - **Tier 2 — Real-Dependency Integration Tests (`//go:build integration`)**: Exercises real `daprhost` (`scheduler + daprd`), SQLite/PostgreSQL stores, HTTP/WS/MCP wire streams, and `erya` CLI pipes.
- **Model-First TLA+ & `proofs.lock.json` Cache Discipline**:
  - Every timing/concurrency Actor protocol MUST be defined in `contracts/actors/*_spec.go` and verified via `tools/specgen` + containerized TLC before merge.
  - Rely on `verification/tla/generated/proofs.lock.json` LF-normalized SHA-256 caching so unchanged models skip TLC in 0s; **NEVER pass `--force` by default** unless explicitly requested.

## 6. WebUI Container Development Notes

- **Shared npm cache**: When running repeated WebUI tasks (`npm ci`, `npm run typecheck`, `npm run test`, `npm run build:check`) in containers, mount a persistent host npm cache and point `NPM_CONFIG_CACHE` at it (for example, `NPM_CONFIG_CACHE=/host/npm-cache npm ci` from `web/`) so dependencies are not re-downloaded on every container run.
- **Non-mutating build check**: Run `npm run build:check` from `web/` to validate a full Vite production build in a temporary directory under `os.tmpdir()` without modifying Git-tracked `internal/webui/dist/index.html`; run `npm run build` only when intentionally updating the embedded WebUI bundle.
