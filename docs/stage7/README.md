# 阶段七（Stage 7）开发总纲：本体与过程建模、私有草稿委托协同、MCP 控制面与 WebUI v3.0（`052`–`085`）

> **前提假设与面向开发 Agent 的强制阅读说明**：
> **Stage 6（`032`–`051`）已于 `main`（`71d25f9`）全线完工**，且 Stage 7 WebUI 视觉规范与 5 个高完成度交互原型已冻结于 [docs/design/webui/DESIGN.md](../design/webui/DESIGN.md)（v3.0）及 `docs/design/webui/screens/s7-01..05.html`。本总纲严格遵循 `.specify/memory/constitution.md`（`v0.1.0`）、[docs/architecture-contract.md](../architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`，本阶段全部 34 个切片均按实测存量 LOC 核算并严格控制在 `SWU <= 11`**）。
>
> 本阶段完整落地《Erya 本体与过程建模设计（评审稿）》第 1–11 节与 `DESIGN.md` v3.0 定稿契约，按 **5 大波次、34 个微切片（`052`–`085`）** 渐进推进：
> - **Wave A（`052`–`058`）**：L1 本体与过程建模领域核（`ObjectKind` 与 `role/3`、写读两阶段邻接与范围隔离、发生体事件消歧与 `SemanticManifest`、五态裁决进四值守卫与 16 组合竞争消歧、双时态回放与完整 `CoverageProof`）及 L2 两大 Actor 分别独立扩展（`057` `SpaceCatalogActor`、`058` `SpaceActor`，绝不混装）；
> - **Wave B（`059`–`062`）**：纯 `internal/collab` 扩展 Markdown 行内原语（取消内嵌 HCL/Mangle 代码围栏）与四轴静态防呆、L3 过程发布冻结 `SemanticManifest` 与语义差分 API、L3 读侧两阶段防高扇出协调器与双时态回放 API，以及 `erya` CLI 对齐；
> - **Wave C（`063`–`066`）**：个人绑定委托凭据与三重权限交集、SQLite 三类生命周期草稿存储、UTF-16 线性定序与四条件原语补丁内核、草稿协同 REST/WS/独立 CLI 与双版本 CAS 发布，以及与 L2 严格解耦的 L3 `DraftSession` 独立 TLA+ 验证（直连 `tlcrunner` + `scripts/verify-tla.go`，零改动 `tools/specgen` 与 `contracts/actors/`）；
> - **Wave D（`067`–`071`）**：L3-3 MCP Server（`/mcp` Streamable HTTP + `erya mcp stdio` + `subscriptions/listen` 适配 + Stage 6 v2 & Stage 7 Wave B 1:1 透传）、MCP 草稿五工具闭环与 `focus_ref` 瞬态 Awareness（含无头 MCP 模式）、WebUI CodeMirror 6 `@codemirror/collab` 协同编辑与 `410` 三方恢复、编辑态实时 Markdown 渲染与原语胶囊引擎（Live Preview + 一键源码切换），以及只读状态机实时渲染与四轴诊断条（GUI 零 Agent 控件）。
> - **Wave E（`072`–`085`）**：统一 `erya://<workspace_id>/...` 规范 URI 寻址体系（`obj:<128bit>` + 可变可读前缀 `~` + 存量 ID 往返 + `opaque:` 防关联推理 + JSON-LD 导出 + 四端接入）、事件按规则自动触发新建过程实例（`[[spawn:...]]` 独立原语、五态允许守卫、`SpaceActor` 双唯一预留回执、跨 Actor Saga 恢复、三方合取严格模式与 PR 漂移重验、撤回更正三态分离、独立 L3 `ProcessSpawn.tla`）、WebUI v3.0 闭环（`083` 全局 `+ 新建词条` / 委托凭据抽屉 / 双时态回放，`084` `new-03` 5 类 UML/闪电图元 / `new-02` 漂移重验 / `new-04` 筛选与自动建单开关），以及 `085` 十四大新增 CI 反例（`CE-09`..`CE-22`）与全栈 E2E 收官。
>
> **铁律**：任意单个切片完成后，全仓库必须 100% 编译通过并通过 **`go run ./scripts/check-go-quality.go`**（含 `web/` 变更的切片同步通过 `cd web && npm run typecheck && npm run test && npm run build`）；涉及 `verification/tla/draftsession/` 或 `verification/tla/processspawn/` TLA+ 变更的切片必须通过 `go run ./scripts/verify-tla.go` 并更新 `verification/tla/generated/proofs.lock.json`。

---

## 1. Stage 7 八条架构红线与保命铁律

1. **单页同构行内原语，零内嵌执行围栏**：取消 `erya-hcl` 与 `erya-mangle` 代码围栏，统一以同构扩展 Markdown 行内原语（`[[type_meta:...]]`、`[[prop:...]]`、`[[process_meta:...]]`、`[[process_bind:...]]`、`[[role:...]]`、`[[state:<id>(*initial|*terminal)?|...]]`、`[[transition:...(#match:...)?(#guard:...)?|...]]`）描述结构与状态机，复杂守卫外置为目录级 Mangle `RuleDef` 经 `#guard:<rule_pred>` 引用；普通代码围栏保持纯展示文本，绝不绕过 `RedactWikiMarkdown` 脱敏。
2. **显式角色匹配与通用 `role/3` 投影**：同名角色仅作编辑器提示，要求相等的角色必须由迁移经 `#match:` 显式指定（防止代班带看等场景被误杀）；角色事实统一投影为 `role(Subject, RoleName, Object)`，避免同一谓词在 `process` 与 `event` 主体间类型冲突。
3. **写读双侧类型隔离（防百万同类实体 2-hop 扇出爆炸）**：`instance_of`、`subtype_of`、`process_bind` 在写侧 `adjacency.go` 不生成 `ROOTS` 双向业务邻接边；在读侧 `eval_coordinator.go` 与 `scope_collector.go` 严格执行两阶段加载（先沿业务边选实体，再按需加载类型/父类型/过程定义并计入预算），严禁反向扩散或先全表扫描再过滤。
4. **五态裁决进守卫与 16 组合防误放行**：`CONTESTED` 事实严禁作为正向原子直接注入 Mangle `edb.store`，必须先经五态裁决投影（如 `confirmed_completed(E)`）；确定性迁移仅在唯一目标 `TRUE` 且其余竞争目标明确 `FALSE` 或静态互斥时自动推进；外置 Mangle 守卫未命中时若无显式输入覆盖证明或静态互斥证明，一律保守归 `UNKNOWN` 挂起。
5. **不可变 `SemanticManifest` 锁定依赖**：发布过程定义时冻结过程版本、类型及父类型、守卫与传递规则版本、谓词签名、导入别名、语义摘要与可寻址不可变定义；旧实例显式升级前按原清单回放，缺依赖明确报错。
6. **草稿私有工作空间与三重权限交集**：Agent 访问草稿必须持有与特定个人用户绑定的有效委托凭据（禁止草稿接口信任明文 `OnBehalfOfUser` 头）；有效权限 = `用户私有草稿集合 ∩ 凭据授权范围 ∩ Agent 自身权限上限（AgentCeiling & wikiCanReadEntity）`；`owner_user_id` 永不转移，`last_editor_principal` 与 `delegation_id` 独立保留；草稿写权限与发布审批严格隔离。
7. **中心定序 + 双模态协同 + 四条件原语补丁门禁**：浏览器用 `@codemirror/collab` 客户端重定基（UTF-16 `[from, to)` 与统一 `\n` 换行），MCP Agent 用带 `operation_id` 幂等的语义补丁；三类数据独立生命周期（权威 Markdown / 有界环形增量日志 / 独立幂等回执）；原语补丁必须同时满足“历史完整 + 逐版本区间未触碰 + 内容指纹一致 + 最新 AST 唯一合法且作用域未变（防外套代码围栏）”，不向 Markdown 注入隐藏 UUID；GUI 零 Agent 交互按钮，通过 `focus_ref` 冻结焦点快照联动外部 Agent。
8. **L3 独立 TLA+ 解耦与纯度门禁**：草稿协同协议建立独立 L3 `DraftSession` TLA+ 模型（`verification/tla/draftsession/DraftSession.tla` 与 `verification/tla/processspawn/ProcessSpawn.tla`），严禁将编辑器状态空间并入 L2 `SpaceActor` / `EventJournalActor` 联合验证；L1 `internal/domain` 保持 100% `hookspurity` 纯度（零反射、零 `time.Now()`，双时态截断点由调用方显式注入）；全仓坚持 `CGO_ENABLED=0` 与零 `sofa` 耦合。

---

## 2. 十四个新增优先 CI 反例（`CE-09`..`CE-22`）与验收映射

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-09`** | 主体/语言/顺序不变性与防越权导入 | 删实体提及、换日文标题、调换原语段落顺序后定义身份/规则摘要/带看结果不变；篡改离线 Front Matter ID 拒绝写穿另一词条 | `059`, `060`, `062`, `085` |
| **`CE-10`** | 代班带看与歧义签约挂起 | 签约销售与代班带看人不同但 `#match:customer,property` 与归属一致时正常推进；301 带看不得推进 302；两笔签约均匹配且无唯一归属时挂起保留候选 | `052`, `055`, `061`, `085` |
| **`CE-11`** | 守卫规则升级零漂移 | 仅升级外置目录级 `RuleDef` 守卫版本并保持历史证据不变：旧实例按原 `SemanticManifest` 回放不变，新版本呈现差异并定位变更规则 | `054`, `057`, `060`, `061`, `085` |
| **`CE-12`** | 五态争议防穿透与 16 组合竞争未知 | 存在反证的 `CONTESTED` 完成声明不得穿透守卫；两条竞争迁移中“一成立 + 一未知/争议”（含外置 Mangle 未命中无覆盖证明）必须挂起，绝不误放行 | `055`, `061`, `085` |
| **`CE-13`** | 双时态乱序收敛与缺失覆盖证明 | 打乱预约/带看/更正到达顺序后最终状态一致；14:35 按 14:35 vs 14:40 vs 次日更正回看结论精确区分；撤回唯一支持不伪证未发生；72h 未跟进须检验覆盖证明 | `056`, `058`, `061`, `083`, `085` |
| **`CE-14`** | 百万同类实体两跳防高扇出 | 创建大规模同类 Person（基准测试验证读取行数 `O(1)` 级而非全量），从单人出发 2 跳能推导类型与父类型，绝不扫描/加载其余无关同类实体 | `053`, `058`, `061`, `084`, `085` |
| **`CE-15`** | 私有草稿委托凭据三重交集与零泄漏 | 无绑定凭据的独立 Agent 被拒；单草稿委托经 `list`/WS/`HasUserDraft`/`DELETE` 无法探测或操作其他草稿；越过 `AgentCeiling` 或凭据范围一律拒绝；`owner_user_id` 不变且独立保留编辑者与 `delegation_id` | `063`, `065`, `068`, `083`, `085` |
| **`CE-16`** | 双版本 CAS 防抢写与提案快照冻结 | 用户确认草稿 v12 瞬间被 Agent 抢写 v13 -> 发布返回 `409 STALE_DRAFT_REVISION`；发布成功后继续编辑草稿不改变待审提案正文 | `065`, `066`, `068`, `069`, `085` |
| **`CE-17`** | 原语补丁四条件门禁（Lost Update/ABA/围栏） | 人类增改目标原语、删后重建同原文、历史裁剪缺失、或将原语套入 Markdown 代码围栏 -> 旧补丁一律被拒要求重读；改无关引言则自动无冲突合并 | `064`, `068`, `070`, `085` |
| **`CE-18`** | 丢回执防重放与 `focus_ref` 切页防改错 | 浏览器提交成功但 ACK 丢失且历史被裁剪 -> `410 HISTORY_PRUNED` 先核实幂等回执/三方合并绝不重复插入；用户读完焦点后切选其他迁移，Agent 仍按冻结 `focus_ref` 校验目标 | `064`, `066`, `068`, `069`, `070`, `085` |
| **`CE-19`** | 统一 URI 改名/跨区/`opaque:`/无头 MCP | 改名迁目录后旧 `display_uri` 仍解析命中；跨工作区同名 ID 绝不串库；无权关联按 `opaque:` 脱敏不可由规范 URI 还原；浏览器关闭时受托 Agent 不传 `focus_ref` 仍可安全打补丁 | `068`, `072`, `073`, `074`, `075`, `085` |
| **`CE-20`** | 自动建单并发去重与崩溃恢复 | 两条不同事件并发命中同一 `#key` 只产生 1 个活跃实例；登记前后崩溃重启按确定性操作 ID 幂等激活不重复；实例终态后重投旧事件不建 `P2`，新事件可开启下一轮 | `078`, `079`, `082`, `085` |
| **`CE-21`** | 301->302 更正保留报价与缺预约不补造 | 带看缺少预约依据时不补造预约历史；301 更正为 302 后保留人工报价与议价并重算取消“301 已带看”，`SpawnBasisStatus` 标为待核实暂停推进 | `077`, `081`, `083`, `085` |
| **`CE-22`** | 审批漂移重验、严格模式零建单与 Agent 红线 | PR 审批期间目标从新建 `P1` 漂移为推进 `P2` 强制重新预览；严格模式导入后全量重算零建单；受托 Agent 无原始 `Observation` 不可伪装亲历自述 | `080`, `082`, `084`, `085` |

---

## 3. 五波次 34 切片依赖图与 SWU 审计表（每片实测 `SWU <= 11`）

```mermaid
flowchart LR
    subgraph WaveA["Wave A: 本体与过程领域核 + L2 单 Actor 扩展 (052-058)"]
        S052["052: ObjectKind/类型层级/role3"] --> S053["053: 写读两阶段邻接与范围隔离"]
        S053 --> S054["054: 事件消歧/part_of/SemanticManifest"]
        S054 --> S055["055: 五态裁决/InputCoverage/16组合"]
        S055 --> S056["056: 双时态回放与完整CoverageProof"]
        S054 --> S057["057: L2 SpaceCatalogActor 清单扩展"]
        S056 --> S058["058: L2 SpaceActor 双时态与依赖查询"]
    end
    subgraph WaveB["Wave B: 扩展原语/发布与读侧协调/CLI (059-062)"]
        S059["059: 扩展行内原语/脱敏/四轴防呆"] --> S060["060: 过程发布Manifest与升级差分API"]
        S060 --> S061["061: 读侧两阶段防扇出与回放API"]
        S061 --> S062["062: CLI 过程校验/回放/差分/FrontMatter"]
    end
    subgraph WaveC["Wave C: 委托草稿/协同内核与 L3 TLA+ (063-066)"]
        S063["063: 个人委托凭据与三重交集门禁"] --> S064["064: 三生命周期存储/UTF16定序/四条件补丁"]
        S064 --> S065["065: 草稿协同API/DELETE/双CAS/WS/CLI"]
        S064 --> S066["066: L3 DraftSession 独立TLA+验证"]
    end
    subgraph WaveD["Wave D: MCP 控制面与 WebUI 协同胶囊 (067-071)"]
        S067["067: MCP核心/v2+WaveB透传/listen适配"] --> S068["068: MCP草稿五工具/focus_ref/无头模式"]
        S069["069: WebUI CodeMirror6协同与410恢复"] --> S070["070: WebUI 实时渲染与原语胶囊(Live Preview)"]
        S070 --> S071["071: 只读状态机SVG/四轴诊断/Awareness"]
        S068 --> S071
    end
    subgraph WaveE["Wave E: 统一 URI、自动建单、WebUI v3.0 闭环与 E2E 收官 (072-085)"]
        S072["072: 工作区ID/obj:128b/RFC3986解析器"] --> S073["073: collab 存量ID与Markdown往返"]
        S072 --> S074["074: URI鉴权/opaque防推理/JSON-LD"]
        S073 --> S075["075: REST/CLI/MCP/WebUI四端URI接入"]
        S074 --> S075
        S073 --> S076["076: [[spawn]]独立原语与静态防呆"]
        S076 --> S077["077: 五态允许守卫与候选消歧"]
        S077 --> S078["078: SpaceActor 业务键预留与触发回执"]
        S078 --> S079["079: 跨Actor分步Saga与崩溃恢复"]
        S079 --> S080["080: 严格模式/PR漂移重验/Agent红线"]
        S080 --> S081["081: 撤回更正三态分离与只读回放"]
        S081 --> S082["082: L3 ProcessSpawn 独立TLA+验证"]
        S075 --> S083["083: WebUI +新建/委托凭据/双时态回放"]
        S081 --> S083
        S083 --> S084["084: WebUI 图谱v3/漂移审批/目录筛选"]
        S080 --> S084
        S082 --> S085["085: Stage 7 十四大CI反例与全栈E2E收官"]
        S084 --> S085
    end
    S057 --> S060
    S058 --> S061
    S059 --> S064
    S061 --> S067
    S063 --> S067
    S065 --> S068
    S065 --> S069
    S059 --> S070
    S052 --> S072
    S072 --> S068
    S059 --> S073
    S060 --> S074
    S063 --> S074
    S067 --> S075
    S070 --> S075
    S070 --> S076
    S055 --> S077
    S058 --> S078
    S060 --> S079
    S063 --> S080
    S056 --> S081
    S066 --> S082
    S062 --> S085
    S071 --> S085
```

| 波次 | 分片 | C | B | L | S | G | SWU | 等级 | 实测存量 LOC 依据与核心验收闭环 |
| :---: | :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **A** | **`052`** | 3 | 1 | 1 | 2 | 0 | **7** | S | `visibility.go`(944)；`EntityMeta.ObjectKind`、`instance_of`/`subtype_of`/`is_a` 与 `role/3` 通用校验 |
| **A** | **`053`** | 2 | 2 | 3 | 2 | 0 | **9** | M | `adjacency.go`(692)+`scope_collector.go`(2411)=3103；写读两阶段隔离防超级枢纽 2-hop 扇出 |
| **A** | **`054`** | 3 | 2 | 0 | 2 | 0 | **7** | S | `ontology.go`(120)；Event 消歧（`SAME_AS`/`DISTINCT_FROM`）、`part_of` 防环与不可变 `SemanticManifest` |
| **A** | **`055`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `evaluator.go`(891)；`confirmed_*` 五态裁决、最小 `InputCoverage`、显式 `#match:`、16 组合与外置 Mangle 保守 `UNKNOWN` |
| **A** | **`056`** | 3 | 2 | 0 | 3 | 0 | **8** | S | `replay.go`(93)；双时态（`effective_at`/`known_at`）过滤重算、可验证快照与完整 `CoverageProof` |
| **A** | **`057`** | 2 | 2 | 1 | 2 | 0 | **7** | S | `catalog/domain/logic.go`(540)；单 Actor：`SpaceCatalogActor` 注册 `ObjectKind`、不可变 `SemanticManifest` 与快照登记 |
| **A** | **`058`** | 2 | 2 | 1 | 2 | 0 | **7** | S | `space/domain/logic.go`(894)；单 Actor：`SpaceActor` 双时态元数据持久化与 `QuerySchemaDependencies` 有界分页 |
| **B** | **`059`** | 3 | 1 | 3 | 3 | 0 | **10** | M | `grammar.go`(1307)+`redact.go`(466)=1773；扩展行内原语 EBNF（含 `*terminal`/`#match`）、全量脱敏回填与四轴静态防呆 |
| **B** | **`060`** | 3 | 2 | 1 | 2 | 0 | **8** | S | `wiki_sync.go`(1124)+`server.go`(213)=1337；过程发布冻结 `SemanticManifest`、`/validate` 与 `/diff-upgrade` 语义差分 API |
| **B** | **`061`** | 2 | 2 | 3 | 2 | 0 | **9** | M | `eval_coordinator.go`(2822)；读侧两阶段防高扇出协调器与 `POST /api/v1/processes/{id}/replay` 双时态回放 API |
| **B** | **`062`** | 3 | 2 | 1 | 2 | 0 | **8** | S | `wiki_cmd.go`(294)+`entity_cmd.go`(218)+`client.go`(413)=925；CLI 过程校验/回放/差分与离线 Front Matter 强绑定 |
| **C** | **`063`** | 3 | 2 | 0 | 3 | 0 | **8** | S | `auth.go`(65)；服务端 `AuthContext`、个人绑定可验证委托凭据与私有草稿三重权限交集统一门禁 |
| **C** | **`064`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `store.go`(934)；SQLite 三类生命周期存储、UTF-16 线性定序、四条件原语补丁与 `replace_hunk` 门禁 |
| **C** | **`065`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `handlers_wiki.go`(1192)+`event_hub.go`(288)=1480；草稿协同 API（含 `DELETE`）、双 CAS 发布、瞬态 WS 与独立 `draft_collab_cmd.go` |
| **C** | **`066`** | 2 | 1 | 0 | 3 | 2 | **8** | S | `verify-tla.go`(≈220)；独立 `verification/tla/draftsession/DraftSession.tla` 与 TLC 并发/丢回执/裁剪恢复证明 |
| **D** | **`067`** | 3 | 3 | 0 | 2 | 0 | **8** | S | 全新包；`internal/mcpserver` + `erya mcp stdio`、Stage 6 v2 & Stage 7 Wave B 1:1 透传、SEP-3415 与 `subscriptions/listen` |
| **D** | **`068`** | 3 | 2 | 0 | 2 | 0 | **7** | S | `event_hub.go`(288)；内存态 `AwarenessHub`（`focus_ref` 错误码完备）、MCP 草稿五工具闭环与资源订阅桥接 |
| **D** | **`069`** | 3 | 2 | 3 | 3 | 0 | **11** | M/L | `WikiEditorPane.vue`(实测 4782 LOC，仅薄插槽替换)；CodeMirror 6 `@codemirror/collab`（UTF-16/IME/独立 Undo）与 `410` 三方恢复 |
| **D** | **`070`** | 3 | 2 | 0 | 3 | 0 | **8** | S | 纯新增 CM6 装饰扩展；编辑态实时 Markdown 渲染（Live Preview）、11+1 类原语交互胶囊（代码围栏豁免）与一键源码切换 |
| **D** | **`071`** | 3 | 2 | 3 | 2 | 0 | **10** | M | `WikiEditorPane.vue`(实测 4782 LOC，仅薄挂载)；只读状态机实时 SVG、四轴诊断条、只读检查器与胶囊/状态机双向 Awareness（零 Agent UI） |
| **E** | **`072`** | 3 | 1 | 0 | 3 | 0 | **7** | S | 纯新增 `uri.go` 与 `testdata/uri_vectors.json`；不可变 `workspace_id`、`obj:<128bit>` 与 RFC 3986/WHATWG 严格解析器 |
| **E** | **`073`** | 2 | 1 | 1 | 3 | 0 | **7** | S | `grammar.go`(1307)；存量 `person:wang`/`org:mall/lease` 与 `obj:<128bit>` 往返兼容及 `~` 禁入约束 |
| **E** | **`074`** | 3 | 2 | 1 | 3 | 0 | **9** | M | 纯新增 `uri_resolver.go`/`jsonld_export.go`；全集合鉴权、`opaque:` 防关联推理与 JSON-LD 1.1 `@id` 导出 |
| **E** | **`075`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `handlers_wiki.go`(1192)+独立 CLI/MCP/WebUI；四端 `canonical_uri`/`display_uri` 接入与共享测试向量对齐 |
| **E** | **`076`** | 3 | 1 | 1 | 3 | 0 | **8** | S | `grammar.go`(1307)+`spawn_spec.go`；独立 `[[spawn:...]]` 原语、静态防循环依赖校验与跨包归属双字段预留 |
| **E** | **`077`** | 3 | 2 | 0 | 3 | 0 | **8** | S | 纯新增 `spawn_evaluator.go`；严格五态允许守卫、范围不完整拦截、多目标消歧与首迁分离求值 |
| **E** | **`078`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `space/domain/logic.go`(894)；单 Actor 活跃业务键唯一预留与事件触发幂等回执（防终态后旧事件重试建 P2） |
| **E** | **`079`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `wiki_sync.go`(1124)+`spawn_saga.go`；沿用 `041` 跨 Actor 四步确定性注册激活与崩溃意图恢复 |
| **E** | **`080`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `governance.go`(1200)+`spawn_governance.go`；三方合取严格模式、PR 漂移重验与人类自述 vs Agent 原始证据红线 |
| **E** | **`081`** | 3 | 2 | 0 | 3 | 0 | **8** | S | `replay.go`(93)+`spawn_reconcile.go`；301->302 更正保留人工报价、三态分离与双时态只读回放零副作用 |
| **E** | **`082`** | 2 | 1 | 0 | 3 | 2 | **8** | S | 纯新增 `verification/tla/processspawn/`；独立 L3 `ProcessSpawn.tla` 与四大并发/崩溃/回执安全不变式 TLC 证明 |
| **E** | **`083`** | 3 | 2 | 1 | 3 | 0 | **9** | M | 独立 Vue 组件；全局 `+ 新建词条` 5 类 `ObjectKind` 动态弹窗、顶栏 `🔑 委托凭据` 抽屉与过程实例双时态回放条（对齐 `s7-01`/`s7-05`） |
| **E** | **`084`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `GraphCanvas.vue`(667)+`ReviewInboxView.vue`(368)+薄挂载；`new-03` 5 类 UML/闪电图元（零交叉全直线）、`new-02` `409` 漂移审批、`new-04` 筛选与自动建单开关 |
| **E** | **`085`** | 2 | 3 | 0 | 3 | 2 | **10** | M | 全新测试套件；Stage 7 十四大 CI 反例（`CE-09`..`CE-22`）、大规模高扇出读取行数基准与跨进程全栈 E2E 收官 |
