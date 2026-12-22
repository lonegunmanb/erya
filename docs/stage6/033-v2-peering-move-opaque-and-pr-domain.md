# 切片 033：L1 VPC Peering（双边审批/版本绑定/证据绑定）、搬家事实定位与强制 PR

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`（`internal/domain/visibility.go` 与 `EntityRegistry`）

---

## 1. 目标与边界

在纯确定性 `internal/domain` 中实现 v2 三大治理与身份状态机（彻底堵住评审指出的治理落差与搬家事实定位缺口）：
1. **VPC Peering 跨目录关系（`internal/domain/peering.go`）**：
   - 严格区分 **提议（Propose）**、**源端审批（`PENDING_SOURCE`）** 与 **目标端审批（`PENDING_TARGET`）**：
     - 源目录人类 Owner（`PermGovern`）发起或修改 -> 源端即时获批，若目标 `auto_accept_links == true` 直接 `ACTIVE`，否则进 `PENDING_TARGET`；
     - 源目录非 Owner 成员（`PermWrite`）发起或修改 -> **一律先进入 `PENDING_SOURCE`**！**即使目标实体 `auto_accept_links == true`，普通写者也绝不可跳过源端 Owner 审查！**待源端 Owner 批准后，再按目标 `auto_accept_links` 决定立即 `ACTIVE` 或进 `PENDING_TARGET`；
   - **版本绑定防审批重放与禁自批边界（`CE-07`）**：`ReviewPeerLinkReq` 必须携带 `ExpectedVersion uint64` 与 `Side`（`SOURCE` / `TARGET`）；若当前 `link.Version != req.ExpectedVersion`（如修改语义后迟到的旧版本批准），**严格返回 `ErrStaleLinkVersion`**！`PeerLink` 记录完整 `ProposedByPrincipal` 与 `LastModifiedBy`（每次 `ModifyPeerLink` 必须更新 `LastModifiedBy` 为当前修改者）；当 `Side == PeerReviewSource` 时，**严禁 `reviewer.IdentityID == link.LastModifiedBy` 自批自己提交或修改的 `PENDING_SOURCE` 申请**；当 `Side == PeerReviewTarget` 时，若同一人类管理员同时合法持有源目录与目标目录 `PermGovern`（单管理员部署场景），允许其执行目标端确认（防止单人空间死锁），非 Owner 绝不可审批；
   - **证据绑定（连通图与事实图一致）**：`PeerLink` 必须携带 `EvidenceClaimID` + `EvidenceOriginSpace`（或显式建模的 `DeclaredObsID`），避免孤立的“无证据拓扑连接”凭空制造 Mangle 业务事实；
   - **单方撤回（Revoke）**：源或目标任一端当前所属目录的人类 Owner 单方提交（带非空 `Reason`）即立刻置为 `REVOKED`（不可逆）。
2. **三元身份解耦、自由搬家与事实定位索引（`internal/domain/move.go`）**：
   - 引入 **`FactLocator`** 与 **`CatalogState.EntityFactIndex map[string][]FactLocator`**（记录稳定 `EntityID` 关联的所有事实引用：`OriginSpacePath`、`ClaimID`、`Predicate`、`Polarity`、`PeerLinkID`、`EntityArgIDs`）；
   - `MoveEntity`：允许任意目录间自由搬家（零 `DEMOTION_FORBIDDEN`），需同时具备搬出与搬入目录人类 `PermGovern`；更新 `EntityRegistry[EntityID].OwnerSpacePath` 与关联 `PeerLinks` 实时归属目录，**同时完整保留 `EntityFactIndex` 中的原 `OriginSpacePath`、`ClaimID` 与撤回路径**（不复制根证据，也不自动公开来源目录的其他无关原始材料！）；
   - **`UpdateEntitySettings`（原地修改实体配置）**：允许实体当前所属目录的人类 Owner（`PermGovern`）**不搬家即原地更新** `Visibility` 与 `AutoAcceptLinks`（解决 `new-01` 词条头开关与 CLI/MCP 原地配置需求，零 hack）；
   - 既有活跃关系在搬家后保留稳定 `LinkID`、版本与审批历史（支撑 `CE-01` 目录重排不变性）；搬家后修改语义按新归属目录重审；
   - `BuildOpaqueStub(refHandle string) OpaqueStub` 与 `ResolveEntityAccess(...)`：仅对无权或可见性收缩的实体返回零信息哑对象（`Opaque: true, Label: "[REDACTED]"`, `RefHandle` 绝不含真实 `EntityID`/名称/目录路径）。
3. **Owner 直写 + 强制 PR、`PermGovern` 专属审批与有界写差分（`internal/domain/governance.go`）**：
   - 实现 `EvaluateV2WriteGate` 与导出入口 **`ApplySpaceMutationV2(..., writeDiffMaxFacts int)`**：
     - **严禁对人类 PR 误调 `requireWritePermission`**：目标目录人类 Owner（`PermGovern`）直写；目标目录 `PermWrite` 非 Owner 与外部可见 `PermRead` 人类一律经 `enqueuePendingRevision` 进入 `PendingQueue`（PR）；`AGENT` 仍须满足 `PermWrite` ∩ `AgentCeiling` 并遵守 `AgentMode`（`READ_ONLY` 拒绝、`REVIEW_REQUIRED` 入队、`AUTOPILOT` 直写）；
     - **有界本地差分防写入阻塞（`CE-08`）**：在 `domain.ApplyResult` 新增 `NeedsReeval bool \`json:"needs_reeval,omitempty"\``；当 `finalizeSpaceEvaluation` 传入 `EvalOptions{MaxCreatedFacts: writeDiffMaxFacts}` 命中 `ErrEvalFactLimitExceeded` 时，**`ApplySpaceMutationV2` 绝不回滚已校验合法的账本变更**，必须照常提交账本、修订号与邻接索引，并返回 `(committedState, ApplyResult{Outcome: OutcomeCommitted, Revision: &rev, NeedsReeval: true}, nil)`！
   - **收紧 `requireGovernancePermission` 为仅限 `PermGovern` + 禁 PR 自批**：同时覆盖 `ReviewPendingRevision` 与 `RollbackAgentBatch`，彻底堵住仅持 `PermWrite` 的非 Owner 人类自批 PR 或误回退的漏洞；同时在 `ReviewPendingRevision` 中**显式禁止人类提交者自批自己的 PR**（`pending.Author.Kind == PrincipalUser && reviewer.IdentityID == pending.Author.IdentityID` -> `ErrPermissionDenied`；而人类委托人 `OnBehalfOfUser` 审阅其 `[Bot]` Agent 在 `REVIEW_REQUIRED` 下提交的 PR 是合法的 Human-in-the-Loop 审阅，予以放行！）；
   - **支持 `PendingRevision.TargetEntityIDs` 与 `BotRollbackReq.DryRun`**：在 `internal/domain/revision.go` 为 `PendingRevision` 新增 `TargetEntityIDs []string \`json:"target_entity_ids,omitempty"\``（自动从 `Mutation` 的提及/声明/墓碑中提取，供 `041` `/api/v1/inbox?entity_id=` 精准过滤）；在 `BotRollbackReq` 新增 `DryRun bool \`json:"dry_run,omitempty"\``（供 `new-02` 故障 Bot 回退先预演波及范围再执行，零落账副作用！）。

