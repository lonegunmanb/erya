# 分片 010：动态数据化本体词典、`mangle-go` 静态规则分层校验、空间树继承与目的绑定 `PrincipleCard`

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§2.1、§3.1。
> **前置依赖**：`009`（`CatalogState`、空间路径与双主体权限）。
> **工作量预算**：`C=4, B=2, L=0 (≈400 LOC), S=3, G=0 => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`erya` 不使用编译期写死的 HCL 本体，所有实体类型、关系谓词、Mangle 演绎规则与伦理/隐私原则卡（`PrincipleCard`）均作为版本化数据管理并沿空间目录树向下继承。本分片引入 `codeberg.org/TauCeti/mangle-go v0.7.0` 交付本体层与原则裁决层：
1. **动态词表与规则版本库（`ontology.go`）**：管理 `ENTITY_KIND` 与强类型多元 `PREDICATE`（`TermDef`）、以及 Mangle 规则（`RuleDef`），区分单案/单空间草稿孵化（`DRAFT_LOCAL`）、正式生效（`ACTIVE`）与废弃（`DEPRECATED`）。
2. **`mangle-go v0.7.0` 规则注册期静态校验（`mangle_validate.go`）**：在 `RegisterRule` 时直接调用真实 `mangle-go` 的 `parse.Unit`、`analysis.AnalyzeOneUnit` 与 `analysis.Stratify`，当场拦截语法错误、多子句注入、未声明谓词/元数不匹配、不安全未绑定头变量与**非分层否定死循环（如 `p(X) :- !p(X).`）**。
3. **自顶向下空间树继承与跨层晋升（`inheritance.go`）**：沿 `AncestorChain`（`/` -> `...` -> `spacePath` -> 可选 `@case-*` 描图纸）合成 `EffectiveOntology`，支持将验证成熟的局部概念/规则向上晋升。
4. **目的绑定 `PrincipleCard` 纯裁决（`principle.go`）**：完整实现《四个号码出现之前》中“芬奇与机器的医院失物最小个人信息暴露对话”——要求先说清要回答的问题（`Question`/`Purpose`），自动挑选暴露敏感度最低的获准材料，严格隔离单案特许（`ONE_SHOT_GRANT` 的 `BoundCaseID` 绝不外泄至其他案件），并在命中反例触发条件（`CounterexampleTriggers`）时主动覆盖快捷规则请求人类裁决。

---

## 2. 精确文件清单（共 7 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `go.mod` / `go.sum` | — | 引入纯 Go 依赖 `codeberg.org/TauCeti/mangle-go v0.7.0` 并 `go mod tidy` |
| Modify | `internal/domain/errors.go` | `domain` | 追加本体、Mangle 规则与原则卡错误哨兵 |
| Create | `internal/domain/ontology.go` | `domain` | `ArtifactLifecycle`、`TermKind`、`RoleDef`、`TermDef`、`RuleTelemetry`、`RuleDef`、`OntologyLayer` 与 `Clone()` |
| Create | `internal/domain/mangle_validate.go` | `domain` | `ValidateMangleRuleClause`：真实 `mangle-go` 语法、谓词元数与分层否定（Stratification）校验 |
| Create | `internal/domain/principle.go` | `domain` | `PrincipleLifecycle`、`SensitivityTier`、`PrincipleCard`、`AccessRequest`、`EvaluateAccessRequest` |
| Create | `internal/domain/inheritance.go` | `domain` | `EffectiveOntology`、`ResolveEffectiveOntology`、`RegisterTerm`、`RegisterRule`、`PromoteTermToSpace`、`PromoteRuleToSpace` |
| Create | `internal/domain/ontology_test.go` | `domain_test` | 规则分层校验、目录树+专案继承、医院失物原则卡裁决与五轴对抗测试 `TestOntology_Adversarial` |

---

## 3. 保姆级实现细则（含 `mangle-go v0.7.0` 实测精确调用法）

### 3.1 追加错误哨兵（`errors.go`）

```go
var (
	ErrInvalidTermIdentifier = errors.New("domain: invalid ontology identifier")
	ErrUnknownEntityKind     = errors.New("domain: unknown entity kind in role signature")
	ErrTermArityConflict     = errors.New("domain: predicate arity or role conflict")
	ErrInvalidMangleRule     = errors.New("domain: invalid or unstratified mangle rule")
	ErrInvalidPrincipleCard  = errors.New("domain: invalid principle card")
	ErrMissingInquiryPurpose = errors.New("domain: access request must state question and purpose")
	ErrNoPermittedAccessOpt  = errors.New("domain: no permitted minimum-exposure access option")
)
```

---

### 3.2 `internal/domain/ontology.go` 冻结结构体

```go
type ArtifactLifecycle string

