package specgen_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/tools/specgen"
)

func tlaTestLoadFixture(t *testing.T) *specgen.ActorSpecIR {
	t.Helper()
	ir, err := specgen.LoadAndValidate(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		t.Fatalf("LoadAndValidate fixture: %v", err)
	}
	return ir
}

func tlaTestBuildCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "specgen")
	if code, _, stderr := runCommand(t, ".", "go", "build", "-o", bin, "./cmd/specgen"); code != 0 {
		t.Fatalf("build specgen CLI failed (%d): %s", code, stderr)
	}
	return bin
}

func TestGenerateTLA_RendersWorkerTicketModel(t *testing.T) {
	t.Parallel()
	ir := tlaTestLoadFixture(t)
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	tla := string(tlaBytes)
	cfg := string(cfgBytes)

	for _, want := range []string{
		"---- MODULE WorkerTicket ----",
		"EXTENDS Naturals, Sequences, FiniteSets, TLC",
		"phase",
		"in_flight",
		"queue",
		"outbox",
		"network",
		"reminders",
		"sf_Submit_pc",
		"sf_Dispatch_pc",
		"sf_wake_Dispatch",
		"ReminderNames",
		"Init ==",
		"Next ==",
		"Spec ==",
		"TypeOK ==",
		"NoIdleWithInFlight ==",
		"QueuedTicketEventuallyDrains ==",
		"~>",
		"AllInternalIdle ==",
		"QuiescentIdle ==",
		"Len(queue) < MaxQueue",
		"Len(outbox) + 1 <= MaxOutbox",
		"[boundary |->",
		"target_actor |->",
		"target_id |->",
		"target_method |->",
		"payload |->",
		"WF_vars(AckHeadOutbox)",
		"WF_vars(SettleNetworkMsg)",
		"FireReminder_ticket_poll",
	} {
		if !strings.Contains(tla, want) {
			t.Errorf("generated .tla missing %q", want)
		}
	}
	for _, unwanted := range []string{
		"GetState",
		"qf_Submit_GetState",
		"sf_wake_Submit",
		"next_outbox_seq",
		"NextOutboxSeq",
		"WF_vars(RetryHeadOutbox)",
		"CONSTRAINT",
	} {
		if strings.Contains(tla, unwanted) {
			t.Errorf("generated .tla unexpectedly contains %q", unwanted)
		}
	}

	wantCfg := "SPECIFICATION Spec\n" +
		"INVARIANT TypeOK\n" +
		"INVARIANT NoIdleWithInFlight\n" +
		"PROPERTY QueuedTicketEventuallyDrains\n"
	if cfg != wantCfg {
		t.Fatalf("unexpected .cfg:\n%s\nwant:\n%s", cfg, wantCfg)
	}
	if strings.Contains(cfg, "CONSTRAINT") {
		t.Fatal("generated .cfg must never contain CONSTRAINT")
	}

	tlaAgain, cfgAgain, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("second GenerateTLA: %v", err)
	}
	if !bytes.Equal(tlaBytes, tlaAgain) || !bytes.Equal(cfgBytes, cfgAgain) {
		t.Fatal("GenerateTLA must be byte-deterministic")
	}
}

