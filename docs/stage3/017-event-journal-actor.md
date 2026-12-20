# 分片 017：`EventJournalActor("global")` —— TLA+ 模型规约、生成 Actor、纯领域适配与 `MemHarness` 闭环

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §4.2。
> **前置依赖**：Stage 1（`tools/specgen`、`internal/actorrt`、`internal/protocol`）与 Stage 2（`016` `internal/domain.JournalState`）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC touched), S=2, G=2 (TLA+) => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`EventJournalActor("global")` 是 `erya` 统一认知与治理事件流的持久化聚合终点，由 `SpaceCatalogActor` 与 `SpaceActor` 的 `SPACE_TO_JOURNAL` `Outbox` 异步投递驱动。之所以先落地它，是因为 `018`/`019` 可以直接向真实 `EventJournalActor` 投递 Outbox 验证端到端消账：
1. **模型先行规约（`contracts/actors/event_journal_spec.go`）**：定义 `JournalCtrl`（`Epoch`、`Cursor`、`SeenMsgIDs`）与 3 个 RPC（`AppendBatch` 幂等入账、`RotateEpoch` 纪元递增、`PollEvents` 只读权限裁剪查询），以及 2 条安全性不变式，经 `tools/specgen` 生成无反射 Go 与 TLA+ 并通过真实容器 TLC 验证（更新 `proofs.lock.json`）。
2. **`RelayBus` 毒丸/幂等协议 1:1 对齐**：`AppendBatchResp` 包含 `Accepted bool` 与 `Duplicate bool` 字段（精确匹配 `internal/protocol/table.go` 的 `ClassifyAckVerdict` 探测字段），使 `RelayBus` 投递成功后立即回写 `AckAccepted` / `AckDuplicateNoOp` 消账！
3. **`hookspurity` 守护的纯适配层（`internal/actor/journal/domain/logic.go`）**：直接复用 Stage 2 的 `domain.AppendJournalBatch`、`domain.PollJournal` 与 `domain.JournalState`，零重复造轮子。

---

## 2. 精确文件清单（共 10 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `scripts/verify-tla.ps1` | — | 对 `contracts/actors` 的 `Get-ChildItem` 增加 `-Recurse` 以递归发现子目录 `*_spec.go` |
| Create | `contracts/actors/journal/event_journal_spec.go` | `journal` | `EventJournalActor` 受限 Go 状态机规约与不变式 |
| Create | `internal/actor/journal/types.go` | `journal` | `type JournalDomain = domain.JournalState`（供 `defaultJournalDomain()` 编译） |
| Create (Gen) | `internal/actor/journal/domain_iface.gen.go` | `journal` | 由 `specgen --go-out internal/actor/journal` 生成（禁止手改） |
| Create (Gen) | `internal/actor/journal/event_journal_actor.gen.go` | `journal` | 由 `specgen --go-out internal/actor/journal` 生成（禁止手改） |
| Create | `internal/actor/journal/domain/logic.go` | `domain` | 实现 `journal.JournalDomainLogic`（受 `tools/hookspurity` 守护） |
| Create | `internal/actor/journal/domain/logic_test.go` | `domain_test` | `MemHarness` 闭环、`TestGeneratedGoMatchesSpec` 与 `TestEventJournalActor_Adversarial` |
| Create (Gen) | `verification/tla/generated/EventJournal.tla` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Create (Gen) | `verification/tla/generated/EventJournal.cfg` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Modify (Gen) | `verification/tla/generated/proofs.lock.json` | — | 运行 `scripts/verify-tla.ps1` 自动更新 `EventJournal` 锁指纹 |

---

## 3. 保姆级实现细则（可直接照抄的冻结 `event_journal_spec.go`！）

### 3.1 `contracts/actors/journal/event_journal_spec.go` 完整冻结规约

