package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type EvalOutcomeStatus string

const (
	EvalComplete                 EvalOutcomeStatus = "COMPLETE"
	EvalIncompleteBudgetExceeded EvalOutcomeStatus = "INCOMPLETE_BUDGET_EXCEEDED"
	EvalDelegatedToNib           EvalOutcomeStatus = "DELEGATED_TO_NIB"
)

type UnionFact struct {
	Predicate            string   `json:"predicate"`
	Args                 []string `json:"args"`
	SupportingRootObsIDs []string `json:"supporting_root_obs_ids,omitempty"`
	RefutingRootObsIDs   []string `json:"refuting_root_obs_ids,omitempty"`
}

type UnionEvalResult struct {
	Status           EvalOutcomeStatus `json:"status"`
	Publishable      bool              `json:"publishable"`
	Manifest         SnapshotManifest  `json:"manifest"`
	Usage            BudgetUsage       `json:"usage"`
	Snapshot         *EvalSnapshot     `json:"snapshot,omitempty"`
	DelegationTaskID string            `json:"delegation_task_id,omitempty"`
	RetryHint        string            `json:"retry_hint,omitempty"`
}

type RevalidationVerdict string

const (
	VerdictValid            RevalidationVerdict = "VALID"
	VerdictStaleMustReeval  RevalidationVerdict = "STALE_MUST_REEVAL"
	VerdictPermissionDenied RevalidationVerdict = "PERMISSION_DENIED"
)

type AsyncEvalResult struct {
	PriorManifest       SnapshotManifest `json:"prior_manifest"`
	ReplayManifest      SnapshotManifest `json:"replay_manifest,omitempty"`
	ReferencedEntityIDs []string         `json:"referenced_entity_ids"`
	Snapshot            *EvalSnapshot    `json:"snapshot,omitempty"`
}

// NibReplayInput is the authorized, versioned evaluation input captured at
// handoff. It is self-contained so a worker can resolve the exact prefix and
// ontology even after the live graph or rules change.
type NibReplayInput struct {
	Request             ScopeRequest       `json:"request"`
	Manifest            SnapshotManifest   `json:"manifest"`
	SelectedEntities    []string           `json:"selected_entities,omitempty"`
	ImportedFactSources []string           `json:"imported_fact_sources,omitempty"`
	Facts               []SignedFactRecord `json:"facts,omitempty"`
	WithdrawnFacts      []SignedFactRecord `json:"withdrawn_facts,omitempty"`
	Ontology            EffectiveOntology  `json:"ontology"`
	ContentDigest       string             `json:"content_digest"`
}

// NibReplayResolver is implemented by adapters that persist captured replay
// inputs and resolve them by InputRef without re-reading live state.
type NibReplayResolver interface {
	ResolveNibReplayInput(inputRef string) (input NibReplayInput, found bool, err error)
}

// NibReplayDescriptor binds a nib handoff to retrievable, authorized input
// versions so a worker can replay the exact evaluation input.
type NibReplayDescriptor struct {
	ReplayID            string            `json:"replay_id"`
	InputRef            string            `json:"input_ref"`
	Request             ScopeRequest      `json:"request"`
	CatalogEpoch        uint64            `json:"catalog_epoch"`
	SpaceEpochs         map[string]uint64 `json:"space_epochs,omitempty"`
	RuleVersions        map[string]string `json:"rule_versions,omitempty"`
	ImportedFactSources []string          `json:"imported_fact_sources,omitempty"`
	SelectedEntities    []string          `json:"selected_entities,omitempty"`
	InputDigest         string            `json:"input_digest"`
	Complete            bool              `json:"complete"`
	TruncatedBy         string            `json:"truncated_by,omitempty"`
	CapturedInput       NibReplayInput    `json:"captured_input"`
}

type NibHandoffPayload struct {
	Manifest     SnapshotManifest    `json:"manifest"`
	Request      ScopeRequest        `json:"request"`
	InputRef     string              `json:"input_ref"`
	Replay       NibReplayDescriptor `json:"replay"`
	RuleVersions map[string]string   `json:"rule_versions,omitempty"` //nolint:tmgocheck // round-tripped handoff payload; omitempty avoids emitting JSON null rejected by decodeV2ValidatedBody
	RetryHint    string              `json:"retry_hint,omitempty"`
}

