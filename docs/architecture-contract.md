# `erya` 分布式架构、空间治理、形式化验证与统一控制面契约（Frozen Draft）

本文档固化经 `/grill-me` 逐项确认的 `erya`（《尔雅》——动态本体词典、可溯源证据百科与低功耗推理服务）总体架构，涵盖：**四层独立技术栈（零 `sofa` 耦合）、树状空间与软链接/上提/快速关系图预览模型、维基百科式协作治理（目录三档 `AgentMode`、双主体层级权限、修订历史与故障 Agent 批量回退、混合全局检索插件）、三大 Dapr Actor 与 Go-AST-to-Go/TLA+ 双端形式化管线，以及统一控制面与认知事件订阅契约**。

---

## 1. 独立定位与四层架构总览（零 `sofa` 耦合）

`erya` 本身**无内置智能体（零运行时 LLM 调用、纯确定性状态机）**，也不依赖 `sofa` / `nib` 的工作流控制面。外部采集器、`nerv`、`Cortex`、业务 Agent 与人类用户通过 `erya` 专属控制面协作维护知识。

```mermaid
flowchart TB
    subgraph Callers["人类 User 与外部智能体 Agent Identity"]
        CLI["erya CLI (cmd/erya)<br/>空间/证据/回退操控 + erya events watch (NDJSON)"]
        NERV["nerv 感知控制面<br/>订阅 erya 认知事件流作为 Signal"]
        MCP_AG["外部 Agent / IDE<br/>Streamable HTTP /mcp + erya mcp stdio + SEP-3415"]
        WEB["erya WebUI (web/, 最后实施)<br/>经 Google Stitch 设计定稿后开发"]
    end

    subgraph L3["L3: erya 专属控制面与旁路检索宿主层"]
        REST_WS["REST + WebSocket API (/api/v1/... + /api/v1/ws)<br/>双主体鉴权 {ActorIdentity, OnBehalfOfUser} + 防回填缓存"]
        EVT_API["原生游标事件订阅 (/api/v1/events/poll & /stream)<br/>支持 --space 目录前缀与事件过滤"]
        SEARCH["SearchProjection 旁路只读检索索引 (消费事件流)<br/>单机: SQLite FTS5 | 集群: PG 全文+pgvector 或二合一混合搜索引擎<br/>100% 权限前置静默裁剪"]
        MCP_SRV["MCP Server (/mcp + SEP-3415 Events + Standard Webhooks)"]
    end

    subgraph L2["L2: erya 专属短回合 Dapr Actor 层 (TLA+ 模型先行, < 10ms Fast Intake)"]
        CAT_ACT["SpaceCatalogActor('global')<br/>空间目录树 + 目录三档 AgentMode/ACL + 词表/规则晋升<br/>RO/RW 软链接注册表 + 跨空间实体足迹索引 + 上提/拆分协调"]
        SPC_ACT["SpaceActor(space_path)<br/>观测/提及/声明/撤回串行入账 + 待审修订卡 PendingRevision<br/>专案描图纸 @case (含 Inquiry 租约) + 双向邻接图索引<br/>RW 软链接单宿主写穿 + 投影推送 Outbox"]
        JNL_ACT["EventJournalActor('global')<br/>认知与修订事件环形持久化 + 幂等去重 + 单调 cursor / gap 围栏"]
    end

    subgraph L1["L1: 纯确定性认知与空间领域核 (internal/domain, tools/hookspurity 守护)"]
        DOM["动态词表校验 + 2P-Set 撤回树 & Agent 批次批量回退 + CitesObsIDs 独立根折叠<br/>ScopedMention 可逆聚类 + mangle-go v0.7.0 & provenance 五态求值<br/><5ms 实体关联图(超节点折叠)与 LCA 上提评估 + PrincipleCard/双主体权限纯裁决"]
    end

    subgraph L0["L0: 受控 Actor 运行时与双端形式化工具链 (Stage 1)"]
        RT["internal/protocol + internal/actorspec + internal/actorrt + internal/relay + internal/daprhost<br/>CallerPrincipal 信封 + PersistedEnvelope 单键原子保存 + MemHarness / daprd(SQLite/PG)"]
        FORMAL["contracts/actors/*_spec.go -> tools/specgen<br/>同源生成 *_actor.gen.go 与 verification/tla/generated/*.tla (proofs.lock.json)"]
    end

    CLI <--> REST_WS
    CLI <--> EVT_API
    NERV <--> EVT_API
    MCP_AG <--> MCP_SRV
    WEB <--> REST_WS

    REST_WS --> CAT_ACT
    REST_WS --> SPC_ACT
    REST_WS --> SEARCH
    EVT_API <--> JNL_ACT
    MCP_SRV --> REST_WS
    MCP_SRV <--> JNL_ACT

    SPC_ACT -->|"纯内存调用"| DOM
    CAT_ACT -->|"纯内存调用"| DOM
    SPC_ACT -.->|"RelayBus Outbox"| JNL_ACT
    CAT_ACT -.->|"RelayBus Outbox"| JNL_ACT
    JNL_ACT -.->|"游标流投射"| SEARCH

    L2 --> RT
    FORMAL -.->|"编译期生成"| L2
```

