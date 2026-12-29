# 切片 099：WebUI 描图融合目录树与锁定描图目标的新建词条弹窗（对标 `S8-02` 左栏与新建弹窗）

> **所属阶段**：Stage 8 · Wave D（WebUI 描图导航与对象新建闭环）  
> **前置依赖**：切片 `096`（与 `097`/`098`/`100` 可并行）  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-02-overlay-wiki-edit.html](../design/webui/screens/s8-02-overlay-wiki-edit.html) + [s7-05-create-object-modal.html](../design/webui/screens/s7-05-create-object-modal.html)  
> **工作量预算**：`C=4, B=2, L=3 (DirectoryNavSidebar.vue 793 + CreateObjectModal.vue 1596 + App.vue 234 = 2623 LOC), S=3, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

补齐 [s8-02-overlay-wiki-edit.html](../design/webui/screens/s8-02-overlay-wiki-edit.html) 中跨越左栏目录树、全局 `+ 新建词条` 弹窗与 `App.vue` 壳层路由的描图模式融合体验，确保在描图模式下**新建词条与切换词条 100% 落在当前描图纸中，绝不误写底图**：

1. **融合目录树与实时数据源（`web/src/components/common/DirectoryNavSidebar.vue`，逐像素对齐 `s8-02:170-175, 318-325`）**：
   - **明确数据源与实时刷新**：当 `overlayStore.activeOverlay` 存在时，调用 `090` 的 **`getOverlayGraphDiff(activeOverlayId, { diff_only: true, include_working: true, max_nodes: 500 })`** 获取覆盖「已提交版本 + Working Buffer」的四态变更实体清单；监听 `activeOverlayId`、`activeOverlay.current_rev` 与 `overlayStore.workingCount` 变化自动刷新；若返回 `truncated: true`，在树底部渲染有界提示 `已展示前 500 / <total_changed_entities> 项变更`；
   - **描图专属顶栏区块（严禁劫持既有 `+ 目录` 建空间按钮）**：在描图模式下渲染独立顶部区块，包含 `📁 <activeOverlay.space_path>` + `<span class="badge b-ice">融合视图</span>` + 全宽 `.btn.btn-sm.btn-sage-solid`（`background: #366453; border-color: #7EC4A7; color: #ECF6F2; font-weight: 700`）按钮 **`+ 在描图中新建词条`**（触发 emit `open-create-object` 给 `App.vue` 打开弹窗）；
   - 在目标目录 `activeOverlay.space_path` 下合并展示底图实体 + 描图新建实体，激活行左杠切换为 `--sig-ice-hi`（`s8-02:170`），并在每条实体右侧渲染 `.ov-mark`（`font-family: var(--erya-font-mono); font-size: 11px; font-weight: 700; padding: 0 5px; border: 1px solid`）状态角标：
     - **`+`**（`.ov-add`：`color: #7EC4A7; background: rgba(66, 117, 98, 0.15); border-color: #427562`）— `ADDED` 描图新建；
     - **`~`**（`.ov-mod`：`color: #DFB564; background: rgba(154, 120, 56, 0.14); border-color: #9A7838`）— `MODIFIED` 描图已修改；
     - **`-`**（`.ov-del`：`color: #DF7B7E; background: rgba(158, 62, 66, 0.14); border-color: #9E3E42`）— `REMOVED` 描图待撤回；
   - `DirectoryNavSidebar.vue` 保持纯事件驱动（仍仅 emit `select-entity(entityId)`，不引入 `vue-router`；`?overlay=` 透传已由 `096` 在 `App.vue:handleShellSelectEntity` 统一保障）。

2. **锁定描图目标的 5 类 `ObjectKind` 新建弹窗（`web/src/components/common/CreateObjectModal.vue`，逐像素对齐 `s8-02:470-505`）**：
   - 新增可选 prop `activeOverlay?: OverlayMeta | null`（由 `App.vue` 传入，底图模式行为 100% 零变化）；
   - 当 `activeOverlay != null` 时：
     - 弹窗标题切换为 **`+ 在描图中新建词条`**（`s8-02:473`）；
     - 顶部锁定横条（`background: rgba(77, 115, 150, 0.15); border: 1px solid #4D7396; border-left: 3px solid #8DB4D6; color: #DCE5F0`）：**`🔒 写入目标：描图纸 [<title>] · 目录已锁定 <space_path>（不修改底图）`**；
     - 目录选择器锁定为 `activeOverlay.space_path`（`disabled`）；底栏提示切换为 `将暂存至当前描图纸 Working Buffer，审批 Apply 前不修改底图`，提交按钮切换为 **`✓ 创建并加入描图纸`**（替换原 `draft_id` 相关文案）；
     - 完整保留 5 类 `ObjectKind` 卡片（`⬡ 实体`、`⚡ 事件`、`⊞ 类型`、`▣ 过程定义`、`▤ 过程实例`）、规范 URI 预览与 `buildInitialObjectMarkdown`；
   - **精确后端载荷、碰撞预检与错误展示**：
     - 提交前执行**前端重名/同 ID 预检**：比对 `catalog.entity_registry` 与当前描图已加载的变更实体集合（支持经既有 `previewEntityId` prop 测试），命中冲突直接阻止提交并提示错误；
     - 若 `activeOverlay.status` 为终态（`APPLIED`/`DISCARDED`），阻止提交并提示先退出只读归档或新建描图；
     - 提交调用 `PUT /api/v1/overlays/{id}/working` 写入两条精确 `OverlayItemOp`：① `ItemEntityReg`（`UPSERT`：`entity_id`、`owner_space_path: activeOverlay.space_path`、`object_kind`、`visibility`、`name`）；② `ItemWikiDoc`（`UPSERT`：`entity_id`、**`base_version: 0`**、`content_markdown`、`summary`、`deleted: false`）；
     - 后端返回 `400 INVALID_WIKI_SYNTAX` 或 `409 OVERLAY_TERMINAL` 时通过 `errorMessage` 行内展示，不关闭弹窗；
     - 成功后递增 `overlayStore.workingCount` 并 emit 独立事件 **`@created-in-overlay`**（载荷 `{ overlay_id, entity_id, name, object_kind, space_path }`）。

