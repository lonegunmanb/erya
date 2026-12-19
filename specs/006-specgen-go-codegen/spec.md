# Feature Specification: 006-specgen-go-codegen

**Feature Branch**: `006-specgen-go-codegen`
**Status**: Draft
**Input**: Stage 1 Slice 006 (`docs/stage1/006-specgen-go-codegen.md`)

## User Scenarios & Testing

### US1 - Generate deterministic, formatted Go actor code from validated IR
`GenerateGo(ir, opts)` renders `domain_iface.gen.go` and `<snake>_actor.gen.go` from the validated
`ActorSpecIR`, applying `GoGeneratedHeader`, deterministic ordering, and `go/format.Source`.

### US2 - Generated actor runs on real `actorrt.MemHarness` and `relay.InMemoryBus`
The generated `WorkerTicketActor` compiles, drives `Submit -> WakeSelf -> Dispatch -> Effects ->
Emit Outbox -> InMemoryBus delivery -> AckOutbox clear -> GetState`, and persists state through the
real runtime.

### US3 - Reminder and ack retry semantics
A first outbox delivery failure keeps the head item and registers `AckReminderName`; firing the
reminder through `MemHarness.FireReminder` re-sends and clears the outbox and unregisters the reminder.

### US4 - `specgen` CLI with drift check
`tools/specgen/cmd/specgen` supports `--spec`, `--go-out`, and `--check` (exit 0 when generated files
match, non-zero on any drift). `--tla-out` and `--verify` are reserved for Slice 008.

## Requirements

- **FR-001**: Export `GoGeneratedHeader`, `GoIfaceFileName`, `GoGenOptions`, and
  `GenerateGo(ir *ActorSpecIR, opts GoGenOptions) (map[string][]byte, error)` in package `specgen`.
- **FR-002**: `GenerateGo` returns exactly `domain_iface.gen.go` and `<snake>_actor.gen.go`
  (`SpaceCatalogActor` -> `space_catalog_actor.gen.go`), each starting with `GoGeneratedHeader` and
  formatted by `go/format.Source`.
- **FR-003**: `domain_iface.gen.go` emits enums, `<CtrlType>` struct, `default<CtrlType>`,
  `repair<CtrlType>`, `clone<CtrlType>` (`slices.Clone`/`maps.Clone`), verbatim `StructTypes`,
  production `<DomainIface>` synthesized from actions, and production `<EffectsIface>` with leading
  `ctx context.Context`.
- **FR-004**: `<snake>_actor.gen.go` emits the actor struct, compile assertions for
  `actor.ServerContext`/`actor.ReminderCallee`, constructor, `Type`, `AckOutbox`, `DispatchReminder`,
  `ReminderCall`, `flushOutbox`, action methods, stage/cut translation, `SingleFlight` shell, wake loop
  fallback, and deterministic ordered rendering.
- **FR-005**: Stage 0 locks `turnMu` and loads the persisted envelope; scalar reads use `prevCtrl`,
  container mutations use `nextCtrl` and set `dirty`; `Require` returns `actorrt.ErrGuardRejected`;
  domain switches validate all `BranchRequire` predicates (`actorrt.ErrBranchContractViolation`) and
  fail closed on unexpected outcomes (`actorrt.ErrUndeclaredOutcome`).
- **FR-006**: Stage cuts save when dirty, unlock, execute effects/wake/reminder actions outside the
  lock, and re-lock/reload before the next stage; `Return`/`CutEndOfTurn` saves, unlocks, flushes the
  outbox, and returns response pointers (`DomainResp` uses `lastDomResp` or `&<Resp>{}`).
- **FR-007**: CLI lives only at `tools/specgen/cmd/specgen`; no top-level `cmd/` additions and zero
  `sofa` imports.
- **FR-008**: Tests cover compile/run e2e, reminder/ack retry e2e, and consolidated
  `TestGenGo_Adversarial`.

## Success Criteria

- `go test -race -count=1 ./tools/specgen/...` and `golangci-lint run ./tools/specgen/...` pass.
- Generated output is deterministic with no map-order jitter.
