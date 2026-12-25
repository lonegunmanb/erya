# `erya`（尔雅）WebUI Design System — `DESIGN.md` (v3.0 · Stage 6 + Stage 7 Ontology, Process & Collab HUD)

> **定位**：`erya`（The Machine 的动态本体词典、可溯源证据百科、确定性过程建模与低功耗 Mangle 推理控制台）的唯一视觉与交互设计规范。
> **架构对齐**：100% 精确对齐 [architecture-contract.md](../../architecture-contract.md) §5、[docs/stage6/README.md](../../stage6/README.md)（`032`–`051`）与 [docs/stage7/README.md](../../stage7/README.md)（`052`–`083`）：延续 Stage 6 四大工作区骨架与低可视深海夜航蓝涂装，增量纳入 **5 类 `ObjectKind` 几何图元（严格 ≤6 边）**、**12 类行内原语 Live Preview 胶囊**、**只读 SVG 状态机与四轴静态防呆**、**双时态（`effective_at × known_at`）回放与 `CoverageProof`**、**统一 `erya://<ws_id>/...` URI 复制**、**事件自动建单治理与三态分离**、以及 **CodeMirror 6 实时草稿协同 / 个人委托凭据（全站零 Agent 聊天框/按钮）**。
> **硬边界**：本文档仅用于设计系统与 Stitch 视觉对齐，不涉及任何 `web/` 前端实现代码。

---

## 1. 视觉哲学：夜间低可识别度战术 HUD（Covert Night-Ops Samaritan × Positronick）

融合 **`goncalomb/Samaritan`** 的冷峻几何节律（红色定位三角 `▲`、极简水平分割线、终端式遥测信息流）与 **`Positronick/ui`** 的监视 HUD 组件文法（直角靶框 `┌ ┐ └ ┘`、十字准星、零圆角硬边、单一战术红锚点、`prefers-reduced-motion`），并按 `erya` 高频研判需求重构为**护眼深海夜航蓝低可视涂装（Deep Midnight Navy Low-Vis Night-Ops）**体系：

1. **夜间低可识别度（Low-Vis Stealth Palette）**：深海夜航蓝 / 哑光深岩蓝底面 + 极低对比钢蓝线框，零霓虹发光（Zero Neon Bloom）。平时沉静内敛，仅在**焦点锁定、冲突警告（`CONTESTED`）、证伪（`REFUTED`）、`PRIVATE` 硬封壳 / `VaultFence` 隔离、单方撤回或 `Bot Rollback`** 时以无辉光利落色块显影。
2. **军事级几何辨识（Shape-First Symbology）**：**形状优先于颜色**，且全站多边形严格 **≤ 6 边（最大正六边形，严禁八边形）**，确保小尺寸下毫秒级分辨实体、零信息哑对象、声明、原始依据、Agent、人类 Owner 与目录包。
3. **非细体快速扫读（Sturdy Rapid-Scan Typography）**：严禁 `< 400` 细字重；正文与关键标签 `500 Medium`，标题与徽章 `600–700`，配合等宽数字（`tabular-nums`），面向非程序员业务专家与决策者做到零语法、零晦涩报错。
4. **有向连接与克制动效（Directional Vectors & Disciplined Motion）**：所有关系连线强制携带方向箭头与语义线型；支持图谱节点拖拽与高阻尼再分布，完整支持 `prefers-reduced-motion`。

---

## 2. 色彩系统（Deep Midnight Navy Low-Vis Token Palette）

> 所有主文本与状态徽章前景色均按 **WCAG AA（≥ 4.5:1）** 校准。

### 2.1 基础表面与结构色（Surfaces & Chrome — 护眼深蓝低对比涂装）

| Token | Hex | 用途 | 视觉意图 |
| :--- | :--- | :--- | :--- |
| `--erya-bg-void` | `#0F1722` | 最底层画布 / 图谱背景 / 全局底板 | 深海夜航蓝（Deep Midnight Navy） |
| `--erya-bg-surface` | `#151E2C` | 主工作区卡片 / 左侧目录包树 / 面板底面 | 哑光深岩蓝，低反射 |
| `--erya-bg-elevated` | `#1B2638` | 浮层 / 醒目评论卡 / `Cmd+K` / 抽屉 / Hover 态 | 深海军蓝微抬升，清晰分层 |
| `--erya-bg-inset` | `#121A26` | 回复输入框 / Mangle 规则 / Diff 槽位 / 日志流底 | 凹陷深蓝仪器读数区 |
| `--erya-border-subtle` | `#222F42` | 1px 次级分割线 / 栅格参考线 | 极低可视战术经纬线 |
| `--erya-border-strong` | `#2F3F57` | 面板边界 / 聚焦框 / 表格头底线 | 沉稳哑光深蓝钢线框 |
| `--erya-reticle-corner` | `#5A6F8C` | 四角靶框 `┌ ┐ └ ┘` 默认态 | 柔和钢蓝瞄准刻度 |
| `--erya-text-primary` | `#C2CCD9` | 词条正文 / 实体标题 / 关键数值 | 柔雾浅灰蓝，久读零眩光 |
| `--erya-text-secondary` | `#8C9BAE` | 摘要说明 / 目录路径 / 批注正文 | 中性钢蓝灰 |
| `--erya-text-muted` | `#8394A9` | 不可用项 / 次要时间戳 / 哑对象说明 | 低可视辅助信息（WCAG AA） |

