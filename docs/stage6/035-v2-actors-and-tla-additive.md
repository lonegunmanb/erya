# 切片 035：L2 Actor v2 命令（包可见性/Imports/Peering/Move/并集查询）与 TLA+ 增量证明

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=2 + B=3 + L=1 + S=3 + G=1 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`、`033`、`034`

---

## 1. 目标与边界

按 **模型先行（Model-First TLA+）** 原则，增量扩展 L2 层的 `SpaceCatalogActor` 与 `SpaceActor` 以承接 v2 全部领域能力，同时**保持 v1 RPC 签名暂不删除**（留待 `038` 原子退役），确保本片完成后所有现有 Stage 3–5 测试继续 100% 绿灯：
1. 扩展 `contracts/actors/catalog/space_catalog_spec.go` 的 `CatalogCmdKind` 与 `CatalogCommandReq`：
   - 新增 `CmdSetVisibility`、`CmdSetImports`、`CmdProposePeerLink`、`CmdReviewPeerLink`、`CmdModifyPeerLink`、`CmdRevokePeerLink`、`CmdMoveEntity`；
   - 全部复用 `ApplyCatalogCommand` 走单一原子回合 + `SPACE_TO_JOURNAL` Outbox 审计事件发射（**不再需要两阶段协调锁**！）；
2. 扩展 `contracts/actors/space/space_spec.go`：
   - 在 `ApplyMutationReq` 新增 `UseV2WriteGate bool \`json:"use_v2_write_gate,omitempty"\``（启用 `domain.EvaluateV2WriteGate`：Owner 直写 + 非 Owner/外部强制 PR）；
   - 在 `QuerySpaceReq` 新增 `UnionSpaces map[string]domain.SpaceState`、`UnionCatalog *domain.CatalogState`、`Caller *protocol.CallerPrincipal`、`UnionOpts *domain.UnionEvalOptions` 与新查询类型 `QueryUnionEval QueryKind = "UNION_EVAL"`；
