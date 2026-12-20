# 阶段五（Stage 5）开发总纲：L3-2 `erya` CLI 唯一二进制与原生事件流管道（`cmd/erya` + `internal/cli`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 5 包含 **5 个按序递进的保姆级微切片（`027`–`031`，每片严格 `SWU <= 10`）**，承接已完工的 Stage 1–4（L0 工具链、L1 `internal/domain`、L2 三大 Dapr Actor 与 `internal/actorhost`、L3-1 `internal/server` + `internal/search`）。
> 在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 之前，**必须完整通读本总纲与对应分片蓝图**；每个切片必须严格执行**红灯先行 TDD**并落地蓝图中列出的**主流程、典型错误流程、对抗性与安全边缘三层测试矩阵**，收尾必须通过 **`go run ./scripts/check-go-quality.go`**。

---

## 1. Stage 5 边界与六大保命铁律（违反任意一条必被门禁拦截！）

Stage 5 严格遵守 `AGENTS.md` §3 的 L3 交付顺序第二棒：**交付唯一面向用户和 Agent 的可执行二进制 `cmd/erya` 及其命令实现包 `internal/cli`**，覆盖 `erya server`、目录/权限/软链接管理、空间入账/维基审批/Bot 回退/查询/上提、`<5ms` 图预览、全局检索以及供未来 `nerv` 管道消费的 `erya events watch`。

- **Stage 5 严禁触碰的范围（Out of Scope）**：
  - 严禁在 `cmd/` 下创建 `cmd/erya` 以外的任何目录或二进制（`cmd/` 只能有 `cmd/erya`）；
  - 严禁编写 MCP Server（`/mcp`、`internal/mcpserver`、`erya mcp stdio`）或任何 `web/` 前端代码（WebUI 仍受 Google Stitch 硬前置门禁锁定）；
  - 严禁修改 Stage 1–4 已冻结的 `internal/domain`、`internal/actor/*`、`internal/server/*`、`internal/search/*` 语义（如发现只读引用不足，仅允许在不破坏现有契约的前提下走最小导出，默认 Stage 5 **零改动 Stage 4 代码**）；
  - 严禁引入 `github.com/mattn/go-sqlite3` 或任何 CGo 依赖，严禁导入 `github.com/lonegunmanb/sofa/...`。

### 🔴 开发 Agent 必守的六条静态、安全与测试铁律

1. **纯 Go 极简 CLI 依赖锁定**：
   - 命令树使用 `github.com/spf13/cobra`（`v1.10.2`，已缓存于本地 Go 模块缓存，执行 `go get github.com/spf13/cobra@v1.10.2` 即可写入 `go.mod`）。
   - **不强求引入 Viper**：使用轻量纯 Go `internal/cli/config.go` 实现 `CLI Flag > 环境变量 ERYA_* > 默认值` 三层优先级，避免引入多余传递依赖和全局可变单态。
   - **严禁在 `RunE` 中调用 `os.Exit`**，严禁直接使用 `os.Stdout`/`os.Stderr` 打印输出——所有输出必须写入 `cmd.OutOrStdout()`，所有错误/诊断日志必须写入 `cmd.ErrOrStderr()`，且每次测试必须通过 `NewRootCmd()` 构造全新命令树以防 Cobra Flag 状态跨测试串台。
2. **`stdout` / `stderr` 绝对隔离铁律（管道安全）**：
   - `stdout` 仅输出命令结果（表格、`--json` 单一 JSON 文档，或 `erya events watch` 的单行 NDJSON 帧）；
   - 一切错误消息、重连提示、警告日志与服务器启动日志**只能写 `stderr`**，绝不可污染 `stdout`，更绝不可把 `--token` / `Authorization` / `--postgres-dsn` 等凭据打印到任何流中。
3. **默认安全闭环（Fail-Closed Security）**：
   - **客户端侧**：禁止非 `http`/`https` 协议、禁止 URL 内嵌明文 `user:pass@`、禁止任何请求头值含 `\r`/`\n`/`\x00`（防 CRLF 头注入）、禁止跟随 HTTP 重定向（`CheckRedirect` 返回 `http.ErrUseLastResponse`，防凭据跨站泄漏/SSRF 跳转）、强制限制响应体上限（`16 MiB`）与请求超时。
   - **服务端侧（`erya server`）**：默认监听 `127.0.0.1:8080`；非回环地址（如 `0.0.0.0:8080`）默认拒绝启动，除非显式传 `--allow-non-loopback`；远程监听默认要求 `--auth-token`（防裸奔暴露双主体 Header），Bearer 令牌比对必须使用 `crypto/subtle.ConstantTimeCompare`；`http.Server` 必须配置 `ReadHeaderTimeout`。
4. **确定性退出码（Unix Exit Codes）**：
   - `0`：成功；
   - `1`：通用运行时/网络/服务端 5xx 错误；
   - `2`：参数/Flag 校验失败或服务端 `400 Bad Request`；
   - `3`：认证/授权失败（`401 Unauthorized` / `403 Forbidden`，含 Bot 越权调用人类治理接口）；
   - `4`：资源不存在（`404 Not Found`，含 `VaultFence` 防探测屏蔽返回）；
   - `5`：状态冲突 / 过期纪元 / 事件流断层（`409 Conflict` / `--exit-on-gap`）。
