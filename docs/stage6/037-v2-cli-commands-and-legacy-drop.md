# 切片 037：L3-2 `erya` CLI v2 命令切换（`space visibility|imports`、`link`、`entity move`、`--expand-hops` 与下线 `symlink`/`hoist`）

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `036`（L3-1 REST v2 端点已就绪）

---

## 1. 目标与边界

将 Stage 5 交付的 `cmd/erya` + `internal/cli` 全面升级至 v2 架构，下线过时的 `symlink` 与 `space hoist` CLI 命令，替换为全新的包可见性、VPC Peering、自由搬家与并集推理命令：
1. **新增命令**：
   - `erya space visibility <space-path> --package PUBLIC|INTERNAL|PRIVATE --default-object PUBLIC|INTERNAL|PRIVATE`
   - `erya space imports <space-path> [--import <path>...] [--clear]`
   - `erya link propose --id <link-id> --source-space <p> --source-entity <id> --target-space <p> --target-entity <id> --predicate <pred>`
   - `erya link modify <link-id> --predicate <pred>`
   - `erya link review <link-id> (--approve | --reject) --comment <text>`
   - `erya link revoke <link-id> --reason <text>`
   - `erya entity move <entity-id> --from <space> --to <space> [--visibility PUBLIC|INTERNAL|PRIVATE] [--auto-accept-links=true|false]`
2. **升级命令**：
   - `erya space mutate`：移除 `--via-symlink` 与 `--expected-epoch` Flag，透传 `v2_write_gate: true`（清晰输出 Owner 直写 `COMMITTED` vs 非 Owner/外部 PR `QUEUED_FOR_REVIEW`）；
   - `erya space query`：`--kind` 新增支持 `UNION_EVAL`，新增 `--expand-hops <int>`（未传时省略以使用服务端默认 `3` 跳；传 `0` 显式禁用按跳扩展）与 `--max-external-facts <int>`；
   - `erya entity preview`：文本表格输出对 `Opaque: true` 节点清晰显示 `[REDACTED]` 标记。
3. **移除过时 CLI 命令与测试**：
   - 删除 `internal/cli/symlink_cmd.go`，从 `internal/cli/root.go` 移除 `symlink` 命令组，从 `internal/cli/space_cmd.go` 移除 `hoist` 子命令，并更新 `catalog_cmd_test.go` / `space_search_cmd_test.go` 去除对旧 `symlink`/`hoist` 命令的调用。

