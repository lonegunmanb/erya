package collab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/lonegunmanb/erya/internal/pgutil"
)

const (
	// DefaultDeltaRingLimit bounds the per-draft delta history ring in SQLite.
	DefaultDeltaRingLimit = 256
	// DefaultReceiptTTL is the independent retention TTL for operation idempotency receipts.
	DefaultReceiptTTL = 24 * time.Hour
	// DefaultReceiptMaxPerDraft caps retained receipts per draft independently of delta pruning.
	DefaultReceiptMaxPerDraft = 1024
)

// SpanChange represents a single UTF-16 code-unit replacement over [From, To)
// using normalized '\n' line endings.
type SpanChange struct {
	From   int    `json:"from"`
	To     int    `json:"to"`
	Insert string `json:"insert"`
}

// DraftDelta is one committed linear revision step in draft_deltas.
type DraftDelta struct {
	DraftID         string       `json:"draft_id"`
	Rev             uint64       `json:"rev"`
	BaseRev         uint64       `json:"base_rev"`
	Changes         []SpanChange `json:"changes"`
	EditorPrincipal string       `json:"editor_principal,omitempty"`
	DelegationID    string       `json:"delegation_id,omitempty"`
	OperationID     string       `json:"operation_id,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
}

type storedDraftDelta struct {
	Delta          DraftDelta
	InverseChanges []SpanChange
}

// DraftIdempotencyReceipt stores the outcome of a committed draft operation
// under an independent retention lifecycle from draft_deltas.
type DraftIdempotencyReceipt struct {
	DraftID      string    `json:"draft_id"`
	OperationID  string    `json:"operation_id"`
	RequestHash  string    `json:"request_hash"`
	ResultRev    uint64    `json:"result_rev"`
	ResponseJSON string    `json:"response_json"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// StaleDraftRevisionError reports an expected_rev mismatch together with any
// contiguous missing deltas needed for @codemirror/collab client rebasing.
type StaleDraftRevisionError struct {
	CurrentRev    uint64       `json:"current_rev"`
	MissingDeltas []DraftDelta `json:"missing_deltas,omitempty"`
}

func (e *StaleDraftRevisionError) Error() string {
	return fmt.Sprintf("collab: stale draft revision (current_rev=%d)", e.CurrentRev)
}

func (e *StaleDraftRevisionError) Unwrap() error {
	return ErrStaleDraftRevision
}

// SubmitDeltaRequest submits a browser UTF-16 delta against expected_rev.
type SubmitDeltaRequest struct {
	DraftID         string
	ExpectedRev     uint64
	Changes         []SpanChange
	OperationID     string
	Summary         string
	EditorPrincipal string
	DelegationID    string
	Now             time.Time
	PokaYokeOpts    PokaYokeOptions
}

// PutDraftCASRequest performs an optimistic-lock full-document write.
type PutDraftCASRequest struct {
	OwnerUserID     string
	EntityID        string
	DraftID         string
	ExpectedRev     uint64
	ContentMarkdown string
	Summary         string
	OperationID     string
	EditorPrincipal string
	DelegationID    string
	Now             time.Time
	PokaYokeOpts    PokaYokeOptions
}

// DraftMutationResult is returned by delta, CAS put, and semantic patch writes.
type DraftMutationResult struct {
	Draft            UserDraft               `json:"draft"`
	Delta            *DraftDelta             `json:"delta,omitempty"`
	Diagnostics      []PokaYokeDiagnostic    `json:"diagnostics"`
	Publishable      bool                    `json:"publishable"`
	StateMachine     StateMachineIR          `json:"state_machine"`
	SemanticDigest   string                  `json:"semantic_digest,omitempty"`
	Outline          []PrimitiveOutlineEntry `json:"outline"`
	IdempotentReplay bool                    `json:"idempotent_replay,omitempty"`
}

// DraftCollabStore extends Store with 3-lifecycle collaborative draft operations.
type DraftCollabStore interface {
	DraftLookupStore
	PutUserDraftCAS(ctx context.Context, req PutDraftCASRequest) (DraftMutationResult, error)
	DeleteUserDraftCAS(ctx context.Context, ownerUserID, draftID string, expectedRev uint64) error
	SubmitDraftDelta(ctx context.Context, req SubmitDeltaRequest) (DraftMutationResult, error)
	ListDraftDeltas(ctx context.Context, draftID string, afterRev uint64) ([]DraftDelta, UserDraft, error)
	GetDraftReceipt(ctx context.Context, draftID, operationID string, now time.Time) (DraftIdempotencyReceipt, error)
	ApplySemanticPatch(ctx context.Context, req SemanticPatchRequest) (DraftMutationResult, error)
}

// NormalizeNewlines converts CRLF and bare CR into LF ('\n').
func NormalizeNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// UTF16Len returns the length of s in UTF-16 code units.
func UTF16Len(s string) int {
	total := 0
	for _, r := range s {
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		total += n
	}
	return total
}

// UTF8OffsetToUTF16 converts a UTF-8 byte offset on a rune boundary to UTF-16 units.
func UTF8OffsetToUTF16(s string, byteOffset int) (int, error) {
	if byteOffset < 0 || byteOffset > len(s) {
		return 0, fmt.Errorf("%w: byte offset %d out of range [0,%d]", ErrInvalidUTF16Offset, byteOffset, len(s))
	}
	if byteOffset < len(s) && !utf8.RuneStart(s[byteOffset]) {
		return 0, fmt.Errorf("%w: byte offset %d splits UTF-8 rune", ErrInvalidUTF16Offset, byteOffset)
	}
	return UTF16Len(s[:byteOffset]), nil
}

// UTF16OffsetToUTF8 converts a UTF-16 code-unit offset into a UTF-8 byte offset,
// rejecting negative/out-of-bounds offsets and offsets that split a surrogate pair.
func UTF16OffsetToUTF8(s string, utf16Offset int) (int, error) {
	if utf16Offset < 0 {
		return 0, fmt.Errorf("%w: negative offset %d", ErrInvalidUTF16Offset, utf16Offset)
	}
	u16 := 0
	for byteIdx, r := range s {
		if u16 == utf16Offset {
			return byteIdx, nil
		}
		step := utf16.RuneLen(r)
		if step < 0 {
			step = 1
		}
		if u16 < utf16Offset && u16+step > utf16Offset {
			return 0, fmt.Errorf("%w: offset %d inside surrogate pair", ErrSurrogateSplit, utf16Offset)
		}
		u16 += step
	}
	if u16 == utf16Offset {
		return len(s), nil
	}
	return 0, fmt.Errorf("%w: offset %d exceeds document UTF-16 length %d", ErrInvalidUTF16Offset, utf16Offset, u16)
}

// ApplyUTF16Changes applies sorted, non-overlapping UTF-16 span replacements to doc.
func ApplyUTF16Changes(doc string, changes []SpanChange) (string, error) {
	nextDoc, _, err := applyUTF16ChangesWithInverse(doc, changes)
	return nextDoc, err
}

func applyUTF16ChangesWithInverse(doc string, changes []SpanChange) (string, []SpanChange, error) {
	if len(changes) == 0 {
		return doc, []SpanChange{}, nil
	}
	var out strings.Builder
	inverse := make([]SpanChange, 0, len(changes))
	lastByte := 0
	prevToU16 := -1
	u16Shift := 0

	for _, c := range changes {
		if err := validateSpanChange(c, prevToU16); err != nil {
			return "", nil, err
		}
		fromByte, err := UTF16OffsetToUTF8(doc, c.From)
		if err != nil {
			return "", nil, err
		}
		toByte, err := UTF16OffsetToUTF8(doc, c.To)
		if err != nil {
			return "", nil, err
		}
		out.WriteString(doc[lastByte:fromByte])
		out.WriteString(c.Insert)
		insLen := UTF16Len(c.Insert)
		inverse = append(inverse, SpanChange{
			From:   c.From + u16Shift,
			To:     c.From + u16Shift + insLen,
			Insert: doc[fromByte:toByte],
		})
		u16Shift += insLen - (c.To - c.From)
		lastByte = toByte
		prevToU16 = c.To
	}
	out.WriteString(doc[lastByte:])
	return out.String(), inverse, nil
}

func validateSpanChange(c SpanChange, prevToU16 int) error {
	if c.From < 0 || c.To < c.From {
		return fmt.Errorf("%w: invalid span [%d,%d)", ErrInvalidDelta, c.From, c.To)
	}
	if prevToU16 >= 0 && c.From < prevToU16 {
		return fmt.Errorf("%w: overlapping or unsorted span [%d,%d) after %d", ErrInvalidDelta, c.From, c.To, prevToU16)
	}
	if !utf8.ValidString(c.Insert) {
		return fmt.Errorf("%w: insert text is not valid UTF-8", ErrInvalidDelta)
	}
	if strings.ContainsRune(c.Insert, '\r') {
		return fmt.Errorf("%w: insert text must use normalized LF newlines", ErrInvalidDelta)
	}
	return nil
}

// MapUTF16Interval maps a non-empty UTF-16 interval [start, end) through one
// step's pre-step changes. It reports touched=true if any change deletes,
// replaces, or inserts strictly inside [start, end).
func MapUTF16Interval(start, end int, changes []SpanChange) (int, int, bool) {
	shift := 0
	for _, c := range changes {
		delta := UTF16Len(c.Insert) - (c.To - c.From)
		switch {
		case c.To <= start:
			shift += delta
		case c.From >= end:
			// Change is strictly after [start, end); no shift.
		default:
			return 0, 0, true
		}
	}
	return start + shift, end + shift, false
}

// ComputeMinimalDelta computes a single UTF-16 SpanChange turning oldDoc into newDoc.
func ComputeMinimalDelta(oldDoc, newDoc string) []SpanChange {
	if oldDoc == newDoc {
		return []SpanChange{}
	}
	prefix := commonRunePrefixBytes(oldDoc, newDoc)
	suffix := commonRuneSuffixBytes(oldDoc[prefix:], newDoc[prefix:])
	oldEnd := len(oldDoc) - suffix
	newEnd := len(newDoc) - suffix
	fromU16 := UTF16Len(oldDoc[:prefix])
	toU16 := fromU16 + UTF16Len(oldDoc[prefix:oldEnd])
	return []SpanChange{{
		From:   fromU16,
		To:     toU16,
		Insert: newDoc[prefix:newEnd],
	}}
}

func commonRunePrefixBytes(a, b string) int {
	i := 0
	for i < len(a) && i < len(b) {
		ra, sa := utf8.DecodeRuneInString(a[i:])
		rb, sb := utf8.DecodeRuneInString(b[i:])
		if ra != rb || sa != sb {
			break
		}
		i += sa
	}
	return i
}

func commonRuneSuffixBytes(a, b string) int {
	ai, bi := len(a), len(b)
	for ai > 0 && bi > 0 {
		ra, sa := utf8.DecodeLastRuneInString(a[:ai])
		rb, sb := utf8.DecodeLastRuneInString(b[:bi])
		if ra != rb || sa != sb {
			break
		}
		ai -= sa
		bi -= sb
	}
	return len(a) - ai
}

func (s *sqliteStore) SubmitDraftDelta(ctx context.Context, req SubmitDeltaRequest) (DraftMutationResult, error) {
	if strings.TrimSpace(req.DraftID) == "" {
		return DraftMutationResult{}, ErrNotFound
	}
	now := normalizeTime(req.Now)
	reqHash, err := hashCanonicalRequest(struct {
		Kind        string       `json:"kind"`
		ExpectedRev uint64       `json:"expected_rev"`
		Changes     []SpanChange `json:"changes"`
		Summary     string       `json:"summary"`
	}{
		Kind:        "delta",
		ExpectedRev: req.ExpectedRev,
		Changes:     req.Changes,
		Summary:     req.Summary,
	})
	if err != nil {
		return DraftMutationResult{}, err
	}

	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: begin submit draft delta: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	draft, err := s.loadDraftByIDTx(ctx, tx, req.DraftID, true)
	if err != nil {
		return DraftMutationResult{}, err
	}
	if replayed, ok, err := s.lookupIdempotencyReceiptTx(ctx, tx, req.DraftID, req.OperationID, reqHash, now); err != nil {
		return DraftMutationResult{}, err
	} else if ok {
		return replayed, nil
	}
	if req.ExpectedRev != draft.DraftRev {
		return DraftMutationResult{}, s.staleDeltaRevisionErrorTx(ctx, tx, draft, req.ExpectedRev)
	}

	currentDoc := NormalizeNewlines(draft.ContentMarkdown)
	nextDoc, inverseChanges, err := applyUTF16ChangesWithInverse(currentDoc, req.Changes)
	if err != nil {
		return DraftMutationResult{}, err
	}

	summary := draft.Summary
	if req.Summary != "" {
		summary = req.Summary
	}
	result, err := s.commitDraftMutationTx(ctx, tx, draft, nextDoc, summary, req.Changes, inverseChanges, req.EditorPrincipal, req.DelegationID, req.OperationID, reqHash, now, req.PokaYokeOpts)
	if err != nil {
		return DraftMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: commit submit draft delta: %w", err)
	}
	return result, nil
}

func (s *sqliteStore) staleDeltaRevisionErrorTx(ctx context.Context, tx *sql.Tx, draft UserDraft, expectedRev uint64) error {
	if expectedRev > draft.DraftRev {
		return &StaleDraftRevisionError{CurrentRev: draft.DraftRev}
	}
	stored, err := s.loadContiguousDeltasTx(ctx, tx, draft.DraftID, expectedRev, draft.DraftRev)
	if err != nil {
		return err
	}
	missing := make([]DraftDelta, len(stored))
	for i, item := range stored {
		missing[i] = item.Delta
	}
	return &StaleDraftRevisionError{CurrentRev: draft.DraftRev, MissingDeltas: missing}
}

func (s *sqliteStore) ListDraftDeltas(ctx context.Context, draftID string, afterRev uint64) ([]DraftDelta, UserDraft, error) {
	if strings.TrimSpace(draftID) == "" {
		return nil, UserDraft{}, ErrNotFound
	}
	var txOpts *sql.TxOptions
	if s.dialect == pgutil.DialectPostgres {
		txOpts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := s.db.BeginTx(ctx, txOpts)
	if err != nil {
		return nil, UserDraft{}, fmt.Errorf("collab: begin list draft deltas: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	draft, err := s.loadDraftByIDTx(ctx, tx, draftID, false)
	if err != nil {
		return nil, UserDraft{}, err
	}
	if afterRev > draft.DraftRev {
		return nil, draft, &StaleDraftRevisionError{CurrentRev: draft.DraftRev}
	}
	if afterRev == draft.DraftRev {
		return []DraftDelta{}, draft, nil
	}
	stored, err := s.loadContiguousDeltasTx(ctx, tx, draftID, afterRev, draft.DraftRev)
	if err != nil {
		return nil, draft, err
	}
	deltas := make([]DraftDelta, len(stored))
	for i, item := range stored {
		deltas[i] = item.Delta
	}
	return deltas, draft, nil
}

func (s *sqliteStore) GetDraftReceipt(ctx context.Context, draftID, operationID string, now time.Time) (DraftIdempotencyReceipt, error) {
	if strings.TrimSpace(draftID) == "" || strings.TrimSpace(operationID) == "" {
		return DraftIdempotencyReceipt{}, ErrNotFound
	}
	var r DraftIdempotencyReceipt
	var revRaw int64
	var createdRaw, expiresRaw string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT draft_id, operation_id, request_hash, result_rev, response_json, created_at, expires_at
		FROM draft_idempotency_receipts WHERE draft_id = ? AND operation_id = ?`),
		draftID, operationID,
	).Scan(&r.DraftID, &r.OperationID, &r.RequestHash, &revRaw, &r.ResponseJSON, &createdRaw, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return DraftIdempotencyReceipt{}, ErrNotFound
	}
	if err != nil {
		return DraftIdempotencyReceipt{}, fmt.Errorf("collab: get draft receipt: %w", err)
	}
	rev, err := versionFromInt64(revRaw)
	if err != nil {
		return DraftIdempotencyReceipt{}, err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return DraftIdempotencyReceipt{}, err
	}
	expires, err := parseTime(expiresRaw)
	if err != nil {
		return DraftIdempotencyReceipt{}, err
	}
	if !expires.After(normalizeTime(now)) {
		return DraftIdempotencyReceipt{}, ErrNotFound
	}
	r.ResultRev, r.CreatedAt, r.ExpiresAt = rev, created, expires
	return r, nil
}

func (s *sqliteStore) PutUserDraftCAS(ctx context.Context, req PutDraftCASRequest) (DraftMutationResult, error) {
	now := normalizeTime(req.Now)
	content := NormalizeNewlines(req.ContentMarkdown)
	reqHash, err := hashCanonicalRequest(struct {
		Kind        string `json:"kind"`
		ExpectedRev uint64 `json:"expected_rev"`
		Content     string `json:"content"`
		Summary     string `json:"summary"`
	}{
		Kind:        "put_cas",
		ExpectedRev: req.ExpectedRev,
		Content:     content,
		Summary:     req.Summary,
	})
	if err != nil {
		return DraftMutationResult{}, err
	}

	result, retryCreate, err := s.putUserDraftCASAttempt(ctx, req, content, reqHash, now)
	if err != nil && retryCreate {
		result, retryCreate, err = s.putUserDraftCASAttempt(ctx, req, content, reqHash, now)
		if err != nil && retryCreate {
			return DraftMutationResult{}, &StaleDraftRevisionError{CurrentRev: 1}
		}
	}
	if err != nil {
		return DraftMutationResult{}, err
	}
	return result, nil
}

func (s *sqliteStore) putUserDraftCASAttempt(
	ctx context.Context,
	req PutDraftCASRequest,
	content string,
	reqHash string,
	now time.Time,
) (DraftMutationResult, bool, error) {
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return DraftMutationResult{}, false, fmt.Errorf("collab: begin put draft cas: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, retryCreate, err := s.putUserDraftCASTx(ctx, tx, req, content, reqHash, now)
	if err != nil {
		return DraftMutationResult{}, retryCreate, err
	}
	if err := tx.Commit(); err != nil {
		return DraftMutationResult{}, false, fmt.Errorf("collab: commit put draft cas: %w", err)
	}
	return result, false, nil
}

func (s *sqliteStore) putUserDraftCASTx(
	ctx context.Context,
	tx *sql.Tx,
	req PutDraftCASRequest,
	content string,
	reqHash string,
	now time.Time,
) (DraftMutationResult, bool, error) {
	existing, found, err := s.loadDraftForCASTx(ctx, tx, req)
	if err != nil {
		return DraftMutationResult{}, false, err
	}
	if found && req.OperationID != "" {
		if replayed, ok, err := s.lookupIdempotencyReceiptTx(ctx, tx, existing.DraftID, req.OperationID, reqHash, now); err != nil {
			return DraftMutationResult{}, false, err
		} else if ok {
			return replayed, false, nil
		}
	}
	if !found {
		if req.ExpectedRev != 0 {
			return DraftMutationResult{}, false, &StaleDraftRevisionError{CurrentRev: 0}
		}
		created, err := s.insertNewUserDraftTx(ctx, tx, UserDraft{
			OwnerUserID:         req.OwnerUserID,
			EntityID:            req.EntityID,
			ContentMarkdown:     content,
			Summary:             req.Summary,
			LastEditorPrincipal: req.EditorPrincipal,
			DelegationID:        req.DelegationID,
			UpdatedAt:           now,
		})
		if err != nil {
			retryCreate := s.dialect == pgutil.DialectPostgres && errors.Is(err, ErrStaleDraftRevision)
			return DraftMutationResult{}, retryCreate, err
		}
		res := buildDraftMutationResult(created, nil, req.PokaYokeOpts)
		if req.OperationID != "" {
			if err := s.saveIdempotencyReceiptTx(ctx, tx, created.DraftID, req.OperationID, reqHash, res, now); err != nil {
				return DraftMutationResult{}, false, err
			}
		}
		return res, false, nil
	}
	if req.ExpectedRev != existing.DraftRev {
		return DraftMutationResult{}, false, &StaleDraftRevisionError{CurrentRev: existing.DraftRev}
	}
	oldDoc := NormalizeNewlines(existing.ContentMarkdown)
	changes := ComputeMinimalDelta(oldDoc, content)
	_, inverseChanges, err := applyUTF16ChangesWithInverse(oldDoc, changes)
	if err != nil {
		return DraftMutationResult{}, false, err
	}
	result, err := s.commitDraftMutationTx(ctx, tx, existing, content, req.Summary, changes, inverseChanges, req.EditorPrincipal, req.DelegationID, req.OperationID, reqHash, now, req.PokaYokeOpts)
	return result, false, err
}

func (s *sqliteStore) loadDraftForCASTx(ctx context.Context, tx *sql.Tx, req PutDraftCASRequest) (UserDraft, bool, error) {
	if strings.TrimSpace(req.DraftID) != "" {
		draft, err := s.loadDraftByIDTx(ctx, tx, req.DraftID, true)
		if err != nil {
			return UserDraft{}, false, err
		}
		if req.OwnerUserID != "" && draft.OwnerUserID != req.OwnerUserID {
			return UserDraft{}, false, ErrNotFound
		}
		return draft, true, nil
	}
	if strings.TrimSpace(req.OwnerUserID) == "" || strings.TrimSpace(req.EntityID) == "" {
		return UserDraft{}, false, errors.New("collab: draft owner_user_id and entity_id are required")
	}
	query := userDraftSelectColumns + ` WHERE owner_user_id = ? AND entity_id = ?`
	if s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	draft, err := scanUserDraft(tx.QueryRowContext(
		ctx,
		s.rebind(query),
		req.OwnerUserID,
		req.EntityID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return UserDraft{}, false, nil
	}
	if err != nil {
		return UserDraft{}, false, fmt.Errorf("collab: load draft for cas: %w", err)
	}
	return draft, true, nil
}

func (s *sqliteStore) DeleteUserDraftCAS(ctx context.Context, ownerUserID, draftID string, expectedRev uint64) error {
	if strings.TrimSpace(draftID) == "" {
		return ErrNotFound
	}
	if expectedRev == 0 {
		return &StaleDraftRevisionError{CurrentRev: 0}
	}
	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return fmt.Errorf("collab: begin delete draft cas: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	draft, err := s.loadDraftByIDTx(ctx, tx, draftID, true)
	if err != nil {
		return err
	}
	if draft.OwnerUserID != ownerUserID {
		return ErrNotFound
	}
	if draft.DraftRev != expectedRev {
		return &StaleDraftRevisionError{CurrentRev: draft.DraftRev}
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM user_drafts WHERE owner_user_id = ? AND draft_id = ? AND draft_rev = ?`), ownerUserID, draftID, expectedRev); err != nil {
		return fmt.Errorf("collab: delete draft cas: %w", err)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_deltas WHERE draft_id = ?`), draftID); err != nil {
		return fmt.Errorf("collab: delete draft deltas cas: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("collab: commit delete draft cas: %w", err)
	}
	return nil
}

func (s *sqliteStore) loadDraftByIDTx(ctx context.Context, tx *sql.Tx, draftID string, forUpdate bool) (UserDraft, error) {
	query := userDraftSelectColumns + ` WHERE draft_id = ?`
	if forUpdate && s.dialect == pgutil.DialectPostgres {
		query += ` FOR UPDATE`
	}
	draft, err := scanUserDraft(tx.QueryRowContext(
		ctx,
		s.rebind(query),
		draftID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return UserDraft{}, ErrNotFound
	}
	if err != nil {
		return UserDraft{}, fmt.Errorf("collab: load draft by id: %w", err)
	}
	return draft, nil
}

func (s *sqliteStore) commitDraftMutationTx(
	ctx context.Context,
	tx *sql.Tx,
	draft UserDraft,
	nextDoc string,
	summary string,
	changes []SpanChange,
	inverseChanges []SpanChange,
	editorPrincipal string,
	delegationID string,
	operationID string,
	reqHash string,
	now time.Time,
	pokaYokeOpts PokaYokeOptions,
) (DraftMutationResult, error) {
	nextRev := draft.DraftRev + 1
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE user_drafts
		SET content_markdown = ?, summary = ?, draft_rev = ?, last_editor_principal = ?, delegation_id = ?, updated_at = ?
		WHERE draft_id = ? AND draft_rev = ?`),
		nextDoc, summary, nextRev, editorPrincipal, delegationID, formatTime(now), draft.DraftID, draft.DraftRev,
	)
	if err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: update draft revision: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: check draft update rows: %w", err)
	}
	if affected != 1 {
		return DraftMutationResult{}, ErrStaleDraftRevision
	}
	delta := DraftDelta{
		DraftID:         draft.DraftID,
		Rev:             nextRev,
		BaseRev:         draft.DraftRev,
		Changes:         changes,
		EditorPrincipal: editorPrincipal,
		DelegationID:    delegationID,
		OperationID:     operationID,
		CreatedAt:       now,
	}
	if err := s.insertDraftDeltaTx(ctx, tx, delta, inverseChanges); err != nil {
		return DraftMutationResult{}, err
	}
	updated := draft
	updated.DraftRev = nextRev
	updated.ContentMarkdown = nextDoc
	updated.Summary = summary
	updated.LastEditorPrincipal = editorPrincipal
	updated.DelegationID = delegationID
	updated.UpdatedAt = now
	result := buildDraftMutationResult(updated, &delta, pokaYokeOpts)
	if operationID != "" {
		if err := s.saveIdempotencyReceiptTx(ctx, tx, draft.DraftID, operationID, reqHash, result, now); err != nil {
			return DraftMutationResult{}, err
		}
	}
	return result, nil
}