const (
	LifecycleDraftLocal ArtifactLifecycle = "DRAFT_LOCAL" // 仅在声明它的单空间或 @case-* 内可见，不向下继承
	LifecycleActive     ArtifactLifecycle = "ACTIVE"      // 对本空间及全部子孙空间继承可见
	LifecycleDeprecated ArtifactLifecycle = "DEPRECATED"  // 屏蔽父级同名激活项，拒绝新写入/新匹配
)

type TermKind string

const (
	TermEntityKind TermKind = "ENTITY_KIND" // 如 "person", "item", "removal_event"
	TermPredicate  TermKind = "PREDICATE"   // 如 "removal"(2), "actor"(2), "took_part"(2), "custodian"(2)
)

type RoleDef struct {
	Name       string `json:"name"`
	EntityKind string `json:"entity_kind"` // 空串或 "string" 表示自由标量字面量，否则必须引用已存在的 ENTITY_KIND
}

type TermDef struct {
	Name           string            `json:"name"` // Mangle 合法谓词标识符（ASCII 字节循环校验首字母 a-z 其余 a-z0-9_，严禁声明包级 var re = regexp.MustCompile 触发 [HP003]！）
	Kind           TermKind          `json:"kind"`
	Roles          []RoleDef         `json:"roles,omitempty"` // TermPredicate 时非空 (长度即 Arity)
	PublicBaseline bool              `json:"public_baseline,omitempty"`
	Lifecycle      ArtifactLifecycle `json:"lifecycle"`
	OriginSpace    string            `json:"origin_space"`
	BoundCaseID    string            `json:"bound_case_id,omitempty"`
	Version        uint64            `json:"version"`
}

type RuleTelemetry struct {
	EvalRuns         uint64 `json:"eval_runs"`
	DerivedFactCount uint64 `json:"derived_fact_count"`
	WakeTriggerCount uint64 `json:"wake_trigger_count"`
}

type RuleDef struct {
	ID            string            `json:"id"`
	MangleClause  string            `json:"mangle_clause"` // 单条 Mangle 规则文本，如 `took_part(P, I) :- removal(E, I), actor(E, P).`
	HeadPredicate string            `json:"head_predicate"`
	HeadArity     int               `json:"head_arity"`
	WatchesInquiry bool             `json:"watches_inquiry,omitempty"`
	Lifecycle     ArtifactLifecycle `json:"lifecycle"`
	OriginSpace   string            `json:"origin_space"`
	BoundCaseID   string            `json:"bound_case_id,omitempty"`
	Version       uint64            `json:"version"`
	Telemetry     RuleTelemetry     `json:"telemetry"`
}

type OntologyLayer struct {
	Terms      map[string]TermDef       `json:"terms,omitempty"`
	Rules      map[string]RuleDef       `json:"rules,omitempty"`
	Principles map[string]PrincipleCard `json:"principles,omitempty"`
}

