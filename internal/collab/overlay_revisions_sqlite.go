package collab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func (s *sqliteStore) StageWorkingOps(ctx context.Context, overlayID string, ops []domain.OverlayItemOp, editor string) error {
	normalized, err := foldOverlayOps(ops)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("collab: begin stage working ops: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true)
	if err != nil {
		return err
	}
	if err := domain.ValidateOverlayWriteOrCheckpoint(meta); err != nil {
		return err
	}
	now := formatTime(time.Now())
	for _, op := range normalized {
		itemJSON, marshalErr := marshalOverlayOpItem(op)
		if marshalErr != nil {
			return marshalErr
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO overlay_working_items(overlay_id, item_key, op, item_json, editor, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (overlay_id, item_key) DO UPDATE SET
				op = excluded.op, item_json = excluded.item_json, editor = excluded.editor, updated_at = excluded.updated_at`),
			overlayID, op.ItemKey, string(op.Kind), itemJSON, editor, now)
		if err != nil {
			return fmt.Errorf("collab: stage working op: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit stage working ops: %w", err)
	}
	return nil
}

func (s *sqliteStore) GetWorkingOps(ctx context.Context, overlayID string) ([]domain.OverlayItemOp, error) {
	if _, err := s.loadOverlayMeta(ctx, s.db, overlayID); err != nil {
		return nil, err
	}
	return s.loadOverlayWorkingOps(ctx, s.db, overlayID)
}

func (s *sqliteStore) ClearWorkingOps(ctx context.Context, overlayID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("collab: begin clear working ops: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM overlay_working_items WHERE overlay_id = ?`), overlayID); err != nil {
		return fmt.Errorf("collab: clear working ops: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit clear working ops: %w", err)
	}
	return nil
}

func (s *sqliteStore) loadOverlayWorkingOps(ctx context.Context, q sqlQueryer, overlayID string) ([]domain.OverlayItemOp, error) {
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT item_key, op, item_json FROM overlay_working_items
		WHERE overlay_id = ? ORDER BY item_key ASC`), overlayID)
	if err != nil {
		return nil, fmt.Errorf("collab: load overlay working ops: %w", err)
	}
	defer func() { _ = rows.Close() }()
	ops := make([]domain.OverlayItemOp, 0)
	for rows.Next() {
		var key, opRaw, itemJSON string
		if err := rows.Scan(&key, &opRaw, &itemJSON); err != nil {
			return nil, fmt.Errorf("collab: scan overlay working op: %w", err)
		}
		op, decodeErr := decodeOverlayRevisionItem(key, opRaw, itemJSON)
		if decodeErr != nil {
			return nil, decodeErr
		}
		ops = append(ops, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate overlay working ops: %w", err)
	}
	return ops, nil
}

func (s *sqliteStore) CommitOverlayRevision(
	ctx context.Context,
	overlayID string,
	expectedRev uint64,
	ops []domain.OverlayItemOp,
	author protocol.CallerPrincipal,
	summary string,
	clearWorking bool,
) (domain.OverlayRevision, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: begin commit overlay revision: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	if err := domain.ValidateOverlayWriteOrCheckpoint(meta); err != nil {
		return domain.OverlayRevision{}, err
	}
	if expectedRev != meta.CurrentRev {
		return domain.OverlayRevision{}, fmt.Errorf("%w: expected rev %d, current rev %d", domain.ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
	}
	effective, err := s.effectiveOverlayCommitOps(ctx, tx, overlayID, ops, clearWorking)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	currentItems, err := s.materializeOverlayItems(ctx, tx, overlayID, meta.CurrentRev, nil)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	delta, err := computeOverlayCommitDelta(currentItems, effective)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	if len(delta) == 0 {
		if clearWorking {
			if err := s.clearOverlayWorkingOpsTx(ctx, tx, overlayID); err != nil {
				return domain.OverlayRevision{}, err
			}
			if err := tx.Commit(); err != nil {
				return domain.OverlayRevision{}, fmt.Errorf("collab: commit empty overlay checkpoint: %w", err)
			}
		}
		return domain.OverlayRevision{}, domain.ErrOverlayEmpty
	}
	revision, err := s.writeOverlayRevisionTx(ctx, tx, overlayID, expectedRev, 0, delta, author, summary)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	if clearWorking {
		if err := s.clearOverlayWorkingOpsTx(ctx, tx, overlayID); err != nil {
			return domain.OverlayRevision{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: commit overlay revision: %w", err)
	}
	return revision, nil
}

func (s *sqliteStore) clearOverlayWorkingOpsTx(ctx context.Context, tx *sql.Tx, overlayID string) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM overlay_working_items WHERE overlay_id = ?`), overlayID); err != nil {
		return fmt.Errorf("collab: clear working buffer: %w", err)
	}
	return nil
}

