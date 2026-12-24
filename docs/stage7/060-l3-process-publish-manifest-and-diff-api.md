# 切片 060：L3 过程发布 `SemanticManifest` 冻结、静态校验与升级差分 API

> **所属阶段**：Stage 7 · Wave B（L3-1 写侧过程发布与语义差分）  
> **前置依赖**：切片 `057`、`059`  
> **工作量预算**：`C=3, B=2, L=1 (wiki_sync.go 1124 + server.go 213 = 1337 LOC), S=2, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

将 `059` 扩展原语与四轴防呆接入 L3 过程发布与语义差分写侧链路（与读侧 `eval_coordinator.go` 彻底拆分，严控 SWU）：
1. **过程发布 Saga 与 `SemanticManifest` 冻结**：
   - 改造 `wiki_sync.go`：读取 `EntityMeta.ObjectKind`（取代裸前缀切片），对 `role/3` 放开通用对象主体并按所属定义校验类型/子类型/基数；
   - 发布 `type` / `process_definition` / `process_instance` 前运行 `059` 四轴静态防呆，通过后解析所有传递依赖并调用 `SpaceCatalogActor` 冻结不可变 `SemanticManifest`。
2. **无副作用校验端点**：`POST /api/v1/wiki/{id}/validate` 执行四轴静态防呆并返回脱敏后的诊断列表与只读状态机 IR 预览。
3. **语义差分与实例升级对比端点（补齐 P1 契约）**：
   - `POST /api/v1/processes/{id}/diff-upgrade`：接受 `{target_def_version, effective_at, known_at}`，对比当前实例绑定版本与目标定义版本的 `SemanticManifest`（受影响角色、迁移、守卫规则版本）及回放结果差异；
   - 实例显式升级必须经标准 Wiki 提案/审批写路径更新 `[[process_bind:...@<new_ver>]]`，旧实例绝不自动切换规则；所有差分与报错遵守正文同级可见性裁剪。

**严禁触碰**：`eval_coordinator.go`（交由 `061`）、`internal/collab/store.go`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/wiki_sync.go` | `ObjectKind` 驱动、`role/3` 校验与发布冻结 `SemanticManifest`（存量 1124 LOC）。 |
| `internal/server/handlers_process_publish.go` | 新增文件：`/api/v1/wiki/{id}/validate` 与 `/api/v1/processes/{id}/diff-upgrade` 处理器。 |
| `internal/server/server.go` | 注册新增校验与差分路由（存量 213 LOC）。 |
| `internal/server/process_publish_api_test.go` | 新增文件：发布冻结、升级差分脱敏与 `TestProcessPublishAPI_Adversarial` 对抗测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `publish_leasing_freezes_immutable_manifest`：发布词条 A/B/C 后在 `SpaceCatalogActor` 可查到冻结清单，改标题不产生新语义摘要。
2. `diff_upgrade_pinpoints_changed_guard_rule`（`CE-11`）：升级目录级 `eligible_viewing` 规则并发布 `v2` 后，调用 `/diff-upgrade` 精准标出变更规则及新旧差异，旧实例仍锁定 `v1`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `publish_blocked_on_pokayoke_errors_returns_400`：存在终态出边或区间冲突时发布返回 `400 INVALID_WIKI_SYNTAX` 并带精确行列与反例。

### 3.3 对抗性与边界测试（`TestProcessPublishAPI_Adversarial`）
- **差分与报错脱敏**：无权查看受限守卫/类型的审阅者拿到的 `/diff-upgrade` 与 `/validate` 结果均严格裁剪；
- **部分可见页禁写**：保持 Stage 6 `403 PARTIAL_VISIBILITY_EDIT_FORBIDDEN` 零回归。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
