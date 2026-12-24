# 切片 083：WebUI 全局 `+ 新建词条` 动态弹窗、个人委托凭据抽屉与过程实例双时态回放视图

> **所属阶段**：Stage 7 · Wave E（WebUI 闭环补齐 · 对齐 `DESIGN.md` v3.0 + `s7-01` / `s7-05`）  
> **前置依赖**：切片 `061`、`063`、`075`、`081`  
> **工作量预算**：`C=3, B=2, L=1 (仅新增独立组件与轻量顶栏/阅读态挂载), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

按定稿的 [DESIGN.md](../design/webui/DESIGN.md)（v3.0）与交互原型 [s7-05-create-object-modal.html](../design/webui/screens/s7-05-create-object-modal.html)、[s7-01-wiki-workspace.html](../design/webui/screens/s7-01-wiki-workspace.html)，补齐用户创建词条、管理 Agent 委托凭据及查看过程实例双时态回放的三块关键 UI：
1. **全局 `+ 新建词条` 五类 `ObjectKind` 动态创建弹窗（`CreateObjectModal.vue`）**：
   - 在顶栏右侧与 `new-04` 目录页挂载 `+ 新建` 入口；弹窗提供 5 选 1 不可变种类卡片（`⬡ 实体`、`⚡ 事件`、`⊞ 类型定义`、`▣ 过程定义`、`▤ 过程实例`），底部附“关联关系/声明通过 `@ + Tab` 或图谱建立”的清晰引导；
   - 通用区支持名称实时预览规范 URI（`erya://<ws_id>/objects/<slug>~obj:...`）、归属目录与可见性；下方按所选 `ObjectKind` 动态切换 5 套专属配置（含 `⚡ 事件` 精确时刻/不确定区间切换、原始依据来源与 `strict_no_auto_spawn` 严格模式开关，以及 `▤ 过程实例` 绑定过程定义版本）；创建成功后直接跳转 `new-01 [✎ 编辑]` 并分配 `draft_id`。
2. **个人委托凭据管理抽屉（`DelegationDrawer.vue`）**：
   - 挂载于顶栏用户菜单 `🔑 我的委托凭据`（不新增第 5 个顶栏大页签），对接 `063` REST 接口实现个人委托凭据签发（限定单份 `draft_id` 或目录范围、分离 `draft:read`/`draft:write`/`wiki:publish`、有效期）、列表查看与一键吊销。
3. **`new-01` 过程实例阅读态双时态回放与升级对比带（`ProcessInstanceReplayBar.vue`）**：
   - 当阅读态词条 `ObjectKind == "process_instance"` 时，在自然百科正文上方展示多维度状态、绑定定义版本（`@vN` + `对比升级到 vNext` 调用 `/diff-upgrade`）、`effective_at × known_at` 双时态回放与快照选择器（调用 `POST /api/v1/processes/{id}/replay`）、`CoverageProof` 覆盖不足提示，以及 `SpawnBasisStatus == NEEDS_VERIFICATION` 琥珀暂停警示条（如 301→302 更正后完整保留人工报价）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/server/*`；严禁添加任何内置 Agent 聊天框或提示词按钮。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/common/CreateObjectModal.vue` | 新增文件：5 类 `ObjectKind` 动态创建弹窗、规范 URI 实时预览与严格模式开关。 |
| `web/src/components/common/DelegationDrawer.vue` | 新增文件：个人绑定委托凭据签发、列表与一键吊销抽屉。 |
| `web/src/components/wiki/ProcessInstanceReplayBar.vue` | 新增文件：过程实例双时态回放条、`CoverageProof`、`SpawnBasisStatus` 与 `/diff-upgrade` 对比。 |
| `web/src/components/common/CreateAndDelegation.spec.ts` | 新增文件：Vitest 5 类动态表单切换、严格模式、凭据签发吊销与双时态回放交互测试。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `create_modal_switches_all_five_object_kinds_and_previews_uri`：逐一点击 5 类卡片验证专属配置表单切换、名称输入实时刷新 `erya://ws_01/objects/...` 及提交参数包含正确 `object_kind`。
2. `delegation_drawer_issues_and_revokes_scoped_credential`：签发限定单草稿 `draft:read+draft:write` 凭据并验证吊销后状态即时刷新。
3. `process_instance_replay_bar_renders_three_known_at_answers`：切换 `known_at` 切面渲染不同状态与因果依据链，`NEEDS_VERIFICATION` 醒目展示且保留人工报价正文。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `coverage_incomplete_blocks_asserting_not_occurred`：`CoverageProof` 任一项缺失时明确展示“无法断言未发生”警示。

### 3.3 对抗性与边界测试（`CreateAndDelegation.adversarial.spec.ts`）
- **零 Agent 聊天 UI 与 XSS 防护**：断言无 Agent 聊天/按钮，且用户输入恶意名称/摘要均经纯文本转义。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
