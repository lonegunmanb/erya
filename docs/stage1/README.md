# 阶段一（Stage 1）开发总纲：L0 受控 Actor 运行时与双端 TLA+ 形式化工具链

> **面向开发 Agent 的强制阅读说明**：
> Stage 1 包含 **8 个按序递进的保姆级微切片（`001`–`008`，每片严格 `SWU <= 12`）**。在为任一切片执行 `/speckit-specify`、`/speckit-plan`、`/speckit-tasks` 或 `/speckit-implement` 之前，**必须完整阅读本总纲与对应编号的分片蓝图**，严格按给定的包路径、结构体签名与必测 Red/Adversarial 用例逐字落地，**严禁合并多个分片、严禁往 `cmd/` 下添加任何内部工具、严禁引入 `github.com/lonegunmanb/sofa` 依赖**。

---

## 1. Stage 1 边界（做什么 vs 绝对不做什么）

- **Stage 1 目标**：构建 `erya` 专属、零业务耦合的 **L0 基础设施层**——包括领域纯度静态检查器（`tools/hookspurity`）、双主体协议信封（`internal/protocol`）、编译期状态机标记原语（`internal/actorspec`）、单键原子持久化 Actor 运行时与免 `daprd` 内存测试底座（`internal/actorrt` + `MemHarness`）、每键有序接力发件箱总线（`internal/relay`）、本地 SQLite/Postgres `scheduler + daprd` 生命周期托管（`internal/daprhost`）、容器化 TLC 模型检验运行器与锁缓存（`internal/tlcrunner` + `proofs.lock.json`），以及受限原生 Go AST 到生产 Go 与标准 TLA+ 的双端同源编译器（`tools/specgen`）。
- **Stage 1 严禁触碰的范围（Out of Scope）**：
  - 不编写 L1 认知与空间树业务领域逻辑（`mangle-go` 推理、空间继承、软链接留给下一阶段）；
  - 不创建顶层 `cmd/` 下的任何二进制（开发期工具一律放在 `tools/` 下通过 `go run ./tools/...` 或 `go test` 调用）；
  - 不编写跨 Actor 的硬编码 `--compose` 联合模板（等业务 Actor 规格落地后再按 `erya` 真实交互模式补充）；
  - 不启动 HTTP REST / WebSocket / CLI / MCP / WebUI。

---

## 2. Stage 1 统一源码目录布局

所有 Stage 1 分片共同演进以下目录结构，**禁止自创平级重复包名或改变文件归属**：

```text
erya/
├── internal/
│   ├── protocol/                   # [001] 双主体 CallerPrincipal、OutboxEnvelope、WakeEnvelope、Publisher、状态表与毒丸分类
│   ├── actorspec/                  # [002] contracts/actors/*_spec.go 专用的零运行时编译期标记原语
│   ├── actorrt/                    # [002] 单键 PersistedEnvelope、SaveAtomic(失败 Flush)、FlushHeadOutbox、AckOutbox、MemHarness、with_tla 轨迹
│   ├── relay/                      # [003] 每 Actor 键有序 RelayBus、单飞合并 WakeBus、NewTurnLockedInvoker 与 NewInMemoryBus
│   ├── daprhost/                   # [004] Dapr 1.19 scheduler + daprd 托管、双端随机 Token、默认 state.sqlite(cleanupInterval=0s) + state.postgresql v2
│   └── tlcrunner/                  # [007] 容器化 Docker/Podman tlc2.TLC 运行器、LF 归一化 SHA-256 指纹与 proofs.lock.json 0s 增量跳过
├── tools/
│   ├── hookspurity/                # [001] go/analysis HP001-HP005 纯度检查器 (守护 internal/domain 与 internal/actor/*/domain)
│   │   └── cmd/
│   │       └── hookspurity/        # [001] go run ./tools/hookspurity/cmd/hookspurity 入口 (绝不放入顶层 cmd/)
│   ├── specgen/                    # [005, 006, 008] 冻结 ActorSpecIR、go/packages 解析、[SPEC001..007] 校验、gen_go.go 与 gen_tla.go
│   │   └── cmd/
│   │       └── specgen/            # [006, 008] go run ./tools/specgen/cmd/specgen 入口 (绝不放入顶层 cmd/)
│   └── tla/
│       └── tla2tools.jar           # [007] 锁定 SHA-256 的官方 TLA+ v1.7.1 工具包 (由 scripts/fetch-tla2tools.ps1 拉取并加 .gitignore)
└── scripts/
    ├── check-go-quality.go         # 全局统一质检门禁 (gofmt + go vet + golangci-lint + hookspurity + deadcode + 完整测试 + 按需 TLA+ 证明)
    ├── fetch-tla2tools.ps1         # [007] 幂等拉取并强校验 tla2tools.jar SHA-256
    └── verify-tla.ps1              # [008] 一键重生成漂移检查 + proofs.lock.json 增量 TLC 验证脚本
```