3. 运行 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out ...`（及 `--compose ... --tla-out ...`）重新生成 `*_actor.gen.go`、`domain_iface.gen.go` 与 `verification/tla/generated/*.tla`，并运行容器化 TLC 校验更新 `verification/tla/generated/proofs.lock.json`；
4. 实现 `internal/actor/catalog/domain/logic.go` 与 `internal/actor/space/domain/logic.go` 的对应纯逻辑（其中 `UseV2WriteGate == true` 时调用 `domain.ApplySpaceMutationV2`，并补齐两处 `mapDomainErrCode` 映射 `ErrGovernanceHumanOnly -> "GOVERNANCE_HUMAN_ONLY"` 与 `ErrEntityNotFound -> "ENTITY_NOT_FOUND"`），并补充完整 `MemCluster` 端到端测试。

- **严禁触碰**：`internal/server/*`、`internal/cli/*`、v1 旧命令/旧文件的删除（全部留给 `036`–`038`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `contracts/actors/catalog/space_catalog_spec.go` | 新增 7 个 v2 `CatalogCmdKind` 与 `CatalogCommandReq` 对应载荷字段（`PackageVisibility`、`DefaultObjectVisibility`、`Imports`、`ProposeLinkReq *domain.ProposePeerLinkReq`、`ModifyLinkReq *domain.ModifyPeerLinkReq`、`ReviewLinkReq *domain.ReviewPeerLinkReq`、`RevokeLinkReq *domain.RevokePeerLinkReq`、`MoveReq *domain.MoveEntityReq`）。 |
| `contracts/actors/space/space_spec.go` | 新增 `QueryUnionEval`、`ApplyMutationReq.UseV2WriteGate` 与 `QuerySpaceReq` 并集求值参数。 |
| `internal/actor/{catalog,space}/*.gen.go` & `verification/tla/generated/*` | 由 `tools/specgen/cmd/specgen` 自动重新生成，严禁手工编辑 `.gen.go` 或 `.tla`！ |
| `internal/actor/catalog/domain/logic.go` | 实现 7 个 v2 目录命令的 `DecideCatalogCommand` 分支，调用 `domain.SetSpaceVisibility` / `SetSpaceImports` / `ProposePeerLink` / `ReviewPeerLink` / `ModifyPeerLink` / `RevokePeerLink` / `MoveEntity` 并生成审计 `CognitiveEvent`；**更新 `mapDomainErrCode` 显式映射 `ErrGovernanceHumanOnly -> "GOVERNANCE_HUMAN_ONLY"`、`ErrEntityNotFound -> "ENTITY_NOT_FOUND"`、`ErrInvalidInput -> "INVALID_INPUT"`**（同步核查更新既有测试中对 Agent 治理错误码的断言）。 |
| `internal/actor/space/domain/logic.go` | 实现 `UseV2WriteGate` 写门禁分支（调用 `domain.ApplySpaceMutationV2`）与 `QueryUnionEval` 分支（调用 `domain.EvaluateSpaceUnion`）；同步补齐 `mapDomainErrCode` 映射 `ErrGovernanceHumanOnly` 与 `ErrEntityNotFound`。 |
| `internal/actor/catalog/domain/v2_logic_test.go` & `internal/actor/space/domain/v2_logic_test.go` | 本片完整三层测试矩阵（含 `MemCluster` 跨 Actor 集成测试）。 |

---

## 3. 冻结契约与 `specgen` / TLC 实操指引（保姆级）

### 3.1 `CatalogCmdKind` 新增常量与载荷

```go
const (
    CmdSetVisibility   CatalogCmdKind = "SET_VISIBILITY"
    CmdSetImports      CatalogCmdKind = "SET_IMPORTS"
    CmdProposePeerLink CatalogCmdKind = "PROPOSE_PEER_LINK"
    CmdReviewPeerLink  CatalogCmdKind = "REVIEW_PEER_LINK"
    CmdModifyPeerLink  CatalogCmdKind = "MODIFY_PEER_LINK"
    CmdRevokePeerLink  CatalogCmdKind = "REVOKE_PEER_LINK"
    CmdMoveEntity      CatalogCmdKind = "MOVE_ENTITY"
)
```
- **事件发射铁律**：所有被接受的 v2 命令均返回 `CmdCommitted`（触发 `Epoch++` 并向 `EventJournalActor` 发射 `SPACE_TO_JOURNAL` 审计事件），被拒绝返回 `CmdRejected` 并携带标准 `ErrorCode`（如 `GOVERNANCE_HUMAN_ONLY`、`PERMISSION_DENIED`、`ENTITY_NOT_FOUND`、`INVALID_INPUT`、`CONFLICT`）。
- **目录足迹同步**：`SpaceCatalogActor.SyncFootprint` 在同步 `SpaceState` 时，对新出现的本地实体自动向 `CatalogState.EntityRegistry` 补录默认归属（`OwnerSpacePath: req.SpacePath`、`Visibility: ""` 回退目录默认），不覆盖已有 `EntityRegistry` 显式配置（防覆盖用户刚搬家或刚设的 `AutoAcceptLinks`）。

### 3.2 `specgen` 与 TLC 验证顺序

1. 修改 `contracts/actors/*_spec.go` 后，使用正确入口 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out ...`（与 `--compose contracts/actors/erya_cluster_compose.go --tla-out verification/tla/generated`）重新生成全部 `.gen.go` 与 `.tla`；
2. 运行 `go run ./scripts/verify-tla.go` 确认单 Actor 与 `--compose` 联合模型全部通过 TLC 验证并刷新 `verification/tla/generated/proofs.lock.json`；
3. 严禁修改 `internal/actor/*_actor.gen.go` 生成文件！

---

## 4. 绵密测试矩阵（`v2_logic_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestCatalogActor_V2VisibilityImportsPeeringMove_HappyPath`：在真实 `MemHarness` / `MemCluster` 上依次执行 `CmdSetVisibility`、`CmdSetImports`、`CmdProposePeerLink`、`CmdReviewPeerLink`、`CmdModifyPeerLink`、`CmdRevokePeerLink`、`CmdMoveEntity`，验证状态持久化、`Epoch` 单调递增及 `EventJournalActor` 收到对应审计事件。
2. `TestSpaceActor_V2WriteGate_OwnerDirectVsNonOwnerPR`：同一目录分别以 Owner（直写 `MutCommitted`）与非 Owner 成员（入队 `MutQueuedForReview`）调用 `ApplyMutation(UseV2WriteGate: true)`，随后 Owner `ReviewPending` 批准转正。
3. `TestSpaceActor_QueryUnionEval_Default3Hop`：通过 `SpaceActor.QuerySpace(Kind: QueryUnionEval)` 验证跨 3 跳 `PeerLinkActive` 的联合推理返回正确 `EvalSnapshot`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestCatalogActor_V2Commands_InvalidPayloadReturnsRejected`：缺少必填载荷（如 `MoveReq == nil`、`ProposeLinkReq == nil`）返回 `Accepted: false, ErrorCode: "INVALID_INPUT"`，且 `Epoch` 不递增、零 Outbox 事件发射。
2. `TestSpaceActor_QueryUnionEval_MissingCallerOrCatalog_FailsClosed`：`Caller == nil` 或 `UnionCatalog == nil` 时严格返回失败/空错误，绝不降级跳过权限检查。

### 4.3 对抗性与安全边缘测试（`TestActorV2_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `sync_footprint_never_overwrites_moved_entity_owner` | 实体 `ent:1` 从 `/a` 搬到 `/b` 后，迟到的 `/a` `SyncFootprint` 到达 `SpaceCatalogActor` | `EntityRegistry["ent:1"].OwnerSpacePath` 仍保持 `/b`（抗异步乱序覆盖） |
| `bot_rejected_on_all_v2_governance_commands` | `AGENT` 向 `SpaceCatalogActor` 发送 `CmdSetVisibility`/`CmdSetImports`/`CmdReviewPeerLink`/`CmdRevokePeerLink`/`CmdMoveEntity` | 全部 `CmdRejected` + `GOVERNANCE_HUMAN_ONLY`，零 Outbox 事件 |
| `concurrent_move_and_peering_turn_locked` | 在 `NewTurnLockedInvoker` 下并发执行 `CmdMoveEntity` 与 `CmdReviewPeerLink` | `go test -race` 零竞态，且审批始终基于最新 `OwnerSpacePath` 一致性裁决 |
| `vault_fence_entity_propose_rejected_without_leak` | 无权调用者向 `SpaceCatalogActor` 发起 `CmdProposePeerLink` 指向 `VaultFence` 内实体 | 返回 `ENTITY_NOT_FOUND`，零事件泄漏 |

---

## 5. 验收门禁

1. `go run ./scripts/verify-tla.go` 通过且 `verification/tla/generated/proofs.lock.json` 已更新；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 Stage 3–5 全部旧测试绿灯）。
