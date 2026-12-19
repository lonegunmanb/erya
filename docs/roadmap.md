# `erya` 演进路线图

本路线图遵循 [constitution.md](../.specify/memory/constitution.md)（`v0.1.0`）、[architecture-contract.md](./architecture-contract.md) 与 `.agents/skills/slice-sizing`（**单片硬上限 `SWU <= 12`**）。

> **弹性排期原则**：当前**仅冻结并细化 `Stage 1`（`docs/stage1/` 下的 `001`–`008` 八个微切片）**。后续能力演进仅保留逻辑先后方向，**不预先编号为固定的 `Stage 2/3/...`，也不提前创建后续 `docs/stage*/` 目录**，以便随时在阶段之间插入新的专项任务或实验切片。

---

## 一、当前冻结阶段：Stage 1 — L0 受控 Actor 运行时与双端 TLA+ 形式化工具链

详细总纲与保姆级实施细则见 [docs/stage1/README.md](./stage1/README.md)：

| 切片 | 微切片蓝图 | 核心交付物 | SWU 预算 |
| :---: | :--- | :--- | :---: |
| **`001`** | [001-hookspurity-and-protocol-primitives.md](./stage1/001-hookspurity-and-protocol-primitives.md) | `tools/hookspurity`（`HP001`–`HP005` 覆盖 `internal/domain` 与 Actor `domain`）+ `internal/protocol`（双主体 `CallerPrincipal`、`OutboxEnvelope`、`AckVerdict`） | `SWU = 8` (S) |
| **`002`** | [002-actorspec-and-actorrt-memharness.md](./stage1/002-actorspec-and-actorrt-memharness.md) | `internal/actorspec` 编译期标记原语 + `internal/actorrt`（单键 `PersistedEnvelope`、`SaveAtomic` 失败 `Flush`、`FlushHeadOutbox` 前置提醒、`AckOutbox`、`MemHarness`、`with_tla` 轨迹） | `SWU = 11` (M) |
| **`003`** | [003-relay-bus.md](./stage1/003-relay-bus.md) | `internal/relay`（每 Actor 键有序接力 worker、单飞合并 `WakeBus`、`NewTurnLockedInvoker` 同步自调用防死锁与 `NewInMemoryBus` 测试底座） | `SWU = 9` (M) |
| **`004`** | [004-daprhost-lifecycle.md](./stage1/004-daprhost-lifecycle.md) | `internal/daprhost`（Dapr 1.19 `scheduler + daprd` 生命周期托管、双端随机 Token 鉴权、默认 `state.sqlite` 含 `cleanupInterval=0s` 修复 + 可选 `state.postgresql` v2） | `SWU = 10` (M) |
| **`005`** | [005-specgen-ir-parser-and-validator.md](./stage1/005-specgen-ir-parser-and-validator.md) | `tools/specgen` 前端：冻结 `ActorSpecIR`、`go/packages` AST 解析器（含自动切片点 `StageIR` 切分）与 `[SPEC001]`–`[SPEC007]` 静态校验器 | `SWU = 11` (M) |
| **`006`** | [006-specgen-go-codegen.md](./stage1/006-specgen-go-codegen.md) | `tools/specgen` Go 后端：生成无反射 `domain_iface.gen.go` 与 `*_actor.gen.go`（实现 `ServerContext` + `ReminderCallee`）、`--go-out` CLI 与 `MemHarness` 端到端闭环 | `SWU = 11` (M) |
| **`007`** | [007-tlc-runner-and-lock-cache.md](./stage1/007-tlc-runner-and-lock-cache.md) | `scripts/fetch-tla2tools.ps1`（SHA-256 锁定 `tla2tools.jar`）+ `internal/tlcrunner`（Docker/Podman 容器化 `tlc2.TLC`、LF 归一化 `proofs.lock.json` 0 秒命中与静态 `.tla` 夹具验证） | `SWU = 10` (M) |
| **`008`** | [008-specgen-tla-codegen-and-formal-tests.md](./stage1/008-specgen-tla-codegen-and-formal-tests.md) | `tools/specgen` TLA+ 后端：`gen_tla.go`（`*.tla` + `*.cfg`）、`--tla-out`/`--verify` CLI、`scripts/verify-tla.ps1` 及真实 `tlc2.TLC` 正例与负控变异阻断测试 | `SWU = 12` (M) |

