# 切片 031：`erya events poll` 与 `erya events watch`（纯净单行 NDJSON 管道 + 断线游标自愈续传）

> **所属阶段**：Stage 5（L3-2 `erya` CLI，本阶段收官切片）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `027`（`internal/cli` 核心与安全 HTTP 客户端）

---

## 1. 目标与边界

实现 `erya` 面向未来 `nerv` 信号接入与 Shell 自动化管道的核心事件订阅命令：
1. `erya events poll`：一次性游标拉取（`GET /api/v1/events/poll`），支持表格与 `--json` 输出；
2. `erya events watch`：长连接订阅 `GET /api/v1/events/stream?format=ndjson`：
   - **`stdout` 绝对纯净**：每条事件/控制帧严格输出为**单行紧凑 JSON（NDJSON）+ `\n`**，严禁写入任何日志、ANSI 转义码或重连提示（全部诊断写 `stderr`）；
   - **断线携 `(cursor, epoch)` 自愈续传**：内存中持续追踪最新收到的 `(NextCursor, JournalEpoch)`，遇到网络中断、服务端重启或 `5xx` 时按指数退避自动重连，重连时自动携带 `after_cursor=<lastCursor>&expected_epoch=<lastEpoch>` 并强制清除 `tail_only`（防止重连窗口漏事件）；
   - **致命错误快速失败**：遇到 `401`/`403`/`400` 立即退出对应退出码（`3` / `2`），**绝不死循环重连**；
   - **`Gap` 显式透传与可选退出**：收到 `kind == "gap"` 帧时原样输出到 `stdout` 通知下游消费者；若指定 `--exit-on-gap`，立即以 `ExitConflict (5)` 退出。

- **严禁触碰**：`internal/server/*`、`internal/domain/*`、`internal/actor/*`；本片不实现 MCP SEP-3415（留给下一阶段）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/events_watch.go` | `WatchOptions`、`WatchEvents(ctx, client, opts, stdout, stderr) error`：NDJSON 逐行解码（`bufio.Scanner` `4 MiB` 缓冲）、游标推进状态机、指数退避重连与 Gap/Count/Once 终止逻辑。 |
| `internal/cli/events_cmd.go` | `erya events` 命令组、`erya events poll` 与 `erya events watch` Flag 绑定与校验。 |
| `internal/cli/root.go` | 注册 `events` 顶层命令组。 |
| `internal/cli/events_cmd_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 断线续传/Gap/VaultFence/防注入对抗）。 |

---

## 3. 冻结命令树、Flags 与协议契约（保姆级）

### 3.1 `erya events poll`

- **端点**：`GET /api/v1/events/poll`
- **Flags**：
  - `--after-cursor <uint64>`（默认 `0`）
  - `--expected-epoch <uint64>`（默认 `0`）
  - `--space <prefix>`（可选，映射查询参数 `space`）
  - `--event <type>`（可选 `StringSlice`，逗号拼接映射查询参数 `types`）
  - `--limit <int>`（默认 `0`，若 `< 0` 本地返回 `ExitUsage (2)`）
- **输出**：`--json` 输出完整 `domain.JournalPollResp`；默认文本模式按表格打印 `CURSOR` / `TYPE` / `SPACE` / `SUMMARY`。

### 3.2 `erya events watch`

