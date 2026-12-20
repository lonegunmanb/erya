package specgen_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/tools/specgen"
)

const canonicalSpec = `package workerticket

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
)

//tla:bound name=Tickets set={"t1","t2"}
//tla:bound name=MaxQueue int=2
//tla:bound name=MaxOutbox int=2

type Phase string

const (
	PhaseIdle    Phase = "IDLE"
	PhaseRunning Phase = "RUNNING"
)

type SubmitOutcome string

const (
	SubmitQueued    SubmitOutcome = "QUEUED"
	SubmitDuplicate SubmitOutcome = "DUPLICATE"
)

type SubmitReq struct {
	TicketID string //tla:set_of=Tickets
}
type SubmitResp struct {
	Accepted bool
}
type DispatchReq struct{}
type DispatchResp struct {
	Dispatched bool
}
type StateReq struct{}
type StateResp struct {
	Phase string
}

type TicketCtrl struct {
	Phase    Phase    //erya:default="IDLE"
	InFlight string   //erya:default="none"
	Queue    []string //tla:seq //tla:bound=MaxQueue
}

type TicketDomainLogic interface {
	actorspec.Domain
	DecideSubmit(req SubmitReq) SubmitOutcome
	QueryState(req StateReq) StateResp
}

type TicketEffects interface {
	actorspec.Effects
	ExecuteTicket(ticketID string) (bool, error)
}

//erya:actor_spec name=WorkerTicket actor_type=WorkerTicketActor ctrl=TicketCtrl domain_state=TicketDomain boundary=SPACE_TO_JOURNAL ack_reminder=ticket-outbox-ack
type WorkerTicketSpec struct {
	actorspec.Ctx
	ctrl TicketCtrl
	dom  TicketDomainLogic
	fx   TicketEffects
}

//erya:rpc trigger=rpc
func (s *WorkerTicketSpec) Submit(req SubmitReq) SubmitResp {
	s.Require(!actorspec.SeqHas(s.ctrl.Queue, req.TicketID) && s.ctrl.InFlight != req.TicketID)
	switch actorspec.Eval(s.dom.DecideSubmit(req)) {
	case SubmitQueued:
		s.BranchRequire(req.TicketID != "none")
		s.ctrl.Queue = actorspec.SeqAppend(s.ctrl.Queue, req.TicketID)
	case SubmitDuplicate:
		return SubmitResp{Accepted: false}
	}
	s.WakeSelf("Dispatch", "ticket_queued")
	return SubmitResp{Accepted: true}
}

//erya:rpc trigger=wake reminder=ticket-poll
func (s *WorkerTicketSpec) Dispatch(req DispatchReq) DispatchResp {
	s.SingleFlight()
	s.Require(s.ctrl.Phase == PhaseIdle && s.ctrl.InFlight == "none" && actorspec.SeqLen(s.ctrl.Queue) > 0)
	head := actorspec.PinID(actorspec.SeqHead(s.ctrl.Queue))
	s.ctrl.Queue = actorspec.SeqTail(s.ctrl.Queue)
	s.ctrl.Phase = PhaseRunning
	s.ctrl.InFlight = head
	s.ScheduleReminder("ticket-poll", 5*time.Second)

	ok, err := s.fx.ExecuteTicket(head)

	s.Require(s.ctrl.Phase == PhaseRunning && s.ctrl.InFlight == head)
	if err == nil && ok {
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendEvent", "ticket_id", head)
	}
	s.ctrl.Phase = PhaseIdle
	s.ctrl.InFlight = "none"
	s.CancelReminder("ticket-poll")
	if actorspec.SeqLen(s.ctrl.Queue) > 0 {
		s.WakeSelf("Dispatch", "drain_next")
	}
	return DispatchResp{Dispatched: true}
}

//erya:rpc query=true
func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {
	return s.dom.QueryState(req)
}

//tla:invariant name=NoIdleWithInFlight
func (s *WorkerTicketSpec) InvNoIdleWithInFlight() bool {
	return actorspec.Implies(s.ctrl.Phase == PhaseIdle, s.ctrl.InFlight == "none")
}

//tla:liveness name=QueuedTicketEventuallyDrains
func (s *WorkerTicketSpec) LiveQueuedTicketEventuallyDrains() bool {
	return actorspec.Implies(actorspec.SeqHas(s.ctrl.Queue, "t1"), !actorspec.SeqHas(s.ctrl.Queue, "t1") && s.ctrl.InFlight != "t1")
}
`

func writeTempSpec(t *testing.T, src string) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", ".specgen-test-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "worker_ticket_spec.go")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs fixture: %v", err)
	}
	return abs
}

func replaceOnce(t *testing.T, src, old, new string) string {
	t.Helper()
	if !strings.Contains(src, old) {
		t.Fatalf("fixture does not contain %q", old)
	}
	return strings.Replace(src, old, new, 1)
}

func lineOf(t *testing.T, src, needle string) int {
	t.Helper()
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("fixture does not contain line needle %q", needle)
	return 0
}

