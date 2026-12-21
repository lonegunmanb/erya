# 阶段六（Stage 6）开发总纲：v2 五维正交长期记忆与低功耗认知底座重构（`032`–`039`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 6 严格落实 [docs/architecture-contract.md](../architecture-contract.md) **§5（v2 Target）** 与开工前架构评审决议，为 `erya` 数十年持续自主学习建立稳定、可治理、可重现、成本可控的底层基础。
> 本阶段采用 **8 片绞杀者渐进替换（Strangler-Fig）流水线（`032`–`039`，每片严格 `SWU <= 10`）**：先逐层增量落地 L1 五维领域核 -> L2 Actor + TLA+ -> L3-1 有界查询协调器与 REST -> L3-2 CLI，最后在 `039` 通过全部 8 大 CI 反例与成本验收后再原子退役 v1 死代码并重跑极简 TLA+ 终证。
> **任意单个切片完成后，全仓库必须 100% 编译通过并通过 `go run ./scripts/check-go-quality.go`**（含 `gosec`、`rowserrcheck`、`sqlclosecheck`、`hookspurity`、`deadcode -test`、全量测试与按需 TLC 证明）。

---

## 1. 五维正交设计红线与七大保命铁律

1. **五维正交铁律（严禁任意维度串扰）**：
   - **真实关系决定距离**（本地有效关系与获批跨目录关系均计 `1` 跳，**目录重排不改变等价查询结论**）；
   - **目录负责治理**（归属、包可见性、Owner 审批与 `AgentMode`，不再定义拓扑距离）；
   - **权限决定可见性**（`目录读权限（含 VaultFence 与 AgentCeiling） ∩ 有效包可见性`）；
   - **推理范围决定注意力**（显式区分 `ROOTS` 与 `DIRECTORY` 模式；`imports` 支持仅导规则词表或含事实；未导入邻居绝不带入规则；边界事实绝不偷带第 `N+1` 跳）；
   - **计算预算决定 `erya` 自算还是交由 `nib`**（I/O 层分页限流 + 控制面 5 秒端到端上限；严格区分 `COMPLETE`、`INCOMPLETE_BUDGET_EXCEEDED` 与 `DELEGATED_TO_NIB` 三态）。
2. **三元身份解耦与搬家定位**：明确分离 **稳定 `EntityID`**、**当前治理目录（`OwnerSpacePath`）** 与 **不可变证据来源（`OriginSpacePath` + `ClaimID` + 全局命名空间 `RootObsID`）**；搬家经 `EntityFactIndex` 保持事实可定位与撤回有效，不复制根证据，也不自动开放旧目录无关资料。
3. **双极性联合证据与权限非撤回原则**：跨目录与导入事实必须同时保留**正向支持根**与**负向反证根**，五态语义（`SUPPORTED`/`REFUTED`/`CONTESTED`/`WITHDRAWN`/`UNKNOWN`）跨目录 100% 成立；因权限收紧而不可见**绝不可伪报为 `WITHDRAWN`**。
4. **严格双边治理与服务端主导门禁**：
   - `PeerLink` 区分**提议**与**源端 Owner 审批**（`PENDING_SOURCE` -> `PENDING_TARGET` -> `ACTIVE`）；`auto_accept_links` 仅免目标审批，绝不免源端审查；审批绑定 `(LinkID, ExpectedVersion)`，迟到旧批准绝不可激活新语义；
   - v2 写门禁由**服务端配置（`server.Options.EnableV2WriteGate`）**强制控制，绝不可由客户端省略请求字段绕过；`ReviewPendingRevision` 仅限 `PermGovern` 人类 Owner 审批。
5. **严禁整目录拷贝进 Actor 回合**：跨目录 `ROOTS`/`DIRECTORY` 求值在读侧查询协调器通过有界 `BoundedGraphReader` SPI 分页读取执行（I/O 层施压预算），严禁把多个完整 `SpaceState` 塞进 `SpaceActor`；`SpaceActor` 普通写入走有界本地差分（超限时可靠提交事实并标记 `NeedsReeval`，防止普通写入被大目录拖垮）。
6. **最小一致性契约（无双进度游标）**：不增加全局/每目录 `FactRevision`/`InferenceRevision` 双进度；单次求值固化 `SnapshotManifest`（含 `CatalogEpoch`、`SpaceEpochs`、规则版本、预算、覆盖状态与 `InputDigest`）；单空间 `AsOfSeq` 不冒充跨空间统一时刻。
7. **静态质量与范围边界**：
   - `.golangci.yml` 强制 `gosec`、`rowserrcheck`、`sqlclosecheck`、`bodyclose`、`noctx`、`funlen <= 80`、`gocognit <= 30`、`depguard: no_cgo`，加 `tools/hookspurity` 与 `deadcode -test`；
   - Stage 6 **严禁触碰** MCP Server（`internal/mcpserver`）、WebUI（`web/`）、`EventJournalActor` 与除 `039` 唯一例外外的 L0 工具链（**`039` 唯一授权例外**：因 `tools/specgen/compose.go` 硬编码校验 `EryaCluster` 必须包含旧 `SYMLINK_PROJECTION` 通道，仅允许 `039` 将 `eryaClusterRequiredChannels` 与 `compose_test.go` 同步精简为 3 条 v2 通道）；统计运算符库、复杂缓存、主动训练、完整 `nerv` 订阅管理留作后续排期。

