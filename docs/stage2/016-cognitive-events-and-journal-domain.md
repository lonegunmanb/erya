# 分片 016：统一认知与治理事件差分目录及 `EventJournal` 环形游标状态核（`JournalState`）

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§3.4、§4.2。
> **前置依赖**：`009`（双主体与 `AllowedSearchScope` 权限裁剪）、`012`（`EvalSnapshot`）、`013`（`Revision`/`PendingRevision`）、`014`（上提/软链接）。
> **工作量预算**：`C=3, B=1, L=1 (≈600 LOC touched), S=2, G=0 => SWU=7`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

作为 Stage 2（L1 领域核）的收官分片，本分片把未来统一供给 **`erya events watch`（CLI NDJSON 管道）、原生 `/api/v1/events/{poll,stream}`（`nerv` `signal` 信号源）、旁路 `SearchProjection` 检索索引器、以及 MCP SEP-3415 Events** 的事件模型与 `EventJournalActor` 的纯确定性环形持久化状态机 `JournalState` 在 `internal/domain` 中彻底固化：
1. **统一认知与治理事件目录及纯差分生成器（`events.go`）**：
   - 冻结认知变迁（信念状态跃迁、撤回生效、追问重开/代管消解、判断收据标红待复查）与维基治理变迁（正式修订入账、待批注排队/审结、Bot 批次批量回退、实体上提、软链接变更、空间配置变更）的标准事件载荷；
   - 提供纯函数 `DiffCognitiveEvents`，直接对比入账前后两份 `EvalSnapshot` 与治理结果，按确定性顺序产出事件列表，避免下一阶段在 Actor 胶水代码里散落手写事件拼装。
2. **`EventJournal` 环形去重队列、单调 `cursor` 与 `JournalEpoch` `gap` 围栏（`journal.go`）**：
   - 定义纯值结构体 `JournalState`（含值接收者 `Clone() JournalState`）；
   - 按发件箱 `IdempotencyKey`（即 `OutboxEnvelope.MessageID`）100% 幂等去重（重复投递绝不分配重复 `cursor`、绝不发出重复事件！）；
   - 支持环形容量上限淘汰，并在消费者传入过期 `after_cursor` 或跨实例重启后的旧 `JournalEpoch` 时，精确返回 `GapDetected: true`（指导 CLI / `nerv` / `SearchProjection` 触发全量快照重同步而非静默漏事件）；
   - 轮询读取时原生结合 `009` 的 `AllowedSearchScope`（`AllowedPrefixes` 减去 `DeniedVaultFencePrefixes`）做前置空间权限裁剪，确保任何订阅者绝不会在事件流中偷窥到无权访问或 `VaultFence` 隔离空间的事件！

---

## 2. 精确文件清单（共 4 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加 `ErrInvalidJournalConfig` 错误哨兵 |
| Create | `internal/domain/events.go` | `domain` | `EventType` 枚举、`CognitiveEvent`、`DiffCognitiveEvents` |
| Create | `internal/domain/journal.go` | `domain` | `GapReason`、`JournalRecord`、`JournalState`（`Clone()`）、`JournalPollReq`、`JournalPollResp`、`AppendJournalBatch`、`PollJournal` |
| Create | `internal/domain/journal_test.go` | `domain_test` | 四幕剧事件差分、幂等 Outbox 重放、环形淘汰 `gap` 围栏、VaultFence 事件流静默过滤与 `TestJournal_Adversarial` |

---

## 3. 保姆级实现细则（与下一阶段三大 Actor 无缝咬合！）

### 3.1 `internal/domain/events.go` 冻结事件目录与纯差分器

在 `errors.go` 追加：
```go
var ErrInvalidJournalConfig = errors.New("domain: invalid journal configuration")
```