- **严禁触碰**：不删除 `internal/server`、`contracts/actors`、`internal/domain` 中的 v1 代码（全部留给 `038` 原子清理并重跑 TLA+）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/link_cmd.go` | 新增 `erya link propose\|modify\|review\|revoke`（`linkID` 严格 `url.PathEscape`）。 |
| `internal/cli/catalog_cmd.go` | 新增 `erya space visibility` 与 `erya space imports`（校验 `PUBLIC`/`INTERNAL`/`PRIVATE` 枚举）；**同步更新 `writeCatalogText` 与 `catalogSpaceRows` 渲染 `PackageVisibility`/`Imports` 与 `PeerLinks`，并删除引用 `resp.Catalog.Symlinks` 的 `catalogSymlinkRows`**（确保 `038` 删除 `CatalogState.Symlinks` 时 CLI 零编译错误！）。 |
| `internal/cli/space_cmd.go` | 移除 `hoist` 与 `mutate` 的 `--via-symlink`/`--expected-epoch`；`mutate` 启用 `v2_write_gate: true`；**更新 `parseQueryKind` 允许 `UNION_EVAL`**，`query` 新增 `--expand-hops`、`--max-external-facts`。 |
| `internal/cli/entity_cmd.go` | 新增 `erya entity move`，`preview` 文本渲染支持 `Opaque` 哑对象。 |
| `internal/cli/root.go` | 用 `newLinkCmd(rt)` 替换 `newSymlinkCmd(rt)`。 |
| `internal/cli/symlink_cmd.go` | **删除**。 |
| `internal/cli/v2_cli_test.go` & 现有 CLI 测试更新 | 本片完整三层测试矩阵（基于真实 `MemCluster` + `httptest.NewServer(srv.Handler())` + `NewRootCmd()`）。 |

---

## 3. 关键防踩坑契约（保姆级）

1. **`--expand-hops` 指针区分**：仅当 `cmd.Flags().Changed("expand-hops")` 为 `true` 时才在 `UnionEvalOptions` 中填充 `ExpandHops: &hops`；未传该 Flag 时保持 `nil`（触发服务端默认 `3` 跳），传 `--expand-hops 0` 时发送 `"expand_hops": 0`！
2. **`--approve` / `--reject` 不可加 `omitempty`**：`erya link review` 发送 `{"approve": false, "comment": "..."}` 时必须显式带 `"approve": false`，否则被 `decodeValidatedBody` 拒绝 `400`。
3. **`--auto-accept-links` 可选指针**：仅当 `cmd.Flags().Changed("auto-accept-links")` 时才在 `POST /api/v1/entities/move` 中发送 `"new_auto_accept": bool`，避免未传时误覆盖目标实体的 `AutoAcceptLinks` 设置！
4. **`--clear` 与 `--import` 互斥**：`erya space imports /a --clear` 发送 `{"space_path":"/a","imports":[]}`（空数组，绝非 `null`！）；与 `--import` 设 `MarkFlagsMutuallyExclusive` + `MarkFlagsOneRequired`。
5. **所有路径参数 `url.PathEscape`**：`link modify/review/revoke` 的 `<link-id>` 必须经 `url.PathEscape` 拼接，防止 `../` 路径穿越。

---

## 4. 绵密测试矩阵（`internal/cli/v2_cli_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestCLIV2_VisibilityImportsAndUnionQuery_EndToEnd`：`user:admin` 通过 CLI 创建目录、设 `visibility`、`imports`，完成 `link propose` + `link review --approve`，随后 `erya space query /d0 --kind UNION_EVAL --json` 验证默认 3 跳推理成功，再测 `--expand-hops 0` 禁用跨目录扩展。
2. `TestCLIV2_PeerLink_ModifyAndUnilateralRevoke`：通过 CLI 执行 `link modify`（触发重新 `PENDING_TARGET`）-> 目标 Owner `link review --approve` -> 源 Owner `link revoke --reason "ended"`。
3. `TestCLIV2_EntityMoveAndOpaquePreview`：`erya entity move` 下移/跨分支移动实体，验证 `--visibility` 与 `--auto-accept-links` 生效，且无权用户 `erya entity preview` 正确展示 `[REDACTED]`。
4. `TestCLIV2_OwnerDirectWriteVsNonOwnerPR`：Owner 执行 `erya space mutate` 立即 `COMMITTED`，非 Owner 执行 `erya space mutate` 返回 `QUEUED_FOR_REVIEW`（`ExitOK`）并输出 `pending_id`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestCLIV2_RemovedLegacyCommands_ReturnExitUsage`：调用已下线的 `erya symlink ...` 与 `erya space hoist ...` 均返回 `ExitUsage (2)`。
2. `TestCLIV2_InvalidVisibilityOrHopsOrFlags_ReturnExitUsage`：`--package SECRET`、`--expand-hops -1`、`--expand-hops 10`、`space imports --clear --import /a`、`link review` 缺 `--approve/--reject` 或空 `--comment` 均本地拦截返回 `ExitUsage (2)`。
3. `TestCLIV2_MoveWithoutFlag_DoesNotSendNullOrOverwriteAutoAccept`：抓包验证未传 `--auto-accept-links` 时请求体不含 `new_auto_accept` 与 `null` 字段。

### 4.3 对抗性与安全边缘测试（`TestCLIV2_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `bot_governance_refused_across_v2_cli` | `--principal-kind AGENT --identity agent:bot-1 --on-behalf-of user:admin` 依次调 `space visibility`、`space imports`、`link review`、`link revoke`、`entity move` | 全部返回 `ExitAuth (3)`（`403 GOVERNANCE_HUMAN_ONLY`） |
| `link_id_path_traversal_escaped` | `erya link revoke "../../spaces/mode" --reason x` | 经 `url.PathEscape` 转义为单段参数，不误路由至其他端点 |
| `vault_fence_opaque_preview_zero_leak_cli` | 无权 `user:bob` 执行 `erya entity preview <ent> --json` 与 `erya catalog get --json` | `stdout` 与 `stderr` **绝不含 `/vault` 路径或机密实体名** |
| `propose_link_to_vault_returns_exit_not_found` | `user:bob` 用 `erya link propose` 探测 `/vault` 实体 | 返回 `ExitNotFound (4)`，零存在性侧信道 |
| `crlf_injection_in_predicate_or_comment_safe` | `--reason` / `--comment` / `--predicate` 含特殊 JSON 控制字符或引号 | JSON 编码安全转义，不破坏 Wire 帧，不污染 `stdout` |

---

## 5. 验收门禁

1. `CGO_ENABLED=0 go build ./cmd/erya` 零报错；
2. `go run ./scripts/check-go-quality.go` 全量通过。
