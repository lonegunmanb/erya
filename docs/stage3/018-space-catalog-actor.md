# 分片 018：`SpaceCatalogActor("global")` —— 目录树治理、软链接注册、足迹同步与两阶段上提协调 Actor

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2、§3、§4.2。
> **前置依赖**：`017`（`EventJournalActor`）、Stage 2（`009` `CatalogState`/`authz`、`014` `Symlink`、`015` `EntityFootprints`）。
> **工作量预算**：`C=4, B=2, L=0 (0 LOC touched), S=3, G=2 (TLA+) => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`SpaceCatalogActor("global")` 是全局空间目录树、双主体权限与软链接表的唯一串行真身，同时承担跨空间“实体上提 / 叶空间拆分”两阶段互斥协调（防止两个并发上提同时篡改同一目录子树）：
1. **模型先行规约（`contracts/actors/space_catalog_spec.go`）**：
   - `ApplyCatalogCommand`：统一串行处理 `CREATE_SPACE`、`SET_AGENT_MODE`、`SET_VAULT_FENCE`、`GRANT_PERMISSION`、`SET_AGENT_CEILING`、`REGISTER_SYMLINK`、`UNLINK_SYMLINK`；提交成功后向 `EventJournalActor("global").AppendBatch` 发射 `SPACE_TO_JOURNAL` Outbox；若为 `UNLINK_SYMLINK` 且存在订阅方，额外向订阅方 `SpaceActor(viaSpace).ReceiveProjection` 发射 `CATALOG_TO_SPACE` 断链撤回 Outbox！
   - `SyncFootprint`：接收各 `SpaceActor` 发来的 `SPACE_TO_CATALOG` Outbox，调用 `domain.SyncCatalogFootprint` 刷新跨空间实体足迹，返回 `Accepted: true` 供 `RelayBus` 消账；
   - `BeginCoordination` / `FinishCoordination`（带 `reminder=catalog-op-timeout` 兜底超时释放）：TLA+ 穷举证明互斥不变式 `InvNoIdleWithInFlightOp` 与活性 `LiveCoordinatingEventuallyResolves`（绝不永久死锁目录树协调锁！）；
   - `GetCatalogSnapshot`（`query=true`）：锁外只读返回克隆后的 `CatalogState`、调用者 `AllowedSearchScope` 与可选 `ResolveWriteThroughTarget` 预检结果（供 L3 直连宿主写穿使用！）。
2. **`TransformOutgoing` 富载荷装配**：提供纯辅助函数 `BuildCatalogOutboxTransformer()`（或由 `domain` 逻辑在 `Outbox` 刷新时装配完整 `AppendBatchReq` / 断链载荷），**零手改 `*_actor.gen.go`**。

---

## 2. 精确文件清单（共 9 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `contracts/actors/catalog/space_catalog_spec.go` | `catalog` | `SpaceCatalogActor` 受限 Go 状态机规约、互斥不变式与超时释放活性 |
| Create | `internal/actor/catalog/types.go` | `catalog` | 纯值包装结构体 `CatalogDomain`（含 `State domain.CatalogState`、`LastEvent`、`LastUnlinked` 及值接收者 `Clone()`） |
| Create (Gen) | `internal/actor/catalog/domain_iface.gen.go` | `catalog` | 由 `specgen --go-out internal/actor/catalog` 生成（禁止手改） |
| Create (Gen) | `internal/actor/catalog/space_catalog_actor.gen.go` | `catalog` | 由 `specgen --go-out internal/actor/catalog` 生成（禁止手改） |
| Create | `internal/actor/catalog/domain/logic.go` | `domain` | 实现 `catalog.CatalogDomainLogic`（受 `tools/hookspurity` 守护） |
| Create | `internal/actor/catalog/domain/logic_test.go` | `domain_test` | `MemHarness` + 接通 `EventJournalActor` Outbox 闭环、`TestGeneratedGoMatchesSpec` 与 `TestSpaceCatalogActor_Adversarial` |
| Create (Gen) | `verification/tla/generated/SpaceCatalog.tla` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Create (Gen) | `verification/tla/generated/SpaceCatalog.cfg` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Modify (Gen) | `verification/tla/generated/proofs.lock.json` | — | 运行 `scripts/verify-tla.ps1` 自动更新 `SpaceCatalog` 锁指纹 |

---

## 3. 保姆级实现细则（冻结 `space_catalog_spec.go` 与纯适配规则）

### 3.1 `contracts/actors/catalog/space_catalog_spec.go` 与 `internal/actor/catalog/types.go` 完整冻结规约

`internal/actor/catalog/types.go`（纯值结构体 + 值接收者 `Clone()`，使 `021` 的 `CatalogOutboxTransformer` 能 100% 还原完整认知事件与断链 `LinkID`/`Epoch`！）：
```go
package catalog

