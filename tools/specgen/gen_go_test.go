package specgen_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/tools/specgen"
)

const driverSource = `package workerticket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

type TicketDomain struct{}

type testLogic struct {
	decide func(req SubmitReq) SubmitOutcome
}

func (l *testLogic) DecideSubmit(ctrl TicketCtrl, dom TicketDomain, req SubmitReq) (TicketDomain, SubmitOutcome, *SubmitResp, error) {
	outcome := SubmitQueued
	if l.decide != nil {
		outcome = l.decide(req)
	}
	return dom, outcome, nil, nil
}

func (l *testLogic) QueryState(ctrl TicketCtrl, dom TicketDomain, req StateReq) (*StateResp, error) {
	return &StateResp{Phase: string(ctrl.Phase)}, nil
}

type testEffects struct {
	mu        sync.Mutex
	result    bool
	err       error
	calls     []string
	onExecute func(ticketID string)
}

func (e *testEffects) ExecuteTicket(ctx context.Context, ticketID string) (bool, error) {
	e.mu.Lock()
	e.calls = append(e.calls, ticketID)
	hook := e.onExecute
	result := e.result
	err := e.err
	e.mu.Unlock()
	if hook != nil {
		hook(ticketID)
	}
	return result, err
}

func (e *testEffects) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

func (e *testEffects) calledWith() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

type noopPublisher struct{}

func (noopPublisher) PublishOutbox(context.Context, protocol.OutboxEnvelope) error { return nil }
func (noopPublisher) PublishWake(context.Context, protocol.WakeEnvelope) error     { return nil }

type testInvoker struct {
	h             *actorrt.MemHarness[*WorkerTicketActor]
	mu            sync.Mutex
	failTarget    bool
	targetCalls   int
	payloads      []map[string]any
	targetStarted chan int
	ackDone       chan struct{}
}

func newTestInvoker() *testInvoker {
	return &testInvoker{
		targetStarted: make(chan int, 16),
		ackDone:       make(chan struct{}, 16),
	}
}

func (i *testInvoker) setFailTarget(fail bool) {
	i.mu.Lock()
	i.failTarget = fail
	i.mu.Unlock()
}

func (i *testInvoker) snapshot() (int, []map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]map[string]any, len(i.payloads))
	copy(out, i.payloads)
	return i.targetCalls, out
}

func (i *testInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error) {
	if actorType == "EventJournalActor" {
		return i.invokeTarget(method, jsonPayload)
	}
	if actorType != "WorkerTicketActor" {
		return nil, fmt.Errorf("unexpected actor type %s", actorType)
	}
	act := i.h.GetOrActivate(actorID)
	switch method {
	case "Submit":
		var req SubmitReq
		if err := json.Unmarshal(jsonPayload, &req); err != nil {
			return nil, err
		}
		resp, err := act.Submit(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(resp)
	case "Dispatch":
		var req DispatchReq
		if len(jsonPayload) > 0 {
			_ = json.Unmarshal(jsonPayload, &req)
		}
		resp, err := act.Dispatch(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(resp)
	case "GetState":
		var req StateReq
		if len(jsonPayload) > 0 {
			_ = json.Unmarshal(jsonPayload, &req)
		}
		resp, err := act.GetState(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(resp)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := json.Unmarshal(jsonPayload, &req); err != nil {
			return nil, err
		}
		resp, err := act.AckOutbox(ctx, &req)
		if err != nil {
			return nil, err
		}
		select {
		case i.ackDone <- struct{}{}:
		default:
		}
		return json.Marshal(resp)
	default:
		return nil, fmt.Errorf("unexpected WorkerTicketActor method %s", method)
	}
}

func (i *testInvoker) invokeTarget(method string, payload []byte) ([]byte, error) {
	if method != "AppendEvent" {
		return nil, fmt.Errorf("unexpected target method %s", method)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil, err
	}
	i.mu.Lock()
	i.targetCalls++
	call := i.targetCalls
	fail := i.failTarget
	i.payloads = append(i.payloads, body)
	i.mu.Unlock()
	select {
	case i.targetStarted <- call:
	default:
	}
	if fail {
		return nil, errors.New("simulated target network error")
	}
	return []byte("{\"accepted\":true}"), nil
}

func newBusEnv(t *testing.T, logic *testLogic, fx *testEffects) (*actorrt.MemHarness[*WorkerTicketActor], *testInvoker, *relay.InMemoryBus, *WorkerTicketActor) {
	t.Helper()
	inv := newTestInvoker()
	var h *actorrt.MemHarness[*WorkerTicketActor]
	var bus *relay.InMemoryBus
	h = actorrt.NewMemHarness(func() *WorkerTicketActor {
		cfg := actorrt.Config[TicketCtrl, TicketDomain]{}
		if h != nil {
			cfg.ReminderScheduler = h.Reminders()
		}
		if bus != nil {
			cfg.RelayPublisher = bus
		}
		return NewWorkerTicketActor(cfg, logic, fx)
	})
	inv.h = h
	bus = relay.NewInMemoryBus(inv, relay.BusOptions{DisableWakeWait: true})
	t.Cleanup(func() { _ = bus.Close() })
	act := h.GetOrActivate("w1")
	return h, inv, bus, act
}

func newIsolatedEnv(t *testing.T, logic *testLogic, fx *testEffects) (*actorrt.MemHarness[*WorkerTicketActor], *WorkerTicketActor) {
	t.Helper()
	var h *actorrt.MemHarness[*WorkerTicketActor]
	h = actorrt.NewMemHarness(func() *WorkerTicketActor {
		cfg := actorrt.Config[TicketCtrl, TicketDomain]{
			ReminderScheduler: h.Reminders(),
			RelayPublisher:    noopPublisher{},
		}
		return NewWorkerTicketActor(cfg, logic, fx)
	})
	return h, h.GetOrActivate("w1")
}

func waitTarget(t *testing.T, inv *testInvoker, want int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-inv.targetStarted:
			if got >= want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for target call %d", want)
		}
	}
}

func waitAck(t *testing.T, inv *testInvoker) {
	t.Helper()
	select {
	case <-inv.ackDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for AckOutbox")
	}
}

func loadCommitted(t *testing.T, h *actorrt.MemHarness[*WorkerTicketActor], id string) actorrt.PersistedEnvelope[TicketCtrl, TicketDomain] {
	t.Helper()
	var env actorrt.PersistedEnvelope[TicketCtrl, TicketDomain]
	if err := h.StateManager(id).Get(context.Background(), actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("load committed envelope: %v", err)
	}
	return env
}

func TestDriver_CompilesAndRunsOnMemHarness(t *testing.T) {
	ctx := context.Background()
	logic := &testLogic{}
	fx := &testEffects{result: true}
	h, inv, _, act := newBusEnv(t, logic, fx)
	resp, err := act.Submit(ctx, SubmitReq{TicketID: "t1"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if !resp.Accepted {
		t.Fatal("Submit should be accepted")
	}
	waitTarget(t, inv, 1)
	waitAck(t, inv)

	if calls := fx.calledWith(); len(calls) != 1 || calls[0] != "t1" {
		t.Fatalf("effects calls = %v, want [t1]", calls)
	}
	calls, payloads := inv.snapshot()
	if calls != 1 {
		t.Fatalf("target calls = %d, want 1", calls)
	}
	if got := payloads[0]["ticket_id"]; got != "t1" {
		t.Fatalf("payload ticket_id = %#v, want t1", got)
	}
	state, err := act.GetState(ctx, StateReq{})
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if state.Phase != "IDLE" {
		t.Fatalf("GetState phase = %q, want IDLE", state.Phase)
	}
	env := loadCommitted(t, h, "w1")
	if env.Control.Phase != PhaseIdle || env.Control.InFlight != "none" || len(env.Control.Queue) != 0 {
		t.Fatalf("committed control = %+v", env.Control)
	}
	if len(env.Outbox) != 0 {
		t.Fatalf("committed outbox len = %d, want 0", len(env.Outbox))
	}
	if h.Reminders().HasReminder("WorkerTicketActor", "w1", "ticket-poll") {
		t.Fatal("ticket-poll reminder should be cancelled")
	}
	if h.Reminders().HasReminder("WorkerTicketActor", "w1", "ticket-outbox-ack") {
		t.Fatal("ack reminder should be removed after clear")
	}
}

func TestDriver_ReminderAndAckRetryViaMemHarness(t *testing.T) {
	ctx := context.Background()
	logic := &testLogic{}
	fx := &testEffects{result: true}
	h, inv, _, act := newBusEnv(t, logic, fx)
	inv.setFailTarget(true)
	resp, err := act.Submit(ctx, SubmitReq{TicketID: "t1"})
	if err != nil || !resp.Accepted {
		t.Fatalf("Submit resp=%+v err=%v", resp, err)
	}
	waitTarget(t, inv, 1)
	waitAck(t, inv)
	env := loadCommitted(t, h, "w1")
	if len(env.Outbox) != 1 {
		t.Fatalf("outbox len = %d, want 1 after failed delivery", len(env.Outbox))
	}
	if !h.Reminders().HasReminder("WorkerTicketActor", "w1", "ticket-outbox-ack") {
		t.Fatal("ack reminder must be registered after retryable ack")
	}
	if h.Reminders().HasReminder("WorkerTicketActor", "w1", "ticket-poll") {
		t.Fatal("ticket-poll reminder should be cancelled")
	}
	inv.setFailTarget(false)
	if err := h.FireReminder("w1", "ticket-outbox-ack"); err != nil {
		t.Fatalf("FireReminder: %v", err)
	}
	waitTarget(t, inv, 2)
	waitAck(t, inv)
	env = loadCommitted(t, h, "w1")
	if len(env.Outbox) != 0 {
		t.Fatalf("outbox len = %d, want 0 after reminder retry", len(env.Outbox))
	}
	if h.Reminders().HasReminder("WorkerTicketActor", "w1", "ticket-outbox-ack") {
		t.Fatal("ack reminder should be removed after successful clear")
	}
	count, payloads := inv.snapshot()
	if count != 2 || len(payloads) != 2 {
		t.Fatalf("target calls=%d payloads=%d, want 2", count, len(payloads))
	}
	if fx.callCount() != 1 {
		t.Fatalf("effects calls = %d, want 1 (retry must not re-run effects)", fx.callCount())
	}
}

func TestDriver_Adversarial(t *testing.T) {
	t.Run("BranchRequireViolationDoesNotPolluteState", func(t *testing.T) {
		ctx := context.Background()
		logic := &testLogic{decide: func(req SubmitReq) SubmitOutcome { return SubmitQueued }}
		fx := &testEffects{result: true}
		h, act := newIsolatedEnv(t, logic, fx)
		sm := h.StateManager("w1")
		seed := actorrt.PersistedEnvelope[TicketCtrl, TicketDomain]{
			Control: TicketCtrl{Phase: PhaseIdle, InFlight: "t1"},
		}
		if err := sm.Set(ctx, actorrt.KeyActorEnvelope, seed); err != nil {
			t.Fatalf("seed Set: %v", err)
		}
		if err := sm.Save(ctx); err != nil {
			t.Fatalf("seed Save: %v", err)
		}
		before := sm.SaveCount()
		_, err := act.Submit(ctx, SubmitReq{TicketID: "none"})
		if !errors.Is(err, actorrt.ErrBranchContractViolation) {
			t.Fatalf("Submit err = %v, want ErrBranchContractViolation", err)
		}
		if sm.SaveCount() != before {
			t.Fatalf("SaveCount = %d, want unchanged %d", sm.SaveCount(), before)
		}
		env := loadCommitted(t, h, "w1")
		if env.Control.InFlight != "t1" || env.Control.Phase != PhaseIdle || len(env.Control.Queue) != 0 {
			t.Fatalf("committed state polluted: %+v", env.Control)
		}
	})

	t.Run("UndeclaredOutcomeFailsClosed", func(t *testing.T) {
		ctx := context.Background()
		logic := &testLogic{decide: func(req SubmitReq) SubmitOutcome { return SubmitOutcome("BOGUS") }}
		fx := &testEffects{result: true}
		h, act := newIsolatedEnv(t, logic, fx)
		sm := h.StateManager("w1")
		before := sm.SaveCount()
		_, err := act.Submit(ctx, SubmitReq{TicketID: "t1"})
		if !errors.Is(err, actorrt.ErrUndeclaredOutcome) {
			t.Fatalf("Submit err = %v, want ErrUndeclaredOutcome", err)
		}
		if sm.SaveCount() != before {
			t.Fatalf("SaveCount = %d, want unchanged %d", sm.SaveCount(), before)
		}
	})

	t.Run("Stage2FailNextSaveKeepsStage1AndFlushesDirty", func(t *testing.T) {
		ctx := context.Background()
		logic := &testLogic{decide: func(req SubmitReq) SubmitOutcome { return SubmitQueued }}
		fx := &testEffects{result: true}
		var h *actorrt.MemHarness[*WorkerTicketActor]
		fx.onExecute = func(string) {
			h.StateManager("w1").FailNextSave(errors.New("injected stage2 save failure"))
		}
		h, act := newIsolatedEnv(t, logic, fx)
		if _, err := act.Submit(ctx, SubmitReq{TicketID: "t1"}); err != nil {
			t.Fatalf("Submit: %v", err)
		}
		sm := h.StateManager("w1")
		afterSubmit := sm.SaveCount()
		if afterSubmit != 1 {
			t.Fatalf("SaveCount after Submit = %d, want 1", afterSubmit)
		}
		if _, err := act.Dispatch(ctx, DispatchReq{}); err == nil {
			t.Fatal("Dispatch should fail on injected stage2 save error")
		}
		if sm.SaveCount() != afterSubmit+1 {
			t.Fatalf("SaveCount after failed Dispatch = %d, want %d", sm.SaveCount(), afterSubmit+1)
		}
		env := loadCommitted(t, h, "w1")
		if env.Control.Phase != PhaseRunning || env.Control.InFlight != "t1" || len(env.Control.Queue) != 0 {
			t.Fatalf("stage1 state not preserved: %+v", env.Control)
		}
		if len(env.Outbox) != 0 {
			t.Fatalf("stage2 outbox leak: len=%d", len(env.Outbox))
		}
		state, err := act.GetState(ctx, StateReq{})
		if err != nil {
			t.Fatalf("GetState: %v", err)
		}
		if state.Phase != "RUNNING" {
			t.Fatalf("GetState phase = %q, want RUNNING", state.Phase)
		}
	})
}
`