func (s *sqliteStore) insertDraftDeltaTx(ctx context.Context, tx *sql.Tx, delta DraftDelta, inverseChanges []SpanChange) error {
	changesJSON, err := json.Marshal(delta.Changes)
	if err != nil {
		return fmt.Errorf("collab: marshal draft delta changes: %w", err)
	}
	inverseJSON, err := json.Marshal(inverseChanges)
	if err != nil {
		return fmt.Errorf("collab: marshal draft inverse changes: %w", err)
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO draft_deltas(
			draft_id, rev, base_rev, changes_json, inverse_changes_json, editor_principal, delegation_id, operation_id, created_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		delta.DraftID, delta.Rev, delta.BaseRev, string(changesJSON), string(inverseJSON),
		delta.EditorPrincipal, delta.DelegationID, delta.OperationID, formatTime(delta.CreatedAt),
	)
	if err != nil {
		if pgutil.IsUniqueViolation(err) {
			return ErrStaleDraftRevision
		}
		return fmt.Errorf("collab: insert draft delta: %w", err)
	}
	return s.pruneDraftDeltasTx(ctx, tx, delta.DraftID, delta.Rev)
}

func (s *sqliteStore) pruneDraftDeltasTx(ctx context.Context, tx *sql.Tx, draftID string, latestRev uint64) error {
	if s.deltaRingLimit <= 0 {
		return nil
	}
	limit := uint64(s.deltaRingLimit)
	if latestRev <= limit {
		return nil
	}
	cutoff := latestRev - limit
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_deltas WHERE draft_id = ? AND rev <= ?`), draftID, cutoff); err != nil {
		return fmt.Errorf("collab: prune draft deltas: %w", err)
	}
	return nil
}

func (s *sqliteStore) loadContiguousDeltasTx(ctx context.Context, tx *sql.Tx, draftID string, baseRev, currentRev uint64) ([]storedDraftDelta, error) {
	if baseRev == currentRev {
		return nil, nil
	}
	if baseRev > currentRev {
		return nil, &StaleDraftRevisionError{CurrentRev: currentRev}
	}
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT draft_id, rev, base_rev, changes_json, inverse_changes_json,
		editor_principal, delegation_id, operation_id, created_at
		FROM draft_deltas WHERE draft_id = ? AND rev > ? AND rev <= ? ORDER BY rev ASC`),
		draftID, baseRev, currentRev,
	)
	if err != nil {
		return nil, fmt.Errorf("collab: query draft deltas: %w", err)
	}
	defer func() { _ = rows.Close() }()

	expectedRev := baseRev + 1
	const maxDeltaPrealloc = 4096
	result := make([]storedDraftDelta, 0, min(currentRev-baseRev, maxDeltaPrealloc))
	for rows.Next() {
		item, scanErr := scanStoredDraftDelta(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		if item.Delta.Rev != expectedRev || item.Delta.BaseRev != expectedRev-1 {
			return nil, ErrHistoryPruned
		}
		result = append(result, item)
		expectedRev++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("collab: iterate draft deltas: %w", err)
	}
	if expectedRev != currentRev+1 {
		return nil, ErrHistoryPruned
	}
	return result, nil
}

