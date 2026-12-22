# 切片 040：版本化词条 Markdown、动态行内脱敏、个人草稿与 Wiki PR 提案闭环（API + CLI）

> **所属阶段**：Stage 6 · Wave B（WebUI 协作底座，100% API / CLI / UI / 未来 MCP 对齐）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `039`（v2 核心底座已就绪）

---

## 1. 目标与边界

拆分原 `040` 为两片（本片 `040` 聚焦 Wiki 正文/脱敏/草稿/Wiki PR 提案闭环；下片 `041` 聚焦 PR 行内批注与统一 `/api/v1/inbox`），彻底解决审阅暴露的 `MoveEntity` 孤儿文档与孤立 Wiki PR 问题：
1. **稳定 `entity_id` 主键（与目录搬家完全解耦）**：
   - 使用纯 Go `modernc.org/sqlite`（零 CGo，`<state-dir>/collab.sqlite` / `--in-memory` 用 `:memory:`，显式 `rows.Close()`/`rows.Err()` 过 `sqlclosecheck`/`rowserrcheck`）构建 `internal/collab`；
   - **`wiki_documents`（`(entity_id, version)`）与 `user_drafts`（`(owner_user_id, entity_id)`）均严格以稳定 `entity_id` 为主键（绝不以 `space_path` 为键！）**；读写时动态通过 `CatalogState.EntityRegistry[entityID].OwnerSpacePath` 解析当前归属目录与权限，确保实体跨目录搬家（`MoveEntity`）后词条正文与个人草稿 100% 自动跟随、零孤儿！