var tempPkgDir string

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
	ir, err := specgen.LoadAndValidate(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "load fixture: %v\n", err)
		return 1
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate Go: %v\n", err)
		return 1
	}
	dir, err := mkTempGenDir("_tmpgen-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdtemp: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", name, err)
			return 1
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "driver_test.go"), []byte(driverSource), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write driver: %v\n", err)
		return 1
	}
	tempPkgDir = dir
	return m.Run()
}

func generateFixtureFiles(t *testing.T) map[string][]byte {
	t.Helper()
	ir, err := specgen.LoadAndValidate(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		t.Fatalf("GenerateGo: %v", err)
	}
	return files
}

func assertGeneratedHeaderAndFormat(t *testing.T, files map[string][]byte) {
	t.Helper()
	if len(files) != 2 {
		t.Fatalf("generated files = %d, want 2", len(files))
	}
	for _, name := range []string{specgen.GoIfaceFileName, "worker_ticket_actor.gen.go"} {
		data, ok := files[name]
		if !ok {
			t.Fatalf("missing generated file %s", name)
		}
		if !bytes.HasPrefix(data, []byte(specgen.GoGeneratedHeader)) {
			t.Fatalf("%s missing generated header", name)
		}
		formatted, err := format.Source(data)
		if err != nil {
			t.Fatalf("%s not valid Go: %v", name, err)
		}
		if !bytes.Equal(formatted, data) {
			t.Fatalf("%s is not gofmt formatted", name)
		}
	}
}

