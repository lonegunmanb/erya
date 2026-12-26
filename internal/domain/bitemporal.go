package domain

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// IntervalKind distinguishes a known duration interval from an uncertain
// earliest/latest interval.
type IntervalKind string

const (
	IntervalKindDuration  IntervalKind = "DURATION"
	IntervalKindUncertain IntervalKind = "UNCERTAIN"
)

func (k IntervalKind) Valid() bool {
	switch k {
	case IntervalKindDuration, IntervalKindUncertain:
		return true
	default:
		return false
	}
}

// EffectiveInterval is the explicit effective-time bounding interval.
// Duration intervals use [Start, End]; uncertain intervals use [Earliest, Latest].
// Unused bound fields are omitted from the wire representation via omitzero.
type EffectiveInterval struct {
	Kind     IntervalKind `json:"kind,omitempty"`
	Start    time.Time    `json:"start,omitzero"`
	End      time.Time    `json:"end,omitzero"`
	Earliest time.Time    `json:"earliest,omitzero"`
	Latest   time.Time    `json:"latest,omitzero"`
}

func NewDurationInterval(start, end time.Time) (EffectiveInterval, error) {
	interval := EffectiveInterval{Kind: IntervalKindDuration, Start: start, End: end}
	return NormalizeEffectiveInterval(interval)
}

func NewUncertainInterval(earliest, latest time.Time) (EffectiveInterval, error) {
	interval := EffectiveInterval{Kind: IntervalKindUncertain, Earliest: earliest, Latest: latest}
	return NormalizeEffectiveInterval(interval)
}

// NormalizeEffectiveInterval defaults an empty kind from the populated bounds
// and validates the resulting interval.
func NormalizeEffectiveInterval(interval EffectiveInterval) (EffectiveInterval, error) {
	if interval.Kind == "" {
		hasDuration := !interval.Start.IsZero() || !interval.End.IsZero()
		hasUncertain := !interval.Earliest.IsZero() || !interval.Latest.IsZero()
		switch {
		case hasDuration && hasUncertain:
			return EffectiveInterval{}, fmt.Errorf("%w: effective interval mixes duration and uncertain bounds", ErrInvalidInput)
		case hasUncertain:
			interval.Kind = IntervalKindUncertain
		default:
			interval.Kind = IntervalKindDuration
		}
	}
	switch interval.Kind {
	case IntervalKindDuration:
		if interval.Start.IsZero() || interval.End.IsZero() {
			return EffectiveInterval{}, fmt.Errorf("%w: duration effective interval requires start and end", ErrInvalidInput)
		}
		if interval.End.Before(interval.Start) {
			return EffectiveInterval{}, fmt.Errorf("%w: duration effective interval end precedes start", ErrInvalidInput)
		}
		if !interval.Earliest.IsZero() || !interval.Latest.IsZero() {
			return EffectiveInterval{}, fmt.Errorf("%w: duration effective interval must not carry earliest/latest bounds", ErrInvalidInput)
		}
	case IntervalKindUncertain:
		if interval.Earliest.IsZero() || interval.Latest.IsZero() {
			return EffectiveInterval{}, fmt.Errorf("%w: uncertain effective interval requires earliest and latest", ErrInvalidInput)
		}
		if interval.Latest.Before(interval.Earliest) {
			return EffectiveInterval{}, fmt.Errorf("%w: uncertain effective interval latest precedes earliest", ErrInvalidInput)
		}
		if !interval.Start.IsZero() || !interval.End.IsZero() {
			return EffectiveInterval{}, fmt.Errorf("%w: uncertain effective interval must not carry start/end bounds", ErrInvalidInput)
		}
	default:
		return EffectiveInterval{}, fmt.Errorf("%w: effective interval kind must be DURATION or UNCERTAIN", ErrInvalidInput)
	}
	return interval, nil
}

func (i EffectiveInterval) Validate() error {
	_, err := NormalizeEffectiveInterval(i)
	return err
}

func (i EffectiveInterval) IsUncertain() bool {
	return i.Kind == IntervalKindUncertain ||
		(i.Kind == "" && (!i.Earliest.IsZero() || !i.Latest.IsZero()))
}