func scanStoredDraftDelta(row rowScanner) (storedDraftDelta, error) {
	var item storedDraftDelta
	var revRaw, baseRaw int64
	var changesJSON, inverseJSON, createdRaw string
	if err := row.Scan(
		&item.Delta.DraftID, &revRaw, &baseRaw, &changesJSON, &inverseJSON,
		&item.Delta.EditorPrincipal, &item.Delta.DelegationID, &item.Delta.OperationID, &createdRaw,
	); err != nil {
		return storedDraftDelta{}, fmt.Errorf("collab: scan draft delta: %w", err)
	}
	rev, err := versionFromInt64(revRaw)
	if err != nil {
		return storedDraftDelta{}, err
	}
	base, err := versionFromInt64(baseRaw)
	if err != nil {
		return storedDraftDelta{}, err
	}
	created, err := parseTime(createdRaw)
	if err != nil {
		return storedDraftDelta{}, err
	}
	if err := json.Unmarshal([]byte(changesJSON), &item.Delta.Changes); err != nil {
		return storedDraftDelta{}, fmt.Errorf("collab: unmarshal delta changes: %w", err)
	}
	if err := json.Unmarshal([]byte(inverseJSON), &item.InverseChanges); err != nil {
		return storedDraftDelta{}, fmt.Errorf("collab: unmarshal inverse changes: %w", err)
	}
	item.Delta.Rev, item.Delta.BaseRev, item.Delta.CreatedAt = rev, base, created
	return item, nil
}

