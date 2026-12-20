# 切片 028：`erya server` 守护进程、双模式 Actor 宿主、Bearer 守卫与优雅停机

> **所属阶段**：Stage 5（L3-2 `erya` CLI）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `027`（`cmd/erya` 与 `internal/cli/root.go`）

---

## 1. 目标与边界

为 `cmd/erya` 实现 `erya server` 子命令，将 Stage 3（`internal/actorhost`）与 Stage 4（`internal/server` + `internal/search`）组装为**生产可用、默认安全、支持优雅停机**的控制面守护进程：
1. 支持两种运行后端：
   - **生产/持久化模式（默认）**：启动 `actorhost.StartDaprActorHost(ctx, actorhost.HostOptions{...})`（支持 `sqlite` / `postgresql`）；
   - **轻量开发/测试模式（`--in-memory`）**：启动 `actorhost.NewMemCluster(bootstrapAdmin)`，零外部二进制即可秒起完整控制面；
2. 默认挂载零 CGo `search.OpenSQLiteFTS5(ctx, searchDBPath)`、通过 `server.NewJournalSource(invoker)` 创建事件源并启动后台 `search.NewIndexer(source, backend, pollInterval)`，支持 `--disable-search` 显式关闭；
3. 落地**双层安全硬门禁**：
   - 默认仅绑定 `127.0.0.1:8080`；绑定非回环地址必须显式传 `--allow-non-loopback` 且默认强制要求 `--auth-token`；
   - 当配置 `--auth-token` 时，启用 `BearerTokenAuthenticator`（`crypto/subtle.ConstantTimeCompare`）校验 `Authorization: Bearer <token>` 后再解析 `X-Erya-*` 双主体头；
4. 收到 `SIGINT`/`SIGTERM` 或 `ctx.Done()` 时按确定性逆序优雅停机：`http.Server.Shutdown` -> 停止 `search.Indexer` -> 停止 `DaprActorHost` -> 关闭 `SQLiteFTS5Backend`。