func TestGenerateTLA_RequestFieldsAreInputsNotState(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	withNote := strings.Replace(string(src),
		`TicketID string //tla:set_of=Tickets`,
		"TicketID string //tla:set_of=Tickets\n\tNote     string", 1)
	if withNote == string(src) {
		t.Fatal("failed to add unreferenced rich request field to fixture copy")
	}
	dir, err := os.MkdirTemp(".", ".request-fields-spec-*")
	if err != nil {
		t.Fatalf("create temp spec dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	specPath := filepath.Join(dir, "request_fields_spec.go")
	if err := os.WriteFile(specPath, []byte(withNote), 0o644); err != nil {
		t.Fatalf("write temp spec: %v", err)
	}
	ir, err := specgen.LoadAndValidate(specPath)
	if err != nil {
		t.Fatalf("LoadAndValidate temp spec: %v", err)
	}
	tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	tla := string(tlaBytes)

	if !strings.Contains(tla, `v_sf_Submit_ticket_id \in {"t1", "t2"}`) {
		t.Error("referenced request field must remain a bounded action input")
	}
	if !strings.Contains(tla, `v_sf_Submit_note \in {"__unused__"}`) {
		t.Error("unreferenced rich request field must collapse to an opaque singleton domain")
	}
	for _, line := range strings.Split(tla, "\n") {
		if strings.HasPrefix(line, "VARIABLES ") && (strings.Contains(line, "sf_Submit_ticket_id") || strings.Contains(line, "sf_Submit_note")) {
			t.Fatalf("request fields must not be persisted TLA state variables: %s", line)
		}
	}
	for _, forbidden := range []string{"UNCHANGED sf_Submit_ticket_id", "UNCHANGED sf_Submit_note", "sf_Submit_ticket_id'", "sf_Submit_note'"} {
		if strings.Contains(tla, forbidden) {
			t.Errorf("request field must not be updated as persisted state: found %q", forbidden)
		}
	}
}

func TestGenerateTLA_StagedRequestFieldIsPersistedState(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	staged := strings.Replace(string(src),
		`s.WakeSelf("Dispatch", "ticket_queued")`,
		`s.ScheduleReminder("ticket-poll", 5*time.Second)
	s.Require(s.ctrl.InFlight != req.TicketID)
	s.WakeSelf("Dispatch", "ticket_queued")`, 1)
	if staged == string(src) {
		t.Fatal("failed to stage Submit fixture")
	}
	dir, err := os.MkdirTemp(".", ".staged-spec-*")
	if err != nil {
		t.Fatalf("create temp spec dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	specPath := filepath.Join(dir, "staged_spec.go")
	if err := os.WriteFile(specPath, []byte(staged), 0o644); err != nil {
		t.Fatalf("write staged spec: %v", err)
	}
	ir, err := specgen.LoadAndValidate(specPath)
	if err != nil {
		t.Fatalf("LoadAndValidate staged spec: %v", err)
	}
	if _, err := specgen.GenerateGo(ir, specgen.GoGenOptions{Package: "workerticket"}); err != nil {
		t.Fatalf("GenerateGo staged spec: %v", err)
	}
	tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA staged spec: %v", err)
	}
	tla := string(tlaBytes)
	var variables string
	for _, line := range strings.Split(tla, "\n") {
		if strings.HasPrefix(line, "VARIABLES ") {
			variables = line
			break
		}
	}
	if !strings.Contains(variables, "sf_Submit_ticket_id") {
		t.Fatalf("staged request field must be a TLA variable, got %q", variables)
	}
	stageStart := strings.Index(tla, "Submit_Stage1 ==")
	if stageStart < 0 {
		t.Fatal("missing Submit_Stage1")
	}
	stageEnd := strings.Index(tla[stageStart:], "\n\n")
	if stageEnd < 0 {
		stageEnd = len(tla) - stageStart
	}
	stage1 := tla[stageStart : stageStart+stageEnd]
	if !strings.Contains(stage1, "sf_Submit_ticket_id") {
		t.Fatalf("Submit_Stage1 must reference persisted request field:\n%s", stage1)
	}
	if err := os.WriteFile(filepath.Join(dir, "WorkerTicket.tla"), tlaBytes, 0o644); err != nil {
		t.Fatalf("write staged tla: %v", err)
	}
	jar, err := filepath.Abs(filepath.Join("..", "tla", "tla2tools.jar"))
	if err != nil {
		t.Fatalf("resolve tla2tools.jar: %v", err)
	}
	cmd := exec.Command("java", "-Djava.io.tmpdir="+t.TempDir(), "-cp", jar, "tla2sany.SANY", "WorkerTicket.tla")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SANY rejected staged model: %v\n%s", err, out)
	}
}

func TestGenerateTLA_DurableReminderDeadlineSemantics(t *testing.T) {
	t.Parallel()
	actionBlock := func(t *testing.T, model, header string) string {
		t.Helper()
		start := strings.Index(model, header)
		if start < 0 {
			t.Fatalf("generated model missing %s operator", header)
		}
		rest := model[start:]
		if end := strings.Index(rest, "\n\n"); end >= 0 {
			return rest[:end]
		}
		return rest
	}
	requireDeadlineModel := func(t *testing.T, model, action, reminder, deadline string) {
		t.Helper()
		variables := ""
		for _, line := range strings.Split(model, "\n") {
			if strings.HasPrefix(line, "VARIABLES ") {
				variables = line
				break
			}
		}
		if !strings.Contains(variables, deadline) {
			t.Fatalf("VARIABLES must track persisted deadline %s, got %q", deadline, variables)
		}
		initBlock := actionBlock(t, model, "Init ==")
		if !strings.Contains(initBlock, `deadline = "none"`) && !strings.Contains(initBlock, deadline+` = "none"`) {
			t.Fatalf("Init must initialize %s to none:\n%s", deadline, initBlock)
		}
		typeOK := actionBlock(t, model, "TypeOK ==")
		if !strings.Contains(typeOK, `deadline \in {"armed", "expired", "none"}`) && !strings.Contains(typeOK, deadline+` \in {"armed", "expired", "none"}`) {
			t.Fatalf("TypeOK must bound %s to armed/expired/none:\n%s", deadline, typeOK)
		}
		preserve := "(" + deadline + `' = (IF (` + deadline + ` = "none") THEN "armed" ELSE ` + deadline + "))"
		if !strings.Contains(model, preserve) {
			t.Errorf("scheduling must arm only a fresh deadline and preserve an armed one, missing %q", preserve)
		}
		if strings.Contains(model, "("+deadline+`' = "armed")`) {
			t.Errorf("scheduling must not unconditionally renew %s", deadline)
		}
		block := actionBlock(t, model, action)
		if !strings.Contains(block, "(reminders' = reminders)") {
			t.Errorf("%s must model a failed/missing reminder registration branch without adding reminders:\n%s", action, block)
		}
		if !strings.Contains(block, `(reminders' = ((reminders) \cup {"`+reminder+`"}))`) {
			t.Errorf("%s must model successful reminder registration:\n%s", action, block)
		}
		fire := actionBlock(t, model, "FireReminder_"+strings.ReplaceAll(reminder, "-", "_")+" ==")
		if !strings.Contains(fire, "("+deadline+` = "expired")`) {
			t.Errorf("FireReminder must require an expired deadline:\n%s", fire)
		}
		for _, op := range []string{"ElapseReminder_", "RearmReminder_", "ReconcileExpiredReminder_"} {
			name := op + strings.ReplaceAll(reminder, "-", "_")
			if !strings.Contains(model, name) {
				t.Errorf("generated model missing %s action", name)
			}
			if !strings.Contains(model, "WF_vars("+name+")") {
				t.Errorf("generated model missing weak fairness for %s", name)
			}
		}
	}

	fixture := tlaTestLoadFixture(t)
	fixtureTLA, _, err := specgen.GenerateTLA(fixture, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA fixture: %v", err)
	}
	fixtureModel := string(fixtureTLA)
	requireDeadlineModel(t, fixtureModel, "Dispatch_Entry ==", "ticket-poll", "deadline_ticket_poll")
	if !strings.Contains(fixtureModel, `(deadline_ticket_poll' = "none")`) {
		t.Error("canceling ticket-poll must clear its persisted deadline")
	}
	sanyCheckModel(t, "WorkerTicket.tla", fixtureTLA)
}

func TestGenerateTLA_DroppedWakeRetryModel(t *testing.T) {
	t.Parallel()
	actionBlock := func(t *testing.T, model, header string) string {
		t.Helper()
		start := strings.Index(model, header)
		if start < 0 {
			t.Fatalf("generated model missing %s", header)
		}
		rest := model[start:]
		if end := strings.Index(rest, "\n\n"); end >= 0 {
			return rest[:end]
		}
		return rest
	}

	t.Run("reminder alone cannot arm wake entry and drops recover through strong fairness", func(t *testing.T) {
		ir := tlaTestLoadFixture(t)
		tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
		if err != nil {
			t.Fatalf("GenerateTLA: %v", err)
		}
		model := string(tlaBytes)
		entry := actionBlock(t, model, "Dispatch_Entry ==")
		if !strings.Contains(entry, "(sf_wake_Dispatch = TRUE)") {
			t.Fatalf("Dispatch_Entry must require a delivered wake:\n%s", entry)
		}
		if strings.Contains(entry, `"ticket-poll" \in reminders`) {
			t.Fatalf("Dispatch_Entry must not accept reminder registration as wake delivery:\n%s", entry)
		}
		drop := actionBlock(t, model, "DropWake_Dispatch ==")
		if !strings.Contains(drop, "(sf_wake_Dispatch = TRUE)") ||
			!strings.Contains(drop, `(deadline_ticket_poll /= "none")`) ||
			!strings.Contains(drop, "(ENABLED Dispatch_Entry)") ||
			!strings.Contains(drop, "(sf_wake_Dispatch' = FALSE)") {
			t.Fatalf("DropWake_Dispatch must model a lost wake while a durable retry deadline exists:\n%s", drop)
		}
		if next := actionBlock(t, model, "Next =="); !strings.Contains(next, "\\/ DropWake_Dispatch") {
			t.Fatalf("Next must include DropWake_Dispatch:\n%s", next)
		}
		spec := actionBlock(t, model, "Spec ==")
		if !strings.Contains(spec, "SF_vars(Dispatch_Entry)") {
			t.Fatalf("wake-guarded Dispatch_Entry must use strong fairness:\n%s", spec)
		}
		if strings.Contains(spec, "WF_vars(Dispatch_Entry)") {
			t.Fatalf("wake-guarded Dispatch_Entry must not be only weakly fair:\n%s", spec)
		}
		if strings.Contains(model, "WF_vars(DropWake_Dispatch)") ||
			strings.Contains(model, "SF_vars(DropWake_Dispatch)") {
			t.Fatal("environment DropWake action must not be fair")
		}
	})

	t.Run("space host write is reachable during wake coalescing", func(t *testing.T) {
		ir, err := specgen.LoadAndValidate("../../contracts/actors/space/space_spec.go")
		if err != nil {
			t.Fatalf("LoadAndValidate space spec: %v", err)
		}
		tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
		if err != nil {
			t.Fatalf("GenerateTLA space: %v", err)
		}
		model := string(tlaBytes)
		rpc := actionBlock(t, model, "ApplyMutation_RPC ==")
		idx := strings.Index(rpc, "(projection_queue' = Append(projection_queue,")
		if idx < 0 {
			t.Fatalf("ApplyMutation_RPC missing projection enqueue branch:\n%s", rpc)
		}
		windowStart := idx - 700
		if windowStart < 0 {
			windowStart = 0
		}
		window := rpc[windowStart:idx]
		if strings.Contains(window, "sf_wake_DispatchProjection = FALSE") {
			t.Fatalf("host projection write must stay enabled while wake coalescing is pending:\n%s", rpc[windowStart:idx+200])
		}
		drop := actionBlock(t, model, "DropWake_DispatchProjection ==")
		if !strings.Contains(drop, `(deadline_space_proj_retry /= "none")`) ||
			!strings.Contains(drop, "(ENABLED DispatchProjection_Entry)") {
			t.Fatalf("drop wake must require the durable space-proj-retry deadline and enabled consumer:\n%s", drop)
		}
		if spec := actionBlock(t, model, "Spec =="); !strings.Contains(spec, "SF_vars(DispatchProjection_Entry)") {
			t.Fatalf("Space DispatchProjection_Entry must be strongly fair:\n%s", spec)
		}
	})
}

func TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "worker_ticket_spec.go"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	rpc := strings.Replace(string(src),
		"//erya:rpc trigger=wake reminder=ticket-poll",
		"//erya:rpc trigger=rpc reminder=ticket-poll", 1)
	if rpc == string(src) {
		t.Fatal("failed to convert reminder action to explicit RPC in fixture copy")
	}
	dir, err := os.MkdirTemp(".", ".reminder-rpc-spec-*")
	if err != nil {
		t.Fatalf("create temp spec dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	specPath := filepath.Join(dir, "reminder_rpc_spec.go")
	if err := os.WriteFile(specPath, []byte(rpc), 0o644); err != nil {
		t.Fatalf("write temp spec: %v", err)
	}
	ir, err := specgen.LoadAndValidate(specPath)
	if err != nil {
		t.Fatalf("LoadAndValidate temp spec: %v", err)
	}
	tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	tla := string(tlaBytes)
	start := strings.Index(tla, "Dispatch_RPC ==")
	if start < 0 {
		t.Fatal("generated model missing Dispatch_RPC")
	}
	rest := tla[start:]
	if end := strings.Index(rest, "\n\n"); end >= 0 {
		rest = rest[:end]
	}
	if !strings.Contains(rest, `(deadline_ticket_poll /= "expired")`) {
		t.Errorf("explicit reminder-bound RPC must be disabled after expiry:\n%s", rest)
	}
	sanyCheckModel(t, "WorkerTicket.tla", tlaBytes)
}

func sanyCheckModel(t *testing.T, name string, tlaBytes []byte) {
	t.Helper()
	dir, err := os.MkdirTemp(".", ".deadline-spec-*")
	if err != nil {
		t.Fatalf("create temp spec dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, name), tlaBytes, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	jar, err := filepath.Abs(filepath.Join("..", "tla", "tla2tools.jar"))
	if err != nil {
		t.Fatalf("resolve tla2tools.jar: %v", err)
	}
	cmd := exec.Command("java", "-Djava.io.tmpdir="+t.TempDir(), "-cp", jar, "tla2sany.SANY", name)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SANY rejected %s: %v\n%s", name, err, out)
	}
}

func TestGenerateTLA_CustomModuleName(t *testing.T) {
	t.Parallel()
	ir := tlaTestLoadFixture(t)
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{ModuleName: "CustomWorkerModel"})
	if err != nil {
		t.Fatalf("GenerateTLA custom module: %v", err)
	}
	if !strings.HasPrefix(string(tlaBytes), "---- MODULE CustomWorkerModel ----\n") {
		t.Fatalf("module header mismatch: %q", string(tlaBytes[:min(len(tlaBytes), 80)]))
	}
	if !strings.HasPrefix(string(cfgBytes), "SPECIFICATION Spec\n") {
		t.Fatalf("unexpected cfg: %q", string(cfgBytes))
	}
}

func TestCLI_TLAGenerateCheckAndVerifyFlags(t *testing.T) {
	t.Parallel()
	bin := tlaTestBuildCLI(t)
	specPath := filepath.Join("testdata", "worker_ticket_spec.go")
	outDir := t.TempDir()
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir); code != 0 {
		t.Fatalf("CLI --tla-out generate failed (%d): %s", code, stderr)
	}
	tlaPath := filepath.Join(outDir, "WorkerTicket.tla")
	cfgPath := filepath.Join(outDir, "WorkerTicket.cfg")
	if _, err := os.Stat(tlaPath); err != nil {
		t.Fatalf("CLI did not write .tla: %v", err)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("CLI did not write .cfg: %v", err)
	}
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir, "--check"); code != 0 {
		t.Fatalf("CLI TLA --check should pass (%d): %s", code, stderr)
	}

	raw, err := os.ReadFile(tlaPath)
	if err != nil {
		t.Fatalf("read generated .tla: %v", err)
	}
	mutated := append(append([]byte(nil), raw...), ' ')
	if err := os.WriteFile(tlaPath, mutated, 0o644); err != nil {
		t.Fatalf("tamper .tla: %v", err)
	}
	if code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir, "--check"); code == 0 {
		t.Fatal("CLI TLA --check should fail after single-byte .tla tamper")
	}
	after, err := os.ReadFile(tlaPath)
	if err != nil {
		t.Fatalf("read after failed --check: %v", err)
	}
	if !bytes.Equal(after, mutated) {
		t.Fatal("CLI --check must not rewrite drifted .tla")
	}

	if err := os.Remove(tlaPath); err != nil {
		t.Fatalf("remove .tla: %v", err)
	}
	if code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir, "--check"); code == 0 {
		t.Fatal("CLI TLA --check should fail when generated .tla is missing")
	}

	comboGoDir := t.TempDir()
	comboTLADir := t.TempDir()
	if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--go-out", comboGoDir, "--tla-out", comboTLADir); code != 0 {
		t.Fatalf("CLI combined --go-out/--tla-out failed (%d): %s", code, stderr)
	}
	for _, p := range []string{
		filepath.Join(comboGoDir, specgen.GoIfaceFileName),
		filepath.Join(comboTLADir, "WorkerTicket.tla"),
		filepath.Join(comboTLADir, "WorkerTicket.cfg"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("combined CLI generation missing %s: %v", p, err)
		}
	}
}

