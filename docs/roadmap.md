# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）、Stage 2（`009`–`016`）、Stage 3（`017`–`021`）、Stage 4（`022`–`026`）与 Stage 5（`027`–`031`）已完工**，且用户已通过 Google Stitch 定稿 WebUI 视觉与四大工作区规格（[docs/design/webui/DESIGN.md](./design/webui/DESIGN.md) + `new-01`..`new-04`）。当前**冻结并细化 `Stage 6`（`docs/stage6/` 下的 `032`–`051` 三波次 20 个微切片）**，覆盖 v2 五维重构、全端一致协作底座与内嵌 WebUI。Stage 6 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 7/8/...`，也不提前创建 `docs/stage7/`+ 目录**。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。
- **Stage 3（`017`–`021`）**：L2 TLA+ 模型先行的三大核心 Dapr Actor、`--compose` 跨 Actor 联合证明与 `internal/actorhost` — 见 [docs/stage3/README.md](./stage3/README.md)。
- **Stage 4（`022`–`026`）**：L3-1 REST + WebSocket 控制面、原生游标事件流与零 CGo SQLite FTS5 `SearchProjection` 旁路检索 — 见 [docs/stage4/README.md](./stage4/README.md)。
- **Stage 5（`027`–`031`）**：L3-2 `cmd/erya` 唯一二进制、`erya server` 守护进程、全套治理/空间/图预览/检索命令与断线游标自愈 NDJSON `erya events watch` — 见 [docs/stage5/README.md](./stage5/README.md)。

---

## 二、当前冻结阶段：Stage 6 — v2 五维正交底座重构、全端协作网关与内嵌 WebUI（`032`–`051`）

严格落实 [architecture-contract.md](./architecture-contract.md) §5 与 Google Stitch 定稿的 [docs/design/webui/DESIGN.md](./design/webui/DESIGN.md)（v2.0），分三波次 20 片推进（每片 `SWU <= 10`，且保障 API / CLI / WebUI / 未来 MCP 100% 一致），详细总纲与 8 大优先 CI 反例见 [docs/stage6/README.md](./stage6/README.md)：

