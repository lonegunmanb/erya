# 切片 041：Wiki 正文 REST API、确定性跨 Actor 账本同步 Saga、水合响应与 `erya wiki/draft` CLI

> **所属阶段**：Stage 6 · Wave B（承接 `040`，100% API / CLI / UI / 未来 MCP 对齐）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `040`（`internal/collab`）

---

## 1. 目标与边界

将 `040` 的纯 `internal/collab` 引擎接入控制面 `internal/server` 与 `internal/cli`，解决跨 Store 原子性、幂等重试、部分可见编辑保护、跨目录 `!rel`/`<-` 规则与前端 N+1 水合问题：
1. **水合读取响应与部分可见编辑硬保护（解决 B-2 与 M-4）**：
   - **`GET /api/v1/wiki/{entityID}?version=<n>`**：校验当前归属目录读权（无权一律 `404`），返回单次请求完备水合 JSON（零 N+1 查询，全部 Map 经权限严格裁剪）：
     ```json
     {
       "entity_id": "...", "owner_space_path": "...", "version": 2,
       "content_markdown": "...", "headings": [{"level":2,"id":"h2-1","text":"..."}],
       "has_redacted_content": false, "has_user_draft": true,
       "entities": {"ent:a": {"name":"...","visibility":"PUBLIC","space_path":"/a"}},
       "claims": {"clm-1": {"predicate":"...","polarity":"POSITIVE","status":"SUPPORTED"}},
       "links": {"lnk-1": {"status":"ACTIVE","version":1,"predicate":"..."}},
       "observations": {"obs-1": {"title":"...","media_category":"DOCUMENT","blob_id":"...","external_url":"...","timestamps":[]}}
     }
     ```
   - **部分可见页禁全文覆盖（B-2 防覆盖毁数据/防泄密）**：当 `PUT /api/v1/wiki/{entityID}` 调用者对当前最新版本存在 `has_redacted_content == true` 时，**严格返回 `403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN`**（引导非授权读者改为发表 PR 评论或联系有全权限编辑者，绝不既不泄密又毁掉原文档中的隐藏引用！）。
2. **严格三阶段确定性跨 Actor 同步 Saga（解决 B-1 与 B-4）**：
   - **Phase 1（只读预检，零副作用）**：
     - 校验 `AgentMode`：`READ_ONLY` 目录拒绝 `AGENT`（`403 AGENT_MODE_READ_ONLY`）；`AUTOPILOT` `AGENT`（携合法 `@obs`）直写 `200`；`REVIEW_REQUIRED` `AGENT` 与非 Owner 人类提交 `wiki_proposals`（`202`）；
     - 解析并校验四原语语法 + 谓词（仅限当前目录 + 显式 `Imports`）+ 元数/角色；错误返回 `400 INVALID_WIKI_SYNTAX` + **`APIError.Details: {"errors": [{"line":n,"col":n,"code":"...","message":"..."}]}`**；
     - 校验全部用户显式传入的 `@obs:<id>` 均在 `ownerSpace` 中处于 `IsObservationActive` 活跃态；
     - **人机区分依据**：人类未附 `@obs` 时标记需生成 1 条本版本共享兜底 `FIRSTHAND_WITNESS` Observation（`SourceID: "wiki:<entity_id>:v<ver>"`, 安全非敏感 `Excerpt: "Wiki edit v<ver> by <user_id>"` —— **绝不摘抄周边正文防泄密！**）；`AGENT` 缺 `@obs` 硬拒绝 `400`；
     - **跨目录 `!rel` 与 `<-` 规则（B-1）**：
       - 跨目录 `[[!rel:...]]`（负向反证）**绝不创建 `PeerLink`**，一律创建本目录 `NEGATIVE` `Claim` 并回填 `#clm:<id>`；
       - 正向跨目录 `[[rel:...]]` 先建底层 `Claim` 再建 `PeerLink`，回填复合锚点 **`#clm:<cid>#lnk:<lid>`**；
       - 新建跨目录反向 `<-` `PeerLink` 要求调用者对源实体所属目录拥有 `PermWrite`/`PermGovern`（否则明确返回 `403 PERMISSION_DENIED` 引导改用 `->` 或在源目录发起！）；
     - **防伪造绑定与防混淆代理（B-4）**：校验所有已绑定 `#clm:`/`#lnk:` 均真实存在、属于当前 `entityID` 且谓词/方向/对端与账本一致（防篡改正文与账本脱节！）；校验所有 `retract_links` 均确在 `base_version` 中存在、已在新正文中移除、属于当前 `entityID` 且带非空 `reason`！
   - **Phase 2（确定性幂等 ID）**：按 `(entity_id, target_version, op_index)` 生成确定性 ID（`obs-wiki-<entity>-v<ver>`、`clm-wiki-<entity>-v<ver>-<idx>`、`lnk-wiki-<entity>-v<ver>-<idx>`、`tb-wiki-<entity>-v<ver>-<idx>`），确保重试由 `SpaceLedger` 内容幂等吸收、绝不虚增独立证据根！
   - **Phase 3（原子 Lease -> Actor 写入 -> 提交版本）**：
     - 对 `wiki_proposals` 先原子切状态 `PENDING -> APPROVING`（防并发双批），直写则取按 `entity_id` 串行互斥锁；**若后续 Phase 3 发生瞬态 Actor 故障或提交失败，必须在返回错误前将 `APPROVING` 回滚为 `PENDING`（依赖 Phase 2 确定性 ID 安全幂等重试），杜绝提案永久卡死在 `APPROVING` 态！**
     - PR 审批（`POST /api/v1/wiki/proposals/{id}/review`）须在审批时刻**重跑完整 Phase 1 预检**（应对提交与审批之间发生 `MoveEntity` 或 `base_version` 漂移！），仅限当前归属目录人类 `PermGovern` 审批且严禁人类提交者自批，由 `reviewer`（`PermGovern`）代表提交 `SpaceActor` 变更并在 `Summary` 记录原提交者；
     - 依次写 `SpaceActor`（`Observation` + `Claim` + `Tombstone`）、写 `SpaceCatalogActor`（`PeerLink` 提议 / 撤回；撤回 `kind:"peer_link"` 时同时对绑定 `#clm:<cid>` 追加墓碑防止孤儿支撑声明！），最后将回填 `#clm`/`#lnk`/`@obs` 后的正文原子写入 `wiki_documents` `v+1` 并将提案切为 `APPROVED`！