---

## 2. 树状空间（Space Tree）、软链接、单向上提与快速关系图预览

`erya` 拒绝无主大泥球：每次写入必须显式携带 `space_path`（90% 日常流由采集通道/Token 静态绑定空间，临时调查由上游 Agent 开辟 `@case` 专案描图纸，治理调整由管理员执行确定性搬迁）。系统初始化时创建干净公共根 `/` 与默认叶空间 `/general`（初期未分类数据一律落叶空间 `/general`）。

### 2.1 不对称继承与单向上提铁律
1. **自上而下继承**：父空间的本体词表、Mangle 规则与 `PrincipleCard` 默认沿目录树向下继承；父空间的**事实**仅在标为**公共基准（Public Baseline）或已上提的共享实体锚点**时，打包为只读版本快照向下透传给子孙空间的本地 Mangle 联合推理。
2. **随时可向上提（Hoist），严禁向下移（Demote）**：
   - 子空间实体可随时上提至任意祖先空间（默认仅上提**实体身份锚点 + 显式勾选的公共基准属性**，不把原空间的私密细节整锅端上去）；因祖先对原空间天然可见，原空间推理链 100% 不断裂。
   - **禁止将父空间公共实体下移至子空间**（防止兄弟子空间引用悬空断链）；作废一律追加 `RETRACT` 墓碑。
3. **零大模型叶空间拆分搬迁（Deterministic Leaf Split / Relocate）**：
   - 当早期混装的叶空间（如 `/general`）拆分为 `/residential` 与 `/commercial` 时，按不可变 `Observation.SourceID`/谓词路由切分账本：**撤回墓碑强制随目标同行**，弱误连跨界边自动剪断，实锤共享实体顺势**上提（Hoist）**至公共父节点，新旧空间各自内存重跑 Mangle 即可零 Token 无损分家。
4. **专案描图纸（`@case-xxx` Overlay）与跨空间挂载（Mount）**：
   - 在业务空间上开辟 `@case-xxx` 可直接透视底图事实，而草稿新词、未核实假设、追问租约与单次特许严格隔离在描图纸内，结案后显式晋升；跨平行部门联合推理通过专案显式挂载（Mount）多个空间的脱敏切片完成。

### 2.2 跨远房节点飞线软链接（`RO` / `RW` Symlink）
为避免两个远房分支（如 `/china/.../pudong` 与 `/overseas/.../singapore`）共享局部概念或单个客户时被迫上提到集团根 `/` 污染全树，支持显式建立 `RO`（只读）或 `RW`（可读写）软链接：
- **拒绝双主副本异步互拷与 Actor 间同步重入**：`RW` 软链接采用 Linux `ln -s` 式**“单一宿主真身（Single Owner）+ L3 直连写穿（Direct Host Write-Through）+ 异步投影推送”**——L3 控制面（REST / CLI / MCP）在解析空间目录快照时识别出 `B` 空间软链接指向真实宿主 `A`，先校验入口门禁后**直接将写请求路由至宿主 `SpaceActor(A)`** 串行入账（携带 `via_symlink = B` 与防过期 `SymlinkEpoch` 围栏），绝不发起 `SpaceActor(B) -> SpaceActor(A)` 的同步 Actor-to-Actor RPC（彻底杜绝双向软链接并发写时的 Dapr 回合锁互锁）；宿主入账后通过 `RelayBus Outbox` 异步推送只读投影快照至 `B`，对外体感双向实时同步，对内单一顺序账本零脑裂。
- **三条护栏**：① **禁套娃与防环**（直指真实宿主，宿主若日后上提自动重定向或消解）；② **双边授权**（须宿主空间批准并受宿主 `PrincipleCard` 脱敏裁剪）；③ **断链即等效撤回**（Unlink 时递增 `SymlinkEpoch` 拒绝在途写穿，订阅方依赖该链接的派生推论自动撤回并列出待复查收据）。

