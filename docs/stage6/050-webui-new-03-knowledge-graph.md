# 切片 050：`new-03` 交互式渐进探索关联图谱（方案 B 统一 `◇` 文法、高阻尼拖拽、`+`/`−` 零扰动展开）

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `046`、`047`（复用 `MediaEvidencePlayer.vue`）与 `034`/`037`/`043`（方案 B 增强 `preview` 与 Blob 媒体元数据）  
> **唯一视觉与交互准绳**：[docs/design/webui/screens/new-03-knowledge-graph.md](../design/webui/screens/new-03-knowledge-graph.md) & [DESIGN.md](../design/webui/DESIGN.md)

---

## 1. 目标与边界

1:1 实现 `new-03` 交互式渐进探索关联图谱（`/graph` 与 `/graph/:entityId`），严格落实方案 B 统一图元、零八边形、高阻尼拖拽解交叉与 **`+` 展开既有节点 100% 位置冻结**：
1. **方案 B 统一 SVG 图元文法（严格 ≤ 6 边）**：
   - `⬡` 正六边形（实体：依 `GraphNode.Visibility` 渲染青绿实框=公开、冰蓝实框=内部/当前焦点、双层同心六边形+度数角标=超级节点）；
   - `⬡⊘` 冷灰虚线空心六边形（零信息哑对象 `[无权查看]` / `opaque:<link_id>`，**绝不显示 `+` 角标，探索硬截断**）；
   - `◇` 菱形（将 `GraphPreviewResp.Edges` 与 `StandaloneClaims` 全部统一画为菱形：`⬡ ──▶ ◇ ──▶ ⬡` 与单实体 `⬡ ──▶ ◇`；青绿实框=已生效/已证实、琥珀虚框=待确认/有争议、暗红虚框=已断开/已证伪）；
   - `◉` 圆形（`GraphPreviewResp.Observations`：青绿圆=文档/网页链接、冰蓝圆=音视频，直接指向对应 `◇` 菱形）；
   - 顶部**可随时关闭/再打开的图元与颜色说明条**；
2. **纯函数可测布局与交互引擎（`web/src/components/graph/layoutEngine.ts`）**：
   - 按跳数由近及远分层（1 环 `◇`，2 环对端 `⬡`，`◉` 落于 `◇` 外侧侧翼）；连线精确截断在多边形轮廓边缘带方向箭头；
   - 拖动中心实体自动向画布开阔区重算扇角并高阻尼收束；跨扇区拖拽分支触发**动态角度重排（Angular Spoke Re-Sorting）**最大限度消除交叉；
   - **`+` / `−` 按需渐进无限探索 + 100% 既有节点冻结**：点击任意非受限 `⬡` 右上角 `+` 调用 `POST /api/v1/entities/preview`（`include_non_active_links: true`）时，**画布上所有已存在节点的 `(x, y)` 坐标 100% 纹丝不动**，新分支经 **24 方向空隙扫描**在最空旷外侧扇区生长；点击 `−` 递归收起子树；
   - 大画布拖拽平移、滚轮缩放、`⊞ 适应全图`、`↺ 恢复初始布局`、状态筛选（`全部`/`已生效`/`待确认`/`已断开`）、跳数切换（`0/1/3/6 跳`）与三态预算/`DELEGATED_TO_NIB`/`409 SNAPSHOT_CONFLICT` 护栏；
3. **右侧 `356px` 固定自适应检视窗（无搬家页签）**：
   - `⬡` 正常实体 -> 摘要 + 「打开词条百科 →」/「在目录管理中查看」；
   - `⬡⊘` 哑对象 -> 仅 `[无权查看]` + `opaque:<link_id>`，零泄漏；
   - `◇` 声明/关系 -> 三栏主谓宾 + 依据列表 + 原位批准/驳回（携带 `side + expected_version + comment`）或单方断开（携带 `reason`）；
   - `◉` 依据 -> 复用 `MediaEvidencePlayer.vue`（文档/网页直链跳转、音视频原位 `Range` 内嵌播放）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/src/components/graph/layoutEngine.ts` & `layoutEngine.spec.ts` | 纯 TS 几何与布局引擎（分层环、轮廓交点、动态角度重排、**24 方向空隙扫描与既有节点 0.00px 冻结断言**）。 |
| `web/src/components/graph/GraphCanvas.vue` & `GraphLegendBar.vue` & `GraphInspectorPane.vue` | SVG 画布、可关闭说明条与右侧自适应检视窗。 |
| `web/src/views/KnowledgeGraphView.vue` & `KnowledgeGraphView.spec.ts` | `/graph` 视图、工具条、三态护栏与完整 Vitest 三层测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `layoutEngine: incremental expand (+) freezes 100% of existing node coordinates`（0.00px 误差）+ `collapseNode (-)` 递归收起；
2. `layoutEngine: angular spoke re-sorting eliminates crossing on cross-sector drag`；
3. `renders Scheme B binary edges, standalone claims as ◇, and ◉ observations with media player`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `budget exceeded, DELEGATED_TO_NIB + revalidate, and 409 SNAPSHOT_CONFLICT alerts work cleanly`；
2. `in-place approve/revoke enforces non-empty comment/reason and expected_version`。

### 3.3 对抗性与安全边缘测试（`KnowledgeGraph.adversarial.spec.ts`）
- **哑对象硬截断无 `+` 按钮、零信息泄漏**；
- **SVG 多边形顶点全部 ≤ 6（零八边形）且右侧无「自由移动」页签**；
- **100 边超级节点折叠与环图展开零死循环**。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
