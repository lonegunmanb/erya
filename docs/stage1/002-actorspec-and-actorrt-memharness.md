# 分片 002：`internal/actorspec` 编译期标记原语与 `internal/actorrt` 单键运行时底座

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§4。
> **前置依赖**：`001`（`internal/protocol`）。
> **工作量预算**：`C=4, B=3, L=0 (0 LOC), S=4, G=0 => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片构建供 `contracts/actors/*_spec.go` 导入的零运行时 AST 标记包 `internal/actorspec`，以及供分片 `006` 生成的 `*_actor.gen.go` 调用的受控 Actor 运行时与内存测试底座 `internal/actorrt`：
1. **`internal/actorspec`**：零第三方依赖（仅标准库 `cmp`、`time`），冻结 `Domain`、`Effects`、`Ctx`、`Eval`、`DomainResp`、`PinID` 及 `Set*`/`Seq*`/`Map*`/`Implies`/`OutboxEmpty` 编译期标记函数（注意提醒为纯命名零载荷 `ScheduleReminder(name string, ttl time.Duration)`，与 TLA+ `reminders \subseteq ReminderNames` 100% 同构）。
2. **`internal/actorrt`**：基于 `github.com/dapr/go-sdk/actor`（`v1.16.0`）与 `internal/protocol` 实现单键原子信封 `PersistedEnvelope[TCtrl, TDom]`（State Key = `"erya:actor:envelope"`）、实例级 `Runtime[TCtrl, TDom]`、`SaveAtomic`（失败强制调用 `sm.Flush(ctx)`）、`SkipUnchangedSave`、**投递前先挂 `AckReminderName` 的崩溃安全 `FlushHeadOutbox`**、`AckOutbox`、免 `daprd` 内存测试底座 `MemHarness` 与 `-tags with_tla` NDJSON 跃迁轨迹输出器。

- **严禁触碰的边界**：严禁修改 `tools/hookspurity` 或 `internal/protocol`；严禁创建顶层 `cmd/`。

---

## 2. 精确文件清单（共 9 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/actorspec/markers.go` | `actorspec` | 冻结编译期标记接口与容器/逻辑泛型函数签名 |
| Create | `internal/actorrt/envelope.go` | `actorrt` | `KeyActorEnvelope`、错误哨兵、`PersistedEnvelope`、`CloneDomain`、`SortedKeys` 与不可变容器纯函数 |
| Create | `internal/actorrt/runtime.go` | `actorrt` | `ReminderScheduler`、`FallbackHandler`、`Config[TCtrl, TDom]`、每实例 `Runtime[TCtrl, TDom]` 完整实现 |
| Create | `internal/actorrt/mem_harness.go` | `actorrt` | `MemStateManager`（双层缓存 + 故障注入）、`MemReminderScheduler` 与 `MemHarness[TActor]` 完整公开 API |
| Create | `internal/actorrt/trace_nop.go` | `actorrt` | `//go:build !with_tla` 零开销 `EmitTransitionTrace` 空实现 |
| Create | `internal/actorrt/trace_tla.go` | `actorrt` | `//go:build with_tla` NDJSON 状态跃迁轨迹写入器（支持 `SetTraceWriter` 或 `ERYA_TLA_TRACE_FILE`） |
| Create | `internal/actorrt/runtime_test.go` | `actorrt_test` | 运行时核心功能与五轴对抗测试 `TestActorRuntime_Adversarial` |
| Create | `internal/actorrt/trace_tla_test.go` | `actorrt_test` | `//go:build with_tla` NDJSON 轨迹输出格式与并发写入安全单测 |
| Modify | `go.mod` / `go.sum` | — | 引入 `github.com/dapr/go-sdk`（`v1.16.0`）并执行 `go mod tidy` |

---

## 3. 保姆级实现细则（跨分片冻结签名，逐字对齐）

### 3.1 `internal/actorspec/markers.go` 完整冻结源码（分片 `005` 解析器将逐字匹配！）

```go
package actorspec

import (
	"cmp"
	"time"
)

type Domain interface{ IsActorDomain() }
type Effects interface{ IsActorEffects() }

type Ctx struct{}

func (c *Ctx) Require(cond bool)                                                    {}
func (c *Ctx) BranchRequire(cond bool)                                              {}
func (c *Ctx) SingleFlight()                                                        {}
func (c *Ctx) Emit(boundary, targetActor, targetID, targetMethod string, kv ...any) {}
func (c *Ctx) WakeSelf(targetMethod, reason string)                                 {}
func (c *Ctx) ScheduleReminder(name string, ttl time.Duration)                      {}
func (c *Ctx) CancelReminder(name string)                                           {}

func Eval[TOut comparable](call TOut, err ...error) TOut { return call }
func DomainResp[TResp any]() TResp                       { var z TResp; return z }
func PinID[T comparable](id T) T                         { return id }

func SetHas[T cmp.Ordered](set []T, item T) bool { return false }
func SetLen[T cmp.Ordered](set []T) int          { return 0 }
func SetPeek[T cmp.Ordered](set []T) T           { var z T; return z }
func SetAdd[T cmp.Ordered](set *[]T, item T)     {}
func SetDel[T cmp.Ordered](set *[]T, item T)     {}

func SeqLen[T comparable](seq []T) int             { return 0 }
func SeqHas[T comparable](seq []T, item T) bool    { return false }
func SeqHead[T comparable](seq []T) T              { var z T; return z }
func SeqTail[T comparable](seq []T) []T            { return nil }
func SeqAppend[T comparable](seq []T, item T) []T  { return nil }
func SeqPrepend[T comparable](item T, seq []T) []T { return nil }
func SeqRemove[T comparable](seq []T, item T) []T  { return nil }

func MapGet[K cmp.Ordered, V any](m map[K]V, key K) V      { var z V; return z }
func MapSet[K cmp.Ordered, V any](m *map[K]V, key K, val V) {}

func Implies(lhs, rhs bool) bool { return !lhs || rhs }
func OutboxEmpty() bool          { return true }
```

---

### 3.2 `internal/actorrt/envelope.go` 精确定义（分片 `006` 生成代码直接调用！）

```go
package actorrt

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const KeyActorEnvelope = "erya:actor:envelope"

var (
	ErrGuardRejected           = errors.New("actorrt: precondition guard rejected")
	ErrBranchContractViolation = errors.New("actorrt: domain outcome violated BranchRequire contract")
	ErrUndeclaredOutcome       = errors.New("actorrt: undeclared domain outcome enum value")
)

type PersistedEnvelope[TCtrl any, TDom any] struct {
	Control       TCtrl                     `json:"control"`
	Domain        TDom                      `json:"domain"`
	Outbox        []protocol.OutboxEnvelope `json:"outbox,omitempty"`
	NextOutboxSeq uint64                    `json:"next_outbox_seq,omitempty"`
}
```

必须提供以下纯函数（**全部返回新分配副本，严禁原地修改入参切片或 Map**）：
- `CloneDomain[TDom any](dom TDom) (TDom, error)`：若 `any(dom)` 实现 `interface{ Clone() TDom }` 则直接返回 `.Clone(), nil`；否则通过 `json.Marshal` + `json.Unmarshal` 深拷贝。
- `SortedKeys[K cmp.Ordered, V any](m map[K]V) []K`：提取全部键，`slices.Sort(keys)` 后返回（空 Map 返回 `nil`）。
- 集合纯函数（底层为**严格升序且无重复元素**的 `[]T`）：
  - `SetHas[T cmp.Ordered](set []T, item T) bool`
  - `SetLen[T cmp.Ordered](set []T) int`
  - `SetPeek[T cmp.Ordered](set []T) T`（非空返回 `set[0]`，空返回零值）
  - `SetInsert[T cmp.Ordered](set []T, item T) []T`（克隆、去重插入并 `slices.Sort`）
  - `SetRemove[T cmp.Ordered](set []T, item T) []T`（克隆并移除匹配元素）
- 序列纯函数（FIFO 有序 `[]T`）：
  - `SeqLen[T comparable](seq []T) int`
  - `SeqHas[T comparable](seq []T, item T) bool`
  - `SeqHead[T comparable](seq []T) T`（空返回零值）
  - `SeqTail[T comparable](seq []T) []T`（长度 `<= 1` 返回 `nil`，否则返回 `slices.Clone(seq[1:])`）
  - `SeqAppend[T comparable](seq []T, item T) []T`（克隆并追加末尾）
  - `SeqPrepend[T comparable](item T, seq []T) []T`（新切片首元素为 `item`，后接 `seq`）
  - `SeqRemove[T comparable](seq []T, item T) []T`（移除所有等于 `item` 的元素，保持其余顺序）
- 映射纯函数：
  - `MapGet[K cmp.Ordered, V any](m map[K]V, k K) V`（`m == nil` 安全返回零值）
  - `MapSet[K cmp.Ordered, V any](m map[K]V, k K, v V) map[K]V`（`cp := maps.Clone(m); if cp == nil { cp = make(map[K]V, 1) }; cp[k] = v; return cp`）

---

### 3.3 `internal/actorrt/runtime.go` 精确签名与防踩坑细则

> **[!IMPORTANT] 每 Actor 实例独占 `Runtime`（防跨实例 `lastSave` 串扰）**：
> Dapr Actor 工厂为每个 `actorID` 创建独立的 Actor 结构体实例。分片 `006` 生成的 `New<Name>Actor(cfg actorrt.Config[...], ...)` 会在**每个 Actor 实例内部**调用 `actorrt.NewRuntime(cfg)` 创建该实例专属的 `*actorrt.Runtime[TCtrl, TDom]`，从而天然隔离 `lastSave` JSON 基准缓存，绝不在多个 `actorID` 之间共享同一个 `*Runtime` 指针！

```go
type ReminderScheduler interface {
	RegisterReminder(ctx context.Context, actorType, actorID, reminderName string, dueTime, period time.Duration) error
	UnregisterReminder(ctx context.Context, actorType, actorID, reminderName string) error
}

type FallbackHandler struct {
	DeliverOutbox func(ctx context.Context, env protocol.OutboxEnvelope) protocol.AckVerdict
}

type Config[TCtrl any, TDom any] struct {
	ActorType         string
	Boundary          protocol.HandoffBoundary
	AckReminderName   string
	AckRetryPeriod    time.Duration
	ReminderScheduler ReminderScheduler
	RelayPublisher    protocol.Publisher
	TransformOutgoing func(ctrl TCtrl, dom TDom, env protocol.OutboxEnvelope) protocol.OutboxEnvelope
	Fallback          FallbackHandler
	SkipUnchangedSave bool
	RepairControl     func(ctrl *TCtrl) // json.Unmarshal 后修复 nil map 为非 nil 空 map
	BeforeSave        func(ctx context.Context, env *PersistedEnvelope[TCtrl, TDom]) error
	AfterCommit       func(ctx context.Context)
	AfterSaveError    func(ctx context.Context, env *PersistedEnvelope[TCtrl, TDom], err error)
}

type Runtime[TCtrl any, TDom any] struct { /* cfg + saveMu + lastSave []byte */ }

