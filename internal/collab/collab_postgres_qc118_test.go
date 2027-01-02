package collab

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type pgExecHook func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error)
type pgQueryHook func(ctx context.Context, query string, next func() (driver.Rows, error)) (driver.Rows, error)

type pgConnHooks struct {
	exec  pgExecHook
	query pgQueryHook
}

type hookedConnector struct {
	inner driver.Connector
	hooks pgConnHooks
}

func (c *hookedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &hookedConn{Conn: conn, hooks: c.hooks}, nil
}

func (c *hookedConnector) Driver() driver.Driver { return c.inner.Driver() }

type hookedConn struct {
	driver.Conn
	hooks pgConnHooks
}

func (c *hookedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, fmt.Errorf("pgx connection %T does not implement driver.ConnBeginTx", c.Conn)
	}
	return bt.BeginTx(ctx, opts)
}

func (c *hookedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ec, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, fmt.Errorf("pgx connection %T does not implement driver.ExecerContext", c.Conn)
	}
	next := func() (driver.Result, error) { return ec.ExecContext(ctx, query, args) }
	if c.hooks.exec != nil {
		return c.hooks.exec(ctx, query, next)
	}
	return next()
}

func (c *hookedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, fmt.Errorf("pgx connection %T does not implement driver.QueryerContext", c.Conn)
	}
	next := func() (driver.Rows, error) { return qc.QueryContext(ctx, query, args) }
	if c.hooks.query != nil {
		return c.hooks.query(ctx, query, next)
	}
	return next()
}

func (c *hookedConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *hookedConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *hookedConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

type pgBlockingGate struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func newPGBlockingGate(parties int) *pgBlockingGate {
	return &pgBlockingGate{
		arrived: make(chan struct{}, parties),
		release: make(chan struct{}),
	}
}

func (g *pgBlockingGate) wait(ctx context.Context) error {
	select {
	case g.arrived <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *pgBlockingGate) waitArrivals(t *testing.T, ctx context.Context, parties int) {
	t.Helper()
	for range parties {
		select {
		case <-g.arrived:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %d SQL-boundary arrivals: %v", parties, ctx.Err())
		}
	}
}

func (g *pgBlockingGate) open() { g.once.Do(func() { close(g.release) }) }

func openHookedPostgresDB(t *testing.T, schemaDSN string, hooks pgConnHooks) *sql.DB {
	t.Helper()
	defaultDriver := stdlib.GetDefaultDriver()
	driverCtx, ok := defaultDriver.(driver.DriverContext)
	if !ok {
		t.Fatalf("pgx stdlib driver %T does not implement driver.DriverContext", defaultDriver)
	}
	connector, err := driverCtx.OpenConnector(schemaDSN)
	if err != nil {
		t.Fatalf("open pgx connector: %v", err)
	}
	db := sql.OpenDB(&hookedConnector{inner: connector, hooks: hooks})
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openCollabPostgresQCStore(t *testing.T, ringLimit int, hooks pgConnHooks) (*sql.DB, *sqliteStore, *sqliteStore, context.Context) {
	t.Helper()
	return openCollabPostgresQCStoreWithReceiptLimit(t, ringLimit, DefaultReceiptMaxPerDraft, hooks)
}

func openCollabPostgresQCStoreWithReceiptLimit(t *testing.T, ringLimit, receiptMaxPerDraft int, hooks pgConnHooks) (*sql.DB, *sqliteStore, *sqliteStore, context.Context) {
	t.Helper()
	schemaDB, schemaDSN := pgtest.OpenTestSchemaDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	if err := migrateCollabSchema(ctx, schemaDB, pgutil.DialectPostgres, true); err != nil {
		t.Fatalf("migrate collab postgres schema: %v", err)
	}
	base := newCollabStore(schemaDB, pgutil.DialectPostgres, ringLimit, DefaultReceiptTTL, receiptMaxPerDraft)
	var hooked *sqliteStore
	if hooks.exec != nil || hooks.query != nil {
		hookedDB := openHookedPostgresDB(t, schemaDSN, hooks)
		hooked = newCollabStore(hookedDB, pgutil.DialectPostgres, ringLimit, DefaultReceiptTTL, receiptMaxPerDraft)
	}
	return schemaDB, base, hooked, ctx
}

func testCollabPostgresListDraftDeltasSnapshotIsolation(t *testing.T) {
	t.Parallel()
	atDeltaSelect := newPGBlockingGate(1)
	defer atDeltaSelect.open()
	hooks := pgConnHooks{
		query: func(ctx context.Context, query string, next func() (driver.Rows, error)) (driver.Rows, error) {
			if strings.Contains(query, "FROM draft_deltas") {
				if err := atDeltaSelect.wait(ctx); err != nil {
					return nil, err
				}
			}
			return next()
		},
	}
	_, writer, reader, ctx := openCollabPostgresQCStore(t, 1, hooks)
	now := time.Date(2026, 10, 10, 8, 0, 0, 0, time.UTC)

	created, err := writer.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:snapshot-split",
		ExpectedRev:     0,
		ContentMarkdown: "rev1",
		Summary:         "rev1",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS: %v", err)
	}
	draftID := created.Draft.DraftID
	rev2, err := writer.SubmitDraftDelta(ctx, SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: UTF16Len("rev1"), To: UTF16Len("rev1"), Insert: "-rev2"}},
		OperationID:     "op-rev2",
		Summary:         "rev2",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("SubmitDraftDelta rev2: %v", err)
	}
	if rev2.Draft.DraftRev != 2 || rev2.Draft.ContentMarkdown != "rev1-rev2" {
		t.Fatalf("rev2 draft = rev %d content %q", rev2.Draft.DraftRev, rev2.Draft.ContentMarkdown)
	}

	type listOutcome struct {
		deltas []DraftDelta
		draft  UserDraft
		err    error
	}
	listDone := make(chan listOutcome, 1)
	go func() {
		deltas, draft, err := reader.ListDraftDeltas(ctx, draftID, 1)
		listDone <- listOutcome{deltas: deltas, draft: draft, err: err}
	}()

	atDeltaSelect.waitArrivals(t, ctx, 1)
	rev3, err := writer.SubmitDraftDelta(ctx, SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     2,
		Changes:         []SpanChange{{From: UTF16Len("rev1-rev2"), To: UTF16Len("rev1-rev2"), Insert: "-rev3"}},
		OperationID:     "op-rev3",
		Summary:         "rev3",
		EditorPrincipal: "user:alice",
		Now:             now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("SubmitDraftDelta rev3: %v", err)
	}
	if rev3.Draft.DraftRev != 3 || rev3.Draft.ContentMarkdown != "rev1-rev2-rev3" {
		t.Fatalf("rev3 draft = rev %d content %q", rev3.Draft.DraftRev, rev3.Draft.ContentMarkdown)
	}
	atDeltaSelect.open()

	var outcome listOutcome
	select {
	case outcome = <-listDone:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for ListDraftDeltas snapshot read: %v", ctx.Err())
	}
	if outcome.err != nil {
		t.Fatalf("concurrent ListDraftDeltas = %v, want snapshot rev2 with delta 2", outcome.err)
	}
	if outcome.draft.DraftRev != 2 || outcome.draft.ContentMarkdown != "rev1-rev2" {
		t.Fatalf("concurrent ListDraftDeltas draft = rev %d content %q, want rev 2 rev1-rev2", outcome.draft.DraftRev, outcome.draft.ContentMarkdown)
	}
	if len(outcome.deltas) != 1 || outcome.deltas[0].Rev != 2 || outcome.deltas[0].BaseRev != 1 || outcome.deltas[0].OperationID != "op-rev2" {
		t.Fatalf("concurrent ListDraftDeltas deltas = %+v, want exactly rev 2 delta", outcome.deltas)
	}

	freshDeltas, freshDraft, err := writer.ListDraftDeltas(ctx, draftID, 1)
	if !errors.Is(err, ErrHistoryPruned) {
		t.Fatalf("fresh ListDraftDeltas err = %v, want ErrHistoryPruned", err)
	}
	if len(freshDeltas) != 0 || freshDraft.DraftRev != 3 || freshDraft.ContentMarkdown != "rev1-rev2-rev3" {
		t.Fatalf("fresh ListDraftDeltas = %d deltas, draft rev %d content %q, want ErrHistoryPruned at rev 3", len(freshDeltas), freshDraft.DraftRev, freshDraft.ContentMarkdown)
	}
}

