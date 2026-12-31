# 切片 110b：`erya server` 双模式 `nib` 调度器、`AgentCeiling` 引导与委托终态吊销

> **所属阶段**：Stage 9 · Wave C（双模式 `nib` 调度与生命周期编排，从 `110` 独立拆分）  
> **前置依赖**：切片 `108`、`109`、`110a`  
> **工作量预算**：`C=3, B=3, L=1 (server_cmd.go 911 LOC + 纯新增 dispatcher.go), S=2, G=2 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `109`（单 `DaprActorHost` 合并宿主）与 `110a`（`0600 server.token` + `erya_dlg_` 受限 REST 直通）之上，打通 `erya server` 的单机内嵌 / 共享集群双模式 `nib` 调度器、内嵌 `AgentCeiling` 自动引导与 15 分钟短期委托令牌终态即时吊销（修复对抗审查 **F6、F7、F8**）：

1. **双模式 `IngestDispatcher` 与 15 分钟委托生命周期（`internal/ingest/dispatcher.go`）**：
   - 定义并实现 `IngestDispatcher` 接口：`SubmitIngest(ctx, spec) (TaskHandle, error)`、`GetIngestStatus(ctx, taskID) (TaskStatus, error)`、`CancelIngest(ctx, taskID) error`；其中 **`TaskStatus`** 冻结必填鉴权与展示字段：`TaskID`、`SpacePath string`、`AuthorPrincipal protocol.CallerPrincipal`、`Status`、`OverlayID`、`ErrorSummary string`（脱敏摘要，绝不回显 Token）；
   - **固定 `AgentID` 与短期委托签发**：
     - 冻结内置抽取代理标识 **`IngestAgentID = "agent:erya-ingest"`**；
     - `SubmitIngest` 投递前自动为本次任务签发 **15 分钟短期空间级委托令牌**（`OwnerUserID = spec.OwnerUserID`（由 `111a` 从 `PrincipalUser.IdentityID` 或非委托 `PrincipalAgent.OnBehalfOfUser` 解析校验）、`AgentID = "agent:erya-ingest"`、`SpacePrefix = spec.SpacePath`、`Scopes = ["draft:read", "draft:write"]`，绝不授予 `wiki:publish`），注入任务安全载荷，同时向 Worker 传入 `erya` **实际监听绑定地址**（支持 `--listen 127.0.0.1:0` 临时端口在 `net.Listen` 后解析出的真实 loopback URL）；
   - **单机内嵌模式完整链路（对齐 `sofa/nib/server`）**：
     - 通过 `109` 的 `HostOptions.ExtraServiceRegistrar` 调用 `nib/server.RegisterActors` 挂载三大 Actor 与 `sofa-pubsub` 订阅；
     - 装配 **`nib/server.Dispatcher`**（配 `DaprTaskClient`、`DaprRegistryClient` 与指向本地 `TaskWorker` 的进程内 `WorkerInvoker`），并启动挂载 `108` `erya.ingest.v1` 执行器的本地 `TaskWorker`；
     - 在 `109` 的 `HostOptions.BeforeStop` 注册排空钩子，确保进程退出时严格先停 `Dispatcher` + `TaskWorker`，再停 `DaprActorHost`；
   - **共享集群模式（`--nib-endpoint`）**：
     - 跳过本地内嵌 `nib` 注册，通过 `nib/client.Client`（携带 `--nib-token` / `ERYA_NIB_TOKEN`）投递 `Owner.Namespace = "erya"`、`Executor = "erya.ingest.v1"` 任务；
   - **终态即时吊销（`CE-29`）**：
     - 单机内嵌模式挂接 **`nib/server.ActorHostConfig.TerminalNotifier`**，共享集群模式通过 **`nib/client.Client.WaitTask`** 后台守望，并在 `GetIngestStatus`（观测到终态时）与 `CancelIngest` 中执行幂等兜底调用 `DelegationStore.RevokeDelegation(ctx, ownerUserID, delegationID, now)`；远端模式若服务端意外重启，15 分钟短 TTL 构成天然安全上限。

2. **`erya server` 双模式 CLI 装配、`AgentCeiling` 引导与 `--in-memory` 兼容守卫（`internal/cli/server_cmd.go`）**：
   - 新增 CLI 旗标：`--nib-endpoint`、`--nib-token`（回退 `ERYA_NIB_TOKEN`）、`--disable-nib`；
   - **`--in-memory` 零回归守卫（保护存量 12 个 `--in-memory` CLI 测试）**：
     - `--in-memory=true` 且未传 `--nib-endpoint` 时，**默认禁用 `nib`**（`IngestDispatcher = nil`、不自动生成 `server.token`，存量 12 个测试 100% 零回归）；
     - 仅当调用方**显式要求**在 `--in-memory` 下启用内嵌 `nib`（如显式传 `--disable-nib=false` 或 `ERYA_DISABLE_NIB=false` 且无 `--nib-endpoint`）时，启动期 fail-closed 返回明确错误；
   - **`0600 server.token` 启用与日志脱敏**：启用 `nib` 且未传 `--auth-token` / `ERYA_SERVER_AUTH_TOKEN` 时调用 `110a` 的 `EnsurePersistedServerToken`，向 `stderr` 仅打印路径（零明文），并将自动生成的 `server.token` 与 `--nib-token` 一并加入 `serverSecrets`（`server_cmd.go:900`）防止日志泄漏；
   - **`agent:erya-ingest` `AgentCeiling` 幂等引导（防止 `domain/authz.go:295` 返回 `PermNone`）**：启用 `nib` 启动完成目录初始化后，以 `bootstrap-admin` 幂等注册 `cat.AgentCeilings["agent:erya-ingest"] = {MaxPerm: PermRead | PermWrite, AllowedPrefixes: ["/"]}`（实际权限仍严格受 `ownerMask & ceiling &^ PermGovern` 交集与委托 `SpacePrefix` 双重收敛）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/ingest/dispatcher.go` | 新增文件：`IngestDispatcher` 双模式调度、`agent:erya-ingest` 15 分钟委托签发、内嵌 `nib/server.Dispatcher`+`TaskWorker` 装配与 `TerminalNotifier`/`WaitTask` 终态吊销。 |
