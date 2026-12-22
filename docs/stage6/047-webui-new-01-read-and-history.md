# 切片 047：`new-01` 词条百科（上）— 阅读态、自动 TOC、单目录历史锁推演、三合一检视窗、媒体播放与历史 Diff

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI，拆分为 `047` 阅读/历史 + `048` 编辑/批注，确保 `SWU <= 10`！）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `046`（HUD 壳层与只读会话 Cookie）、`041`（Wiki 水合 API）、`043`（Blob `Range` API）  
> **唯一视觉与交互准绳**：[docs/design/webui/screens/new-01-wiki-workspace.md](../design/webui/screens/new-01-wiki-workspace.md) & [DESIGN.md](../design/webui/DESIGN.md)

---

## 1. 目标与边界

1:1 实现 `new-01` 词条百科工作区的**框架壳层、`阅读` 页签与 `历史 (M)` 页签**（`✎ 编辑` 与 `待审核` 分别由 `048` 与 `049` 挂入）：
1. **词条头 + FlaggedRevs 状态条**：
   - 展示 `⬡` 实体名、归属目录面包屑（跳 `/spaces`）、可见性中文徽章（`公开`/`内部`/`私有`）、`⚡ 自动接收外部关联` 开关（仅目录人类管理员可切换，调 `PUT /api/v1/entities/{id}/settings`）、「前往目录管理移动 →」入口（本页绝不放搬家弹窗）及 4 页签（`阅读` / `✎ 编辑` / `待审核 (N)` / `历史 (M)`）；
   - 有待审修改或个人草稿时展示 FlaggedRevs 提示条；
2. **页签 1：`阅读`（`196px` 自动 H2 TOC | `1fr` 无框连续正文 | `356px` 固定三合一检视窗）**：
   - **自动 H2 TOC**：消费后端**后脱敏**返回的 `headings` 列表，平滑滚动并高亮当前章节；
   - **单目录历史回看锁推演**：切入非“最新”历史 `as-of` 版本（调 `POST /api/v1/spaces/query`）时**自动灰显禁用跨目录 `POST /api/v1/eval`** 并提示「历史回看仅覆盖本目录，切回“最新”即可恢复跨目录关联推演」；
   - **推演模式 + 三态结果 + 异步重验**：支持 `以本词条为中心 (ROOTS)` / `本目录范围 (DIRECTORY)` 与 `0–6 跳`（默认 `3` 跳，`budget.max_hops`）；完整实现 `COMPLETE`、`INCOMPLETE_BUDGET_EXCEEDED`（醒目琥珀警示条，严禁展示“无冲突”确定结论）、`DELEGATED_TO_NIB`（监听 `/api/v1/ws` `erya.eval.delegation_completed` 并调 `POST /api/v1/eval/revalidate` 处理 `VALID`/`STALE_MUST_REEVAL`/`PERMISSION_DENIED`）及 `409 SNAPSHOT_CONFLICT` 一键重试；
   - **无框连续正文与四原语安全脱敏渲染（锁定前端白名单 VNode 引擎 + 共享语料防解析差异！）**：严禁自然段卡片框；采用 **`markdown-it`（配置 `html: false`）+ 自定义 Token-to-Vue `h()` VNode 渲染器（零 `v-html`！）**，直接消费 `041` 单次水合 Map（`entities`/`claims`/`links`/`observations`），并引入 `040` 的 `grammar_corpus.json` 作为 Vitest 跨层对齐测试集！完整解析 `040` 四原语：
     - `[[entity:<id>]]` -> 行内 `⬡` 实体胶囊（动态显示水合 Map 最新名称；脱敏为 `⬡⊘ [无权查看]`）；
     - `[[(!)rel:<pred>-><id>|短语]]` / `<-` -> 槽位分离双段胶囊 `[◇ 短语 · ⬡ 实体名]`（缺省短语回退 `<pred>`；反证 `!rel` 呈暗红证伪/反驳标；无权读者看到 `◇ 短语 · ⬡⊘ [无权查看]`，保持语境通顺且零泄密！）；
     - `[[(!)claim:<pred>(...)|短语]]` -> 单实体/属性/多元 `◇` 声明徽章（整枚脱敏时渲染 `[⊘ 受限声明]`）；
     - `[[obs:<id>|短语]]` -> 上标依据 `[1]`（无权渲染 `[⊘ 受限依据]`，内嵌 `@obs:redacted` 亦渲染 `[⊘ 受限依据]`，绝不伪报「已撤回」）；围栏代码块与 N 反引号行内代码中的 `[[...]]` 按纯代码原样展示；直接访问无权 URL 返回 `404` 时统一呈现通用空态「词条不存在或无权查看」；
   - **右侧固定 `356px` 三合一检视窗（零悬浮遮挡）**：
     - `◇ 关系溯源`（主谓宾三栏 + 正反独立根折叠 `×N` + 管理员单方断开入口）；
     - `⬡ 实体预览`（摘要 + 跳转百科/图谱）；
     - `◉ 原始依据`（通用组件 `MediaEvidencePlayer.vue`，供 `049`/`050` 复用：网页/PDF/Office 展示 **`↗ 跳转到原文件 / 打开原网页`** 直链且前端**强制校验 `ExternalURL` 仅允许 `http://`/`https://` 协议防 `javascript:` XSS**，音频/视频基于 `043` 只读会话 Cookie 内嵌原生 `<audio>`/`<video>` 播放器支持 `206` HTTP `Range` 拖动与时间戳跳转！）；