func testCollabPostgresCrossDraftReceiptPruneNoDeadlock(t *testing.T) {
	t.Parallel()
	receiptInserted := newPGBlockingGate(2)
	defer receiptInserted.open()
	hooks := pgConnHooks{
		exec: func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error) {
			res, err := next()
			if err != nil {
				return res, err
			}
			if strings.Contains(query, "INSERT INTO draft_idempotency_receipts") {
				if err := receiptInserted.wait(ctx); err != nil {
					return nil, err
				}
			}
			return res, nil
		},
	}
	schemaDB, seeder, drafts, ctx := openCollabPostgresQCStore(t, 0, hooks)
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)

	createDraft := func(owner, entity, content string) string {
		t.Helper()
		res, err := seeder.PutUserDraftCAS(ctx, PutDraftCASRequest{
			OwnerUserID:     owner,
			EntityID:        entity,
			ExpectedRev:     0,
			ContentMarkdown: content,
			Summary:         content,
			EditorPrincipal: owner,
			Now:             now,
		})
		if err != nil {
			t.Fatalf("create draft %s/%s: %v", owner, entity, err)
		}
		return res.Draft.DraftID
	}
	draftA := createDraft("user:alice", "ent:prune-a", "draft-a")
	draftB := createDraft("user:bob", "ent:prune-b", "draft-b")
	orphanDraft := "orphan-deleted-draft"
	expiredAt := now.Add(-time.Hour)
	createdAt := now.Add(-2 * time.Hour)
	for _, draftID := range []string{draftA, draftB, orphanDraft} {
		if _, err := schemaDB.ExecContext(ctx, `INSERT INTO draft_idempotency_receipts(
				draft_id, operation_id, request_hash, result_rev, response_json, created_at, expires_at
			) VALUES($1, $2, 'old-hash', 1, '{}', $3, $4)`,
			draftID, "op-shared", formatTime(createdAt), formatTime(expiredAt),
		); err != nil {
			t.Fatalf("seed expired receipt for %s: %v", draftID, err)
		}
	}

	reqA := SubmitDeltaRequest{
		DraftID:         draftA,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: UTF16Len("draft-a"), To: UTF16Len("draft-a"), Insert: "-edited"}},
		OperationID:     "op-shared",
		Summary:         "edit a",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Minute),
	}
	reqB := SubmitDeltaRequest{
		DraftID:         draftB,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: UTF16Len("draft-b"), To: UTF16Len("draft-b"), Insert: "-edited"}},
		OperationID:     "op-shared",
		Summary:         "edit b",
		EditorPrincipal: "user:bob",
		Now:             now.Add(time.Minute),
	}
	type deltaOutcome struct {
		label string
		res   DraftMutationResult
		err   error
	}
	done := make(chan deltaOutcome, 2)
	for _, req := range []SubmitDeltaRequest{reqA, reqB} {
		go func(req SubmitDeltaRequest) {
			res, err := drafts.SubmitDraftDelta(ctx, req)
			done <- deltaOutcome{label: req.DraftID, res: res, err: err}
		}(req)
	}

	receiptInserted.waitArrivals(t, ctx, 2)
	receiptInserted.open()
	for range 2 {
		select {
		case outcome := <-done:
			if outcome.err != nil {
				t.Fatalf("cross-draft SubmitDraftDelta %s err = %v, want nil without deadlock", outcome.label, outcome.err)
			}
			if outcome.res.Draft.DraftRev != 2 || outcome.res.IdempotentReplay {
				t.Fatalf("cross-draft SubmitDraftDelta %s = rev %d replay=%v, want fresh rev 2", outcome.label, outcome.res.Draft.DraftRev, outcome.res.IdempotentReplay)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for cross-draft SubmitDraftDelta: %v", ctx.Err())
		}
	}

	replayA, err := drafts.SubmitDraftDelta(ctx, reqA)
	if err != nil || !replayA.IdempotentReplay || replayA.Draft.DraftRev != 2 {
		t.Fatalf("replay A = rev %d replay=%v err=%v, want rev 2 replay", replayA.Draft.DraftRev, replayA.IdempotentReplay, err)
	}
	replayB, err := drafts.SubmitDraftDelta(ctx, reqB)
	if err != nil || !replayB.IdempotentReplay || replayB.Draft.DraftRev != 2 {
		t.Fatalf("replay B = rev %d replay=%v err=%v, want rev 2 replay", replayB.Draft.DraftRev, replayB.IdempotentReplay, err)
	}

	var orphanRows int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts
		WHERE draft_id = $1 AND operation_id = $2`, orphanDraft, "op-shared").Scan(&orphanRows); err != nil {
		t.Fatalf("count orphan receipts: %v", err)
	}
	if orphanRows != 0 {
		t.Fatalf("expired orphan receipt rows = %d, want 0 after global prune", orphanRows)
	}
	var liveRows int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts
		WHERE operation_id = $1 AND expires_at > $2`, "op-shared", formatTime(now.Add(2*time.Minute))).Scan(&liveRows); err != nil {
		t.Fatalf("count live receipts: %v", err)
	}
	if liveRows != 2 {
		t.Fatalf("live receipts for op-shared = %d, want 2", liveRows)
	}
}