### 2.3 毫秒级实体关联图与空间足迹预览（`< 5ms` What-Links-Here）
供 Agent 快速评估“该不该整理消歧这个实体、该飞软链接还是该上提到哪一层”：
- **双索引加速**：空间内维护双向实体邻接表（覆盖多元关系全部角色与 `POSSIBLY_SAME` 候选边），`SpaceCatalogActor` 维护跨空间实体足迹表 `(entity_id -> [space_path, link_kind, edge_count])`，无需广播扫全树。
- **超级节点自动折叠**：遇到度数超过阈值的中心大节点（如“上海市”“标准小区”）自动折叠为摘要与总度数，阻断 2 跳扇出爆炸。
- **LCA 波及评估与受限空间防探测提示**：自动计算涉及空间的最近公共祖先（LCA）与上提波及兄弟数；**仅当调用方对至少 `1` 个包含该 `entity_id` 的空间拥有读权限时**，若该实体还被调用方无权查看的其他私密空间引用，才隐藏私密空间名称与内容、返回 `restricted_refs: N` 并在越级整理/上提时硬拦截交更高权限裁决；若调用方对包含该实体的**任何**空间均无读权限，一律静默返回 `NOT_FOUND`（零 `restricted_refs` 侧信道泄漏）。

---

## 3. 借鉴维基百科的协作治理、双主体层级权限与全局混合检索

### 3.1 人类 `User` vs 智能体 `Agent Identity` 双主体权限
- 所有请求与修订信封强制携带 `CallerPrincipal{Kind, IdentityID, OnBehalfOfUser}`（区分人类 `User` 与带 `[Bot]` 标记的 `Agent Identity`）。
- **权限交集原则**：空间读/写权限沿目录树向下继承（私密子空间如 `/internal/hr` 可设**断继承隔离栅栏 Vault Fence**）；Agent 代表人类操作时，有效权限取 **`Perm(User) ∩ CapabilityCeiling(Agent)`**。
- **治理权专属人类**：核心原则审批、目录 `AgentMode` 调档、单次越界特许（`ONE_SHOT_GRANT`）、跨受限空间上提与 `RW` 软链接批准，**仅限获授权人类 `User` 执行，严禁任何 Agent 自批自用**。

### 3.2 目录树上的三档 `AgentMode`（默认向下继承，子目录可显式覆盖）

| 目录档位 (`AgentMode`) | `Agent Identity` 行为边界 | 人类 `User` 交互与对齐沉淀 |
| :--- | :--- | :--- |
| **`READ_ONLY`** | 仅允许查询、推理与关系图预览；一切 Agent 写入/合并/撤回硬拒绝 | 仅获授权人类可编辑（如根词典 `/`、法务封存目录） |
| **`REVIEW_REQUIRED`** | 可提交观测/声明/合并/上提/新词，进入**待审修订队列（`PendingRevision`，附波及预览）**，不改正式视图 | 人类审阅并填写**批注（同意/驳回 + 理由）**后才原子转正（批注同步沉淀为结构化对齐反馈记录） |
| **`AUTOPILOT`** | 校验通过立即生效并触发 Mangle 推理与事件流，打 `[Bot]` 修订标 | 平时免打扰；支持随时查阅贡献历史并执行故障 Agent 批量回退 |

