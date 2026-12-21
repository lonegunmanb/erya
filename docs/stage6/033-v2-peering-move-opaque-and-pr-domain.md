# 切片 033：L1 VPC Peering 跨目录关系、自由搬家/哑对象与 Owner 直写 + 强制 PR

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`（`internal/domain/visibility.go` 与 `EntityRegistry`）

---

## 1. 目标与边界

在 `internal/domain` 中实现 v2 的三大核心协同状态机（纯确定性、零外部 I/O）：
1. **VPC Peering 式跨目录关系（`internal/domain/peering.go`）**：
   - 跨目录关系 `PeerLink` 状态：`PENDING_TARGET` -> `ACTIVE` / `REJECTED` / `REVOKED`；
   - **新增与修改**：默认需发起方目录批准 + 目标实体所属目录 Owner 批准；若目标实体 `AutoAcceptLinks == true`，则发起方通过后直接激活为 `ACTIVE`；对已激活的边**修改关系类型/载荷（如“接受投资”改为“控股”）必须重新进入 `PENDING_TARGET` 经对方审批**（除非 `AutoAcceptLinks == true`）；
   - **单方撤回（Revoke）**：任一端所属目录 Owner（或单方发起撤回经本方目录 Review）即可立即将边置为 `REVOKED`，无需等待对方同意。
2. **自由搬家与零信息哑对象（`internal/domain/move.go`）**：
   - `MoveEntity`：允许实体在任意两个目录间移动（**彻底无 `DEMOTION_FORBIDDEN` 限制**），校验搬出目录与搬入目录的 `PermGovern`（人类 Owner），原子更新 `CatalogState.EntityRegistry` 与关联 `PeerLinks` 锚点（无需跨 `SpaceState` 搬运历史账本）；
   - `BuildOpaqueStub(refHandle string) OpaqueStub`：当某查询/推理者对目标实体失去读权或有效可见性时，构造零信息哑对象（仅 `Opaque: true`、`Label: "[REDACTED]"`、`RefHandle` 为确定性不透明句柄如 `opaque:<link_id>`，**绝不含真实实体 ID、名称、属性、声明或目标目录路径**）。
3. **Owner 直写 + 强制 PR 写门禁与 v2 入账入口（`internal/domain/governance.go`）**：
   - 实现 `EvaluateV2WriteGate(cat CatalogState, principal protocol.CallerPrincipal, targetSpace string) (WriteGateDecision, error)`：
     - 目标目录人类 **Owner（`PermGovern`）** -> **`WriteGateDirect`**（无需审批直接生效）；
     - `AGENT` 且目标目录 `AgentMode == READ_ONLY` -> 拒绝（`ErrAgentModeReadOnly`）；
     - `AGENT` 且目标目录 `AgentMode == AUTOPILOT` 且具备 `PermWrite` -> **`WriteGateDirect`**；
     - 其余所有能访问目标目录的调用者（含本目录非 Owner 成员、仅有 `PermRead` 的跨目录外部人类用户、`REVIEW_REQUIRED` 下的 Agent）-> **`WriteGateQueuePR`**（强制进入 `PendingQueue` 待目标目录人类 Owner 批准）；
   - **必须新增导出函数 `ApplySpaceMutationV2(...)`**（调用 `EvaluateV2WriteGate`，使非 Owner 人类与外部 `PermRead` 人类均经 `enqueuePendingRevision` 进入 `PendingQueue`，不再被 `ApplySpaceMutationWithOrigin` 强制走 `applyDirectSpaceMutation`）；
   - **收紧 `ReviewPendingRevision` 的审批权限**：仅允许目标目录**人类 Owner（`PermGovern`）**批准/驳回 PR（修正旧 `requireGovernancePermission` 允许仅有 `PermWrite` 的非 Owner 人类自批 PR 的漏洞！）。

- **严禁触碰**：保留现有 `ApplySpaceMutation` 旧签名兼容直至 `035`/`038`，不删 v1 文件，不改 `internal/server`/`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/peering.go` | `PeerLinkStatus`、`PeerLink`、`ProposePeerLinkReq`、`ModifyPeerLinkReq`、`ReviewPeerLinkReq`、`RevokePeerLinkReq`、`ProposePeerLink`、`ModifyPeerLink`、`ReviewPeerLink`、`RevokePeerLink`。 |
| `internal/domain/move.go` | `MoveEntityReq`、`MoveEntityResult`、`OpaqueStub`、`MoveEntity`、`BuildOpaqueStub`、`ResolveEntityAccess`。 |
| `internal/domain/catalog.go` | 在 `CatalogState` 中新增 `PeerLinks map[string]PeerLink \`json:"peer_links,omitempty"\`` 并在 `Clone()` 中深拷贝。 |
| `internal/domain/governance.go` | 新增 `WriteGateDecision`、`EvaluateV2WriteGate`、`ApplySpaceMutationV2`，并收紧 `ReviewPendingRevision` 为仅允许 `PermGovern` 人类 Owner 审批。 |
| `internal/domain/peering_move_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 安全对抗）。 |

---

## 3. 冻结数据模型与核心不变式（保姆级）

### 3.1 `PeerLink` 数据结构与状态流转（`internal/domain/peering.go`）

```go
type PeerLinkStatus string

