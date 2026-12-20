# 分片 026：异步 `JournalIndexer`（含 `Gap` 自动全量重建）与 `GET /api/v1/search` 零泄漏全局检索端点

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §3.4、§4.2。
> **前置依赖**：`022`（`ActorClient`、`Server`）、`023`（空间写入与查询）、`024`（游标事件流）、`025`（`internal/search` `ProjectionBackend` + `SQLiteFTS5Backend`）。
> **工作量预算**：`C=3, B=3, L=1 (≈600 LOC touched), S=3, G=0 => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片把 `025` 的 `SearchProjection` 与 `EventJournalActor` 游标流打通成完整的 CQRS 旁路检索闭环，并在 `internal/server` 上线 `GET /api/v1/search`：
1. **事件驱动异步索引器（`internal/search/indexer.go`）**：
   - 以 `protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:search-indexer"}` 身份消费 `EventJournalActor.PollEvents`，根据每批事件的 `SpacePath` 按空间去重读取最新 `SpaceState`，将空间内有效实体提及（`DocEntity`）、生效词条（`DocTerm`）、不可变观测原文（`DocObservation`，保留未撤回项与审计原文标记）与正式修订（`DocRevision`）原子调用 `ReplaceSpaceDocuments(ctx, spacePath, docs)` 刷新至 `ProjectionBackend` 并保存 `ProjectionCheckpoint`；
   - **`GapDetected` 自愈全量重建**：当 `PollEvents` 返回 `GapDetected == true`（`EPOCH_MISMATCH` 或 `CURSOR_EVICTED`）时，索引器自动调用 `backend.ResetAll(ctx)`，向 `SpaceCatalogActor` 读取全树空间列表并逐空间重建投影快照，再将断点推进到最新 `(JournalEpoch, NextCursor)`，彻底杜绝漏索引！
   - 提供确定性单步同步方法 `SyncOnce(ctx) (processed int, rebuilt bool, err error)`（单测零 `time.Sleep` 确定性驱动！）与后台常驻循环 `Run(ctx)`。
2. **零泄漏全局检索端点（`GET /api/v1/search`，`internal/server/handlers_search.go`）**：
   - 仅查询 `SpaceCatalogActor.GetCatalogSnapshot` 拿到调用者的 `(AllowedPrefixes, DeniedVaultFences)`，随后直接查只读 `SearchBackend.Query`——**检索过程绝不唤醒任何业务 `SpaceActor`**；
   - 若请求指定 `space` 前缀参数且调用者对该前缀无权，静默返回 `200 {"hits":[]}`（零侧信道！）。

---

## 2. 精确文件清单（共 4 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Create | `internal/search/indexer.go` | `search` | `JournalSource` 窄接口、`Indexer`（`NewIndexer`、`SyncOnce`、`Run`、`RebuildAll` 与 `BuildSpaceDocuments`） |
| Create | `internal/server/handlers_search.go` | `server` | `GET /api/v1/search` Handler 与 `actorJournalSource` 适配器（将 `ActorClient` 接到 `search.JournalSource`） |
| Modify | `internal/server/server.go` | `server` | 在 `Options` 中增加可选 `SearchBackend search.ProjectionBackend`，挂载 `GET /api/v1/search`（未配置返回 `503`） |
| Create | `internal/server/search_api_test.go` | `server_test` | `MemCluster` + `SQLiteFTS5` + `Indexer` + `httptest.NewServer` 端到端全链路与 `TestSearchAPI_Adversarial` |

---

## 3. 保姆级实现细则（零循环依赖 + 确定性可测！）

### 3.1 `internal/search/indexer.go` 窄接口与导出 API（避免 `internal/search` 反向依赖 `internal/server`！）