- **严禁触碰**：保留旧 `ApplySpaceMutationWithOrigin` 签名兼容至 `039`，不删 v1 文件，不改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/errors.go` | 新增 `ErrPeerLinkNotFound`、`ErrStaleLinkVersion` 哨兵错误。 |
| `internal/domain/peering.go` | `PeerLinkStatus`（含 `PENDING_SOURCE`）、`PeerReviewSide`、`PeerLink`、`ProposePeerLinkReq`、`ModifyPeerLinkReq`、`ReviewPeerLinkReq`（含 `ExpectedVersion`）、`RevokePeerLinkReq` 及对应纯函数。 |
| `internal/domain/move.go` | `FactLocator`、`MoveEntityReq`、`MoveEntityResult`、`UpdateEntitySettingsReq`、`OpaqueStub`、`MoveEntity`、`UpdateEntitySettings`、`UpsertEntityFactLocators`、`CanReadFactLocator`、`BuildOpaqueStub`、`ResolveEntityAccess`。 |
| `internal/domain/catalog.go` | `CatalogState` 新增 `PeerLinks map[string]PeerLink` 与 `EntityFactIndex map[string][]FactLocator`（在 `Clone()` 中深拷贝）。 |
| `internal/domain/governance.go` & `revision.go` | 新增 `WriteGateDecision`、`EvaluateV2WriteGate`、`ApplySpaceMutationV2`（含 `writeDiffMaxFacts` 与 `ApplyResult.NeedsReeval`），`PendingRevision` 新增 `TargetEntityIDs`，`BotRollbackReq` 新增 `DryRun`，并收紧 `requireGovernancePermission` 仅限 `PermGovern` 人类 Owner。 |
| `internal/domain/peering_move_test.go` | 本片完整三层测试矩阵（含 `CE-03` 移动撤回内核与 `CE-07` 审批重放/源端越权反例）。 |

---

## 3. 冻结数据模型与核心不变式（保姆级）

### 3.1 `PeerLink` 与请求结构（`internal/domain/peering.go`）

```go
type PeerLinkStatus string

