# 切片 027：`cmd/erya` 入口、Cobra 根命令、分层配置、安全 HTTP 客户端与 `health`/`version`

> **所属阶段**：Stage 5（L3-2 `erya` CLI）  
> **SWU 预算**：`C=3 + B=3 + L=0 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：Stage 4（`022`–`026`，`internal/server` 已就绪）

---

## 1. 目标与边界

建立唯一面向人类与 Agent 的可执行二进制 `cmd/erya` 以及 `internal/cli` 核心骨架：
1. 引入 `github.com/spf13/cobra@v1.10.2`，构建可隔离测试的 `NewRootCmd()` 命令树（`SilenceUsage: true`、`SilenceErrors: true`）；
2. 实现无全局污染的 `Flag > ERYA_* 环境变量 > 默认值` 三层配置解析；
3. 实现默认安全（Fail-Closed）的 HTTP Wire 客户端 `Client`（防 CRLF 头注入、防重定向凭据泄漏、防非 `http/https` 协议、防 URL 内嵌凭据、响应体限长与稳定 `APIError` 解析）；
4. 定义确定性 Unix 退出码体系（`0/1/2/3/4/5`），并交付首批可端到端验证的子命令 `erya health` 与 `erya version`。

- **严禁触碰**：`internal/server/*`、`internal/domain/*`、`internal/actor/*`、`internal/search/*`；本片**不实现** `erya server`（留给 `028`）或任何业务/事件子命令（留给 `029`–`031`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `cmd/erya/main.go` | 极简 `main()`：使用 `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` 调 `cli.ExecuteContext(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)`，根据 `cli.ExitCode(err)` 调用 `os.Exit(code)`。 |
| `internal/cli/exitcodes.go` | 退出码常量、`CLIError` 结构体、`ExitCode(err error) int` 及 `exitCodeForHTTPStatus(status int) int`。 |
| `internal/cli/config.go` | `GlobalOptions`、`ResolveConfig(cmd, envLookup)`、`ValidateServerURL` 与 `ValidateHeaderValue`。 |
| `internal/cli/client.go` | 安全 HTTP 客户端 `Client`、`NewClient(cfg)`、`DoJSON(ctx, method, path, query, reqBody, respDst)`、`DoHealth(ctx)` 与 `APIError` 解码。 |
| `internal/cli/output.go` | `WriteJSON(w, v)` 与 `WriteTable(w, headers, rows)`（基于标准库 `text/tabwriter`，零额外依赖）。 |
| `internal/cli/root.go` | `Runtime`（持有已解析的 `GlobalOptions`、懒初始化 `Client` 与 `BuildInfo`）、`NewRootCmd(opts ...RootOption)` 与 `ExecuteContext(...)`。 |
| `internal/cli/health_cmd.go` | `erya health`（调 `GET /healthz`，无需 Principal 头）。 |
| `internal/cli/version_cmd.go` | `erya version`（输出 `Version`/`Commit`/`BuildDate`，支持 `--json`）。 |
| `internal/cli/root_client_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 五轴安全对抗）。 |

---

## 3. 冻结接口、配置与行为契约（保姆级）

### 3.1 退出码表（`internal/cli/exitcodes.go`）

```go
const (
    ExitOK         = 0
    ExitGeneral    = 1 // 未知错误、网络不可达、超时、HTTP 5xx
    ExitUsage      = 2 // 参数/Flag 校验失败、非法配置、HTTP 400
    ExitAuth       = 3 // HTTP 401 / 403（鉴权失败、权限不足、Bot 越权）
    ExitNotFound   = 4 // HTTP 404（含 VaultFence 防探测屏蔽）
    ExitConflict   = 5 // HTTP 409（空间已存在、Stale Epoch、Coord Busy、Gap 退出）
)
```

- `type CLIError struct { Code int; APICode string; Message string; Cause error }`，实现 `Error() string` 与 `Unwrap() error`。
- `ExitCode(err error) int`：
  - `err == nil` -> `ExitOK`；
  - `errors.As(err, &cliErr)` -> `cliErr.Code`；
  - Cobra 参数/未知 Flag 错误（通过 `ExecuteContext` 在 Cobra 解析阶段拦截）-> `ExitUsage`（`2`）；
  - 其他未包装错误 -> `ExitGeneral`（`1`）。

### 3.2 全局 Persistent Flags 与环境变量优先级（`internal/cli/config.go`）

优先级严格为：**显式传入的 CLI Flag (`cmd.Flags().Changed(name)`) > 环境变量 > 默认值**。

| Flag | 环境变量 | 默认值 | 说明与校验 |
| :--- | :--- | :--- | :--- |
| `--server` | `ERYA_SERVER` | `http://127.0.0.1:8080` | 仅允许 `http` 或 `https` scheme，必须含非空 `Host`，**严禁包含 `url.User`（`user:pass@`）**，自动去除尾部 `/` |
| `--principal-kind` | `ERYA_PRINCIPAL_KIND` | `USER` | 大小写归一化后仅允许 `USER` 或 `AGENT` |
| `--identity` | `ERYA_IDENTITY` | `""` | 调用非 `health`/`version`/`server` 命令时必填；禁止含 `\r`/`\n`/`\x00` |
| `--on-behalf-of` | `ERYA_ON_BEHALF_OF` | `""` | `AGENT` 时可选/按需透传至 `X-Erya-On-Behalf-Of`；`USER` 时必须为空（避免构造伪造委托头） |
| `--batch-id` | `ERYA_BATCH_ID` | `""` | 透传至 `X-Erya-Batch-ID`；禁止含 `\r`/`\n`/`\x00` |
| `--token` | `ERYA_TOKEN` | `""` | 若非空则设置 `Authorization: Bearer <token>`；禁止含 `\r`/`\n`/`\x00`；**绝不出现在任何错误/日志中** |
| `--json` | `ERYA_JSON` | `false` | 接受 `1/true/TRUE` 与 `0/false/FALSE`；非法布尔值返回 `ExitUsage` |
| `--timeout` | `ERYA_TIMEOUT` | `15s` | 必须 `> 0`；非法 duration 返回 `ExitUsage` |

> **关键细节（严防误放 `PersistentPreRunE`）**：
> - `PersistentPreRunE` **只负责**解析并校验 `GlobalOptions`（URL、Timeout、Bool、CRLF/NUL 防注入）；
> - `protocol.CallerPrincipal.Validate()`（强校验 `USER` 必须带 `user:<id>` 前缀、`AGENT` 必须带 `agent:<id>` 前缀且 `on_behalf_of` 若设置必须带 `user:<id>` 前缀）必须在懒初始化 `rt.Client()` 时执行，**严禁放在 `PersistentPreRunE`**，否则会误杀无需 Principal 的 `erya health`、`erya version` 与 `erya server`！不合法时直接返回 `ExitUsage`（`2`），不向服务端发送垃圾请求。

### 3.3 安全 HTTP 客户端 `Client`（`internal/cli/client.go`）

1. **禁止跟随重定向（防凭据外泄）**：
   ```go
   CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
       return http.ErrUseLastResponse
   }
   ```
   当服务端返回 `3xx` 时，`DoJSON` 视为异常响应，返回 `CLIError{Code: ExitGeneral, Message: "unexpected redirect response (refused to follow)"}`，**绝不把 `Authorization` 或 `X-Erya-*` 发往重定向目标**。
2. **Header 构造**：
   - `X-Erya-Principal-Kind`、`X-Erya-Identity-ID`、`X-Erya-On-Behalf-Of`（非空时）、`X-Erya-Batch-ID`（非空时）；
   - `Authorization: Bearer <token>`（`Token != ""` 时）；
   - `Accept: application/json`；有请求体时 `Content-Type: application/json`。
3. **响应体有界读取与错误解码**：
   - 必须 `defer resp.Body.Close()`；
   - 使用 `io.LimitReader(resp.Body, 16<<20+1)`，若读取字节数 `> 16 MiB` 直接报错（防恶意服务端 OOM 攻击）；
   - 非 `2xx` 响应优先尝试解码 `server.APIError{Code, Message}`：若成功，返回带 `APICode` 和映射 `ExitCode` 的 `CLIError`；若返回非 JSON（如反代 502 HTML 页），安全截断正文前 256 字节并脱敏后返回 `CLIError`。
4. **凭据脱敏红线**：
   - 任何错误格式化逻辑（包括 `net/url` 错误或调试信息）严禁输出 `Token` 原文。

### 3.4 `erya health` 与 `erya version`

- `erya health`：
  - `Args: cobra.NoArgs`；请求 `GET <server>/healthz`（不带 `X-Erya-*`，可带 `Authorization` 若设置则也不影响 `/healthz`）；
  - 默认输出 `ok\n` 到 `stdout`；`--json` 输出 `{"status":"ok"}\n` 到 `stdout`。
- `erya version`：
  - `Args: cobra.NoArgs`；包级变量 `Version = "dev"`, `Commit = "none"`, `BuildDate = "unknown"`（支持 `go build -ldflags` 覆盖，同时可通过 `RootOption` 在测试中注入）；
  - 默认输出 `erya <Version> (commit=<Commit>, built=<BuildDate>)\n`；`--json` 输出 `{"version":"...","commit":"...","build_date":"..."}\n`。

---

## 4. 绵密测试矩阵（`internal/cli/root_client_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestHealth_HappyPath_TextAndJSON`：启动真实 `srv, err := server.NewServer(cluster.Invoker(), server.Options{}); ts := httptest.NewServer(srv.Handler())`，验证 `erya health` 返回退出码 `0` 且 `stdout == "ok\n"`、`stderr == ""`；验证 `erya health --json` 输出合法 JSON `{"status":"ok"}`。
2. `TestVersion_HappyPath_TextAndJSON`：注入自定义 `BuildInfo`，验证文本模式与 `--json` 模式输出字段完整，且完全不发起网络请求。
3. `TestConfigPrecedence_FlagOverEnvOverDefault`：同时设置 `ERYA_SERVER`/`ERYA_IDENTITY`/`ERYA_JSON`/`ERYA_TIMEOUT` 与对应 CLI Flag，断言 Flag 覆盖 Env、Env 覆盖 Default。
4. `TestClient_DoJSON_PropagatesPrincipalAndBearerHeaders`：验证请求准确携带 `X-Erya-Principal-Kind`、`X-Erya-Identity-ID`、`X-Erya-On-Behalf-Of`、`X-Erya-Batch-ID` 及 `Authorization: Bearer ...`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestCLI_UnknownFlagAndExtraArgs_ReturnExitUsage`：传未知 Flag 或多余位置参数（如 `erya health extra`），断言返回 `ExitUsage (2)` 且错误写向 `stderr`、`stdout` 为空。
2. `TestCLI_UnreachableServer_ReturnsExitGeneral`：指向已关闭端口，断言返回 `ExitGeneral (1)`，错误清晰写向 `stderr`。
3. `TestClient_HTTPStatusToExitCodeMapping`：表格驱动覆盖服务端返回 `400 -> 2`、`401 -> 3`、`403 -> 3`、`404 -> 4`、`409 -> 5`、`500 -> 1`、`503 -> 1`，并验证 `APIError.Code` 被正确透传到 `stderr`。
4. `TestClient_NonJSON502HTMLBody_HandledCleanly`：服务端返回 `502 Bad Gateway` HTML 页面，断言不 panic、返回 `ExitGeneral (1)` 且错误消息长度受限。
5. `TestConfig_InvalidTimeoutOrBoolEnv_ReturnsExitUsage`：`ERYA_TIMEOUT=abc`、`ERYA_TIMEOUT=-1s`、`ERYA_JSON=maybe`、`--principal-kind ROOT` 均返回 `ExitUsage (2)`。

### 4.3 对抗性与安全边缘测试（`TestRootClient_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `crlf_header_injection_identity` | `--identity "user:alice\r\nX-Injected: evil"` | 本地直接拒绝（`ExitUsage`），**零网络请求发出** |
| `crlf_header_injection_token` | `--token "secret\nEvil: 1"` | 本地直接拒绝（`ExitUsage`），`stderr` **不含 `"secret"` 原文** |
| `nul_byte_in_batch_id` | `--batch-id "b1\x00x"` | 本地直接拒绝（`ExitUsage`） |
| `redirect_credential_leak_blocked` | 恶意服务端返回 `302 Found -> http://evil.local/steal` | 客户端拒绝跟随（`evil.local` **零命中**），返回非 0 退出码 |
| `url_scheme_and_userinfo_rejected` | `--server file:///etc/passwd`、`--server gopher://127.0.0.1:70`、`--server http://admin:pass@127.0.0.1:8080` | 全部本地拒绝（`ExitUsage`），错误中不回显密码 |
| `token_never_leaked_on_network_error` | `--token super-secret-tok-999` 访问失败/401/500 端点 | 断言 `stdout` 与 `stderr` **均不包含 `super-secret-tok-999`** |
| `oversized_response_body_capped` | 恶意服务端流式输出 `17 MiB` 响应体 | 在 `16 MiB` 处快速截断报错，不发生 OOM |
| `user_with_on_behalf_of_rejected` | `--principal-kind USER --identity user:alice --on-behalf-of user:bob` | 本地拒绝（`ExitUsage`），阻止伪造人类委托头 |
| `missing_principal_prefix_rejected` | `--principal-kind USER --identity alice` 或 `--principal-kind AGENT --identity bot-1` | 本地拒绝（`ExitUsage`），严格匹配 `protocol.CallerPrincipal.Validate()` 的 `user:` / `agent:` 前缀规范 |
| `command_tree_state_isolation` | 连续两次独立调用 `NewRootCmd()`（一次带 `--json`，一次不带） | 第二次不受第一次 Flag 状态污染 |

---

## 5. 验收门禁

1. `go build ./cmd/erya` 零报错且 `CGO_ENABLED=0` 通过；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `golangci-lint` 与 `deadcode -test`）。