- **端点**：`GET /api/v1/events/stream?format=ndjson&...`（并显式发送请求头 `Accept: application/x-ndjson`）
- **注意 HTTP 超时**：长连接流请求**不可**套用短请求 `15s` 的整体 `http.Client.Timeout`（否则 15 秒必被强杀！）；必须使用独立无全局总超时的流式 `http.Client`（保留 `CheckRedirect` 拒绝重定向与 `Transport.ResponseHeaderTimeout = cfg.Timeout`），通过外层 `ctx` 取消控制生命周期！
- **Flags**：
  - `--after-cursor <uint64>`（默认 `0`）
  - `--expected-epoch <uint64>`（默认 `0`）
  - `--space <prefix>`（可选）
  - `--event <type>`（可选 `StringSlice`）
  - `--limit <int>`（默认 `0`）
  - `--tail-only`（bool，默认 `false`；首次连接若为 `true` 则传 `tail_only=true`；**仅当已收到至少 1 帧并记录 `(curCursor, curEpoch)`，或用户显式指定 `--after-cursor > 0` 时，后续重连才将 `tail_only` 置为 `false`**！若 HTTP 200 刚建立、尚未收到首帧就断连，必须保持 `tail_only=true`，防止把整个历史日志从 0 重放一遍！）
  - **与全局 `--json` 的关系**：无论是否传全局 `--json`，`erya events watch` 始终输出**紧凑单行 NDJSON**（严禁美化为多行缩进 JSON）。
  - `--include-heartbeats`（bool，默认 `false`；为 `false` 时吞掉 `kind == "heartbeat"` 帧，但**仍用其 `next_cursor`/`journal_epoch` 更新本地游标水位**！）
  - `--once`（bool，默认 `false`；等价于 `--count 1`，收到第一条 `kind == "event"` 帧后立即正常退出 `0`）
  - `--count <int>`（默认 `0` 表示无限；`> 0` 时收到指定条数 `kind == "event"` 帧后正常退出 `0`；与 `--once` 互斥）
  - `--exit-on-gap`（bool，默认 `false`；收到 `kind == "gap"` 帧先输出该帧到 `stdout`，再返回 `CLIError{Code: ExitConflict, APICode: "JOURNAL_GAP"}`）
  - `--reconnect-backoff <duration>`（默认 `200ms`，必须 `> 0`）
  - `--max-reconnect-backoff <duration>`（默认 `5s`，必须 `>= reconnect-backoff`）
  - `--max-reconnects <int>`（默认 `0` 表示无限重试；`> 0` 时连续失败超过上限则返回 `ExitGeneral (1)`）

### 3.3 `WatchEvents` 逐帧处理与安全护栏

1. **大帧缓冲**：`scanner := bufio.NewScanner(resp.Body)` 必须调用 `scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)`，防止单条大载荷事件触发 `bufio.ErrTooLong`；
2. **严格 NDJSON 校验与单行重编码**：
   - 跳过纯空白行；
   - 将每行解码为 `server.StreamFrame`；若解码失败（服务端返回脏数据/截断帧），写诊断日志至 `stderr` 并触发重连（或超限退出），**绝不把畸形/非 JSON 行原样透传到 `stdout`**！
   - 校验通过后用 `json.Marshal(frame)` + `"\n"` 写入 `stdout`（保证 100% 单行合法 JSON，杜绝换行注入破坏下游 NDJSON 解析器）；
3. **游标推进**：
   - 只要 `frame.JournalEpoch > 0`，若 `frame.JournalEpoch != curEpoch` 则更新 `curEpoch = frame.JournalEpoch` 且无条件对齐 `curCursor = frame.NextCursor`（兼容纪元轮转后的游标重置）；
   - 同一纪元内只要 `frame.NextCursor > curCursor`（或收到 `gap` 帧且未设置 `--exit-on-gap` 时重置为 `frame.NextCursor`），更新 `curCursor = frame.NextCursor`；
   - 每次成功读到合法帧后，标记 `anchored = true`（用于清除 `tail_only`），将连续失败计数 `consecutiveFailures` 归零、退避时间重置为 `ReconnectBackoff`；
4. **重连与退避（及 Linter 约束）**：
   - 将单次连接与扫描循环封装在独立辅助函数 `streamOnce(...)` 中并在其内部 `defer resp.Body.Close()`，**严禁在重连 `for` 循环体内直接写 `defer`**（否则触发 `.golangci.yml` 的 `gocritic: deferInLoop`）；
   - 仅对网络错误、EOF 断连、`5xx`、`429` 执行退避重连；
   - 对 `400`、`401`、`403`、`404`、`3xx`（重定向拒绝）**立即失败返回对应退出码，零重试**；
   - 退避等待必须用 `select { case <-ctx.Done(): return nil; case <-timer.C: }`，确保 `SIGINT`/`SIGTERM` 毫秒级响应（正常退出 `0`）。

---

## 4. 绵密测试矩阵（`internal/cli/events_cmd_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestEventsPoll_HappyPath_TableAndJSON`：在真实 `MemCluster` + `httptest.NewServer` 上执行两次空间写入，调用 `erya events poll --space /eng --json` 验证返回全部事件与游标，文本模式输出表格且 `stderr` 为空。
2. `TestEventsWatch_HappyPath_OnceAndCount_CleanNDJSON`：并发在 `/eng` 写入 3 条事件，启动 `erya events watch --space /eng --count 3`：
   - 验证 `stdout` 恰好有 3 行，每行均可独立 `json.Unmarshal` 为 `server.StreamFrame` 且 `kind == "event"`；
   - 验证 `stdout` 不含心跳帧、不含日志文本；
   - 验证 `--once` 收到 1 条事件即返回 `ExitOK (0)`。
