# 阶段四（Stage 4）开发总纲：L3-1 REST + WebSocket 控制面、原生游标事件流与 `SearchProjection` 旁路检索（`internal/server` + `internal/search`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 4 包含 **5 个按序递进的保姆级微切片（`022`–`026`，每片严格 `SWU <= 11`）**，承接已完工的 Stage 1（L0）、Stage 2（L1 `internal/domain`）与 Stage 3（L2 三大 Dapr Actor 与 `internal/actorhost`）。在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 之前，**必须完整通读本总纲与对应分片蓝图**，每片收尾必须通过 **`go run ./scripts/check-go-quality.go`**。

---

## 1. Stage 4 边界与五大保命铁律（违反任意一条必被门禁拦截！）

Stage 4 严格遵守 L3 交付先后序的第一棒：**只构建 `internal/server`（REST + SSE/NDJSON + WebSocket 控制面）与 `internal/search`（`SearchProjection` SPI + 零 CGo SQLite FTS5 + 异步事件索引器）**，为下一阶段的 `cmd/erya` CLI 与 MCP Server 提供 100% 稳定、经真实 `httptest.NewServer` + `MemCluster` 线缆级测试锁定的 HTTP/WS 契约。

- **Stage 4 严禁触碰的范围（Out of Scope）**：
  - 严禁创建 `cmd/erya` 或任何 `cmd/` 下二进制（留给紧随其后的 CLI 阶段）；
  - 严禁编写 MCP Server（`/mcp` / `erya mcp stdio`）或 `web/` 前端代码（WebUI 仍受 Google Stitch 硬前置门禁锁定）；
  - 严禁引入任何依赖 CGo 的库（特别是 **绝对禁止 `github.com/mattn/go-sqlite3`**！`.golangci.yml` 的 `depguard: no_cgo` 与 `CGO_ENABLED=0` 会直接拦截）。

### 🔴 开发 Agent 必守的五条静态与架构铁律

1. **零 CGo 纯 Go 依赖锁定**：
   - HTTP 路由复用已在 `go.mod` 中的 `github.com/go-chi/chi/v5 v5.3.2`；
   - WebSocket 使用纯 Go `github.com/coder/websocket v1.8.15`；
   - 单机内置 FTS5 检索投影使用纯 Go **`modernc.org/sqlite v1.54.0`**（原生内置 FTS5，零 CGo！驱动名为 `"sqlite"`）。
2. **统一 `relay.ActorInvoker` 抽象（一套 Server 同时兼容 `MemCluster` 与 `DaprActorHost`）**：
   - `internal/server` **不直接耦合** `MemCluster` 或 `DaprActorHost`，仅依赖 `relay.ActorInvoker`（由 `022` 在 `MemCluster` 补齐 3 行 `Invoker() relay.ActorInvoker` 导出方法），从而让全部 REST/WS/Search 端到端测试在 Tier 1（零外部进程 `< 1s`）与 Tier 2（真实 `daprhost` SQLite）100% 复用同一套装配路径！
3. **`RW` 软链接必须由 L3 直连宿主 `SpaceActor(host)`（严禁 `SpaceActor(B) -> SpaceActor(A)` 同步重入）**：
   - `023` 的写接口收到 `via_symlink_link_id` 时，先查 `SpaceCatalogActor` 校验 `ResolveWriteThroughTarget`（`Active`、`Mode == RW`、`ExpectedEpoch`、入口门禁），随后**直接路由至宿主 `SpaceActor(hostSpacePath)`** 执行 `ApplyMutation`。
4. **防探测安全红线（`PreviewEntityGraph` + `SearchProjection` + 事件流）**：
   - `POST /api/v1/entities/preview`：调用者对包含该实体的**任何**空间均无 `PermRead` 时，一律返回 `404 NOT_FOUND`（零 `restricted_refs` 泄漏）；
   - `GET /api/v1/search` 与 `/api/v1/events/{poll,stream}` + `/api/v1/ws`：前置注入 `AllowedSearchScope`（`AllowedSpacePrefixes` + `DeniedVaultFencePrefixes`）并用 `domain.MatchSearchScope` 严格裁剪，**对无权或 `VaultFence` 隔离空间的命中保持 100% 静默零提示**！
5. **`.golangci.yml`（`bodyclose`、`noctx`、`funlen <= 80`、`gocognit <= 30`、`errorlint`）与 `deadcode -test`**：
   - 所有生产 HTTP 请求与 SQL 查询必须传 `ctx`（`sql.DB.QueryContext` / `ExecContext`），所有 `rows.Close()` / `resp.Body.Close()` 必须显式 `defer` 关闭，每个生产函数体 `<= 80` 行，所有导出与私有函数必须被测试覆盖。

