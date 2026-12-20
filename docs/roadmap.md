# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）与 Stage 2（`009`–`016`）已完工**，当前**冻结并细化 `Stage 3`（`docs/stage3/` 下的 `017`–`021` 五个微切片）**。Stage 3 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 4/5/...`，也不提前创建 `docs/stage4/`+ 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。

---

## 二、当前冻结阶段：Stage 3 — L2 TLA+ 模型先行的三大核心 Dapr Actor、跨 Actor 联合验证与集群宿主

详细总纲与保姆级实施细则见 [docs/stage3/README.md](./stage3/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`017`** | [017-event-journal-actor.md](./stage3/017-event-journal-actor.md) | `EventJournalActor("global")`：模型规约、生成 Actor、纯 `domain` 适配、TLC 证明与 `MemHarness` 幂等/纪元/权限轮询闭环 | `SWU = 9` (M) |
| **`018`** | [018-space-catalog-actor.md](./stage3/018-space-catalog-actor.md) | `SpaceCatalogActor("global")`：目录树/双主体治理、软链接注册/断链广播、足迹同步、两阶段协调互斥与超时活性 TLC 证明 | `SWU = 11` (M) |
| **`019`** | [019-space-actor.md](./stage3/019-space-actor.md) | `SpaceActor(space_path)`：单空间三档入账、人类批注审批、Bot 批量回退、软链接投影队列排空活性 TLC 证明与锁外只读推理 | `SWU = 12` (M) |
| **`020`** | [020-specgen-compose-and-cluster-tla.md](./stage3/020-specgen-compose-and-cluster-tla.md) | `tools/specgen --compose` 跨 Actor 联合规约解析与 `EryaCluster` 联合 TLA+ 证明、`verify-tla.ps1` 接入与负控变异阻断测试 | `SWU = 11` (M) |
| **`021`** | [021-actorhost-memcluster-and-dapr-integration.md](./stage3/021-actorhost-memcluster-and-dapr-integration.md) | `internal/actorhost`：`TransformOutgoing` 富载荷装配、`MemCluster`（`InMemoryBus`+防死锁）全链路联调与 Tier 2 真实 `daprhost` SQLite 冷重启验证 | `SWU = 10` (M) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 3 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **REST + WebSocket 控制面与旁路全局检索投影（L3-1 `internal/server` + `internal/search`）**
   - 双主体鉴权、防回填缓存、空间/词表/入账/修订历史/待批队列/Agent 批量回退/`< 5ms` 实体图预览 REST API；
   - 原生游标事件订阅流 `/api/v1/events/{poll,stream}`（支持 `--space` 前缀过滤，直供 CLI 与未来 `nerv` `signal`）；
   - 消费事件流的 `SearchProjection` SPI（单机内置 **SQLite FTS5**，预留集群版 **PostgreSQL 全文+`pgvector` / 二合一混合搜索引擎** 插件位，强制自由关键词搜索 100% 静默权限裁剪 + Vault Fence 差集排除）。

2. **`erya` CLI 先行闭环（L3-2 `cmd/erya` + `internal/cli`）**
   - 交付唯一二进制 `cmd/erya`：`erya server`、空间/软链接/上提预览/入账/撤回/批注审批/Agent 批量回退/全局搜索子命令，以及输出纯净单行 NDJSON、断线携 `cursor` 自愈续传的 **`erya events watch`**。

3. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

4. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、空间树与软链接导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
