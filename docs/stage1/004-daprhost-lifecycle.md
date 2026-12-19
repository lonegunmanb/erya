# 分片 004：`internal/daprhost` 本地 SQLite / PostgreSQL `scheduler + daprd` 生命周期托管

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§4。
> **前置依赖**：`001`（`internal/protocol`）、`002`（`internal/actorrt`）。
> **工作量预算**：`C=3, B=3, L=0 (0 LOC), S=2, G=2 => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片独立封装 Dapr `v1.19+` Standalone 双守护进程（`scheduler` + `daprd`）的纯环回（`127.0.0.1`）生命周期托管器、组件 YAML 渲染器与 Dapr Client `actor.StateManagerContext` 桥接器 `internal/daprhost`：
1. **组件渲染器（`components.go`）**：零外部容器默认生成 `state.sqlite`（`actorStateStore: "true"`）+ `pubsub.in-memory` + **`nameresolution.sqlite`（强制 `cleanupInterval: "0s"` 规避 Dapr v1.19 SQLite 反向清理谓词误删活跃 Actor 的已知缺陷！）**；配置了 PostgreSQL DSN 时生成 `state.postgresql`（`version: v2`）。
2. **双进程托管器（`manager.go`）**：动态预留空闲环回端口，自动生成每实例 32 字节随机十六进制双端鉴权令牌 `APP_API_TOKEN` 与 `DAPR_API_TOKEN`，按序启动 `scheduler`（内置嵌入式 etcd 与 `--placement-enabled=true`）与 `daprd`，通过健康探针与 `client.WithAuthToken` 就绪后再返回，并在 `Stop(ctx)` 时干净释放 SQLite/etcd 文件锁。
3. **客户端状态桥接器（`state_adapter.go`）**：提供 `NewActorStateManager(c daprclient.Client, actorType, actorID string) actor.StateManagerContext`，实现 `dapr/go-sdk/actor` 的全部 8 个方法（含无返回值的 `Flush(ctx)`），使 `actorrt.SaveAtomic` 在直连测试或运维工具中也能无缝读写 Dapr Actor 状态。

- **严禁触碰的边界**：所有监听端口**必须强制绑定 `127.0.0.1`**（严禁绑定 `0.0.0.0` 触发 Windows 防火墙弹窗或暴露局域网）；Tier 1 默认 `go test ./...` 不得强依赖本机装有 `daprd`，真实进程启停测试必须使用 `//go:build integration` 构建标签隔离！

---

## 2. 精确文件清单（共 5 个文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/daprhost/components.go` | `daprhost` | `StoreBackend`、`Options`、SQLite / PostgreSQL v2 组件 YAML 与 `config.yaml` 落盘渲染 |
| Create | `internal/daprhost/state_adapter.go` | `daprhost` | `NewActorStateManager`（桥接 `daprclient.Client` 到 `actor.StateManagerContext` 8 个方法） |
| Create | `internal/daprhost/manager.go` | `daprhost` | 二进制定位、端口预留、`scheduler + daprd` 启停、健康探测与进程监控 `Watch()` |
| Create | `internal/daprhost/daprhost_test.go` | `daprhost_test` | Tier 1：YAML 渲染（断言 `cleanupInterval: "0s"` 与 Postgres v2）、`StateManager` 事务缓存与 `TestDaprHost_Adversarial` |
| Create | `internal/daprhost/daprhost_integration_test.go` | `daprhost_test` | `//go:build integration` Tier 2：真实拉起本机 `scheduler + daprd`（SQLite）、鉴权读写与干净退出 |

---

## 3. 保姆级实现细则（含 Dapr 1.19 实测精确 CLI 参数）

### 3.1 `Options` 与 `Manager` 冻结公开签名