```go
package journal

import (
	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=MsgIDs set={"m1","m2"}
//tla:bound name=MaxSeen int=2
//tla:bound name=MaxEpoch int=3
//tla:bound name=MaxCursor int=4

type AppendOutcome string

const (
	AppendCommitted AppendOutcome = "COMMITTED"
	AppendDuplicate AppendOutcome = "DUPLICATE"
)

type RotateOutcome string

const (
	RotateDone RotateOutcome = "ROTATED"
)

type AppendBatchReq struct {
	MessageID string                  `json:"message_id"` //tla:set_of=MsgIDs
	Events    []domain.CognitiveEvent `json:"events"`
}

// AppendBatchResp fields Accepted / Duplicate match protocol.ClassifyAckVerdict 1-for-1.
type AppendBatchResp struct {
	Accepted     bool   `json:"accepted"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	FirstCursor  uint64 `json:"first_cursor"`
	JournalEpoch uint64 `json:"journal_epoch"`
}

type RotateEpochReq struct {
	Reason string `json:"reason,omitempty"`
}

type RotateEpochResp struct {
	Accepted     bool   `json:"accepted"`
	JournalEpoch uint64 `json:"journal_epoch"`
}

type PollEventsReq struct {
	CatalogSnapshot domain.CatalogState      `json:"catalog_snapshot"`
	Subscriber      protocol.CallerPrincipal `json:"subscriber"`
	Poll            domain.JournalPollReq    `json:"poll"`
}

type PollEventsResp struct {
	Result domain.JournalPollResp `json:"result"`
}

type JournalCtrl struct {
	Epoch      uint64   //erya:default=1 //tla:bound=MaxEpoch
	Cursor     uint64   //erya:default=0 //tla:bound=MaxCursor
	SeenMsgIDs []string //tla:seq //tla:bound=MaxSeen
}

type JournalDomainLogic interface {
	actorspec.Domain
	DecideAppendBatch(req AppendBatchReq) AppendOutcome
	DecideRotateEpoch(req RotateEpochReq) RotateOutcome
	QueryPollEvents(req PollEventsReq) PollEventsResp
}

//erya:actor_spec name=EventJournal actor_type=EventJournalActor ctrl=JournalCtrl domain_state=JournalDomain boundary=SPACE_TO_JOURNAL
type EventJournalSpec struct {
	actorspec.Ctx
	ctrl JournalCtrl
	dom  JournalDomainLogic
}

//erya:rpc trigger=rpc
func (s *EventJournalSpec) AppendBatch(req AppendBatchReq) AppendBatchResp {
	switch actorspec.Eval(s.dom.DecideAppendBatch(req)) {
	case AppendCommitted:
		s.BranchRequire(!actorspec.SeqHas(s.ctrl.SeenMsgIDs, req.MessageID))
		s.ctrl.SeenMsgIDs = actorspec.SeqAppend(s.ctrl.SeenMsgIDs, req.MessageID)
		s.ctrl.Cursor = s.ctrl.Cursor + 1
		return actorspec.DomainResp[AppendBatchResp]()
	case AppendDuplicate:
		s.BranchRequire(actorspec.SeqHas(s.ctrl.SeenMsgIDs, req.MessageID))
		return actorspec.DomainResp[AppendBatchResp]()
	}
	return actorspec.DomainResp[AppendBatchResp]()
}

//erya:rpc trigger=rpc
func (s *EventJournalSpec) RotateEpoch(req RotateEpochReq) RotateEpochResp {
	switch actorspec.Eval(s.dom.DecideRotateEpoch(req)) {
	case RotateDone:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		return actorspec.DomainResp[RotateEpochResp]()
	}
	return actorspec.DomainResp[RotateEpochResp]()
}

//erya:rpc query=true
func (s *EventJournalSpec) PollEvents(req PollEventsReq) PollEventsResp {
	return s.dom.QueryPollEvents(req)
}

//tla:invariant name=EpochAlwaysPositive
func (s *EventJournalSpec) InvEpochAlwaysPositive() bool {
	return s.ctrl.Epoch >= 1
}