import "github.com/lonegunmanb/erya/internal/domain"

type CatalogDomain struct {
	State        domain.CatalogState    `json:"state"`
	LastEvent    *domain.CognitiveEvent `json:"last_event,omitempty"`
	LastUnlinked *domain.SymlinkDef     `json:"last_unlinked,omitempty"`
}

func (d CatalogDomain) Clone() CatalogDomain // 值接收者深拷贝 State、LastEvent 与 LastUnlinked！
```

`contracts/actors/catalog/space_catalog_spec.go`：

```go
package catalog

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=Spaces set={"/general","/sales"}
//tla:bound name=Ops set={"op1","op2"}
//tla:bound name=MaxEpoch int=3
//tla:bound name=MaxOutbox int=4

type CoordPhase string

const (
	CoordIdle         CoordPhase = "IDLE"
	CoordCoordinating CoordPhase = "COORDINATING"
)

type CatalogCmdKind string

const (
	CmdCreateSpace      CatalogCmdKind = "CREATE_SPACE"
	CmdSetAgentMode     CatalogCmdKind = "SET_AGENT_MODE"
	CmdSetVaultFence    CatalogCmdKind = "SET_VAULT_FENCE"
	CmdGrantPermission  CatalogCmdKind = "GRANT_PERMISSION"
	CmdSetAgentCeiling  CatalogCmdKind = "SET_AGENT_CEILING"
	CmdRegisterSymlink  CatalogCmdKind = "REGISTER_SYMLINK"
	CmdUnlinkSymlink    CatalogCmdKind = "UNLINK_SYMLINK"
)

type CmdOutcome string

const (
	CmdCommitted        CmdOutcome = "COMMITTED"
	CmdCommittedUnlink  CmdOutcome = "COMMITTED_UNLINK"
	CmdRejected         CmdOutcome = "REJECTED"
)

type FootprintOutcome string

const (
	FootprintUpdated FootprintOutcome = "UPDATED"
)

type CoordBeginOutcome string

const (
	CoordStarted CoordBeginOutcome = "STARTED"
	CoordBusy    CoordBeginOutcome = "BUSY"
)

type CoordFinishOutcome string

const (
	CoordCommitted CoordFinishOutcome = "COMMITTED"
	CoordAborted   CoordFinishOutcome = "ABORTED"
)

type CatalogCommandReq struct {
	Kind         CatalogCmdKind           `json:"kind"`
	Actor        protocol.CallerPrincipal `json:"actor"`
	SpacePath    string                   `json:"space_path"` //tla:set_of=Spaces
	ViaSpacePath string                   `json:"via_space_path,omitempty"` //tla:set_of=Spaces
	ExplicitMode *domain.AgentMode        `json:"explicit_mode,omitempty"`
	VaultFence   bool                     `json:"vault_fence,omitempty"`
	SubjectID    string                   `json:"subject_id,omitempty"`
	PermMask     domain.PermissionMask    `json:"perm_mask,omitempty"`
	Ceiling      *domain.AgentCeiling     `json:"ceiling,omitempty"`
	Symlink      *domain.SymlinkDef       `json:"symlink,omitempty"`
	LinkID       string                   `json:"link_id,omitempty"`
}

type CatalogCommandResp struct {
	Accepted  bool                   `json:"accepted"`
	ErrorCode string                 `json:"error_code,omitempty"`
	Epoch     uint64                 `json:"epoch"`
	Event     *domain.CognitiveEvent `json:"event,omitempty"`
}

type SyncFootprintReq struct {
	SpacePath  string            `json:"space_path"` //tla:set_of=Spaces
	SpaceState domain.SpaceState `json:"space_state"`
}

type SyncFootprintResp struct {
	Accepted bool `json:"accepted"`
}

type BeginCoordReq struct {
	OpID      string                   `json:"op_id"` //tla:set_of=Ops
	Actor     protocol.CallerPrincipal `json:"actor"`
	SpacePath string                   `json:"space_path"` //tla:set_of=Spaces
}

type BeginCoordResp struct {
	Started bool   `json:"started"`
	OpID    string `json:"op_id,omitempty"`
	Epoch   uint64 `json:"epoch"`
}

type FinishCoordReq struct {
	OpID        string `json:"op_id"` //tla:set_of=Ops
	Abort       bool   `json:"abort,omitempty"`
	OldHostPath string `json:"old_host_path,omitempty"`
	NewHostPath string `json:"new_host_path,omitempty"`
	OldEntityID string `json:"old_entity_id,omitempty"`
	NewAnchorID string `json:"new_anchor_id,omitempty"`
}