// NibDelegator is the frozen handoff SPI for asynchronous nib evaluation.
type NibDelegator interface {
	Delegate(payload NibHandoffPayload) (taskID string, err error)
}

type unionAccumulator struct {
	supporting map[string]bool
	refuting   map[string]bool
}

// MergeSignedFacts aligns signed facts by (predicate, canonical args) and merges
// supporting and refuting namespaced roots independently with deduplication.
func MergeSignedFacts(facts []SignedFactRecord) []UnionFact {
	merged := make(map[string]*unionAccumulator, len(facts))
	metas := make(map[string]factMeta, len(facts))
	for _, raw := range facts {
		fact := normalizeSignedFact(raw)
		key := CanonicalFactKey(fact.Predicate, fact.Args)
		acc := merged[key]
		if acc == nil {
			acc = &unionAccumulator{
				supporting: make(map[string]bool),
				refuting:   make(map[string]bool),
			}
			merged[key] = acc
			metas[key] = factMeta{predicate: fact.Predicate, args: slices.Clone(fact.Args)}
		}
		roots := normalizedUnionRoots(fact)
		if fact.Polarity == PolarityNegative {
			for _, root := range roots {
				acc.refuting[root] = true
			}
			continue
		}
		for _, root := range roots {
			acc.supporting[root] = true
		}
	}
	keys := slices.Sorted(maps.Keys(merged))
	out := make([]UnionFact, 0, len(keys))
	for _, key := range keys {
		acc := merged[key]
		out = append(out, UnionFact{
			Predicate:            metas[key].predicate,
			Args:                 slices.Clone(metas[key].args),
			SupportingRootObsIDs: sortedSetKeys(acc.supporting),
			RefutingRootObsIDs:   sortedSetKeys(acc.refuting),
		})
	}
	return out
}

