# 分片 012：低功耗 `mangle-go` + `provenance` 演绎求值、五态信念、撤回爆炸半径与遮结局规则成本回放

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§2.1。
> **前置依赖**：`010`（`EffectiveOntology` 与 `mangle-go v0.7.0`）、`011`（`SpaceLedger`、独立根折叠与 `ScopedMention` 聚类）。
> **工作量预算**：`C=4, B=2, L=1 (≈1400 LOC), S=4, G=0 => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片将 `010` 的动态本体与 `011` 的证据账本接通 `codeberg.org/TauCeti/mangle-go v0.7.0` 半朴素不动点求值器与 `provenance.MemoryRecorder` 完整推导图，**100% 纯确定性地跑通《四个号码出现之前》全部核心推理闭环**：
1. **一句现场记录推演出 A、B、C、D 四个参与者（排除路过的 E）**：通过 `took_part(Person, Item) :- removal(Event, Item), actor(Event, Person).` 演绎得出 4 条结论，并通过 `provenance.BuildFromRecording` 将每条派生结论追溯到底层独立目击根 `ObsID`。
2. **诚实的五态认知结论（`UNKNOWN` / `SUPPORTED` / `REFUTED` / `CONTESTED` / `WITHDRAWN`）**：3 家媒体引用目击者 W1 说“D 分了钱”，目击者 W2 否认“D 分了钱” → 折叠后 `SupportingRootObsIDs = ["obs_w1"]`、`RefutingRootObsIDs = ["obs_w2"]`（1 比 1，判为 **`CONTESTED`** 而非 3 比 1 盲从多数）；第二天 W1 撤回证词 → “D 分了钱”只剩反方证人变为 `REFUTED`（若无 W2 则变为 **`WITHDRAWN`**，与从未有人提过的 **`UNKNOWN`** 明确区分！），同时由独立事故记录支撑的“D 参与搬箱子”依然保持 **`SUPPORTED`**！
3. **外科手术式撤回波及半径（`Inquiry` 与 `JudgmentReceipt` 对账）**：当支撑某项历史判断收据（`JudgmentReceipt`）或已结案追问（`ANSWERED` `Inquiry`）的依据失活/变为冲突时，自动标记 `NeedsReview = true` 与 `REOPENED_NEEDS_REVIEW`；当补入车主签字的代管委托书使 `custody_authorized("R1", "B1")` 变为 `SUPPORTED` 时，自动将“这个箱子后来怎么样了？”追问置为 `SUPERSEDED_BY_EVIDENCE` 停止无谓追查！
4. **遮住结局的历史回放与规则成本核算（`ReplayCandidateRule`）**：在 `AsOfSeq = maskAfterSeq` 历史切面上试跑候选新规则，精确统计新增匹配/派生行数与追问唤醒次数，且**零篡改**线上 `OntologyLayer` 与正式规则的 `Telemetry`。

---

## 2. 精确文件清单（共 5 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加推理求值与查询错误哨兵 |
| Create | `internal/domain/belief.go` | `domain` | `EpistemicStatus`、`BaselineFact`、`GroundedFact`、`InquiryStatus`、`Inquiry`、`JudgmentReceipt`、`CanonicalFactKey` |
| Create | `internal/domain/evaluator.go` | `domain` | `EvalOptions`、`EvalSnapshot`、`EvaluateSpace`、`QueryFactStatus`、`ReconcileInquiriesAndReceipts` |
| Create | `internal/domain/replay.go` | `domain` | `ReplayReport`、`ReplayCandidateRule`（遮住结局切面回放与规则成本核算） |
| Create | `internal/domain/evaluator_test.go` | `domain_test` | 《四个号码出现之前》完整四幕剧端到端测试、钻石推导去重与五轴对抗测试 `TestEvaluator_Adversarial` |

---

## 3. 保姆级实现细则（控制单函数 `<= 80` 行，逐字匹配 `mangle-go v0.7.0` API！）

### 3.1 `internal/domain/belief.go` 冻结结构体与规范化键

在 `errors.go` 追加：
```go
var ErrEvalFactLimitExceeded = errors.New("domain: mangle evaluation exceeded created fact limit")
```

```go
type EpistemicStatus string

