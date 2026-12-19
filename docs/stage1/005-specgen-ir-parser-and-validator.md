# 分片 005：`tools/specgen` 前端 —— 冻结 `ActorSpecIR`、Go AST 解析器与 `[SPEC001]`–`[SPEC007]` 校验器

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§4。
> **前置依赖**：`001`（`internal/protocol`）、`002`（`internal/actorspec`）。
> **工作量预算**：`C=4, B=2, L=0 (0 LOC), S=5, G=0 => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片只构建 `tools/specgen` 的**前端编译器管线**（IR 定义 + `go/packages` 类型化 AST 解析与 Stage 自动切分 + 7 条硬性规约静态校验），把 Go 代码生成留给 `006`、TLA+ 代码生成留给 `008`：
1. **冻结中间表示（`tools/specgen/ir.go`）**：一字不差地定义 `ActorSpecIR` 及其全部子节点结构体。分片 `006`（`gen_go.go`）与分片 `008`（`gen_tla.go`）将直接消费这套结构体，**严禁私自改名或删减字段**！
2. **类型化 AST 解析器与切片点（Cut Point）划分器（`tools/specgen/parser.go`）**：基于 `golang.org/x/tools/go/packages`（`NeedName | NeedFiles | NeedSyntax | NeedTypes | NeedTypesInfo | NeedImports`）解析 `*_spec.go` 中的 `//erya:*` 与 `//tla:*` 指令，将每个 `//erya:rpc` 动作方法按异步/外部效果边界自动切分为 `[]StageIR`。
3. **静态规约校验器（`tools/specgen/validate.go`）**：对 `ActorSpecIR` 执行 `[SPEC001]`–`[SPEC007]` 7 类完备性与时序安全检查，违例时返回包含源码 `file:line:col` 与明确 `[SPEC00X]` 错误码的诊断错误。

- **严禁触碰的边界**：本分片**不生成** `.gen.go` 或 `.tla` 文件，也不创建顶层 `cmd/`。

---

## 2. 精确文件清单（共 4 个文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `tools/specgen/ir.go` | `specgen` | 跨分片冻结的 `ActorSpecIR` 完整结构体与枚举常量 |
| Create | `tools/specgen/parser.go` | `specgen` | `ParseSpecFile` / `LoadAndValidate`：指令解析、受限表达式 AST 提取与 `StageIR` 自动切分 |
| Create | `tools/specgen/validate.go` | `specgen` | `ValidateIR(ir *ActorSpecIR) error`：实现 `[SPEC001]`–`[SPEC007]` 静态校验 |
| Create | `tools/specgen/parser_validate_test.go` | `specgen_test` | 正例 Stage 切分断言、`[SPEC001]`–`[SPEC007]` 全反例矩阵与 `TestSpecParser_Adversarial` |

---

## 3. 保姆级实现细则（跨分片冻结 `ir.go`，必须逐字复制！）

### 3.1 `tools/specgen/ir.go` 完整冻结定义（`006` 与 `008` 直接消费！）