2. **四原语 Markdown 扩展文法（`internal/collab/grammar.go`）与 Wiki 正文 PR 完整闭环（`wiki_proposals`）**：
   - **完整四原语语法**（全部由确定性非正则括号扫描器解析，**自动跳过围栏代码块 ```` ``` ````/`~~~`、行内代码 `` `...` `` 与 `\[[` 反斜杠转义**）：
     1. **仅提及（Mention-Only，零存储关系边）**：`[[entity:<entity_id>]]`（动态渲染实体最新名称；允许可选 `|别名`）；
     2. **正/负二元关系（槽位分离防泄密）**：`[[rel:<pred>-><entity_id>(#clm:<id>|#lnk:<id>)?(@obs:<id>)?(|<rel_phrase>)?]]`（当前词条→对端）与 `[[rel:<pred><-<entity_id>...]]`（对端→当前词条），前缀 `!` 写为 `[[!rel:...]]` 表负向反证；**`|` 后仅定制关系短语**，对端实体名由系统独立动态渲染（实体改名全站自动同步，无权读者看到 `◇ <rel_phrase> · ⬡⊘ [无权查看]`，绝不泄漏对端真名！）；
     3. **正/负单实体声明 / 标量属性 / 多元关系**：`[[claim:<pred>(<args...>)(#clm:<id>)?(@obs:<id>)?(|<phrase>)?]]` 与 `[[!claim:...]]`（`self` 或隐式首参指代当前词条，参数内任意 `ent:*` 统一受隐私脱敏）；
     4. **独立依据上标**：`[[obs:<obs_id>(|<label>)?]]`；
   - **草稿宽容 vs 发布强校验（Fail-Closed）**：
     - `PUT /api/v1/drafts` 允许半成品/未闭合语法原样存草稿，绝不丢稿；
     - `PUT /api/v1/wiki/{entityID}` 必须严格校验文法、谓词（仅限当前目录 + 显式 `imports`）、元数/角色类型及 **人机区分依据策略**：**人类**手写未附 `@obs:<id>` 的新关系/声明时，自动生成署名该人类的「编辑者自述（`FIRSTHAND_WITNESS`）」兜底 `Observation` 并回填 `@obs:<id>`；**AI Agent** 缺失 `@obs:<id>` 时**硬拒绝**（防幻觉自证！）；校验失败一律返回 `400 INVALID_WIKI_SYNTAX` 并在 `APIError.Details` 返回精确 `[{line, col, code, message}]`；
   - **正文与账本同步纪律**：
     - 新增未绑定的 `[[(!)rel:...]]` / `[[(!)claim:...]]` 随发布（Owner 直写 `200`）或 PR 审批通过（`POST /api/v1/wiki/proposals/{id}/review`）自动校验并同步创建对应本地 `Claim`（同目录）或跨目录 `PeerLink` 提案，自动回填 `#clm:<id>` / `#lnk:<id>` / `@obs:<id>` 至已发布版本正文；
     - **全文删除已绑定 `#clm`/`#lnk` 绝不静默撤回**：仅当请求体显式传 `retract_links: [{kind, id, reason}]`（由前端保存确认框用户显式勾选并填理由，且在 PR 审查中作为独立结构化变更展示）时，才同步执行对应撤回/断开！
   - **乐观并发与提案审批**：Owner 直写与非 Owner/Agent 提交 `wiki_proposals`（`202`）均强校验 `base_version`（冲突返回 `409 STALE_WIKI_VERSION`）；`POST /api/v1/wiki/proposals/{proposalID}/review`（与 `erya wiki review`）仅限当前归属目录人类 Owner（`PermGovern`）审批且严禁人类提交者自批自己的提案。
3. **服务端按读者当前权限动态脱敏（非正则括号扫描器，防 Deanonymization）**：
   - `RedactWikiMarkdown(cat, caller, viewerSpace, rawMarkdown)` 严格遵守代码块/转义豁免，对四原语中的任意实体/依据实时脱敏：
     - 未知/未注册 `entity_id` **fail-closed 脱敏**（绝不原样放行）；
     - 有可见跨目录 `PeerLink` 的不可读实体 -> `[[opaque:opaque:<link_id>|[无权查看]]]`（在 `[[(!)rel:...]]` 中保留安全关系短语，仅脱敏对端实体槽！）；
     - **Mention-Only 不可读实体** -> 每次出现分配递增单次序号 `[[opaque:anon-1|[无权查看]]]`、`[[opaque:anon-2|[无权查看]]]`（同文重复出现亦分配不同序号，零同文/跨文关联哈希泄漏！）；
     - `[[(!)claim:...]]` 参数中不可读 `ent:*` 替换为 `opaque:anon-N`；不可读 `[[obs:...]]` 替换为 `[[redacted_obs|[受限依据]]]`；
     - **TOC 解析顺序铁律**：`headings`（`## H2`）必须在 **`RedactWikiMarkdown` 执行之后** 从脱敏正文解析，绝不可从原始正文提取（防止私有实体名经 H2 标题泄漏！）；
     - 历史版本 `GET /api/v1/wiki/{entityID}?version=<n>` 与待审提案差异均按**当前读者最新权限**实时脱敏（`CE-03`），且绝不伪报为 `WITHDRAWN`！
4. **配套 REST API 与 `erya` CLI 1:1 对齐**：
   - REST：`GET/PUT /api/v1/wiki/{entityID}`、`GET /api/v1/wiki/proposals`、`POST /api/v1/wiki/proposals/{proposalID}/review`、`GET/PUT/DELETE /api/v1/drafts`；
   - CLI：`erya wiki get|put|proposals|review`、`erya draft list|get|put|rm`。

- **严禁触碰**：PR 行内批注与 `/api/v1/inbox`（留给 `041`）、Blob 网关（留给 `042`）、`web/` 前端。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/collab/store.go` | 纯 Go SQLite 协作库（`wiki_documents`、`wiki_proposals`、`user_drafts`，全部以稳定 `entity_id` 为键）。 |
| `internal/collab/grammar.go` & `redact.go` | 确定性非正则四原语括号扫描器（跳过代码块/行内代码/`\[[`）、发布校验（返回精确 `line`/`col`）、人机依据兜底判定、`RedactWikiMarkdown` 与后脱敏 `ExtractHeadings`。 |
| `internal/collab/store_test.go` | CRUD、搬家不孤儿、乐观锁 `STALE_WIKI_VERSION`、脱敏与草稿严格隔离单测。 |
| `internal/server/handlers_wiki.go` & `server.go` & `errors.go` & `wiki_api_test.go` | 实现上述 6 个 REST 端点（`STALE_WIKI_VERSION -> 409 Conflict`、`INVALID_WIKI_SYNTAX -> 400 Bad Request` 附 `APIError.Details` 行列号清单）与三层 HTTP 线缆测试矩阵。 |
| `internal/cli/wiki_cmd.go` & `server_cmd.go` & `root.go` & `wiki_cmd_test.go` | `erya server` 自动打开 `<state-dir>/collab.sqlite`（`--in-memory` 用 `:memory:`）；注册 `erya wiki` 与 `erya draft` CLI 命令。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestWiki_PublishProposalApproveAndMovePreservation`：Owner 发布含 `[[rel:invested_in<-ent:qiming|B+轮领投]]`（人类未写 `@obs` 自动生成 `FIRSTHAND_WITNESS` 兜底并回填 `#clm`/`#lnk` 与 `@obs`）与 `[[!rel:...]]`/`[[claim:valuation("3.2亿")|估值]]` 的 `v1` -> 非 Owner 提交修改提案返回 `202` -> Owner 审批发布 `v2` -> 实体从 `/a` 搬家至 `/b` -> 正文与个人草稿 100% 完整保留并自动切换至 `/b` 权限！
2. `TestWiki_DynamicRedactionAndPostRedactTOC`：原文 `## 关于 [[entity:ent:secret]]` 与 `获得 [[rel:invested_in<-ent:secret|B+轮领投]]` 经无权 `user:bob` 读取，TOC 为 `[无权查看]`，关系句渲染为保留 `B+轮领投` 短语 + 脱敏对端实体槽（零真名泄漏）；围栏代码块与 `\[[` 内示例原样保留；`erya wiki` / `erya draft` CLI 闭环绿灯。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestWiki_StaleBaseVersion_Returns409`：基于旧 `base_version` 发布或审批返回 `409 STALE_WIKI_VERSION`。
2. `TestWiki_InvalidSyntaxUnknownPredicateOrAgentMissingObs_Returns400WithLineCol`：发布拼错语法、未导入谓词、或 `AGENT` 提交无 `@obs:<id>` 的 `[[rel:...]]` 均返回 `400 INVALID_WIKI_SYNTAX` + 精确行列号；而相同半成品存 `PUT /api/v1/drafts` 允许成功。
3. `TestWiki_DeleteBoundRelDoesNotSilentlyRetract`：正文删掉已绑定的 `#lnk:<id>` 且未传 `retract_links` 时，原 `PeerLink` 仍保持 `ACTIVE`；显式传 `retract_links` + `reason` 后才执行断开。

### 3.3 对抗性与安全边缘测试（`TestWiki_Adversarial`）
- **同一私有实体多次 Mention-Only 零关联**：同文出现两次 `ent:secret` 渲染为 `anon-1` 与 `anon-2`（不同占位，绝不可通过占位 ID 关联）；未知 `entity_id` fail-closed 脱敏；
- **搬入私密目录后历史版本仍脱敏（`CE-03`）**：`GET /api/v1/wiki/{id}?version=1` 按当前权限实时脱敏或返回 `404`；
- **严禁人类提交者自批 Wiki 提案**：非 Owner 提提案后即被提拔 `PermGovern` 再自批 -> `403 PERMISSION_DENIED`；
- **草稿绝对私有隔离**：即便是 `user:admin` 调 `GET /api/v1/drafts` 也绝不返回 `user:alice` 的草稿。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/... ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`rowserrcheck`、`sqlclosecheck`、`deadcode -test`）。
