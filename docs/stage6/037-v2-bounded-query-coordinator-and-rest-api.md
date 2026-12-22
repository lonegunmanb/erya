# 切片 037：L3-1 有界查询协调器（I/O 分页 + 5s 预算）与 REST v2 控制面

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `036`（L2 Actor v2 协议与 `QueryEntitySlice` 已就绪）

---

## 1. 目标与边界

建立读侧有界查询协调器并在 `internal/server` 中暴露完整的 v2 REST 控制面（保持 v1 路由暂存至 `039` 验收通过后退役）：
1. **读侧有界查询协调器（`internal/server/eval_coordinator.go`）**：
   - 实现 `actorBoundedGraphReader`（实现 `domain.BoundedGraphReader`，单请求对象内嵌 `ctx context.Context`）：根据 `CatalogState.EntityFactIndex`（先经 `domain.CanReadFactLocator` 鉴权）路由至各来源 `SpaceActor(OriginSpacePath).QuerySpace(Kind: QueryEntitySlice)`，传入 `EntityIDs`/`AllowedClaimIDs`/`IncludeSpaceFacts`/`MaxRows`，**在 I/O 层严格分页限流，绝不拉取整目录 `SpaceState`**；
   - **5 秒端到端总上限与取消传播**：强制套用 `evalCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)`（受 `Options.EvalTimeout` 配置覆盖，上限 `5s`）；`actorBoundedGraphReader` 每次 RPC 前检查并返回 `ctx.Err()`，`EvalCoordinator` 在 `EvaluateCollectedScope` 前后亦检查 `evalCtx.Err()`；对 `errors.Is(err, context.DeadlineExceeded)` 映射为 `EvalIncompleteBudgetExceeded`（`TruncatedBy: "eval_timeout"`, `Publishable: false`）或 `NibDelegator` 移交，对 `errors.Is(err, context.Canceled)` 立即中止不占用 Actor；
   - **最小一致性校验（无双进度游标）**：查询开始记录 `CatalogEpoch` 与触达空间的 `SpaceEpochs`，读完后核验目录版本未发生不兼容变更；发生版本漂移时执行最多 `1` 次有界重读，仍冲突则返回 `409 SNAPSHOT_CONFLICT`（附可重试提示）；
   - 完整记录并返回真实成本指标 `CostMetrics{RowsRead, PayloadBytes, ActorWaitMs, TotalElapsedMs}`（支撑 `CE-08`！）。
2. **服务端主导写门禁与平滑过渡（彻底修补评审 §三 治理落差）**：
   - 在 `server.Options` 新增 **`EnableV2WriteGate bool`**（**由服务端配置决定，严禁接受客户端请求体传参控制**！本片 `037` 默认值 `false` 以保持既有 Stage 4/5 测试使用 `server.Options{}` 零回归，`v2_api_test.go` 与 `038` 的 `erya server` 显式设为 `true`，`039` 退役 v1 后改为无条件常开！）；当 `EnableV2WriteGate == true` 时，`POST /api/v1/spaces/mutations` 强制以 `UseV2WriteGate: true` 路由，客户端无论省略或伪造任何字段均不可降级回旧门禁！
