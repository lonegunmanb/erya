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
2. **Wiki 正文 PR 完整闭环（`wiki_proposals`）**：
   - Owner（当前归属目录人类 `PermGovern`）调 `PUT /api/v1/wiki/{entityID}` -> 校验 `base_version` 乐观并发（冲突返回 `409 STALE_WIKI_VERSION`），直接发布新版本（`200 OK`）；
   - 非 Owner / 外部 `PermRead` 读者 / `REVIEW_REQUIRED` Agent 调 `PUT /api/v1/wiki/{entityID}` -> 写入 `wiki_proposals` 表（字段：`proposal_id`、`entity_id`、`linked_pending_id`（可选，关联同一轮 `SpaceActor` 声明 PR）、`base_version`、`proposed_markdown`、`summary`、`author_principal`、`status`、`review_comment`、`reviewed_by`），返回 `202 Accepted`；
   - 审批接口 **`POST /api/v1/wiki/proposals/{proposalID}/review`**（与 `erya wiki review`）：仅限当前归属目录人类 Owner（`PermGovern`）执行，**严禁人类提交者自批自己的提案**，强制非空 `comment`；批准时检查 `base_version` 仍为最新（否则 `409 STALE_WIKI_VERSION`）并原子发布新 `WikiDocument` 版本！
3. **服务端按读者当前权限动态脱敏（非正则括号扫描器，防 Deanonymization）**：
   - `RedactWikiMarkdown(cat, caller, viewerSpace, rawMarkdown)` 使用确定性非正则括号状态机解析 `[[entity:<id>|label]]`（Mention-Only）、`[[claim:<space>:<claim_id>|label]]`、`[[obs:<space>:<obs_id>|label]]`；
   - **安全铁律**：
     - 对未知/未注册 `entity_id` **fail-closed 脱敏**（绝不原样放行）；
     - 有可见跨目录 `PeerLink` 的不可读实体 -> `[[opaque:opaque:<link_id>|[无权查看]]]`；
     - **Mention-Only 不可读实体** -> 每次出现分配递增单次序号 `[[opaque:anon-1|[无权查看]]]`、`[[opaque:anon-2|[无权查看]]]`（**即使同一私有实体在同一篇文章里出现两次，也分配不同序号 `anon-1`/`anon-2`，零同文及跨文关联哈希泄漏！**）；
     - 不可读依据 -> `[[redacted_obs|[受限依据]]]`；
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
| `internal/collab/redact.go` | 确定性非正则括号扫描器 `RedactWikiMarkdown` 与后脱敏 `ExtractHeadings`。 |
| `internal/collab/store_test.go` | CRUD、搬家不孤儿、乐观锁 `STALE_WIKI_VERSION`、脱敏与草稿严格隔离单测。 |
| `internal/server/handlers_wiki.go` & `server.go` & `errors.go` & `wiki_api_test.go` | 实现上述 6 个 REST 端点（`STALE_WIKI_VERSION -> 409 Conflict`）与三层 HTTP 线缆测试矩阵。 |
| `internal/cli/wiki_cmd.go` & `server_cmd.go` & `root.go` & `wiki_cmd_test.go` | `erya server` 自动打开 `<state-dir>/collab.sqlite`（`--in-memory` 用 `:memory:`）；注册 `erya wiki` 与 `erya draft` CLI 命令。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestWiki_PublishProposalApproveAndMovePreservation`：Owner 发布 `v1` -> 非 Owner 提交修改提案返回 `202` -> Owner 审批发布 `v2` -> 实体从 `/a` 搬家至 `/b` -> `GET /api/v1/wiki/{id}` 与个人草稿 100% 完整保留并自动切换至 `/b` 权限！
2. `TestWiki_DynamicRedactionAndPostRedactTOC`：原文 `## 关于 [[entity:ent:secret|机密公司]]` 经无权 `user:bob` 读取，正文与返回的 `headings` TOC 均为 `[无权查看]`，零原名泄漏；`erya wiki` / `erya draft` CLI 闭环绿灯。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestWiki_StaleBaseVersion_Returns409`：基于旧 `base_version` 发布或审批返回 `409 STALE_WIKI_VERSION`。
2. `TestWiki_OversizedOrDirectUnauthorized_Returns400Or404`：`> 1 MiB` 返回 `400`，无权访问 `GET /api/v1/wiki/<vault-ent>` 返回 `404`。

### 3.3 对抗性与安全边缘测试（`TestWiki_Adversarial`）
- **同一私有实体多次 Mention-Only 零关联**：同文出现两次 `ent:secret` 渲染为 `anon-1` 与 `anon-2`（不同占位，绝不可通过占位 ID 关联）；未知 `entity_id` fail-closed 脱敏；
- **搬入私密目录后历史版本仍脱敏（`CE-03`）**：`GET /api/v1/wiki/{id}?version=1` 按当前权限实时脱敏或返回 `404`；
- **严禁人类提交者自批 Wiki 提案**：非 Owner 提提案后即被提拔 `PermGovern` 再自批 -> `403 PERMISSION_DENIED`；
- **草稿绝对私有隔离**：即便是 `user:admin` 调 `GET /api/v1/drafts` 也绝不返回 `user:alice` 的草稿。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/... ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`rowserrcheck`、`sqlclosecheck`、`deadcode -test`）。