func assertSpecDiag(t *testing.T, file string, err error, code string, line int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s diagnostic at line %d, got nil", code, line)
	}
	expr := fmt.Sprintf(`^%s:%d:\d+: \[%s\] `, regexp.QuoteMeta(file), line, regexp.QuoteMeta(code))
	re := regexp.MustCompile(expr)
	if !re.MatchString(err.Error()) {
		t.Fatalf("diagnostic %q does not match %s (want line %d code %s)", err.Error(), expr, line, code)
	}
}

func TestLoadAndValidate_ValidMultiStageSpec(t *testing.T) {
	t.Parallel()
	file := writeTempSpec(t, canonicalSpec)
	ir, err := specgen.LoadAndValidate(file)
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	assertSpecIdentity(t, file, ir)
	assertModelDecls(t, ir)
	actions := map[string]*specgen.ActionIR{}
	for i := range ir.Actions {
		actions[ir.Actions[i].Name] = &ir.Actions[i]
	}
	assertSubmitAction(t, actions["Submit"])
	assertDispatchAction(t, actions["Dispatch"])
	assertQueryAction(t, actions["GetState"])
	assertFormalDecls(t, ir)
}

func assertSpecIdentity(t *testing.T, file string, ir *specgen.ActorSpecIR) {
	t.Helper()
	if ir.File != file || ir.Package != "workerticket" {
		t.Fatalf("file/package = %q/%q", ir.File, ir.Package)
	}
	if ir.SpecName != "WorkerTicket" || ir.ActorType != "WorkerTicketActor" || ir.CtrlType != "TicketCtrl" ||
		ir.DomainType != "TicketDomain" || ir.Boundary != "SPACE_TO_JOURNAL" || ir.AckReminderName != "ticket-outbox-ack" {
		t.Fatalf("unexpected header IR: %+v", ir)
	}
	if ir.DomainIface != "TicketDomainLogic" || ir.EffectsIface != "TicketEffects" {
		t.Fatalf("iface/effects = %q/%q", ir.DomainIface, ir.EffectsIface)
	}
	if ir.Imports["time"] != "time" || ir.Imports["actorspec"] != "github.com/lonegunmanb/erya/internal/actorspec" {
		t.Fatalf("imports = %#v", ir.Imports)
	}
}

func assertModelDecls(t *testing.T, ir *specgen.ActorSpecIR) {
	t.Helper()
	if len(ir.Enums) != 2 || ir.Enums[0].Name != "Phase" || len(ir.Enums[0].Values) != 2 {
		t.Fatalf("enums = %+v", ir.Enums)
	}
	if ir.Enums[0].Values[0].ConstName != "PhaseIdle" || ir.Enums[0].Values[0].Literal != "IDLE" {
		t.Fatalf("Phase values = %+v", ir.Enums[0].Values)
	}
	bounds := map[string]specgen.BoundIR{}
	for _, b := range ir.Bounds {
		bounds[b.Name] = b
	}
	if len(bounds) != 3 || !bounds["MaxOutbox"].IsIntRange || bounds["MaxOutbox"].MaxInt != 2 ||
		!bounds["MaxQueue"].IsIntRange || bounds["MaxQueue"].MaxInt != 2 || len(bounds["Tickets"].Values) != 2 {
		t.Fatalf("bounds = %+v", ir.Bounds)
	}
	if len(ir.CtrlFields) != 3 {
		t.Fatalf("ctrl fields = %+v", ir.CtrlFields)
	}
	phase, inflight, queue := ir.CtrlFields[0], ir.CtrlFields[1], ir.CtrlFields[2]
	if phase.Kind != specgen.FieldScalar || phase.DefaultExpr != `"IDLE"` || inflight.DefaultExpr != `"none"` {
		t.Fatalf("scalar fields = %+v %+v", phase, inflight)
	}
	if queue.Kind != specgen.FieldSeq || queue.ElemGoType != "string" || queue.BoundName != "MaxQueue" {
		t.Fatalf("queue field = %+v", queue)
	}
	if len(ir.DomainMethods) != 2 || ir.DomainMethods[0].Name != "DecideSubmit" || ir.EffectsMethods[0].Name != "ExecuteTicket" {
		t.Fatalf("methods domain=%+v effects=%+v", ir.DomainMethods, ir.EffectsMethods)
	}
	if len(ir.StructTypes) != 6 {
		t.Fatalf("struct types count = %d: %+v", len(ir.StructTypes), ir.StructTypes)
	}
	req := findStruct(t, ir, "SubmitReq")
	if req.Fields[0].Name != "TicketID" || req.Fields[0].Bound != "Tickets" || req.GoDecl == "" {
		t.Fatalf("SubmitReq = %+v", req)
	}
	for _, st := range ir.StructTypes {
		if st.Name == "WorkerTicketSpec" || st.Name == "TicketCtrl" {
			t.Fatalf("non-data struct %q leaked into StructTypes", st.Name)
		}
	}
}

func findStruct(t *testing.T, ir *specgen.ActorSpecIR, name string) *specgen.StructTypeIR {
	t.Helper()
	for i := range ir.StructTypes {
		if ir.StructTypes[i].Name == name {
			return &ir.StructTypes[i]
		}
	}
	t.Fatalf("struct %q not found", name)
	return nil
}

