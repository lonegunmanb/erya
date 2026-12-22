# 阶段六（Stage 6）开发总纲：v2 五维正交长期记忆、全端一致协作底座与内嵌 WebUI（`032`–`051`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 6 严格落实 [docs/architecture-contract.md](../architecture-contract.md) **§5（v2 Target）** 与已完成 Google Stitch 审批的视觉交互规格 [docs/design/webui/DESIGN.md](../design/webui/DESIGN.md)（v2.0）+ `new-01`..`new-04`。
> **门禁授权声明**：Google Stitch 设计评审已正式通过并批准立项——本总纲下的 **Wave B（`040`–`045`）** 与 **Wave C（`046`–`051`）** 即为对 `docs/design/webui/` 中原“Stage 7+ 前置契约”与 `web/` 创建门禁的正式授权与实施契约（无需等待额外解锁）。
>
> 本阶段按 **3 大波次、20 个绞杀者渐进微切片（`032`–`051`，每片严格 `SWU <= 10`，绝不把 TLA+ 与 Server/CLI 混装！）** 推进：
> - **Wave A（`032`–`039`）**：v2 五维正交核心底座重构（L1 -> L2 + 独立单链 `peer_link_spec.go` TLA+ -> L3-1 读侧协调器与 10 个 REST 端点 -> L3-2 CLI -> v1 彻底退役与 8 大 CI 反例验收）；
> - **Wave B（`040`–`045`）**：全端一致的协作/媒体/归档底座（`040` 纯 `internal/collab` 四原语 EBNF 解析/脱敏/SQLite、`041` Wiki REST/确定性跨 Actor Saga/水合响应/CLI、`042` PR 批注与 `/api/v1/inbox`、`043` 鉴权 Blob `Range` + 浏览器只读会话 Cookie + `/api/v1/ws` 防 CSWSH、`044` L1/L2 软归档与 `peer_link_spec.go` 不可复活 TLA+ 证明、`045` L3 归档跨 Actor 编排/搜索过滤/CLI），**每项能力均同步交付 REST API + `erya` CLI**；
> - **Wave C（`046`–`051`）**：Vue 3 + TypeScript + Vite 内嵌 WebUI（`web/` -> `//go:embed` 进唯一二进制 `cmd/erya`），1:1 实现 `DESIGN.md` 深海夜航蓝战术 HUD 与 `new-01`..`new-04` 四大工作区及全端 E2E 收官验收。
>
> **铁律**：任意单个切片完成后，全仓库必须 100% 编译通过并通过 **`go run ./scripts/check-go-quality.go`**（Wave C 切片同步通过 `cd web && npm run typecheck && npm run test && npm run build`）。

---

## 1. 五维正交红线、四端一致性契约与保命铁律

1. **五维正交铁律（严禁任意维度串扰）**：
   - **真实关系决定距离**（本地有效关系与获批跨目录关系均计 `1` 跳，**目录重排不改变等价查询结论**）；
   - **目录负责治理**（归属、包可见性、Owner 审批与 `AgentMode`，不再定义拓扑距离）；
   - **权限决定可见性**（`目录读权限（含 VaultFence 与 AgentCeiling） ∩ 有效包可见性`）；
   - **推理范围决定注意力**（显式区分 `ROOTS` 与 `DIRECTORY` 模式；`imports` 显式导入唯一、不自动继承祖先规则；未导入邻居绝不带入规则；边界事实绝不偷带第 `N+1` 跳）；
   - **计算预算决定 `erya` 自算还是交由 `nib`**（I/O 层分页限流 + 控制面 5 秒端到端上限；严格区分 `COMPLETE`、`INCOMPLETE_BUDGET_EXCEEDED` 与 `DELEGATED_TO_NIB` 三态）。
2. **四端（REST API / `erya` CLI / WebUI / 未来 MCP）100% 一致性契约**：
   - 全部新增能力（`PUT /api/v1/entities/{id}/settings`、`409 PREDICATE_CONFLICT` 结构化 `APIError.Details`、`POST /api/v1/eval/revalidate`、`BotRollbackReq.DryRun`、Wiki 正文/提案/草稿/批注/收件箱、鉴权 Blob、软归档与防孤儿回收站）均以 **REST API 为单一事实源**，在 Stage 6 内同步交付 **`erya` CLI** 与 **WebUI**，使后续 MCP Server 可直接 1:1 透传零分叉。
