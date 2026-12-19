package specgen

type FieldKind string

const (
	FieldScalar FieldKind = "SCALAR" // string, bool, int/int64/uint64, 或 spec 内定义的 string enum
	FieldSet    FieldKind = "SET"    // []T (带 //tla:set 标记，底层有序去重切片)
	FieldSeq    FieldKind = "SEQ"    // []T (默认 FIFO 序列，或带 //tla:seq 标记)
	FieldMap    FieldKind = "MAP"    // map[K]V (K 为 string 或 string enum)
)

type ActionTrigger string

const (
	TriggerRPC  ActionTrigger = "rpc"  // 默认：外部 RPC 与 WakeSelf 均可触发
	TriggerWake ActionTrigger = "wake" // 仅内部单飞唤醒 (sf_wake) 或绑定 reminder 触发
)

type CutReason string

const (
	CutEndOfTurn        CutReason = "END_OF_TURN"
	CutEffectsCall      CutReason = "EFFECTS_CALL"
	CutWakeSelf         CutReason = "WAKE_SELF"
	CutScheduleReminder CutReason = "SCHEDULE_REMINDER"
	CutCancelReminder   CutReason = "CANCEL_REMINDER"
)

type StmtKind string

const (
	StmtRequire          StmtKind = "REQUIRE"            // s.Require(cond)
	StmtAssignCtrl       StmtKind = "ASSIGN_CTRL"        // s.ctrl.Field = expr
	StmtSetAdd           StmtKind = "SET_ADD"            // actorspec.SetAdd(&s.ctrl.Field, expr)
	StmtSetDel           StmtKind = "SET_DEL"            // actorspec.SetDel(&s.ctrl.Field, expr)
	StmtMapSet           StmtKind = "MAP_SET"            // actorspec.MapSet(&s.ctrl.Field, keyExpr, valExpr)
	StmtLocalVar         StmtKind = "LOCAL_VAR"          // x := expr (如 SeqHead / SetPeek / PinID)
	StmtIf               StmtKind = "IF"                 // if cond { ... } else { ... }
	StmtDomainEvalSwitch StmtKind = "DOMAIN_EVAL_SWITCH" // switch actorspec.Eval(s.dom.M(req)) { case ... }
	StmtEmit             StmtKind = "EMIT"               // s.Emit(boundary, targetActor, targetIDExpr, targetMethod, k, v...)
	StmtEffectsCall      StmtKind = "EFFECTS_CALL"       // res, err := s.fx.M(args...)
	StmtWakeSelf         StmtKind = "WAKE_SELF"          // s.WakeSelf(targetMethod, reason)
	StmtScheduleReminder StmtKind = "SCHEDULE_REMINDER"  // s.ScheduleReminder(name, ttlExpr)
	StmtCancelReminder   StmtKind = "CANCEL_REMINDER"    // s.CancelReminder(name)
	StmtReturn           StmtKind = "RETURN"             // return Resp{...} 或 return actorspec.DomainResp[Resp]()
)

type ExprKind string

const (
	ExprLitString   ExprKind = "LIT_STRING"
	ExprLitBool     ExprKind = "LIT_BOOL"
	ExprLitInt      ExprKind = "LIT_INT"
	ExprLitNil      ExprKind = "LIT_NIL"      // 仅用于 EffectsCall 返回的 err == nil / err != nil 判空
	ExprEnumConst   ExprKind = "ENUM_CONST"   // Name=常量标识符, StrVal=底层字符串字面量
	ExprCtrlField   ExprKind = "CTRL_FIELD"   // s.ctrl.<FieldName>
	ExprReqField    ExprKind = "REQ_FIELD"    // req.<FieldName> (或整块 req 当 FieldName=="")
	ExprLocalVar    ExprKind = "LOCAL_VAR"    // 局部变量标识符
	ExprUnary       ExprKind = "UNARY"        // Op: "!"
	ExprBinary      ExprKind = "BINARY"       // Op: "==", "!=", "<", "<=", ">", ">=", "+", "-", "&&", "||"
	ExprCallBuiltin ExprKind = "CALL_BUILTIN" // Builtin: SetHas, SetLen, SetPeek, SeqLen, SeqHas, SeqHead, SeqTail, SeqAppend, SeqPrepend, SeqRemove, MapGet, PinID, Implies, OutboxEmpty, DomainResp
	ExprComposite   ExprKind = "COMPOSITE"    // Go 返回结构体字面量 T{Field: Expr, ...}
	ExprDuration    ExprKind = "DURATION"     // Go time.Duration 表达式原样源码文本 (仅 Go 后端使用)
)

