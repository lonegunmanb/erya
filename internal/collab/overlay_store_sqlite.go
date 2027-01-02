package collab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/pgutil"
)

var _ OverlayStore = (*sqliteStore)(nil)
var _ ReviewCommentStore = (*sqliteStore)(nil)

const overlayMetaSelectColumns = `SELECT overlay_id, space_path, idempotency_key, title, description_markdown, description_version,
	author_principal, base_rev_id, status, current_rev, applied_revision_id, created_at, updated_at, updated_by
	FROM overlays`

const overlayApplySagaSelectColumns = `SELECT overlay_id, operation_id, space_path, overlay_rev, phase,
	applied_revision_id, base_rev_before, soft_drift, registered_entity_ids_json, applied_wiki_entities_json,
	last_error, created_at, updated_at FROM overlay_apply_sagas`

type sqlQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func scanOverlayMeta(row rowScanner) (domain.OverlayMeta, error) {
	var meta domain.OverlayMeta
	var authorRaw, statusRaw string
	var descVer, baseRev, currentRev, appliedRev int64
	if err := row.Scan(&meta.OverlayID, &meta.SpacePath, &meta.IdempotencyKey, &meta.Title, &meta.DescriptionMarkdown, &descVer,
		&authorRaw, &baseRev, &statusRaw, &currentRev, &appliedRev, &meta.CreatedAt, &meta.UpdatedAt, &meta.UpdatedBy); err != nil {
		return domain.OverlayMeta{}, err
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return domain.OverlayMeta{}, err
	}
	if meta.DescriptionVersion, err = versionFromInt64(descVer); err != nil {
		return domain.OverlayMeta{}, err
	}
	if meta.BaseRevID, err = versionFromInt64(baseRev); err != nil {
		return domain.OverlayMeta{}, err
	}
	if meta.CurrentRev, err = versionFromInt64(currentRev); err != nil {
		return domain.OverlayMeta{}, err
	}
	if meta.AppliedRevisionID, err = versionFromInt64(appliedRev); err != nil {
		return domain.OverlayMeta{}, err
	}
	meta.AuthorPrincipal = author
	meta.Status = domain.OverlayStatus(statusRaw)
	return meta, nil
}

func (s *sqliteStore) loadOverlayMeta(ctx context.Context, q sqlQueryer, overlayID string) (domain.OverlayMeta, error) {
	row := q.QueryRowContext(ctx, s.rebind(overlayMetaSelectColumns+` WHERE overlay_id = ?`), overlayID)
	meta, err := scanOverlayMeta(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.OverlayMeta{}, ErrNotFound
	}
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: read overlay meta: %w", err)
	}
	return meta, nil
}

func (s *sqliteStore) loadOverlayMetaTx(ctx context.Context, tx *sql.Tx, overlayID string, forUpdate bool) (domain.OverlayMeta, error) {
	query := overlayMetaSelectColumns + ` WHERE overlay_id = ?`
	if forUpdate && s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	row := tx.QueryRowContext(ctx, s.rebind(query), overlayID)
	meta, err := scanOverlayMeta(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.OverlayMeta{}, ErrNotFound
	}
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: read overlay meta: %w", err)
	}
	return meta, nil
}

