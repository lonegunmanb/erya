# 分片 024：原生游标事件订阅（`/api/v1/events/poll`、SSE/NDJSON `/stream` 与 WebSocket `/api/v1/ws`）

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§4.2、§4.3。
> **前置依赖**：`022`（`ActorClient`、双主体鉴权、`Server`）。
> **工作量预算**：`C=3, B=3, L=1 (≈900 LOC), S=3, G=0 => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片交付 `erya` 原生游标事件订阅控制面，同时服务下一阶段的 **`erya events watch`（纯净单行 NDJSON CLI 管道）**、未来 **`nerv` 感知信号接入（`signal` 源）**、**MCP SEP-3415** 与 **WebUI 实时事件工作台**：
1. **游标轮询端点（`GET /api/v1/events/poll`）**：支持 `after_cursor`、`expected_epoch`、`space`（目录前缀过滤）、`types`（逗号分隔事件类型白名单）与 `limit`，返回精确 `domain.JournalPollResp`（含 `gap_detected`/`gap_reason` 围栏）。
2. **长连接流式订阅（`GET /api/v1/events/stream`）**：
   - 默认输出标准 **SSE（`Content-Type: text/event-stream`）**（带 `id: <cursor>`、`event: erya.event` 或 `event: erya.gap`、`data: <json>\n\n`）；
   - 当请求头 `Accept: application/x-ndjson` 或查询参数 `format=ndjson` 时，输出**纯净单行 NDJSON**（`Content-Type: application/x-ndjson`，每条记录或 `gap` 控制帧占严格 1 行，专为 `erya events watch | jq` 与 `nerv` 管道设计！）；
   - 支持 **`tail_only=true`**（断线/新开页面防回填模式：首次连接先探测当前最新游标，仅推送连接之后的新增事件，绝不回放历史洪峰！）。
3. **全双工 WebSocket 实时事件流（`GET /api/v1/ws`）**：引入纯 Go **`github.com/coder/websocket v1.8.15`**，升级后按连接上下文的 `CallerPrincipal` 与订阅参数持续推送 JSON `StreamFrame{Kind: "event" | "gap" | "heartbeat", Record?, Gap?, NextCursor, JournalEpoch}`，并在客户端断开或 `ctx.Done()` 时零协程泄漏地干净退出！

---

## 2. 精确文件清单（共 6 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `go.mod` / `go.sum` | — | 引入纯 Go `github.com/coder/websocket v1.8.15` 并 `go mod tidy` |
| Modify | `internal/server/facade.go` | `server` | 增量补齐 `ActorClient.PollEvents` 方法 |
| Create | `internal/server/event_hub.go` | `server` | `StreamParams`、`StreamFrame`、`ParseStreamParams` 与带防回填/间隔轮询的 `StreamEvents(ctx, ...)` 公共泵 |
| Create | `internal/server/handlers_events.go` | `server` | `/api/v1/events/poll`、`/api/v1/events/stream`（SSE + NDJSON）与 `/api/v1/ws`（WebSocket） |
| Modify | `internal/server/server.go` | `server` | 挂载上述 3 条事件订阅路由与可配置 `EventPollInterval`（默认 `50ms`，单测可设 `5ms`） |
| Create | `internal/server/events_api_test.go` | `server_test` | `httptest.NewServer` + `MemCluster` 的 Poll / SSE / NDJSON / WebSocket / `VaultFence` / `gap` 对抗测试 `TestEventsAPI_Adversarial` |

---

## 3. 保姆级实现细则（防协程泄漏与 `VaultFence` 权限泄漏！）

### 3.1 `StreamFrame` 统一线缆格式（`event_hub.go`）

```go
type StreamFrameKind string

const (
	FrameEvent     StreamFrameKind = "event"
	FrameGap       StreamFrameKind = "gap"
	FrameHeartbeat StreamFrameKind = "heartbeat"
)