### 2.2 核心战术信号色（Tactical Signal Accents — 极低可视度哑光，无霓虹辉光）

| Token | Hex | 底色 Tint (8%–10%) | 核心语义绑定 |
| :--- | :--- | :--- | :--- |
| `--erya-sig-crimson` | `#9E3E42` | `rgba(158, 62, 66, 0.10)` | **Samaritan 核心锚点 `▲`**、`REFUTED`、`PRIVATE` 硬封闭包 / `VaultFence` 权限隔离、`PeerLink` `REJECTED`/`REVOKED` 单方撤回、`Bot Rollback`、`erya.gap` |
| `--erya-sig-amber` | `#9A7838` | `rgba(154, 120, 56, 0.10)` | `CONTESTED`、`REVIEW_REQUIRED`、**`PeerLink` `PENDING_TARGET`（新建或修改重审待对方握手）**、未解决行内批注左杠 |
| `--erya-sig-steel-sage` | `#427562` | `rgba(66, 117, 98, 0.10)` | `SUPPORTED`、`AUTOPILOT`、**`PeerLink` `ACTIVE`（含 `auto_accepted`）**、`Approve` 批准、`PUBLIC` 公开、`erya.heartbeat` 心跳点 |
| `--erya-sig-tactical-ice` | `#4D7396` | `rgba(77, 115, 150, 0.10)` | 主动选中焦点、`INTERNAL`（单向向下内部包）、`imports` 显式引入包、`@case` 专案描图纸、自由搬家预演、人类 `User` / Owner 标记 |
| `--erya-sig-agent-cyan` | `#3B8EA5` | `rgba(59, 142, 165, 0.12)` | **Stage 7 受托 Agent 被动协同脉冲色**（克制低亮零霓虹）：仅用于外部 Agent 经 MCP 打补丁时的编辑器行号边栏标签（`▲ claude · rev 15`）与被改胶囊/SVG 状态机节点短暂高亮 |
| `--erya-sig-slate-neutral` | `#64748B` | `rgba(100, 116, 139, 0.10)` | `UNKNOWN`、`READ_ONLY`、**零信息哑对象（`OpaqueStub` / `[REDACTED]`）**、Schema 依赖边 |
| `--erya-sig-ash-withdrawn` | `#5C697A` | `rgba(92, 105, 122, 0.08)` | `WITHDRAWN`（历史已撤回/墓碑，叠加中划线） |

---

## 3. 字体与排版规范（Rapid-Scan Typography）

> **铁律**：禁止 `< 400` 细字重；正文与关键标签 `500 Medium`，标题与徽章 `600–700`。

| 角色 | 字体族（Font Stack） | 字号 / 行高 | 字重 | 特征与场景 |
| :--- | :--- | :--- | :--- | :--- |
| **Display / 战术标头** | `Chakra Petch`, `Space Grotesk`, `Noto Sans SC`, sans-serif | `20px–24px` / `1.25` | `700 Bold` | 页面标题、词条实体名、模块编号（英文字母字距 `0.04em`） |
| **Section / 区块标题** | `IBM Plex Sans`, `Noto Sans SC`, sans-serif | `14px–16px` / `1.35` | `600 SemiBold` | 面板标题、更改请求标题、侧栏分组 |
| **Body / 维基正文与批注** | `IBM Plex Sans`, `Noto Sans SC`, sans-serif | `14px` / `1.6` | `500 Medium` | 词条叙述、原始依据摘录、人类批注理由 |
| **Tactical Mono / 遥测数据** | `JetBrains Mono`, `IBM Plex Mono`, `Noto Sans SC`, monospace | `12px–13px` / `1.45` | `500–600` | 目录路径、`entity_id`、`opaque:<link_id>`、`BatchID`、`cursor`、跳数/预算计数、`as-of` 序号，强制 `tabular-nums` |
| **Micro Tag / 状态徽章** | `JetBrains Mono`, `Chakra Petch`, monospace | `11px` / `1.2` | `700 Bold` | 枚举徽章（`SUPPORTED`、`PENDING_TARGET`、`PUBLIC`、`[BOT]`），字距 `0.05em` |

---

## 4. 几何对象符号体系（Object Shape Taxonomy）

> **边数铁律**：全站多边形严格 **≤ 6 边（最大正六边形）**，严禁八边形或切角八边形。

