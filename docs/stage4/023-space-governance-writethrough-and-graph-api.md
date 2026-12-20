# 分片 023：空间入账、维基审批/回退、L3 `RW` 软链接直连写穿、两阶段上提与 `< 5ms` 实体图预览 REST API

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2.2、§2.3、§3.2、§3.3。
> **前置依赖**：`022`（`ActorClient`、双主体鉴权中间件、`Server`）。
> **工作量预算**：`C=4, B=3, L=1 (≈650 LOC touched), S=3, G=0 => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片把 `erya` 最核心的业务读写与预览能力全部暴露为强类型 REST API：
1. **空间证据入账与 L3 `RW` 软链接直连写穿（`POST /api/v1/spaces/mutations`）**：
   - 普通写入：自动收集 `AncestorOntologies` 与 `CatalogSnapshot`，路由至 `SpaceActor(req.SpacePath).ApplyMutation`；
   - **经软链接写穿（`req.ViaSymlinkLinkID != ""`）**：先向 `SpaceCatalogActor` 预检 `ResolveWriteThroughTarget(viaSpacePath, linkID, expectedEpoch, principal)`（校验 `Active`、`Mode == RW`、`ExpectedEpoch`、入口门禁 `!= READ_ONLY`），通过后由 **L3 直接把写请求路由至真实宿主 `SpaceActor(link.HostSpacePath)`**（携带 `ViaSymlink: link.ViaSpacePath`、`NotifyViaSpace: link.ViaSpacePath`、`NotifyLinkID: link.LinkID`），彻底杜绝 `SpaceActor(B) -> SpaceActor(A)` 同步互锁！
2. **维基审批、故障 Agent 批量回退、只读推理与两阶段单向上提（`handlers_space.go`）**：
   - `POST /api/v1/spaces/pending/{pendingID}/review`（人类必填批注）；
   - `POST /api/v1/spaces/rollback-bot`（人类一键回退异常 Agent 批次，默认保留人审项）；
   - `POST /api/v1/spaces/query`（校验 `PermRead` 后锁外执行 `EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`）；
   - `POST /api/v1/spaces/hoist`（严格按 `BeginCoordination` → 校验非下移 `PlanAndApplyHoist` → 写祖先/子空间 → `defer FinishCoordination(abort/commit)` 编排，失败自动释放协调锁！）。
3. **零侧信道 `< 5ms` 实体关联图预览（`POST /api/v1/entities/preview`，`handlers_graph.go`）**：
   - 从 `SpaceCatalogActor` 读取 `EntityFootprints[entity_id]`，仅对调用者拥有 `PermRead` 的空间拉取 `SpaceState` 并调用 `domain.PreviewEntityGraph`；当调用者对包含该实体的**任何**空间均无读权限时，一律返回 **`404 NOT_FOUND`**（绝不泄漏 `restricted_refs`！）。

---

## 2. 精确文件清单（共 6 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/hoist.go` | `domain` | 导出纯辅助 `BuildHoistAncestorMutation`（复用已有上提构造逻辑，供 L3 将祖先上提提交至 `SpaceActor(ancestor)`） |
| Modify | `internal/server/facade.go` | `server` | 增量补齐 `BeginCoordination`/`FinishCoordination`/`ApplySpaceMutation`/`ReviewPending`/`RollbackBotBatch`/`QuerySpace`/`CollectAncestorOntologies` |
| Create | `internal/server/handlers_space.go` | `server` | 5 个空间写/审批/回退/查询/上提 REST Handler（拆为短函数严守 `funlen <= 80`） |
| Create | `internal/server/handlers_graph.go` | `server` | `POST /api/v1/entities/preview` 零侧信道实体关联图预览 Handler |
| Modify | `internal/server/server.go` | `server` | 注册上述 6 条 `/api/v1/spaces/...` 与 `/api/v1/entities/preview` 路由 |
| Create | `internal/server/space_api_test.go` | `server_test` | 四幕剧 HTTP 闭环、RW 软链接写穿、批注/Bot 回退、Hoist 与零泄漏预览 `TestSpaceAPI_Adversarial` |

---

## 3. 保姆级实现细则（冻结 Request/Response Wire 契约）

### 3.1 6 条 REST 端点 JSON 契约

1. **`POST /api/v1/spaces/mutations`**：
   - Request：`{space_path, via_symlink_link_id?, expected_symlink_epoch?, summary, mutation: domain.WriteMutation}`
   - **L3 `RW` 软链接直连写穿本地预检（兼容 `MemCluster` 与 `DaprActorHost`！）**：先调 `GetCatalogSnapshot`（不传 `CheckLinkID`）取得 `snap.Catalog`；若 `via_symlink_link_id != ""`，在进程内直接调用纯函数 **`domain.ResolveWriteThroughTarget(snap.Catalog, req.SpacePath, req.ViaSymlinkLinkID, req.ExpectedSymlinkEpoch, principal)`**（保留强类型 `errors.Is`：`ErrSymlinkReadOnly` → `403`、`ErrStaleSymlinkEpoch` → `409`、`ErrAgentModeReadOnly` → `403`），通过后直连宿主 `SpaceActor(link.HostSpacePath)` 并填入 `ViaSymlink: link.ViaSpacePath`、`NotifyViaSpace: link.ViaSpacePath`、`NotifyLinkID: link.LinkID`；
   - **普通宿主写软链接通知**：当 `via_symlink_link_id == ""` 且 `snap.Catalog.Symlinks` 中存在 `Active && HostSpacePath == normSpacePath` 的软链接时，按 `LinkID` 字典序选取首条活跃软链接填充 `NotifyViaSpace`/`NotifyLinkID`，随单次 `ApplySpaceMutation` 触发 `ProjectionQueue` 推送（绝不循环重复调用 `ApplySpaceMutation`！）；
   - Response：`200`（`COMMITTED`）或 `202`（`QUEUED_FOR_REVIEW`），Body 为 `space.ApplyMutationResp`；若 `Accepted == false` 按 `ErrorCode` 映射 `400`/`403`/`409` 返回 `APIError`。