func assertAllGeneratedFormatted(t *testing.T, files map[string][]byte) {
	t.Helper()
	if len(files) != 2 {
		t.Fatalf("generated files = %d, want 2", len(files))
	}
	for name, data := range files {
		if !bytes.HasPrefix(data, []byte(specgen.GoGeneratedHeader)) {
			t.Fatalf("%s missing generated header", name)
		}
		formatted, err := format.Source(data)
		if err != nil {
			t.Fatalf("%s not valid Go: %v", name, err)
		}
		if !bytes.Equal(formatted, data) {
			t.Fatalf("%s is not gofmt formatted", name)
		}
	}
}

func findModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found")
		}
		dir = parent
	}
}

func initTempGoModule(dir string) error {
	modRoot, err := findModuleRoot()
	if err != nil {
		return err
	}
	rawMod, err := os.ReadFile(filepath.Join(modRoot, "go.mod"))
	if err != nil {
		return err
	}
	lines := strings.Split(string(rawMod), "\n")
	modPath := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "module ") {
			modPath = strings.TrimSpace(strings.TrimPrefix(trimmed, "module "))
			lines[i] = "module " + modPath + "/tools/specgen/tmpgen"
			break
		}
	}
	if modPath == "" {
		return errors.New("module directive not found in go.mod")
	}
	tempMod := strings.Join(lines, "\n") + fmt.Sprintf("\nrequire %s v0.0.0\n\nreplace %s => %q\n", modPath, modPath, modRoot)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(tempMod), 0o644); err != nil {
		return err
	}
	if rawSum, err := os.ReadFile(filepath.Join(modRoot, "go.sum")); err == nil {
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), rawSum, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func mkTempGenDir(prefix string) (string, error) {
	if dir, err := os.MkdirTemp(".", prefix); err == nil {
		return dir, nil
	}
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	if err := initTempGoModule(dir); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func compileGeneratedPackageCGO0(t *testing.T, files map[string][]byte) {
	t.Helper()
	dir, err := mkTempGenDir("_tmpcompile-")
	if err != nil {
		t.Fatalf("mkdtemp compile dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatalf("write generated %s: %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated package did not compile under CGO_ENABLED=0: %v\n%s", err, out)
	}
}

func runInnerGoTest(t *testing.T, runPattern string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-run", "^"+runPattern+"$", ".")
	cmd.Dir = tempPkgDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inner go test %s failed: %v\n%s", runPattern, err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+runPattern) {
		t.Fatalf("inner go test %s did not report PASS:\n%s", runPattern, out)
	}
}

func TestGenerateGo_CompilesAndRunsOnMemHarness(t *testing.T) {
	t.Parallel()
	files := generateFixtureFiles(t)
	assertGeneratedHeaderAndFormat(t, files)
	runInnerGoTest(t, "TestDriver_CompilesAndRunsOnMemHarness")
}

func TestGenerateGo_ReminderAndAckRetryViaMemHarness(t *testing.T) {
	t.Parallel()
	files := generateFixtureFiles(t)
	assertGeneratedHeaderAndFormat(t, files)
	runInnerGoTest(t, "TestDriver_ReminderAndAckRetryViaMemHarness")
}

func TestGenGo_Adversarial(t *testing.T) {
	t.Parallel()
	t.Run("generatorBoundaries", func(t *testing.T) {
		if _, err := specgen.GenerateGo(nil, specgen.GoGenOptions{}); err == nil {
			t.Fatal("GenerateGo(nil) should error")
		}
		ir := &specgen.ActorSpecIR{
			ActorType:   "SpaceCatalogActor",
			Package:     "space",
			CtrlType:    "SpaceCtrl",
			DomainType:  "SpaceDomain",
			DomainIface: "SpaceDomainLogic",
		}
		first, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
		if err != nil {
			t.Fatalf("GenerateGo minimal: %v", err)
		}
		if _, ok := first["space_catalog_actor.gen.go"]; !ok {
			t.Fatalf("missing snake_case actor file: keys=%v", mapKeys(first))
		}
		second, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
		if err != nil {
			t.Fatalf("GenerateGo again: %v", err)
		}
		if !sameFiles(first, second) {
			t.Fatal("GenerateGo output is not deterministic")
		}
		overridden, err := specgen.GenerateGo(ir, specgen.GoGenOptions{Package: "overridepkg"})
		if err != nil {
			t.Fatalf("GenerateGo override package: %v", err)
		}
		for name, data := range overridden {
			if !bytes.Contains(data, []byte("package overridepkg")) {
				t.Fatalf("%s did not honor package override", name)
			}
		}

		baseIR := func() *specgen.ActorSpecIR {
			return &specgen.ActorSpecIR{
				ActorType:   "MalformedActor",
				Package:     "space",
				CtrlType:    "SpaceCtrl",
				DomainType:  "SpaceDomain",
				DomainIface: "SpaceDomainLogic",
			}
		}
		cases := []struct {
			name string
			mut  func(*specgen.ActorSpecIR)
		}{
			{
				name: "missing response type",
				mut: func(ir *specgen.ActorSpecIR) {
					ir.Actions = []specgen.ActionIR{{Name: "Do", Stages: []specgen.StageIR{{Index: 0, Cut: specgen.CutEndOfTurn}}}}
				},
			},
			{
				name: "mutation action without stages",
				mut: func(ir *specgen.ActorSpecIR) {
					ir.Actions = []specgen.ActionIR{{Name: "Do", RespType: "DoResp"}}
				},
			},
			{
				name: "effects call without effects interface",
				mut: func(ir *specgen.ActorSpecIR) {
					ir.Actions = []specgen.ActionIR{{
						Name: "Do", RespType: "DoResp",
						Stages: []specgen.StageIR{{
							Index: 0,
							Cut:   specgen.CutEffectsCall,
							CutStmt: &specgen.StmtIR{
								Kind: specgen.StmtEffectsCall, EffectsMethod: "Run", LocalName: "_", ErrLocalName: "_",
							},
						}},
					}}
				},
			},
			{
				name: "domain switch with empty method",
				mut: func(ir *specgen.ActorSpecIR) {
					ir.Actions = []specgen.ActionIR{{
						Name: "Do", RespType: "DoResp",
						Stages: []specgen.StageIR{{
							Index: 0, Cut: specgen.CutEndOfTurn,
							Stmts: []specgen.StmtIR{{Kind: specgen.StmtDomainEvalSwitch}},
						}},
					}}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				bad := baseIR()
				tc.mut(bad)
				if _, err := specgen.GenerateGo(bad, specgen.GoGenOptions{}); err == nil {
					t.Fatalf("GenerateGo should reject %s", tc.name)
				}
			})
		}
	})

	t.Run("qcOverlayCompileMatrix", func(t *testing.T) {
		base := func() *specgen.ActorSpecIR {
			return &specgen.ActorSpecIR{
				Package:     "generated",
				ActorType:   "ExampleActor",
				CtrlType:    "ExampleCtrl",
				DomainType:  "ExampleDomain",
				DomainIface: "ExampleDomainLogic",
				StructTypes: []specgen.StructTypeIR{{GoDecl: "type ExampleDomain struct{}"}},
			}
		}
		withResp := func() *specgen.ActorSpecIR {
			ir := base()
			ir.StructTypes = append(ir.StructTypes, specgen.StructTypeIR{GoDecl: "type Resp struct{}"})
			return ir
		}
		sendStage := func(st specgen.StmtIR) []specgen.StageIR {
			return []specgen.StageIR{{
				Cut:   specgen.CutEndOfTurn,
				Stmts: []specgen.StmtIR{st},
			}}
		}
		literalTargetID := func() *specgen.ExprIR {
			return &specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: "target"}
		}
		cases := []struct {
			name               string
			build              func() *specgen.ActorSpecIR
			wantErr            bool
			wantIfaceSubstring string
			compile            bool
		}{
			{
				name: "empty_string_default",
				build: func() *specgen.ActorSpecIR {
					ir := base()
					ir.CtrlFields = []specgen.CtrlFieldIR{{
						Name: "Name", GoType: "string", Kind: specgen.FieldScalar, DefaultExpr: "empty",
					}}
					return ir
				},
				wantIfaceSubstring: `Name: ""`,
				compile:            true,
			},
			{
				name: "reserved_actor_method_collision",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Type", RespType: "Resp",
						Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}},
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "generated_local_collision",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Do", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtLocalVar, LocalName: "sm",
							Expr: &specgen.ExprIR{Kind: specgen.ExprLitInt, IntVal: 1},
						}),
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "duplicate_reminder_binding",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{
						{Name: "First", RespType: "Resp", ReminderName: "poll", Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}}},
						{Name: "Second", RespType: "Resp", ReminderName: "poll", Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}}},
					}
					return ir
				},
				wantErr: true,
			},
			{
				name: "ack_reminder_collision",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.AckReminderName = "poll"
					ir.Actions = []specgen.ActionIR{{
						Name: "Poll", RespType: "Resp", ReminderName: "poll",
						Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}},
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "query_reminder_ignored",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.StructTypes = append(ir.StructTypes, specgen.StructTypeIR{GoDecl: "type Req struct{}"})
					ir.Actions = []specgen.ActionIR{{
						Name: "Read", Query: true, ReminderName: "poll",
						ReqType: "Req", RespType: "Resp",
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "empty_emit_boundary",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Send", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtEmit, EmitBoundary: "", EmitActor: "TargetActor",
							EmitIDExpr: literalTargetID(), EmitMethod: "Handle",
						}),
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "duplicate_emit_key",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					val := specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: "v"}
					ir.Actions = []specgen.ActionIR{{
						Name: "Send", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtEmit, EmitBoundary: "SPACE_TO_JOURNAL", EmitActor: "TargetActor",
							EmitIDExpr: literalTargetID(), EmitMethod: "Handle",
							EmitPayload: []specgen.EmitKV{{Key: "k", Val: val}, {Key: "k", Val: val}},
						}),
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "empty_emit_target_metadata",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Send", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtEmit, EmitBoundary: "SPACE_TO_JOURNAL",
							EmitActor: "", EmitIDExpr: literalTargetID(), EmitMethod: "",
						}),
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "empty_emit_target_id",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Send", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtEmit, EmitBoundary: "SPACE_TO_JOURNAL",
							EmitActor: "TargetActor", EmitMethod: "Handle",
							EmitIDExpr: &specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: ""},
						}),
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "primitive_request_reminder",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Poll", RespType: "Resp", ReqType: "string", ReminderName: "poll",
						Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}},
					}}
					return ir
				},
				compile: true,
			},
			{
				name: "primitive_response",
				build: func() *specgen.ActorSpecIR {
					ir := base()
					ir.Actions = []specgen.ActionIR{{
						Name: "Do", RespType: "bool",
						Stages: []specgen.StageIR{{Cut: specgen.CutEndOfTurn}},
					}}
					return ir
				},
				wantErr: true,
			},
			{
				name: "unknown_emit_boundary",
				build: func() *specgen.ActorSpecIR {
					ir := withResp()
					ir.Actions = []specgen.ActionIR{{
						Name: "Send", RespType: "Resp",
						Stages: sendStage(specgen.StmtIR{
							Kind: specgen.StmtEmit, EmitBoundary: "BOGUS", EmitActor: "TargetActor",
							EmitIDExpr: literalTargetID(), EmitMethod: "Handle",
						}),
					}}
					return ir
				},
				wantErr: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				files, err := specgen.GenerateGo(tc.build(), specgen.GoGenOptions{})
				if tc.wantErr {
					if err == nil {
						t.Fatalf("GenerateGo should reject %s", tc.name)
					}
					return
				}
				if err != nil {
					t.Fatalf("GenerateGo(%s): %v", tc.name, err)
				}
				assertAllGeneratedFormatted(t, files)
				if tc.wantIfaceSubstring != "" {
					if !bytes.Contains(files[specgen.GoIfaceFileName], []byte(tc.wantIfaceSubstring)) {
						t.Fatalf("generated iface missing %q:\n%s", tc.wantIfaceSubstring, files[specgen.GoIfaceFileName])
					}
				}
				if tc.compile {
					compileGeneratedPackageCGO0(t, files)
				}
			})
		}
	})

	t.Run("generatedActorAdversarial", func(t *testing.T) {
		runInnerGoTest(t, "TestDriver_Adversarial")
	})

	t.Run("cliCheckDetectsDrift", testCLICheck)
}

