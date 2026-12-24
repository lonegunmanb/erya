# 切片 065：L3 草稿协同 REST/WS 接口、双版本 CAS 发布与独立草稿 CLI

> **所属阶段**：Stage 7 · Wave C（L3 草稿协同控制面与 CLI 对齐）  
> **前置依赖**：切片 `063`、`064`  
> **工作量预算**：`C=3, B=2, L=1 (handlers_wiki.go 1192 + event_hub.go 288 = 1480 LOC), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

将 `063` 统一委托鉴权与 `064` 协同草稿内核暴露为完整的 REST、WebSocket 与独立 CLI 文件（避免与 `062` 并发修改 `internal/cli/wiki_cmd.go`），并落实第 10.4 节的双版本 CAS 原子发布护栏：
1. **统一可寻址草稿协同 REST API**（全部经 `063` 三重交集门禁）：
   - `GET /api/v1/drafts/{draftID}`、`PUT /api/v1/drafts/{draftID}`（`expected_rev` 严格乐观锁，同步返回非阻塞 `diagnostics[]`、`publishable` 与原语指纹大纲，半成品语法仍返回 `200 OK`）与 **`DELETE /api/v1/drafts/{draftID}?expected_rev=...`**（强制带版本乐观锁，缺失或过期返回 `409 STALE_DRAFT_REVISION`）；
   - `POST /api/v1/drafts/{draftID}/deltas` & `GET /api/v1/drafts/{draftID}/deltas?after_rev=...`：供 `@codemirror/collab` 提交/拉取 UTF-16 增量，历史被裁剪返回 `410 HISTORY_PRUNED`（附最新权威全文与 `draft_rev`）及幂等回执查询 `GET /api/v1/drafts/{draftID}/receipts/{opID}`；
   - `POST /api/v1/drafts/{draftID}/patch`：执行 `064` 原子语义补丁（含 `operation_id` 与四条件门禁）；
   - 既有按 `entity_id` 路径的 `PUT/DELETE /api/v1/drafts` 强制升级为版本原子校验，彻底移除无条件覆盖。
2. **双版本原子 CAS 发布（落实 10.4 P0 与 `CE-16`）**：
   - `POST /api/v1/wiki/{id}/publish-draft` 接受 `{draft_id, expected_draft_rev, expected_document_version, summary}`，原子核对草稿版本与正式文档版本后将对应正文**冻结为不可变提案快照**送入既有发布/审批 Saga；任一版本不符返回 `409`；保留既有直接提交完整正文接口；审核期间继续编辑草稿绝不改变已提交提案内容。
3. **L3 瞬态 `/api/v1/ws` `draft_updated` 扇出与独立 CLI 文件**：
   - 仅在 SQLite 事务提交成功后，经 `event_hub.go` 按 `owner_user_id` 及其已授权草稿范围向在线连接推送瞬态 `{"kind":"draft_updated","draft_id":...,"draft_rev":...,"editor_principal":...,"changes":[...]}`，**严禁写入 L2 `EventJournalActor`**；
   - 在独立新增文件 `internal/cli/draft_collab_cmd.go` 中交付 `erya draft get/patch/put/delete/publish` 子命令（零触碰 `wiki_cmd.go`）。

**严禁触碰**：`EventJournalActor`、`internal/cli/wiki_cmd.go`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/handlers_wiki.go` | 升级既有草稿端点为 `063` 统一门禁与原子版本校验，新增双版本 CAS 发布（存量 1192 LOC）。 |
| `internal/server/handlers_draft_collab.go` | 新增文件：`/drafts/{draftID}` 读写删、`/deltas`、`/patch` 与 `/receipts/{opID}` 处理器。 |
| `internal/server/event_hub.go` | 增加按授权范围过滤的瞬态 `draft_updated` 扇出通道（存量 288 LOC）。 |
| `internal/cli/draft_collab_cmd.go` | 新增文件：`erya draft get/patch/put/delete/publish` 独立 CLI 文件。 |
| `internal/server/draft_collab_api_test.go` | 新增文件：双版本 CAS、`DELETE` 乐观锁、WS 授权裁剪与 `TestDraftCollabAPI_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `draft_delta_and_patch_broadcast_transient_ws_without_journal_write`：提交增量与语义补丁后，授权 WS 连接收到精确 `changes[]` 帧，同时断言 L2 `EventJournalActor` 游标零增长。
2. `dual_cas_publish_freezes_immutable_proposal_snapshot`：发布 `v12` 进入待审队列后立即将草稿改写到 `v14`，审阅端看到的提案正文仍精确为 `v12`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `concurrent_agent_save_v13_blocks_user_publish_v12`（`CE-16`）：Agent 抢先写入 `v13` 后，用户携带 `expected_draft_rev=12` 发布返回 `409 STALE_DRAFT_REVISION`，绝不误发 `v13`。
2. `delete_draft_with_stale_expected_rev_returns_409`：`DELETE /api/v1/drafts/{draftID}` 携带过期版本返回 `409`，不误删新修改。
3. `pruned_delta_query_returns_410_with_authoritative_snapshot`：拉取已裁剪版本返回 `410 HISTORY_PRUNED` 及最新全文。

### 3.3 对抗性与边界测试（`TestDraftCollabAPI_Adversarial`）
- **WS 单草稿委托隔离**：仅获草稿 A 授权的 WS 订阅绝不收到草稿 B 的 `draft_updated` 帧；
- **事务回滚不误广播**：模拟数据库写入失败时断言零 WS 广播发出。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
