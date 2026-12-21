# 切片 036：L3-1 REST 控制面 v2 端点（包可见性/Imports/Peering/Move/并集查询与哑对象预览）

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `035`（L2 Actor v2 命令已就绪）

---

## 1. 目标与边界

在 `internal/server` 中增量暴露 v2 REST 控制面端点（保持现有 v1 端点暂存直至 `038`，确保 Stage 5 CLI 测试本片依然全绿）：
1. 新增 7 个 v2 控制面路由（全部挂在 `/api/v1` 双主体鉴权中间件下）：
   - `PUT /api/v1/spaces/visibility`（设置目录 `package_visibility` 与 `default_object_visibility`）
   - `PUT /api/v1/spaces/imports`（设置目录显式 `imports` 列表）
   - `POST /api/v1/links`（发起跨目录 `PeerLink`，`201 Created`）
   - `POST /api/v1/links/{linkID}/modify`（修改已激活 `PeerLink` 关系语义，重新进入目标审批或自动接收）
   - `POST /api/v1/links/{linkID}/review`（目标目录人类 Owner 批准/驳回 `PeerLink`）
   - `POST /api/v1/links/{linkID}/revoke`（源或目标目录人类 Owner 单方撤回 `PeerLink`）
   - `POST /api/v1/entities/move`（任意目录间自由搬家，支持更新可见性与 `auto_accept_links`）
2. 升级现有两个端点支持 v2 语义：
   - `POST /api/v1/spaces/mutations`：支持可选 `v2_write_gate: bool`（或由服务端在 `036` 起对显式开启时走 `UseV2WriteGate: true`；建议新增字段 `v2_write_gate`，在 `038` 成为唯一默认行为，确保旧测试零回归！）；
   - `POST /api/v1/spaces/query`：当 `kind == "UNION_EVAL"` 时，服务端从 `CatalogSnapshot` 收集 `targetSpace + imports + 活跃 PeerLink 触达的可读目录` 的 `SpaceState`（仅拉取调用者有 `PermRead` 的目录，绝不预加载无权目录！），调用 `SpaceActor.QuerySpace(Kind: QueryUnionEval)`；
   - `POST /api/v1/entities/preview`：当 `use_v2: true`（或在 `PreviewEntityGraphV2` 中天然兼容旧行为）时，对不可访问的跨目录邻居返回零信息 `OpaqueStub` 节点。

- **严禁触碰**：不删除 `/api/v1/symlinks*` 与 `/api/v1/spaces/hoist`（留待 `038`），不修改 `internal/cli/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/server/handlers_v2_graph.go` | 实现上述 7 个新 REST Handler、严格 JSON 校验（复用 `decodeOrFail`，拒绝 `null` 字段）与错误码屏蔽（防探测）。 |
| `internal/server/handlers_space.go` | 在 `spaceQueryRequest` 新增 `UnionOpts *domain.UnionEvalOptions \`json:"union_opts,omitempty"\``，**更新 `validQueryKind` 允许 `space.QueryUnionEval`**，并支持 `space.QueryUnionEval` 时按权限收集可读相关空间状态；在 `spaceMutationRequest` 新增 `V2WriteGate bool \`json:"v2_write_gate,omitempty"\``。 |
| `internal/server/handlers_graph.go` | 接入 `domain.PreviewEntityGraphV2`，确保不可访问跨目录邻居降级为零信息 `OpaqueStub`，同时无任何可读空间时仍严格返回 `404 ENTITY_NOT_FOUND`。 |
| `internal/server/server.go` | 注册全部 v2 新路由。 |
| `internal/server/v2_api_test.go` | 本片完整三层测试矩阵（真实 `MemCluster` + `httptest.NewServer` 线缆级测试）。 |

---

## 3. 冻结 HTTP 路由与 JSON 契约（保姆级）

| 方法与路径 | 请求体 JSON 字段（严格禁止 `null`） | 成功状态码 |
| :--- | :--- | :---: |
| `PUT /api/v1/spaces/visibility` | `{"space_path":"...","package_visibility":"PUBLIC\|INTERNAL\|PRIVATE","default_object_visibility":"PUBLIC\|INTERNAL\|PRIVATE"}` | `200 OK` |
| `PUT /api/v1/spaces/imports` | `{"space_path":"...","imports":["/a","/b"]}`（允许空数组 `[]` 清空导入） | `200 OK` |
| `POST /api/v1/links` | `{"link_id":"...","source_space_path":"...","source_entity_id":"...","target_space_path":"...","target_entity_id":"...","predicate":"..."}` | `201 Created` |
| `POST /api/v1/links/{linkID}/modify` | `{"predicate":"..."}`（`linkID` 用 `url.PathUnescape` 单次解码，同 `resolveUnlinkLinkID`） | `200 OK` |
| `POST /api/v1/links/{linkID}/review` | `{"approve":bool,"comment":"..."}`（`approve` 必填不可省略） | `200 OK` |
| `POST /api/v1/links/{linkID}/revoke` | `{"reason":"..."}` | `200 OK` |
| `POST /api/v1/entities/move` | `{"entity_id":"...","from_space_path":"...","to_space_path":"...","new_visibility":"..."(可选),"new_auto_accept":bool(可选)}` | `200 OK` |

