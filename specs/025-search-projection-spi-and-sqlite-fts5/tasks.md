# Tasks — Slice 025 `SearchProjection` SPI & Pure-Go SQLite FTS5

- [x] T025-01 Write spec, plan, and tasks under
      `specs/025-search-projection-spi-and-sqlite-fts5/`.
- [x] T025-02 Write red-first `internal/search/sqlite_fts5_test.go` with
      Chinese/English/exact-ID search, VaultFence trimming + regranted child,
      checkpoint reopen persistence, and `TestSQLiteFTS5_Adversarial`.
- [x] T025-03 Confirm red baseline (`go test ./internal/search/...` fails).
- [x] T025-04 Add pure-Go `modernc.org/sqlite v1.54.0` dependency (driver
      `"sqlite"`, zero CGo).
- [x] T025-05 Implement `internal/search/spi.go` frozen SPI types and interface.
- [x] T025-06 Implement `internal/search/sqlite_fts5.go`: WAL open, schema,
      atomic upsert/replace/reset, checkpoint persistence, safe FTS5 + substring
      query with pre-query SQL scope trimming and Go `MatchSearchScope` recheck.
- [x] T025-07 Run targeted tests (`go test -race -count=1 ./internal/search/...`)
      and confirm all green.
- [x] T025-08 Run `go mod tidy` and verify zero CGo / pinned dependency.
- [x] T025-09 Run full `go run ./scripts/check-go-quality.go` and fix any gate
      findings.
- [x] T025-10 Write `/.sofa/artifacts/summary.md` with `## Production Wiring`
      and `## Rerun & Compat Tests`.
- [x] T025-11 Repair QC-001: add shared deterministic English Porter stemming
      for indexed FTS text and query tokens while preserving original metadata
      for exact-ID/punctuation fallback; add red-first inflection coverage
      (`run`/`running`/`runs`, `review`/`reviewed`/`reviewing`, plurals, and
      punctuation/ID cases).
