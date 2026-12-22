# 切片 048：`new-01` 词条百科（下）— 原生 Markdown 全文语境修订编辑器、`@+Tab` 插入对象与 PR 行内批注

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI，承接 `047` 完成 `new-01` 完整交互）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `047`、`041`、`042`、`043`（Wiki/草稿/批注/Blob 上传 API）  
> **唯一视觉与交互准绳**：[docs/design/webui/screens/new-01-wiki-workspace.md](../design/webui/screens/new-01-wiki-workspace.md) §3.2 & [DESIGN.md](../design/webui/DESIGN.md)

---

## 1. 目标与边界

1:1 实现 `new-01` 的 **`✎ 编辑` 页签**（三栏原生 Markdown 全文语境修订编辑器 + `@关键词+Tab` 三步插入对象浮层 + GitHub PR 风格行内批注 + 权限降级草稿保护）：
1. **三栏编辑骨架（`150px` 差异大纲 | `1fr` 连续全文编辑与行内批注 | `274px` 变更导航与依据核验）**：
   - 视图切换：`全文语境修订`（默认原文语境红绿线） | `集中审查变更 (N)` | `最终成稿预览`；
   - 原生 Markdown 编辑 + 源码切换 + `Ctrl+Z` / `Ctrl+Y` + `✎ 保存为草稿`（调 `PUT /api/v1/drafts`，按稳定 `entity_id` 持久化）+ 未解决批注计数器 `💬 X/Y ↑↓`；
   - **严格禁止冗余按钮**：不设「+ 插入新段」与独立「+ ◇ 插入/修改关系」按钮（全部统一归口 `+ ⬡ 插入对象`）；
2. **`@关键词 + Tab` 快捷触发 + `+ ⬡ 插入对象` 三步原地浮层**：
   - 键入 `@` 时光标旁仅显示不挡字轻提示「输入关键词后按 Tab 开始搜索对象」（普通输入邮箱 `@` 绝不弹窗打断！）；
   - 按 `Tab` 自动带入 `@` 后关键词弹出浮层（支持工具栏按钮打开、`Esc` 取消保留原文字）：
     - **第 1 步 · 选对象**：按目录分组调用权限裁剪 `GET /api/v1/search`（无权/私有静默隐藏）；
     - **第 2 步 · 强制二选一（与 `040` 四原语 Markdown 源码 100% 双向无损互转，严禁在此步提前调 `POST /api/v1/links` 或 `mutations`！）**：① **仅在文中提及（Mention-Only）**（插入 `[[entity:<id>]]`，正文无 `✎` 图标、**零存储关系边**）vs ② **建立关联关系（Relation）**（**仅向编辑器插入未绑定槽位分离语法 `[[(!)rel:<pred>(->|<-)<id>(@obs:<id>)?(|短语)?]]`**，不提前发链接/写账本请求，待发布或 PR 审批时由 `041` 后端统一原子同步并回填 ID；`|` 后仅填关系短语、缺省回退 `<pred>`，支持「⇄ 对调主体/客体」，可选关系词典严格限定 **本目录 + 显式 `imports` 包**；单实体/标量/多元 `[[(!)claim:...]]` 支持直接在 Markdown 源码模式手写！）；
     - **第 3 步 · 附加原始依据（VisualEditor 三路径）**：① 复用本页已有依据；② 直传 PDF/视频/录音/Office 至 `POST /api/v1/blobs`；③ 粘贴外部网页链接（人类用户也可留空由 `041` 后端自动生成「编辑者自述」兜底依据，轻提示建议后续补传原始材料）；
3. **GitHub PR 风格行内批注线程（对接 `042` 批注 API）与部分可见页编辑保护（B-2）**：
   - 若 `GET /api/v1/wiki/{id}` 返回 `has_redacted_content == true`（当前读者无法看到本页全部受限引用），**自动锁定全文保存按钮并提示「本页包含你无权查看的受限内容，为防止覆盖丢失，暂不支持全文修改，请在右侧发表批注建议或联系全权限管理员」**（与后端 `403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN` 双保险！）；
   - 在任意段落/变更旁插入高对比琥珀左杠批注卡，支持回复、`✓ 标记已解决`（折叠为单行灰条可再展开）并实时更新顶部未解决批注计数；