func reconstructBaseDoc(currentDoc string, deltas []storedDraftDelta) (string, error) {
	doc := currentDoc
	for i := len(deltas) - 1; i >= 0; i-- {
		prev, err := ApplyUTF16Changes(doc, deltas[i].InverseChanges)
		if err != nil {
			return "", fmt.Errorf("collab: reconstruct base doc at rev %d: %w", deltas[i].Delta.BaseRev, err)
		}
		doc = prev
	}
	return doc, nil
}

func (s *sqliteStore) lookupIdempotencyReceiptTx(
	ctx context.Context,
	tx *sql.Tx,
	draftID string,
	operationID string,
	reqHash string,
	now time.Time,
) (DraftMutationResult, bool, error) {
	if strings.TrimSpace(operationID) == "" {
		return DraftMutationResult{}, false, nil
	}
	var storedHash, responseJSON, expiresRaw string
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT request_hash, response_json, expires_at
		FROM draft_idempotency_receipts WHERE draft_id = ? AND operation_id = ?`),
		draftID, operationID,
	).Scan(&storedHash, &responseJSON, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return DraftMutationResult{}, false, nil
	}
	if err != nil {
		return DraftMutationResult{}, false, fmt.Errorf("collab: lookup idempotency receipt: %w", err)
	}
	expires, err := parseTime(expiresRaw)
	if err != nil {
		return DraftMutationResult{}, false, err
	}
	if !expires.After(now) {
		if _, delErr := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_idempotency_receipts WHERE draft_id = ? AND operation_id = ?`), draftID, operationID); delErr != nil {
			return DraftMutationResult{}, false, fmt.Errorf("collab: delete expired receipt: %w", delErr)
		}
		return DraftMutationResult{}, false, nil
	}
	if storedHash != reqHash {
		return DraftMutationResult{}, false, ErrIdempotencyConflict
	}
	var result DraftMutationResult
	if err := json.Unmarshal([]byte(responseJSON), &result); err != nil {
		return DraftMutationResult{}, false, fmt.Errorf("collab: unmarshal idempotency receipt: %w", err)
	}
	result.IdempotentReplay = true
	return result, true, nil
}