const (
    PeerLinkPendingSource PeerLinkStatus = "PENDING_SOURCE"
    PeerLinkPendingTarget PeerLinkStatus = "PENDING_TARGET"
    PeerLinkActive        PeerLinkStatus = "ACTIVE"
    PeerLinkRejected      PeerLinkStatus = "REJECTED"
    PeerLinkRevoked       PeerLinkStatus = "REVOKED"
)

type PeerReviewSide string

const (
    PeerReviewSource PeerReviewSide = "SOURCE"
    PeerReviewTarget PeerReviewSide = "TARGET"
)

type PeerLink struct {
    LinkID              string         `json:"link_id"`
    SourceSpacePath     string         `json:"source_space_path"`
    SourceEntityID      string         `json:"source_entity_id"`
    TargetSpacePath     string         `json:"target_space_path"`
    TargetEntityID      string         `json:"target_entity_id"`
    Predicate           string         `json:"predicate"`
    EvidenceOriginSpace string         `json:"evidence_origin_space"` // 绑定不可变证据所在目录
    EvidenceClaimID     string         `json:"evidence_claim_id"`     // 绑定具体 ClaimID（或显式声明 ID）
    Version             uint64         `json:"version"`
    Status              PeerLinkStatus `json:"status"`
    AutoAccepted        bool                     `json:"auto_accepted,omitempty"`
    ProposedByPrincipal protocol.CallerPrincipal `json:"proposed_by_principal"`
    LastModifiedBy      string                   `json:"last_modified_by"` // 首次为 ProposedByPrincipal.IdentityID，每次 ModifyPeerLink 更新！
    SourceApprovedBy    string                   `json:"source_approved_by,omitempty"`
    TargetReviewedBy    string         `json:"target_reviewed_by,omitempty"`
    ReviewComment       string         `json:"review_comment,omitempty"`
    RevokedBySpace      string         `json:"revoked_by_space,omitempty"`
    RevokedByActor      string         `json:"revoked_by_actor,omitempty"`
    RevokeReason        string         `json:"revoke_reason,omitempty"`
}