| `erya` 领域对象 | 专属几何形状 | 线框与填充规则 | Stage 6 契约绑定说明 |
| :--- | :--- | :--- | :--- |
| **Entity（持久实体 · `object_kind: entity`）** | **正六边形（Hexagon）** `⬡` | `2px` 实线边框；超级节点双层同心六边形 + 总度数标牌；开启 `auto_accept_links` 附 `⇄` 角标（把 `⚡` 专属让给事件） | `EntityMeta{entity_id, object_kind: "entity", owner_space_path, visibility, auto_accept_links}`（`032`/`052`） |
| **Event（领域发生体事件 · `object_kind: event`）** | **闪电 `⚡` + 硬边事件卡 / 燕尾旗形（≤5 边）** | 醒目闪电主符号 `⚡` + 发生时间标；参照 UML Event / BPMN 触发事件符号，一眼区分持久实体 `⬡` 与瞬间发生体 | 带多候选 `effective_at` Claim、角色 `role/3`、消歧关系（`SAME_AS`/`DISTINCT_FROM`）与 `part_of` 归属（`052`/`054`/`056`） |
| **Type（类型定义 · `object_kind: type`）** | **UML 隔舱类框（Compartmented Class Box，4 边）** · 微标 `⊞` | 参照 UML 类图：顶部深色 Header 栏标 `«type» 类型名` + 水平分隔线 + 属性/角色摘要栏（小尺寸内联/筛选器用 `⊞`） | `instance_of` / `subtype_of` / `is_a` 类型层级定义，写读双侧隔离防 2-hop 扇出爆炸（`052`/`053`） |
| **Process Definition（过程定义 · `object_kind: process_definition`）** | **双竖壁蓝图框（4 边）** `▣` | 参照 UML Subprocess：双竖边硬框 + 顶栏 `«process»` 与迷你流程符号 `○→◎`，明确区分“模板定义”与“运行实例” | 绑定不可变 `SemanticManifest`、含 `[[state]]`/`[[transition]]`/`[[spawn]]` 与只读 SVG 状态机（`054`/`059`/`071`/`076`） |
| **Process Instance（过程实例 · `object_kind: process_instance`）** | **状态进度实例卡（4 边）** `▤` | 左侧 `3px` 状态色条 + 参照 UML 对象图的**下划线实例名** + 右上角锁定版本标（`@v1`）+ 底部当前状态徽章；`NEEDS_VERIFICATION` 叠加琥珀顶边 | 绑定 `process_def@vN`、多维度状态、双时态回放（`effective_at × known_at`）与 `SpawnRecord` 溯源（`055`/`056`/`081`） |
| **Opaque Stub（零信息哑对象）** | **虚线空心六边形** `⬡⊘` | `1.5px` 冷灰虚线六边形 + 中央 `⊘`，仅展示 `[REDACTED]` / `哑对象（无权查看）` 与不透明句柄 `opaque:<link_id>` | `opaque: true, label: "[REDACTED]"`，`entity_kind`/`visible_spaces`/`total_degree` 全清零；BFS 在此截断、Mangle 零加载其外部事实（`033`/`034`） |
| **Claim（声明 / 推导事实）** | **菱形（Diamond）** `◇` | `1.5px` 菱形框，内部随五态变化 | 承载关系断言与 Mangle 推导结论 |
| **Observation（原始依据）** | **实心/双环圆（Circle）** `◉` | 独立根为实心圆；同根转述附堆叠圆弧（`×3 折叠`）；支持 PDF/视频/录音/Office/链接凭证 | 不可变事实底账 |
| **ScopedMention（语境提及）** | **圆端胶囊 / 尖括号** `⟨ ⟩` | 简洁胶囊或双尖括号，低饱和冰蓝细框 | 实体别名/未消歧提及 |
| **Package / Directory（目录包）** | **直角方框（Square Node）** `□` | `PUBLIC` 实线青绿框；`INTERNAL` 实线钢蓝框（默认）；**`PRIVATE` 硬封闭壳 / `VaultFence` 权限隔离**：**双壁实线方框 + 左侧红竖杠 + 锁标** | `SpaceNode{package_visibility, default_object_visibility, imports, vault_fence, explicit_mode}`（`032`） |
| **`@case-xxx`（专案描图纸）** | **虚线靶框** `┌┄┐` | `1.5px` 战术冰蓝虚线边框 + 四角 L 型角标 | 临时叠加推理视图 |
| **Agent / `[Bot]` 主体** | **实心正三角（Samaritan）** `▲` | 锐角三角（正常冷钢灰，异常/回退态战术红）+ `[BOT]` 标签 | 与人类主体一眼区分 |
| **Human `User` / Owner 主体** | **实心正方标** `■` | 4 边实心直角方块 + 用户名（持 `PermGovern` 标 `Owner`） | 目录 Owner 直写与 PR / Peering / Move 审批专属标识（`033`） |
| **Change Request（更改请求 / PR）** | **平行四边形标** `▱` | 左侧 `3px` 琥珀平行四边形指示条 + 直角卡片（4 边） | 覆盖非 Owner 成员修改提案、Agent 提交与 `PeerLink` 跨目录握手单 |
| **Term / Rule（本体概念与规则）** | **梯形/书脊块** `⏢` | 左侧双竖线标尺 + 来源包路径 + 对象可见性标 | 仅来自本目录 + 显式 `imports` 包（`032`/`034`） |

---

## 5. 有向连线与关系文法（Directional Edge Grammar — Stage 6 `PeerLink` 五态）