const (
    PeerLinkPendingTarget PeerLinkStatus = "PENDING_TARGET"
    PeerLinkActive        PeerLinkStatus = "ACTIVE"
    PeerLinkRejected      PeerLinkStatus = "REJECTED"
    PeerLinkRevoked       PeerLinkStatus = "REVOKED"
)

type PeerLink struct {
    LinkID           string         `json:"link_id"`
    SourceSpacePath  string         `json:"source_space_path"`
    SourceEntityID   string         `json:"source_entity_id"`
    TargetSpacePath  string         `json:"target_space_path"`
    TargetEntityID   string         `json:"target_entity_id"`
    Predicate        string         `json:"predicate"`
    Version          uint64         `json:"version"`
    Status           PeerLinkStatus `json:"status"`
    AutoAccepted     bool           `json:"auto_accepted,omitempty"`
    ProposedBy       string         `json:"proposed_by"`
    ReviewedBy       string         `json:"reviewed_by,omitempty"`
    ReviewComment    string         `json:"review_comment,omitempty"`
    RevokedBySpace   string         `json:"revoked_by_space,omitempty"`
    RevokedByActor   string         `json:"revoked_by_actor,omitempty"`
    RevokeReason     string         `json:"revoke_reason,omitempty"`
}

type ProposePeerLinkReq struct {
    LinkID          string `json:"link_id"`
    SourceSpacePath string `json:"source_space_path"`
    SourceEntityID  string `json:"source_entity_id"`
    TargetSpacePath string `json:"target_space_path"`
    TargetEntityID  string `json:"target_entity_id"`
    Predicate       string `json:"predicate"`
}

type ModifyPeerLinkReq struct {
    LinkID    string `json:"link_id"`
    Predicate string `json:"predicate"`
}

type ReviewPeerLinkReq struct {
    LinkID  string `json:"link_id"`
    Approve bool   `json:"approve"`
    Comment string `json:"comment"`
}