type ProposePeerLinkReq struct {
    LinkID              string `json:"link_id"`
    SourceSpacePath     string `json:"source_space_path"`
    SourceEntityID      string `json:"source_entity_id"`
    TargetSpacePath     string `json:"target_space_path"`
    TargetEntityID      string `json:"target_entity_id"`
    Predicate           string `json:"predicate"`
    EvidenceOriginSpace string `json:"evidence_origin_space"`
    EvidenceClaimID     string `json:"evidence_claim_id"`
}

type ModifyPeerLinkReq struct {
    LinkID              string `json:"link_id"`
    Predicate           string `json:"predicate"`
    EvidenceOriginSpace string `json:"evidence_origin_space"`
    EvidenceClaimID     string `json:"evidence_claim_id"`
}

type ReviewPeerLinkReq struct {
    LinkID          string         `json:"link_id"`
    Side            PeerReviewSide `json:"side"`             // SOURCE 或 TARGET
    ExpectedVersion uint64         `json:"expected_version"` // 必须精确等于当前 link.Version，防旧审批重放！
    Approve         bool           `json:"approve"`
    Comment         string         `json:"comment"`
}

type RevokePeerLinkReq struct {
    LinkID string `json:"link_id"`
    Reason string `json:"reason"`
}
```

### 3.2 `FactLocator`（稳定实体 -> 不可变来源账本定位）

```go
type FactLocator struct {
    OriginSpacePath string   `json:"origin_space_path"`
    ClaimID         string   `json:"claim_id"`
    Predicate       string   `json:"predicate"`
    Polarity        Polarity `json:"polarity"`
    EntityArgIDs    []string `json:"entity_arg_ids"` // 该声明涉及的全部稳定 EntityID
    PeerLinkID      string   `json:"peer_link_id,omitempty"`
}
```
- **搬家权限隔离与 `CanReadFactLocator` 铁律**：
  - `MoveEntity` 更新 `EntityRegistry[id].OwnerSpacePath = toPath`，**不删除** `EntityFactIndex[id]`（使原属性与关系在搬家后仍可通过 `OriginSpacePath + ClaimID` 定位，且在原账本撤回 `ClaimID` 后立即失效！）；
  - 定义纯函数 **`CanReadFactLocator(cat, caller, viewerSpace, locator) (bool, error)`**：① 校验 `locator.EntityArgIDs` 中每个实体的**当前** `OwnerSpacePath` 均满足 `CanCallerReadObject`（搬入 `PRIVATE`/`VaultFence` 后旧索引即刻阻断！）；② 若 `locator.OriginSpacePath` 本身为 `VaultFence` 或 `PRIVATE` 包且调用者无 `OriginSpacePath` 读权，亦严格拒绝；③ `OriginSpacePath` 中与该实体无关的其他观测/原始材料绝不因搬家而暴露给新目录！
  - 注：`internal/domain/evidence.go` 的 `validateClaimArg` 已天然允许跨目录实体 ID 引用，无需在源目录复制目标实体的 `ScopedMention`。

---

## 4. 绵密测试矩阵（`internal/domain/peering_move_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestPeerLink_NonOwnerProposal_RequiresSourceThenTargetReview`：源端普通 `PermWrite` 成员发起 `invested_by` -> `PENDING_SOURCE` -> 源端 Owner 传 `Side=SOURCE, ExpectedVersion=1` 批准 -> `PENDING_TARGET` -> 目标 Owner 传 `Side=TARGET, ExpectedVersion=1` 批准 -> `ACTIVE`。
2. `TestPeerLink_SourceOwnerModify_RequiresFreshTargetApproval`：源端 Owner 将 `invested_by` 改为 `controlled_by`（`Version` 升至 `2`）-> `PENDING_TARGET` -> 目标 Owner 传 `ExpectedVersion=2` 批准 -> `ACTIVE` -> 源端 Owner 单方 `RevokePeerLink` -> `REVOKED`。
3. `TestPeerLink_AutoAcceptLinks_SkipsTargetOnly`：目标实体 `auto_accept_links=true` 时，源端 Owner 发起直接 `ACTIVE`；源端非 Owner 发起仍先 `PENDING_SOURCE`，经源端 Owner 批准后立刻 `ACTIVE`。
4. `TestMoveEntity_PreservesFactLocatorsAndLinkHistory`：实体从 `/` 下移至 `/sales/vip`（合法），验证 `EntityFactIndex` 原 `OriginSpacePath`/`ClaimID` 定位完整保留，且 `PeerLink` 保持 `ACTIVE` 与历史审批记录。
5. `TestApplySpaceMutationV2_OwnerDirectVsMandatoryPR`：Owner 直写 `COMMITTED`；非 Owner `PermWrite` 与外部 `PermRead` 人类均入队 `QUEUED_FOR_REVIEW`，仅目录 `PermGovern` Owner 可批。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestPeerLink_MissingEvidenceBindingOrBlankFields_Rejected`：缺少 `EvidenceOriginSpace`/`EvidenceClaimID`、同目录建链、空 `Comment`/`Reason`、`ExpectedVersion == 0` 均返回 `ErrInvalidInput`。
2. `TestPeerLink_RevokedCannotBeReactivated`：对已 `REVOKED` 的链接调用 `ReviewPeerLink` 或 `ModifyPeerLink` 均拒绝。

