# 切片 036：L2 Actor v2 协议、TLA+ 审批重放/撤回证明与写入有界差分（`NeedsReeval`）

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=2 + B=3 + L=1 + S=3 + G=1 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`、`033`、`034`、`035`

---

## 1. 目标与边界

按 **模型先行（Model-First TLA+）** 原则增量升级 L2 层的 `SpaceCatalogActor` 与 `SpaceActor`（保持 v1 签名暂存直至 `039`），同时严格落实评审中的两项核心架构约束：
1. **严禁把跨目录整份 `SpaceState` 塞进 `SpaceActor` 回合**：跨目录 `ROOTS`/`DIRECTORY` 求值放在 `037` 的读侧有界查询协调器执行，**`SpaceActor` 保持纯单空间 `< 10ms` 快速写入与单空间分页读取接口**！
2. **`SpaceCatalogActor` v2 协议与 TLA+ 关键协议证明**：
   - 新增 7 个 v2 `CatalogCmdKind`：`CmdSetVisibility`、`CmdSetImports`、`CmdProposePeerLink`、`CmdModifyPeerLink`、`CmdReviewPeerLink`（含 `Side` + `ExpectedVersion`）、`CmdRevokePeerLink`、`CmdMoveEntity`；
   - 在 `contracts/actors/catalog/space_catalog_spec.go` 中为 Peering 版本推进/旧审批拒绝/不可逆撤回建立受控状态与 TLA+ 安全不变式（聚焦评审要求的：**旧审批不得激活新语义、撤回不可逆、过期结果不得直接接纳**）；
   - `SyncFootprint` 同步更新 `CatalogState.EntityRegistry`（仅补录未注册实体，**绝不覆盖已搬家实体的最新 `OwnerSpacePath`**）与 `CatalogState.EntityFactIndex`（增量刷新该 `OriginSpacePath` 的 `FactLocator` 索引！）。
3. **`SpaceActor` 有界本地写入差分（`CE-08`）与 `ApplySpaceMutationV2`**：
   - 在 `ApplyMutationReq` 新增 `UseV2WriteGate bool`（由服务端配置决定，见 `037`）与可选 `WriteDiffMaxFacts int`（默认 `5000`）；
   - 普通写入走**有界本地差分**：若本地快照差分触达 `WriteDiffMaxFacts` 预算上限，**事实依然可靠提交落账（普通写入绝不因大目录推理超预算而失败！）**，同时置 `ApplyMutationResp.NeedsReeval = true` 并向 `EventJournalActor` 发出明确区分事件 `EventFactCommittedReevalPending`（区别于结论变更事件，防止漏发撤回/更正！）；
   - 新增单空间有界只读查询 `QueryEntitySlice`（接收 `EntityIDs []string`、可选 `AllowedClaimIDs []string`、可选 `IncludeSpaceFacts bool` 与 `MaxRows int`；按稳定顺序分页返回该空间的邻接与带命名空间根的 `SignedFactRecord`，**并实时校验 `IsClaimActive(state.Ledger, claimID, 0)` 确保撤回即时生效**，供 `037` 读侧 `BoundedGraphReader` 调用！）。
4. **修正两处 `mapDomainErrCode`**：在 `internal/actor/catalog/domain/logic.go` 与 `internal/actor/space/domain/logic.go` 显式映射 `ErrGovernanceHumanOnly -> "GOVERNANCE_HUMAN_ONLY"`、`ErrEntityNotFound -> "ENTITY_NOT_FOUND"`、`ErrStaleLinkVersion -> "STALE_LINK_VERSION"`、`ErrPredicateConflict -> "PREDICATE_CONFLICT"`、`ErrInvalidInput -> "INVALID_INPUT"`（**同步更新 Stage 3/4 旧测试中对 Agent 治理错误码断言 `"PERMISSION_DENIED"` 的用例**）。

- **严禁触碰**：`internal/server/*`、`internal/cli/*`、v1 文件删除（留待 `039`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `contracts/actors/catalog/space_catalog_spec.go` | 新增 7 个 v2 `CatalogCmdKind`、载荷字段、受控 Peering 状态机追踪变量（用于 TLA+ 验证旧版本批准拒收与撤回不可逆）。 |
| `contracts/actors/space/space_spec.go` | `ApplyMutationReq` 新增 `UseV2WriteGate`、`WriteDiffMaxFacts`；`ApplyMutationResp` 新增 `NeedsReeval bool`；`QuerySpaceReq`/`Resp` 新增 `QueryEntitySlice` 分页查询（绝不引入 `map[string]SpaceState` 入 Actor！）。 |
| `internal/domain/events.go` | 按既有小写点分命名规范新增事件类型常量：`EventFactCommittedReevalPending EventType = "erya.space.fact_committed_reeval_pending"`、`EventPeerLinkChanged EventType = "erya.space.peer_link_changed"`、`EventEntityMoved EventType = "erya.space.entity_moved"`。 |
| `internal/actor/{catalog,space}/*.gen.go` & `verification/tla/generated/*` | 由 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out ...` 与 `--compose ...` 自动生成，严禁手改！ |
| `internal/actor/catalog/domain/logic.go` | 实现 7 个 v2 命令、`SyncFootprint` 的 `EntityRegistry` + `EntityFactIndex` 维护及完整 `mapDomainErrCode`。 |
| `internal/actor/space/domain/logic.go` | 实现 `UseV2WriteGate`（调用 `domain.ApplySpaceMutationV2`）、有界本地差分（超预算提交 + `NeedsReeval` + `EventFactCommittedReevalPending`）与 `QueryEntitySlice` 有界分页读取及 `mapDomainErrCode`。 |
| `internal/actor/{catalog,space}/domain/v2_logic_test.go` | 本片完整三层测试矩阵（含 `CE-07` 与 `CE-08` Actor 层验证）。 |

---

## 3. 冻结 `specgen` TLA+ 契约与实操指引（保姆级，防 DSL 与状态爆炸）

1. **`SpaceCatalogSpec` 单代表 Peering 跟踪状态（严格遵守 `tools/specgen/validate.go` DSL 语法，严禁在 `CatalogCtrl` 使用 `map[string]...` 避免 TLC 状态爆炸！）**：
   - 顶层界定新增：`//tla:bound name=MaxLinkVer int=2`
   - 枚举定义：`type PeerCtrlStatus string`（`"NONE"`, `"PENDING_SOURCE"`, `"PENDING_TARGET"`, `"ACTIVE"`, `"REJECTED"`, `"REVOKED"`）
   - `CatalogCtrl` 新增两个受控字段：
     - `LinkStatus PeerCtrlStatus //erya:default="NONE"`
     - `LinkVersion uint64 //erya:default=0 //tla:bound=MaxLinkVer`
   - `CatalogCommandReq` 新增：`ExpectedVersion uint64 //tla:set_of=MaxLinkVer`
   - 专属 `CmdOutcome` 分支（`CmdPeerProposed`、`CmdPeerModified`、`CmdPeerSourceApproved`、`CmdPeerTargetApproved`、`CmdPeerRevoked`）：
     - `CmdPeerProposed`：`s.BranchRequire(s.ctrl.LinkStatus == PeerCtrlNone)`，置 `LinkVersion = 1`、`LinkStatus = PeerCtrlPendingSource`（或 `PeerCtrlPendingTarget`）；
     - `CmdPeerModified`：`s.BranchRequire(s.ctrl.LinkStatus == PeerCtrlActive && s.ctrl.LinkVersion < 2)`，递增 `s.ctrl.LinkVersion = s.ctrl.LinkVersion + 1` 并重置为 `PeerCtrlPendingSource`/`PeerCtrlPendingTarget`；
     - `CmdPeerTargetApproved`：`s.BranchRequire(req.ExpectedVersion == s.ctrl.LinkVersion && s.ctrl.LinkStatus == PeerCtrlPendingTarget && s.ctrl.LinkVersion > 0)`，置 `LinkStatus = PeerCtrlActive`；
     - `CmdPeerRevoked`：`s.BranchRequire(s.ctrl.LinkStatus != PeerCtrlNone && s.ctrl.LinkStatus != PeerCtrlRevoked)`，置终态 `PeerCtrlRevoked`；
   - TLA+ 不变式：`InvActiveRequiresPositiveVersion`（`actorspec.Implies(s.ctrl.LinkStatus == PeerCtrlActive, s.ctrl.LinkVersion >= 1)`）与由 `BranchRequire` 守护的撤回终态不可逆（`REVOKED` 绝不回跳 `ACTIVE`）。
2. **`specgen` 正确命令路径**：必须调用 **`go run ./tools/specgen/cmd/specgen`**（非 `./tools/specgen`），分别重新生成 `SpaceCatalog`、`Space` 与 `--compose contracts/actors/erya_cluster_compose.go`，随后执行 `go run ./scripts/verify-tla.go` 刷新 `verification/tla/generated/proofs.lock.json`。
3. **`SyncFootprint` 索引更新铁律**：当空间 `/a` 触发 `SyncFootprint` 时，仅替换 `EntityFactIndex` 中 `OriginSpacePath == "/a"` 的旧 `FactLocator`，**保留其他 `OriginSpacePath` 的记录以及 `EntityRegistry` 中已存在的 `OwnerSpacePath` / `Visibility` / `AutoAcceptLinks`**（彻底杜绝异步乱序 `SyncFootprint` 覆盖刚完成的 `MoveEntity`！）。
4. **写入差分超预算双处传入 `WriteDiffMaxFacts`（不丢撤回）**：`SpaceActor.DecideApplyMutation` 必须将 `req.WriteDiffMaxFacts` **同时传给 `domain.ApplySpaceMutationV2` 与前后 `snapshotState`**；只要任一处命中 `ErrEvalFactLimitExceeded` 或 `result.NeedsReeval == true`，账本变更照常落账持久化，返回 `Accepted: true, NeedsReeval: true` 并发射 `EventRevisionCommitted` + `EventFactCommittedReevalPending`（附 `space_path`、`rev_id`、`has_tombstones`）。

---

## 4. 绵密测试矩阵（`v2_logic_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestCatalogActor_V2PeeringMoveAndFactIndex_HappyPath`：在 `MemCluster` 上依次完成 `SetVisibility`、`SetImports`、非 Owner `ProposePeerLink`（`PENDING_SOURCE`）-> 源 Owner 批准（`PENDING_TARGET`）-> 目标 Owner 批准（`ACTIVE`）-> `ModifyPeerLink`（`v2`）-> 重审 -> 单方 `RevokePeerLink` 与 `MoveEntity`，验证 `Epoch` 递增与 `EventJournalActor` 审计事件。
2. `TestSpaceActor_V2WriteGateAndQueryEntitySlice_HappyPath`：`UseV2WriteGate=true` 下 Owner 直写、非 Owner 进 PR；`QueryEntitySlice` 按指定 `EntityIDs` 与 `MaxRows` 分页返回结果且扫描行数严格有界。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestCatalogActor_V2MissingPayloads_ReturnInvalidInput`：各 v2 命令缺少载荷时返回 `Accepted: false, ErrorCode: "INVALID_INPUT"` 且零 Outbox 发射。
2. `TestSpaceActor_QueryEntitySlice_InvalidLimitRejected`：`MaxRows <= 0` 或非法参数 fail-closed。

### 4.3 对抗性与安全边缘测试（`TestActorV2_Adversarial` — 覆盖 `CE-07`、`CE-08`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `ce07_stale_version_approval_rejected_under_concurrency` | `NewTurnLockedInvoker` 下并发执行 `ModifyPeerLink` 与 `ReviewPeerLink(ExpectedVersion: 1)` | `go test -race` 零竞态；旧版本批准严格返回 `STALE_LINK_VERSION`，绝不激活 `v2` |
| `ce08_write_diff_budget_exceeded_still_commits_fact_with_reeval_event` | 在极大本地目录（设小 `WriteDiffMaxFacts`）执行普通写入与撤回写入 | 写入返回 `Accepted: true, NeedsReeval: true`，账本成功落账，Journal 收到 `EventFactCommittedReevalPending`（`"erya.space.fact_committed_reeval_pending"`，绝不阻塞或丢失撤回） |
| `sync_footprint_out_of_order_never_clobbers_moved_owner` | `ent:1` 从 `/a` 搬至 `/b` 后，迟到的 `/a` `SyncFootprint` 到达 | `EntityRegistry["ent:1"].OwnerSpacePath` 仍为 `/b`，同时原 `/a` 的 `FactLocator` 依然保留 |
| `bot_rejected_on_all_v2_governance_commands` | `AGENT` 发送 `SetVisibility`/`SetImports`/`ReviewPeerLink`/`RevokePeerLink`/`MoveEntity` | 全部返回 `GOVERNANCE_HUMAN_ONLY` |

---

## 5. 验收门禁

1. `go run ./scripts/verify-tla.go` 通过并刷新 `verification/tla/generated/proofs.lock.json`；
2. `go run ./scripts/check-go-quality.go` 全量通过。