type FinishCoordResp struct {
	Finished bool   `json:"finished"`
	Aborted  bool   `json:"aborted,omitempty"`
	Epoch    uint64 `json:"epoch"`
}

type GetCatalogReq struct {
	Caller         *protocol.CallerPrincipal `json:"caller,omitempty"`
	CheckViaSpace  string                    `json:"check_via_space,omitempty"`
	CheckLinkID    string                    `json:"check_link_id,omitempty"`
	CheckLinkEpoch uint64                    `json:"check_link_epoch,omitempty"`
}

type GetCatalogResp struct {
	Catalog            domain.CatalogState `json:"catalog"`
	AllowedPrefixes    []string            `json:"allowed_prefixes,omitempty"`
	DeniedVaultFences  []string            `json:"denied_vault_fences,omitempty"`
	WriteThroughTarget *domain.SymlinkDef  `json:"write_through_target,omitempty"`
}

type CatalogCtrl struct {
	Phase      CoordPhase //erya:default="IDLE"
	InFlightOp string     //erya:default="none"
	Epoch      uint64     //erya:default=1 //tla:bound=MaxEpoch
}

type CatalogDomainLogic interface {
	actorspec.Domain
	DecideCatalogCommand(req CatalogCommandReq) CmdOutcome
	DecideSyncFootprint(req SyncFootprintReq) FootprintOutcome
	DecideBeginCoordination(req BeginCoordReq) CoordBeginOutcome
	DecideFinishCoordination(req FinishCoordReq) CoordFinishOutcome
	QueryCatalogSnapshot(req GetCatalogReq) GetCatalogResp
}

//erya:actor_spec name=SpaceCatalog actor_type=SpaceCatalogActor ctrl=CatalogCtrl domain_state=CatalogDomain boundary=SPACE_TO_JOURNAL ack_reminder=catalog-outbox-ack
type SpaceCatalogSpec struct {
	actorspec.Ctx
	ctrl CatalogCtrl
	dom  CatalogDomainLogic
}

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) ApplyCatalogCommand(req CatalogCommandReq) CatalogCommandResp {
	switch actorspec.Eval(s.dom.DecideCatalogCommand(req)) {
	case CmdCommitted:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "space_path", req.SpacePath)
		return actorspec.DomainResp[CatalogCommandResp]()
	case CmdCommittedUnlink:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "space_path", req.SpacePath)
		s.Emit("CATALOG_TO_SPACE", "SpaceActor", req.ViaSpacePath, "ReceiveProjection", "space_path", req.ViaSpacePath)
		return actorspec.DomainResp[CatalogCommandResp]()
	case CmdRejected:
		return actorspec.DomainResp[CatalogCommandResp]()
	}
	return actorspec.DomainResp[CatalogCommandResp]()
}

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) SyncFootprint(req SyncFootprintReq) SyncFootprintResp {
	switch actorspec.Eval(s.dom.DecideSyncFootprint(req)) {
	case FootprintUpdated:
		return actorspec.DomainResp[SyncFootprintResp]()
	}
	return actorspec.DomainResp[SyncFootprintResp]()
}

//erya:rpc trigger=rpc
func (s *SpaceCatalogSpec) BeginCoordination(req BeginCoordReq) BeginCoordResp {
	switch actorspec.Eval(s.dom.DecideBeginCoordination(req)) {
	case CoordStarted:
		s.BranchRequire(s.ctrl.Phase == CoordIdle && s.ctrl.InFlightOp == "none" && req.OpID != "none")
		s.ctrl.Phase = CoordCoordinating
		s.ctrl.InFlightOp = req.OpID
	case CoordBusy:
		s.BranchRequire(s.ctrl.Phase == CoordCoordinating)
		return actorspec.DomainResp[BeginCoordResp]()
	}
	s.ScheduleReminder("catalog-op-timeout", 30*time.Second)
	return actorspec.DomainResp[BeginCoordResp]()
}

//erya:rpc trigger=rpc reminder=catalog-op-timeout
func (s *SpaceCatalogSpec) FinishCoordination(req FinishCoordReq) FinishCoordResp {
	s.Require(s.ctrl.Phase == CoordCoordinating)
	op := actorspec.PinID(s.ctrl.InFlightOp)
	switch actorspec.Eval(s.dom.DecideFinishCoordination(req)) {
	case CoordCommitted:
		s.ctrl.Phase = CoordIdle
		s.ctrl.InFlightOp = "none"
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "op_id", op)
	case CoordAborted:
		s.ctrl.Phase = CoordIdle
		s.ctrl.InFlightOp = "none"
	}
	s.CancelReminder("catalog-op-timeout")
	return actorspec.DomainResp[FinishCoordResp]()
}

