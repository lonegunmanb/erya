# 阶段二（Stage 2）开发总纲：L1 纯确定性认知、空间目录树与维基治理领域核（`internal/domain`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 2 包含 **8 个按序递进的保姆级微切片（`009`–`016`，每片严格 `SWU <= 12`）**，承接已完工的 Stage 1（`001`–`008`）。在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 之前，**必须完整通读本总纲与对应编号的分片蓝图**，严格按冻结的文件名、结构体字段、纯函数签名与必测用例逐字落地，并在每片收尾时运行 **`go run ./scripts/check-go-quality.go`** 且确保全绿通过。

---

## 1. Stage 2 定位与五大保命铁律（违反任意一条必被 `check-go-quality.go` 拦截！）

Stage 2 构建 `erya` 的 **L1 纯确定性业务内核 `internal/domain`**（零运行时 LLM 调用、零网络/磁盘/Dapr I/O、零并发锁与物理时钟），一次性把**目录树空间与双主体权限（`009`）、动态数据化本体与原则卡（`010`）、可逆提及与 `2P-Set` 证据账本（`011`）、`mangle-go v0.7.0` + `provenance` 五态推理与撤回波及半径（`012`）、维基百科式三档 `AgentMode`/待批注队列/修订 Diff/故障 Agent 批量回退（`013`）、单向上提/零大模型叶空间拆分/`RO`/`RW` 软链接单宿主投影（`014`）、`< 5ms` 超节点折叠关系图预览与防探测 `restricted_refs`（`015`），以及统一认知事件差分与 `EventJournal` 环形游标状态核（`016`）**全部闭环，为下一阶段三大 Dapr Actor（`SpaceCatalogActor`、`SpaceActor`、`EventJournalActor`）提供开箱即用的 `CatalogState`、`SpaceState` 与 `JournalState`。

### 🔴 开发 Agent 必守的五条静态门禁红线

1. **`[HP005]` 严禁在 `internal/domain` 定义任何指针接收者方法 `func (s *T) M(...)`！**
   - `tools/hookspurity` 会将任何定义了**指针接收者方法**的结构体判定为“有状态服务结构体”，并严禁其持有任何 `map`、`slice`、指针（`*slog.Logger` 除外）或接口字段！
   - **唯一正确写法**：`internal/domain` 中所有数据/状态结构体（`CatalogState`、`SpaceState`、`JournalState`、`SpaceLedger`、`OntologyLayer` 等）的方法（如 `Clone()`、`Validate()`）**一律使用值接收者 `func (s SpaceState) Clone() SpaceState`**；所有状态变迁一律写成**纯包级函数**（接收旧值拷贝、返回新值与 `error`），且每个顶层状态结构体必须实现值接收者 `Clone() T` 以命中 `actorrt.CloneDomain` 的零 JSON 快速深拷贝路径！
   - **零值与 JSON `omitempty` `nil` Map 防崩溃铁律**：因为 Go `maps.Clone(nil)` 返回 `nil`，且 Stage 3 `specgen` 生成的 `default<DomainType>()` 返回零值 `TDom{}`、`actorrt` 每回合经 JSON `omitempty` 反序列化后空 Map 会变为 `nil`，**所有 `Clone()` 或写 Map 辅助函数在向任何 Map 写入前必须检查 `if m == nil { m = make(...) }` 补齐非 `nil` 空 Map**！
2. **`[HP003]` 严禁任何包级 `map` / `slice` / `regexp.MustCompile` / 配置 `var`！**
   - `tools/hookspurity` 仅豁免 `var _ ...` 与单变量 `var ErrXxx = errors.New("domain: ...")` 字符串字面量哨兵。**绝对不要写 `var validModes = map[AgentMode]bool{...}` 或 `var identRe = regexp.MustCompile(...)`**——所有常量集合与字符校验一律写成 `switch` / ASCII 字节循环纯函数！
