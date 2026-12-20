# Spec — 018a Shared specgen/actorrt Prerequisite (for 018 SpaceCatalogActor)

## Why This Prerequisite Is Separate

Slice 018 (`docs/stage3/018-space-catalog-actor.md`, §2) freezes an exact
nine-file production manifest for the `SpaceCatalogActor("global")` delivery.
Correctness requirements accepted during QC of slice 018 (recoverable
reminder deadlines across registration failure/crash, busy contention not
renewing an abandoned lease, immutable pending outbox payloads with reclaim on
acknowledgement, valid staged request-field TLA generation, and fencing of
stale timeout callbacks/expired explicit commits) cannot be implemented
without changing shared actor infrastructure that serves every actor:

- `tools/specgen` generates all actors' Go and TLA+ models; its staged RPC and
  reminder codegen is shared.
- `internal/actorrt` persists reminder deadlines and binds/reclaims outbox
  payloads for every generated actor.

These shared changes are therefore specified here as a self-contained,
independently applicable prerequisite work item. It carries its own file
manifest, tests, and verification gates and has no source or fixture
dependency on any Slice 018 catalog file. A maintainer can apply exactly the
files below on the Slice 017 baseline, verify the prerequisite by itself, and
only then apply the nine-file Slice 018 catalog delivery on top.

## Authorization & Applicability Record

The frozen Slice 018 blueprint (`docs/stage3/018-space-catalog-actor.md` §2)
freezes an exact nine-file catalog manifest and does not own shared generator
or runtime files; changing that frozen blueprint is prohibited. The Slice 018
repair task carrying QC-007 explicitly directs: "if a shared generator fix is
required, isolate and authorize it as a prerequisite, and reconcile planning
artifacts with the declared delivery boundary." This standalone `018a` feature
record is the authorized prerequisite artifact for that directive. It records
scope authorization for exactly the eight distinct paths in the Frozen Scope
manifest below and for no Slice 018 catalog production file. The frozen
blueprint remains unmodified, and `specs/018-space-catalog-actor/` claims no
authority over these shared files.

The worktree is captured by host-managed checkpoints that cannot be rewritten
by the worker, so the delivery boundary is established by this separate 018a
manifest and the independently verified application order below: a maintainer
applies and verifies 018a on the Slice 017 baseline first, then applies the
exact nine-file Slice 018 catalog delivery on top.

Independent application/verification on the Slice 017 baseline (`8cf6ab7`):

1. Apply exactly the eight distinct paths in the manifest below (the shared
   `proofs.lock.json` path is refreshed here only for existing
   `EventJournal`/`WorkerTicket` entries; Slice 018 later adds its
   `SpaceCatalog` entry).
2. Run `go test -race -count=1 ./tools/specgen/... ./internal/actorrt/...`.
   All prerequisite regression tests are fixture-only and load no
   `contracts/actors/catalog/` file; `TestGenerateTLA_DurableReminderDeadlineSemantics`
   and `TestGenerateTLA_ExplicitReminderRPCDisabledAfterExpiry` operate solely
   on temporary copies of `tools/specgen/testdata/worker_ticket_spec.go`.
3. Run `go run ./scripts/verify-tla.go` incrementally; only the existing
   `EventJournal`/`WorkerTicket` models are discovered before Slice 018 adds
   `contracts/actors/catalog/space_catalog_spec.go`.
4. Only after those gates pass, apply the nine-file Slice 018 catalog delivery,
   which adds the `SpaceCatalog` model/lock entry and catalog-owned model
   assertions.

Execution record (this repair): a clean scratch checkout of `8cf6ab7` plus
only the manifest files above (and the pinned `tools/tla/tla2tools.jar`)
passed `go test -race -count=1 ./tools/specgen/... ./internal/actorrt/...`
(specgen 8.0s, actorrt 1.0s) and incremental `go run ./scripts/verify-tla.go`
(`EventJournal` sha `a1b1c574…` cacheHit=true distinctStates=15;
`WorkerTicket` sha `23df21c6…` cacheHit=true distinctStates=5584), with
generated `EventJournal.tla`/`WorkerTicket.tla` byte-identical to this
workspace. No `contracts/actors/catalog/` file was present in the scratch
checkout.

## Frozen Scope — Prerequisite Files

This prerequisite owns exactly the following eight distinct shared/runtime paths:

| Operation | Path | Responsibility |
| :---: | :--- | :--- |
| Modify | `tools/specgen/gen_go.go` | Emit persisted reminder deadlines before atomic commit, schedule/reconcile with remaining TTL, roll back and return error on registration failure, bind immutable outbox payloads to staged message IDs, and emit reminder-dispatch context marker plus under-lock persisted-deadline fences for stale callback ignoring and expired explicit-call rejection |
| Modify | `tools/specgen/gen_tla.go` | Per-transition RPC request binders, persist request fields live across stages, bounded unreferenced fields, durable deadline state (`none/armed/expired`), missing-reminder branch, `ElapseReminder`/`RearmReminder`/`ReconcileExpiredReminder` fairness actions, guarded-cut true-only execution |
| Modify | `tools/specgen/gen_tla_test.go` | Fixture-only (temp WorkerTicket copies, no catalog spec dependency) regression guards for request-field lifetime, durable deadline/no-renew/missing-reminder/reconciliation/cancel/fire semantics, explicit reminder-bound RPC expiry guard, and SANY acceptance |
| Modify | `internal/actorrt/envelope.go` | Persist absolute `ReminderDeadlines` in `PersistedEnvelope` with deep clone |
| Modify | `internal/actorrt/runtime.go` | `ArmReminderDeadline`, `ClearReminderDeadline`, `ReminderRemaining`, `PendingReminderDurations`, `BindOutboxMessage`, ack-time `ReclaimOutbox` wiring, and reminder-dispatch context marker plus `ErrReminderExpired` sentinel |
| Modify (Gen) | `verification/tla/generated/EventJournal.tla` | Mechanical regeneration under the shared TLA generator |
| Modify (Gen) | `verification/tla/generated/WorkerTicket.tla` | Mechanical regeneration under the shared TLA generator |
| Modify (Gen) | `verification/tla/generated/proofs.lock.json` | Mechanically refreshed existing `EventJournal`/`WorkerTicket` cache entries (Slice 018 adds the `SpaceCatalog` entry) |

No files in the Slice 018 nine-file catalog delivery are owned here except the
shared cache file above, whose `SpaceCatalog` entry is owned by Slice 018.

## Functional Requirements

- **FR-018a-1 (Durable Deadline Intent):** `ScheduleReminder` must persist an
  absolute Unix-nano deadline into the actor envelope atomically with the
  transition that arms it, before registering with the scheduler.
- **FR-018a-2 (Registration Failure Recovery):** If scheduler registration
  fails after a commit, the generated actor must compensate with a bounded
  context that outlives request cancellation and lease-fence the rollback to
  the begin that armed the reminder, reverting only its assigned control
  fields/deadline while preserving concurrently committed domain state,
  outbox history, and sequence, then return the error; it must never report
  an acquired lease whose timeout cannot fire or erase an intervening commit.
  Live-reminder acknowledgement cleanup is deadline-fenced so a stale failed
  registration cannot clear a successor lease's scheduler marker.
- **FR-018a-3 (No Renewal Under Contention & Outage Resilience):** Generated
  reconciliation tracks acknowledged live reminder deadlines and skips
  re-registering an already scheduled future reminder. Repair of a genuinely
  missing future reminder uses only the remaining time until the persisted
  deadline and swallows repair errors so independent commands and footprint
  intake are never rejected during a scheduler outage. A busy request never
  extends the existing owner's deadline and performs no scheduler write.
- **FR-018a-4 (Cold Activation & Crash Reconciliation):** Reconciliation runs
  on entry to generated non-query mutation actions whose action has no
  reminder binding (in Slice 018: `ApplyCatalogCommand`, `SyncFootprint`, and
  `BeginCoordination`, including when one of these is the first call after
  reactivation). Expired deadlines dispatch the reminder action; future
  deadlines re-arm with remaining TTL only when no live reminder is
  acknowledged; a missing-reminder branch is modeled in TLA+. The constructor
  and read-only query actions such as `GetCatalogSnapshot` do not reconcile.
- **FR-018a-5 (Formal Deadline Model):** Generated TLA+ tracks
  `deadline_<reminder> \in {"none","armed","expired"}`. Scheduling arms only
  from `none` and preserves an armed deadline; `FireReminder` requires
  `expired`; cancel resets `none`; `ElapseReminder`, `RearmReminder`, and
  `ReconcileExpiredReminder` are in `Next` with weak fairness. Explicit
  reminder-bound RPC actions carry an entry guard disabling them once
  `deadline_<reminder> = "expired"`, keeping the formal model aligned with
  runtime expiry rejection. Wake-drain reminder transitions bind the zero
  request values and prune statically impossible `BranchRequire` branches, so
  a timeout firing models only the abort outcome and never appends journal
  records.
- **FR-018a-6 (Outbox Payload Binding & Reclaim):** Generated actors bind the
  immutable payload to a staged outbox message ID and reclaim acknowledged
  history atomically on acknowledgement so long-lived actor state does not
  grow without bound.
- **FR-018a-7 (Request Field Lifetime):** Request fields referenced after a
  staged transition remain valid TLA variables until action completion;
  unreferenced rich request fields collapse to a singleton opaque domain.
- **FR-018a-8 (Reminder Callback Fencing & Expiry Enforcement):** Reminder
  dispatch enters the bound action with a context marker. Under the actor
  turn lock, if the persisted deadline for that reminder is absent or still in
  the future, a marked callback is ignored as stale without changing state
  (so a delayed callback from an earlier owner cannot release a successor's
  fresh lease). An unmarked explicit invocation of the same reminder-bound
  action is rejected with `actorrt.ErrReminderExpired` once the persisted
  deadline is expired, committing/publishing nothing; recovery happens via a
  later reconciliation entry or a new begin.

## Non-Goals

- No catalog-specific logic, tests, or generated catalog artifacts.
- No changes to the frozen Slice 018 blueprint (`docs/stage3/018-space-catalog-actor.md`).
- No `sofa` coupling and no CGo.