| 关系类型 | 起点 → 终点 | 线型与线宽 | 箭头与状态标签 | Stage 6 状态机行为（`033`/`036`/`037`） |
| :--- | :--- | :--- | :--- | :--- |
| **证据引用（`CitesObsIDs`）** | `Observation ──▶ Claim` | `1.5px` 实线（`#5A6F8C`） | 锐角实心三角箭头 | 选中 `Claim` 时沿线向结论流动脉冲 |
| **Mangle 规则推导** | `Claim ──▶ Derived Claim` | `2px` 正交战术连线（`#4D7396`） | 空心双阶箭头 `▷` | 仅由本目录 + 显式 `imports` 规则触发（防隐式规则污染） |
| **`PeerLink` · `PENDING_SOURCE`（待源目录确认）** | `Source ┄┄▶ Target`（跨包） | `2px` 琥珀等距虚线（`5px 4px`） | 空心三角箭头 + `⏳ 待源目录确认 · v{N}` | 非管理员成员提议跨目录关联时进入此态，**即使目标开启 `auto_accept_links` 也绝不可跳过源目录管理员审批（`CE-07`）**，不参与推理 |
| **`PeerLink` · `PENDING_TARGET`（待目标目录确认）** | `Source ┄┄▶ Target`（跨包） | `2px` 琥珀等距虚线（`5px 4px`） | 空心三角箭头 + `⏳ 待目标目录确认 · v{N}`（修改重审标 `修改待重审`） | 源端通过（或由源管理员直提）且目标未开自动接收时进入此态；**不参与推理**，审批必须绑定 `side + expected_version` |
| **`PeerLink` · `ACTIVE`（已生效）** | `Source ──▶ Target`（跨包） | `2px` 军用青绿/冰蓝实线 | 实心双人字箭头 `>>` + `关系名 · v{N}`（`auto_accepted` 附 `⇄`） | 参与 `POST /api/v1/eval` 默认 3 跳（`0..6`）有界事实拉取 |
| **`PeerLink` · `REJECTED`（已驳回）** | `Source ┄✕┄▶ Target` | `1.5px` 暗红点虚线 | 中段 `✕` + `已驳回` | 任一端人类管理员填写必填 `comment` 驳回，保留审计记录 |
| **`PeerLink` · `REVOKED`（单方断开 · 不可逆）** | `Source ──✕──▶ Target` | `1.5px` 战术红虚线（`#9E3E42`） | 中段 `✕` 切断标 + `已单方断开` | 任一端人类管理员填写必填 `reason` 即刻断开，**不可直接恢复（须重新发起申请）**，预览态标红下游影响 |
| **本地边 → 受限对象（`OpaqueStub`）** | `Local ──▶ ⬡⊘ [无权查看]` | `1.5px` 实线渐淡至冷灰 | 实心箭头指向虚线空心六边形 | 保留本地边，**探索与推理在此硬截断（绝不继续外跳）** |
| **自由搬家预演（`MoveEntity`）** | `FromSpace ┄┄▶ ToSpace` | `2px` 战术冰蓝导向弧线 | 单向箭头 + 影响预演标 | 支持任意目录间自由移动（须双边目录管理员权限），搬后自动跟随迁移关联外部关系与 `EntityFactIndex` |

---

## 6. 核心业务语义徽章与文案契约（Stage 6 `032`–`039` Exact Alignment）

> **人话文案红线**：下表左列为后端契约字段名；**主界面按钮、标签、弹窗提示必须使用中间列的大白话中文**，严禁把裸英文枚举或 API 路径（如 `PeerLink`、`PermGovern`、`UNION_EVAL`、`POST /api/v1/...`）直接暴露给非程序员业务用户（仅限底部事件流或开发者 Tooltip）。

### 6.1 认识论五态（`EpistemicStatus`）

| 状态值 | 几何前缀 | 文本/边框色 | 背景色 | 视觉附加特征 |
| :--- | :---: | :--- | :--- | :--- |
| **`SUPPORTED`** | `◆` 实心菱 | `#6EC29E` / `#427562` | `rgba(66,117,98,0.12)` | 稳态，右侧可附独立源计数（如 `2 独立源`） |
| **`REFUTED`** | `❖` 实心红叉菱 | `#D9787A` / `#9E3E42` | `rgba(158,62,66,0.12)` | 哑光战术红 |
| **`CONTESTED`** | `⬖` 半裂菱 | `#D9B266` / `#9A7838` | `rgba(154,120,56,0.12)` | 琥珀警告色，附正反独立源比值（如 `1 VS 1`） |
| **`UNKNOWN`** | `◇` 空心菱 | `#94A3B8` / `#64748B` | `rgba(100,116,139,0.10)` | 低调冷灰，虚线边框 |
| **`WITHDRAWN`** | `⊘` 撤回墓碑 | `#8394A9` / `#5C697A` | `rgba(92,105,122,0.08)` | 删除线，保留审计可追溯性 |

### 6.2 目录双可见性、包依赖、写门禁与推理预算标识