//tla:invariant name=SeenRequiresPositiveCursor
func (s *EventJournalSpec) InvSeenRequiresPositiveCursor() bool {
	return actorspec.Implies(actorspec.SeqLen(s.ctrl.SeenMsgIDs) > 0, s.ctrl.Cursor >= 1)
}
```

---

### 3.2 `internal/actor/journal/domain/logic.go` 纯适配实现细则

- 定义无状态结构体 `type Logic struct { MaxCapacity int }`（只读标量字段，`<= 0` 时回退 `domain.DefaultJournalMaxCapacity`，严禁定义可变字段以通过 `[HP005]`！），实现 `var _ journal.JournalDomainLogic = (*Logic)(nil)`：
  1. `DecideAppendBatch(ctrl journal.JournalCtrl, dom domain.JournalState, req journal.AppendBatchReq) (domain.JournalState, journal.AppendOutcome, *journal.AppendBatchResp, error)`：
     - 若 `dom.MaxCapacity <= 0 && l.MaxCapacity > 0`，先以 `domain.NewJournalState(max(ctrl.Epoch, 1), l.MaxCapacity)` 初始化；
     - 调用 `nextDom, firstCursor, dup, err := domain.AppendJournalBatch(dom, req.MessageID, req.Events)`；
     - 若 `err != nil` 直接返回原 `dom` 与 `err`；
     - 若 `dup == true` 返回 `nextDom, journal.AppendDuplicate, &journal.AppendBatchResp{Accepted: true, Duplicate: true, FirstCursor: firstCursor, JournalEpoch: nextDom.JournalEpoch}, nil`；
     - 否则返回 `nextDom, journal.AppendCommitted, &journal.AppendBatchResp{Accepted: true, FirstCursor: firstCursor, JournalEpoch: nextDom.JournalEpoch}, nil`。
  2. `DecideRotateEpoch(ctrl, dom, req)`：克隆 `dom` 并令 `next.JournalEpoch = max(next.JournalEpoch, ctrl.Epoch) + 1`，返回 `next, journal.RotateDone, &journal.RotateEpochResp{Accepted: true, JournalEpoch: next.JournalEpoch}, nil`。
  3. `QueryPollEvents(ctrl, dom, req)`：调用 `res, err := domain.PollJournal(req.CatalogSnapshot, dom, req.Subscriber, req.Poll)` 返回 `&journal.PollEventsResp{Result: res}, err`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestGeneratedGoMatchesSpec`：调用 `specgen.LoadAndValidate(".../contracts/actors/event_journal_spec.go")` + `specgen.GenerateGo`，逐字节比对 `domain_iface.gen.go` 与 `event_journal_actor.gen.go`，防手改漂移；
2. `TestEventJournalActor_AppendIdempotentAndClassifyAckVerdict`：在 `actorrt.MemHarness` 上激活 `EventJournalActor("global")`，连续投递同一 `MessageID` 两次，把 JSON 响应喂给 `protocol.ClassifyAckVerdict(protocol.BoundarySpaceToJournal, raw, nil)`，断言第 1 次返回 `AckAccepted`、第 2 次返回 `AckDuplicateNoOp` 且游标不重复递增；
3. `TestEventJournalActor_RotateEpochTriggersGapAndDeactivateRecovery`：验证 `RotateEpoch` 后携带旧 `ExpectedEpoch` 调 `PollEvents` 返回 `GapEpochMismatch`，以及 `MemHarness.SimulateDeactivate("global")` 冷重启后历史事件与去重表 100% 保留；
4. `TestEventJournalActor_Adversarial`：覆盖空 `MessageID` 报错、`VaultFence` 隔离空间事件对无权订阅者 100% 静默过滤、超出 `MaxCapacity` 环形淘汰触发 `GapCursorEvicted`。

```powershell
go run ./tools/specgen/cmd/specgen --spec contracts/actors/journal/event_journal_spec.go --go-out internal/actor/journal --tla-out verification/tla/generated
pwsh -NoProfile -File ./scripts/verify-tla.ps1
go run ./scripts/check-go-quality.go
```
