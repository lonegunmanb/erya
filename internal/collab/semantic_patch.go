package collab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// PatchOpKind enumerates supported atomic semantic patch operations.
// upsert_primitive is intentionally unsupported in v1.
type PatchOpKind string

const (
	PatchOpCreatePrimitive  PatchOpKind = "create_primitive"
	PatchOpReplacePrimitive PatchOpKind = "replace_primitive"
	PatchOpDeletePrimitive  PatchOpKind = "delete_primitive"
	PatchOpReplaceHunk      PatchOpKind = "replace_hunk"
)

// PrimitiveTarget identifies a Markdown primitive by AST kind and semantic ID
// without injecting any hidden UUIDs into the Markdown document.
type PrimitiveTarget struct {
	Kind PrimitiveKind `json:"kind"`
	ID   string        `json:"id"`
}

// PrimitiveOutlineEntry describes a parsed primitive's identity, UTF-16 span,
// and content fingerprint for agent addressing and conflict detection.
type PrimitiveOutlineEntry struct {
	Kind        PrimitiveKind `json:"kind"`
	ID          string        `json:"id"`
	Fingerprint string        `json:"fingerprint"`
	StartUTF16  int           `json:"start_utf16"`
	EndUTF16    int           `json:"end_utf16"`
	Line        int           `json:"line"`
	Col         int           `json:"col"`
	Raw         string        `json:"raw,omitempty"`
}

// PatchOperation is one operation in an atomic semantic patch batch.
type PatchOperation struct {
	Op                  PatchOpKind      `json:"op"`
	Target              *PrimitiveTarget `json:"target,omitempty"`
	ExpectedFingerprint string           `json:"expected_fingerprint,omitempty"`
	AnchorAfter         *PrimitiveTarget `json:"anchor_after,omitempty"`
	AnchorFingerprint   string           `json:"anchor_fingerprint,omitempty"`
	NewMarkdown         string           `json:"new_markdown,omitempty"`
	OldText             string           `json:"old_text,omitempty"`
	NewText             string           `json:"new_text,omitempty"`
}

// SemanticPatchRequest applies a batch of semantic operations against a single
// draft snapshot with four-condition gating and operation_id idempotency.
type SemanticPatchRequest struct {
	DraftID         string
	BaseRev         uint64
	OperationID     string
	Operations      []PatchOperation
	Summary         string
	EditorPrincipal string
	DelegationID    string
	Now             time.Time
	PokaYokeOpts    PokaYokeOptions
}

// PatchConflictError carries a structured conflict code alongside its sentinel error.
type PatchConflictError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	CurrentRev uint64 `json:"current_rev,omitempty"`
	Err        error  `json:"-"`
}

func (e *PatchConflictError) Error() string {
	return fmt.Sprintf("collab: %s: %s", e.Code, e.Message)
}

func (e *PatchConflictError) Unwrap() error {
	return e.Err
}