```go
type EventType string

const (
	EventBeliefChanged          EventType = "erya.belief.changed"
	EventInquirySuperseded      EventType = "erya.inquiry.superseded"
	EventInquiryReopened        EventType = "erya.inquiry.reopened"
	EventReceiptFlagged         EventType = "erya.receipt.flagged"
	EventRevisionCommitted      EventType = "erya.revision.committed"
	EventPendingQueued          EventType = "erya.revision.pending_queued"
	EventPendingReviewed        EventType = "erya.revision.pending_reviewed"
	EventBotBatchRolledBack     EventType = "erya.governance.bot_rolled_back"
	EventEntityHoisted          EventType = "erya.space.entity_hoisted"
	EventSymlinkChanged         EventType = "erya.space.symlink_changed"
	EventSpaceConfigChanged     EventType = "erya.space.config_changed"
)

type CognitiveEvent struct {
	Type         EventType                `json:"type"`
	SpacePath    string                   `json:"space_path"`
	RevID        uint64                   `json:"rev_id,omitempty"`
	PendingID    string                   `json:"pending_id,omitempty"`
	FactKey      string                   `json:"fact_key,omitempty"`
	BeforeStatus EpistemicStatus          `json:"before_status,omitempty"`
	AfterStatus  EpistemicStatus          `json:"after_status,omitempty"`
	RootObsIDs   []string                 `json:"root_obs_ids,omitempty"`
	TargetID     string                   `json:"target_id,omitempty"` // InquiryID / ReceiptID / EntityID / LinkID
	Actor        protocol.CallerPrincipal `json:"actor"`
	Summary      string                   `json:"summary,omitempty"`
}

func DiffCognitiveEvents(
	spacePath string,
	actor protocol.CallerPrincipal,
	prevSnap EvalSnapshot,
	nextSnap EvalSnapshot,
	applyRes ApplyResult,
) []CognitiveEvent
```
- `DiffCognitiveEvents` 确定性输出顺序：
  1. 若 `applyRes.Outcome == OutcomeQueuedForReview`：仅输出 1 条 `EventPendingQueued`（因为正式账本未变，绝不虚报 `EventBeliefChanged`！）；
  2. 若 `applyRes.Outcome == OutcomeRejected`：仅输出 1 条 `EventPendingReviewed`（记录驳回批注与 `PendingID`，绝不虚报 `EventBeliefChanged`！）；
  3. 若 `applyRes.Revision != nil`：若 `applyRes.Revision.ApprovedBy != nil` 先输出 1 条 `EventPendingReviewed`，随后输出 1 条 `EventRevisionCommitted`；接着按 `FactKey` 字典序对比 `prevSnap.Facts` 与 `nextSnap.Facts`，凡 `Status` 改变输出 `EventBeliefChanged`；随后按排序顺序分别输出 `applyRes.SupersededInquiries`（`EventInquirySuperseded`）、`applyRes.ReopenedInquiries`（`EventInquiryReopened`）与 `applyRes.FlaggedReceiptIDs`（`EventReceiptFlagged`）！

---

### 3.2 `internal/domain/journal.go` 环形游标与 `gap` 围栏状态机