4. **双路径发布、显式删除关系确认、权限降级保护与 `needs_reeval` 反馈**：
   - 管理员（`PermGovern`）按钮为「✓ 直接发布生效」（`200`）；非管理员为「提交更改请求待审」（`202`）；
   - **删除已绑定关系显式确认（不静默撤回）**：提交前对比编辑前后全文，若检测到已有 `#clm:<id>` / `#lnk:<id>` 已从全文完全移除，弹窗显式列出「检测到 N 条已绑定关系已从正文移除，是否同步撤回/断开？（默认不勾选；勾选须填必填理由）」并作为 `retract_links` 提交（在 PR 审查中也作为独立结构化项展示！）；
   - **发布语法精确报错定位**：收到 `400 INVALID_WIKI_SYNTAX` 时读取 `details.errors` 的 `line`/`col` 高亮定位到具体源码行；保存草稿（`PUT /api/v1/drafts`）则宽容允许半成品语法；
   - **编辑中途权限降级保护**：若管理员编辑期间失去管理权导致提交返回 `202` 或 `403/404`，**前端必须立即先调 `PUT /api/v1/drafts`（或降级 localStorage）保留未提交正文，绝不丢弃用户输入**，并给出清晰中文提示；
   - 处理 `409 STALE_WIKI_VERSION`（提示正文已被他人更新、引导保留草稿合并）与 `mutations` 返回 `needs_reeval: true`（温和提示并自动触发一次有界 `POST /api/v1/eval`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/src/components/wiki/WikiEditorPane.vue` | 三栏全文语境修订编辑器、视图切换、双路径提交、权限降级保草稿与 `needs_reeval` 反馈。 |
| `web/src/components/wiki/InsertObjectPopover.vue` | `@关键词+Tab` 监听器与三步插入对象浮层（Mention-Only vs Relation、限定 `imports` 词典与三路径依据上传）。 |
| `web/src/components/wiki/InlineCommentThread.vue` | PR 行内批注线程组件（创建、回复、`Resolve`/重开折叠）。 |
| `web/src/views/WikiWorkspaceView.vue` & `web/src/components/wiki/WikiEditor.spec.ts` | 挂入 `✎ 编辑` 页签 + 完整 Vitest 三层测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `at-keyword plus Tab opens InsertObjectPopover without interrupting normal email typing`：输入 `alice@corp.com` 不弹窗；输入 `@启明` + `Tab` 自动带词检索，分别验证「仅提及（插 `[[entity:...]]` 无 `✎`、零关系请求）」与「建立关系（仅向编辑器插 `[[rel:...]]` Markdown 文本、**零即时 `POST /api/v1/links` / `mutations` 调用**，待点击发布时统一随 `PUT /api/v1/wiki/{id}` 提交！）」。
2. `inline comments create, reply, resolve-collapse, and update unresolved counter`：验证批注全生命周期与计数器。
3. `owner direct publish (200) vs non-owner PR submit (202) and needs_reeval refresh`：验证双路径与 `needs_reeval` 自动刷新。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `mid-edit permission downgrade (202/403) rescues unsaved content into draft`：绝不丢失用户输入并清晰告知。
2. `409 STALE_WIKI_VERSION preserves user edit and warns of concurrent update`：乐观锁冲突零丢稿。

### 3.3 对抗性与安全边缘测试（`WikiEditor.adversarial.spec.ts`）
- **无冗余按钮门禁**：DOM 中绝不存在「+ 插入新段」与独立「+ ◇ 插入/修改关系」按钮；
- **关系词典严格隔离**：浮层关系下拉框只包含本目录 + 显式 `imports` 包的谓词，绝不混入未导入邻居包的谓词；
- **批注与 Markdown 预览 XSS 零执行**。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
