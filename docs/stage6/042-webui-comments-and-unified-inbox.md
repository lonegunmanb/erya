# 切片 042：PR 行内批注线程与统一待办收件箱聚合（`/api/v1/inbox`，API + CLI）

> **所属阶段**：Stage 6 · Wave B（WebUI 协作底座，100% API / CLI / UI / 未来 MCP 对齐）  
> **SWU 预算**：`C=3 + B=3 + L=0 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `040`、`041`（`internal/collab` SQLite 协作库与 `wiki_proposals`）

---

## 1. 目标与边界

承接 `040`/`041`，完成 PR 行内批注线程与跨目录统一待办聚合，直接支撑 `new-01 [待审核]` 与 `new-02 [⏳ 待我审批]` 1:1 共享数据契约：
1. **PR 行内批注线程（`review_comments`）**：
   - 在 `internal/collab` 中新增 `review_comments` 表，统一支持挂在 `SpaceActor` `PendingRevision`（`target_kind="SPACE_PENDING"`）与 `WikiProposal`（`target_kind="WIKI_PROPOSAL"`）上的多轮行内批注：
     - 字段：`comment_id`、`space_path`、`target_kind`、`target_id`（`pending_id` / `proposal_id`）、`parent_comment_id`（可选回复线程）、`anchor_ref`（段落/变更定位符）、`body`、`author_principal`、`resolved`、`resolved_by`、`created_at`；
   - REST 端点：
     - `GET /api/v1/spaces/pending/{pendingID}/comments?space=<p>&target_kind=<SPACE_PENDING|WIKI_PROPOSAL>`
     - `POST /api/v1/spaces/pending/{pendingID}/comments`
     - `POST /api/v1/spaces/pending/{pendingID}/comments/{commentID}/resolve`（`{"space_path":"...","resolved":bool}`，**`resolved` 不可加 `omitempty`！**）；
2. **统一待办收件箱聚合端点（`GET /api/v1/inbox`）**：
   - 仅遍历当前调用者具备人类管理权（`PermGovern`）的**活跃目录**，有界聚合 4 类待审单：
     1. `PEER_LINK_SOURCE`（`PENDING_SOURCE` 跨目录连入申请，含 `link_id`、`version`、`source`/`target`/`predicate`）；
     2. `PEER_LINK_TARGET`（`PENDING_TARGET` 跨目录连入/修改重审申请，标注是否修改重审）；
     3. `SPACE_PENDING`（各目录 `PendingQueue` 中的非 Owner PR 与 `[Bot]` 待审单，使用 `033` 新增的 `PendingRevision.TargetEntityIDs` 支持精确 `entity_id` 过滤，并附带未解决批注数 `unresolved_comment_count`！）；
     4. `WIKI_PROPOSAL`（`040`/`041` 待审 Wiki 正文提案，**必须附带经脱敏的 `pending_ledger_adds`、`retract_links` 结构化清单**与 `unresolved_comment_count`，确保审阅者清晰看到正文附带的新增与撤回关系，绝不盲批！）；
   - 查询参数：`space`（可选）、`entity_id`（可选）、`kind`（可选）、`limit`（默认 `50`，硬上限 `200`，防无界响应！）；
3. **统一 CLI 命名空间（与 Stage 5 `erya space review` 完全对齐）**：
   - `erya space pending comment list <space-path> <pending-id>`
   - `erya space pending comment add <space-path> <pending-id> --body <text> [--anchor <ref>] [--parent <id>]`
   - `erya space pending comment resolve <space-path> <pending-id> <comment-id> --resolved=true|false`
   - `erya inbox list [--space <p>] [--entity <id>] [--kind <k>] [--limit <n>]`。

- **严禁触碰**：Blob 网关（`043`）、归档回收站（`044`–`045`）、`web/` 前端。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/collab/comments.go` & `comments_test.go` | `review_comments` 表 DDL、创建/回复/列表/解决/重开与未解决计数统计。 |
| `internal/server/handlers_inbox.go` & `server.go` & `inbox_api_test.go` | 实现评论 3 端点与有界 `GET /api/v1/inbox` 聚合端点及三层 HTTP 测试矩阵。 |
| `internal/cli/inbox_cmd.go` & `space_cmd.go` & `root.go` & `inbox_cmd_test.go` | 挂载 `erya space pending comment ...` 与 `erya inbox list` CLI 命令及单测。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestInbox_AggregatesAll4PendingKindsAndFiltersBySpaceAndEntity`：同库构造 `PENDING_SOURCE`、`PENDING_TARGET`、Space PR（含 `TargetEntityIDs`）与 Wiki Proposal 并挂批注，验证 `GET /api/v1/inbox` 全量返回、按 `space=` 与 `entity_id=` 精准筛选、并准确返回 `unresolved_comment_count`；验证 `erya inbox list` 与 `erya space pending comment` CLI 闭环。
2. `TestComments_ReplyResolveAndReopen_HappyPath`：创建根批注 -> 回复 -> `resolved=true` -> `resolved=false` 重新打开，计数实时准确。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestComments_BlankBodyOrMissingSpace_Returns400`：空白正文或未知 `target_kind` 返回 `400`。
2. `TestInbox_LimitClampedOrInvalid_Returns400`：`limit < 0` 返回 `400`，超大 `limit` 裁剪至 `200`。

### 3.3 对抗性与安全边缘测试（`TestInboxComments_Adversarial`）
- **无管理权与 `VaultFence` 零泄漏**：`user:bob` 仅有 `/public` 读权（无 `PermGovern`），调 `GET /api/v1/inbox` 返回空数组，绝不泄漏 `/vault` 或他人目录待审项；
- **非读权者不可向他人私密目录待审单发批注**：`user:bob` 向 `/vault` 的 `pendingID` 调 `GET`/`POST /comments` 一律返回 `404` / `403`；
- **已归档或不存在空间静默忽略**、SQL 参数化零注入。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/... ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
