package domain

import (
	"fmt"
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
