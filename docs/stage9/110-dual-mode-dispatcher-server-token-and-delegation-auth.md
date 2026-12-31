# 切片 110a：`0600 server.token` 持久化、CLI 自动读取与 `erya_dlg_` 受限 REST 直通鉴权

> **所属阶段**：Stage 9 · Wave C（`server.token` 持久化与委托受限直通鉴权；双模式 `nib` 调度器与 `server_cmd.go` 装配已拆分至切片 `110b`）  
> **前置依赖**：切片 `105`、`109`  
> **工作量预算**：`C=3, B=2, L=3 (server_auth.go 53 + config.go 281 + root.go 340 + auth.go 205 + server.go 837 + handlers_blob.go 576 = 2292 LOC), S=4, G=0 => SWU=12`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

落实「不锁死人类 CLI/WebUI + Worker 零接触主 `server.token` + 全路由严格 `SpacePrefix` 隔离」的安全鉴权闭环（修复对抗审查 **F6**）：

1. **`0600 <state-dir>/server.token` 持久化与本地 CLI 安全自动读取（`internal/cli/server_auth.go` + `internal/cli/config.go` + `internal/cli/root.go`）**：
   - 在 `internal/cli/server_auth.go`（53 LOC）新增 `EnsurePersistedServerToken(stateDir string) (token string, created bool, tokenPath string, err error)`：
     - 若 `<state-dir>/server.token` 已存在且非空直接复用；否则经 `crypto/rand` 生成 32 字节高熵随机 Token 并以 **`0600`** 权限原子落盘（绝不写入环境变量、绝不在日志打印明文 Token）；
   - 在 `internal/cli/root.go`（340 LOC）的 `registerGlobalFlags` 新增全局持久化旗标 `--state-dir`（默认空，与 `erya server --state-dir` 统一）；
   - 在 `internal/cli/config.go`（281 LOC）的 `ResolveConfig` 接入安全回退：仅当 `--token` / `ERYA_TOKEN` 均未设置 **且** `--delegation-token` 未设置 **且**（`--server` 指向 loopback 地址 **或** 调用方显式传入 `--state-dir`）时，自动读取 `<state-dir>/server.token`，确保本地 Token 绝不会误泄漏至无关远端 `--server`（`CE-29`）。

2. **显式 `(Method, RoutePattern)` 白名单 `erya_dlg_` 纯委托 REST 直通鉴权（`internal/server/delegation_rest_auth.go` + `internal/server/auth.go` + `internal/server/server.go`）**：
   - **现状阻断**：`server.go:117-131` 的 `apiAuth`（`mcpDelegationAwareAuthenticator`）同时护卫两组 `/api/v1` 路由（含 `GET /api/v1/blobs/{blobID}` 所在的首组），且仅在 `mcpInternalDelegationDispatchKey{}` 存在时接受纯 `X-Erya-Delegation-Token`；
   - 在新增 `internal/server/delegation_rest_auth.go` 实现统一 `restDelegationAwareAuthenticator` 并在 `internal/server/server.go`（837 LOC）注入至 `apiAuth`（覆盖全部两组 `/api/v1` 路由），配合 `internal/server/auth.go`（205 LOC）的 `DelegationMiddleware`：
     - **严禁通配 `/api/v1/overlays*`**，冻结显式 `(Method, RoutePattern)` 白名单（1:1 对齐切片 `108` `client.go`）：
       - 附件：`POST /api/v1/blobs`（需 `draft:write`）、`GET /api/v1/blobs/{blobID}`（需 `draft:read`）、`GET /api/v1/blobs/{blobID}/meta`（需 `draft:read`）；
       - 只读检索/百科：`GET /api/v1/catalog`、`POST /api/v1/spaces/query`、`GET /api/v1/search`、`GET /api/v1/wiki/{id}`（均需 `draft:read`）；
       - 描图写审前链路：`POST /api/v1/overlays`、`GET /api/v1/overlays/{id}`、`GET /api/v1/overlays/{id}/items`、`PUT /api/v1/overlays/{id}/working`、`DELETE /api/v1/overlays/{id}/working`、`POST /api/v1/overlays/{id}/checkpoint`、`PATCH /api/v1/overlays/{id}/description`、`GET /api/v1/overlays/{id}/comments`、`POST /api/v1/overlays/{id}/comments`、`POST /api/v1/overlays/{id}/eval`、`POST /api/v1/overlays/{id}/submit-review`；
     - **硬拒绝路径（`403 FORBIDDEN`）**：`POST /api/v1/overlays/{id}/apply`、`POST /api/v1/overlays/{id}/discard`、`POST /api/v1/overlays/{id}/rollback`、`POST /api/v1/overlays/{id}/comments/{commentID}/resolve`、`POST /api/v1/overlays/ingest*`、`/spaces/grants`、`/spaces/mode`、`/auth/delegations`、`PUT /api/v1/wiki/{id}` 及所有非白名单路由；
     - **草稿绑定令牌隔离**：若 `cred.DraftID != ""`（单草稿锁定令牌）尝试访问非草稿白名单路由，一律返回 `403 FORBIDDEN`；
     - **过期或已吊销令牌**：立即返回 `401 UNAUTHORIZED`（`CE-29`）。