func normalizedUnionRoots(fact SignedFactRecord) []string {
	roots := make([]string, 0, len(fact.NamespacedRoots))
	for _, raw := range fact.NamespacedRoots {
		root := raw
		if root == "" {
			continue
		}
		if !strings.Contains(root, "#") && fact.OriginSpacePath != "" {
			root = fact.OriginSpacePath + "#" + root
		}
		roots = append(roots, root)
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

// EvaluateCollectedScope evaluates a bounded collected scope under the three-state
// outcome contract. Only EvalComplete results are publishable.
func EvaluateCollectedScope(scope CollectedScope, delegator NibDelegator) (UnionEvalResult, error) {
	if err := validateCollectedScope(scope); err != nil {
		return UnionEvalResult{}, err
	}
	if !scope.Manifest.Complete {
		hint := budgetRetryHint(scope.Manifest, scope.Usage)
		return incompleteOrDelegated(scope, delegator, hint), nil
	}
	facts := MergeSignedFacts(scope.Facts)
	opts := EvalOptions{MaxCreatedFacts: scope.Manifest.Budget.MaxCreatedFacts}
	core, err := evaluateUnionCore(scope.Ontology, facts, opts)
	if err != nil {
		if errors.Is(err, ErrEvalFactLimitExceeded) {
			adjusted := incompleteScopeAfterEvalLimit(scope)
			return incompleteOrDelegated(adjusted, delegator, evalLimitRetryHint()), nil
		}
		return UnionEvalResult{}, err
	}
	historical := unionWithdrawalHistory(scope, &core)
	snapshot := assembleGroundedSnapshot(0, core, historical)
	return UnionEvalResult{
		Status:      EvalComplete,
		Publishable: true,
		Manifest:    scope.Manifest,
		Usage:       scope.Usage,
		Snapshot:    &snapshot,
	}, nil
}

func validateCollectedScope(scope CollectedScope) error {
	manifest := scope.Manifest
	if manifest.ScopeMode != ScopeModeRoots && manifest.ScopeMode != ScopeModeDirectory {
		return fmt.Errorf("%w: collected scope requires ROOTS or DIRECTORY manifest", ErrInvalidInput)
	}
	if _, err := NormalizeSpacePath(manifest.ViewerSpace); err != nil {
		return fmt.Errorf("%w: invalid manifest viewer space", ErrInvalidInput)
	}
	if err := validateManifestCoverage(manifest); err != nil {
		return err
	}
	if manifest.ScopeMode == ScopeModeRoots && len(manifest.RootEntityIDs) == 0 {
		return fmt.Errorf("%w: ROOTS manifest requires root_entity_ids", ErrInvalidInput)
	}
	if manifest.ScopeMode == ScopeModeDirectory && len(manifest.RootEntityIDs) != 0 {
		return fmt.Errorf("%w: DIRECTORY manifest forbids root_entity_ids", ErrInvalidInput)
	}
	return nil
}

func validateManifestCoverage(manifest SnapshotManifest) error {
	switch manifest.CoverageStatus {
	case ScopeCoverageComplete:
		if !manifest.Complete {
			return fmt.Errorf("%w: manifest coverage COMPLETE contradicts complete=false", ErrInvalidInput)
		}
	case ScopeCoverageIncompleteBudgetExceeded:
		if manifest.Complete {
			return fmt.Errorf("%w: manifest coverage INCOMPLETE_BUDGET_EXCEEDED contradicts complete=true", ErrInvalidInput)
		}
	default:
		return fmt.Errorf("%w: manifest coverage_status %q is invalid", ErrInvalidInput, manifest.CoverageStatus)
	}
	return nil
}

func incompleteScopeAfterEvalLimit(scope CollectedScope) CollectedScope {
	adjusted := scope
	adjusted.Manifest.Complete = false
	adjusted.Manifest.CoverageStatus = ScopeCoverageIncompleteBudgetExceeded
	adjusted.Manifest.TruncatedBy = "max_created_facts"
	adjusted.Usage.Truncated = true
	adjusted.Usage.TruncationReason = "max_created_facts"
	return adjusted
}

func unionWithdrawalHistory(scope CollectedScope, core *evalCoreResult) map[string]bool {
	historical := make(map[string]bool, len(scope.WithdrawnFacts))
	for _, raw := range scope.WithdrawnFacts {
		fact := normalizeSignedFact(raw)
		if !withdrawnFactWasGrounded(fact) {
			continue
		}
		key := CanonicalFactKey(fact.Predicate, fact.Args)
		historical[key] = true
		if _, exists := core.factMeta[key]; !exists {
			core.factMeta[key] = factMeta{predicate: fact.Predicate, args: slices.Clone(fact.Args)}
		}
	}
	return historical
}

func withdrawnFactWasGrounded(fact SignedFactRecord) bool {
	if strings.TrimSpace(fact.Predicate) == "" {
		return false
	}
	return len(normalizedUnionRoots(fact)) > 0
}

func incompleteOrDelegated(scope CollectedScope, delegator NibDelegator, retryHint string) UnionEvalResult {
	if delegator != nil {
		replay := buildNibReplayDescriptor(scope)
		payload := NibHandoffPayload{
			Manifest:     scope.Manifest,
			Request:      scope.Request,
			InputRef:     replay.InputRef,
			Replay:       replay,
			RuleVersions: maps.Clone(scope.Manifest.RuleVersions),
			RetryHint:    retryHint,
		}
		taskID, err := delegator.Delegate(payload)
		if err == nil && strings.TrimSpace(taskID) != "" {
			return UnionEvalResult{
				Status:           EvalDelegatedToNib,
				Publishable:      false,
				Manifest:         scope.Manifest,
				Usage:            scope.Usage,
				DelegationTaskID: strings.TrimSpace(taskID),
				RetryHint:        retryHint,
			}
		}
	}
	return UnionEvalResult{
		Status:      EvalIncompleteBudgetExceeded,
		Publishable: false,
		Manifest:    scope.Manifest,
		Usage:       scope.Usage,
		RetryHint:   retryHint,
	}
}

func buildNibReplayDescriptor(scope CollectedScope) NibReplayDescriptor {
	req := scope.Request
	req.RootEntityIDs = slices.Sorted(slices.Values(req.RootEntityIDs))
	replay := NibReplayDescriptor{
		Request:             req,
		CatalogEpoch:        scope.Manifest.CatalogEpoch,
		SpaceEpochs:         maps.Clone(scope.Manifest.SpaceEpochs),
		RuleVersions:        maps.Clone(scope.Manifest.RuleVersions),
		ImportedFactSources: slices.Clone(scope.ImportedFactSources),
		SelectedEntities:    slices.Clone(scope.SelectedEntities),
		InputDigest:         scope.Manifest.InputDigest,
		Complete:            scope.Manifest.Complete,
		TruncatedBy:         scope.Manifest.TruncatedBy,
	}
	slices.Sort(replay.ImportedFactSources)
	slices.Sort(replay.SelectedEntities)
	replay.CapturedInput = buildNibReplayInput(scope, req)
	replay.ReplayID = computeNibReplayID(replay)
	replay.InputRef = "erya://nib/replay/" + replay.ReplayID
	return replay
}

func buildNibReplayInput(scope CollectedScope, req ScopeRequest) NibReplayInput {
	input := NibReplayInput{
		Request:             req,
		Manifest:            cloneSnapshotManifest(scope.Manifest),
		SelectedEntities:    slices.Clone(scope.SelectedEntities),
		ImportedFactSources: slices.Clone(scope.ImportedFactSources),
		Facts:               cloneSignedFactRecords(scope.Facts),
		WithdrawnFacts:      cloneSignedFactRecords(scope.WithdrawnFacts),
		Ontology:            scope.Ontology,
	}
	slices.Sort(input.SelectedEntities)
	slices.Sort(input.ImportedFactSources)
	input.ContentDigest = computeNibReplayInputDigest(input)
	return input
}

func computeNibReplayInputDigest(input NibReplayInput) string {
	input.ContentDigest = ""
	raw, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func ResolveNibHandoffInput(payload NibHandoffPayload) (NibReplayInput, error) {
	replay := payload.Replay
	if replay.InputRef == "" || payload.InputRef != replay.InputRef {
		return NibReplayInput{}, fmt.Errorf("%w: nib handoff input_ref mismatch", ErrInvalidInput)
	}
	if replay.ReplayID == "" || replay.InputRef != "erya://nib/replay/"+replay.ReplayID {
		return NibReplayInput{}, fmt.Errorf("%w: nib handoff replay reference is malformed", ErrInvalidInput)
	}
	identity := replay
	identity.ReplayID = ""
	identity.InputRef = ""
	if computeNibReplayID(identity) != replay.ReplayID {
		return NibReplayInput{}, fmt.Errorf("%w: nib replay identity mismatch", ErrInvalidInput)
	}
	input := replay.CapturedInput
	if input.ContentDigest == "" || input.ContentDigest != computeNibReplayInputDigest(input) {
		return NibReplayInput{}, fmt.Errorf("%w: nib replay captured input digest mismatch", ErrInvalidInput)
	}
	if input.Manifest.InputDigest != replay.InputDigest ||
		input.Manifest.CatalogEpoch != replay.CatalogEpoch ||
		!maps.Equal(input.Manifest.SpaceEpochs, replay.SpaceEpochs) ||
		!maps.Equal(input.Manifest.RuleVersions, replay.RuleVersions) {
		return NibReplayInput{}, fmt.Errorf("%w: nib replay input does not bind descriptor versions", ErrInvalidInput)
	}
	return cloneNibReplayInput(input), nil
}

func cloneSnapshotManifest(manifest SnapshotManifest) SnapshotManifest {
	out := manifest
	out.RootEntityIDs = slices.Clone(manifest.RootEntityIDs)
	out.SpaceEpochs = maps.Clone(manifest.SpaceEpochs)
	out.RuleVersions = maps.Clone(manifest.RuleVersions)
	out.Budget = cloneEvalBudget(manifest.Budget)
	return out
}

func cloneSignedFactRecords(facts []SignedFactRecord) []SignedFactRecord {
	out := make([]SignedFactRecord, len(facts))
	for i, fact := range facts {
		out[i] = normalizeSignedFact(fact)
	}
	return out
}

func cloneNibReplayInput(input NibReplayInput) NibReplayInput {
	out := input
	out.Request = cloneScopeRequest(input.Request)
	out.Manifest = cloneSnapshotManifest(input.Manifest)
	out.SelectedEntities = slices.Clone(input.SelectedEntities)
	out.ImportedFactSources = slices.Clone(input.ImportedFactSources)
	out.Facts = cloneSignedFactRecords(input.Facts)
	out.WithdrawnFacts = cloneSignedFactRecords(input.WithdrawnFacts)
	return out
}

func cloneScopeRequest(req ScopeRequest) ScopeRequest {
	out := req
	out.RootEntityIDs = slices.Clone(req.RootEntityIDs)
	out.Budget = cloneEvalBudget(req.Budget)
	return out
}

func computeNibReplayID(replay NibReplayDescriptor) string {
	raw, err := json.Marshal(replay)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func budgetRetryHint(manifest SnapshotManifest, usage BudgetUsage) string {
	reason := usage.TruncationReason
	if reason == "" {
		reason = manifest.TruncatedBy
	}
	if reason == "" {
		reason = "budget_exceeded"
	}
	return fmt.Sprintf(
		"scope truncated by %s; increase the budget limit or narrow root_entity_ids/max_hops and retry",
		reason,
	)
}

func evalLimitRetryHint() string {
	return "evaluation exceeded max_created_facts; increase max_created_facts or narrow root_entity_ids/max_hops and retry"
}

// RevalidateAsyncResult guards application of late asynchronous nib results by
// verifying current caller permissions and snapshot manifest freshness.
func RevalidateAsyncResult(
	currentManifest SnapshotManifest,
	priorResult AsyncEvalResult,
	currentCat CatalogState,
	caller protocol.CallerPrincipal,
) (RevalidationVerdict, error) {
	if err := validateRevalidationInput(currentManifest, priorResult, caller); err != nil {
		return "", err
	}
	if !revalidationReadable(currentCat, caller, currentManifest, priorResult) {
		return VerdictPermissionDenied, nil
	}
	if priorResult.Snapshot == nil {
		return VerdictStaleMustReeval, nil
	}
	target, drift := revalidationTargetManifest(priorResult)
	if drift {
		return VerdictStaleMustReeval, nil
	}
	if manifestDrifted(currentManifest, target, currentCat.Generation > 0) {
		return VerdictStaleMustReeval, nil
	}
	return VerdictValid, nil
}

func revalidationTargetManifest(priorResult AsyncEvalResult) (SnapshotManifest, bool) {
	if !hasReplayManifest(priorResult.ReplayManifest) {
		return priorResult.PriorManifest, false
	}
	replay := priorResult.ReplayManifest
	if !replay.Complete {
		return SnapshotManifest{}, true
	}
	if manifestDrifted(replay, priorResult.PriorManifest, false) {
		return SnapshotManifest{}, true
	}
	return replay, false
}

func hasReplayManifest(manifest SnapshotManifest) bool {
	return manifest.ScopeMode != "" || manifest.ViewerSpace != "" || manifest.InputDigest != ""
}

func validateRevalidationInput(
	currentManifest SnapshotManifest,
	priorResult AsyncEvalResult,
	caller protocol.CallerPrincipal,
) error {
	if err := caller.Validate(); err != nil {
		return err
	}
	if err := validateRevalidationManifest(currentManifest, "current"); err != nil {
		return err
	}
	if err := validateRevalidationManifest(priorResult.PriorManifest, "prior"); err != nil {
		return err
	}
	if hasReplayManifest(priorResult.ReplayManifest) {
		return validateRevalidationManifest(priorResult.ReplayManifest, "replay")
	}
	return nil
}

func validateRevalidationManifest(manifest SnapshotManifest, label string) error {
	if manifest.ScopeMode != ScopeModeRoots && manifest.ScopeMode != ScopeModeDirectory {
		return fmt.Errorf("%w: %s manifest requires ROOTS or DIRECTORY scope mode", ErrInvalidInput, label)
	}
	if _, err := NormalizeSpacePath(manifest.ViewerSpace); err != nil {
		return fmt.Errorf("%w: invalid %s manifest viewer space", ErrInvalidInput, label)
	}
	if err := validateManifestCoverage(manifest); err != nil {
		return err
	}
	if manifest.ScopeMode == ScopeModeRoots && len(manifest.RootEntityIDs) == 0 {
		return fmt.Errorf("%w: %s ROOTS manifest requires root_entity_ids", ErrInvalidInput, label)
	}
	if manifest.ScopeMode == ScopeModeDirectory && len(manifest.RootEntityIDs) != 0 {
		return fmt.Errorf("%w: %s DIRECTORY manifest forbids root_entity_ids", ErrInvalidInput, label)
	}
	return nil
}

func revalidationReadable(
	currentCat CatalogState,
	caller protocol.CallerPrincipal,
	currentManifest SnapshotManifest,
	priorResult AsyncEvalResult,
) bool {
	if !callerCanReadSpace(currentCat, caller, currentManifest.ViewerSpace) {
		return false
	}
	if !callerCanReadSpace(currentCat, caller, priorResult.PriorManifest.ViewerSpace) {
		return false
	}
	for _, entityID := range priorResult.ReferencedEntityIDs {
		readable, err := entityReadableForCaller(currentCat, caller, currentManifest.ViewerSpace, entityID)
		if err != nil || !readable {
			return false
		}
	}
	return true
}

func callerCanReadSpace(cat CatalogState, caller protocol.CallerPrincipal, space string) bool {
	perm, err := EffectivePermissions(cat, caller, space)
	return err == nil && perm.Has(PermRead)
}

func manifestDrifted(current, prior SnapshotManifest, versionedCatalog bool) bool {
	if !current.Complete {
		return true
	}
	if current.ScopeMode != prior.ScopeMode ||
		current.ViewerSpace != prior.ViewerSpace ||
		current.CaseID != prior.CaseID ||
		current.ExpandHops != prior.ExpandHops ||
		!sameRootEntitySet(current.RootEntityIDs, prior.RootEntityIDs) ||
		budgetShrank(current.Budget, prior.Budget) {
		return true
	}
	if prior.Complete {
		return current.CatalogEpoch != prior.CatalogEpoch ||
			!maps.Equal(current.SpaceEpochs, prior.SpaceEpochs) ||
			!maps.Equal(current.RuleVersions, prior.RuleVersions) ||
			current.InputDigest != prior.InputDigest
	}
	if priorIncompleteNeedsHigherBudget(current.Budget, prior.Budget, prior.TruncatedBy) {
		return true
	}
	if !spaceVersionsConsistent(current.SpaceEpochs, prior.SpaceEpochs) ||
		!ruleVersionsConsistent(current.RuleVersions, prior.RuleVersions) {
		return true
	}
	if current.CatalogEpoch != prior.CatalogEpoch {
		return versionedCatalog || !versionsExpanded(current, prior)
	}
	return false
}

func versionsExpanded(current, prior SnapshotManifest) bool {
	return len(current.SpaceEpochs) > len(prior.SpaceEpochs) ||
		len(current.RuleVersions) > len(prior.RuleVersions)
}

func spaceVersionsConsistent(current, prior map[string]uint64) bool {
	for path, version := range prior {
		if got, ok := current[path]; !ok || got != version {
			return false
		}
	}
	return true
}

func ruleVersionsConsistent(current, prior map[string]string) bool {
	for id, version := range prior {
		if got, ok := current[id]; !ok || got != version {
			return false
		}
	}
	return true
}

func priorIncompleteNeedsHigherBudget(current, prior EvalBudget, truncatedBy string) bool {
	switch truncatedBy {
	case "max_created_facts":
		return current.MaxCreatedFacts <= prior.MaxCreatedFacts
	case "max_facts_read":
		return current.MaxFactsRead <= prior.MaxFactsRead
	case "max_rows_scanned":
		return current.MaxRowsScanned <= prior.MaxRowsScanned
	case "max_payload_bytes":
		return current.MaxPayloadBytes <= prior.MaxPayloadBytes
	case "max_edges_read":
		return current.MaxEdgesRead <= prior.MaxEdgesRead
	case "max_visited_entities":
		return current.MaxVisitedEntities <= prior.MaxVisitedEntities
	default:
		return true
	}
}

func sameRootEntitySet(a, b []string) bool {
	sortedA := slices.Clone(a)
	sortedB := slices.Clone(b)
	slices.Sort(sortedA)
	slices.Sort(sortedB)
	return slices.Equal(sortedA, sortedB)
}

func budgetShrank(current, prior EvalBudget) bool {
	if limitShrank(current.MaxVisitedEntities, prior.MaxVisitedEntities) ||
		limitShrank(current.MaxEdgesRead, prior.MaxEdgesRead) ||
		limitShrank(current.MaxFactsRead, prior.MaxFactsRead) ||
		limitShrank(current.MaxRowsScanned, prior.MaxRowsScanned) ||
		limitShrank(current.MaxPayloadBytes, prior.MaxPayloadBytes) ||
		limitShrank(current.MaxCreatedFacts, prior.MaxCreatedFacts) {
		return true
	}
	return maxHopsShrank(current.MaxHops, prior.MaxHops)
}

func limitShrank(current, prior int) bool {
	if prior <= 0 {
		return false
	}
	return current > 0 && current < prior
}

func maxHopsShrank(current, prior *int) bool {
	if prior == nil || current == nil {
		return prior != nil && current == nil
	}
	return *current < *prior
}