// PrimitiveFingerprint computes the canonical SHA-256 content fingerprint of a
// raw primitive token slice.
func PrimitiveFingerprint(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PrimitiveID derives the semantic identifier of a parsed primitive directly
// from its AST fields (zero hidden UUIDs in Markdown).
func PrimitiveID(p ParsedPrimitive) string {
	switch p.Kind {
	case PrimitiveState, PrimitiveTransition, PrimitiveRole, PrimitiveProp:
		return p.Predicate
	case PrimitiveTypeMeta, PrimitiveProcessMeta, PrimitiveProcessBind, PrimitiveEntity:
		return p.EntityID
	case PrimitiveObservation:
		return p.ObservationID
	case PrimitiveClaim:
		if p.ClaimID != "" {
			return p.ClaimID
		}
		return p.Predicate
	case PrimitiveRelation:
		if p.LinkID != "" {
			return p.LinkID
		}
		if p.ClaimID != "" {
			return p.ClaimID
		}
		return p.Predicate + string(p.Direction) + p.EntityID
	default:
		return ""
	}
}

// ExtractPrimitiveOutline parses markdown and returns all active primitives
// with their UTF-16 spans and SHA-256 fingerprints.
func ExtractPrimitiveOutline(markdown string) []PrimitiveOutlineEntry {
	parsed, _ := scanPrimitivesForPatch(markdown)
	outline := make([]PrimitiveOutlineEntry, 0, len(parsed))
	for _, p := range parsed {
		startU16 := utf16Offset(markdown, p.Start)
		endU16 := utf16Offset(markdown, p.End)
		raw := markdown[p.Start:p.End]
		outline = append(outline, PrimitiveOutlineEntry{
			Kind:        p.Kind,
			ID:          PrimitiveID(p),
			Fingerprint: PrimitiveFingerprint(raw),
			StartUTF16:  startU16,
			EndUTF16:    endU16,
			Line:        p.Line,
			Col:         p.Col,
			Raw:         raw,
		})
	}
	return outline
}

// scanPrimitivesForPatch performs a complete Markdown primitive scan across all
// active (non-code-fence, non-inline-code) blocks, recovering past syntax errors
// so downstream valid primitives are still indexed for uniqueness and protected
// boundary enforcement.
func scanPrimitivesForPatch(markdown string) ([]ParsedPrimitive, []scannerDiagnostic) {
	layout := analyzeMarkdown(markdown)
	lineStarts := computeLineStarts(markdown)
	var prims []ParsedPrimitive
	var diags []scannerDiagnostic
	for _, block := range layout.blocks {
		for i := block.start; i < block.end; {
			switch {
			case markdown[i] == '\\':
				i = skipEscape(markdown, i, block.end)
			case markdown[i] == '`':
				i = skipInlineCode(markdown, i, block.end)
			case markdown[i] == '[' && i+1 < block.end && markdown[i+1] == '[':
				prim, msg, next, ok := parsePrimitiveAt(markdown, i, block.end, nil, lineStarts, false)
				if ok {
					prims = append(prims, prim)
					i = next
					continue
				}
				line, col := lineCol(markdown, lineStarts, i)
				diags = append(diags, scannerDiagnostic{
					pos: i, line: line, col: col, message: msg,
				})
				i += 2
			default:
				i++
			}
		}
	}
	return prims, diags
}

type patchSnapshot struct {
	baseDoc      string
	currentDoc   string
	currentRev   uint64
	deltas       []storedDraftDelta
	basePrims    []ParsedPrimitive
	currentPrims []ParsedPrimitive
}

func hashSemanticPatchRequest(req SemanticPatchRequest) (string, error) {
	return hashCanonicalRequest(struct {
		Kind       string           `json:"kind"`
		BaseRev    uint64           `json:"base_rev"`
		Operations []PatchOperation `json:"operations"`
		Summary    string           `json:"summary"`
	}{
		Kind:       "semantic_patch",
		BaseRev:    req.BaseRev,
		Operations: req.Operations,
		Summary:    req.Summary,
	})
}

func (s *sqliteStore) ApplySemanticPatch(ctx context.Context, req SemanticPatchRequest) (DraftMutationResult, error) {
	if strings.TrimSpace(req.DraftID) == "" {
		return DraftMutationResult{}, ErrNotFound
	}
	if len(req.Operations) == 0 {
		return DraftMutationResult{}, fmt.Errorf("%w: at least one operation is required", ErrInvalidPatchOp)
	}
	now := normalizeTime(req.Now)
	reqHash, err := hashSemanticPatchRequest(req)
	if err != nil {
		return DraftMutationResult{}, err
	}

	tx, err := s.beginWriteTx(ctx)
	if err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: begin semantic patch: %w", err)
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

	// Condition 1: base_rev -> current_rev delta history must be complete and contiguous.
	deltas, err := s.loadContiguousDeltasTx(ctx, tx, draft.DraftID, req.BaseRev, draft.DraftRev)
	if err != nil {
		if errors.Is(err, ErrHistoryPruned) {
			return DraftMutationResult{}, &PatchConflictError{
				Code:       "HISTORY_PRUNED",
				Message:    fmt.Sprintf("delta history from rev %d to %d has been pruned", req.BaseRev, draft.DraftRev),
				CurrentRev: draft.DraftRev,
				Err:        ErrHistoryPruned,
			}
		}
		return DraftMutationResult{}, err
	}

	currentDoc := NormalizeNewlines(draft.ContentMarkdown)
	baseDoc, err := reconstructBaseDoc(currentDoc, deltas)
	if err != nil {
		return DraftMutationResult{}, err
	}
	changes, createdChecks, err := planSemanticPatchBatch(baseDoc, currentDoc, draft.DraftRev, deltas, req.Operations)
	if err != nil {
		return DraftMutationResult{}, err
	}
	nextDoc, inverseChanges, err := applyUTF16ChangesWithInverse(currentDoc, changes)
	if err != nil {
		return DraftMutationResult{}, err
	}
	if err := verifyCreatedPrimitivesActive(nextDoc, createdChecks, draft.DraftRev); err != nil {
		return DraftMutationResult{}, err
	}

	summary := draft.Summary
	if req.Summary != "" {
		summary = req.Summary
	}
	result, err := s.commitDraftMutationTx(ctx, tx, draft, nextDoc, summary, changes, inverseChanges, req.EditorPrincipal, req.DelegationID, req.OperationID, reqHash, now, req.PokaYokeOpts)
	if err != nil {
		return DraftMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DraftMutationResult{}, fmt.Errorf("collab: commit semantic patch: %w", err)
	}
	return result, nil
}

type plannedPatchOp struct {
	change         SpanChange
	isCreate       bool
	anchoredCreate bool
	createdKind    PrimitiveKind
	createdID      string
	createdRaw     string
}

type createdPrimitiveCheck struct {
	startU16 int
	endU16   int
	kind     PrimitiveKind
	id       string
}

func planSemanticPatchBatch(
	baseDoc string,
	currentDoc string,
	currentRev uint64,
	deltas []storedDraftDelta,
	ops []PatchOperation,
) ([]SpanChange, []createdPrimitiveCheck, error) {
	basePrims, _ := scanPrimitivesForPatch(baseDoc)
	currentPrims, _ := scanPrimitivesForPatch(currentDoc)
	snap := &patchSnapshot{
		baseDoc:      baseDoc,
		currentDoc:   currentDoc,
		currentRev:   currentRev,
		deltas:       deltas,
		basePrims:    basePrims,
		currentPrims: currentPrims,
	}

	planned := make([]plannedPatchOp, 0, len(ops))
	for _, op := range ops {
		item, err := planSinglePatchOp(snap, op)
		if err != nil {
			return nil, nil, err
		}
		planned = append(planned, item)
	}
	return coalesceAndCheckChanges(planned, currentRev)
}

func planSinglePatchOp(snap *patchSnapshot, op PatchOperation) (plannedPatchOp, error) {
	switch op.Op {
	case PatchOpReplacePrimitive:
		ch, err := planReplacePrimitive(snap, op)
		return plannedPatchOp{change: ch}, err
	case PatchOpDeletePrimitive:
		ch, err := planDeletePrimitive(snap, op)
		return plannedPatchOp{change: ch}, err
	case PatchOpCreatePrimitive:
		return planCreatePrimitive(snap, op)
	case PatchOpReplaceHunk:
		ch, err := planReplaceHunk(snap, op)
		return plannedPatchOp{change: ch}, err
	default:
		return plannedPatchOp{}, fmt.Errorf("%w: unsupported operation %q", ErrInvalidPatchOp, op.Op)
	}
}

func planReplacePrimitive(snap *patchSnapshot, op PatchOperation) (SpanChange, error) {
	if _, err := validatePrimitiveMarkdown(op.NewMarkdown); err != nil {
		return SpanChange{}, err
	}
	startU16, endU16, err := verifyFourConditionPrimitiveTarget(snap, op.Target, op.ExpectedFingerprint)
	if err != nil {
		return SpanChange{}, err
	}
	return SpanChange{From: startU16, To: endU16, Insert: op.NewMarkdown}, nil
}

func planDeletePrimitive(snap *patchSnapshot, op PatchOperation) (SpanChange, error) {
	startU16, endU16, err := verifyFourConditionPrimitiveTarget(snap, op.Target, op.ExpectedFingerprint)
	if err != nil {
		return SpanChange{}, err
	}
	return SpanChange{From: startU16, To: endU16, Insert: ""}, nil
}

func planCreatePrimitive(snap *patchSnapshot, op PatchOperation) (plannedPatchOp, error) {
	parsed, err := validatePrimitiveMarkdown(op.NewMarkdown)
	if err != nil {
		return plannedPatchOp{}, err
	}
	if op.AnchorAfter != nil {
		_, anchorEndU16, err := verifyFourConditionPrimitiveTarget(snap, op.AnchorAfter, op.AnchorFingerprint)
		if err != nil {
			return plannedPatchOp{}, err
		}
		return plannedPatchOp{
			change:         SpanChange{From: anchorEndU16, To: anchorEndU16, Insert: "\n" + op.NewMarkdown},
			isCreate:       true,
			anchoredCreate: true,
			createdKind:    parsed.Kind,
			createdID:      PrimitiveID(parsed),
			createdRaw:     op.NewMarkdown,
		}, nil
	}
	docEnd := UTF16Len(snap.currentDoc)
	insert := op.NewMarkdown
	if snap.currentDoc != "" && !strings.HasSuffix(snap.currentDoc, "\n") {
		insert = "\n" + insert
	}
	return plannedPatchOp{
		change:      SpanChange{From: docEnd, To: docEnd, Insert: insert},
		isCreate:    true,
		createdKind: parsed.Kind,
		createdID:   PrimitiveID(parsed),
		createdRaw:  op.NewMarkdown,
	}, nil
}

func validatePrimitiveMarkdown(raw string) (ParsedPrimitive, error) {
	if raw == "" {
		return ParsedPrimitive{}, fmt.Errorf("%w: new_markdown is required", ErrInvalidPatchOp)
	}
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, '\r') {
		return ParsedPrimitive{}, fmt.Errorf("%w: new_markdown must be valid UTF-8 with LF newlines", ErrInvalidPatchOp)
	}
	parsed, diags := scanPrimitivesWithPositions(raw, nil, true)
	if len(diags) > 0 || len(parsed) != 1 || parsed[0].Start != 0 || parsed[0].End != len(raw) {
		return ParsedPrimitive{}, fmt.Errorf("%w: new_markdown must be a single valid inline primitive", ErrInvalidPatchOp)
	}
	return parsed[0], nil
}