3. **全白名单非 Overlay 路由的 `Delegation.SpacePrefix` + Scope 强制收窄（`internal/server/delegation_rest_auth.go` + `internal/server/handlers_blob.go`）**：
   - 抽出共享守卫 `enforceDelegationSpaceScope(r *http.Request, targetSpacePath string, requiredScope string) error`：
     - **`internal/server/handlers_blob.go`（576 LOC）**：在 `authorizeUpload`（`POST /api/v1/blobs`）校验 `space_path` 落于 `cred.SpacePrefix` 且具 `draft:write`；在 `authorizedMeta`（`GET /api/v1/blobs/{id}` & `/meta`）校验 `meta.SpacePath` 落于 `cred.SpacePrefix` 且具 `draft:read`；
     - **`internal/server/delegation_rest_auth.go` + `server.go` 包装层**：
       - `POST /api/v1/spaces/query`：预检请求体 `space_path` 落于 `cred.SpacePrefix` 且具 `draft:read`（零越界读他空间 `RAW_STATE`/`ONTOLOGY`）；
       - `GET /api/v1/search`：强制 `space` 查询参数非空且落于 `cred.SpacePrefix`；
       - `GET /api/v1/catalog`：按 `cred.SpacePrefix` 裁剪返回的空间与实体集合（禁止枚举他空间）；
       - `GET /api/v1/wiki/{id}`：先查 `catalog.Entities[id].OwnerSpacePath` 落于 `cred.SpacePrefix` 且具 `draft:read` 后再放行。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/cli/server_cmd.go`（归属 `110b`）、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/server_auth.go` | 新增 `EnsurePersistedServerToken`（`0600` `<state-dir>/server.token` 原子生成与复用，存量 53 LOC）。 |
| `internal/cli/root.go` | 在 `registerGlobalFlags` 注册全局 `--state-dir` 旗标（存量 340 LOC）。 |
| `internal/cli/config.go` | 在 `ResolveConfig` 实现 loopback / 显式 `--state-dir` 守卫的 `server.token` 自动回退读取（存量 281 LOC）。 |
| `internal/server/delegation_rest_auth.go` | 新增文件：显式 `(Method, RoutePattern)` 白名单认证器、`DraftID` 隔离与非 Overlay 路由 `SpacePrefix` 包装守卫。 |
| `internal/server/auth.go` | 配合纯委托直通模式填充 `AuthContext.Delegation` 并统一返回过期/吊销 `401`（存量 205 LOC）。 |
| `internal/server/server.go` | 将 `restDelegationAwareAuthenticator` 接入两组 `/api/v1` 路由的 `apiAuth`，挂载非 Overlay `SpacePrefix` 包装器（存量 837 LOC）。 |
| `internal/server/handlers_blob.go` | 在 `authorizeUpload` 与 `authorizedMeta` 接入 `enforceDelegationSpaceScope`（存量 576 LOC）。 |
| `internal/server/delegation_rest_auth_test.go` | 新增文件：白名单全路由直通、`SpacePrefix` 跨空间防越界、危险路由 `403`、`DraftID` 拦截、吊销 `401` 与 `TestDelegationRestAuth_Adversarial`（`CE-29`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `server_token_persists_0600_and_local_cli_reads_only_on_loopback_or_explicit_state_dir`（`CE-29`）：生成 `0600` `<state-dir>/server.token` 且二次调用幂等复用；`ResolveConfig` 在 loopback 或显式 `--state-dir` 自动读取，指向远端非 loopback `--server` 且未传 `--state-dir` 时**绝不**自动附带本地 Token。
2. `delegation_token_only_allows_scoped_overlay_blob_and_readonly_routes`：仅持 `X-Erya-Delegation-Token: erya_dlg_...`（无主 Bearer Token）在 `SpacePrefix` 内调用 `POST /blobs`、`GET /blobs/{id}`、`GET /catalog`、`POST /spaces/query`、`GET /search`、`GET /wiki/{id}`、`POST /overlays`、`PUT /working`、`POST /checkpoint`、`PATCH /description`、`POST /eval`、`POST /submit-review` 全部成功。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `delegation_token_blocked_on_apply_discard_rollback_resolve_ingest_and_governance`：仅持 `erya_dlg_` 调用 `POST /overlays/{id}/apply`、`/discard`、`/rollback`、`/comments/{id}/resolve`、`/overlays/ingest`、`/spaces/grants`、`/auth/delegations`、`PUT /wiki/{id}` 一律返回 `403 FORBIDDEN`。
2. `delegation_token_blocked_across_space_prefix_on_all_non_overlay_routes`：`/spaceA` 令牌尝试 `POST /blobs(space_path=/spaceB)`、`GET /blobs/{spaceB_blob}`、`POST /spaces/query(/spaceB)`、`GET /search?space=/spaceB`、`GET /wiki/{spaceB_entity}` 全部 `403`，且 `GET /catalog` 零返回 `/spaceB` 数据。
3. `draft_pinned_or_revoked_delegation_token_rejected`：`DraftID != ""` 令牌访问非草稿白名单路由返 `403`；已吊销或过期令牌返 `401 UNAUTHORIZED`。

### 3.3 对抗性与边界测试（`TestDelegationRestAuth_Adversarial`）
- **双组路由一致防护**：验证首组路由 `GET /api/v1/blobs/{id}` 与二组 `/api/v1/*` 均一致执行白名单与吊销校验；
- **Scope 细粒度防提权**：仅具 `draft:read` 的 `erya_dlg_` 调用 `POST /api/v1/blobs` 或 `PUT /working` 必返 `403`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/server -run TestDelegationRestAuth ./internal/cli -run 'TestServerAuth|TestConfig'` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