```go
package search

import (
	"context"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// JournalSource decouples internal/search from internal/server and actorhost.
type JournalSource interface {
	ListCatalogSpaces(ctx context.Context) (domain.CatalogState, error)
	FetchSpaceState(ctx context.Context, spacePath string) (domain.SpaceState, error)
	PollJournal(ctx context.Context, cat domain.CatalogState, sub protocol.CallerPrincipal, req domain.JournalPollReq) (domain.JournalPollResp, error)
}

type Indexer struct { /* source, backend, pollInterval */ }

func NewIndexer(source JournalSource, backend ProjectionBackend, pollInterval time.Duration) (*Indexer, error)
func (idx *Indexer) SyncOnce(ctx context.Context) (processed int, rebuilt bool, err error)
func (idx *Indexer) RebuildAll(ctx context.Context) error
func (idx *Indexer) Run(ctx context.Context) error
func BuildSpaceDocuments(space domain.SpaceState, updatedCursor uint64) []SearchDocument
```
- **`RebuildAll(ctx)` O(1) 队尾断点推进（杜绝空日志或重建后死循环重跑！）**：
  - 先用 `PollJournal(cat, systemPrincipal, JournalPollReq{AfterCursor: math.MaxUint64})` 探测当前最新 `(JournalEpoch, tailCursor = resp.NextCursor)`（空日志时 `tailCursor == 0`）；
  - 随后调用 `backend.ResetAll(ctx)`，遍历 `ListCatalogSpaces` 返回的所有空间依次 `FetchSpaceState` + `ReplaceSpaceDocuments(ctx, spacePath, BuildSpaceDocuments(state, tailCursor))`；
  - 最后持久化 `backend.SaveCheckpoint(ctx, ProjectionCheckpoint{JournalEpoch: resp.JournalEpoch, LastCursor: tailCursor})`，确保下一次 `SyncOnce` 直接从最新断点平稳续跑！
- **`BuildSpaceDocuments` 确定性文档提取**：
  - 按 ID 字典序依次提取：① `space.Ontology.Terms`（未废弃词条 → `DocTerm`，`DocID = "term:"+spacePath+":"+name`）；② `space.Ledger.Observations`（仅未撤回观测 → `DocObservation`，`DocID = "obs:"+spacePath+":"+obs.ID`，`Body = obs.Excerpt`）；③ `space.Ledger.Mentions`（所属观测未撤回的提及 → `DocEntity`，`DocID = "ent:"+spacePath+":"+m.ID`，`EntityID = m.ID`）；④ `space.Revisions`（`DocRevision`，`DocID = fmt.Sprintf("rev:%s:%d", spacePath, rev.RevID)`，`Body = rev.Summary`）。
- **`GET /api/v1/search` 查询参数与响应**：
  - 参数：`q`（必填关键词，空串返回 `400`）、`space`（可选目录前缀，非法路径返回 `400`）、`kind`（可选逗号分隔 `ENTITY,TERM,OBSERVATION,REVISION`）、`limit`（可选整数，默认 `20`）；
  - 未配置 `SearchBackend` 时返回 `503 {"code":"SEARCH_UNAVAILABLE","message":"search projection backend is not configured"}`；
  - 已配置时将 `GetCatalogSnapshot(Caller: &principal)` 返回的 `AllowedPrefixes` 与 `DeniedVaultFences` 注入 `search.SearchQuery` 执行查询返回 `200` + `search.SearchResponse`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestSearchAPI_EndToEndIndexingAndVaultFenceZeroLeakage`：
   - 用 `MemCluster` + 临时文件 `SQLiteFTS5Backend` + `search.NewIndexer` + `httptest.NewServer` 跑通全链路：
   - 写入中文事故观测 `"黑色手提箱出现在车祸现场"` 至 `/sales/pudong`，写入绝密薪资观测 `"核心高管黑色手提箱奖金方案"` 至 `/internal/hr`（`VaultFence: true`）；
   - `WaitOutboxDrained` → 调 `indexer.SyncOnce(ctx)`；
   - `user:alice`（可读 `/sales/pudong` 与 `/internal`，无权 `/internal/hr`）请求 `GET /api/v1/search?q=黑色手提箱`，断言**仅命中 `/sales/pudong`，`/internal/hr` 100% 静默零泄漏**；请求 `GET /api/v1/search?q=奖金方案`，断言返回 `200 {"hits":[]}`；
   - 人类管理员 `user:admin` 搜索 `"奖金方案"` 则正常命中 `/internal/hr`！
2. `TestSearchAPI_EpochRotationTriggersAutomaticGapRebuild`：调用 `cluster.Journal().RotateEpoch(...)` 制造纪元断档，再调 `indexer.SyncOnce(ctx)`，断言返回 `rebuilt == true` 且全库文档与新 `JournalEpoch` 断点重建成功、搜索结果完整无缺失！
3. `TestSearchAPI_Adversarial`：覆盖未配置 `SearchBackend` 返回 `503`、空 `q` 返回 `400`、无鉴权头返回 `401`、撤回观测后再次 `SyncOnce` 旧观测从 FTS5 索引自动清除（不再搜到已撤回谣言原文）。

```powershell
go run ./scripts/check-go-quality.go
```