// verifyFourConditionPrimitiveTarget enforces Conditions 2, 3, and 4 on top of
// Condition 1 (contiguous delta history already verified by the caller).
func verifyFourConditionPrimitiveTarget(
	snap *patchSnapshot,
	target *PrimitiveTarget,
	expectedFingerprint string,
) (int, int, error) {
	if target == nil || target.Kind == "" || strings.TrimSpace(target.ID) == "" {
		return 0, 0, fmt.Errorf("%w: primitive target kind and id are required", ErrInvalidPatchOp)
	}
	if strings.TrimSpace(expectedFingerprint) == "" {
		return 0, 0, fmt.Errorf("%w: expected_fingerprint is required", ErrInvalidPatchOp)
	}

	// Locate target uniquely in base_rev AST.
	baseMatches := findMatchingPrimitives(snap.basePrims, *target)
	if len(baseMatches) == 0 {
		return 0, 0, &PatchConflictError{
			Code:       "TARGET_NOT_FOUND",
			Message:    fmt.Sprintf("primitive %s:%s not found at base revision", target.Kind, target.ID),
			CurrentRev: snap.currentRev,
			Err:        ErrTargetNotFound,
		}
	}
	if len(baseMatches) > 1 {
		return 0, 0, &PatchConflictError{
			Code:       "AMBIGUOUS_PRIMITIVE_TARGET",
			Message:    fmt.Sprintf("primitive %s:%s matched %d definitions at base revision", target.Kind, target.ID, len(baseMatches)),
			CurrentRev: snap.currentRev,
			Err:        ErrAmbiguousPrimitiveTarget,
		}
	}

	// Condition 3 (base check): fingerprint must match expected_fingerprint.
	basePrim := baseMatches[0]
	if PrimitiveFingerprint(snap.baseDoc[basePrim.Start:basePrim.End]) != expectedFingerprint {
		return 0, 0, &PatchConflictError{
			Code:       "FINGERPRINT_MISMATCH",
			Message:    fmt.Sprintf("primitive %s:%s fingerprint does not match expected_fingerprint", target.Kind, target.ID),
			CurrentRev: snap.currentRev,
			Err:        ErrFingerprintMismatch,
		}
	}

	// Condition 2: map [start, end) through every delta; reject if touched (Lost Update / ABA).
	curU16Start := utf16Offset(snap.baseDoc, basePrim.Start)
	curU16End := utf16Offset(snap.baseDoc, basePrim.End)
	for _, d := range snap.deltas {
		nextStart, nextEnd, touched := MapUTF16Interval(curU16Start, curU16End, d.Delta.Changes)
		if touched {
			return 0, 0, &PatchConflictError{
				Code:       "TARGET_TOUCHED",
				Message:    fmt.Sprintf("primitive %s:%s was touched at revision %d", target.Kind, target.ID, d.Delta.Rev),
				CurrentRev: snap.currentRev,
				Err:        ErrTargetTouched,
			}
		}
		curU16Start, curU16End = nextStart, nextEnd
	}

	return verifyCurrentPrimitiveScope(snap, *target, expectedFingerprint, curU16Start, curU16End)
}