func (s *sqliteStore) effectiveOverlayCommitOps(ctx context.Context, q sqlQueryer, overlayID string, ops []domain.OverlayItemOp, clearWorking bool) ([]domain.OverlayItemOp, error) {
	if len(ops) == 0 && !clearWorking {
		return nil, domain.ErrOverlayEmpty
	}
	if !clearWorking {
		return foldOverlayOps(ops)
	}
	working, err := s.loadOverlayWorkingOps(ctx, q, overlayID)
	if err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		if len(working) == 0 {
			return nil, domain.ErrOverlayEmpty
		}
		return foldOverlayOps(working)
	}
	return foldOverlayOps(working, ops)
}

func computeOverlayCommitDelta(current map[string]domain.OverlayItem, ops []domain.OverlayItemOp) ([]domain.OverlayItemOp, error) {
	target := make(map[string]domain.OverlayItem, len(current))
	for key, item := range current {
		target[key] = domain.CloneOverlayItem(item)
	}
	for _, op := range ops {
		switch op.Kind {
		case domain.OverlayUpsert:
			if op.Item == nil {
				return nil, fmt.Errorf("%w: upsert op for %q has no item", domain.ErrInvalidInput, op.ItemKey)
			}
			target[op.ItemKey] = domain.CloneOverlayItem(*op.Item)
		case domain.OverlayDelete:
			delete(target, op.ItemKey)
		default:
			return nil, fmt.Errorf("%w: unknown overlay item op %q", domain.ErrInvalidInput, op.Kind)
		}
	}
	return domain.ComputeRollbackDelta(current, target), nil
}

func (s *sqliteStore) RollbackOverlayToRev(
	ctx context.Context,
	overlayID string,
	expectedRev, targetRev uint64,
	author protocol.CallerPrincipal,
	summary string,
) (domain.OverlayRevision, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: begin rollback overlay: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	if err := domain.ValidateOverlayRollback(meta, expectedRev, targetRev); err != nil {
		return domain.OverlayRevision{}, err
	}
	currentItems, err := s.materializeOverlayItems(ctx, tx, overlayID, meta.CurrentRev, nil)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	targetItems, err := s.materializeOverlayItems(ctx, tx, overlayID, targetRev, nil)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	delta := domain.ComputeRollbackDelta(currentItems, targetItems)
	revision, err := s.writeOverlayRevisionTx(ctx, tx, overlayID, expectedRev, targetRev, delta, author, summary)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM overlay_working_items WHERE overlay_id = ?`), overlayID); err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: clear working buffer on rollback: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: commit rollback overlay: %w", err)
	}
	return revision, nil
}

func (s *sqliteStore) writeOverlayRevisionTx(
	ctx context.Context,
	tx *sql.Tx,
	overlayID string,
	expectedRev uint64,
	restoredFromRev uint64,
	delta []domain.OverlayItemOp,
	author protocol.CallerPrincipal,
	summary string,
) (domain.OverlayRevision, error) {
	now := formatTime(time.Now())
	authorRaw, err := marshalPrincipal(author)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	newRev := expectedRev + 1
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE overlays
		SET current_rev = ?, updated_at = ?, updated_by = ?
		WHERE overlay_id = ? AND current_rev = ? AND status IN (?, ?)`),
		newRev, now, author.IdentityID, overlayID, expectedRev,
		string(domain.OverlayDraft), string(domain.OverlayPendingReview))
	if err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: advance overlay revision: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: check overlay revision rows: %w", err)
	}
	if affected == 0 {
		return domain.OverlayRevision{}, s.disambiguateOverlayCAS(ctx, tx, overlayID, expectedRev)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO overlay_revisions(
			overlay_id, rev, parent_rev, restored_from_rev, author_principal, summary, item_count, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		overlayID, newRev, expectedRev, restoredFromRev, authorRaw, summary, len(delta), now); err != nil {
		return domain.OverlayRevision{}, fmt.Errorf("collab: insert overlay revision: %w", err)
	}
	if err := s.insertOverlayRevisionItemsTx(ctx, tx, overlayID, newRev, delta); err != nil {
		return domain.OverlayRevision{}, err
	}
	return domain.OverlayRevision{
		Rev:             newRev,
		ParentRev:       expectedRev,
		RestoredFromRev: restoredFromRev,
		AuthorPrincipal: author,
		Summary:         summary,
		ItemCount:       len(delta),
		CreatedAt:       now,
	}, nil
}

