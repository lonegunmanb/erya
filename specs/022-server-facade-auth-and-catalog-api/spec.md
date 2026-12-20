# Slice 022 — Server Facade, Dual-Principal HTTP Auth & Catalog API

## Summary

Establish the `internal/server` L3 control-plane skeleton that wires HTTP dual-principal
authentication to a strongly typed `ActorClient` over `relay.ActorInvoker` (never directly
on `MemCluster` or `DaprActorHost`), a deterministic JSON error envelope, and the complete
catalog / permissions / agent-ceiling / symlink REST surface.

## Functional Requirements

- **FR-022-01** Export `(*actorhost.MemCluster).Invoker() relay.ActorInvoker` returning the
  cluster's unified turn-locked invoker, so `internal/server` only depends on
  `relay.ActorInvoker`.
- **FR-022-02** Complete catalog error-code mapping in `internal/actor/catalog/domain/logic.go`:
  `ErrSpaceAlreadyExists -> "SPACE_ALREADY_EXISTS"`.
- **FR-022-03** `internal/server/auth.go`:
  - Header constants `HeaderPrincipalKind` (`X-Erya-Principal-Kind`), `HeaderIdentityID`
    (`X-Erya-Identity-ID`), `HeaderOnBehalfOf` (`X-Erya-On-Behalf-Of`), `HeaderBatchID`
    (`X-Erya-Batch-ID`).
  - `PrincipalAuthenticator` interface (`Authenticate(*http.Request) (protocol.CallerPrincipal, error)`).
  - `PrincipalMiddleware(PrincipalAuthenticator) func(http.Handler) http.Handler`: default
    header authenticator when nil; always enforces `principal.Validate()`; any failure
    returns `401` with `{"code":"UNAUTHORIZED"}`.
  - `PrincipalFromContext(ctx) (protocol.CallerPrincipal, bool)`.
- **FR-022-04** `internal/server/errors.go`:
  - `APIError{Code, Message}` JSON envelope, `WriteJSON`, `WriteError`.
  - Deterministic domain-error / error-code to HTTP status mapping:
    401 `UNAUTHORIZED`; 403 `PERMISSION_DENIED`/`GOVERNANCE_HUMAN_ONLY`/`AGENT_MODE_READ_ONLY`/
    `AGENT_MODE_REJECTED`/`SYMLINK_READ_ONLY`/`DEMOTION_FORBIDDEN`; 404 `NOT_FOUND`/
    `SPACE_NOT_FOUND`/`ENTITY_NOT_FOUND`/`PENDING_NOT_FOUND`/`REVISION_NOT_FOUND`; 409
    `SPACE_ALREADY_EXISTS`/`CONFLICT`/`STALE_EPOCH`/`COORDINATION_BUSY`; 400 `INVALID_INPUT`/
    `INVALID_SPACE_PATH`/`INVALID_MANGLE_RULE`/`REVIEW_COMMENT_REQUIRED`/`EMPTY_MUTATION`/
    `INVALID_SYMLINK`; unexpected errors -> 500 `INTERNAL_ERROR` with no internal leak.
- **FR-022-05** `internal/server/facade.go`:
  - `ActorClient` wrapping `relay.ActorInvoker`, `NewActorClient(relay.ActorInvoker) (*ActorClient, error)`.
  - `ApplyCatalogCommand(ctx, catalog.CatalogCommandReq) (*catalog.CatalogCommandResp, error)`.
  - `GetCatalogSnapshot(ctx, catalog.GetCatalogReq) (*catalog.GetCatalogResp, error)`.
- **FR-022-06** `internal/server/server.go`:
  - `Options{Authenticator PrincipalAuthenticator}`; `NewServer(relay.ActorInvoker, Options) (*Server, error)`;
    `(*Server).Handler() http.Handler`.
  - chi router: unauthenticated `GET /healthz -> 200 {"status":"ok"}`; authenticated group
    for all `/api/v1/...` routes.
- **FR-022-07** `internal/server/handlers_catalog.go`: 8 handlers:
  - `GET /api/v1/catalog` -> `GetCatalogSnapshot(Caller: &principal)` -> 200.
  - `POST /api/v1/spaces` (`{space_path, explicit_mode?, vault_fence?}`) -> `CmdCreateSpace` -> 201.
  - `PUT /api/v1/spaces/mode` (`{space_path, explicit_mode?}`) -> `CmdSetAgentMode` -> 200.
  - `PUT /api/v1/spaces/vault-fence` (`{space_path, vault_fence}`) -> `CmdSetVaultFence` -> 200.
  - `PUT /api/v1/spaces/grants` (`{space_path, subject_id, perm_mask}`) -> `CmdGrantPermission` -> 200.
  - `PUT /api/v1/agents/ceilings` (`{agent_id, max_perm, allowed_prefixes}`) -> `CmdSetAgentCeiling` -> 200.
  - `POST /api/v1/symlinks` (`domain.SymlinkDef`) -> `CmdRegisterSymlink` -> 201.
  - `DELETE /api/v1/symlinks/{linkID}` -> pre-check `GetCatalogSnapshot` for `Catalog.Symlinks[linkID]`;
    missing -> `404 {"code":"NOT_FOUND"}`; present -> `CmdUnlinkSymlink` with
    `SpacePath=link.HostSpacePath`, `ViaSpacePath=link.ViaSpacePath`, `LinkID=linkID` -> 200.
  - Every POST/PUT body decoded with `http.MaxBytesReader(w, r.Body, 4<<20)`; malformed JSON -> 400.
