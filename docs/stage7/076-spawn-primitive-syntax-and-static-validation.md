# 切片 076：`[[spawn:...]]` 独立创建原语语法、静态防呆与归属分离模型

> **所属阶段**：Stage 7 · Wave E（事件自动建单语法底座 · `SPAWN-01`）  
> **前置依赖**：切片 `059`、`070`、`073`  
> **工作量预算**：`C=3, B=1, L=1 (grammar.go 1307 LOC + 纯新增 spawn_spec.go), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

消除“用依赖 `part_of(E, P)` 的迁移守卫循环证明建单”的逻辑漏洞（落实复审 §6.1 & §6.5），引入独立于 `[[transition:...]]` 的声明式创建原语：
1. **独立创建原语 EBNF（与迁移严格解耦）**：
   - 语法：`[[spawn:<rule_id>@on:<event_type>#key:<role1,role2>(#guard:<pred>)?(#init:<state_id>)?|<label>]]`
   - 例如：`[[spawn:leasing_from_viewing@on:type:property_viewing#key:customer,property#guard:eligible_leasing_start#init:pending_viewing|带看触发签约跟进]]`；
   - 明确冻结稳定 `rule_id`（供 `078` 事件触发回执做幂等键）。
2. **发布期静态防呆校验（扩展 `059` 四轴防呆）**：
   - 校验 `#key` 非空且所引角色均在 `process_definition` 中声明并可从 `<event_type>` 映射得到；
   - 校验必填角色的来源完整、`#init` 指向合法可进入初始状态；
   - **禁止循环依赖**：静态检查创建守卫 `<pred>` 的参数签名，严禁直接引用尚未存在的 `part_of(E, P)` 或以待建实例 `P` 为输入。
3. **预留跨包归属双字段**：
   - 在 `SpawnRuleSpec` 与 `ProcessInstanceOrigin` 值对象中显式分离 `DefinitionOriginSpace`（定义来源包）与 `InstanceOwnerSpace`（实例归属包），首版默认限定同包触发，不隐式递归父目录模板，也不因普通 `imports` 自动授予触发权。

4. **WebUI 第 12 类 `spawn` 胶囊同步注册**：在 `web/src/components/wiki/primitiveCapsuleWidgets.ts` 预留插槽中注册 `[[spawn:...]]` 只读交互胶囊（紧凑展示 `@on` / `#key` / `#guard` 摘要，同样受代码围栏豁免与单击 `capsule-focus` / 双击源码展开规则约束）。

**严禁触碰**：`internal/actor/*`、`internal/server/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/spawn_spec.go` | 新增文件：`SpawnRuleSpec`、`ProcessInstanceOrigin`、静态防呆（去重键/角色映射/初始态/禁循环依赖）。 |
| `internal/collab/grammar.go` | 扩展行内原语解析器支持 `[[spawn:...]]` 及其语法诊断定位（存量 1307 LOC）。 |
| `internal/domain/spawn_spec_test.go` | 新增文件：合法解析、缺键/缺映射/循环守卫拒收与对抗测试矩阵。 |
| `web/src/components/wiki/primitiveCapsuleWidgets.ts` | 注册第 12 类 `[[spawn:...]]` 胶囊渲染器并补齐对应 Vitest 断言。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `parses_and_validates_spawn_primitive_with_key_guard_and_init_state`：合法 `[[spawn:...]]` 完整解析出 `rule_id`、`event_type`、`#key`、`#guard`、`#init` 与 `DefinitionOriginSpace`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `rejects_spawn_missing_key_or_referencing_unmapped_role`：缺少 `#key`、引用未声明角色或非法 `#init` 状态在发布校验直接拒绝。
2. `rejects_spawn_guard_depending_on_nonexistent_process_part_of`：创建守卫引用 `part_of(E, P)` 被静态拦截，防循环论证。

### 3.3 对抗性与边界测试（`TestSpawnSpec_Adversarial`）
- **重复 `rule_id` 与空键注入**：同一过程定义内出现重复 `rule_id` 或空去重键段（`#key:customer,`）一律拒绝。

---

## 4. 验收门禁

1. `go test -race ./internal/domain/... ./internal/collab/... -run "TestSpawn"` 全绿；
2. `cd web && npm run typecheck && npm run test` 全绿；
3. `go run ./tools/hookspurity` 与 `go run ./scripts/check-go-quality.go` 全绿。
