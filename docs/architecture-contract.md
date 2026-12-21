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

### 4.3 L3 控制面严格交付顺序
1. **REST + WebSocket API（`internal/server`）**
2. **`erya` CLI 先行（`cmd/erya` + `internal/cli`）** —— 紧随 REST+WS 交付，使人类与 Agent 全程可通过真实 CLI 操作与订阅 `erya`
3. **MCP Server + SEP-3415 Events（`internal/mcpserver` + `erya mcp stdio`）**
4. **WebUI（`web/`，🔒 Google Stitch 硬前置门禁）** —— 用户使用 Google Stitch 完成 UI 设计并确认前，严禁初始化或编写任何前端代码。

---

## 5. 下一代架构演进冻结契约（v2 Target：全图知识网 + 目录包可见性 + VPC Peering）

> **生效时机说明**：本节固化经第二轮 `/grill-me` 逐分支确认的 **v2 目标模型**。Stage 5（`cmd/erya` CLI）已完工合入 `main`，当前 **Stage 6（[docs/stage6/README.md](./stage6/README.md)，切片 `032`–`038`）** 正式执行本节的 7 片绞杀者渐进架构重构（完成后正式取代 `§2` 的单亲继承、软链接与单向上提机制）。

### 5.1 核心范式：知识图谱与目录包彻底解耦
- **知识层（原生全图）**：实体、关系（Claims/Observations）、概念（Ontology Terms & Rules）天然构成一张连通图。任意两个遥远目录中的节点均可直接建立跨目录关系边。
- **退役机制**：彻底移除 v1 中的 **`RO`/`RW` 软链接（`Symlink`）**、**单向上提与禁止下移（`Hoist` / `DEMOTION_FORBIDDEN`）**、**叶空间拆分搬迁（`LeafSplit`）**、**`SpaceCatalogActor` 两阶段上提协调锁** 与 **`SpaceActor` `FenceUnlink` 写穿逻辑**。
- **目录层（Package / 治理与权限边界）**：目录回归为一组对象的**归属容器、包可见性边界与审批/权限控制单元**，不再强绑“实体只能单亲继承”的拓扑限制。

### 5.2 目录包可见性（`PUBLIC` / `INTERNAL` / `PRIVATE`）与权限叠加
每个目录拥有**包可见性**与默认对象可见性（默认 `INTERNAL`）；每个对象（实体、本体概念、Mangle 规则）独立持有自身可见性：

| 所属目录的包可见性 | 对象自身声明 `PUBLIC` | 对象自身声明 `INTERNAL` | 对象自身声明 `PRIVATE` |
| :--- | :--- | :--- | :--- |
| **`PUBLIC` 包** | **`PUBLIC`**（全图可引用） | **`INTERNAL`**（仅本目录及所有子目录可见） | **`PRIVATE`**（仅本目录可见） |
| **`INTERNAL` 包** | **`PUBLIC`**（可穿透 `INTERNAL` 包全图引用） | **`INTERNAL`**（仅本目录及所有子目录可见） | **`PRIVATE`**（仅本目录可见） |
| **`PRIVATE` 包（硬封闭壳）** | **`PRIVATE`**（被外层封闭壳压为仅本目录可见） | **`PRIVATE`** | **`PRIVATE`** |

- **`INTERNAL` 方向（类似 Go `internal/`）**：严格**单向向下**——`/a` 中的 `INTERNAL` 对象对 `/a` 及 `/a/*` 所有子目录可见，但 `/a/b` 中的 `INTERNAL` 对象对父目录 `/a` 不可见。
- **双层访问交集**：对任意调用者与请求所在目录，有效可读性恒为 **`调用者对目标目录的读权限（含 VaultFence） ∩ 有效包可见性`**。

### 5.3 VPC Peering 式跨目录关系握手（边级双向审批 + 单方撤回）
借鉴 Terraform / AWS VPC Peering 模型管理跨目录关系边：
1. **新增与修改（每次变更均需握手）**：
   - 当目录 `/a` 发起一条指向目录 `/b` 实体的跨目录关系（新增，或修改关系语义如“接受投资”改为“由其控股”）时，默认必须经过**源、目标双方所属目录的 Owner 批准**后方可进入 `ACTIVE` 状态；
   - **自动接收例外**：目标实体可显式配置 **`auto_accept_links = true`**；开启后，只需发起方目录批准即自动激活，免除对方目录逐次审批。