```go
package daprhost

import (
	"context"

	"github.com/dapr/go-sdk/actor"
	daprclient "github.com/dapr/go-sdk/client"
)

type StoreBackend string

const (
	StoreSQLite     StoreBackend = "sqlite"
	StorePostgreSQL StoreBackend = "postgresql"
)

const StateStoreName = "statestore"
const PubSubName = "eryapubsub"

type Options struct {
	AppID                 string       // 必填，如 "erya-server"
	StateDir              string       // 必填，存放 sqlite db、scheduler etcd、components 与日志
	AppPort               int          // >0 时启用 HTTP app callback 与 Actor placement 就绪探测
	Store                 StoreBackend // 为空默认 StoreSQLite
	PostgresConnectionStr string       // Store == StorePostgreSQL 时必填
	DaprdBin              string       // 可选覆盖；为空时依次查可执行目录、~/.dapr/bin、exec.LookPath
	SchedulerBin          string       // 可选覆盖；为空时依次查可执行目录、~/.dapr/bin、exec.LookPath
	ExternalSchedulerAddr string       // 非空时跳过本地 scheduler 子进程，直连外部 scheduler host:port
	AppAPIToken           string       // 为空时自动 crypto/rand 生成 32 字节 hex (64 字符)
	DaprAPIToken          string       // 为空时自动 crypto/rand 生成 32 字节 hex (64 字符)
}

type Manager struct { /* ... */ }

func NewManager(opts Options) (*Manager, error)
func (m *Manager) Start(ctx context.Context) (daprclient.Client, error)
func (m *Manager) Stop(ctx context.Context) error
func (m *Manager) Client() daprclient.Client
func (m *Manager) HTTPPort() int
func (m *Manager) GRPCPort() int
func (m *Manager) GRPCAddress() string
func (m *Manager) SchedulerAddress() string
func (m *Manager) AppAPIToken() string
func (m *Manager) DaprAPIToken() string
func (m *Manager) ComponentsDir() string
func (m *Manager) Watch() <-chan error

func NewActorStateManager(c daprclient.Client, actorType, actorID string) actor.StateManagerContext
```

---

### 3.2 组件 YAML 与 `config.yaml` 逐项硬性要求（`components.go`）

在 `<StateDir>/components/` 与 `<StateDir>/config.yaml` 生成配置文件（直接使用标准库 `fmt.Sprintf` / `strings.Builder` 渲染确定性 YAML 模板，**不引入 `gopkg.in/yaml.v3` 等额外 `go.mod` 依赖**；Windows 路径写入 YAML 前统一 `filepath.ToSlash`）：
1. **`config.yaml`（强制启用 `nameresolution.sqlite` `cleanupInterval: "0s"`！）**：
   ```yaml
   apiVersion: dapr.io/v1alpha1
   kind: Configuration
   metadata:
     name: erya-dapr-config
   spec:
     mtls:
       enabled: false
     nameResolution:
       component: "sqlite"
       configuration:
         connectionString: "<slashStateDir>/dapr-nameresolution.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
         cleanupInterval: "0s"
   ```
2. **`statestore.yaml`**：
   - 当 `Store == StoreSQLite`（默认）：`type: state.sqlite`、`version: v1`，`metadata` 包含 `connectionString: "<slashStateDir>/erya-state.db"`, `actorStateStore: "true"`, `busyTimeout: "5s"`；
   - 当 `Store == StorePostgreSQL`（校验 `PostgresConnectionStr != ""`，否则 `NewManager` 直接报错 Fail-Closed）：`type: state.postgresql`、**`version: v2`**，`metadata` 包含 `connectionString` 与 `actorStateStore: "true"`。
3. **`pubsub.yaml`**：`name: eryapubsub`，`type: pubsub.in-memory`，`version: v1`。

---

### 3.3 Dapr 1.19 `scheduler` 与 `daprd` 精确启动参数（已在 Windows Dapr 1.19 实测验证，勿改参数名！）

1. **二进制自动发现**：在 Windows 上支持 `.exe` 后缀，依次查找：① 显式传入路径；② `~/.dapr/bin/daprd(.exe)` 与 `~/.dapr/bin/scheduler(.exe)`；③ `exec.LookPath`。
2. **`scheduler` 5 端口分配与精确参数**（当 `ExternalSchedulerAddr == ""` 时）：
   - 用 `net.Listen("tcp", "127.0.0.1:0")` 一次性申请 5 个不冲突环回端口后释放：`schedPort`, `schedHealthzPort`, `schedMetricsPort`, `etcdClientPort`, `etcdPeerPort`；
   - 精确 CLI 参数（注意：**是 `--etcd-initial-cluster`，不是 `--etcd-peer-port`**！且启用 `--placement-enabled=true`）：
     ```go
     schedArgs := []string{
         "--mode=standalone",
         "--id=dapr-scheduler-server-0",
         "--etcd-embed=true",
         "--etcd-data-dir=" + filepath.Join(m.stateDir, "scheduler"),
         "--placement-enabled=true",
         "--listen-address=127.0.0.1",
         "--port=" + strconv.Itoa(schedPort),
         "--healthz-listen-address=127.0.0.1",
         "--healthz-port=" + strconv.Itoa(schedHealthzPort),
         "--metrics-listen-address=127.0.0.1",
         "--metrics-port=" + strconv.Itoa(schedMetricsPort),
         "--enable-metrics=false",
         "--etcd-client-listen-address=127.0.0.1",
         "--etcd-client-port=" + strconv.Itoa(etcdClientPort),
         "--etcd-initial-cluster=dapr-scheduler-server-0=http://127.0.0.1:" + strconv.Itoa(etcdPeerPort),
         "--log-level=info",
     }
     ```
   - 轮询 `http://127.0.0.1:<schedHealthzPort>/healthz` 直至返回 `200 OK`（若子进程提前退出立即附带 stderr 日志报错回滚）。
