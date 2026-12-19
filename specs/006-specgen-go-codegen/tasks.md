# Tasks: 006-specgen-go-codegen

- [x] T001 Add canonical fixture `tools/specgen/testdata/worker_ticket_spec.go`.
- [x] T002 Implement `GenerateGo` + domain/effects interface renderer in `tools/specgen/gen_go.go`.
- [x] T003 Implement actor renderer with stage/cut/singleflight/reminder/wake translation.
- [x] T004 Implement CLI at `tools/specgen/cmd/specgen/main.go` with `--spec`, `--go-out`, `--check`, reserved 008 flags.
- [x] T005 Add compile/run e2e test on `MemHarness + InMemoryBus`.
- [x] T006 Add reminder + ack retry e2e test via `FireReminder`.
- [x] T007 Add consolidated `TestGenGo_Adversarial` (BranchRequire, undeclared outcome, stage-2 FailNextSave, CLI drift).
- [x] T008 Run gofmt, `go test -race -count=1 ./tools/specgen/...`, `golangci-lint run ./tools/specgen/...`.
- [x] T009 Write `/.sofa/artifacts/summary.md` with Production Wiring and Rerun/Compat tests.