type ActorSpecIR struct {
	File            string
	Package         string
	Imports         map[string]string // 包限定名 -> 完整 import path
	SpecName        string            // 如 "Example" (来自 //erya:actor_spec name=Example ...)
	ActorType       string            // 如 "ExampleActor"
	CtrlType        string            // 如 "ExampleCtrl"
	DomainType      string            // 如 "ExampleDomain" (生产 Domain 状态结构体名，来自 domain_state=ExampleDomain)
	DomainIface     string            // 如 "ExampleDomainLogic" (spec 内嵌 actorspec.Domain 的接口名)
	EffectsIface    string            // 如 "ExampleEffects" (可选，spec 内嵌 actorspec.Effects 的接口名)
	Boundary        string            // 默认 protocol.HandoffBoundary 名称，如 "SPACE_TO_JOURNAL"
	AckReminderName string            // 可选，如 "example-outbox-ack"
	CtrlFields      []CtrlFieldIR
	Enums           []EnumIR
	Bounds          []BoundIR
	StructTypes     []StructTypeIR // spec 文件内声明的请求/响应纯数据结构体，原样拷入 domain_iface.gen.go
	DomainMethods   []MethodSigIR
	EffectsMethods  []MethodSigIR
	Actions         []ActionIR
	Invariants      []InvariantIR
	Liveness        []LivenessIR
}

type StructTypeIR struct {
	Name   string
	GoDecl string // go/format 格式化后的完整 `type Foo struct { ... }` 源码
	Fields []StructFieldIR
}

type StructFieldIR struct {
	Name   string
	GoType string
	Bound  string // 来自字段行注释 //tla:set_of=BoundName，供 TLA+ 后端枚举非确定性请求入参
}

type CtrlFieldIR struct {
	Name         string
	GoType       string
	Kind         FieldKind
	ElemGoType   string // SET / SEQ / MAP value 类型
	KeyGoType    string // MAP key 类型
	DefaultExpr  string // 来自 //erya:default=... 的字面量 (如 `"IDLE"`, `0`, `false`, `empty`)
	BoundName    string // 来自 //tla:bound=MaxQueue 或 //tla:domain=BoundA->BoundB
	ValBoundName string // MAP value 对应的 bound 名 (当 //tla:domain=KeyBound->ValBound 时)
	Line         int
	Col          int
}

type EnumIR struct {
	Name       string
	Underlying string // 固定为 "string"
	Values     []EnumValIR
	Line       int
}

type EnumValIR struct {
	ConstName string // 如 "PhaseIdle"
	Literal   string // 如 "IDLE"
}

type BoundIR struct {
	Name       string
	Values     []string // 字符串集合，如 {"t1", "t2"} (当 IsIntRange==false)
	IsIntRange bool     // true 表示整数上限或区间 0..MaxInt
	MaxInt     int      // 如 //tla:bound name=MaxOutbox int=2 => IsIntRange=true, MaxInt=2
	Line       int
}

type MethodSigIR struct {
	Name       string
	ParamNames []string
	ParamTypes []string
	Results    []string
	Line       int
	Col        int
}

type ActionIR struct {
	Name         string        // RPC 方法名，如 "Submit"
	Query        bool          // //erya:rpc query=true
	Trigger      ActionTrigger // "rpc" (默认) 或 "wake"
	ReminderName string        // 可选 //erya:rpc ... reminder=poll-timer
	SingleFlight bool          // 方法体首部含 s.SingleFlight()
	ReqParam     string        // 入参变量名，如 "req"
	ReqType      string        // 入参类型名，如 "SubmitReq"
	RespType     string        // 返回类型名，如 "SubmitResp"
	QueryMethod  string        // 当 Query==true 时调用的 s.dom.<QueryMethod> 名
	Stages       []StageIR     // 当 Query==false 时按切片点切分的原子事务阶段 (至少 1 个 Stage)
	Line         int
	Col          int
}