func TestGenTLA_Adversarial(t *testing.T) {
	t.Parallel()
	ir := tlaTestLoadFixture(t)
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA fixture: %v", err)
	}
	tla := string(tlaBytes)
	cfg := string(cfgBytes)
	bin := tlaTestBuildCLI(t)
	specPath := filepath.Join("testdata", "worker_ticket_spec.go")

	cases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "cfgHasZeroConstraintKeyword",
			run: func(t *testing.T) {
				if strings.Contains(cfg, "CONSTRAINT") {
					t.Fatalf("cfg contains forbidden CONSTRAINT:\n%s", cfg)
				}
			},
		},
		{
			name: "tlaHasNoUnboundedNextOutboxSeq",
			run: func(t *testing.T) {
				if strings.Contains(strings.ToLower(tla), "next_outbox_seq") {
					t.Fatal("tla contains forbidden unbounded next_outbox_seq")
				}
			},
		},
		{
			name: "queryActionExcludedFromNext",
			run: func(t *testing.T) {
				if strings.Contains(tla, "GetState") || strings.Contains(tla, "QueryState") {
					t.Fatal("read-only GetState query action must not appear in TLA model")
				}
			},
		},
		{
			name: "boundsAreGuardsNotCfgConstraints",
			run: func(t *testing.T) {
				if !strings.Contains(tla, "Len(queue) < MaxQueue") {
					t.Fatal("missing SeqAppend bound guard")
				}
				if !strings.Contains(tla, "Len(outbox) + 1 <= MaxOutbox") {
					t.Fatal("missing Emit outbox bound guard")
				}
				if strings.Contains(cfg, "CONSTRAINT") {
					t.Fatal("bounds must not be cfg CONSTRAINT")
				}
			},
		},
		{
			name: "singleByteTLATamperFailsCLICheck",
			run: func(t *testing.T) {
				outDir := t.TempDir()
				if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir); code != 0 {
					t.Fatalf("generate: %d %s", code, stderr)
				}
				tlaPath := filepath.Join(outDir, "WorkerTicket.tla")
				raw, err := os.ReadFile(tlaPath)
				if err != nil {
					t.Fatalf("read tla: %v", err)
				}
				if err := os.WriteFile(tlaPath, append(append([]byte(nil), raw...), ' '), 0o644); err != nil {
					t.Fatalf("tamper tla: %v", err)
				}
				code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir, "--check")
				if code == 0 {
					t.Fatal("CLI --check must reject single-byte .tla tamper")
				}
			},
		},
		{
			name: "cfgSingleByteTamperFailsCLICheck",
			run: func(t *testing.T) {
				outDir := t.TempDir()
				if code, _, stderr := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir); code != 0 {
					t.Fatalf("generate: %d %s", code, stderr)
				}
				cfgPath := filepath.Join(outDir, "WorkerTicket.cfg")
				raw, err := os.ReadFile(cfgPath)
				if err != nil {
					t.Fatalf("read cfg: %v", err)
				}
				if err := os.WriteFile(cfgPath, append(append([]byte(nil), raw...), '\n'), 0o644); err != nil {
					t.Fatalf("tamper cfg: %v", err)
				}
				code, _, _ := runCommand(t, ".", bin, "--spec", specPath, "--tla-out", outDir, "--check")
				if code == 0 {
					t.Fatal("CLI --check must reject single-byte .cfg tamper")
				}
			},
		},
		{
			name: "nilAndInvalidModuleNamesFailClosed",
			run: func(t *testing.T) {
				if _, _, err := specgen.GenerateTLA(nil, specgen.TLAGenOptions{ModuleName: "Valid"}); err == nil {
					t.Fatal("nil IR must fail")
				}
				bad := []specgen.TLAGenOptions{
					{ModuleName: "1Bad"},
					{ModuleName: "Bad-Module"},
					{ModuleName: "Bad Module"},
				}
				empty := *ir
				empty.SpecName = ""
				if _, _, err := specgen.GenerateTLA(&empty, specgen.TLAGenOptions{}); err == nil {
					t.Fatal("empty module name must fail")
				}
				for _, opt := range bad {
					if _, _, err := specgen.GenerateTLA(ir, opt); err == nil {
						t.Errorf("invalid module name %q must fail", opt.ModuleName)
					}
				}
			},
		},
		{
			name: "conditionalEmitCapacityIsPathSensitive",
			run: func(t *testing.T) {
				newEmit := func() specgen.StmtIR {
					idExpr := specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: "global"}
					payload := specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: "t1"}
					return specgen.StmtIR{
						Kind:         specgen.StmtEmit,
						EmitBoundary: "SPACE_TO_JOURNAL",
						EmitActor:    "EventJournalActor",
						EmitIDExpr:   &idExpr,
						EmitMethod:   "AppendEvent",
						EmitPayload:  []specgen.EmitKV{{Key: "ticket_id", Val: payload}},
					}
				}
				submitBlock := func(t *testing.T, model string) string {
					t.Helper()
					start := strings.Index(model, "Submit_RPC ==")
					if start < 0 {
						t.Fatal("generated model missing Submit_RPC operator")
					}
					rest := model[start:]
					if end := strings.Index(rest, "\n\n"); end >= 0 {
						return rest[:end]
					}
					return rest
				}

				branchIR := tlaTestLoadFixture(t)
				branchIR.Actions[0].Stages[0].Stmts = append(branchIR.Actions[0].Stages[0].Stmts, specgen.StmtIR{
					Kind:      specgen.StmtIf,
					Expr:      &specgen.ExprIR{Kind: specgen.ExprLitBool, BoolVal: true},
					ThenStmts: []specgen.StmtIR{newEmit()},
					ElseStmts: []specgen.StmtIR{newEmit()},
				})
				branchTLA, _, err := specgen.GenerateTLA(branchIR, specgen.TLAGenOptions{})
				if err != nil {
					t.Fatalf("GenerateTLA conditional emit: %v", err)
				}
				branchSubmit := submitBlock(t, string(branchTLA))
				if got := strings.Count(branchSubmit, "Len(outbox) + 1 <= MaxOutbox"); got != 2 {
					t.Fatalf("each conditional emit alternative must require one outbox slot, got %d occurrences in:\n%s", got, branchSubmit)
				}
				if strings.Contains(branchSubmit, "Len(outbox) + 2 <= MaxOutbox") {
					t.Fatalf("mutually exclusive emit branches must not be summed as two slots:\n%s", branchSubmit)
				}

				seqIR := tlaTestLoadFixture(t)
				seqIR.Actions[0].Stages[0].Stmts = append(seqIR.Actions[0].Stages[0].Stmts, newEmit(), newEmit())
				seqTLA, _, err := specgen.GenerateTLA(seqIR, specgen.TLAGenOptions{})
				if err != nil {
					t.Fatalf("GenerateTLA sequential emits: %v", err)
				}
				seqSubmit := submitBlock(t, string(seqTLA))
				if !strings.Contains(seqSubmit, "Len(outbox) + 2 <= MaxOutbox") {
					t.Fatalf("two sequential emits on one path must require two outbox slots:\n%s", seqSubmit)
				}
			},
		},
		{
			name: "fairnessExcludesRetryAndExternalRPC",
			run: func(t *testing.T) {
				if strings.Contains(tla, "WF_vars(RetryHeadOutbox)") {
					t.Fatal("RetryHeadOutbox must not be fair")
				}
				if strings.Contains(tla, "WF_vars(Submit_RPC)") {
					t.Fatal("external RPC entry must not be fair")
				}
				for _, fair := range []string{
					"WF_vars(AckHeadOutbox)",
					"WF_vars(SettleNetworkMsg)",
					"WF_vars(Submit_Stage1)",
					"WF_vars(Dispatch_Stage1)",
					"WF_vars(Dispatch_Stage2)",
					"WF_vars(Dispatch_Stage3)",
					"WF_vars(Dispatch_Stage4)",
					"SF_vars(Dispatch_Entry)",
					"WF_vars(FireReminder_ticket_poll)",
				} {
					if !strings.Contains(tla, fair) {
						t.Errorf("missing fairness %q", fair)
					}
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}

	if cfg != "SPECIFICATION Spec\nINVARIANT TypeOK\nINVARIANT NoIdleWithInFlight\nPROPERTY QueuedTicketEventuallyDrains\n" {
		t.Fatalf("unexpected cfg: %q", cfg)
	}
}
