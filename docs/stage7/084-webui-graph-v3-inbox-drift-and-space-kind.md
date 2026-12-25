# 切片 084：WebUI `new-03` 关联图谱 v3.0 图元、`new-02` 漂移重验审批与 `new-04` 目录策略增量

> **所属阶段**：Stage 7 · Wave E（WebUI 其余三大工作区对齐 `DESIGN.md` v3.0 + `s7-02` / `s7-03` / `s7-04`）  
> **前置依赖**：切片 `075`、`080`、`083`  
> **工作量预算**：`C=3, B=2, L=1 (GraphCanvas.vue 667 + ReviewInboxView.vue 368 = 1035 LOC；SpaceExplorerView.vue 仅挂载独立筛选组件), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

按定稿的 [DESIGN.md](../design/webui/DESIGN.md)（v3.0）与交互原型 [s7-02-review-inbox.html](../design/webui/screens/s7-02-review-inbox.html)、[s7-03-knowledge-graph.html](../design/webui/screens/s7-03-knowledge-graph.html)、[s7-04-space-explorer.html](../design/webui/screens/s7-04-space-explorer.html)，补齐 `new-03`、`new-02`、`new-04` 三个工作区的 Stage 7 增量 UI（**100% 保留 Stage 6 既有交互与物理手感，零回退**）：
1. **`new-03` 关联图谱 v3.0（`GraphCanvas.vue` + `GraphLegendBar.vue`）**：
   - **完整保留既有 `new-03` 零交叉直线平面扇区拖拽算法、光标锚定缩放、同心跳数环与无限 `+`/`−` 渐进展开**（严禁引入曲线边或破坏 `0.00px` 冻结）；
   - 增量支持 5 类 `ObjectKind` ≤6 边几何图元：`⬡ 实体`（`auto_accept_links` 角标改为 `⇄`）、`⚡ 事件`（燕尾旗+闪电）、`⊞ 类型`（UML `«type»` 隔舱类框，标注同类隔离不展开）、`▣ 过程定义`（双竖壁蓝图）、`▤ 过程实例`（左侧状态色条 + UML 下划线实例名 + `@vN`）；
   - 更新 `GraphLegendBar.vue` 为 7 图元微缩 SVG 形状说明条（可收起/重新展开与按种类勾选显隐）；
   - **近实时待审变更叠加层与原位审批（全入口统一：REST API / CLI / MCP / WebUI）**：顶部提供 `[✓] 叠加待审变更 (N)` 一键开关，订阅 `/api/v1/ws`（`pending_queued` / `link_proposed` / `fact_committed` / 归档提案）并按需同步当前目录待审项：待审新增条目以琥珀虚线框 + `+ 待审` 落位于净空最大的空旷扇区（既有节点 `0.00px` 冻结、多角度×多半径扫描防重叠）、待审关联以流动琥珀虚线 `◇` 展示、待审软删除原位叠红虚线框 + 删除线 + `⊘ 待归档`；点击任意虚线待审图元在右侧检视窗原位批准（瞬间转实线/移入回收站）、驳回，或点击 **`↗ 打开待审词条全文`** **整屏路由切换至 `new-01` 词条百科工作区**（`/wiki/pending/{pending_id}`，**严禁用悬浮弹窗遮挡**；顶栏高亮切至「词条百科」、三栏 TOC + 完整无框正文/Markdown 胶囊/只读状态机 + PR 行内批注 + 右侧检视窗，顶部挂琥珀 FlaggedRevs 横幅与「← 返回关联图谱」保留图谱视口）；**严禁虚线待审态进入推演真值，且严格遵循 `CanCallerReadObject` 权限裁剪（无权访问返回通用 `404`）**。
2. **`new-02` 审查与待办增量（`ReviewInboxView.vue` + 独立组件 `SpawnDriftReviewCard.vue`）**：
   - 审阅事件自动建单 PR 时展示“拟建单效果摘要（定义版本 + `#key` + 预期新建 P1）”；
   - 审批返回 `409 SPAWN_PROPOSAL_DRIFTED` 时弹出醒目双栏对比块（原预览：新建 P1 → 当前实时：推进 P2），禁用原直接批准按钮并强制重新预览确认；
   - 审阅 `process_definition` PR 时附带 `SemanticManifest` 变更影响摘要。
