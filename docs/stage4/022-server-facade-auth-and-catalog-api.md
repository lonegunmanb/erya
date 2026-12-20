# 分片 022：`ActorClient` 强类型门面、双主体 HTTP 鉴权中间件与空间目录 / 软链接 REST API

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§3、§4.3。
> **前置依赖**：Stage 3 已完工（`internal/actorhost`、`internal/actor/{catalog,space,journal}`）。
> **工作量预算**：`C=3, B=3, L=0 (0 LOC touched), S=3, G=0 => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片建立 `internal/server` 控制面骨架，打通“HTTP 双主体鉴权 → 强类型 `ActorClient` → `relay.ActorInvoker`（兼容 `MemCluster` 与 `DaprActorHost`）→ 统一 JSON 响应/错误信封”的主干，并上线全部**目录树、双主体权限与软链接管理 REST 端点**：
1. **`MemCluster.Invoker()` 导出**：在 `internal/actorhost/mem_cluster.go` 导出 3 行 `Invoker() relay.ActorInvoker`，使 `internal/server` 彻底解耦底层内存/Dapr 宿主实现。
2. **双主体 HTTP 鉴权中间件（`auth.go`）**：支持可插拔 `PrincipalAuthenticator`（生产可挂 JWT/API-Key 校验，默认读取标准双主体请求头），强制调用 `principal.Validate()`，非法身份直接返回 `401 Unauthorized`。
3. **统一 JSON 错误信封与目录/软链接 REST API（`errors.go`, `facade.go`, `server.go`, `handlers_catalog.go`）**：交付 `/healthz` 与 `/api/v1/catalog`、`/api/v1/spaces*`、`/api/v1/agents/ceilings`、`/api/v1/symlinks*` 全部接口，并通过真实 `httptest.NewServer` + `MemCluster` 线缆级测试锁定 JSON 字段名与 HTTP 状态码。

---

## 2. 精确文件清单（共 8 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/actorhost/mem_cluster.go` | `actorhost` | 增加 `func (c *MemCluster) Invoker() relay.ActorInvoker { return c.invoker }` |
| Modify | `internal/actor/catalog/domain/logic.go` | `domain` | 在 `mapDomainErrCode` 中补齐 `ErrSpaceAlreadyExists -> "SPACE_ALREADY_EXISTS"`（1 行） |
| Create | `internal/server/errors.go` | `server` | `APIError`、`WriteJSON`、`WriteError` 与领域错误/ErrorCode 到 HTTP 状态码的确定性映射 |
| Create | `internal/server/auth.go` | `server` | 4 个双主体 HTTP 请求头常量、`PrincipalAuthenticator`、`PrincipalMiddleware`、`PrincipalFromContext` |
| Create | `internal/server/facade.go` | `server` | `ActorClient`（封装 `relay.ActorInvoker` 强类型调用三大 Actor + 收集 `AncestorOntologies` 辅助方法） |
| Create | `internal/server/server.go` | `server` | `Options`、`Server`、`NewServer`、`Handler() http.Handler` 与 `/healthz` + 目录路由挂载 |
| Create | `internal/server/handlers_catalog.go` | `server` | 8 个目录树、权限与软链接管理 HTTP Handler |
| Create | `internal/server/catalog_api_test.go` | `server_test` | `httptest.NewServer` + `MemCluster` 端到端线缆契约与五轴对抗测试 `TestCatalogAPI_Adversarial` |

---

## 3. 保姆级实现细则（冻结 HTTP 契约与 Go 签名）

### 3.1 双主体请求头与错误信封（`auth.go` & `errors.go`）

```go
package server

const (
	HeaderPrincipalKind = "X-Erya-Principal-Kind" // "USER" | "AGENT" | "SYSTEM"
	HeaderIdentityID    = "X-Erya-Identity-ID"    // "user:alice" | "agent:bot1" | "system:indexer"
	HeaderOnBehalfOf    = "X-Erya-On-Behalf-Of"   // 可选，AGENT 代理人类时填 "user:alice"
	HeaderBatchID       = "X-Erya-Batch-ID"       // 可选，AGENT 写入批次号
)

type PrincipalAuthenticator interface {
	Authenticate(r *http.Request) (protocol.CallerPrincipal, error)
}

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
```
- **确定性 HTTP 状态码映射（与 Stage 3 `catalog/domain/logic.go` 与 `space/domain/logic.go` 真实错误码 1:1 对齐！）**：
  - 鉴权失败 / 缺请求头 / `protocol.ErrInvalidPrincipal` → `401` (`"UNAUTHORIZED"`)；
  - `"PERMISSION_DENIED"` / `"GOVERNANCE_HUMAN_ONLY"` / `"AGENT_MODE_READ_ONLY"` / `"AGENT_MODE_REJECTED"` / `"SYMLINK_READ_ONLY"` / `"DEMOTION_FORBIDDEN"` → `403`；
  - `"NOT_FOUND"` / `"SPACE_NOT_FOUND"` / `"ENTITY_NOT_FOUND"` / `"PENDING_NOT_FOUND"` / `"REVISION_NOT_FOUND"` → `404`；
  - `"SPACE_ALREADY_EXISTS"` / `"CONFLICT"` / `"STALE_EPOCH"` / `"COORDINATION_BUSY"` → `409`；
  - 非法 JSON / `"INVALID_INPUT"` / `"INVALID_SPACE_PATH"` / `"INVALID_MANGLE_RULE"` / `"REVIEW_COMMENT_REQUIRED"` / `"EMPTY_MUTATION"` / `"INVALID_SYMLINK"` → `400`；
  - 其余未预期内部错误 → `500` (`"INTERNAL_ERROR"`，不泄漏内部堆栈)。
