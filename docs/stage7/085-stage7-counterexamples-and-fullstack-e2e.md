# 切片 085：Stage 7 十四大 CI 反例（`CE-09`..`CE-22`）与跨进程全栈 E2E 收官验收

> **所属阶段**：Stage 7 · Wave E（全栈验收收官）  
> **前置依赖**：切片 `062`、`066`、`068`、`071`、`075`、`082`、`083`、`084`（Stage 7 `052`–`084` 全部完工汇聚）  
> **工作量预算**：`C=2, B=3, L=0, S=3, G=2 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

参照 Stage 6 切片 `039` 与 `051` 的收官标准，构建 Stage 7 的端到端自动化 CI 反例套件与真实多进程集成验收（Tier 2 `//go:build integration` + Vitest 端到端夹具），锁死《评审稿》全部 11 节与 `DESIGN.md` v3.0 定稿不变量，杜绝任何后续演进回归：
1. **十四大优先 CI 反例全自动固化（`CE-09`..`CE-22`）**：
   - `CE-09`：主体/日文标题/原语乱序语义摘要不变 + 离线 Front Matter 篡改 ID 拒绝写穿；
   - `CE-10`：代班带看 `#match:customer,property` 成功推进 + 301/302 隔离 + 歧义两签约挂起；
   - `CE-11`：外置守卫 `RuleDef` 升级后旧实例按原 `SemanticManifest` 回放零漂移 + `/diff-upgrade` 精准定位；
   - `CE-12`：`CONTESTED` 完成声明防穿透 + 16 组合竞争未知挂起（含外置 Mangle 无覆盖证明保守归 `UNKNOWN`）；
   - `CE-13`：预约/带看/更正 6 种到达排列收敛 + 14:35 三时刻回放 + 72h 缺失 `CoverageProof`；
   - `CE-14`：大规模同类 `Person` 2 跳查询基准（断言 `RowsRead` 恒定有界，绝不扫描无关同类实体）；
   - `CE-15`：无委托凭据 Agent 被拒 + 单草稿凭据 `list`/`HasUserDraft`/`DELETE`/WS 零泄漏 + `AgentCeiling` 交集；
   - `CE-16`：用户发布 `v12` 与 Agent 抢写 `v13` 触发 `409` + 提案冻结快照不受后续草稿编辑影响；
   - `CE-17`：原语补丁四条件门禁（Lost Update、删除重建 ABA、历史裁剪 fail-closed、外套代码围栏降级）；
   - `CE-18`：ACK 丢失 + `410 HISTORY_PRUNED` 幂等防重放 + `focus_ref` 切页防改错；
   - `CE-19`：统一 URI 改名/迁目录兼容 + 跨工作区防串库 + `opaque:` 防关联推理 + 浏览器关闭时无头 MCP 补丁；
   - `CE-20`：双事件并发命中同一 `#key` 唯一实例预留 + 登记前后崩溃重启幂等激活 + 终态后旧事件重试不建 `P2`；
   - `CE-21`：缺预约依据不补造预约历史 + 301->302 更正保留人工报价并重算取消“301 已带看”且标待核实暂停推进；
   - `CE-22`：PR 审批期间从新建 `P1` 漂移为推进 `P2` 强制重新预览 + 严格模式重算零建单 + 受托 Agent 无原始 `Observation` 不可伪装亲历自述。
2. **真实跨进程全栈 E2E 闭环**：启动真实 `erya server` + 两个 `erya mcp stdio` 进程 + 模拟浏览器 WS/CodeMirror 客户端，跑通“建类型与签约流程 -> 浏览器选中迁移 -> 外部 MCP Agent 读 `focus_ref` 打补丁 -> 浏览器实时渲染所见即所得胶囊与刷新状态机 SVG -> 双版本 CAS 发布 -> 录入预约/带看/更正 -> CLI 与 API 双时态回放解释昨日为何已带看今日已撤销”的终极交付判据。

**严禁触碰**：`internal/domain/*` 与 `contracts/*` 生产逻辑（本片仅新增测试、基准与文档收官校验）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/stage7_acceptance_test.go` | 新增文件：Tier 1 内存集群下的 `CE-09`..`CE-22` 自动化反例矩阵与高扇出成本断言。 |
| `internal/mcpserver/stage7_e2e_integration_test.go` | 新增文件：`//go:build integration` 跨进程（`erya server` + `erya mcp stdio` + WS）全栈 E2E 验收。 |
| `web/src/views/Stage7CollabE2E.spec.ts` | 新增文件：前端 `new-01` 状态机 + CodeMirror 实时胶囊协同 + `new-03` 5 类图元 + `+ 新建词条` + Awareness + `410` 端到端交互测试。 |

---

## 3. 绵密测试矩阵

### 3.1 主流程测试（Happy Path）
1. `TestStage7_UltimateDeliveryCriterion_WhyViewedYesterdayNotToday`：完整跑通设计稿第 8 节终极交付判据——回答“为什么昨天显示已带看，今天却没有了”，输出活动 ID、锁定规则版本、原支持证据与次日更正撤回证据。

### 3.2 十四大反例矩阵（`TestStage7_Counterexamples_CE09_To_CE22`）
1. 逐项表驱动执行 `CE-09` 至 `CE-22`，每条均带独立正例与负控断言。

### 3.3 门禁与回归校验
- 复核 Stage 6 `CE-01`..`CE-08` 全量零回归；
- 复核 L2 联合模型（`contracts/actors/`）及 L3 两套独立 TLA+（`verification/tla/draftsession/` 与 `verification/tla/processspawn/`）的 `proofs.lock.json` 均命中有效证明。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿；
2. `go test -tags=integration -race -count=1 ./internal/mcpserver/... ./internal/server/...` 全绿；
3. `cd web && npm run typecheck && npm run test && npm run build` 全绿。
