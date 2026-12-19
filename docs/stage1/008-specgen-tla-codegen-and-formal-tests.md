# 分片 008：`tools/specgen` TLA+ 后端（`gen_tla.go`）、`verify-tla.ps1` 与 TLC 负控变异验证

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [005-specgen-ir-parser-and-validator.md](./005-specgen-ir-parser-and-validator.md)、[006-specgen-go-codegen.md](./006-specgen-go-codegen.md)、[007-tlc-runner-and-lock-cache.md](./007-tlc-runner-and-lock-cache.md)。
> **前置依赖**：`005`（`ActorSpecIR`）、`006`（`specgen` Go 后端与 CLI）、`007`（`internal/tlcrunner` + `tla2tools.jar`）。
> **工作量预算**：`C=3, B=3, L=0 (0 LOC), S=4, G=2 => SWU=12`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

作为 Stage 1 的收官分片，本分片基于 `005` 冻结的 `ActorSpecIR` 与 `007` 已跑通的容器化 `tlcrunner`，交付同源 TLA+ 代码生成器 `tools/specgen/gen_tla.go`、CLI `--tla-out`/`--verify` 串联、一键验证脚本 `scripts/verify-tla.ps1`，并用真实 `tlc2.TLC` 完成**正例穷举通过 + 4 类故意注入并发缺陷的负控变异阻断测试**：
1. **`GenerateTLA(ir *ActorSpecIR, opts TLAGenOptions) ([]byte, []byte, error)`**：同源渲染 `<SpecName>.tla` 与 `<SpecName>.cfg`（严格有穷状态空间、无 `CONSTRAINT` 伪剪枝、具备弱公平性 `WF_vars` 与静默稳态 `QuiescentIdle`）。
2. **CLI 补完与一键门禁脚本 `scripts/verify-tla.ps1`**：在 `tools/specgen/cmd/specgen/main.go` 接通 `--tla-out`、`--verify`、`--lock-file`、`--force`（默认 `false`！）；提供 `scripts/verify-tla.ps1` 校验生成文件零漂移并执行增量锁验证。
3. **真实 TLC 负控变异测试（`formal_negative_control_test.go`）**：用事实证明生成的 TLA+ 模型**绝非空洞永真式**——一旦变异删掉跨阶段 `Require` 守卫、删掉 `WakeSelf`、制造阶段卡死或越界入队，真实容器 `tlc2.TLC` 必须 100% 报错抓出反例迹！

---

## 2. 精确文件清单（共 5 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `tools/specgen/gen_tla.go` | `specgen` | `TLAGenOptions`、`GenerateTLA`：从 `ActorSpecIR` 渲染 `<SpecName>.tla` 与 `<SpecName>.cfg` |
| Modify | `tools/specgen/cmd/specgen/main.go` | `main` | 接入 `--tla-out <dir>`、`--verify`、`--lock-file <path>`、`--jar <path>`、`--force` |
| Create | `scripts/verify-tla.ps1` | — | 一键检查 `contracts/actors/*_spec.go`（若存在）及参考规约重生成一致性与 `proofs.lock.json` 增量 TLC 门禁 |
| Create | `tools/specgen/gen_tla_test.go` | `specgen_test` | TLA+ 语法结构渲染单测、`--check` 漂移检测与 `TestGenTLA_Adversarial` |
| Create | `tools/specgen/formal_negative_control_test.go` | `specgen_test` | 真实容器 `tlc2.TLC` 正例穷举 + `proofs.lock.json` 缓存命中 + **4 类负控变异必败测试** |

---

## 3. 保姆级 TLA+ 翻译细则（避开全部 TLC 状态爆炸与活性假绿陷阱！）

### 3.1 `GenerateTLA` 冻结签名

```go
package specgen

type TLAGenOptions struct {
	ModuleName string // 为空默认取 ir.SpecName
}

// GenerateTLA renders <ModuleName>.tla and <ModuleName>.cfg.
func GenerateTLA(ir *ActorSpecIR, opts TLAGenOptions) (tlaBytes []byte, cfgBytes []byte, err error)
```

---

### 3.2 六条 TLA+ 建模铁律（逐条严格实现！）

1. **状态变量集 `vars` 与有穷发件箱（严禁把单调递增 `NextOutboxSeq` 放进 TLA+！）**：
   - `EXTENDS Naturals, Sequences, FiniteSets, TLC`
   - 包含：① 所有 `ir.CtrlFields`（转 `snake_case`）；② `outbox`（FIFO 序列 `<< ... >>`，元素为记录 `[boundary |-> ..., target_actor |-> ..., target_id |-> ..., target_method |-> ..., payload |-> [...]]`——**不带任何自增序号字段**，保证有穷可收敛！）；③ `network`（已发出待消费消息集合）；④ `reminders`（`\subseteq ReminderNames`）；⑤ 对每个含 `len(Stages) > 1` 的动作生成阶段计数器 `sf_<act>_pc \in {"IDLE", "STAGE_1", ...}` 及跨阶段锁定的请求/局部变量；⑥ 对每个被 `WakeSelf` 指向或带 `SingleFlight` 的动作生成布尔标志 `sf_wake_<act> \in BOOLEAN`。