3. **新增 v2 REST 路由（共 10 个端点，1:1 对齐 CLI、UI 与未来 MCP）**：
   - `PUT /api/v1/spaces/visibility`
   - `PUT /api/v1/spaces/imports`（**保存前主动调用 `domain.MergeImportedOntologies` 校验跨包谓词冲突**；若触发 `*domain.PredicateConflictError`，返回 `409 PREDICATE_CONFLICT` 并在 `APIError.Details` 中附带结构化 `{"conflicts": [...]}` 供 UI/CLI 原位引导填写 `predicate_aliases`！）
   - `POST /api/v1/links`（`201 Created`，**提议前先经 `QueryEntitySlice` 校验 `(evidence_origin_space, evidence_claim_id)` 存在且处于活跃态**）
   - `POST /api/v1/links/{linkID}/modify`（同样先校验绑定证据活跃态；将原 `resolveUnlinkLinkID` 重命名为通用 `resolveRouteLinkID` 供本组路由与 `039` 保留复用！）
   - `POST /api/v1/links/{linkID}/review`（必填 `side`、`expected_version`、`approve`、`comment`）
   - `POST /api/v1/links/{linkID}/revoke`
   - `POST /api/v1/entities/move`
   - **`PUT /api/v1/entities/{entityID}/settings`**（原地修改实体 `visibility` 与 `auto_accept_links`，不搬家、仅所属目录人类 Owner `PermGovern` 可改）
   - **`POST /api/v1/eval`**（v2 统一求值入口：接收 `ScopeRequest`，返回 `UnionEvalResult` + `CostMetrics`；明确区分 `COMPLETE`、`INCOMPLETE_BUDGET_EXCEEDED` 与 `DELEGATED_TO_NIB` 三态！）
   - `POST /api/v1/eval/revalidate`（供 `nib` 异步晚到结果重验，直接调用 `domain.RevalidateAsyncResult`，落地 `CE-06` 线缆测试！）。
4. **修补既有搜索与写入本体路径（堵住 `CE-03` 搬家搜索泄漏与 `CE-01`/`CE-02` 祖先规则泄漏）**：
   - **`GET /api/v1/search`（`internal/server/handlers_search.go`）**：在 `filterSearchHits` 中增加按 `cat.EntityRegistry[hit.EntityID]` 调用 `domain.CanCallerReadObject` 校验，确保实体从 `/public` 搬入 `/vault` 或 `PRIVATE` 包后，即便旧空间 `SpaceLedger` 仍保留历史 `ScopedMention`，无权用户通过 `GET /api/v1/search` / `⌘K` 也 100% 搜不到！
   - **写入与单空间查询显式导入本体（`internal/server/facade.go` & `handlers_space.go`）**：新增 `CollectImportedOntologies(ctx, cat, principal, spacePath)`（仅合并本目录 + 显式 `SpaceNode.Imports` via `MergeImportedOntologies`）；当 `EnableV2WriteGate == true` 时（以及 `039` 退役后常开），`ApplyMutation` / `ReviewPending` / `RollbackBot` / `QuerySpace` 一律调用 `CollectImportedOntologies` 而非旧的 `CollectAncestorOntologies`，确保显式导入非祖先谓词可正常入账且不自动继承祖先规则；同时 `validQueryKind` 放行 `QueryRevisions` 与 `QueryActiveClaims`，并在 `spaceQueryRequest` 新增 `Offset int` 与 `Limit int` 透传给 `space.QuerySpaceReq`。
5. **更新 `GET /api/v1/catalog` 与 `POST /api/v1/entities/preview`**：
   - `projectCatalogForCaller` 必须同步按 `CanCallerReadObject` / `CanReadFactLocator` 严格裁剪 `EntityRegistry`、`EntityFactIndex` 与 **`PeerLinks`（若某条 `PeerLink` 任一端不可读，从目录快照中省略或将不可读端脱敏为 `opaque:<link_id>` 且清空其目录路径，绝不泄漏 `VaultFence` 实体 ID 或路径！）**；
   - `POST /api/v1/entities/preview` 接入 `PreviewEntityGraphV2`，无权跨目录邻居统一渲染为 `opaque:<link_id>` 哑节点。