- **严禁触碰**：`internal/server/*`、`internal/actorhost/*`、`internal/search/*`；本片不新增 REST 端点，不实现 MCP Server。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/server_auth.go` | `BearerTokenAuthenticator`（实现 `server.PrincipalAuthenticator`），常量时间比对 Bearer Token 并委托校验 `X-Erya-*` 双主体。 |
| `internal/cli/server_cmd.go` | `erya server` 命令注册、Flag/Env 解析、非回环安全硬门禁、`http.Server`（含 `ReadHeaderTimeout`）、Indexer 后台协程与优雅停机编排。 |
| `internal/cli/root.go` | 注册 `newServerCmd(rt)` 到根命令。 |
| `internal/cli/server_cmd_test.go` | 本片完整三层测试矩阵（真实起服 + CLI 端到端 + 安全门禁 + 优雅停机）。 |

---

## 3. 冻结接口、Flags 与安全契约（保姆级）

### 3.1 `erya server` 局部 Flags 与环境变量

| Flag | 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `--listen` | `ERYA_LISTEN` | `127.0.0.1:8080` | HTTP 监听地址（支持 `:0` / `127.0.0.1:0` 自动选端口） |
| `--allow-non-loopback` | `ERYA_ALLOW_NON_LOOPBACK` | `false` | 显式允许绑定非回环地址（如 `0.0.0.0:8080`） |
| `--allow-unauthenticated-remote` | `ERYA_ALLOW_UNAUTHENTICATED_REMOTE` | `false` | 仅当 `--allow-non-loopback=true` 且明确放弃 `--auth-token` 时才允许启动（强烈不建议，默认 `false`） |
| `--auth-token` | `ERYA_SERVER_AUTH_TOKEN` | `""` | 开启 Bearer 令牌守卫；非空时所有 `/api/v1/*` 必须带精确 `Authorization: Bearer <token>` |
| `--in-memory` | `ERYA_IN_MEMORY` | `false` | 使用 `actorhost.NewMemCluster` 启动内存集群（无需 `daprd`/`scheduler`） |
| `--state-dir` | `ERYA_STATE_DIR` | `./.erya-data` | `DaprActorHost` 状态目录与默认 SQLite 搜索库目录 |
| `--store` | `ERYA_STORE` | `sqlite` | 仅允许 `sqlite` 或 `postgresql`（映射 `daprhost.StoreSQLite` / `daprhost.StorePostgreSQL`） |
| `--postgres-dsn` | `ERYA_POSTGRES_DSN` | `""` | 当 `--store=postgresql` 时必填；**严禁打印到任何日志** |
| `--bootstrap-admin` | `ERYA_BOOTSTRAP_ADMIN` | `user:admin` | 初始根空间管理员 `UserID`（必须通过 `CallerPrincipal{Kind: PrincipalUser, IdentityID: bootstrapAdmin}.Validate()`，即带 `user:` 前缀） |
| `--search-db` | `ERYA_SEARCH_DB` | `""` | SQLite FTS5 路径；留空时 `--in-memory` 用 `:memory:`，持久化模式用 `filepath.Join(stateDir, "search.sqlite")`（打开文件型 SQLite 前必须先 `os.MkdirAll(filepath.Dir(searchDBPath), 0o755)`） |
| `--disable-search` | `ERYA_DISABLE_SEARCH` | `false` | 显式关闭旁路搜索投影（此时 `/api/v1/search` 返回 `503 SEARCH_UNAVAILABLE`） |
| `--event-poll-interval` | `ERYA_EVENT_POLL_INTERVAL` | `100ms` | 透传 `server.Options.EventPollInterval`（必须 `> 0`） |
| `--search-poll-interval` | `ERYA_SEARCH_POLL_INTERVAL` | `200ms` | 透传 `search.NewIndexer` 轮询间隔（必须 `> 0`） |
| `--daprd-bin` | `ERYA_DAPRD_BIN` | `""` | 可选自定义 `daprd` 路径 |
| `--scheduler-bin` | `ERYA_SCHEDULER_BIN` | `""` | 可选自定义 `scheduler` 路径 |

### 3.2 非回环监听判定逻辑（Fail-Closed）

使用 `net.SplitHostPort(listenAddr)` 解析 `host`：
- 仅当 `host == "localhost"`，或 `ip := net.ParseIP(host); ip != nil && ip.IsLoopback()` 时视为回环地址；
- 空 `host`（如 `:8080`）、`0.0.0.0`、`::`、局域网/公网 IP 均视为**非回环地址**；
- 若为非回环地址：
  1. 未传 `--allow-non-loopback` -> 立即返回 `ExitUsage (2)`，**不打开任何监听端口**；
  2. 已传 `--allow-non-loopback` 但 `--auth-token == ""` 且未传 `--allow-unauthenticated-remote` -> 立即返回 `ExitUsage (2)`，**拒绝裸奔监听**。

### 3.3 `BearerTokenAuthenticator`（`internal/cli/server_auth.go`）

实现 `server.PrincipalAuthenticator`：
1. 校验请求必须有且仅有 **1 个** `Authorization` 头（`len(r.Header.Values("Authorization")) == 1`，防重复头走私）；
2. 前缀必须精确匹配 `"Bearer "`（区分大小写、不允许前后多余空白绕过）；
3. 使用 `subtle.ConstantTimeCompare([]byte(gotToken), []byte(expectedToken)) == 1` 比对（抗时序侧信道攻击）；
4. 令牌校验通过后，读取 `server.HeaderPrincipalKind`、`server.HeaderIdentityID`、`server.HeaderOnBehalfOf`、`server.HeaderBatchID` 组装 `protocol.CallerPrincipal` 并调用 `principal.Validate()`；
5. 任意一步失败均返回错误（由 `server.PrincipalMiddleware` 统一响应 `401 UNAUTHORIZED`）；
6. **注意**：`GET /healthz` 在 `server.go` 中位于鉴权中间件之外，因此即使开启 `--auth-token`，探活 `/healthz` 仍保持 `200 OK`。

### 3.4 启动日志与优雅停机时序

- 先用 `net.Listen("tcp", listenAddr)` 绑定真实端口，将实际监听地址打印到 **`cmd.ErrOrStderr()`**（例如 `erya server listening on http://127.0.0.1:54321\n`），**绝不写 `stdout`**；
- `http.Server` 必须配置 `ReadHeaderTimeout: 10 * time.Second`、`IdleTimeout: 60 * time.Second`；
- 收到 `ctx.Done()` 后：
  1. `shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)` -> `httpSrv.Shutdown(shutdownCtx)`；
  2. 取消 `indexerCtx` 并 `<-indexerDone` 等待 `Indexer.Run` 退出（若 `Indexer.Run` 返回非 `context.Canceled` 的错误，记录至 `cmd.ErrOrStderr()`）；
  3. 若运行了 `DaprActorHost`，调用 `host.Stop(shutdownCtx)`；
  4. 若打开了 `SQLiteFTS5Backend`，调用 `backend.Close()`；
  5. 正常停机返回 `nil`（退出码 `0`）。

> **可测试性与 Linter 要求**：
> 1. 提供包内测试友好钩子（如 `onListening func(addr string)` 通过 `RootOption` 注入），避免测试里使用 `time.Sleep` 盲等端口就绪；
> 2. 将参数校验、后端/索引器初始化与 HTTP 停机编排拆分为 `<= 80` 行的小助手函数，避免触发 `.golangci.yml` 的 `funlen` / `gocognit` 拦截。

---

## 4. 绵密测试矩阵（`internal/cli/server_cmd_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestServerCmd_InMemory_StartServeAndGracefulShutdown`：通过 `NewRootCmd` 启动 `erya server --in-memory --listen 127.0.0.1:0 --bootstrap-admin user:alice`，通过 `onListening` 拿到实际地址后：
   - 用真实 `erya health --server <url>` 验通 `200 OK`；
   - 取消 `ctx`，验证进程在 `< 2s` 内优雅退出且返回 `nil`（`ExitOK`），且 `stdout` 全程为空（所有启动/停机日志仅在 `stderr`）。
2. `TestServerCmd_InMemory_SearchIndexerWiredEndToEnd`：启动 `--in-memory`（默认开启 `:memory:` SQLite FTS5 + `JournalIndexer`），用真实 HTTP `POST /api/v1/spaces` + `POST /api/v1/spaces/mutations` 写入实体后，轮询 `GET /api/v1/search?q=...` 验证索引器已自动投影并可检索。
3. `TestServerCmd_DisableSearch_Returns503`：带 `--disable-search` 启动，请求 `GET /api/v1/search?q=test` 验证返回 `503 SEARCH_UNAVAILABLE`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestServerCmd_InvalidStoreBackend_ReturnsExitUsage`：`--store mysql` 返回 `ExitUsage (2)`。
2. `TestServerCmd_PostgresWithoutDSN_ReturnsExitUsage`：`--store postgresql` 且 `--postgres-dsn ""` 返回 `ExitUsage (2)`。
3. `TestServerCmd_InvalidBootstrapAdminOrNonPositivePollInterval_ReturnsExitUsage`：`--bootstrap-admin ""`、`--bootstrap-admin alice`（缺少 `user:` 前缀）、`--event-poll-interval 0s`、`--search-poll-interval -1ms` 均返回 `ExitUsage (2)`。
4. `TestServerCmd_InvalidListenAddress_ReturnsExitUsage`：`--listen "not-a-host-port"` 返回 `ExitUsage (2)`。

### 4.3 对抗性与安全边缘测试（`TestServerCmd_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `refuse_non_loopback_by_default` | `--listen 0.0.0.0:0` 或 `--listen :8080` 或 `--listen [::]:8080`（未传 `--allow-non-loopback`） | 立即拒绝（`ExitUsage`），零监听套接字打开 |
| `refuse_non_loopback_without_auth_token` | `--listen 0.0.0.0:0 --allow-non-loopback`（无 `--auth-token`） | 立即拒绝（`ExitUsage`），防止公网裸奔 |
| `bearer_token_missing_or_wrong_rejected` | 开启 `--auth-token s3cr3t` 后，不带 Token / 带错误 Token / 带 `Basic s3cr3t` / 带 `bearer s3cr3t`（小写）访问 `/api/v1/catalog` | 全部返回 `401 UNAUTHORIZED`，即使 `X-Erya-Identity-ID: user:alice` 正确也不放行 |
| `bearer_duplicate_auth_header_smuggling` | 同时发送两个 `Authorization` 头（一个错误、一个正确） | 严格返回 `401 UNAUTHORIZED`（防代理头走私） |
| `bearer_token_valid_allows_healthz_without_token` | 开启 `--auth-token s3cr3t` 后，不带 Token 访问 `/healthz`，带 Token 访问 `/api/v1/catalog` | `/healthz` 返回 `200 OK`；带正确 Token + 合法 `X-Erya-*` 访问 `/api/v1/catalog` 返回 `200 OK` |
| `bearer_token_and_dsn_never_logged` | 开启 `--auth-token tok-secret-xyz` 与无效 `--postgres-dsn postgres://u:p@h/db` | 断言 `stdout` 与 `stderr` **绝不含 `tok-secret-xyz` 或 `u:p`** |
| `auth_token_with_crlf_rejected` | `--auth-token "bad\r\ntoken"` | 本地拒绝（`ExitUsage`） |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/cli/...` 全绿且耗时 `< 5s`（无任何 `time.Sleep`）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