3. **三元身份解耦与搬家零孤儿**：稳定 `EntityID`、当前治理目录 `OwnerSpacePath` 与不可变证据来源（`OriginSpacePath` + `ClaimID` + 命名空间 `RootObsID`）彻底分离；`WikiDocument` 与 `UserDraft` 以稳定 `entity_id` 为主键，`GET /api/v1/search` 同步按 `CanCallerReadObject` 与 `Archived` 实时裁剪，确保搬家/归档零孤儿、零搜索泄漏（`CE-03`）。
4. **双极性联合证据与权限非撤回原则**：跨目录与导入事实同时保留正向支持根与负向反证根，五态语义跨目录 100% 成立；因权限收紧而不可见**绝不可伪报为 `WITHDRAWN`**。
5. **严格双边治理、防自批、零 CSWSH 与服务端主导门禁**：
   - `PeerLink` 区分提议与源端审批（`PENDING_SOURCE` -> `PENDING_TARGET` -> `ACTIVE`），记录 `ProposedByPrincipal` 与 `LastModifiedBy`；审批绑定 `(LinkID, Side, ExpectedVersion)`；
   - **禁自批边界**：人类提交者严禁自批自己的 Space PR、Wiki 提案或 `PENDING_SOURCE`；单管理员合法持有双边 `PermGovern` 时允许确认 `PENDING_TARGET`，人类委托人允许审阅其 `[Bot]` Agent 的 `REVIEW_REQUIRED` PR；
   - **浏览器只读会话 Cookie（`043`）**：`POST /api/v1/auth/session` 签发 `HttpOnly; SameSite=Strict` Cookie **仅限只读 `GET /api/v1/ws`（强制同源 `Origin` 校验，彻底删除 `InsecureSkipVerify: true`！）与 `GET /api/v1/blobs/{blobID}` `Range` 播放使用**；所有写操作强制 Header 鉴权（零 CSRF、零 URL Token 泄漏）；
   - v2 写门禁由服务端 `server.Options.EnableV2WriteGate` 控制（`039` 后常开）。
6. **TLA+ 防单态运行时碰撞 & 有界写入差分**：
   - 单链 Peering 与归档不可复活协议在独立契约 `contracts/actors/peerlink/peer_link_spec.go` 中经 `specgen` + TLC 穷举证明，生产单态 `SpaceCatalogActor("global")` 保持走通用 `CmdCommitted`/`CmdRejected`（杜绝 `ErrBranchContractViolation` HTTP 500！）；
   - 跨目录求值走 `eval_coordinator.go` + `BoundedGraphReader`；`SpaceActor` 普通写入走有界本地差分（超预算仍可靠落账并置 `NeedsReeval: true` 发射 `erya.space.fact_committed_reeval_pending`）。
7. **静态质量与范围边界**：
   - `.golangci.yml` 强制 `gosec`、`rowserrcheck`、`sqlclosecheck`、`bodyclose`、`noctx`、`funlen <= 80`、`gocognit <= 30`、`depguard: no_cgo`，加 `tools/hookspurity` 与 `deadcode -test`；
   - Stage 6 **严禁触碰** MCP Server（`internal/mcpserver`）、`EventJournalActor` 与除 `039` 唯一例外（`tools/specgen/compose.go` + `compose_test.go` 3 通道清单）外的 L0 工具链。

---