- **严禁触碰**：不删除 `/api/v1/symlinks*` 与 `/api/v1/spaces/hoist`（留待 `039`），不改 `internal/cli/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/server/eval_coordinator.go` | `actorBoundedGraphReader`、`EvalCostMetrics`、`EvalCoordinator`（5s 端到端截止时间、版本一致性校验与有界重读、可选 `NibDelegator` 挂钩与成本埋点）。 |
| `internal/server/handlers_v2_graph.go` | 实现上述 10 个新 v2 REST Handler（含 `decodeOrFail` 拒 `null` 校验、单次 `url.PathUnescape`、防探测 404 掩码、`PUT /api/v1/spaces/imports` 主动谓词冲突校验与 `PUT /api/v1/entities/{entityID}/settings`）。 |
| `internal/server/errors.go` | 在 `APIError` 新增可选向后兼容字段 `Details any \`json:"details,omitempty"\`` 与 `WriteErrorWithDetails`；新增 `STALE_LINK_VERSION`、`SNAPSHOT_CONFLICT`、`PREDICATE_CONFLICT` -> `409 Conflict` 状态码映射。 |
| `internal/server/server.go` & `facade.go` & `handlers_catalog.go` & `handlers_space.go` & `handlers_graph.go` & `handlers_search.go` | `Options` 新增 `EnableV2WriteGate`、`EvalTimeout`、`NibDelegator`；新增 `CollectImportedOntologies`；`handlers_search.go` 增搬家隐私裁剪；`validQueryKind` 放行 `QueryRevisions`/`QueryActiveClaims`；注册全部 10 个 v2 路由；`resolveUnlinkLinkID` 重命名为 `resolveRouteLinkID`；`projectCatalogForCaller` 严格脱敏裁剪 `PeerLinks`/`EntityRegistry`/`EntityFactIndex`；`preview` 通过 `actorBoundedGraphReader` 调用 `PreviewEntityGraphV2`。 |
| `internal/server/v2_api_test.go` | 本片完整三层测试矩阵（真实 `MemCluster` + `httptest.NewServer`，**逐项贯通 `CE-01`–`CE-08` 全部 8 大 CI 反例的 HTTP 线缆测试**！）。 |

---

## 3. 冻结 HTTP 路由与 JSON 契约（保姆级）

| 方法与路径 | 请求体关键字段（严格禁止 `null`，必填零值字段不可漏传） | 成功状态码 |
| :--- | :--- | :---: |
| `PUT /api/v1/spaces/visibility` | `{"space_path":"...","package_visibility":"...","default_object_visibility":"..."}` | `200 OK` |
| `PUT /api/v1/spaces/imports` | `{"space_path":"...","imports":[{"space_path":"/a","mode":"ONTOLOGY_AND_RULES","predicate_aliases":{}}]}`（允许 `[]`） | `200 OK` |
| `POST /api/v1/links` | `ProposePeerLinkReq`（含 `evidence_origin_space`、`evidence_claim_id`） | `201 Created` |
| `POST /api/v1/links/{linkID}/modify` | `{"predicate":"...","evidence_origin_space":"...","evidence_claim_id":"..."}` | `200 OK` |
| `POST /api/v1/links/{linkID}/review` | `{"side":"SOURCE\|TARGET","expected_version":n,"approve":bool,"comment":"..."}` | `200 OK` |
| `POST /api/v1/links/{linkID}/revoke` | `{"reason":"..."}` | `200 OK` |
| `POST /api/v1/entities/move` | `MoveEntityReq`（`entity_id`, `from_space_path`, `to_space_path`, 可选 `new_visibility`, `new_auto_accept`） | `200 OK` |
| `PUT /api/v1/entities/{entityID}/settings` | `{"space_path":"...","visibility":"PUBLIC\|INTERNAL\|PRIVATE"(可选),"auto_accept_links":bool(可选)}` | `200 OK` |
| `POST /api/v1/eval` | `domain.ScopeRequest`（必填 `mode: "ROOTS"\|"DIRECTORY"`, `viewer_space_path`, `root_entity_ids`, 可选 `budget`） | `200 OK`（三态由 `status` + `publishable` 字段区分！） |
| `POST /api/v1/eval/revalidate` | `{"current_request": ScopeRequest, "async_result": AsyncEvalResult}` | `200 OK` |

> **错误码映射补全（`internal/server/errors.go`）**：
> - `STALE_LINK_VERSION`、`SNAPSHOT_CONFLICT` -> `409 Conflict`；
> - `PREDICATE_CONFLICT` -> `409 Conflict`；
> - `BUDGET_EXCEEDED` -> `200 OK`（仅 `POST /api/v1/eval` 返回结构化 `INCOMPLETE_BUDGET_EXCEEDED` + `publishable: false` + `retry_hint`，便于调用方区分诊断结果与传输错误！）。