---

## 2. Stage 4 统一源码目录布局

```text
erya/
└── internal/
    ├── actorhost/
    │   └── mem_cluster.go              # [022] 导出 Invoker() relay.ActorInvoker (3 行)
    ├── search/
    │   ├── spi.go                      # [025] SearchProjection SPI、DocumentKind、SearchQuery/Response 与 HybridClusterConfig
    │   ├── sqlite_fts5.go              # [025] 纯 Go modernc.org/sqlite FTS5 实现 + 前置 VaultFence 权限裁剪
    │   ├── sqlite_fts5_test.go         # [025] 中文/英文检索、FTS5 语法防注入、VaultFence 静默裁剪与重开恢复单测
    │   └── indexer.go                  # [026] 异步 EventJournal 消费索引器 (含 GapDetected 全量自愈重建)
    └── server/
        ├── errors.go                   # [022] 统一 JSON 错误信封 APIError 与领域错误 -> HTTP 状态码映射
        ├── auth.go                     # [022] 双主体 HTTP 鉴权中间件 (Header/自定义 Authenticator) 与 Context 读取
        ├── facade.go                   # [022] 强类型 ActorClient (封装 relay.ActorInvoker + 祖先本体链收集)
        ├── server.go                   # [022..026] chi.Router 装配、/healthz 与全量 /api/v1/... 路由注册
        ├── handlers_catalog.go         # [022] 目录树、三档 AgentMode、VaultFence、权限、Agent 上限与软链接 REST API
        ├── catalog_api_test.go         # [022] httptest + MemCluster 端到端与五轴对抗测试
        ├── handlers_space.go           # [023] 空间入账(含 RW 直连写穿)、批注审批、Bot 回退、只读查询与两阶段上提 API
        ├── handlers_graph.go           # [023] < 5ms 实体关联图预览与 LCA 上提顾问 API
        ├── space_api_test.go           # [023] 四幕剧 REST 闭环、RW 写穿、批注/回退与零泄漏预览对抗测试
        ├── event_hub.go                # [024] 游标轮询泵、断线防回填 (tail_only) 与 gap 控制帧逻辑
        ├── handlers_events.go          # [024] /api/v1/events/poll、SSE/NDJSON /api/v1/events/stream 与 /api/v1/ws
        ├── events_api_test.go          # [024] Poll/SSE/NDJSON/WebSocket 线缆级端到端与 VaultFence 过滤测试
        ├── handlers_search.go          # [026] GET /api/v1/search 旁路安全裁剪全局检索端点
        └── search_api_test.go          # [026] MemCluster + SQLiteFTS5 + JournalIndexer + HTTP 全链路与 Gap 重建测试
```

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 11`）

```mermaid
flowchart LR
    S022["022: ActorClient、双主体鉴权与目录/软链接 REST<br/>(SWU = 9)"] --> S023["023: 空间入账/治理、RW 写穿与 <5ms 图预览 REST<br/>(SWU = 11)"]
    S022 --> S024["024: 原生游标事件 Poll / SSE-NDJSON / WebSocket<br/>(SWU = 10)"]
    S025["025: SearchProjection SPI + 纯 Go SQLite FTS5<br/>(SWU = 10)"] --> S026["026: 异步 JournalIndexer + /api/v1/search<br/>(SWU = 10)"]
    S023 --> S026
    S024 --> S026
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`022`** | 3 | 3 | 0 | 3 | 0 | **9** | M | `MemCluster.Invoker()`、双主体鉴权中间件、目录树/权限/软链接 REST + `httptest` 闭环 |
| **`023`** | 4 | 3 | 1 | 3 | 0 | **11** | M | 四幕剧入账/查询、三档批注/Bot 回退、L3 `RW` 软链接直连写穿、两阶段 Hoist 与 `<5ms` 图预览 |
| **`024`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `/api/v1/events/poll`、SSE/NDJSON `/stream`、WebSocket `/ws`、`tail_only` 与 `gap` 推送 |
| **`025`** | 3 | 2 | 0 | 3 | 2 | **10** | M | `SearchProjection` SPI、零 CGo `modernc.org/sqlite` FTS5 中英文检索与 `VaultFence` 前置裁剪 |
| **`026`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `JournalIndexer` 游标消费 + `GapDetected` 自动全量重建与 `GET /api/v1/search` 端到端闭环 |
