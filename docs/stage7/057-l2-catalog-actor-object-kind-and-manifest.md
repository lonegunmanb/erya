# 切片 057：L2 `SpaceCatalogActor` 注册 `ObjectKind`、不可变 `SemanticManifest` 与快照登记

> **所属阶段**：Stage 7 · Wave A（L2 单 Actor 扩展）  
> **前置依赖**：切片 `054`  
> **工作量预算**：`C=2, B=2, L=1 (catalog/domain/logic.go 540 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；严格单 Actor；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

严格遵循 `slice-sizing` §4.1 单 Actor 拆分纪律，本片仅扩展 `SpaceCatalogActor("global")`，保持既有单态 `CmdCommitted`/`CmdRejected` 控制契约不变（零改动 `contracts/actors/` 与 L2 TLA+）：
1. **`ObjectKind` 不可变注册**：在实体注册与元数据持久化中保存 `EntityMeta.ObjectKind`，注册后禁止隐式变更（防止 `type` 被改写为 `event` 破坏校验契约）。
2. **不可变 `SemanticManifest` 与可验证快照存储**：按 `(process_def_id, version)` 持久化冻结后的 `SemanticManifest`（同版本不可覆盖），提供只读按版本查询与历史依赖完整性核验，并登记首版已保存的跨目录 `VerifiedSnapshot`。

   - **跨 Actor Saga 重试幂等保证**：当 `RegisterSemanticManifest` 收到相同 `(process_def_id, version)` 且 `SemanticDigest` 逐字节完全一致的重复注册请求时，按**幂等成功**返回（防止 `060` 跨 Actor Saga 瞬态失败重试发生死锁）；仅当同版本 `SemanticDigest` 发生篡改/不一致时才拒绝并返回冲突错误。

**严禁触碰**：`internal/actor/space/*`（交由 `058`）、`EventJournalActor`、`contracts/actors/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/actor/catalog/domain/logic.go` | 承接 `ObjectKind` 不可变校验、不可变 `SemanticManifest` 与 `VerifiedSnapshot` 存取（存量 540 LOC）。 |
| `internal/actor/catalog/types.go` | 新增 `RegisterManifestReq/Resp`、`GetManifestReq/Resp` 与 `ObjectKind` 字段。 |
| `internal/actor/catalog/domain/manifest_logic_test.go` | 新增文件：基于 `MemHarness` 的 Tier 1 单元测试与对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `catalog_persists_object_kind_and_immutable_manifest`：注册 `process_definition` 与冻结 `leasing@1` 清单后经 `PersistedEnvelope` 重启恢复，读取结果与摘要完全一致。
2. `verified_snapshot_register_and_lookup`：登记跨目录快照后可按 ID 精确检索版本向量与时间映射。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `duplicate_manifest_version_overwrite_rejected`：尝试覆盖已发布的不可变 `leasing@1` 清单返回不可变冲突错误。
2. `mutate_registered_object_kind_rejected`：尝试变更已注册实体的 `ObjectKind` 被拒绝。

### 3.3 对抗性与边界测试（`TestCatalogManifest_Adversarial`）
- **TLA+ 零回归**：验证既有 `contracts/actors/` 与 `proofs.lock.json` 零变动；
- **单键原子持久化往返**：`PersistedEnvelope` 编解码与指纹往返 100% 一致。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