- **请求体大小保护**：所有 `POST`/`PUT` 解码统一用 `http.MaxBytesReader(w, r.Body, 4<<20)` 防止恶意超大 Body OOM。

---

### 3.2 `ActorClient` 冻结门面与目录树 REST 路由表（`facade.go` & `handlers_catalog.go`）

```go
type ActorClient struct {
	invoker relay.ActorInvoker
}

func NewActorClient(invoker relay.ActorInvoker) (*ActorClient, error)
func (c *ActorClient) ApplyCatalogCommand(ctx context.Context, req catalog.CatalogCommandReq) (*catalog.CatalogCommandResp, error)
func (c *ActorClient) GetCatalogSnapshot(ctx context.Context, req catalog.GetCatalogReq) (*catalog.GetCatalogResp, error)
```
> **防 `deadcode -test` 铁律**：本分片只在 `facade.go` 实现 `Catalog` 相关方法；`Space` / `Coordination` / `CollectAncestorOntologies` 方法在 `023` 增量补齐，`PollEvents` 在 `024` 增量补齐，保证每片零未调用函数！

REST 路由清单（除 `/healthz` 外全部挂在 `PrincipalMiddleware` 保护下）：
- `GET /healthz` → `200 {"status":"ok"}`（免鉴权）
- `GET /api/v1/catalog` → 调 `GetCatalogSnapshot(Caller: &principal)` 返回 `200`（`Catalog` + `AllowedPrefixes` + `DeniedVaultFences`）
- `POST /api/v1/spaces` → Body `{space_path, explicit_mode?, vault_fence?}` → `CmdCreateSpace` → `201`
- `PUT /api/v1/spaces/mode` → Body `{space_path, explicit_mode?}` → `CmdSetAgentMode` → `200`
- `PUT /api/v1/spaces/vault-fence` → Body `{space_path, vault_fence}` → `CmdSetVaultFence` → `200`
- `PUT /api/v1/spaces/grants` → Body `{space_path, subject_id, perm_mask}` → `CmdGrantPermission` → `200`
- `PUT /api/v1/agents/ceilings` → Body `{agent_id, max_perm, allowed_prefixes}` → `CmdSetAgentCeiling` → `200`
- `POST /api/v1/symlinks` → Body `domain.SymlinkDef` → `CmdRegisterSymlink` → `201`
- `DELETE /api/v1/symlinks/{linkID}` → **必须先调 `GetCatalogSnapshot` 按 `linkID` 查找 `Catalog.Symlinks[linkID]`**：若不存在直接返回 `404 {"code":"NOT_FOUND",...}`；若存在则以 `SpacePath: link.HostSpacePath`、`ViaSpacePath: link.ViaSpacePath`、`LinkID: linkID` 调用 `CmdUnlinkSymlink` → `200`

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestCatalogAPI_FullLifecycleOverHTTP`：用 `actorhost.NewMemCluster("user:admin")` + `server.NewServer(cluster.Invoker(), ...)` + `httptest.NewServer` 真实 HTTP 跑通：创建 `/sales`、设置 `AUTOPILOT`、设 `/internal/hr` `VaultFence`、授权 `user:alice` 与 `agent:bot1` 上限、注册并删除软链接、`GET /api/v1/catalog` 验证 `AllowedPrefixes` 与 `DeniedVaultFences` JSON 字段精确匹配；
2. `TestCatalogAPI_Adversarial`：覆盖缺失/伪造双主体请求头返回 `401`、`AGENT` 企图调用 `POST /api/v1/spaces` / `POST /api/v1/symlinks` / `PUT /api/v1/spaces/mode` 全部返回 `403`、`POST /api/v1/spaces` 传非法路径 `/a/../b` 返回 `400`、重复创建已存在空间返回 `409`、非法 JSON 返回 `400`、`DELETE /api/v1/symlinks/missing` 返回 `404`。

```powershell
go run ./scripts/check-go-quality.go
```