func (s *sqliteStore) disambiguateOverlayCAS(ctx context.Context, q sqlQueryer, overlayID string, expectedRev uint64) error {
	meta, err := s.loadOverlayMeta(ctx, q, overlayID)
	if err != nil {
		return err
	}
	if meta.Status == domain.OverlayApplied || meta.Status == domain.OverlayDiscarded {
		return domain.ErrOverlayTerminal
	}
	return fmt.Errorf("%w: expected rev %d, current rev %d", domain.ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
}

func (s *sqliteStore) CreateOverlay(ctx context.Context, meta domain.OverlayMeta) (domain.OverlayMeta, bool, error) {
	if err := domain.ValidateOverlayID(meta.OverlayID); err != nil {
		return domain.OverlayMeta{}, false, err
	}
	if strings.TrimSpace(meta.SpacePath) == "" {
		return domain.OverlayMeta{}, false, fmt.Errorf("%w: overlay space path must not be empty", domain.ErrInvalidInput)
	}
	if err := domain.ValidateOverlayIdempotencyKey(meta.IdempotencyKey); err != nil {
		return domain.OverlayMeta{}, false, err
	}
	authorRaw, err := marshalPrincipal(meta.AuthorPrincipal)
	if err != nil {
		return domain.OverlayMeta{}, false, err
	}
	now := formatTime(time.Now())
	updatedBy := nonEmptyOr(meta.UpdatedBy, meta.AuthorPrincipal.IdentityID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.OverlayMeta{}, false, fmt.Errorf("collab: begin create overlay: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if meta.IdempotencyKey != "" {
		existing, found, lookupErr := s.loadOverlayMetaByIdempotencyKey(ctx, tx, meta.SpacePath, meta.IdempotencyKey)
		if lookupErr != nil {
			return domain.OverlayMeta{}, false, lookupErr
		}
		if found {
			return resolveOverlayIdempotencyReplay(existing, meta)
		}
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO overlays(
			overlay_id, space_path, idempotency_key, title, description_markdown, description_version, author_principal,
			base_rev_id, status, current_rev, applied_revision_id, created_at, updated_at, updated_by
		) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, 0, 0, ?, ?, ?)`),
		meta.OverlayID, meta.SpacePath, meta.IdempotencyKey, meta.Title, meta.DescriptionMarkdown, authorRaw,
		meta.BaseRevID, string(domain.OverlayDraft), now, now, updatedBy)
	if err != nil {
		_ = tx.Rollback()
		if meta.IdempotencyKey != "" && pgutil.IsUniqueViolation(err) {
			existing, found, lookupErr := s.loadOverlayMetaByIdempotencyKey(ctx, s.db, meta.SpacePath, meta.IdempotencyKey)
			if lookupErr == nil && found {
				return resolveOverlayIdempotencyReplay(existing, meta)
			}
		}
		return domain.OverlayMeta{}, false, fmt.Errorf("collab: create overlay: %w", err)
	}
	stored, err := s.loadOverlayMeta(ctx, tx, meta.OverlayID)
	if err != nil {
		return domain.OverlayMeta{}, false, err
	}
	if err := tx.Commit(); err != nil {
		if meta.IdempotencyKey != "" {
			existing, found, lookupErr := s.loadOverlayMetaByIdempotencyKey(ctx, s.db, meta.SpacePath, meta.IdempotencyKey)
			if lookupErr == nil && found {
				return resolveOverlayIdempotencyReplay(existing, meta)
			}
		}
		return domain.OverlayMeta{}, false, fmt.Errorf("collab: commit create overlay: %w", err)
	}
	return stored, true, nil
}

func (s *sqliteStore) loadOverlayMetaByIdempotencyKey(ctx context.Context, q sqlQueryer, spacePath, key string) (domain.OverlayMeta, bool, error) {
	row := q.QueryRowContext(ctx, s.rebind(overlayMetaSelectColumns+` WHERE space_path = ? AND idempotency_key = ?`), spacePath, key)
	meta, err := scanOverlayMeta(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.OverlayMeta{}, false, nil
	}
	if err != nil {
		return domain.OverlayMeta{}, false, fmt.Errorf("collab: read overlay by idempotency key: %w", err)
	}
	return meta, true, nil
}

func resolveOverlayIdempotencyReplay(existing, requested domain.OverlayMeta) (domain.OverlayMeta, bool, error) {
	if existing.AuthorPrincipal != requested.AuthorPrincipal ||
		existing.Title != requested.Title ||
		existing.DescriptionMarkdown != requested.DescriptionMarkdown {
		return domain.OverlayMeta{}, false, ErrIdempotencyConflict
	}
	return existing, false, nil
}

func (s *sqliteStore) GetOverlay(ctx context.Context, overlayID string) (domain.OverlayMeta, error) {
	return s.loadOverlayMeta(ctx, s.db, overlayID)
}

func (s *sqliteStore) ListOverlays(ctx context.Context, spacePath string, statusFilter []domain.OverlayStatus) ([]domain.OverlayMeta, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(overlayMetaSelectColumns+` WHERE space_path = ? ORDER BY created_at ASC, overlay_id ASC`), spacePath)
	if err != nil {
		return nil, fmt.Errorf("collab: list overlays: %w", err)
	}
	defer func() { _ = rows.Close() }()
	allowed := make(map[domain.OverlayStatus]struct{}, len(statusFilter))
	for _, status := range statusFilter {
		allowed[status] = struct{}{}
	}
	overlays := make([]domain.OverlayMeta, 0)
	for rows.Next() {
		meta, scanErr := scanOverlayMeta(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("collab: scan overlay: %w", scanErr)
		}
		if len(allowed) > 0 {
			if _, ok := allowed[meta.Status]; !ok {
				continue
			}
		}
		overlays = append(overlays, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate overlays: %w", err)
	}
	return overlays, nil
}

func (s *sqliteStore) UpdateOverlayDescription(ctx context.Context, overlayID string, expectedDescVer uint64, markdown, editor string) (domain.OverlayMeta, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: begin update overlay description: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true)
	if err != nil {
		return domain.OverlayMeta{}, err
	}
	if err := domain.ValidateOverlayWriteOrCheckpoint(meta); err != nil {
		return domain.OverlayMeta{}, err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE overlays
		SET description_markdown = ?, description_version = description_version + 1, updated_by = ?, updated_at = ?
		WHERE overlay_id = ? AND description_version = ?`),
		markdown, editor, formatTime(time.Now()), overlayID, expectedDescVer)
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: update overlay description: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: check overlay description rows: %w", err)
	}
	if affected == 0 {
		return domain.OverlayMeta{}, s.disambiguateOverlayDescriptionCAS(ctx, tx, overlayID, expectedDescVer)
	}
	updated, err := s.loadOverlayMeta(ctx, tx, overlayID)
	if err != nil {
		return domain.OverlayMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: commit update overlay description: %w", err)
	}
	return updated, nil
}

