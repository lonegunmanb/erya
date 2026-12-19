# Implementation Plan: 006-specgen-go-codegen

**Branch**: `006-specgen-go-codegen` | **Spec**: `specs/006-specgen-go-codegen/spec.md`

## Technical Context

- Language/Version: Go (module `github.com/lonegunmanb/erya`)
- Primary dependencies: internal `actorrt`, `protocol`, `relay`; external `github.com/dapr/go-sdk/actor`
- Existing parser/IR: `tools/specgen/ir.go`, `parser.go`, `validate.go` (Slice 005, unchanged)

## File Inventory (strictly scoped)

1. `tools/specgen/testdata/worker_ticket_spec.go` - canonical WorkerTicket fixture.
2. `tools/specgen/gen_go.go` - `GoGeneratedHeader`, `GoIfaceFileName`, `GoGenOptions`, `GenerateGo`,
   interface/actor renderers and expression/statement translators.
3. `tools/specgen/cmd/specgen/main.go` - CLI `--spec`, `--go-out`, `--check` (+ reserved 008 flags).
4. `tools/specgen/gen_go_test.go` - `MemHarness + InMemoryBus` e2e, reminder/ack retry e2e, and
   consolidated `TestGenGo_Adversarial`.

## Generation Design

- Assemble file body, detect package selectors via `go/parser`, emit only referenced imports
  (sorted stdlib then external), and run `go/format.Source`.
- `domain_iface.gen.go`: enums -> Ctrl struct + default/repair/clone -> StructTypes -> `default<Domain>`
  zero helper -> synthesized Domain interface -> Effects interface with leading `ctx`.
- `<snake>_actor.gen.go`: struct (runtime, logic, optional effects, turn mutex, singleflight state,
  wake-loop state), compile assertions, constructor, builtins, query and mutation actions,
  `DispatchReminder`, `ReminderCall`, wake loop.
- Deterministic order: enum/field/action order, sorted composite literal fields, sorted file writes.

## Test Strategy

- Temp package under `tools/specgen` (module-internal so `internal/...` imports resolve) with
  generated files, a stub `TicketDomain`, and scenario tests; run via `go test` subprocess.
- Invoker routes `WorkerTicketActor` methods through `MemHarness.GetOrActivate` (JSON marshal) and
  `EventJournalActor/AppendEvent` to a controllable stub returning `{"accepted":true}` or an error.
- Channel synchronization with deadlines; no `time.Sleep`. Cleanup closes bus and removes temp dirs.
- Adversarial cases: BranchRequire violation with no state pollution; `"BOGUS"` outcome ->
  `ErrUndeclaredOutcome`; stage-2 `FailNextSave` injected from reminder registration preserves stage-1
  state and discards stage-2 dirty state; CLI `--check` drift returns 0 then non-zero after 1-byte edit.