func assertSubmitAction(t *testing.T, act *specgen.ActionIR) {
	t.Helper()
	if act == nil || act.Query || act.Trigger != specgen.TriggerRPC || len(act.Stages) != 2 {
		t.Fatalf("Submit action = %+v", act)
	}
	s0 := act.Stages[0]
	if s0.Index != 0 || s0.Cut != specgen.CutWakeSelf || s0.CutGuard != nil || s0.CutStmt == nil ||
		s0.CutStmt.Kind != specgen.StmtWakeSelf || s0.CutStmt.TargetMethod != "Dispatch" {
		t.Fatalf("Submit stage0 = %+v cut=%+v", s0, s0.CutStmt)
	}
	if len(s0.Stmts) != 2 || s0.Stmts[0].Kind != specgen.StmtRequire || s0.Stmts[1].Kind != specgen.StmtDomainEvalSwitch {
		t.Fatalf("Submit stage0 stmts = %+v", s0.Stmts)
	}
	sw := s0.Stmts[1]
	if sw.DomainMethod != "DecideSubmit" || sw.OutcomeType != "SubmitOutcome" || len(sw.Cases) != 2 {
		t.Fatalf("Submit switch = %+v", sw)
	}
	if sw.Cases[0].OutcomeConst != "SubmitQueued" || len(sw.Cases[0].BranchRequires) != 1 || len(sw.Cases[0].Stmts) != 1 {
		t.Fatalf("Submit case0 = %+v", sw.Cases[0])
	}
	if sw.Cases[1].OutcomeConst != "SubmitDuplicate" || len(sw.Cases[1].BranchRequires) != 0 || len(sw.Cases[1].Stmts) != 1 {
		t.Fatalf("Submit case1 = %+v", sw.Cases[1])
	}
	s1 := act.Stages[1]
	if s1.Index != 1 || s1.Cut != specgen.CutEndOfTurn || s1.CutGuard != nil || s1.CutStmt != nil ||
		len(s1.Stmts) != 1 || s1.Stmts[0].Kind != specgen.StmtReturn {
		t.Fatalf("Submit stage1 = %+v", s1)
	}
}

func assertDispatchAction(t *testing.T, act *specgen.ActionIR) {
	t.Helper()
	if act == nil || act.Query || act.Trigger != specgen.TriggerWake || act.ReminderName != "ticket-poll" ||
		!act.SingleFlight || len(act.Stages) != 5 {
		t.Fatalf("Dispatch action = %+v", act)
	}
	s0, s1, s2, s3, s4 := act.Stages[0], act.Stages[1], act.Stages[2], act.Stages[3], act.Stages[4]
	if s0.Cut != specgen.CutScheduleReminder || s0.CutGuard != nil || s0.CutStmt == nil ||
		s0.CutStmt.ReminderName != "ticket-poll" || len(s0.Stmts) != 5 {
		t.Fatalf("Dispatch stage0 = %+v stmts=%d", s0, len(s0.Stmts))
	}
	if s1.Cut != specgen.CutEffectsCall || s1.CutGuard != nil || s1.CutStmt == nil ||
		s1.CutStmt.EffectsMethod != "ExecuteTicket" || s1.CutStmt.LocalName != "ok" || s1.CutStmt.ErrLocalName != "err" ||
		len(s1.Stmts) != 0 {
		t.Fatalf("Dispatch stage1 = %+v", s1)
	}
	if s2.Cut != specgen.CutCancelReminder || s2.CutGuard != nil || s2.CutStmt == nil ||
		s2.CutStmt.ReminderName != "ticket-poll" || len(s2.Stmts) != 4 {
		t.Fatalf("Dispatch stage2 = %+v stmts=%d", s2, len(s2.Stmts))
	}
	if s2.Stmts[0].Kind != specgen.StmtRequire || s2.Stmts[1].Kind != specgen.StmtIf ||
		len(s2.Stmts[1].ThenStmts) != 1 || s2.Stmts[1].ThenStmts[0].Kind != specgen.StmtEmit {
		t.Fatalf("Dispatch stage2 stmts = %+v", s2.Stmts)
	}
	emit := s2.Stmts[1].ThenStmts[0]
	if emit.EmitBoundary != "SPACE_TO_JOURNAL" || emit.EmitActor != "EventJournalActor" ||
		len(emit.EmitPayload) != 1 || emit.EmitPayload[0].Key != "ticket_id" {
		t.Fatalf("Dispatch Emit = %+v", emit)
	}
	if s3.Cut != specgen.CutWakeSelf || s3.CutGuard == nil || s3.CutStmt == nil ||
		s3.CutStmt.TargetMethod != "Dispatch" || len(s3.Stmts) != 0 {
		t.Fatalf("Dispatch stage3 = %+v guard=%+v", s3, s3.CutGuard)
	}
	if s4.Cut != specgen.CutEndOfTurn || s4.CutGuard != nil || s4.CutStmt != nil ||
		len(s4.Stmts) != 1 || s4.Stmts[0].Kind != specgen.StmtReturn {
		t.Fatalf("Dispatch stage4 = %+v", s4)
	}
	for i, st := range act.Stages {
		if st.Index != i {
			t.Fatalf("stage index = %d want %d", st.Index, i)
		}
	}
}