2. **所有 `//tla:bound` 必须生成为动作前置守卫（严禁在 `.cfg` 里写 `CONSTRAINT`！）**：
   - 在 TLC 中，`.cfg` 的 `CONSTRAINT` 会静默丢弃超界后继状态，造成死锁被掩盖和 `PROPERTY` 活性假绿！
   - 因此 `.cfg` 文件**只写** `SPECIFICATION Spec`、`INVARIANT TypeOK`、所有用户 `INVARIANT <Name>` 与所有用户 `PROPERTY <LiveName>`；
   - 边界限制一律写进**外部入口动作的前置条件（Enabling Guard）**：
     - 含 `s.Emit` 的动作或阶段：前置追加 `/\ Len(outbox) + <stage_emit_count> <= MaxOutbox`；
     - 含 `SeqAppend` 的外部动作：前置追加 `/\ Len(<seq_var>) < <BoundMax>`；
     - 含整数自增的外部动作：前置追加 `/\ <int_var> < <BoundMax>`。
3. **非确定性分支建模（`Eval` 与 `EffectsCall` 与 Go 语义 1:1 同构）**：
   - `switch actorspec.Eval(s.dom.M(req))` 在 TLA+ 中翻译为对各 `BranchCaseIR` 的析取（`\/`）：每个分支的启用条件包含其全部 `BranchRequires`，使 TLC 穷举所有满足 `BranchRequire` 的合法业务决策路径；
   - `res, err := s.fx.M(...)` 切点动作与生成 Go 代码严格 1:1 同构：因为 Go 中 `res, err := a.fx.M(ctx, ...)` 执行完毕后会重新加锁进入下一 `Stage[k+1]` 由规格代码显式判断 `err == nil`，TLA+ 中该切点步同样用 `\E resVal \in ResDomain, hasErr \in BOOLEAN` 非确定性绑定锁定的跨阶段局部变量 `(sf_<act>_<res>', sf_<act>_<err>')` 并将 `sf_<act>_pc'` 推进到下一阶段 `"STAGE_<k+1>"`（绝不擅自跳过后续 Stage）；后续阶段中 `<errLocal> == nil`（`ExprLitNil`）翻译为 `(sf_<act>_<err> = FALSE)`，`<errLocal> != nil` 翻译为 `(sf_<act>_<err> = TRUE)`，从而 100% 忠实检验规格作者对 `err != nil` 分支的清理与重试逻辑！
4. **`query=true` 排除、`TriggerRPC` vs `TriggerWake`、Outbox 接力与弱公平性（`WF_vars`）**：
   - **`query=true` 只读动作严禁放入 TLA+ `Next`**：只读查询不改变任何状态，若生成恒启用的 `UNCHANGED vars` 分支会彻底掩盖 TLC `-deadlock` 死锁检测，因此 TLA+ 后端直接跳过所有 `Query == true` 的 `ActionIR`！
   - `trigger=rpc` 动作：既可由外部在 `sf_<act>_pc = "IDLE"` 时用 `\E reqField \in BoundSet` 非确定性发起，也可在 `sf_wake_<act> = TRUE /\ sf_<act>_pc = "IDLE"` 时作为内部唤醒排空（置 `sf_wake_<act>' = FALSE`）；
   - `trigger=wake` 动作：**仅**在 `sf_wake_<act> = TRUE /\ sf_<act>_pc = "IDLE"`（或对应 `reminder \in reminders` 触发）时启用，并置 `sf_wake_<act>' = FALSE`；
   - 内置环境推进动作：
     - `RetryHeadOutbox`：`Len(outbox) > 0` 时重投 `Head(outbox)` 入 `network` 且 `UNCHANGED outbox`（模拟瞬时重试，**不加公平性**）；
     - `AckHeadOutbox`：`Len(outbox) > 0` 时将 `Head(outbox)` 并入 `network` 且 `outbox' = Tail(outbox)`（模拟回执消账，**必须加 `WF_vars(AckHeadOutbox)`**！）；
     - `SettleNetworkMsg`：`network # {}` 时消费一条网络消息（加 `WF_vars(SettleNetworkMsg)`）；
     - `FireReminder_<name>`：`"<name>" \in reminders` 时触发对应动作；
   - **`Spec` 公式中的弱公平性集合**：
     `Spec == Init /\ [][Next]_vars /\ WF_vars(AckHeadOutbox) /\ WF_vars(SettleNetworkMsg)`，并对所有内部推进步（多阶段 `Stage_k` 续跑、`sf_wake_<act>` 排空动作、`FireReminder_<name>`）全部加上 `WF_vars(...)`，确保外部停止新输入后系统所有在途义务必然向前收敛！
