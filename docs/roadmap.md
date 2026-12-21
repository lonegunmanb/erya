# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：**Stage 1（`001`–`008`）、Stage 2（`009`–`016`）、Stage 3（`017`–`021`）、Stage 4（`022`–`026`）与 Stage 5（`027`–`031`）已完工**，当前**冻结并细化 `Stage 6`（`docs/stage6/` 下的 `032`–`039` 八个绞杀者渐进重构微切片）**。Stage 6 之后的能力演进仍保留逻辑先后方向，**不预先编号为固定的 `Stage 7/8/...`，也不提前创建 `docs/stage7/`+ 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、已完工阶段（✅ Completed）

- **Stage 1（`001`–`008`）**：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链 — 见 [docs/stage1/README.md](./stage1/README.md)。
- **Stage 2（`009`–`016`）**：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`） — 见 [docs/stage2/README.md](./stage2/README.md)。
- **Stage 3（`017`–`021`）**：L2 TLA+ 模型先行的三大核心 Dapr Actor、`--compose` 跨 Actor 联合证明与 `internal/actorhost` — 见 [docs/stage3/README.md](./stage3/README.md)。
- **Stage 4（`022`–`026`）**：L3-1 REST + WebSocket 控制面、原生游标事件流与零 CGo SQLite FTS5 `SearchProjection` 旁路检索 — 见 [docs/stage4/README.md](./stage4/README.md)。
- **Stage 5（`027`–`031`）**：L3-2 `cmd/erya` 唯一二进制、`erya server` 守护进程、全套治理/空间/图预览/检索命令与断线游标自愈 NDJSON `erya events watch` — 见 [docs/stage5/README.md](./stage5/README.md)。

---

## 二、当前冻结阶段：Stage 6 — v2 五维正交长期记忆与低功耗认知底座重构

严格落实 [architecture-contract.md](./architecture-contract.md) §5（真实关系距离 / 目录治理 / 权限可见性 / 推理范围 / 计算预算五维解耦），采用 8 片绞杀者渐进替换策略（每片完成后全仓绿灯且 `SWU <= 10`），详细总纲与 8 大优先 CI 反例见 [docs/stage6/README.md](./stage6/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`032`** | [032-v2-package-visibility-and-imports-domain.md](./stage6/032-v2-package-visibility-and-imports-domain.md) | L1 目录包可见性矩阵（`PUBLIC`/`INTERNAL`/`PRIVATE`）、`ImportMode`、谓词冲突检测与权限交集 | `SWU = 9` (M) |
| **`033`** | [033-v2-peering-move-opaque-and-pr-domain.md](./stage6/033-v2-peering-move-opaque-and-pr-domain.md) | L1 VPC Peering（`PENDING_SOURCE`/版本绑定/证据绑定）、搬家事实定位 `EntityFactIndex` 与 `ApplySpaceMutationV2` 强制 PR | `SWU = 10` (M) |
| **`034`** | [034-v2-relation-scope-and-bounded-reader-domain.md](./stage6/034-v2-relation-scope-and-bounded-reader-domain.md) | L1 关系计距范围收集器（`ROOTS`/`DIRECTORY`）、`BoundedGraphReader` SPI、`EvalBudget`/`SnapshotManifest` 与零泄漏 `OpaqueStub` 预览 | `SWU = 10` (M) |
| **`035`** | [035-v2-signed-union-eval-and-nib-contract-domain.md](./stage6/035-v2-signed-union-eval-and-nib-contract-domain.md) | L1 双极性 `UnionFact` 跨目录五态求值器、三态结果（`COMPLETE`/`INCOMPLETE_BUDGET_EXCEEDED`/`DELEGATED_TO_NIB`）与 `nib` 晚到重验 | `SWU = 10` (M) |
| **`036`** | [036-v2-actors-tla-and-bounded-write-diff.md](./stage6/036-v2-actors-tla-and-bounded-write-diff.md) | L2 Actor v2 协议、TLA+ 审批重放/撤回证明、`SpaceActor` 有界写入差分（`NeedsReeval`）与分页 `QueryEntitySlice` | `SWU = 10` (M) |
| **`037`** | [037-v2-bounded-query-coordinator-and-rest-api.md](./stage6/037-v2-bounded-query-coordinator-and-rest-api.md) | L3-1 有界查询协调器（I/O 分页 + 5s 预算）、服务端主导 `EnableV2WriteGate`、v2 REST 端点与 `POST /api/v1/eval` | `SWU = 10` (M) |
| **`038`** | [038-v2-cli-commands-and-legacy-drop.md](./stage6/038-v2-cli-commands-and-legacy-drop.md) | L3-2 `erya` CLI 切换至 `space visibility\|imports`、`link`（含版本绑定）、`entity move`、`erya eval` 并下线 `symlink`/`hoist` | `SWU = 10` (M) |
| **`039`** | [039-v1-retirement-minimal-tla-and-ci-acceptance.md](./stage6/039-v1-retirement-minimal-tla-and-ci-acceptance.md) | 通过 8 大 CI 反例与成本基准后原子退役 v1 死代码、极简 3 通道 TLA+ 终证与 `deadcode -test` 清零 | `SWU = 9` (M) |

---

## 三、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 6 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **词条修订文档编辑与协作 API 配套（WebUI 底座）**
   - 在 `PendingQueue`（PR）与 `Inquiry` 基础上，补齐与结构化 `Claim`/`Observation` 双向锚定的版本化词条叙事文档块（支撑全篇 Word 修订式自由文本编辑）、个人草稿持久化与跨目录查询 API、PR 式多轮行内批注与 `Resolve` 折叠接口，以及多格式原始依据（PDF / 视频 / 录音 / Office）的内容寻址 Blob Storage 网关（严格跟随目录权限与包可见性鉴权）。

2. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

3. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、目录包与 VPC Peering 导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
