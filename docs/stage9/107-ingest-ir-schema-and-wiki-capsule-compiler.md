# 切片 107：L1 抽取工作负载契约、JSON IR Schema 与百科胶囊往返安全编译器

> **所属阶段**：Stage 9 · Wave B（纯 Go 知识编译内核，零外部进程/网络依赖）  
> **前置依赖**：切片 `103`、`104`  
> **工作量预算**：`C=4, B=2, L=0 (纯新增 internal/ingest/{spec,ir_schema,compiler,wiki_append}.go), S=4, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

构建 Stage 9 知识编译的纯确定性核心包 `internal/ingest`（不含 `nib` 运行时进程调用，零网络 I/O），冻结抽取工作负载契约、LLM/Harness 输出的严格 JSON IR Schema，以及将 IR 编译为 Stage 8 `OverlayItemOp[]` 与**严格兼容 `buildWikiPlan` 往返校验**的老词条末尾追加 Markdown（修复对抗审查 **F1**）：

1. **抽取工作负载契约（`internal/ingest/spec.go`）**：
   - 定义 `IngestTaskSpec`：`TaskID`、`SpacePath`、`BatchTitle`、`Mode`（`SINGLE_DOC` | `TOPIC_BATCH`）、`Sources []IngestSource`（支持本地已入库 `BlobID`+`Filename` 与外链 `ExternalURL`）、`AuthorPrincipal protocol.CallerPrincipal`、`OwnerUserID string`（由 `111a` 从 `PrincipalUser.IdentityID` 或非委托 `PrincipalAgent.OnBehalfOfUser` 解析，供 `110b` 签发短期 Worker 委托令牌）、`IdempotencyKey`（默认 `ingest:<task_id>`）；
   - 定义 `BaseWikiSnapshot`：`EntityID string`、`BaseVersion uint64`、`ContentMarkdown string`（供编译器原样继承既有词条版本与正文前缀，对齐 `domain.OverlayWikiDoc.BaseVersion`）；
   - 定义 `IngestCompileResult`：编译产出的 `Ops []domain.OverlayItemOp`、`ReviewComments []PendingOverlayComment`（锚定于未决 `POSSIBLY_SAME` 候选节点或新本体提议 `ItemTermDef`/`ItemRuleDef`）、`SummaryMarkdown`（置顶标红未决疑问数与本体提议警示的描图说明）与 `Stats`（实体/老词条追加/观测/声明/关系/候选消歧/新本体计数）。

2. **严格 JSON IR Schema 与静态校验（`internal/ingest/ir_schema.go`）**：
   - 定义 Harness 输出的标准中间表示 `ExtractionIR`：
     - `Sources []ExtractedSource`：每份输入材料绑定 `SourceID`、`SourceKind`（`domain.SourceDirectRecord` | `domain.SourceFirsthandWitness` | `domain.SourceHearsayRepost`，缺省默认 `domain.SourceDirectRecord`）、`BlobID`、`ExternalURL`、`Excerpt`（非空原文依据摘录）与 **`Timestamps []domain.MediaTimestamp`**（对齐 `internal/domain/waveb_contracts.go:12-15` 的 `{Label string, OffsetSec int}`，严禁使用 `[]string`）；
     - `Entities []ExtractedEntity`：明确区分 `Action: "NEW_ENTITY"`、`Action: "APPEND_EXISTING"`（必须命中底图既有 `EntityID`）与 `Action: "AMBIGUOUS_MENTION"`（禁止建 `ItemEntityReg`，仅生成 `SurfaceOnly: true` 候选提及 + `PossiblySameTargets []string`）；
     - `Claims []ExtractedClaim`：谓词 `Predicate`、有序参数 `Args`（区分实体引用与标量字面量）、极性 `Polarity`（IR 枚举 `"SUPPORT"` | `"REFUTE"`，编译期严格映射为 `domain.PolarityPositive` (`"POSITIVE"`) / `domain.PolarityNegative` (`"NEGATIVE"`)）、`SourceRef`、`Excerpt`、`Timestamps []domain.MediaTimestamp`；
     - `Relations []ExtractedRelation`：谓词 `Predicate`、方向 `Dir`（`"->"` | `"<-"`）、极性 `Polarity`（`"SUPPORT"` | `"REFUTE"`）、本地或跨空间目标 `TargetSpacePath` + `TargetEntityID`、`SourceRef`、`Excerpt`；
     - `ProposedTerms []domain.TermDef` / `ProposedRules []domain.RuleDef`（受控本体提议）：
       - 编译器强制补齐 `OriginSpace = spec.SpacePath`，并对 `ProposedTerms` 默认/要求 `Lifecycle = domain.LifecycleActive`（满足 `overlay_plan.go:237-263` 与 `wiki_sync.go:524, 619` 对同描图内引用谓词的活跃态校验）；
       - **静态确定性去重边界**：`107` 在纯 L1 执行**确定性精确/归一化名称冲突检查**（大小写与首尾空白归一化后不得与 `EffectiveOntology.Terms`/`Rules` 或 IR 内部重复），而语义近义词抑制由切片 `108` 的 LLM Prompt 与 `eval` 门禁负责。
   - `ParseAndValidateExtractionIR(raw []byte, effectiveOnto domain.EffectiveOntology)`：严格 `DisallowUnknownFields()` 解析并校验全部引用闭合性、合法 `ObjectKind`（`domain.NormalizeObjectKind`）、禁止自环与空摘录。

3. **IR → `OverlayItemOp[]` 编译器（`internal/ingest/compiler.go`）**：
   - `CompileExtractionIR(spec IngestTaskSpec, ir ExtractionIR, baseCatalog domain.CatalogState, baseSpace domain.SpaceState, baseWikis map[string]BaseWikiSnapshot, ancOnto []domain.OntologyLayer) (IngestCompileResult, error)`：
     - **工作本体合并**：编译前先将 `ir.ProposedTerms` 合并入 `EffectiveOntology` 形成工作本体，用于校验声明/关系谓词签名与角色类型（实体 vs 标量），并为 `collab.ParseWikiMarkdown` 提供完整 `arity` 表；
     - **确定性 ASCII `isIDChar` ID 生成规则**（对齐 `grammar.go:2414-2423` `[A-Za-z0-9._:/-]` 与 `evidence.go:130-136` `isValidScopedMentionID` 含冒号 `<prefix>:<suffix>` 规则）：
       - `ObsID`：`obs-ing-<12hex>`、`ClaimID`：`clm-ing-<12hex>`、`LinkID`：`lnk-ing-<12hex>`、`MentionLink.ID`：`mlk-ing-<12hex>`；
       - `AMBIGUOUS_MENTION` 候选提及 ID：`mention:<12hex>`（满足 `isValidScopedMentionID` 且与 `104` 统一）；
       - 全部 ID 由 `(spec.TaskID, canonicalKey)` 经 SHA-256 确定性派生，零随机 UUID、可重复构建。
     - **全要素必填字段完备性**：
       - 每份输入材料生成独立 `ItemObservation`：必填 `ID`、`SpacePath: spec.SpacePath`、`SourceID`、`SourceKind`、`Excerpt`、`Author: spec.AuthorPrincipal`、`BlobID`、`ExternalURL`、`Timestamps []domain.MediaTimestamp`；
       - `NEW_ENTITY` → 生成 `ItemEntityReg`（必填 `OwnerSpacePath: spec.SpacePath`、规范化 `ObjectKind`、默认 `Visibility` 继承 `baseCatalog.Spaces[spec.SpacePath].DefaultObjectVisibility` 若空则 `domain.VisibilityInternal`）+ `ItemWikiDoc(BaseVersion: 0)`；
       - `APPEND_EXISTING` → 保留既有 `baseWikis[id].BaseVersion`，通过 `wiki_append.go` 仅在末尾追加新来源小节（**原有正文段落字节级一字不改**）；
       - `AMBIGUOUS_MENTION` → **零 `ItemEntityReg`**，仅生成 `ItemMention(ID: "mention:<12hex>", SurfaceOnly: true)` + `ItemMentionLink(ID: "mlk-ing-...", Kind: domain.MentionPossiblySame, LeftMentionID, RightMentionID, ObsID, Author: spec.AuthorPrincipal)` + 自动挂接未解决 `PendingOverlayComment`（`anchor_ref: "entity:<mentionID>"`，对齐 `overlay_eval.go:646` 与 `104`）；
       - **核心绑定铁律（修复 F1）**：所有已确定归属的 `ItemClaim`（必填 `Author: spec.AuthorPrincipal`、`Polarity: Positive/Negative`）其 `ArgMentionIDs` **必须直接填入正式 `EntityID`**（严禁填临时 `ScopedMention.ID`）；不同信源的矛盾陈述或不同数值生成绑定各自 `ObsID` 的独立 `ItemClaim` 并存；
       - **跨空间 `ItemPeerLinkPropose` 严格门控**（对齐 `wiki_sync.go:496, 556` 与 `overlay_plan.go:217`）：**仅当跨空间关系为正向（`Dir == "->"`）且正极性（`PolarityPositive`）时**，才同步生成 `ItemPeerLinkPropose`（填充 `LinkID`、`SourceSpacePath: spec.SpacePath`、`TargetSpacePath`、`TargetEntityID`、`EvidenceOriginSpace: spec.SpacePath`、`EvidenceClaimID: claimID`）并回填对应胶囊 `#lnk:<LinkID>`；反向（`<-`）或负极性（`!rel:`）跨空间关系**严禁**生成 `ItemPeerLinkPropose` 或 `#lnk:`；
       - **受控本体必审挂钩**：存在 `ProposedTerms` / `ProposedRules` 时，自动在 `SummaryMarkdown` 顶部置顶标红「⚠ 本描图含新本体/规则提议，请重点人工复核」，并为每条提议生成未解决必审留言（`anchor_ref` 冻结为 `item:TERM_DEF:<name>` 与 `item:RULE_DEF:<id>`）。