3. **`[HP001]` / `[HP002]` / `[HP004]` 纯度导入白名单**：
   - `internal/domain`（非 `_test.go`）**严禁导入** `"context"`、`"sync"`、`"os"`、`"reflect"`、`"path/filepath"`、`"io/fs"`、`"net"`、`"github.com/dapr/..."`、`"internal/actorrt"`、`"internal/relay"`、`"internal/daprhost"`；**严禁调用** `time.Now()`、`time.Since()`、`math/rand`、`crypto/rand`。
   - 路径校验请用 `strings.Split` 按段校验（**切勿**在校验前调用 `path.Clean` 静默吞掉 `..` 或 `//`）；排序与克隆请使用 `"slices"`、`"maps"`、`"cmp"`、`"sort"`；逻辑时序一律使用单调序号 `Seq uint64`。
4. **`.golangci.yml` 函数体积、复杂度与错误包装硬上限（`funlen <= 80` 行、`gocognit <= 30`、`errorlint`）**：
   - 任何非测试函数体不得超过 **80 行**（不含注释），认知复杂度不得超过 **30**；错误包装一律使用 `fmt.Errorf("...: %w", err)` 且单测断言一律使用 `errors.Is`；遇到多步流程（如 `EvaluateSpace`、`ApplySpaceMutation`、`SplitLeafSpace`、`PreviewEntityGraph`）必须拆分为语义清晰的 `< 45` 行私有纯辅助函数。
5. **`golang.org/x/tools/cmd/deadcode` 零孤儿函数门禁**：
   - `go run ./scripts/check-go-quality.go` 会运行 `deadcode -test -json ./...`，**任何未被主程序或 `*_test.go` 调用的导出/私有函数都会导致门禁直接报错退出**！严禁提前编写本分片测试未覆盖的“预留空函数”，且错误哨兵只在本分片实际返回并断言时才声明。

---

## 2. Stage 2 统一源码目录布局（全部位于 `internal/domain/`）

