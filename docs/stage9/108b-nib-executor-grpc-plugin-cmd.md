# 切片 108b：共享 `nib` 集群 gRPC 执行器插件子命令（`erya nib-executor`）

> **所属阶段**：Stage 9 · Wave B（共享 `nib` 集群外部插件宿主，与 `108` 拆分解耦）  
> **前置依赖**：切片 `108`  
> **工作量预算**：`C=2, B=2, L=0 (cli/root.go 340 LOC < 500 + 纯新增 nib_executor_cmd.go), S=3, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

为共享 `nib` 集群模式提供标准的外部执行器插件入口 `erya nib-executor`（严格对齐实仓 `github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1` 与 `nib/worker/executor/process/plugin.go` 的 gRPC 插件协议，彻底消除 `108` 单片过载）：

1. **严格对齐 `nibexecutorv1.ExecutorPluginServer` gRPC 协议（`internal/cli/nib_executor_cmd.go`）**：
   - 新增隐藏运维子命令 `erya nib-executor`（`Hidden: true`）；
   - **独立于常规 CLI 客户端初始化**：因 `nib` 插件宿主 `process/plugin.go:195-213` 启动子进程时仅透传 `inheritedEnvAllowlist` + `NIB_EXECUTOR_ENDPOINT`，`erya nib-executor` 必须跳过 `root.go` 的 `rt.Client()` / `ERYA_*` 必填检查（无需 `--server`/`--token` 全局旗标即可启动）；
   - 监听 `NIB_EXECUTOR_ENDPOINT` 指定的 `unix:///...` 或 `tcp://127.0.0.1:...` 地址，注册 `nibexecutorv1.ExecutorPluginServer`（`ProtocolVersion = 2`）：
     - `Handshake`：声明 `SupportedExecutors: []string{"erya.ingest.v1"}` 与协议版本 `2`；
     - `Execute`：承接服务端流式 `ExecuteEvent`，反向拨号 `req.RuntimeEndpoint` 的 `RuntimeService`，委托 `108` 的 `ingest.NewExecutor()` 执行 `erya.ingest.v1` 任务并实时上报进度/结果事件；
     - `Cancel` / `Pause`：按任务 `context.CancelFunc` 优雅中止正在执行的任务；
     - `Interact`：返回 `codes.Unimplemented`（抽取任务为单向批处理，无交互式会话）。

2. **无 Shell 拆分启动约定与 `root.go` 注册（`internal/cli/root.go`）**：
   - 鉴于 `nib worker --executor-plugin <path>` (`cmd/nib/worker_cmd.go:1084-1094` + `plugin.go:155`) 直接执行 `exec.CommandContext(ctx, path)` 且**不做 Shell 参数拆分**（传 `"erya nib-executor"` 会报 `executable file not found`）：
     - 明确集群部署契约：运维侧通过薄包装脚本/可执行 shim（如 `/usr/local/bin/erya-nib-executor` 内执行 `exec erya nib-executor "$@"`）或 `PluginConfig{Command: "erya", Args: []string{"nib-executor"}}` 挂载；
     - 在 `internal/cli/root.go`（340 LOC）注册 `newNibExecutorCmd(rt)`，并确保该命令的 `PersistentPreRunE` 不要求 `ERYA_*` 环境变量或本地 `server.token`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`internal/ingest/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/nib_executor_cmd.go` | 新增文件：`erya nib-executor` 隐藏子命令与 `nibexecutorv1.ExecutorPluginServer` gRPC 宿主（`Handshake`/`Execute`/`Cancel`/`Pause`/`Interact`）。 |
| `internal/cli/root.go` | 注册 `newNibExecutorCmd(rt)` 子命令并确保免 `ERYA_*` 启动（存量 340 LOC）。 |
| `internal/cli/nib_executor_cmd_test.go` | 新增文件：基于真实本地 `tcp://127.0.0.1:0` / 临时 Unix socket 的 `Handshake`、`Execute`、`Cancel`、`Interact` 端到端 gRPC 契约测试与 `TestNibExecutorCmd_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `nib_executor_handshake_advertises_erya_ingest_v1_protocol_v2`：在零 `ERYA_*` 环境下启动 `erya nib-executor`（仅设 `NIB_EXECUTOR_ENDPOINT`），gRPC 调 `Handshake` 断言返回 `ProtocolVersion == 2` 且 `SupportedExecutors` 包含 `"erya.ingest.v1"`。
2. `nib_executor_execute_streams_events_and_delegates_to_ingest_executor`：起 mock `RuntimeService` 并调 `Execute`，断言正确委托至 `erya.ingest.v1` 执行器并流式回报完成事件。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `nib_executor_rejects_missing_or_invalid_endpoint_env`：未设置 `NIB_EXECUTOR_ENDPOINT` 或协议前缀非法时立即返回明确非零退出码。
2. `nib_executor_interact_returns_unimplemented`：调用 `Interact` 返回 gRPC `codes.Unimplemented`。

### 3.3 对抗性与边界测试（`TestNibExecutorCmd_Adversarial`）
- **`Cancel` 传播与信号退出**：任务执行途中调用 `Cancel` 或向进程发送 `SIGTERM`，断言底层任务 `context` 被立即取消且监听 socket 干净释放无 goroutine 泄漏；
- **未知执行器名拒绝**：`Execute` 请求非 `erya.ingest.v1` 执行器时返回 `codes.InvalidArgument`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/cli -run TestNibExecutor` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