func (s *sqliteStore) disambiguateOverlayDescriptionCAS(ctx context.Context, q sqlQueryer, overlayID string, expectedDescVer uint64) error {
	meta, err := s.loadOverlayMeta(ctx, q, overlayID)
	if err != nil {
		return err
	}
	if err := domain.ValidateOverlayWriteOrCheckpoint(meta); err != nil {
		return err
	}
	return fmt.Errorf("%w: expected description version %d, current version %d",
		domain.ErrStaleOverlayRevision, expectedDescVer, meta.DescriptionVersion)
}

func (s *sqliteStore) TransitionOverlayStatus(
	ctx context.Context,
	overlayID string,
	expectedRev uint64,
	fromStatuses []domain.OverlayStatus,
	toStatus domain.OverlayStatus,
	appliedRevID uint64,
) (domain.OverlayMeta, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: begin transition overlay status: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, overlayID, true)
	if err != nil {
		return domain.OverlayMeta{}, err
	}
	if err := validateOverlayStatusFrom(meta, fromStatuses); err != nil {
		return domain.OverlayMeta{}, err
	}
	if expectedRev > 0 && expectedRev != meta.CurrentRev {
		return domain.OverlayMeta{}, fmt.Errorf("%w: expected rev %d, current rev %d", domain.ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
	}
	if toStatus == domain.OverlayDiscarded {
		if err := s.ensureNoActiveOverlayApplySaga(ctx, tx, overlayID); err != nil {
			return domain.OverlayMeta{}, err
		}
	}
	if err := s.updateOverlayStatusTx(ctx, tx, meta, expectedRev, toStatus, appliedRevID); err != nil {
		return domain.OverlayMeta{}, err
	}
	updated, err := s.loadOverlayMeta(ctx, tx, overlayID)
	if err != nil {
		return domain.OverlayMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.OverlayMeta{}, fmt.Errorf("collab: commit transition overlay status: %w", err)
	}
	return updated, nil
}

func validateOverlayStatusFrom(meta domain.OverlayMeta, fromStatuses []domain.OverlayStatus) error {
	if len(fromStatuses) == 0 {
		return nil
	}
	for _, status := range fromStatuses {
		if meta.Status == status {
			return nil
		}
	}
	if meta.Status == domain.OverlayApplied || meta.Status == domain.OverlayDiscarded {
		return domain.ErrOverlayTerminal
	}
	return fmt.Errorf("%w: overlay status %s is not an allowed transition source", domain.ErrInvalidInput, meta.Status)
}

