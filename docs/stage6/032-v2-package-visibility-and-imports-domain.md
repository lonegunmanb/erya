# 切片 032：L1 目录包可见性矩阵（`PUBLIC`/`INTERNAL`/`PRIVATE`）、`ImportMode` 与谓词冲突裁决

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=0 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：Stage 5（`main` 基线）

---

## 1. 目标与边界

在纯确定性 `internal/domain`（零 I/O、受 `tools/hookspurity` 守护）中增量建立 v2 **目录治理 + 权限可见性 + 显式导入规则** 基础模型：
1. 定义 `Visibility` 三档（`PUBLIC`、`INTERNAL`、`PRIVATE`）与 `ImportMode`（`ONTOLOGY_AND_RULES` 仅导词表规则、`ONTOLOGY_RULES_AND_FACTS` 同时导可见事实）；
2. 扩展 `SpaceNode` 新增 `PackageVisibility`、`DefaultObjectVisibility` 与 `Imports []PackageImport`（均 `omitempty` 向后兼容旧 JSON，缺省回退 `INTERNAL`）；
3. 定义稳定实体注册元数据 `EntityMeta`（含 `EntityID`、`OwnerSpacePath`、`Visibility`、`AutoAcceptLinks`）并在 `CatalogState` 中新增 `EntityRegistry map[string]EntityMeta`；在 `TermDef`/`RuleDef` 新增可选 `Visibility`；
4. 实现三大纯裁决函数：
   - `EffectiveObjectVisibility(pkgVis, objVis Visibility) Visibility`（`PRIVATE` 包硬封闭壳；`INTERNAL`/`PUBLIC` 包内 `PUBLIC` 保持 `PUBLIC`）；
   - `CanSpaceReferenceObject(cat CatalogState, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`（严格单向向下的 `INTERNAL`）；
   - `CanCallerReadObject(cat CatalogState, caller protocol.CallerPrincipal, viewerSpace, ownerSpace string, objVis Visibility) (bool, error)`（`目录读权限（含 VaultFence 与 AgentCeiling） ∩ 有效包可见性`）；
5. 实现 `SetSpaceVisibility`、`SetSpaceImports` 与 **`MergeImportedOntologies`**（**不同包同名但 arity/角色签名冲突的谓词必须显式绑定或返回带结构化冲突清单的 `*PredicateConflictError`（包装 `ErrPredicateConflict`），绝不静默覆盖**！）。

- **严禁触碰**：不删除任何 v1 文件（`symlink.go`/`hoist.go`/`leaf_split.go` 留待 `039`），不修改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/errors.go` | 新增本片使用的哨兵错误：`ErrInvalidInput`、`ErrPredicateConflict`（其余哨兵按“谁返回谁定义”原则分别在 `033`/`034`/`037` 引入）。 |
| `internal/domain/visibility.go` | `Visibility`、`ImportMode`、`PackageImport`、`EntityMeta`、`EffectiveObjectVisibility`、`CanSpaceReferenceObject`、`CanCallerReadObject`、`SetSpaceVisibility`、`SetSpaceImports`、`MergeImportedOntologies`。 |
| `internal/domain/catalog.go` | `SpaceNode` 新增 `PackageVisibility`、`DefaultObjectVisibility`、`Imports []PackageImport`；`CatalogState` 新增 `EntityRegistry map[string]EntityMeta`（全部在 `Clone()` 中深拷贝）。 |
| `internal/domain/ontology.go` | `TermDef` 与 `RuleDef` 新增 `Visibility Visibility \`json:"visibility,omitempty"\``。 |
| `internal/domain/visibility_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 安全对抗）。 |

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

type ImportMode string

const (
    ImportOntologyAndRules        ImportMode = "ONTOLOGY_AND_RULES"
    ImportOntologyRulesAndFacts   ImportMode = "ONTOLOGY_RULES_AND_FACTS"
)

type PackageImport struct {
    SpacePath        string            `json:"space_path"`
    Mode             ImportMode        `json:"mode,omitempty"`              // 空默认 ImportOntologyAndRules
    PredicateAliases map[string]string `json:"predicate_aliases,omitempty"` // 可选显式重命名消解同名异义谓词冲突
}

type EntityMeta struct {
    EntityID        string     `json:"entity_id"`
    OwnerSpacePath  string     `json:"owner_space_path"`
    Visibility      Visibility `json:"visibility,omitempty"`
    AutoAcceptLinks bool       `json:"auto_accept_links,omitempty"`
}

type PredicateConflict struct {
    Predicate string   `json:"predicate"`
    Spaces    []string `json:"spaces"`
}

type PredicateConflictError struct {
    Conflicts []PredicateConflict `json:"conflicts"`
}

func (e *PredicateConflictError) Error() string
func (e *PredicateConflictError) Unwrap() error // 返回 ErrPredicateConflict（保证 errors.Is(err, ErrPredicateConflict) == true！）
```

### 3.2 包可见性 × 对象可见性组合铁律
- `EffectiveObjectVisibility(pkgVis, objVis Visibility) Visibility`：
  - 空值均归一化为 `VisibilityInternal`；
  - 若 `pkg == VisibilityPrivate` -> **一律返回 `VisibilityPrivate`**（硬封闭壳，即使 `obj == PUBLIC` 也压成 `PRIVATE`）；
  - 否则返回 `obj`（`INTERNAL` 包内的 `PUBLIC` 保持 `PUBLIC`，`INTERNAL` 保持 `INTERNAL`，`PRIVATE` 保持 `PRIVATE`）。