func testCollabPostgresReceiptPruneQuotaDeadlock(t *testing.T) {
	t.Parallel()
	quotaGate := newPGBlockingGate(2)
	defer quotaGate.open()
	var quotaArrivals atomic.Int64
	hooks := pgConnHooks{
		exec: func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error) {
			if strings.Contains(query, "operation_id NOT IN") && quotaArrivals.Add(1) <= 2 {
				if err := quotaGate.wait(ctx); err != nil {
					return nil, err
				}
			}
			return next()
		},
	}
	schemaDB, seeder, drafts, ctx := openCollabPostgresQCStoreWithReceiptLimit(t, 0, 1, hooks)
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	t1 := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Second)
	t3 := t1.Add(4 * time.Second)
	createdAt := t1.Add(-2 * time.Hour)
	createDraft := func(owner, entity, content string) string {
		t.Helper()
		res, err := seeder.PutUserDraftCAS(ctx, PutDraftCASRequest{
			OwnerUserID:     owner,
			EntityID:        entity,
			ExpectedRev:     0,
			ContentMarkdown: content,
			Summary:         content,
			EditorPrincipal: owner,
			Now:             createdAt,
		})
		if err != nil {
			t.Fatalf("create draft %s/%s: %v", owner, entity, err)
		}
		return res.Draft.DraftID
	}
	draftA := createDraft("user:alice", "ent:quota-a", "draft-a")
	draftB := createDraft("user:bob", "ent:quota-b", "draft-b")
	orphanDraft := "orphan-quota-deleted-draft"
	seedReceipt := func(draftID, operationID, created, expires string) {
		t.Helper()
		if _, err := schemaDB.ExecContext(ctx, `INSERT INTO draft_idempotency_receipts(
				draft_id, operation_id, request_hash, result_rev, response_json, created_at, expires_at
			) VALUES($1, $2, 'old-hash', 1, '{}', $3, $4)`,
			draftID, operationID, created, expires,
		); err != nil {
			t.Fatalf("seed receipt %s/%s: %v", draftID, operationID, err)
		}
	}
	seedReceipt(draftA, "op-old", formatTime(createdAt), formatTime(t1))
	seedReceipt(draftB, "op-old", formatTime(t1.Add(-time.Minute)), formatTime(t2))
	seedReceipt(orphanDraft, "op-old", formatTime(createdAt), formatTime(t1))

	reqA := SubmitDeltaRequest{
		DraftID:         draftA,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: UTF16Len("draft-a"), To: UTF16Len("draft-a"), Insert: "-a"}},
		OperationID:     "op-a-new",
		Summary:         "edit a",
		EditorPrincipal: "user:alice",
		Now:             t3,
	}
	reqB := SubmitDeltaRequest{
		DraftID:         draftB,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: UTF16Len("draft-b"), To: UTF16Len("draft-b"), Insert: "-b"}},
		OperationID:     "op-b-new",
		Summary:         "edit b",
		EditorPrincipal: "user:bob",
		Now:             t1,
	}
	type deltaOutcome struct {
		label string
		res   DraftMutationResult
		err   error
	}
	done := make(chan deltaOutcome, 2)
	go func() {
		res, err := drafts.SubmitDraftDelta(opCtx, reqB)
		done <- deltaOutcome{label: "B", res: res, err: err}
	}()
	quotaGate.waitArrivals(t, opCtx, 1)
	go func() {
		res, err := drafts.SubmitDraftDelta(opCtx, reqA)
		done <- deltaOutcome{label: "A", res: res, err: err}
	}()
	quotaGate.waitArrivals(t, opCtx, 1)
	quotaGate.open()

	for range 2 {
		select {
		case outcome := <-done:
			if outcome.err != nil {
				t.Fatalf("SubmitDraftDelta %s err = %v, want nil without quota-prune deadlock", outcome.label, outcome.err)
			}
			if outcome.res.Draft.DraftRev != 2 || outcome.res.IdempotentReplay {
				t.Fatalf("SubmitDraftDelta %s = rev %d replay=%v, want fresh rev 2", outcome.label, outcome.res.Draft.DraftRev, outcome.res.IdempotentReplay)
			}
		case <-opCtx.Done():
			t.Fatalf("timed out waiting for SubmitDraftDelta cleanup: %v", opCtx.Err())
		}
	}

	replayA, err := drafts.SubmitDraftDelta(ctx, reqA)
	if err != nil || !replayA.IdempotentReplay || replayA.Draft.DraftRev != 2 {
		t.Fatalf("replay A = rev %d replay=%v err=%v, want rev 2 replay", replayA.Draft.DraftRev, replayA.IdempotentReplay, err)
	}
	replayB, err := drafts.SubmitDraftDelta(ctx, reqB)
	if err != nil || !replayB.IdempotentReplay || replayB.Draft.DraftRev != 2 {
		t.Fatalf("replay B = rev %d replay=%v err=%v, want rev 2 replay", replayB.Draft.DraftRev, replayB.IdempotentReplay, err)
	}

	rows, err := schemaDB.QueryContext(ctx, `SELECT draft_id, operation_id FROM draft_idempotency_receipts`)
	if err != nil {
		t.Fatalf("query remaining receipts: %v", err)
	}
	defer func() { _ = rows.Close() }()
	remaining := make(map[string]int)
	for rows.Next() {
		var draftID, operationID string
		if err := rows.Scan(&draftID, &operationID); err != nil {
			t.Fatalf("scan remaining receipt: %v", err)
		}
		remaining[draftID+"\x00"+operationID]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate remaining receipts: %v", err)
	}
	if len(remaining) != 2 || remaining[draftA+"\x00op-a-new"] != 1 || remaining[draftB+"\x00op-b-new"] != 1 {
		t.Fatalf("remaining receipts = %v, want only the two new receipts %s/op-a-new and %s/op-b-new", remaining, draftA, draftB)
	}
}