func assertQueryAction(t *testing.T, act *specgen.ActionIR) {
	t.Helper()
	if act == nil || !act.Query || act.QueryMethod != "QueryState" || len(act.Stages) != 0 {
		t.Fatalf("GetState action = %+v", act)
	}
}

func assertFormalDecls(t *testing.T, ir *specgen.ActorSpecIR) {
	t.Helper()
	if len(ir.Invariants) != 1 || ir.Invariants[0].Name != "NoIdleWithInFlight" ||
		ir.Invariants[0].Body.Kind != specgen.ExprCallBuiltin || ir.Invariants[0].Body.Builtin != "Implies" {
		t.Fatalf("invariants = %+v", ir.Invariants)
	}
	if len(ir.Liveness) != 1 || ir.Liveness[0].Name != "QueuedTicketEventuallyDrains" ||
		ir.Liveness[0].Premise.Builtin != "SeqHas" || ir.Liveness[0].Target.Kind != specgen.ExprBinary {
		t.Fatalf("liveness = %+v", ir.Liveness)
	}
}

func TestValidateIR_AllSevenViolations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		code   string
		mutate func(t *testing.T, src string) (string, int)
	}{
		{
			name: "SPEC001 missing default",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "InFlight string   //erya:default=\"none\"", "InFlight string")
				return bad, lineOf(t, bad, "InFlight string")
			},
		},
		{
			name: "SPEC002 forbidden for loop",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "\ts.WakeSelf(\"Dispatch\", \"ticket_queued\")",
					"\tfor i := 0; i < 1; i++ {\n\t\ts.Require(true)\n\t}\n\ts.WakeSelf(\"Dispatch\", \"ticket_queued\")")
				return bad, lineOf(t, bad, "for i := 0")
			},
		},
		{
			name: "SPEC003 non exhaustive switch",
			code: "SPEC003",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "\tcase SubmitDuplicate:\n\t\treturn SubmitResp{Accepted: false}\n", "")
				return bad, lineOf(t, bad, "switch actorspec.Eval")
			},
		},
		{
			name: "SPEC004 query mutation",
			code: "SPEC004",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\treturn s.dom.QueryState(req)",
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\ts.ctrl.InFlight = \"MUTATED\"\n\treturn s.dom.QueryState(req)")
				return bad, lineOf(t, bad, "s.ctrl.InFlight = \"MUTATED\"")
			},
		},
		{
			name: "SPEC005 emit to self actor",
			code: "SPEC005",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.Emit("SPACE_TO_JOURNAL", "EventJournalActor"`, `s.Emit("SPACE_TO_JOURNAL", "WorkerTicketActor"`)
				return bad, lineOf(t, bad, `s.Emit("SPACE_TO_JOURNAL", "WorkerTicketActor"`)
			},
		},
		{
			name: "SPEC006 nested wake self",
			code: "SPEC006",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.WakeSelf(\"Dispatch\", \"drain_next\")\n\t}",
					"\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.Require(true)\n\t\ts.WakeSelf(\"Dispatch\", \"drain_next\")\n\t}")
				return bad, lineOf(t, bad, `s.WakeSelf("Dispatch", "drain_next")`)
			},
		},
		{
			name: "SPEC007 wake unknown action",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.WakeSelf("Dispatch", "ticket_queued")`, `s.WakeSelf("MissingAction", "ticket_queued")`)
				return bad, lineOf(t, bad, `s.WakeSelf("MissingAction"`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src, wantLine := tc.mutate(t, canonicalSpec)
			file := writeTempSpec(t, src)
			_, err := specgen.LoadAndValidate(file)
			assertSpecDiag(t, file, err, tc.code, wantLine)
		})
	}
}