```go
type GapReason string

const (
	GapNone           GapReason = ""
	GapEpochMismatch  GapReason = "EPOCH_MISMATCH"
	GapCursorEvicted  GapReason = "CURSOR_EVICTED"
	GapCursorInFuture GapReason = "CURSOR_IN_FUTURE"
)

type JournalRecord struct {
	Cursor         uint64         `json:"cursor"` // 严格从 1 开始单调递增 (1, 2, 3...)
	JournalEpoch   uint64         `json:"journal_epoch"`
	IdempotencyKey string         `json:"idempotency_key"`
	Event          CognitiveEvent `json:"event"`
}

type JournalState struct {
	JournalEpoch     uint64            `json:"journal_epoch"`
	MaxCapacity      int               `json:"max_capacity"`
	NextCursor       uint64            `json:"next_cursor"`       // 初始为 1
	OldestCursor     uint64            `json:"oldest_cursor"`     // 队列非空时等于 Records[0].Cursor；空时等于 NextCursor
	Records          []JournalRecord   `json:"records,omitempty"` // 按 Cursor 严格升序
	SeenMessageFirst map[string]uint64 `json:"seen_message_first,omitempty"` // idempotencyKey -> 首条分配的 Cursor
}

type JournalPollReq struct {
	AfterCursor   uint64      `json:"after_cursor"`             // 0 表示从当前缓存最早可读位置或从头开始订阅
	ExpectedEpoch uint64      `json:"expected_epoch,omitempty"` // >0 时校验必须等于 j.JournalEpoch
	SpacePrefix   string      `json:"space_prefix,omitempty"`   // 可选目录前缀过滤，如 "/sales" (匹配 "/sales" 与 "/sales/...")
	EventTypes    []EventType `json:"event_types,omitempty"`    // 可选事件类型白名单，为空表示全部类型
	Limit         int         `json:"limit,omitempty"`          // <=0 默认 100
}

type JournalPollResp struct {
	JournalEpoch uint64          `json:"journal_epoch"`
	NextCursor   uint64          `json:"next_cursor"` // 供客户端下次传入的游标（即使本页因权限过滤返回 0 条，也推进至扫描窗口末尾！）
	HasMore      bool            `json:"has_more"`
	GapDetected  bool            `json:"gap_detected"`
	GapReason    GapReason       `json:"gap_reason,omitempty"`
	Records      []JournalRecord `json:"records,omitempty"`
}

const DefaultJournalMaxCapacity = 4096

func NewJournalState(journalEpoch uint64, maxCapacity int) (JournalState, error) // 显式校验 journalEpoch == 0 || maxCapacity <= 0 返回 ErrInvalidJournalConfig
func (j JournalState) Clone() JournalState                                      // 内部自动 normalizeJournalState 兜底零值安全！

func AppendJournalBatch(
	j JournalState,
	idempotencyKey string,
	events []CognitiveEvent,
) (next JournalState, firstCursor uint64, duplicate bool, err error)

func PollJournal(
	cat CatalogState,
	j JournalState,
	subscriber protocol.CallerPrincipal,
	req JournalPollReq,
) (JournalPollResp, error)
```

精确语义铁律：
0. **Stage 3 `specgen` 零值安全兜底（`normalizeJournalState`）**：当 Stage 3 的 `EventJournalActor` 首次激活时，`specgen` 生成的 `defaultJournalState()` 返回零值 `JournalState{}`（`JournalEpoch==0, MaxCapacity==0, NextCursor==0, SeenMessageFirst==nil`）。`AppendJournalBatch`、`PollJournal` 与 `Clone()` 入口必须先调用私有 `normalizeJournalState(j)` 将零值修补为 `{JournalEpoch: 1, MaxCapacity: DefaultJournalMaxCapacity, NextCursor: 1, OldestCursor: 1, SeenMessageFirst: make(...)}`，杜绝 `uint64(0)-1` 下溢、误报 `CURSOR_IN_FUTURE` 及 `nil` Map 崩溃！
1. **幂等与环形淘汰（`AppendJournalBatch`）**：
   - `strings.TrimSpace(idempotencyKey) == ""` 时报错；`len(events) == 0` 时无操作返回；
   - 若 `first, exists := j.SeenMessageFirst[idempotencyKey]; exists`：**直接幂等返回 `j, first, true, nil`**（应对 `RelayBus` 超时重投 `OutboxEnvelope` 零重复入账！）；
   - 在 `next := j.Clone()` 上为每条 `ev` 分配 `cursor := next.NextCursor; next.NextCursor++` 追加至 `next.Records`，记录 `next.SeenMessageFirst[idempotencyKey] = firstCursor`；
   - 若 `len(next.Records) > next.MaxCapacity`：切除头部超出容量的旧记录，同步更新 `next.OldestCursor = next.Records[0].Cursor`，并清理 `SeenMessageFirst` 中 `firstCursor + uint64(next.MaxCapacity)*2 < next.OldestCursor` 的远古键防止 Map 无限膨胀！