2. **撤回（单方 Review 生效）**：
   - 撤回（Revoke）一条跨目录关系只需**发起撤回一方的目录执行单方 Review** 即可立即生效断链，无需等待另一方同意，防止恶意或失联目录锁死撤回。

### 5.4 自由搬家（Move）与零信息哑对象（Opaque Stub）
- **允许任意目录间自由搬家与可见性调整**：废除 `DEMOTION_FORBIDDEN`。
- **不受影响的情形**：若实体搬家至一般目录且有效可见性仍覆盖引用方目录、且当前查询/推理者拥有目标目录读权限（例如搬入 `INTERNAL` 包但实体自身为 `PUBLIC` 且有读权），所有既有跨目录边与推理 **100% 不受影响**。
- **退化为哑对象（Opaque Stub）的情形**：仅当实体搬入调用者无读权的目录（含 `VaultFence`），或其有效包可见性收缩至不再覆盖调用者所在目录时，按**查询/推理者视角**动态降解：
  - **图谱与查询视图**：已存在于本地目录的边继续保留，但无权端点渲染为**零信息哑对象占位**（仅标识“无权查看的哑对象”，**绝不暴露实体名称、属性、声明或搬入的新目录路径**，彻底杜绝 `VaultFence` 侧信道泄漏）；
  - **Mangle 推理语义**：绝不加载该哑对象所属目录的任何外部属性或事实，仅保留本目录已有本地边（依赖外部属性的规则自然不触发）。

### 5.5 强制 PR 协作与目录 Owner（`PermGovern`）直写权
- **目录 Owner**：复用 `PermGovern` 权限位（仅授权人类 `User` 可持有与审批）。
- **直写 vs 强制 PR**：
  - **目录 Owner（`PermGovern`）**在本目录内的变更**无需审批，直接生效**；
  - **其他所有提交者**（含本目录非 Owner 的普通成员，以及跨目录可见该对象的外部用户/Agent）提交的任何修改提案均统一进入目标目录的 **`PendingQueue`（PR）**，须经目标目录的人类 Owner 批注批准后原子生效；
  - **三档 `AgentMode` 协同**：`AUTOPILOT` 目录允许具备权限的 Agent 绕过人工审批直写（仍受修订历史与一键 Bot 批量回退保护）；`READ_ONLY` 目录拒绝 Agent 提交任何 PR。

### 5.6 Mangle 低功耗并集推理范围（`显式 imports ∪ 默认 3 跳外部事实`）
在目录 `/d` 执行一次低功耗 Mangle 求值时，输入集合由两部分取**并集**构成（严格按当前调用者权限与有效包可见性过滤）：
1. **本体与规则边界（显式声明）**：仅加载 **`/d` 本身 + `/d` 显式声明 `imports` 的外部包** 中的可见本体词表与 Mangle 规则（防止顺着跨目录引用边引入不可控的隐式规则污染）；
2. **事实边界（并集按需拉取）**：加载 **`/d` 本地事实 ∪ `imports` 包可见事实 ∪ 沿已激活跨目录关系边按需扩展的 `N` 跳外部可见实体事实**（**默认 `N = 3` 跳**，可按请求调整并配节点/事实上限预算以保证确定性低功耗）。

### 5.7 底座复用与预计重构范围（供 Stage 5 合入 `main` 后立项参考）
- **零改动直接复用**：Stage 1 L0 全部工具链（`specgen`、`hookspurity`、`daprhost`、`tlcrunner`）、`EventJournalActor` 与事件流（SSE/NDJSON/WS）、核心认识论账本与 Mangle 溯源（`evidence`/`mentions`/`belief`/`ledger`/`replay`/`revision`）、`internal/search` SQLite FTS5 与 `JournalIndexer`。
- **预计重构面**：`internal/domain`（包可见性、VPC Peering 关系状态机、自由搬家与哑对象投影、并集推理范围）、`SpaceCatalogActor` & `SpaceActor`（精简 TLA+ 规约并重跑 `specgen` + TLC）、`internal/server`（更新目录/关系/移动/查询 REST 端点）及 `cmd/erya` CLI 对应子命令。
