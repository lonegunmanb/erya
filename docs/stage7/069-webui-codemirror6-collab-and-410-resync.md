# 切片 069：WebUI `new-01` 升级 CodeMirror 6 `@codemirror/collab` 协同编辑与 `410` 三方恢复

> **所属阶段**：Stage 7 · Wave D（WebUI 实时草稿协同底座）  
> **前置依赖**：Stage 6 切片 `048`、切片 `065`  
> **工作量预算**：`C=3, B=2, L=3 (实测 WikiEditorPane.vue 4782 LOC — 严格仅做薄插槽替换，所有 CM6/410 逻辑放独立组件), S=3, G=0 => SWU=11`（M/L，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

将 `new-01` 编辑区无缝升级为基于 **CodeMirror 6 + `@codemirror/collab`** 的实时协同草稿底座（底层文档严格保持权威 Markdown 与 UTF-16 坐标，并为 `070` 预留 Live Preview 渲染与原语胶囊扩展插槽，保持 `DESIGN.md` v2.0 深海夜航蓝战术 HUD，**零 Agent 聊天框/按钮**）：
1. **CodeMirror 6 `@codemirror/collab` 与独立撤销栈**：
   - 接入 `@codemirror/state`、`@codemirror/view`、`@codemirror/commands`、`@codemirror/collab`，使用原生 UTF-16 `[from, to)` 坐标与服务端 `/deltas` 双向同步；
   - 远端增量（来自受托 Agent 或同用户其他页签）通过 `receiveUpdates` 注入并显式配置 `Transaction.addToHistory.of(false)`，确保人类 `Ctrl+Z` 仅撤销自身输入，且光标与中文 IME 组合态在并发插入下平滑抗偏移；
   - 完整保留 `048` 的 `@关键词+Tab` 三步插入浮层、部分可见只读保护与 PR 行内批注。
2. **极简草稿状态栏与双版本 CAS 发布**：
   - 编辑态顶部仅展示可一键复制的 `draft_id`（`drf_...`）、当前 `draft_rev`、实时自动保存状态（自动防抖落库）与发布按钮；
   - 点击发布携带 `expected_draft_rev` + `expected_document_version` 调用双版本 CAS 发布接口；若遇 `409 STALE_DRAFT_REVISION`（如 Agent 刚提交 `v13`），清晰展示版本差异供用户重新确认，绝不静默发错版本。
3. **WS 脏状态保护与 `410 HISTORY_PRUNED` 三方合并恢复（落实 11.2 & `CE-18`）**：
   - 收到 `/api/v1/ws` `draft_updated` 时，仅当本地无未同步脏修改时自动拉取增量热刷新；否则经 `@codemirror/collab` 安全重定基或提示差异对比；
   - 断线重连收到 `410 HISTORY_PRUNED` 时，先调用 `/receipts/{opID}` 核实未确认操作是否已在服务端落库（防重复插入）；无法核实时弹出基准/本地/权威三方合并面板，绝不静默丢弃用户输入。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/mcpserver/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/package.json` | 新增 `@codemirror/state`、`@codemirror/view`、`@codemirror/commands`、`@codemirror/collab` 轻量核心依赖。 |
| `web/src/api/draftCollab.ts` | 新增文件：草稿 `/deltas`、`/receipts`、双版本 CAS 发布 API 封装与 `410` 恢复状态机。 |
| `web/src/components/wiki/CodeMirrorDraftEditor.vue` | 新增文件：CodeMirror 6 `@codemirror/collab` 封装、IME/独立 Undo 与 `draft_id` 复制状态栏。 |
| `web/src/components/wiki/WikiEditorPane.vue` | 实测 4782 LOC：仅做薄插槽替换（替换原生编辑区为 `CodeMirrorDraftEditor` 并挂载 `410` 三方合并恢复横幅），严禁在此文件内新增大段业务逻辑。 |
| `web/src/components/wiki/CodeMirrorDraftEditor.spec.ts` | 新增文件：Vitest 协同增量、独立 Undo、`410` 核实回执与对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `remote_agent_delta_preserves_caret_and_isolated_undo`：人类输入后收到 Agent 在前文插入 10 字符的增量 -> 人类光标精确平移 +10，且按 `Ctrl+Z` 仅撤销人类自己的输入，保留 Agent 修改。
2. `draft_id_copy_and_dual_cas_publish_success`：编辑自动保存显示 `draft_id` 与 `rev`，发布请求精确携带 `expected_draft_rev` 与 `expected_document_version`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `410_history_pruned_checks_receipt_before_three_way_merge`（`CE-18`）：模拟断线后收到 `410` -> 先查回执发现已落库则直接同步最新文本零重复插入；未落库则打开三方合并保留本地文本。
2. `409_stale_draft_revision_on_publish_blocks_silent_overwrite`（`CE-16`）：发布收到 `409` 时阻止提交并展示最新修订差异。

### 3.3 对抗性与边界测试（`CodeMirrorDraftEditor.adversarial.spec.ts`）
- **零 Agent 交互控件门禁**：断言 DOM 中不存在任何 Agent 对话框、提示词输入框或触发按钮；
- **IME 组合态保护**：中文拼写组合期间到达远端增量不打断正在输入的候选词。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿（验证 `internal/webui` 嵌入构建无回归）。
