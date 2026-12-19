package specgen_test

import (
	"bytes"
	"os"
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

func TestGenerateTLA_CustomModuleName(t *testing.T) {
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
					"WF_vars(Dispatch_Entry)",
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
