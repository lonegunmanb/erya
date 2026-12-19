# 分片 009：空间目录树路径规范化、双主体层级权限（`User ∩ Agent` + `VaultFence`）与三档 `AgentMode`

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md)（尤其是五大静态门禁红线）与 [../architecture-contract.md](../architecture-contract.md) §2、§3.1、§3.2、§3.4。
> **前置依赖**：Stage 1 已完工（复用 `internal/protocol.CallerPrincipal`）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC), S=4, G=0 => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片是 `internal/domain` 的地基分片，落地空间目录树（`/` 公共根、`/general` 默认叶空间、子目录与 `@case-*` 专案目标解析）、三档 `AgentMode` 向下继承，以及人类 `User` 与智能体 `Agent Identity` 的双主体层级权限裁决与全局检索安全前缀差集计算：
1. **空间路径与专案解析（`space_path.go`）**：严格规范化空间路径、祖先链提取、严格祖先判定与最近公共祖先（LCA）计算。
2. **目录树状态模型（`catalog.go`）**：定义纯值结构体 `CatalogState`（含值接收者 `Clone() CatalogState`），初始化默认干净根 `/`（`READ_ONLY`）与默认叶空间 `/general`（`REVIEW_REQUIRED`）。
3. **双主体权限交集、隔离栅栏与检索裁剪范围（`authz.go`）**：实现 `Perm(User) ∩ CapabilityCeiling(Agent)`、`VaultFence` 断继承重置、人类专属治理门禁（`IsHumanGovernanceAuthorized`），以及直接供未来 `SearchProjection` 使用的 `(allowedPrefixes, deniedVaultFencePrefixes)` 差集计算。

- **红线提醒**：`CatalogState`、`SpaceNode`、`AgentCeiling` 的所有方法**必须使用值接收者**（严禁指针接收者触发 `[HP005]`）；严禁声明任何包级 `map`/`slice` `var`（触发 `[HP003]`）；所有新增函数必须被 `authz_test.go` 覆盖（防 `deadcode` 报错）。

---

## 2. 精确文件清单（共 5 个新增文件，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/domain/errors.go` | `domain` | 本分片实际使用并断言的领域错误哨兵 |
| Create | `internal/domain/space_path.go` | `domain` | `SpaceTarget`、`ParseSpaceTarget`、`NormalizeSpacePath`、`AncestorChain`、`IsStrictAncestor`、`LowestCommonAncestor` |
| Create | `internal/domain/catalog.go` | `domain` | `AgentMode`、`PermissionMask`、`SpaceNode`、`AgentCeiling`、`CatalogState`、`NewBootstrapCatalogState` 与 `Clone()` |
| Create | `internal/domain/authz.go` | `domain` | `EffectiveAgentMode`、`EffectivePermissions`、`AllowedSearchScope` 及 5 个目录治理纯变迁函数 |
| Create | `internal/domain/authz_test.go` | `domain_test` | 路径/LCA、双主体交集、`VaultFence`、检索差集与五轴对抗测试 `TestSpaceAuthz_Adversarial` |

---

## 3. 保姆级实现细则（跨分片冻结签名，逐字对齐）

### 3.1 `internal/domain/errors.go` 初始哨兵定义

```go
package domain

import "errors"

var (
	ErrInvalidSpacePath    = errors.New("domain: invalid space path")
	ErrSpaceAlreadyExists  = errors.New("domain: space already exists")
	ErrSpaceNotFound       = errors.New("domain: space not found")
	ErrPermissionDenied    = errors.New("domain: permission denied")
	ErrGovernanceHumanOnly = errors.New("domain: governance operation requires human USER principal")
	ErrInvalidAgentMode    = errors.New("domain: invalid agent mode")
)
```

---

### 3.2 `internal/domain/space_path.go` 精确规则与签名

```go
type SpaceTarget struct {
	BasePath string `json:"base_path"`
	CaseID   string `json:"case_id,omitempty"` // 例如 "/sales/pudong@case-101" -> BasePath="/sales/pudong", CaseID="case-101"
}

func ParseSpaceTarget(raw string) (SpaceTarget, error)
func NormalizeSpacePath(raw string) (string, error)
func AncestorChain(spacePath string) ([]string, error)
func IsStrictAncestor(ancestor, child string) bool
func LowestCommonAncestor(paths []string) (string, error)
```

