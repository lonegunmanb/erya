# Plan — Slice 025 `SearchProjection` SPI & Pure-Go SQLite FTS5

## Approach

1. **Dependency**: `go get modernc.org/sqlite@v1.54.0` (pure Go, driver
   `"sqlite"`); run `go mod tidy` after implementation import; verify no CGo.
2. **SPI (`internal/search/spi.go`)**: Define the frozen `BackendKind`,
   `DocumentKind`, document/query/hit/response/checkpoint structs and
   `ProjectionBackend` exactly as specified in slice `025`.
3. **SQLite backend (`internal/search/sqlite_fts5.go`)**:
   - `OpenSQLiteFTS5(ctx, dbPath)` builds a DSN with
     `_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`, sets
     `SetMaxOpenConns(1)`, pings, and runs the schema DDL (`documents_meta`,
     `documents_fts` with `tokenize='unicode61'`, `projection_checkpoint`).
   - Upsert/replace/reset run in `sql.Tx` with delete-then-insert for both
     meta and FTS tables. `documents_meta` keeps original title/body for
     snippets and exact substring fallback; `documents_fts` stores text
     normalized by the shared deterministic English Porter stemmer.
   - Query tokenizes and applies the same stemmer to query tokens before
     quote-escaping FTS5 tokens; builds a CTE merging FTS matches (`-bm25()`
     score) and a parameterized `INSTR(lower(...)) > 0` substring branch, both
     applying the same SQL scope predicate (allowed prefixes with
     `LIKE ... ESCAPE '\'`, minus topmost denied vault fences strictly beneath
     each allowed prefix) and kind/space filters before
     `ORDER BY score DESC, doc_id ASC LIMIT ?`. Go rechecks
     `domain.MatchSearchScope` and builds a Unicode-safe snippet.
   - Checkpoint load/save use `QueryRowContext` / `ExecContext` with upsert.
4. **Tests (`internal/search/sqlite_fts5_test.go`, package `search_test`)**:
   red-first: write tests, confirm failure before implementation, then make
   green. Cover the four mandated tests plus adversarial matrix axes.
5. **Verification**: `go test -race -count=1 ./internal/search/...`, then
   `go run ./scripts/check-go-quality.go`.

## Function Size & Lint Strategy

Keep every production function <= 80 lines and cognitive complexity <= 30 by
splitting helpers: DSN/schema, insert helpers, scope clause builder, kind
clause builder, FTS expression builder, substring clause builder, snippet
builder, row scan. Use `Context` APIs and defer closes/rollbacks.

## Iron-Rule Compliance

- Zero CGo (`modernc.org/sqlite` only).
- No coupling to server/actors; depends only on `internal/domain` scope
  helpers and stdlib.
- Silent omission: SQL pre-filtering + `domain.MatchSearchScope` double check.
- No `cmd/erya`, MCP, or `web/` changes.