func TestSpecParser_Adversarial(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		code   string
		mutate func(t *testing.T, src string) (string, int)
	}{
		{
			name: "odd emit kv",
			code: "SPEC005",
			mutate: func(t *testing.T, src string) (string, int) {
				old := `s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendEvent", "ticket_id", head)`
				bad := replaceOnce(t, src, old,
					`s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendEvent", "ticket_id", head, "dangling")`)
				return bad, lineOf(t, bad, `"dangling"`)
			},
		},
		{
			name: "default clause fake exhaustive switch",
			code: "SPEC003",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "\tcase SubmitDuplicate:\n\t\treturn SubmitResp{Accepted: false}",
					"\tdefault:\n\t\treturn SubmitResp{Accepted: false}")
				return bad, lineOf(t, bad, "default:")
			},
		},
		{
			name: "wake self nonexistent action",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.WakeSelf("Dispatch", "ticket_queued")`, `s.WakeSelf("DoesNotExist", "ticket_queued")`)
				return bad, lineOf(t, bad, `s.WakeSelf("DoesNotExist"`)
			},
		},
		{
			name: "wake self query action",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.WakeSelf("Dispatch", "drain_next")`, `s.WakeSelf("GetState", "drain_next")`)
				return bad, lineOf(t, bad, `s.WakeSelf("GetState"`)
			},
		},
		{
			name: "schedule unmonitored reminder",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.ScheduleReminder("ticket-poll", 5*time.Second)`, `s.ScheduleReminder("unheard-reminder", 5*time.Second)`)
				return bad, lineOf(t, bad, `s.ScheduleReminder("unheard-reminder"`)
			},
		},
		{
			name: "missing reentry require after effects call",
			code: "SPEC006",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "\ts.Require(s.ctrl.Phase == PhaseRunning && s.ctrl.InFlight == head)\n", "")
				return bad, lineOf(t, bad, "if err == nil && ok {")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src, wantLine := tc.mutate(t, canonicalSpec)
			file := writeTempSpec(t, src)
			_, err := specgen.LoadAndValidate(file)
			assertSpecDiag(t, file, err, tc.code, wantLine)
		})
	}
}

type qcDiagCase struct {
	name   string
	code   string
	mutate func(t *testing.T, src string) (string, int)
}

func runQCDiagCases(t *testing.T, cases []qcDiagCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src, wantLine := tc.mutate(t, canonicalSpec)
			file := writeTempSpec(t, src)
			_, err := specgen.LoadAndValidate(file)
			assertSpecDiag(t, file, err, tc.code, wantLine)
		})
	}
}

func TestSpecParser_QC001_DurationValidation(t *testing.T) {
	t.Parallel()
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "duration rejects len builtin",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "5*time.Second", "time.Duration(len(s.ctrl.Queue))")
				return bad, lineOf(t, bad, "time.Duration(len(s.ctrl.Queue))")
			},
		},
		{
			name: "duration rejects func literal",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "5*time.Second",
					"5*time.Second + time.Duration(func() int { return 1 }())")
				return bad, lineOf(t, bad, "func() int")
			},
		},
		{
			name: "duration rejects external helper call",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {",
					"func helperDelay() time.Duration { return time.Second }\n\ntype TicketCtrl struct {")
				bad = replaceOnce(t, bad, "5*time.Second", "5*time.Second + helperDelay()")
				return bad, lineOf(t, bad, "5*time.Second + helperDelay()")
			},
		},
	})
	t.Run("valid duration arithmetic accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "5*time.Second", "2*time.Second + 500*time.Millisecond")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
}

func TestSpecParser_QC002_TypedEnumConstants(t *testing.T) {
	t.Parallel()
	t.Run("converted const enum values accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, `SubmitQueued    SubmitOutcome = "QUEUED"`, `SubmitQueued    = SubmitOutcome("QUEUED")`)
		src = replaceOnce(t, src, `SubmitDuplicate SubmitOutcome = "DUPLICATE"`, `SubmitDuplicate = SubmitOutcome("DUPLICATE")`)
		file := writeTempSpec(t, src)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		if len(ir.Enums) < 2 || ir.Enums[1].Name != "SubmitOutcome" || len(ir.Enums[1].Values) != 2 {
			t.Fatalf("enums = %+v", ir.Enums)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "uncovered typed enum constant rejected",
			code: "SPEC003",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type SubmitReq struct {",
					"const ShadowOutcome SubmitOutcome = \"SHADOW\"\n\ntype SubmitReq struct {")
				return bad, lineOf(t, bad, "\tswitch actorspec.Eval(")
			},
		},
		{
			name: "constant conversion case expression rejected",
			code: "SPEC003",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "case SubmitDuplicate:", "case SubmitOutcome(\"DUPLICATE\"):")
				return bad, lineOf(t, bad, "case SubmitOutcome")
			},
		},
	})
}

func TestSpecParser_QC003_DomainCallArgsAndQueryReturn(t *testing.T) {
	t.Parallel()
	t.Run("switch domain arg preserved in IR", func(t *testing.T) {
		t.Parallel()
		file := writeTempSpec(t, canonicalSpec)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		act := findAction(t, ir, "Submit")
		sw := act.Stages[0].Stmts[1]
		if sw.Kind != specgen.StmtDomainEvalSwitch || sw.Expr == nil ||
			sw.Expr.Kind != specgen.ExprReqField || sw.Expr.Ident != "" || sw.Expr.GoType != "SubmitReq" {
			t.Fatalf("switch Expr = %+v", sw.Expr)
		}
	})
	t.Run("paren query return sets QueryMethod", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "return s.dom.QueryState(req)", "return (s.dom.QueryState(req))")
		file := writeTempSpec(t, src)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		act := findAction(t, ir, "GetState")
		if !act.Query || act.QueryMethod != "QueryState" {
			t.Fatalf("query action = %+v", act)
		}
	})
	t.Run("domain resp generic query return accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "return s.dom.QueryState(req)", "return (actorspec.DomainResp[StateResp]())")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "switch domain call extra arg rejected",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "DecideSubmit(req SubmitReq) SubmitOutcome", "DecideSubmit(req SubmitReq, extra SubmitReq) SubmitOutcome")
				bad = replaceOnce(t, bad, "switch actorspec.Eval(s.dom.DecideSubmit(req)) {", "switch actorspec.Eval(s.dom.DecideSubmit(req, req)) {")
				return bad, lineOf(t, bad, "switch actorspec.Eval")
			},
		},
		{
			name: "switch domain call zero args rejected",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "DecideSubmit(req SubmitReq) SubmitOutcome", "DecideSubmit() SubmitOutcome")
				bad = replaceOnce(t, bad, "s.dom.DecideSubmit(req)", "s.dom.DecideSubmit()")
				return bad, lineOf(t, bad, "switch actorspec.Eval")
			},
		},
		{
			name: "switch domain call non-req arg rejected",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "s.dom.DecideSubmit(req)", "s.dom.DecideSubmit(SubmitReq{})")
				return bad, lineOf(t, bad, "switch actorspec.Eval")
			},
		},
		{
			name: "query domain call extra arg rejected",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "QueryState(req StateReq) StateResp", "QueryState(req StateReq, extra StateReq) StateResp")
				bad = replaceOnce(t, bad, "return s.dom.QueryState(req)", "return s.dom.QueryState(req, req)")
				return bad, lineOf(t, bad, "return s.dom.QueryState")
			},
		},
	})
}

func TestSpecParser_QC004_BareEffectsCutsAndNested(t *testing.T) {
	t.Parallel()
	t.Run("top-level bare fx is unconditional effects cut", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "\tok, err := s.fx.ExecuteTicket(head)",
			"\ts.fx.ExecuteTicket(head)\n\tok, err := s.fx.ExecuteTicket(head)")
		file := writeTempSpec(t, src)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		act := findAction(t, ir, "Dispatch")
		found := false
		for i := range act.Stages {
			st := &act.Stages[i]
			if st.Cut == specgen.CutEffectsCall && st.CutStmt != nil && st.CutStmt.LocalName == "_" &&
				st.CutStmt.ErrLocalName == "_" && st.CutStmt.EffectsMethod == "ExecuteTicket" && st.CutGuard == nil {
				found = true
			}
		}
		if !found {
			t.Fatalf("bare effects cut not found in stages: %+v", act.Stages)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "nested bare fx in if rejected",
			code: "SPEC006",
			mutate: func(t *testing.T, src string) (string, int) {
				old := "\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.WakeSelf(\"Dispatch\", \"drain_next\")\n\t}"
				bad := replaceOnce(t, src, old,
					"\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.fx.ExecuteTicket(\"nested\")\n\t\ts.WakeSelf(\"Dispatch\", \"drain_next\")\n\t}")
				return bad, lineOf(t, bad, `s.fx.ExecuteTicket("nested")`)
			},
		},
		{
			name: "nested fx in switch case rejected",
			code: "SPEC006",
			mutate: func(t *testing.T, src string) (string, int) {
				old := "\tcase SubmitDuplicate:\n\t\treturn SubmitResp{Accepted: false}"
				bad := replaceOnce(t, src, old,
					"\tcase SubmitDuplicate:\n\t\ts.fx.ExecuteTicket(\"case\")\n\t\treturn SubmitResp{Accepted: false}")
				return bad, lineOf(t, bad, `s.fx.ExecuteTicket("case")`)
			},
		},
		{
			name: "nested schedule reminder in if rejected",
			code: "SPEC006",
			mutate: func(t *testing.T, src string) (string, int) {
				old := "\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.WakeSelf(\"Dispatch\", \"drain_next\")\n\t}"
				bad := replaceOnce(t, src, old,
					"\tif actorspec.SeqLen(s.ctrl.Queue) > 0 {\n\t\ts.Require(true)\n\t\ts.ScheduleReminder(\"ticket-poll\", 6*time.Second)\n\t}")
				return bad, lineOf(t, bad, `s.ScheduleReminder("ticket-poll", 6*time.Second)`)
			},
		},
	})
}

func TestSpecParser_QC005_BoundsAndCtrlFields(t *testing.T) {
	t.Parallel()
	t.Run("positive map and int field bounds accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "type TicketCtrl struct {\n",
			"type TicketCtrl struct {\n\tRetries  int               //erya:default=2 //tla:bound=MaxQueue\n\tRoutes   map[string]string //tla:domain=Tickets->Tickets\n\tCounts   map[string]int    //tla:domain=Tickets->MaxQueue\n")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "fixed array control field rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {\n",
					"type TicketCtrl struct {\n\tSlots [2]string //tla:seq //tla:bound=MaxQueue\n")
				return bad, lineOf(t, bad, "Slots [2]string")
			},
		},
		{
			name: "int default above bound rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {\n",
					"type TicketCtrl struct {\n\tRetries int //erya:default=3 //tla:bound=MaxQueue\n")
				return bad, lineOf(t, bad, "Retries int")
			},
		},
		{
			name: "int default negative rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {\n",
					"type TicketCtrl struct {\n\tRetries int //erya:default=-1 //tla:bound=MaxQueue\n")
				return bad, lineOf(t, bad, "Retries int")
			},
		},
		{
			name: "seq with set bound rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "Queue    []string //tla:seq //tla:bound=MaxQueue",
					"Queue    []string //tla:seq //tla:bound=Tickets")
				return bad, lineOf(t, bad, "Queue    []string")
			},
		},
		{
			name: "map domain missing value bound rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {\n",
					"type TicketCtrl struct {\n\tRoutes map[string]string //tla:domain=Tickets->\n")
				return bad, lineOf(t, bad, "Routes map[string]string")
			},
		},
		{
			name: "map domain undeclared bound rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type TicketCtrl struct {\n",
					"type TicketCtrl struct {\n\tRoutes map[string]string //tla:domain=Tickets->Runs\n")
				return bad, lineOf(t, bad, "Routes map[string]string")
			},
		},
		{
			name: "bound without int or set rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type Phase string", "//tla:bound name=Empty\ntype Phase string")
				return bad, lineOf(t, bad, "//tla:bound name=Empty")
			},
		},
		{
			name: "bound both int and set rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "type Phase string", `//tla:bound name=Both int=1 set={"a"}`+"\ntype Phase string")
				return bad, lineOf(t, bad, "//tla:bound name=Both")
			},
		},
	})
}

