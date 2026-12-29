# 切片 100：WebUI 知识库目录管理页「描图纸」Tab（对标 `S8-04` 右栏）

> **所属阶段**：Stage 8 · Wave D（WebUI 目录级描图纸管理）  
> **前置依赖**：切片 `096`（与 `097`/`098`/`099` 可并行）  
> **视觉唯一准绳**：[docs/design/webui/screens/s8-04-overlay-entry.html](../design/webui/screens/s8-04-overlay-entry.html) + [DESIGN.md](../design/webui/DESIGN.md)（v3.0）  
> **工作量预算**：`C=3, B=2, L=3 (SpaceExplorerView.vue 2788 LOC, 仅薄挂载 1 个 Tab), S=2, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.ts`/`*.vue` 通配）

---

## 1. 目标与像素级 Stitch 对齐契约

在知识库目录管理页 `SpaceExplorerView.vue` 中挂载独立的「描图纸」Tab（精确对齐 [s8-04-overlay-entry.html](../design/webui/screens/s8-04-overlay-entry.html)，同时完整保留既有 `SpaceExplorerView` 其余 6 个 Tab 的文案与 `data-testid` 零回归）：

1. **`SpaceExplorerView.vue` 薄挂载、`tab-overlays` 与 `?overlay=` 保持**：
   - 在 `CenterTab` 联合类型新增 `'overlays'`，在 `λ 推理规则` 之后插入 `data-testid="tab-overlays"` Tab **`◫ 描图纸 (N)`**，其中 `(N)` 严格对齐 `s8-04:558` 统计当前目录**活跃描图纸数量（`DRAFT + PENDING_REVIEW`）**（直接消费 `096` `overlayStore.spaceOverlays` 同步值，切 Tab 前即可显示）；不改动其余 6 个既有 Tab 的文案与 `data-testid`；
   - 同步更新 `web/src/views/SpaceExplorerView.spec.ts:372-379` 的 `[data-testid^="tab-"]` 断言，在索引 3 纳入 `◫ 描图纸 (0)`；
   - 更新 `openEntityWiki(entityId)`，当当前路由存在 `?overlay=` 时自动透传 `overlay` query。

2. **`web/src/components/space/SpaceOverlaysPane.vue`（逐像素对齐 `s8-04:215-220, 357-362, 558-589`）**：
   - **数据源与防竞态**：消费 `096` 的类型化 `listOverlays({ space_path })`（禁止裸 `fetch`），使用 `AbortController` / 请求序号防止快速切换 `spacePath` 时旧响应覆盖新目录；
   - **顶部工具条**：
     - 左侧 5 枚带实时计数的状态筛选胶囊：**`全部 (N)` | `草稿 (N)` | `待审批 (N)` | `已合入 (N)` | `已撤销 (N)`**（等宽数字 `tabular-nums`）；
     - 右侧主按钮 **`+ 在此目录新建描图纸`**，点击直接调用 `096` 的 **`overlayStore.openCreateOverlayModal(spacePath)`**（严禁在组件内重复挂载 `<CreateOverlayModal>`）；
   - **描图纸卡片列表（像素级对齐 `s8-04`）**：
     - 4 态 `3px` 左色杠：`DRAFT` `#8DB4D6`、`PENDING_REVIEW` `#DFB564`、`APPLIED` `#7EC4A7`、`DISCARDED` `#64748B`（`DISCARDED` 卡片底色降为 `#121A26`）；
     - 标题带 `◫` 前缀 + 合并状态版本徽标（`草稿 v1` / `待审批 v3` / `已合入 v4` / `已撤销 v2`）+ 等宽副标题 `<overlay_id> · <updated_at>` + 创建人（`■` / `▲ [BOT]`）+ 说明摘要；
     - 统计徽标配色：`+实体`/`+声明`（`b-sage`）、`+关系`（`b-ice`）、`-撤回`（`b-crimson`），仅使用 `089` 实际返回字段（不虚构 `unresolved_comment_count`）；
     - **动作按钮与确定性路由（防 `/wiki` 空选死胡同）**：
       - 活跃态（`DRAFT` / `PENDING_REVIEW`）：**`进入图谱叠影 →`**（跳 `/graph?space=<spacePath>&overlay=<id>`）与 **`词条编辑`**（优先使用 `SpaceExplorerView` 传入的 `defaultEntityId` 跳 `/wiki/<defaultEntityId>?overlay=<id>`；仅当目录与描图均无实体时回退 `/wiki?overlay=<id>` 并 `setSelectedSpacePath(spacePath)` 展示 `099` 融合目录树）；
       - 终态（`APPLIED` / `DISCARDED`）：**`查看归档快照`**（只读进入 `/graph?space=<spacePath>&overlay=<id>`）；
   - **空态与降级态**：区分「本目录尚无描图纸」（展示引导与 `+ 在此目录新建描图纸` 调用 `overlayStore.openCreateOverlayModal(spacePath)`）与「当前状态筛选下无匹配项」（展示重置为 `全部` 按钮）；遇 `503 OVERLAY_STORE_UNAVAILABLE` 展示友好降级提示。

**严禁触碰**：后端 Go 代码、`web/src/views/KnowledgeGraphView.vue`、`web/src/views/WikiWorkspaceView.vue`、`web/src/views/ReviewInboxView.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/space/SpaceOverlaysPane.vue` | 新增文件：对齐 `s8-04` 的目录描图纸带计数筛选、4 态卡片列表、防竞态加载与空态/降级态。 |
| `web/src/views/SpaceExplorerView.vue` | 薄挂载 `data-testid="tab-overlays"` 至 `SpaceOverlaysPane`（传入 `defaultEntityId`）并修复 `openEntityWiki` 保留 `?overlay=`（存量 2788 LOC）。 |
| `web/src/views/SpaceExplorerView.spec.ts` | 同步更新 line 372 `[data-testid^="tab-"]` 断言，纳入 `◫ 描图纸 (0)` 并锁死其余 6 个既有 Tab。 |
| `web/src/components/space/SpaceOverlaysPane.spec.ts` | 新增文件：Vitest 测试（活跃计数 `(N)`、筛选胶囊计数、`openCreateOverlayModal` 调用、确定性 `词条编辑` 路由与快速切目录防竞态）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `space_overlays_tab_filters_counts_and_routes_active_vs_terminal`：断言 `tab-overlays` 显示活跃数（`DRAFT + PENDING_REVIEW`）；切换 5 枚带计数筛选胶囊；活跃卡片点 `进入图谱叠影 →` 跳 `/graph?space=...&overlay=...`，点 `词条编辑` 跳 `/wiki/<defaultEntityId>?overlay=...`；终态卡片显示 `查看归档快照`；点击 `+ 在此目录新建描图纸` 调用 `overlayStore.openCreateOverlayModal(spacePath)`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `space_overlays_empty_states_and_503_graceful_fallback`：分别验证「目录零描图（带新建按钮）」、「筛选无结果（带重置筛选）」与 `503 OVERLAY_STORE_UNAVAILABLE` 降级提示。

### 3.3 对抗性与边界测试（`SpaceOverlaysPane.spec.ts`）
- **快速切换 `spacePath` 防陈旧响应覆写**：连续切 `/a` → `/b` 且 `/a` 响应晚到，断言列表仅渲染 `/b` 结果；
- **既有 `SpaceExplorerView` Tab 零回归与 `openEntityWiki`**：原 6 个 Tab 文案与 `data-testid` 零变更，`openEntityWiki` 保留 `?overlay=`；零实体目录点击 `词条编辑` 安全回退 `/wiki?overlay=<id>`。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
