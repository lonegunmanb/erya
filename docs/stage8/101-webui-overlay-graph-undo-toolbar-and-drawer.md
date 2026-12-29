# 切片 101：WebUI 图谱撤销重做、Working Buffer/Checkpoint/Apply 控制条与 3-Tab 总控抽屉（对标 `S8-01` 控制面）

> **所属阶段**：Stage 8 · Wave D（WebUI 图谱描图交互控制面与 3-Tab 抽屉）  
> **前置依赖**：切片 `096`、`097`（与 `098`/`099`/`100` 可并行）  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-01-overlay-graph.html](../design/webui/screens/s8-01-overlay-graph.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=4, B=2, L=0 (纯新增组件，通过 097 预留插槽挂载，零改动 GraphCanvas/KnowledgeGraphView), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

通过 `097` 在 `KnowledgeGraphView.vue` 中预留的描图控制插槽，零侵入交付 [s8-01-overlay-graph.html](../design/webui/screens/s8-01-overlay-graph.html) 的全部交互控制能力（Undo/Redo、Working Buffer 底部条、内联 Dry-Run 提示条、Apply/Discard 弹窗与 `390px` 3-Tab 总控抽屉）：

1. **图谱级 Undo/Redo 栈与 Working Buffer 精确同步（`web/src/components/overlay/overlayUndoStack.ts`）**：
   - 维护图谱操作历史栈（`undoStack` / `redoStack`）与当前规范化 `workingOps: OverlayItemOp[]`，精确映射每类图谱编辑到 `087` 领域操作：新建节点（`ItemEntityReg`，必填 `ObjectKind`/`EntityKind`/`OwnerSpacePath == overlay.space_path`）、移除新建节点（`DELETE`）、撤回/恢复底图边（`ItemTombstone`）、新增/撤回跨目录边（`ItemPeerLinkPropose`/`ItemPeerLinkRevoke`）；
   - **消除 `PUT /working` 增量残留幻影行（对齐 `088`/`089`）**：
     - 当 Undo/Redo 后 `workingOps.length === 0` 时，直接调用 **`DELETE /api/v1/overlays/{id}/working`** 清空 `overlay_working_items`（绝不留幻影行触发 `Apply` `409 OVERLAY_HAS_UNCOMMITTED_WORKING`）；
     - 当 Undo 后仍有剩余 `workingOps.length > 0` 时，执行 **`DELETE /working` → `PUT /working(remainingOps)`** 全量重建暂存集，确保刷新页面与服务端状态 100% 一致；
   - Checkpoint、放弃暂存或回档成功后，自动清空 `undoStack`/`redoStack` 与 `workingCount = 0`。

2. **顶部操作按钮、底部 `38px` `.wb-bar` 与内联 `.dryrun-banner`（`web/src/components/overlay/OverlayGraphToolbar.vue`）**：
   - 注入 `OverlayContextBanner` 右侧插槽：
     - **`↶ 撤销上一步 (Ctrl+Z)`** / **`↷ 重做 (Ctrl+Y)`**（支持 `Ctrl+Z`/`Ctrl+Y` 与 `Cmd+Z`/`Cmd+Shift+Z`，光标位于 `<input>`/`<textarea>`/`contenteditable` 时不劫持；栈空自动 `disabled`）；
     - **`+ 在描图中新建词条`**（精确对齐 `s8-01-overlay-graph.html:891-903, 983-992`：打开画布内置紧凑节点新建弹窗，填名称 + `ObjectKind` + `EntityKind`、空间锁定为 `overlay.space_path`，提交将 `ItemEntityReg` 压入 `overlayUndoStack.ts` → Working Buffer，原生支持 `Ctrl+Z` 撤销且与 `099` 100% 并行）、**`试跑推理 (Dry-Run)`**、**`Apply 合入底图`**（`.btn-sage-solid`）、**`Discard 撤销`**（`.btn-crimson`）；
   - 画布底部固定 **`38px` `.wb-bar`**（精确对齐 `s8-01:206, 944-950`）：
     - 有未存档改动时展示 `● 有 N 项暂存改动 · 未存档`，同步时展示 **`✓ 已存档 · 与 vK 一致`**（且 `stagedCount === 0` 时 `放弃暂存` 自动 `disabled`）；
     - **`✓ 保存描图版本 (Checkpoint)`**：弹出紧凑摘要输入框，携带 `expected_overlay_rev` 调用 `checkpointOverlay` 提交 `vK → v(K+1)`，自动刷新「版本与回档」Tab、画布水印与 `workingCount`；
     - **`放弃暂存`**：调用 `discardOverlayWorking` 回退至 `vK` 基线并重载 `/graph-diff`；
   - **内联 `.dryrun-banner`（非弹窗，精确对齐 `s8-01:212-217, 430-436`）**：
     - 调 `POST /api/v1/overlays/{id}/eval`（传 **`include_working: true`**），在画布底部 `bottom: 48px; left: 14px; right: 14px` 渲染带 `border-left: 3px solid var(--sig-sage-hi)` 与 **`收起`** 按钮的半透明结果条，展示 `FactStatusDiff` 摘要与截断提示，不遮挡图谱交互；
   - **`Apply` / `Discard` 确认弹窗与全量错误矩阵**：
     - 完整处理 `409 OVERLAY_HAS_UNCOMMITTED_WORKING`（引导先点「保存描图版本」）、`409 STALE_OVERLAY_REVISION`（提示刷新最新版）、`409 OVERLAY_CONFLICT`（展示冲突清单）、`409 OVERLAY_TERMINAL`、`403 OVERLAY_REVIEW_REQUIRED`（引导点击 **`提交审批`**）、`422 PRINCIPLE_CARD_APPLY_UNSUPPORTED`。

3. **右侧 `390px` 3-Tab 总控抽屉（`web/src/components/overlay/OverlayControlDrawer.vue`，精确对齐 `s8-01:446-520, 789-808`）**：
   - 3 等分 Tab 栏：
     - **Tab 1 `描图说明`**：展示创建人（`■`/`▲ [BOT]`）、版本 `vK` 与 Markdown 正文；创建者与目录 Owner 可点 `编辑说明` 行内编辑，提交携带 `expected_description_version` CAS；
     - **Tab 2 `留言讨论 (N)`**（角标 `N` 严格统计**未解决**留言数）：时间线展示多人多次留言（完整 `author_principal` 徽标、楼中楼回复、已解决留言提供 **`重新打开`** 切换按钮）；锚点严格遵循 `090` 线协议——提交时写入 **`"entity:" + entityID`**，点击锚点胶囊剥离 `"entity:"` 前缀调用 `focusEntity(entityID)` 高亮居中画布节点；
     - **Tab 3 `版本与回档`**：倒序展示 `vK (当前) ← ... ← v1`（含提交人、时间、`restored_from_rev` 标识与摘要），提供 **`对比差异`**（`diffOverlayRevisions`）与 **`回档至此版`**（当 `workingCount > 0` 时在确认弹窗明确警告“回档将清空当前未存档暂存改动”，提交携带 `expected_overlay_rev` CAS，成功后清空 Undo/Redo 栈与 `workingCount` 并刷新画布、水印与版本链）。

**严禁触碰**：后端 Go 代码、`web/src/components/graph/GraphCanvas.vue`、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/WikiWorkspaceView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/overlay/overlayUndoStack.ts` | 新增文件：图谱 Undo/Redo 栈、领域操作映射与 `DELETE/PUT /working` 零残留同步器。 |
| `web/src/components/overlay/OverlayGraphToolbar.vue` | 原地填实 `097` 桩组件（`< 50 LOC`）：对齐 `s8-01` 的 Undo/Redo、内置紧凑节点新建弹窗、底部 `38px` `.wb-bar`、内联 `.dryrun-banner` 与 Apply/Discard 弹窗。 |
| `web/src/components/overlay/OverlayControlDrawer.vue` | 原地填实 `097` 桩组件（`< 50 LOC`）：对齐 `s8-01` 的 `390px` 3-Tab 总控抽屉（说明 CAS / `"entity:"` 锚点留言 / 版本与回档）。 |
| `web/src/components/overlay/OverlayGraphControls.spec.ts` | 新增文件：Vitest 交互测试（Undo/Redo 快捷键与零残留同步、Checkpoint、Dry-Run 横幅、6 类 Apply 错误、3-Tab 抽屉）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `undo_redo_syncs_working_buffer_and_checkpoint_appends_revision`：撤回 1 条边 → `workingCount=1` → 按 `Ctrl+Z` 触发 `DELETE /working` 且 `workingCount=0`（文案切为 `✓ 已存档 · 与 v3 一致`、`放弃暂存` 禁用）→ 按 `Ctrl+Y` 重做 → Checkpoint 提交 `v3 → v4` 自动追加至「版本与回档」Tab。
2. `dryrun_inline_banner_and_drawer_anchored_comments_and_rollback`：点 `试跑推理` 传 `include_working: true` 并在画布底部渲染 `.dryrun-banner`（可 `收起`）；发留言传 `anchor_ref: "entity:ent-nmtc"`，点锚点剥离前缀聚焦 `ent-nmtc`，解决留言后未解决计数 `-1` 且显示 `重新打开`；有未存档改动时回档弹窗给出警告，确认后清空 Undo 栈并刷新至 `v5`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `apply_handles_all_six_backend_error_codes`：覆盖 `409 OVERLAY_HAS_UNCOMMITTED_WORKING`、`409 STALE_OVERLAY_REVISION`、`409 OVERLAY_CONFLICT`、`409 OVERLAY_TERMINAL`、`403 OVERLAY_REVIEW_REQUIRED`（引导提审）与 `422 PRINCIPLE_CARD_APPLY_UNSUPPORTED`。

### 3.3 对抗性与边界测试（`OverlayGraphControls.spec.ts`）
- **输入框不劫持 `Ctrl+Z`**：焦点在留言/说明输入框内按 `Ctrl+Z` 不触发图谱 Undo 栈；
- **部分 Undo 零幻影残留**：连续做 2 次图谱修改后撤销第 2 次，断言先 `DELETE /working` 再 `PUT /working([op1])`，确保服务端只留 `op1`。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