校验铁律（任一不满足均包装返回 `ErrInvalidSpacePath`；**必须先用 `strings.Split` 校验原始分段，严禁先调 `path.Clean` 静默抹平 `..` / `//` / 尾随 `/`**）：
1. `raw` 不得含首尾空白、反斜杠 `\`、双斜杠 `//`、`.` 或 `..` 段、尾随 `/`（唯一的根 `"/"` 除外），总长度 `<= 256`；
2. 若包含 `@`：至多允许 1 个 `@`；左侧为 `BasePath`，右侧 `CaseID` 必须以 `"case-"` 开头、长度 `>= 6` 且仅含小写字母 `a-z`、数字 `0-9`、`_`、`-`；
3. `BasePath` 必须为 `"/"` 或由 `"/"` 开头的若干非空段组成，每段首字符必须为 `a-z` 或 `0-9`，其余字符仅允许 `a-z`、`0-9`、`_`、`-`（严禁大写字母或特殊符号，确保跨平台大小写不敏感文件系统一致）；
4. `NormalizeSpacePath(raw)`：调用 `ParseSpaceTarget(raw)`，若 `target.CaseID != ""` 则拒绝返回 `ErrInvalidSpacePath`（纯目录路径接口不接受 `@case-*` 覆盖层后缀），否则返回 `target.BasePath`；
5. `AncestorChain("/a/b")` 返回 `[]string{"/", "/a", "/a/b"}`；`AncestorChain("/")` 返回 `[]string{"/"}`；
6. `LowestCommonAncestor(paths)`：`len(paths) == 0` 报 `ErrInvalidSpacePath`；全部路径规范化后求最长公共祖先目录（例如 `["/sales/pudong", "/sales/xuhui"]` 返回 `"/sales"`，`["/sales/pudong", "/hr/payroll"]` 返回 `"/"`）。

---

### 3.3 `internal/domain/catalog.go` 冻结结构体与 `Clone()`

```go
type AgentMode string

const (
	AgentModeReadOnly       AgentMode = "READ_ONLY"
	AgentModeReviewRequired AgentMode = "REVIEW_REQUIRED"
	AgentModeAutopilot      AgentMode = "AUTOPILOT"
)

func (m AgentMode) Valid() bool {
	switch m {
	case AgentModeReadOnly, AgentModeReviewRequired, AgentModeAutopilot:
		return true
	default:
		return false
	}
}

type PermissionMask uint8

const (
	PermNone   PermissionMask = 0
	PermRead   PermissionMask = 1 << 0
	PermWrite  PermissionMask = 1 << 1
	PermGovern PermissionMask = 1 << 2
	PermAll    PermissionMask = PermRead | PermWrite | PermGovern
)

func (p PermissionMask) Has(req PermissionMask) bool { return p&req == req }

type SpaceNode struct {
	Path              string                    `json:"path"`
	VaultFence        bool                      `json:"vault_fence,omitempty"`
	ExplicitAgentMode *AgentMode                `json:"explicit_agent_mode,omitempty"`
	UserGrants        map[string]PermissionMask `json:"user_grants,omitempty"`
}

func (n SpaceNode) Clone() SpaceNode // 深拷贝 ExplicitAgentMode 指针值与 maps.Clone(UserGrants)

type AgentCeiling struct {
	AgentID         string         `json:"agent_id"`
	MaxPerm         PermissionMask `json:"max_perm"`
	AllowedPrefixes []string       `json:"allowed_prefixes,omitempty"`
}

func (a AgentCeiling) Clone() AgentCeiling // slices.Clone(AllowedPrefixes)

type CatalogState struct {
	Spaces        map[string]SpaceNode    `json:"spaces"`
	AgentCeilings map[string]AgentCeiling `json:"agent_ceilings,omitempty"`
}

func NewBootstrapCatalogState(rootAdminUserID string) (CatalogState, error)
func (c CatalogState) Clone() CatalogState
```
- `NewBootstrapCatalogState(rootAdminUserID)`：
  - 用 `protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: rootAdminUserID}.Validate()` 校验管理员身份（非法直接返回错误）；
  - 初始化两个空间：
    1. `"/"`：`ExplicitAgentMode = &READ_ONLY`（保护公共根词典不被 Agent 直改），`UserGrants = {rootAdminUserID: PermAll}`；
    2. `"/general"`：`ExplicitAgentMode = &REVIEW_REQUIRED`。