### 4.3 对抗性与安全边缘测试（`TestPeeringMove_Adversarial` — 覆盖 `CE-07` 与 `CE-03` 域内核）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `ce07_stale_version_approval_replay_rejected` | `v1` 审批中源端调用 `ModifyPeerLink` 升至 `v2`，迟到的目标端 `ReviewPeerLink(ExpectedVersion: 1)` 到达 | 严格返回 `ErrStaleLinkVersion`，绝不激活 `v2` 新语义 |
| `ce07_non_owner_cannot_bypass_source_review_via_auto_accept` | 目标实体 `auto_accept_links=true`，源端普通 `PermWrite` 成员（非 Owner）发起 `ProposePeerLink` | 状态必须停留在 `PENDING_SOURCE`，绝不可直接 `ACTIVE` |
| `non_owner_with_perm_write_cannot_self_approve_pr` | 仅持 `PermWrite` 人类经 `ApplySpaceMutationV2` 入队 PR 后（即使随后被提拔为 `PermGovern`）调用 `ReviewPendingRevision` 自批，或对 `PENDING_SOURCE` 自批 | 均严格返回 `ErrPermissionDenied`（单管理员同时拥有源/目标目录时允许其确认 `PENDING_TARGET` 另建正例验证） |
| `update_entity_settings_in_place_human_owner_only` | `AGENT` 或非 Owner 调用 `UpdateEntitySettings` 试图开启 `auto_accept_links` | 返回 `ErrGovernanceHumanOnly` / `ErrPermissionDenied` |
| `propose_link_to_vault_fence_entity_zero_leak` | 无 `/vault` 读权者探测 `/vault` 实体发起 `ProposePeerLink` | 返回 `ErrEntityNotFound`（零存在性泄漏） |
| `bot_cannot_approve_or_revoke_peer_link_or_move` | `AGENT` 调用 `ReviewPeerLink`/`RevokePeerLink`/`MoveEntity` | 全部返回 `ErrGovernanceHumanOnly` |
| `opaque_stub_zero_metadata_and_path` | 实体搬入 `/hr/secret-vault` 后序列化 `OpaqueStub` | JSON 绝不含真实 `EntityID`、名称或 `/hr/secret-vault` |
| `read_only_directory_blocks_agent_pr` | `AGENT` 向 `READ_ONLY` 目录调用 `ApplySpaceMutationV2` | 返回 `ErrAgentModeReadOnly` |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（所有新增导出/私有函数均被测试覆盖，满足 `deadcode -test`）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
