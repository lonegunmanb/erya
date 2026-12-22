# 切片 045：L3-1 归档回收站跨 Actor 编排、搜索过滤与 L3-2 `erya` 归档 CLI

> **所属阶段**：Stage 6 · Wave B（承接 `044`，100% API / CLI / UI / 未来 MCP 对齐）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `044`（L1/L2 归档与 TLA+ 已就绪）

---

## 1. 目标与边界

在 L3 控制面（`internal/server`）与 L3-2 CLI（`internal/cli`）完整落地目录/实体软归档、跨 Actor 幂等墓碑同步、搜索零泄漏过滤及回收站检索恢复：
1. **L3 跨 Actor 幂等编排（`internal/server/handlers_archive.go` — 绝不回退引入已删 `CatalogToSpace`！）**：
   - **`POST /api/v1/spaces/archive` & `POST /api/v1/entities/archive`**：
     1. 先在 `SpaceCatalogActor` 原子提交 `CmdArchiveSpace` / `CmdArchiveEntities`（目录状态为唯一事实源，返回 `ArchiveBatchID`、`AffectedSpacePaths`、`AffectedEntityIDs`）；
     2. 再逐受影响空间对 `SpaceActor(spacePath)` 幂等调用 `ApplyMutation`，为对应实体的活跃本地声明追加确定性墓碑 **`tb-archive-<archive_batch_id>-<claim_id>`**（不触碰先前已有的人工撤回墓碑！）；
   - **`POST /api/v1/archive-bin/restore`**：
     1. 先在 `SpaceCatalogActor` 原子提交 `CmdRestoreArchived`（校验双边/全祖先 `PermGovern` 与 `409 PATH_CONFLICT`，且绝不复活 `PeerLink`）；
     2. 仅当请求 `restore_local_claims == true` 时，对相关 `SpaceActor` 追加 `TargetTombstone` 撤回墓碑——**严格仅匹配 `tb-archive-<archive_batch_id>-*` 前缀**，绝不误复活归档前人工撤回的声明！
2. **有界回收站查询（`GET /api/v1/archive-bin?kind=ALL|SPACE|ENTITY|CLAIM&q=...&limit=...`）**：
   - `SPACE` / `ENTITY` 从 `CatalogSnapshot` 经 `QueryArchivedCatalogItems` 按调用者 `PermGovern` 裁剪返回；
   - **`kind=CLAIM`（或 `ALL`）**：对调用者具备 `PermGovern` 的目录按页调用 `036` 新增的 **`SpaceActor.QuerySpace(Kind: QueryEntitySlice, IncludeTombstonedClaims: true, MaxRows: limit)`**（有界分页，严禁无界拉取 `RAW_STATE`！）；
   - 严禁暴露 `DELETE /api/v1/archive-bin` 物理清空路由！
3. **`GET /api/v1/search` 彻底排除已归档目录与实体（修补 B5 搜索泄漏）**：
   - 更新 `internal/server/handlers_search.go`（`filterSearchHits`）：除检查 `CanCallerReadObject` 外，**显式过滤掉 `cat.Spaces[hit.SpacePath].Archived == true` 以及 `cat.EntityRegistry[hit.EntityID].Archived == true` 的命中**，确保即使活跃空间内的单个实体被归档、`SpaceLedger.Mentions` 仍留历史，`GET /api/v1/search` 与 `⌘K` 也 100% 不再返回它！
4. **配套 `erya` CLI（`internal/cli/archive_cmd.go`）**：
   - `erya space archive <space-path> --confirm-path <space-path> --reason <text>`
   - `erya entity archive <entity-id>... --space <p> --reason <text>`
   - `erya archive list [--kind ALL|SPACE|ENTITY|CLAIM] [--q <keyword>] [--limit <n>]`
   - `erya archive restore --kind SPACE|ENTITY <id> [--to-space <p>] [--with-parents] [--restore-local-claims]`。

- **严禁触碰**：`contracts/actors/*`（TLA+ 已在 `044` 锁定）、`web/*` 前端。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/server/handlers_archive.go` & `handlers_search.go` & `errors.go` & `server.go` | 实现 4 个归档/回收站 REST 端点、跨 Actor 幂等 `tb-archive-*` 墓碑同步、有界 `kind=CLAIM` 扫描、`PATH_CONFLICT -> 409` 映射及 `handlers_search.go` 归档实体过滤。 |
| `internal/server/archive_api_test.go` | 本片完整三层 HTTP 线缆测试矩阵。 |
| `internal/cli/archive_cmd.go` & `root.go` & `archive_cmd_test.go` | 注册 `space archive`、`entity archive`、`archive list|restore` CLI 命令及端到端单测。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestArchiveAPI_SpaceAndEntityArchiveRestore_PreservesManualTombstones`：空间内先有一条**人工撤回声明 C1** + 一条**活跃声明 C2** -> 归档该实体（生成 `tb-archive-<batch>-C2`）-> 验证 `GET /api/v1/search` 与 `POST /api/v1/eval` 均搜不到该实体 -> 带 `restore_local_claims: true` 恢复 -> 断言 **C2 恢复活跃、C1 仍保持人工撤回（绝不误复活！）且跨目录 `PeerLink` 仍保持 `REVOKED`**！
2. `TestArchiveAPI_KindClaimBoundedScanAndCLI`：`GET /api/v1/archive-bin?kind=CLAIM&limit=10` 正常分页返回已撤回声明；验证 `erya space archive` / `erya entity archive` / `erya archive list|restore` CLI 全链路。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestArchiveAPI_RootConfirmMismatchOrPathConflict_Returns400Or409`：归档 `/`、`confirm_path` 不匹配返回 `400`；原路径已存在同名活跃目录返回 `409 PATH_CONFLICT`。
2. `TestArchiveAPI_NoPurgeEndpoint_Returns404Or405`：`DELETE /api/v1/archive-bin` 返回 `404`/`405`。

### 3.3 对抗性与安全边缘测试（`TestArchiveAPI_Adversarial`）
- **活跃空间内归档单个实体后 `GET /api/v1/search` 100% 不可搜到**；
- **`restore` 缺双边或全祖先 `PermGovern` 均返回 `403`**；
- **`AGENT` 调全部归档/恢复端点返回 `403 GOVERNANCE_HUMAN_ONLY`**；
- **无权 `user:bob` 调 `GET /api/v1/archive-bin?kind=ALL&q=secret` 零泄漏 `/vault` 目录/实体/声明**。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/server/... ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