| Stage 6 字段 / 规则 | WebUI 标准文案与徽章 | 关键规则 |
| :--- | :--- | :--- |
| `package_visibility` | **`包可见性：公开 / 向下内部 / 封闭私有`** | `PRIVATE` 为硬封闭壳，压平内部所有对象为 `PRIVATE` |
| `default_object_visibility` | **`默认对象可见性：公开 / 向下内部 / 封闭私有`** | 目录内新建对象缺省继承值（默认 `INTERNAL`） |
| `imports []PackageImport` | **`[⏢ 引入外部词表 · N 个]`** | 显式声明外部词表与规则，须区分模式 `ONTOLOGY_AND_RULES`（仅引词表规则）与 `ONTOLOGY_RULES_AND_FACTS`（同时引入可见事实）；支持清空 `[]` 与 `predicate_aliases` 化解 `409 PREDICATE_CONFLICT` |
| `vault_fence` | **`[🔒 私有隔离]`**（红双竖线树干） | 切断上级目录权限继承；`最终可读 = 目录读权限（含隔离） ∩ 有效包可见性` |
| `auto_accept_links` | **`[⇄ 自动同意外部关联]`** | 开启后**仅免目标目录审批（跳过 `PENDING_TARGET`）**，绝不跳过非管理员发起时的源目录审批（`PENDING_SOURCE`，`CE-07`） |
| `PeerLink` 五态 | **`待源目录确认` / `待目标目录确认` / `已生效` / `已驳回` / `已单方断开`** | 新建/修改必须绑定 `evidence_origin_space + evidence_claim_id`；审批必须绑定 `side + expected_version`；断开不可逆 |
| `MoveEntity` | **`移动实体`** | 废除 `DEMOTION_FORBIDDEN`；需同时持有原目录与目标目录管理权限；自动更新关联外部关系与 `EntityFactIndex` |
| `OpaqueStub` | **`[⬡⊘ 无权查看]`**（开发者句柄 `opaque:<link_id>`） | 零实体 ID、零名称、零属性、零度数、零路径；直接访问无权词条 URL 返回通用 `404`（词条不存在或无权查看）而非受限占位符 |
| `POST /api/v1/eval` 预算与三态 | **`推演范围：以词条为中心 / 本目录 · 0–6 跳（默认 3 跳）· 上限 2000 事实 / 256 实体 / 1024 边 / 5 秒`** | 请求字段为 `budget.max_hops`；返回三态 `COMPLETE` / `INCOMPLETE_BUDGET_EXCEEDED`（须显式警示不完整，严禁当无冲突）/ `DELEGATED_TO_NIB`（异步完成后走 `/api/v1/eval/revalidate` 重验） |
| `EvaluateV2WriteGate` & `NeedsReeval` | **管理员直发（`200`） vs 提交待审（`202`）** | 由服务端 `EnableV2WriteGate` 强制控制；写入差分超预算时仍可靠落账并返回 `needs_reeval: true`，前端提示「内容已保存，推演结论正在刷新」 |

### 6.3 后端 REST 端点与 WebUI 模块映射表（对齐切片 `037`）

| REST 端点（`/api/v1/...`） | 对应 WebUI 界面与交互入口 |
| :--- | :--- |
| `GET /catalog` | 全局目录树、实体元数据、跨目录边加载 |
| `POST /spaces`, `PUT /spaces/mode`, `PUT /spaces/vault-fence`, `PUT /spaces/grants`, `PUT /agents/ceilings` | `new-04` 目录管理与成员权限控制台（仅人类管理员可操作） |
| `PUT /spaces/visibility`, `PUT /spaces/imports` | `new-04` & `new-02` 共享「⚙ 目录设置」组件（支持 `ONTOLOGY_AND_RULES`/`ONTOLOGY_RULES_AND_FACTS`、`predicate_aliases` 与清空 `[]`） |
| `POST /spaces/mutations`（服务端主导 v2 写门禁） | `new-01` 词条全篇修订编辑器（管理员直发 `200` / 非管理员入队待审 `202` / 支持 `needs_reeval` 提示） |
| `POST /spaces/pending/{pendingID}/review`（仅人类管理员） | `new-02` 与 `new-01 [待审核]` 统一审批（必填 `comment`） |
| `POST /spaces/rollback-bot` | `new-02` `▲ 故障 Bot 批量回退` 子页签 |
| `POST /links`, `POST /links/{id}/modify`, `POST /links/{id}/review`, `POST /links/{id}/revoke` | `new-01` 编辑器跨目录关联、`new-03` 图谱原位审批/断开、`new-02` 双边审批（绑定 `side`、`expected_version` 与 `evidence_origin_space`/`evidence_claim_id`） |
| `POST /entities/move` | `new-04` 文件管理器单选/多选移动（多选逐项提交并汇报部分失败） |
| `POST /eval`, `POST /eval/revalidate` | `new-01` & `new-03` 有界跨目录推演（`ROOTS`/`DIRECTORY`、`budget.max_hops`、三态结果、异步重验与 `409 SNAPSHOT_CONFLICT` 处理） |
| `POST /spaces/query`（仅单目录 `EVAL_SNAPSHOT` / `REVISION_DIFF` / `REPLAY_RULE`） | `new-01` 单目录历史版本回看与修订历史双栏 Diff |
| `POST /entities/preview`（含 `OpaqueStub`） | `new-03` 知识图谱画布（`<5ms` 邻域快览、超节点折叠、受限截断） |
| `GET /search`, `GET /events/{poll,stream}`, `GET /ws` | 顶栏 `⌘K` 安全裁剪检索与底部可折叠 `/api/v1/ws` 实时事件流 |

---

## 7. 布局骨架、顶栏四大核心工作区与核心交互文法

