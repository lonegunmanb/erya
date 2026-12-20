# Plan — Slice 022 Server Facade, Auth & Catalog API

## 1. Spec-First Contract

- Inputs: `docs/stage4/README.md`, `docs/stage4/022-server-facade-auth-and-catalog-api.md`,
  `docs/architecture-contract.md` §1/§3/§4.3, Stage 4 iron rules.
- Frozen file list (8 changes):
  - Modify `internal/actorhost/mem_cluster.go` (export `Invoker() relay.ActorInvoker`).
  - Modify `internal/actor/catalog/domain/logic.go` (`ErrSpaceAlreadyExists` code mapping).
  - Create `internal/server/{errors.go,auth.go,facade.go,server.go,handlers_catalog.go,catalog_api_test.go}`.
- Planning-document exception: `specs/022-server-facade-auth-and-catalog-api/{spec.md,plan.md,tasks.md}`
  are also delivered because workspace spec-first governance requires them; they add no
  production behavior.

## 2. Design

### 2.1 `MemCluster.Invoker()` & Catalog Error Code

- `Invoker()` returns the already-constructed turn-locked `c.invoker` (satisfies
  `relay.ActorInvoker`), keeping `internal/server` decoupled from concrete hosts.
- `mapDomainErrCode` gains `ErrSpaceAlreadyExists -> "SPACE_ALREADY_EXISTS"` before the
  default `INVALID_INPUT` branch.

### 2.2 Error Envelope (`errors.go`)

- `APIError` is the sole error JSON shape `{code, message}`.
- `WriteJSON` marshals before writing headers; `WriteError` emits `APIError`.
- `statusForErrorCode` and `statusForError` implement the deterministic status table and
  normalize unknown internal failures to `500 INTERNAL_ERROR` without leaking inner error
  text (e.g. stack traces or actor errors).

### 2.3 Auth Middleware (`auth.go`)

- `headerPrincipalAuthenticator` reads the four `X-Erya-*` headers verbatim (no trimming so
  whitespace tampering fails validation) and calls `principal.Validate()`.
- `PrincipalMiddleware` defaults to the header authenticator when nil, re-validates any
  custom authenticator principal, and maps all authentication failures to
  `401 UNAUTHORIZED`. On success injects the principal into request context.

### 2.4 Typed Facade (`facade.go`)

- `ActorClient` stores only `relay.ActorInvoker`. Each typed method marshals the frozen
  catalog request, invokes `SpaceCatalogActor/global/<Method>`, and decodes the response.
- Errors are wrapped with `%w`; context is always passed through.

### 2.5 Server & Catalog Handlers (`server.go`, `handlers_catalog.go`)

- chi router mounts `/healthz` outside auth; all `/api/v1/...` endpoints live inside a
  group using `PrincipalMiddleware`.
- `decodeValidatedBody` wraps the body in `http.MaxBytesReader(..., 4<<20)`, rejects empty,
  malformed, multi-value, omitted-required, and `null` fields with `400 INVALID_INPUT`, and
  accepts explicit `false`/zero/empty arrays where allowed.
- `dispatchCatalogCommand` binds `req.Actor` from context, applies existence masking for
  rejected hidden-target mutations (including unobservable-root trees for callers with no
  readable root), maps rejected `CatalogCommandResp` through `statusForErrorCode`, and
  returns the command response JSON on acceptance. `handleUnlinkSymlink` applies the same
  hidden-vs-missing `404 NOT_FOUND` masking for every caller kind while keeping visible
  unauthorized unlink `403 PERMISSION_DENIED`.
- `GET /api/v1/catalog` writes a wrapper that always emits `catalog`, `allowed_prefixes`,
  and `denied_vault_fences`. `projectCatalogForCaller` filters spaces, ceiling prefixes,
  symlinks (both endpoints), and entity footprints through `domain.AllowedSearchScope` +
  `domain.MatchSearchScope`, leaving actor snapshots intact.
- `DELETE /api/v1/symlinks/{linkID}` fetches the snapshot first, resolves the link ID from
  `chi.URLParam` with exactly one `url.PathUnescape` only when `r.URL.RawPath` is non-empty
  (matching chi's raw-path routing under both direct serving and `chi.Mount` prefixes),
  fails closed with `404 NOT_FOUND` if missing (and masks hidden links as the same 404),
  and routes unlink using the stored host/via paths.

## 3. Tests & Adversarial Matrix (`catalog_api_test.go`, `package server_test`)

- `TestCatalogAPI_FullLifecycleOverHTTP`: real `httptest.NewServer` + `MemCluster.Invoker()`
  end-to-end lifecycle and JSON field/status contract verification.
- `TestCatalogAPI_Adversarial`: consolidated 5-axis matrix:
  1. Identity/scope collisions: missing/forged headers, prefix mismatch, whitespace batch,
     AGENT/SYSTEM governance attempts (403), AGENT with `on_behalf_of`.
  2. Fail-closed/nil seams: invalid JSON, empty/trailing bodies, oversized body, missing
     parent space, invalid symlink payload.
  3. Conflict/replay: duplicate space `409 SPACE_ALREADY_EXISTS`, missing symlink `404`.
  4. Encoding/bounds: `/a/../b` and multi-byte invalid paths `400 INVALID_SPACE_PATH`.
  5. Sibling isolation & blast radius: deleting one symlink leaves sibling symlinks
     untouched; missing ids fail closed; internal invoker failure surfaces `500
     INTERNAL_ERROR` without leaking error text.
- Additional focused tests: `TestCatalogAPI_CustomAuthenticator`,
  `TestPrincipalMiddleware_ContextAndValidation`, `TestNewServerRejectsNilInvoker`.
- QC round-1 regression tests (red-first): `TestCatalogAPI_CatalogProjectionHidesVaultMetadata`,
  `TestCatalogAPI_ScopeFieldsAlwaysEmitted`, `TestCatalogAPI_UnlinkResolvesEscapedLinkIDs`,
  `TestCatalogAPI_UnlinkDoesNotDoubleDecodeLiteralPercentID`,
  `TestCatalogAPI_GovernanceFieldValidation`, and `TestCatalogAPI_MutationExistenceMasking`.
- QC round-2 regression tests: `TestCatalogAPI_UnlinkResolvesEscapedLinkIDsWhenMounted`
  (real chi `Mount("/control", ...)` direct literal-percent and slash ID unlinks with
  sibling epoch isolation) and `TestCatalogAPI_MutationExistenceMaskingUnobservableTargets`
  (no-grant root create/mode/omitted-mode/fence/grant hidden-vs-missing equivalence, fenced
  space mode/register equivalence, and agent hidden-vs-missing unlink `404 NOT_FOUND`).
- QC round-3 additions to `TestCatalogAPI_MutationExistenceMaskingUnobservableTargets`:
  delegated steward (`PermGovern` on an observable parent) gets identical `404 NOT_FOUND`
  for create/register against a fenced hidden branch vs an uncreated branch; visible agent
  unlink returns `403 GOVERNANCE_HUMAN_ONLY`, visible human unlink returns `403
  PERMISSION_DENIED`, and authorized duplicate create still returns `409
  SPACE_ALREADY_EXISTS`.
- Red-first: write tests first, confirm failure, implement production code, verify green.

## 4. Verification Gates

1. `go test -race -count=1 ./internal/server/...`
2. `go test -count=1 ./internal/actor/... ./internal/actorhost/...`
3. `go run ./scripts/check-go-quality.go`