func TestSpecParser_QC006_ActorSpecRequiredKeys(t *testing.T) {
	t.Parallel()
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "missing actor_type rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, " actor_type=WorkerTicketActor", "")
				return bad, lineOf(t, bad, "//erya:actor_spec")
			},
		},
		{
			name: "missing domain_state rejected",
			code: "SPEC001",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, " domain_state=TicketDomain", "")
				return bad, lineOf(t, bad, "//erya:actor_spec")
			},
		},
	})
}

func TestSpecParser_QC007_NilBindingAndParens(t *testing.T) {
	t.Parallel()
	t.Run("parenthesized err nil compare accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "if err == nil && ok {", "if (err) == (nil) && ok {")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
	t.Run("reversed parenthesized nil compare accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "if err == nil && ok {", "if nil != (err) && ok {")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "nil compare against non-effects variable rejected",
			code: "SPEC002",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "if err == nil && ok {", "if err == nil && s.dom == nil && ok {")
				return bad, lineOf(t, bad, "if err == nil && s.dom == nil")
			},
		},
	})
}

func TestSpecParser_QC008_ExplicitGenericDSLCalls(t *testing.T) {
	t.Parallel()
	t.Run("explicit generic builtins mutations and eval accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "switch actorspec.Eval(s.dom.DecideSubmit(req)) {",
			"switch actorspec.Eval[SubmitOutcome](s.dom.DecideSubmit(req)) {")
		src = strings.ReplaceAll(src, "actorspec.SeqHas(", "actorspec.SeqHas[string](")
		src = strings.ReplaceAll(src, "actorspec.SeqLen(", "actorspec.SeqLen[string](")
		src = strings.ReplaceAll(src, "actorspec.SeqAppend(", "actorspec.SeqAppend[string](")
		src = replaceOnce(t, src, "head := actorspec.PinID(actorspec.SeqHead(s.ctrl.Queue))",
			"head := actorspec.PinID[string](actorspec.SeqHead[string](s.ctrl.Queue))")
		file := writeTempSpec(t, src)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		act := findAction(t, ir, "Submit")
		sw := act.Stages[0].Stmts[1]
		if sw.Kind != specgen.StmtDomainEvalSwitch || sw.DomainMethod != "DecideSubmit" {
			t.Fatalf("switch = %+v", sw)
		}
	})
	t.Run("explicit generic set mutator accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "s.ctrl.Queue = actorspec.SeqAppend(s.ctrl.Queue, req.TicketID)",
			"actorspec.SetAdd[string](&s.ctrl.Queue, req.TicketID)")
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
}