| `internal/cli/server_cmd.go` | 新增 `--nib-endpoint`/`--nib-token`/`--disable-nib`、`--in-memory` 兼容守卫、`serverSecrets` 脱敏、`agent:erya-ingest` `AgentCeiling` 引导与双模式 `IngestDispatcher` 装配（存量 911 LOC）。 |
| `internal/ingest/dispatcher_test.go` | 新增文件：双模式调度、`127.0.0.1:0` 真实绑定端口解析、终态即时 `RevokeDelegation` 与 `TestIngestDispatcher_Adversarial`。 |
| `internal/cli/server_nib_test.go` | 新增文件：默认 `--in-memory` 零回归、显式 `--in-memory --disable-nib=false` fail-closed、`server.token`/`--nib-token` 日志零泄漏与 `AgentCeiling` 引导验证。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `embedded_dispatcher_wires_nib_dispatcher_worker_and_revokes_on_terminal`（`CE-29`）：单机内嵌模式通过 `TerminalNotifier` 收到 `SUCCEEDED`/`FAILED` 后立即调用 `RevokeDelegation`，原 `erya_dlg_` 令牌立刻失效；支持 `127.0.0.1:0` 解析真实回环 URL。
2. `remote_dispatcher_submits_to_nib_endpoint_and_revokes_on_cancel_or_wait`：传入 `--nib-endpoint` 时跳过本地内嵌 `nib` 注册，向远端投递 `Owner.Namespace="erya"`、`Executor="erya.ingest.v1"` 并在终态或 `CancelIngest` 后立即吊销委托。
3. `server_startup_bootstraps_ingest_agent_ceiling_idempotently`：启动启用 `nib` 的 `erya server` 后，`cat.AgentCeilings["agent:erya-ingest"]` 已存在且 `MaxPerm == PermRead|PermWrite`（绝不含 `PermGovern`），重启幂等不报错。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `in_memory_defaults_nib_disabled_and_fails_closed_only_when_explicitly_enabled`：默认 `erya server --in-memory` 正常启动（保护存量 12 个测试）；显式传 `--in-memory --disable-nib=false`（无 `--nib-endpoint`）立即 fail-closed 报错拒绝启动。

### 3.3 对抗性与边界测试（`TestIngestDispatcher_Adversarial`）
- **日志零泄漏明文 Token**：捕获 `stderr` 输出确认仅打印 `server.token` 文件路径，绝不包含 `server.token` 或 `--nib-token` 明文；
- **并发 `CancelIngest` + `TerminalNotifier` 幂等吊销**：同时触发取消与终态回调时 `RevokeDelegation` 幂等成功，无竞态与 panic。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/ingest/... ./internal/cli -run 'TestIngestDispatcher|TestServerNib|TestServer'` 全绿（含存量 12 个 `--in-memory` CLI 测试零回归）。
2. `go run ./scripts/check-go-quality.go` 全绿。
