# 切片 102：WebUI 审查与待办「描图纸待审」审批闭环与 Stage 8 四屏 E2E 收官（对标 `S8-03`）

> **所属阶段**：Stage 8 · Wave D（WebUI 审批闭环与全链路前端收官）  
> **前置依赖**：切片 `096`、`097`、`098`、`099`、`100`、`101`  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-03-overlay-review-inbox.html](../design/webui/screens/s8-03-overlay-review-inbox.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=4, B=2, L=3 (ReviewInboxView.vue 734 + ApprovalQueuePane.vue 1219 + wiki.ts 1086 = 3039 LOC), S=3, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

在最新 `main` 分支第 3 格顶栏 **`审查与待办`（`/inbox`）** 上严格像素级还原 [s8-03-overlay-review-inbox.html](../design/webui/screens/s8-03-overlay-review-inbox.html)，零破坏既有 17+ 条 `ReviewInbox*.spec.ts` 回归测试，并完成 Stage 8 四屏串联 E2E 验收：

1. **类型扩展与 `ApprovalQueuePane.vue` 五胶囊筛选 + `OVERLAY` 卡片（`wiki.ts` + `ApprovalQueuePane.vue`）**：
   - 在 `web/src/api/wiki.ts` 扩展 `InboxItem` 接口（1:1 对齐 `091` §1.3 新增可选字段：`overlay_id?`、`title?`、`current_rev?`、`description_excerpt?`、`change_summary?`、`unresolved_comment_count?`、`updated_at?`）；
   - 在 `ApprovalQueuePane.vue` 顶部新增完整 **5 枚带计数筛选胶囊**：**`全部 (N)` | `描图纸待审 (N)` | `跨目录握手 (N)` | `内容更改请求 (N)` | `自动建单漂移 (N)`**（`自动建单漂移` 匹配 `driftLockedProposalIds`）；**默认激活 `全部 (N)`**（仅当 URL/Prop 显式传 `?kind=OVERLAY` 时预选 `描图纸待审`，保障既有 `ReviewInboxView.spec.ts` / `ReviewInbox.adversarial.spec.ts` / `ReviewInbox.qc-regression.spec.ts` 100% 零回归）；
   - **避免嵌套 `<button>` 与破坏既有测试选择器**：非 `OVERLAY` 卡片继续保留 `<button class="approval-card">`；`OVERLAY` 卡片渲染为 `<div class="approval-card overlay-card" role="button" tabindex="0">`，内部 3 个动作按钮（**`在图谱中叠影查看 →`**、**`查看说明与留言`**、**`撤销描图`**）均加 `@click.stop`；
   - 补齐 `ApprovalQueuePane.vue` 的 `OVERLAY` 内部路由分支：`itemKey()` 优先取 `item.overlay_id`；`loadEvidence()` 对 `OVERLAY` 直接 early-return（绝不落入 `resolveLinkBinding()`）；补齐 `inboxKindLabel('OVERLAY')` 与 `cardHeadline()`；
   - **单右栏架构（杜绝双检视窗）**：在 `ApprovalQueuePane.vue` 既有的 `<aside class="approval-queue__inspector">` 内提供具名 `#overlay-inspector` 插槽（当 `selectedItem?.kind === 'OVERLAY'` 时渲染 `OverlayReviewDetailPane` 并隐藏通用 `evidence`/`review-comment`/`approve-button`/`reject-button` 区块）。

2. **右侧固定详情检视窗（`web/src/components/inbox/OverlayReviewDetailPane.vue`）与真实后端数据源**：
   - **真实数据拉取与防竞态**：选中 `OVERLAY` 卡片时并发调用 `getOverlay(overlayId)`（取完整 `description_markdown`、`base_rev_id`、`current_rev`、`status`）与 `listOverlayComments(overlayId)`（取总/未解决计数与最近 2 条留言预览），使用 `AbortController`/单调请求序号防快速切换卡片覆写；
   - **诚实展示（严禁虚构后端不存在字段）**：仅当本会话观测到 `current_rev` 推进（如 `409 STALE_OVERLAY_REVISION` 刷新或列表重载后 `prevRev < nextRev`）时渲染琥珀徽标 `⚠ 审阅期间已更新 vA → vB`；不伪造 `Dry-Run 1.42s` 耗时；冲突状态真实来源于 `409 OVERLAY_CONFLICT` 返回的 `conflicts[]`；
   - **Owner（`PermGovern`）权限判定**：`ReviewInboxView.vue` 基于已加载的 `catalog` 复用 `SpaceExplorerView` 的 `resolveGrantAlongTree` + `PermGovern`（含 `vault_fence`）+ 人类主体判定，向 `OverlayReviewDetailPane` 传入 `:can-approve`；无权限时隐藏/禁用 `Apply` 按钮并保留只读核查入口，同时对 `403 OVERLAY_REVIEW_REQUIRED` 做 fail-closed 降级保护；
   - **Owner 审批决策区（精确对齐 `s8-03:363-370`）**：
     - 审批批注/撤销理由输入框（点击 `Apply` 或 `Discard` 时本地强校验非空并自动聚焦输入框）；
     - **`✕ Discard 撤销描图`**（红线，调用 `discardOverlay(id)`）、**`在图谱中叠影核查`**（冰蓝）、**`✓ 批准并 Apply 合入底图 (校验 vK)`**（实心青绿，严格提交 `applyOverlay(id, { expected_overlay_rev: currentRev, apply_summary: trimmed })`）；
     - `409 STALE_OVERLAY_REVISION` 自动拉取最新 `getOverlay` 刷新 `current_rev` 并亮出版本演进提示；`409 OVERLAY_CONFLICT` 列出 `conflicts[]` 并高亮「在图谱中叠影核查」；
   - **无 Router 耦合可测性**：`ApprovalQueuePane` 与 `OverlayReviewDetailPane` 通过 `@open-graph(spacePath, overlayId, drawerTab?)` 事件冒泡，由 `ReviewInboxView.vue` 经安全 `inject(routerKey, null)` 跳转 `/graph?space=<space_path>&overlay=<overlay_id>`（点击 `查看全部留言 →` 时附加 `&drawer=comments`），更新 `handleDecided` 输出描图专属提示并刷新列表。

3. **Stage 8 Wave D 四屏闭环 E2E 测试（`web/src/views/Stage8OverlayE2E.spec.ts`）**：
   - 沿用 `Stage7CollabE2E.spec.ts` 轻量组件编排 Vitest 范式，端到端验证 `S8-04 → S8-01 → S8-02 → S8-03` 核心旅程（建描图 → 图谱叠影/Undo/Checkpoint/留言 → 词条编辑/双基线逐词对比/删除段恢复/提审 → 收件箱 `409 STALE_OVERLAY_REVISION` 拦截 → 刷新后成功 `Apply` 清除待办）。

**严禁触碰**：后端 Go 代码。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/api/wiki.ts` | 在 `InboxItem` 扩展 `091` `InboxOverlay` 可选类型字段（存量 1086 LOC）。 |
| `web/src/components/inbox/OverlayReviewDetailPane.vue` | 新增文件：对齐 `s8-03` 的右侧描图审批详情（`getOverlay`+`listOverlayComments` 防竞态拉取、版本锁 `Apply`/`Discard`）。 |
| `web/src/components/review/ApprovalQueuePane.vue` | 新增默认 `全部 (N)` 的 5 胶囊筛选、`OVERLAY` 非嵌套卡片、跳过 `loadEvidence` 与 `#overlay-inspector` 插槽（存量 1219 LOC）。 |
| `web/src/views/ReviewInboxView.vue` | 注入 `catalog` Owner 权限判定、挂载 `OverlayReviewDetailPane`、安全路由跳转 `/graph` 与刷新提示（存量 734 LOC）。 |
| `web/src/views/Stage8OverlayE2E.spec.ts` | 新增文件：Stage 8 四屏闭环（`S8-04`/`S8-01`/`S8-02`/`S8-03`）Vitest E2E 验收套件。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `inbox_defaults_to_all_renders_overlay_cards_and_approves_apply_with_summary`：挂载默认选中 `全部 (N)` 不破坏存量待审项；切 `描图纸待审` 选中卡片并发拉取 `getOverlay` + `listOverlayComments`；填批注点 `批准并 Apply 合入底图 (校验 v3)` 断言提交 `{ expected_overlay_rev: 3, apply_summary }` 并清除待办；点 `查看全部留言 →` 跳转 `/graph?space=...&overlay=...&drawer=comments`。
2. `stage8_four_screen_e2e_create_graph_wiki_inbox_apply`：端到端验证 `S8-04` 创建 → `S8-01` 图谱叠影/Undo/Checkpoint/留言 → `S8-02` 词条编辑/逐词 Diff/提审 → `S8-03` 审批合入。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `inbox_apply_blocks_empty_comment_and_handles_stale_rev_409_and_conflict_409`：空批注本地拦截聚焦；`409 STALE_OVERLAY_REVISION` 刷新最新版并显示 `⚠ 审阅期间已更新 v3 → v4`；`409 OVERLAY_CONFLICT` 展示冲突清单并高亮「在图谱中叠影核查」。

### 3.3 对抗性与边界测试（`Stage8OverlayE2E.spec.ts`）
- **非 Owner 权限门禁与快速切卡防竞态**：无 `PermGovern` 权限时隐藏/禁用 `Apply`（且遇 `403 OVERLAY_REVIEW_REQUIRED` 降级只读）；快速切换 `ov-1` → `ov-2` 且 `ov-1` 响应晚到时不覆写 `ov-2` 详情；
- **既有收件箱单测零回归**：断言 `ReviewInboxView.spec.ts`、`ReviewInbox.adversarial.spec.ts`、`ReviewInbox.qc-regression.spec.ts` 全绿且 `OVERLAY` 卡片无嵌套 `<button>`。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `internal/webui` 嵌入静态构建校验）。