func verifyCurrentPrimitiveScope(
	snap *patchSnapshot,
	target PrimitiveTarget,
	expectedFingerprint string,
	curU16Start int,
	curU16End int,
) (int, int, error) {
	curByteStart, err := UTF16OffsetToUTF8(snap.currentDoc, curU16Start)
	if err != nil {
		return 0, 0, &PatchConflictError{
			Code:       "SCOPE_CHANGED",
			Message:    fmt.Sprintf("mapped start offset invalid in current document: %v", err),
			CurrentRev: snap.currentRev,
			Err:        ErrScopeChanged,
		}
	}
	curByteEnd, err := UTF16OffsetToUTF8(snap.currentDoc, curU16End)
	if err != nil {
		return 0, 0, &PatchConflictError{
			Code:       "SCOPE_CHANGED",
			Message:    fmt.Sprintf("mapped end offset invalid in current document: %v", err),
			CurrentRev: snap.currentRev,
			Err:        ErrScopeChanged,
		}
	}

	// Condition 3 (current defense-in-depth): mapped bytes must still match fingerprint.
	if PrimitiveFingerprint(snap.currentDoc[curByteStart:curByteEnd]) != expectedFingerprint {
		return 0, 0, &PatchConflictError{
			Code:       "FINGERPRINT_MISMATCH",
			Message:    fmt.Sprintf("primitive %s:%s content changed at current revision", target.Kind, target.ID),
			CurrentRev: snap.currentRev,
			Err:        ErrFingerprintMismatch,
		}
	}

	// Condition 4: target must remain unique, valid, and at the exact mapped AST span
	// (rejects code-fence / inline-code wrapping and duplicate definitions).
	currentMatches := findMatchingPrimitives(snap.currentPrims, target)
	if len(currentMatches) > 1 {
		return 0, 0, &PatchConflictError{
			Code:       "AMBIGUOUS_PRIMITIVE_TARGET",
			Message:    fmt.Sprintf("primitive %s:%s has %d definitions in current document", target.Kind, target.ID, len(currentMatches)),
			CurrentRev: snap.currentRev,
			Err:        ErrAmbiguousPrimitiveTarget,
		}
	}
	if len(currentMatches) == 0 || currentMatches[0].Start != curByteStart || currentMatches[0].End != curByteEnd {
		return 0, 0, &PatchConflictError{
			Code:       "SCOPE_CHANGED",
			Message:    fmt.Sprintf("primitive %s:%s is no longer a valid active primitive at its mapped span", target.Kind, target.ID),
			CurrentRev: snap.currentRev,
			Err:        ErrScopeChanged,
		}
	}
	return curU16Start, curU16End, nil
}