---

## 二、后续演进方向（按需分阶段立项，不预设死板阶段号）

Stage 1 完成后，按以下架构依赖序灵活开启后续阶段（每阶段立项时再按 `SWU <= 12` 切分微切片）：

1. **纯确定性认知、空间树与维基治理领域核（L1 `internal/domain`）**
   - 动态数据化本体词表与 Mangle 规则校验（`codeberg.org/TauCeti/mangle-go v0.7.0` + `provenance`）；
   - `2P-Set` 撤回树、故障 Agent 批次一键回退（`BatchID` 批量墓碑）、`CitesObsIDs` 独立目击根折叠、`ScopedMention` 可逆聚类与时间切面回放；
   - 空间目录树向下继承、单向上提（Hoist）、零大模型叶空间拆分搬迁、`RO/RW` 软链接单宿主投影、`< 5ms` 实体关联图预览（含超节点折叠与 LCA 计算）；
   - 双主体（`User` vs `Agent Identity`）层级权限交集、目录三档 `AgentMode`（`READ_ONLY` / `REVIEW_REQUIRED` 待批注修订卡 / `AUTOPILOT`）与 `PrincipleCard` 纯裁决。

2. **TLA+ 模型先行的三大核心 Dapr Actor 与跨 Actor 联合验证（L2 `internal/actor/*`）**
   - `SpaceCatalogActor("global")`、`SpaceActor(space_path)`、`EventJournalActor("global")` 单兵状态机规格与 TLC 验证；
   - 针对 `erya` 真实跨 Actor 协议（实体上提/软链接写穿投影、Outbox 到 `EventJournal` 游标无间隙交接）补充 `tools/specgen --compose` 联合规约并在真实 `daprhost` 下跑通联调。

3. **REST + WebSocket 控制面与旁路全局检索投影（L3-1 `internal/server` + `internal/search`）**
   - 双主体鉴权、防回填缓存、空间/词表/入账/修订历史/待批队列/Agent 批量回退/`< 5ms` 实体图预览 REST API；
   - 原生游标事件订阅流 `/api/v1/events/{poll,stream}`（支持 `--space` 前缀过滤，直供 CLI 与未来 `nerv` `signal`）；
   - 消费事件流的 `SearchProjection` SPI（单机内置 **SQLite FTS5**，预留集群版 **PostgreSQL 全文+`pgvector` / 二合一混合搜索引擎** 插件位，强制自由关键词搜索 100% 静默权限裁剪 + Vault Fence 差集排除）。

4. **`erya` CLI 先行闭环（L3-2 `cmd/erya` + `internal/cli`）**
   - 交付唯一二进制 `cmd/erya`：`erya server`、空间/软链接/上提预览/入账/撤回/批注审批/Agent 批量回退/全局搜索子命令，以及输出纯净单行 NDJSON、断线携 `cursor` 自愈续传的 **`erya events watch`**。

5. **MCP 控制面与 SEP-3415 事件驱动扩展（L3-3 `internal/mcpserver`）**
   - `/mcp` Streamable HTTP、`erya mcp stdio` 本地桥接，1:1 暴露读写/预览/搜索 Tools & Resources 及 SEP-3415 `events/list` / `poll` / `stream` + Standard Webhooks `v1`。

6. **WebUI 可视化工作台（L3-4 `web/` —— 🔒 Google Stitch UI 设计硬前置门禁）**
   - **必须先由用户使用 Google Stitch 完成并确认 UI 设计后方可启动**：实现维基式词条/修订历史 Diff/待批注队列视图、空间树与软链接导航、交互式实体关联与 Mangle 证据溯源图谱、实时认知事件流工作台。