func (s *sqliteStore) ensureNoActiveOverlayApplySaga(ctx context.Context, q sqlQueryer, overlayID string) error {
	var count int
	if err := q.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM overlay_apply_sagas WHERE overlay_id = ? AND phase <> ?`),
		overlayID, string(OverlaySagaFailed)).Scan(&count); err != nil {
		return fmt.Errorf("collab: inspect overlay apply saga: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: overlay %q has an active apply saga", domain.ErrInvalidInput, overlayID)
	}
	return nil
}

func (s *sqliteStore) updateOverlayStatusTx(ctx context.Context, tx *sql.Tx, meta domain.OverlayMeta, expectedRev uint64, toStatus domain.OverlayStatus, appliedRevID uint64) error {
	now := formatTime(time.Now())
	nextAppliedRev := meta.AppliedRevisionID
	if appliedRevID > 0 {
		nextAppliedRev = appliedRevID
	}
	var res sql.Result
	var err error
	if expectedRev > 0 {
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE overlays
			SET status = ?, applied_revision_id = ?, updated_at = ?
			WHERE overlay_id = ? AND status = ? AND current_rev = ?`),
			string(toStatus), nextAppliedRev, now, meta.OverlayID, string(meta.Status), expectedRev)
	} else {
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE overlays
			SET status = ?, applied_revision_id = ?, updated_at = ?
			WHERE overlay_id = ? AND status = ?`),
			string(toStatus), nextAppliedRev, now, meta.OverlayID, string(meta.Status))
	}
	if err != nil {
		return fmt.Errorf("collab: transition overlay status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("collab: check overlay status rows: %w", err)
	}
	if affected == 0 {
		return s.disambiguateOverlayStatusCAS(ctx, tx, meta.OverlayID, expectedRev)
	}
	return nil
}

func (s *sqliteStore) disambiguateOverlayStatusCAS(ctx context.Context, q sqlQueryer, overlayID string, expectedRev uint64) error {
	meta, err := s.loadOverlayMeta(ctx, q, overlayID)
	if err != nil {
		return err
	}
	if meta.Status == domain.OverlayApplied || meta.Status == domain.OverlayDiscarded {
		return domain.ErrOverlayTerminal
	}
	if expectedRev > 0 && meta.CurrentRev != expectedRev {
		return fmt.Errorf("%w: expected rev %d, current rev %d", domain.ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
	}
	return fmt.Errorf("%w: overlay %q status transition rejected from %s", domain.ErrInvalidInput, overlayID, meta.Status)
}

func (s *sqliteStore) UpsertOverlayApplySaga(ctx context.Context, saga OverlayApplySaga) error {
	if err := validateOverlaySagaPhase(saga.Phase); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("collab: begin upsert overlay saga: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := s.loadOverlayMetaTx(ctx, tx, saga.OverlayID, true)
	if err != nil {
		return err
	}
	existing, hasExisting, err := s.loadOverlayApplySagaOptional(ctx, tx, saga.OverlayID)
	if err != nil {
		return err
	}
	merged, err := reconcileOverlaySaga(meta, existing, hasExisting, saga)
	if err != nil {
		return err
	}
	if err := s.writeOverlayApplySaga(ctx, tx, merged); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit upsert overlay saga: %w", err)
	}
	return nil
}

func validateOverlaySagaPhase(phase OverlayApplySagaPhase) error {
	switch phase {
	case OverlaySagaStarted, OverlaySagaEntitiesRegistered, OverlaySagaSpaceMutated,
		OverlaySagaWikiAndLinksApplied, OverlaySagaCompleted, OverlaySagaFailed:
		return nil
	default:
		return fmt.Errorf("%w: unknown overlay apply saga phase %q", domain.ErrInvalidInput, phase)
	}
}

func reconcileOverlaySaga(meta domain.OverlayMeta, existing OverlayApplySaga, hasExisting bool, incoming OverlayApplySaga) (OverlayApplySaga, error) {
	now := formatTime(time.Now())
	incomingCreatedAt, err := normalizeOverlaySagaCreatedAt(incoming.CreatedAt, now)
	if err != nil {
		return OverlayApplySaga{}, err
	}
	if !hasExisting {
		if err := validateOverlaySagaStartFence(meta, incoming.OverlayRev); err != nil {
			return OverlayApplySaga{}, err
		}
		incoming.CreatedAt = incomingCreatedAt
		incoming.UpdatedAt = now
		return incoming, nil
	}
	if err := validateOverlaySagaMonotonicApplied(existing, incoming); err != nil {
		return OverlayApplySaga{}, err
	}
	rival := incoming.OperationID != existing.OperationID || incoming.OverlayRev != existing.OverlayRev
	if rival && existing.Phase != OverlaySagaFailed {
		return OverlayApplySaga{}, fmt.Errorf("%w: active apply saga %q at rev %d blocks competing saga %q at rev %d",
			ErrIdempotencyConflict, existing.OperationID, existing.OverlayRev, incoming.OperationID, incoming.OverlayRev)
	}
	if rival || (existing.Phase == OverlaySagaFailed && incoming.Phase != OverlaySagaFailed) {
		if err := validateOverlaySagaStartFence(meta, incoming.OverlayRev); err != nil {
			return OverlayApplySaga{}, err
		}
	}
	if err := validateOverlaySagaPhaseTransition(existing, incoming); err != nil {
		return OverlayApplySaga{}, err
	}
	if incoming.AppliedRevisionID == 0 {
		incoming.AppliedRevisionID = existing.AppliedRevisionID
	}
	existingCreatedAt, err := normalizeOverlaySagaCreatedAt(existing.CreatedAt, now)
	if err != nil {
		return OverlayApplySaga{}, err
	}
	incoming.CreatedAt = existingCreatedAt
	incoming.UpdatedAt = now
	return incoming, nil
}

func normalizeOverlaySagaCreatedAt(raw, fallback string) (string, error) {
	if raw == "" {
		return fallback, nil
	}
	parsed, err := parseTime(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid overlay apply saga created_at %q: %w", domain.ErrInvalidInput, raw, err)
	}
	return formatTime(parsed), nil
}

func validateOverlaySagaPhaseTransition(existing, incoming OverlayApplySaga) error {
	if existing.Phase == OverlaySagaFailed {
		return nil
	}
	if incoming.Phase == OverlaySagaFailed {
		if existing.AppliedRevisionID == 0 && (existing.Phase == OverlaySagaStarted || existing.Phase == OverlaySagaEntitiesRegistered) {
			return nil
		}
		return fmt.Errorf("%w: overlay apply saga cannot fail after durable progress", ErrIdempotencyConflict)
	}
	if overlaySagaPhaseRank(incoming.Phase) < overlaySagaPhaseRank(existing.Phase) {
		return fmt.Errorf("%w: overlay apply saga phase cannot regress from %s to %s",
			ErrIdempotencyConflict, existing.Phase, incoming.Phase)
	}
	return nil
}

func overlaySagaPhaseRank(phase OverlayApplySagaPhase) int {
	switch phase {
	case OverlaySagaStarted:
		return 1
	case OverlaySagaEntitiesRegistered:
		return 2
	case OverlaySagaSpaceMutated:
		return 3
	case OverlaySagaWikiAndLinksApplied:
		return 4
	case OverlaySagaCompleted:
		return 5
	default:
		return 0
	}
}

func validateOverlaySagaStartFence(meta domain.OverlayMeta, overlayRev uint64) error {
	if meta.Status != domain.OverlayDraft && meta.Status != domain.OverlayPendingReview {
		return fmt.Errorf("%w: overlay %q status %s cannot start apply saga", domain.ErrOverlayTerminal, meta.OverlayID, meta.Status)
	}
	if meta.CurrentRev != overlayRev {
		return fmt.Errorf("%w: saga rev %d, overlay current rev %d", domain.ErrStaleOverlayRevision, overlayRev, meta.CurrentRev)
	}
	return nil
}

func validateOverlaySagaMonotonicApplied(existing, incoming OverlayApplySaga) error {
	if existing.AppliedRevisionID == 0 {
		return nil
	}
	if incoming.AppliedRevisionID == 0 || incoming.AppliedRevisionID == existing.AppliedRevisionID {
		return nil
	}
	return fmt.Errorf("%w: applied revision %d cannot overwrite %d",
		ErrIdempotencyConflict, incoming.AppliedRevisionID, existing.AppliedRevisionID)
}

func (s *sqliteStore) loadOverlayApplySagaOptional(ctx context.Context, q sqlQueryer, overlayID string) (OverlayApplySaga, bool, error) {
	saga, err := s.queryOverlayApplySaga(ctx, q, overlayID)
	if errors.Is(err, ErrNotFound) {
		return OverlayApplySaga{}, false, nil
	}
	if err != nil {
		return OverlayApplySaga{}, false, err
	}
	return saga, true, nil
}

func (s *sqliteStore) queryOverlayApplySaga(ctx context.Context, q sqlQueryer, overlayID string) (OverlayApplySaga, error) {
	row := q.QueryRowContext(ctx, s.rebind(overlayApplySagaSelectColumns+` WHERE overlay_id = ?`), overlayID)
	saga, err := scanOverlayApplySaga(row)
	if errors.Is(err, sql.ErrNoRows) {
		return OverlayApplySaga{}, ErrNotFound
	}
	if err != nil {
		return OverlayApplySaga{}, fmt.Errorf("collab: read overlay apply saga: %w", err)
	}
	return saga, nil
}

func scanOverlayApplySaga(row rowScanner) (OverlayApplySaga, error) {
	var saga OverlayApplySaga
	var rev, appliedRev, baseRev, drift int64
	var phase, registered, appliedWiki string
	if err := row.Scan(&saga.OverlayID, &saga.OperationID, &saga.SpacePath, &rev, &phase,
		&appliedRev, &baseRev, &drift, &registered, &appliedWiki, &saga.LastError,
		&saga.CreatedAt, &saga.UpdatedAt); err != nil {
		return OverlayApplySaga{}, err
	}
	var err error
	if saga.OverlayRev, err = versionFromInt64(rev); err != nil {
		return OverlayApplySaga{}, err
	}
	if saga.AppliedRevisionID, err = versionFromInt64(appliedRev); err != nil {
		return OverlayApplySaga{}, err
	}
	if saga.BaseRevBefore, err = versionFromInt64(baseRev); err != nil {
		return OverlayApplySaga{}, err
	}
	saga.Phase = OverlayApplySagaPhase(phase)
	saga.SoftDrift = drift != 0
	if saga.RegisteredEntityIDs, err = unmarshalStringList(registered); err != nil {
		return OverlayApplySaga{}, err
	}
	if saga.AppliedWikiEntities, err = unmarshalStringList(appliedWiki); err != nil {
		return OverlayApplySaga{}, err
	}
	return saga, nil
}

func (s *sqliteStore) writeOverlayApplySaga(ctx context.Context, tx *sql.Tx, saga OverlayApplySaga) error {
	registered, err := marshalStringList(saga.RegisteredEntityIDs)
	if err != nil {
		return err
	}
	appliedWiki, err := marshalStringList(saga.AppliedWikiEntities)
	if err != nil {
		return err
	}
	drift := 0
	if saga.SoftDrift {
		drift = 1
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO overlay_apply_sagas(
			overlay_id, operation_id, space_path, overlay_rev, phase, applied_revision_id, base_rev_before,
			soft_drift, registered_entity_ids_json, applied_wiki_entities_json, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (overlay_id) DO UPDATE SET
			operation_id = excluded.operation_id,
			space_path = excluded.space_path,
			overlay_rev = excluded.overlay_rev,
			phase = excluded.phase,
			applied_revision_id = excluded.applied_revision_id,
			base_rev_before = excluded.base_rev_before,
			soft_drift = excluded.soft_drift,
			registered_entity_ids_json = excluded.registered_entity_ids_json,
			applied_wiki_entities_json = excluded.applied_wiki_entities_json,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at`),
		saga.OverlayID, saga.OperationID, saga.SpacePath, saga.OverlayRev, string(saga.Phase),
		saga.AppliedRevisionID, saga.BaseRevBefore, drift, registered, appliedWiki, saga.LastError,
		saga.CreatedAt, saga.UpdatedAt)
	if err != nil {
		return fmt.Errorf("collab: upsert overlay apply saga: %w", err)
	}
	return nil
}

func (s *sqliteStore) GetOverlayApplySaga(ctx context.Context, overlayID string) (OverlayApplySaga, error) {
	return s.queryOverlayApplySaga(ctx, s.db, overlayID)
}

func marshalStringList(values []string) (string, error) {
	if len(values) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("collab: marshal string list: %w", err)
	}
	return string(raw), nil
}

func unmarshalStringList(raw string) ([]string, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, fmt.Errorf("collab: unmarshal string list: %w", err)
	}
	return values, nil
}

func nonEmptyOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
