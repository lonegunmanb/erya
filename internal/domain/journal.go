package domain

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type GapReason string

const (
	GapNone           GapReason = ""
	GapEpochMismatch  GapReason = "EPOCH_MISMATCH"
	GapCursorEvicted  GapReason = "CURSOR_EVICTED"
	GapCursorInFuture GapReason = "CURSOR_IN_FUTURE"
)

const (
	DefaultJournalMaxCapacity   = 4096
	MaxJournalPollSpacePrefixes = 64
)

type JournalRecord struct {
	Cursor         uint64         `json:"cursor"`
	JournalEpoch   uint64         `json:"journal_epoch"`
	IdempotencyKey string         `json:"idempotency_key"`
	Event          CognitiveEvent `json:"event"`
}

type JournalState struct {
	JournalEpoch     uint64            `json:"journal_epoch"`
	MaxCapacity      int               `json:"max_capacity"`
	NextCursor       uint64            `json:"next_cursor"`
	OldestCursor     uint64            `json:"oldest_cursor"`
	Records          []JournalRecord   `json:"records,omitempty"`
	SeenMessageFirst map[string]uint64 `json:"seen_message_first,omitempty"`
}

type JournalPollReq struct {
	AfterCursor   uint64      `json:"after_cursor"`
	ExpectedEpoch uint64      `json:"expected_epoch,omitempty"`
	SpacePrefix   string      `json:"space_prefix,omitempty"`
	SpacePrefixes []string    `json:"space_prefixes,omitempty"`
	EventTypes    []EventType `json:"event_types,omitempty"`
	Limit         int         `json:"limit,omitempty"`
}

type JournalPollResp struct {
	JournalEpoch uint64          `json:"journal_epoch"`
	NextCursor   uint64          `json:"next_cursor"`
	HasMore      bool            `json:"has_more"`
	GapDetected  bool            `json:"gap_detected"`
	GapReason    GapReason       `json:"gap_reason,omitempty"`
	Records      []JournalRecord `json:"records"`
}

func NewJournalState(journalEpoch uint64, maxCapacity int) (JournalState, error) {
	if journalEpoch == 0 {
		return JournalState{}, fmt.Errorf("%w: journal_epoch must be greater than 0", ErrInvalidJournalConfig)
	}
	if maxCapacity <= 0 {
		return JournalState{}, fmt.Errorf("%w: max_capacity must be greater than 0", ErrInvalidJournalConfig)
	}
	return JournalState{
		JournalEpoch:     journalEpoch,
		MaxCapacity:      maxCapacity,
		NextCursor:       1,
		OldestCursor:     1,
		SeenMessageFirst: make(map[string]uint64),
	}, nil
}

func normalizeJournalState(j JournalState) JournalState {
	if j.JournalEpoch == 0 {
		j.JournalEpoch = 1
	}
	if j.MaxCapacity <= 0 {
		j.MaxCapacity = DefaultJournalMaxCapacity
	}
	if j.NextCursor == 0 {
		j.NextCursor = 1
	}
	if j.SeenMessageFirst == nil {
		j.SeenMessageFirst = make(map[string]uint64)
	}
	if len(j.Records) > 0 {
		j.OldestCursor = j.Records[0].Cursor
	} else {
		j.OldestCursor = j.NextCursor
	}
	return j
}

func (j JournalState) Clone() JournalState {
	normalized := normalizeJournalState(j)
	out := normalized
	out.Records = cloneJournalRecords(normalized.Records)
	out.SeenMessageFirst = maps.Clone(normalized.SeenMessageFirst)
	if out.SeenMessageFirst == nil {
		out.SeenMessageFirst = make(map[string]uint64)
	}
	return out
}

func AppendJournalBatch(
	j JournalState,
	idempotencyKey string,
	events []CognitiveEvent,
) (next JournalState, firstCursor uint64, duplicate bool, err error) {
	j = normalizeJournalState(j)
	if strings.TrimSpace(idempotencyKey) == "" {
		return j, 0, false, fmt.Errorf("%w: idempotency key is required", ErrInvalidJournalConfig)
	}
	if len(events) == 0 {
		return j, 0, false, nil
	}
	if first, exists := j.SeenMessageFirst[idempotencyKey]; exists {
		return j, first, true, nil
	}
	next = j.Clone()
	firstCursor = next.NextCursor
	for _, ev := range events {
		next.Records = append(next.Records, JournalRecord{
			Cursor:         next.NextCursor,
			JournalEpoch:   next.JournalEpoch,
			IdempotencyKey: idempotencyKey,
			Event:          cloneCognitiveEvent(ev),
		})
		next.NextCursor++
	}
	next.SeenMessageFirst[idempotencyKey] = firstCursor
	next = trimJournalCapacity(next)
	return next, firstCursor, false, nil
}