1. **硬边零圆角骨架 & 零悬浮遮挡右侧固定检视窗**：容器圆角严格 `0px`（仅 `ScopedMention` 胶囊与 `Observation` 圆点用圆弧），选中态叠加 **`8px × 8px` 四角靶框 `┌ ┐ └ ┘`** 与 Samaritan 红三角 `▲`。所有实体预览、关系溯源、原始依据（含文件直链与内嵌音视频播放器）、批量移动影响预演、目录归档确认均统一收口在**右侧固定检视窗**内原位展开，严禁叠加遮挡正文的侧滑悬浮窗。
   - **顶栏（`44px`）**：`▲ ERYA // 尔雅`、`⌘K` 全局检索浮层触发槽、**精简统一四大核心工作区**：
     1. **`词条百科` (`new-01`)**：维基百科式一体化页签（`阅读 | ✎ 编辑 | 待审核 (N) | 历史 (M)`）+ FlaggedRevs 顶部待审/个人草稿提示条 + 单目录历史回看与有界跨目录推演（`POST /api/v1/eval`，支持 `ROOTS`/`DIRECTORY` 与 `budget.max_hops: 0..6`）。阅读态回归连续自然百科正文（不人为切块加卡片框），由正文 `H2` 二级标题自动解析左侧「词条目录」，作者照常引用私有实体/材料、无权读者在原句中自动动态脱敏为 `⬡⊘ [无权查看]` 与 `[⊘ 受限依据]`；点实体、点关系、点 `[1]` 依据全在右侧三合一固定检视窗原位切换（文档/链接直链跳转、音视频内嵌播放器）。
     2. **`审查与待办` (`new-02`)**：统一维护者收件箱（可清空的 `目录 × / 词条 ×` 范围筛选，与 `new-01` 的 `[待审核]` 页签 1:1 复用同一组件）：集中处理跨目录连入握手（标题按「主体 + 动作 + 客体」主谓宾表述，右侧固定显示「主体 (谁) / 关系动作 / 客体 (对谁)」三栏确认 + 对方附带 `OBS` 原位核验）、内容 PR、个人草稿箱、不可逆单方撤回记录、`▲ 故障 Bot 批量回退` 与目录包设置。
     3. **`关联图谱` (`new-03`)**：**方案 B 全图元统一文法**（实体 `⬡` 绿框=公开 / 蓝框=内部与当前焦点 / 灰虚=哑对象；全部实体间关系与单实体独立声明/传闻统一画为 `◇` 菱形；`◉ OBS` 绿圆=文档/链接直链、蓝圆=音视频内嵌播放，直接指向对应 `◇` 菱形），画布上方配**可随时关闭/再打开的图元与颜色说明条**；拖拽任意节点采用**按跳数由近及远 + 按复杂度加权平面扇区 + 动态角度重排**（拖到边角自动向开阔画布展开扇面，拖跨分支时整条分支跟随转向解交叉）；实体右上角提供 **`+` / `−` 渐进式无限按需展开**（现有图元纹丝不动，新子图在最空旷外侧扇区生长，支持无限平移与滚轮缩放）。
     4. **`目录管理` (`new-04`)**：类文件管理器式树形目录与成员权限控制台——左侧活跃目录树保持干净（每个目录均为**活的拖放目标**），左下角常驻固定入口 **`🗑 归档回收站 (N)`**（同时也是拖放归档目标）；右侧按目录提供 **`⬡ 实体列表` / `◇ 声明与关系` / `■ 人类用户权限`（标明直授/继承/被 `VaultFence` 截断）/ `▲ Agent 身份与上限` / `⚙ 目录包与 imports`** 五页签；实体支持 **`Ctrl+点击` 多选、`Shift+点击` 范围连选、`Ctrl+X` 剪切、`Ctrl+V` 粘贴、单选或批量拖拽至左侧目录移动（或拖至回收站归档）**（移动前在右侧原位校验双边 `PermGovern` Owner 权限、跨目录边重锚定与私有包 `[REDACTED]` 退化预警）；支持 **`🗑 删除目录（归档停用）`**（非空目录强提醒下级目录/实体/Claim/跨目录边波及并需输入路径确认）与实体单/批量归档。点开左下角 **`🗑 归档回收站`** 可按 `全部 / ⊘ □ 已归档目录 / ⊘ ⬡ 已归档实体 / ⊘ ◇ 已撤回声明` 检索筛选与 `Ctrl/Shift` 批量恢复：原父目录仍活跃时一键恢复至原路径（或改放新目录）；**原父目录也已归档时**自动提供「仅恢复该实体并指定活跃新目录」或「连同原目录一并恢复」两选项；守住账本两条红线——**跨目录 `PeerLink` 绝不静默复活**（须重新发起双方握手），且**故意不提供「清空回收站 / 物理粉碎」**以永久保障 `AS-OF` 历史追溯。
   - **2 个全局壳层浮层（不单开独立路由页）**：顶栏 `⌘K` 安全裁剪全局检索弹窗 + 底部默认收起（`34px`）可展开（`176px`）的 `/api/v1/ws` 实时认知事件流控制台。
2. **原生 Markdown 全文语境修订编辑器（`new-01` `[✎ 编辑]`）**：
   - 严格参照三栏全文语境修订布局（左侧带 `~`/`+`/`−` 差异点的 `H2` 目录大纲 + 中栏连续全文红线与醒目 PR 批注线程 + 右栏变更定位与原位依据核验），支持 `[全文语境修订 | 集中审查变更 | 最终成稿预览]` 同屏切换。
   - **原生支持 Markdown 编辑**（直接输入 `## 标题`、`**加粗**`、`- 列表`、回车分段，支持一键切换 Markdown 源码），彻底移除冗余的「+ 插入新段」与独立「+ ◇ 插入/修改关系」按钮。
   - **`+ ⬡ 插入对象` 一步三段原地浮层（默认收起）**：正文输入 `@` 时光标旁显示轻提示「按 `Tab` 开始搜索」，键入关键词后按 **`Tab`** 自动带词弹出搜索（防普通 `@` 误触发）→ ① 跨目录可见对象分组选择（无权/私有静默隐藏）→ ② 强制二选一「**仅在文中提及**（正文展示可跳转实体胶囊，**无 `✎` 图标、零存储关系**）」vs「**建立关联关系**（带 `✎` 可编辑，词典严格限定为本目录 + 显式 `imports` 包）」→ ③ 借鉴 Wikipedia VisualEditor 的三路径 `OBS` 附加（复用本页已有依据 / 上传 PDF·视频·录音·Office / 粘贴链接）。

