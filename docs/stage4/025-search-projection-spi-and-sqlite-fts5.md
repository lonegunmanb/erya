# 分片 025：`SearchProjection` SPI 与零 CGo `modernc.org/sqlite` FTS5 检索实现（前置 `VaultFence` 安全裁剪）

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §3.4。
> **前置依赖**：Stage 2（`009` `domain.AllowedSearchScope` / `domain.MatchSearchScope`）。
> **工作量预算**：`C=3, B=2, L=0 (0 LOC touched), S=3, G=2 (SQLite FTS5) => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

全局自由关键词检索绝不能去唤醒遍历成百上千个业务 `SpaceActor`，也不能在查完结果后再靠应用层漏网过滤。本分片构建独立可插拔的旁路只读检索投影层 `internal/search`：
1. **可插拔 `SearchProjection` SPI（`internal/search/spi.go`）**：
   - 定义 `ProjectionBackend` 接口（支持文档幂等更新/删除、强制携带 `AllowedSpacePrefixes` + `DeniedVaultFencePrefixes` 的安全裁剪查询、以及 `JournalEpoch`/`LastCursor` 断点持久化）；
   - 同时定义面向未来集群版的 `BackendKind` 枚举（`sqlite_fts5`、`postgres_hybrid`、`opensearch_hybrid`）与配置桩，确保未来切换 PostgreSQL（`tsvector` + `pg_trgm` + `pgvector` RRF）或 OpenSearch/Typesense 时上层调用方零改动！
2. **纯 Go 零 CGo SQLite FTS5 引擎（`internal/search/sqlite_fts5.go`）**：
   - 引入纯 Go **`modernc.org/sqlite v1.54.0`**（**严禁引入 `github.com/mattn/go-sqlite3`！**），开启 `WAL` 模式与 `busy_timeout(5000)`；
   - 使用 SQLite FTS5 虚拟表 `documents_fts`（配合 `unicode61` 分词 + `LIKE` 中文子串/精确编号兜底双路合并，确保英文词干、精确编号如 `obs_w1`/`B1` 与无空格中文短语如 `"黑色手提箱"` 全部 100% 可命中！）；
   - **安全裁剪双重保险**：先在 SQL `WHERE` 子句中用参数化前缀条件前置排除所有不在 `AllowedSpacePrefixes` 内的行（绝不扫表拖出无权行），再对命中候选复核 `domain.MatchSearchScope(hit.SpacePath, q.AllowedSpacePrefixes, q.DeniedVaultFencePrefixes)`（100% 精确处理 `VaultFence` 及其下再授权子目录！）。

---

## 2. 精确文件清单（共 4 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `go.mod` / `go.sum` | — | 引入纯 Go `modernc.org/sqlite v1.54.0` 并 `go mod tidy` |
| Create | `internal/search/spi.go` | `search` | `BackendKind`、`DocumentKind`、`SearchDocument`、`SearchQuery`、`SearchHit`、`SearchResponse`、`ProjectionCheckpoint`、`ProjectionBackend` 接口 |
| Create | `internal/search/sqlite_fts5.go` | `search` | `SQLiteFTS5Backend`（`OpenSQLiteFTS5(ctx, dbPath)`、FTS5 安全查询转义、中英文双路检索与前置权限 SQL 裁剪） |
| Create | `internal/search/sqlite_fts5_test.go` | `search_test` | 中英文/编号检索、FTS5 特殊字符防注入、`VaultFence` 及子目录再授权裁剪、断点重开持久化与 `TestSQLiteFTS5_Adversarial` |

---

## 3. 保姆级实现细则（FTS5 语法防注入与零 CGo 规范）

### 3.1 `internal/search/spi.go` 冻结接口与结构

```go
package search

import "context"

type BackendKind string

const (
	BackendSQLiteFTS5       BackendKind = "sqlite_fts5"
	BackendPostgresHybrid   BackendKind = "postgres_hybrid"
	BackendOpenSearchHybrid BackendKind = "opensearch_hybrid"
)

type DocumentKind string

const (
	DocEntity      DocumentKind = "ENTITY"
	DocTerm        DocumentKind = "TERM"
	DocObservation DocumentKind = "OBSERVATION"
	DocRevision    DocumentKind = "REVISION"
)

type SearchDocument struct {
	DocID         string       `json:"doc_id"`
	SpacePath     string       `json:"space_path"`
	Kind          DocumentKind `json:"kind"`
	EntityID      string       `json:"entity_id,omitempty"`
	Title         string       `json:"title"`
	Body          string       `json:"body"`
	RevID         uint64       `json:"rev_id,omitempty"`
	UpdatedCursor uint64       `json:"updated_cursor"`
}

type SearchQuery struct {
	Query                    string         `json:"query"`
	SpacePrefix              string         `json:"space_prefix,omitempty"`
	Kinds                    []DocumentKind `json:"kinds,omitempty"`
	Limit                    int            `json:"limit,omitempty"` // <=0 默认 20，上限 200
	AllowedSpacePrefixes     []string       `json:"allowed_space_prefixes"`
	DeniedVaultFencePrefixes []string       `json:"denied_vault_fence_prefixes,omitempty"`
}

type SearchHit struct {
	DocID     string       `json:"doc_id"`
	SpacePath string       `json:"space_path"`
	Kind      DocumentKind `json:"kind"`
	EntityID  string       `json:"entity_id,omitempty"`
	Title     string       `json:"title"`
	Snippet   string       `json:"snippet"`
	RevID     uint64       `json:"rev_id,omitempty"`
	Score     float64      `json:"score"`
}

