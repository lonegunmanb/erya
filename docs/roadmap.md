# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）至 Stage 6（`032`–`051`）已完工**，且用户已通过 Google Stitch 定稿 Stage 7 WebUI v3.0 视觉规范与 5 个全交互原型（[docs/design/webui/DESIGN.md](./design/webui/DESIGN.md) v3.0 + `s7-01..05.html`）。当前**冻结并细化 `Stage 7`（`docs/stage7/` 下的 `052`–`085` 五波次 34 个微切片）**，覆盖本体与过程建模、私有草稿委托协同、MCP 控制面、规范 URI、事件自动建单与 WebUI v3.0 协同编辑器。Stage 7 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 8/9/...`，也不提前创建 `docs/stage8/`+ 目录**。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。
- **Stage 3（`017`–`021`）**：L2 TLA+ 模型先行的三大核心 Dapr Actor、`--compose` 跨 Actor 联合证明与 `internal/actorhost` — 见 [docs/stage3/README.md](./stage3/README.md)。
- **Stage 4（`022`–`026`）**：L3-1 REST + WebSocket 控制面、原生游标事件流与零 CGo SQLite FTS5 `SearchProjection` 旁路检索 — 见 [docs/stage4/README.md](./stage4/README.md)。
- **Stage 5（`027`–`031`）**：L3-2 `cmd/erya` 唯一二进制、`erya server` 守护进程、全套治理/空间/图预览/检索命令与断线游标自愈 NDJSON `erya events watch` — 见 [docs/stage5/README.md](./stage5/README.md)。
- **Stage 6（`032`–`051`）**：v2 五维正交底座重构、全端协作/Blob/归档网关与内嵌 WebUI（`new-01`..`new-04`） — 见 [docs/stage6/README.md](./stage6/README.md)。

---

## 二、当前冻结阶段：Stage 7 — 本体与过程建模、私有草稿委托协同、MCP 控制面与 WebUI v3.0（`052`–`085`）

严格落实《Erya 本体与过程建模设计》与 [DESIGN.md](./design/webui/DESIGN.md)（v3.0 + `s7-01..05.html`）定稿契约，分五波次 **34 个微切片（`052`–`085`）** 推进（全部按实测存量 LOC 核算严格 `SWU <= 11`，保障 API / CLI / WebUI / MCP 四端一致），详细总纲、依赖图与 14 大新增 CI 反例（`CE-09`..`CE-22`）见 [docs/stage7/README.md](./stage7/README.md)：

- **Wave A（`052`–`058`）**：L1 本体与过程建模领域核（`ObjectKind`/`role/3`、写读两阶段防高扇出、事件消歧与不可变 `SemanticManifest`、五态裁决进四值守卫与 16 组合、双时态回放与 `CoverageProof`）及 L2 `SpaceCatalogActor` / `SpaceActor` 单 Actor 独立扩展。
- **Wave B（`059`–`062`）**：纯 `internal/collab` 扩展行内原语与四轴静态防呆、L3 过程发布与 `/diff-upgrade` API、读侧两阶段协调器与 `/replay` API 及 CLI 对齐。
- **Wave C（`063`–`066`）**：个人绑定委托凭据与三重权限交集、SQLite 三生命周期草稿存储与四条件原语补丁、草稿协同 REST/WS/双 CAS 发布/独立 CLI 及独立 L3 `DraftSession.tla` 验证。
- **Wave D（`067`–`071`）**：L3-3 MCP Server（`/mcp` + `erya mcp stdio` + `subscriptions/listen`）、MCP 草稿五工具与 `focus_ref` Awareness、WebUI CodeMirror 6 `@codemirror/collab` + Live Preview 12 类原语胶囊实时渲染 + 只读 SVG 状态机与四轴诊断条（零 Agent 聊天框/按钮）。
- **Wave E（`072`–`085`）**：统一 `erya://<ws_id>/...` 规范 URI 与 JSON-LD 四端接入、事件按规则自动建单（`[[spawn]]`、五态守卫、`SpaceActor` 双唯一预留回执、跨 Actor Saga 恢复、三方合取严格模式与 PR 漂移重验、撤回更正三态分离、独立 L3 `ProcessSpawn.tla`）、WebUI v3.0 闭环（`083` `+ 新建词条`/委托凭据抽屉/双时态回放，`084` 图谱 v3.0/漂移审批/目录筛选），以及 `085` 十四大 CI 反例与全栈 E2E 收官。

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 7 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **草稿字段级语义补丁（Phase 5 演进）**
   - 在原语级补丁之上引入属性/字段级语义补丁（如 `set_primitive_attribute`），允许并发修改同一迁移的不同属性（如 `#match` 与 `#guard`）并保留原文格式。

2. **跨目录任意历史时刻查询与高阶集群扩展（`Cortex` / `Consolidation` / `nib` 深度协同）**
   - 从首版“已保存可验证快照”演进至跨目录任意历史时刻回放；接通 `nib` 异步深度推理执行器、统计特征/规则运算符库、大规模集群 PostgreSQL 混合检索（`tsvector` + `pg_trgm` + `pgvector`）与多节点 `nerv` 信号编排。