---

### 3.4 `internal/domain/authz.go` 双主体裁决与目录治理纯函数

```go
func EffectiveAgentMode(cat CatalogState, spaceOrTarget string) (AgentMode, error)
func EffectivePermissions(cat CatalogState, principal protocol.CallerPrincipal, spaceOrTarget string) (PermissionMask, error)
func AllowedSearchScope(cat CatalogState, principal protocol.CallerPrincipal) (allowedPrefixes []string, deniedVaultFencePrefixes []string, err error)
func MatchSearchScope(spacePath string, allowedPrefixes, deniedVaultFencePrefixes []string) bool

func CreateSpace(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, explicitMode *AgentMode, vaultFence bool) (CatalogState, error)
func SetSpaceAgentMode(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, explicitMode *AgentMode) (CatalogState, error)
func SetVaultFence(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, enabled bool) (CatalogState, error)
func GrantPermission(cat CatalogState, actor protocol.CallerPrincipal, spacePath string, subjectID string, mask PermissionMask) (CatalogState, error)
func SetAgentCeiling(cat CatalogState, actor protocol.CallerPrincipal, ceiling AgentCeiling) (CatalogState, error)
```

精确语义要求：
1. **`EffectiveAgentMode`**：用 `ParseSpaceTarget` 取出 `BasePath`，确认 `BasePath` 存在于 `cat.Spaces`（否则 `ErrSpaceNotFound`）；沿 `AncestorChain(BasePath)` 从 `"/"` 向下扫描，初值为 `AgentModeReadOnly`，每遇到 `node.ExplicitAgentMode != nil` 即覆盖当前值。
2. **`EffectivePermissions`**：
   - 先调 `principal.Validate()`，再用 `ParseSpaceTarget` 确认 `BasePath` 存在；
   - 定义内部辅助函数 `resolveGrantAlongTree(cat, identityID, basePath)`：沿 `AncestorChain(basePath)` 自顶向下遍历，若当前节点 `VaultFence == true`（且不是 `"/"`），**先将从祖先继承的 `mask` 清零 `mask = PermNone`**，再执行 `mask |= node.UserGrants[identityID]`；
   - 按 `principal.Kind` 分支：
     - `PrincipalUser`：返回 `resolveGrantAlongTree(cat, principal.IdentityID, basePath), nil`；
     - `PrincipalSystem`：返回 `PermRead | PermWrite, nil`（**绝不授予 `PermGovern`**）；
     - `PrincipalAgent`：
       - 查找 `ceiling, ok := cat.AgentCeilings[principal.IdentityID]`（未注册或 `basePath` 不匹配 `ceiling.AllowedPrefixes` 中任一目录前缀则返回 `PermNone, nil`；前缀匹配规则：`prefix == "/"` 或 `basePath == prefix` 或 `strings.HasPrefix(basePath, prefix+"/")`）；
       - 若 `principal.OnBehalfOfUser != ""`：取 `baseMask := resolveGrantAlongTree(cat, principal.OnBehalfOfUser, basePath)`；
       - 若 `principal.OnBehalfOfUser == ""`（无委托人的独立采集通道 Bot）：取 `baseMask := resolveGrantAlongTree(cat, principal.IdentityID, basePath)`；
       - 返回 **`(baseMask & ceiling.MaxPerm) &^ PermGovern`**, `nil`（强制剥离 `PermGovern`！）。
3. **`AllowedSearchScope` 与 `MatchSearchScope`（对应 `architecture-contract.md` §3.4 防侧信道红线，兼容 `VaultFence` 下子目录再授权）**：
   - 先校验 `principal.Validate()`；按字典序遍历 `cat.Spaces` 所有路径 `p`，计算 `readable[p] = perm.Has(PermRead)`；
   - `allowedPrefixes`：收纳所有 `readable[p] == true` 且其直接父目录不可读（或 `p == "/"`）的最小覆盖前缀；
   - `deniedVaultFencePrefixes`：收纳所有位于某个 `allowedPrefix` 子树下、但 `readable[p] == false` 的最顶层隔离目录（因 `VaultFence` 阻断导致该子树不可读）；
   - **`MatchSearchScope(spacePath, allowedPrefixes, deniedVaultFencePrefixes) bool`**：采用最长匹配语义——`spacePath` 被放行，当且仅当存在某个前缀 `a ∈ allowedPrefixes` 匹配 `spacePath`，且**不存在**任何严格位于 `a` 下方（`IsStrictAncestor(a, d)`）的 `d ∈ deniedVaultFencePrefixes` 同样匹配 `spacePath`（这样 `/internal` 允许、`/internal/hr` 隔离、而 `/internal/hr/public_jobs` 显式再授权给 `alice` 时，`/internal/hr/public_jobs` 仍能被精确放行而不被 `/internal/hr` 误杀！）。
