# Tasks — Slice 023 Space Governance Write-Through & Graph API

- [x] T023-01 Write spec, plan, and tasks under
      `specs/023-space-governance-writethrough-and-graph-api/`.
- [x] T023-02 Export `domain.BuildHoistAncestorMutation` in
      `internal/domain/hoist.go`.
- [x] T023-03 Extend `internal/server/facade.go` with space/catalog actor
      facade methods and ancestor ontology collection.
- [x] T023-04 Implement `internal/server/handlers_space.go` (mutations,
      review, rollback-bot, query, hoist).
- [x] T023-05 Implement `internal/server/handlers_graph.go` (zero-leak graph
      preview).
- [x] T023-06 Register the six routes in `internal/server/server.go`.
- [x] T023-07 Write `internal/server/space_api_test.go` with four-act HTTP
      lifecycle, RW write-through/preview zero leakage, and
      `TestSpaceAPI_Adversarial`.
- [x] T023-08 Run targeted tests (`go test -race -count=1 ./internal/server/...`)
      and full `go run ./scripts/check-go-quality.go`.
- [x] T023-09 Write `/.sofa/artifacts/summary.md` with `## Production Wiring`
      and `## Rerun & Compat Tests`.
- [x] T023-10 Resolve round-1 QC blockers QC-001 through QC-010:
      reviewed RW projection refresh, catalog coordination unlink fence,
      queued hoist intent/redirect, canceled hoist recovery, visible-only
      sibling preview impact, hoist restricted-footprint gate, opaque
      unauthorized link prechecks, transport-safe query validation,
      mandatory retraction receipt assertion, and whitespace `op_id`
      validation; add regression tests in `space_api_qc_test.go`.
