# 切片 109：单机 `DaprActorHost` 合并挂载 `nib` 组件与三大 Actor

> **所属阶段**：Stage 9 · Wave C（单机单 `DaprActorHost` 合并宿主）  
> **前置依赖**：切片 `108`  
> **工作量预算**：`C=2, B=2, L=1 (daprhost/components.go 301 + actorhost/dapr_host.go 821 = 1122 LOC), S=3, G=2 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

解决 `erya server` 单机默认模式（`--in-memory=false`）下存在进程级 `processActorHostLease` 互斥锁、**严禁启动第二套 `daprhost.Manager` / 第二个 `daprd`** 的架构约束（修复对抗审查 **F7**），将 `nib` 所需的 Dapr 组件、PubSub 订阅与三大核心 Actor 无缝合并挂载至 `erya` 唯一的 `DaprActorHost`：

1. **Dapr 组件合并与严格遵守单 `actorStateStore: "true"` 不变量（`internal/daprhost/components.go`）**：
   - 在 `daprhost.Options`（存量 `components.go:23`）新增可选开关 `EnableEmbeddedNib bool`；
   - **严守 Dapr 单 `actorStateStore: "true"` 红线**：每个 `daprd` sidecar 最多只允许 1 个组件声明 `actorStateStore: "true"`，`erya` 既有的 `components/statestore.yaml`（`daprhost.StateStoreName = "statestore"`）已承担全局 Actor 状态存储，Dapr Actor Runtime 会自动按 `appID||actorType||actorID||key` 隔离 `erya` 与 `nib` 各自 3 大 Actor 的状态（共享 `busyTimeout: "5s"`，零键空间冲突）；
   - 当 `EnableEmbeddedNib == true` 时，在组件目录生成独立命名的 `nib-*.yaml`（绝不覆盖 `erya` 的 `statestore.yaml`/`pubsub.yaml`）：
     - `nib-statestore.yaml`（组件名 `sofa-statestore`，指向 `<state-dir>/nib-kv-state.db`，**显式省略 `actorStateStore` 或设为 `"false"`**，仅供 `nib` 非 Actor KV 存储兼容）；
     - `nib-secrets.yaml`（组件名 `sofa-secrets`，`secretstores.local.file` 指向 `<state-dir>/keys/master-key.json`，并在生成 YAML 前自动创建 `0600` 权限合法 JSON `{"masterEncryptionKey":"<64-hex>"}`，避免 `daprd` 启动因文件缺失失败）；
     - `nib-pubsub.yaml`（组件名 `sofa-pubsub`，`pubsub.in-memory`，供 `nib` `DaprRelayBus` 与 Actor/Worker 事件主题使用）；
   - 当 `EnableEmbeddedNib == false` 时，不生成（并自动清理残留的）`nib-*.yaml`，保持生成组件清单与 Stage 1–8 **100% 字节级一致**。

2. **单一 `DaprActorHost` 合并注册 `nib` 三大 Actor、PubSub 订阅与生命周期排空（`internal/actorhost/dapr_host.go`）**：
   - 在 `actorhost.HostOptions`（存量 `dapr_host.go:38`）新增：
     - `EnableEmbeddedNib bool`（透传至 `daprhost.Options`，开启时校验 `ExtraServiceRegistrar != nil` 与合法 `StateDir`，否则 `Start` 直接 fail-closed 报错）；
     - `ExtraServiceRegistrar func(svc common.Service, provider func() daprclient.Client) (cleanup func(context.Context) error, err error)`：在 `daprhttp.NewServiceWithMux` 启动前，将 `nib` 的三大 Actor（`TaskActor`、`ProcessRegistryActor`、**`DependencyGateActor`**，对齐 `nib/actor/depgate/types.go:10`）以及 `sofa-pubsub` 主题订阅（`protocol.TopicActorBus`、`protocol.TopicActorWake` 等，经 `svc.AddTopicEventHandler`）挂载至同一个 `common.Service`，由 Dapr Go SDK 自动合并生成 `/dapr/config` 与 `/dapr/subscribe`；
     - `BeforeStop func(context.Context) error`：供上层调用方（切片 `110`）注册排空钩子（如先停本地 `TaskWorker`）；
   - **安全关停顺序（`DaprActorHost.Stop(ctx context.Context) error`）**：依次执行 `BeforeStop(ctx)` → `ExtraServiceRegistrar` 返回的 `cleanup(ctx)`（停用/清理已激活的 `nib` Actor 与中继总线，防止进程级 SDK Actor 缓存残留旧 `ClientProvider`）→ 既有 `actorActivationTracker` 停用 → 关闭 `daprd`/`scheduler` → 最后 `releaseLease()` 释放 `processActorHostLease`。

> **职责边界**：CLI 旗标 `--in-memory=true` 禁止内嵌 `nib` 的启动校验与 `TaskWorker` 实例编排归属切片 `110`（`internal/cli/server_cmd.go`），本切片严禁触碰 CLI 或 HTTP 处理器。

**严禁触碰**：`contracts/actors/*`、`tools/specgen/*`、`internal/domain/*`、`internal/collab/*`、`internal/server/*`、`internal/cli/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/daprhost/components.go` | 在 `daprhost.Options` 新增 `EnableEmbeddedNib`，生成非 `actorStateStore` 的 `nib-statestore.yaml`、合法 `0600` 密钥的 `nib-secrets.yaml` 与 `nib-pubsub.yaml`（存量 301 LOC）。 |
| `internal/actorhost/dapr_host.go` | 在 `actorhost.HostOptions` 新增 `EnableEmbeddedNib`、`ExtraServiceRegistrar` 与 `BeforeStop`，在唯一 `DaprActorHost` 合并挂载 `nib` 三大 Actor/PubSub 并在 `Stop(ctx)` 释放租约前完整排空（存量 821 LOC）。 |
| `internal/daprhost/components_nib_test.go` | 新增文件：验证单 `actorStateStore: "true"` 不变量、`0600` `master-key.json` 生成、关闭时清理残留 `nib-*.yaml` 与 YAML 合法性。 |
| `internal/actorhost/dapr_host_nib_test.go` | 新增文件：`/dapr/config` 与 `/dapr/subscribe` 合并断言、`HostOptions` 校验、`Stop(ctx)` 钩子顺序与 `TestDaprHostNibMerge_Adversarial`（含 `//go:build integration` 真实 `daprd` 冒烟）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `components_with_embedded_nib_preserves_single_actor_statestore_invariant`：`EnableEmbeddedNib=true` 生成 `nib-statestore.yaml`（`actorStateStore` 缺失或 `"false"`）、`nib-secrets.yaml`（配对有效 `0600` `master-key.json`）与 `nib-pubsub.yaml`；扫描整个组件目录断言**有且仅有 1 个组件（`statestore`）设置 `actorStateStore: "true"`**；切换 `EnableEmbeddedNib=false` 后自动清理残留 `nib-*.yaml`。
2. `dapr_actor_host_merges_erya_and_nib_actors_and_pubsub_in_single_service`：请求回调服务 `/dapr/config` 断言同时包含 `erya` 原有 3 大 Actor 与 `nib` 的 `TaskActor`/`ProcessRegistryActor`/`DependencyGateActor`，请求 `/dapr/subscribe` 包含 `sofa-pubsub` 订阅，且全进程仅持 1 个 `processActorHostLease`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `host_options_rejects_embedded_nib_without_registrar_or_state_dir`：`EnableEmbeddedNib=true` 但 `ExtraServiceRegistrar == nil` 或 `StateDir == ""` 时 `Start` 立即 fail-closed 返回结构化错误，不启动孤儿 `daprd` 且不泄漏 `processActorHostLease`。

### 3.3 对抗性与边界测试（`TestDaprHostNibMerge_Adversarial`）
- **单 `statestore` 并发多 Actor 零键冲突**：并发持久化 `erya` `SpaceActor` 与 `nib` `TaskActor` 状态至共享 `statestore`（`busyTimeout: "5s"`），验证按 `actorType` 键空间零互相覆盖与零死锁；
- **`Stop(ctx)` 严格排空顺序与幂等性**：验证 `BeforeStop` → `cleanup` → `actorActivationTracker` → `releaseLease()` 严格顺序执行，且重复调用 `Stop(ctx)` 幂等无 goroutine/子进程泄漏，重启新 `DaprActorHost` 无残留旧 `ClientProvider`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/daprhost/... ./internal/actorhost/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