```text
erya/
└── internal/
    └── domain/
        ├── errors.go               # [009..016 按片增量追加] 各分片实际使用并被单测断言的领域错误哨兵
        ├── space_path.go           # [009] 空间路径规范化、祖先链切分、LCA 计算与 @case 描图纸目标解析
        ├── catalog.go              # [009, 014, 015] AgentMode、PermissionMask、SpaceNode、CatalogState 与 Clone()
        ├── authz.go                # [009] 双主体 User ∩ Agent 权限交集、Vault Fence 断继承与 SearchScope 差集计算
        ├── ontology.go             # [010] 动态数据化词表 TermDef、Mangle 规则 RuleDef、OntologyLayer 与 Clone()
        ├── mangle_validate.go      # [010] 基于 mangle-go v0.7.0 parse + AnalyzeOneUnit + Stratify 的规则静态校验
        ├── principle.go            # [010] 目的绑定 PrincipleCard、最小个人信息暴露裁决、单次特许与反例触发器
        ├── inheritance.go          # [010] 沿空间目录树向下继承合成 EffectiveOntology 与词表/规则跨层晋升
        ├── evidence.go             # [011] Observation、ScopedMention、Claim、MentionLink、Tombstone 值类型
        ├── ledger.go               # [011] SpaceLedger (Clone())、2P-Set 乱序撤回树与 CitesObsIDs 独立目击根折叠
        ├── mentions.go             # [011] ScopedMention 可逆等价聚类 (SAME_AS 并查集 + CANNOT_LINK 冲突保护)
        ├── belief.go               # [012] 五态认知结论 GroundedFact、Inquiry 追问状态机与 JudgmentReceipt 收据
        ├── evaluator.go            # [012] mangle-go v0.7.0 + provenance.MemoryRecorder 求值、根溯源折叠与撤回波及半径
        ├── replay.go               # [012] 历史时间切面遮住结局回放 ReplayCandidateRule 与规则成本核算
        ├── revision.go             # [013] WriteMutation、ReviewAnnotation(批注)、PendingRevision 与 Revision 模型
        ├── space_state.go          # [013, 015] 单空间聚合根 SpaceState 与完整深拷贝 Clone()
        ├── governance.go           # [013] 三档 AgentMode 门禁、人类批注转正/驳回、认知版本 Diff 与故障 Agent 批量回退
        ├── hoist.go                # [014] 单向上提 (Child -> Ancestor Hoist，严禁下移 Demote) 与父空间公共基准快照
        ├── leaf_split.go           # [014] 零大模型确定性叶空间拆分搬迁 (墓碑同行、共享实体上提、弱边剪断)
        ├── symlink.go              # [014] RO/RW 软链接注册防环、写穿前置校验、PrincipleCard 脱敏投影与断链撤回
        ├── adjacency.go            # [015] 空间内双向实体邻接表 AdjacencyIndex 与 Catalog 跨空间实体足迹索引
        ├── graph_preview.go        # [015] < 5ms 实体关联图预览 (超节点度数折叠、LCA 评估与零泄漏 restricted_refs)
        ├── events.go               # [016] 统一认知与治理事件目录 CognitiveEvent 及状态快照纯差分器
        └── journal.go              # [016] EventJournalActor 领域状态 JournalState (环形去重队列、单调 cursor 与 gap 围栏)
```

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 12`）

```mermaid
flowchart LR
    S009["009: 空间树路径与双主体权限<br/>(SWU = 9)"] --> S010["010: 动态本体、Mangle 校验与原则卡<br/>(SWU = 10)"]
    S009 --> S011["011: 2P-Set 证据账本、根折叠与可逆提及<br/>(SWU = 10)"]
    S010 --> S012["012: Mangle+Provenance 五态推理与波及半径<br/>(SWU = 11)"]
    S011 --> S012
    S012 --> S013["013: 三档 AgentMode、批注队列与 Bot 批量回退<br/>(SWU = 9)"]
    S013 --> S014["014: 单向上提、叶空间拆分与 RO/RW 软链接投影<br/>(SWU = 11)"]
    S014 --> S015["015: <5ms 实体关联图预览与超节点折叠<br/>(SWU = 8)"]
    S013 --> S016["016: 统一认知事件差分与 Journal 游标状态核<br/>(SWU = 7)"]
    S014 --> S016
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`009`** | 3 | 2 | 0 | 4 | 0 | **9** | M | 路径规范化/LCA、`User ∩ Agent` 权限交集、`VaultFence` 断继承与 `SearchScope` 差集 |
| **`010`** | 4 | 2 | 0 | 3 | 0 | **9** | M | `mangle-go v0.7.0` 规则分层校验、空间树向下继承、`PrincipleCard` 医院失物最小暴露裁决 |
| **`011`** | 3 | 1 | 1 | 5 | 0 | **10** | M | 乱序 `2P-Set` 撤回树、三家媒体同源折叠 + 环路归零、`ScopedMention` 可逆合并/禁连保护 |
| **`012`** | 4 | 2 | 1 | 4 | 0 | **11** | M | 《四个号码出现之前》完整五态推演（4 人搬箱、3:1 报道冲突、撤回精准保留与收据复查、遮结局回放） |
| **`013`** | 4 | 2 | 1 | 2 | 0 | **9** | M | 三档 `AgentMode`、人类批注转正/驳回、两版认知 `Diff`、故障 Agent 批量回退（默认跳过人审项） |
| **`014`** | 5 | 2 | 1 | 3 | 0 | **11** | M | 单向上提与禁下移、`/general` 零 Token 拆分墓碑同行、`RO/RW` 软链接防环投影与断链撤回 |
| **`015`** | 3 | 2 | 1 | 2 | 0 | **8** | S | 双向邻接 + 跨空间足迹、`10,000` 边中心节点 `< 5ms` 折叠、零侧信道泄漏 `restricted_refs` |
| **`016`** | 3 | 1 | 1 | 2 | 0 | **7** | S | 认知/治理事件纯差分生成、`JournalState` 幂等环形队列与 `JournalEpoch` / `cursor` `gap` 围栏 |