- `CanSpaceReferenceObject`：同目录为 `true`；跨目录时 `PUBLIC` -> `true`，`INTERNAL` -> 仅当 `IsStrictAncestor(ownerSpace, viewerSpace)` 为 `true`（严格单向向下），`PRIVATE` -> `false`。
- `CanCallerReadObject`：`CanSpaceReferenceObject == true` **且** `EffectivePermissions(cat, caller, ownerSpace).Has(PermRead)`。

### 3.3 `MergeImportedOntologies` 显式导入唯一原则与谓词冲突裁决
- **不自动继承祖先目录规则**：v2 中目录有效本体与规则**严格仅由 `本目录本地层 + 显式 Imports` 构成**（`NewBootstrapCatalogState` 初始化 `/general` 时默认显式配置 `Imports: [{SpacePath: "/", Mode: ImportOntologyAndRules}]`），确保目录重排不意外改变适用规则集合！
- 给定本地 `OntologyLayer` 与按字典序排列的可见导入包 `(spacePath, PackageImport, OntologyLayer)`：
  - 仅导入满足 `CanCallerReadObject` 的 `TermDef` 与 `RuleDef`；
  - 若某导入包在 `PredicateAliases` 中显式指定了 `oldPred -> newPred`：**`MergeImportedOntologies` 必须同步对词条名与该包导入的 `RuleDef.MangleClause`（经 `mangle-go/parse` AST 重写谓词符号）应用别名映射**，且若重写后的别名与其他已注册词条冲突，仍 fail-closed 返回 `ErrPredicateConflict`；
  - 若两个**不同导入包**对同一谓词名定义了不兼容的签名（`Kind` 不同、或 `len(Roles)` 不同、或任意角色 `EntityKind` 不同），**必须收集全部冲突项并返回 `&PredicateConflictError{Conflicts: ...}`（`errors.Is(err, ErrPredicateConflict) == true`）**，供 `PUT /api/v1/spaces/imports` 原位回传冲突谓词清单引导 UI/CLI/MCP 填写 `predicate_aliases`，绝不静默以字典序后覆盖前！
  - 同目录本地 `OntologyLayer` 优先级明确且不与自身冲突。

---

## 4. 绵密测试矩阵（`internal/domain/visibility_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestEffectiveObjectVisibility_Full3x3Matrix`：穷举全部 9 种 `(pkgVis, objVis)` 组合精确断言。
2. `TestCanSpaceReferenceObject_TopDownInternalAndSiblingIsolation`：验证 `/a` `INTERNAL` 对 `/a/b/c` 可见、`/a/b` `INTERNAL` 对 `/a` 不可见、`/a/b` `PRIVATE` 连 `/a/b/c` 不可见、`INTERNAL` 包内 `PUBLIC` 全图可见。
3. `TestSetSpaceVisibilityAndImports_BothImportModes`：验证 `ONTOLOGY_AND_RULES`（默认）与 `ONTOLOGY_RULES_AND_FACTS`、去重排序及深拷贝隔离。
4. `TestMergeImportedOntologies_AliasResolvesConflict`：两个包同名异义谓词，未设 `PredicateAliases` 报 `ErrPredicateConflict`，显式绑定别名后合并成功。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestSetSpaceVisibility_InvalidEnumOrUnknownSpace`：非法枚举或不存在路径返回明确错误。
2. `TestSetSpaceImports_SelfImportDuplicateOrInvalidMode`：导入自身、非法路径、非法 `ImportMode` 返回 `ErrInvalidInput` / `ErrInvalidSpacePath`。
3. `TestMergeImportedOntologies_ConflictingArityOrRoleKind_FailsClosed`：两个不同导入包定义同名谓词 `holds/2` 与 `holds/3` 或角色类型冲突，严格返回 `ErrPredicateConflict`。

### 4.3 对抗性与安全边缘测试（`TestVisibility_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `vault_fence_blocks_public_object` | `/hr` 设 `VaultFence=true` 且 `PackageVisibility=PUBLIC`，对象 `PUBLIC`；无权 `user:bob` 跨目录调用 `CanCallerReadObject` | 严格返回 `false` |
| `private_package_caps_public_entity_and_imported_rule` | `/secret` 设 `PackageVisibility=PRIVATE`，内部实体与规则均标 `PUBLIC` | `CanSpaceReferenceObject` 返回 `false`，`MergeImportedOntologies` 零导入 |
| `agent_ceiling_blocks_cross_dir_read` | `agent:bot-1` 仅允许 `/sales` 前缀，读 `/partners` 的 `PUBLIC` 对象 | 返回 `false` |
| `bot_cannot_change_visibility_or_imports` | `AGENT` 调用 `SetSpaceVisibility` / `SetSpaceImports` | 全部返回 `ErrGovernanceHumanOnly` |
| `import_vault_fence_without_read_denied` | 无 `/vault` 读权的 `/sales` Owner 试图导入 `/vault` | 返回 `ErrSpaceNotFound`（不暴露存在性） |
| `prefix_collision_not_mistaken_for_descendant` | `/a` 的 `INTERNAL` 对象被 `/ab` 引用 | 返回 `false` |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（确保本片每个新增导出/私有函数均被 `visibility_test.go` 覆盖，满足 `deadcode -test` 零告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过（含 `hookspurity`、`gosec`、`deadcode -test`）。