const (
	StatusUnknown   EpistemicStatus = "UNKNOWN"   // 从未有任何有效/历史依据提及
	StatusSupported EpistemicStatus = "SUPPORTED" // >=1 个独立正方根源，0 个独立反方根源
	StatusRefuted   EpistemicStatus = "REFUTED"   // 0 个独立正方根源，>=1 个独立反方根源
	StatusContested EpistemicStatus = "CONTESTED" // 正方与反方均存在 >=1 个独立根源（双方各执一词）
	StatusWithdrawn EpistemicStatus = "WITHDRAWN" // 历史上曾有声明/推导支撑，但因撤回现已失去全部有效独立根源
)

// BaselineFact carries read-only facts inherited from an ancestor space's PublicBaseline or pushed via symlink projection.
type BaselineFact struct {
	Predicate   string   `json:"predicate"`
	Args        []string `json:"args"`
	RootObsIDs  []string `json:"root_obs_ids"` // 必须非空，格式可带源空间限定如 "/parent#obs_1"
	OriginSpace string   `json:"origin_space"`
}

type GroundedFact struct {
	FactKey              string          `json:"fact_key"` // 格式: pred("arg1","arg2") (使用 strconv.Quote 规范转义)
	Predicate            string          `json:"predicate"`
	Args                 []string        `json:"args"`
	Status               EpistemicStatus `json:"status"`
	SupportingRootObsIDs []string        `json:"supporting_root_obs_ids,omitempty"`
	RefutingRootObsIDs   []string        `json:"refuting_root_obs_ids,omitempty"`
	TriggeredRuleIDs     []string        `json:"triggered_rule_ids,omitempty"`
	ProofCount           int             `json:"proof_count"`
}

type InquiryStatus string

const (
	InquiryOpen                InquiryStatus = "OPEN"
	InquiryAnswered            InquiryStatus = "ANSWERED"
	InquirySuperseded          InquiryStatus = "SUPERSEDED_BY_EVIDENCE"
	InquiryReopenedNeedsReview InquiryStatus = "REOPENED_NEEDS_REVIEW"
)

type Inquiry struct {
	ID                  string        `json:"id"`
	Question            string        `json:"question"`
	TargetFactKey       string        `json:"target_fact_key,omitempty"`       // 回答该问题所依赖的目标事实键
	SupersedingFactKeys []string      `json:"superseding_fact_keys,omitempty"` // 一旦任一变为 SUPPORTED 即自动停止追问（如代管委托书）
	Status              InquiryStatus `json:"status"`
	AnsweredByObsIDs    []string      `json:"answered_by_obs_ids,omitempty"`
	LeaseEpoch          uint64        `json:"lease_epoch"`
}

type JudgmentReceipt struct {
	ID               string   `json:"id"`
	Summary          string   `json:"summary"`
	DependedFactKeys []string `json:"depended_fact_keys"`
	DependedObsIDs   []string `json:"depended_obs_ids,omitempty"`
	NeedsReview      bool     `json:"needs_review"`
	ReviewReason     string   `json:"review_reason,omitempty"`
}

func CanonicalFactKey(predicate string, args []string) string
```

---

### 3.2 `internal/domain/evaluator.go` 精确求值管线（务必拆分为 5 个短函数，防 `funlen > 80`！）

```go
type EvalOptions struct {
	AsOfSeq          uint64 // 0 表示最新；>0 表示严格按 <= AsOfSeq 时间切面求值
	MaxCreatedFacts  int    // <=0 默认 10000
	MaxProofsPerGoal int    // <=0 默认 16（必须 >= 16 以捕获钻石多路径并合并全部独立根！）
	MaxProofDepth    int    // <=0 默认 32
}

