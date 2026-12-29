# 切片 098：WebUI 描图模式词条编辑器（透底蓝图、双基线逐词对比、删除段幽灵块与暂存 · 对标 `S8-02`）

> **所属阶段**：Stage 8 · Wave D（WebUI 描图词条编辑器）  
> **前置依赖**：切片 `096`（与 `097`/`099`/`100` 可并行）  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-02-overlay-wiki-edit.html](../design/webui/screens/s8-02-overlay-wiki-edit.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=4, B=2, L=3 (WikiWorkspaceView.vue 2959 LOC, 仅薄条件挂载), S=3, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

在 `/wiki/:entityId?overlay=<id>` 上严格像素级还原 [s8-02-overlay-wiki-edit.html](../design/webui/screens/s8-02-overlay-wiki-edit.html) 的中央编辑区与右侧 `356px` 只读检视窗（左侧 `268px` 目录树由 `App.vue` 既有的常驻 `<DirectoryNavSidebar mode="shell">` 经 `ERYA_SHELL_SIDEBAR_KEY` 提供，**严禁重复渲染左侧栏**；融合树角标与新建弹窗由 `099` 承接）：

1. **透底提亮蓝图描图纸工作区与精确 CSS Token（逐像素对齐 `s8-02:180-245`）**：
   - 复用 `096` 的 **`OverlayContextBanner.vue`**，并将 **`← 返回图谱看叠影`**（`.btn.btn-sm.btn-ice`）置于色带**左侧**（精确对齐 `s8-02:324`）；
   - 中央 `.tracing-workspace` 使用提亮蓝图背景（`#1B3348` + `radial-gradient` + `96px/24px` 网格 + `1.5px dashed rgba(141, 180, 214, 0.65)` 内框 + 四角 `L` 形角标 + 右下角水印 `TRACING OVERLAY · <id> · v<rev> · 不影响底图`）；
   - **所有段落、修改/删除/新增块均采用半透明洗色透出底层网格**：
     - 未改动段：`background: rgba(25, 48, 68, 0.25); border: 1px solid rgba(130, 180, 220, 0.30); color: #E6EEF8`；
     - 修改段：`border-left: 3px solid #DFB564; background: rgba(154, 120, 56, 0.14); border-color: rgba(223, 181, 100, 0.38)`；
     - 新增段：`border-left: 3px solid #7EC4A7; background: rgba(66, 117, 98, 0.16); border-color: rgba(126, 196, 167, 0.38)`；
     - 删除段标记条 `.del-marker`：`background: rgba(158, 62, 66, 0.18); border: 1px dashed #DF7B7E; color: #FADCDF`；
     - 删除段幽灵块 `.del-ghost-block`：`background: rgba(158, 62, 66, 0.18); border: 1px solid rgba(223, 123, 126, 0.50); border-left: 3px solid #DF7B7E; color: #F7D4D6`；
     - 行内修订高亮：`.tc-old`（`rgba(158, 62, 66, 0.36)`, `#FADCDF`, `#F08A8D` 删除线）、`.tc-new`（`rgba(66, 117, 98, 0.36)`, `#E0F7EE`, `border-bottom: 1.5px solid #8EE0BE`）、`.cap-tc-old` / `.cap-tc-new` 与 `.hide-old` 隐藏旧词/旧胶囊切换。

2. **双基线后端读取契约与原语原子化 Diff 引擎（`overlayTextDiff.ts`）**：
   - **明确三份文本来源（对齐 `090` §1.3）**：
     - 当前叠加态：`getOverlayEntity(id, entityID, { rev: 0, include_working: true })`（同步返回叠加态 `content_markdown`、`base_markdown`、`base_version`、`in_overlay_space`、`overlay_status`）；
     - 底图基线：直接使用上述响应中的 `base_markdown`（若实体在底图无文档则为空串）；
     - 上一描图版本基线（仅当 `current_rev > 1`）：调用 `getOverlayEntity(id, entityID, { rev: currentRev - 1, include_working: false })`；
     - **`current_rev <= 1` 保护**：因 `rev=0` 表示最新 `current_rev`（非版本 0），当 `current_rev <= 1` 时 **`上一版本`** 按钮必须**置灰禁用**（Tooltip `暂无上一描图版本`），基线锁定为 `底图 vN`；
   - `overlayTextDiff.ts` 按段落对齐并把 `[[claim:...]]`/`[[obs:...]]`/`[[role:...]]` 等 Erya 行内原语作为原子 token 执行逐词/逐胶囊差分（绝不从 `[[...]]` 中间切碎），并提供单段还原与删除段恢复纯函数。

3. **三视图切换、并排 Diff 面板与只读右检视窗（`OverlayDiffPane.vue` + `OverlayWikiWorkspace.vue`）**：
   - 编辑器工具栏：左侧 **`实时编辑 | 对比底图 Diff | 查看源码`**；右侧 **`对比基线：底图 vN | 上一版本 v(K-1)`**；
   - **`OverlayDiffPane.vue`**：承接「对比底图 Diff」左右并排窗格（左栏 `改前 (底图 vN / 上一版本 vK)`，右栏 `改后 (描图 vK)`，逐词/逐胶囊高亮）与删除段幽灵块（`⊘ 已删除 1 段` + `[收起/展开查看]` + `[恢复此段]`）；
   - **`OverlayWikiWorkspace.vue`**：承接「实时编辑」（修改段带 `✎ 本段已修改` 操作条 + `[隐藏改前对比 / 显示改前对比]` + `[还原此段]`，600ms 防抖自动写入 `PUT /working`）、「查看源码」、右侧最小只读 **`356px` `.insp-col`**（`描图改动与依据检视`：词条版本基线、叠影状态与只读提示卡），以及底部保存栏：
     - 三态底栏文案（对齐 `s8-02:432, 824`）：`● 暂存中 · Working Buffer 未生成 Checkpoint` → `● 已自动暂存至描图纸 · 未合入底图` → `✓ 已保存描图版本 vK · 未合入底图`；
     - **`✓ 保存描图版本 (Checkpoint)`**（带 `expected_overlay_rev` CAS；遇 `409 STALE_OVERLAY_REVISION` 保留编辑内容并提示刷新；遇 `ErrOverlayEmpty` 友好提示无净改动）；
     - **`↺ 还原此词条`（单实体精准作用域，对齐 `088`/`089`）**：**严禁调用 `DELETE /working`**（避免清空同描图其他词条暂存）；仅向 `PUT /api/v1/overlays/{id}/working` 发送针对本词条 `ItemWikiDoc` 键的局部 `DELETE` op；对 `overlay_status === 'ADDED'` 的描图新建词条禁用该按钮（提示 `描图新建词条无底图版本可还原`）；
   - **方案 A 越界空间 & 终态只读保护**：`in_overlay_space === false` 锁定只读，提示归属目录并将「在目标目录新建关联描图纸」按钮接入 `overlayStore.openCreateOverlayModal(entity.owner_space_path)`；`APPLIED`/`DISCARDED` 终态锁定只读。

**严禁触碰**：后端 Go 代码、`web/src/components/common/DirectoryNavSidebar.vue`、`web/src/components/common/CreateObjectModal.vue`、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/ReviewInboxView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/overlay/overlayTextDiff.ts` | 新增文件：段落对齐、原语原子化逐词/逐胶囊 Diff 算法与单段还原/恢复纯函数。 |
| `web/src/components/overlay/OverlayDiffPane.vue` | 新增文件：对齐 `s8-02` 的左右并排 Diff 窗格与可展开/恢复的删除段幽灵块组件。 |
| `web/src/components/overlay/OverlayWikiWorkspace.vue` | 新增文件：对齐 `s8-02` 的透底蓝图实时/源码编辑器、`356px` 只读 `.insp-col` 与自动暂存/Checkpoint/局部还原栏。 |
| `web/src/views/WikiWorkspaceView.vue` | 检测到 `?overlay=` 时薄条件挂载 `<OverlayWikiWorkspace />`（存量 2959 LOC，零侵入底图编辑逻辑）。 |
| `web/src/components/overlay/OverlayWikiWorkspace.spec.ts` | 新增文件：Vitest 测试（原语原子 Diff、双基线与 `current_rev<=1` 保护、局部还原、透底样式与越界只读）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `word_and_capsule_diff_preserves_erya_primitive_atomicity`：含 `[[claim:...]]`/`[[obs:...]]` 的修改段产出完整胶囊级 `old`/`new` token，绝不切碎原语。
2. `dual_baseline_switch_inline_track_changes_and_restore_deleted_block`：`current_rev=3` 默认 `底图 v4` 展示 `.tc-old`/`.tc-new` 与删除段；点 `[隐藏改前对比]` 切换 `.hide-old`；切 `上一版本 v2` 调用 `getOverlayEntity(id, entityID, { rev: 2, include_working: false })` 并刷新并排 Diff；点 `[恢复此段]` 触发 `PUT /working`。
3. `scoped_entity_revert_uses_put_working_delete_op_never_global_delete`：点击 `↺ 还原此词条` 仅向 `PUT /working` 提交该词条 `ItemWikiDoc` 的 `DELETE` op，断言 **`DELETE /working` 调用次数 `== 0`**；对 `ADDED` 词条该按钮处于 `disabled` 态。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `current_rev_le_1_disables_prev_version_baseline_and_out_of_space_readonly`：`current_rev == 0` 或 `1` 时 `上一版本` 按钮禁用且不发 `rev=0` 误查；`in_overlay_space: false` 锁定只读，点「在目标目录新建关联描图纸」调用 `overlayStore.openCreateOverlayModal(owner_space_path)`。
2. `stale_rev_409_and_empty_overlay_checkpoint_preserve_input`：Checkpoint 遇 `409 STALE_OVERLAY_REVISION` 保留编辑内容不丢稿；遇 `ErrOverlayEmpty` 给出友好无改动提示。

### 3.3 对抗性与边界测试（`OverlayWikiWorkspace.spec.ts`）
- **半透明透底样式与零重复侧栏回归锁**：断言 `.tracing-workspace` 与半透明段落类（`.para-block`/`.modified`/`.del-ghost-block`/`.added`）存在，且当 `ERYA_SHELL_SIDEBAR_KEY` 为 `true` 时不渲染重复左栏；
- **终态只读**：`APPLIED`/`DISCARDED` 描图禁止编辑、暂存与还原。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