3. **草稿与提案查询安全过滤（解决 m-2）**：
   - `GET /api/v1/drafts` 仅返回当前用户草稿，且按 `CanCallerReadObject` 实时过滤已搬入 `VaultFence`/`PRIVATE` 的草稿（`CE-03`）；
   - `GET /api/v1/wiki/proposals?entity_id=&space=&status=` 校验读权/管理权，所有返回正文及 `pending_ledger_adds`/`retract_links` 均经 `RedactWikiMarkdown` 脱敏！
4. **配套 `erya` CLI（`internal/cli/wiki_cmd.go`）**：`erya wiki get|put|proposals|review`、`erya draft list|get|put|rm`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/server/handlers_wiki.go` & `wiki_sync.go` | 实现 6 个 REST 端点（`GET/PUT /api/v1/wiki/{entityID}`、`GET /api/v1/wiki/proposals`、`POST /api/v1/wiki/proposals/{id}/review`、`GET/PUT/DELETE /api/v1/drafts`）、单次水合装配与三阶段确定性跨 Actor Saga。 |
| `internal/server/server.go` & `errors.go` & `wiki_api_test.go` | 注册路由与状态码映射（`STALE_WIKI_VERSION -> 409`、`INVALID_WIKI_SYNTAX -> 400`、`PARTIAL_VISIBILITY_EDIT_FORBIDDEN -> 403`）及完整 HTTP 三层测试矩阵。 |
| `internal/cli/wiki_cmd.go` & `server_cmd.go` & `root.go` & `wiki_cmd_test.go` | `erya server` 自动打开 `<state-dir>/collab.sqlite`（`--in-memory` 用 `:memory:`）；注册 `erya wiki` 与 `erya draft` CLI。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestWikiAPI_OwnerPublishBackfillHydrationAndMovePreservation`：Owner 发布含正向跨目录 `[[rel:...]]`、负向跨目录 `[[!rel:...]]`（仅建本地 `NEGATIVE` `Claim` 不建 `PeerLink`！）、单实体 `[[claim:...]]` 的 `v1` -> 验证自动回填 `#clm:#lnk`、`@obs`（仅 1 条安全摘要 Observation）与水合 Map -> 实体搬家至 `/b` -> 正文与草稿零丢失。
2. `TestWikiAPI_NonOwnerProposalApproveAndRetractLinks`：非 Owner 提交含新关系与 `retract_links` 的 Wiki PR（`202`）-> Owner 审阅批准 -> 原子回填并撤销对应 `PeerLink` + 支撑 `Claim`；验证 `erya wiki` / `erya draft` CLI 闭环。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestWikiAPI_InvalidSyntaxAgentMissingObsOrDeadObs_Returns400DetailsErrors`：拼错语法、未导入谓词、Agent 缺 `@obs` 或传入已撤回/跨空间 `@obs` 均返回 `400 INVALID_WIKI_SYNTAX` + `details.errors[{line,col,code,message}]`。
2. `TestWikiAPI_StaleVersionOrReverseLinkWithoutSourceWrite_Returns409Or403`：旧 `base_version` 返回 `409 STALE_WIKI_VERSION`；跨目录 `<-` 无源目录写权返回 `403`。

### 3.3 对抗性与安全边缘测试（`TestWikiAPI_Adversarial`）
- **部分可见页禁覆盖（B-2）**：含脱敏内容的页面，无全权限用户调 `PUT /api/v1/wiki/{id}` 严格返回 `403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN`；手写 `[[opaque:anon-1|...]]` 返回 `400 INVALID_WIKI_SYNTAX`；
- **防混淆代理 `retract_links` 与篡改绑定 ID（B-4）**：PR 夹带非本页/非 `base_version` 的 `claim_id`/`link_id`，或把已绑定 `#lnk:l-1` 谓词偷偷改成 `controlled_by` -> 一律 `400` 拦截；
- **重试幂等不虚增独立根**：模拟 `collab.sqlite` 落盘前重试发布，断言确定性 ID 保证底层独立根计数仍为 `1`；
- **审批期间实体搬家重验**、**草稿 `CE-03` 搬入私密目录后自动隐藏**、**`READ_ONLY` 拒绝 `AGENT`** 与 **人类禁自批**。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`deadcode -test`）。