3. **页签 4：`历史 (M)`**：
   - 分页调用 `POST /api/v1/spaces/query`（`Kind: QueryRevisions`），展示人类 `■` vs AI `▲ [BOT]` 修订记录与审批批注，支持任选两版并排 Diff（调 `Kind: QueryRevisionDiff`）及一键跳转单目录历史回看。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/src/views/WikiWorkspaceView.vue` | 词条头（含 `auto_accept_links` 切换）、FlaggedRevs 横幅、4 页签壳层与 `404` 通用空态。 |
| `web/src/components/wiki/WikiReadPane.vue` & `WikiTocSidebar.vue` & `WikiInspectorPane.vue` & `MediaEvidencePlayer.vue` | 安全白名单 Markdown 渲染、自动 H2 TOC、三态 eval + WS 重验横幅、右侧三合一检视窗与可复用音视频 `Range` 播放器。 |
| `web/src/components/wiki/WikiHistoryDiffPane.vue` | 分页修订历史列表与双栏 Diff 组件。 |
| `web/src/views/WikiReadAndHistory.spec.ts` | 本片完整 Vitest 三层测试矩阵。 |

---

## 3. 绵密测试矩阵（Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `renders frameless prose with post-redacted H2 TOC and right-side 3-tab inspector`：验证无卡片框、H2 TOC 与右侧原位三合一检视（区分文档直链与内嵌音视频 `Range` 播放器时间戳跳转）。
2. `handles COMPLETE, INCOMPLETE_BUDGET_EXCEEDED, DELEGATED_TO_NIB + WS revalidate, and 409 SNAPSHOT_CONFLICT`：验证全套三态横幅与自动重验状态机。
3. `history tab loads paginated QueryRevisions and renders side-by-side QueryRevisionDiff`：验证分页历史与双栏 Diff。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `locks cross-dir eval controls when viewing historical as-of version`：切入历史 `as-of` 后禁用跨目录推演控件。
2. `404 on unauthorized direct wiki URL renders generic empty state`：统一展示「词条不存在或无权查看」，零存在性泄漏。

### 3.3 对抗性与安全边缘测试（`WikiRead.adversarial.spec.ts`）
- **XSS 阻断**：正文与依据标题注入 `<script>`、`javascript:` 链接、`<img onerror=...>`，DOM 零脚本执行；
- **脱敏不伪报撤回**：`[[opaque:anon-1|[无权查看]]]` 与 `[[redacted_obs|[受限依据]]]` 绝不显示「已撤回」；
- **人话文案门禁**：主工作区渲染文本绝不含 `PeerLink`、`OpaqueStub`、`PermGovern`、`UNION_EVAL`、`WITHDRAWN`、`VaultFence`；
- **不完整推演绝不展示“无冲突”**。

---

## 4. 验收门禁

1. `cd web && npm run typecheck && npm run test && npm run build` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
