# Erya（尔雅）

> [English](./README.md) | 中文版

**`erya`（《尔雅》）** 是 **The Machine** 的动态本体词典、可溯源证据百科与低功耗 [Mangle](https://codeberg.org/TauCeti/mangle-go) 演绎推理服务。

不同于仅存聊天摘要/向量的记忆库或编译期写死的静态知识图谱，`erya` 是一个**纯确定性、零运行时大模型调用的认识论状态机**，专为跨越数年的人机（Human + Agents）协同维护知识而设计：每一条声明都锚定在不可篡改的原始观测与可逆提及之上，多家媒体的同源转载会自动穿透折叠回真实的独立目击者，证词撤回能精准撤下失去支撑的推论、保留独立事实并自动列出需复查的历史决策；在组织与治理上，借鉴**文件系统软链接**与**维基百科（MediaWiki）**的修订、保护与回退机制，并以 **TLA+ 形式化验证先行的 Dapr Actor** 保障分布式时序安全。

> **当前状态**：**Stage 1**（`001`–`008`，L0）、**Stage 2**（`009`–`016`，L1 领域核）、**Stage 3**（`017`–`021`，L2 三大 Dapr Actor 与 `internal/actorhost`）、**Stage 4**（`022`–`026`，L3-1 REST/WS 与 SQLite FTS5）与 **Stage 5**（`027`–`031`，L3-2 `cmd/erya` 唯一二进制与 NDJSON `events watch`）**已全部完工**；**Stage 6**（`032`–`051`，三波次 20 片：v2 五维正交核心重构 + 全端一致四原语 Wiki/Blob/会话/归档网关 + 内嵌 Vue 3 WebUI 四大工作区，每片严格 `SWU <= 10`）保姆级微切片蓝图已冻结，采用 Spec Kit（SDD）与红灯先行 TDD 逐片推进。

---

## 核心特性

1. **动态数据化本体（零静态 HCL / 代码生成绑死）**
   - 本体词表（实体类型、关系谓词、强类型角色签名）与低功耗 Mangle Datalog 规则全部作为版本化数据管理，沿**空间目录树**（`/` 干净公共根、`/general` 默认叶空间、业务子树与 `@case-*` 专案描图纸）向下继承。
   - 调查中冒出的临时概念先隔离在单空间/专案内孵化，经历史旧案“遮住结局回放”核算匹配与唤醒成本后，再晋升为上级共享概念。

2. **根源证据折叠、诚实冲突表达与外科手术式撤回**
   - 只追加的 `Observation` 与 `Claim` 账本全部绑定在源级局部提及 `ScopedMention` 上（拒绝将两处“黑色箱子”过早硬合并，认错人后可通过 `CANNOT_LINK` 零重写无损拆分）。
   - 依托 `mangle-go/provenance` 完整推导证明树追查底层独立根记录：3 家媒体引用同一目击者自动折算为 **1** 个独立源头，无独立根记录支撑的循环互引流言直接归零，明确区分 `SUPPORTED`、`REFUTED`、`CONTESTED`（各有说法）与 `UNKNOWN`（无人提及）。
   - 当证词撤回或抽取纠错发生时，自动撤下依赖推论、保留独立证据支撑的结论、将受波及的 `JudgmentReceipt` 与已结案 `Inquiry` 列入待复查清单，并支持无未来泄漏的 `as-of` 历史还原与认知 `Diff`。

3. **树状空间单向上提、`RO`/`RW` 飞线软链接与 `< 5ms` 关系图预览**
   - **随时可向上提（Hoist），严禁向下移（Demote）**：子空间实体可随时上提至祖先空间（默认仅上提锚点与勾选的公共基准属性，原空间推理链零断裂、私密细节不外溢），严禁父级公共实体下移导致兄弟空间断链；早期混装的叶空间支持按信源规则零 Token 确定性拆分搬迁（撤回墓碑强制随目标同行）。
   - **单宿主写穿飞线软链接**：远房分支间无需上提到根污染全树即可建立 `RO`（只读）或 `RW`（可读写）软链接；`RW` 底层采用 Linux `ln -s` 式“单宿主串行写穿 + 投影推送”避免双主脑裂，配禁环重定向、双边授权与“断链即等效撤回”三条护栏。
   - **毫秒级关联图与上提顾问**：基于空间内双向邻接索引 + 跨空间实体足迹表（含超级中心节点度数自动折叠），5 毫秒内预览关联实体子图、涉及的空间节点、`restricted_refs` 受限引用计数以及最近公共祖先（LCA）上提波及面。

4. **维基百科式人机协作治理与可插拔全局混合检索**
   - **双主体权限（`{ActorIdentity, OnBehalfOfUser}`）**：严格区分人类 `User` 与 `[Bot]` `Agent Identity`（委托权限取 `User 权限 ∩ Agent 能力上限`，支持私密子空间设断继承隔离栅栏）；核心原则审批、目录调档与跨界特许仅限授权人类执行，杜绝 Agent 自批自用。
   - **目录树三档 `AgentMode`**：每个目录及继承子目录可设为 `READ_ONLY`（对 Agent 只读）、`REVIEW_REQUIRED`（Agent 提交进入待审队列 `PendingRevision`，须经**人类填写批注同意**后才原子生效，批注同步沉淀为对齐记忆）或 `AUTOPILOT`（自动生效，配完整维基式修订历史、`Diff`、监视列表与**故障 Agent 按批次一键批量回退 Bot Rollback**）。
   - **零泄漏全局检索投影（`SearchProjection` SPI）**：消费事件流构建只读旁路检索索引——单机内置 **SQLite FTS5**，集群版可平滑切换 **PostgreSQL 混合检索（`tsvector`/BM25 全文 + `pg_trgm` + `pgvector`）** 或二合一混合搜索引擎（OpenSearch / Typesense），自由关键词搜索强制执行 100% 静默空间权限前置裁剪。

5. **TLA+ 模型先行的 Dapr Actor 与四位一体控制面**
   - 核心并发与跨节点时序状态机（`SpaceCatalogActor`、`SpaceActor`、`EventJournalActor`）均在 `contracts/actors/*_spec.go` 中以受限 Go 建模，由 `tools/specgen` 同源生成无反射生产 Go 代码与 TLA+ 规约，经容器化 TLC（`proofs.lock.json` 增量缓存）穷举验证。
   - 唯一交付二进制 `cmd/erya` 统一提供 **REST + WebSocket API**、**`erya` CLI**（含纯净单行 NDJSON 的 `erya events watch` 游标订阅管道）、**MCP Server**（`/mcp` Streamable HTTP + `erya mcp stdio` + **SEP-3415 Events**）、直通未来 `nerv` `signal` 的原生事件订阅流，以及内嵌 **WebUI**（设 Google Stitch UI 设计硬前置门禁）。

---

## 文档导航

- [项目宪章 (`v0.1.0`)](./.specify/memory/constitution.md) — 核心认识论、空间治理、形式化安全与微切片原则。
- [工作区工程规范 (`AGENTS.md`)](./AGENTS.md) — Spec Kit 工作流、`cmd/erya` 与 `tools/` 物理隔离、TDD 与五轴对抗测试门禁。
- [总体架构与冻结契约](./docs/architecture-contract.md) — L0–L3 架构、空间树与软链接、维基式治理、三大 Actor 拓扑与统一认知事件目录。
- [演进路线图](./docs/roadmap.md) — 已完工 Stage 1–5、当前冻结 Stage 6 v2 架构重构微切片表与弹性后续演进方向。
- [Stage 1 微切片蓝图 (`docs/stage1/`，已完工)](./docs/stage1/README.md) — `001`–`008` L0 基础设施与形式化工具链分片规格。
- [Stage 2 微切片蓝图 (`docs/stage2/`，已完工)](./docs/stage2/README.md) — `009`–`016` L1 纯确定性认知、空间目录树与维基治理领域核分片规格。
- [Stage 3 微切片蓝图 (`docs/stage3/`，已完工)](./docs/stage3/README.md) — `017`–`021` L2 三大核心 Dapr Actor、`specgen --compose` 跨 Actor 联合证明与 `internal/actorhost` 集群宿主分片规格。
- [Stage 4 微切片蓝图 (`docs/stage4/`，已完工)](./docs/stage4/README.md) — `022`–`026` L3-1 REST + WebSocket 控制面、原生游标事件订阅流与零 CGo SQLite FTS5 `SearchProjection` 旁路检索分片规格。
- [Stage 5 微切片蓝图 (`docs/stage5/`，已完工)](./docs/stage5/README.md) — `027`–`031` L3-2 `cmd/erya` 唯一二进制、默认安全 HTTP 客户端、`erya server` 守护进程、治理/空间/图预览/检索命令与断线游标自愈 `erya events watch` 分片规格。
- [Stage 6 保姆级微切片蓝图 (`docs/stage6/`，当前阶段)](./docs/stage6/README.md) — `032`–`051` 三波次 20 片完整规格：Wave A（`032`–`039` v2 五维正交重构与 8 大 CI 反例）、Wave B（`040`–`045` 四原语 Wiki EBNF/脱敏/Saga/批注/收件箱、鉴权 Blob `Range` 网关与浏览器只读会话 Cookie、防孤儿归档回收站 API+CLI）、Wave C（`046`–`051` `DESIGN.md` 深海夜航蓝战术 HUD 与 `new-01`..`new-04` 内嵌 WebUI）。

---

## 许可证

详见 [LICENSE](./LICENSE)。
