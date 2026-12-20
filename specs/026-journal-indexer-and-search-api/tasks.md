# Tasks: Slice 026 — Journal Indexer and Search API

- [x] T001 Create `specs/026-journal-indexer-and-search-api/spec.md` and `plan.md` defining FR-026-01..09.
- [x] T002 Write red-first end-to-end/adversarial tests in `internal/server/search_api_test.go`.
- [x] T003 Implement `internal/search/indexer.go`: `JournalSource`, `Indexer`, `NewIndexer`,
      `SyncOnce`, `RebuildAll`, `Run`, `BuildSpaceDocuments`, system principal.
- [x] T004 Implement incremental sync, deterministic space-path dedupe, `ReplaceSpaceDocuments`,
      and checkpoint persistence.
- [x] T005 Implement `GapDetected` tail probe + `ResetAll` + full space re-projection + new epoch/tail
      checkpoint save.
- [x] T006 Implement deterministic active term/observation/mention/revision document projection with
      retracted observation exclusion.
- [x] T007 Create `internal/server/handlers_search.go`: `searchServer`, `handleSearch`, parameter
      validation, 503/400 error mapping, `AllowedSearchScope` + `MatchSearchScope` filtering,
      no `SpaceActor` invocation.
- [x] T008 Implement `actorJournalSource` and exported `NewJournalSource` adapter over `ActorClient`.
- [x] T009 Wire `server.Options.SearchBackend`, `newSearchHandlers`, and `GET /api/v1/search` in
      `internal/server/server.go`.
- [x] T010 Verify VaultFence silent filtering, epoch rotation rebuild, retraction cleanup, malformed
      parameters, unconfigured backend, missing auth, and zero `SpaceActor` wakeup in tests.
- [x] T011 Run `go test -race -count=1 ./internal/search/... ./internal/server/...`.
- [x] T012 Run `ERYA_TLC_RUNTIME=java go run ./scripts/check-go-quality.go` and ensure zero
      lint/deadcode/test/TLA failures.
- [x] T013 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
- [x] T014 Resolve QC-001: reorder `rebuildAll` to probe the journal tail before obtaining the
      catalog rebuild snapshot, and add deterministic
      `TestSearchIndexer_RebuildProbesTailBeforeCatalogSnapshot` proving a space created between
      the catalog snapshot and tail recovery is not skipped by the saved checkpoint.
- [x] T015 Resolve QC-002: force a full rebuild when the loaded checkpoint is zero and the retained
      journal history is truncated (first retained cursor > 1), and add
      `TestSearchIndexer_InterruptedRebuildResumesWithTruncatedJournal` covering cancellation after
      `ResetAll` plus restart against real SQLite and MemCluster journal.
- [x] T016 Resolve QC-003: rank and score authorized search hits deterministically from each
      candidate's own fields (title/snippet matches) before truncating to the requested limit, and
      add `TestSearchAPI_FencedWritesDoNotChangeVisibleScoresOrOrdering` proving fenced-space writes
      cannot alter authorized scores or ordering.
- [x] T017 Resolve QC-004: short-circuit nonempty explicit `space` prefixes failing
      `domain.MatchSearchScope` to `200 {"hits":[]}` before backend query, and add
      `TestSearchAPI_DeniedPrefixReturnsEmptyWhileGrantedChildSucceeds` proving a denied fenced
      parent returns empty while its directly requested granted child succeeds.
- [x] T018 Resolve QC-005: parse `r.URL.RawQuery` with `url.ParseQuery` decoding-error detection,
      detect explicit `space` presence with `values.Has("space")`, validate the supplied value
      directly with `domain.NormalizeSpacePath` without trimming whitespace to absent, and add
      `TestSearchAPI_InvalidExplicitSpaceNeverQueriesBackend` proving invalid percent escapes,
      whitespace-only, empty, and trailing-whitespace `space` values return 400 with zero backend
      queries while omitted `space` remains valid and global.
- [x] T019 Resolve QC-006: use `snapshot.AllowedPrefixes` and `snapshot.DeniedVaultFences` from
      `GetCatalogSnapshot` directly in the search handler instead of recomputing
      `domain.AllowedSearchScope`.
- [x] T020 Resolve QC-007: fix the `## Production Wiring` snippet in `/.sofa/artifacts/summary.md`
      to show separate `server.NewJournalSource(invoker)` construction and error handling before
      passing the source to `search.NewIndexer`.