---

## 8. 战术动态效果规范（Tactical Motion System）

> 所有动效遵循**快进快出、短促精密、零弹跳**原则，且完整响应 `@media (prefers-reduced-motion: reduce)`。

| 动效名称 | 触发场景 | 缓动与时长 | 表现形式 |
| :--- | :--- | :--- | :--- |
| **Reticle Lock（靶框锁定）** | 选中或拖拽目录、词条、更改请求、图谱节点 | `140ms cubic-bezier(0.2, 0, 0, 1)` | 四角 `┌ ┐ └ ┘` 从外扩 `4px` 瞬间收束锁定目标边缘 |
| **Force Redistribute（拖拽后再分布）** | 图谱节点拖拽释放至新坐标 | `320ms–480ms` 高阻尼收束 | 目标节点定锚后，邻接节点平滑滑移避障并理顺有向边 |
| **Samaritan Pulse（三角脉冲）** | 当前激活焦点 / 新握手待审 / 实时流在线 | `2.4s ease-in-out infinite`（`0.55 → 1.0`） | 红色定位三角 `▲` 低幅平稳呼吸 |
| **Vector Flow（有向线流）** | 悬停证据链、`PENDING_TARGET` 待握手边、自由搬家预演 | `1.6s linear infinite` | 有向虚线沿箭头方向匀速漂移 |
| **Telemetry Tick（遥测入帧）** | `/api/v1/ws` 收到新 `erya.event` | `180ms ease-out` | 新事件从顶部滑入并闪过 `300ms` 左侧竖条高亮后回稳 |
| **Blast Radius Ripple（撤回波及）** | 单方撤回 `PeerLink`、模拟 `Retract` 或勾选 `Bot Rollback` | `220ms ease-out` | 受波及下游节点与边沿依赖方向切换为红虚线警示态 |
| **Agent Collab Pulse（受托协同入帧）** | 外部 MCP Agent 通过 `/deltas` 或 `/patch` 修改草稿 | `260ms ease-out`（停留 `1.8s` 后柔和消退） | 编辑区对应行号左侧闪现战术青边栏标签（`▲ claude · rev 15`），同步轻高亮被改胶囊与上方只读 SVG 状态机对应节点/边 |

---

## 9. Stage 7 增量视觉与交互契约（`052`–`083`）

> **铁律延续**：不新增顶栏第 5 个工作区，严格保留 `词条百科 / 审查与待办 / 关联图谱 / 目录管理` 四大工作区；**全站严禁内嵌任何 Agent 聊天框、提示词输入框或 AI 触发按钮**；只读状态机**严禁提供图形化拖拽建节点/连线编辑**。

### 9.1 12 类行内原语交互胶囊规范（`new-01` Live Preview 与阅读态同构）

编辑态采用 **CodeMirror 6 `@codemirror/collab` + Live Preview（Obsidian 风格实时渲染）**，底层文档唯一保持为纯扩展 Markdown（UTF-16 坐标），顶部提供一键「渲染视图 / 源码视图」切换。