> **跨目录双门禁铁律（Two-Gate Rule）**：跨目录上提（`Child -> Ancestor` Hoist）与经 `ViaSpace` 发起的 `RW` 软链接写穿，统一执行两级判定——① **入口门禁（Entry Gate）**：若软链接为 `RO` 或发起源目录 `AgentMode == READ_ONLY`，直接硬拒绝 Agent 发起写穿或上提；② **落账门禁（Commit Gate）**：通过入口门禁后，一律按**目标宿主目录（`HostSpace` / `AncestorSpace`）**的 `AgentMode` 落账（若宿主为 `REVIEW_REQUIRED` 则进入宿主待审队列附 `via_symlink` / `from_space` 来源；若宿主为 `AUTOPILOT` 则直接生效留痕），既杜绝以 `AUTOPILOT` 子目录绕过宿主审批，也避免把待审单卡在无人值守的 `AUTOPILOT` 宿主队列中。

### 3.3 维基式修订历史与故障 Agent 一键批量回退（Bot Rollback）
- 每次变更生成不可篡改的 `Revision`（记录双主体署名、可选 `BatchID`、编辑摘要、原文依据），支持按实体/空间查看历史与任意两版认知 `Diff`，支持按 `User` / `Agent Identity` 查贡献流水与实体/空间监视列表（Watchlist）。
- **一键批量回退（Batch Rollback）**：当某抽取/推理 Agent 发生异常批量误写或误合并时，管理员可按 `(AgentIdentity, BatchID / 时间窗, 可选 space_prefix)` 一键回退——`SpaceCatalogActor` 根据批次空间足迹扇出协调各受影响 `SpaceActor` 幂等追加指向该批次 `AUTOPILOT` 声明/边的 `RETRACT` 墓碑并重算推理（默认跳过已被人类显式批注通过的 `REVIEW_REQUIRED` 修订，除非管理员显式指定 `include_human_approved = true`），无损恢复且全程审计留痕。

### 3.4 旁路只读全局检索插件（`SearchProjection` SPI + 零泄漏裁剪）
- 全局检索不唤醒遍历业务 `SpaceActor`，而是通过 `SearchProjection` SPI 异步消费 `EventJournalActor` 游标事件流构建只读检索视图（涵盖实体/别名消歧页、本体词典、原文摘录全文、修订审计流水）：
  - **单机版**：内置零外部依赖的 **SQLite FTS5**；
  - **集群版演进**：中小集群直接采用 **PostgreSQL 混合检索（`tsvector`/BM25 全文 + `pg_trgm` + `pgvector` 向量 RRF 融合）**，超大规模集群可插拔切换 **OpenSearch / Typesense** 等“全文+向量二合一混合搜索引擎”（向量命中仅作候选线索回查主账本，绝不单独只上纯向量库丢失精确编号与审计过滤能力）。
- **防探测安全红线（含 Vault Fence 差集排除）**：自由关键词全局搜索必须在底层 SQL / 索引布尔过滤中前置注入调用者可读空间集合——即 **`AllowedSpacePrefixes` 减去调用者无权访问的所有断继承隔离栅栏 `DeniedVaultFencePrefixes`**（例如拥有 `/internal` 读权限但无 `/internal/hr` 权限时，必须在底层谓词中显式排除 `/internal/hr` 子树），**对无权访问的空间命中保持 100% 静默零提示**，严防关键词侧信道探测。

---

## 4. 目录打包硬边界、三大 Dapr Actor 与 L3 交付顺序

### 4.1 `cmd/erya` 唯一二进制准则
- **`cmd/` 下只放 `cmd/erya`**：唯一交付给用户的可执行文件（集成 `erya server`、`erya mcp stdio`、`erya events watch` 及全套空间/证据/回退子命令）。
- **开发与形式化工具归入 `tools/`**：`tools/specgen`、`tools/hookspurity`、`tools/tla/tla2tools.jar` 仅在研发与 CI 期通过 `go run ./tools/...` 或 `go test` 调用，绝不进入 `cmd/`。

