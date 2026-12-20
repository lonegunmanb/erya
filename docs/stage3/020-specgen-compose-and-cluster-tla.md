# 分片 020：跨 Actor 联合形式化验证（`tools/specgen --compose` 与 `EryaCluster` 联合 TLA+ 证明）

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../roadmap.md](../roadmap.md) Stage 3 要求。
> **前置依赖**：`017`（`EventJournal`）、`018`（`SpaceCatalog`）、`019`（`Space`）与 Stage 1（`tools/specgen`、`internal/tlcrunner`）。
> **工作量预算**：`C=3, B=2, L=1 (≈900 LOC touched in specgen), S=3, G=2 (TLA+) => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`017`–`019` 证明了每个 Actor 单兵状态机的安全性与活性；本分片为 `tools/specgen` 补齐轻量、零硬编码模板的 **`--compose` 跨 Actor 联合验证后端**，将 `SpaceActor`、`SpaceCatalogActor` 与 `EventJournalActor` 真实存在的跨节点 `Outbox` 交接协议放进同一份 `EryaCluster.tla` 中交由真实容器 `tlc2.TLC` 穷举证明：
1. **声明式联合规约解析（`tools/specgen/compose.go`）**：解析 `contracts/actors/*_compose.go` 中的 `//erya:compose` 与 `//erya:channel` 指令，自动校验每条跨 Actor 通道的 `from_actor` / `to_actor` / `boundary` / `to_method` 均在对应单兵 `ActorSpecIR` 中真实声明（Fail-Closed，绝不静默忽略拼错的方法名！）。
2. **有穷跨 Actor 联合 TLA+ 生成器（`tools/specgen/gen_compose_tla.go`）**：为 `EryaCluster` 生成带共享发件箱中继通道（`ch_space_to_journal`、`ch_space_to_catalog`、`ch_host_to_via`、`ch_catalog_to_journal`）、重试与幂等消账弱公平性（`WF_vars`）及 `QuiescentIdle` 稳态分支的 `EryaCluster.{tla,cfg}`，证明两条跨 Actor 核心性质：
   - **安全性 `InvJournalCursorMatchesAckedOutbox`**：凡已从发送方 `Outbox` 消账的 `SPACE_TO_JOURNAL` 消息，必然已被 `EventJournalActor` 持久化记录（绝无“发件箱已清空但日志未入账”的数据黑洞！）；
   - **活性 `LiveCrossActorPipelineConverges`**：`SpaceActor` 落账触发的日志投递与软链接写穿投影，在弱公平性下必然最终送达目标 Actor 并清空通道，无跨 Actor 互锁死锁！
3. **CLI 与 `scripts/verify-tla.ps1` 接入 + 负控变异测试**：扩展 `tools/specgen/cmd/specgen/main.go` 支持 `--compose <path>`，在 `scripts/verify-tla.ps1` 中同步校验 `contracts/actors/*_compose.go` 并纳入 `proofs.lock.json`；在 `compose_test.go` 中包含 **1 组负控变异测试**（模拟丢失 `Outbox` 确认前提前删队首或断开通道投递，断言真实 `tlc2.TLC` 必须报错抓出反例！）。

---

## 2. 精确文件清单（共 8 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `tools/specgen/compose.go` | `specgen` | `ComposeIR`、`ComposeActorRef`、`ComposeChannel`、`LoadAndValidateCompose` |
| Create | `tools/specgen/gen_compose_tla.go` | `specgen` | `GenerateComposeTLA(c *ComposeIR) (tlaBytes, cfgBytes []byte, err error)` |
| Modify | `tools/specgen/cmd/specgen/main.go` | `main` | 增加 `--compose <path>` 参数，支持 `--tla-out`、`--check`、`--verify` 与 `proofs.lock.json` |
| Modify | `scripts/verify-tla.ps1` | — | 自动扫描 `contracts/actors/*_compose.go` 并调用 `specgen --compose ... --verify` |
| Create | `contracts/actors/erya_cluster_compose.go` | `actors` | 声明 `EryaCluster` 联合三大 Actor 与 4 条跨节点 Outbox 通道 |
| Create (Gen) | `verification/tla/generated/EryaCluster.tla` & `.cfg` | — | 由 `specgen --compose` 生成并更新 `proofs.lock.json` |
| Create | `tools/specgen/compose_test.go` | `specgen_test` | 解析校验反例、真实容器 TLC `EryaCluster` 正例穷举 + 负控变异必败测试 + `TestCompose_Adversarial` |

---

## 3. 保姆级实现细则（冻结指令语法与状态空间控制）

### 3.1 `contracts/actors/erya_cluster_compose.go` 冻结声明语法

```go
package actors

//erya:compose name=EryaCluster max_in_flight=2
//erya:member name=Space spec=contracts/actors/space/space_spec.go
//erya:member name=SpaceCatalog spec=contracts/actors/catalog/space_catalog_spec.go
//erya:member name=EventJournal spec=contracts/actors/journal/event_journal_spec.go
//erya:channel name=SpaceToJournal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch
//erya:channel name=CatalogToJournal from=SpaceCatalog to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch
//erya:channel name=SpaceToCatalog from=Space to=SpaceCatalog boundary=SPACE_TO_CATALOG method=SyncFootprint
//erya:channel name=CatalogToSpace from=SpaceCatalog to=Space boundary=CATALOG_TO_SPACE method=ReceiveProjection
//erya:channel name=HostToViaProj from=Space to=Space boundary=SYMLINK_PROJECTION method=ReceiveProjection
```
- `LoadAndValidateCompose(composeFile string) (*ComposeIR, error)`：
  1. 解析上述注释指令，对每个 `//erya:member` 调用 `LoadAndValidate(specPath)` 加载其 `ActorSpecIR`；
  2. 对每条 `//erya:channel` 交叉验证：`from` 成员的 `ActorSpecIR` 中必须实际存在发射 `(boundary, to.ActorType, method)` 的 `StmtEmit` 节点，且 `to` 成员的 `ActorSpecIR` 中必须存在非只读 `//erya:rpc` 方法 `method`（违者报 `[SPEC007]` 精确行号错误！）。
- **状态空间有穷控制（确保 TLC `< 10s` 完成穷举！）**：
  - `GenerateComposeTLA` 抽象出每条 `ComposeChannel` 的两态在途模型：`outbox_<ch> \in 0..max_in_flight`（发送方持久化待确认数）、`acked_<ch> \in 0..max_in_flight`（已消账数）、`delivered_<ch> \in 0..max_in_flight`（目标 Actor 已幂等落账数）与 `via_epoch \in 0..max_in_flight`；
  - 模拟真实 `RelayBus` 三种行为：① 发送方入队（`outbox < max_in_flight`）；② 投递给目标 Actor（幂等重复投递 `delivered` 不超计，首次投递 `delivered' = delivered + 1` 并向发送方回执 `AckOutbox` 减 `outbox`、增 `acked`，加 `WF_vars`）；③ 瞬时故障重试（不减 `outbox`、不加公平性）；
  - `.cfg` 中**零 `CONSTRAINT`**，显式验证 `INVARIANT TypeOK`、`INVARIANT InvAckedNeverExceedsDelivered`（`acked_<ch> <= delivered_<ch>` 对全部 4 条通道成立）与 `PROPERTY LiveAllOutboxEventuallyDrained`（`outbox_<ch> > 0 ~> outbox_<ch> = 0`）+ `-deadlock`（带 `QuiescentIdle`）！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestCompose_EryaClusterPassesRealTLCAndLockCache`：对 `contracts/actors/erya_cluster_compose.go` 执行 `LoadAndValidateCompose` → `GenerateComposeTLA` → `tlcrunner.Verify`，断言真实容器 TLC 零错误通过且二次验证 0s 命中 `proofs.lock.json`；
2. `TestCompose_NegativeControlBrokenAckFailsTLC`：变异生成“未送达目标即提前消账（`acked > delivered`）”或“断开目标消费”的坏模型，断言真实容器 `tlc2.TLC` 100% 失败并精准报出 `Invariant` / `Temporal properties` 违例；
3. `TestCompose_Adversarial`：覆盖通道引用不存在成员、`from` Actor 实际未 `Emit` 该 `boundary`/`method`、重复通道名全部 Fail-Closed 报 `[SPEC007]`。

```powershell
pwsh -NoProfile -File ./scripts/verify-tla.ps1
go run ./scripts/check-go-quality.go
```
