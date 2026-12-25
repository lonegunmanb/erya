package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/builtin"
	"codeberg.org/TauCeti/mangle-go/functional"
	"codeberg.org/TauCeti/mangle-go/unionfind"
)

// ErrBitemporalOrderAmbiguous rejects replay when event business times overlap
// or are otherwise unorderable. Callers must never fall back to arrival order.
var ErrBitemporalOrderAmbiguous = errors.New("BITEMPORAL_ORDER_AMBIGUOUS")

// ProcessEventTime supplies an event's explicit effective interval and
// knowledge instant. Supported effective_at claims for the event override the
// supplied effective interval during replay.
type ProcessEventTime struct {
	EventID   string
	Effective EffectiveInterval
	KnownAt   time.Time
}

// ProcessReplayInput describes a deterministic (effective_at, known_at) replay
// of process transitions against a frozen SemanticManifest.
type ProcessReplayInput struct {
	Manifest         SemanticManifest
	Ontology         EffectiveOntology
	Baseline         []BaselineFact
	Ledger           SpaceLedger
	EvalOptions      EvalOptions
	Cut              BitemporalCut
	LedgerRecords    []BitemporalRecord
	Snapshot         *VerifiedSnapshot
	PartOf           PartOfView
	Coverage         CoverageProof
	CoverageInput    *InputCoverage
	Instances        []ProcessInstance
	Events           []ProcessEvent
	EventTimes       []ProcessEventTime
	Transitions      []ProcessTransitionSpec
	PerspectiveID    string
	StaticExclusions []StaticExclusionProof
}

// ReplayProcess evaluates process transitions after filtering facts at the
// knowledge-time cut, recomputing event effective times from supported
// effective_at evidence, and ordering events by their effective intervals.
// Overlapping or uncertain intervals fail closed with ErrBitemporalOrderAmbiguous.
func ReplayProcess(input ProcessReplayInput) (ProcessEvalResult, error) {
	cut := input.Cut
	if err := validateBitemporalCut(cut); err != nil {
		return ProcessEvalResult{}, err
	}
	if err := validateReplaySnapshot(input, &cut); err != nil {
		return ProcessEvalResult{}, err
	}
	transitions, err := validateFrozenTransitions(input.Manifest, input.Transitions)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	input.Transitions = transitions
	directorySeqs := eventDirectorySequences(input.Ledger)
	events, err := dedupeReplayEvents(input.Events)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	suppliedEventTimes, err := indexProcessEventTimes(input.EventTimes)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	ledger, err := filterLedgerBySnapshot(input.Ledger, input.Snapshot)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	events, err = filterReplayEventsBySnapshot(events, input.Snapshot, directorySeqs, input.Transitions, suppliedEventTimes)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	knowledgeFacts, err := resolveReplayFacts(input, ledger, cut)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	ordered, err := resolveOrderedReplayEvents(events, input.EventTimes, knowledgeFacts, cut, input.EvalOptions.AsOfSeq, eventSequences(ledger))
	if err != nil {
		return ProcessEvalResult{}, err
	}
	coverage := effectiveReplayCoverage(input)
	return evaluateReplayEvents(input, ledger, ordered, cut, coverage)
}

func validateReplaySnapshot(input ProcessReplayInput, cut *BitemporalCut) error {
	snapshot := input.Snapshot
	if snapshot == nil {
		return nil
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(input.Manifest.ProcessDefID) == "" ||
		snapshot.ProcessDefID != input.Manifest.ProcessDefID ||
		snapshot.ManifestVersion != input.Manifest.Version ||
		snapshot.SemanticDigest != input.Manifest.SemanticDigest {
		return fmt.Errorf("%w: %w: verified snapshot does not bind the frozen semantic manifest", ErrInvalidInput, ErrSnapshotUnlocatable)
	}
	if cut.KnownAt.IsZero() {
		cut.KnownAt = snapshot.KnownAt
	} else if !cut.KnownAt.Equal(snapshot.KnownAt) {
		return fmt.Errorf("%w: %w: verified snapshot known_at %s does not match replay cut %s",
			ErrInvalidInput, ErrSnapshotUnlocatable, snapshot.KnownAt.Format(time.RFC3339Nano), cut.KnownAt.Format(time.RFC3339Nano))
	}
	return nil
}

func validateFrozenTransitions(manifest SemanticManifest, transitions []ProcessTransitionSpec) ([]ProcessTransitionSpec, error) {
	normalized := make([]ProcessTransitionSpec, len(transitions))
	copy(normalized, transitions)
	if len(manifest.ExecutableDefinitions) == 0 || len(transitions) == 0 {
		return normalized, nil
	}
	defs := make(map[string]ExecutableDefinition, len(manifest.ExecutableDefinitions))
	for _, def := range manifest.ExecutableDefinitions {
		if strings.TrimSpace(def.DefinitionID) != "" {
			defs[def.DefinitionID] = def
		}
	}
	for i := range normalized {
		spec := normalized[i]
		def, ok := defs["transition:"+spec.ID]
		if !ok {
			def, ok = defs[spec.ID]
		}
		if !ok {
			continue
		}
		kind, from, to, parsed := transitionClauseProperties(def.Clause)
		if !parsed {
			if def.Rule != nil {
				kind, from, to, parsed = transitionClauseProperties(def.Rule.MangleClause)
			}
		}
		if !parsed {
			continue
		}
		if spec.FromState != from || spec.ToState != to {
			return nil, fmt.Errorf("%w: transition %q (%s->%s) disagrees with frozen manifest definition (%s->%s)",
				ErrInvalidInput, spec.ID, spec.FromState, spec.ToState, from, to)
		}
		if strings.TrimSpace(kind) != "" && !transitionKindIsLegacyLabel(spec.ID, kind) {
			normalized[i].EventKind = kind
		}
	}
	return normalized, nil
}

// transitionKindIsLegacyLabel reports whether the first clause argument names
// the transition rule itself ("appoint" for "appoint-301") instead of encoding
// the triggering event kind.
func transitionKindIsLegacyLabel(transitionID, kind string) bool {
	transitionID = strings.TrimSpace(transitionID)
	kind = strings.TrimSpace(kind)
	if transitionID == "" || kind == "" {
		return false
	}
	if kind == transitionID {
		return true
	}
	stem, _, found := strings.Cut(transitionID, "-")
	return found && kind == stem
}

func transitionClauseProperties(clause string) (string, string, string, bool) {
	trimmed := strings.TrimSpace(clause)
	trimmed = strings.TrimSuffix(trimmed, ".")
	trimmed = strings.TrimSpace(trimmed)
	if !strings.HasPrefix(trimmed, "transition(") || !strings.HasSuffix(trimmed, ")") {
		return "", "", "", false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "transition("), ")")
	parts := strings.Split(inner, ",")
	if len(parts) < 3 {
		return "", "", "", false
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2]), true
}