### 4.2 三大专属 Dapr Actor（全部 `contracts/actors/*_spec.go` TLA+ 模型先行）
1. **`SpaceCatalogActor("global")`**：管理空间目录树、目录 `AgentMode`/ACL 配置、词表/规则跨层晋升、`RO/RW` 软链接双边授权表、跨空间实体足迹索引，以及“实体上提 / 叶空间拆分搬迁”两阶段协调状态机。
2. **`SpaceActor(space_path)`**：管理单空间观测/提及/声明/撤回/批次批量回退串行入账、`REVIEW_REQUIRED` 待审修订队列、专案描图纸（含 `Inquiry` 防过期租约栅栏与 `JudgmentReceipt`）、双向实体邻接索引、`RW` 软链接宿主写穿与投影/事件 `Outbox`。
3. **`EventJournalActor("global")`**：汇总各 Actor `Outbox` 投递的认知与修订变迁事件（携带 `space_path`），维护环形持久化去重队列、单调 `cursor` 与 `JournalEpoch` `gap` 围栏，统一供给 `erya events watch`、原生订阅 API（直通 `nerv` `signal`）、`SearchProjection` 索引器与 MCP SEP-3415。

### 4.3 L3 控制面交付顺序与四端一致性准则
1. **REST + WebSocket API（`internal/server`）**（✅ Stage 4 完工，Stage 6 演进至 v2）
2. **`erya` CLI 先行（`cmd/erya` + `internal/cli`）**（✅ Stage 5 完工，Stage 6 同步演进至 v2 + Wave B 协作/Blob/归档命令）
3. **WebUI（`web/` 内嵌进 `cmd/erya` —— Google Stitch UI 设计门禁已通过！）**：用户已通过 Google Stitch 完成并定稿 [docs/design/webui/DESIGN.md](./design/webui/DESIGN.md)（v2.0）与 `new-01`..`new-04` 四大工作区规格，现排入 **Stage 6 Wave B–C（`040`–`051`）** 与 v2 后端同步闭环交付。
4. **MCP Server + SEP-3415 Events（`internal/mcpserver` + `erya mcp stdio`）**：Stage 6 完工后立即立项，直接 1:1 暴露经 Stage 6 全量验证的 v2 + Wave B REST 契约，保证 **REST API / CLI / WebUI / MCP 四端 100% 语义一致、零分叉**。

---

## 5. 下一代架构演进冻结契约（v2 Target：五维正交的长期记忆与低功耗推理底座）

> **生效时机说明**：本节固化经第二轮 `/grill-me`、Stage 6 开工前架构评审与 Google Stitch WebUI 四大工作区规格交叉核验后的 **v2 目标模型**。Stage 5（`cmd/erya` CLI）已完工合入 `main`，当前 **Stage 6（[docs/stage6/README.md](./stage6/README.md)，切片 `032`–`051`）** 分三波次交付：Wave A（`032`–`039` v2 五维核心重构）、Wave B（`040`–`045` 协作/Blob/浏览器只读会话/归档 API + CLI）与 Wave C（`046`–`051` 内嵌 WebUI `new-01`..`new-04`）。

### 5.1 五维正交原则与核心不变量（支撑数十年持续自主学习）
`erya` 的知识总量可以无限增长，但**每一次思考所加载的知识量与计算成本必须受明确控制**。为此，系统将五个核心维度彻底解耦，确保任意一维的变化绝不意外改变其他维度的语义：

1. **真实关系决定距离（与目录无关）**：实体之间的跳数距离仅由已解析的**有效关系**（本地有效 `Claim` 关系与已获批的跨目录 `PeerLink` 绑定关系均计 `1` 跳）决定。**核心不变量（目录重排不变性）**：当有效可见性、适用规则、显式导入的事实与有效关系保持不变时，**仅改变实体所属目录**，对相同起点、相同跳数的查询必须产出完全等价的事实、独立证据根与五态结论！
2. **目录负责治理与归属（Package / Ownership）**：目录只管对象归属、包可见性边界、Owner 审批与 `AgentMode` 治理，不再充当知识拓扑的距离度量。退役 v1 的 `RO`/`RW` 软链接、单向上提（`Hoist`）、禁止下移（`DEMOTION_FORBIDDEN`）、`LeafSplit`、两阶段上提协调锁与 `ReceiveProjection`。
3. **权限决定可见性（`目录读权限 ∩ 有效包可见性`）**：每个目录与每个对象（实体、词条、规则）独立声明可见性，并与双主体目录读权限（含 `VaultFence` 与 `AgentCeiling`）取交集。
4. **推理范围决定本次注意力（`ROOTS` vs `DIRECTORY` + `imports`）**：每次推理显式声明范围模式、起点、跳数与导入策略；未导入的邻居包绝不隐式带入规则；边界事实绝不偷带第 `N+1` 跳信息。
5. **计算预算决定由 `erya` 完成还是交由 `nib`**：从 I/O 读取到求值返回全程受总预算与端到端 5 秒上限约束，明确区分 **`COMPLETE`（完整结论）**、**`INCOMPLETE_BUDGET_EXCEEDED`（仅诊断、禁止触发依赖完整性的自动动作）** 与 **`DELEGATED_TO_NIB`（已移交 `nib`）** 三种结果。

