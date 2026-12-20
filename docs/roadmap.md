# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）、Stage 2（`009`–`016`）与 Stage 3（`017`–`021`）已完工**，当前**冻结并细化 `Stage 4`（`docs/stage4/` 下的 `022`–`026` 五个微切片）**。Stage 4 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 5/6/...`，也不提前创建 `docs/stage5/`+ 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。
- **Stage 3（`017`–`021`）**：L2 TLA+ 模型先行的三大核心 Dapr Actor、`--compose` 跨 Actor 联合证明与 `internal/actorhost` — 见 [docs/stage3/README.md](./stage3/README.md)。

---

## 二、当前冻结阶段：Stage 4 — L3-1 REST + WebSocket 控制面、原生游标事件流与 `SearchProjection` 旁路检索

详细总纲与保姆级实施细则见 [docs/stage4/README.md](./stage4/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`022`** | [022-server-facade-auth-and-catalog-api.md](./stage4/022-server-facade-auth-and-catalog-api.md) | `MemCluster.Invoker()`、`ActorClient` 强类型门面、双主体 HTTP 鉴权中间件与空间目录/权限/软链接 REST API | `SWU = 9` (M) |
| **`023`** | [023-space-governance-writethrough-and-graph-api.md](./stage4/023-space-governance-writethrough-and-graph-api.md) | 空间证据入账、维基审批/Bot 批量回退、L3 `RW` 软链接直连写穿、两阶段 Hoist 与零侧信道 `< 5ms` 实体图预览 API | `SWU = 11` (M) |
| **`024`** | [024-native-events-sse-ndjson-and-websocket.md](./stage4/024-native-events-sse-ndjson-and-websocket.md) | `/api/v1/events/poll`、SSE/NDJSON `/api/v1/events/stream`、WebSocket `/api/v1/ws`（`coder/websocket`）与 `tail_only`/`gap` 推送 | `SWU = 10` (M) |
| **`025`** | [025-search-projection-spi-and-sqlite-fts5.md](./stage4/025-search-projection-spi-and-sqlite-fts5.md) | `internal/search` `SearchProjection` SPI + 零 CGo `modernc.org/sqlite` FTS5 中英文检索与前置 `VaultFence` 安全裁剪 | `SWU = 10` (M) |
| **`026`** | [026-journal-indexer-and-search-api.md](./stage4/026-journal-indexer-and-search-api.md) | 异步 `JournalIndexer`（含 `GapDetected` 自动全量重建）与 `GET /api/v1/search` 零泄漏全局检索端点 | `SWU = 10` (M) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 4 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **`erya` CLI 先行闭环（L3-2 `cmd/erya` + `internal/cli`）**
   - 交付唯一二进制 `cmd/erya`：`erya server`、空间/软链接/上提预览/入账/撤回/批注审批/Agent 批量回退/全局搜索子命令，以及输出纯净单行 NDJSON、断线携 `cursor` 自愈续传的 **`erya events watch`**。

2. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

3. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、空间树与软链接导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