## 2. 八大优先 CI 反例与全端验收映射

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-01`** | 目录重排不变性 | `Jordan -> 账户 -> 事务所` 分放 1/2/3 个目录：`ROOTS` 1 跳仅达账户、2 跳达事务所，移动前后结论/证据根等价，写入仅用显式 `Imports` | `034`, `035`, `037`, `039` |
| **`CE-02`** | 边界与导入纪律 | 根无可见邻居、同目录大量无关事实；仅导规则时 0 跳零加载无关事实；显式导数据有记录且不隐式扩大 BFS 起点 | `032`, `034`, `037`, `039` |
| **`CE-03`** | 移动、撤回与隐私回收 | 搬家后命中原属性与 Wiki 正文；撤回旧来源 Claim 失去依据；移入私密/`VaultFence` 目录后旧索引/证明/搜索/历史 Wiki 均不可读出 | `033`, `034`, `037`, `039`, `040`, `041`, `045` |
| **`CE-04`** | 跨目录反证与同根去重 | A 支持 P、B 反驳 P -> `CONTESTED`；撤回 B -> `SUPPORTED`；A 同时经 `imports` 与 BFS 进入仅计 1 个独立根 | `035`, `037`, `039` |
| **`CE-05`** | 预算截断与否定安全 | 唯一反证在预算上限之外 -> `INCOMPLETE_BUDGET_EXCEEDED`（`Publishable=false`，CLI 退出码 `6`，UI 醒目警示），绝不认定 P 或“无冲突” | `034`, `035`, `037`, `038`, `039`, `047` |
| **`CE-06`** | 异步晚到重验（`nib`） | `nib` 旧快照期间新增反证边或收紧权限 -> `/eval/revalidate` 拒绝过期结论，无权者拿不到旧数据，UI 经 WS 触发重验 | `035`, `037`, `038`, `039`, `047`, `050` |
| **`CE-07`** | 审批重放与越权跳过 | 修改语义后迟到旧版本批准返回 `409 STALE_LINK_VERSION`；源端非 Owner 不能借 `auto_accept_links` 跳过 `PENDING_SOURCE`；禁自批 PR/提案/`PENDING_SOURCE` | `033`, `036`, `037`, `039`, `041`, `049` |
| **`CE-08`** | 实际成本与写入韧性 | 记录读取行数、载荷字节、Actor 占用与端到端耗时；无关目录增长不引发整目录复制；写差分超预算仍可落账并提示 `NeedsReeval` | `036`, `037`, `039`, `048` |

---

## 3. 三波次 20 切片依赖图与 SWU 审计表（每片严格 `SWU <= 10`）

```mermaid
flowchart LR
    subgraph WaveA["Wave A: v2 五维核心底座 (032-039)"]
        S032["032: 包可见性与谓词冲突"] --> S033["033: Peering/搬家/设置/强制PR"]
        S033 --> S034["034: 关系计距/有界读/方案B预览"]
        S034 --> S035["035: 双极性求值/三态/nib重验"]
        S035 --> S036["036: L2 Actor/单链TLA+/写差分"]
        S036 --> S037["037: 读侧协调器与10个REST端点"]
        S037 --> S038["038: erya CLI v2命令切换"]
        S038 --> S039["039: v1退役/极简TLA+/8大反例"]
    end
    subgraph WaveB["Wave B: 协作/媒体/归档底座 (040-045)"]
        S040["040: 纯collab EBNF/脱敏/SQLite"] --> S041["041: Wiki REST/Saga/水合/CLI"]
        S041 --> S042["042: PR批注与/api/v1/inbox"]
        S043["043: 鉴权Blob Range+只读Session"]
        S044["044: L1/L2软归档+TLA+不可复活"] --> S045["045: L3归档编排/搜索过滤/CLI"]
    end
    subgraph WaveC["Wave C: Embedded WebUI (046-051)"]
        S046["046: Vue3骨架/HUD/会话/⌘K/WS/embed"] --> S047["047: new-01上(阅读/TOC/播放/历史)"]
        S047 --> S048["048: new-01下(Markdown编辑/批注)"]
        S048 --> S049["049: new-02 统一审查与共享设置"]
        S047 --> S050["050: new-03 方案B渐进探索图谱"]
        S049 --> S051["051: new-04 目录控制台/回收站与E2E"]
        S050 --> S051
    end
    S039 --> S040
    S039 --> S043
    S039 --> S044
    S042 --> S046
    S043 --> S046
    S045 --> S046