### 5.2 目录包可见性矩阵（`PUBLIC` / `INTERNAL` / `PRIVATE`）与权限交集
每个目录拥有 `PackageVisibility`（默认 `INTERNAL`）、`DefaultObjectVisibility`（默认 `INTERNAL`）及显式 `Imports`（支持区分 **`ONTOLOGY_AND_RULES` 仅导词表规则** 与 **`ONTOLOGY_RULES_AND_FACTS` 同时导可见事实**）；每个对象（实体、本体词条、Mangle 规则）独立持有自身可见性：

| 所属目录的包可见性 | 对象自身声明 `PUBLIC` | 对象自身声明 `INTERNAL` | 对象自身声明 `PRIVATE` |
| :--- | :--- | :--- | :--- |
| **`PUBLIC` 包** | **`PUBLIC`**（全图可引用） | **`INTERNAL`**（仅本目录及所有子目录可见） | **`PRIVATE`**（仅本目录可见） |
| **`INTERNAL` 包** | **`PUBLIC`**（可穿透 `INTERNAL` 包全图引用） | **`INTERNAL`**（仅本目录及所有子目录可见） | **`PRIVATE`**（仅本目录可见） |
| **`PRIVATE` 包（硬封闭壳）** | **`PRIVATE`**（被外层封闭壳压为仅本目录可见） | **`PRIVATE`** | **`PRIVATE`** |

- **`INTERNAL` 方向（类似 Go `internal/`）**：严格**单向向下**——`/a` 中的 `INTERNAL` 对象对 `/a` 及 `/a/*` 所有子目录可见，但 `/a/b` 中的 `INTERNAL` 对象对父目录 `/a` 不可见。
- **双层访问交集**：有效可读性恒为 **`调用者对目标目录的读权限（含 VaultFence 与 AgentCeiling） ∩ 有效包可见性`**。
- **显式导入唯一原则（不自动继承祖先规则）**：为严格保障目录重排不变性（`CE-01`），v2 中任一目录的有效本体与规则**仅**由 `本目录本地层 + 显式声明的 Imports` 构成；**祖先目录（包括 `/`）的规则与词表不再隐式自动继承**，如需复用须显式写入 `Imports`（初始化 `/general` 时默认显式导入 `/` 公共词典）。
- **谓词冲突保护**：显式导入多个包时，若存在同名但签名（arity/角色类型）冲突的谓词定义，必须通过 `PredicateAliases` 显式重命名（同步重写该包导入规则与事实谓词名）或直接 fail-closed 报冲突，绝不静默覆盖。

### 5.3 VPC Peering 式跨目录关系握手（区分提议/源批/目标批 + 版本绑定 + 证据绑定）
借鉴 Terraform / AWS VPC Peering 模型，并严格区分**提议**与**双方 Owner 审批**：
1. **状态机**：`PENDING_SOURCE` -> `PENDING_TARGET` -> `ACTIVE` / `REJECTED` / `REVOKED`：
   - **区分提议与源端审批**：若由源目录人类 Owner（`PermGovern`）发起或修改，源端即时获批；若由非 Owner 成员（`PermWrite`）发起或修改，**一律先进入 `PENDING_SOURCE` 等待源目录 Owner 审批**；
   - **`auto_accept_links` 仅免目标审批**：目标实体开启 `auto_accept_links = true` 仅免除目标目录审批，**绝不允许源端非 Owner 跳过源端审查**；
   - **修改语义必重审 + 版本绑定**：修改已激活关系的语义（如“接受投资”改为“控股”）递增 `Version` 并重新进入源/目标审批流程；每次审批必须显式绑定 `(LinkID, ExpectedVersion)` 与对应目录 `PermGovern` 权限，**迟到的旧版本批准绝不可激活新语义**。
