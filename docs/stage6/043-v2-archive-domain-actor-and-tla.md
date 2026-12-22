# 切片 043：L1 软归档与防孤儿恢复领域核 + L2 `SpaceCatalogActor` 归档命令与 TLA+ 不可复活证明

> **所属阶段**：Stage 6 · Wave B（严格遵守 `AGENTS.md` §2：TLA+ 模型与 L1/L2 独立成片，**绝不与 Server/CLI 混装！**）  
> **SWU 预算**：`C=3 + B=2 + L=1 + S=2 + G=1 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `039`（极简 3 通道 TLA+ 与 v2 核心底座已就绪）

---

## 1. 目标与边界

严格拆分原 `042` 为两片：本片 `043` 专注 **L1 纯领域模型 + L2 `SpaceCatalogActor` 命令 + 独立单链 TLA+ 证明**（零 Server/CLI 改动，保持全仓编译 100% 绿灯），下片 `044` 专注 L3-1 跨 Actor 编排、搜索过滤与 L3-2 CLI：
1. **L1 软归档与防孤儿恢复纯领域核（`internal/domain/archive.go`）**：
   - 在 `SpaceNode` 与 `EntityMeta` 新增软归档元数据：`Archived bool`、`ArchivedAtSeq uint64`、`ArchivedBy string`、`ArchiveBatchID string`、`ArchiveMode string`（`"DIRECT"` / `"CASCADE"`）；
   - **`ArchiveSpace(cat, actor, req)`**：
     - 严禁归档根目录 `/`（返回 `ErrRootCannotArchive`）；要求 `confirm_path == norm(space_path)` 与非空 `reason`；
     - 校验调用者对目标目录及子树中**所有活跃下级目录**均具备人类 `PermGovern`；
     - 级联标记子树目录与旗下全部实体为 `Archived = true`（记录 `ArchiveBatchID`），将涉及的跨目录 `PeerLink` 全部单方置为 `PeerLinkRevoked`，并返回 `AffectedSpacePaths`、`AffectedEntityIDs` 与 `RevokedLinkIDs` 供 L3 层同步给 `SpaceActor` 写墓碑；
   - **`ArchiveEntities(cat, actor, req)`**：单/批量归档实体（校验归属目录人类 `PermGovern`），单方置关联 `PeerLink` 为 `PeerLinkRevoked`；
   - **`RestoreArchived(cat, actor, req)`**（严格防孤儿与权限校验）：
     - 情况 A（恢复至原路径）：原目录活跃且无路径冲突 -> 校验原目录人类 `PermGovern`；
     - 情况 B（重定向至目标活跃目录 `ToSpacePath`）：强制校验 **原归档目录 + 目标活跃目录双边人类 `PermGovern`**；
     - 情况 C（`WithParents == true` 连同已归档祖先目录一并恢复）：强制校验 **每一个待恢复的已归档祖先目录 + 最近一个活跃父目录的全部人类 `PermGovern`**；
     - **路径碰撞保护**：若原路径已被新建同名活跃目录占用，严格返回 `ErrPathConflict`；
     - **两条绝对安全红线**：① **严禁复活任何 `PeerLinkRevoked` 跨目录边**；② **绝不提供物理删除/清空回收站函数**；
   - **活跃视图自动过滤**：`CanCallerReadObject`、`AllowedSearchScope`、`ResolveEntityAccess` 对 `Archived == true` 的目录或实体一律返回不可访问（绝不泄漏至活跃目录树、搜索或推理！）；
   - 提供确定性墓碑命名助手 `ArchiveTombstoneID(batchID, claimID string) string`（生成 `"tb-archive-" + batchID + "-" + claimID`），供 `044` 精确区分「归档生成的墓碑」与「归档前人工撤回的墓碑」（防止恢复时误复活人工撤回的声明！）。
2. **L2 `SpaceCatalogActor` 增量命令 + `contracts/actors/peerlink/peer_link_spec.go` TLA+ 扩展证明**：
   - `SpaceCatalogSpec` 新增 `CmdArchiveSpace`、`CmdArchiveEntities`、`CmdRestoreArchived`（继续走通用 `CmdCommitted`/`CmdRejected`，零单态 `BranchRequire` 碰撞！）；
   - 在 `036` 创建的独立契约 `contracts/actors/peerlink/peer_link_spec.go` 中增加 `ArchiveRevoke` 与 `RestoreEntity` 迁移，经 `tools/specgen/cmd/specgen` + TLC 数学证明：**无论发生多少次 `RestoreEntity`，已被归档置为 `REVOKED` 的 `PeerLink` 绝不可能自动变回 `ACTIVE`**！

- **严禁触碰**：`internal/server/*`、`internal/cli/*`、`web/*`（L3 编排与 CLI 全部留给 `044`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/errors.go` & `archive.go` & `catalog.go` & `visibility.go` & `authz.go` | 新增 `ErrPathConflict`、`ErrRootCannotArchive`；实现 `ArchiveSpace`/`ArchiveEntities`/`RestoreArchived`/`QueryArchivedCatalogItems`/`ArchiveTombstoneID`；活跃范围自动排除 `Archived == true`。 |
| `internal/domain/archive_test.go` | 本片 L1 完整三层测试矩阵（双边/全祖先校验、`PATH_CONFLICT`、禁复活 `REVOKED`、归档排除）。 |
| `contracts/actors/catalog/space_catalog_spec.go` & `contracts/actors/peerlink/peer_link_spec.go` | 新增 3 个归档/恢复目录命令；在独立 `peer_link_spec.go` 增加 `ArchiveRevoke`/`RestoreEntity` TLA+ 证明并刷新 `proofs.lock.json`。 |
| `internal/actor/catalog/domain/logic.go` & `v2_archive_logic_test.go` | 实现 3 个目录命令及 `MemHarness` 单测（并映射 `ErrPathConflict -> "PATH_CONFLICT"`、`ErrRootCannotArchive -> "INVALID_INPUT"`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestArchiveDomain_CascadeArchiveAndTwoRestorePaths`：级联归档非空子树 `/dept`（含子目录、实体、活跃 `PeerLink`）-> 活跃视图与 `CanCallerReadObject` 100% 隐藏 -> 分别测试「重定向至 `/other`」与「`WithParents=true` 连同父目录恢复」，断言 `PeerLink` 始终保持 `REVOKED`！
2. `TestCatalogActor_ArchiveAndRestore_TLAVerified`：`MemHarness` 执行 `CmdArchiveSpace`、`CmdArchiveEntities`、`CmdRestoreArchived`，并确认 `verify-tla.go` 通过包含 `RestoreEntity` 的 `peer_link_spec.go` 证明。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestArchiveDomain_RootCannotArchiveOrConfirmMismatch`：归档 `/` 或 `confirm_path` 不匹配返回 `ErrRootCannotArchive` / `ErrInvalidInput`。
2. `TestArchiveDomain_RestorePathConflict`：原路径已建同名活跃目录返回 `ErrPathConflict`。

### 3.3 对抗性与安全边缘测试（`TestArchiveDomain_Adversarial`）
- **`restore_with_parents` 缺任一祖先或活跃父 `PermGovern` 均被拒**；
- **`restore_redirect` 缺原归档目录或目标活跃目录任一 `PermGovern` 均被拒**；
- **`AGENT` 调归档/恢复一律返回 `ErrGovernanceHumanOnly`**；
- **无物理删除函数且 `ArchiveTombstoneID` 与普通人工墓碑前缀严格隔离**。

---

## 4. 验收门禁

1. `go run ./scripts/verify-tla.go` 全部模型通过并刷新 `proofs.lock.json`；
2. `go run ./scripts/check-go-quality.go` 全量通过。
