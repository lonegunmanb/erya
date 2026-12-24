# 切片 071：WebUI 只读状态机实时渲染、四轴防呆诊断条与瞬态 Awareness 联动

> **所属阶段**：Stage 7 · Wave D（过程可视化与瞬态焦点联动）  
> **前置依赖**：切片 `068`、`070`  
> **工作量预算**：`C=3, B=2, L=3 (实测 WikiEditorPane.vue 4782 LOC — 仅薄挂载 3 个独立子组件), S=2, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

完成《评审稿》第 3 节与第 11.4 节定稿的 `new-01` 编辑态过程可视化与双向瞬态 Awareness（**底层 Markdown 同构的实时渲染胶囊编辑 + 上方只读状态机渲染 + 零图形化拖拽编辑 + 零 Agent 按钮**）：
1. **只读状态机实时渲染与四轴防呆诊断条**：
   - 当词条 `ObjectKind == "process_definition"` 时，在 `CodeMirrorDraftEditor` 上方实时渲染自动布局只读 SVG 状态机（清晰区分 `*initial` 入箭头、`*terminal` 双环、未定义状态虚线幽灵节点与冲突迁移琥珀/红警示边）；
   - 紧贴编辑器上方展示服务端返回的四轴实时诊断条（点击任意诊断项直接跳转并高亮对应源码行）；
   - 右侧固定检查器以只读模式展示当前选中状态/迁移的属性（`#match`、`#guard`、`@on`）及编译后的 Mangle 规则投影（遵守与正文一致的权限裁剪）。
2. **双向瞬态 Awareness 联动（给外部 Agent 装“眼睛”）**：
   - **Human -> Server**：在鼠标点击只读状态机节点/迁移边、点击 `070` 渲染出的原语胶囊或编辑器光标/选区变化时，防抖经 `/api/v1/ws` 上报 `{editor_session_id, draft_id, draft_rev, cursor_utf16, selection_utf16, focused_target, has_unsynced_local_edits}`；
   - **Agent -> Human（纯被动战术态势反馈）**：收到 `draft_updated` 且 `editor_principal` 为受托 Agent 时，在对应行号左侧闪现克制的战术青色边栏标签（如 `agent:claude · rev 15`）并同步短暂高亮被修改的原语胶囊与上方只读状态机中对应的节点/迁移边。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/mcpserver/*`；严禁添加任何拖拽创建节点/连线工具或内置 Agent 对话框。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/wiki/ProcessStateMachineSvg.vue` | 新增文件：只读自动布局状态机 SVG（初始态/终态/幽灵节点/高亮选中与 Agent 变更脉冲）。 |
| `web/src/components/wiki/PokaYokeDiagnosticsBar.vue` | 新增文件：四轴静态防呆诊断条与源码行列跳转。 |
| `web/src/components/wiki/ProcessInspectorPanel.vue` | 新增文件：右侧只读状态/迁移属性与编译后 Mangle 规则检查器。 |
| `web/src/components/wiki/WikiEditorPane.vue` | 实测 4782 LOC：仅薄挂载上方状态机/诊断条、右侧检查器与双向 Awareness 回调，所有新逻辑收敛于上述 3 个独立组件。 |
| `web/src/components/wiki/ProcessStateMachine.spec.ts` | 新增文件：Vitest 渲染、幽灵节点、Awareness 上报与对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `renders_readonly_fsm_ghost_nodes_and_diagnostics_from_corpus`：基于 `059` 共享测试语料验证初始态、终态双环、未定义幽灵节点与区间冲突反例诊断条渲染及点击跳行。
2. `clicking_svg_transition_emits_awareness_focus_and_highlights_agent_patch`：点击状态机迁移边上报精确 `focused_target`；收到 Agent 增量帧后对应行号与 SVG 边呈现短暂青色高亮。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `non_process_entity_hides_fsm_pane_but_keeps_awareness`：普通实体词条不渲染状态机面板，仍正常上报光标/选区 Awareness。

### 3.3 对抗性与边界测试（`ProcessStateMachine.adversarial.spec.ts`）
- **零图形编辑与零 Agent UI 门禁**：DOM 中不存在任何新增节点/连线表单、Agent 聊天框或提示词输入框；
- **脱敏一致性与 XSS 零执行**：受限标签显示 `[REDACTED]`，恶意脚本标签经纯文本绑定零执行。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
