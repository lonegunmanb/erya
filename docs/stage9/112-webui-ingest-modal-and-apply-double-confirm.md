# 切片 112：WebUI「描图纸」文档/外链导入弹窗与审批页未决疑问二次确认框

> **所属阶段**：Stage 9 · Wave D（WebUI 文档/外链导入入口与审批防手滑门禁）  
> **前置依赖**：Stage 8 Wave D 切片 `100`、`102` 完工，以及 Stage 9 切片 `104`、`111a`  
> **工作量预算**：`C=3, B=2, L=1 (SpaceOverlaysPane.vue + OverlayReviewDetailPane.vue ~800 LOC), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与边界

在 Stage 8 WebUI 四屏闭环基础上，补齐两块核心用户高频交互：在知识库目录「描图纸」Tab（`SpaceOverlaysPane.vue`）发起文档/外链知识编译，以及在「审查与待办」审批页（`OverlayReviewDetailPane.vue`）对未解决疑问/候选虚线执行防手滑二次确认（严格遵循 [DESIGN.md](../design/webui/DESIGN.md) v3.0 深海夜航蓝低可视直角 HUD，**零 Agent 聊天框**；本切片不触碰 `GraphCanvas.vue`，候选虚线/未注册节点图谱差异化样式沿用 Stage 8 `097` 既有虚线叠影样式或另起独立微片，严控 `L=1`）：

1. **前端知识编译 API 扩展（`web/src/api/ingest.ts`）**：
   - 1:1 封装 `111a` 的 `submitOverlayIngest`、`getOverlayIngestStatus`、`cancelOverlayIngest`；
   - 文件上传直接复用既有 **`web/src/api/wiki.ts:928-945` 的 `HttpWikiApi.uploadBlob(file, { spacePath, title })`**（底层 `EryaApiClient.uploadMultipart` 基于 `fetch`，强制传入当前 `spacePath` 以满足 `111a` 的精确同空间校验 `meta.SpacePath == normalizedSpacePath`）；
   - 完整映射中文结构化错误提示：`400 FORBIDDEN_EXTERNAL_URL`（禁止私网/非法外链）、`400 INVALID_INPUT`（超 20 份上限或异空间附件）、`400 UNSUPPORTED_MEDIA_TYPE`（非法文件格式）、`403 FORBIDDEN`（禁止委托递归或无权取消）、`403 AGENT_MODE_READ_ONLY`、`404 NOT_FOUND`、`503 NIB_UNAVAILABLE`。

2. **文档/外链导入弹窗（`web/src/components/space/OverlayIngestModal.vue` + `SpaceOverlaysPane.vue` 入口）**：
   - 在 Stage 8 `100` 的 `SpaceOverlaysPane.vue` 工具条 `+ 在此目录新建描图纸` 旁增加次主按钮 **`⬆ 从文档/外链编译描图`**；
   - `OverlayIngestModal.vue`（直角 `border-radius: 0`、`#1B2638` 面板、`1px solid #4D7396` 边框）：
     - 锁定当前目标目录 `spacePath`，支持切换粒度 **`单篇独立描图` | `专题批次合并为 1 张描图`**；
     - 支持多文件拖拽/选择上传（逐文件展示状态 `uploading` / `uploaded` / `failed` 与 `blob_id`，并本地校验总材料数 `1 <= sources.length <= 20`）与多条外部链接输入（每行 1 条 `https://...`）；
     - 提交后展示实时任务状态与阶段轮询（`GET /api/v1/overlays/ingest/{taskID}`），支持 **`取消任务`**（显式调 `cancelOverlayIngest`）；
     - **生命周期清理与路由解耦**：关闭弹窗或组件 `onUnmounted` 时立即清理轮询定时器并 `abort()` 在途 `AbortController` 请求（不隐式调用 `cancelOverlayIngest`）；到达 `SUCCEEDED` 时刷新目录描图列表（`overlayStore.spaceOverlays`）并通过 `emit('open-graph', { spacePath, overlayId })` / `inject(routerKey, null)` 提供直达 **`在图谱中叠影查看 →`**（`/graph?space=<spacePath>&overlay=<overlayID>`）。