func (i EffectiveInterval) bounds() (lower, upper time.Time, ok bool) {
	normalized, err := NormalizeEffectiveInterval(i)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	if normalized.Kind == IntervalKindUncertain {
		return normalized.Earliest, normalized.Latest, true
	}
	return normalized.Start, normalized.End, true
}

func (i EffectiveInterval) Contains(at time.Time) bool {
	lower, upper, ok := i.bounds()
	if !ok {
		return false
	}
	return at.Compare(lower) >= 0 && at.Compare(upper) <= 0
}

func (i EffectiveInterval) Overlaps(other EffectiveInterval) bool {
	aLower, aUpper, ok := i.bounds()
	if !ok {
		return false
	}
	bLower, bUpper, ok := other.bounds()
	if !ok {
		return false
	}
	return !aUpper.Before(bLower) && !bUpper.Before(aLower)
}

// CompareEffectiveIntervals gives a deterministic total order for disjoint
// intervals. Strictly disjoint uncertain bounds are orderable; touching or
// overlapping uncertain intervals remain unorderable so callers never fall back
// to arrival order.
func CompareEffectiveIntervals(a, b EffectiveInterval) (int, bool) {
	aNorm, err := NormalizeEffectiveInterval(a)
	if err != nil {
		return 0, false
	}
	bNorm, err := NormalizeEffectiveInterval(b)
	if err != nil {
		return 0, false
	}
	aLower, aUpper := aNorm.Start, aNorm.End
	if aNorm.Kind == IntervalKindUncertain {
		aLower, aUpper = aNorm.Earliest, aNorm.Latest
	}
	bLower, bUpper := bNorm.Start, bNorm.End
	if bNorm.Kind == IntervalKindUncertain {
		bLower, bUpper = bNorm.Earliest, bNorm.Latest
	}
	if aUpper.Before(bLower) {
		return -1, true
	}
	if bUpper.Before(aLower) {
		return 1, true
	}
	if aNorm.Kind == IntervalKindUncertain || bNorm.Kind == IntervalKindUncertain {
		return 0, false
	}
	if aLower.Before(bLower) {
		return -1, true
	}
	if bLower.Before(aLower) {
		return 1, true
	}
	if aUpper.Before(bUpper) {
		return -1, true
	}
	if bUpper.Before(aUpper) {
		return 1, true
	}
	return 0, true
}

const (
	CoverageReasonComplete              = ""
	CoverageReasonWindowOpen            = "WINDOW_OPEN"
	CoverageReasonWatermarksMissing     = "SOURCE_WATERMARKS_MISSING"
	CoverageReasonWatermarksBehind      = "SOURCE_WATERMARKS_BEHIND"
	CoverageReasonPermissionsIncomplete = "PERMISSIONS_INCOMPLETE"
	CoverageReasonTruncated             = "TRUNCATED"
)

// CoverageProof records the four conditions required for complete replay/eval
// input coverage: closed window, source watermarks, permissions, and no truncation.
// SourceWatermarks holds reached cuts per source; RequiredWatermarks holds the
// agreed required cut for every source that must be complete. An absent or empty
// RequiredWatermarks map is missing proof and fails closed; zero agreed sources
// is not a supported complete-coverage case.
type CoverageProof struct {
	WindowClosed        bool              `json:"window_closed"`
	SourceWatermarks    map[string]uint64 `json:"source_watermarks,omitempty"`
	RequiredWatermarks  map[string]uint64 `json:"required_watermarks,omitempty"`
	PermissionsComplete bool              `json:"permissions_complete"`
	NotTruncated        bool              `json:"not_truncated"`
}

func (p CoverageProof) ToInputCoverage() InputCoverage {
	if !p.WindowClosed {
		return InputCoverage{Complete: false, Outcome: CoverageOutcomePendingObservation, Reason: CoverageReasonWindowOpen}
	}
	if len(p.SourceWatermarks) == 0 || len(p.RequiredWatermarks) == 0 {
		return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: CoverageReasonWatermarksMissing}
	}
	requiredSources := stage7SortedStringKeys(p.RequiredWatermarks)
	for _, source := range requiredSources {
		if _, ok := p.SourceWatermarks[source]; !ok {
			return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: CoverageReasonWatermarksMissing}
		}
	}
	for _, source := range requiredSources {
		if p.SourceWatermarks[source] < p.RequiredWatermarks[source] {
			return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: CoverageReasonWatermarksBehind}
		}
	}
	if !p.PermissionsComplete {
		return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: CoverageReasonPermissionsIncomplete}
	}
	if !p.NotTruncated {
		return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: CoverageReasonTruncated}
	}
	return InputCoverage{Complete: true, Reason: CoverageReasonComplete}
}

