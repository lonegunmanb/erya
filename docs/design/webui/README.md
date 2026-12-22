# `erya`（尔雅）WebUI 设计交付总览（v2.0 · 4 大核心工作区 + 2 个全局浮层定稿）

> **设计状态**：已完成用户逐页体验拍板，与 [architecture-contract.md](../../architecture-contract.md) §5 及 [docs/stage6/README.md](../../stage6/README.md)（切片 `032`–`039`）100% 精确对齐。
> **硬门禁声明**：本目录（`docs/design/webui/`）仅包含设计系统、交互规格与 Stitch 画布定稿快照；**严禁在用户正式授权启动前端开发前创建或修改 `web/` 目录**。
> **Google Stitch 在线画布**：[erya (尔雅) Tactical WebUI (`projects/3020236150133705290`)](https://stitch.google.com/projects/3020236150133705290)

---

## 1. 正式定稿页面清单（`new-01` ~ `new-04` · 唯一研发准绳）

全部 4 个核心工作区共享统一的 **44px 顶栏导航（`词条百科` | `审查与待办` | `关联图谱` | `目录管理`）**、**2 个全局壳层浮层（`⌘K` 权限裁剪检索弹窗 + 底部可折叠 `/api/v1/ws` 实时认知事件流）**，以及**零悬浮遮挡的右侧固定检视窗**。

| 编号 | 顶栏工作区 | 页面名称 | 详细设计规格文档 | 本地交互原型（1440×960） | Stitch 画布节点（`y=2500` 新排） |
| :---: | :---: | :--- | :--- | :--- | :--- |
| **`new-01`** | **词条百科** | 维基词条一体化工作区 | [new-01-wiki-workspace.md](./screens/new-01-wiki-workspace.md) | [new-01-wiki-workspace.html](./screens/new-01-wiki-workspace.html) | [打开画布](https://stitch.google.com/projects/3020236150133705290?node-id=node_6480234737570102904) |
| **`new-02`** | **审查与待办** | 统一审查与待办收件箱 | [new-02-review-inbox.md](./screens/new-02-review-inbox.md) | [new-02-review-inbox.html](./screens/new-02-review-inbox.html) | [打开画布](https://stitch.google.com/projects/3020236150133705290?node-id=node_5968363102674423712) |
| **`new-03`** | **关联图谱** | 交互式渐进探索图谱 | [new-03-knowledge-graph.md](./screens/new-03-knowledge-graph.md) | [new-03-knowledge-graph.html](./screens/new-03-knowledge-graph.html) | [打开画布](https://stitch.google.com/projects/3020236150133705290?node-id=node_11857998139875419610) |
| **`new-04`** | **目录管理** | 类文件管理器目录与成员台 | [new-04-space-explorer.md](./screens/new-04-space-explorer.md) | [new-04-space-explorer.html](./screens/new-04-space-explorer.html) | [打开画布](https://stitch.google.com/projects/3020236150133705290?node-id=node_7861081324304041542) |

> **历史探索参考稿（保留未删，非最终实现基线）**：`screens/01-*.html` 至 `screens/07-*.html` 为早期迭代参考快照，现已由上述 `new-01` ~ `new-04` 全面收口替代；后续 `web/` 前端开发请严格以 **`new-01` ~ `new-04`** 与 [DESIGN.md](./DESIGN.md)（v2.0）为唯一交付基线。

---

## 2. 目录结构

```text
docs/design/webui/
├── README.md                                  # 本总览：v2.0 四大工作区索引、契约映射与归档边界
├── DESIGN.md                                  # v2.0 唯一设计系统规范（深海夜航蓝低可视 Samaritan 战术 HUD）
└── screens/
    ├── new-01-wiki-workspace.md               # [规格 1] 词条百科详细设计规格（阅读 / Markdown 编辑 / 待审核 / 历史）
    ├── new-01-wiki-workspace.html             # [原型 1] 词条百科可交互快照
    ├── new-02-review-inbox.md                 # [规格 2] 审查与待办详细设计规格（跨目录审批 / PR / 草稿 / Bot 回退 / 目录设置）
    ├── new-02-review-inbox.html               # [原型 2] 审查与待办可交互快照
    ├── new-03-knowledge-graph.md              # [规格 3] 关联图谱详细设计规格（全 ◇ 文法 / 零交叉跳数扇区 / 无限 + 渐进展开）
    ├── new-03-knowledge-graph.html            # [原型 3] 关联图谱可交互快照
    ├── new-04-space-explorer.md               # [规格 4] 目录管理详细设计规格（批量剪切粘贴/拖拽移动 / 成员权限 / 归档回收站）
    ├── new-04-space-explorer.html             # [原型 4] 目录管理可交互快照
    └── 01-*.html .. 07-*.html                 # [历史探索留存] 早期版本参考快照（不再维护）
```

---

## 3. 后端契约对齐与后续配套接口清单

### 3.1 直接对接 Stage 6（`032`–`039`，REST 路由详见 `037`）v2 REST / WS 端点
- **目录与包治理**：`GET /api/v1/catalog`、`POST /api/v1/spaces`、`PUT /api/v1/spaces/visibility`、`PUT /api/v1/spaces/imports`（含 `mode: ONTOLOGY_AND_RULES | ONTOLOGY_RULES_AND_FACTS`、`predicate_aliases`、支持 `[]` 清空，冲突返回 `409 PREDICATE_CONFLICT`）、`PUT /api/v1/spaces/mode`、`PUT /api/v1/spaces/vault-fence`、`PUT /api/v1/spaces/grants`、`PUT /api/v1/agents/ceilings`。
- **跨目录五态双边审批**：`POST /api/v1/links`（必填 `evidence_origin_space` + `evidence_claim_id`）、`POST /api/v1/links/{linkID}/modify`、`POST /api/v1/links/{linkID}/review`（必填 `side: SOURCE|TARGET` + `expected_version` + `comment`）、`POST /api/v1/links/{linkID}/revoke`（必填 `reason`）。
- **实体移动与图谱预览**：`POST /api/v1/entities/move`（单实体双边 `PermGovern` 校验与 `EntityFactIndex`/`PeerLink` 重锚定；前端多选批量移动按逐项顺序调用并汇报部分失败）、`POST /api/v1/entities/preview`（含 `OpaqueStub` 截断）。
- **写入治理、有界求值与实时流**：`POST /api/v1/spaces/mutations`（服务端 `EnableV2WriteGate` 控制 `200`/`202`，超写差分预算时返回 `needs_reeval: true`）、`POST /api/v1/spaces/pending/{pendingID}/review`、`POST /api/v1/spaces/rollback-bot`、`POST /api/v1/eval`（`mode: ROOTS|DIRECTORY`、`budget.max_hops: 0..6`、默认 `2000 事实 / 256 实体 / 1024 边 / 5s`、返回三态 `COMPLETE`/`INCOMPLETE_BUDGET_EXCEEDED`/`DELEGATED_TO_NIB` + `SnapshotManifest`）、`POST /api/v1/eval/revalidate`（`VALID`/`STALE_MUST_REEVAL`/`PERMISSION_DENIED`）、`POST /api/v1/spaces/query`（仅单目录 `EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`）、`GET /api/v1/search`、`/api/v1/events/{poll,stream}`、`/api/v1/ws`。

### 3.2 Stage 7+ 前置契约清单（须先在 `specs/<###>` 完成正式接口契约后再启动 `web/` 实现）
1. **目录与实体归档停用 / 回收站恢复 API**（`POST /api/v1/spaces/archive`、`POST /api/v1/entities/archive`、`GET /api/v1/archive-bin`、`POST /api/v1/archive-bin/restore`）：非空目录级联归档下级目录与实体、撤回本目录本地声明与单方 `REVOKED` 关联跨目录边；回收站支持按对象类型检索并恢复至原路径或指定新活跃目录（严格校验祖先/源/目标 `PermGovern` 与 `409` 路径冲突）；无物理删除以保障历史不可变性，已断链跨目录 `PeerLink` 严禁自动复活。
2. **版本化 Markdown 词条正文存储与双向锚点**（按读者权限动态脱敏正文内受限实体与依据引用；无 `link_id` 的 Mention-Only 脱敏采用单次渲染匿名占位，绝不暴露原始 `entity_id`）。
3. **待办收件箱聚合查询、个人草稿持久化、PR 行内批注线程持久化**、**独立实体设置接口**（`PUT /api/v1/entities/{id}/settings` 切换 `auto_accept_links`）及**多格式原始依据（PDF / 音视频 / Office）鉴权 Blob Storage 网关**（支持 Range 流式播放）。