func testCollabPostgresReceiptPruneStatementCount(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, eligibleOrphans int) (int64, int64) {
		t.Helper()
		var statements atomic.Int64
		var cleanupStatements atomic.Int64
		hooks := pgConnHooks{
			exec: func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error) {
				statements.Add(1)
				if strings.HasPrefix(strings.TrimSpace(query), "DELETE") && strings.Contains(query, "draft_idempotency_receipts") {
					cleanupStatements.Add(1)
				}
				return next()
			},
			query: func(ctx context.Context, query string, next func() (driver.Rows, error)) (driver.Rows, error) {
				statements.Add(1)
				return next()
			},
		}
		schemaDB, seeder, drafts, ctx := openCollabPostgresQCStore(t, 0, hooks)
		now := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
		created, err := seeder.PutUserDraftCAS(ctx, PutDraftCASRequest{
			OwnerUserID:     "user:alice",
			EntityID:        "ent:roundtrips",
			ExpectedRev:     0,
			ContentMarkdown: "old",
			Summary:         "old",
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("PutUserDraftCAS: %v", err)
		}
		insertReceipt := func(draftID, operationID, created, expires string) {
			t.Helper()
			if _, err := schemaDB.ExecContext(ctx, `INSERT INTO draft_idempotency_receipts(
					draft_id, operation_id, request_hash, result_rev, response_json, created_at, expires_at
				) VALUES($1, $2, 'old-hash', 1, '{}', $3, $4)`,
				draftID, operationID, created, expires,
			); err != nil {
				t.Fatalf("seed receipt %s/%s: %v", draftID, operationID, err)
			}
		}
		expiredAt := now.Add(-time.Hour)
		createdAt := now.Add(-2 * time.Hour)
		for i := range eligibleOrphans {
			expires := expiredAt
			if i == 0 {
				expires = now
			}
			insertReceipt(fmt.Sprintf("orphan-roundtrip-draft-%d", i/100), fmt.Sprintf("orphan-op-%d", i),
				formatTime(createdAt), formatTime(expires))
		}
		insertReceipt("live-roundtrip-draft", "live-op", formatTime(createdAt), formatTime(now.Add(time.Hour)))

		beforeStatements := statements.Load()
		beforeCleanup := cleanupStatements.Load()
		res, err := drafts.SubmitDraftDelta(ctx, SubmitDeltaRequest{
			DraftID:         created.Draft.DraftID,
			ExpectedRev:     1,
			Changes:         []SpanChange{{From: 0, To: 3, Insert: "new"}},
			OperationID:     "new-op",
			Summary:         "new",
			EditorPrincipal: "user:alice",
			Now:             now,
		})
		if err != nil {
			t.Fatalf("SubmitDraftDelta with %d eligible orphans: %v", eligibleOrphans, err)
		}
		if res.Draft.DraftRev != 2 || res.Draft.ContentMarkdown != "new" {
			t.Fatalf("SubmitDraftDelta with %d eligible orphans = rev %d content %q, want rev 2 new", eligibleOrphans, res.Draft.DraftRev, res.Draft.ContentMarkdown)
		}

		var eligibleRemaining, liveRemaining, newRemaining int
		if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts
			WHERE draft_id LIKE 'orphan-roundtrip-draft-%'`).Scan(&eligibleRemaining); err != nil {
			t.Fatalf("count eligible orphan receipts: %v", err)
		}
		if eligibleRemaining != 0 {
			t.Fatalf("eligible orphan receipts remaining = %d, want 0", eligibleRemaining)
		}
		if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts
			WHERE draft_id = $1 AND operation_id = $2`, "live-roundtrip-draft", "live-op").Scan(&liveRemaining); err != nil {
			t.Fatalf("count live receipt: %v", err)
		}
		if liveRemaining != 1 {
			t.Fatalf("live receipt remaining = %d, want 1", liveRemaining)
		}
		if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_idempotency_receipts
			WHERE draft_id = $1 AND operation_id = $2`, created.Draft.DraftID, "new-op").Scan(&newRemaining); err != nil {
			t.Fatalf("count new receipt: %v", err)
		}
		if newRemaining != 1 {
			t.Fatalf("new receipt remaining = %d, want 1", newRemaining)
		}
		return statements.Load() - beforeStatements, cleanupStatements.Load() - beforeCleanup
	}

	oneStatements, oneCleanup := run(t, 1)
	manyStatements, manyCleanup := run(t, 500)
	if oneStatements != manyStatements {
		t.Fatalf("SubmitDraftDelta SQL statements for 1 vs 500 expired orphans = %d vs %d, want independent of eligible row count", oneStatements, manyStatements)
	}
	if oneCleanup != manyCleanup {
		t.Fatalf("receipt cleanup statements for 1 vs 500 expired orphans = %d vs %d, want independent of eligible row count", oneCleanup, manyCleanup)
	}
	if manyCleanup > 8 {
		t.Fatalf("receipt cleanup statements = %d, want a small constant independent of eligible row count", manyCleanup)
	}
}

func testCollabPostgresCASCreateUniqueRace(t *testing.T) {
	t.Run("distinct_operation_ids_return_typed_stale", func(t *testing.T) {
		t.Parallel()
		runCollabPostgresCASCreateRace(t, casRaceDistinctOps)
	})
	t.Run("identical_operation_id_and_payload_replays", func(t *testing.T) {
		t.Parallel()
		runCollabPostgresCASCreateRace(t, casRaceReplay)
	})
	t.Run("same_operation_id_different_payload_conflicts", func(t *testing.T) {
		t.Parallel()
		runCollabPostgresCASCreateRace(t, casRaceConflict)
	})
}

type casRaceMode int

const (
	casRaceDistinctOps casRaceMode = iota
	casRaceReplay
	casRaceConflict
)

type casRaceOutcome struct {
	req PutDraftCASRequest
	res DraftMutationResult
	err error
}

func runCollabPostgresCASCreateRace(t *testing.T, mode casRaceMode) {
	t.Helper()
	insertGate := newPGBlockingGate(2)
	defer insertGate.open()
	hooks := pgConnHooks{
		exec: func(ctx context.Context, query string, next func() (driver.Result, error)) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO user_drafts") {
				if err := insertGate.wait(ctx); err != nil {
					return nil, err
				}
			}
			return next()
		},
	}
	schemaDB, base, drafts, ctx := openCollabPostgresQCStore(t, 0, hooks)
	now := time.Date(2026, 10, 12, 10, 0, 0, 0, time.UTC)
	owner, entity := "user:alice", "ent:cas-create-race"
	reqA := PutDraftCASRequest{
		OwnerUserID:     owner,
		EntityID:        entity,
		ExpectedRev:     0,
		ContentMarkdown: "payload-a",
		Summary:         "first save A",
		EditorPrincipal: owner,
		Now:             now,
	}
	reqB := reqA
	switch mode {
	case casRaceDistinctOps:
		reqA.OperationID = "op-create-a"
		reqB.OperationID = "op-create-b"
	case casRaceReplay:
		reqA.OperationID = "op-create-replay"
		reqB.OperationID = "op-create-replay"
	case casRaceConflict:
		reqA.OperationID = "op-create-conflict"
		reqB.OperationID = "op-create-conflict"
		reqB.ContentMarkdown = "payload-b"
	}

	start := make(chan struct{})
	done := make(chan casRaceOutcome, 2)
	for _, req := range []PutDraftCASRequest{reqA, reqB} {
		go func(req PutDraftCASRequest) {
			<-start
			res, err := drafts.PutUserDraftCAS(ctx, req)
			done <- casRaceOutcome{req: req, res: res, err: err}
		}(req)
	}
	close(start)
	insertGate.waitArrivals(t, ctx, 2)
	insertGate.open()

	outcomes := make([]casRaceOutcome, 0, 2)
	for range 2 {
		select {
		case outcome := <-done:
			if outcome.err != nil && (strings.Contains(outcome.err.Error(), "23505") || strings.Contains(outcome.err.Error(), "25P02")) {
				t.Fatalf("cas race leaked raw PostgreSQL error: %v", outcome.err)
			}
			outcomes = append(outcomes, outcome)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for CAS create race: %v", ctx.Err())
		}
	}

	var winner *casRaceOutcome
	created, replayed, stale, conflicts := 0, 0, 0, 0
	for i := range outcomes {
		outcome := &outcomes[i]
		switch {
		case outcome.err == nil:
			if outcome.res.Draft.DraftRev != 1 || outcome.res.Draft.DraftID == "" {
				t.Fatalf("CAS create winner = rev %d id %q, want rev 1", outcome.res.Draft.DraftRev, outcome.res.Draft.DraftID)
			}
			if outcome.res.IdempotentReplay {
				replayed++
			} else {
				created++
				winner = outcome
			}
		case errors.Is(outcome.err, ErrStaleDraftRevision):
			var staleErr *StaleDraftRevisionError
			if !errors.As(outcome.err, &staleErr) {
				t.Fatalf("CAS create stale error = %T %v, want *StaleDraftRevisionError", outcome.err, outcome.err)
			}
			if staleErr.CurrentRev != 1 {
				t.Fatalf("CAS create stale CurrentRev = %d, want 1", staleErr.CurrentRev)
			}
			stale++
		case errors.Is(outcome.err, ErrIdempotencyConflict):
			conflicts++
		default:
			t.Fatalf("CAS create unexpected outcome err = %v", outcome.err)
		}
	}

	switch mode {
	case casRaceDistinctOps:
		if created != 1 || stale != 1 || replayed != 0 || conflicts != 0 {
			t.Fatalf("distinct-op CAS race counts created=%d stale=%d replayed=%d conflicts=%d, want 1/1/0/0", created, stale, replayed, conflicts)
		}
	case casRaceReplay:
		if created != 1 || replayed != 1 || stale != 0 || conflicts != 0 {
			t.Fatalf("same-op replay CAS race counts created=%d stale=%d replayed=%d conflicts=%d, want 1/0/1/0", created, stale, replayed, conflicts)
		}
	case casRaceConflict:
		if created != 1 || conflicts != 1 || stale != 0 || replayed != 0 {
			t.Fatalf("same-op conflict CAS race counts created=%d stale=%d replayed=%d conflicts=%d, want 1/0/0/1", created, stale, replayed, conflicts)
		}
	}
	if winner == nil {
		t.Fatalf("CAS create race had no fresh winner")
	}
	for _, outcome := range outcomes {
		if outcome.err == nil && outcome.res.Draft.DraftID != winner.res.Draft.DraftID {
			t.Fatalf("CAS create race outcomes used different draft IDs: %q vs %q", outcome.res.Draft.DraftID, winner.res.Draft.DraftID)
		}
	}

	var storedRows int
	if err := schemaDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_drafts WHERE owner_user_id = $1 AND entity_id = $2`,
		owner, entity).Scan(&storedRows); err != nil {
		t.Fatalf("count stored drafts: %v", err)
	}
	if storedRows != 1 {
		t.Fatalf("stored draft rows = %d, want exactly 1", storedRows)
	}
	stored, err := base.GetUserDraft(ctx, owner, entity)
	if err != nil {
		t.Fatalf("GetUserDraft after race: %v", err)
	}
	if stored.DraftID != winner.res.Draft.DraftID || stored.DraftRev != 1 || stored.ContentMarkdown != winner.req.ContentMarkdown {
		t.Fatalf("stored draft = id %q rev %d content %q, want winner id %q content %q", stored.DraftID, stored.DraftRev, stored.ContentMarkdown, winner.res.Draft.DraftID, winner.req.ContentMarkdown)
	}
	if mode == casRaceReplay || mode == casRaceConflict {
		receipt, err := base.GetDraftReceipt(ctx, stored.DraftID, winner.req.OperationID, now.Add(time.Second))
		if err != nil || receipt.ResultRev != 1 {
			t.Fatalf("stored receipt = %+v err %v, want result_rev=1", receipt, err)
		}
	}
}