```

| 波次 | 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **A** | **`032`** | 3 | 3 | 0 | 3 | 0 | **9** | M | 包可见性矩阵、`ImportMode`、显式导入唯一原则、`PredicateConflictError` 与 AST 别名重写 |
| **A** | **`033`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `PENDING_SOURCE`/版绑/证绑/`LastModifiedBy` 禁自批 Peering、`MoveEntity`/`UpdateEntitySettings`、`TargetEntityIDs`/`DryRun` 与 `ApplySpaceMutationV2` |
| **A** | **`034`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `ROOTS`/`DIRECTORY` 关系计距、`BoundedGraphReader` SPI、`EvalBudget`/`SnapshotManifest` 与方案 B 全图元 `opaque:<link_id>` 预览 |
| **A** | **`035`** | 3 | 3 | 1 | 3 | 0 | **10** | M | 双极性 `UnionFact` 跨目录五态求值、三态结果（`COMPLETE`/`INCOMPLETE_BUDGET_EXCEEDED`/`DELEGATED_TO_NIB`）与 `nib` 晚到重验 |
| **A** | **`036`** | 2 | 3 | 1 | 3 | 1 | **10** | M | `SpaceCatalogActor` 8 命令 + 独立单链 `peer_link_spec.go` TLA+ 证明、`SpaceActor` 有界写差分与分页 `QueryEntitySlice`/`QueryRevisions`/`QueryActiveClaims` |
| **A** | **`037`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `eval_coordinator.go`（5s 预算）、`CollectImportedOntologies`、搬家搜索隐私过滤、`EnableV2WriteGate` 与 10 个 v2 REST 路由 + `APIError.Details` |
| **A** | **`038`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `erya eval`（含 `revalidate` & `ExitIncomplete=6`）、`link`、`entity move/settings`、`space imports --alias`、`rollback-bot --dry-run` 并下线 `symlink`/`hoist` |
| **A** | **`039`** | 2 | 3 | 1 | 2 | 1 | **9** | M | `CE-01`..`CE-08` 与成本基准验收 -> 原子退役全仓 v1 死代码（含 `compose.go` 3 通道授权例外）与极简 TLA+ 终证 |
| **B** | **`040`** | 3 | 2 | 1 | 3 | 0 | **9** | M | 纯 `internal/collab`：冻结四原语 EBNF 解析器（CommonMark 围栏）、全量脱敏表、后脱敏 TOC、`entity_id` 主键 SQLite 与跨层测试语料 |
| **B** | **`041`** | 3 | 3 | 1 | 3 | 0 | **10** | M | Wiki REST + 确定性三阶段跨 Actor Saga（幂等 ID、防混淆 `retract_links`、`!rel` 局部负声明、`403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN`）、水合响应与 `erya wiki/draft` CLI |
| **B** | **`042`** | 3 | 3 | 0 | 3 | 0 | **9** | M | PR 行内批注线程与有界 `GET /api/v1/inbox` 4 类待审聚合（含脱敏 `pending_ledger_adds`/`retract_links`）+ `erya space pending comment` / `erya inbox` CLI |
| **B** | **`043`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `os.OpenRoot` 流式 Blob Gateway（真实 OOXML/MP4/WebM 魔数 + `Range`）、`Observation` 媒体字段（`http/https` 白名单）+ 浏览器只读会话 Cookie & `/api/v1/ws` 防 CSWSH + CLI |
| **B** | **`044`** | 3 | 2 | 1 | 2 | 1 | **9** | M | L1 软归档/防孤儿恢复领域核（双边/全祖先 `PermGovern`、`PATH_CONFLICT`、`ArchiveTombstoneID`）+ L2 `SpaceCatalogActor` + `peer_link_spec.go` 不可复活 TLA+ 证明 |
| **B** | **`045`** | 3 | 3 | 1 | 3 | 0 | **10** | M | L3-1 归档跨 Actor 幂等 `tb-archive-*` 墓碑同步（绝不误复活人工撤回）、搜索排除归档实体、有界 `kind=CLAIM` + `erya` 归档 CLI |
| **C** | **`046`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `web/` Vue 3 + TS + Vite 骨架、`DESIGN.md` HUD、只读会话登录、`⌘K`、`/api/v1/ws` 抽屉与 `go:embed`（`NotFound`/`MethodNotAllowed` 守卫 `/api` + `.gitignore`） |
| **C** | **`047`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `new-01`（上）：`markdown-it(html:false)` + VNode 渲染（共享语料）、后脱敏 TOC、单目录 as-of 锁推演、三态 eval + WS 重验、三合一检视、音视频 `Range` 播放与历史 Diff |
| **C** | **`048`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `new-01`（下）：三栏原生 Markdown 全文修订编辑器、`@+Tab` 纯文本插入（零提前写账本）、部分可见编辑保护、显式删关系确认、PR 批注与降权草稿拯救 |
| **C** | **`049`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `new-02`：全局/范围收件箱（回挂 `new-01`、显式渲染 `pending_ledger_adds`/`retract_links`）、主谓宾版本绑定审批、`dry_run` Bot 回退与共享 `SpaceSettingsPanel` |
| **C** | **`050`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `new-03`：方案 B 渐进探索关联图谱（≤6 边、单实体 `◇`、`◉` 依据、可关闭说明条、拖拽角度重排、`+` 展开既有节点 0.00px 冻结） |
| **C** | **`051`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `new-04`：类文件管理器目录控制台（多选/剪切粘贴/拖拽搬家、分页声明与权限、共享设置、左下角防孤儿回收站）与 Stage 6 全端 E2E 集成验收 |