func TestSpecParser_QC009_QueryReadOnlyPrecedence(t *testing.T) {
	t.Parallel()
	ctrlWithCount := func(t *testing.T, src string) string {
		return replaceOnce(t, src, "type TicketCtrl struct {\n",
			"type TicketCtrl struct {\n\tCount int //erya:default=0 //tla:bound=MaxQueue\n")
	}
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "query bare fx reports SPEC004",
			code: "SPEC004",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src,
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\treturn s.dom.QueryState(req)",
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\ts.fx.ExecuteTicket(\"query\")\n\treturn s.dom.QueryState(req)")
				return bad, lineOf(t, bad, `s.fx.ExecuteTicket("query")`)
			},
		},
		{
			name: "query emit reports SPEC004",
			code: "SPEC004",
			mutate: func(t *testing.T, src string) (string, int) {
				line := `s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendEvent", "ticket_id", "t")`
				bad := replaceOnce(t, src,
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\treturn s.dom.QueryState(req)",
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\t"+line+"\n\treturn s.dom.QueryState(req)")
				return bad, lineOf(t, bad, line)
			},
		},
		{
			name: "query schedule reminder reports SPEC004 before SPEC007",
			code: "SPEC004",
			mutate: func(t *testing.T, src string) (string, int) {
				line := `s.ScheduleReminder("", 5*time.Second)`
				bad := replaceOnce(t, src,
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\treturn s.dom.QueryState(req)",
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\t"+line+"\n\treturn s.dom.QueryState(req)")
				return bad, lineOf(t, bad, line)
			},
		},
		{
			name: "query ctrl increment reports SPEC004",
			code: "SPEC004",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := ctrlWithCount(t, src)
				bad = replaceOnce(t, bad,
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\treturn s.dom.QueryState(req)",
					"func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {\n\ts.ctrl.Count++\n\treturn s.dom.QueryState(req)")
				return bad, lineOf(t, bad, "s.ctrl.Count++")
			},
		},
	})
}