func findMatchingPrimitives(prims []ParsedPrimitive, target PrimitiveTarget) []ParsedPrimitive {
	var matches []ParsedPrimitive
	for _, p := range prims {
		if p.Kind == target.Kind && PrimitiveID(p) == target.ID {
			matches = append(matches, p)
		}
	}
	return matches
}

func planReplaceHunk(snap *patchSnapshot, op PatchOperation) (SpanChange, error) {
	if op.OldText == "" {
		return SpanChange{}, fmt.Errorf("%w: replace_hunk old_text must not be empty", ErrInvalidPatchOp)
	}
	if !utf8.ValidString(op.OldText) || !utf8.ValidString(op.NewText) ||
		strings.ContainsRune(op.OldText, '\r') || strings.ContainsRune(op.NewText, '\r') {
		return SpanChange{}, fmt.Errorf("%w: replace_hunk text must be valid UTF-8 with LF newlines", ErrInvalidPatchOp)
	}

	curMatches := findAllOccurrences(snap.currentDoc, op.OldText)
	if len(curMatches) == 0 {
		return SpanChange{}, &PatchConflictError{
			Code:       "TARGET_NOT_FOUND",
			Message:    "replace_hunk old_text not found in current document",
			CurrentRev: snap.currentRev,
			Err:        ErrTargetNotFound,
		}
	}
	if len(curMatches) > 1 {
		return SpanChange{}, &PatchConflictError{
			Code:       "AMBIGUOUS_HUNK_MATCH",
			Message:    fmt.Sprintf("replace_hunk old_text matched %d locations", len(curMatches)),
			CurrentRev: snap.currentRev,
			Err:        ErrAmbiguousHunkMatch,
		}
	}
	curStartByte := curMatches[0]
	curEndByte := curStartByte + len(op.OldText)
	curStartU16 := utf16Offset(snap.currentDoc, curStartByte)
	curEndU16 := utf16Offset(snap.currentDoc, curEndByte)

	if len(snap.deltas) > 0 {
		if err := verifyHunkUntouched(snap, op.OldText, curStartU16, curEndU16); err != nil {
			return SpanChange{}, err
		}
	}
	if err := verifyNoPartialPrimitiveCrossing(snap.currentPrims, curStartByte, curEndByte, snap.currentRev); err != nil {
		return SpanChange{}, err
	}
	return SpanChange{From: curStartU16, To: curEndU16, Insert: op.NewText}, nil
}

