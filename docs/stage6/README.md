# 阶段六（Stage 6）开发总纲：v2 全图知识网、目录包可见性与 VPC Peering 架构重构（`032`–`038`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 6 按 [docs/architecture-contract.md](../architecture-contract.md) **§5（v2 Target）** 执行端到端架构重构，采用 **绞杀者渐进替换（Strangler-Fig）7 切片流水线（`032`–`038`，每片严格 `SWU <= 10`）**：先逐层增量落地新能力（L1 领域核 -> L2 Actor + TLA+ -> L3-1 REST -> L3-2 CLI），最后在 `038` 原子退役 v1 软链接/单向上提/协调锁死代码并重跑简化后的 TLA+ 证明。
> **任何单个切片完成后，全仓库必须 100% 编译通过且通过 `go run ./scripts/check-go-quality.go`**（含 `gosec`、`rowserrcheck`、`sqlclosecheck`、`hookspurity`、`deadcode -test`、全量测试与按需 TLC 证明）！

---

## 1. Stage 6 架构目标与六大保命铁律

Stage 6 彻底解耦“知识图谱（网）”与“目录（包可见性与权限治理边界）”，用更简洁、贴合现实的 v2 模型取代 v1 的单亲继承、软链接与禁止下移：

1. **目录包可见性矩阵（`PUBLIC` / `INTERNAL` / `PRIVATE`）**：
   - 每个目录持有 `PackageVisibility`（默认 `INTERNAL`）与 `DefaultObjectVisibility`（默认 `INTERNAL`），并可显式声明 `Imports []string`；
   - 每个对象（实体、本体词条、Mangle 规则）独立持有 `Visibility`；
   - **组合裁决规则**：`PRIVATE` 包是硬封闭壳（内部任何对象对外一律压成 `PRIVATE`）；`INTERNAL` / `PUBLIC` 包内声明为 `PUBLIC` 的对象保持 `PUBLIC`（全图可引用）；`INTERNAL` 严格**单向向下**（`/a` 对 `/a` 及 `/a/*` 可见，`/a/b` 对 `/a` 不可见）；
   - **权限交集**：`最终可读 = 调用者对目标目录的读权限（含 VaultFence） ∩ 有效包可见性`。
2. **VPC Peering 式跨目录关系握手（`PeerLink`）**：
   - 新增或修改跨目录关系边，默认需**源、目标双方所属目录 Owner（`PermGovern` 人类）同意**后激活（目标实体可设 `auto_accept_links = true` 免对方审批）；
   - 撤回（Revoke）只需**发起撤回方目录单方 Review** 即可立即生效断链，防止失联/恶意目录锁死撤回。
3. **自由搬家（Move）与零信息哑对象（Opaque Stub）**：
   - 废除 `DEMOTION_FORBIDDEN`，实体可在任意目录间自由搬家；
   - 搬入调用者仍有读权且有效可见性仍覆盖的目录时 100% 不受影响；仅当失去读权（含 `VaultFence`）或有效可见性收缩时，在本地边端点动态渲染为**零信息哑对象**（不暴露名称、属性、新目录路径），且 Mangle 绝不加载其任何外部事实。
4. **Owner 直写 + 强制 PR**：
   - 目录 Owner（`PermGovern` 人类）在本目录内的变更**无需审批直接生效**；
   - 其余所有内外部提交者（含非 Owner 成员与跨目录外部用户/Agent）的修改一律进入目标目录 `PendingQueue`（PR）待 Owner 批注批准（`AUTOPILOT` 目录的授权 Agent 例外，`READ_ONLY` 仍拒绝 Agent 提交）。
5. **Mangle 低功耗并集推理范围**：
   - 本体词表与 Mangle 规则**仅**来自 `本目录 + 显式 imports 包`（防隐式规则污染）；
   - 事实取 **`本目录 ∪ imports 包可见事实 ∪ 沿已激活跨目录边按需拉取 N 跳可见事实`**（**默认 `N = 3` 跳** + 节点/事实上限预算保护）。
6. **渐进替换与静态门禁铁律（严禁中间断编译、严禁遗留死代码）**：
   - `032`–`034` 纯增量扩展 `internal/domain`，不删 v1 文件；
   - `035` 在 L2 增量新增 v2 Actor 命令与 TLA+ 证明（不混改 Server/CLI）；
   - `036` 在 `internal/server` 新增 v2 REST 路由（不破坏现有 CLI 测试）；
   - `037` 将 `internal/cli` 全部切换至 v2 命令并移除 `symlink`/`hoist` CLI 命令；
   - `038` 原子清理所有 v1 `Symlink`/`Hoist`/`LeafSplit`/`BeginCoordination`/`ReceiveProjection` 死代码并重跑极简 TLA+ 证明。
   - **安全与 Linter 提醒**：`.golangci.yml` 已启用 **`gosec`、`rowserrcheck`、`sqlclosecheck`、`bodyclose`、`noctx`、`funlen <= 80`、`gocognit <= 30`、`depguard: no_cgo`**，以及 `tools/hookspurity`（`internal/domain` 严禁 `time.Now()` / I/O / 随机数）和 `deadcode -test`！

- **Stage 6 严禁触碰的范围（Out of Scope）**：
  - 严禁编写 MCP Server（`internal/mcpserver` / `erya mcp stdio`）或 WebUI（`web/`）代码；
  - 严禁修改 Stage 1 L0 工具链（`tools/*`、`internal/actorrt`、`internal/relay`、`internal/daprhost`）与 `EventJournalActor` 核心逻辑。