func testCollabPostgresCollationParity(t *testing.T) {
	t.Parallel()
	schemaDB, store, _, ctx := openCollabPostgresQCStore(t, 0, pgConnHooks{})
	if _, err := schemaDB.ExecContext(ctx, `CREATE COLLATION qc118_haw (provider = icu, locale = 'haw-US')`); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "icu") {
			t.Skipf("PostgreSQL server does not support ICU collation haw-US: %v", err)
		}
		t.Fatalf("create ICU haw-US collation: %v", err)
	}
	if _, err := schemaDB.ExecContext(ctx, `ALTER TABLE review_comments ALTER COLUMN comment_id TYPE TEXT COLLATE qc118_haw`); err != nil {
		t.Fatalf("re-collate review_comments.comment_id: %v", err)
	}
	if _, err := schemaDB.ExecContext(ctx, `ALTER TABLE delegation_credentials ALTER COLUMN delegation_id TYPE TEXT COLLATE qc118_haw`); err != nil {
		t.Fatalf("re-collate delegation_credentials.delegation_id: %v", err)
	}

	now := time.Date(2026, 10, 13, 11, 0, 0, 0, time.UTC)
	target := CommentTarget{Kind: CommentTargetSpacePending, ID: "pending:collation", SpacePath: "/research"}
	author := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:editor"}
	commentB := "b0000000000000000000000000000000"
	commentE := "e0000000000000000000000000000000"
	rootE, err := store.CreateReviewComment(ctx, ReviewComment{
		CommentID:       commentE,
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		Body:            "root e",
		AuthorPrincipal: author,
		CreatedAt:       now,
	})
	if err != nil {
		t.Fatalf("CreateReviewComment e: %v", err)
	}
	if _, err := store.CreateReviewComment(ctx, ReviewComment{
		CommentID:       commentB,
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		ParentCommentID: rootE.CommentID,
		Body:            "reply b",
		AuthorPrincipal: author,
		CreatedAt:       now,
	}); err != nil {
		t.Fatalf("CreateReviewComment b: %v", err)
	}
	comments, err := store.ListReviewComments(ctx, target)
	if err != nil {
		t.Fatalf("ListReviewComments: %v", err)
	}
	if len(comments) != 2 || comments[0].CommentID != commentB || comments[1].CommentID != commentE {
		t.Fatalf("ListReviewComments order = %+v, want %s before %s", comments, commentB, commentE)
	}

	sqliteStore, err := OpenSQLiteStore(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = sqliteStore.Close() })
	sqliteRoot, err := sqliteStore.CreateReviewComment(ctx, ReviewComment{
		CommentID:       commentE,
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		Body:            "root e",
		AuthorPrincipal: author,
		CreatedAt:       now,
	})
	if err != nil {
		t.Fatalf("SQLite CreateReviewComment e: %v", err)
	}
	if _, err := sqliteStore.CreateReviewComment(ctx, ReviewComment{
		CommentID:       commentB,
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		ParentCommentID: sqliteRoot.CommentID,
		Body:            "reply b",
		AuthorPrincipal: author,
		CreatedAt:       now,
	}); err != nil {
		t.Fatalf("SQLite CreateReviewComment b: %v", err)
	}
	sqliteComments, err := sqliteStore.ListReviewComments(ctx, target)
	if err != nil {
		t.Fatalf("SQLite ListReviewComments: %v", err)
	}
	if len(sqliteComments) != 2 || sqliteComments[0].CommentID != commentB || sqliteComments[1].CommentID != commentE {
		t.Fatalf("SQLite ListReviewComments order = %+v, want %s before %s", sqliteComments, commentB, commentE)
	}

	dlgB := "dlg-b0000000000000000000000000000000"
	dlgE := "dlg-e0000000000000000000000000000000"
	insertDelegation := `INSERT INTO delegation_credentials(
		delegation_id, owner_user_id, agent_id, token_hash, scopes_json, draft_id, space_prefix, created_at, expires_at, revoked_at
	) VALUES($1, $2, $3, $4, $5, '', '/research', $6, $7, '')`
	for _, item := range []struct{ id, tokenHash string }{{dlgE, "hash-e"}, {dlgB, "hash-b"}} {
		if _, err := schemaDB.ExecContext(ctx, insertDelegation, item.id, "user:alice", "agent:bot",
			item.tokenHash, `["draft:read"]`, formatTime(now), formatTime(now.Add(time.Hour))); err != nil {
			t.Fatalf("seed delegation %s: %v", item.id, err)
		}
	}
	delegations, err := store.ListDelegations(ctx, "user:alice")
	if err != nil {
		t.Fatalf("ListDelegations: %v", err)
	}
	if len(delegations) != 2 || delegations[0].DelegationID != dlgB || delegations[1].DelegationID != dlgE {
		t.Fatalf("ListDelegations order = %+v, want %s before %s", delegations, dlgB, dlgE)
	}
}