| 波次 | 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :---: | :--- | :--- | :---: |
| **A** | **`032`** | [032-v2-package-visibility-and-imports-domain.md](./stage6/032-v2-package-visibility-and-imports-domain.md) | L1 包可见性矩阵、`ImportMode`、`PredicateConflictError` 与 AST 谓词别名重写 | `SWU = 9` (M) |
| **A** | **`033`** | [033-v2-peering-move-opaque-and-pr-domain.md](./stage6/033-v2-peering-move-opaque-and-pr-domain.md) | L1 Peering（双审/版绑/证绑/`LastModifiedBy` 禁自批）、搬家 `FactLocator`、`UpdateEntitySettings`、`TargetEntityIDs`/`DryRun` 与 `ApplySpaceMutationV2` | `SWU = 10` (M) |
| **A** | **`034`** | [034-v2-relation-scope-and-bounded-reader-domain.md](./stage6/034-v2-relation-scope-and-bounded-reader-domain.md) | L1 关系计距范围收集器（`ROOTS`/`DIRECTORY`）、`BoundedGraphReader` SPI 与方案 B 全图元 `OpaqueStub` 预览 | `SWU = 10` (M) |
| **A** | **`035`** | [035-v2-signed-union-eval-and-nib-contract-domain.md](./stage6/035-v2-signed-union-eval-and-nib-contract-domain.md) | L1 双极性 `UnionFact` 跨目录五态求值器、三态结果与 `nib` 晚到重验契约 | `SWU = 10` (M) |
| **A** | **`036`** | [036-v2-actors-tla-and-bounded-write-diff.md](./stage6/036-v2-actors-tla-and-bounded-write-diff.md) | L2 Actor v2 协议、独立单链 `peer_link_spec.go` TLA+ 证明、`SpaceActor` 有界写差分与分页查询 | `SWU = 10` (M) |
| **A** | **`037`** | [037-v2-bounded-query-coordinator-and-rest-api.md](./stage6/037-v2-bounded-query-coordinator-and-rest-api.md) | L3-1 有界查询协调器（5s 预算）、`CollectImportedOntologies`、搬家搜索隐私过滤与 10 个 v2 REST 路由 | `SWU = 10` (M) |
| **A** | **`038`** | [038-v2-cli-commands-and-legacy-drop.md](./stage6/038-v2-cli-commands-and-legacy-drop.md) | L3-2 `erya` CLI 切换至 `eval`（含 `revalidate`）/ `link` / `entity move/settings` / `space imports --alias` 并下线 `symlink`/`hoist` | `SWU = 10` (M) |
| **A** | **`039`** | [039-v1-retirement-minimal-tla-and-ci-acceptance.md](./stage6/039-v1-retirement-minimal-tla-and-ci-acceptance.md) | 8 大 CI 反例与成本基准验收 -> 原子退役 v1 死代码与极简 3 通道 TLA+ 终证 | `SWU = 9` (M) |
| **B** | **`040`** | [040-webui-wiki-grammar-redactor-and-store.md](./stage6/040-webui-wiki-grammar-redactor-and-store.md) | 纯 `internal/collab`：冻结四原语 EBNF 解析器（CommonMark 围栏）、全量脱敏表、后脱敏 TOC、`entity_id` 主键 SQLite 与共享语料 | `SWU = 9` (M) |
| **B** | **`041`** | [041-webui-wiki-rest-saga-and-cli.md](./stage6/041-webui-wiki-rest-saga-and-cli.md) | Wiki REST、确定性三阶段跨 Actor Saga、单次水合响应、部分可见禁覆盖保护与 `erya wiki/draft` CLI | `SWU = 10` (M) |
| **B** | **`042`** | [042-webui-comments-and-unified-inbox.md](./stage6/042-webui-comments-and-unified-inbox.md) | PR 行内批注线程与有界 `GET /api/v1/inbox` 4 类待审聚合（含脱敏 `pending_ledger_adds`/`retract_links`）（API + CLI） | `SWU = 9` (M) |
| **B** | **`043`** | [043-webui-blob-gateway-and-browser-session.md](./stage6/043-webui-blob-gateway-and-browser-session.md) | `os.OpenRoot` 流式 Blob `Range` 网关、`Observation` 媒体元数据（`http/https` 白名单）+ 浏览器只读会话 Cookie & `/api/v1/ws` 防 CSWSH（API + CLI） | `SWU = 10` (M) |
| **B** | **`044`** | [044-v2-archive-domain-actor-and-tla.md](./stage6/044-v2-archive-domain-actor-and-tla.md) | L1 软归档与防孤儿恢复领域核 + L2 `SpaceCatalogActor` 归档命令与 `peer_link_spec.go` 不可复活 TLA+ 证明 | `SWU = 9` (M) |
| **B** | **`045`** | [045-v2-archive-rest-search-and-cli.md](./stage6/045-v2-archive-rest-search-and-cli.md) | L3-1 归档跨 Actor 幂等墓碑编排、搜索排除归档实体、有界 `kind=CLAIM` 与 L3-2 归档 CLI | `SWU = 10` (M) |
| **C** | **`046`** | [046-webui-scaffold-hud-shell-and-embed.md](./stage6/046-webui-scaffold-hud-shell-and-embed.md) | `web/` Vue 3 + TS 骨架、`DESIGN.md` HUD、只读会话登录、`⌘K`、`/api/v1/ws` 抽屉与 `go:embed` 静态托管 | `SWU = 10` (M) |
| **C** | **`047`** | [047-webui-new-01-read-and-history.md](./stage6/047-webui-new-01-read-and-history.md) | `new-01`（上）：`markdown-it(html:false)` + VNode 无框阅读、后脱敏 TOC、单目录 as-of 锁推演、三合一检视、音视频 `Range` 播放与历史 Diff | `SWU = 10` (M) |
| **C** | **`048`** | [048-webui-new-01-editor-and-comments.md](./stage6/048-webui-new-01-editor-and-comments.md) | `new-01`（下）：原生 Markdown 全文语境修订编辑器、`@+Tab` 纯文本插入、部分可见保护、PR 行内批注与降权草稿拯救 | `SWU = 10` (M) |
| **C** | **`049`** | [049-webui-new-02-review-inbox.md](./stage6/049-webui-new-02-review-inbox.md) | `new-02`：统一审查与待办（主谓宾版本绑定审批、显式渲染 `pending_ledger_adds`/`retract_links`、`dry_run` Bot 回退与共享 `SpaceSettingsPanel`） | `SWU = 10` (M) |
| **C** | **`050`** | [050-webui-new-03-knowledge-graph.md](./stage6/050-webui-new-03-knowledge-graph.md) | `new-03`：方案 B 渐进探索关联图谱（≤6 边、单实体 `◇`、拖拽角度重排、`+` 展开既有节点 0.00px 冻结） | `SWU = 10` (M) |
| **C** | **`051`** | [051-webui-new-04-space-explorer-and-e2e.md](./stage6/051-webui-new-04-space-explorer-and-e2e.md) | `new-04`：类文件管理器目录控制台（多选/剪切粘贴/拖拽搬家、归档回收站）与全端 E2E 收官验收 | `SWU = 10` (M) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 6 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 透传 Stage 6 冻结的 v2 + Wave B 全部能力（读写/推演/图谱/检索/词条/草稿/Blob/归档）及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`，确保 **API / CLI / WebUI / MCP 四端 100% 一致**。

2. **高阶自主学习与集群扩展（`Cortex` / `Consolidation` / `nib` 深度协同）**
   - 接通 `nib` 异步深度推理执行器、统计特征/规则运算符库、大规模集群 PostgreSQL 混合检索（`tsvector` + `pg_trgm` + `pgvector`）与多节点 `nerv` 信号编排。
