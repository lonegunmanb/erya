# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）已完工**，当前**冻结并细化 `Stage 2`（`docs/stage2/` 下的 `009`–`016` 八个微切片）**。Stage 2 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 3/4/...`，也不提前创建 `docs/stage3/`+ 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、已完工阶段：Stage 1 — L0 受控 Actor 运行时与双端 TLA+ 形式化工具链（✅ Completed）

详细总纲与分片归档见 [docs/stage1/README.md](./stage1/README.md)（`001`–`008` 全部通过 `check-go-quality.go` 与容器化 TLC 验收并合入 `main`）。

---

## 二、当前冻结阶段：Stage 2 — L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`）

详细总纲与保姆级实施细则见 [docs/stage2/README.md](./stage2/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`009`** | [009-space-tree-and-dual-principal-authz.md](./stage2/009-space-tree-and-dual-principal-authz.md) | 空间路径与 `@case-*` 解析、LCA、`CatalogState`（`/` + `/general`）、双主体 `User ∩ Agent` 权限、`VaultFence` 断继承与 `AllowedSearchScope` 差集 | `SWU = 9` (M) |
| **`010`** | [010-dynamic-ontology-and-principle-cards.md](./stage2/010-dynamic-ontology-and-principle-cards.md) | 版本化动态词表/规则、`mangle-go v0.7.0` 静态分层否定校验、目录树+专案向下继承合成与目的绑定 `PrincipleCard` 最小暴露裁决 | `SWU = 9` (M) |
| **`011`** | [011-immutable-evidence-ledger-and-mentions.md](./stage2/011-immutable-evidence-ledger-and-mentions.md) | `SpaceLedger` 只追加观测、`2P-Set` 乱序撤回森林、`CitesObsIDs` 同源转载独立根折叠（环路归零）与 `ScopedMention` 可逆聚类 | `SWU = 10` (M) |
| **`012`** | [012-mangle-provenance-evaluator-and-blast-radius.md](./stage2/012-mangle-provenance-evaluator-and-blast-radius.md) | `mangle-go` + `provenance.MemoryRecorder` 五态信念求值、`Inquiry`/`JudgmentReceipt` 撤回爆炸半径对账与遮结局 `ReplayCandidateRule` | `SWU = 11` (M) |
| **`013`** | [013-wikipedia-governance-revisions-and-bot-rollback.md](./stage2/013-wikipedia-governance-revisions-and-bot-rollback.md) | `SpaceState` 聚合根、三档 `AgentMode` + 跨目录双门禁、`PendingRevision` 人类批注转正/驳回、两版认知 `Diff` 与故障 Agent 批量回退 | `SWU = 9` (M) |
| **`014`** | [014-upward-hoist-leaf-split-and-symlinks.md](./stage2/014-upward-hoist-leaf-split-and-symlinks.md) | 单向上提 `Hoist`（硬禁下移 `Demote`）、零大模型叶空间拆分（撤回墓碑同行 + 共享实体上提）与 `RO`/`RW` 软链接防环投影/断链撤回 | `SWU = 11` (M) |
| **`015`** | [015-fast-entity-graph-preview-and-supernode-folding.md](./stage2/015-fast-entity-graph-preview-and-supernode-folding.md) | 空间内双向实体邻接表 + 跨空间实体足迹索引、`< 5ms` 超级节点度数折叠预览、LCA 上提顾问与零侧信道 `restricted_refs` | `SWU = 8` (S) |
| **`016`** | [016-cognitive-events-and-journal-domain.md](./stage2/016-cognitive-events-and-journal-domain.md) | 统一认知与治理事件纯差分器 `DiffCognitiveEvents` + `EventJournalActor` 领域核 `JournalState`（幂等环形队列、`cursor`/`epoch` `gap` 围栏与权限裁剪） | `SWU = 7` (S) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 2 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **TLA+ 模型先行的三大核心 Dapr Actor 与跨 Actor 联合验证（L2 `internal/actor/*`）**
   - 直接承载 Stage 2 交付的 `CatalogState`、`SpaceState` 与 `JournalState`，在 `contracts/actors/*_spec.go` 中完成 `SpaceCatalogActor("global")`、`SpaceActor(space_path)`、`EventJournalActor("global")` 单兵状态机规格与 TLC 验证；
   - 针对 `erya` 真实跨 Actor 协议（实体上提/软链接写穿投影、Outbox 到 `EventJournal` 游标无间隙交接）补充 `tools/specgen --compose` 联合规约并在真实 `daprhost` 下跑通联调。

2. **REST + WebSocket 控制面与旁路全局检索投影（L3-1 `internal/server` + `internal/search`）**
   - 双主体鉴权、防回填缓存、空间/词表/入账/修订历史/待批队列/Agent 批量回退/`< 5ms` 实体图预览 REST API；
   - 原生游标事件订阅流 `/api/v1/events/{poll,stream}`（支持 `--space` 前缀过滤，直供 CLI 与未来 `nerv` `signal`）；
   - 消费事件流的 `SearchProjection` SPI（单机内置 **SQLite FTS5**，预留集群版 **PostgreSQL 全文+`pgvector` / 二合一混合搜索引擎** 插件位，强制自由关键词搜索 100% 静默权限裁剪 + Vault Fence 差集排除）。

3. **`erya` CLI 先行闭环（L3-2 `cmd/erya` + `internal/cli`）**
   - 交付唯一二进制 `cmd/erya`：`erya server`、空间/软链接/上提预览/入账/撤回/批注审批/Agent 批量回退/全局搜索子命令，以及输出纯净单行 NDJSON、断线携 `cursor` 自愈续传的 **`erya events watch`**。

4. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

5. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、空间树与软链接导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