func NewRuntime[TCtrl any, TDom any](cfg Config[TCtrl, TDom]) *Runtime[TCtrl, TDom]
func (r *Runtime[TCtrl, TDom]) Config() Config[TCtrl, TDom]
```

`Runtime[TCtrl, TDom]` 必须导出以下 6 个精确方法（分片 `006` 生成代码将 1:1 调用）：
1. `LoadEnvelope(ctx context.Context, sm actor.StateManagerContext, initCtrl func() TCtrl, initDom func() TDom) (PersistedEnvelope[TCtrl, TDom], error)`：
   - 调用 `sm.Contains(ctx, KeyActorEnvelope)`；若不存在，返回 `{Control: initCtrl(), Domain: initDom()}`（不写存储）；
   - 若存在，先预设 `env := PersistedEnvelope[TCtrl, TDom]{Control: initCtrl(), Domain: initDom()}`，再调 `sm.Get(ctx, KeyActorEnvelope, &env)`：
     - **反序列化后修补**：因为 Go `encoding/json` 遇到 JSON `null` 会将预分配的 `map` 覆写回 `nil`，若 `r.cfg.RepairControl != nil`，必须调用 `r.cfg.RepairControl(&env.Control)`；同时遍历 `env.Outbox`，若 `string(env.Outbox[i].Payload) == "null"` 则归一化为 `nil`；
     - 将当前 `env` 编码进 `r.lastSave` 作为 `SkipUnchangedSave` 对比基线。
2. `StageOutbox(env *PersistedEnvelope[TCtrl, TDom], actorID string, boundary protocol.HandoffBoundary, targetActor, targetID, targetMethod string, payload any) error`：
   - `env.NextOutboxSeq++`；
   - `MessageID` 固定为 `fmt.Sprintf("%s:%s:%d", r.cfg.ActorType, actorID, env.NextOutboxSeq)`；
   - `payload` 通过 `json.Marshal` 编码为 `json.RawMessage`（`CreatedAt` 置零值 `time.Time{}` 或可选注入，不在纯逻辑里隐式耦合时区），追加至 `env.Outbox`。
3. `SaveAtomic(ctx context.Context, sm actor.StateManagerContext, actorID, action string, nextEnv PersistedEnvelope[TCtrl, TDom]) error`：
   - 若 `r.cfg.BeforeSave != nil`，先执行 `BeforeSave(ctx, &nextEnv)`；若失败，调 `sm.Flush(ctx)`（注意 `dapr/go-sdk/actor v1.16.0` 的 `Flush(ctx)` **无返回值**！）与 `AfterSaveError`，返回错误；
   - 若 `r.cfg.SkipUnchangedSave` 为 `true` 且 `json.Marshal(nextEnv)` 与 `r.lastSave` `bytes.Equal`，直接返回 `nil`（跳过 `Set`/`Save`）；
   - 执行 `sm.Set(ctx, KeyActorEnvelope, nextEnv)` 与 `sm.Save(ctx)`：**任一步失败必须立即调用 `sm.Flush(ctx)` 清空脏缓存**并触发 `AfterSaveError`；
   - 成功后更新 `r.lastSave`，并调用 `EmitTransitionTrace(r.cfg.ActorType, actorID, action, nextEnv.Control, len(nextEnv.Outbox))`。
4. `FlushHeadOutbox(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom) error`：
   - 在 `turnMu.Lock()` 内调用 `LoadEnvelope`：
     - 若 `len(env.Outbox) == 0`：在锁内若 `r.cfg.AckReminderName != "" && r.cfg.ReminderScheduler != nil`，调用 `_ = r.cfg.ReminderScheduler.UnregisterReminder(ctx, r.cfg.ActorType, actorID, r.cfg.AckReminderName)`；解锁后调 `AfterCommit` 返回 `nil`；
     - 若 `len(env.Outbox) > 0`：取 `head := env.Outbox[0]`（若 `TransformOutgoing != nil` 用最新 `env.Control, env.Domain` 刷新 `head`），然后**释放 `turnMu.Unlock()`**！
   - 解锁后先调 `AfterCommit`，随后按通道投递：
     - **前置挂提醒铁律（防异步丢消息或瞬时故障失联）**：只要 `r.cfg.AckReminderName != "" && r.cfg.ReminderScheduler != nil`，在调用 `RelayPublisher.PublishOutbox` **之前**必须先调用 `_ = r.cfg.ReminderScheduler.RegisterReminder(ctx, r.cfg.ActorType, actorID, r.cfg.AckReminderName, retryPeriod, retryPeriod)`（当 `AckRetryPeriod <= 0` 时取 `protocol.DefaultOutboxRetryPeriod`）！这样即便进程在投递途中崩溃，或 `RelayBus` 因目标暂时不可达未回调 `AckOutbox`，定时器到期后也会再次触发 `FlushHeadOutbox` 自愈重发；
     - 若 `RelayPublisher != nil`：调用 `_ = r.cfg.RelayPublisher.PublishOutbox(ctx, head)`；
     - 否则若 `Fallback.DeliverOutbox != nil`：同步调用 `verdict := Fallback.DeliverOutbox(ctx, head)` 并直接调用 `r.AckOutbox(..., &protocol.AckOutboxReq{MessageID: head.MessageID, Verdict: verdict})`。
5. `AckOutbox(ctx context.Context, turnMu *sync.Mutex, sm actor.StateManagerContext, actorID string, initCtrl func() TCtrl, initDom func() TDom, req *protocol.AckOutboxReq) (*protocol.AckOutboxResp, error)`：
   - `req == nil || req.MessageID == ""` 返回 `&protocol.AckOutboxResp{}, nil`；
   - 查 `protocol.LookupOutboxTransition(r.cfg.Boundary, protocol.OutboxPendingAck, req.Verdict)`（未知 `Boundary` 时回退用 `head.Boundary`，仍未知返回错误）；
   - 若 `!directive.ClearOutboxItem`（即 `AckRetryableError`）：在锁内确认队列是否非空；解锁后若非空且配了 `AckReminderName`，重挂 `RegisterReminder`，返回 `&protocol.AckOutboxResp{Cleared: false, Empty: isEmpty}, nil`；
   - 若 `directive.ClearOutboxItem`：在 `turnMu` 锁内查找 `MessageID == req.MessageID` 的元素：
     - 未找到（幂等重复 ACK）：解锁返回 `{Cleared: false, Empty: len(env.Outbox) == 0}, nil`；
     - 找到：记住 `wasHead := (idx == 0)`，从切片移除后调用 `r.SaveAtomic(ctx, sm, actorID, "AckOutbox", env)`；若此时 `len(env.Outbox) == 0`，在锁内注销 `AckReminderName`；解锁后若 `wasHead && remaining > 0`，立刻调用 `_ = r.FlushHeadOutbox(ctx, turnMu, sm, actorID, initCtrl, initDom)` 推进下一条！
6. `PublishWake(ctx context.Context, actorID, targetMethod, reason string)`：若 `r.cfg.RelayPublisher != nil`，调用 `_ = r.cfg.RelayPublisher.PublishWake(ctx, protocol.WakeEnvelope{TargetActorType: r.cfg.ActorType, TargetActorID: actorID, TargetMethod: targetMethod, Reason: reason})`。

---

### 3.4 `internal/actorrt/mem_harness.go` 冻结公开 API（供 `002` 与 `006` 测试直接复用！）

1. **`MemStateManager`**（完整实现 `github.com/dapr/go-sdk/actor.StateManagerContext` 全部 8 个方法：`Add`, `Get`, `Set`, `SetWithTTL`, `Remove`, `Contains`, `Save`, `Flush`）：
   - 内部维护 `mu sync.Mutex`、`committed map[string][]byte`、`staged map[string][]byte`、`deleted map[string]bool`、`failNext err`、`saveCount int`；
   - `Set` 将值 `json.Marshal` 后写入 `staged[key]`（并清 `deleted[key]`）；**`Get` 与 `Contains` 优先读 `staged`/`deleted`**（复刻真实 Dapr `cachedStateManager` 行为）；
   - `FailNextSave(err error)`：下一次 `Save` 返回 `err` 且**故意不清空 `staged`**！唯有调用方执行了 `Flush(ctx)` 才会清空 `staged` 与 `deleted`；
   - `SaveCount() int`：返回成功 `Save` 的累计次数。
2. **`MemReminderScheduler`**（实现 `ReminderScheduler`）：
   - `NewMemReminderScheduler() *MemReminderScheduler`
   - `HasReminder(actorType, actorID, name string) bool`
   - `ListReminders(actorType, actorID string) []string`（升序返回当前激活的提醒名列表）
3. **`MemHarness[TActor actor.ServerContext]`**：
   - `NewMemHarness[TActor actor.ServerContext](factory func() TActor) *MemHarness[TActor]`
   - `Reminders() *MemReminderScheduler`
   - `GetOrActivate(actorID string) TActor`：若实例未激活，调用 `factory()`，依次调用 `inst.SetID(actorID)` 与 `inst.SetStateManager(sm)`（每个 `actorID` 绑定持久化在 Harness 内的独立 `*MemStateManager`），缓存并返回实例；
   - `StateManager(actorID string) *MemStateManager`：获取指定 `actorID` 的底层 `*MemStateManager`（用于注入 `FailNextSave` 或断言 `SaveCount`）；
   - `SimulateDeactivate(actorID string)`：从活跃实例表删除 `actorID`（保留其 `*MemStateManager` 的 `committed` 数据，清空未提交 `staged`），下次 `GetOrActivate(actorID)` 将新建实例验证冷恢复；
   - `FireReminder(actorID, reminderName string) error`：获取或激活实例，若该提醒当前已在 `MemReminderScheduler` 注册且实例实现了 `actor.ReminderCallee`，调用 `callee.ReminderCall(reminderName, nil, "", "")`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestActorRuntime_SaveFailureFlushesStagedDirtyState`：注入 `FailNextSave` 后下一回合 `LoadEnvelope`，断言读回旧 `committed` 状态、零脏读；
2. `TestActorRuntime_FlushRegistersAckReminderBeforePublish`：断言 `FlushHeadOutbox` 在 `RelayPublisher.PublishOutbox` 被调用时 `MemReminderScheduler.HasReminder(..., "ack-retry")` **已经为 `true`**；连续入队 2 条 Outbox 未 ACK 第 1 条前绝不发第 2 条；第 2 条消账后自动注销提醒；
3. `TestActorRuntime_SimulateDeactivateAndNilMapRepair`：验证 JSON 中 `map` 字段为 `null` 时 `RepairControl` 自动修复为非 `nil` 空 `map`，冷卸载后无损恢复，且 `SkipUnchangedSave: true` 时无变更回合 `SaveCount()` 不增加；
4. `TestActorRuntime_Adversarial`：覆盖空/重复 `AckOutboxReq.MessageID`、`BeforeSave` 报错回滚、`TransformOutgoing` 动态刷新、多 `actorID` 独立 `Runtime` 并发回合互斥（`-race`）与容器纯函数零原地切片篡改。

```powershell
gofmt -w ./internal/actorspec ./internal/actorrt
go vet ./...
go test -race -count=1 -v ./...
go test -tags with_tla -race -count=1 -v ./internal/actorrt/...
```
