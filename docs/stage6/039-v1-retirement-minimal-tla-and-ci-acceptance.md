# 切片 039：v1 软链接/单向上提彻底退役、极简 TLA+ 终证与 8 大 CI 反例全量验收

> **所属阶段**：Stage 6（v2 五维正交重构收官切片）  
> **SWU 预算**：`C=2 + B=3 + L=1 + S=2 + G=1 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `038`（CLI 已全面切换至 v2，且 `032`–`038` 全部就绪）

---

## 1. 目标与边界

严格遵循评审 §五 实施次序：**先确认移动、权限、重放与全部 8 大 CI 反例（`CE-01`..`CE-08`）验收通过，再原子删除全部 v1 过时实现、完成极简 TLA+ 终证与 `deadcode -test` 全库清零**：
1. **L1 `internal/domain` 退役清理**：
   - 删除 `internal/domain/symlink.go`、`internal/domain/hoist.go`、`internal/domain/leaf_split.go`；
   - 清理 `CatalogState.Symlinks`、`SpaceState.SymlinkProjections`、`SpaceState.InheritedBaseline`、`EffectiveBaselineFacts`、`Mention.HoistedAnchor`、`PendingRevision` 的 hoist/symlink 字段、`PendingOrigin`、`ApplySpaceMutationWithOrigin`（统一由 `ApplySpaceMutationV2` 承担）、`adjacency.go` 中旧软链接/上提足迹与基线邻接函数（`FootprintSymlinkRO`/`RW`/`HoistedBaseline`、`collectSymlinkFootprints`、`collectBaselineFootprint`、`addBaselineFactsAdjacency`、`hasEffectiveBaselineFacts`）、`graph_preview.go` 中旧 `RecommendCreateSymlink`/`RecommendHoistToLCA`/`spaceEffectiveOntology`、`evaluator.go` 中旧 `hoistedAliasMap` 及 v1 专属错误常量（`ErrDemotionForbidden`、`ErrSymlinkReadOnly`、`ErrStaleSymlinkEpoch`），并同步更新 `DiffSpaceRevisions`、`ReplayCandidateRule` 与 `governance_test.go`；
   - 清理 `space_flow_test.go` / `graph_preview_test.go` 中仅测已删 v1 `Symlink`/`Hoist`/`LeafSplit` 的旧用例（保留并强化所有四幕剧认识论、撤回、Mangle 溯源、维基审批与 Bot 回退测试）。
2. **L2 `contracts/actors` + `internal/actor` + `internal/actorhost` + `tools/specgen/compose.go` 唯一例外清理与 TLA+ 终证**：
   - 从 `contracts/actors/catalog/space_catalog_spec.go` 删除 `CmdRegisterSymlink`、`CmdUnlinkSymlink`、`CmdCommittedUnlink`、`BeginCoordination`、`FinishCoordination`、`CoordPhase`/`InFlightOp` 及失效的 `//tla:bound name=Ops`、`InvNoIdleWithInFlightOp`、`LiveCoordinatingEventuallyResolves`；保留 `InvEpochPositive`（单链 Peering 状态机由独立 `contracts/actors/peerlink/peer_link_spec.go` 持续验证）；
   - 从 `contracts/actors/space/space_spec.go` 删除 `DispatchProjection`、`ReceiveProjection`、`ProjectionQueue`、`MutCommittedWithProj`、`ReviewApprovedWithProj`、`ViaSymlink*`/`Hoist*`、`UseV2WriteGate` 过渡开关（唯一默认走 `ApplySpaceMutationV2`）及失效的 `ViaSpaces`/`MaxProjQueue`/`InvProjectionRequiresCommittedRevision`/`LiveProjectionQueueDrains`，保留极简有效不变式 `InvRevisionNonNegative`；
   - 从 `contracts/actors/erya_cluster_compose.go` 删除 `CatalogToSpace` 与 `HostToViaProj` 通道（仅保留最核心的 3 条干净通道：`SpaceToJournal`、`CatalogToJournal`、`SpaceToCatalog`！）；
   - **唯一授权的 `tools/` 极小例外**：同步更新 `tools/specgen/compose.go` 的 `eryaClusterRequiredChannels`（移除已退役的 `SYMLINK_PROJECTION`，仅强校验 3 条 v2 通道）及 `tools/specgen/compose_test.go` 对应断言；
   - 同步清理 `internal/actor/catalog/types.go`（删除 `LastUnlinked`）、`internal/actor/space/types.go`（删除 `PendingProjPayload`/`PendingProjections`/`LinkEpochs`/`UnlinkedLinks`/`DispatchedProjections`）、`internal/actor/{catalog,space}/domain/logic_test.go` 中测旧 `FinishCoordination`/`ReceiveProjection` 的旧用例，以及 `internal/actorhost/{mem_cluster,dapr_host,transformers}.go` 中的 `BeginCoordination`/`FinishCoordination`/`DispatchProjection`/`ReceiveProjection`/`assignSpaceProjectionLink` 投影绑定；
   - 运行 `go run ./tools/specgen/cmd/specgen --spec ... --go-out ... --tla-out ...` 与 `--compose ...`，再运行 `go run ./scripts/verify-tla.go` 刷新 `verification/tla/generated/proofs.lock.json`；
