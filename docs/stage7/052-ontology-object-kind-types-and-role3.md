# 切片 052：L1 显式 `ObjectKind`、类型层级与通用 `role/3` 投影

> **所属阶段**：Stage 7 · Wave A（本体与过程建模领域核）  
> **前置依赖**：Stage 6（`032`–`051`）完工  
> **工作量预算**：`C=3, B=1, L=1 (visibility.go 944 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯确定性领域层（`internal/domain`，100% 遵守 `tools/hookspurity` 零反射与零 `time.Now()`）落地显式技术种类与类型层级模型：
1. **显式技术种类 `ObjectKind`**：在 `EntityMeta`（`visibility.go:63-73`）新增不可变技术字段 `ObjectKind`（`entity` | `type` | `event` | `process_definition` | `process_instance`），与稳定 `EntityID` 及可举证的业务分类彻底解耦；旧记录缺省按 `entity` 兼容。
2. **类型层级 `is_a` 展开**：支持 `instance_of(X, T)`、`subtype_of(S, T)` 与按需递归 `is_a(X, T)` 展开及两对象类型集合求交（绝不预生成全量两两同类边），内置环路检测防止 `subtype_of` 成环导致栈溢出。
3. **通用三元角色事实 `role/3` 投影与校验**：定义 `role(Subject, RoleName, Object)` 通用投影结构，按所属类型/过程定义校验角色目标类型、子类型匹配与基数，彻底解决同一 `customer` 谓词无法同时兼容 `process` 与 `event` 首参数的问题。

**严禁触碰**：`adjacency.go`、`scope_collector.go`（交由 `053`）、`internal/actor/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/visibility.go` | 为 `EntityMeta` 新增 `ObjectKind` 枚举、合法性校验与缺省兼容辅助（存量 944 LOC）。 |
| `internal/domain/ontology_types.go` | 新增文件：类型层级 `is_a` 按需展开、环路防护、`role/3` 投影与基数校验。 |
| `internal/domain/ontology_types_test.go` | 新增文件：主流程、错误分支与 `TestOntologyTypes_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `object_kind_decoupled_from_id_prefix`：不同 `ObjectKind` 显式写入 `EntityMeta`，与业务分类相互独立。
2. `type_hierarchy_and_role3_validation`：`unit:301`/`unit:302` 推出同属 `type:real_estate`；`role("process:lease_001","customer","person:wang")` 与 `role("event:view_01","customer","person:wang")` 均合法通过。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `invalid_object_kind_and_role_cardinality_violation`：非法 `ObjectKind`、角色类型不匹配或超基数返回结构化错误。
2. `subtype_cycle_detected_safely`：`subtype_of` 成环立即报错终止。

### 3.3 对抗性与边界测试（`TestOntologyTypes_Adversarial`）
- **可见性裁剪**：无权读取某父类型时按包可见性裁剪，绝不泄漏受限类型名；
- **纯度检查**：`go run ./tools/hookspurity ./internal/domain/...` 零告警。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