2. **单方撤回（Revoke）**：任一端所属目录人类 Owner 执行单方 Review 即可将边立即置为 `REVOKED`（不可逆，重建须新提议），无需等待对方同意。
3. **连接审批与业务证据绑定**：`PeerLink` 必须显式绑定至可追踪的 `Claim` / 不可变 `Observation` 根依据（或明确建模的声明），确保连通图与 Mangle 事实图语义一致。

### 5.4 稳定实体身份、自由搬家（Move）、事实定位与零信息哑对象（Opaque Stub）
- **三元身份解耦**：明确区分 **稳定 `EntityID`**、**当前治理目录（`OwnerSpacePath`）** 与 **不可变证据来源（`OriginSpacePath` + `ClaimID` + 全局命名空间 `RootObsID`）**。
- **自由搬家与事实定位**：废除 `DEMOTION_FORBIDDEN`。搬家更新实体的当前治理目录 `OwnerSpacePath`，通过**稳定实体事实定位索引（`EntityFactIndex`）**保持既有有效事实与关系可定位，保留原不可变证据身份与撤回路径（**不复制根证据，也不因搬入新目录而自动公开旧目录的其他原始资料**；读取时按当前治理权限与来源限制重新鉴权）。既有已生效关系保留稳定 ID 与审批历史（确保目录重排不改变等价结论），后续修改语义按新归属目录重新审批。
- **零信息哑对象（Opaque Stub）**：当实体搬入调用者无读权目录（含 `VaultFence`）或有效可见性收缩时：
  - 仅在调用者原先已知的本地/可见边端点渲染为零信息哑对象（`Opaque: true, Label: "[REDACTED]"`，在节点与边中统一替换为不透明句柄 `opaque:<link_id>`，**绝不泄漏真实 `EntityID`、名称、属性或新目录路径**）；
  - 绝不可借道哑对象继续扩展下一跳，绝不加载其任何外部属性/事实；
  - **认识论区分**：事实因权限收紧而不可见时，对当前调用者仅表现为不在其授权视图内，**绝不可伪报为现实世界证据被 `WITHDRAWN`（撤回）**！

### 5.5 强制 PR 协作、Owner 直写权与服务端门禁控制
- **目录 Owner（`PermGovern` 人类）**在本目录内的变更无需审批直接生效；
- **其余所有提交者**（含本目录非 Owner 成员与跨目录外部可见用户/Agent）的修改统一进入目标目录 `PendingQueue`（PR），且 **`ReviewPendingRevision` 仅限目标目录人类 Owner（`PermGovern`）审批**（杜绝 `PermWrite` 非 Owner 自批自用）；`AUTOPILOT` 目录的授权 Agent 仍可直写（配修订历史与一键 Bot 批量回退），`READ_ONLY` 目录拒绝 Agent 提交任何 PR。
- **服务端主导门禁**：v2 写门禁由服务端配置强制决定，**严禁由客户端请求体可选字段决定或省略绕过**。

### 5.6 范围模式（`ROOTS` / `DIRECTORY`）、双极性联合求值、端到端预算与最小一致性契约
1. **双范围模式与按关系计跳**：
   - **`ROOTS`（推荐默认可控注意力模式）**：显式传入 1+ 个稳定 `EntityID`（空列表拒绝，绝不静默扩为整目录；无权与不存在的根返回不可区分错误）；本地有效关系与已获批跨目录有效关系**均计 1 跳**（默认 `N = 3` 跳，双向发现邻居并保留事实原方向/角色，多元关系计 1 跳）；`0` 跳仅读根自身可见属性与显式导入数据；**候选同一性（`POSSIBLY_SAME`）、反证与失效/撤回边绝不作为确认关系扩展**；仅当某事实的全部实体参数均可见且在选定范围内时才注入完整原子（防边界偷带 `N+1` 跳）；提及合并/拆分使原范围失效。
   - **`DIRECTORY`**：显式选择的整目录并集模式，同样受总预算严格约束。
   - **`imports` 纪律**：导入事实默认不充当额外 BFS 起点；未导入的邻居包绝不带入规则。