2. **`gap` 围栏与零泄漏空间权限过滤（`PollJournal`）**：
   - 先调 `AllowedSearchScope(cat, subscriber)` 取得 `(allowedPrefixes, deniedVaultFencePrefixes)`（非法 `subscriber` 直接返回错误）；
   - **围栏 1（纪元失配）**：若 `req.ExpectedEpoch > 0 && req.ExpectedEpoch != j.JournalEpoch` → 立即返回 `JournalPollResp{JournalEpoch: j.JournalEpoch, NextCursor: j.NextCursor - 1, GapDetected: true, GapReason: GapEpochMismatch}, nil`；
   - **围栏 2（游标超前）**：若 `req.AfterCursor >= j.NextCursor` → 返回 `GapDetected: true, GapReason: GapCursorInFuture`；
   - **围栏 3（环形溢出断档）**：若 `req.AfterCursor > 0 && len(j.Records) > 0 && req.AfterCursor+1 < j.OldestCursor`（说明客户端还没读到的 `req.AfterCursor+1` 已经被环形队列淘汰了！）→ 立即返回 `GapDetected: true, GapReason: GapCursorEvicted, NextCursor: j.OldestCursor - 1`；
   - **正常扫描与静默权限裁剪**：初始化 `resp.NextCursor = req.AfterCursor`（当队尾已追平无新事件时保持 `req.AfterCursor`，绝不归零导致死循环重拉！），从 `Cursor > req.AfterCursor` 开始顺序扫描：
     - 仅当 `MatchSearchScope(rec.Event.SpacePath, allowedPrefixes, deniedVaultFencePrefixes)` 为真、匹配 `req.SpacePrefix`（严格路径段前缀边界！）且命中 `req.EventTypes`（若非空）时才装入返回切片（满 `Limit` 条置 `HasMore = true` 停止，`NextCursor` 推进至本次已扫描的最后一条 `rec.Cursor`，保证即使前面连续 500 条都是无权限空间的事件也能平滑越过不卡死游标！）。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestDiffCognitiveEvents_PendingVsCommittedAndRetraction`：`REVIEW_REQUIRED` 入队仅产出 `erya.revision.pending_queued`；转正与撤回证人后精确产出 `erya.revision.committed`、`erya.belief.changed`（`CONTESTED -> REFUTED/WITHDRAWN`）、`erya.inquiry.reopened` 与 `erya.receipt.flagged`；
2. `TestJournal_IdempotentOutboxReplayAndRingEvictionGap`：容量设为 `5`，同一 `MessageID` 重投 3 次仅分配 1 组 `cursor`（`duplicate == true`）；继续写入第 `6..8` 条触发环形淘汰后，持 `after_cursor = 1` 的慢订阅者立刻收到 `GapDetected == true && GapReason == GapCursorEvicted`，而持 `after_cursor = 4` 的快订阅者平滑读出 `5..8`；
3. `TestJournal_VaultFenceSilentEventFilteringAndCursorAdvance`：混合写入 `/internal`（可读）与 `/internal/hr`（`VaultFence` 隔离不可读）事件，`user:alice` 订阅 `/internal` 前缀时，`/internal/hr` 的事件 **100% 静默过滤零泄露**，且 `NextCursor` 正常跨过隔离事件推进到末尾；
4. `TestJournal_Adversarial`：覆盖 `ExpectedEpoch` 不匹配触发 `EPOCH_MISMATCH`、未来游标触发 `CURSOR_IN_FUTURE`、`--space /sales` 不误匹配兄弟目录 `/sales_archive`（严格路径段前缀边界！）、`Clone()` 零共享底层数组。

```powershell
go run ./scripts/check-go-quality.go
```