// Complete reports whether all four coverage conditions hold.
func (p CoverageProof) Complete() bool {
	return p.ToInputCoverage().Complete
}

// BitemporalCut selects an explicit business-time cut (EffectiveAt, or an
// inclusive EffectiveFrom..EffectiveTo window) and a knowledge-time cut.
type BitemporalCut struct {
	EffectiveAt   time.Time
	EffectiveFrom time.Time
	EffectiveTo   time.Time
	KnownAt       time.Time
}

// BitemporalRecord binds one ledger record to its explicit effective interval
// and knowledge instant. Zero values leave the corresponding axis unconstrained.
type BitemporalRecord struct {
	RecordID   string
	RecordKind string
	Effective  *EffectiveInterval
	KnownAt    time.Time
}

const (
	bitemporalKindObservation = "observation"
	bitemporalKindClaim       = "claim"
	bitemporalKindMention     = "mention"
	bitemporalKindLink        = "mention_link"
	bitemporalKindTombstone   = "tombstone"
)

// FilterLedgerBitemporal applies filter-before-aggregate semantics. Records
// known after cut.KnownAt are removed, and claims whose explicit effective
// interval misses the effective cut/window are removed before polarity
// aggregation, so disjoint evidence never falsely contests a proposition.
func validateBitemporalCut(cut BitemporalCut) error {
	if !cut.EffectiveAt.IsZero() && (!cut.EffectiveFrom.IsZero() || !cut.EffectiveTo.IsZero()) {
		return fmt.Errorf("%w: bitemporal cut cannot combine effective_at with an effective window", ErrInvalidInput)
	}
	if !cut.EffectiveFrom.IsZero() && !cut.EffectiveTo.IsZero() && cut.EffectiveTo.Before(cut.EffectiveFrom) {
		return fmt.Errorf("%w: bitemporal window end precedes start", ErrInvalidInput)
	}
	return nil
}

func FilterLedgerBitemporal(ledger SpaceLedger, cut BitemporalCut, records []BitemporalRecord) (SpaceLedger, error) {
	if err := validateBitemporalCut(cut); err != nil {
		return SpaceLedger{}, err
	}
	meta, err := indexBitemporalRecords(records)
	if err != nil {
		return SpaceLedger{}, err
	}
	out := ledger.Clone()
	deleteRecordsKnownAfterCut(out.Observations, meta, cut, bitemporalKindObservation, false)
	if err := deleteClaimsExcludedByCut(out.Claims, meta, cut); err != nil {
		return SpaceLedger{}, err
	}
	deleteRecordsKnownAfterCut(out.Mentions, meta, cut, bitemporalKindMention, false)
	deleteRecordsKnownAfterCut(out.MentionLinks, meta, cut, bitemporalKindLink, false)
	deleteRecordsKnownAfterCut(out.Tombstones, meta, cut, bitemporalKindTombstone, true)
	return out, nil
}

func bitemporalMetaKey(kind, id string) string { return kind + "\x00" + id }

func inferBitemporalKind(record BitemporalRecord) string {
	if kind := strings.TrimSpace(record.RecordKind); kind != "" {
		return kind
	}
	id := record.RecordID
	switch {
	case strings.HasPrefix(id, "obs:"):
		return bitemporalKindObservation
	case strings.HasPrefix(id, "claim:"):
		return bitemporalKindClaim
	case strings.HasPrefix(id, "withdraw:"), strings.HasPrefix(id, "tombstone:"):
		return bitemporalKindTombstone
	case strings.HasPrefix(id, "mentionlink:"), strings.HasPrefix(id, "link:"):
		return bitemporalKindLink
	case strings.HasPrefix(id, "mention:"):
		return bitemporalKindMention
	default:
		return bitemporalKindObservation
	}
}