func testCollabPostgresSemanticPatchRebaseHistory(t *testing.T) {
	t.Parallel()
	_, store, drafts, _, ctx := openCollabPostgresSubsystemsStore(t)
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)

	created, err := drafts.PutUserDraftCAS(ctx, PutDraftCASRequest{
		OwnerUserID:     "user:alice",
		EntityID:        "ent:rebase-history",
		ExpectedRev:     0,
		ContentMarkdown: "alpha beta",
		Summary:         "base",
		EditorPrincipal: "user:alice",
		Now:             now,
	})
	if err != nil {
		t.Fatalf("PutUserDraftCAS: %v", err)
	}
	draftID := created.Draft.DraftID
	browserDelta, err := drafts.SubmitDraftDelta(ctx, SubmitDeltaRequest{
		DraftID:         draftID,
		ExpectedRev:     1,
		Changes:         []SpanChange{{From: 0, To: 0, Insert: "prefix "}},
		OperationID:     "op-browser-rebase",
		Summary:         "browser prefix",
		EditorPrincipal: "user:alice",
		Now:             now.Add(time.Second),
	})
	if err != nil || browserDelta.Draft.DraftRev != 2 || browserDelta.Draft.ContentMarkdown != "prefix alpha beta" {
		t.Fatalf("browser SubmitDraftDelta = rev %d content %q err %v", browserDelta.Draft.DraftRev, browserDelta.Draft.ContentMarkdown, err)
	}

	patchReq := SemanticPatchRequest{
		DraftID:     draftID,
		BaseRev:     1,
		OperationID: "op-rebase-after-browser",
		Operations: []PatchOperation{{
			Op:      PatchOpReplaceHunk,
			OldText: "alpha",
			NewText: "ALPHA",
		}},
		Summary:         "rebase over browser delta",
		EditorPrincipal: "agent:worker",
		Now:             now.Add(2 * time.Second),
	}
	patched, err := drafts.ApplySemanticPatch(ctx, patchReq)
	if err != nil {
		t.Fatalf("ApplySemanticPatch rebase: %v", err)
	}
	if patched.Draft.DraftRev != 3 || patched.Draft.ContentMarkdown != "prefix ALPHA beta" {
		t.Fatalf("rebased patch = rev %d content %q, want rev 3 prefix ALPHA beta", patched.Draft.DraftRev, patched.Draft.ContentMarkdown)
	}
	if patched.Delta == nil || patched.Delta.Rev != 3 || patched.Delta.BaseRev != 2 || patched.Delta.OperationID != "op-rebase-after-browser" {
		t.Fatalf("rebased patch delta = %+v, want rev 3 base 2", patched.Delta)
	}
	replay, err := drafts.ApplySemanticPatch(ctx, patchReq)
	if err != nil || !replay.IdempotentReplay || replay.Draft.DraftRev != 3 {
		t.Fatalf("rebased patch replay = rev %d replay=%v err=%v", replay.Draft.DraftRev, replay.IdempotentReplay, err)
	}
	deltas, latest, err := drafts.ListDraftDeltas(ctx, draftID, 1)
	if err != nil {
		t.Fatalf("ListDraftDeltas after rebase: %v", err)
	}
	if latest.DraftRev != 3 || len(deltas) != 2 {
		t.Fatalf("rebase history = %d deltas at rev %d, want 2 deltas at rev 3", len(deltas), latest.DraftRev)
	}
	if deltas[0].Rev != 2 || deltas[0].BaseRev != 1 || deltas[1].Rev != 3 || deltas[1].BaseRev != 2 {
		t.Fatalf("rebase deltas = %+v, want contiguous rev 2 base 1 and rev 3 base 2", deltas)
	}
	if _, err := store.GetUserDraft(ctx, "user:alice", "ent:rebase-history"); err != nil {
		t.Fatalf("GetUserDraft after rebase: %v", err)
	}
}