```go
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
	StmtRequire          StmtKind = "REQUIRE"           // s.Require(cond)
	StmtAssignCtrl       StmtKind = "ASSIGN_CTRL"       // s.ctrl.Field = expr
	StmtSetAdd           StmtKind = "SET_ADD"           // actorspec.SetAdd(&s.ctrl.Field, expr)
	StmtSetDel           StmtKind = "SET_DEL"           // actorspec.SetDel(&s.ctrl.Field, expr)
	StmtMapSet           StmtKind = "MAP_SET"           // actorspec.MapSet(&s.ctrl.Field, keyExpr, valExpr)
	StmtLocalVar         StmtKind = "LOCAL_VAR"         // x := expr (如 SeqHead / SetPeek / PinID)
	StmtIf               StmtKind = "IF"                // if cond { ... } else { ... }
	StmtDomainEvalSwitch StmtKind = "DOMAIN_EVAL_SWITCH"// switch actorspec.Eval(s.dom.M(req)) { case ... }
	StmtEmit             StmtKind = "EMIT"              // s.Emit(boundary, targetActor, targetIDExpr, targetMethod, k, v...)
	StmtEffectsCall      StmtKind = "EFFECTS_CALL"      // res, err := s.fx.M(args...)
	StmtWakeSelf         StmtKind = "WAKE_SELF"         // s.WakeSelf(targetMethod, reason)
	StmtScheduleReminder StmtKind = "SCHEDULE_REMINDER" // s.ScheduleReminder(name, ttlExpr)
	StmtCancelReminder   StmtKind = "CANCEL_REMINDER"   // s.CancelReminder(name)
	StmtReturn           StmtKind = "RETURN"            // return Resp{...} 或 return actorspec.DomainResp[Resp]()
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
	StructTypes     []StructTypeIR    // spec 文件内声明的请求/响应纯数据结构体，原样拷入 domain_iface.gen.go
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
	Underlying string   // 固定为 "string"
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
	Kind         StmtKind
	TargetField  string         // ASSIGN_CTRL / SET_ADD / SET_DEL / MAP_SET 的 Ctrl 字段名
	LocalName    string         // LOCAL_VAR / EFFECTS_CALL 结果变量名
	ErrLocalName string         // EFFECTS_CALL 的 error 变量名 (若忽略则为 "_")
	KeyExpr      *ExprIR        // MAP_SET key
	Expr         *ExprIR        // REQUIRE / ASSIGN_CTRL / SET_ADD / SET_DEL / LOCAL_VAR / IF 条件 / RETURN 值 / REMINDER ttl
	ThenStmts    []StmtIR       // IF then 分支
	ElseStmts    []StmtIR       // IF else 分支
	DomainMethod string         // DOMAIN_EVAL_SWITCH 调用的 s.dom.<Method>
	OutcomeType  string         // DOMAIN_EVAL_SWITCH 枚举类型名
	Cases        []BranchCaseIR // DOMAIN_EVAL_SWITCH 各枚举分支
	EffectsMethod string        // EFFECTS_CALL 调用的 s.fx.<Method>
	EffectsArgs  []ExprIR       // EFFECTS_CALL 参数
	EmitBoundary string         // EMIT boundary 字符串字面量
	EmitActor    string         // EMIT targetActor 字符串字面量
	EmitIDExpr   *ExprIR        // EMIT targetID 表达式
	EmitMethod   string         // EMIT targetMethod 字符串字面量
	EmitPayload  []EmitKV       // EMIT k, v 键值对列表
	TargetMethod string         // WAKE_SELF targetMethod
	WakeReason   string         // WAKE_SELF reason
	ReminderName string         // SCHEDULE_REMINDER / CANCEL_REMINDER 名称字面量
	Line         int
	Col          int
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
```

导出前端入口函数（供 `006`、`008` 与 CLI 直接调用）：
```go
func ParseSpecFile(specFile string) (*ActorSpecIR, error)
func ValidateIR(ir *ActorSpecIR) error
func LoadAndValidate(specFile string) (*ActorSpecIR, error)
```

---

### 3.2 指令语法与自动切片点（Cut Point）规则（`parser.go`）

1. **支持的注释指令集**：
   - 规格主结构体上方：`//erya:actor_spec name=Example actor_type=ExampleActor ctrl=ExampleCtrl domain_state=ExampleDomain boundary=SPACE_TO_JOURNAL ack_reminder=example-outbox-ack`
   - 控制状态结构体字段注释：`//erya:default="IDLE"`、`//tla:set`、`//tla:seq`、`//tla:bound=MaxQueue`、`//tla:domain=Tickets->Runs`
   - 顶层常量/类型模型边界注释：`//tla:bound name=Tickets set={"t1","t2"}` 或 `//tla:bound name=MaxOutbox int=2`
   - 动作方法上方：`//erya:rpc`（可选键值 `query=true`、`trigger=rpc|wake`、`reminder=<reminder_name>`）
   - 不变式方法上方：`//tla:invariant name=<InvName>`（方法体仅含 `return <boolExpr>`）
   - 活性方法上方：`//tla:liveness name=<LiveName>`（方法体仅含 `return actorspec.Implies(<Premise>, <Target>)`，解析为 `P ~> Q`）
2. **Stage 自动切分算法**：
   - 顺序扫描 `query=false` 动作体内的顶层语句：
     - 普通锁内语句（`Require`, `AssignCtrl`, `SetAdd`, `SetDel`, `MapSet`, `LocalVar`, `If`, `DomainEvalSwitch`, `Emit`, `Return`）追加进当前 `StageIR.Stmts`；
     - 遇到顶层 `s.fx.*`（`CutEffectsCall`）、`s.WakeSelf`（`CutWakeSelf`）、`s.ScheduleReminder`（`CutScheduleReminder`）或 `s.CancelReminder`（`CutCancelReminder`）时：**在此处闭合当前 `StageIR`**（记录 `Cut`、`CutGuard: nil` 与 `CutStmt`），并开启 `Index + 1` 的新 `StageIR` 承接后续语句；
     - 若遇到顶层无 `else` 的单语句 `if <cond> { <WakeSelf / ScheduleReminder / CancelReminder> }`，同样在此处闭合当前 `StageIR`（记录 `Cut`、`CutGuard: &<cond>` 与 `CutStmt`）并开启下一 `StageIR`；
     - 任何在多层嵌套 `if`/`switch` 内调用 `s.fx.*`、`s.WakeSelf`、`s.ScheduleReminder`、`s.CancelReminder` 的写法一律在 `validate.go` 中报 `[SPEC006]`。