3. **L3-1 `internal/server` 清理**：
   - 删除 `internal/server/unlink_fence.go`；
   - 删除 `/api/v1/symlinks*`、`/api/v1/spaces/hoist`、`facade.go` 中的 `CollectAncestorOntologies`（唯一保留 `CollectImportedOntologies`）、`Options.EnableV2WriteGate` 过渡开关（无条件强制 v2 写门禁！），**保留 `037` 重命名后的 `resolveRouteLinkID` 供 `/api/v1/links/{linkID}/*` 使用**，并彻底删除已失活的旧辅助函数（`handlers_catalog.go` 的 `maskSymlink*`/`normalizedSymlinkShape`/`callerCanUnlink`/`symlinkObservable`、`handlers_space.go` 的 `writeWriteThroughError`/`pendingProjectionOrigin`/`pendingRevisionState`/`completeApprovedHoist`/`validateHoistPaths`/`commitHoist`/`hoistHasRedirectTargets`/`hoistRedirectApplied`/`writeHoistError`/`firstHostLink`）确保 `deadcode -test` 零告警；
   - 清理 `catalog_api_test.go` / `space_api_test.go` 中仅测已删 v1 路由的旧用例。
4. **8 大优先 CI 反例汇总套件与实际成本基准（`internal/server/stage6_acceptance_test.go`）**：
   - 建立集中式 `TestStage6_CI_Counterexamples`（逐条覆盖 `CE-01`..`CE-08`）与 `BenchmarkStage6_RootsEval_CostIsolation`（验证向目录增加 10 倍无关事实后，`ROOTS` 查询的 `RowsRead`、`PayloadBytes` 与 `ns/op` 保持常量级且端到端远低于 `5s`！）。

- **严禁触碰**：`tools/hookspurity/*`、`tools/tla/*`、`internal/actorrt/*`、`internal/relay/*`、`internal/daprhost/*`、`internal/search/*`、`EventJournalActor` 与 `internal/cli/events_*`（`tools/specgen/compose.go` + `compose_test.go` 仅限本片授权的 3 通道清单更新）。

---

## 2. 精确变更清单

| 层级 | 删除文件 | 精简 / 新增文件 |
| :--- | :--- | :--- |
| **L0 Compose 校验例外** | 无 | `tools/specgen/compose.go`（`eryaClusterRequiredChannels` 精简为 3 通道）、`tools/specgen/compose_test.go` |
| **L1 Domain** | `internal/domain/symlink.go`, `internal/domain/hoist.go`, `internal/domain/leaf_split.go` | `catalog.go`, `space_state.go`, `adjacency.go`, `mentions.go`, `revision.go`, `governance.go`, `evaluator.go`, `graph_preview.go`, `errors.go`, `governance_test.go`, `space_flow_test.go`, `graph_preview_test.go` |
| **L2 Actors & TLA+** | 无（`specgen` 重生 `.gen.go` & `.tla`） | `contracts/actors/catalog/space_catalog_spec.go`, `contracts/actors/space/space_spec.go`, `contracts/actors/erya_cluster_compose.go`, `internal/actor/{catalog,space}/types.go`, `internal/actor/{catalog,space}/domain/{logic,logic_test}.go`, `internal/actorhost/{mem_cluster,dapr_host,transformers}.go`, `verification/tla/generated/*` |
| **L3-1 Server** | `internal/server/unlink_fence.go` | `server.go`, `facade.go`, `handlers_catalog.go`, `handlers_space.go`, `handlers_graph.go`, `catalog_api_test.go`, `space_api_test.go`, 新增 `stage6_acceptance_test.go` |
| **L3-2 CLI** | 无 | `internal/cli/server_cmd.go`（移除已无必要的 `EnableV2WriteGate` 过渡字段） |