- **FR-022-08** Catalog boundary projection and wire-shape guarantees:
  - `GET /api/v1/catalog` always emits `catalog`, `allowed_prefixes`, and
    `denied_vault_fences` as JSON arrays/objects even when scope lists are empty.
  - Serialize a caller-visible catalog projected from the actor snapshot using effective
    read scope: filter spaces, trim ceiling prefixes to visible prefixes, omit symlinks
    unless both endpoints are visible, and trim entity footprints to visible space paths.
    Internal actor snapshots remain unchanged.
- **FR-022-09** Required-field and null validation:
  - Reject omitted required fields and explicit `null` values before dispatch with
    `400 INVALID_INPUT`, while accepting explicit `false`, zero, and empty arrays where
    the domain permits them (`vault_fence`, `perm_mask`, `max_perm`, `allowed_prefixes`).
- **FR-022-10** Mutation existence masking and escaped link-ID resolution:
  - For callers lacking visibility/governance over hidden targets (including non-human
    callers on unlink and callers who cannot observe the root tree), mask existence
    differences between hidden existing spaces/links and missing ones deterministically,
    preserving authorized duplicate-create `409`, visible unauthorized governance `403`,
    and missing-link `404`. Hidden-vs-missing masking is based on the nearest observable
    ancestor rather than the existence of hidden requested paths, so delegated stewards
    governing an observable parent cannot distinguish a fenced hidden branch from an
    uncreated one; visible unlink by a non-human principal returns
    `403 GOVERNANCE_HUMAN_ONLY` while humans receive `403 PERMISSION_DENIED`.
  - Resolve `DELETE /api/v1/symlinks/{linkID}` with exactly one URL path-segment unescape
    regardless of router mount prefix (mirroring chi's `URL.RawPath` vs `URL.Path`
    choice) so `sales/quarterly` and `sales%2Fquarterly` map to their distinct registered
    IDs without double-decoding literal percent sequences when mounted under `chi.Mount`.

## Non-Functional & Safety Requirements

- Stage 4 iron rules: zero CGo, no `cmd/erya`/MCP/`web/`, only `relay.ActorInvoker` in
  `internal/server`, chi v5 router, errors wrapped with `%w`, `funlen <= 80`,
  `gocognit <= 30`, zero unreachable functions under `deadcode -test`.
- No sibling production-code changes outside the frozen 8-file slice list.
- **Planning-document exception (explicit):** workspace spec-first governance requires
  `specs/022-server-facade-auth-and-catalog-api/{spec.md,plan.md,tasks.md}` in addition to
  the blueprint's 8 code paths. These three planning artifacts add no production behavior.

## Acceptance

- `TestCatalogAPI_FullLifecycleOverHTTP`: real `httptest.NewServer` + `MemCluster.Invoker()`
  covering create `/sales`, `AUTOPILOT`, `/internal/hr` vault fence, grants, agent ceiling,
  symlink register/unlink, and exact catalog JSON fields `allowed_prefixes` /
  `denied_vault_fences`.
- `TestCatalogAPI_Adversarial`: 5-axis adversarial matrix (missing/forged headers 401,
  AGENT governance calls 403, invalid path `/a/../b` 400, duplicate space 409, invalid JSON
  400, missing symlink 404, sibling isolation and fail-closed error envelope).
- QC regression coverage: `TestCatalogAPI_CatalogProjectionHidesVaultMetadata`,
  `TestCatalogAPI_ScopeFieldsAlwaysEmitted`, `TestCatalogAPI_UnlinkResolvesEscapedLinkIDs`,
  `TestCatalogAPI_UnlinkResolvesEscapedLinkIDsWhenMounted`,
  `TestCatalogAPI_UnlinkDoesNotDoubleDecodeLiteralPercentID`,
  `TestCatalogAPI_GovernanceFieldValidation`, `TestCatalogAPI_MutationExistenceMasking`,
  and `TestCatalogAPI_MutationExistenceMaskingUnobservableTargets`.
- Full gate: `go run ./scripts/check-go-quality.go`.
