# 切片 089：L3 `OverlayService` 与描图纸 CRUD / 批导 / 暂存 / 版本回档 / 说明 / 留言 REST API

> **所属阶段**：Stage 8 · Wave B（L3 控制面写读与协同入口）  
> **前置依赖**：切片 `088`  
> **工作量预算**：`C=4, B=2, L=3 (server.go 803 + handlers_inbox.go 799 = 1602 LOC), S=3, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/server` 构建描图纸控制面服务 `OverlayService` 及完整 REST API（`Eval`/`GraphDiff`/旧 `case_id` `Deprecation` 头由 `090` 承接，`Apply`/Inbox 由 `091` 承接），实现**零全空间 Mangle 推理的高速批导、Working Buffer 暂存、版本回档、作者说明维护与多人多次留言**：

1. **存储装配与 fail-closed 契约（`server.go`）**：
   - 在 `server.Options` 新增可选 `OverlayStore collab.OverlayStore`，并提供 `resolveOverlayStore(opts)`（未显式注入时回退 `opts.CollabStore.(collab.OverlayStore)`，对齐 `resolveDelegationStore`）；同时将其透传给 `inboxHandlers`（供 `091` 无需再改 `server.go`）；`ReviewCommentStore` 由 `opts.CollabStore` 提供；
   - 当 `OverlayStore == nil` 时，所有 `/api/v1/overlays*` 接口 fail-closed 返回 `503 SERVICE_UNAVAILABLE`（`OVERLAY_STORE_UNAVAILABLE`）。

2. **REST 路由集合（挂载于 `/api/v1/overlays`）与精确契约**：
   - `POST /api/v1/overlays`：创建描图纸（必填 `space_path`、`title`，可选 `description_markdown`）；在 `OverlayService.CreateOverlay` 使用 `crypto/rand` 生成 `ov_<12hex>`；缺失空间返回 `404 SPACE_NOT_FOUND`，已归档空间返回 `409 SPACE_ARCHIVED`；安全计算 `base_rev_id`（`rawState == nil || state.NextRevID == 0` 时为 `0`，否则 `state.NextRevID - 1`）；
   - `GET /api/v1/overlays` & `GET /api/v1/overlays/{overlayID}`：按空间/状态列出与查询描图详情（含变更统计、`current_rev`、`has_working_changes`、说明与版本数）；列表结果按调用者 `PermRead` 安全裁剪；
   - `PATCH /api/v1/overlays/{overlayID}/description`：维护作者 Markdown 说明（强制 `expected_description_version` CAS，仅创建者本人或目录 `PermGovern` Owner 可改）；
   - `PUT /api/v1/overlays/{overlayID}/working` & `DELETE /api/v1/overlays/{overlayID}/working`：写入或放弃 Working Buffer（自动暂存）；
   - `POST /api/v1/overlays/{overlayID}/checkpoint`：强制携带 `expected_overlay_rev`（过期返回 `409 STALE_OVERLAY_REVISION`），将 Working Buffer 原子固化为 `v(K+1)`；
   - `POST /api/v1/overlays/{overlayID}/items:batch`：**高速批量导入接口**（单批硬上限 `maxOverlayBatchItems = 1000`，超限或触发 `http.MaxBytesError` 均明确返回 `413 PAYLOAD_TOO_LARGE` 提示分块；`stage_only=false` 时强制携带 `expected_overlay_rev` 直打 `v(K+1)`，`stage_only=true` 时写入 Working Buffer；全程仅做轻量静态校验与 `OverlayStore` 落盘，**零全空间 Mangle 推理**）；
   - `GET /api/v1/overlays/{overlayID}/revisions` & `GET /api/v1/overlays/{overlayID}/diff?from_rev=A&to_rev=B`：版本历史与任意两版增量对比；
   - `POST /api/v1/overlays/{overlayID}/rollback`：非破坏性回档至 `target_rev`（强制 `expected_overlay_rev` CAS，生成 `v(N+1)`）；
   - `POST /api/v1/overlays/{overlayID}/submit-review`：提交进入 `PENDING_REVIEW` 待审态；待审期间仍允许继续暂存/打版/改说明/留言（由 `091` 的 `expected_overlay_rev` CAS 杜绝审旧合新）；
   - `POST /api/v1/overlays/{overlayID}/discard`：整张撤销（仅创建者或目录 `PermGovern` Owner 可执行，底图零修改）；
   - `GET/POST /api/v1/overlays/{overlayID}/comments` & `POST /api/v1/overlays/{overlayID}/comments/{commentID}/resolve`：多次留言、回复、锚点与解决状态（强制由鉴权上下文写入 `author_principal`；终态 `APPLIED`/`DISCARDED` 仅允许读取，禁止追加新留言）。

