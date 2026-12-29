# 阶段八（Stage 8）开发总纲：空间级版本化描图纸（Overlay）、高效批量导入与全链路审批闭环（`086`–`102`）

> **前提假设与面向开发 Agent 的强制阅读说明**：
> **Stage 7（`052`–`085`）已全线完工**，且 Stage 8 WebUI 4 张高保真交互原型屏已通过 Google Stitch（`projects/3020236150133705290`）拍板并冻结快照于 `docs/design/webui/screens/s8-01..04.html`（完全对齐最新 `main` 三格顶栏 `知识库 | 关联图谱 | 审查与待办`）。本总纲严格遵循 `.specify/memory/constitution.md`（`v0.1.0`）、[docs/architecture-contract.md](../architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`，本阶段全部 17 个切片均按实测存量 LOC 核算并严格控制在 `SWU <= 12`**）。
>
> **范围说明**：
> - **Waves A–C（`086`–`095`）**：非 GUI 全栈核心（L1 领域核、L2 写入推理 3×→1× 去重、存储无关 `OverlayStore` SPI + SQLite 实现、L3 描图服务/试跑推理/图谱叠影 Diff/幂等 `Apply` Saga/Inbox 审批与留言集成、独立 L3 `OverlayLifecycle.tla` 形式化证明、CLI 与 MCP 工具、以及 6 大新增 CI 反例与性能门禁）。
> - **Wave D（`096`–`102`）**：WebUI 描图纸四屏前端闭环（严格像素级对齐 `s8-01..04.html`：3-Tab 顶栏 `◫ 主底图 ▾` 切换器、目录「描图纸」Tab、提亮蓝图描图纸画布与透底编辑器、图谱 Undo/Redo 与 Working Buffer/Checkpoint、双基线逐词/胶囊改前改后对比、删除段幽灵块、3-Tab 总控抽屉、以及审查与待办 `描图纸待审` 审批流）。
>
> **铁律**：任意单个切片完成后，全仓库必须 100% 编译通过并通过 **`go run ./scripts/check-go-quality.go`**（含 `web/` 变更的切片同步通过 `cd web && npm run typecheck && npm run test && npm run build`）；涉及 `verification/tla/overlaylifecycle/` TLA+ 变更的切片必须通过 `go run ./scripts/verify-tla.go` 并更新 `verification/tla/generated/proofs.lock.json`。

---

## 1. Stage 8 六条架构红线与已冻结决策

1. **不新增第 4 个 Dapr Actor + 存储无关 `OverlayStore` SPI（为未来 PostgreSQL 切换做好准备）**：
   - 描图纸暂存内容、增量版本链、Working Buffer 与 Apply Saga 全部通过**存储无关的 `OverlayStore` 接口**持久化，默认提供零 CGo SQLite 实现；
   - **禁止向领域层/控制面泄漏 SQLite 专有特性**，所有并发安全依赖标准 ANSI SQL 事务与显式乐观锁（`WHERE overlay_id=? AND current_rev=?` / `description_version=?`），并配套统一的存储契约测试套件 `RunOverlayStoreContractSuite`，保证未来切换 PostgreSQL 或其他数据库时做到零业务层改动。
2. **根治批量导入 $3 \times O(N^2)$ 瓶颈**：
   - 在 `SpaceActor.DecideApplyMutation` 消除单次写入的 **3 次全空间 Mangle 重复推理**（缓存上一次 `EvalSnapshot` + 复用写后求值，降至 **1 次**）；
   - 描图纸写入与批量导入（`items:batch`）全程只做轻量静态校验并落盘 `OverlayStore`，**零全空间推理**；仅在显式调用 `eval`（试跑）或最终 `apply`（整张描图合并为 **1 次 `ApplySpaceMutation`**）时执行 1 次全空间推理，将 $N$ 条导入复杂度彻底压至 $O(N)$。
3. **Working Buffer（自动暂存）+ 增量版本链（Checkpoint）+ 非破坏性回档**：
   - 支持 GUI/API/MCP 写入 Working Buffer 暂存防丢稿，不刷爆版本列表；
   - `Checkpoint` 或默认 `items:batch` 生成单调递增的增量版本 `v1 → v2 → ...`（只存增量条目，千级实体改 1 篇不拷贝全量）；
   - 回档至 `target_rev` 采用**非破坏性新版本 `v(N+1)`**（记录 `restored_from_rev`），历史永不丢失、留言锚点永不悬空。
4. **全要素暂存 + 彻底替代旧 `CaseOverlays`（`case_id`）**：
   - 描图纸统一承载：实体注册（5 种 `ObjectKind`）、Wiki Markdown、`Observations`、`Claims`、`Mentions`、`MentionLinks`、`Tombstones`、跨空间 `PeerLink` 提案/撤回，以及本体/规则（`TermDef`/`RuleDef`/`PrincipleCard`）；
   - 标记旧 `CaseOverlays` / `case_id` 为 `Deprecated`（保留过渡兼容垫片避免破坏存量测试），新能力统一收敛至 `Overlay`。
5. **软漂移放行 + 同对象冲突阻断 + `expected_overlay_rev` CAS + 治理审批闭环**：
   - 底图演进但未触碰描图纸改动的同一实体/Wiki `base_version`/同 ID 时，允许 `Apply` 并回报 `soft_drift: true`；撞同对象则 `409 OVERLAY_CONFLICT` 阻断并返回冲突清单；
   - 审批期间允许作者根据留言继续修改产生新版本，但 `Apply` 强制校验 **`expected_overlay_rev`**，彻底杜绝“审 `v3` 合 `v4`”的 TOCTOU 竞态；
   - `REVIEW_REQUIRED` 空间下非目录 Owner（`PermGovern`）直调 `Apply` 一律 `403 OVERLAY_REVIEW_REQUIRED` 拒绝，必须提审进入 Inbox 由 Owner 审批合入；
   - 每张描图自带可维护的 Markdown 说明（`description_version` 乐观锁），并复用 `review_comments`（`target_kind = "OVERLAY"`）支持多人多次留言、回复、锚定图谱节点与标记已解决。
6. **独立 L3 `OverlayLifecycle.tla` 形式化证明**：
   - 与 Stage 7 `DraftSession.tla` / `ProcessSpawn.tla` 保持一致，在 `verification/tla/overlaylifecycle/` 建立独立 L3 TLA+ 模型并纳入 `scripts/verify-tla.go` 与 `proofs.lock.json`，零改动 `contracts/actors/` 与 `tools/specgen/`。

---

## 2. 六大新增 CI 反例（`CE-23`..`CE-28`）与验收映射

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-23`** | 批量导入 $O(N)$ 零重算与单次推理门禁 | 预热空间分批灌入描图（`-race` 200 实体 + Benchmark 1,000 实体）并 `Apply`：写阶段 `ApplyMutation == 0`，`Apply` 阶段 `ApplyMutation == 1` 且 `LastEvalCount == 1` | `086`, `089`, `091`, `095` |
| **`CE-24`** | 审 `v3` 合 `v4` TOCTOU 拦截 | 审批人查看 `v3` 期间作者更新至 `v4`，携带 `expected_overlay_rev=3` 调 `Apply` 必返回 `409 STALE_OVERLAY_REVISION` | `087`, `088`, `091`, `092`, `095` |
| **`CE-25`** | 软漂移放行 vs 同对象冲突阻断 | 底图新增无关实体时 `Apply` 成功并标记 `soft_drift=true`；底图改动了描图修改过的同一 Wiki 时返回 `409 OVERLAY_CONFLICT` 与精确冲突清单 | `087`, `091`, `095` |
| **`CE-26`** | 非破坏回档与留言锚点保全 | `v1→v2→v3→rollback(v1)=>v4`：`v4` 等价 `v1`、可再回档至 `v3`，且所有历史留言（含留言人与 `anchor_ref`）完好不悬空 | `088`, `089`, `092`, `095` |
| **`CE-27`** | `Apply` Saga 崩溃幂等恢复 & `Discard` 零污染 | `SpaceActor` 提交后模拟崩溃重启重放 `Apply` 精确幂等收尾（零重复 Revision/Wiki）；`Discard` 后底图账本/目录/Wiki 字节级零变更 | `088`, `091`, `092`, `095` |
| **`CE-28`** | `REVIEW_REQUIRED` 权限隔离与存储契约可移植性 | 非 Owner / Agent 在 `REVIEW_REQUIRED` 目录直调 `Apply` 被 `403` 拒绝，提审进入 Inbox 由 Owner 审批合入；`RunOverlayStoreContractSuite` 全绿 | `088`, `091`, `094`, `095` |

---

## 3. 四波次 17 切片依赖图与 SWU 审计表（每片实测 `SWU <= 12`）

```mermaid
flowchart LR
    subgraph WaveA["Wave A: 推理止血、纯领域核与可移植 OverlayStore (086-088)"]
        S086["086: SpaceActor 3x->1x 推理去重 + case_id 废弃标"]
        S087["087: L1 Overlay 领域模型、合并合成与冲突裁决"]
        S088["088: OverlayStore SPI + ANSI SQLite + 契约测试"]
        S087 --> S088
    end
    subgraph WaveB["Wave B: L3 描图服务、叠影试跑、图谱 Diff 与 Apply Saga (089-091)"]
        S089["089: L3 OverlayService、批导/暂存/版本/回档/说明/留言 API"]
        S090["090: L3 描图叠影试跑 Eval 与有界图谱 Diff API"]
        S091["091: L3 幂等 Apply Saga、软漂移/冲突与 Inbox 审批集成"]
        S089 --> S090
        S089 --> S091
    end
    subgraph WaveC["Wave C: L3 TLA+ 形式化、CLI/MCP 与全栈反例收官 (092-095)"]
        S092["092: L3 OverlayLifecycle 独立 TLA+ 证明"]
        S093["093: CLI erya overlay 全套命令与流式批导"]
        S094["094: MCP 描图纸工具集与 Agent 批导闭环"]
        S095["095: Stage 8 六大 CI 反例(CE-23..28)与性能门禁收官"]
    end
    S086 --> S091
    S088 --> S089
    S088 --> S092
    S091 --> S092
    S089 --> S093
    S090 --> S093
    S091 --> S093
    S089 --> S094
    S090 --> S094
    S091 --> S094
    S092 --> S095
    S093 --> S095
    S094 --> S095
    subgraph WaveD["Wave D: WebUI 描图纸四屏前端闭环 (096-102 · 对标 s8-01..04)"]
        S096["096: Overlay API/Store + 3-Tab 顶栏切换/新建弹窗 (S8-04)"]
        S097["097: 图谱蓝图叠影画布 + 四态渲染 + 方案A浮动卡 (S8-01)"]
        S098["098: 透底蓝图词条编辑 + 双基线逐词对比 + 删除段幽灵块 (S8-02)"]
        S099["099: 融合目录树 (+/~/-) + 锁定描图新建词条弹窗 (S8-02)"]
        S100["100: 知识库目录管理页「描图纸」Tab (S8-04)"]
        S101["101: 图谱 Undo/Redo + Checkpoint条 + 3-Tab总控抽屉 (S8-01)"]
        S102["102: 审查与待办描图审批卡片 + 四屏 E2E 收官 (S8-03)"]
        S096 --> S097
        S096 --> S098
        S096 --> S099
        S096 --> S100
        S097 --> S101
        S098 --> S102
        S099 --> S102
        S100 --> S102
        S101 --> S102
    end
    S091 --> S096
    S090 --> S097
    S090 --> S098
    S095 --> S102
```

| 波次 | 分片 | C | B | L | S | G | SWU | 等级 | 实测存量 LOC 依据与核心验收闭环 |
| :---: | :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **A** | **`086`** | 2 | 1 | 6 | 3 | 0 | **12** | M | `governance.go`(1458)+`space_state.go`(79)+`types.go`(1066)+`logic.go`(1687)=4290；`spaceQueryStateManager` 跨 Turn 缓存消除 3×→1× 重复推理 |
| **A** | **`087`** | 5 | 1 | 0 | 4 | 0 | **10** | M | 纯新增 `internal/domain/overlay_*.go`（5 文件）；全要素模型、折叠回档、顺序合成、6 类冲突与复用 `EvaluateV2WriteGate` 裁决 |
| **A** | **`088`** | 3 | 2 | 3 | 3 | 0 | **11** | M | `store.go`(1229)+`contracts.go`(309)=1538；独立 `OverlayStore` SPI（ANSI SQL/显式 CAS/Saga 栅栏）、SQLite 双文件实现与契约套件 |
| **B** | **`089`** | 4 | 2 | 3 | 3 | 0 | **12** | M | `server.go`(803)+`handlers_inbox.go`(799)=1602；`overlay_service.go`/`overlay_batch.go`/`handlers_overlay.go` 核心 REST API |
| **B** | **`090`** | 4 | 2 | 1 | 3 | 0 | **10** | M | `handlers_space.go`(665)+`handlers_v2_graph.go`(739)=1404；内存叠影 Eval、有界图谱四态 Diff、增强脱敏读取与旧 `case_id` `Deprecation` 头 |
| **B** | **`091`** | 3 | 4 | 1 | 4 | 0 | **12** | M | `handlers_inbox.go`(799)+`waveb_contracts.go`(234)=1033；五步幂等 `Apply` Saga、委托/冲突门禁与 Inbox `OVERLAY` 集成 |
| **C** | **`092`** | 3 | 1 | 0 | 4 | 2 | **10** | M | `scripts/verify-tla.go`(358)+新增 `overlaylifecycle/`；独立 L3 `OverlayLifecycle.tla`、全 4 条负控变异与可达性见证 |
| **C** | **`093`** | 4 | 2 | 1 | 3 | 0 | **10** | M | `root.go`(335)+`eval_cmd.go`(228)+`space_cmd.go`(488)=1051；`overlay_cmd.go`/`overlay_import_cmd.go` 全命令与流式批导 |
| **C** | **`094`** | 4 | 2 | 0 | 3 | 0 | **9** | M | `mcpserver/server.go`(179)+新增 `tools_overlay.go`/`tools_overlay_views.go`；20 个 1:1 描图 MCP 工具与委托权限闭环 |
| **C** | **`095`** | 3 | 3 | 0 | 3 | 2 | **11** | M | 全新 `package server_test` 套件；`CE-23`..`CE-28`、9 模型 `ProofsLockIntegrity` 与 `BenchmarkOverlayBatchImport1000` 收官 |
| **D** | **`096`** | 5 | 2 | 1 | 3 | 0 | **11** | M | `App.vue`(234)+`GlobalTopHud.vue`(683)+`client.ts`(238)+`types.ts`(104)=1259；Overlay API/Store、3-Tab 切换器与新建弹窗（`S8-04`） |
| **D** | **`097`** | 3 | 2 | 3 | 2 | 0 | **10** | M | `KnowledgeGraphView.vue`(2282)+`GraphCanvas.vue`(1390)=3672；提亮蓝图画布、四态叠影、5 色图例与方案 A 浮动卡（`S8-01`） |
| **D** | **`098`** | 4 | 2 | 3 | 3 | 0 | **12** | M | `WikiWorkspaceView.vue`(2959)；透底蓝图词条编辑、`OverlayDiffPane` 双基线逐词对比、删除段幽灵块与局部还原（`S8-02`） |
| **D** | **`099`** | 4 | 2 | 3 | 3 | 0 | **12** | M | `DirectoryNavSidebar.vue`(793)+`CreateObjectModal.vue`(1596)+`App.vue`(234)=2623；`graph-diff` 融合树与描图新建弹窗（`S8-02`） |
| **D** | **`100`** | 3 | 2 | 3 | 2 | 0 | **10** | M | `SpaceExplorerView.vue`(2788)；知识库目录页「描图纸」Tab 列表、活跃计数筛选与防竞态加载（`S8-04`） |
| **D** | **`101`** | 4 | 2 | 0 | 3 | 0 | **9** | M | 纯新增 `overlayUndoStack.ts`/`OverlayGraphToolbar.vue`/`OverlayControlDrawer.vue`；Undo/Redo、Checkpoint、Dry-Run 与 3-Tab 抽屉（`S8-01`） |
| **D** | **`102`** | 4 | 2 | 3 | 3 | 0 | **12** | M | `ReviewInboxView.vue`(734)+`ApprovalQueuePane.vue`(1219)+`wiki.ts`(1086)=3039；`描图纸待审`、右栏版本锁决策与四屏 E2E（`S8-03`） |