> **安全红线提醒（`handlers_catalog.go` 同等级防探测）**：
> 1. `POST /api/v1/links` 若目标目录为无权或 `VaultFence` 目录，**绝不区分**“目录不存在”与“无权访问”，统一返回 `404 ENTITY_NOT_FOUND`；
> 2. `POST /api/v1/spaces/query`（`UNION_EVAL`）在为 `SpaceActor` 收集外部空间 `SpaceState` 前，**先按 `domain.EffectivePermissions` 过滤可读目录**，绝不把调用者无权读的 `SpaceState` 塞进 `UnionSpaces`；
> 3. `GET /api/v1/catalog` 投影函数 `projectCatalogForCaller` 必须同步裁剪 `PeerLinks` 与 `EntityRegistry`（仅暴露调用者对其所属目录有读权的实体注册项与可见链接），杜绝经 `GET /api/v1/catalog` 泄漏 `VaultFence` 实体 ID 或路径！

---

## 4. 绵密测试矩阵（`internal/server/v2_api_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestV2API_VisibilityImportsAndUnionQuery_EndToEnd`：通过真实 HTTP 完成设置目录包可见性、`imports`、3 跳跨目录 `PeerLink` 握手与 `POST /api/v1/spaces/query`（`kind: "UNION_EVAL"`），验证默认 3 跳推理命中。
2. `TestV2API_PeerLink_ProposeApproveModifyReapproveRevoke`：完整验证 HTTP 线缆层 `201 -> ACTIVE -> modify -> PENDING_TARGET -> re-approve -> ACTIVE -> unilateral revoke -> REVOKED`。
3. `TestV2API_MoveEntity_DownwardAndOpaquePreview`：实体从 `/` 搬至 `/sales/vip`（正常访问），再搬至 `/hr/vault`（无权用户调用 `POST /api/v1/entities/preview` 查看相邻实体时收到 `Opaque: true, Label: "[REDACTED]"`）。
4. `TestV2API_OwnerDirectVsMandatoryPR`：`v2_write_gate: true` 下 Owner 写返回 `200 OK`（`COMMITTED`），非 Owner 写返回 `202 Accepted`（`QUEUED_FOR_REVIEW`）。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestV2API_MalformedJSONOrNullFields_Returns400`：缺必填字段、发 `"approve": null`、非法 `Visibility`、非法 `expand_hops = -1 / 99` 均返回 `400 INVALID_INPUT`。
2. `TestV2API_LinkIDPathEncoding_SingleDecode`：含特殊字符（如 `link%2F1`）的 `linkID` 路由解码一致且不误匹配其他端点。

### 4.3 对抗性与安全边缘测试（`TestV2API_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `catalog_projection_hides_vault_entity_registry_and_links` | `user:admin` 在 `VaultFence` 目录 `/vault` 注册实体并建链；无权 `user:bob` 调用 `GET /api/v1/catalog` | 响应 JSON 字符串**绝不含 `/vault` 或机密实体 ID** |
| `propose_link_to_vault_fence_returns_404_not_403` | `user:bob` 对 `/vault` 内实体发起 `POST /api/v1/links` | 返回 `404 ENTITY_NOT_FOUND`（防存在性探测） |
| `bot_blocked_on_all_v2_governance_http_endpoints` | `AGENT` 调用 `/spaces/visibility`、`/spaces/imports`、`/links/{id}/review`、`/links/{id}/revoke`、`/entities/move` | 全部返回 `403 GOVERNANCE_HUMAN_ONLY` |
| `unauthenticated_or_forged_headers_rejected` | 缺失 `X-Erya-*` 或伪造 `USER` + `OnBehalfOf` 调用任一 v2 端点 | 全部返回 `401 UNAUTHORIZED` |
| `union_query_never_leaks_external_vault_facts_or_rules` | `/sales` 指向 `/vault` 的 `PeerLink` 与 `/untrusted` 恶意规则同时存在 | `UNION_EVAL` 结果零泄漏 `/vault` 事实、零触发 `/untrusted` 规则 |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/server/...` 全绿（含原有 `catalog_api_test.go`/`space_api_test.go`）；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`deadcode -test`）。