//erya:rpc query=true
func (s *SpaceCatalogSpec) GetCatalogSnapshot(req GetCatalogReq) GetCatalogResp {
	return s.dom.QueryCatalogSnapshot(req)
}

//tla:invariant name=NoIdleWithInFlightOp
func (s *SpaceCatalogSpec) InvNoIdleWithInFlightOp() bool {
	return actorspec.Implies(s.ctrl.Phase == CoordIdle, s.ctrl.InFlightOp == "none")
}

//tla:liveness name=CoordinatingEventuallyResolves
func (s *SpaceCatalogSpec) LiveCoordinatingEventuallyResolves() bool {
	return actorspec.Implies(s.ctrl.Phase == CoordCoordinating, s.ctrl.Phase == CoordIdle)
}
```

---

### 3.2 `internal/actor/catalog/domain/logic.go` 关键实现细节

- 定义无状态结构体 `type Logic struct { BootstrapAdminUserID string }`（为空默认 `"user:admin"`）；若首次激活传入零值 `CatalogDomain{}`（`len(dom.State.Spaces) == 0`），自动调用 `domain.NewBootstrapCatalogState(adminID)` 种子化 `/` 与 `/general`！
- `DecideCatalogCommand`：
  - 按 `req.Kind` 分别委托给 Stage 2 `domain.CreateSpace`、`domain.SetSpaceAgentMode`、`domain.SetVaultFence`、`domain.GrantPermission`、`domain.SetAgentCeiling`、`domain.RegisterSymlink`，或 `CmdUnlinkSymlink`（校验 `req.Actor.IsHumanGovernanceAuthorized()` 且对 `HostSpacePath` 或 `ViaSpacePath` 具 `PermGovern`，置 `link.Active = false, link.Epoch++`，写入 `nextDom.LastUnlinked = &linkCopy` 与 `nextDom.LastEvent = &ev` 后返回 `CmdCommittedUnlink`！）；
  - 普通提交写入 `nextDom.LastEvent = &ev`（`EventSpaceConfigChanged` 或 `EventSymlinkChanged`）并清空 `nextDom.LastUnlinked = nil`；
  - 权限或校验拒绝时**不返回 `err` 触发外部重试风暴**，而是返回 `dom, catalog.CmdRejected, &catalog.CatalogCommandResp{Accepted: false, ErrorCode: mapDomainErrCode(err), Epoch: ctrl.Epoch}, nil`！
- `DecideFinishCoordination`：若 `req.OpID == ""`（即 `catalog-op-timeout` 提醒触发的零值请求）或 `req.Abort == true`，返回 `CoordAborted` 释放协调锁；若 `req.OpID == ctrl.InFlightOp && !req.Abort`，且 `req.NewHostPath != ""` 时调用 `domain.RedirectSymlinksAfterHoist` 重定向受影响软链接、写入 `nextDom.LastEvent`（`EventEntityHoisted`）后返回 `CoordCommitted`！（注意 `FinishCoordination` 不在 `s.ctrl` 递增 `Epoch`，避免 `gen_tla.go` 把 `epoch < MaxEpoch` 提升为 `FinishCoordination` 守卫阻塞超时释放活性！）

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestGeneratedGoMatchesSpec`：校验 `domain_iface.gen.go` 与 `space_catalog_actor.gen.go` 与 `specgen.GenerateGo` 逐字节一致；
2. `TestSpaceCatalogActor_GovernanceAndSymlinkOutboxToJournal`：在 `MemHarness` + `InMemoryBus` 上挂载 `SpaceCatalogActor("global")` 与 `EventJournalActor("global")`，人类管理员创建 `/sales`、设置 `AUTOPILOT`、注册并断开软链接，断言 `Outbox` 全部自动投递至 `EventJournalActor` 并 `AckOutbox` 清空；
3. `TestSpaceCatalogActor_CoordinationMutexAndTimeoutReminder`：`BeginCoordination("op1")` 占锁后并发 `BeginCoordination("op2")` 返回 `Started == false`；通过 `MemHarness.FireReminder("global", "catalog-op-timeout")` 触发超时提醒后协调锁安全释放并注销提醒；
4. `TestSpaceCatalogActor_Adversarial`：覆盖 `AGENT` 企图调用 `CreateSpace` 返回 `Accepted: false, ErrorCode: "PERMISSION_DENIED"`（零状态污染）、`SyncFootprint` 后 `GetCatalogSnapshot` 立即反映最新足迹、`SimulateDeactivate` 冷恢复无损。

```powershell
go run ./tools/specgen/cmd/specgen --spec contracts/actors/catalog/space_catalog_spec.go --go-out internal/actor/catalog --tla-out verification/tla/generated
pwsh -NoProfile -File ./scripts/verify-tla.ps1
go run ./scripts/check-go-quality.go
```