---

## 3. 终态验收测试与基准矩阵（`internal/server/stage6_acceptance_test.go`）

### 3.1 集中式 8 大 CI 反例验收（`TestStage6_CI_Counterexamples`）
1. **`CE-01` 目录重排不变性**：`Jordan -> 账户 -> 事务所` 放 1/2/3 个目录，`ROOTS` 1 跳仅达账户、2 跳达事务所，移动前后结论与独立证据根等价。
2. **`CE-02` 边界与导入纪律**：根无可见邻居 + 大量无关同目录事实；仅导规则时 0 跳零加载无关事实；显式导数据有记录且不隐式扩起点。
3. **`CE-03` 移动、撤回与隐私回收**：搬家后命中原属性 -> 撤回旧来源 Claim 失去依据 -> 移入私密目录后旧索引/证明/缓存全不可读。
4. **`CE-04` 跨目录反证与同根去重**：A 支持 P + B 反驳 P -> `CONTESTED`；撤回 B -> `SUPPORTED`；A 经 `imports` + BFS 重复进入只计 1 根。
5. **`CE-05` 预算截断与否定安全**：唯一反证在上限之外 -> `INCOMPLETE_BUDGET_EXCEEDED` + `Publishable=false`，绝不认定 P 或触发“无冲突”动作。
6. **`CE-06` 异步晚到重验**：旧快照结果在新增反证边或收紧权限后重验失败，无权者拿不到旧数据。
7. **`CE-07` 审批重放与越权跳过**：修改语义后旧版本批准返回 `STALE_LINK_VERSION`；源端非 Owner 不能借目标 `auto_accept_links` 跳过 `PENDING_SOURCE`。
8. **`CE-08` 实际成本与写入韧性**：验证 `RowsRead`/`PayloadBytes`/`ActorWaitMs`/`TotalElapsedMs` 记录完整，无关目录增长不引发整目录拷贝，写入差分超预算仍可成功提交事实并触发 `EventFactCommittedReevalPending`（`"erya.space.fact_committed_reeval_pending"`）。

### 3.2 退役路由与安全回归
1. `TestStage6Retirement_RemovedV1RoutesReturn404`：`POST /api/v1/symlinks`、`DELETE /api/v1/symlinks/x`、`POST /api/v1/spaces/hoist` 全部稳定返回 `404`。
2. `TestStage6Retirement_FourActEpistemicAndEventsSearchZeroRegression`：四幕剧认识论闭环 + SQLite FTS5 全局检索 + `erya events watch` NDJSON 游标自愈全部绿灯。
3. `BenchmarkStage6_RootsEval_CostIsolation`：对比 `100` vs `5000` 条无关同目录事实下的 `ROOTS` 查询 `RowsRead`、`PayloadBytes` 与耗时。

---

## 4. 验收门禁（Stage 6 最终收官门禁）

1. `CGO_ENABLED=0 go build ./cmd/erya` 零报错；
2. `go run ./scripts/verify-tla.go` 极简 3 通道模型全量通过并刷新 `proofs.lock.json`；
3. `go test -bench=BenchmarkStage6_RootsEval_CostIsolation -benchmem ./internal/server/...` 通过；
4. **`go run ./scripts/check-go-quality.go`** 全量通过（`gofmt`、`go vet`、`golangci-lint` 含 `gosec`/`rowserrcheck`/`sqlclosecheck`、`hookspurity`、`deadcode -test` 零告警、`go test -race -count=1 ./...` 与按需 TLA+ 证明）。