func mapKeys(files map[string][]byte) []string {
	out := make([]string, 0, len(files))
	for name := range files {
		out = append(out, name)
	}
	return out
}

func sameFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, data := range a {
		if !bytes.Equal(data, b[name]) {
			return false
		}
	}
	return true
}

func runCommand(t *testing.T, dir, name string, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("command timed out: %s %v", name, args)
	}
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("run %s %v: %v", name, args, err)
	return -1, "", ""
}

func testCLICheck(t *testing.T) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "specgen")
	if code, _, stderr := runCommand(t, ".", "go", "build", "-o", bin, "./cmd/specgen"); code != 0 {
		t.Fatalf("build CLI failed (%d): %s", code, stderr)
	}
	outDir := t.TempDir()
	specPath := filepath.Join("testdata", "worker_ticket_spec.go")
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--go-out", outDir); code != 0 {
		t.Fatalf("CLI generate failed (%d): %s", code, stderr)
	}
	for _, name := range []string{specgen.GoIfaceFileName, "worker_ticket_actor.gen.go"} {
		if _, err := os.Stat(filepath.Join(outDir, name)); err != nil {
			t.Fatalf("CLI did not write %s: %v", name, err)
		}
	}
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--go-out", outDir, "--check"); code != 0 {
		t.Fatalf("CLI --check should pass before drift (%d): %s", code, stderr)
	}
	target := filepath.Join(outDir, "worker_ticket_actor.gen.go")
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read generated actor: %v", err)
	}
	mutated := append(append([]byte(nil), raw...), '\n')
	if err := os.WriteFile(target, mutated, 0o644); err != nil {
		t.Fatalf("mutate generated actor: %v", err)
	}
	if code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--go-out", outDir, "--check"); code == 0 {
		t.Fatal("CLI --check should fail after 1-byte drift")
	}
	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read after check: %v", err)
	}
	if !bytes.Equal(after, mutated) {
		t.Fatal("CLI --check must not rewrite drifted files")
	}
	if err := os.Remove(target); err != nil {
		t.Fatalf("remove generated actor: %v", err)
	}
	if code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--go-out", outDir, "--check"); code == 0 {
		t.Fatal("CLI --check should fail when a generated file is missing")
	}
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--go-out", outDir, "--tla-out", t.TempDir()); code != 0 {
		t.Fatalf("CLI should accept reserved --tla-out flag (%d): %s", code, stderr)
	}
}