5. **`.golangci.yml` 与 `deadcode -test` 铁律**：
   - 所有 HTTP 请求必须使用 `http.NewRequestWithContext(ctx, ...)`（`noctx`）；
   - 所有 `resp.Body` 必须显式 `defer resp.Body.Close()`（`bodyclose`）；
   - 所有错误判断必须使用 `errors.Is` / `errors.As`（`errorlint`）；
   - 单函数 `<= 80` 行（`funlen`）、认知复杂度 `<= 30`（`gocognit`）；
   - 严禁留存未被生产代码或测试调用的死函数（`deadcode -test -json ./...` 必拦截）。
6. **每片必备三层绵密测试矩阵**：
   - 每个切片的测试文件必须显式分组覆盖：
     1. **主流程（Happy Path）**；
     2. **典型错误流程（Typical Error Paths）**；
     3. **对抗性与安全边缘（`Test<Slice>_Adversarial` 表格驱动矩阵）**。
   - 所有测试必须走**真实 `NewRootCmd()` + 真实 `srv, _ := server.NewServer(cluster.Invoker(), ...); httptest.NewServer(srv.Handler())`**（或真实 `erya server --in-memory --listen 127.0.0.1:0`），严禁靠 mock HTTP client 糊弄过关。

---

## 2. Stage 5 统一源码目录布局

```text
erya/
├── cmd/
│   └── erya/
│       └── main.go                     # [027] 唯一 CLI 入口：signal.NotifyContext + cli.Execute + ExitCode 映射
└── internal/
    └── cli/
        ├── exitcodes.go                # [027] 稳定退出码常量、CLIError 与 HTTP Status -> ExitCode 映射
        ├── config.go                   # [027] Flag > ERYA_* Env > Default 分层配置与安全校验
        ├── client.go                   # [027] 安全 HTTP Wire 客户端 (防 CRLF/防重定向泄密/限长/APIError 解码)
        ├── output.go                   # [027] JSON 与纯文本表格渲染助手 (严格写 cmd.OutOrStdout())
        ├── root.go                     # [027..031] NewRootCmd() 命令树装配与 PersistentPreRunE
        ├── health_cmd.go               # [027] erya health
        ├── version_cmd.go              # [027] erya version (ldflags 注入 Version/Commit/BuildDate)
        ├── root_client_test.go         # [027] 配置优先级、客户端安全防线、退出码与 health/version 测试矩阵
        ├── server_auth.go              # [028] BearerTokenAuthenticator (ConstantTimeCompare + 双主体委托)
        ├── server_cmd.go               # [028] erya server (MemCluster / DaprActorHost + SQLite FTS5 + 优雅停机)
        ├── server_cmd_test.go          # [028] 真实起服、非回环/裸奔门禁、Bearer 鉴权与 SIGINT 停机测试矩阵
        ├── catalog_cmd.go              # [029] catalog get, space create|mode|vault-fence|grant, agent ceiling set
        ├── symlink_cmd.go              # [029] symlink create|rm (PathEscape + 权限掩码解析)
        ├── catalog_cmd_test.go         # [029] 目录治理、权限掩码、软链接与 Bot 越权/VaultFence 对抗测试矩阵
        ├── payload.go                  # [030] 有界 JSON 文件/stdin 加载器 (<= 4MiB)
        ├── space_cmd.go                # [030] space mutate|review|rollback-bot|query|hoist
        ├── entity_cmd.go               # [030] entity preview (< 5ms 关联图预览)
        ├── search_cmd.go               # [030] search (全局安全裁剪检索)
        ├── space_search_cmd_test.go    # [030] 四幕剧 CLI 闭环、RW 写穿、审批/回退、预览与检索零泄漏测试矩阵
        ├── events_watch.go             # [031] NDJSON 流解码、游标状态机、指数退避自愈重连与 Gap 处理核心
        ├── events_cmd.go               # [031] erya events poll & erya events watch
        └── events_cmd_test.go          # [031] 断线游标续传、Gap 触发、tail-only、stdout 纯净性与安全对抗测试矩阵
```

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 10`）

```mermaid
flowchart LR
    S027["027: cmd/erya 入口、Cobra 根命令、安全 HTTP 客户端与 health/version<br/>(SWU = 9)"] --> S028["028: erya server 守护进程、Bearer 守卫与优雅停机<br/>(SWU = 10)"]
    S027 --> S029["029: 目录树、三档 AgentMode、VaultFence、权限与软链接 CLI<br/>(SWU = 9)"]
    S027 --> S030["030: 空间入账、维基审批/Bot 回退、上提、图预览与全局检索 CLI<br/>(SWU = 10)"]
    S027 --> S031["031: erya events poll 与 erya events watch (NDJSON + 游标自愈)<br/>(SWU = 10)"]
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`027`** | 3 | 3 | 0 | 3 | 0 | **9** | M | `cmd/erya` 二进制、`NewRootCmd`、`ERYA_*` 分层配置、安全 HTTP 客户端（防 CRLF/重定向泄密/超长体）与 `health`/`version` |
| **`028`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `erya server`（`--in-memory` 与 `DaprActorHost` 双模式 + SQLite FTS5 Indexer）、非回环安全硬门禁、常量时间 Bearer 鉴权与优雅停机 |
| **`029`** | 3 | 3 | 0 | 3 | 0 | **9** | M | `catalog get`、`space create/mode/vault-fence/grant`、`agent ceiling set`、`symlink create/rm` 与 Bot 越权/VaultFence 对抗闭环 |
| **`030`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `space mutate/review/rollback-bot/query/hoist`、`entity preview`、`search`、四幕剧 CLI 端到端与零泄漏安全对抗矩阵 |
| **`031`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `events poll` & `events watch`（纯净单行 NDJSON `stdout`、断线携 `(cursor, epoch)` 自愈重连、`gap` 退出/自愈与 401/403 快速失败） |