type SearchResponse struct {
	Hits []SearchHit `json:"hits"` // 非 nil，空结果返回 []SearchHit{}
}

type ProjectionCheckpoint struct {
	JournalEpoch uint64 `json:"journal_epoch"`
	LastCursor   uint64 `json:"last_cursor"`
}

type ProjectionBackend interface {
	UpsertDocuments(ctx context.Context, docs []SearchDocument) error
	ReplaceSpaceDocuments(ctx context.Context, spacePath string, docs []SearchDocument) error
	ResetAll(ctx context.Context) error
	Query(ctx context.Context, q SearchQuery) (SearchResponse, error)
	LoadCheckpoint(ctx context.Context) (ProjectionCheckpoint, error)
	SaveCheckpoint(ctx context.Context, cp ProjectionCheckpoint) error
	Close() error
}
```

---

### 3.2 `internal/search/sqlite_fts5.go` 防踩坑要点

1. **驱动导入、连接池与建表**：
   - 空白导入 `_ "modernc.org/sqlite"`，使用 `sql.Open("sqlite", dsn)`（支持 `":memory:"` 或文件路径 + `?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`），**必须调用 `db.SetMaxOpenConns(1)`**（防止 `":memory:"` 在并发查询时打开多个相互独立的空内存库！）；
   - 建三张表：`documents_meta(doc_id TEXT PRIMARY KEY, space_path TEXT NOT NULL, kind TEXT NOT NULL, entity_id TEXT, title TEXT NOT NULL, body TEXT NOT NULL, rev_id INTEGER, updated_cursor INTEGER)`、`documents_fts USING fts5(doc_id UNINDEXED, title, body, tokenize='unicode61')` 与 `projection_checkpoint(id INTEGER PRIMARY KEY CHECK (id = 1), journal_epoch INTEGER NOT NULL, last_cursor INTEGER NOT NULL)`；
   - `UpsertDocuments` 与 `ReplaceSpaceDocuments` 均在单个 `sql.Tx` 内原子更新 `documents_meta` 与 `documents_fts`（同步先删后插保证 `meta` 与 `fts` 100% 一致！）。
2. **FTS5 特殊字符安全转义 + 精确 SQL `MatchSearchScope` 谓词（防 `LIMIT` 被 `VaultFence` 行占满！）**：
   - 空查询 `strings.TrimSpace(q.Query) == ""` 或 `len(q.AllowedSpacePrefixes) == 0` 直接返回 `SearchResponse{Hits: []SearchHit{}}, nil`（零 SQL 查询！）；
   - 将用户自由输入按空白切词，每个词把 `"` 转义为 `""` 后包裹双引号（如 `obs:w1` → `"obs:w1"`）拼成安全 `MATCH` 表达式，彻底杜绝 FTS5 语法错误（`no such column: obs`）或注入！
   - 对含非 ASCII 字符（如中文 `"黑色手提箱"`）或短前缀词，在同一个权限前置过滤查询中 `UNION` 一次参数化 `INSTR(lower(title || ' ' || body), lower(?)) > 0` 精确子串召回（按 `doc_id` 去重），保证无空格中文词组与英文单词一样精准命中！
   - **SQL 层精确编码 `MatchSearchScope`（杜绝先 `LIMIT` 再 Go 过滤导致漏召回！）**：对每个 `a ∈ q.AllowedSpacePrefixes` 构造子句 `(within(a, m.space_path) AND NOT (OR over d ∈ q.DeniedVaultFencePrefixes where domain.IsStrictAncestor(a, d) of within(d, m.space_path)))`，各 `a` 之间用 `OR` 连接，其中 `within(prefix, col)` 写为 `(col = ? OR col LIKE ? ESCAPE '\')`（`prefix == "/"` 为 `1=1`），并在 Go 层保留 `domain.MatchSearchScope` 二次纵深复核！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestSQLiteFTS5_ChineseEnglishAndExactIDSearch`：写入包含中文原文 `"晚上八点黑色手提箱"`、英文词条 `"custody_waiver"` 与观测编号 `"obs_w1"` 的文档，验证三类查询均准确返回且按 `Score` + `DocID` 确定性排序；
2. `TestSQLiteFTS5_PreQueryVaultFenceTrimmingAndRegrantedChild`：向 `/internal`、`/internal/hr`（隔离）与 `/internal/hr/public_jobs`（隔离下再授权）写入含相同关键词 `"salary_policy"` 的文档；带 `Allowed: ["/internal", "/internal/hr/public_jobs"], Denied: ["/internal/hr"]` 查询时，断言返回 `/internal` 与 `/internal/hr/public_jobs`，**`/internal/hr` 100% 静默零返回**；
3. `TestSQLiteFTS5_CheckpointPersistenceAcrossReopen`：在 `t.TempDir()` 文件库写入文档与 `ProjectionCheckpoint{JournalEpoch: 2, LastCursor: 42}`，`Close()` 后重新 `OpenSQLiteFTS5`，断言文档与断点无损恢复；
4. `TestSQLiteFTS5_Adversarial`：覆盖 FTS5 恶意语法输入 (`"unclosed`, `a:b`, `AND OR NOT ()`, `***`, `100% _ %`) 不报错不崩溃、空 `AllowedSpacePrefixes` 返回空集、`/sales` 不误命中 `/sales_archive`、`ResetAll` 彻底清空文档与断点。

```powershell
go run ./scripts/check-go-quality.go
```
