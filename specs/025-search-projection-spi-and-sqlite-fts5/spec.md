# Slice 025 — `SearchProjection` SPI & Pure-Go SQLite FTS5 Backend

## Summary

Create the pluggable, read-only `internal/search` projection layer: a frozen
`SearchProjection` SPI (`spi.go`) and a pure-Go, zero-CGo SQLite FTS5 backend
(`sqlite_fts5.go`) built on `modernc.org/sqlite v1.54.0` (driver `"sqlite"`).
The backend performs pre-query `AllowedSpacePrefixes` minus
`DeniedVaultFencePrefixes` trimming in parameterized SQL and re-checks every
candidate with `domain.MatchSearchScope`, guaranteeing silent omission of
unauthorized and vault-fenced spaces even when a fenced branch is explicitly
re-granted under a deeper allowed prefix.

## Functional Requirements

- **FR-025-01** Add pure-Go `modernc.org/sqlite v1.54.0` (driver `"sqlite"`,
  ZERO CGo; never `github.com/mattn/go-sqlite3`) to `go.mod` / `go.sum`.
- **FR-025-02** `internal/search/spi.go` freezes:
  - `BackendKind` (`sqlite_fts5`, `postgres_hybrid`, `opensearch_hybrid`);
  - `DocumentKind` (`ENTITY`, `TERM`, `OBSERVATION`, `REVISION`);
  - JSON-tagged `SearchDocument`, `SearchQuery`, `SearchHit`, `SearchResponse`,
    `ProjectionCheckpoint`;
  - `ProjectionBackend` interface with `UpsertDocuments`,
    `ReplaceSpaceDocuments`, `ResetAll`, `Query`, `LoadCheckpoint`,
    `SaveCheckpoint`, `Close`.
- **FR-025-03** `OpenSQLiteFTS5(ctx, dbPath)` opens a WAL SQLite database with
  `busy_timeout(5000)`, `SetMaxOpenConns(1)`, and creates
  `documents_meta`, `documents_fts` (FTS5 `unicode61`), and
  `projection_checkpoint` tables.
- **FR-025-04** `UpsertDocuments` and `ReplaceSpaceDocuments` atomically update
  `documents_meta` and `documents_fts` in a single transaction (delete-then-
  insert so both tables stay consistent).
- **FR-025-05** `Query` returns `SearchResponse{Hits: []SearchHit{}}` with zero
  SQL executed when the query is empty or `AllowedSpacePrefixes` is empty.
  Non-empty queries tokenize whitespace and normalize both indexed FTS
  title/body text and query tokens through the same deterministic English
  Porter stemmer (preserving non-ASCII text, digits, and separators; original
  title/body remain in `documents_meta` for exact-ID matching and snippets),
  escape embedded `"` as `""`, wrap each normalized token in double quotes for
  FTS5 `MATCH`, and union a parameterized
  `INSTR(lower(title || ' ' || body), lower(?)) > 0` substring fallback on the
  same scope-filtered query so Chinese phrases, English morphological variants
  such as `run`/`running`/`runs` and `review`/`reviewed`/`reviewing`, and exact
  IDs such as `obs_w1` all match. Default limit 20, cap 200.
- **FR-025-06** Scope trimming is encoded in SQL before `LIMIT`:
  for every allowed prefix `a`:
  `within(a, space_path) AND NOT (any d) where domain.IsStrictAncestor(a, d)
  and within(d, space_path)` with `within(prefix, col)` rendered as
  `(col = ? OR col LIKE ? ESCAPE '\')` (`"/"` -> `1=1`). Go re-validates each
  hit with `domain.MatchSearchScope`.
- **FR-025-07** `LoadCheckpoint` / `SaveCheckpoint` persist the single-row
  `journal_epoch` / `last_cursor` checkpoint across reopen; `ResetAll` clears
  documents and checkpoint.
- **FR-025-08** `internal/search/sqlite_fts5_test.go` (`package search_test`)
  covers Chinese/English/exact-ID search with deterministic `Score` + `DocID`
  ordering, pre-query `VaultFence` trimming with re-granted child, reopen
  checkpoint persistence, and a consolidated `TestSQLiteFTS5_Adversarial`
  matrix (malicious FTS5 syntax, empty allowed scope, prefix confusion,
  `ResetAll`).

## Out of Scope

- `internal/server` search endpoint, async `JournalIndexer`, `cmd/erya`, MCP
  server, and any `web/` frontend code (owned by `026` / later stages).
