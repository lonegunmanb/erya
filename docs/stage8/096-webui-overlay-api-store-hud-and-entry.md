# 切片 096：WebUI 描图纸 API/Store、3-Tab 顶栏切换器、新建弹窗与共享上下文色带（对标 `S8-04` 顶栏与弹窗）

> **所属阶段**：Stage 8 · Wave D（WebUI 描图纸前端底座与全局入口）  
> **前置依赖**：切片 `089`、`090`、`091`（后端 REST 契约冻结）  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-04-overlay-entry.html](../design/webui/screens/s8-04-overlay-entry.html)、[s8-01-overlay-graph.html](../design/webui/screens/s8-01-overlay-graph.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=5, B=2, L=1 (App.vue 234 + GlobalTopHud.vue 683 + client.ts 238 + types.ts 104 = 1259 LOC), S=3, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

严格对齐最新 `main` 分支 **三格顶栏（`知识库 | 关联图谱 | 审查与待办`）** 与 [s8-04-overlay-entry.html](../design/webui/screens/s8-04-overlay-entry.html)（知识库目录页「描图纸」Tab 独立拆分至切片 `100` 以严格控制 `L=1`、`SWU=11 <= 12`）：

1. **底层 HTTP 客户端扩展与 Typed 描图纸 API（`client.ts` + `types.ts` + `overlay.ts`）**：
   - 在 `web/src/api/client.ts`（`EryaApiClient.request`）与 `web/src/api/types.ts`（`AuthCredentials` / `buildAuthHeaders`）增量支持可选 `headers?: Record<string, string>` 与 `delegationToken?: string`（透传 `X-Erya-Delegation-Token`），向后兼容零破坏；
   - 在 `web/src/api/overlay.ts` 1:1 封装 `089`–`091` 全部 20 个 REST 接口：
     - `createOverlay`、`listOverlays`、`getOverlay`、`updateOverlayDescription`（`expected_description_version`）
     - `putOverlayWorking`、`discardOverlayWorking`、`batchWriteOverlayItems`（`stage_only=false` 时必传 `expected_overlay_rev`）、`checkpointOverlay`（`expected_overlay_rev`）
     - `listOverlayRevisions`、`diffOverlayRevisions`、`rollbackOverlay`（`expected_overlay_rev`）
     - `evalOverlay`、`getOverlayGraphDiff`、`getOverlayEntity`
     - `submitOverlayReview`、`applyOverlay`（必传 `expected_overlay_rev`，可选 `operation_id`、`apply_summary`）、`discardOverlay`
     - `listOverlayComments`、`addOverlayComment`、`resolveOverlayComment`
   - 完整结构化解析并映射全部后端错误码：`400 INVALID_WIKI_SYNTAX`、`400 INVALID_INPUT`、`403 AGENT_MODE_READ_ONLY`、`403 OVERLAY_REVIEW_REQUIRED`、`404 SPACE_NOT_FOUND`、`404 NOT_FOUND`、`409 SPACE_ARCHIVED`、`409 STALE_OVERLAY_REVISION`、`409 OVERLAY_CONFLICT`（含 `conflicts[]`）、`409 OVERLAY_HAS_UNCOMMITTED_WORKING`、`409 OVERLAY_TERMINAL`、`413 PAYLOAD_TOO_LARGE`、`422 PRINCIPLE_CARD_APPLY_UNSUPPORTED`、`503 OVERLAY_STORE_UNAVAILABLE`。

2. **全局描图上下文 Store 与 `?overlay=` 跨页路由透传（`web/src/stores/overlay.ts` + `App.vue` + `GlobalTopHud.vue`）**：
   - 管理 `activeOverlayId`、`activeOverlay`（`OverlayMeta`）、`workingCount`、`workingOps`、`spaceOverlays[]`、`loading`、`error`，并提供全局跨组件动作 `openCreateOverlayModal(spacePath?: string)`（供 `097`/`098`/`100` 一键唤起 `CreateOverlayModal` 并预填指定目录）；
   - **路由与单目录主权规则（防丢失 `?overlay=`）**：
     - `GlobalTopHud.vue` 的 `知识库` 与 `关联图谱` `<RouterLink>` 在 `activeOverlayId` 非空时自动附带 `?overlay=<activeOverlayId>`（切到 `审查与待办` `/inbox` 时不强塞 `overlay`）；
     - `App.vue` `handleShellSelectEntity(entityId)` 始终保留 `route.query.overlay`（支持 `090` 跨目录实体只读参照 `in_overlay_space: false`）；
     - `App.vue` `handleShellSelectSpace(spacePath)`：当 `spacePath === activeOverlay.space_path` 时保留 `?overlay=`；当用户显式在左侧目录树切往**其他目录**查看目录管理页时，自动退出描图上下文（清除 `overlay` query）防止误操作。

3. **顶栏描图纸切换器下拉（`GlobalTopHud.vue`，逐像素对齐 `s8-04`）**：
   - 在 `+ 新建词条` 左侧插入紧凑切换按钮：
     - 底图态：`◫ 主底图 (N) ▾`；
     - 描图态：`◫ 描图纸: <标题> ▾`（冰蓝激活态 `border-color: #4D7396; background: rgba(77, 115, 150, 0.15); color: #8DB4D6; font-weight: 700`，设 `max-width: 196px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap` 防撑破 44px 顶栏）；
   - 下拉面板精确对齐 `s8-04-overlay-entry.html:126-135, 264-294`：
     - `width: 320px; z-index: 70; border-radius: 0; background: #1B2638; border: 1px solid #8DB4D6`；
     - 头部：`视图层切换 · <spacePath>` + `rev K` 徽标；
     - 首项：`✓ 主底图 (Production)` + `当前视图` 徽标（点击退出描图返回主底图）；
     - 中间列出当前目录活跃描图纸（标题、状态徽标 `草稿`/`待审批`、版本 `vK`，点击进入）；
     - 底部操作栏：**`+ 新建描图纸...`**（`.btn-sage-solid`）与 **`关闭`**；
   - **顶栏浮层互斥与关闭契约**：打开描图下拉时自动关闭 `sessionPanelOpen` 并通知 `App.vue` 关闭 `DelegationDrawer`；反之打开会话面板或委托抽屉时自动关闭描图下拉；支持点击外部、`Escape` 键与路由切换自动收起。

4. **新建描图纸弹窗（`CreateOverlayModal.vue`）与共享描图上下文色带（`OverlayContextBanner.vue`）**：
   - `CreateOverlayModal.vue`（对齐 `s8-04`）：① **目标目录**下拉（默认预填当前目录，附注“单目录主权：创建后不可迁移目录”）；② **描图标题**（必填）；③ **描图说明（Markdown）**（可选）；主按钮 **`创建并进入图谱叠影 →`**（成功后跳转 `/graph?space=<spacePath>&overlay=<newID>`）；
   - `OverlayContextBanner.vue`（精确对齐 `s8-01:127,337` & `s8-02:116`）：紧贴 44px 顶栏下方，高度 `44px`，`background: linear-gradient(90deg, rgba(77, 115, 150, 0.16) 0%, rgba(66, 117, 98, 0.12) 100%)`，**底边 `1px solid #4D7396`（`--sig-ice`）**；左侧展示 `描图纸模式 · <标题>`、状态徽章、`目录 <space_path>`（`.badge.b-ice`）与软漂移徽标，右侧提供命名操作插槽与 **`退出描图`** 按钮。

**严禁触碰**：后端 Go 代码、`web/src/views/SpaceExplorerView.vue`、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/WikiWorkspaceView.vue`、`web/src/views/ReviewInboxView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/api/client.ts` | 在 `EryaApiClient.request` 与 `buildAuthHeaders` 增加可选自定义头 / `X-Erya-Delegation-Token` 支持（存量 238 LOC）。 |
| `web/src/api/types.ts` | 在 `AuthCredentials` 增加可选 `delegationToken?: string` 字段（存量 104 LOC）。 |
| `web/src/api/overlay.ts` | 新增文件：1:1 对齐 `089`–`091` 的 20 个描图纸 Typed HTTP 方法与全部 14 个错误码解析。 |
| `web/src/stores/overlay.ts` | 新增文件：全局活跃描图上下文 Store、URL `?overlay=` 双向同步与目录描图列表状态。 |
| `web/src/components/overlay/CreateOverlayModal.vue` | 新增文件：对齐 `s8-04` 的「新建描图纸」弹窗（目标目录/标题/Markdown 说明）。 |
| `web/src/components/overlay/OverlayContextBanner.vue` | 新增文件：对齐 `s8-01`/`s8-02` 的 44px 共享描图上下文色带（`border-bottom: 1px solid #4D7396`）与插槽。 |
| `web/src/components/GlobalTopHud.vue` | 插入 `◫ 主底图 (N) ▾` 描图下拉（含浮层互斥/Escape/截断）并保持 `<RouterLink>` 的 `?overlay=`（存量 683 LOC）。 |
| `web/src/App.vue` | 挂载 `CreateOverlayModal`、同步 `?overlay=`、更新 `handleShellSelectEntity`/`Space` 与 `DelegationDrawer` 互斥（存量 234 LOC）。 |
| `web/src/components/overlay/OverlayEntry.spec.ts` | 新增文件：Vitest 交互测试（API 委托头与错误码、URL 透传、下拉互斥与新建弹窗）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `top_hud_switcher_and_create_overlay_modal_navigates_to_graph_overlay`：点击 `◫ 主底图 (2) ▾` → 验证首项为 `✓ 主底图 (Production)`、底部为 `+ 新建描图纸...` 与 `关闭` → 点 `+ 新建描图纸...` 预填 `/markets/us-sec` → 填标题与说明提交 → 调 `POST /api/v1/overlays` 并跳转 `/graph?space=/markets/us-sec&overlay=<id>`。
2. `overlay_api_sends_delegation_header_and_parses_all_14_error_codes`：验证 `X-Erya-Delegation-Token` 透传、`batchWriteOverlayItems(stage_only=false)` 携带 `expected_overlay_rev`、`applyOverlay` 携带可选 `operation_id`/`apply_summary` 及全部错误码解析。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `create_overlay_validates_required_title_and_surfaces_403_or_503`：空标题本地阻止；服务端返回 `403 AGENT_MODE_READ_ONLY` 或 `503 OVERLAY_STORE_UNAVAILABLE` 时展示人话提示不关闭弹窗。

### 3.3 对抗性与边界测试（`OverlayEntry.spec.ts`）
- **跨页保留 `?overlay=` 与单目录主权**：在 `GlobalTopHud` 切 `知识库`/`关联图谱` 及 `App.vue` `handleShellSelectEntity` 均保留 `?overlay=`；`handleShellSelectSpace` 切往外部目录时清除 `overlay`；
- **浮层互斥与关闭**：打开描图下拉自动关闭 `sessionPanelOpen` 与 `DelegationDrawer`，按 `Escape` 或点击外部关闭；超长标题在顶栏按钮上正确 `text-overflow: ellipsis` 截断。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