3. **审批页未决疑问置顶标红与防手滑二次确认框（`web/src/components/inbox/OverlayReviewDetailPane.vue`，`CE-33`）**：
   - **明确 `candidateEdgeCount` 唯一数据源**：在 `OverlayReviewDetailPane.vue` 既有的 `getOverlay(id)` + `listOverlayComments(id)` 并发加载中，新增第 3 个带 `AbortController` 竞态保护的并发请求 **`getOverlayGraphDiff(overlayId, { diff_only: true, include_working: false })`**（复用 Stage 8 `096` `web/src/api/overlay.ts`），按 `diff.edges.filter(e => e.is_candidate && e.status !== 'REMOVED').length` 计算 `candidateEdgeCount`（排除已撤回的 `REMOVED` 边，防止误报）；若 `getOverlayGraphDiff` 请求失败则 **fail-closed** 展示降级警示横幅（绝不静默假定 `0` 条候选虚线）；
   - 当 `unresolved_comment_count > 0` 或 `candidateEdgeCount > 0`（或图谱差异加载降级）时，在右侧详情检视窗顶部**置顶渲染战术红/琥珀警示横幅**（`⚠ 本描图仍有 N 条未解决疑问 / M 条待消歧候选虚线`）；
   - **校验顺序与 `409 STALE_OVERLAY_REVISION` 闭环（`CE-33`）**：
     1. 点击 **`✓ 批准并 Apply 合入底图 (校验 vK)`** 时，先在本地校验非空 `apply_summary`（为空直接提示拦截，不弹二次确认框）；
     2. 无未决疑问且 `candidateEdgeCount === 0` 且图谱差异正常加载时，保持原一次点击直提；否则弹出**二次确认框**（列出未解决留言数与候选虚线数，说明知情确认后将带 `$possibly_same` 候选线索合入底图且绝不创建重复空壳实体），仅点击 **`知情确认，仍要合入底图`** 后调用 `applyOverlay(id, { expected_overlay_rev: currentRev, apply_summary })`；
     3. 若二次确认提交返回 **`409 STALE_OVERLAY_REVISION`**（如 MCP Agent 刚推送 `v2`），**立即关闭二次确认框**，并发重拉 `getOverlay` + `listOverlayComments` + `getOverlayGraphDiff` 刷新 `current_rev` 与警示计数，展示 `⚠ 审阅期间已更新 vA → vB` 要求审阅者在新版本上重新确认（严禁自动重试）；返回 `409 OVERLAY_CONFLICT` 或 `403 OVERLAY_REVIEW_REQUIRED` 时关闭弹窗并交由 `102` 既有冲突列表/只读降级处理。

**严禁触碰**：后端 Go 代码、`web/src/views/SpaceExplorerView.vue`、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/WikiWorkspaceView.vue`、`web/src/components/graph/GraphCanvas.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/api/ingest.ts` | 新增文件：1:1 封装 `111a` 知识编译 API 并映射全部结构化错误码。 |
| `web/src/components/space/OverlayIngestModal.vue` | 新增文件：多文件/外链受控导入表单与轮询取消/清理生命周期弹窗（`<=2` 子能力）。 |
| `web/src/components/space/SpaceOverlaysPane.vue` | 工具条新增 `⬆ 从文档/外链编译描图` 按钮并挂载 `OverlayIngestModal`（含列表刷新）。 |
| `web/src/components/inbox/OverlayReviewDetailPane.vue` | 并发拉取 `getOverlayGraphDiff` 计算非 `REMOVED` 候选边数，并实现 `Apply` 二次确认与 `409` 刷新闭环（`CE-33`）。 |
| `web/src/components/space/OverlayIngestAndConfirm.spec.ts` | 新增文件：Vitest 交互测试（上传/投递/轮询取消/卸载清理、SSRF 400 & 503、`CE-33` 二次确认与 `409 STALE_OVERLAY_REVISION`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `ingest_modal_uploads_md_submits_url_polls_and_emits_open_graph`：在 `OverlayIngestModal` 选择 `.md` 文件 + 填入 `https://example.com/news` 提交，断言调用 `uploadBlob(file, { spacePath })`（状态 `uploading` → `uploaded`）再调 `POST /overlays/ingest`，轮询至 `SUCCEEDED` 后刷新列表并点「在图谱中叠影查看 →」触发 `open-graph` 跳 `/graph?space=...&overlay=<id>`。
2. `review_detail_pane_requires_second_confirm_when_unresolved_or_candidate_present`（`CE-33`）：`unresolved_comment_count = 2` 或 `getOverlayGraphDiff` 含 1 条 `is_candidate: true, status: 'ADDED'` 边（排除 `status: 'REMOVED'`）时渲染置顶警示；填完 `apply_summary` 后首次点 `批准并 Apply` 仅弹二次确认框（零调 `applyOverlay`）；点「知情确认，仍要合入底图」后提交 `applyOverlay(expected_overlay_rev)`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `ingest_modal_surfaces_ssrf_400_nib_503_and_source_count_bounds`：投递私网 URL 返回 `400 FORBIDDEN_EXTERNAL_URL` 或 `503 NIB_UNAVAILABLE` 时展示中文提示并保留表单；超过 20 份来源在本地直接拦截。
2. `review_detail_pane_handles_409_stale_revision_and_diff_fetch_failure`（`CE-33`）：二次确认提交遇 `409 STALE_OVERLAY_REVISION` 时关闭确认框、并发刷新 `getOverlay`/`listOverlayComments`/`getOverlayGraphDiff` 并展示 `⚠ 审阅期间已更新`（零自动重试）；`getOverlayGraphDiff` 失败时 fail-closed 展示降级警示并要求二次确认。
3. `review_detail_pane_blocks_empty_summary_before_modal_and_skips_modal_when_clean`：空 `apply_summary` 在弹窗前直接拦截；无未决疑问且无活跃候选边时一次点击直提。

### 3.3 对抗性与边界测试（`OverlayIngestAndConfirm.spec.ts`）
- **取消任务与卸载/关闭定时器清理**：轮询期间点「取消任务」调 `cancelOverlayIngest(taskID)` 停表；轮询期间直接关闭弹窗或 `wrapper.unmount()` 立即清除定时器并 `abort()` 在途请求（且不误调 `cancelOverlayIngest`）；
- **二次确认取消零副作用**：在二次确认框点「返回核查」关闭弹窗，断言 `applyOverlay` 调用次数 `== 0`。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `internal/webui` 嵌入静态构建校验）。