func NewOntologyLayer() OntologyLayer
func (l OntologyLayer) Clone() OntologyLayer // 值接收者深拷贝全部 map 与内部切片！
```

---

### 3.3 `internal/domain/mangle_validate.go`（`mangle-go v0.7.0` 避坑指南！）

使用真实包：`codeberg.org/TauCeti/mangle-go/ast`、`codeberg.org/TauCeti/mangle-go/parse`、`codeberg.org/TauCeti/mangle-go/analysis`。

```go
// ValidateMangleRuleClause checks one candidate clause together with all active rules in effectiveTerms/effectiveRules.
func ValidateMangleRuleClause(clauseText string, effectiveTerms map[string]TermDef, existingActiveRules []RuleDef) (headPred string, headArity int, err error)
```

> **[!WARNING] `mangle-go v0.7.0` 两大实测大坑（务必逐字照抄此处理逻辑！）**：
> 1. **`parse.Unit` 永远自带 1 个合成空 `Package` 声明**：在 `mangle-go@v0.7.0/parse/parse.go:224-230` 中，即使输入只有一条裸规则，`len(singleUnit.Decls)` 也是 `1`（`symbols.Package` 且 `PackageID() == ""`），**绝不能写 `len(singleUnit.Decls) == 0`！**正确写法为：
>    ```go
>    for _, d := range singleUnit.Decls {
>        if d.DeclaredAtom.Predicate != symbols.Package || d.PackageID() != "" {
>            return "", 0, ErrInvalidMangleRule
>        }
>    }
>    ```
>    同时确认 **`len(singleUnit.Clauses) == 1`** 且 `len(singleUnit.Clauses[0].Premises) > 0`（严禁借注册规则偷偷塞入无体 EDB 事实 `foo("a").` 或一次塞入多条子句！），并遍历该子句全部项/变换，**拒绝调用 `symbols.TimeNow`（`fn:time:now`）**（因其底层在 `mangle-go` 中直调 `time.Now()` 破坏纯确定性），记录 `headSym := singleUnit.Clauses[0].Head.Predicate`；
> 2. 校验 `headSym` 与子句体所有非内置普通谓词均已在 `effectiveTerms` 中注册为 `ACTIVE`/`DRAFT_LOCAL` 的 `TermPredicate` 且 `len(term.Roles) == sym.Arity`（否则报 `ErrInvalidMangleRule`）；
> 3. **联合分层否定检验与避免重复 `Decl`**：将所有 `existingActiveRules` 的 `MangleClause` 与当前 `clauseText` 拼接成联合程序 `combinedUnit` 进行联合分层否定检验（防止 `a(X) :- !b(X).` + `b(X) :- !a(X).` 跨规则环路）：
>    - 先遍历 `combinedUnit.Clauses` 收集所有出现在 `clause.Head.Predicate` 的 IDB 谓词集合 `idbSyms`；
>    - 构造 `extraPredicates := make(map[ast.PredicateSym]ast.Decl)`：**仅对 `effectiveTerms` 中不属于 `idbSyms` 的纯 EDB `TermPredicate`** 填入 `extraPredicates[sym] = ast.NewSyntheticDeclFromSym(sym)`！（若把 IDB 头谓词也塞进 `extraPredicates`，`AnalyzeOneUnit` 会报重复声明冲突！）；
>    - 调用 `pi, err := analysis.AnalyzeOneUnit(combinedUnit, extraPredicates)`；
>    - 调用 `_, _, err = analysis.Stratify(analysis.Program{EdbPredicates: pi.EdbPredicates, IdbPredicates: pi.IdbPredicates, Rules: pi.Rules})`：失败一律包装返回 `ErrInvalidMangleRule`！

---

### 3.4 `internal/domain/inheritance.go` 与 `principle.go` 精确逻辑

1. **跨分片冻结 `EffectiveOntology` 结构体与 5 个导出函数（`011`–`015` 直接消费！）**：
   ```go
   type EffectiveOntology struct {
       Terms      map[string]TermDef       `json:"terms,omitempty"`
       Rules      map[string]RuleDef       `json:"rules,omitempty"`
       Principles map[string]PrincipleCard `json:"principles,omitempty"`
   }

   func ResolveEffectiveOntology(ancestorLayers []OntologyLayer, localLayer OntologyLayer, caseOverlay *OntologyLayer, activeCaseID string) EffectiveOntology
   func RegisterTerm(ancestorLayers []OntologyLayer, localLayer OntologyLayer, term TermDef) (OntologyLayer, error)
   func RegisterRule(ancestorLayers []OntologyLayer, localLayer OntologyLayer, rule RuleDef) (OntologyLayer, error)
   func PromoteTermToSpace(targetAncestorLayers []OntologyLayer, srcLayer OntologyLayer, targetLayer OntologyLayer, termName string, targetSpacePath string) (OntologyLayer, error)
   func PromoteRuleToSpace(targetAncestorLayers []OntologyLayer, srcLayer OntologyLayer, targetLayer OntologyLayer, ruleID string, targetSpacePath string) (OntologyLayer, error)
   ```
   - `ancestorLayers` 按从根 `"/"` 到直接父目录顺序传入：
     - 祖先层中**仅 `Lifecycle == LifecycleActive` 且 `BoundCaseID == ""`** 的 `TermDef`/`RuleDef`/`PrincipleCard` 向下继承（祖先的 `DRAFT_LOCAL` 绝不泄漏给子空间！）；
     - 子层同名 `ACTIVE` 项在角色元数兼容（`TermPredicate` 同名覆盖禁止改变 `len(Roles)` 元数，否则在 `RegisterTerm` 阶段报 `ErrTermArityConflict`！）的前提下覆盖版本号；子层 `DEPRECATED` 项显式屏蔽祖先同名项；
     - `localLayer` 中 `BoundCaseID == ""` 的 `ACTIVE` 与 `DRAFT_LOCAL` 项对本空间生效；
     - 若 `caseOverlay != nil && activeCaseID != ""`，叠加专案层中 `BoundCaseID == activeCaseID` 的草稿词表、草稿规则与单案特许 `PrincipleCard`。
   - `PromoteTermToSpace` / `PromoteRuleToSpace`：将子空间/专案内已验证的 `DRAFT_LOCAL` 词条或规则（清除 `BoundCaseID`，置 `Lifecycle = LifecycleActive`，`OriginSpace = targetSpacePath`，`Version++`）经 `RegisterTerm` / `RegisterRule` 校验后晋升写入目标 `targetLayer`。
2. **目的绑定 `PrincipleCard` 与医院失物最小暴露裁决（`principle.go`）**：
   ```go
   type PrincipleLifecycle string

   const (
       PrincipleCandidate    PrincipleLifecycle = "CANDIDATE"      // Agent 从对话提炼的候选原则，仅记录不自动放权
       PrincipleApproved     PrincipleLifecycle = "APPROVED"       // 人类 User 批准的长期通用原则
       PrincipleOneShotGrant PrincipleLifecycle = "ONE_SHOT_GRANT" // 人类 User 批准的单案一次性特许 (强绑定 BoundCaseID)
       PrincipleRevoked      PrincipleLifecycle = "REVOKED"
   )

   type SensitivityTier int

   const (
       SensitivityAnonymousBool SensitivityTier = 1 // 如“是否已交还”布尔状态
       SensitivityRedactedMeta  SensitivityTier = 2 // 如脱敏交接单编号/时间戳
       SensitivityNamedIdentity SensitivityTier = 3 // 如交接人/病人实名身份
       SensitivityPrivateLife   SensitivityTier = 4 // 如个人私生活/通讯详单
   )

   type AccessOption struct {
       OptionID          string          `json:"option_id"`
       Purpose           string          `json:"purpose"`
       Sensitivity       SensitivityTier `json:"sensitivity"`
       SufficientForGoal bool            `json:"sufficient_for_goal"`
       ContextTags       []string        `json:"context_tags,omitempty"` // 如 "hospital_patient"
   }

   type CounterexampleTrigger struct {
       ContextTag       string          `json:"context_tag"`        // 如 "hospital_patient" 或 "chain_of_custody_dispute"
       ForbidAboveTier  SensitivityTier `json:"forbid_above_tier"`  // 命中场景时禁止超过该暴露层级，或 RequireHumanEscalation
       RequireEscalation bool           `json:"require_escalation"` // 命中失效反例时暂停自动放行，转交人类裁决
       Reason           string          `json:"reason"`
   }

   type PrincipleCard struct {
       ID                     string                  `json:"id"`
       Title                  string                  `json:"title"`
       AllowedPurposes        []string                `json:"allowed_purposes"`
       MaxTier                SensitivityTier         `json:"max_tier"`
       Lifecycle              PrincipleLifecycle      `json:"lifecycle"`
       BoundCaseID            string                  `json:"bound_case_id,omitempty"`
       ApprovedByUser         string                  `json:"approved_by_user,omitempty"`
       SourceDialogueExcerpt  string                  `json:"source_dialogue_excerpt,omitempty"`
       CounterexampleTriggers []CounterexampleTrigger `json:"counterexample_triggers,omitempty"`
   }

   type AccessRequest struct {
       Question    string         `json:"question"`
       Purpose     string         `json:"purpose"`
       ContextTags []string       `json:"context_tags,omitempty"`
       Options     []AccessOption `json:"options"`
   }

   type AccessDecision struct {
       Permitted          bool   `json:"permitted"`
       SelectedOptionID   string `json:"selected_option_id,omitempty"`
       RequiresEscalation bool   `json:"requires_escalation,omitempty"`
       MatchedPrincipleID string `json:"matched_principle_id,omitempty"`
       Reason             string `json:"reason"`
   }

   func UpsertPrincipleCard(layer OntologyLayer, actor protocol.CallerPrincipal, card PrincipleCard) (OntologyLayer, error)
   func EvaluateAccessRequest(onto EffectiveOntology, activeCaseID string, req AccessRequest) (AccessDecision, error)
   ```
   - **`UpsertPrincipleCard` 权限铁律**：`AGENT` 仅允许提交 `PrincipleCandidate`（企图写 `APPROVED`、`ONE_SHOT_GRANT` 或 `REVOKED` 一律报 `ErrGovernanceHumanOnly`！）；`ONE_SHOT_GRANT` 必须带非空 `BoundCaseID`（否则 `ErrInvalidPrincipleCard`）。
   - **`EvaluateAccessRequest` 最小暴露与反例拦截算法**：
     1. 若 `strings.TrimSpace(req.Question) == ""` 或 `strings.TrimSpace(req.Purpose) == ""` → 返回 `ErrMissingInquiryPurpose`（必须“先说清要回答的问题”）；
     2. 仅筛选 `Lifecycle == APPROVED` 或 (`Lifecycle == ONE_SHOT_GRANT && card.BoundCaseID == activeCaseID && activeCaseID != ""`) 且覆盖 `req.Purpose` 的生效原则卡（`CANDIDATE` 卡绝不生效！其他案件的 `ONE_SHOT_GRANT` 绝不串案生效！）；
     3. 检查生效原则卡上的 `CounterexampleTriggers`：若 `req.ContextTags` 命中了某个 `RequireEscalation == true` 的触发器，立即返回 `AccessDecision{Permitted: false, RequiresEscalation: true, MatchedPrincipleID: card.ID, Reason: trig.Reason}, nil`；若命中 `ForbidAboveTier`，将本次有效上限收紧为 `min(effectiveMaxTier, trig.ForbidAboveTier)`；
     4. 在 `req.Options` 中筛选 `opt.Purpose == req.Purpose && opt.SufficientForGoal && opt.Sensitivity <= effectiveMaxTier` 的候选，**按 `(opt.Sensitivity 升序, opt.OptionID 字典序)` 挑选暴露度最低的一项**返回 `Permitted: true`；若无任何满足项，返回 `AccessDecision{Permitted: false, RequiresEscalation: true, Reason: "no sufficient option within permitted sensitivity tier"}, ErrNoPermittedAccessOpt`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestValidateMangleRule_StratifiedAndRejectsNegationCycles`：合法正规则与分层否定规则（`unaccounted(E, I) :- removal(E, I), !handed_over(E, I).`）通过；自否定死循环 `p(X) :- !p(X).`、双规则互否定环路、借规则塞无体事实 `removal("R1","B1").`、未注册谓词/元数错误全部返回 `ErrInvalidMangleRule`；
