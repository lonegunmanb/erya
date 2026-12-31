# 切片 111a：L3 文档/外链投递 REST API 与 `server_cmd.go` 调度器装配

> **所属阶段**：Stage 9 · Wave C（L3 REST 投递控制面与服务端装配；CLI 与 MCP 表面已独立拆分至切片 `111b`）  
> **前置依赖**：切片 `106b`、`110a`、`110b`  
> **工作量预算**：`C=2, B=2, L=3 (server.go 837 + server_cmd.go 911 = 1748 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

围绕 `110b` 的 `IngestDispatcher` 与 `106b` 的 `ValidateExternalURL`，在 `internal/server` 落地完整的文档/外链知识编译 REST API，并在 `internal/cli/server_cmd.go` 完成 `serverOpts.IngestDispatcher` 真实装配（消除跨片空指针断链）：

1. **`Options.IngestDispatcher` 挂载与 `server_cmd.go` 真实注入（`internal/server/server.go` + `internal/cli/server_cmd.go`）**：
   - 在 `internal/server/server.go`（837 LOC）的 `Options` 新增可选 `IngestDispatcher ingest.IngestDispatcher`，薄挂载 3 条 `/api/v1/overlays/ingest*` 路由；
   - 在 `internal/cli/server_cmd.go`（911 LOC）的 `(*serverInstance).buildHandler` 将 `110b` 构造的 `inst.ingestDispatcher` 注入 `serverOpts.IngestDispatcher`（当 `--disable-nib` 或默认 `--in-memory` 时为 `nil`，路由自动返回 `503 NIB_UNAVAILABLE`）。

2. **REST API 处理器与全量安全门禁（`internal/server/handlers_ingest.go`）**：
   - **全路由禁止委托递归（覆盖 REST、CLI 与 MCP）**：在 `/api/v1/overlays/ingest*` 全部 3 条路由入口显式校验 `if authCtx.Delegation != nil { WriteError(w, http.StatusForbidden, ErrCodeForbidden, ...); return }`，同时阻断纯 `erya_dlg_` 与 `Bearer + X-Erya-Delegation-Token` 组合调用，防止受托 Agent 递归派生新抽取任务或取消任务（与 `110a` 完全一致）；
   - **`POST /api/v1/overlays/ingest`**：提交单篇（`SINGLE_DOC`）或专题批次（`TOPIC_BATCH`）知识编译任务：
     - `IngestDispatcher == nil` 时立即 fail-closed 返回 `503 NIB_UNAVAILABLE`；
     - 校验 `space_path` 存在、未归档、调用者具备 `PermWrite` 且 Agent 非 `READ_ONLY`；
     - **`OwnerUserID` 归属解析（防 `PrincipalAgent` 签发失败）**：
       - 若调用者为 `PrincipalUser`，`spec.OwnerUserID = principal.IdentityID`；
       - 若调用者为非委托 `PrincipalAgent`（通过 `PermWrite` 且非 `READ_ONLY`），**强制要求 `principal.OnBehalfOfUser != ""`**（缺省无归属 Agent 直接 `403 FORBIDDEN`），并设置 `spec.OwnerUserID = principal.OnBehalfOfUser` 供 `110b` 签发 15 分钟 Worker 委托令牌；
     - 校验 `sources[]`（`1 <= len <= 20`，每项严格二选一 `blob_id`+`filename` 或 `external_url`）：
       - **入口即刻防 SSRF（`CE-29`）**：对每条 `external_url` 立即调用 `106b` 的 `ValidateExternalURL`，命中私网/`127.0.0.1`/`169.254.169.254`/非法协议直接返回 **`400 FORBIDDEN_EXTERNAL_URL`**，绝不投递到 `nib`；
       - **跨空间附件防窃取（防 Confused-Deputy）**：对每条 `blob_id` 先按 `domain.CanCallerReadObject(cat, principal, meta.SpacePath, meta.SpacePath, meta.Visibility)` 校验存在且可读（缺失或无权统一返回 **`404 NOT_FOUND`** 防存在性探测），再**强校验 `meta.SpacePath == normalizedSpacePath`**（精确等于目标空间，禁止子空间或兄弟空间附件越界混入；可读但异空间返回 **`400 INVALID_INPUT`**）；
     - 投递 `IngestDispatcher.SubmitIngest(ctx, spec)` 返回 `202 Accepted`（`{ task_id, space_path, idempotency_key, status: "QUEUED" }`）；
   - **`GET /api/v1/overlays/ingest/{taskID}`**：
     - 读取 `TaskStatus`（含 `110b` 冻结的 `SpacePath`、`AuthorPrincipal`、`OverlayID`、`Status` 与脱敏 `ErrorSummary`）；
     - 按 `task.SpacePath` 校验 `PermRead`（无权或任务不存在统一返回 **`404 NOT_FOUND`** 防枚举）；
   - **`POST /api/v1/overlays/ingest/{taskID}/cancel`**：
     - **先 `PermRead` 防 IDOR 存在性探测**：无 `task.SpacePath` `PermRead`（或任务不存在）一律返回 **`404 NOT_FOUND`**；
     - 具备 `PermRead` 后校验调用者为任务发起人（`AuthorPrincipal` 匹配）或目标空间 `PermGovern` Owner，否则返回 **`403 FORBIDDEN`**；通过后调用 `CancelIngest` 立即触发 `RevokeDelegation`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/mcpserver/*`、`internal/cli/overlay_*.go`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/server.go` | 在 `Options` 增加可选 `IngestDispatcher` 并薄挂载 `/api/v1/overlays/ingest*` 路由（存量 837 LOC）。 |
| `internal/cli/server_cmd.go` | 在 `(*serverInstance).buildHandler` 将 `inst.ingestDispatcher` 注入 `serverOpts.IngestDispatcher`（存量 911 LOC）。 |
| `internal/server/handlers_ingest.go` | 新增文件：`/api/v1/overlays/ingest*` 提交（SSRF/跨空间附件/归属人/禁止委托校验）、状态查询与防 IDOR 取消处理器。 |
| `internal/server/handlers_ingest_test.go` | 新增文件：REST 投递、SSRF 拦截、跨空间附件拒绝、IDOR 404/403、委托递归拦截、503 降级与 `TestIngestAPI_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `rest_ingest_submit_status_and_cancel_happy_path`：上传合法同空间 `.md` 附件 + 1 条公网 URL 投递 `TOPIC_BATCH`，断言返回 `202` + `task_id`；查询 `GET /ingest/{taskID}` 返回 `SUCCEEDED` 与 `overlay_id`；对排队任务调 `/cancel` 成功取消。
2. `rest_ingest_attributed_agent_resolves_owner_user_id`：非委托且携带 `OnBehalfOfUser` 的 `PrincipalAgent` 投递时正确解析 `spec.OwnerUserID = principal.OnBehalfOfUser`；无 `OnBehalfOfUser` 的孤立 Agent 返回 `403`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `rest_ingest_blocks_ssrf_url_before_dispatch`（`CE-29`）：投递 `http://169.254.169.254/latest/meta-data/` 或 `http://127.0.0.1:8080/` 直接返回 `400 FORBIDDEN_EXTERNAL_URL`，断言 `IngestDispatcher.SubmitIngest` 调用次数 `== 0`。
2. `rest_ingest_blocks_cross_space_and_unreadable_blobs`：引用异空间（含子空间 `/spaceA/secret`）可读 `blob_id` 返回 `400 INVALID_INPUT`；引用无权读取或不存在的 `blob_id` 统一返回 `404 NOT_FOUND`。
3. `rest_ingest_503_when_dispatcher_nil_and_403_on_read_only_agent`：`IngestDispatcher == nil` 返回 `503 NIB_UNAVAILABLE`；`READ_ONLY` 空间 Agent 投递返回 `403 AGENT_MODE_READ_ONLY`。

### 3.3 对抗性与边界测试（`TestIngestAPI_Adversarial`）
- **IDOR 404 防探测与跨用户取消 403**：无目标空间 `PermRead` 查 `/ingest/{taskID}` **或**调 `/ingest/{taskID}/cancel` 均统一返回 `404 NOT_FOUND`；具 `PermRead` 但非发起人且非目录 `PermGovern` Owner 调 `/cancel` 返回 `403 FORBIDDEN`；
- **双重委托拦截**：纯 `X-Erya-Delegation-Token` 以及 `Bearer + X-Erya-Delegation-Token` 调用 `/overlays/ingest*` 全部返回 `403 FORBIDDEN`；
- **超上限批次与空来源拒绝**：`sources` 为空或 `> 20` 份材料返回 `400 INVALID_INPUT`；同时填 `blob_id` 与 `external_url` 返回 `400`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/server -run TestIngestAPI ./internal/cli -run TestServerNib` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