func indexBitemporalRecords(records []BitemporalRecord) (map[string]BitemporalRecord, error) {
	meta := make(map[string]BitemporalRecord, len(records))
	for _, record := range records {
		if strings.TrimSpace(record.RecordID) == "" {
			return nil, fmt.Errorf("%w: bitemporal record id is required", ErrInvalidInput)
		}
		kind := inferBitemporalKind(record)
		key := bitemporalMetaKey(kind, record.RecordID)
		if _, exists := meta[key]; exists {
			return nil, fmt.Errorf("%w: duplicate bitemporal record id %q in %s", ErrInvalidInput, record.RecordID, kind)
		}
		normalized := record
		if record.Effective != nil {
			interval, err := NormalizeEffectiveInterval(*record.Effective)
			if err != nil {
				return nil, err
			}
			normalized.Effective = &interval
		}
		meta[key] = normalized
	}
	return meta, nil
}

func deleteRecordsKnownAfterCut[T any](records map[string]T, meta map[string]BitemporalRecord, cut BitemporalCut, kind string, omitUnknownAtCut bool) {
	for id := range records {
		record, ok := meta[bitemporalMetaKey(kind, id)]
		if !ok {
			if omitUnknownAtCut && !cut.KnownAt.IsZero() {
				delete(records, id)
			}
			continue
		}
		if recordKnownAfterCut(record, cut) || (omitUnknownAtCut && !cut.KnownAt.IsZero() && record.KnownAt.IsZero()) {
			delete(records, id)
		}
	}
}

func deleteClaimsExcludedByCut(claims map[string]Claim, meta map[string]BitemporalRecord, cut BitemporalCut) error {
	for _, id := range slices.Sorted(maps.Keys(claims)) {
		record, ok := meta[bitemporalMetaKey(bitemporalKindClaim, id)]
		if !ok {
			continue
		}
		if recordKnownAfterCut(record, cut) {
			delete(claims, id)
			continue
		}
		if record.Effective == nil {
			continue
		}
		excluded, err := effectiveIntervalExcluded(*record.Effective, cut)
		if err != nil {
			return err
		}
		if excluded {
			delete(claims, id)
		}
	}
	return nil
}

// EvaluateBitemporalSpace filters the ledger for the explicit bitemporal cut
// before evaluating it, preserving filter-before-aggregate semantics.
func EvaluateBitemporalSpace(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	opts EvalOptions,
	cut BitemporalCut,
	records []BitemporalRecord,
) (EvalSnapshot, error) {
	if err := validateBitemporalCut(cut); err != nil {
		return EvalSnapshot{}, err
	}
	if !cut.EffectiveFrom.IsZero() || !cut.EffectiveTo.IsZero() {
		window, err := EvaluateBitemporalWindow(onto, baseline, ledger, opts, cut, records)
		if err != nil {
			return EvalSnapshot{}, err
		}
		return window.Snapshot, nil
	}
	filtered, err := FilterLedgerBitemporal(ledger, cut, records)
	if err != nil {
		return EvalSnapshot{}, err
	}
	return EvaluateSpace(onto, baseline, filtered, opts)
}

// BitemporalWindowSegment is one validity-boundary segment of a window query.
type BitemporalWindowSegment struct {
	Start    time.Time    `json:"start"`
	End      time.Time    `json:"end"`
	Snapshot EvalSnapshot `json:"snapshot"`
}

// BitemporalWindowResult preserves the per-period adjudication of a query
// window so disjoint supported and refuted periods never collapse into a
// false CONTESTED result.
type BitemporalWindowResult struct {
	Snapshot EvalSnapshot              `json:"snapshot"`
	Segments []BitemporalWindowSegment `json:"segments"`
}