3. **`new-04` 目录管理增量（独立组件 `SpaceObjectKindFilter.vue` + 共享 `SpaceSettingsPanel.vue`）**：
   - 仅在 `SpaceExplorerView.vue`（存量 2443 LOC）薄挂载 `SpaceObjectKindFilter.vue`（5 类 `ObjectKind` 筛选胶囊），严禁在 `SpaceExplorerView.vue` 内堆积大段新逻辑；
   - 在共享 `SpaceSettingsPanel.vue` 中增加「允许本目录事件按规则自动建单」开关（三方合取策略提示）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/server/*`、`web/src/components/wiki/WikiEditorPane.vue`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/graph/GraphCanvas.vue` | 增量渲染 `flag`/`uml`/`pdef`/`pinst` 图元并将 `auto_accept_links` 标改为 `⇄`（存量 667 LOC，保留原直线拖拽与无限展开引擎）。 |
| `web/src/components/graph/GraphLegendBar.vue` | 升级为 7 类 ≤6 边微缩 SVG 图元说明条与按类型过滤显隐。 |
| `web/src/components/inbox/SpawnDriftReviewCard.vue` | 新增文件：自动建单效果预览、`409` 漂移双栏重验与 `SemanticManifest` 升级摘要组件。 |
| `web/src/views/ReviewInboxView.vue` | 挂载 `SpawnDriftReviewCard.vue` 并处理 `409 SPAWN_PROPOSAL_DRIFTED` 响应（存量 368 LOC）。 |
| `web/src/components/space/SpaceObjectKindFilter.vue` | 新增文件：5 类 `ObjectKind` 筛选胶囊（薄挂载至 `SpaceExplorerView.vue`），并在 `SpaceSettingsPanel.vue` 增自动建单开关。 |
| `web/src/components/graph/Stage7GraphAndInbox.spec.ts` | 新增文件：Vitest 5 类图元渲染、直线零交叉拖拽、`409` 漂移禁用直批与目录自动建单开关测试。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `graph_renders_all_five_object_kinds_with_straight_edges_and_svg_legend`：断言 `⬡`/`⚡`/`⊞`/`▣`/`▤` 全部严格 ≤6 边渲染、连线全为 `<line>` 零曲线、图例开关显隐与无限 `+`/`−` 展开正常。
2. `graph_ws_pending_overlay_zero_overlap_and_inplace_review`：模拟经 `/api/v1/ws` 收到来自 API/CLI/MCP 的待审新增条目、待审事件与待审软删除 -> 虚线图元零重叠落位且既有节点 `0.00px` 冻结，关闭开关隐藏虚线叠加，右侧原位批准后转实线/移出、驳回后撤销；点击「↗ 打开待审词条全文」整屏路由切入 `new-01`（`/wiki/pending/{pending_id}`，零悬浮弹窗），点击「← 返回关联图谱」恢复原图谱视口。
3. `inbox_handles_409_spawn_proposal_drifted_with_repreview_gate`：模拟审批返回 `409 SPAWN_PROPOSAL_DRIFTED` -> 展示新建 P1 vs 推进 P2 双栏对比并禁用原直批钮，重新预览确认后成功提交。
4. `space_kind_filter_and_auto_spawn_policy_toggle_work`：按 5 类 `ObjectKind` 过滤目录对象列表，切换目录级自动建单开关正确持久化。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `type_node_never_expands_same_kind_instances_in_graph`：UML `«type» 客户` 节点不提供反向全量展开按钮，遵守两阶段防扇出隔离契约。

### 3.3 对抗性与边界测试（`Stage7GraphAndInbox.adversarial.spec.ts`）
- **既有 Stage 6 交互零回归**：验证 `new-03` `0.00px` 冻结展开、`new-02` 主谓宾握手与 Bot `DryRun`、`new-04` 多选搬家与回收站零回归。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