---

## 2. 八大优先 CI 反例与切片落地映射（验收红线）

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-01`** | 目录重排不变性 | `Jordan -> 账户 -> 事务所` 保持可见性与规则不变，分放 1/2/3 个目录：`ROOTS` 1 跳仅达账户、2 跳达事务所，移动前后结论/证据根完全等价 | `034`, `035`, `037`, `039` |
| **`CE-02`** | 边界与导入纪律 | 根无可见邻居、同目录有大量无关事实；仅导规则时 0 跳零加载无关事实；显式导数据时有记录且不隐式扩大 BFS 起点 | `032`, `034`, `037`, `039` |
| **`CE-03`** | 移动、撤回与隐私回收 | 搬家后仍命中原属性；撤回旧来源 Claim 后当前推理失去依据；移入私密/`VaultFence` 目录后旧索引/证明/缓存均不可继续读出 | `033`, `034`, `037`, `039` |
| **`CE-04`** | 跨目录反证与同根去重 | A 支持 P、B 反驳 P -> `CONTESTED`；撤回 B -> `SUPPORTED`；A 同时经 `imports` 与 BFS 进入仅计 1 个独立根 | `035`, `037`, `039` |
| **`CE-05`** | 预算截断与否定安全 | 唯一反证恰在预算上限之外 -> 返回 `INCOMPLETE_BUDGET_EXCEEDED`（`complete=false`），绝不可把前缀当完整输入认定 P 或触发“无冲突”动作 | `034`, `035`, `037`, `039` |
| **`CE-06`** | 异步晚到重验（`nib`） | `nib` 在旧快照下启动，期间新增通往反证的边或收紧权限 -> 旧结果重验失败不得成为当前结论，无权者拿不到旧数据 | `035`, `037`, `039` |
| **`CE-07`** | 审批重放与越权跳过 | 修改语义后迟到旧版本批准被拒绝；源端普通 `PermWrite` 写者不能借目标 `auto_accept_links` 跳过源端 Owner 审查 | `033`, `036`, `037`, `039` |
| **`CE-08`** | 实际成本与写入韧性 | 记录读取行数、载荷字节、Actor 占用时间与端到端耗时；增加无关目录数据不引发整目录复制；写入差分超预算时普通写入仍能成功落账 | `036`, `037`, `039` |

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 10`）

```mermaid
flowchart LR
    S032["032: L1 包可见性、ImportMode 与谓词冲突<br/>(SWU = 9)"] --> S033["033: L1 Peering(双审/版绑/证绑)、搬家定位与强制PR<br/>(SWU = 10)"]
    S033 --> S034["034: L1 关系计距范围收集、有界读SPI与哑对象预览<br/>(SWU = 10)"]
    S034 --> S035["035: L1 双极性跨目录求值、三态结果与nib重验契约<br/>(SWU = 10)"]
    S035 --> S036["036: L2 Actor v2协议、TLA+审批重放证明与有界写差分<br/>(SWU = 10)"]
    S036 --> S037["037: L3-1 有界查询协调器与REST v2控制面(5s预算)<br/>(SWU = 10)"]
    S037 --> S038["038: L3-2 erya CLI v2命令切换与遗留命令下线<br/>(SWU = 10)"]
    S038 --> S039["039: v1彻底退役、极简TLA+终证与8大反例全量验收<br/>(SWU = 9)"]
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`032`** | 3 | 3 | 0 | 3 | 0 | **9** | M | `Visibility` 三档、`PRIVATE` 硬封壳、单向 `INTERNAL`、`PackageImport(Mode)`、谓词冲突检测与权限交集 |
| **`033`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `PENDING_SOURCE`/`PENDING_TARGET`/版本绑定审批/`Claim` 证据绑定、自由 `MoveEntity` + `EntityFactIndex`、`ApplySpaceMutationV2` 与 `PermGovern` 专属审批 |
| **`034`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `ROOTS`/`DIRECTORY` 模式、按真实关系计跳（目录无关）、`BoundedGraphReader` SPI、`EvalBudget`、`SnapshotManifest` 与零泄漏 `OpaqueStub` 预览 |
| **`035`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `UnionFact` 正反双极性命名空间根、跨目录五态求值、三态结果（`COMPLETE`/`INCOMPLETE_BUDGET_EXCEEDED`/`DELEGATED_TO_NIB`）与 `nib` 晚到重验 |
| **`036`** | 2 | 3 | 1 | 3 | 1 | **10** | M | `SpaceCatalogActor` Peering/重放/撤回/搬家 TLA+ 证明、`SpaceActor` 有界写入差分（`NeedsReeval`）与 `ApplySpaceMutationV2`（零整目录入 Actor） |
| **`037`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `internal/server/eval_coordinator.go` 有界协调器（I/O 分页 + 5s 预算）、服务端主导 `EnableV2WriteGate` 与 9 个 v2 路由（含 `POST /api/v1/eval`） |
| **`038`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `erya space visibility\|imports`、`erya link`（含 `--expected-version`）、`erya entity move`、`erya eval --mode ROOTS\|DIRECTORY` 并移除 `symlink`/`hoist` |
| **`039`** | 2 | 3 | 1 | 2 | 1 | **9** | M | 通过 `CE-01`..`CE-08` 与成本基准后再原子删除 v1 死代码、极简 3 通道 `EryaCluster` TLA+ 终证与 `deadcode -test` 清零 |