4. **百科胶囊往返安全末尾追加器（`internal/ingest/wiki_append.go`）**：
   - `AppendWikiSupplement(baseMarkdown string, sup WikiSupplement, arity map[string]int) (string, error)`：
     - **原正文不可变性与换行安全**：严格保留 `baseMarkdown` 原文前缀字节级不变（`strings.HasPrefix(final, baseMarkdown) == true`）；若 `baseMarkdown` 非空且末尾无换行则补 `\n\n`（若末尾已有单 `\n` 则补 `\n`）后再追加 `## 新来源补充（<source_label>）` 小节；
     - **严格对齐 `internal/collab/grammar.go:1005-1064, 1935-2090` 与 `wiki_sync.go:530-565, 1007-1025` 胶囊语法**：
       - 正极性声明胶囊：`[[claim:<Pred>(<args>)#clm:<ClaimID>@obs:<ObsID>|<display_text>]]`；
       - 负极性声明胶囊（`REFUTE`）：`[[!claim:<Pred>(<args>)#clm:<ClaimID>@obs:<ObsID>|<display_text>]]`；
       - 参数规则：当前词条自身使用 `self`，实体参数直接写无引号 `validEntityID`，标量参数必须使用双引号 `"..."` 并转义 `\\` 与 `\"`；**凡含标量角色的二元谓词（如营收数值）必须路由为 `[[claim:...]]`/`[[!claim:...]]`，严禁路由为 `[[rel:...]]`**（避免 `wiki_sync.go:542` `ROLE_MISMATCH`）；
       - 正/负极性本地关系胶囊：`[[rel:<Pred><Dir><TargetID>#clm:<ClaimID>@obs:<ObsID>|<display_text>]]` / `[[!rel:<Pred><Dir><TargetID>#clm:<ClaimID>@obs:<ObsID>|<display_text>]]`；
       - 正向且正极性跨空间关系胶囊：`[[rel:<Pred>-><TargetID>#clm:<ClaimID>#lnk:<LinkID>@obs:<ObsID>|<display_text>]]`（反向或负极性跨空间关系不带 `#lnk:`）；
     - **对齐 `grammar.go:2324-2339` (`unescapeText`) 的显示文本转义**：仅转义 `\` → `\\`、`|` → `\|`、`]` → `\]`，并将 `\r`/`\n` 替换为空格（**严禁**转义 `#` 或 `[`，避免解析后残留字面 `\#`）；
     - **防未闭合代码块吞噬自检**：生成后立即调用 `collab.ParseWikiMarkdown(finalMarkdown, arity)`，不仅断言 `len(diags) == 0`，还校验**本次追加的全部新胶囊均已被成功解析出对应 AST 节点**（防止 `baseMarkdown` 存在未闭合 fenced code block 静默吞掉新胶囊），失败则 fail-closed 报错。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/` 全部非测试文件（仅允许新增 `internal/server/ingest_wiki_roundtrip_test.go`）、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/ingest/spec.go` | 新增文件：`IngestTaskSpec`、`IngestSource`、`BaseWikiSnapshot`、`IngestCompileResult` 与待挂留言/统计结构。 |
