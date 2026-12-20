# 阶段三（Stage 3）开发总纲：L2 TLA+ 模型先行的三大核心 Dapr Actor、跨 Actor 联合验证与集群宿主（`internal/actor/*` + `internal/actorhost`）

> **面向开发 Agent 的强制阅读说明**：
> Stage 3 包含 **5 个按序递进的保姆级微切片（`017`–`021`，每片严格 `SWU <= 12`）**，承接已完工的 Stage 1（L0 运行时与 `tools/specgen`）与 Stage 2（L1 `internal/domain`）。在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 之前，**必须完整通读本总纲与对应分片蓝图**，严禁手改 `*.gen.go` 与 `verification/tla/generated/*.{tla,cfg}`，每片收尾必须通过 **`go run ./scripts/check-go-quality.go`**（含自动触发的 `scripts/verify-tla.ps1` 增量 TLC 验证）。

---

## 1. Stage 3 定位与五大保命铁律（违反任意一条必被 `specgen` / `hookspurity` / `check-go-quality.go` 拦截！）

Stage 3 将 Stage 2 的三个纯确定性领域核（`domain.JournalState`、`domain.CatalogState`、`domain.SpaceState`）装入受 TLA+ 形式化验证保护的三大 Dapr Actor（**`EventJournalActor("global")`**、**`SpaceCatalogActor("global")`**、**`SpaceActor(space_path)`**），补齐针对 `erya` 真实跨 Actor 协议的 `tools/specgen --compose` 联合规约检验，并交付双模式集群装配宿主 `internal/actorhost`（Tier 1 零外部进程 `MemCluster` + Tier 2 真实 `daprhost` SQLite `DaprActorHost`），让下一阶段的 `REST + WebSocket`、`erya` CLI 与 `MCP` 直接以极简调用接入。

### 🔴 开发 Agent 必守的五条静态与形式化铁律

1. **严禁在 `contracts/actors/*/*_spec.go` 中给 `domain_state=` 写带包前缀的类型名，且不同包名必须分子目录存放**：
   - 每个 Actor 规约独立放在 **`contracts/actors/<name>/<actor>_spec.go`**（如 `contracts/actors/journal/event_journal_spec.go`，杜绝 Go 同目录多包名编译报错！），并由 `scripts/verify-tla.ps1` 用 `-Recurse` 递归扫描；
   - `tools/specgen/gen_go.go` 会生成 `func default<DomainType>() <DomainType>`，因此必须在 `internal/actor/<name>/types.go` 定义无包前缀类型名（`JournalDomain` / `CatalogDomain` / `SpaceDomain`，均为带值接收者 `Clone()` 的纯值结构体或类型别名），并在 `//erya:actor_spec` 中写 `domain_state=<Name>Domain`！
2. **纯业务逻辑适配层必须放在 `internal/actor/<name>/domain/`（自动受 `tools/hookspurity` 守护！）**：
   - 生成的 Actor 壳（`domain_iface.gen.go`、`<name>_actor.gen.go`、`types.go`）放在 `internal/actor/<name>/`（绝不导入 `internal/actor/<name>/domain`，零循环依赖）；
   - 实现 `<Name>DomainLogic` 的适配器放在 `internal/actor/<name>/domain/logic.go`——该路径精确匹配 `tools/hookspurity` 的 `*/internal/actor/*/domain` 规则，因此 `Logic` 结构体**只允许持有只读标量（或 `*slog.Logger`），严禁持有 `map`/`slice` 或可变字段**，且严禁导入 `context`/`sync`/`os`/`time.Now()`！
3. **`contracts/actors/*/*_spec.go` 语法铁律（对照 `tools/specgen` 实测约束）**：
   - 整数默认值**严禁加引号**（必须写 `//erya:default=1`、`//erya:default=0`，否则 `[SPEC001]` 报错！）；
   - 整数自增必须写成 **`s.ctrl.Epoch = s.ctrl.Epoch + 1`**（`parser.go` 拒绝 `++` 和 `+=` 报 `[SPEC002]`；`.golangci.yml` 已对 `contracts/actors/` 豁免 `gocritic: assignOp`）；
   - 外部入参结构体中的富 Go 业务字段（如 `Principal protocol.CallerPrincipal`、`Mutation domain.WriteMutation`、`Events []domain.CognitiveEvent`）**无需加 `//tla:set_of`**，仅被 spec 方法体逻辑引用的有界控制标量字段才加 `//tla:set_of=...`；
   - 动作方法需要返回由 `DomainLogic` 构造的完整业务响应时，使用 **`return actorspec.DomainResp[RespType]()`**；
   - 富业务出站载荷（完整 `[]domain.CognitiveEvent`、`[]domain.BaselineFact`、断链 `SymlinkDef`）由 `domain/logic.go` 暂存在 `CatalogDomain`/`SpaceDomain` 的纯值字段中，并由 `actorrt.Config.TransformOutgoing` 在 `Outbox` 投递前装配——**绝不把大载荷塞进 TLA+ `s.Emit` 导致状态爆炸，也绝不手改 `*_actor.gen.go`**！