type StreamFrame struct {
	Kind         StreamFrameKind       `json:"kind"`
	JournalEpoch uint64                `json:"journal_epoch"`
	NextCursor   uint64                `json:"next_cursor"`
	Record       *domain.JournalRecord `json:"record,omitempty"`
	GapReason    domain.GapReason      `json:"gap_reason,omitempty"`
}

type StreamParams struct {
	AfterCursor   uint64
	ExpectedEpoch uint64
	SpacePrefix   string
	EventTypes    []domain.EventType
	Limit         int
	TailOnly      bool // true 且 AfterCursor == 0 时从当前最新游标起跳，防历史回填
	FormatNDJSON  bool
}
```
- **`tail_only=true` O(1) 队尾探测铁律**：当 `TailOnly && AfterCursor == 0` 时，首次连接用 `PollEvents(AfterCursor: math.MaxUint64)` 探测当前队尾——`domain.PollJournal` 立即返回 `GapCursorInFuture` 并带回精确的 `JournalEpoch` 与 `NextCursor = j.NextCursor - 1`（空日志时为 `0`）；将本地 `expectedEpoch = resp.JournalEpoch`、`afterCursor = resp.NextCursor` 起点对齐且**不向客户端发射 `FrameGap`**，随后仅推送新到达的事件（彻底解决历史超过 `100` 条时的回放洪峰！）。
- **每次轮询强制以最新 `CatalogSnapshot` 做静默权限裁剪**：
  - `StreamEvents` 每一拍先调用 `GetCatalogSnapshot(Caller: &principal)`，再调 `PollEvents(CatalogSnapshot: snap.Catalog, Subscriber: principal, Poll: ...)`，确保管理员一旦在运行期给 `/internal/hr` 打开 `VaultFence` 或收回某用户读权限，已建立的 SSE/WebSocket 长连接下一拍立刻生效不再漏推新事件！
  - 若 `res.GapDetected == true`：发射 `StreamFrame{Kind: FrameGap, JournalEpoch: res.JournalEpoch, NextCursor: res.NextCursor, GapReason: res.GapReason}` 并更新本地 `expectedEpoch = res.JournalEpoch`、`afterCursor = res.NextCursor`（或按配置通知客户端触发重同步）；
  - 客户端断开（`r.Context().Done()`）或写失败时立即退出循环，严禁残留孤儿 goroutine！
- **WebSocket 升级与读泵（`handlers_events.go`）**：
  - 使用 `websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})`（仅本机/同源或由上层反向代理控 CORS）；
  - 使用 `wsCtx := conn.CloseRead(r.Context())`（`coder/websocket` 内置读泵：自动处理客户端 Close/Ping 控制帧，一旦客户端关闭连接立即取消 `wsCtx`，零手写泄漏协程！）。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestEventsAPI_PollSSEAndNDJSONStream`：在 `MemCluster` 写入空间变更事件，分别验证：① `GET /api/v1/events/poll` 游标翻页与 `space=/sales` 前缀过滤；② `GET /api/v1/events/stream?format=ndjson` 逐行解析单行 NDJSON；③ `GET /api/v1/events/stream?tail_only=true` 连接后绝不回放历史旧事件，仅收到连接后新写入的事件；
2. `TestEventsAPI_WebSocketLivePushAndGapDetection`：用 `coder/websocket.Dial` 连入 `GET /api/v1/ws?after_cursor=0`，实时收到推送的 `FrameEvent`；调用 `cluster.Journal().RotateEpoch(...)` 后，断言携带旧 `expected_epoch` 的订阅端立刻收到 `Kind == FrameGap && GapReason == domain.GapEpochMismatch`；
3. `TestEventsAPI_Adversarial`：覆盖 `VaultFence` 隔离区 `/internal/hr` 事件对 `user:alice` 在 Poll/NDJSON/WebSocket 三条通道上全部 100% 静默过滤且游标正常推进、非法 `after_cursor=abc` / 非法 `space=/../bad` 返回 `400`、未鉴权连 `/api/v1/ws` 返回 `401`。

```powershell
go run ./scripts/check-go-quality.go
```
