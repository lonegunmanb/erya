# 切片 049：`new-02` 统一审查与待办工作区（全局/范围收件箱、主谓宾审批、Bot 预演回退与共享 `⚙ 目录设置`）

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `046`、`047`、`048`、`042`（`/api/v1/inbox`、批注）与 `037`（`409 PREDICATE_CONFLICT` 详情、`DryRun`）  
> **唯一视觉与交互准绳**：[docs/design/webui/screens/new-02-review-inbox.md](../design/webui/screens/new-02-review-inbox.md) & [DESIGN.md](../design/webui/DESIGN.md)

---

## 1. 目标与边界

1:1 实现 `new-02` 统一审查与待办工作区（`/inbox`），并将可复用待审组件挂载到 `new-01 [待审核]`（同时导出 `SpaceSettingsPanel.vue` 供 `051` `new-04` 1:1 共享）：
1. **全局 / 范围筛选一体化壳层**：可清空的 `目录 ×` / `词条 ×` 范围胶囊（清零即全局维护者收件箱；嵌入 `new-01 [待审核]` 时默认带 `词条 ×` 胶囊）+ 5 大子页签：`⏳ 待我审批`、`✎ 我的草稿`、`⊘ 单方撤回记录`、`▲ 故障 Bot 批量回退`、`⚙ 目录设置`；
2. **`⏳ 待我审批`（零黑话中文主谓宾 + 严格版本绑定）**：
   - 严禁 `┄┄▶` 晦涩箭头或裸 API 路径；跨目录申请清晰展示 **`待源目录确认`**（`PENDING_SOURCE`）与 **`待目标目录确认`**（`PENDING_TARGET`，修改重审标注 `修改重审 v1 → v2`）；
   - 右侧 `428px` 固定检视窗：主谓宾三栏确认框 + 复用 `047` `MediaEvidencePlayer.vue` 原位核验依据 + Wiki/Space PR 内容对比与未解决批注提醒；**审阅 `WIKI_PROPOSAL` 时必须在批准按钮上方醒目渲染 `pending_ledger_adds`（附带新增的关系/声明清单）与 `retract_links`（勾选同步撤回/断开的关系与理由清单），杜绝审阅者盲批隐藏账本变更！**
   - 批准/驳回强制非空 `comment`，跨目录审批严格透传 `side: "SOURCE"|"TARGET"` + `expected_version`（处理 `409 STALE_LINK_VERSION` 自动刷新最新版本重审）；前端隐藏/禁用人类提交者自批自己的 PR / `PENDING_SOURCE` / Wiki 提案；
3. **`✎ 我的草稿` & `⊘ 单方撤回记录`**：
   - 对接 `GET/DELETE /api/v1/drafts`，点击「继续编辑 →」跳 `new-01 [✎ 编辑]`；
   - 单方撤回只读留痕，明确不可直接恢复并提供「重新发起申请」快捷入口；
4. **`▲ 故障 Bot 批量回退`（先预演再执行）**：
   - 先调用 `POST /api/v1/spaces/rollback-bot` 携带 **`dry_run: true`**（对齐 `033` 新增字段！）在右侧预览将被撤回的声明条数、词条清单与下游波及，确认并填必填理由后再执行真实回退（`dry_run: false`）；
5. **共享组件 `SpaceSettingsPanel.vue`（`⚙ 目录设置`，供 `new-02` 与 `new-04` 1:1 共享）**：
   - 配置目录可见性（切 `封闭私有` 前二次警示）、默认实体可见性、AI 写入策略、私有隔离墙、`imports`（`ONTOLOGY_AND_RULES` / `ONTOLOGY_RULES_AND_FACTS`、一键清空 `[]`）及 **`409 PREDICATE_CONFLICT` 别名引导化解弹窗**（解析 `details.conflicts` 填 `predicate_aliases` 后自动重试保存）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/src/views/ReviewInboxView.vue` | `/inbox` 主视图、范围胶囊栏与 5 子页签切换。 |
| `web/src/components/review/ApprovalQueuePane.vue` | 可复用待审列表 + `428px` 主谓宾三栏检视窗（同步嵌入 `WikiWorkspaceView.vue` 的 `待审核` 页签！）。 |
| `web/src/components/review/DraftsPane.vue` & `RevokedLinksPane.vue` & `BotRollbackPane.vue` | 我的草稿、单方撤回审计与先 `dry_run` 预演再回退的 Bot 回退面板。 |
| `web/src/components/space/SpaceSettingsPanel.vue` & `PredicateConflictDialog.vue` | 与 `new-04` 1:1 共享的目录设置组件与 `409 PREDICATE_CONFLICT` 别名化解弹窗。 |
| `web/src/views/ReviewInboxView.spec.ts` | 本片完整 Vitest 三层测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `approval queue distinguishes PENDING_SOURCE vs PENDING_TARGET, sends side + expected_version + comment, and handles wiki proposals`；
2. `SpaceSettingsPanel parses 409 PREDICATE_CONFLICT details.conflicts, collects aliases, and retries PUT /api/v1/spaces/imports`；
3. `BotRollbackPane calls dry_run=true preview before committing dry_run=false rollback`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `empty comment/reason blocks approve, reject, revoke, and bot rollback`；
2. `409 STALE_LINK_VERSION and 409 STALE_WIKI_VERSION refresh latest proposal with human-readable alert`。

### 3.3 对抗性与安全边缘测试（`ReviewInbox.adversarial.spec.ts`）
- **零晦涩符号与零裸路径**（不含 `┄┄▶`、`POST /api/v1/`、`PeerLink`、`PermGovern`）；
- **防自批与防 Agent 审批 UI 守卫**；
- **清空 `imports` 精确发 `[]` 非 `null`**；
- **XSS 全转义**。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