func (s *sqliteStore) saveIdempotencyReceiptTx(
	ctx context.Context,
	tx *sql.Tx,
	draftID string,
	operationID string,
	reqHash string,
	result DraftMutationResult,
	now time.Time,
) error {
	payload, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("collab: marshal idempotency receipt: %w", err)
	}
	expiresAt := now.Add(s.receiptTTL)
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO draft_idempotency_receipts(
			draft_id, operation_id, request_hash, result_rev, response_json, created_at, expires_at
		) VALUES(?, ?, ?, ?, ?, ?, ?)`),
		draftID, operationID, reqHash, result.Draft.DraftRev, string(payload), formatTime(now), formatTime(expiresAt),
	)
	if err != nil {
		if pgutil.IsUniqueViolation(err) {
			return ErrIdempotencyConflict
		}
		return fmt.Errorf("collab: insert idempotency receipt: %w", err)
	}
	cutoff := formatTime(now)
	if s.dialect == pgutil.DialectPostgres {
		if err := s.pruneDraftExpiredReceiptsPostgresTx(ctx, tx, draftID, cutoff); err != nil {
			return err
		}
		if err := s.pruneExcessReceiptsTx(ctx, tx, draftID); err != nil {
			return err
		}
		return s.pruneGlobalExpiredReceiptsPostgresTx(ctx, tx, cutoff)
	}
	if err := s.pruneExpiredReceiptsTx(ctx, tx, cutoff); err != nil {
		return err
	}
	return s.pruneExcessReceiptsTx(ctx, tx, draftID)
}

func (s *sqliteStore) pruneExpiredReceiptsTx(ctx context.Context, tx *sql.Tx, cutoff string) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_idempotency_receipts WHERE expires_at <= ?`), cutoff); err != nil {
		return fmt.Errorf("collab: prune expired receipts: %w", err)
	}
	return nil
}