func verifyHunkUntouched(snap *patchSnapshot, oldText string, curStartU16, curEndU16 int) error {
	baseMatches := findAllOccurrences(snap.baseDoc, oldText)
	if len(baseMatches) == 0 {
		return &PatchConflictError{
			Code:       "TARGET_TOUCHED",
			Message:    "replace_hunk old_text was introduced or modified after base revision",
			CurrentRev: snap.currentRev,
			Err:        ErrTargetTouched,
		}
	}
	if len(baseMatches) > 1 {
		return &PatchConflictError{
			Code:       "AMBIGUOUS_HUNK_MATCH",
			Message:    fmt.Sprintf("replace_hunk old_text matched %d locations at base revision", len(baseMatches)),
			CurrentRev: snap.currentRev,
			Err:        ErrAmbiguousHunkMatch,
		}
	}
	mappedStart := utf16Offset(snap.baseDoc, baseMatches[0])
	mappedEnd := utf16Offset(snap.baseDoc, baseMatches[0]+len(oldText))
	for _, d := range snap.deltas {
		nextStart, nextEnd, touched := MapUTF16Interval(mappedStart, mappedEnd, d.Delta.Changes)
		if touched {
			return &PatchConflictError{
				Code:       "TARGET_TOUCHED",
				Message:    fmt.Sprintf("replace_hunk interval was touched at revision %d", d.Delta.Rev),
				CurrentRev: snap.currentRev,
				Err:        ErrTargetTouched,
			}
		}
		mappedStart, mappedEnd = nextStart, nextEnd
	}
	if mappedStart != curStartU16 || mappedEnd != curEndU16 {
		return &PatchConflictError{
			Code:       "TARGET_TOUCHED",
			Message:    "replace_hunk mapped span diverged from current document match",
			CurrentRev: snap.currentRev,
			Err:        ErrTargetTouched,
		}
	}
	return nil
}

func verifyNoPartialPrimitiveCrossing(prims []ParsedPrimitive, hunkStart, hunkEnd int, currentRev uint64) error {
	for _, p := range prims {
		overlaps := hunkStart < p.End && hunkEnd > p.Start
		fullyContains := hunkStart <= p.Start && hunkEnd >= p.End
		if overlaps && !fullyContains {
			return &PatchConflictError{
				Code:       "PROTECTED_PRIMITIVE_BOUNDARY",
				Message:    fmt.Sprintf("replace_hunk partially crosses protected primitive %s:%s", p.Kind, PrimitiveID(p)),
				CurrentRev: currentRev,
				Err:        ErrProtectedPrimitiveBoundary,
			}
		}
	}
	return nil
}

func findAllOccurrences(doc, substr string) []int {
	if substr == "" {
		return nil
	}
	var positions []int
	offset := 0
	for offset <= len(doc) {
		idx := strings.Index(doc[offset:], substr)
		if idx < 0 {
			break
		}
		pos := offset + idx
		positions = append(positions, pos)
		offset = pos + 1
	}
	return positions
}

