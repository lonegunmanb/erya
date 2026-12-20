# Feature Specification: Slice 026 — Journal Indexer and Search API

## Overview

Deliver the asynchronous search projection pipeline and the zero-leak `GET /api/v1/search`
control-plane endpoint on top of the Slice 025 `ProjectionBackend` SPI and SQLite FTS5 backend.

## Functional Requirements

- **FR-026-01 JournalSource & Indexer**: `internal/search/indexer.go` exposes a `JournalSource`
  interface, `NewIndexer`, deterministic `SyncOnce`, full `RebuildAll`, and continuous `Run` loop.
  The indexer polls the journal with the system principal
  `protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:search-indexer"}`.
- **FR-026-02 Incremental Sync**: `SyncOnce` loads the checkpoint, polls events after the saved
  cursor with the saved expected epoch, deduplicates changed `SpacePath`s deterministically, fetches
  each space state, rebuilds that space's documents, replaces them via `ReplaceSpaceDocuments`, and
  persists the advanced `ProjectionCheckpoint`.
- **FR-026-03 Gap Self-Healing Rebuild**: When the journal reports `GapDetected` (epoch mismatch,
  cursor eviction, or future cursor), `SyncOnce` automatically performs a full rebuild: probe the
  journal tail first (before taking the catalog snapshot), then snapshot the catalog, reset the
  projection, re-project every catalog space at the tail cursor, and save the new epoch/tail
  checkpoint. `SyncOnce` reports `rebuilt == true`. Probing the tail before the catalog snapshot
  closes the race where a space created between the two operations would otherwise be skipped by
  the saved checkpoint. If a rebuild is interrupted after `ResetAll` leaves a zero checkpoint and
  the journal ring has evicted early history (first retained cursor > 1), the next `SyncOnce`
  detects the truncated history and automatically performs a full rebuild instead of replaying
  only retained tail events.
- **FR-026-04 Deterministic Document Projection**: `BuildSpaceDocuments` emits deterministic,
  DocID-sorted documents for non-deprecated ontology terms (`TERM`), active observations
  (`OBSERVATION`), mentions attached to active observations (`ENTITY`), and revisions (`REVISION`).
  Withdrawn observations and their mentions are excluded.
- **FR-026-05 Search API**: `GET /api/v1/search` accepts `q` (required), optional `space` prefix,
  optional comma-separated `kind`, and optional `limit` (default 20). Invalid query parameters return
  `400` (`INVALID_INPUT` or `INVALID_SPACE_PATH`). The handler parses `r.URL.RawQuery` with
  `url.ParseQuery` so malformed percent escapes or separators are rejected instead of silently
  dropped, tracks whether `space` was explicitly supplied (`values.Has("space")`), and validates
  any supplied value strictly with `domain.NormalizeSpacePath` without trimming whitespace to
  absent, so an invalid explicit `space` never widens into a global search and issues no backend
  query.
- **FR-026-06 Backend Configuration**: When `Options.SearchBackend` is nil, the endpoint returns
  `503` with code `SEARCH_UNAVAILABLE` and message `search projection backend is not configured`.
- **FR-026-07 Zero-Leak Scope Filtering**: The handler consumes the caller-scoped
  `snapshot.AllowedPrefixes` and `snapshot.DeniedVaultFences` returned by `GetCatalogSnapshot`
  (computed by the catalog actor via `domain.AllowedSearchScope`), passes those prefixes into the
  backend query, then re-applies `domain.MatchSearchScope`. Unauthorized or
  VaultFence-isolated spaces are silently omitted with `200 {"hits":[]}`. When a nonempty explicit
  `space` prefix itself fails `domain.MatchSearchScope`, the handler short-circuits before querying
  the backend and returns `200 {"hits":[]}` even if readable descendants exist; a directly
  requested granted child still succeeds. The search handler never invokes any business `SpaceActor`.
  Returned hit scores and ordering use deterministic
  document-local ranking computed only from authorized candidate fields, so writes confined to
  fenced or unauthorized spaces cannot alter visible scores or ordering via global FTS5 BM25 corpus
  statistics.
- **FR-026-08 Production Wiring**: `server.Options` gains `SearchBackend`, `newSearchHandlers` is
  constructed in `NewServer`, and `GET /api/v1/search` is mounted under `/api/v1` behind
  `PrincipalMiddleware`. `NewJournalSource` adapts `relay.ActorInvoker` / `ActorClient` to
  `search.JournalSource` using `GetCatalogSnapshot`, `QuerySpace(QueryRawState)`, and `PollEvents`.
- **FR-026-09 Compatibility & Scope**: Zero CGo imports, no `mattn/go-sqlite3`, no `cmd/erya`, MCP,
  or `web/` files, and no direct dependency of `internal/server` on `MemCluster` or `DaprActorHost`.

## Adversarial Coverage

- VaultFence isolation: non-authorized caller cannot discover `/internal/hr` through any query.
- 503 when backend unconfigured; 401 without authentication; 400 on missing/blank `q`, malformed
  space prefix, unknown kind, non-integer or negative limit.
- Malformed `space` query encoding (invalid percent escape) and explicitly supplied
  whitespace-only/empty/trailing-whitespace `space` values return 400 and issue zero backend
  queries; omitted `space` remains a valid global authorized search.
- Unauthorized `space` filter returns silent empty hits.
- Retracted observation is removed from FTS5 after `SyncOnce`.
- Epoch rotation triggers `GapDetected` and automatic full rebuild restoring complete search results.
- Cancellation after `ResetAll` followed by restart with truncated journal history (evicted early
  events) triggers a full rebuild restoring quiet-space documents and a valid checkpoint.
- Writes confined to a VaultFence-isolated space do not change scores or ordering of authorized
  search hits.
- A caller denied an explicit parent prefix (`/internal/hr`) receives explicit empty hits even with
  a readable granted child, while requesting that child directly returns its hit.
- Search request causes zero `SpaceActor` actor invocations.