3. **鉴权、委托凭据与静态校验门禁**：
   - 统一经 `AuthContextFromContext` → `authCtx.EffectiveActorPrincipal()` 提取真实操作主体（缺失时才回退 `principalFromRequest`）；
   - **404 防枚举遮蔽**：调用者对 `overlay.SpacePath` 缺少 `PermRead` 时，所有 `/overlays/{overlayID}*` 一律返回 `404 NOT_FOUND`；
   - **权限矩阵**：未绑定委托凭据的 Agent 受 `EffectivePermissions` + `AgentCeiling` + `EffectiveAgentMode` 约束（`READ_ONLY` 空间拒绝 Agent 建/写/评论描图）；当 `authCtx.Delegation != nil` 时，强制校验 `spacePathWithinPrefix(Delegation.SpacePrefix, overlay.SpacePath)`、拒绝绑定单草稿的凭据（`Delegation.DraftID != ""`），并映射 `draft:read`（读/列表/Diff/读留言）与 `draft:write`（建/写/批导/Checkpoint/回档/提审/撤销/写留言）；`PUT/DELETE /working`、`checkpoint`、`items:batch`、`rollback`、`submit-review` 需 `PermWrite`，`POST /comments` 与 `resolve` 需 `PermRead`（对齐 `handlers_inbox.go`）；
   - **Wiki 静态语法校验**：对 `ItemWikiDoc` 调用真实符号 **`collab.ParseWikiMarkdown(markdown, arity)`**，其中 `arity` 回调合并 `baseSpace + ancestors + 本批/本描图 ItemTermDef` 解析谓词元数，避免同批新建谓词被误杀；语法错误整批回滚返回 `400 INVALID_WIKI_SYNTAX`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/cli/*`、`internal/mcpserver/*`、`web/*`，以及 `internal/server/handlers_space.go` / `handlers_v2_graph.go`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/server.go` | 在 `Options` 增 `OverlayStore`、`resolveOverlayStore` 并注册 `/overlays/*` 路由（存量 803 LOC）。 |
| `internal/server/handlers_inbox.go` | 在 `inboxHandlers` 结构体与 `newInboxHandlers` 增加 `overlayStore` 字段接收注入（存量 799 LOC，供 `091` 零改动 `server.go`）。 |
| `internal/server/overlay_service.go` | 新增文件：L3 `OverlayService` 元数据 CRUD/生命周期/说明/留言编排与委托/404 权限门禁。 |
| `internal/server/overlay_batch.go` | 新增文件：Working Buffer 暂存、批导（含 `ParseWikiMarkdown` 校验与 `maxOverlayBatchItems`）、Checkpoint 与回档逻辑。 |
| `internal/server/handlers_overlay.go` | 新增文件：`/api/v1/overlays/*` HTTP 编解码、`413 PAYLOAD_TOO_LARGE` 与结构化错误映射。 |
| `internal/server/overlay_api_test.go` | 新增文件：基于 `httptest.ResponseRecorder` 的全套契约测试与 `TestOverlayAPI_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `batch_import_and_stage_only_checkpoint_flow`：连续 2 次 `items:batch (stage_only=true)` 灌入 200 个实体与声明（含同批新建谓词的 Wiki 文档），再携带 `expected_overlay_rev` 调 `checkpoint` 合并为干净的 `v1`，断言全程零 `SpaceActor.ApplySpaceMutation` 调用。
2. `working_buffer_put_delete_and_pending_review_continuation`：`PUT /working` 暂存后 `DELETE /working` 放弃；`POST /submit-review` 进入 `PENDING_REVIEW` 后仍允许更新说明、追加多留言人评论并提交新版本 `v2`。
3. `rollback_and_diff_between_revisions`：`v1→v2→v3` 后调 `diff?from_rev=1&to_rev=3` 与 `rollback(target_rev=1, expected_overlay_rev=3)` 生成 `v4`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `stale_overlay_rev_on_checkpoint_batch_and_rollback`（`CE-24`）：`checkpoint`、`items:batch (stage_only=false)`、`rollback` 传入过期 `expected_overlay_rev` 一律返回 `409 STALE_OVERLAY_REVISION`；过期 `expected_description_version` 返回 `409`。
2. `authz_404_masking_and_delegation_constraints`：无 `PermRead` 调用者访问 `/overlays/{id}*` 返回 `404 NOT_FOUND`；`DraftID`-pinned 凭据与越界 `space_prefix` 凭据被 `403` 拒绝；`READ_ONLY` 空间 Agent 建描图返回 `403 AGENT_MODE_READ_ONLY`；非创建者且非 Owner 改说明返回 `403`。

### 3.3 对抗性与边界测试（`TestOverlayAPI_Adversarial`）
- **超批上限与大包体返回 `413`**：单批 `> 1000` 条或超 `4 MiB` 请求体明确返回 `413 PAYLOAD_TOO_LARGE`；
- **语法错误与跨空间夹带整批回滚**：批导中混入非法原语语法或非 `overlay.SpacePath` 实体时整批拒绝且不污染 Working Buffer / 版本链；
- **空 `OverlayStore` 与终态保护**：`OverlayStore == nil` 返回 `503 OVERLAY_STORE_UNAVAILABLE`；`Discard` 后写/暂存/回档/新留言一律返回 `409 OVERLAY_TERMINAL`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
