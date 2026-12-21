# 切片 038：v1 软链接/单向上提彻底退役、极简 TLA+ 终证与全库死代码清零

> **所属阶段**：Stage 6（v2 全图架构重构收官切片）  
> **SWU 预算**：`C=2 + B=3 + L=1 + S=2 + G=1 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `037`（L3-2 CLI 已全部切换至 v2，零外部调用方依赖 v1 `Symlink`/`Hoist`）

---

## 1. 目标与边界

完成 Stage 6 的最后一步原子清理：彻底删除已被 v2 取代的全部 v1 机制，让代码库、TLA+ 形式化模型与 `deadcode -test` 达到极简、零冗余的终态：
1. **L1 `internal/domain` 清理**：
   - 删除 `internal/domain/symlink.go`、`internal/domain/hoist.go`、`internal/domain/leaf_split.go`；
   - 清理 `CatalogState.Symlinks`、`SpaceState.SymlinkProjections`、`SpaceState.InheritedBaseline`（及 `EffectiveBaselineFacts` 中已无用的软链接投影代码）、`Mention.HoistedAnchor`（若已被自由搬家完全取代且无引用）、`ErrDemotionForbidden` / `ErrSymlinkReadOnly` / `ErrStaleSymlinkEpoch` 等 v1 专属错误常量；
   - 清理 `space_flow_test.go` / `graph_preview_test.go` 中仅测已删 v1 `Symlink`/`Hoist`/`LeafSplit` 的旧用例（保留并强化所有四幕剧认识论、撤回、Mangle 溯源、维基审批与 Bot 回退测试！）；
2. **L2 `contracts/actors` + `internal/actor` + `internal/actorhost` 极简化与 TLA+ 终证**：
   - 从 `contracts/actors/catalog/space_catalog_spec.go` 删除 `CmdRegisterSymlink`、`CmdUnlinkSymlink`、`CmdCommittedUnlink`、`BeginCoordination`、`FinishCoordination`、`CoordPhase`/`InFlightOp` 两阶段协调锁，**同步删除已失效的 `//tla:bound name=Ops`、`InvNoIdleWithInFlightOp` 与 `LiveCoordinatingEventuallyResolves`，替换为极简有效不变式 `InvEpochPositive`（`s.ctrl.Epoch >= 1`）**；
   - 从 `contracts/actors/space/space_spec.go` 删除 `DispatchProjection`、`ReceiveProjection`、`ProjectionQueue`、`MutCommittedWithProj`、`ReviewApprovedWithProj`、`ViaSymlink*`/`Hoist*` 字段，**同步删除已失效的 `//tla:bound name=ViaSpaces`、`//tla:bound name=MaxProjQueue`、`InvProjectionRequiresCommittedRevision` 与 `LiveProjectionQueueDrains`，替换为极简有效不变式 `InvRevisionNonNegative`（`s.ctrl.RevisionEpoch >= 0`）**，并将 `ApplySpaceMutationV2` 设为 `SpaceActor.ApplyMutation` 的唯一默认写门禁；
   - 从 `contracts/actors/erya_cluster_compose.go` 删除 `CatalogToSpace` 与 `HostToViaProj` 通道（仅保留最核心的 3 条干净通道：`SpaceToJournal`、`CatalogToJournal`、`SpaceToCatalog`！）；
   - 运行 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out ...`（及 `--compose ... --tla-out ...`）重生所有 `.gen.go` 与 `.tla`，运行 `go run ./scripts/verify-tla.go` 通过极简模型的全量 TLC 验证并刷新 `verification/tla/generated/proofs.lock.json`；
   - 同步精简 `internal/actorhost` 中的 `OutboxTransformer`（移除已废弃的软链接投影转换分支）。
3. **L3-1 `internal/server` 清理**：
   - 删除 `internal/server/unlink_fence.go`；
   - 从 `internal/server/server.go`、`handlers_catalog.go`、`handlers_space.go`、`facade.go` 删除 `/api/v1/symlinks*`、`/api/v1/spaces/hoist`、祖先本体链 `CollectAncestorOntologies`（若不再被使用）与 `v2_write_gate` 过渡开关（默认强制走 v2 写门禁）；
   - 清理 `catalog_api_test.go` / `space_api_test.go` 中仅测已删 v1 路由的旧用例，确保保留的四幕剧/审批/回退/检索/事件流测试全部基于 v2 模型绿灯运行。

- **严禁触碰**：`tools/*`、`internal/actorrt/*`、`internal/relay/*`、`internal/daprhost/*`、`internal/search/*`、`EventJournalActor` 与 `internal/cli/events_*`（均不受 v1 退役影响）。

---

## 2. 精确变更清单

| 层级 | 删除文件 | 精简修改文件 |
| :--- | :--- | :--- |
| **L1 Domain** | `internal/domain/symlink.go`, `internal/domain/hoist.go`, `internal/domain/leaf_split.go` | `catalog.go`, `space_state.go`, `governance.go`, `evaluator.go`, `graph_preview.go`, `errors.go`, `space_flow_test.go`, `graph_preview_test.go` |
| **L2 Actors & TLA+** | 无（重新生成 `.gen.go` & `.tla`） | `contracts/actors/catalog/space_catalog_spec.go`, `contracts/actors/space/space_spec.go`, `contracts/actors/erya_cluster_compose.go`, `internal/actor/{catalog,space}/domain/logic.go`, `internal/actorhost/*`, `verification/tla/generated/*` |
| **L3-1 Server** | `internal/server/unlink_fence.go` | `server.go`, `facade.go`, `handlers_catalog.go`, `handlers_space.go`, `handlers_graph.go`, `catalog_api_test.go`, `space_api_test.go` |
| **L3-2 CLI** | 无 | `internal/cli/space_cmd.go`（若移除 `v2_write_gate` 过渡字段） |

---

## 3. 退役后必须保有的核心不变式（保姆级校验清单）

1. **零死代码（`deadcode -test`）**：所有被删机制关联的辅助函数（如 `maskRegisterSymlinkError`、`finishHoistDurably`、`resolveUnlinkLinkID`、`firstHostLink`、`hoistedAliasMap` 等）必须一并清干净，确保 `deadcode -test -json ./...` 输出零告警！
2. **极简 TLA+ 模型属性**：
   - `SpaceCatalogActor` 保持 `Epoch` 单调递增与 `SPACE_TO_JOURNAL` Outbox 至少一次投递不变式；
   - `SpaceActor` 保持 `RevisionEpoch` 单调递增、`SPACE_TO_JOURNAL` 与 `SPACE_TO_CATALOG` Outbox 投递不变式；
   - `EryaCluster` 联合模型（3 成员、3 通道）通过容器化 TLC 穷举验证，状态空间应较 v1 大幅缩减且零死锁、零不变式违背。
3. **四幕剧与零泄漏回归零退化**：
   - 四个号码（车祸搬箱子 -> 推导四名 POI -> 证词撤回 -> 保留独立结论并列出待复查收据）在 L1、L2、L3-1 REST、L3-2 CLI 四层仍 100% 端到端通过；
   - `SearchProjection`（SQLite FTS5）与 `erya events watch`（NDJSON 游标自愈）全程零回归。

---

## 4. 绵密回归与安全对抗测试矩阵（红灯先行 / 退役校验）

### 4.1 主流程回归（Happy Path）
1. `TestStage6Retirement_FourActEpistemic_EndToEndAcrossAllLayers`：在退役 v1 后，跑通 `erya server --in-memory` + `erya` CLI 完整四幕剧 + 跨目录 `PeerLink` 3 跳推理 + `entity move` + `search` + `events watch`。
2. `TestStage6Retirement_TLAProofsFreshAndPassing`：验证 `go run ./scripts/verify-tla.go` 对极简后的 3 个单 Actor 模型 + 1 个 `--compose` 联合模型全部通过。

### 4.2 典型错误流程（Typical Error Paths）
1. `TestStage6Retirement_RemovedV1RoutesReturn404`：请求已退役的 `POST /api/v1/symlinks`、`DELETE /api/v1/symlinks/x`、`POST /api/v1/spaces/hoist` 全部稳定返回 `404 Not Found`（绝不 500 panic）。

### 4.3 对抗性与安全边缘测试（`TestStage6Retirement_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `v2_write_gate_enforced_by_default_without_flag` | 客户端故意不传 `v2_write_gate` 字段，以非 Owner 身份向 `POST /api/v1/spaces/mutations` 提交写入 | 默认强制走 v2 写门禁返回 `202 Accepted`（`QUEUED_FOR_REVIEW`），不可靠省略字段绕过强制 PR |
| `zero_v1_symbols_left_in_production_packages` | 编译检查与 `deadcode -test` 扫描全仓 | 零残留 `Symlink` / `Hoist` / `LeafSplit` / `BeginCoordination` / `ReceiveProjection` 生产符号 |
| `vault_fence_zero_leakage_across_all_v2_surfaces` | 无权用户同时探测 `/api/v1/catalog`、`/api/v1/links`、`/api/v1/entities/preview`、`/api/v1/spaces/query`（`UNION_EVAL`）、`/api/v1/search`、`/api/v1/events/stream` | 六大接口 100% 零路径、零实体名、零存在性侧信道泄漏 |

---

## 5. 验收门禁（Stage 6 最终收官门禁）

1. `CGO_ENABLED=0 go build ./cmd/erya` 零错误；
2. `go run ./scripts/verify-tla.go` 全量通过并刷新 `proofs.lock.json`；
3. **`go run ./scripts/check-go-quality.go`** 全量通过（`gofmt`、`go vet`、`golangci-lint` 含 `gosec`/`rowserrcheck`/`sqlclosecheck`、`hookspurity`、`deadcode -test`、`go test -race -count=1 ./...` 与按需 TLA+ 证明）。