| 原语类别 | 覆盖语法 | 胶囊视觉特征（深海夜航蓝低可视体系） | 交互与安全边界 |
| :--- | :--- | :--- | :--- |
| **基础 4 原语** | `entity` / `rel` / `claim` / `obs` | 沿用 v2.0 胶囊配色与几何前缀（`⬡` / `◇` / `◉`） | 受限目标统一渲染为锁定态 `[REDACTED]` 胶囊，双击不可展开 |
| **结构元数据（4 类）** | `type_meta` / `prop` / `process_meta` / `process_bind` | 低饱和钢蓝细框紧凑徽标；`process_bind` 右侧附锁定版本号（如 `@v1`） | 保持低调不抢正文层级 |
| **角色声明（`role`）** | `[[role:<name>-><type_id>\|<label>]]` | 冰蓝左标 + `角色名 → 类型` 双段胶囊 | 单击触发 `capsule-focus` 上报 Awareness |
| **状态节点（`state`）** | `[[state:<id>(*initial\|*terminal)?\|<label>]]` | 普通态钢蓝框；**`*initial` 前置实心入箭头 `▸`**；**`*terminal` 附双环终态标 `◎`** | 与上方只读 SVG 状态机双向高亮联动 |
| **状态迁移（`transition`）** | `[[transition:<id>(<from>-><to>)@on:...(#match:...)?(#guard:...)?\|<label>]]` | 紧凑展示 `from → to · @on · #guard` 摘要 | 双击原地展开原始 `[[...]]` 文本，光标移出自动重折 |
| **自动建单（`spawn`）** | `[[spawn:<rule_id>@on:<event_type>#key:...(#guard:...)?(#init:...)?\|<label>]]` | 琥珀/青绿双色微标 `⚡ 触发建单`，展示 `@on · #key → #init` | 独立于迁移，静态防循环依赖报错时保持展开态 |
| **豁免与报错规则** | 代码围栏（```` ``` ````）与行内代码（`` `...` ``）内；或语法报错未闭合原语 | 代码区内**严禁渲染为胶囊**（保持等宽代码原样展示）；报错原语保持源码展开态 + 红/琥珀波浪下划线 | 确保人类所见与后端 AST 四条件门禁 100% 一致 |

### 9.2 新增连线文法（`new-03` 关联图谱 v3.0）

| 关系类型 | 起点 → 终点 | 线型与线宽 | 视觉与交互规则 |
| :--- | :--- | :--- | :--- |
| **Schema 依赖（`instance_of` / `subtype_of` / `process_bind`）** | `Instance/Sub ┄┄▶ Type/Def` | `1px` 冷灰细虚线（`3px 3px`） | 默认可一键折叠隐藏，按第二阶段按需加载，严禁在图谱中沿类型反向扩散无关实例 |
| **事件归属（`part_of`）** | `⚡ Event ┄·┄▶ ▤ Process` | `1.5px` 冰蓝点划线 | 标注所属过程视角名称（支持同一事件归属多视角） |
| **事件消歧（`SAME_AS` / `POSSIBLY_SAME` / `DISTINCT_FROM`）** | `⚡ E1 ◀┄┄▶ ⚡ E2` | `1.5px` 双向虚线（绿/琥珀/红） | 附带依据计数与「合并/拆分影响实例」预览 |

### 9.3 新增业务语义徽章与文案契约（全大白话中文）

| Stage 7 后端契约 | WebUI 标准文案与视觉 | 出现位置 |
| :--- | :--- | :--- |
| 守卫四值结果 | **`成立`（青绿）/ `不成立`（冷灰）/ `待定 · 信息不足`（琥珀虚框）/ `有争议 · 已挂起`（琥珀实框）** | `new-01` 过程实例回放、右侧检查器 |
| `CoverageProof` 未满足 | **`⚠ 无法断言未发生：窗口未结束 / 数据源滞后 / 权限不完整 / 查询已截断`** | `new-01` 双时态回放结果条 |
| `SpawnBasisStatus: NEEDS_VERIFICATION` | **`⚠ 建单依据待核实（已暂停自动推进）`**（琥珀顶条，保留人工报价/议价上下文） | `new-01` 过程实例顶部态势带 |
| `409 SPAWN_PROPOSAL_DRIFTED` | **`⚠ 审批目标已变化（原预览：新建 P1 → 当前将：推进 P2），请重新确认`** | `new-02` 审阅检视窗批准按钮上方 |
| `410 HISTORY_PRUNED` | **「协同历史已滚动：基准 / 本地未确认 / 服务端最新」三方合并恢复面板** | `new-01` `[✎ 编辑]` 顶部内嵌恢复面板 |
| `409 STALE_DRAFT_REVISION` | **「草稿已有更新版本（v12 → v13），请核对最新差异后再发布」** | `new-01` `[✎ 编辑]` 发布确认条 |
| 统一 URI 寻址（`display_uri`） | 标题区面包屑右侧 **`🔗 复制规范链接`**（悬停显示 `erya://<ws_id>/objects/<slug>~<id>`）+ `导出 JSON-LD` | `new-01` 词条标题区 |
| 个人委托凭据管理（`063`） | 顶栏右上角用户菜单 **`🔑 我的委托凭据`** 抽屉（签发限定单草稿/目录、分离 `只读/可写/可发布` 权限、有效期、一键吊销） | 全局顶栏用户菜单抽屉（不单开顶栏大页签） |
| 新建词条（5 类 `ObjectKind`） | 顶栏常驻 **`+ 新建`** 弹窗（5 选 1 卡片：`⬡ 实体` / `⚡ 事件` / `⊞ 类型定义` / `▣ 过程定义` / `▤ 过程实例`，创建后种类不可变；按种类动态展开专属配置，创建即进入私有草稿；底部引导用 `@ + Tab` 或图谱建立关联关系） | 全局顶栏 `+ 新建` 与 `new-04`「在此目录新建」 |
| 图谱近实时待审叠加层（全入口统一） | 顶部 **`[✓] 叠加待审变更 (N)`** 开关：凡经 **REST API / CLI / MCP / WebUI** 任一入口触发的待审新增条目（琥珀虚线框 + `+ 待审`）、待审关联（流动琥珀虚线 `◇`）或待审软删除（红虚线框 + 删除线 + `⊘ 待归档`），均经 `/api/v1/ws` 近实时叠加显影（既有节点 `0.00px` 冻结、空旷扇区零重叠落位）并支持右侧原位批准/驳回及 **`↗ 打开待审词条全文`** **整屏路由切换进入 `new-01` 词条百科工作区**（`/wiki/pending/{pending_id}`，**严禁使用悬浮弹窗遮挡**；顶栏导航高亮切换至「词条百科」，三栏 TOC + 完整无框正文/Markdown 胶囊/只读状态机 + PR 行内批注 + 右侧固定检视窗，顶部挂 FlaggedRevs 审阅条与「← 返回关联图谱」保留原图谱视口）；直发生效变更实时以实线刷新；**严禁虚线待审态进入推演真值，且严格按权限裁剪（无权返回通用 `404`）** | `new-03` 关联图谱画布与右侧检视窗、整屏路由联动 `new-01` |