// EvaluateBitemporalWindow segments a window cut at claim validity boundaries
// and evaluates each segment independently before merging the snapshot.
func EvaluateBitemporalWindow(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	opts EvalOptions,
	cut BitemporalCut,
	records []BitemporalRecord,
) (BitemporalWindowResult, error) {
	if err := validateBitemporalCut(cut); err != nil {
		return BitemporalWindowResult{}, err
	}
	meta, err := indexBitemporalRecords(records)
	if err != nil {
		return BitemporalWindowResult{}, err
	}
	base, err := FilterLedgerBitemporal(ledger, BitemporalCut{KnownAt: cut.KnownAt}, records)
	if err != nil {
		return BitemporalWindowResult{}, err
	}
	claimIntervals := make(map[string]EffectiveInterval)
	for id := range base.Claims {
		if rec, ok := meta[bitemporalMetaKey(bitemporalKindClaim, id)]; ok && rec.Effective != nil {
			claimIntervals[id] = *rec.Effective
		}
	}
	windowStart, windowEnd, ok := windowRange(cut, claimIntervals)
	if !ok {
		empty := base.Clone()
		for id := range empty.Claims {
			if _, constrained := claimIntervals[id]; constrained {
				delete(empty.Claims, id)
			}
		}
		snap, err := EvaluateSpace(onto, baseline, empty, opts)
		if err != nil {
			return BitemporalWindowResult{}, err
		}
		return BitemporalWindowResult{Snapshot: snap}, nil
	}
	boundaries := windowBoundaries(windowStart, windowEnd, claimIntervals)
	result := BitemporalWindowResult{}
	merged := EvalSnapshot{}
	for i := 0; i+1 < len(boundaries); i++ {
		segStart, segEnd := boundaries[i], boundaries[i+1].Add(-time.Nanosecond)
		if segEnd.Before(segStart) {
			continue
		}
		segmentLedger := windowSegmentLedger(base, claimIntervals, segStart, segEnd)
		snap, err := EvaluateSpace(onto, baseline, segmentLedger, opts)
		if err != nil {
			return BitemporalWindowResult{}, err
		}
		result.Segments = append(result.Segments, BitemporalWindowSegment{Start: segStart, End: segEnd, Snapshot: snap})
		merged = mergeWindowSnapshots(merged, snap)
	}
	result.Snapshot = merged
	return result, nil
}

func windowRange(cut BitemporalCut, claimIntervals map[string]EffectiveInterval) (time.Time, time.Time, bool) {
	windowStart, windowEnd := cut.EffectiveFrom, cut.EffectiveTo
	if !windowStart.IsZero() && !windowEnd.IsZero() {
		return windowStart, windowEnd, true
	}
	derivedStart, derivedEnd := windowStart, windowEnd
	found := false
	for _, interval := range claimIntervals {
		lower, upper, ok := interval.bounds()
		if !ok {
			continue
		}
		if !windowStart.IsZero() && upper.Before(windowStart) {
			continue
		}
		if !windowEnd.IsZero() && lower.Compare(windowEnd) > 0 {
			continue
		}
		found = true
		if windowStart.IsZero() && (derivedStart.IsZero() || lower.Before(derivedStart)) {
			derivedStart = lower
		}
		if windowEnd.IsZero() && (derivedEnd.IsZero() || upper.Compare(derivedEnd) > 0) {
			derivedEnd = upper
		}
	}
	if !found || derivedStart.IsZero() || derivedEnd.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	return derivedStart, derivedEnd, true
}

func windowBoundaries(windowStart, windowEnd time.Time, claimIntervals map[string]EffectiveInterval) []time.Time {
	upperLimit := windowEnd.Add(time.Nanosecond)
	boundaries := []time.Time{windowStart, upperLimit}
	addBoundary := func(at time.Time) {
		if at.Before(windowStart) || at.Compare(upperLimit) > 0 {
			return
		}
		boundaries = append(boundaries, at)
	}
	for _, interval := range claimIntervals {
		lower, upper, ok := interval.bounds()
		if !ok || upper.Before(windowStart) || lower.Compare(windowEnd) > 0 {
			continue
		}
		if lower.Before(windowStart) {
			lower = windowStart
		}
		if upper.Compare(windowEnd) > 0 {
			upper = windowEnd
		}
		addBoundary(lower)
		addBoundary(upper.Add(time.Nanosecond))
	}
	sort.Slice(boundaries, func(i, j int) bool { return boundaries[i].Before(boundaries[j]) })
	out := make([]time.Time, 0, len(boundaries))
	for _, value := range boundaries {
		if len(out) == 0 || !out[len(out)-1].Equal(value) {
			out = append(out, value)
		}
	}
	return out
}

