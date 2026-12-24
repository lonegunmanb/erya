# 切片 070：WebUI `new-01` 编辑态实时 Markdown 渲染与原语胶囊引擎

> **所属阶段**：Stage 7 · Wave D（WebUI 所见即所得胶囊渲染层）  
> **前置依赖**：切片 `059`、`069`  
> **工作量预算**：`C=3, B=2, L=0 (纯新增 CM6 装饰扩展与胶囊插件，仅轻量挂载至 CodeMirrorDraftEditor.vue), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

确保人类在 `new-01` 编辑模式中默认看到的是**根据底层权威 Markdown 实时渲染、带结构化交互胶囊的编辑界面（Obsidian 风格 Live Preview）**，而非裸露的 `[[...]]` 源码文本；同时 100% 保持底层 `EditorState.doc` 为纯扩展 Markdown 与原生 UTF-16 `[from, to)` 坐标，使 `@codemirror/collab`、Agent 语义补丁与人类编辑完全同构无损：
1. **底层 Markdown 实时排版渲染与一键源码切换**：
   - 基于 CodeMirror 6 `ViewPlugin` + `Decoration.mark` / `Decoration.replace`，在编辑态默认对标题、粗体/斜体、列表、引用、行内代码与代码围栏提供所见即所得实时排版渲染（光标所在行自动显露对应 Markdown 标记便于编辑，移出后恢复渲染）；
   - 编辑器顶部状态栏保留一键「渲染视图 / 源码视图」切换（默认「渲染视图」），两者共享同一份 `EditorState` 与撤销栈，切换零重连、零光标丢失。
2. **全量 Erya 原语行内交互胶囊（`Decoration.replace` + `EditorView.atomicRanges`）**：
   - 将全部合法的 Stage 6 基础原语（`[[entity:...]]`、`[[rel:...]]`、`[[claim:...]]`、`[[obs:...]]`）与 Stage 7 扩展原语（`[[type_meta:...]]`、`[[prop:...]]`、`[[process_meta:...]]`、`[[process_bind:...]]`、`[[role:...]]`、`[[state:...]]`、`[[transition:...]]`，并预留第 12 类 `[[spawn:...]]` 胶囊注册插槽供 `076` 挂载）就地渲染为结构化胶囊组件（遵循 `DESIGN.md` v2.0 深海夜航蓝体系的克制语义配色与图标）：
     - `state` 胶囊显式区分 `*initial`（入点徽标）与 `*terminal`（双环终态徽标）；
     - `transition` 胶囊紧凑呈现 `from → to · @on · #guard` 摘要；
     - 受限/脱敏原语渲染为锁定态 `[REDACTED]` 胶囊，禁止就地展开破坏脱敏边界；
   - **代码围栏与行内代码严格豁免（与 `064` 四条件门禁一致）**：位于 Markdown 代码围栏（```` ``` ````）或行内反引号（`` `...` ``）内的 `[[...]]` **严禁渲染为胶囊**，必须以等宽代码原样展示，确保人类所见与后端语法树解析语义 100% 一致；
   - **语法错误原语不折叠**：未闭合或校验报错的半成品原语保持源码展开态，并叠加波浪错误下划线（供 `071` 诊断条点击定位）。
3. **胶囊交互、原位编辑与协同无闪烁更新**：
   - **单击选中胶囊**：受 `EditorView.atomicRanges` 保护作为一个原子对象高亮，并抛出统一 `capsule-focus` 事件（携带 `{kind, id, span_utf16: [from, to]}`），供 `071` 上报精准的 `focused_target` Awareness 给外部 Agent；
   - **双击胶囊 / 方向键进入内部 / 切至源码视图**：就地展开该原语的原始 `[[...]]` 文本供精准编辑，光标移出且语法合法后自动重新折叠为胶囊；
   - **远端 Agent 增量协同**：收到远端 `receiveUpdates` 修改某原语时，底层 Markdown 变更自动触发对应胶囊**原地无闪烁重绘**，绝不因远端变更强行将整篇文档切回源码模式。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/mcpserver/*`；严禁引入独立于 Markdown 的富文本 JSON/ProseMirror 平行文档模型（底层权威状态必须唯一为 Markdown 文本）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `web/src/components/wiki/markdownLivePreview.ts` | 新增文件：CodeMirror 6 Live Preview 排版装饰插件、代码围栏/行内代码语法区域识别与源码模式开关 Compartment。 |
| `web/src/components/wiki/primitiveCapsuleWidgets.ts` | 新增文件：11 类 Erya 原语胶囊 `WidgetType`、`Decoration.replace`、`atomicRanges`、单击选中/双击展开与 `[REDACTED]` 锁定态。 |
| `web/src/components/wiki/CodeMirrorDraftEditor.vue` | 挂载 `markdownLivePreview` 与 `primitiveCapsuleWidgets` 扩展，增加顶部「渲染/源码」切换按钮并透出 `capsule-focus` 事件。 |
| `web/src/components/wiki/PrimitiveCapsules.spec.ts` | 新增文件：Vitest 胶囊渲染、代码围栏豁免、单击原子选中/双击展开、远端 Agent 原地重绘与对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `renders_markdown_and_all_erya_primitives_as_capsules_by_default`：加载包含标题、列表、`[[entity:...]]`、`[[state:signed*terminal|已签约]]`、`[[transition:...]]` 的草稿 -> 默认编辑态渲染为带胶囊界面，同时 `view.state.doc.toString()` 仍与原始 Markdown 逐字节一致。
2. `capsule_click_emits_exact_utf16_focus_and_double_click_expands_raw`：单击迁移胶囊触发 `capsule-focus`（精确 UTF-16 `[from, to)`）；双击胶囊原地展开 `[[transition:...]]` 源码，编辑完成光标移出后重新折叠为更新后的胶囊。
3. `remote_agent_patch_updates_capsule_in_place_without_switching_to_raw`：远端 `receiveUpdates` 给某迁移新增 `#guard:g1` -> 胶囊原地刷新展示 `#guard:g1`，编辑器保持渲染视图且人类光标/撤销栈不受干扰。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `primitive_inside_code_fence_never_renders_as_capsule`（与 `CE-17` 视觉对齐）：将 `[[transition:...]]` 放入 ```` ```markdown ```` 代码围栏或行内反引号 -> 严禁渲染为胶囊，按等宽代码原样展示。
2. `malformed_or_unclosed_primitive_stays_expanded_with_error_mark`：输入未闭合的 `[[transition:broken` -> 保持源码展开态不崩坏，并附加语法错误装饰。

### 3.3 对抗性与边界测试（`PrimitiveCapsules.adversarial.spec.ts`）
- **XSS 零执行与脱敏胶囊不可绕过**：胶囊标签含 `<img src=x onerror=...>` 纯文本转义零执行；`[REDACTED]` 胶囊双击不可展开泄露原文；
- **UTF-16 坐标严格守恒**：在胶囊前后含中文与 Emoji（代理对）混合输入时，上报的 `span_utf16` 与 `@codemirror/collab` 偏移量零偏差。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