type EvalSnapshot struct {
	AsOfSeq       uint64                  `json:"as_of_seq"`
	Mentions      MentionResolution       `json:"mentions"`
	Facts         map[string]GroundedFact `json:"facts"` // key = CanonicalFactKey，遍历导出切片时必须按 key 排序
	OrderedFacts  []GroundedFact          `json:"ordered_facts"`
	RuleHitCounts map[string]uint64       `json:"rule_hit_counts,omitempty"`
}

func EvaluateSpace(onto EffectiveOntology, baseline []BaselineFact, ledger SpaceLedger, opts EvalOptions) (EvalSnapshot, error)
func QueryFactStatus(snap EvalSnapshot, predicate string, args ...string) GroundedFact
func ReconcileInquiriesAndReceipts(
	ledger SpaceLedger,
	snap EvalSnapshot,
	inquiries map[string]Inquiry,
	receipts map[string]JudgmentReceipt,
) (
	nextInquiries map[string]Inquiry,
	nextReceipts map[string]JudgmentReceipt,
	flaggedReceiptIDs []string,
	reopenedInquiryIDs []string,
	supersededInquiryIDs []string,
)
```

把 `EvaluateSpace` 拆为以下 5 个独立清晰的小函数（每个 `< 45` 行）：
1. **`collectActiveEDBAndNegatives(onto, baseline, ledger, mentions, asOfSeq)`**：
   - 先调 `mentions := ResolveCanonicalMentions(ledger, asOfSeq)`，把每条 `Claim.ArgMentionIDs` 映射为规范 `canonicalArgs`；
   - 对每条 `c.Seq <= asOfSeq`（或 `asOfSeq == 0`）的 `Claim`：
     - **容错跳过不在当前生效词表中的谓词**：若 `c.Predicate` 不在 `onto.Terms` 中或为 `DEPRECATED`（例如基础空间暂未开启 `@case-*` 描图纸时跳过专案草稿谓词），直接跳过而不报错；
     - 若 `!IsClaimActive(ledger, c.ID, asOfSeq)` 或 `len(ResolveIndependentRoots(ledger, c.ObsID, asOfSeq)) == 0`：**直接跳过不装入 Mangle `factstore`**（**不要**在此处把零根无源流言标成 `WITHDRAWN`！）；
     - 若有效且拥有 `roots`（`len(roots) > 0`）：
       - `PolarityPositive`：将 `roots` 并入 `edbPosRoots[atom.String()]`，构造 `ast.NewAtom(c.Predicate, ast.String(arg0), ...)` 放入 `store.Add(atom)`；
       - `PolarityNegative`：将 `roots` 并入 `negRootsByFactKey[factKey]`；
   - 对 `baseline` 中的每条 `BaselineFact`（其 `len(RootObsIDs) > 0`）：同样装入 `edbPosRoots` 与 `store.Add(atom)`。
2. **`runMangleWithProvenance(onto, store, opts)`**：
   - 若无生效 `RuleDef`，直接返回 `nil, nil, nil, nil`；
   - 按 `RuleDef.ID` 字典序逐条解析每条生效规则并建立反查表 **`clauseToRuleID[rectifiedClause.String()] = rule.ID`**（因为 `mangle-go` 的 `ProofNode.RuleID` 是内容哈希 `/rule/<hex>` 而非 `RuleDef.ID`！），拼接全部规则调 `parse.Unit` → `analysis.AnalyzeOneUnit`（排除 IDB 头谓词防重复 `Decl`！） → `analysis.Stratify`；
   - 创建 `rec := provenance.NewMemoryRecorder()`，调用：
     ```go
     _, err := engine.EvalStratifiedProgramWithStats(
         pi, strata, predToStratum, store,
         engine.WithDeterministicOrder(),
         engine.WithEvaluationTime(time.Unix(0, 0).UTC()),
         engine.WithDerivationRecorder(rec),
         engine.WithCreatedFactLimit(maxFacts),
     )
     ```
     若 `err` 提示超出创建事实上限，包装返回 `ErrEvalFactLimitExceeded`！
3. **`extractDerivedProofRoots(store, rec, edbPosRoots, clauseToRuleID, opts)`（多跳钻石零漏根 + UTF-8 还原铁律！）**：
   - **⚠️ `mangle-go v0.7.0` 实测大坑**：`provenance.BuildFromRecording` 在多跳钻石推导中对每个前提只挂载 `sub[0]` 而丢弃 `sub[1:]`！因此**不要只遍历 `BuildFromRecording` 单棵树**，而是直接按 `atomKey := atom.String()` 写一个带 `onStack map[string]bool` 防环与 `memo` 缓存的递归根集合函数 `resolveAtomRoots(atom ast.Atom) (roots []string, ruleIDs []string, proofCount int)`：
     - 先合并 `edbPosRoots[atomKey]`；
     - 再遍历 `rec.EventsFor(atom)`（支持 `EventRule` / `EventLet` / `EventDo`）：对每条推导事件 `ev`，递归求其全部正前提原子 `prem` 的独立根集合——**当且仅当该事件的所有正前提均具备 `>= 1` 个独立根时**，才将该事件视为合法有效证明（`proofCount++`，计入 `clauseToRuleID[ev.Rule.String()]` 并汇总其全部正前提的独立根；无正前提或任一正前提无根则丢弃该事件！）；
   - **⚠️ UTF-8 中文常量还原**：从 `store` 读取派生 `ast.Atom` 转为 `GroundedFact` 时，必须通过 `arg.(ast.Constant).StringValue()` 还原原始 Go UTF-8 字符串，再用 `CanonicalFactKey(pred, rawArgs)` 生成 `FactKey`（切勿直接用 `atom.String()`，因为 `mangle-go` 会把中文转义成 `\u{...}`！）。
4. **`runHistoricalGhostPassIfNeeded`（精准区分 `WITHDRAWN` vs 无源流言 `UNKNOWN`！）**：
   - **仅当 `len(ledger.Tombstones) > 0` 时执行**：构造一份 `Tombstones: nil` 的临时浅拷贝账本（保留 `Seq <= asOfSeq` 过滤），用“无墓碑”语义检查哪些直接正/反声明与派生 Mangle 事实**在未撤回时原本拥有 `>= 1` 个独立根**，记入 `historicalGroundedKeys[factKey] = true`；
   - 这样：① 曾有真实目击者支撑（无论正方还是反方）、后因撤回失去全部根源的事实精确标为 **`StatusWithdrawn`**；② 从未有过真实独立根的互引循环流言 `rep1 <-> rep2`，即便忽略墓碑也只有 `0` 个根，因此始终诚实保持 **`StatusUnknown`**！
5. **`assembleGroundedSnapshot` 与 `ReconcileInquiriesAndReceipts`**：
   - 合并所有出现过的 `factKey` 按字典序生成 `OrderedFacts`：
     - `len(pos) > 0 && len(neg) == 0` → `StatusSupported`
     - `len(pos) == 0 && len(neg) > 0` → `StatusRefuted`
     - `len(pos) > 0 && len(neg) > 0` → `StatusContested`
     - `len(pos) == 0 && len(neg) == 0 && historicalGroundedKeys[key]` → `StatusWithdrawn`
     - 其余 → `StatusUnknown`（`QueryFactStatus` 查询 `snap.Facts` 未命中时返回 `GroundedFact{FactKey: key, Predicate: pred, Args: args, Status: StatusUnknown}`）。
   - `ReconcileInquiriesAndReceipts`（返回克隆后的新 Map 与排序后的 `flaggedReceiptIDs`、`reopenedInquiryIDs`、`supersededInquiryIDs`）：
     - 对每张 `JudgmentReceipt`：若任一 `DependedFactKey` 当前状态不再是 `StatusSupported`，或任一 `DependedObsID` 已失活（`!IsObservationActive`），置 `NeedsReview = true` 并写入清晰 `ReviewReason`，记录进 `flaggedReceiptIDs`；
     - 对每条 `Inquiry`：
       - 若原状态不是 `InquirySuperseded` 且任一 `SupersedingFactKeys` 在 `snap` 中为 `StatusSupported`（如补入了车主代管委托书），状态跃迁为 `InquirySuperseded` 并记入 `supersededInquiryIDs`；
       - 否则若当前为 `InquiryAnswered`，但任一 `AnsweredByObsIDs` 失活或 `TargetFactKey != ""` 且不再是 `StatusSupported`/`StatusRefuted`，状态跃迁为 `InquiryReopenedNeedsReview` 并记入 `reopenedInquiryIDs`！

---

### 3.3 `internal/domain/replay.go` 遮住结局回放契约

```go
type ReplayReport struct {
	MaskAfterSeq       uint64   `json:"mask_after_seq"`
	BaselineFactCount  int      `json:"baseline_fact_count"`
	CandidateFactCount int      `json:"candidate_fact_count"`
	NewlyDerivedFacts  []string `json:"newly_derived_facts,omitempty"` // 排序后的新增 SUPPORTED/CONTESTED fact_key
	RuleFireCount      uint64   `json:"rule_fire_count"`
}