3. **`App.vue` 壳层装配与双路由分流（零修改 `KnowledgeGraphView.vue`）**：
   - 将 `:active-overlay="overlayState.activeOverlay"` 传给 `<CreateObjectModal>`，监听 `@open-create-object`（来自 `DirectoryNavSidebar`）与 `@created-in-overlay`：
     - 当前位于 `/graph` 时：留在图谱页，执行 `router.replace({ name: 'graph', params: { entityId }, query: route.query })`（保留 `?overlay=`，叠加 `overlayStore.workingCount` 变化触发 `097` 重拉 `/graph-diff` 并聚焦新节点），同时在 `App.vue` 渲染轻量 Toast 附带「打开词条编辑器」直达链接（`/wiki/<entityId>?overlay=<id>`）；
     - 当前位于 `/wiki` 或其他页面时：导航至 `router.push({ name: 'wiki', params: { entityId }, query: { overlay: payload.overlay_id } })`（绝不带 `draft_id` 或 `tab: 'edit'`）。

**严禁触碰**：后端 Go 代码、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/WikiWorkspaceView.vue`、`web/src/views/ReviewInboxView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/common/DirectoryNavSidebar.vue` | 描图模式消费 `graph-diff` 融合新建实体、渲染 `融合视图` 区块、`+ 在描图中新建词条` 按钮与 `+`/`~`/`-` 角标（存量 793 LOC）。 |
| `web/src/components/common/CreateObjectModal.vue` | 增加 `activeOverlay` 模式（锁定横条/目录/文案、重名预检、`PUT /working` 双 op 载荷与 `@created-in-overlay`）（存量 1596 LOC）。 |
| `web/src/App.vue` | 向 `CreateObjectModal` 传 `:active-overlay`，监听 `@open-create-object` 与 `@created-in-overlay` 实现 `/graph` Toast 与 `/wiki?overlay=` 分流（存量 234 LOC）。 |
| `web/src/components/overlay/OverlaySidebarAndCreate.spec.ts` | 新增文件：Vitest 交互测试（`graph-diff` 融合树与截断提示、`PUT /working` 载荷、`App.vue` 双路由分流与底图零回归）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `sidebar_fetches_graph_diff_merges_entities_and_keeps_create_space_intact`：描图激活时调 `getOverlayGraphDiff({ diff_only: true, include_working: true, max_nodes: 500 })`，渲染 `融合视图`、`+ 在描图中新建词条` 与 `+`/`~`/`-` 徽标，同时原有 `+ 目录` 按钮保持可用；`truncated: true` 时显示截断提示。
2. `create_object_modal_in_overlay_mode_writes_exact_working_ops_and_routes_cleanly`：描图模式下标题切为 `+ 在描图中新建词条`、目录锁死 `/markets/us-sec`、CTA 为 `✓ 创建并加入描图纸`；选 `⚡ 事件` 提交断言向 `PUT /working` 发送 `ItemEntityReg` + `ItemWikiDoc (base_version: 0)`（零调用 `POST /api/v1/entities`）；验证 `/graph` 留在图谱弹 Toast、`/wiki` 跳转 `/wiki/<id>?overlay=<ov>`（零 `draft_id`）。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `create_object_modal_blocks_terminal_overlay_and_surfaces_400_409`：终态描图本地阻止提交；服务端返回 `400 INVALID_WIKI_SYNTAX` 或 `409 OVERLAY_TERMINAL` 时行内展示错误不关闭弹窗。

### 3.3 对抗性与边界测试（`OverlaySidebarAndCreate.spec.ts`）
- **零回归底图模式**：`activeOverlay == null` 时，`CreateObjectModal` 保持原有 Stage 7 接口、`draft_id` 跳转与自由目录选择；
- **前端同 ID 碰撞预检**：通过 `previewEntityId` 传入与底图或描图已有实体相同的 ID 时，本地阻止提交并给出清晰碰撞提示。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