---

## 2. Stage 6 统一源码变更地图

```text
erya/
├── contracts/actors/
│   ├── catalog/space_catalog_spec.go   # [035] 新增 v2 目录/Peering/Move 命令 -> [038] 退役 Symlink/2PC 协调锁
│   ├── space/space_spec.go             # [035] 支持 v2 写门禁与并集查询 -> [038] 退役 DispatchProjection/ReceiveProjection
│   └── erya_cluster_compose.go         # [035] 联合证明 -> [038] 精简移除 SYMLINK_PROJECTION / CATALOG_TO_SPACE
├── internal/domain/
│   ├── visibility.go                   # [032] PackageVisibility/ObjectVisibility、Imports 与 CanCallerReadObject
│   ├── visibility_test.go              # [032] 包可见性矩阵、单向 INTERNAL 与权限交集三层测试矩阵
│   ├── peering.go                      # [033] PeerLink 状态机（双边握手、auto_accept_links、修改重审、单方撤回）
│   ├── move.go                         # [033] 自由搬家 MoveEntity 与零信息 OpaqueStub 构造器
│   ├── governance.go                   # [033] 升级写门禁：Owner 直写 + 非 Owner/外部强制 PR
│   ├── peering_move_test.go            # [033] Peering/Move/OpaqueStub/强制 PR 三层测试矩阵
│   ├── union_eval.go                   # [034] Mangle 并集推理输入收集（imports ∪ 默认 3 跳可见事实 + 预算护栏）
│   ├── graph_preview.go                # [034] 支持零信息 OpaqueStub 端点渲染 + 保持零存在性探测
│   ├── union_eval_test.go              # [034] 3 跳推理、防规则污染、哑对象隔离与预算防 DoS 三层测试矩阵
│   └── {symlink,hoist,leaf_split}.go   # [038] 彻底删除退役
├── internal/actor/{catalog,space}/     # [035] specgen 重生 + v2 DomainLogic -> [038] 清理 v1 逻辑与重试代码
├── internal/server/
│   ├── handlers_v2_graph.go            # [036] /spaces/visibility, /spaces/imports, /links*, /entities/move
│   ├── handlers_space.go               # [036] /spaces/query 支持 expand_hops/max_external_facts 并集求值
│   ├── handlers_graph.go               # [036] /entities/preview 接入 OpaqueStub
│   ├── v2_api_test.go                  # [036] v2 REST 全链路、Peering/Move/UnionEval 与安全对抗测试矩阵
│   └── unlink_fence.go                 # [038] 删除退役（连同 /api/v1/symlinks* 与 /api/v1/spaces/hoist 路由）
└── internal/cli/
    ├── link_cmd.go                     # [037] erya link propose|review|revoke（取代 symlink_cmd.go）
    ├── catalog_cmd.go / space_cmd.go   # [037] 新增 space visibility|imports、space query --expand-hops；移除 hoist
    ├── entity_cmd.go                   # [037] 新增 entity move，preview 支持 OpaqueStub 展示
    └── v2_cli_test.go                  # [037] v2 CLI 全链路与安全对抗测试矩阵（并删除 symlink_cmd.go）
```

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 10`）

```mermaid
flowchart LR
    S032["032: L1 包可见性矩阵与 Imports<br/>(SWU = 9)"] --> S033["033: L1 VPC Peering、自由搬家/哑对象与强制 PR<br/>(SWU = 10)"]
    S033 --> S034["034: L1 Mangle 并集推理(默认3跳)与哑对象图预览<br/>(SWU = 10)"]
    S034 --> S035["035: L2 Actor v2 命令与 TLA+ 增量证明<br/>(SWU = 10)"]
    S035 --> S036["036: L3-1 REST v2 控制面端点<br/>(SWU = 10)"]
    S036 --> S037["037: L3-2 erya CLI v2 命令切换<br/>(SWU = 10)"]
    S037 --> S038["038: v1 软链接/上提退役与极简 TLA+ 终证<br/>(SWU = 9)"]
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`032`** | 3 | 3 | 0 | 3 | 0 | **9** | M | `Visibility` 三档、`PRIVATE` 包硬封壳、单向 `INTERNAL`、`Imports` 与 `CanCallerReadObject` 纯裁决 |
| **`033`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `PeerLink` 双向握手/修改重审/`auto_accept_links`/单方撤回、自由 `MoveEntity`、`OpaqueStub` 与 Owner 直写/强制 PR |
| **`034`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `CollectUnionEvalInputs`（`imports` 规则 + 默认 3 跳可见事实 + 预算上限）与零泄漏 `OpaqueStub` 图预览 |
| **`035`** | 2 | 3 | 1 | 3 | 1 | **10** | M | `SpaceCatalogActor` & `SpaceActor` 增量 v2 命令、`specgen` 重生与容器化 TLC `proofs.lock.json` 证明 |
| **`036`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `/spaces/visibility`、`/spaces/imports`、`/links*`、`/entities/move`、并集 `query` 与 `OpaqueStub` 预览 REST API |
| **`037`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `erya space visibility|imports`、`erya link propose|review|revoke`、`erya entity move`、`--expand-hops` 并下线 `symlink`/`hoist` CLI |
| **`038`** | 2 | 3 | 1 | 2 | 1 | **9** | M | 彻底删除 v1 `Symlink`/`Hoist`/`LeafSplit`/`BeginCoordination`/`ReceiveProjection`、重跑极简 TLA+ 与 `deadcode -test` 全绿 |