3. **`daprd` 5 端口分配、双 Token 环境变量与精确参数**：
   - 预留 5 个环回端口：`daprHTTPPort`, `daprGRPCPort`, `daprInternalGRPCPort`, `daprPublicPort`, `daprMetricsPort`；
   - 在子进程 `cmd.Env` 中注入 `DAPR_API_TOKEN=<m.daprAPIToken>` 与 `APP_API_TOKEN=<m.appAPIToken>`（基于干净父环境变量拷贝替换同名键）；
   - 精确 CLI 参数（**不要**传 `--placement-host-address`，因为 Dapr 1.19 已由 `--scheduler-host-address` 统一托管 placement 与 reminder）：
     ```go
     daprdArgs := []string{
         "--mode=standalone",
         "--app-id=" + m.appID,
         "--dapr-listen-addresses=127.0.0.1",
         "--dapr-http-port=" + strconv.Itoa(daprHTTPPort),
         "--dapr-grpc-port=" + strconv.Itoa(daprGRPCPort),
         "--dapr-internal-grpc-listen-address=127.0.0.1",
         "--dapr-internal-grpc-port=" + strconv.Itoa(daprInternalGRPCPort),
         "--dapr-public-listen-address=127.0.0.1",
         "--dapr-public-port=" + strconv.Itoa(daprPublicPort),
         "--metrics-listen-address=127.0.0.1",
         "--metrics-port=" + strconv.Itoa(daprMetricsPort),
         "--enable-metrics=false",
         "--scheduler-host-address=" + schedAddr,
         "--resources-path=" + componentsDir,
         "--config=" + configPath,
         "--disable-builtin-k8s-secret-store=true",
         "--enable-mtls=false",
         "--dapr-graceful-shutdown-seconds=2",
         "--log-level=info",
     }
     // 若 m.appPort > 0，追加 "--app-port=...", "--app-channel-address=127.0.0.1", "--app-protocol=http"
     ```
   - 轮询 `http://127.0.0.1:<daprHTTPPort>/v1.0/healthz/outbound`（附请求头 `dapr-api-token: <m.daprAPIToken>`）返回 `204` 或 `200`，随后调用 `daprclient.NewClientWithAddressContext(ctx, grpcAddr)` + **`client.WithAuthToken(m.daprAPIToken)`** + `client.Wait(waitCtx, timeout)`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. **Tier 1（无外部进程，秒级必过）** `internal/daprhost/daprhost_test.go`：
   - `TestRenderComponents_SQLiteAndCleanupIntervalZero`：断言生成的 `config.yaml` 包含 `cleanupInterval: "0s"`，`statestore.yaml` 为 `state.sqlite` 且 `actorStateStore: "true"`；
   - `TestRenderComponents_PostgreSQLV2`：断言 `StorePostgreSQL` 生成 `state.postgresql` + `version: v2`，且空 DSN 时 Fail-Closed 报错；
   - `TestActorStateManager_StagedSaveAndFlush`：用桩 `daprclient.Client` 验证 `Set` 进 `staged`、`Save` 调 `SaveStateTransactionally`、失败后 `Flush(ctx)` 清空 `staged`；
   - `TestDaprHost_Adversarial`：覆盖空 `AppID`/空 `StateDir`、未知 `StoreBackend`、重复 `Start` 拦截、未启动调 `Stop` 幂等、生成的双 Token 长度 `== 64` 且互不相同。
2. **Tier 2（本机真实 `scheduler + daprd` 集成测试）** `internal/daprhost/daprhost_integration_test.go`（`//go:build integration`）：
   - `TestDaprHostIntegration_SQLiteStartAuthStateAndCleanStop`：在 `t.TempDir()` 启动真实 `Manager`，验证无 Token 裸 HTTP 请求 `/v1.0/metadata` 被 `401` 拒绝、带 `m.Client()` 成功执行 `SaveState`/`GetState`、调用 `Stop` 后 `t.TempDir()` 可在 Windows 下无文件占用报错地完全删除！

```powershell
gofmt -w ./internal/daprhost
go vet ./...
go test -race -count=1 -v ./internal/daprhost/...
go test -tags integration -race -count=1 -v ./internal/daprhost/...
```