func trimJournalCapacity(j JournalState) JournalState {
	if j.MaxCapacity <= 0 || len(j.Records) <= j.MaxCapacity {
		return j
	}
	cut := len(j.Records) - j.MaxCapacity
	kept := make([]JournalRecord, j.MaxCapacity)
	copy(kept, j.Records[cut:])
	j.Records = kept
	j.OldestCursor = j.Records[0].Cursor
	retained := make(map[string]bool)
	for _, rec := range j.Records {
		retained[rec.IdempotencyKey] = true
	}
	limit := uint64(j.MaxCapacity) * 2
	for key, cursor := range j.SeenMessageFirst {
		if retained[key] {
			continue
		}
		if cursor+limit < j.OldestCursor {
			delete(j.SeenMessageFirst, key)
		}
	}
	return j
}

func PollJournal(
	cat CatalogState,
	j JournalState,
	subscriber protocol.CallerPrincipal,
	req JournalPollReq,
) (JournalPollResp, error) {
	j = normalizeJournalState(j)
	prefixes, err := normalizeJournalPollPrefixes(req)
	if err != nil {
		return JournalPollResp{}, err
	}
	allowed, denied, err := AllowedSearchScope(cat, subscriber)
	if err != nil {
		return JournalPollResp{}, err
	}
	if gap, ok := detectJournalGap(j, req); ok {
		return gap, nil
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	resp := JournalPollResp{JournalEpoch: j.JournalEpoch, NextCursor: req.AfterCursor}
	pollJournalScan(&resp, j, allowed, denied, prefixes, req, limit)
	return resp, nil
}

func normalizeJournalPollPrefixes(req JournalPollReq) ([]string, error) {
	raw := make([]string, 0, len(req.SpacePrefixes)+1)
	if req.SpacePrefix != "" {
		raw = append(raw, req.SpacePrefix)
	}
	raw = append(raw, req.SpacePrefixes...)
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm, err := NormalizeSpacePath(item)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid space prefix %q: %w", ErrInvalidJournalConfig, item, err)
		}
		if _, duplicate := seen[norm]; duplicate {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) > MaxJournalPollSpacePrefixes {
		return nil, fmt.Errorf("%w: space prefixes exceed maximum of %d", ErrInvalidJournalConfig, MaxJournalPollSpacePrefixes)
	}
	return out, nil
}

func detectJournalGap(j JournalState, req JournalPollReq) (JournalPollResp, bool) {
	if req.ExpectedEpoch > 0 && req.ExpectedEpoch != j.JournalEpoch {
		return JournalPollResp{
			JournalEpoch: j.JournalEpoch,
			NextCursor:   j.NextCursor - 1,
			GapDetected:  true,
			GapReason:    GapEpochMismatch,
		}, true
	}
	if req.AfterCursor >= j.NextCursor {
		return JournalPollResp{
			JournalEpoch: j.JournalEpoch,
			NextCursor:   j.NextCursor - 1,
			GapDetected:  true,
			GapReason:    GapCursorInFuture,
		}, true
	}
	if req.AfterCursor > 0 && len(j.Records) > 0 && req.AfterCursor+1 < j.OldestCursor {
		return JournalPollResp{
			JournalEpoch: j.JournalEpoch,
			NextCursor:   j.OldestCursor - 1,
			GapDetected:  true,
			GapReason:    GapCursorEvicted,
		}, true
	}
	return JournalPollResp{}, false
}

func pollJournalScan(
	resp *JournalPollResp,
	j JournalState,
	allowed, denied []string,
	prefixes []string,
	req JournalPollReq,
	limit int,
) {
	for i, rec := range j.Records {
		if rec.Cursor <= req.AfterCursor {
			continue
		}
		resp.NextCursor = rec.Cursor
		if !journalRecordMatches(rec, allowed, denied, prefixes, req) {
			continue
		}
		resp.Records = append(resp.Records, cloneJournalRecord(rec))
		if len(resp.Records) >= limit {
			resp.HasMore = i < len(j.Records)-1
			return
		}
	}
}

func journalRecordMatches(
	rec JournalRecord,
	allowed, denied []string,
	prefixes []string,
	req JournalPollReq,
) bool {
	if !MatchSearchScope(rec.Event.SpacePath, allowed, denied) {
		return false
	}
	if len(prefixes) > 0 && !journalSpaceMatchesAnyPrefix(rec.Event.SpacePath, prefixes) {
		return false
	}
	if len(req.EventTypes) > 0 && !slices.Contains(req.EventTypes, rec.Event.Type) {
		return false
	}
	return true
}

func journalSpaceMatchesAnyPrefix(spacePath string, prefixes []string) bool {
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return false
	}
	for _, prefix := range prefixes {
		if prefix == "/" || norm == prefix || strings.HasPrefix(norm, prefix+"/") {
			return true
		}
	}
	return false
}

func cloneCognitiveEvent(ev CognitiveEvent) CognitiveEvent {
	out := ev
	out.RootObsIDs = slices.Clone(ev.RootObsIDs)
	return out
}

func cloneJournalRecord(rec JournalRecord) JournalRecord {
	rec.Event = cloneCognitiveEvent(rec.Event)
	return rec
}

func cloneJournalRecords(in []JournalRecord) []JournalRecord {
	if len(in) == 0 {
		return nil
	}
	out := make([]JournalRecord, len(in))
	for i, rec := range in {
		out[i] = cloneJournalRecord(rec)
	}
	return out
}