type RevokePeerLinkReq struct {
    LinkID string `json:"link_id"`
    Reason string `json:"reason"`
}
```

- **核心业务规则**：
  1. `ProposePeerLink`：
     - 校验 `SourceSpacePath != TargetSpacePath`（同目录直接写普通 `Claim`，不走 `PeerLink`）；
     - 校验调用者在 `SourceSpacePath` 至少有 `PermWrite`（或 `PermGovern`），且**通过 `CanCallerReadObject` 确认目标实体对 `SourceSpacePath` 和调用者均可见**（不可见直接返回 `ErrEntityNotFound` 防探测！）；
     - 若目标实体 `EntityRegistry[TargetEntityID].AutoAcceptLinks == true`，状态直接置为 `PeerLinkActive`（`AutoAccepted = true`）；否则置为 `PeerLinkPendingTarget`；`Version = 1`。
  2. `ReviewPeerLink`：
     - 仅限**目标实体当前所属目录**（动态查 `EntityRegistry[TargetEntityID].OwnerSpacePath`，兼容实体搬家后由新目录 Owner 审批！）的**人类 Owner（`PermGovern`）**执行；
     - 仅允许对 `PeerLinkPendingTarget` 状态审批，且 `Comment` 去空不可为空；
     - `Approve == true` -> `PeerLinkActive`，`Approve == false` -> `PeerLinkRejected`。
  3. `ModifyPeerLink`：
     - 仅允许对 `PeerLinkActive` 状态发起修改（如 `Predicate` 从 `"invested_by"` 改为 `"controlled_by"`），由源目录授权者发起；
     - `Version++`；若目标实体当前 `AutoAcceptLinks == true` 则保持 `PeerLinkActive`，否则**强制退回 `PeerLinkPendingTarget` 等待目标目录 Owner 重新审批**！
  4. `RevokePeerLink`：
     - 允许**源目录或目标目录任意一方**的人类 Owner（`PermGovern`）单方执行（`Reason` 去空非空）；
     - 对 `PeerLinkActive` 或 `PeerLinkPendingTarget` 均可立即置为 `PeerLinkRevoked`，记录 `RevokedBySpace` / `RevokedByActor` / `RevokeReason`；
     - **不可逆性**：`PeerLinkRevoked` 绝不可直接恢复为 `PeerLinkActive`（如需重建必须重新 `ProposePeerLink`）。

### 3.2 自由搬家 `MoveEntity` 与 `OpaqueStub`（`internal/domain/move.go`）

- `MoveEntity(cat CatalogState, actor protocol.CallerPrincipal, req MoveEntityReq) (CatalogState, MoveEntityResult, error)`：
  - `MoveEntityReq{EntityID, FromSpacePath, ToSpacePath, NewVisibility *Visibility, NewAutoAccept *bool}`；
  - 必须是人类 `USER`，且**同时对 `FromSpacePath` 与 `ToSpacePath` 拥有 `PermGovern`**（防越权偷搬实体！）；
  - 允许向上、向下、跨任意分支移动（**零 `DEMOTION_FORBIDDEN` 限制**）；
  - 更新 `CatalogState.EntityRegistry[EntityID].OwnerSpacePath = toNorm`（以及可选的 `Visibility` / `AutoAcceptLinks`）；同步更新 `PeerLinks` 中以该实体为源/目标的实时 `SourceSpacePath`/`TargetSpacePath` 引用锚点（确保后续 `ReviewPeerLink` / `RevokePeerLink` 始终指向当前最新宿主目录！）。
- `ResolveEntityAccess(cat CatalogState, caller protocol.CallerPrincipal, viewerSpace, entityID string) (EntityMeta, *OpaqueStub, bool)`：
  - 若实体在 `EntityRegistry` 中存在且 `CanCallerReadObject` 为 `true` -> 返回 `(meta, nil, true)`；
  - 否则返回一个 `OpaqueStub{Opaque: true, Label: "[REDACTED]"}`（**零名称、零属性、零 `OwnerSpacePath`**）与 `accessible = false`！

---

## 4. 绵密测试矩阵（`internal/domain/peering_move_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestPeerLink_InvestmentToControl_FullLifecycle`：
   - `/company` 发起 `invested_by` 连向 `/investor` 的 `ent:corp-a`（`auto_accept_links=false`）-> `PENDING_TARGET`；
   - `/investor` Owner 批准 -> `ACTIVE`（`version=1`）；
   - `/company` 调用 `ModifyPeerLink` 改为 `controlled_by` -> 重新进入 `PENDING_TARGET`（`version=2`）；
   - `/investor` Owner 再次批准 -> `ACTIVE`；
   - `/company` 单方调用 `RevokePeerLink` -> 立即 `REVOKED`（无需 `/investor` 同意）。
2. `TestPeerLink_AutoAcceptLinks_ImmediateActive`：目标实体 `auto_accept_links=true`，新增与修改均免对方审批直接 `ACTIVE`。
3. `TestMoveEntity_DownwardAndCrossBranch_AndAccessResolution`：
   - 实体从 `/` 下移到 `/sales/vip`（过去被禁止的下移现在合法！）；
   - 搬至 `INTERNAL` 包但实体保持 `PUBLIC` -> 外部有读权调用者 `ResolveEntityAccess` 返回正常实体（非哑对象）；
   - 搬至 `PRIVATE` 包或 `VaultFence` 目录 -> 外部调用者 `ResolveEntityAccess` 返回零信息 `OpaqueStub`。
4. `TestEvaluateV2WriteGate_OwnerDirectVsMandatoryPR`：
   - 目录 Owner（`PermGovern`）-> `WriteGateDirect`；
   - 本目录仅有 `PermWrite` 的非 Owner 人类 -> `WriteGateQueuePR`；
   - 外部仅有 `PermRead` 且可见该目录的人类 -> `WriteGateQueuePR`；
   - `AUTOPILOT` 目录的授权 `AGENT` -> `WriteGateDirect`；
   - `REVIEW_REQUIRED` 目录的授权 `AGENT` -> `WriteGateQueuePR`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestPeerLink_SameSpaceOrBlankFields_Rejected`：同目录建 `PeerLink`、空 `Predicate`、空审批 `Comment`、空撤回 `Reason` 均报错。
