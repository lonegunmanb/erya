# 分片 021：`internal/actorhost` 三大 Actor 统一宿主装配（`MemCluster` 零外部进程联调 + Tier 2 真实 `daprhost` SQLite 集成）

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2.2、§4.2。
> **前置依赖**：`017`（`EventJournalActor`）、`018`（`SpaceCatalogActor`）、`019`（`SpaceActor`）与 Stage 1（`internal/actorrt`、`internal/relay`、`internal/daprhost`）。
> **工作量预算**：`C=3, B=3, L=0 (0 LOC touched), S=2, G=2 (Tier 2 daprhost) => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片作为 Stage 3（L2 Actor 层）的收官集成底座，将 `EventJournalActor`、`SpaceCatalogActor` 与 `SpaceActor` 统一装配进可复用的宿主包 `internal/actorhost`，让下一阶段的 REST/WebSocket 与 CLI 直接消费统一句柄而无需重复写任何 Dapr 回调、Outbox 载荷装配或路由胶水：
1. **统一 Outbox 载荷装配器（`transformers.go`）**：利用 Stage 1 `actorrt.Config.TransformOutgoing` 在不手改任何 `*_actor.gen.go` 的前提下，把 `SpaceActor` 与 `SpaceCatalogActor` 发出的 `SPACE_TO_JOURNAL`、`SPACE_TO_CATALOG`、`SYMLINK_PROJECTION`、`CATALOG_TO_SPACE` Outbox 信封用最新 `Domain` 状态富化为目标 Actor 可直接反序列化执行的完整 JSON 请求体！
2. **Tier 1 零外部进程集群测试底座（`mem_cluster.go`）**：将三大 Actor 挂载到 `actorrt.MemHarness` + `relay.NewInMemoryBus` + **`relay.NewTurnLockedInvoker`**（铁律验证整个集群任意跨 Actor 链路零同步重入死锁！），提供强类型门面方法（`Catalog()`, `Space(path)`, `Journal()`, `Close()`）。
3. **Tier 2 真实 `daprhost` 生产宿主（`dapr_host.go`）**：启动监听 `127.0.0.1:0` 的 `github.com/dapr/go-sdk/service/http` Actor 回调服务（校验 `dapr-api-token == AppAPIToken`！）、注册三大 Actor 工厂与基于 `daprclient.Client` 的 `ReminderScheduler` / `ActorInvoker`，启动 `daprhost.Manager`（默认 `state.sqlite` 含 `cleanupInterval: "0s"` 修复），并在 `//go:build integration` 测试中验证真实跨 Actor 持久化和冷重启无损恢复！

---

## 2. 精确文件清单（共 6 个新增文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/actorhost/transformers.go` | `actorhost` | `SpaceOutboxTransformer` 与 `CatalogOutboxTransformer`（`actorrt.Config.TransformOutgoing` 富载荷装配） |
| Create | `internal/actorhost/mem_cluster.go` | `actorhost` | `MemCluster`：三大 Actor + `MemHarness` + `InMemoryBus` + `NewTurnLockedInvoker` 内存集群 |
| Create | `internal/actorhost/dapr_host.go` | `actorhost` | `HostOptions`、`DaprActorHost`：Dapr HTTP Actor 回调服务、双 Token 校验、`daprhost.Manager` 与 Dapr `ActorInvoker`/`ReminderScheduler` |
| Create | `internal/actorhost/dapr_adapters.go` | `actorhost` | `daprClientInvoker`（`InvokeActor`）与 `daprReminderScheduler`（`RegisterActorReminder`/`UnregisterActorReminder`） |
| Create | `internal/actorhost/cluster_test.go` | `actorhost_test` | Tier 1 全链路端到端测试（四幕剧 + `Outbox->Journal` + `SyncFootprint` + `RW` 软链接写穿投影/断链）与 `TestActorHost_Adversarial` |
| Create | `internal/actorhost/dapr_integration_test.go` | `actorhost_test` | `//go:build integration` Tier 2：真实 `scheduler + daprd`（SQLite）启动、三大 Actor 真实 RPC 落盘、停机冷重启恢复 |

---

## 3. 保姆级实现细则（跨 Actor 路由与 Dapr 回调精确规范）

### 3.1 `transformers.go` 富载荷装配规则（读取 `CatalogDomain` / `SpaceDomain` 暂存字段 + 落账后 `ctrl`！）

- `CatalogOutboxTransformer(ctrl catalog.CatalogCtrl, dom catalog.CatalogDomain, env protocol.OutboxEnvelope) protocol.OutboxEnvelope`：
  - 当 `env.TargetMethod == "AppendBatch"`：从 `dom.LastEvent` 取出最新认知事件，封装为 `journal.AppendBatchReq{MessageID: env.MessageID, Events: []domain.CognitiveEvent{*dom.LastEvent}}`；
  - 当 `env.TargetMethod == "ReceiveProjection"`（断链广播）：从 `dom.LastUnlinked` 取出被断链的 `SymlinkDef`，封装为 `space.ReceiveProjReq{SpacePath: env.TargetActorID, Unlinked: true, LinkID: dom.LastUnlinked.LinkID, Epoch: dom.LastUnlinked.Epoch}`。
