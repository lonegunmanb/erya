# 切片 032：L1 目录包可见性矩阵（`PUBLIC`/`INTERNAL`/`PRIVATE`）、`Imports` 与对象访问交集

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=3 + B=3 + L=0 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：Stage 5（`main` 基线）

---

## 1. 目标与边界

在 `internal/domain`（纯确定性、零外部 I/O、受 `tools/hookspurity` 守护）中增量建立 v2 目录包可见性与对象元数据模型：
1. 定义 `Visibility` 三档常量（`PUBLIC`、`INTERNAL`、`PRIVATE`）；
2. 扩展 `SpaceNode` 支持 `PackageVisibility`、`DefaultObjectVisibility` 与 `Imports []string`（向后兼容旧 JSON，缺省视为 `INTERNAL`）；
3. 定义对象级可见性元数据 `EntityMeta`（含 `OwnerSpacePath`、`Visibility`、`AutoAcceptLinks bool`）及 `TermDef`/`RuleDef` 的可选 `Visibility` 字段；
4. 实现三大纯裁决函数：
   - `EffectiveObjectVisibility(pkgVis, objVis Visibility) Visibility`（落实 `PRIVATE` 包硬封壳、`INTERNAL` 包内 `PUBLIC` 保持 `PUBLIC`）；
   - `CanSpaceReferenceObject(cat CatalogState, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`（落实严格单向向下的 `INTERNAL`）；
   - `CanCallerReadObject(cat CatalogState, caller protocol.CallerPrincipal, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`（落实 `目录读权限（含 VaultFence） ∩ 有效包可见性`）；
5. 实现 `SetSpaceVisibility` 与 `SetSpaceImports` 两个目录纯变更函数（仅限人类 `PermGovern` Owner，拒绝自导入与非法路径）。

- **严禁触碰**：不删除任何 v1 文件（`symlink.go`/`hoist.go`/`leaf_split.go` 留待 `038`），不修改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/visibility.go` | `Visibility` 枚举与校验、`EntityMeta`、`EffectiveObjectVisibility`、`CanSpaceReferenceObject`、`CanCallerReadObject`、`SetSpaceVisibility`、`SetSpaceImports`。 |
| `internal/domain/catalog.go` | 在 `SpaceNode` 中新增 `PackageVisibility Visibility`、`DefaultObjectVisibility Visibility`、`Imports []string`（均 `omitempty` 且在 `Clone()` 中深拷贝）；在 `CatalogState` 中新增 `EntityRegistry map[string]EntityMeta`（记录每个实体当前的宿主目录 `OwnerSpacePath`、`Visibility`、`AutoAcceptLinks`）。 |
| `internal/domain/errors.go` | 新增 `ErrInvalidInput` 与 `ErrPeerLinkNotFound` 领域错误哨兵常量（供本片及后续 `033`–`036` 复用）。 |
| `internal/domain/ontology.go` | 在 `TermDef` 与 `RuleDef` 上新增可选 `Visibility Visibility \`json:"visibility,omitempty"\``（空值按目录 `DefaultObjectVisibility` 解析）。 |
| `internal/domain/visibility_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 五轴安全对抗）。 |

---

## 3. 冻结数据模型与裁决契约（保姆级）

### 3.1 核心类型（`internal/domain/visibility.go`）

```go
type Visibility string

const (
    VisibilityPublic   Visibility = "PUBLIC"
    VisibilityInternal Visibility = "INTERNAL"
    VisibilityPrivate  Visibility = "PRIVATE"
)

func (v Visibility) Valid() bool
func NormalizeVisibility(v Visibility, fallback Visibility) Visibility // 空值回退 fallback，若仍空回退 VisibilityInternal