func windowSegmentLedger(base SpaceLedger, claimIntervals map[string]EffectiveInterval, segStart, segEnd time.Time) SpaceLedger {
	segmentLedger := base.Clone()
	for id := range segmentLedger.Claims {
		interval, constrained := claimIntervals[id]
		if !constrained {
			continue
		}
		lower, upper, ok := interval.bounds()
		if !ok || interval.IsUncertain() || segEnd.Before(lower) || segStart.Compare(upper) > 0 {
			delete(segmentLedger.Claims, id)
		}
	}
	return segmentLedger
}

func mergeWindowSnapshots(merged, next EvalSnapshot) EvalSnapshot {
	if merged.Facts == nil {
		merged.Facts = make(map[string]GroundedFact)
	}
	if merged.SafeFactKeys == nil {
		merged.SafeFactKeys = make(map[string]bool)
	}
	if merged.RuleHitCounts == nil {
		merged.RuleHitCounts = make(map[string]uint64)
	}
	if next.AsOfSeq > merged.AsOfSeq {
		merged.AsOfSeq = next.AsOfSeq
	}
	for key, hitCount := range next.RuleHitCounts {
		merged.RuleHitCounts[key] += hitCount
	}
	for key, safe := range next.SafeFactKeys {
		if safe {
			merged.SafeFactKeys[key] = true
		}
	}
	for key, fact := range next.Facts {
		if existing, ok := merged.Facts[key]; ok {
			merged.Facts[key] = mergeWindowFact(existing, fact)
		} else {
			merged.Facts[key] = fact
		}
	}
	merged.OrderedFacts = merged.OrderedFacts[:0]
	for _, fact := range merged.Facts {
		merged.OrderedFacts = append(merged.OrderedFacts, fact)
	}
	for i := 1; i < len(merged.OrderedFacts); i++ {
		for j := i; j > 0 && merged.OrderedFacts[j].FactKey < merged.OrderedFacts[j-1].FactKey; j-- {
			merged.OrderedFacts[j], merged.OrderedFacts[j-1] = merged.OrderedFacts[j-1], merged.OrderedFacts[j]
		}
	}
	return merged
}

func mergeWindowFact(a, b GroundedFact) GroundedFact {
	out := a
	out.SupportingRootObsIDs = mergeStringSets(a.SupportingRootObsIDs, b.SupportingRootObsIDs)
	out.RefutingRootObsIDs = mergeStringSets(a.RefutingRootObsIDs, b.RefutingRootObsIDs)
	switch {
	case a.Status == StatusContested || b.Status == StatusContested:
		out.Status = StatusContested
	case a.Status == b.Status:
		out.Status = a.Status
	case a.Status == StatusUnknown:
		out.Status = b.Status
	case b.Status == StatusUnknown:
		out.Status = a.Status
	default:
		out.Status = StatusUnknown
	}
	return out
}

func mergeStringSets(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, values := range [][]string{a, b} {
		for _, value := range values {
			if !seen[value] {
				seen[value] = true
				out = append(out, value)
			}
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func recordKnownAfterCut(record BitemporalRecord, cut BitemporalCut) bool {
	return !cut.KnownAt.IsZero() && !record.KnownAt.IsZero() && record.KnownAt.Compare(cut.KnownAt) > 0
}

func effectiveIntervalExcluded(interval EffectiveInterval, cut BitemporalCut) (bool, error) {
	if cut.EffectiveAt.IsZero() && cut.EffectiveFrom.IsZero() && cut.EffectiveTo.IsZero() {
		return false, nil
	}
	lower, upper, ok := interval.bounds()
	if !ok {
		return true, nil
	}
	if !cut.EffectiveAt.IsZero() {
		if cut.EffectiveAt.Before(lower) || cut.EffectiveAt.Compare(upper) > 0 {
			return true, nil
		}
		if interval.IsUncertain() {
			return false, fmt.Errorf("%w: uncertain effective interval [%s,%s] cannot assert pointwise support at %s",
				ErrBitemporalOrderAmbiguous, lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano), cut.EffectiveAt.Format(time.RFC3339Nano))
		}
		return false, nil
	}
	if interval.IsUncertain() {
		return true, nil
	}
	if !cut.EffectiveTo.IsZero() && lower.Compare(cut.EffectiveTo) > 0 {
		return true, nil
	}
	if !cut.EffectiveFrom.IsZero() && upper.Before(cut.EffectiveFrom) {
		return true, nil
	}
	return false, nil
}