func TestSpecParser_QC010_SpecReceiverAndReminderBinding(t *testing.T) {
	t.Parallel()
	helper := "type Helper struct{}\n\n//erya:rpc trigger=wake reminder=ghost\nfunc (h *Helper) Ghost(req DispatchReq) DispatchResp {\n\treturn DispatchResp{}\n}\n\n"
	t.Run("methods on other receivers ignored", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, "//erya:rpc trigger=rpc", helper+"//erya:rpc trigger=rpc")
		file := writeTempSpec(t, src)
		ir, err := specgen.LoadAndValidate(file)
		if err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
		if len(ir.Actions) != 3 {
			t.Fatalf("actions = %d: %+v", len(ir.Actions), ir.Actions)
		}
		for _, a := range ir.Actions {
			if a.Name == "Ghost" {
				t.Fatalf("non-spec receiver action leaked: %+v", a)
			}
		}
	})
	t.Run("ack reminder schedule and cancel accepted", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, `s.ScheduleReminder("ticket-poll", 5*time.Second)`,
			`s.ScheduleReminder("ticket-outbox-ack", 5*time.Second)`)
		src = replaceOnce(t, src, `s.CancelReminder("ticket-poll")`, `s.CancelReminder("ticket-outbox-ack")`)
		file := writeTempSpec(t, src)
		if _, err := specgen.LoadAndValidate(file); err != nil {
			t.Fatalf("LoadAndValidate: %v", err)
		}
	})
	runQCDiagCases(t, []qcDiagCase{
		{
			name: "reminder from non-spec receiver does not bind",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, "//erya:rpc trigger=rpc", helper+"//erya:rpc trigger=rpc")
				bad = replaceOnce(t, bad, `s.ScheduleReminder("ticket-poll", 5*time.Second)`,
					`s.ScheduleReminder("ghost", 5*time.Second)`)
				return bad, lineOf(t, bad, `s.ScheduleReminder("ghost"`)
			},
		},
		{
			name: "empty schedule reminder name rejected",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.ScheduleReminder("ticket-poll", 5*time.Second)`,
					`s.ScheduleReminder("", 5*time.Second)`)
				return bad, lineOf(t, bad, `s.ScheduleReminder(""`)
			},
		},
		{
			name: "empty cancel reminder name rejected",
			code: "SPEC007",
			mutate: func(t *testing.T, src string) (string, int) {
				bad := replaceOnce(t, src, `s.CancelReminder("ticket-poll")`, `s.CancelReminder("")`)
				return bad, lineOf(t, bad, `s.CancelReminder("")`)
			},
		},
	})
}

func TestValidateIR_Spec005AllowsSymlinkProjectionSelfEmit(t *testing.T) {
	t.Parallel()
	t.Run("allows SpaceActor projection self emit", func(t *testing.T) {
		t.Parallel()
		ir, err := specgen.LoadAndValidate("../../contracts/actors/space/space_spec.go")
		if err != nil {
			t.Fatalf("LoadAndValidate(space spec): %v", err)
		}
		if ir.ActorType != "SpaceActor" {
			t.Fatalf("actor type = %q, want SpaceActor", ir.ActorType)
		}
	})
	t.Run("rejects same-boundary projection self emit for another actor type", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, `s.WakeSelf("Dispatch", "ticket_queued")`,
			`s.Emit("SYMLINK_PROJECTION", "WorkerTicketActor", "t1", "ReceiveProjection", "via_space", "t1")`)
		file := writeTempSpec(t, src)
		_, err := specgen.LoadAndValidate(file)
		assertSpecDiag(t, file, err, "SPEC005",
			lineOf(t, src, `s.Emit("SYMLINK_PROJECTION", "WorkerTicketActor"`))
	})
	t.Run("rejects non-projection self emit", func(t *testing.T) {
		t.Parallel()
		src := replaceOnce(t, canonicalSpec, `s.Emit("SPACE_TO_JOURNAL", "EventJournalActor"`,
			`s.Emit("SPACE_TO_JOURNAL", "WorkerTicketActor"`)
		file := writeTempSpec(t, src)
		_, err := specgen.LoadAndValidate(file)
		assertSpecDiag(t, file, err, "SPEC005", lineOf(t, src, `s.Emit("SPACE_TO_JOURNAL", "WorkerTicketActor"`))
	})
}

func findAction(t *testing.T, ir *specgen.ActorSpecIR, name string) *specgen.ActionIR {
	t.Helper()
	for i := range ir.Actions {
		if ir.Actions[i].Name == name {
			return &ir.Actions[i]
		}
	}
	t.Fatalf("action %q not found", name)
	return nil
}