5. **安全的 `CanonicalizeState` 与精确区分真卡死 vs 合法空闲的 `QuiescentIdle`**：
   - 定义谓词 `AllInternalIdle`：
     `/\ Len(outbox) = 0 /\ network = {}`
     `/\ (\A act : sf_<act>_pc = "IDLE") /\ (\A act : sf_wake_<act> = FALSE)`
   - 若需要状态归约（`CanonicalizeState`），**必须同时要求 `AllInternalIdle /\ reminders = {}` 且所有控制队列为空**才允许归约，严禁在有未发 Outbox 或半途 Stage 时重置变量！
   - 为避免外部有界队列填满或全部任务正常跑完后 TLC `-deadlock` 误报“无下一步可走”，在 `Next` 末尾加入显式稳态分支：
     `QuiescentIdle == AllInternalIdle /\ (reminders = {}) /\ UNCHANGED vars`
     **妙处**：当系统全部处理完毕进入干净稳态时，`QuiescentIdle` 合法保持不变；而一旦某个多阶段动作卡在 `sf_<act>_pc = "STAGE_1"`（后置阶段守卫永远不满足）或 `sf_wake_<act> = TRUE` 却无法排空，`AllInternalIdle` 为 `FALSE`，`QuiescentIdle` **不启用**，TLC `-deadlock` 就会立刻精准报错抓出卡死状态机！
6. **`scripts/verify-tla.ps1` 锁缓存铁律**：
   - 默认参数 `[switch]$Force = $false`（**严禁默认传 `--force`**！）；
   - 先校验 `tools/tla/tla2tools.jar`（缺失时自动调 `scripts/fetch-tla2tools.ps1`）；
   - 扫描参考规格与 `contracts/actors/*_spec.go`（若该目录已有文件），依次执行 `--check` 与 `--verify --lock-file verification/tla/generated/proofs.lock.json`（仅在 `$Force` 为真时才附加 `--force`）。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestFormal_PositiveSpecPassesTLCAndHitsLockCache`（`formal_negative_control_test.go`）：
   - 对 `testdata/worker_ticket_spec.go` 调用 `LoadAndValidate` -> `GenerateTLA` -> `tlcrunner.Verify`；
   - 断言真实容器 `tlc2.TLC` 完整跑通 `TypeOK`、业务 `INVARIANT`、活性 `PROPERTY`（`~>`）与 `-deadlock` 检查（`CacheHit == false, DistinctStates > 10`）；
   - 紧接着第 2 次调用 `tlcrunner.Verify`（`Force: false`），断言 `CacheHit == true` 且耗时 `< 50ms`！
2. `TestFormal_NegativeControlsMustFailTLC`（**4 组红灯变异阻断测试，每组 TLC 必须报错！**）：
   - **变异 1（破坏跨切片点并发安全性）**：复制 `ActorSpecIR` 并移除 `EffectsCall` 之后 `Stage[1]` 的重入 `Require` 守卫（或篡改状态赋值制造双在途任务），运行 `GenerateTLA` + `tlcrunner.Verify`，断言 **TLC 失败并报 `Invariant ... is violated`**；
   - **变异 2（破坏活性唤醒闭环）**：移除 `Submit` 动作末尾的 `WakeSelf("Dispatch")`，运行 `GenerateTLA` + `tlcrunner.Verify`，断言 **TLC 失败并报 `Temporal properties were violated`**；
   - **变异 3（制造多阶段半途卡死死锁）**：将 `Stage[1]` 的 `Require` 守卫篡改为永假 `false`（使 `sf_Dispatch_pc` 停在 `"STAGE_1"` 且 `QuiescentIdle` 不满足），断言 **TLC 失败并报 `Deadlock reached`**；
   - **变异 4（破坏 `TypeOK` 或分支后置条件）**：在 `CtrlField` 赋非法枚举字面量，断言 **TLC 失败并报 `Invariant TypeOK is violated`**。
3. `TestGenTLA_Adversarial`：验证生成的 `.cfg` 中**零 `CONSTRAINT` 关键字**、生成的 `.tla` 中**零 `next_outbox_seq` 无界变量**、`--check` 对 TLA+ 文件单字节手工篡改立即返回非零退出码。

```powershell
pwsh -NoProfile -File ./scripts/fetch-tla2tools.ps1
gofmt -w ./tools/specgen ./internal/tlcrunner
go vet ./...
go test -race -count=1 -v ./...
go run ./tools/hookspurity/cmd/hookspurity ./...
```