2. **`POST /api/v1/spaces/pending/{pendingID}/review`**：
   - Request：`{space_path, approve: bool, comment: string}`
   - Response：`200` + `space.ReviewPendingResp`（空 `comment` 返回 `400`，`AGENT` 调用返回 `403`，不存在返回 `404`）。
3. **`POST /api/v1/spaces/rollback-bot`**：
   - Request：`{space_path, req: domain.BotRollbackReq}`
   - Response：`200` + `space.RollbackBotResp`（`AGENT` 调用返回 `403`）。
4. **`POST /api/v1/spaces/query`**：
   - Request：`{space_path, kind: space.QueryKind, case_id?, eval_opts?, from_rev_id?, to_rev_id?, candidate_rule?, mask_after_seq?}`
   - **前置读鉴权**：必须先调 `GetCatalogSnapshot` 并调用 `domain.EffectivePermissions(cat, principal, spacePath).Has(domain.PermRead)`，无读权限直接返回 `403`（绝不跳过鉴权直调 `SpaceActor.QuerySpace`！）；
   - Response：`200` + `space.QuerySpaceResp`。
5. **`POST /api/v1/spaces/hoist`**：
   - Request：`{child_space_path, ancestor_space_path, op_id, hoist: domain.HoistEntityReq}`
   - 执行步骤（不改动 Stage 3 `SpaceActor` TLA+ 规约的干净 L3 编排）：① 校验 `IsStrictAncestor(ancestor, child)`（若是下移 `Ancestor -> Child` 或同路径立即返回 `403 DEMOTION_FORBIDDEN`，平行非祖先返回 `400 INVALID_INPUT`）；② `BeginCoordination(op_id)`（若 `Started == false` 返回 `409 COORDINATION_BUSY`），并 `defer` 若未提交则 `FinishCoordination(Abort: true)`；③ 读取 `child` 与 `ancestor` 的 `RAW_STATE`，先用 `domain.PlanAndApplyHoist` 校验双门禁与权限，再调 `domain.BuildHoistAncestorMutation` 构造祖先空间的 `WriteMutation`，经 `ApplySpaceMutation(ancestor)` 落账（若祖先为 `REVIEW_REQUIRED` 返回 `202` 待批注；若 `COMMITTED` 则调 `FinishCoordination(Abort: false, OldHostPath, NewHostPath, OldEntityID, NewAnchorID)` 重定向受影响软链接并返回 `200`；注：子空间本地 `HoistedAnchor`/`InheritedBaseline` 持久化留待后续 `SpaceActor` 专有 RPC 扩展，本片确保祖先基准落账与软链接重定向 100% 原子闭环！）。
6. **`POST /api/v1/entities/preview`**：
   - Request：`domain.GraphPreviewReq`（`{entity_id, max_hops?, super_node_degree_threshold?}`）
   - 执行步骤：① 调 `GetCatalogSnapshot` 获取 `Catalog`；② 查 `cat.EntityFootprints[req.EntityID]`，筛选调用者拥有 `PermRead` 的空间集合 `readableSpaces`；③ 若 `len(readableSpaces) == 0`，**直接返回 `404 {"code":"ENTITY_NOT_FOUND","message":"..."}`**；④ 仅对 `readableSpaces` 调 `QuerySpace(RAW_STATE)` 组装 `spaces map[string]domain.SpaceState`，调用 `domain.PreviewEntityGraph(cat, spaces, principal, req)` 返回 `200`！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestSpaceAPI_FourNumbersAndWikipediaGovernanceOverHTTP`：通过真实 HTTP 完成词表/规则注册、`REVIEW_REQUIRED` 下 Agent 提交入队（`202`）→ 人类填批注审批（`200`）→ `POST /api/v1/spaces/query` 验证 `EVAL_SNAPSHOT` 得出 4 人 `took_part`、`CONTESTED` 3:1 报道折叠与撤回后 `JudgmentReceipt` 标红 → `AUTOPILOT` 故障批次写入 → `POST /api/v1/spaces/rollback-bot` 一键回退并保留人审项；
2. `TestSpaceAPI_RWSymlinkDirectWriteThroughAndPreviewZeroLeakage`：经 `POST /api/v1/spaces/mutations` 带 `via_symlink_link_id` 写穿宿主 `/china/pudong`，`WaitOutboxDrained` 后断言 `/overseas/sg` 收到投影；测试 `RO` 软链接写穿返回 `403`、过期 `Epoch` 返回 `409`；测试 `POST /api/v1/entities/preview` 对仅存在于 `VaultFence` 隔离区 `/internal/hr` 的实体返回 `404`（零 `restricted_refs` 泄漏），对跨可见+隔离区的实体返回 `200` 且 `restricted_refs == 1`；
3. `TestSpaceAPI_Adversarial`：覆盖无读权限调 `POST /api/v1/spaces/query` 返回 `403`、`POST /api/v1/spaces/hoist` 企图下移返回 `403`、人类审批空批注返回 `400`、`AGENT` 调 `rollback-bot` 返回 `403`。

```powershell
go run ./scripts/check-go-quality.go
```