> **全局质检统一收口命令**：任意分片开发完毕提交前，必须执行 `go run ./scripts/check-go-quality.go` 并确保退出码为 `0`（该程序会自动探测本机 C 编译器决定是否启用 `-race`，并强制执行 `golangci-lint` 与 `golang.org/x/tools/cmd/deadcode` 零死代码检查；禁止留存任何测试和主入口均不可达的孤儿函数）。

---

## 3. 微切片依赖顺序与 SWU 审计表（单片严格 `SWU <= 12`）

> **为什么 `007`（`tlcrunner`）排在 `008`（`gen_tla.go`）之前**：先在 `007` 用 15 行手写静态 `.tla/.cfg` 夹具把容器化 `tlc2.TLC` 与 `proofs.lock.json` 跑通，随后 `008` 编写 `gen_tla.go` 时就能在**同一分片内直接调用真实 `tlc2.TLC` 做语法、安全性、活性与变异负控验证**，绝不盲写 TLA+ 生成器！

```mermaid
flowchart LR
    S001["001: hookspurity + protocol<br/>(SWU = 8)"] --> S002["002: actorspec + actorrt/MemHarness<br/>(SWU = 11)"]
    S002 --> S003["003: relay 总线与自调用防死锁<br/>(SWU = 9)"]
    S002 --> S004["004: daprhost (SQLite/PG)<br/>(SWU = 10)"]
    S002 --> S005["005: specgen IR + 解析 + [SPEC001..007]<br/>(SWU = 11)"]
    S003 --> S006["006: specgen Go 后端 + MemHarness 闭环<br/>(SWU = 11)"]
    S005 --> S006
    S001 --> S007["007: tlcrunner + proofs.lock.json<br/>(SWU = 10)"]
    S006 --> S008["008: specgen TLA+ 后端 + TLC 正负控验证<br/>(SWU = 12)"]
    S007 --> S008
```

| 分片 | C | B | L | S | G | SWU | 等级 | 验收测试级别 |
| :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **`001`** | 3 | 2 | 0 | 3 | 0 | **8** | S | Tier 1 (`analysistest` + 协议五轴对抗单测) |
| **`002`** | 4 | 3 | 0 | 4 | 0 | **11** | M | Tier 1 (`MemHarness` 脏写回滚、前置提醒、`-race` 与 `with_tla`) |
| **`003`** | 3 | 2 | 0 | 4 | 0 | **9** | M | Tier 1 (`NewInMemoryBus` 接力保序、单飞合并、自调用防死锁) |
| **`004`** | 3 | 3 | 0 | 2 | 2 | **10** | M | Tier 1 (组件 YAML 生成) + Tier 2 (`scheduler + daprd` SQLite 启停) |
| **`005`** | 4 | 2 | 0 | 5 | 0 | **11** | M | Tier 1 (正例 Stage 切分 + `[SPEC001]`–`[SPEC007]` 全反例表) |
| **`006`** | 3 | 3 | 0 | 3 | 2 | **11** | M | Tier 1 (生成 Actor 编译通过 + `MemHarness` & `InMemoryBus` 闭环) |
| **`007`** | 3 | 2 | 0 | 3 | 2 | **10** | M | Tier 1 (锁指纹与 CRLF 归一化) + 容器 TLC 静态 `.tla` 正反夹具验证 |
| **`008`** | 3 | 3 | 0 | 4 | 2 | **12** | M | Tier 1 (TLA+ 渲染) + 容器 TLC 正例 & 4 类负控变异阻断测试 |