- `SpaceOutboxTransformer(ctrl space.SpaceCtrl, dom space.SpaceDomain, env protocol.OutboxEnvelope) protocol.OutboxEnvelope`：
  - 当 `env.TargetMethod == "AppendBatch"`：直接读取 `dom.LastEvents` 封装为 `journal.AppendBatchReq{MessageID: env.MessageID, Events: dom.LastEvents}`；
  - 当 `env.TargetMethod == "SyncFootprint"`：封装为 `catalog.SyncFootprintReq{SpacePath: dom.State.SpacePath, SpaceState: dom.State.Clone()}`；
  - 当 `env.TargetMethod == "ReceiveProjection"`：按 `dom.PendingProjections[viaSpace][linkID]` 两级映射取出经 `domain.BuildSymlinkProjection` 脱敏过滤后的 `PendingProjPayload`（同一 via 可并存多个 LinkID 快照，不得假设每 via 只有一份）（**切勿用 `domain.EffectiveBaselineFacts`，那只含入站事实！**），并**直接读取落账后 `ctrl.RevisionEpoch`**（而非 `env.Payload["rev_epoch"]`）封装为 `space.ReceiveProjReq{SpacePath: env.TargetActorID, LinkID: proj.LinkID, Epoch: ctrl.RevisionEpoch, Facts: proj.Facts}`。

---

### 3.2 `mem_cluster.go` 与 `dapr_host.go` 冻结公开 API

```go
package actorhost

type MemCluster struct { /* harnesses + InMemoryBus + TurnLockedInvoker */ }

func NewMemCluster(bootstrapAdminUserID string) (*MemCluster, error)
func (c *MemCluster) Catalog() *catalog.SpaceCatalogActor
func (c *MemCluster) Space(spacePath string) *space.SpaceActor
func (c *MemCluster) Journal() *journal.EventJournalActor
func (c *MemCluster) WaitOutboxDrained(timeout time.Duration) error // 轮询所有活跃 Actor 内存信封 Outbox 全部清空（测试同步用，禁盲 sleep）
func (c *MemCluster) Close() error

type HostOptions struct {
	AppID                 string                // 为空默认 "erya-actorhost"
	StateDir              string                // 必填
	Store                 daprhost.StoreBackend // 为空默认 StoreSQLite
	PostgresConnectionStr string
	BootstrapAdminUserID  string                // 为空默认 "user:admin"
	DaprdBin              string
	SchedulerBin          string
}

type DaprActorHost struct { /* http.Server + daprhost.Manager + invoker */ }

func StartDaprActorHost(ctx context.Context, opts HostOptions) (*DaprActorHost, error)
func (h *DaprActorHost) Manager() *daprhost.Manager
func (h *DaprActorHost) Invoker() relay.ActorInvoker
func (h *DaprActorHost) Stop(ctx context.Context) error
```
- **Dapr HTTP Actor 回调服务安全铁律（`dapr_host.go`）**：
  - 使用 `net.Listen("tcp", "127.0.0.1:0")` 分配本地空闲端口 `appPort`，在 Dapr HTTP 回调路由外层包裹中间件校验 `r.Header.Get("dapr-api-token") == mgr.AppAPIToken()`（防本地未授权进程直调 Actor 回调！），使用 `daprhttp.NewServiceWithMux` 注册 `SpaceCatalogActor`、`SpaceActor`、`EventJournalActor` 三个 Actor 工厂（每个工厂返回全新 Actor 实例，天然隔离每实例 `actorrt.Runtime`！）；
  - 先启动 HTTP 回调监听，再调用 `mgr.Start(ctx)`（此时 `AppPort = appPort` 自动触发 `daprhost` 的 Actor Placement 就绪等待！）。

---

## 4. 必测 TDD 用例与验收门禁命令

1. **Tier 1（`cluster_test.go`）**：
   - `TestMemCluster_EndToEndCognitivePipelineAndSymlinkProjection`：通过 `MemCluster` 完整跑通：管理员在 `SpaceCatalogActor` 创建 `/china/pudong`（`AUTOPILOT`）与 `/overseas/sg` 并建 `RW` 软链接 → 写穿至宿主 `SpaceActor("/china/pudong")` 入账《四个号码出现之前》证据 → `WaitOutboxDrained` → 断言 `EventJournalActor.PollEvents` 收到有序事件、`SpaceCatalogActor` 同步了实体足迹、`SpaceActor("/overseas/sg")` 自动收到投影并可推导出关联结论 → 管理员在 `SpaceCatalogActor` 断链后，`/overseas/sg` 投影自动撤回！
   - `TestActorHost_Adversarial`：验证 `TurnLockedInvoker` 在整个集群联调中 0 死锁触发、重复投递 `Outbox` 到 `EventJournalActor` 幂等不产生重复游标、`DaprActorHost` 无效 `HostOptions`（空 `StateDir`）Fail-Closed 报错。
2. **Tier 2（`dapr_integration_test.go`，`//go:build integration`）**：
   - `TestDaprActorHost_SQLitePersistenceAcrossRestart`：在 `t.TempDir()` 启动真实 `DaprActorHost`（`scheduler + daprd` + SQLite），通过 `h.Invoker()` 调用 `SpaceCatalogActor` 创建空间与 `EventJournalActor` 追加事件；`Stop` 彻底关闭后再于同一 `StateDir` 重新 `StartDaprActorHost`，断言先前创建的空间与日志事件冷重启后 100% 完整可读！

```powershell
go run ./scripts/check-go-quality.go
go test -tags integration -count=1 -v ./internal/actorhost/...
```