---

### 3.3 `[SPEC001]`–`[SPEC007]` 七条硬性校验规则（`validate.go`）

每条报错必须以 `fmt.Sprintf("%s:%d:%d: [SPEC00X] ...", ir.File, line, col)` 开头：
- **`[SPEC001]` 控制状态与默认值完备性**：`CtrlType` 的每个字段必须属于受支持类型（`string`、`bool`、`int`/`int64`/`uint64`、已声明 `string` 枚举、`[]T`、`map[K]V`），所有标量/枚举字段必须显式声明合法 `//erya:default=...`，所有有界容器/整数必须绑定已声明的 `//tla:bound`（且必须声明 `MaxOutbox` 整数边界当任意动作含 `s.Emit` 时）。
- **`[SPEC002]` 禁止不受控 Go 语法**：动作与不变式体内出现 `for`、`range`、`go`、`defer`、`select`、`panic`、闭包 `funcLit`、裸指针算术或未列入 `actorspec` 白名单的外部函数调用，一律报 `[SPEC002]`（标识符 `nil` 仅允许在与 `EffectsCall` 绑定的 `ErrLocalName` 做 `== nil` / `!= nil` 比较时解析为 `ExprLitNil`，其余任意位置使用 `nil` 一律报 `[SPEC002]`）。
- **`[SPEC003]` `actorspec.Eval` 枚举分支穷尽性（Exhaustive Outcome Switch）**：每个 `switch actorspec.Eval(s.dom.M(...))` 必须覆盖返回枚举类型的**全部** `const` 值，禁止 `default:` 兜底吞分支，禁止重复或遗漏任何一个枚举值。
- **`[SPEC004]` `query=true` 纯只读隔离**：`query=true` 动作严禁修改 `s.ctrl.*`，严禁调用 `Emit`、`WakeSelf`、`ScheduleReminder`、`CancelReminder` 或 `s.fx.*`。
- **`[SPEC005]` 锁内无阻塞 I/O 与禁止显式自发 `Emit`**：`s.Emit` 的 `targetActor` 若等于自身 `ir.ActorType`，报 `[SPEC005]`（自唤醒必须用 `s.WakeSelf`）；`s.Emit` 的 `kv` 参数个数必须为偶数且偶数位 key 必须为非空字符串字面量。
- **`[SPEC006]` 跨切片点重装后置校验与切点位置约束**：① 在深层嵌套 `if`/`switch` 内调用 `s.fx.*` / `WakeSelf` / `ScheduleReminder` / `CancelReminder` 报 `[SPEC006]`；② 当 `Stage[k]` 以 `CutEffectsCall` 切开并进入含状态变更或 `Emit` 的 `Stage[k+1]` 时，`Stage[k+1]` 头部第一条语句必须是 `s.Require(...)`（强制在重新拿锁 `LoadEnvelope` 后校验并发纪元/阶段未被篡改！）。
- **`[SPEC007]` 目标动作与提醒绑定合法性**：`s.WakeSelf(targetMethod, ...)` 引用的 `targetMethod` 必须是本规格已声明的 `query=false` `//erya:rpc` 动作名；若动作使用了 `s.ScheduleReminder("foo", ...)`（且 `"foo" != ir.AckReminderName`），本规格中必须存在某个 `//erya:rpc ... reminder=foo` 动作承接该提醒回调！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestLoadAndValidate_ValidMultiStageSpec`：构造覆盖 `SingleFlight`、`Eval` 双分支 `BranchRequire`、`Emit`、顶层 `s.fx` 切点 + 重入 `s.Require`、条件 `if cond { s.WakeSelf(...) }`、`ScheduleReminder`/`CancelReminder`、`query=true`、`//tla:invariant` 与 `//tla:liveness` 的完整正例规格，断言解析出的 `Stages` 数量、`CutReason` 与 `CutGuard` 100% 精确；
2. `TestValidateIR_AllSevenViolations`：表驱动逐条构造违反 `[SPEC001]` 至 `[SPEC007]` 的 7 份坏规格源码，断言每份均返回对应 `"[SPEC00X]"` 错误码与精确行号；
3. `TestSpecParser_Adversarial`：覆盖奇数个 `Emit` kv 参数、带 `default:` 的假穷尽 `switch`、`WakeSelf` 指向不存在或 `query=true` 的方法、`ScheduleReminder` 无人监听、`EffectsCall` 后忘写重入 `s.Require`。

```powershell
gofmt -w ./tools/specgen
go vet ./...
go test -race -count=1 -v ./tools/specgen/...
```
