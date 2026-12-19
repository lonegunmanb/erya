# 分片 003：`internal/relay` 每键有序接力总线与同步自调用死锁拦截器

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§4。
> **前置依赖**：`001`（`internal/protocol`）、`002`（`internal/actorrt`）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC), S=4, G=0 => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片独立交付跨 Actor 异步发件箱接力总线与唤醒合并器 `internal/relay`（与 `internal/daprhost` 彻底解耦，零外部进程依赖，纯 Tier 1 内存高并发测试闭环）：
1. **`ActorInvoker` 与 `RelayBus`**：接收 `protocol.OutboxEnvelope`，以 `DefaultStepRPCTimeout` 调用目标 Actor 方法，用 `protocol.ClassifyAckVerdict` 判定毒丸 vs 可重试故障，并以 `DefaultFastActorRPCTimeout` 回调发送方 Actor 的 `AckOutbox`。
2. **`WakeBus` 与 `InMemoryBus`**：实现 `protocol.Publisher`；对 Outbox 按 `(TargetActorType, TargetActorID)` 独立串行 worker 保序投递（不同 Actor 实例并行互不阻塞）；对 `WakeEnvelope` 按 `(TargetActorType, TargetActorID, TargetMethod)` 单飞合并（运行期间新到达的唤醒置 `pending = true`，绝不无限堆协程），并支持 `Close()` 优雅停机排空。
3. **`NewTurnLockedInvoker`**：在 Context 中跟踪当前调用链持有的 `(actorType, actorID)` 回合锁栈，一旦检测到同步自调用（`A -> A`）或环路重入（`A -> B -> A`），立即返回 `ErrReentrantTurnDeadlock`，在单测期 100% 抓出任何违背异步 `WakeSelf`/`Emit` 铁律的死锁隐患。

- **严禁触碰的边界**：严禁修改 `001`/`002` 已冻结的接口签名；严禁在本分片启动 `daprd` 外部进程（留给 `004`）。

---

## 2. 精确文件清单（共 5 个文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/relay/invoker.go` | `relay` | `ActorInvoker` 接口、`ErrReentrantTurnDeadlock` 与 `NewTurnLockedInvoker` |
| Create | `internal/relay/bus.go` | `relay` | `BusOptions`、`RelayBus`（`HandleOutbox`：目标投递 + 毒丸分类 + `AckOutbox` 回写） |
| Create | `internal/relay/wake.go` | `relay` | 单飞合并唤醒状态机 `WakeCoalescer`（`Trigger` + `Close`） |
| Create | `internal/relay/inmem.go` | `relay` | `InMemoryBus`（实现 `protocol.Publisher`，每目标键串行 Outbox worker + `WakeCoalescer`） |
| Create | `internal/relay/relay_test.go` | `relay_test` | 保序接力、单飞唤醒合并、同步重入死锁拦截与五轴对抗测试 `TestRelay_Adversarial` |

---

## 3. 保姆级实现细则（跨分片冻结签名，逐字照做）

### 3.1 `internal/relay/invoker.go` 精确定义

```go
package relay

import (
	"context"
	"errors"
	"fmt"
)

var ErrReentrantTurnDeadlock = errors.New("relay: synchronous re-entrant actor turn deadlock detected")

// ActorInvoker abstracts Dapr InvokeActor and in-memory test routers.
type ActorInvoker interface {
	InvokeActor(ctx context.Context, actorType, actorID, method string, jsonPayload []byte) ([]byte, error)
}

// EnterTurnFunc marks (actorType, actorID) as held on the returned context until release() is called.
type EnterTurnFunc func(ctx context.Context, actorType, actorID string) (context.Context, func())

func NewTurnLockedInvoker(base ActorInvoker) (ActorInvoker, EnterTurnFunc)
```
- `NewTurnLockedInvoker` 实现要点：
  - 使用私有 `type heldTurnsKey struct{}` 在 `ctx` 中携带不可变切片 `[]string`（每项为 `actorType + "/" + actorID`），切勿在多协程共享切片上原地 `append` 造成并发写竞争；
  - `InvokeActor` 检查 `targetKey := actorType + "/" + actorID` 是否已在 `ctx` 的 `held` 列表中：
    - 若已存在：直接返回 `nil, fmt.Errorf("%w: chain %v -> %s.%s", ErrReentrantTurnDeadlock, held, targetKey, method)`；
    - 若不存在：将新切片 `append(slices.Clone(held), targetKey)` 注入子 `childCtx` 后委托给 `base.InvokeActor(childCtx, actorType, actorID, method, jsonPayload)`。

---

### 3.2 `internal/relay/bus.go` 精确定义

```go
type BusOptions struct {
	StepRPCTimeout  time.Duration // <=0 时默认 protocol.DefaultStepRPCTimeout (30s)
	AckRPCTimeout   time.Duration // <=0 时默认 protocol.DefaultFastActorRPCTimeout (5s)
	WakeDelay       time.Duration // <0 时置 0；==0 时默认 protocol.DefaultRelayWakeDelay (10ms)；测试可显式传 NoWakeDelay
	DisableWakeWait bool          // true 时 WakeDelay 强制为 0，单测零等待
}

type RelayBus struct { /* invoker + opts */ }

func NewRelayBus(invoker ActorInvoker, opts BusOptions) *RelayBus
```

