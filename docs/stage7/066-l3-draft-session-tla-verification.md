# 切片 066：L3 `DraftSession` 独立 TLA+ 形式化规约与 TLC 并发验证

> **所属阶段**：Stage 7 · Wave C（L3 独立形式化验证）  
> **前置依赖**：切片 `064`  
> **工作量预算**：`C=2, B=1, L=0 (scripts/verify-tla.go ≈220 LOC), S=3, G=2 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

落实第 11.6 节的独立形式化验证契约——**在 L3 独立建模并穷举验证 `DraftSession` 并发协作协议，严禁将编辑器状态空间混入 L2 `SpaceActor` / `EventJournalActor` 的 `--compose` 联合模型，且不污染面向 Actor 代码生成的 `tools/specgen`**：
1. **独立 L3 `DraftSession.tla` 模型（`verification/tla/draftsession/`）**：
   - 鉴于 `scripts/verify-tla.go:191-210` 的 `discoverSpecs` 仅扫描 `contracts/actors/` 下的 Actor Go-AST 规约，本片直接编写标准独立 TLA+ 模型 `verification/tla/draftsession/DraftSession.tla` 与 `DraftSession.cfg`（零改动 `tools/specgen` 与 `contracts/actors/`）；
   - 抽象建模：浏览器未确认本地操作、MCP 带 `operation_id` 语义补丁、服务端 SQLite 单事务定序、有界环形增量日志裁剪、独立保留的幂等回执、网络 ACK 丢失、服务端崩溃重启、以及双版本 CAS 发布冻结提案快照。
2. **接入 `scripts/verify-tla.go` 与 `proofs.lock.json` 缓存**：
   - 在 `scripts/verify-tla.go` 新增 `discoverStandaloneTLA` 扫描 `verification/tla/draftsession/*.tla`，复用既有 `tlcrunner.Verify` 与 `proofs.lock.json` LF-normalized SHA-256 缓存机制。
3. **四条安全不变式与负控变异测试**：
   - `NoLostConfirmedUpdate`：任何已向客户端确认或已提交的修改绝不因并发覆盖或重启丢失；
   - `NoDuplicateReplayOnLostAck`：ACK 丢失且增量环被裁剪后，经由独立回执核实与 `410` 三方合并绝不产生重复写入；
   - `NoStaleOrABAAutoRebase`：增量历史裁剪后或区间曾被触碰时绝不放行旧 `base_rev` 自动重定基；
   - `PublishedSnapshotImmutable`：双版本 CAS 冻结后的待审提案快照不受草稿后续写入影响。

**严禁触碰**：`contracts/actors/*`、`tools/specgen/*`、`internal/domain/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `verification/tla/draftsession/DraftSession.tla` | 新增文件：L3 `DraftSession` 独立 TLA+ 协议规约与四条安全不变式。 |
| `verification/tla/draftsession/DraftSession.cfg` | 新增文件：有界状态空间模型检验配置。 |
| `scripts/verify-tla.go` | 增量扩展扫描 `verification/tla/draftsession/` 独立 TLA+ 模型并纳入 `proofs.lock.json`（存量 ≈220 LOC）。 |
| `verification/tla/generated/proofs.lock.json` | 更新指纹缓存锁文件，纳入 `DraftSession`。 |
| `internal/tlcrunner/draft_session_tla_test.go` | 新增文件：正例证明与负控变异捕获测试（`-tags=with_tla`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `tlc_proves_draft_session_invariants`：容器 TLC 穷举通过全部 4 条安全不变式，生成并锁定 `proofs.lock.json`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `tlc_catches_lost_ack_duplicate_replay_mutation`：负控变异关闭独立回执表 -> TLC 必报 `NoDuplicateReplayOnLostAck` 反例轨迹。
2. `tlc_catches_pruned_history_aba_mutation`：负控变异允许裁剪后继续自动重定基 -> TLC 必报 `NoStaleOrABAAutoRebase` 反例。

### 3.3 对抗性与边界测试（`TestDraftSessionTLA_Adversarial`）
- **L2 零耦合校验**：验证 `contracts/actors/` 与 `tools/specgen/` 零改动，原有 L2 `compose` 证明缓存零失效。

---

## 4. 验收门禁

1. `go run ./scripts/verify-tla.go` 与 `go run ./scripts/check-go-quality.go` 全绿。
