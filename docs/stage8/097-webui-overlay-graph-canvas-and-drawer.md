# 切片 097：WebUI 图谱蓝图叠影画布、四态渲染与方案 A 浮动操作卡（对标 `S8-01` 画布区）

> **所属阶段**：Stage 8 · Wave D（WebUI 图谱叠影画布）  
> **前置依赖**：切片 `096`  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-01-overlay-graph.html](../design/webui/screens/s8-01-overlay-graph.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=3, B=2, L=3 (KnowledgeGraphView.vue 2282 + GraphCanvas.vue 1390 = 3672 LOC), S=2, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

在 `/graph?overlay=<id>`、`/graph?space=<path>&overlay=<id>` 与 `/graph/:entityId?overlay=<id>` 上严格像素级还原 [s8-01-overlay-graph.html](../design/webui/screens/s8-01-overlay-graph.html) 的蓝图描图纸画布与四态叠影交互，并预留右侧 `390px` 抽屉插槽与顶部/底部控制条插槽（由切片 `101` 零侵入挂载 Undo/Redo、Working Buffer/Checkpoint 与 3-Tab 总控抽屉，确保两片均 `SWU <= 10`）：

1. **提亮蓝图描图纸画布视觉与 `KnowledgeGraphView.vue` 布局切换（逐像素对齐 `s8-01`）**：
   - 进入描图模式（`activeOverlayId != ""`）时：
     - `.kg-view__body` 移除既有 `padding: 10px 20px 16px` 进入 full-bleed 双栏布局（`grid-template-columns: 1fr 390px`，将右侧面板宽度由底图态 `356px` 切换为 `s8-01:154` 的 **`390px`**，底图模式保持 `356px` 零回归）；
     - **隐藏既有底图冲突控件**：隐藏 `.kg-view__preview-label`（防遮挡左上 `.canvas-hud-top`）与旧 `叠加待审变更`（`showPendingOverlay`）开关；用描图右侧抽屉插槽**替换** `<GraphInspectorPane>`（绝不同时渲染两者，零修改 `GraphInspectorPane.vue`）；
     - **修复无 `:entityId` 空态陷阱**：将 `KnowledgeGraphView.vue:1674` 空态守卫改为 `v-if="!entityId && !activeSpacePath && !activeOverlayId"`；当路由携带 `:entityId` 时将其作为 `center_entity_id` 传给 `/graph-diff`；
   - 画布容器叠加 `.is-overlay-tracing` 样式类（精确对齐 `s8-01:165-208`）：
     - 背景与网格：`background-color: #1B3348`，叠加 `radial-gradient(circle at 50% 42%, rgba(34, 64, 90, 0.92) 0%, rgba(27, 51, 72, 0.85) 68%, #182D40 100%)` 与 `96px`/`24px` 网格线（`rgba(130, 180, 220, 0.28)` / `0.14`）；
     - 描图内框与四角靶标：`**top: 8px; left: 8px; right: 8px; bottom: 46px;**`（为底部 `38px` `.wb-bar` 精确留空，防止虚线框与底角标碰撞），`border: 1.5px dashed rgba(141, 180, 214, 0.65); pointer-events: none`，四角 `10px×10px` L 形角标（`rgba(165, 206, 240, 0.88)`）；
     - 右下角水印（位于 `.wb-bar` 上方 `bottom: 10px` 相对 `.tracing-frame`）：`TRACING OVERLAY · <overlay_id> · v<current_rev> · 不影响底图`（`JetBrains Mono 10px`，`color: rgba(185, 216, 242, 0.78)`，`background: rgba(18, 34, 48, 0.82)`）。

2. **四态叠影图谱渲染、筛选条与 5 色图例条（`GraphCanvas.vue` 薄扩展）**：
   - 调用 `GET /api/v1/overlays/{id}/graph-diff?diff_only=...&include_working=true&center_entity_id=...`（强制带 **`include_working=true`** 保证暂存改动刷新可见），保留 `new-03` 零交叉全直线拖拽与 5 类 `≤6` 边几何图元：
     - `BASE_UNCHANGED`：降低不透明度作为底图参照（提亮画布上保持文字与轮廓清晰可读）；
     - `ADDED`：青绿虚线边框（`#7EC4A7`）+ `+新建` 徽标与绿色新增边；
     - `MODIFIED`：琥珀高亮边框（`#DFB564`）+ `~已修改` 与未解决留言计数角标（`comment_count`）；
     - `REMOVED`：战术红虚线（`#DF7B7E`）+ 中段 `✕` 撤回边与删除线；
   - 画布左上悬浮区（`.canvas-hud-top`）：
     - 第一行 `.filter-row`：**`仅看改动子图`** 开关（默认开启，显示 `+实体 · +声明 · +关系 · -撤回` 统计）、节点搜索定位框、`truncated === true` 时的有界截断提示条（展示 `total_changed_entities`）、以及超节点折叠标牌（`folded_super_node`）；
     - 第二行 **`.legend-strip`**（精确对齐 `s8-01:381-387` 全部 5 项）：`底图弱化` | `+ 新增（青绿虚线）` | `~ 修改（琥珀框）` | `- 撤回（红虚删除线）` | `外部目录只读参照`。

3. **选中节点浮动操作卡与方案 A 跨目录护栏**：
   - 归属本描图目录的节点：展示变更态与计数，提供 **`在描图中编辑词条 →`**（跳 `/wiki/:entityId?overlay=<id>`）与 **`撤回/恢复关联边`**（向 `101` 提供的控制回调发射图谱编辑事件）；
   - 归属其他目录的外部参照节点（**方案 A 单目录主权**）：明确展示「归属 `<owner_space_path>`（只读参照）」，隐藏「在描图中编辑词条」，仅提供 **`拉跨目录关联边`**（发射 `ItemPeerLinkPropose` 事件）与 **`在目标目录新建关联描图纸`**（调用 `overlayStore.openCreateOverlayModal(node.owner_space_path)` 打开 `CreateOverlayModal` 并预填该外部目录）。

4. **为切片 `101` 冻结最小占位桩组件（零死组件、零后续改动 `KnowledgeGraphView.vue`）**：
   - 在本片内新建约 15 行的最小类型化占位桩 `web/src/components/overlay/OverlayGraphToolbar.vue` 与 `web/src/components/overlay/OverlayControlDrawer.vue`（冻结 Props/Emits 契约：`overlay`、`selectedNodeId`、`pendingGraphAction`、`focus-entity`、`reload-graph-diff`），并在 `KnowledgeGraphView.vue` 中直接挂载它们；切片 `101` 直接原地填实这两个组件体（存量 `< 50 LOC => L=0`），无需再触碰 `KnowledgeGraphView.vue` 或 `GraphCanvas.vue`。

**严禁触碰**：后端 Go 代码、`web/src/components/graph/GraphInspectorPane.vue`、`web/src/views/WikiWorkspaceView.vue`、`web/src/views/ReviewInboxView.vue`、`web/src/views/SpaceExplorerView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/graph/GraphCanvas.vue` | 增量支持 `.is-overlay-tracing` 蓝图描图纸样式（含 `bottom: 46px` 内框与水印）、四态叠影节点/边、5 色图例条与外部目录只读气泡（存量 1390 LOC）。 |
| `web/src/components/overlay/OverlayGraphToolbar.vue` | 新增文件（~15 行最小类型桩）：冻结顶栏/底栏控制面 Props/Emits，供 `101` 原地填实。 |
| `web/src/components/overlay/OverlayControlDrawer.vue` | 新增文件（~15 行最小类型桩）：冻结 `390px` 右侧 3-Tab 抽屉 Props/Emits，供 `101` 原地填实。 |
| `web/src/views/KnowledgeGraphView.vue` | 支持 `/graph?overlay=` 路由、`include_working=true` 加载 `/graph-diff`、隐藏冲突旧控件、挂载双桩组件与方案 A 浮动操作卡（存量 2282 LOC）。 |
| `web/src/components/overlay/OverlayGraphCanvas.spec.ts` | 新增文件：Vitest 交互测试（蓝图画布样式、四态渲染、5 色图例条、空态修复、方案 A 外部节点护栏与 `truncated` 提示）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `graph_overlay_loads_without_entity_id_and_renders_blueprint_four_states`：访问 `/graph?overlay=ov-1`（无 `:entityId`）不落入空态，断言调用 `GET /graph-diff?include_working=true`、渲染 `.is-overlay-tracing`（`bottom: 46px` 内框与水印）、5 色 `.legend-strip`、四态节点/边与 `390px` 抽屉容器。
2. `center_entity_and_diff_only_toggle_and_edit_wiki_navigation`：访问 `/graph/ent-nmtc?overlay=ov-1` 传 `center_entity_id=ent-nmtc`；切换 `仅看改动子图` 重拉 `/graph-diff`；点击选中节点「在描图中编辑词条 →」跳转 `/wiki/ent-nmtc?overlay=ov-1`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `truncated_large_overlay_displays_bounded_banner_and_supernode_badge`：`/graph-diff` 返回 `truncated: true, total_changed_entities: 1200` 与 `folded_super_node: true` 时展示有界截断提示与超节点折叠标牌。

### 3.3 对抗性与边界测试（`OverlayGraphCanvas.spec.ts`）
- **外部目录节点方案 A 护栏**：点击归属 `/legal/contracts` 的节点不显示「在描图中编辑词条」，点击「在目标目录新建关联描图纸」触发 `overlayStore.openCreateOverlayModal('/legal/contracts')`；
- **旧控件清理与底图零回归**：描图模式下 `.kg-view__preview-label`、`showPendingOverlay` 与 `<GraphInspectorPane>` 均不渲染；退出描图后恢复 `356px` `<GraphInspectorPane>`。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