4. **5 个治理变更纯函数**：
   - 全部先检查 `!actor.IsHumanGovernanceAuthorized()` → 返回 `ErrGovernanceHumanOnly`（任何 `AGENT` 或 `SYSTEM` 均硬拒绝！）；
   - `CreateSpace`：要求父目录已存在（例如创建 `"/a/b"` 时 `"/a"` 必须已存在，防止悬空孤儿节点），且 `actor` 对父目录拥有 `PermGovern`（否则 `ErrPermissionDenied`）；若 `explicitMode != nil && !explicitMode.Valid()` 返回 `ErrInvalidAgentMode`；对 `cat.Clone()` 写入新节点并返回；
   - `SetSpaceAgentMode`（对根 `"/"` 若 `explicitMode == nil` 返回 `ErrInvalidAgentMode`）、`SetVaultFence`（根 `"/"` 禁止开启 `VaultFence`，返回 `ErrInvalidSpacePath`）、`GrantPermission`（校验 `subjectID` 为合法 `user:<id>` 或 `agent:<id>`，否则返回 `protocol.ErrInvalidPrincipal`）：均要求 `actor` 对目标 `spacePath` 拥有 `PermGovern`；
   - `SetAgentCeiling`：校验 `ceiling.AgentID` 为合法 `agent:<id>`（否则返回 `protocol.ErrInvalidPrincipal`）、所有 `AllowedPrefixes` 均为合法规范空间路径，且 `actor` 对根 `"/"` 或全部 `AllowedPrefixes` 均拥有 `PermGovern`，自动剥离 `ceiling.MaxPerm &^= PermGovern` 后写入克隆副本。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestSpacePath_NormalizeAncestorsAndLCA`：覆盖 `/`、`/general`、`/china/shanghai/pudong@case-42`、`IsStrictAncestor`、多路径 LCA 及非法路径拒绝；
2. `TestEffectivePermissions_DualPrincipalIntersectionAndVaultFence`：
   - 用户 `user:alice` 在 `/internal` 拥有 `PermRead|PermWrite`，子目录 `/internal/hr` 设 `VaultFence: true` 且仅授权 `user:hr_lead`：断言 `alice` 及代理 `alice` 的 `agent:assistant` 对 `/internal/hr` 权限均为 `PermNone`；
   - `alice` 拥有 `PermRead|PermWrite|PermGovern`，而 `agent:readonly_bot` 上限为 `PermRead`：断言代理后仅剩 `PermRead`（无 `PermWrite`、无 `PermGovern`）；
3. `TestAllowedSearchScope_ExcludesVaultFenceSubtrees`：验证 `alice` 搜索范围输出 `allowedPrefixes: ["/internal"]` 与 `deniedVaultFencePrefixes: ["/internal/hr"]`，且当 `/internal/hr/public_jobs` 显式再授权给 `alice` 时 `MatchSearchScope` 精准放行 `/internal/hr/public_jobs` 而拦截 `/internal/hr`；
4. `TestSpaceAuthz_Adversarial`（五轴对抗矩阵）：覆盖 `AGENT` 与 `SYSTEM` 企图调用 5 个治理函数全部报 `ErrGovernanceHumanOnly`、对 `"/"` 设 `VaultFence` 报 `ErrInvalidSpacePath`、非法 `subjectID`/`AgentID` 报 `protocol.ErrInvalidPrincipal`、跨过不存在父目录建 `/a/b/c` 被拒、JSON 往返及 `Clone()` 零 `nil` Map 崩溃、大小写/路径穿越 `/a/../b` / 反斜杠 `\a` / 空 `@case-` 全部 Fail-Closed。

```powershell
go run ./scripts/check-go-quality.go
```