func ReplayCandidateRule(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	candidate RuleDef,
	maskAfterSeq uint64,
) (ReplayReport, EvalSnapshot, error)
```
- 先用 `ValidateMangleRuleClause` 校验 `candidate.MangleClause`；
- 在 `EvalOptions{AsOfSeq: maskAfterSeq}` 下先跑一次不含 `candidate` 的基线 `baseSnap`，再在克隆副本上加入 `candidate` 跑 `candSnap`，对比差集计算 `NewlyDerivedFacts` 与 `RuleFireCount`；**全程不修改传入的 `onto` 或 `ledger`（`maskAfterSeq` 之后的结局事实 0 泄漏！）**。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestEvaluator_FourNumbersStoryEndToEnd`（完整复刻《四个号码出现之前》四幕实验）：
   - **第一幕（事故现场）**：输入 `removal("R1","B1")`、`actor("R1","A".."D")`、`passed_by("R1","E")` 及规则 `took_part(P, I) :- removal(E, I), actor(E, P).` 与未交接追问 `Inquiry("箱子后来怎么样了？")` → 断言 `A,B,C,D` 的 `took_part(*, "B1")` 全部 `SUPPORTED`，`E` 的 `took_part("E","B1")` 为 `UNKNOWN`；
   - **第二幕分支 A（补入车主代管委托书）**：断言 `Inquiry` 自动变为 `SUPERSEDED_BY_EVIDENCE`；
   - **第二幕分支 B（3 家媒体同源转载 vs 1 位目击者否认 D 分钱）**：断言 `received_money("D","B1")` 为 `CONTESTED` 且正反独立根精确为 `1 vs 1`；
   - **第三幕（第一位目击者撤回证词 + 历史判断收据复查）**：撤回 `obs_w1` 后，断言 3 篇转载同步失去支撑，`received_money("D","B1")` 变为 `REFUTED`（无反方证人时变为 `WITHDRAWN`），依赖 `obs_w1` 的历史 `JudgmentReceipt` 被自动标为 `NeedsReview == true`，**而 `took_part("D","B1")` 依然稳居 `SUPPORTED`**！
2. `TestEvaluator_DiamondProofCollapsesToSingleRoot`：同一独立观测 `obs_1` 通过两条不同规则 `r1`、`r2` 同时推导出 `risk("A")`（钻石形 DAG），断言 `ProofCount == 2` 但 `SupportingRootObsIDs` 去重后长度精确为 **`1`**；
3. `TestReplayCandidateRule_MasksFutureOutcomeZeroLeakage`：在 `Seq 1..5` 为案发经过、`Seq 6..8` 为结局真相的账本上以 `maskAfterSeq = 5` 回放候选规则，断言 `Seq 6..8` 的事实 0 参与匹配，且原 `EffectiveOntology` 未被污染；
4. `TestEvaluator_Adversarial`：覆盖多字节中文引号/换行常量转义、超过 `MaxCreatedFacts` 安全报错不崩溃、乱序入账求值交换律一致、从未提过的事实 `UNKNOWN` vs 撤回后的派生事实 `WITHDRAWN` 精确区分。

```powershell
go run ./scripts/check-go-quality.go
```