type EntityMeta struct {
    EntityID        string     `json:"entity_id"`
    OwnerSpacePath  string     `json:"owner_space_path"`
    Visibility      Visibility `json:"visibility,omitempty"`
    AutoAcceptLinks bool       `json:"auto_accept_links,omitempty"`
}
```

### 3.2 包可见性 × 对象可见性组合规则（严格逐项落实 §5.2）

```go
func EffectiveObjectVisibility(pkgVis, objVis Visibility) Visibility
```
- 先归一化：`pkg := NormalizeVisibility(pkgVis, VisibilityInternal)`，`obj := NormalizeVisibility(objVis, VisibilityInternal)`；
- **硬封闭壳铁律**：若 `pkg == VisibilityPrivate`，**一律返回 `VisibilityPrivate`**（即使 `obj == VisibilityPublic` 也压为 `VisibilityPrivate`！）；
- 否则（`pkg == VisibilityPublic` 或 `pkg == VisibilityInternal`）：直接返回 `obj`（即 `INTERNAL` 包里的 `PUBLIC` 保持 `PUBLIC`，`INTERNAL` 保持 `INTERNAL`，`PRIVATE` 保持 `PRIVATE`）。

### 3.3 跨目录引用与调用者可读性裁决

1. `CanSpaceReferenceObject(cat CatalogState, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`：
   - 归一化 `viewerSpace` 与 `ownerSpace`；若 `ownerSpace` 不存在于 `cat.Spaces`，返回 `(false, nil)`（防探测，不泄漏）；
   - 计算 `eff := EffectiveObjectVisibility(ownerNode.PackageVisibility, NormalizeVisibility(objVis, ownerNode.DefaultObjectVisibility))`；
   - 若 `viewerSpace == ownerSpace` -> 返回 `(true, nil)`（同目录内部总可互引）；
   - 按 `eff` 裁决：
     - `VisibilityPublic` -> `(true, nil)`；
     - `VisibilityInternal` -> 仅当 `ownerSpace` 是 `viewerSpace` 的严格祖先（`IsStrictAncestor(ownerSpace, viewerSpace)`，即 `/a` 对 `/a/b`、`/a/b/c` 可见；**反过来 `/a/b` 对 `/a` 返回 `false`**！）时返回 `(true, nil)`；
     - `VisibilityPrivate` -> `(false, nil)`（跨目录一律不可引，哪怕是子目录也不行）。
2. `CanCallerReadObject(cat CatalogState, caller protocol.CallerPrincipal, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`：
   - 先调用 `CanSpaceReferenceObject`；若为 `false` 或报错直接返回；
   - 再调用 `EffectivePermissions(cat, caller, ownerSpace)` 检查 `perm.Has(PermRead)`（自动覆盖 `VaultFence` 断继承隔离与 `AgentCeiling` 能力上限！）；
   - 两者均为 `true` 才返回 `(true, nil)`。

### 3.4 `SetSpaceVisibility` 与 `SetSpaceImports`

- `SetSpaceVisibility(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, pkgVis, defaultObjVis Visibility) (CatalogState, error)`：
  - 必须是人类 `USER` 且拥有目标目录 `PermGovern`（`actor.IsHumanGovernanceAuthorized()` + `EffectivePermissions(...).Has(PermGovern)`）；否则返回 `ErrGovernanceHumanOnly` / `ErrPermissionDenied`；
  - 校验 `pkgVis.Valid()` 与 `defaultObjVis.Valid()`；非法返回 `ErrInvalidInput`；
  - 返回深拷贝后的新 `CatalogState`（纯函数，绝不原地篡改入参！）。
- `SetSpaceImports(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, imports []string) (CatalogState, error)`：
  - 同上人类 `PermGovern` 校验；
  - 对每个 import 路径执行 `NormalizeSpacePath`、去重并按字典序稳定排序；
  - 禁止导入自身（`imp == normSpacePath` 返回 `ErrInvalidInput`）；禁止导入不存在或当前调用者无 `PermRead` 的目录（**对无权/VaultFence 目录返回 `ErrSpaceNotFound` 或 `ErrPermissionDenied`，防探测**）。

---

## 4. 绵密测试矩阵（`internal/domain/visibility_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestEffectiveObjectVisibility_Full3x3Matrix`：穷举 `3 × 3 = 9` 种 `(pkgVis, objVis)` 组合，精确断言：
   - `(PRIVATE, PUBLIC|INTERNAL|PRIVATE) -> PRIVATE`；
   - `(INTERNAL, PUBLIC) -> PUBLIC`；
   - `(INTERNAL, INTERNAL) -> INTERNAL`；
   - `(INTERNAL, PRIVATE) -> PRIVATE`；
   - `(PUBLIC, PUBLIC|INTERNAL|PRIVATE) -> 原样`。
2. `TestCanSpaceReferenceObject_TopDownInternalAndSiblingIsolation`：构造 `/`、`/a`、`/a/b`、`/a/b/c`、`/x`，验证：
   - `/a` 的 `INTERNAL` 对象对 `/a`、`/a/b`、`/a/b/c` 可见，对 `/` 与 `/x` 不可见；
   - `/a/b` 的 `INTERNAL` 对象对 `/a` **不可见**（单向向下！）；
   - `/a/b` 的 `PRIVATE` 对象连 `/a/b/c` 都不可见；
   - `/a/b`（`INTERNAL` 包）的 `PUBLIC` 对象对 `/x` 可见。
3. `TestSetSpaceVisibilityAndImports_HappyPath`：`user:admin` 设置 `/a` 为 `PRIVATE` 包、设置 `/x` 导入 `["/a", "/b"]` 后验证深拷贝不污染旧快照且 `Imports` 去重排序。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestSetSpaceVisibility_InvalidEnumOrUnknownSpace`：传 `"SECRET"` 或不存在路径返回对应领域错误。
2. `TestSetSpaceImports_SelfImportOrInvalidPath`：`/a` 导入 `/a` 或 `"../evil"` 返回 `ErrInvalidInput` / `ErrInvalidSpacePath`。
3. `TestEntityRegistry_CloneIsolation`：修改克隆后的 `CatalogState.EntityRegistry` 或 `SpaceNode.Imports` 不影响原始状态。

### 4.3 对抗性与安全边缘测试（`TestVisibility_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `vault_fence_blocks_public_object` | `/hr` 设 `VaultFence=true` 且 `PackageVisibility=PUBLIC`，对象 `objVis=PUBLIC`；无 `/hr` 读权的 `user:bob` 从 `/sales` 调用 `CanCallerReadObject` | 严格返回 `false`（`PUBLIC` 绝不可绕过 `VaultFence` 权限隔离！） |
| `private_package_caps_public_entity` | `/secret` 设 `PackageVisibility=PRIVATE`，实体自身标 `PUBLIC`；拥有 `/secret` 读权的用户从 `/sales` 跨目录引用 | `CanSpaceReferenceObject` 与 `CanCallerReadObject` 均返回 `false`（强制受封装壳约束） |
| `agent_ceiling_blocks_cross_dir_read` | `agent:bot-1` 代表 `user:admin`，但 `AgentCeiling.AllowedPrefixes` 仅含 `["/sales"]`；读取 `/partners` 的 `PUBLIC` 对象 | 返回 `false`（严格执行 `Perm(User) ∩ CapabilityCeiling(Agent)`） |
| `bot_cannot_change_visibility_or_imports` | `AGENT` 调用 `SetSpaceVisibility` 与 `SetSpaceImports` | 全部返回 `ErrGovernanceHumanOnly` |
| `import_vault_fence_without_read_denied` | 无 `/vault` 读权的 `/sales` Owner 试图 `SetSpaceImports("/sales", ["/vault"])` | 拒绝导入，不暴露 `/vault` 存在性细节 |
| `prefix_collision_not_mistaken_for_descendant` | `/a` 的 `INTERNAL` 对象被 `/ab`（字符串前缀碰撞而非子目录）引用 | `CanSpaceReferenceObject` 返回 `false`（防路径前缀误判） |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（确保本片每个新增导出/私有函数均被 `visibility_test.go` 覆盖，满足 `deadcode -test` 零告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `hookspurity`、`gosec`、`deadcode -test`）。