func dedupeReplayEvents(events []ProcessEvent) ([]ProcessEvent, error) {
	seen := make(map[string]ProcessEvent, len(events))
	out := make([]ProcessEvent, 0, len(events))
	for _, event := range events {
		if strings.TrimSpace(event.ID) == "" {
			return nil, fmt.Errorf("%w: process replay event id is required", ErrInvalidInput)
		}
		if previous, exists := seen[event.ID]; exists {
			if previous == event {
				continue
			}
			return nil, fmt.Errorf("%w: conflicting duplicate process event %q", ErrInvalidInput, event.ID)
		}
		seen[event.ID] = event
		out = append(out, event)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func filterLedgerBySnapshot(ledger SpaceLedger, snapshot *VerifiedSnapshot) (SpaceLedger, error) {
	if snapshot == nil {
		dirs := requiredSnapshotDirectories(ledger)
		if len(dirs) > 1 {
			return SpaceLedger{}, fmt.Errorf("%w: %w: cross-directory replay requires a verified snapshot covering %v",
				ErrInvalidInput, ErrSnapshotUnlocatable, dirs)
		}
		return ledger.Clone(), nil
	}
	if err := validateSnapshotDirectories(snapshot, requiredSnapshotDirectories(ledger)); err != nil {
		return SpaceLedger{}, err
	}
	return buildSnapshotLedger(ledger, snapshot), nil
}

func requiredSnapshotDirectories(ledger SpaceLedger) []string {
	required := make(map[string]bool)
	note := func(space string) {
		if strings.TrimSpace(space) != "" {
			required[space] = true
		}
	}
	for _, obs := range ledger.Observations {
		note(obs.SpacePath)
	}
	for _, claim := range ledger.Claims {
		if obs, ok := ledger.Observations[claim.ObsID]; ok {
			note(obs.SpacePath)
		}
	}
	for _, mention := range ledger.Mentions {
		if obs, ok := ledger.Observations[mention.ObsID]; ok {
			note(obs.SpacePath)
		}
	}
	for _, link := range ledger.MentionLinks {
		if obs, ok := ledger.Observations[link.ObsID]; ok {
			note(obs.SpacePath)
		}
	}
	for _, tombstone := range ledger.Tombstones {
		if space, ok := tombstoneTargetSpace(ledger, tombstone); ok {
			note(space)
		}
	}
	dirs := make([]string, 0, len(required))
	for dir := range required {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

func validateSnapshotDirectories(snapshot *VerifiedSnapshot, dirs []string) error {
	for _, dir := range dirs {
		if _, ok := snapshot.VersionVector[dir]; !ok {
			return fmt.Errorf("%w: %w: snapshot %q has no version vector entry for required directory %q",
				ErrInvalidInput, ErrSnapshotUnlocatable, snapshot.SnapshotID, dir)
		}
		resolved, ok := snapshot.TimeMapping[dir]
		if !ok || !resolved.Resolved {
			return fmt.Errorf("%w: %w: snapshot %q has no resolved sequence coordinate for required directory %q",
				ErrInvalidInput, ErrSnapshotUnlocatable, snapshot.SnapshotID, dir)
		}
	}
	return nil
}

func buildSnapshotLedger(ledger SpaceLedger, snapshot *VerifiedSnapshot) SpaceLedger {
	out := NewSpaceLedger()
	for id, obs := range ledger.Observations {
		if strings.TrimSpace(obs.SpacePath) == "" {
			continue
		}
		if snapshotAllowsRecord(snapshot, obs.SpacePath, obs.Seq) {
			out.Observations[id] = obs
		}
	}
	obsSpace := func(obsID string) (string, bool) {
		obs, ok := ledger.Observations[obsID]
		if !ok || strings.TrimSpace(obs.SpacePath) == "" {
			return "", false
		}
		return obs.SpacePath, true
	}
	for id, claim := range ledger.Claims {
		space, ok := obsSpace(claim.ObsID)
		if !ok || !snapshotAllowsRecord(snapshot, space, claim.Seq) {
			continue
		}
		out.Claims[id] = claim
	}
	for id, mention := range ledger.Mentions {
		space, ok := obsSpace(mention.ObsID)
		if !ok || !snapshotAllowsRecord(snapshot, space, mention.Seq) {
			continue
		}
		out.Mentions[id] = mention
	}
	for id, link := range ledger.MentionLinks {
		space, ok := obsSpace(link.ObsID)
		if !ok || !snapshotAllowsRecord(snapshot, space, link.Seq) {
			continue
		}
		out.MentionLinks[id] = link
	}
	for id, tombstone := range ledger.Tombstones {
		space, ok := tombstoneTargetSpace(ledger, tombstone)
		if !ok || !snapshotAllowsRecord(snapshot, space, tombstone.Seq) {
			continue
		}
		out.Tombstones[id] = tombstone
	}
	return out
}

func tombstoneTargetSpace(ledger SpaceLedger, tombstone Tombstone) (string, bool) {
	visited := map[string]bool{tombstone.ID: true}
	current := tombstone
	for {
		switch current.TargetKind {
		case TargetObservation:
			obs, ok := ledger.Observations[current.TargetID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case TargetClaim:
			claim, ok := ledger.Claims[current.TargetID]
			if !ok {
				return "", false
			}
			obs, ok := ledger.Observations[claim.ObsID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case TargetMentionLink:
			link, ok := ledger.MentionLinks[current.TargetID]
			if !ok {
				return "", false
			}
			obs, ok := ledger.Observations[link.ObsID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case TargetTombstone:
			if visited[current.TargetID] {
				return "", false
			}
			visited[current.TargetID] = true
			next, ok := ledger.Tombstones[current.TargetID]
			if !ok {
				return "", false
			}
			current = next
		default:
			return "", false
		}
	}
}

func snapshotAllowsRecord(snapshot *VerifiedSnapshot, space string, seq uint64) bool {
	if snapshot == nil || strings.TrimSpace(space) == "" {
		return true
	}
	coordinate, ok := snapshot.TimeMapping[space]
	if !ok || !coordinate.Resolved {
		return false
	}
	if coordinate.Sequence == 0 {
		return false
	}
	return seq <= coordinate.Sequence
}

func resolveReplayFacts(input ProcessReplayInput, ledger SpaceLedger, cut BitemporalCut) (EvalSnapshot, error) {
	filtered, err := FilterLedgerBitemporal(ledger, BitemporalCut{KnownAt: cut.KnownAt}, input.LedgerRecords)
	if err != nil {
		return EvalSnapshot{}, err
	}
	return EvaluateSpace(input.Ontology, input.Baseline, filtered, input.EvalOptions)
}

func effectiveReplayCoverage(input ProcessReplayInput) InputCoverage {
	live := input.Coverage.ToInputCoverage()
	coverage := live
	if input.Snapshot != nil {
		coverage = combineReplayCoverage(input.Snapshot.Coverage.ToInputCoverage(), live)
	}
	if input.CoverageInput != nil {
		coverage = combineReplayCoverage(coverage, input.CoverageInput.Effective())
	}
	return coverage
}

func combineReplayCoverage(a, b InputCoverage) InputCoverage {
	if !a.Complete {
		return a
	}
	if !b.Complete {
		return b
	}
	return a
}

type resolvedReplayEvent struct {
	event              ProcessEvent
	effective          EffectiveInterval
	hasEffective       bool
	effectiveWithdrawn bool
	knownAt            time.Time
}

func resolveOrderedReplayEvents(
	events []ProcessEvent,
	eventTimes []ProcessEventTime,
	facts EvalSnapshot,
	cut BitemporalCut,
	asOfSeq uint64,
	eventSeqs map[string]uint64,
) ([]resolvedReplayEvent, error) {
	supplied, err := indexProcessEventTimes(eventTimes)
	if err != nil {
		return nil, err
	}
	resolved := make([]resolvedReplayEvent, 0, len(events))
	for _, event := range events {
		if asOfSeq > 0 {
			if seq, ok := eventSeqs[event.ID]; ok && seq > asOfSeq {
				continue
			}
		}
		item, included, err := resolveReplayEvent(event, supplied, facts, cut)
		if err != nil {
			return nil, err
		}
		if included {
			resolved = append(resolved, item)
		}
	}
	if err := validateReplayEventOrder(resolved); err != nil {
		return nil, err
	}
	return sortedReplayEvents(resolved), nil
}

func eventSequences(ledger SpaceLedger) map[string]uint64 {
	seqs := make(map[string]uint64)
	for text, bySpace := range eventDirectorySequences(ledger) {
		for _, seq := range bySpace {
			if current, ok := seqs[text]; !ok || seq < current {
				seqs[text] = seq
			}
		}
	}
	return seqs
}

func eventDirectorySequences(ledger SpaceLedger) map[string]map[string]uint64 {
	seqs := make(map[string]map[string]uint64)
	mentionText := make(map[string]string, len(ledger.Mentions))
	for id, mention := range ledger.Mentions {
		mentionText[id] = mention.SurfaceText
	}
	for _, claim := range ledger.Claims {
		if claim.Seq == 0 {
			continue
		}
		obs, ok := ledger.Observations[claim.ObsID]
		if !ok || strings.TrimSpace(obs.SpacePath) == "" {
			continue
		}
		for _, arg := range claim.ArgMentionIDs {
			text := arg
			if surface, ok := mentionText[arg]; ok && surface != "" {
				text = surface
			}
			bySpace := seqs[text]
			if bySpace == nil {
				bySpace = make(map[string]uint64)
				seqs[text] = bySpace
			}
			if current, ok := bySpace[obs.SpacePath]; !ok || claim.Seq < current {
				bySpace[obs.SpacePath] = claim.Seq
			}
		}
	}
	return seqs
}

func filterReplayEventsBySnapshot(
	events []ProcessEvent,
	snapshot *VerifiedSnapshot,
	directorySeqs map[string]map[string]uint64,
	transitions []ProcessTransitionSpec,
	eventTimes map[string]ProcessEventTime,
) ([]ProcessEvent, error) {
	if snapshot == nil {
		return events, nil
	}
	out := make([]ProcessEvent, 0, len(events))
	for _, event := range events {
		if et, ok := eventTimes[event.ID]; ok && !et.KnownAt.IsZero() &&
			!snapshot.KnownAt.IsZero() && snapshot.KnownAt.Before(et.KnownAt) {
			continue
		}
		locations := directorySeqs[event.ID]
		if len(locations) == 0 {
			if replayEventKindHasTransition(event.Kind, transitions) {
				return nil, fmt.Errorf("%w: %w: event %q has no directory coordinate in snapshot %q",
					ErrInvalidInput, ErrSnapshotUnlocatable, event.ID, snapshot.SnapshotID)
			}
			continue
		}
		allowed := false
		for space, seq := range locations {
			if _, ok := snapshot.TimeMapping[space]; !ok {
				continue
			}
			if snapshotAllowsRecord(snapshot, space, seq) {
				allowed = true
				break
			}
		}
		if allowed {
			out = append(out, event)
		}
	}
	return out, nil
}

func replayEventKindHasTransition(kind string, transitions []ProcessTransitionSpec) bool {
	for _, transition := range transitions {
		if transition.EventKind == kind {
			return true
		}
	}
	return false
}

func indexProcessEventTimes(eventTimes []ProcessEventTime) (map[string]ProcessEventTime, error) {
	supplied := make(map[string]ProcessEventTime, len(eventTimes))
	for _, et := range eventTimes {
		if strings.TrimSpace(et.EventID) == "" {
			return nil, fmt.Errorf("%w: process event time id is required", ErrInvalidInput)
		}
		if _, exists := supplied[et.EventID]; exists {
			return nil, fmt.Errorf("%w: duplicate process event time for %q", ErrInvalidInput, et.EventID)
		}
		supplied[et.EventID] = et
	}
	return supplied, nil
}

func resolveReplayEvent(
	event ProcessEvent,
	supplied map[string]ProcessEventTime,
	facts EvalSnapshot,
	cut BitemporalCut,
) (resolvedReplayEvent, bool, error) {
	item := resolvedReplayEvent{event: event}
	if et, ok := supplied[event.ID]; ok {
		item.knownAt = et.KnownAt
		if !effectiveIntervalZero(et.Effective) {
			normalized, err := NormalizeEffectiveInterval(et.Effective)
			if err != nil {
				return resolvedReplayEvent{}, false, err
			}
			item.effective = normalized
			item.hasEffective = true
		}
	}
	candidates, err := supportedEffectiveTimes(facts, event.ID)
	if err != nil {
		return resolvedReplayEvent{}, false, err
	}
	hasEvidence, err := effectiveAtEvidencePresent(facts, event.ID)
	if err != nil {
		return resolvedReplayEvent{}, false, err
	}
	if len(candidates) > 0 {
		interval, err := effectiveIntervalFromCandidates(candidates)
		if err != nil {
			return resolvedReplayEvent{}, false, err
		}
		item.effective = interval
		item.hasEffective = true
		item.effectiveWithdrawn = false
	} else if hasEvidence {
		item.hasEffective = false
		item.effectiveWithdrawn = true
	}
	excluded, err := replayEventExcluded(item, cut)
	if err != nil {
		return resolvedReplayEvent{}, false, err
	}
	return item, !excluded, nil
}

func sortedReplayEvents(resolved []resolvedReplayEvent) []resolvedReplayEvent {
	sort.Slice(resolved, func(i, j int) bool {
		cmp, ok := CompareEffectiveIntervals(resolved[i].effective, resolved[j].effective)
		if !ok {
			return resolved[i].event.ID < resolved[j].event.ID
		}
		if cmp != 0 {
			return cmp < 0
		}
		return resolved[i].event.ID < resolved[j].event.ID
	})
	return resolved
}

func supportedEffectiveTimes(facts EvalSnapshot, eventID string) ([]time.Time, error) {
	var times []time.Time
	for _, fact := range facts.OrderedFacts {
		if fact.Predicate != "effective_at" || len(fact.Args) != 2 || fact.Args[0] != eventID {
			continue
		}
		if fact.Status != StatusSupported {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, fact.Args[1])
		if err != nil {
			return nil, fmt.Errorf("%w: effective_at candidate %q for %q is not RFC3339: %w",
				ErrInvalidInput, fact.Args[1], eventID, err)
		}
		times = append(times, parsed.UTC())
	}
	if len(times) == 0 {
		return nil, nil
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	unique := make([]time.Time, 0, len(times))
	for _, candidate := range times {
		if len(unique) == 0 || !unique[len(unique)-1].Equal(candidate) {
			unique = append(unique, candidate)
		}
	}
	return unique, nil
}

func effectiveAtEvidencePresent(facts EvalSnapshot, eventID string) (bool, error) {
	for _, fact := range facts.OrderedFacts {
		if fact.Predicate != "effective_at" || len(fact.Args) != 2 || fact.Args[0] != eventID {
			continue
		}
		switch fact.Status {
		case StatusSupported, StatusWithdrawn, StatusRefuted, StatusContested:
			return true, nil
		}
	}
	return false, nil
}

func effectiveIntervalFromCandidates(candidates []time.Time) (EffectiveInterval, error) {
	if len(candidates) == 1 || candidates[0].Equal(candidates[len(candidates)-1]) {
		return NewDurationInterval(candidates[0], candidates[0])
	}
	return NewUncertainInterval(candidates[0], candidates[len(candidates)-1])
}

func effectiveIntervalZero(interval EffectiveInterval) bool {
	return interval.Kind == "" && interval.Start.IsZero() && interval.End.IsZero() &&
		interval.Earliest.IsZero() && interval.Latest.IsZero()
}

func replayEventExcluded(event resolvedReplayEvent, cut BitemporalCut) (bool, error) {
	if !cut.KnownAt.IsZero() && !event.knownAt.IsZero() && event.knownAt.Compare(cut.KnownAt) > 0 {
		return true, nil
	}
	if event.effectiveWithdrawn {
		return true, nil
	}
	if !cut.EffectiveFrom.IsZero() || !cut.EffectiveTo.IsZero() {
		return replayEventExcludedByWindow(event, cut.EffectiveTo)
	}
	if cut.EffectiveAt.IsZero() {
		return false, nil
	}
	return replayEventExcludedAtPoint(event, cut.EffectiveAt)
}

func replayEventExcludedByWindow(event resolvedReplayEvent, windowEnd time.Time) (bool, error) {
	if !event.hasEffective {
		return false, nil
	}
	lower, upper, ok := event.effective.bounds()
	if !ok {
		return false, fmt.Errorf("%w: event %q has invalid effective interval", ErrInvalidInput, event.event.ID)
	}
	if windowEnd.IsZero() {
		return false, nil
	}
	if lower.Compare(windowEnd) > 0 {
		return true, nil
	}
	if event.effective.IsUncertain() && upper.Compare(windowEnd) > 0 {
		return false, fmt.Errorf("%w: event %q uncertain interval [%s,%s] straddles replay window end %s",
			ErrBitemporalOrderAmbiguous, event.event.ID,
			lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano), windowEnd.Format(time.RFC3339Nano))
	}
	return false, nil
}

func replayEventExcludedAtPoint(event resolvedReplayEvent, point time.Time) (bool, error) {
	if !event.hasEffective {
		return false, fmt.Errorf("%w: event %q has no effective interval for effective_at cut",
			ErrBitemporalOrderAmbiguous, event.event.ID)
	}
	lower, upper, ok := event.effective.bounds()
	if !ok {
		return false, fmt.Errorf("%w: event %q has invalid effective interval", ErrInvalidInput, event.event.ID)
	}
	if !event.effective.IsUncertain() {
		return point.Before(lower), nil
	}
	if point.Before(lower) {
		return true, nil
	}
	if !point.Before(upper) {
		return false, nil
	}
	return false, fmt.Errorf("%w: event %q uncertain interval [%s,%s] straddles effective_at cut %s",
		ErrBitemporalOrderAmbiguous, event.event.ID,
		lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano), point.Format(time.RFC3339Nano))
}

func validateReplayEventOrder(events []resolvedReplayEvent) error {
	for i := 0; i < len(events); i++ {
		for j := i + 1; j < len(events); j++ {
			cmp, ok := CompareEffectiveIntervals(events[i].effective, events[j].effective)
			if !ok || cmp == 0 {
				return fmt.Errorf("%w: events %q and %q have overlapping or non-orderable effective intervals",
					ErrBitemporalOrderAmbiguous, events[i].event.ID, events[j].event.ID)
			}
		}
	}
	return nil
}

func evaluateReplayEvents(
	input ProcessReplayInput,
	ledger SpaceLedger,
	ordered []resolvedReplayEvent,
	cut BitemporalCut,
	coverage InputCoverage,
) (ProcessEvalResult, error) {
	instances := cloneReplayInstances(input.Instances)
	result := ProcessEvalResult{GuardTruth: make(map[string]GuardTruth)}
	projections := make(map[string]TransitionProjection)
	held := make(map[string]bool)
	disputed := make(map[string]bool)
	for _, resolved := range ordered {
		steps, err := evaluateReplayEventSteps(input, ledger, resolved, cut, coverage, instances)
		if err != nil {
			return ProcessEvalResult{}, err
		}
		step := mergeReplayEventSteps(steps)
		for id, truth := range step.GuardTruth {
			result.GuardTruth[id] = truth
		}
		for _, id := range step.HeldCandidates {
			held[id] = true
		}
		for _, id := range step.DisputedRootObsIDs {
			disputed[id] = true
		}
		if step.Conflict {
			result.Conflict = true
		}
		if len(result.ConfirmedFacts) == 0 {
			result.ConfirmedFacts = step.ConfirmedFacts
		}
		for _, projection := range step.Projections {
			key := projection.DedupKey()
			if existing, ok := projections[key]; ok {
				existing.SupportingClaimIDs = mergeReplayStrings(existing.SupportingClaimIDs, projection.SupportingClaimIDs)
				projections[key] = existing
			} else {
				projections[key] = projection
			}
			updateReplayInstanceStates(instances, projection.InstanceID, projection.Dimension, projection.NextStateID)
		}
	}
	keys := make([]string, 0, len(projections))
	for key := range projections {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		result.Projections = append(result.Projections, projections[key])
	}
	result.HeldCandidates = sortedReplaySet(held)
	result.DisputedRootObsIDs = sortedReplaySet(disputed)
	return result, nil
}

func evaluateReplayEventSteps(
	input ProcessReplayInput,
	ledger SpaceLedger,
	resolved resolvedReplayEvent,
	cut BitemporalCut,
	coverage InputCoverage,
	instances []ProcessInstance,
) ([]ProcessEvalResult, error) {
	if !resolved.hasEffective || !resolved.effective.IsUncertain() {
		eventTime := resolvedReplayBusinessTime(resolved, cut)
		step, err := evaluateReplayEventAt(input, ledger, resolved.event, cut.KnownAt, eventTime, coverage, instances)
		if err != nil {
			return nil, err
		}
		return []ProcessEvalResult{step}, nil
	}
	lower, upper, ok := resolved.effective.bounds()
	if !ok {
		return nil, fmt.Errorf("%w: event %q has invalid effective interval", ErrInvalidInput, resolved.event.ID)
	}
	candidates := replayUncertainCandidateTimes(input, lower, upper)
	steps := make([]ProcessEvalResult, 0, len(candidates))
	for _, candidate := range candidates {
		step, err := evaluateReplayEventAt(input, ledger, resolved.event, cut.KnownAt, candidate, coverage, instances)
		if err != nil {
			if errors.Is(err, ErrBitemporalOrderAmbiguous) {
				return nil, fmt.Errorf("%w: event %q guard evidence is unresolved at %s within [%s,%s] (%w)",
					ErrBitemporalOrderAmbiguous, resolved.event.ID, candidate.Format(time.RFC3339Nano),
					lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano), err)
			}
			return nil, err
		}
		steps = append(steps, step)
	}
	if err := validateReplayUncertainStability(resolved.event.ID, lower, upper, steps); err != nil {
		return nil, err
	}
	return steps, nil
}

func evaluateReplayEventAt(
	input ProcessReplayInput,
	ledger SpaceLedger,
	event ProcessEvent,
	knownAt time.Time,
	effectiveAt time.Time,
	coverage InputCoverage,
	instances []ProcessInstance,
) (ProcessEvalResult, error) {
	eventCut := BitemporalCut{KnownAt: knownAt}
	if !effectiveAt.IsZero() {
		eventCut.EffectiveAt = effectiveAt
	}
	filtered, err := FilterLedgerBitemporal(ledger, eventCut, input.LedgerRecords)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	facts, err := EvaluateSpace(input.Ontology, input.Baseline, filtered, input.EvalOptions)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	step, err := EvaluateProcess(ProcessEvalInput{
		Manifest:         input.Manifest,
		Facts:            facts,
		PartOf:           input.PartOf,
		Coverage:         coverage,
		Instances:        instances,
		Events:           []ProcessEvent{event},
		Transitions:      input.Transitions,
		PerspectiveID:    input.PerspectiveID,
		StaticExclusions: input.StaticExclusions,
	})
	if err != nil {
		return ProcessEvalResult{}, err
	}
	attachReplaySupportingClaims(&step, facts, filtered, event.ID, input.EvalOptions.AsOfSeq, input.Manifest, input.Transitions)
	return step, nil
}

// replayUncertainCandidateTimes returns representative effective instants
// covering every validity segment of the uncertain occurrence interval, so a
// transition is only admitted when its guard holds for every possible time.
func replayUncertainCandidateTimes(input ProcessReplayInput, lower, upper time.Time) []time.Time {
	set := map[time.Time]bool{lower: true, upper: true}
	for _, record := range input.LedgerRecords {
		if record.Effective == nil {
			continue
		}
		interval, err := NormalizeEffectiveInterval(*record.Effective)
		if err != nil {
			continue
		}
		recLower, recUpper, ok := interval.bounds()
		if !ok || recUpper.Before(lower) || upper.Before(recLower) {
			continue
		}
		if lower.Before(recLower) && !upper.Before(recLower) {
			set[recLower] = true
		}
		if !recUpper.Before(lower) && !upper.Before(recUpper) {
			set[recUpper] = true
		}
		after := recUpper.Add(time.Nanosecond)
		if lower.Before(after) && !upper.Before(after) {
			set[after] = true
		}
	}
	out := make([]time.Time, 0, len(set))
	for candidate := range set {
		out = append(out, candidate)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func validateReplayUncertainStability(eventID string, lower, upper time.Time, steps []ProcessEvalResult) error {
	if len(steps) == 0 {
		return fmt.Errorf("%w: event %q uncertain interval [%s,%s] produced no evaluation steps",
			ErrBitemporalOrderAmbiguous, eventID, lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano))
	}
	baseline := replayStepSignature(steps[0])
	for _, step := range steps[1:] {
		if replayStepSignature(step) != baseline {
			return fmt.Errorf("%w: event %q guard outcome varies across uncertain interval [%s,%s]",
				ErrBitemporalOrderAmbiguous, eventID, lower.Format(time.RFC3339Nano), upper.Format(time.RFC3339Nano))
		}
	}
	return nil
}

func replayStepSignature(step ProcessEvalResult) string {
	projections := make([]string, 0, len(step.Projections))
	for _, projection := range step.Projections {
		projections = append(projections, strings.Join([]string{
			projection.DedupKey(), projection.NextStateID, string(projection.GuardTruth.Effective()),
			projection.InputCoverage.Outcome, projection.InputCoverage.Reason,
		}, "\x1f"))
	}
	sort.Strings(projections)
	guards := make([]string, 0, len(step.GuardTruth))
	for id, truth := range step.GuardTruth {
		guards = append(guards, id+"\x1f"+string(truth.Effective()))
	}
	sort.Strings(guards)
	return strings.Join(projections, "\x1e") + "\x1d" + strings.Join(guards, "\x1e")
}

func mergeReplayEventSteps(steps []ProcessEvalResult) ProcessEvalResult {
	if len(steps) == 1 {
		return steps[0]
	}
	merged := steps[0]
	merged.GuardTruth = make(map[string]GuardTruth, len(steps[0].GuardTruth))
	for id, truth := range steps[0].GuardTruth {
		merged.GuardTruth[id] = truth
	}
	merged.Projections = append([]TransitionProjection(nil), steps[0].Projections...)
	held := append([]string(nil), steps[0].HeldCandidates...)
	disputed := append([]string(nil), steps[0].DisputedRootObsIDs...)
	for _, step := range steps[1:] {
		for id, truth := range step.GuardTruth {
			merged.GuardTruth[id] = truth
		}
		if step.Conflict {
			merged.Conflict = true
		}
		held = append(held, step.HeldCandidates...)
		disputed = append(disputed, step.DisputedRootObsIDs...)
		for i := range merged.Projections {
			for _, projection := range step.Projections {
				if projection.DedupKey() == merged.Projections[i].DedupKey() {
					merged.Projections[i].SupportingClaimIDs = mergeReplayStrings(
						merged.Projections[i].SupportingClaimIDs, projection.SupportingClaimIDs)
					break
				}
			}
		}
	}
	merged.HeldCandidates = sortedReplaySliceSet(held)
	merged.DisputedRootObsIDs = sortedReplaySliceSet(disputed)
	return merged
}

func sortedReplaySliceSet(values []string) []string {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return sortedReplaySet(set)
}

func cloneReplayInstances(instances []ProcessInstance) []ProcessInstance {
	out := make([]ProcessInstance, len(instances))
	for i, instance := range instances {
		copied := instance
		copied.States = make(map[string]string, len(instance.States))
		for dimension, state := range instance.States {
			copied.States[dimension] = state
		}
		out[i] = copied
	}
	return out
}

func updateReplayInstanceStates(instances []ProcessInstance, instanceID, dimension, nextState string) {
	if instanceID == "" || dimension == "" {
		return
	}
	for i := range instances {
		if instances[i].ID == instanceID {
			if instances[i].States == nil {
				instances[i].States = make(map[string]string)
			}
			instances[i].States[dimension] = nextState
			return
		}
	}
}

func resolvedReplayBusinessTime(resolved resolvedReplayEvent, cut BitemporalCut) time.Time {
	if resolved.hasEffective {
		if lower, _, ok := resolved.effective.bounds(); ok {
			return lower
		}
	}
	if !cut.EffectiveAt.IsZero() {
		return cut.EffectiveAt
	}
	if !cut.EffectiveFrom.IsZero() {
		return cut.EffectiveFrom
	}
	if !cut.EffectiveTo.IsZero() {
		return cut.EffectiveTo
	}
	return time.Time{}
}

func attachReplaySupportingClaims(
	result *ProcessEvalResult,
	facts EvalSnapshot,
	ledger SpaceLedger,
	eventID string,
	asOfSeq uint64,
	manifest SemanticManifest,
	transitions []ProcessTransitionSpec,
) {
	if result == nil || len(result.Projections) == 0 {
		return
	}
	claimsByFactKey := replayClaimsByFactKey(ledger, asOfSeq)
	claimSet := replayMatchingClaims(facts, eventID, ledger, asOfSeq, claimsByFactKey)
	negated := replayWinningNegatedPremises(manifest, transitions, result.Projections, facts, eventID)
	for claimID := range replayRefutingClaims(facts, eventID, ledger, asOfSeq, claimsByFactKey, negated) {
		claimSet[claimID] = true
	}
	if len(claimSet) == 0 {
		return
	}
	claims := sortedReplaySet(claimSet)
	for i := range result.Projections {
		result.Projections[i].SupportingClaimIDs = mergeReplayStrings(result.Projections[i].SupportingClaimIDs, claims)
	}
}

// replayNegatedGuardPremises distinguishes grounded negated premises (predicate
// plus fully bound arguments) from wildcard premises whose variables cannot be
// bound by the head or positive premises. Wildcards retain the predicate/arity
// fallback; grounded premises only cite refutations of the exact tested tuple.
type replayNegatedGuardPremises struct {
	grounded map[string]bool
	wildcard map[string]bool
}

func replayWinningNegatedPremises(
	manifest SemanticManifest,
	transitions []ProcessTransitionSpec,
	projections []TransitionProjection,
	facts EvalSnapshot,
	eventID string,
) replayNegatedGuardPremises {
	out := replayNegatedGuardPremises{
		grounded: make(map[string]bool),
		wildcard: make(map[string]bool),
	}
	specs := make(map[string]ProcessTransitionSpec, len(transitions))
	for _, transition := range transitions {
		specs[transition.ID] = transition
	}
	ctx := &processEvalContext{manifest: manifest, guardPrograms: make(map[string]processGuardProgram)}
	for _, projection := range projections {
		spec, ok := specs[projection.RuleID]
		if !ok || strings.TrimSpace(spec.GuardRuleID) == "" {
			continue
		}
		if _, err := guardProgram(ctx, spec.GuardRuleID); err != nil {
			continue
		}
		grounded, wildcard := replayGuardNegatedPremises(manifest, spec.GuardRuleID, facts, eventID)
		for key := range grounded {
			out.grounded[key] = true
		}
		for key := range wildcard {
			out.wildcard[key] = true
		}
	}
	return out
}

type replayGuardBinding map[string]ast.Constant

func replayGuardNegatedPremises(
	manifest SemanticManifest,
	guardID string,
	facts EvalSnapshot,
	eventID string,
) (map[string]bool, map[string]bool) {
	grounded := make(map[string]bool)
	wildcard := make(map[string]bool)
	clauses := replayGuardClauses(manifest, guardID)
	if len(clauses) == 0 {
		return grounded, wildcard
	}
	initial, ok := replayGuardInitialBinding(clauses[0], eventID)
	if !ok {
		return grounded, wildcard
	}
	atoms := replayGuardDerivableAtoms(clauses, replayGuardBaseAtoms(facts))
	solutions := replaySolveClauseAgainstAtoms(clauses[0], initial, atoms)
	replayCollectClauseNegations(clauses[0], solutions, atoms, grounded, wildcard)
	return grounded, wildcard
}

func replayGuardClauses(manifest SemanticManifest, guardID string) []ast.Clause {
	definition, ok := manifest.ResolveExecutableDefinition(guardID)
	if !ok || definition.Rule == nil {
		return nil
	}
	rules := collectGuardRules(manifest, *definition.Rule)
	clauses := make([]ast.Clause, 0, len(rules))
	for _, rule := range rules {
		unit, err := parseSourceUnit(rule.MangleClause)
		if err != nil || len(unit.Clauses) == 0 {
			continue
		}
		clauses = append(clauses, unit.Clauses[0])
	}
	return clauses
}

func replayGuardInitialBinding(clause ast.Clause, eventID string) (replayGuardBinding, bool) {
	binding := make(replayGuardBinding)
	if len(clause.Head.Args) == 0 {
		return binding, true
	}
	switch head := clause.Head.Args[0].(type) {
	case ast.Variable:
		binding[head.Symbol] = ast.String(eventID)
	case ast.Constant:
		if replayConstantString(head) != eventID {
			return nil, false
		}
	default:
		return nil, false
	}
	return binding, true
}

func replayConstantString(value ast.Constant) string {
	if raw, err := value.StringValue(); err == nil {
		return raw
	}
	return value.String()
}

func replayConstantKey(value ast.Constant) string {
	return fmt.Sprintf("%d:%s", value.Type, replayConstantString(value))
}

func replayTermConstant(term ast.BaseTerm, binding replayGuardBinding) (ast.Constant, bool) {
	switch value := term.(type) {
	case ast.Constant:
		return value, true
	case ast.Variable:
		bound, ok := binding[value.Symbol]
		if !ok {
			return ast.Constant{}, false
		}
		return bound, true
	default:
		return ast.Constant{}, false
	}
}

func replayGroundAtomTypedArgs(atom ast.Atom, binding replayGuardBinding) ([]ast.Constant, bool) {
	args := make([]ast.Constant, len(atom.Args))
	for i, arg := range atom.Args {
		value, ok := replayTermConstant(arg, binding)
		if !ok {
			return nil, false
		}
		args[i] = value
	}
	return args, true
}

func replayGroundAtomStringArgs(atom ast.Atom, binding replayGuardBinding) ([]string, bool) {
	typed, ok := replayGroundAtomTypedArgs(atom, binding)
	if !ok {
		return nil, false
	}
	args := make([]string, len(typed))
	for i, value := range typed {
		args[i] = replayConstantString(value)
	}
	return args, true
}

func replayTypedAtomKey(predicate string, args []ast.Constant) string {
	var builder strings.Builder
	builder.WriteString(predicate)
	builder.WriteByte('(')
	for i, arg := range args {
		if i > 0 {
			builder.WriteByte(',')
		}
		fmt.Fprintf(&builder, "%d:%q", arg.Type, replayConstantString(arg))
	}
	builder.WriteByte(')')
	return builder.String()
}

type replayGroundAtom struct {
	predicate string
	args      []ast.Constant
	negated   map[string]bool
}

type replayGroundAtomSet struct {
	byKey   map[string]*replayGroundAtom
	ordered []*replayGroundAtom
}

func newReplayGroundAtomSet() *replayGroundAtomSet {
	return &replayGroundAtomSet{byKey: make(map[string]*replayGroundAtom)}
}

func replayGroundAtomAdd(atoms *replayGroundAtomSet, predicate string, args []ast.Constant, negated map[string]bool) bool {
	key := replayTypedAtomKey(predicate, args)
	if existing, ok := atoms.byKey[key]; ok {
		changed := false
		for negKey := range negated {
			if !existing.negated[negKey] {
				existing.negated[negKey] = true
				changed = true
			}
		}
		return changed
	}
	copiedNegated := make(map[string]bool, len(negated))
	for negKey := range negated {
		copiedNegated[negKey] = true
	}
	atom := &replayGroundAtom{
		predicate: predicate,
		args:      append([]ast.Constant(nil), args...),
		negated:   copiedNegated,
	}
	atoms.byKey[key] = atom
	atoms.ordered = append(atoms.ordered, atom)
	return true
}

func replayGroundAtomContains(atoms *replayGroundAtomSet, predicate string, args []ast.Constant) bool {
	_, ok := atoms.byKey[replayTypedAtomKey(predicate, args)]
	return ok
}

func replayGroundAtomNegatedProvenance(atoms *replayGroundAtomSet, predicate string, args []ast.Constant) map[string]bool {
	atom, ok := atoms.byKey[replayTypedAtomKey(predicate, args)]
	if !ok {
		return nil
	}
	return atom.negated
}

func replayGuardBaseAtoms(facts EvalSnapshot) *replayGroundAtomSet {
	atoms := newReplayGroundAtomSet()
	for _, fact := range facts.OrderedFacts {
		if !factIsAdjudicatedSafe(facts, fact) {
			continue
		}
		predicate, args := confirmedProjection(fact.Predicate, fact.Args)
		typed := make([]ast.Constant, len(args))
		for i, arg := range args {
			typed[i] = ast.String(arg)
		}
		replayGroundAtomAdd(atoms, predicate, typed, nil)
	}
	return atoms
}

func replayGuardDerivableAtoms(clauses []ast.Clause, atoms *replayGroundAtomSet) *replayGroundAtomSet {
	if len(clauses) <= 1 {
		return atoms
	}
	helpers := clauses[1:]
	predToStratum, ok := replayHelperStrata(helpers)
	if !ok {
		replayDeriveGuardAtoms(helpers, atoms)
		return atoms
	}
	byStratum := make(map[int][]ast.Clause)
	maxStratum := -1
	for _, clause := range helpers {
		stratum, found := predToStratum[clause.Head.Predicate]
		if !found {
			continue
		}
		byStratum[stratum] = append(byStratum[stratum], clause)
		if stratum > maxStratum {
			maxStratum = stratum
		}
	}
	for stratum := 0; stratum <= maxStratum; stratum++ {
		if len(byStratum[stratum]) > 0 {
			replayDeriveGuardAtoms(byStratum[stratum], atoms)
		}
	}
	return atoms
}

func replayHelperStrata(clauses []ast.Clause) (map[ast.PredicateSym]int, bool) {
	idb := make(map[ast.PredicateSym]struct{}, len(clauses))
	for _, clause := range clauses {
		idb[clause.Head.Predicate] = struct{}{}
	}
	program := analysis.Program{
		EdbPredicates: make(map[ast.PredicateSym]struct{}),
		IdbPredicates: idb,
		Rules:         clauses,
	}
	_, predToStratum, err := analysis.Stratify(program)
	if err != nil {
		return nil, false
	}
	return predToStratum, true
}

func replayDeriveGuardAtoms(clauses []ast.Clause, atoms *replayGroundAtomSet) {
	for {
		changed := false
		for _, clause := range clauses {
			solutions := replaySolveClauseAgainstAtoms(clause, nil, atoms)
			for _, binding := range solutions {
				args, ok := replayGroundAtomTypedArgs(clause.Head, binding)
				if !ok {
					continue
				}
				provenance := replayClauseNegatedProvenance(clause, binding, atoms)
				if replayGroundAtomAdd(atoms, clause.Head.Predicate.Symbol, args, provenance) {
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
}

func replaySolveClauseAgainstAtoms(clause ast.Clause, initial replayGuardBinding, atoms *replayGroundAtomSet) []replayGuardBinding {
	bindings := []replayGuardBinding{initial}
	if bindings[0] == nil {
		bindings[0] = make(replayGuardBinding)
	}
	for _, premise := range clause.Premises {
		next, ok := replayApplyGuardPremise(premise, bindings, atoms)
		if !ok {
			return nil
		}
		bindings = replayDedupeGuardBindings(next)
		if len(bindings) == 0 {
			return nil
		}
	}
	return bindings
}

func replayApplyGuardPremise(premise ast.Term, bindings []replayGuardBinding, atoms *replayGroundAtomSet) ([]replayGuardBinding, bool) {
	var next []replayGuardBinding
	switch typed := premise.(type) {
	case ast.Atom:
		for _, binding := range bindings {
			if typed.Predicate.IsBuiltin() {
				next = append(next, replayApplyGuardBuiltin(typed, binding)...)
				continue
			}
			next = append(next, replayMatchPositiveAtom(typed, binding, atoms)...)
		}
	case ast.NegAtom:
		for _, binding := range bindings {
			if typed.Atom.Predicate.IsBuiltin() {
				if replayNegatedBuiltinHolds(typed.Atom, binding) {
					next = append(next, binding)
				}
				continue
			}
			if replayNegatedPremiseHolds(typed.Atom, binding, atoms) {
				next = append(next, binding)
			}
		}
	case ast.Eq:
		for _, binding := range bindings {
			next = append(next, replayApplyGuardEq(typed, binding)...)
		}
	case ast.Ineq:
		for _, binding := range bindings {
			if replayGuardIneqHolds(typed, binding) {
				next = append(next, binding)
			}
		}
	default:
		return nil, false
	}
	return next, true
}

func replayGuardSubst(binding replayGuardBinding) (unionfind.UnionFind, error) {
	if len(binding) == 0 {
		return unionfind.New(), nil
	}
	variables := make([]string, 0, len(binding))
	for variable := range binding {
		variables = append(variables, variable)
	}
	sort.Strings(variables)
	vars := make([]ast.Variable, len(variables))
	values := make([]ast.BaseTerm, len(variables))
	for i, variable := range variables {
		vars[i] = ast.Variable{Symbol: variable}
		values[i] = binding[variable]
	}
	return unionfind.InitVars(vars, values)
}

func replayBindingFromSubst(subst unionfind.UnionFind, fallback replayGuardBinding) replayGuardBinding {
	out := replayCloneBinding(fallback)
	list := subst.AsConstSubstList()
	for _, variable := range list.Domain() {
		if constant, ok := list.Get(variable).(ast.Constant); ok {
			out[variable.Symbol] = constant
		}
	}
	return out
}

func replayApplyGuardEq(eq ast.Eq, binding replayGuardBinding) []replayGuardBinding {
	subst, err := replayGuardSubst(binding)
	if err != nil {
		return nil
	}
	left, right, err := functional.EvalBaseTermPair(eq.Left, eq.Right, subst)
	if err != nil {
		return nil
	}
	next, err := unionfind.UnifyTermsExtend([]ast.BaseTerm{left}, []ast.BaseTerm{right}, subst)
	if err != nil {
		return nil
	}
	return []replayGuardBinding{replayBindingFromSubst(next, binding)}
}

func replayGuardIneqHolds(ineq ast.Ineq, binding replayGuardBinding) bool {
	subst, err := replayGuardSubst(binding)
	if err != nil {
		return false
	}
	left, right, err := functional.EvalBaseTermPair(ineq.Left, ineq.Right, subst)
	if err != nil {
		return false
	}
	for _, term := range []ast.BaseTerm{left, right} {
		if _, ok := term.(ast.Constant); !ok {
			return false
		}
	}
	if _, err := unionfind.UnifyTermsExtend([]ast.BaseTerm{left}, []ast.BaseTerm{right}, subst); err != nil {
		return true
	}
	return false
}

func replayApplyGuardBuiltin(atom ast.Atom, binding replayGuardBinding) []replayGuardBinding {
	subst, err := replayGuardSubst(binding)
	if err != nil {
		return nil
	}
	evaluated, err := functional.EvalAtom(atom, subst)
	if err != nil {
		return nil
	}
	ok, substs, err := builtin.Decide(evaluated, &subst)
	if err != nil || !ok {
		return nil
	}
	out := make([]replayGuardBinding, 0, len(substs))
	for _, next := range substs {
		if next == nil {
			continue
		}
		out = append(out, replayBindingFromSubst(*next, binding))
	}
	return out
}

func replayNegatedBuiltinHolds(atom ast.Atom, binding replayGuardBinding) bool {
	subst, err := replayGuardSubst(binding)
	if err != nil {
		return false
	}
	evaluated, err := functional.EvalAtom(atom, subst)
	if err != nil {
		return false
	}
	ok, _, err := builtin.Decide(evaluated, &subst)
	if err != nil {
		return false
	}
	return !ok
}

func replayMatchPositiveAtom(atom ast.Atom, binding replayGuardBinding, atoms *replayGroundAtomSet) []replayGuardBinding {
	matches := make([]replayGuardBinding, 0)
	for _, ground := range atoms.ordered {
		if ground.predicate != atom.Predicate.Symbol || len(ground.args) != len(atom.Args) {
			continue
		}
		if next, ok := replayUnifyTermArgsCopy(atom.Args, ground.args, binding); ok {
			matches = append(matches, next)
		}
	}
	return matches
}

func replayNegatedPremiseHolds(atom ast.Atom, binding replayGuardBinding, atoms *replayGroundAtomSet) bool {
	args, complete := replayGroundAtomTypedArgs(atom, binding)
	if !complete {
		return true
	}
	return !replayGroundAtomContains(atoms, atom.Predicate.Symbol, args)
}

func replayUnifyTermArgsCopy(terms []ast.BaseTerm, values []ast.Constant, binding replayGuardBinding) (replayGuardBinding, bool) {
	if len(terms) != len(values) {
		return nil, false
	}
	next := replayCloneBinding(binding)
	for i, term := range terms {
		switch typed := term.(type) {
		case ast.Constant:
			if !typed.Equals(values[i]) {
				return nil, false
			}
		case ast.Variable:
			if bound, ok := next[typed.Symbol]; ok {
				if !bound.Equals(values[i]) {
					return nil, false
				}
				continue
			}
			next[typed.Symbol] = values[i]
		default:
			return nil, false
		}
	}
	return next, true
}

func replayCloneBinding(binding replayGuardBinding) replayGuardBinding {
	cloned := make(replayGuardBinding, len(binding))
	for variable, value := range binding {
		cloned[variable] = value
	}
	return cloned
}

func replayDedupeGuardBindings(bindings []replayGuardBinding) []replayGuardBinding {
	if len(bindings) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(bindings))
	out := make([]replayGuardBinding, 0, len(bindings))
	for _, binding := range bindings {
		key := replayBindingKey(binding)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, binding)
	}
	sort.Slice(out, func(i, j int) bool {
		return replayBindingKey(out[i]) < replayBindingKey(out[j])
	})
	return out
}

func replayBindingKey(binding replayGuardBinding) string {
	if len(binding) == 0 {
		return ""
	}
	variables := make([]string, 0, len(binding))
	for variable := range binding {
		variables = append(variables, variable)
	}
	sort.Strings(variables)
	var builder strings.Builder
	for _, variable := range variables {
		builder.WriteString(variable)
		builder.WriteByte('=')
		builder.WriteString(replayConstantKey(binding[variable]))
		builder.WriteByte('\x00')
	}
	return builder.String()
}

func replayCollectClauseNegations(
	clause ast.Clause,
	bindings []replayGuardBinding,
	atoms *replayGroundAtomSet,
	grounded map[string]bool,
	wildcard map[string]bool,
) {
	for _, binding := range bindings {
		for _, premise := range clause.Premises {
			switch typed := premise.(type) {
			case ast.Atom:
				if typed.Predicate.IsBuiltin() {
					continue
				}
				args, complete := replayGroundAtomTypedArgs(typed, binding)
				if !complete {
					continue
				}
				for negKey := range replayGroundAtomNegatedProvenance(atoms, typed.Predicate.Symbol, args) {
					grounded[negKey] = true
				}
			case ast.NegAtom:
				if typed.Atom.Predicate.IsBuiltin() {
					continue
				}
				args, complete := replayGroundAtomStringArgs(typed.Atom, binding)
				if !complete {
					wildcard[predicateArityKey(typed.Atom.Predicate.Symbol, typed.Atom.Predicate.Arity)] = true
					continue
				}
				grounded[CanonicalFactKey(typed.Atom.Predicate.Symbol, args)] = true
			}
		}
	}
}

func replayClauseNegatedProvenance(clause ast.Clause, binding replayGuardBinding, atoms *replayGroundAtomSet) map[string]bool {
	provenance := make(map[string]bool)
	for _, premise := range clause.Premises {
		switch typed := premise.(type) {
		case ast.Atom:
			if typed.Predicate.IsBuiltin() {
				continue
			}
			args, ok := replayGroundAtomTypedArgs(typed, binding)
			if !ok {
				continue
			}
			for negKey := range replayGroundAtomNegatedProvenance(atoms, typed.Predicate.Symbol, args) {
				provenance[negKey] = true
			}
		case ast.NegAtom:
			if typed.Atom.Predicate.IsBuiltin() {
				continue
			}
			args, ok := replayGroundAtomStringArgs(typed.Atom, binding)
			if !ok {
				continue
			}
			provenance[CanonicalFactKey(typed.Atom.Predicate.Symbol, args)] = true
		}
	}
	return provenance
}

func replayRefutingClaims(
	facts EvalSnapshot,
	eventID string,
	ledger SpaceLedger,
	asOfSeq uint64,
	claimsByFactKey map[string][]string,
	negated replayNegatedGuardPremises,
) map[string]bool {
	if len(negated.grounded) == 0 && len(negated.wildcard) == 0 {
		return nil
	}
	claimRoots := make(map[string]map[string]bool)
	claimSet := make(map[string]bool)
	for _, fact := range facts.OrderedFacts {
		if len(fact.RefutingRootObsIDs) == 0 || !replayFactReferencesEvent(fact, eventID) {
			continue
		}
		if !replayFactMatchesNegatedGuard(fact, negated) {
			continue
		}
		factKey := fact.FactKey
		if factKey == "" {
			factKey = CanonicalFactKey(fact.Predicate, fact.Args)
		}
		for _, claimID := range claimsByFactKey[factKey] {
			claim, ok := ledger.Claims[claimID]
			if !ok || claim.Polarity != PolarityNegative {
				continue
			}
			if replayClaimRootsOverlap(ledger, asOfSeq, claimID, fact.RefutingRootObsIDs, claimRoots) {
				claimSet[claimID] = true
			}
		}
	}
	return claimSet
}

func replayFactMatchesNegatedGuard(fact GroundedFact, negated replayNegatedGuardPremises) bool {
	if replayNegatedFactMatches(fact.Predicate, fact.Args, negated) {
		return true
	}
	predicate, args := confirmedProjection(fact.Predicate, fact.Args)
	return replayNegatedFactMatches(predicate, args, negated)
}

func replayNegatedFactMatches(predicate string, args []string, negated replayNegatedGuardPremises) bool {
	if negated.grounded[CanonicalFactKey(predicate, args)] {
		return true
	}
	return negated.wildcard[predicateArityKey(predicate, len(args))]
}

func replayClaimsByFactKey(ledger SpaceLedger, asOfSeq uint64) map[string][]string {
	mentions := ResolveCanonicalMentions(ledger, asOfSeq)
	claimsByFactKey := make(map[string][]string)
	for id, claim := range ledger.Claims {
		if !evidenceWithinSeq(claim.Seq, asOfSeq) || !IsClaimActive(ledger, id, asOfSeq) {
			continue
		}
		key := CanonicalFactKey(claim.Predicate, canonicalClaimArgs(claim, mentions))
		claimsByFactKey[key] = append(claimsByFactKey[key], id)
	}
	return claimsByFactKey
}

func replayMatchingClaims(facts EvalSnapshot, eventID string, ledger SpaceLedger, asOfSeq uint64, claimsByFactKey map[string][]string) map[string]bool {
	claimRoots := make(map[string]map[string]bool)
	claimSet := make(map[string]bool)
	for _, fact := range facts.OrderedFacts {
		if fact.Status != StatusSupported || !replayFactReferencesEvent(fact, eventID) {
			continue
		}
		factKey := fact.FactKey
		if factKey == "" {
			factKey = CanonicalFactKey(fact.Predicate, fact.Args)
		}
		for _, claimID := range claimsByFactKey[factKey] {
			claim, ok := ledger.Claims[claimID]
			if !ok || claim.Polarity != PolarityPositive {
				continue
			}
			if replayClaimSupportsFact(ledger, asOfSeq, claimID, fact, claimRoots) {
				claimSet[claimID] = true
			}
		}
	}
	return claimSet
}

func replayClaimSupportsFact(ledger SpaceLedger, asOfSeq uint64, claimID string, fact GroundedFact, claimRoots map[string]map[string]bool) bool {
	return replayClaimRootsOverlap(ledger, asOfSeq, claimID, fact.SupportingRootObsIDs, claimRoots)
}

func replayClaimRootsOverlap(ledger SpaceLedger, asOfSeq uint64, claimID string, targetRoots []string, claimRoots map[string]map[string]bool) bool {
	if len(targetRoots) == 0 {
		return true
	}
	roots, ok := claimRoots[claimID]
	if !ok {
		claim := ledger.Claims[claimID]
		roots = make(map[string]bool)
		for _, root := range ResolveIndependentRoots(ledger, claim.ObsID, asOfSeq) {
			roots[root] = true
		}
		claimRoots[claimID] = roots
	}
	for _, root := range targetRoots {
		if roots[root] {
			return true
		}
	}
	return false
}

func replayFactReferencesEvent(fact GroundedFact, eventID string) bool {
	if fact.Predicate == "effective_at" && len(fact.Args) > 0 && fact.Args[0] == eventID {
		return true
	}
	for _, arg := range fact.Args {
		if arg == eventID {
			return true
		}
	}
	return false
}

func mergeReplayStrings(a, b []string) []string {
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
	sort.Strings(out)
	return out
}

func sortedReplaySet(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