4. **严禁手改生成文件 + 必写字节漂移守护测试**：
   - 每次修改 `contracts/actors/*_spec.go` 后必须运行 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out verification/tla/generated`；每个 Actor 的 `logic_test.go` 必须包含 `TestGeneratedGoMatchesSpec` 断言 `*.gen.go` 与 `specgen.GenerateGo` 输出逐字节一致。
5. **`proofs.lock.json` 缓存与 `deadcode` 零孤儿纪律**：
   - **默认严禁传 `--force` / `-Force`**，依赖 `verification/tla/generated/proofs.lock.json` LF 归一化 SHA-256 增量跳过；所有新增导出函数必须被对应单测覆盖，确保 `go run ./scripts/check-go-quality.go` 中的 `deadcode -test -json ./...` 零报错。

---

## 2. Stage 3 统一源码目录布局

```text
erya/
├── contracts/
│   └── actors/
│       ├── journal/event_journal_spec.go   # [017] EventJournalActor("global") 受限 Go 模型规约 (package journal)
│       ├── catalog/space_catalog_spec.go   # [018] SpaceCatalogActor("global") 受限 Go 模型规约 (package catalog)
│       ├── space/space_spec.go             # [019] SpaceActor(space_path) 受限 Go 模型规约 (package space)
│       └── erya_cluster_compose.go         # [020] 三大 Actor 跨节点 Outbox/写穿投影联合规约 (package actors)
├── internal/
│   ├── actor/
│   │   ├── journal/
│   │   │   ├── types.go                    # [017] type JournalDomain = domain.JournalState
│   │   │   ├── domain_iface.gen.go         # [017] specgen 生成 (禁止手改)
│   │   │   ├── event_journal_actor.gen.go  # [017] specgen 生成 (禁止手改)
│   │   │   └── domain/
│   │   │       ├── logic.go                # [017] hookspurity 守护的纯适配实现
│   │   │       └── logic_test.go           # [017] MemHarness + 漂移检测 + 对抗矩阵
│   │   ├── catalog/
│   │   │   ├── types.go                    # [018] type CatalogDomain = domain.CatalogState
│   │   │   ├── domain_iface.gen.go         # [018] specgen 生成
│   │   │   ├── space_catalog_actor.gen.go  # [018] specgen 生成
│   │   │   └── domain/
│   │   │       ├── logic.go                # [018] hookspurity 守护的纯适配实现
│   │   │       └── logic_test.go           # [018] MemHarness + 漂移检测 + 对抗矩阵
│   │   └── space/
│   │       ├── types.go                    # [019] type SpaceDomain = domain.SpaceState
│   │       ├── domain_iface.gen.go         # [019] specgen 生成
│   │       ├── space_actor.gen.go          # [019] specgen 生成
│   │       └── domain/
│   │           ├── logic.go                # [019] hookspurity 守护的纯适配实现
│   │           └── logic_test.go           # [019] MemHarness + 漂移检测 + 对抗矩阵
│   └── actorhost/                          # [021] 三大 Actor 统一宿主装配 (MemCluster + DaprActorHost)
├── tools/
│   └── specgen/
│       ├── compose.go                      # [020] *_compose.go 解析与跨 Actor 通道绑定
│       ├── gen_compose_tla.go              # [020] 跨 Actor 联合 TLA+/.cfg 生成器
│       └── compose_test.go                 # [020] 正例与跨 Actor 断链负控变异 TLC 测试
└── verification/
    └── tla/
        └── generated/                      # [017..020] EventJournal / SpaceCatalog / Space / EryaCluster .{tla,cfg} + proofs.lock.json
```

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 12`，严禁单片合并两个 Actor）

```mermaid
flowchart LR
    S017["017: EventJournalActor<br/>(SWU = 9)"] --> S018["018: SpaceCatalogActor<br/>(SWU = 11)"]
    S017 --> S019["019: SpaceActor<br/>(SWU = 12)"]
    S018 --> S019
    S018 --> S020["020: specgen --compose 联合验证<br/>(SWU = 11)"]
    S019 --> S020
    S017 --> S021["021: internal/actorhost 双模式宿主<br/>(SWU = 10)"]
    S018 --> S021
    S019 --> S021
```

| 分片 | C | B | L | S | G | SWU | 等级 | 核心验收闭环 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`017`** | 3 | 2 | 0 | 2 | 2 | **9** | M | `EventJournalActor` TLA+ 穷举证明 + `MemHarness` 幂等入账/纪元轮换/权限裁剪轮询 |
| **`018`** | 4 | 2 | 0 | 3 | 2 | **11** | M | `SpaceCatalogActor` TLA+ 协调互斥与超时活性证明 + 目录/软链接/足迹同步 `MemHarness` |
| **`019`** | 4 | 3 | 0 | 3 | 2 | **12** | M | `SpaceActor` TLA+ 投影队列排空活性证明 + 三档入账/批注/Bot 回退/软链接接收 `MemHarness` |
| **`020`** | 3 | 2 | 1 | 3 | 2 | **11** | M | `specgen --compose` 跨三大 Actor 联合 TLA+ 生成、`verify-tla.ps1` 接入与负控变异必败测试 |
| **`021`** | 3 | 3 | 0 | 2 | 2 | **10** | M | `MemCluster` 三 Actor `InMemoryBus`+防死锁全链路联调 + Tier 2 真实 `daprhost` SQLite 冷重启恢复 |