func coalesceAndCheckChanges(planned []plannedPatchOp, currentRev uint64) ([]SpanChange, []createdPrimitiveCheck, error) {
	ordered := make([]plannedPatchOp, len(planned))
	copy(ordered, planned)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].change.From != ordered[j].change.From {
			return ordered[i].change.From < ordered[j].change.From
		}
		return ordered[i].change.To < ordered[j].change.To
	})

	type coalescedEntry struct {
		change  SpanChange
		creates []createdPrimitiveCheck // offsets relative to start of change.Insert
	}
	entries := make([]coalescedEntry, 0, len(ordered))
	for _, item := range ordered {
		if len(entries) > 0 {
			prev := &entries[len(entries)-1]
			if item.isCreate && prev.change.From == prev.change.To && prev.change.From == item.change.From && len(prev.creates) > 0 {
				sep := ""
				if prev.change.Insert != "" && !strings.HasSuffix(prev.change.Insert, "\n") {
					sep = "\n"
				}
				startInInsert := UTF16Len(prev.change.Insert) + UTF16Len(sep)
				rawLen := UTF16Len(item.createdRaw)
				prev.change.Insert += sep + item.createdRaw
				prev.creates = append(prev.creates, createdPrimitiveCheck{
					startU16: startInInsert,
					endU16:   startInInsert + rawLen,
					kind:     item.createdKind,
					id:       item.createdID,
				})
				continue
			}
			if item.change.From < prev.change.To || (prev.change.From == item.change.From && prev.change.To == item.change.To) {
				return nil, nil, &PatchConflictError{
					Code:       "OVERLAPPING_PATCH_OPS",
					Message:    fmt.Sprintf("batch operations overlap at UTF-16 offset %d", item.change.From),
					CurrentRev: currentRev,
					Err:        ErrOverlappingPatchOps,
				}
			}
		}
		entry := coalescedEntry{change: item.change}
		if item.isCreate {
			prefixLen := UTF16Len(item.change.Insert) - UTF16Len(item.createdRaw)
			entry.creates = []createdPrimitiveCheck{{
				startU16: prefixLen,
				endU16:   prefixLen + UTF16Len(item.createdRaw),
				kind:     item.createdKind,
				id:       item.createdID,
			}}
		}
		entries = append(entries, entry)
	}

	changes := make([]SpanChange, 0, len(entries))
	var checks []createdPrimitiveCheck
	shift := 0
	for _, entry := range entries {
		nextStart := entry.change.From + shift
		for _, c := range entry.creates {
			checks = append(checks, createdPrimitiveCheck{
				startU16: nextStart + c.startU16,
				endU16:   nextStart + c.endU16,
				kind:     c.kind,
				id:       c.id,
			})
		}
		changes = append(changes, entry.change)
		shift += UTF16Len(entry.change.Insert) - (entry.change.To - entry.change.From)
	}
	return changes, checks, nil
}

func verifyCreatedPrimitivesActive(nextDoc string, checks []createdPrimitiveCheck, currentRev uint64) error {
	if len(checks) == 0 {
		return nil
	}
	nextPrims, _ := scanPrimitivesForPatch(nextDoc)
	for _, check := range checks {
		startByte, err := UTF16OffsetToUTF8(nextDoc, check.startU16)
		if err != nil {
			return &PatchConflictError{
				Code:       "SCOPE_CHANGED",
				Message:    fmt.Sprintf("created primitive %s:%s start offset invalid: %v", check.kind, check.id, err),
				CurrentRev: currentRev,
				Err:        ErrScopeChanged,
			}
		}
		endByte, err := UTF16OffsetToUTF8(nextDoc, check.endU16)
		if err != nil {
			return &PatchConflictError{
				Code:       "SCOPE_CHANGED",
				Message:    fmt.Sprintf("created primitive %s:%s end offset invalid: %v", check.kind, check.id, err),
				CurrentRev: currentRev,
				Err:        ErrScopeChanged,
			}
		}
		found := false
		for _, p := range nextPrims {
			if p.Start == startByte && p.End == endByte && p.Kind == check.kind && PrimitiveID(p) == check.id {
				found = true
				break
			}
		}
		if !found {
			return &PatchConflictError{
				Code:       "SCOPE_CHANGED",
				Message:    fmt.Sprintf("created primitive %s:%s is not an active primitive in document scope", check.kind, check.id),
				CurrentRev: currentRev,
				Err:        ErrScopeChanged,
			}
		}
	}
	return nil
}