2. `TestPeerLink_ReviewAlreadyActiveOrRevoked_Rejected`：对非 `PENDING_TARGET` 的链接审批、或试图复活已 `REVOKED` 的链接均报错。
3. `TestMoveEntity_SameSpaceOrMissingEntity_Rejected`：`From == To` 或不存在实体报错。

### 4.3 对抗性与安全边缘测试（`TestPeeringMove_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `propose_link_to_vault_fence_entity_zero_leak` | 无 `/vault` 读权的调用者试图对 `/vault` 中的 `ent:secret` 发起 `ProposePeerLink` | 返回 `ErrEntityNotFound`（不泄漏实体或目录存在性） |
| `bot_cannot_approve_or_revoke_peer_link_or_move` | `AGENT` 尝试调用 `ReviewPeerLink`、`RevokePeerLink`、`MoveEntity` | 全部返回 `ErrGovernanceHumanOnly` |
| `source_owner_cannot_self_approve_target_peering` | 仅拥有源目录 `PermGovern`（无目标目录 `PermGovern`）的人类试图批准 `PENDING_TARGET` | 返回 `ErrPermissionDenied` |
| `move_entity_without_both_govern_denied` | 仅有 `FromSpace` 的 `PermGovern` 但无 `ToSpace` 的 `PermGovern`（或反之）试图搬家 | 严格返回 `ErrPermissionDenied`，状态零变更 |
| `opaque_stub_contains_zero_metadata_and_path` | 实体搬入 `/hr/secret-vault` 后，外部调用 `ResolveEntityAccess` 并 JSON 序列化 `OpaqueStub` | 序列化后的 JSON **绝不含实体名、`/hr/secret-vault`、或 `AutoAcceptLinks`** |
| `read_only_directory_blocks_agent_pr` | `AGENT` 向 `READ_ONLY` 目录调用 `EvaluateV2WriteGate` / `ApplySpaceMutationV2` | 严格返回 `ErrAgentModeReadOnly`（连 PR 都不允许提交） |
| `non_owner_with_perm_write_cannot_self_approve_pr` | 仅持 `PermWrite`（无 `PermGovern`）的人类调用 `ApplySpaceMutationV2` 入队 PR 后，再调用 `ReviewPendingRevision` 试图自批 | `ApplySpaceMutationV2` 强制入队 `QUEUED_FOR_REVIEW`；`ReviewPendingRevision` 严格返回 `ErrPermissionDenied` |
| `owner_of_unrelated_space_cannot_revoke_link` | 既非源目录也非目标目录 Owner 的第三人试图 `RevokePeerLink` | 返回 `ErrPermissionDenied` |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（本片每个新增导出/私有函数均被 `peering_move_test.go` 覆盖，满足 `deadcode -test` 零告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
