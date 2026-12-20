# Tasks — Slice 022 Server Facade, Auth & Catalog API

- [x] T022-01 Write spec, plan, and tasks under `specs/022-server-facade-auth-and-catalog-api/`.
- [x] T022-02 Write red-first `internal/server/catalog_api_test.go` with full HTTP lifecycle,
      custom authenticator/middleware checks, and 5-axis `TestCatalogAPI_Adversarial`.
- [x] T022-03 Confirm red baseline (`go test ./internal/server/...` fails before implementation).
- [x] T022-04 Export `MemCluster.Invoker() relay.ActorInvoker` in
      `internal/actorhost/mem_cluster.go`.
- [x] T022-05 Add `ErrSpaceAlreadyExists -> "SPACE_ALREADY_EXISTS"` mapping in
      `internal/actor/catalog/domain/logic.go`.
- [x] T022-06 Implement `internal/server/errors.go` error envelope and status mapping.
- [x] T022-07 Implement `internal/server/auth.go` dual-principal header middleware.
- [x] T022-08 Implement `internal/server/facade.go` typed catalog `ActorClient`.
- [x] T022-09 Implement `internal/server/server.go` chi router and `Options`/`Server`.
- [x] T022-10 Implement `internal/server/handlers_catalog.go` 8 catalog/symlink handlers.
- [x] T022-11 Run targeted tests (`go test -race -count=1 ./internal/server/...`) and
      prove all green.
- [x] T022-12 Run full `go run ./scripts/check-go-quality.go` and fix any gate findings.
- [x] T022-13 Write `/.sofa/artifacts/summary.md` with `## Production Wiring` and
      `## Rerun & Compat Tests`.
- [x] T022-14 Repair QC round-1 findings: HTTP-boundary catalog projection and always-emitted
      scope fields; hidden-target mutation existence masking; required-field/null validation;
      single-unescape escaped symlink ID resolution; misplaced `MemCluster.Catalog` comment;
      explicit planning-document exception; rerun targeted tests and full quality gate.
- [x] T022-15 Repair QC round-2 findings: mount-agnostic single-decode symlink unlink
      resolution under `chi.Mount` with direct+mounted sibling-epoch coverage; complete
      hidden-vs-missing mutation masking for unobservable-root callers and agent unlink;
      rerun targeted tests and full quality gate.
- [x] T022-16 Repair QC round-3 findings: replace hidden-path existence checks in
      `maskCreateSpaceError`/`maskRegisterSymlinkError` with nearest-observable-ancestor
      analysis so delegated stewards receive identical hidden-vs-missing errors; return
      `403 GOVERNANCE_HUMAN_ONLY` for visible non-human unlink while preserving human
      `PERMISSION_DENIED`; add delegated-steward/agent regressions and rerun full gate.
