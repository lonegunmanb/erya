package collab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const reviewCommentSelectColumns = `SELECT comment_id, space_path, target_kind, target_id,
	parent_comment_id, anchor_ref, body, author_principal, resolved, resolved_by, created_at
	FROM review_comments`

func (s *sqliteStore) CreateReviewComment(ctx context.Context, comment ReviewComment) (ReviewComment, error) {
	if comment.CommentID == "" {
		token, err := randomToken()
		if err != nil {
			return ReviewComment{}, err
		}
		comment.CommentID = token
	}
	if comment.ParentCommentID != "" {
		if err := s.validateCommentParent(ctx, comment); err != nil {
			return ReviewComment{}, err
		}
	}
	comment.CreatedAt = normalizeTime(comment.CreatedAt)
	if !comment.Resolved {
		comment.ResolvedBy = nil
	}
	authorRaw, err := marshalPrincipal(comment.AuthorPrincipal)
	if err != nil {
		return ReviewComment{}, err
	}
	resolvedByArg, err := principalArg(comment.ResolvedBy)
	if err != nil {
		return ReviewComment{}, err
	}
	resolved := 0
	if comment.Resolved {
		resolved = 1
	}
	_, err = s.db.ExecContext(ctx, s.rebind(`INSERT INTO review_comments(comment_id, space_path, target_kind, target_id,
		parent_comment_id, anchor_ref, body, author_principal, resolved, resolved_by, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		comment.CommentID, comment.SpacePath, string(comment.TargetKind), comment.TargetID,
		comment.ParentCommentID, comment.AnchorRef, comment.Body, authorRaw, resolved, resolvedByArg,
		formatTime(comment.CreatedAt))
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: insert review comment: %w", err)
	}
	return comment, nil
}

func (s *sqliteStore) validateCommentParent(ctx context.Context, comment ReviewComment) error {
	row := s.db.QueryRowContext(ctx, s.rebind(`SELECT target_kind, target_id, space_path FROM review_comments WHERE comment_id = ?`),
		comment.ParentCommentID)
	var kind, targetID, spacePath string
	if err := row.Scan(&kind, &targetID, &spacePath); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("collab: read parent comment: %w", err)
	}
	if CommentTargetKind(kind) != comment.TargetKind || targetID != comment.TargetID {
		return ErrNotFound
	}
	if comment.TargetKind != CommentTargetWikiProposal && spacePath != comment.SpacePath {
		return ErrNotFound
	}
	return nil
}

const reviewCommentTargetFilter = `target_kind = ? AND target_id = ? AND (? = 'WIKI_PROPOSAL' OR space_path = ?)`

func reviewCommentTargetArgs(target CommentTarget) []any {
	kind := string(target.Kind)
	return []any{kind, target.ID, kind, target.SpacePath}
}

func (s *sqliteStore) ListReviewComments(ctx context.Context, target CommentTarget) ([]ReviewComment, error) {
	orderBy := `created_at ASC, comment_id ASC`
	if s.dialect == pgutil.DialectPostgres {
		orderBy = `created_at COLLATE "C" ASC, comment_id COLLATE "C" ASC`
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(reviewCommentSelectColumns+`
		WHERE `+reviewCommentTargetFilter+`
		ORDER BY `+orderBy), reviewCommentTargetArgs(target)...)
	if err != nil {
		return nil, fmt.Errorf("collab: list review comments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	comments := make([]ReviewComment, 0)
	for rows.Next() {
		comment, scanErr := scanReviewComment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate review comments: %w", err)
	}
	return comments, nil
}

func scanReviewComment(row rowScanner) (ReviewComment, error) {
	var comment ReviewComment
	var kind, authorRaw, createdRaw string
	var resolvedRaw int64
	var resolvedByRaw sql.NullString
	if err := row.Scan(&comment.CommentID, &comment.SpacePath, &kind, &comment.TargetID,
		&comment.ParentCommentID, &comment.AnchorRef, &comment.Body, &authorRaw,
		&resolvedRaw, &resolvedByRaw, &createdRaw); err != nil {
		return ReviewComment{}, err
	}
	author, err := unmarshalPrincipal(authorRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	resolvedBy, err := unmarshalOptionalPrincipal(resolvedByRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return ReviewComment{}, err
	}
	comment.TargetKind = CommentTargetKind(kind)
	comment.AuthorPrincipal = author
	comment.Resolved = resolvedRaw != 0
	comment.ResolvedBy = resolvedBy
	comment.CreatedAt = created
	return comment, nil
}

func (s *sqliteStore) SetReviewCommentResolved(
	ctx context.Context,
	target CommentTarget,
	commentID string,
	resolved bool,
	by protocol.CallerPrincipal,
) (ReviewComment, error) {
	resolvedArg := 0
	var resolvedByArg any
	if resolved {
		resolvedArg = 1
		raw, err := principalArg(&by)
		if err != nil {
			return ReviewComment{}, err
		}
		resolvedByArg = raw
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: begin resolve review comment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	targetArgs := reviewCommentTargetArgs(target)
	updateArgs := append([]any{resolvedArg, resolvedByArg, commentID}, targetArgs...)
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE review_comments SET resolved = ?, resolved_by = ?
		WHERE comment_id = ? AND `+reviewCommentTargetFilter), updateArgs...)
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: resolve review comment: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ReviewComment{}, fmt.Errorf("collab: check resolve rows: %w", err)
	}
	if affected != 1 {
		return ReviewComment{}, ErrNotFound
	}
	selectArgs := append([]any{commentID}, targetArgs...)
	row := tx.QueryRowContext(ctx, s.rebind(reviewCommentSelectColumns+`
		WHERE comment_id = ? AND `+reviewCommentTargetFilter), selectArgs...)
	comment, err := scanReviewComment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewComment{}, ErrNotFound
	}
	if err != nil {
		return ReviewComment{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReviewComment{}, fmt.Errorf("collab: commit resolve review comment: %w", err)
	}
	return comment, nil
}

func (s *sqliteStore) CountUnresolvedReviewComments(ctx context.Context, target CommentTarget) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM review_comments
		WHERE `+reviewCommentTargetFilter+` AND resolved = 0`), reviewCommentTargetArgs(target)...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("collab: count unresolved review comments: %w", err)
	}
	return count, nil
}