3. `TestEventsWatch_IncludeHeartbeats_EmitsHeartbeatFrames`：开启 `--include-heartbeats`，验证收到心跳帧并更新游标。
4. `TestEventsWatch_GracefulCancel_ExitsZero`：启动 `watch` 后取消 `ctx`（模拟 `SIGINT`），验证立即退出且返回 `ExitOK (0)`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestEventsWatch_InvalidFlags_ReturnExitUsage`：`--once --count 2`（互斥）、`--count -1`、`--limit -1`、`--reconnect-backoff 0s`、`--max-reconnect-backoff 10ms --reconnect-backoff 100ms` 均返回 `ExitUsage (2)`。
2. `TestEventsWatch_401And403FailFastWithoutRetry`：服务端返回 `401 UNAUTHORIZED` 或 `403 PERMISSION_DENIED`；计数器断言服务端**只收到 1 次请求**（零重试），CLI 立即返回 `ExitAuth (3)`。
3. `TestEventsWatch_MaxReconnectsExceeded_ReturnsExitGeneral`：服务端持续返回 `503`，设置 `--max-reconnects 2 --reconnect-backoff 5ms`，断言恰好尝试初始 + 2 次重连后返回 `ExitGeneral (1)`，且重连日志全部在 `stderr`、`stdout` 为空。

### 4.3 对抗性与安全边缘测试（`TestEventsCLI_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `reconnect_preserves_cursor_epoch_and_clears_tail_only` | 测试桩服务端在发送第 1 条事件（`cursor=5, epoch=2`）后强制断开 TCP 连接；客户端启动时带 `--tail-only` | 客户端自动重连，第 2 次请求查询参数**精确包含 `after_cursor=5&expected_epoch=2` 且不含 `tail_only=true`**；最终无重复、无遗漏输出第 2 条事件，且 `stdout` 全程零重连日志污染 |
| `gap_frame_exit_on_gap_returns_exit_conflict` | 服务端推送 `StreamFrame{Kind: FrameGap, GapReason: ..., NextCursor: 100, JournalEpoch: 3}`，客户端带 `--exit-on-gap` | `stdout` 精确输出该 `gap` 单行 JSON 帧，CLI 返回 `ExitConflict (5)` |
| `tail_only_disconnect_before_first_frame_preserved` | 客户端带 `--tail-only` 启动，服务端返回 `200 OK` 后未发任何帧即断开 TCP | 重连请求**仍携带 `tail_only=true`**（不会从 `after_cursor=0` 误重放历史事件） |
| `vault_fence_events_silently_filtered` | `user:admin` 在 `--vault-fence` 空间 `/vault` 与公开空间 `/public` 各写 1 条事件；无权用户 `user:bob` 执行 `erya events watch --count 1` | `user:bob` 仅收到 `/public` 事件，`stdout` 与 `stderr` **绝不出现 `/vault` 任何信息** |
| `malformed_ndjson_line_never_corrupts_stdout` | 恶意/故障服务端流式输出 `not-json\n` + 合法事件帧 | 畸形行绝不写入 `stdout`（诊断写 `stderr`），不 panic |
| `redirect_refused_on_stream_client` | 恶意服务端对 `/api/v1/events/stream` 返回 `302 -> http://evil.local` | 流式客户端拒绝跟随、零重试，凭据不外泄 |
| `large_event_frame_above_64k_handled` | 服务端推送 `128 KiB` 单行事件帧 | 突破默认 `64 KiB` Scanner 限制正常解码输出（不报 `bufio.ErrTooLong`） |
| `token_never_leaked_in_reconnect_stderr` | 带 `--token watch-secret-777` 遭遇 `503` 重连与最终失败 | `stdout` 与 `stderr` **绝不含 `watch-secret-777`** |

---

## 5. 验收门禁（Stage 5 最终收官门禁）

1. `go build ./cmd/erya` 与 `CGO_ENABLED=0 go build ./cmd/erya` 均零错误通过；
2. `go test -race -count=1 ./internal/cli/...` 全部绿灯且无 `time.Sleep`；
3. `go run ./scripts/check-go-quality.go` 全量通过（含 `gofmt`、`go vet`、`golangci-lint`、`hookspurity`、`deadcode -test`、全量单测与按需 TLA+ 校验）。