type StageIR struct {
	Index    int       // 0, 1, 2...
	Stmts    []StmtIR  // 锁内原子执行的语句序列
	Cut      CutReason // 本阶段结束并 SaveAtomic+Unlock 后的动作
	CutGuard *ExprIR   // 可选：当顶层切点形如 `if cond { s.WakeSelf(...) }` 时保存 cond，否则为 nil
	CutStmt  *StmtIR   // 当 Cut != CutEndOfTurn 时，锁外要执行的 EffectsCall / WakeSelf / Reminder 语句
}

type StmtIR struct {
	Kind          StmtKind
	TargetField   string         // ASSIGN_CTRL / SET_ADD / SET_DEL / MAP_SET 的 Ctrl 字段名
	LocalName     string         // LOCAL_VAR / EFFECTS_CALL 结果变量名
	ErrLocalName  string         // EFFECTS_CALL 的 error 变量名 (若忽略则为 "_")
	KeyExpr       *ExprIR        // MAP_SET key
	Expr          *ExprIR        // REQUIRE / ASSIGN_CTRL / SET_ADD / SET_DEL / LOCAL_VAR / IF 条件 / RETURN 值 / REMINDER ttl
	ThenStmts     []StmtIR       // IF then 分支
	ElseStmts     []StmtIR       // IF else 分支
	DomainMethod  string         // DOMAIN_EVAL_SWITCH 调用的 s.dom.<Method>
	OutcomeType   string         // DOMAIN_EVAL_SWITCH 枚举类型名
	Cases         []BranchCaseIR // DOMAIN_EVAL_SWITCH 各枚举分支
	EffectsMethod string         // EFFECTS_CALL 调用的 s.fx.<Method>
	EffectsArgs   []ExprIR       // EFFECTS_CALL 参数
	EmitBoundary  string         // EMIT boundary 字符串字面量
	EmitActor     string         // EMIT targetActor 字符串字面量
	EmitIDExpr    *ExprIR        // EMIT targetID 表达式
	EmitMethod    string         // EMIT targetMethod 字符串字面量
	EmitPayload   []EmitKV       // EMIT k, v 键值对列表
	TargetMethod  string         // WAKE_SELF targetMethod
	WakeReason    string         // WAKE_SELF reason
	ReminderName  string         // SCHEDULE_REMINDER / CANCEL_REMINDER 名称字面量
	Line          int
	Col           int
}

type BranchCaseIR struct {
	OutcomeConst   string   // 如 "SubmitAccepted"
	OutcomeLiteral string   // 如 "ACCEPTED"
	BranchRequires []ExprIR // 分支头部连续的 s.BranchRequire(cond)
	Stmts          []StmtIR
	Line           int
}

type EmitKV struct {
	Key string
	Val ExprIR
}

type ExprIR struct {
	Kind       ExprKind
	GoType     string
	StrVal     string
	BoolVal    bool
	IntVal     int64
	Ident      string            // EnumConst 名 / CtrlField 名 / ReqField 名 / LocalVar 名 / Composite 类型名
	Op         string            // Unary / Binary 运算符
	Builtin    string            // CallBuiltin 函数名
	Args       []ExprIR          // Unary(1) / Binary(2) / CallBuiltin(N)
	Fields     map[string]ExprIR // ExprComposite 字段键值 (遍历输出时必须按 key 字典序排序！)
	FieldOrder []string          // ExprComposite 原始字段顺序
	RawGo      string            // ExprDuration 原始格式化源码
	Line       int
	Col        int
}

type InvariantIR struct {
	Name string // 来自 //tla:invariant name=NoOrphanInFlight
	Body ExprIR // bool 返回表达式
	Line int
}

type LivenessIR struct {
	Name    string // 来自 //tla:liveness name=QueuedTicketEventuallyDispatches
	Premise ExprIR // P ~> Q 的前提 P
	Target  ExprIR // P ~> Q 的目标 Q
	Line    int
}
