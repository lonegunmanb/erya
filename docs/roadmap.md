# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）、Stage 2（`009`–`016`）、Stage 3（`017`–`021`）与 Stage 4（`022`–`026`）已完工**，当前**冻结并细化 `Stage 5`（`docs/stage5/` 下的 `027`–`031` 五个微切片）**。Stage 5 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 6/7/...`，也不提前创建 `docs/stage6/`+ 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。
- **Stage 3（`017`–`021`）**：L2 TLA+ 模型先行的三大核心 Dapr Actor、`--compose` 跨 Actor 联合证明与 `internal/actorhost` — 见 [docs/stage3/README.md](./stage3/README.md)。
- **Stage 4（`022`–`026`）**：L3-1 REST + WebSocket 控制面、原生游标事件流与零 CGo SQLite FTS5 `SearchProjection` 旁路检索 — 见 [docs/stage4/README.md](./stage4/README.md)。

---

## 二、当前冻结阶段：Stage 5 — L3-2 `erya` CLI 唯一二进制与原生事件流管道

详细总纲与保姆级实施细则见 [docs/stage5/README.md](./stage5/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`027`** | [027-cli-skeleton-config-and-secure-client.md](./stage5/027-cli-skeleton-config-and-secure-client.md) | `cmd/erya` 唯一入口、Cobra 根命令、`ERYA_*` 分层配置、默认安全 HTTP 客户端与 `health`/`version` | `SWU = 9` (M) |
| **`028`** | [028-server-daemon-auth-guard-and-shutdown.md](./stage5/028-server-daemon-auth-guard-and-shutdown.md) | `erya server` 双模式 Actor 宿主 + SQLite FTS5 索引器、非回环硬门禁、常量时间 Bearer 守卫与优雅停机 | `SWU = 10` (M) |
| **`029`** | [029-catalog-governance-and-symlink-cli.md](./stage5/029-catalog-governance-and-symlink-cli.md) | `catalog get`、`space create/mode/vault-fence/grant`、`agent ceiling set` 与 `symlink create/rm` | `SWU = 9` (M) |
| **`030`** | [030-space-mutation-governance-preview-and-search-cli.md](./stage5/030-space-mutation-governance-preview-and-search-cli.md) | `space mutate/review/rollback-bot/query/hoist`、`entity preview`（`<5ms` 图预览）与 `search` 全局检索 | `SWU = 10` (M) |
| **`031`** | [031-events-poll-and-ndjson-watch-cli.md](./stage5/031-events-poll-and-ndjson-watch-cli.md) | `events poll` 与纯净单行 NDJSON + 断线携 `(cursor, epoch)` 自愈续传的 `events watch` | `SWU = 10` (M) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 5 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

2. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、空间树与软链接导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
