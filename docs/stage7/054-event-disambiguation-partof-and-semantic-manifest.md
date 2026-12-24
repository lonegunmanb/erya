# 切片 054：L1 发生体事件消歧、过程组成与 `SemanticManifest` 不可变清单

> **所属阶段**：Stage 7 · Wave A（本体与过程建模领域核）  
> **前置依赖**：切片 `053`  
> **工作量预算**：`C=3, B=2, L=0 (ontology.go 120 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/domain` 建立发生体（Occurrent）事件身份、过程组成视图与不可变语义依赖快照的纯确定性模型：
1. **证据去重与事件消歧分离**：区分“多源转述同一证据根”与“同一主体连续发生多次相似活动”；支持为事件分配局部身份并记录带依据的 `POSSIBLY_SAME`、`SAME_AS`、`DISTINCT_FROM` 消歧关系，提供纯函数计算合并/拆分后受影响的过程实例集合（避免全局重放）。
2. **多视角 `part_of` 过程组成视图**：支持同一批事件归属多个过程视图（如不同历史分期或嵌套子过程“会议 -> 谈判 -> 收购”）；保留直接 `part_of` 关系并按需计算传递关系；同一视角内已采信的 `part_of` 严格防环；允许过程视图仅组织事件而不绑定状态机。
3. **不可变 `SemanticManifest`（落实 10.2 P0）**：定义 `SemanticManifest` 纯值结构与构建/校验函数，锁定过程定义版本、所用类型及父类型、守卫与传递 `RuleDef` 版本、谓词签名、导入与别名映射、规范化语义摘要（`SemanticDigest`）及可寻址的不可变可执行定义；修改标题/语序不改变 `SemanticDigest`，修改守卫规则必产生新清单。

   - **多候选发生时间按带依据 Claim 存储**：事件的发生时间（`effective_at`）不得在 `EntityMeta` 上以单值覆盖保存；多候选或更正后的发生时间一律作为带证据支持的 `Claim` 记录并由五态裁决决定当前有效值。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/collab/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/process_event.go` | 新增文件：事件消歧状态、`part_of` 视图防环与受影响实例集合计算。 |
| `internal/domain/semantic_manifest.go` | 新增文件：`SemanticManifest` 结构、依赖闭环解析与规范化语义摘要计算。 |
| `internal/domain/ontology.go` | 补充 `RuleDef` 不可变版本签名辅助方法（存量 120 LOC）。 |
| `internal/domain/process_manifest_test.go` | 新增文件：主流程、错误分支与 `TestProcessManifest_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `event_disambiguation_merge_and_split_impact`：连续三天同金额转账保留 3 个事件 ID；合并/拆分 `SAME_AS` 精确返回受影响的关联过程实例，不波及无关实例。
2. `multi_perspective_partof_without_state_machine`：同一事件集合挂入两个独立过程视角并各自记录起点/标准，并列查询返回双视角及各自依据。
3. `semantic_manifest_freezes_transitive_rule_versions`（`CE-11`）：构建 `process_def:leasing@1` 的 `SemanticManifest`，更新目录级 `eligible_viewing` 规则版本后，旧清单摘要与可执行定义完全不变。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `partof_cycle_rejected_within_same_perspective`：同视角内 `A part_of B part_of A` 被拒绝。
2. `missing_dependency_in_manifest_fails_closed`：发布构建清单时缺少守卫或父类型引用返回结构化缺失列表，禁止静默降级。

### 3.3 对抗性与边界测试（`TestProcessManifest_Adversarial`）
- **撤回视角成员不删事件**：撤回视角甲对事件 E 的 `part_of` 关系，事件 E 实体与视角乙的成员关系完整保留；
- **规范化摘要不变性**：调换无依赖状态/迁移声明顺序或修改多语言展示标签，生成的 `SemanticDigest` 逐字节一致。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