`HandleOutbox(ctx context.Context, env protocol.OutboxEnvelope) protocol.AckVerdict` 执行步骤：
1. 若 `env.MessageID == ""` 或 `env.TargetActorType == ""` 或 `env.TargetMethod == ""`，直接返回 `protocol.AckStaleOrDeleted`；
2. 构造 `stepCtx, cancel := context.WithTimeout(ctx, b.opts.StepRPCTimeout)`（`defer cancel()`），调用：
   `rawResp, invokeErr := b.invoker.InvokeActor(stepCtx, env.TargetActorType, env.TargetActorID, env.TargetMethod, env.Payload)`；
3. 调用 `verdict := protocol.ClassifyAckVerdict(env.Boundary, rawResp, invokeErr)`；
4. 若 `env.SenderActorType != "" && env.SenderActorID != ""`：
   - 序列化 `ackBytes, _ := json.Marshal(protocol.AckOutboxReq{MessageID: env.MessageID, Verdict: verdict})`；
   - 以 `ackCtx, ackCancel := context.WithTimeout(context.WithoutCancel(ctx), b.opts.AckRPCTimeout)` 回调发送方：
     `_, _ = b.invoker.InvokeActor(ackCtx, env.SenderActorType, env.SenderActorID, "AckOutbox", ackBytes)`；
   - 注意：因为分片 `002` 的 `FlushHeadOutbox` 在发消息前已注册 `AckReminderName`，即便此处 `AckOutbox` 因瞬时故障失败或 `verdict == AckRetryableError` 保留了队首项，发送方的持久化提醒器也会兜底再次触发 `FlushHeadOutbox`，绝无丢消息死锁！
5. 返回 `verdict`。

---

### 3.3 `internal/relay/wake.go` 与 `internal/relay/inmem.go` 精确定义

```go
type InMemoryBus struct { /* ... */ }

var _ protocol.Publisher = (*InMemoryBus)(nil)

func NewInMemoryBus(invoker ActorInvoker, opts BusOptions) *InMemoryBus
func (b *InMemoryBus) PublishOutbox(ctx context.Context, env protocol.OutboxEnvelope) error
func (b *InMemoryBus) PublishWake(ctx context.Context, wake protocol.WakeEnvelope) error
func (b *InMemoryBus) Close() error
```
- **关键并发模型（禁止在调用者锁或调用栈内同步直调 `InvokeActor`！）**：
  1. `PublishOutbox`：
     - 若总线已 `Close()`，返回 `ErrBusClosed`；
     - 按 `targetKey := env.TargetActorType + "/" + env.TargetActorID` 获取或创建该目标键专属的有界缓冲队列/链表 + 单个后台投递 goroutine（`sync.WaitGroup` 追踪），**立刻非阻塞返回 `nil`**；
     - 后台 worker 按 FIFO 顺序逐条执行 `b.relay.HandleOutbox(b.bgCtx, item)`，从而保证同一目标 Actor 实例收到的 Outbox 严格保序，且不同目标 Actor 并行投递。
  2. `PublishWake`（单飞合并 `WakeCoalescer`）：
     - 以 `wakeKey := wake.TargetActorType + "/" + wake.TargetActorID + "/" + wake.TargetMethod` 为键维护状态 `{running bool, pending bool}`；
     - 若 `running == true`：仅置 `pending = true` 后立即返回 `nil`（100 次风暴唤醒最多触发“当前 1 次 + 尾部补跑 1 次” = **至多 2 次** `InvokeActor`）；
     - 若 `running == false`：置 `running = true, pending = false`，启动 1 个 `wg` 追踪的后台 goroutine 循环：可选等待 `WakeDelay`（监听 `stopCh`）→ 调用 `invoker.InvokeActor(stepCtx, TargetActorType, TargetActorID, TargetMethod, []byte("{}"))` → 加锁检查 `if !entry.pending { entry.running = false; delete(entries, wakeKey); return }`，否则清 `entry.pending = false` 继续下一轮。
  3. `Close()`：幂等关闭 `stopCh`/标记 `closed = true`，等待 `wg.Wait()` 排空所有在途 worker 协程，确保 `-race` 下零 goroutine 泄漏。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestRelay_TurnLockedInvokerBlocksSelfAndCycleReentrancy`：断言 `A -> A` 直接自调用与 `A -> B -> A` 跨 Actor 同步环路均立即返回 `errors.Is(err, ErrReentrantTurnDeadlock)`，而 `A -> B` 与平行 `A -> B` + `A -> C` 正常放行；
2. `TestRelay_PerTargetFIFOAndCrossTargetParallelism`：向 `(SpaceActor, "s1")` 连续投递 5 条消息、同时让 `(SpaceActor, "s2")` 阻塞在 channel 上，断言 `"s1"` 按 `1..5` 严格顺序全部投递并回调发送方 `AckOutbox` 消账，不被 `"s2"` 队头阻塞；
3. `TestRelay_WakeSingleFlightCoalescing`：当目标 `TryDispatch` 第 1 次执行阻塞在屏障 channel 时，并发轰击 50 次 `PublishWake`，释放屏障后断言底层 `InvokeActor` 总调用次数**精确等于 `2`**（在途 1 次 + 合并补跑 1 次）；
4. `TestRelay_Adversarial`：覆盖毒丸 `ErrorCode: "AGENT_MODE_REJECTED"` 直接回写 `AckStaleOrDeleted`（不死循环重试）、目标网络超时回写 `AckRetryableError`、`Close()` 后拒绝新发布且无竞态（`-race`）、非法空 `OutboxEnvelope` 安全防御。

```powershell
gofmt -w ./internal/relay
go vet ./...
go test -race -count=1 -v ./internal/relay/...
```