2. **双极性跨目录联合证据求值（`UnionFact`）**：
   - 跨目录与导入事实统一携带**分离的正向支持根（`SupportingRootObsIDs`）与负向反证根（`RefutingRootObsIDs`）**，所有根 ID 带不可变来源命名空间；同一独立根经 `imports` 与 BFS 重复到达时自动去重只计一次；复用于现有 Mangle 求值内核，确保五态（`SUPPORTED`/`REFUTED`/`CONTESTED`/`WITHDRAWN`/`UNKNOWN`）跨目录 100% 成立。
3. **I/O 层有界读取、端到端总预算与三种可辨结果**：
   - 跨目录求值由读侧查询协调器通过**有界 `BoundedGraphReader` SPI** 按稳定索引分页读取（在 I/O 层施加行数/字节/跳数预算，**严禁将整库多个完整 `SpaceState` 塞进 `SpaceActor` 回合**）；控制面端到端上限 **5 秒**（HTTP 取消即刻中止，绝不滞留占用 Actor）。
   - 返回结果严格区分三态：**`COMPLETE`**（完整可消费）、**`INCOMPLETE_BUDGET_EXCEEDED`**（仅诊断，绝不发布正式结论或触发否定/“无冲突”自动动作）、**`DELEGATED_TO_NIB`**（含真实任务 ID；未接通 `nib` 时明确返回 `INCOMPLETE_BUDGET_EXCEEDED` 及可重试提示，绝不虚报已受理）。
   - **普通写入有界差分**：`SpaceActor` 常规写入受有界本地差分预算保护；超限时事实可靠提交并标记 `NeedsReeval: true`（发出 `EventFactCommittedReevalPending` = `"erya.space.fact_committed_reeval_pending"` 区分事实提交与结论变化，防止漏发撤回或拖垮写入）。
4. **最小一致性与可复现契约（无双进度游标）**：
   - 不维护全局/每目录 `FactRevision`/`InferenceRevision` 双进度；每次求值固化 `SnapshotManifest`（范围、目录与相关空间版本向量 `CatalogEpoch`+`SpaceEpochs`、规则版本、预算、覆盖状态与输入摘要 `InputDigest`），多 Actor 读出现版本冲突时有界重读或返回可重试冲突（单空间 `AsOfSeq` 不冒充跨空间统一时刻）。
   - 预留 **`nib` 移交与晚到重验契约**：异步结果绑定原 `SnapshotManifest`，用于当前决策前必须重验权限与范围（含新出现边或撤回；首版允许保守重算）。

### 5.7 底座复用与 Stage 6 三波次实施总览
- **零改动直接复用**：Stage 1 L0 全部工具链（除 `039` 授权的 `tools/specgen/compose.go` 3 通道清单更新外）、`EventJournalActor` 与原生事件流、`internal/search` SQLite FTS5 与 `JournalIndexer`、核心 Mangle 溯源与 2P-Set 账本逻辑。
- **四端一致性（API / CLI / WebUI / 未来 MCP）**：Stage 6 内全部新增能力（含 `PUT /api/v1/entities/{id}/settings`、`409 PREDICATE_CONFLICT` 结构化详情、版本化 Markdown/草稿/批注/待办收件箱、鉴权 Blob `Range` 网关、软归档与防孤儿回收站）均以 REST API 为唯一控制面契约，同步配齐 `erya` CLI 与内嵌 WebUI，后续 MCP Server 直接 1:1 透传。
- **Stage 6 实施次序（`032`–`051`，见 [docs/stage6/README.md](./stage6/README.md)）**：Wave A（`032`–`039` v2 五维核心重构与 8 大 CI 反例验收）-> Wave B（`040`–`045` 协作/Blob/只读会话 Cookie/归档 API + CLI）-> Wave C（`046`–`051` Vue 3 + TS 内嵌 WebUI 四大工作区与全栈 E2E 收官）。