| `internal/ingest/ir_schema.go` | 新增文件：`ExtractionIR` 严格 JSON Schema（含 `[]domain.MediaTimestamp` 与 `SUPPORT`/`REFUTE` 映射）、`DisallowUnknownFields` 解析与确定性名称冲突校验。 |
| `internal/ingest/compiler.go` | 新增文件：`CompileExtractionIR`（工作本体合并、ASCII 确定性 ID、正式 `EntityID` 绑定、正向+正极性跨空间 `PeerLink`、免注册 `POSSIBLY_SAME` 与本体必审留言）。 |
| `internal/ingest/wiki_append.go` | 新增文件：`AppendWikiSupplement`（末尾只增不改 + `claim`/`!claim`/`rel`/`!rel` 胶囊与转义 + `ParseWikiMarkdown` 计数自检）。 |
| `internal/ingest/compiler_test.go` | 新增文件：老词条末尾追加、多源异值并存、免注册消歧、本体必审留言与 `TestIngestCompiler_Adversarial`。 |
| `internal/server/ingest_wiki_roundtrip_test.go` | 新增文件（`package server_test`，复用 `newOverlayRecorderAPI`）：真实 `Apply` 合入后再次 `PUT /api/v1/wiki/{id}` 验证 `buildWikiPlan` → `wikiValidateBoundClaim` 100% 零 `MISMATCHED_BINDING`（`CE-31`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `append_existing_wiki_preserves_original_bytes_and_passes_build_wiki_plan_roundtrip`（`CE-31`）：底图已有词条经 `CompileExtractionIR` 末尾追加正/负极性 `[[claim:...]]`/`[[!claim:...]]`（含标量参数）与正向跨空间关系胶囊（含 `#lnk:`），通过真实 `Overlay` `Apply` 合入底图后，再模拟人类通过 `PUT /api/v1/wiki/{id}` 在末尾加一句新话保存（走完整 `buildWikiPlan` → `wikiValidateBoundClaim`），断言 `200 OK` 零 `MISMATCHED_BINDING` / `MISSING_LINK_BINDING` / `ROLE_MISMATCH`。
2. `ambiguous_mention_emits_zero_entity_reg_and_creates_comment`（`CE-30`）：`AMBIGUOUS_MENTION` 仅生成 `ItemMention(ID: "mention:<hash>", SurfaceOnly: true)` + `ItemMentionLink(MentionPossiblySame)` + 未解决留言（`anchor_ref: "entity:mention:<hash>"`），断言 `Ops` 中零对应 `ItemEntityReg`。
3. `conflicting_sources_coexist_with_distinct_obs_ids`：两份独立来源对同一实体给出不同营收标量数值及 `SUPPORT`/`REFUTE` 正反极性声明，编译后生成 `[[claim:...]]` 与 `[[!claim:...]]` 并绑定各自独立 `ObsID` 的 `ItemClaim`（含 `[]domain.MediaTimestamp`）并存。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `proposed_term_generates_pinned_warning_and_review_comment`（`CE-32`）：IR 提议新 `TermPredicate` 时自动补齐 `OriginSpace` 与 `LifecycleActive`，`SummaryMarkdown` 顶部包含置顶警示且自动生成 `anchor_ref: "item:TERM_DEF:<name>"` 未解决必审留言；提议与已有谓词（归一化后）同名的重复定义时校验报错。
2. `malformed_ir_or_unknown_field_rejected_fail_closed`：未知 JSON 字段、缺失摘录、引用不存在的 `APPEND_EXISTING` 实体 ID 一律拒绝。
3. `incoming_or_negative_cross_space_relation_emits_no_peer_link`：反向（`<-`）或负极性（`REFUTE`）跨空间关系仅生成无 `#lnk:` 的 `[[rel:...]]`/`[[!rel:...]]` 与 `ItemClaim`，严禁生成 `ItemPeerLinkPropose`。

### 3.3 对抗性与边界测试（`TestIngestCompiler_Adversarial`）
- **原正文不可变性与未闭合代码块拦截**：底图正文含复杂 Markdown 表格、合法代码块与既有原语胶囊，追加后 `strings.HasPrefix(after, before)` 恒为 `true`；若底图含未闭合 fenced code block 导致新胶囊被吞噬，`AppendWikiSupplement` 必须 fail-closed 报错；
- **胶囊转义安全**：显示名含 `\`、`|`、`]`、换行及标量含 `"`、`\` 时安全转义（且不误转义 `#`/`[`），通过 `collab.ParseWikiMarkdown` 往返文本完全一致；
- **批量同专题多来源**：3 份材料打包在同 1 个 `TOPIC_BATCH` 任务中编译，各自拥有独立确定性 ASCII `ObsID`/`ClaimID`，零冲突且重复编译结果字节级一致。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/ingest/... ./internal/server -run TestIngestWikiRoundtrip` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
