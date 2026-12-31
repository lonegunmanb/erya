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

## 二、已完成 / 当前推进阶段

- **Stage 7（`052`–`085`，本体与过程建模、私有草稿委托协同、MCP 控制面与 WebUI v3.0）**：详细总纲、依赖图与 14 大新增 CI 反例（`CE-09`..`CE-22`）见 [docs/stage7/README.md](./stage7/README.md)。
- **Stage 8（Active — 空间级版本化描图纸 Overlay、高效批量导入、全链路审批与 WebUI 四屏叠影闭环，`086`–`102`）**：详细总纲、可移植 `OverlayStore` SPI（面向未来 PostgreSQL 切换）、四波次 17 个微切片（全部实测 `SWU <= 12` 并逐片通过独立对抗审查）、6 大新增 CI 反例（`CE-23`..`CE-28`）与 Stitch 定稿原型 `s8-01..04.html` 见 [docs/stage8/README.md](./stage8/README.md)。
- **Stage 9（Active — 文档与外链知识编译，接入 `nib` 双模式底座 + Stage 8 描图纸审批，`103`–`113`）**：详细总纲、8 项架构决策、4 波次 11 个微切片（全部实测 `SWU <= 12`）与 6 大新增 CI 反例（`CE-29`..`CE-34`）见 [docs/stage9/README.md](./stage9/README.md)。

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 8 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **草稿字段级语义补丁（Phase 5 演进）**
   - 在原语级补丁之上引入属性/字段级语义补丁（如 `set_primitive_attribute`），允许并发修改同一迁移的不同属性（如 `#match` 与 `#guard`）并保留原文格式。

2. **跨目录任意历史时刻查询与高阶集群扩展（`Cortex` / `Consolidation` / `nib` 深度协同）**
   - 从首版“已保存可验证快照”演进至跨目录任意历史时刻回放；接通 `nib` 异步深度推理执行器、统计特征/规则运算符库、大规模集群 PostgreSQL 混合检索（`tsvector` + `pg_trgm` + `pgvector`）与多节点 `nerv` 信号编排。
