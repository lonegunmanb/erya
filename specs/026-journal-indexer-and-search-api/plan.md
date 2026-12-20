# Implementation Plan: Slice 026 — Journal Indexer and Search API

## Architecture

1. **`internal/search/indexer.go`**
   - `JournalSource` interface: `ListCatalogSpaces`, `FetchSpaceState`, `PollJournal`.
   - `Indexer` with `NewIndexer(source, backend, pollInterval)` validation.
   - `SyncOnce`: catalog fetch, checkpoint load, journal poll with `ExpectedEpoch` and `AfterCursor`,
     `GapDetected` or zero checkpoint with truncated retained history (first retained cursor > 1)
     → `rebuildAll`, changed `SpacePath` dedupe/sort, `BuildSpaceDocuments` +
     `ReplaceSpaceDocuments`, checkpoint save, optional continuation when `HasMore`.
   - `RebuildAll`: journal tail probe with `AfterCursor: math.MaxUint64` (using an empty
     `domain.CatalogState` with the system principal so no snapshot precedes the probe), then
     `ListCatalogSpaces` snapshot, `ResetAll`, sorted catalog traversal, rebuild each space at tail
     cursor, save epoch/tail checkpoint.
   - `BuildSpaceDocuments`: deterministic active term/observation/mention/revision extraction using
     `domain.IsObservationActive(..., 0)`, sorted map keys and final DocID ordering.
   - `Run`: interval ticker loop that exits cleanly when context is canceled.

2. **`internal/server/handlers_search.go`**
   - `searchServer` constructed with `*ActorClient` and `search.ProjectionBackend`.
   - `handleSearch`: principal extraction, nil backend 503, query parsing, catalog snapshot with
     caller, use `snapshot.AllowedPrefixes` and `snapshot.DeniedVaultFences` directly, early
     `200 {"hits":[]}` short-circuit when a nonempty explicit `space` prefix fails
     `domain.MatchSearchScope`, backend query with scope filters and max candidate limit, defensive
     `domain.MatchSearchScope`/prefix post-filter, deterministic document-local scoring and sorting
     over authorized hits followed by requested-limit truncation, explicit non-nil `hits` array.
   - `parseSearchQuery`: `url.ParseQuery(r.URL.RawQuery)` decoding errors map to `INVALID_INPUT`;
     `values.Has("space")` detects explicit supply and the raw value is validated by
     `domain.NormalizeSpacePath` (no whitespace trimming to absent) with failures mapped to
     `INVALID_SPACE_PATH`; `parseSearchKinds` / `parseSearchLimit` map to `INVALID_INPUT`.
   - `actorJournalSource` and `NewJournalSource(relay.ActorInvoker)` adapter using exported
     `ActorClient` methods only.

3. **`internal/server/server.go`**
   - Add `SearchBackend search.ProjectionBackend` to `Options`.
   - Instantiate `searchHandlers` in `NewServer` and register `r.Get("/search", ...)`.

## Security & Iron Rules

- No CGo, no `mattn/go-sqlite3`; existing `SQLiteFTS5Backend` (`modernc.org/sqlite`) reused.
- `internal/server` depends only on `relay.ActorInvoker`; never `MemCluster`/`DaprActorHost`.
- Search endpoint only consults catalog snapshot and projection backend; never wakes `SpaceActor`.
- VaultFence and unauthorized scope prefixes are filtered in backend SQL and handler post-filter.

## Tests

- `internal/server/search_api_test.go` (`package server_test`):
  - End-to-end `MemCluster` + temp `SQLiteFTS5Backend` + `JournalIndexer` + `httptest` `/api/v1/search`.
  - VaultFence zero-leak assertions for non-admin and administrative visibility.
  - Epoch rotation via `cluster.Journal().RotateEpoch` → `SyncOnce` `rebuilt == true`, checkpoint
    epoch/tail update, complete search results, idempotent explicit `RebuildAll`.
  - Consolidated `TestSearchAPI_Adversarial`: 503 unconfigured, 401 missing auth, 400 malformed
    parameters, valid filters, unauthorized space prefix silent empty, retraction cleanup after
    resync, canceled-context `Run`.
  - Spy invoker assertion that search handling triggers zero `SpaceActor` calls.
  - Deterministic `TestSearchIndexer_RebuildProbesTailBeforeCatalogSnapshot` source test injects a
    space creation after the rebuild catalog snapshot and before tail recovery, then asserts the
    subsequent sync indexes the new space and preserves the checkpoint.
  - `TestSearchIndexer_InterruptedRebuildResumesWithTruncatedJournal` cancels immediately after
    `ResetAll` against real SQLite + MemCluster journal with evicted history, restarts the indexer,
    and asserts full rebuild recovery of the quiet-space observation and nonzero checkpoint.
  - `TestSearchAPI_FencedWritesDoNotChangeVisibleScoresOrOrdering` asserts that adding fenced-space
    documents leaves authorized hit IDs, scores, and ordering identical.
  - `TestSearchAPI_DeniedPrefixReturnsEmptyWhileGrantedChildSucceeds` verifies a fenced parent
    prefix denied to the caller returns explicit `{"hits":[]}`, while a directly requested granted
    child space under that parent still returns its hit.
  - `TestSearchAPI_InvalidExplicitSpaceNeverQueriesBackend` verifies invalid percent escapes,
    whitespace-only, empty, and trailing-whitespace `space` parameters return 400 with zero backend
    queries, while omitted `space` remains a valid global search.