func (s *sqliteStore) pruneDraftExpiredReceiptsPostgresTx(ctx context.Context, tx *sql.Tx, draftID, cutoff string) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_idempotency_receipts
		WHERE draft_id = ? AND expires_at <= ?`), draftID, cutoff); err != nil {
		return fmt.Errorf("collab: prune draft expired receipts: %w", err)
	}
	return nil
}

func (s *sqliteStore) pruneExcessReceiptsTx(ctx context.Context, tx *sql.Tx, draftID string) error {
	if s.receiptMaxPerDraft <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM draft_idempotency_receipts
		WHERE draft_id = ? AND operation_id NOT IN (
			SELECT operation_id FROM draft_idempotency_receipts
			WHERE draft_id = ? ORDER BY created_at DESC, result_rev DESC LIMIT ?
		)`), draftID, draftID, s.receiptMaxPerDraft); err != nil {
		return fmt.Errorf("collab: prune excess receipts: %w", err)
	}
	return nil
}

func (s *sqliteStore) pruneGlobalExpiredReceiptsPostgresTx(ctx context.Context, tx *sql.Tx, cutoff string) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`WITH expired AS (
			SELECT draft_id, operation_id FROM draft_idempotency_receipts
			WHERE expires_at <= ? FOR UPDATE SKIP LOCKED
		)
		DELETE FROM draft_idempotency_receipts AS receipts
		USING expired
		WHERE receipts.draft_id = expired.draft_id AND receipts.operation_id = expired.operation_id`), cutoff); err != nil {
		return fmt.Errorf("collab: prune expired receipts: %w", err)
	}
	return nil
}

func buildDraftMutationResult(draft UserDraft, delta *DraftDelta, opts PokaYokeOptions) DraftMutationResult {
	analysis := AnalyzeWikiMarkdown(draft.ContentMarkdown, opts)
	return DraftMutationResult{
		Draft:          draft,
		Delta:          delta,
		Diagnostics:    analysis.Diagnostics,
		Publishable:    analysis.Publishable,
		StateMachine:   analysis.StateMachine,
		SemanticDigest: analysis.SemanticDigest,
		Outline:        ExtractPrimitiveOutline(draft.ContentMarkdown),
	}
}

func hashCanonicalRequest(payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("collab: marshal request for hash: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