2. `TestEffectiveOntology_TreeInheritanceAndDraftIsolation`：根 `/` 词表向下继承到 `/sales/pudong`，兄弟空间 `/sales/xuhui` 的 `DRAFT_LOCAL` 概念 `"custodian"` 与草稿规则绝不污染 `/sales/pudong`，直到分别调用 **`PromoteTermToSpace` 与 `PromoteRuleToSpace`** 晋升至 `/sales` 后才生效（同时确保两函数均被单测覆盖不触发 `deadcode`）；
3. `TestPrincipleCard_FinchHospitalDialogueAndOneShotIsolation`：复现文章场景——普通车祸下选择“获准交接记录（Tier 2）”，切到带 `"hospital_patient"` 标签的医院失物案时自动收紧到“只问是否已交还（Tier 1 匿名布尔）”，遇到“交接单伪造争议”反例触发 `RequiresEscalation: true`，且 Case A 的 `ONE_SHOT_GRANT` 在 Case B 中 100% 无效；
4. `TestOntology_Adversarial`：覆盖 `AGENT` 自批 `APPROVED` 原则卡被拒、子空间同名谓词篡改父空间元数被拒、空 `Question` Fail-Closed、`CANDIDATE` 原则卡不产生放行效力。

```powershell
go run ./scripts/check-go-quality.go
```
