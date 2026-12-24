# 切片 080：三方合取严格模式、`EvaluateV2WriteGate` 审批漂移重验与 Agent 证据红线

> **所属阶段**：Stage 7 · Wave E（建单治理与审批门禁 · `SPAWN-05`）  
> **前置依赖**：切片 `063`、`079`  
> **工作量预算**：`C=3, B=2, L=1 (governance.go 1200 LOC + 纯新增 spawn_governance.go), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

将事件自动建单完整纳入 Erya 既有权限、审批与证据溯源治理体系（落实复审 §6.2 & §6.5）：
1. **三方合取严格模式与持久化**：
   - 自动建单必须同时满足：`空间目录政策允许 ∧ 过程定义允许 ∧ 本次录入未开启 strict_no_auto_spawn`；请求参数只能进一步收紧策略，不得越权放宽；
   - 将 `strict_no_auto_spawn` 随事件录入决定持久化，确保严格模式导入的历史事件在后续重算、重试或过程定义升级时**绝不会意外建单**。
2. **统一 `EvaluateV2WriteGate` 审批与漂移重验**：
   - 严格沿用 `internal/domain/governance.go:125-168`：人类仅具 `PermWrite` 时进入待审 PR，具 `PermGovern` 才允许直发；Agent 仍须经过模式、委托范围与 `AgentCeiling` 检查；
   - PR 提案保存拟执行的定义版本、去重键、预期目标与效果（如“新建 P1”）；管理员批准时必须**重新鉴权并复核**：若审批期间目标或规则已变化（例如从“新建 P1”漂移为“推进 P2”），强制拒绝直批并要求重新预览确认。
3. **人类自述 vs 受托 Agent 证据红线**：
   - 人类业务员录入事件默认允许「报告人自述」作为有效支持（无反证即 `SUPPORTED`）；
   - 受托 Agent 整理报告必须显式绑定原始报告或其他有效 `Observation` 并保留报告人、`editor_principal` 与 `delegation_id`（对齐 `wiki_sync.go:657-670`），个人委托 Token **严禁将 Agent 的推测伪装成用户的亲历证言**。

**严禁触碰**：`internal/actor/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/governance.go` | 为 `EvaluateV2WriteGate` 补充自动建单提案效果摘要与批准前漂移校验辅助（存量 1200 LOC）。 |
| `internal/server/spawn_governance.go` | 新增文件：三方合取严格模式持久化、PR 漂移重验（`409 SPAWN_PROPOSAL_DRIFTED`）与 Agent 证据红线拦截。 |
| `internal/server/spawn_governance_test.go` | 新增文件：严格模式重算零建单、PR 漂移重预览与 Agent 无依据拒收测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `perm_govern_human_self_report_spawns_directly_while_perm_write_enters_pr_preview`：管理员自述带看直发建单；普通 `PermWrite` 成员提交进入待审 PR 并附“将新建 P1”预览，批准后原子执行。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `pr_approval_detects_drift_from_create_p1_to_advance_p2_and_requires_repreview`：PR 创建时预览“新建 P1”，审批前已有另一事件建成 `P2` -> 批准时返回 `409 SPAWN_PROPOSAL_DRIFTED` 要求重新预览。
2. `strict_mode_import_never_spawns_on_recompute_or_definition_upgrade`：开启 `strict_no_auto_spawn: true` 录入历史事件后执行全量重算与定义升级，始终零建单。

### 3.3 对抗性与边界测试（`TestSpawnGovernance_Adversarial`）
- **委托 Agent 伪装亲历证言拦截**：受托 Agent 携带用户委托 Token 但未绑定原始 `Observation` 试图触发建单 -> 一律拒绝，严禁自动套用人类自述兜底。

---

## 4. 验收门禁

1. `go test -race ./internal/domain/... ./internal/server/... -run TestSpawnGovernance` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