---

## 4. 绵密测试矩阵（`internal/server/v2_api_test.go`，覆盖全部 `CE-01`..`CE-08`）

### 4.1 主流程测试（Happy Path）
1. `TestV2API_CE01_DirectoryRearrangementInvariance`（**`CE-01`**）：通过真实 HTTP 将 `Jordan -> 账户 -> 事务所` 分别摆在 1/2/3 个目录，调 `POST /api/v1/eval`（`mode=ROOTS`, `max_hops=1` 与 `2`），断言三种摆法结论与独立证据根 100% 等价。
2. `TestV2API_CE02_ZeroHopsAndImportModes`（**`CE-02`**）：同目录灌入大量无关事实，`mode=ROOTS`, `max_hops=0`, `ONTOLOGY_AND_RULES` 断言 `cost_metrics.rows_read` 与无关事实数量无关（零全表扫！）。
3. `TestV2API_CE03_MoveRetractAndPrivacyReclaim`（**`CE-03`**）：搬家后 `POST /api/v1/eval` 仍命中原属性；在旧来源目录撤回 Claim 后失去依据；移入 `VaultFence` 后旧索引/预览/求值 100% 不可读。
4. `TestV2API_CE04_CrossDirRefutationAndDedup`（**`CE-04`**）：跨目录支持与反驳 -> `CONTESTED`；撤回反驳 -> `SUPPORTED`；经 `imports` + BFS 重复到达只计 1 根。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestV2API_MalformedJSONNullFieldsAndEmptyRoots_Returns400`：缺字段、发 `null`、`mode=ROOTS` 且空 `root_entity_ids` 均返回 `400 INVALID_INPUT`。
2. `TestV2API_ClientCancelAbortsEvalPromptly`：取消 HTTP `r.Context()`，验证协调器迅速停止且不继续占用 Actor。

### 4.3 对抗性与安全边缘测试（`TestV2API_Adversarial` — 覆盖 `CE-05`..`CE-08` 与服务端门禁）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `ce05_budget_exceeded_refutation_outside_limit` | 唯一反证在 `max_facts_read` 之外，无 `nib` 接入 | 返回 `status="INCOMPLETE_BUDGET_EXCEEDED"`, `publishable=false`, `delegation_task_id=""`（绝不虚报任务已受理，绝不认定 P 成立） |
| `ce06_late_nib_result_rejected_on_revalidate` | 旧快照算出 `P=SUPPORTED`，期间新增反证边或收紧权限后调 `/api/v1/eval/revalidate` | 返回 `STALE_MUST_REEVAL` / `PERMISSION_DENIED`，无权者零数据泄漏 |
| `ce07_stale_version_approval_and_source_bypass_blocked` | 修改 `PeerLink` 升至 `v2` 后提交 `expected_version=1`；或源端非 Owner 对 `auto_accept` 目标发起连接 | 分别返回 `409 STALE_LINK_VERSION` 与停留在 `PENDING_SOURCE` |
| `ce08_cost_metrics_and_write_resilience` | 增加 2000 条与根无关的同目录事实，比较 `ROOTS` 查询的 `rows_read` 与 `payload_bytes` | `rows_read` 与 `payload_bytes` 保持常量级不膨胀，端到端耗时远低于 `5s` |
| `server_enforced_v2_write_gate_cannot_be_bypassed_by_client` | 服务端 `EnableV2WriteGate: true` 时，非 Owner 客户端省略或伪造任何字段调 `/api/v1/spaces/mutations` | 一律走强制 PR 返回 `202 Accepted`（`QUEUED_FOR_REVIEW`） |
| `catalog_and_preview_zero_vault_leak` | 无权 `user:bob` 调 `/api/v1/catalog`、`/api/v1/links`、`/api/v1/entities/preview`、`/api/v1/eval` | 100% 零 `/vault` 路径、零真实机密实体 ID 泄漏 |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/server/...` 全绿（含所有旧测试 + 8 大反例测试）；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `gosec`、`deadcode -test`）。