func (s *sqliteStore) insertOverlayRevisionItemsTx(ctx context.Context, tx *sql.Tx, overlayID string, rev uint64, ops []domain.OverlayItemOp) error {
	for _, op := range ops {
		itemJSON, err := marshalOverlayOpItem(op)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO overlay_revision_items(overlay_id, rev, item_key, op, item_json)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (overlay_id, rev, item_key) DO UPDATE SET op = excluded.op, item_json = excluded.item_json`),
			overlayID, rev, op.ItemKey, string(op.Kind), itemJSON)
		if err != nil {
			return fmt.Errorf("collab: insert overlay revision item: %w", err)
		}
	}
	return nil
}

func (s *sqliteStore) ListOverlayRevisions(ctx context.Context, overlayID string) ([]domain.OverlayRevision, error) {
	if _, err := s.loadOverlayMeta(ctx, s.db, overlayID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT rev, parent_rev, restored_from_rev, author_principal, summary, item_count, created_at
		FROM overlay_revisions WHERE overlay_id = ? ORDER BY rev ASC`), overlayID)
	if err != nil {
		return nil, fmt.Errorf("collab: list overlay revisions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	revisions := make([]domain.OverlayRevision, 0)
	for rows.Next() {
		revision, scanErr := scanOverlayRevision(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("collab: scan overlay revision: %w", scanErr)
		}
		revisions = append(revisions, revision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate overlay revisions: %w", err)
	}
	return revisions, nil
}

func scanOverlayRevision(row rowScanner) (domain.OverlayRevision, error) {
	var revision domain.OverlayRevision
	var rev, parentRev, restoredFrom int64
	var authorRaw string
	if err := row.Scan(&rev, &parentRev, &restoredFrom, &authorRaw, &revision.Summary, &revision.ItemCount, &revision.CreatedAt); err != nil {
		return domain.OverlayRevision{}, err
	}
	var err error
	if revision.Rev, err = versionFromInt64(rev); err != nil {
		return domain.OverlayRevision{}, err
	}
	if revision.ParentRev, err = versionFromInt64(parentRev); err != nil {
		return domain.OverlayRevision{}, err
	}
	if revision.RestoredFromRev, err = versionFromInt64(restoredFrom); err != nil {
		return domain.OverlayRevision{}, err
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return domain.OverlayRevision{}, err
	}
	revision.AuthorPrincipal = author
	return revision, nil
}

func (s *sqliteStore) LoadOverlayMaterializedItems(ctx context.Context, overlayID string, upToRev uint64, includeWorking bool) (map[string]domain.OverlayItem, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("collab: begin overlay materialization snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMeta(ctx, tx, overlayID)
	if err != nil {
		return nil, err
	}
	rev := upToRev
	if rev == 0 {
		rev = meta.CurrentRev
	}
	if rev > meta.CurrentRev {
		return nil, fmt.Errorf("%w: revision %d exceeds current rev %d", domain.ErrInvalidInput, rev, meta.CurrentRev)
	}
	if includeWorking && rev < meta.CurrentRev {
		return nil, fmt.Errorf("%w: working buffer requires latest revision %d, got %d", domain.ErrInvalidInput, meta.CurrentRev, rev)
	}
	var working []domain.OverlayItemOp
	if includeWorking {
		working, err = s.loadOverlayWorkingOps(ctx, tx, overlayID)
		if err != nil {
			return nil, err
		}
	}
	items, err := s.materializeOverlayItems(ctx, tx, overlayID, rev, working)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("collab: commit overlay materialization snapshot: %w", err)
	}
	return items, nil
}

func (s *sqliteStore) materializeOverlayItems(ctx context.Context, q sqlQueryer, overlayID string, upToRev uint64, working []domain.OverlayItemOp) (map[string]domain.OverlayItem, error) {
	deltas, err := s.loadOverlayRevisionDeltas(ctx, q, overlayID, upToRev)
	if err != nil {
		return nil, err
	}
	items, err := domain.MaterializeOverlayItems(deltas, working)
	if err != nil {
		return nil, fmt.Errorf("collab: materialize overlay items: %w", err)
	}
	return items, nil
}

func (s *sqliteStore) loadOverlayRevisionDeltas(ctx context.Context, q sqlQueryer, overlayID string, upToRev uint64) ([]domain.OverlayRevisionDelta, error) {
	if upToRev == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT rev, item_key, op, item_json FROM overlay_revision_items
		WHERE overlay_id = ? AND rev <= ? ORDER BY rev ASC, item_key ASC`), overlayID, upToRev)
	if err != nil {
		return nil, fmt.Errorf("collab: load overlay revision items: %w", err)
	}
	defer func() { _ = rows.Close() }()
	deltas := make([]domain.OverlayRevisionDelta, 0)
	for rows.Next() {
		var revRaw int64
		var key, opRaw, itemJSON string
		if err := rows.Scan(&revRaw, &key, &opRaw, &itemJSON); err != nil {
			return nil, fmt.Errorf("collab: scan overlay revision item: %w", err)
		}
		rev, err := versionFromInt64(revRaw)
		if err != nil {
			return nil, err
		}
		op, err := decodeOverlayRevisionItem(key, opRaw, itemJSON)
		if err != nil {
			return nil, err
		}
		if len(deltas) == 0 || deltas[len(deltas)-1].Rev != rev {
			deltas = append(deltas, domain.OverlayRevisionDelta{OverlayRevision: domain.OverlayRevision{Rev: rev}})
		}
		deltas[len(deltas)-1].Ops = append(deltas[len(deltas)-1].Ops, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate overlay revision items: %w", err)
	}
	return deltas, nil
}

func decodeOverlayRevisionItem(key, opRaw, itemJSON string) (domain.OverlayItemOp, error) {
	switch domain.OverlayItemOpKind(opRaw) {
	case domain.OverlayUpsert:
		var item domain.OverlayItem
		if err := json.Unmarshal([]byte(itemJSON), &item); err != nil {
			return domain.OverlayItemOp{}, fmt.Errorf("collab: unmarshal overlay item %q: %w", key, err)
		}
		return domain.OverlayItemOp{Kind: domain.OverlayUpsert, ItemKey: key, Item: &item}, nil
	case domain.OverlayDelete:
		return domain.OverlayItemOp{Kind: domain.OverlayDelete, ItemKey: key}, nil
	default:
		return domain.OverlayItemOp{}, fmt.Errorf("%w: unknown stored overlay item op %q", domain.ErrInvalidInput, opRaw)
	}
}

func (s *sqliteStore) DiffOverlayRevisions(ctx context.Context, overlayID string, fromRev, toRev uint64) (domain.OverlayItemDiff, error) {
	meta, err := s.loadOverlayMeta(ctx, s.db, overlayID)
	if err != nil {
		return domain.OverlayItemDiff{}, err
	}
	if fromRev == 0 || toRev == 0 || fromRev > meta.CurrentRev || toRev > meta.CurrentRev {
		return domain.OverlayItemDiff{}, fmt.Errorf("%w: diff revisions %d..%d outside 1..%d",
			domain.ErrInvalidInput, fromRev, toRev, meta.CurrentRev)
	}
	fromItems, err := s.materializeOverlayItems(ctx, s.db, overlayID, fromRev, nil)
	if err != nil {
		return domain.OverlayItemDiff{}, err
	}
	toItems, err := s.materializeOverlayItems(ctx, s.db, overlayID, toRev, nil)
	if err != nil {
		return domain.OverlayItemDiff{}, err
	}
	return domain.DiffOverlayItemMaps(fromItems, toItems), nil
}

func foldOverlayOps(groups ...[]domain.OverlayItemOp) ([]domain.OverlayItemOp, error) {
	folded := make([]domain.OverlayItemOp, 0)
	index := make(map[string]int)
	for _, group := range groups {
		for _, raw := range group {
			op, err := normalizeOverlayOp(raw)
			if err != nil {
				return nil, err
			}
			if pos, ok := index[op.ItemKey]; ok {
				folded[pos] = op
				continue
			}
			index[op.ItemKey] = len(folded)
			folded = append(folded, op)
		}
	}
	return folded, nil
}

func normalizeOverlayOp(op domain.OverlayItemOp) (domain.OverlayItemOp, error) {
	if _, err := domain.MaterializeOverlayItems(nil, []domain.OverlayItemOp{op}); err != nil {
		return domain.OverlayItemOp{}, err
	}
	if op.Kind == domain.OverlayUpsert && op.ItemKey == "" {
		op.ItemKey = op.Item.ItemKey()
	}
	return op, nil
}

func marshalOverlayOpItem(op domain.OverlayItemOp) (string, error) {
	if op.Kind == domain.OverlayDelete {
		return "", nil
	}
	if op.Item == nil {
		return "", fmt.Errorf("%w: overlay op %q has no item payload", domain.ErrInvalidInput, op.ItemKey)
	}
	raw, err := json.Marshal(op.Item)
	if err != nil {
		return "", fmt.Errorf("collab: marshal overlay item %q: %w", op.ItemKey, err)
	}
	return string(raw), nil
}
