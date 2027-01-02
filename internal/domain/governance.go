package domain

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type ApplyOutcome string

const (
	OutcomeCommitted       ApplyOutcome = "COMMITTED"
	OutcomeQueuedForReview ApplyOutcome = "QUEUED_FOR_REVIEW"
	OutcomeRejected        ApplyOutcome = "REJECTED"
)

type ApplyResult struct {
	Outcome             ApplyOutcome     `json:"outcome"`
	Revision            *Revision        `json:"revision,omitempty"`
	Pending             *PendingRevision `json:"pending,omitempty"`
	NeedsReeval         bool             `json:"needs_reeval,omitempty"`
	FlaggedReceiptIDs   []string         `json:"flagged_receipt_ids"`
	ReopenedInquiries   []string         `json:"reopened_inquiries"`
	SupersededInquiries []string         `json:"superseded_inquiries"`
}

type BotRollbackReq struct {
	AgentIdentity        string `json:"agent_identity"`
	BatchID              string `json:"batch_id,omitempty"`
	FromRevID            uint64 `json:"from_rev_id,omitempty"`
	ToRevID              uint64 `json:"to_rev_id,omitempty"`
	Reason               string `json:"reason"`
	IncludeHumanApproved bool   `json:"include_human_approved,omitempty"`
	DryRun               bool   `json:"dry_run,omitempty"`
}

type BotRollbackResult struct {
	RollbackRevision   *Revision `json:"rollback_revision,omitempty"`
	RolledBackRevIDs   []uint64  `json:"rolled_back_rev_ids"`
	SkippedApprovedIDs []uint64  `json:"skipped_approved_ids"`
	TombstoneCount     int       `json:"tombstone_count"`
	FlaggedReceiptIDs  []string  `json:"flagged_receipt_ids"`
	ReopenedInquiries  []string  `json:"reopened_inquiries"`
}

type WriteGateOutcome string

const (
	WriteGateDirect  WriteGateOutcome = "DIRECT_COMMIT"
	WriteGatePending WriteGateOutcome = "PENDING_REVIEW"
	WriteGateReject  WriteGateOutcome = "REJECT"
)

type WriteGateDecision struct {
	Outcome   WriteGateOutcome `json:"outcome"`
	AgentMode AgentMode        `json:"agent_mode,omitempty"`
	Reason    string           `json:"reason,omitempty"`
}

func ApplySpaceMutation(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
) (SpaceState, ApplyResult, error) {
	next, res, err := ApplySpaceMutationV2(cat, ancestorOntologies, state, principal, viaSymlink, summary, mut, 0)
	if err != nil {
		return next, res, err
	}
	if res.Outcome == OutcomeQueuedForReview {
		if _, _, verr := commitMutationOntoState(ancestorOntologies, state, principal, summary, cloneWriteMutation(mut), nil); verr != nil {
			return state, ApplyResult{}, verr
		}
	}
	return next, res, nil
}

func EvaluateV2WriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) (WriteGateDecision, error) {
	return evaluateV2WriteGate(cat, principal, spacePath)
}

func evaluateV2WriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	hostPath string,
) (WriteGateDecision, error) {
	if err := principal.Validate(); err != nil {
		return WriteGateDecision{}, err
	}
	host, err := NormalizeSpacePath(hostPath)
	if err != nil {
		return WriteGateDecision{}, err
	}
	if _, ok := cat.Spaces[host]; !ok {
		return WriteGateDecision{}, spaceNotFound(host)
	}
	switch principal.Kind {
	case protocol.PrincipalUser:
		return evaluateHumanWriteGate(cat, principal, host)
	case protocol.PrincipalAgent:
		return evaluateAgentWriteGate(cat, principal, host)
	default:
		return evaluateSystemWriteGate(cat, principal, host), nil
	}
}

func evaluateHumanWriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	host string,
) (WriteGateDecision, error) {
	perm, err := EffectivePermissions(cat, principal, host)
	if err != nil {
		return WriteGateDecision{}, err
	}
	return humanWriteGateForPerm(perm), nil
}

func humanWriteGateForPerm(perm PermissionMask) WriteGateDecision {
	if perm.Has(PermGovern) {
		return WriteGateDecision{Outcome: WriteGateDirect}
	}
	if perm.Has(PermRead) || perm.Has(PermWrite) {
		return WriteGateDecision{Outcome: WriteGatePending}
	}
	return WriteGateDecision{Outcome: WriteGateReject, Reason: "missing read permission"}
}

func evaluateAgentWriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	host string,
) (WriteGateDecision, error) {
	mode, err := EffectiveAgentMode(cat, host)
	if err != nil {
		return WriteGateDecision{}, err
	}
	if mode == AgentModeReadOnly {
		return WriteGateDecision{
			Outcome:   WriteGateReject,
			AgentMode: AgentModeReadOnly,
			Reason:    "host space is READ_ONLY",
		}, nil
	}
	hasWrite, err := agentHasWritePerms(cat, principal, host)
	if err != nil {
		return WriteGateDecision{}, err
	}
	if !hasWrite {
		return WriteGateDecision{Outcome: WriteGateReject, AgentMode: mode, Reason: "missing write permission"}, nil
	}
	if mode == AgentModeReviewRequired {
		return WriteGateDecision{Outcome: WriteGatePending, AgentMode: mode}, nil
	}
	return WriteGateDecision{Outcome: WriteGateDirect, AgentMode: mode}, nil
}

func agentHasWritePerms(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	host string,
) (bool, error) {
	perm, err := EffectivePermissions(cat, principal, host)
	if err != nil {
		return false, err
	}
	return perm.Has(PermWrite), nil
}

func evaluateSystemWriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	host string,
) WriteGateDecision {
	perm, err := EffectivePermissions(cat, principal, host)
	if err != nil || !perm.Has(PermWrite) {
		return WriteGateDecision{Outcome: WriteGateReject, Reason: "missing write permission"}
	}
	return WriteGateDecision{Outcome: WriteGateDirect}
}

func ApplySpaceMutationV2(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	_ string,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, error) {
	if mut.IsEmpty() {
		return state, ApplyResult{}, fmt.Errorf("%w: space %q", ErrEmptyMutation, state.SpacePath)
	}
	decision, err := evaluateV2WriteGate(cat, principal, state.SpacePath)
	if err != nil {
		return state, ApplyResult{}, err
	}
	switch decision.Outcome {
	case WriteGateReject:
		return state, ApplyResult{}, writeGateRejectionError(decision)
	case WriteGatePending:
		return enqueuePendingRevision(ancestorOntologies, state, principal, summary, mut)
	default:
		return applyDirectV2Mutation(
			ancestorOntologies, state, principal, summary, mut, writeDiffMaxFacts,
		)
	}
}

// ApplySpaceMutationV2WithSnapshot is the snapshot-aware compatibility seam for
// the Stage 8 evaluation de-duplication path. It returns the post-write
// snapshot produced by finalization and reports whether mergeMissingTerms
// inserted historical footprint terms. Callers may reuse the snapshot only
// when usedFootprintFallback is false and no fact-limit error was hit.
func ApplySpaceMutationV2WithSnapshot(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, *EvalSnapshot, bool, error) {
	_ = viaSymlink
	if mut.IsEmpty() {
		return state, ApplyResult{}, nil, false, fmt.Errorf("%w: space %q", ErrEmptyMutation, state.SpacePath)
	}
	decision, err := evaluateV2WriteGate(cat, principal, state.SpacePath)
	if err != nil {
		return state, ApplyResult{}, nil, false, err
	}
	switch decision.Outcome {
	case WriteGateReject:
		return state, ApplyResult{}, nil, false, writeGateRejectionError(decision)
	case WriteGatePending:
		next, result, err := enqueuePendingRevision(ancestorOntologies, state, principal, summary, mut)
		return next, result, nil, false, err
	default:
		return applyDirectV2MutationWithSnapshot(
			ancestorOntologies, state, principal, summary, mut, writeDiffMaxFacts,
		)
	}
}

func writeGateRejectionError(decision WriteGateDecision) error {
	reason := decision.Reason
	if reason == "" {
		reason = "write gate rejected mutation"
	}
	if decision.AgentMode == AgentModeReadOnly {
		return fmt.Errorf("%w: %s", ErrAgentModeReadOnly, reason)
	}
	return fmt.Errorf("%w: %s", ErrPermissionDenied, reason)
}

func applyDirectV2Mutation(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, error) {
	next, result, _, _, err := applyDirectV2MutationWithSnapshot(
		ancestorOntologies, state, principal, summary, mut, writeDiffMaxFacts,
	)
	return next, result, err
}

func applyDirectV2MutationWithSnapshot(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, *EvalSnapshot, bool, error) {
	committed, rev, err := commitMutationOntoState(
		ancestorOntologies, state, principal, summary, mut, nil,
	)
	if err != nil {
		return state, ApplyResult{}, nil, false, err
	}
	finalized, flagged, reopened, superseded, snap, usedFootprintFallback, err := finalizeSpaceEvaluationWithSnapshot(
		ancestorOntologies, committed, mut.CaseID, EvalOptions{MaxCreatedFacts: writeDiffMaxFacts},
	)
	if err != nil {
		if errors.Is(err, ErrEvalFactLimitExceeded) {
			rebuildBoundedAdjacency(ancestorOntologies, &committed, mut.CaseID)
			return committed, ApplyResult{
				Outcome:     OutcomeCommitted,
				Revision:    &rev,
				NeedsReeval: true,
			}, nil, usedFootprintFallback, nil
		}
		return state, ApplyResult{}, nil, false, err
	}
	return finalized, ApplyResult{
		Outcome:             OutcomeCommitted,
		Revision:            &rev,
		FlaggedReceiptIDs:   flagged,
		ReopenedInquiries:   reopened,
		SupersededInquiries: superseded,
	}, snap, usedFootprintFallback, nil
}

func rebuildBoundedAdjacency(ancestors []OntologyLayer, state *SpaceState, caseID string) {
	onto := mutationEffectiveOntology(ancestors, *state, caseID)
	mergeMissingTerms(&onto, footprintOntology(*state))
	state.Adjacency = RebuildSpaceAdjacency(onto, *state)
}

func enqueuePendingRevision(
	ancestors []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	summary string,
	mut WriteMutation,
) (SpaceState, ApplyResult, error) {
	for _, obs := range mut.Observations {
		if err := validateObservationPayload(obs); err != nil {
			return state, ApplyResult{}, err
		}
	}
	next := state.Clone()
	pendingNum := next.NextPendingID
	if pendingNum == 0 {
		pendingNum = 1
	}
	next.NextPendingID = pendingNum + 1
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	next.NextSeq = seq + 1
	pending := PendingRevision{
		ID:              fmt.Sprintf("pend-%d", pendingNum),
		SpacePath:       next.SpacePath,
		Author:          principal,
		Summary:         summary,
		Mutation:        cloneWriteMutation(mut),
		TargetEntityIDs: extractTargetEntityIDs(ancestors, state, mut),
		QueuedSeq:       seq,
		Status:          PendingQueued,
	}
	next.PendingQueue = append(next.PendingQueue, clonePendingRevision(pending))
	resultPending := clonePendingRevision(pending)
	return next, ApplyResult{Outcome: OutcomeQueuedForReview, Pending: &resultPending}, nil
}

func ReviewPendingRevision(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	reviewer protocol.CallerPrincipal,
	pendingID string,
	approve bool,
	comment string,
) (SpaceState, ApplyResult, error) {
	if err := requireHumanGovernance(reviewer); err != nil {
		return state, ApplyResult{}, err
	}
	if err := requireGovernancePermission(cat, reviewer, state.SpacePath); err != nil {
		return state, ApplyResult{}, err
	}
	if strings.TrimSpace(comment) == "" {
		return state, ApplyResult{}, fmt.Errorf("%w", ErrReviewCommentEmpty)
	}
	idx := findQueuedPendingIndex(state.PendingQueue, pendingID)
	if idx < 0 {
		return state, ApplyResult{}, fmt.Errorf("%w: %q", ErrPendingNotFound, pendingID)
	}
	pending := state.PendingQueue[idx]
	if pending.Author.Kind == protocol.PrincipalUser && pending.Author.IdentityID == reviewer.IdentityID {
		return state, ApplyResult{}, fmt.Errorf("%w: PR author cannot self-approve", ErrPermissionDenied)
	}
	if !approve {
		return rejectPendingRevision(state, reviewer, idx, comment)
	}
	return approvePendingRevision(ancestorOntologies, state, reviewer, idx, comment)
}

func rejectPendingRevision(
	state SpaceState,
	reviewer protocol.CallerPrincipal,
	idx int,
	comment string,
) (SpaceState, ApplyResult, error) {
	next := state.Clone()
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	next.NextSeq = seq + 1
	annotation := ReviewAnnotation{
		Reviewer:    reviewer,
		Decision:    PendingRejected,
		Comment:     comment,
		ReviewedSeq: seq,
	}
	updated := next.PendingQueue[idx]
	updated.Status = PendingRejected
	updated.Annotation = cloneReviewAnnotation(&annotation)
	next.PendingQueue[idx] = clonePendingRevision(updated)
	pending := clonePendingRevision(updated)
	return next, ApplyResult{Outcome: OutcomeRejected, Pending: &pending}, nil
}

func approvePendingRevision(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	reviewer protocol.CallerPrincipal,
	idx int,
	comment string,
) (SpaceState, ApplyResult, error) {
	next := state.Clone()
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	annotation := ReviewAnnotation{
		Reviewer:    reviewer,
		Decision:    PendingApproved,
		Comment:     comment,
		ReviewedSeq: seq,
	}
	pending := next.PendingQueue[idx]
	committed, rev, err := commitMutationOntoState(
		ancestorOntologies, next, pending.Author,
		pending.Summary, pending.Mutation, &annotation,
	)
	if err != nil {
		return state, ApplyResult{}, err
	}
	finalized, flagged, reopened, superseded, err := finalizeSpaceEvaluation(
		ancestorOntologies, committed, pending.Mutation.CaseID,
	)
	if err != nil {
		return state, ApplyResult{}, err
	}
	updatedIdx := findQueuedPendingIndex(finalized.PendingQueue, pending.ID)
	if updatedIdx < 0 {
		return state, ApplyResult{}, fmt.Errorf("%w: %q", ErrPendingNotFound, pending.ID)
	}
	resolved := finalized.PendingQueue[updatedIdx]
	resolved.Status = PendingApproved
	resolved.Annotation = cloneReviewAnnotation(&annotation)
	finalized.PendingQueue[updatedIdx] = clonePendingRevision(resolved)
	pendingCopy := clonePendingRevision(resolved)
	result := ApplyResult{
		Outcome:             OutcomeCommitted,
		Revision:            &rev,
		Pending:             &pendingCopy,
		FlaggedReceiptIDs:   flagged,
		ReopenedInquiries:   reopened,
		SupersededInquiries: superseded,
	}
	return finalized, result, nil
}

type targetEntityCollector struct {
	state         SpaceState
	onto          EffectiveOntology
	mut           WriteMutation
	seen          map[string]bool
	visitedTB     map[string]bool
	mutMentions   map[string]ScopedMention
	mutClaims     map[string]Claim
	mutLinks      map[string]MentionLink
	mutTombstones map[string]Tombstone
}

func extractTargetEntityIDs(ancestors []OntologyLayer, state SpaceState, mut WriteMutation) []string {
	c := newTargetEntityCollector(ancestors, state, mut)
	for _, mention := range mut.Mentions {
		c.collectMention(mention.ID)
	}
	for _, claim := range mut.Claims {
		c.collectClaim(claim, false)
	}
	for _, tombstone := range mut.Tombstones {
		c.collectTombstone(tombstone)
	}
	for _, tombstone := range mut.ArchiveTombstones {
		c.collectTombstone(tombstone)
	}
	ids := make([]string, 0, len(c.seen))
	for id := range c.seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func newTargetEntityCollector(ancestors []OntologyLayer, state SpaceState, mut WriteMutation) *targetEntityCollector {
	sim := state.Clone()
	_ = applyMutationOntology(ancestors, &sim, mut)
	onto := mutationEffectiveOntology(ancestors, sim, mut.CaseID)
	mergeMissingTerms(&onto, footprintOntology(sim))
	c := &targetEntityCollector{
		state:         state,
		onto:          onto,
		mut:           mut,
		seen:          make(map[string]bool),
		visitedTB:     make(map[string]bool),
		mutMentions:   make(map[string]ScopedMention, len(mut.Mentions)),
		mutClaims:     make(map[string]Claim, len(mut.Claims)),
		mutLinks:      make(map[string]MentionLink, len(mut.MentionLinks)),
		mutTombstones: make(map[string]Tombstone, len(mut.Tombstones)+len(mut.ArchiveTombstones)),
	}
	for _, item := range mut.Mentions {
		c.mutMentions[item.ID] = item
	}
	for _, item := range mut.Claims {
		c.mutClaims[item.ID] = item
	}
	for _, item := range mut.MentionLinks {
		c.mutLinks[item.ID] = item
	}
	for _, item := range mut.Tombstones {
		c.mutTombstones[item.ID] = item
	}
	for _, item := range mut.ArchiveTombstones {
		c.mutTombstones[item.ID] = item
	}
	return c
}

func (c targetEntityCollector) collectID(raw string) {
	id := strings.TrimSpace(raw)
	if id != "" {
		c.seen[id] = true
	}
}

func (c targetEntityCollector) collectMention(raw string) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return
	}
	c.collectID(id)
}

func (c targetEntityCollector) collectClaim(claim Claim, historical bool) {
	for _, arg := range c.claimEntityArgIDs(claim, historical) {
		c.collectMention(arg)
	}
}

func (c targetEntityCollector) claimEntityArgIDs(claim Claim, historical bool) []string {
	if term, ok := findOntologyTerm(c.onto, claim.Predicate); ok &&
		isActivePredicateTerm(term) && len(term.Roles) == len(claim.ArgMentionIDs) {
		args := make([]string, 0, len(claim.ArgMentionIDs))
		for i, role := range term.Roles {
			if isScalarRoleKind(role.EntityKind) {
				continue
			}
			if historical && claimArgIsScalar(claim, i) {
				continue
			}
			args = append(args, claim.ArgMentionIDs[i])
		}
		return args
	}
	args := make([]string, 0, len(claim.ArgMentionIDs))
	for i, arg := range claim.ArgMentionIDs {
		if historical && claimArgIsScalar(claim, i) {
			continue
		}
		id := strings.TrimSpace(arg)
		if c.knownMentionID(id) {
			args = append(args, id)
		}
	}
	return args
}

func (c targetEntityCollector) knownMentionID(id string) bool {
	if id == "" {
		return false
	}
	if _, ok := c.mutMentions[id]; ok {
		return true
	}
	_, ok := c.state.Ledger.Mentions[id]
	return ok
}

func (c targetEntityCollector) collectTombstone(tombstone Tombstone) {
	id := strings.TrimSpace(tombstone.ID)
	if id != "" {
		if c.visitedTB[id] {
			return
		}
		c.visitedTB[id] = true
	}
	switch tombstone.TargetKind {
	case TargetClaim:
		c.collectTombstoneClaim(tombstone.TargetID)
	case TargetObservation:
		c.collectTombstoneObservation(tombstone.TargetID)
	case TargetMentionLink:
		c.collectTombstoneMentionLink(tombstone.TargetID)
	case TargetTombstone:
		c.collectTombstoneChain(tombstone.TargetID)
	}
}

func (c targetEntityCollector) collectTombstoneClaim(raw string) {
	id := strings.TrimSpace(raw)
	if claim, ok := c.state.Ledger.Claims[id]; ok {
		c.collectClaim(claim, true)
		return
	}
	if claim, ok := c.mutClaims[id]; ok {
		c.collectClaim(claim, false)
	}
}

func (c targetEntityCollector) collectTombstoneObservation(raw string) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return
	}
	for _, claim := range c.state.Ledger.Claims {
		if claim.ObsID == id {
			c.collectClaim(claim, true)
		}
	}
	for _, claim := range c.mut.Claims {
		if claim.ObsID == id {
			c.collectClaim(claim, false)
		}
	}
	for _, mention := range c.state.Ledger.Mentions {
		if mention.ObsID == id {
			c.collectMention(mention.ID)
		}
	}
	for _, mention := range c.mut.Mentions {
		if mention.ObsID == id {
			c.collectMention(mention.ID)
		}
	}
}

func (c targetEntityCollector) collectTombstoneMentionLink(raw string) {
	id := strings.TrimSpace(raw)
	if link, ok := c.state.Ledger.MentionLinks[id]; ok {
		c.collectMention(link.LeftMentionID)
		c.collectMention(link.RightMentionID)
		return
	}
	if link, ok := c.mutLinks[id]; ok {
		c.collectMention(link.LeftMentionID)
		c.collectMention(link.RightMentionID)
	}
}

func (c targetEntityCollector) collectTombstoneChain(raw string) {
	id := strings.TrimSpace(raw)
	if tombstone, ok := c.state.Ledger.Tombstones[id]; ok {
		c.collectTombstone(tombstone)
		return
	}
	if tombstone, ok := c.mutTombstones[id]; ok {
		c.collectTombstone(tombstone)
	}
}

func findQueuedPendingIndex(queue []PendingRevision, pendingID string) int {
	for i, item := range queue {
		if item.ID == pendingID && item.Status == PendingQueued {
			return i
		}
	}
	return -1
}

func DiffSpaceRevisions(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	fromRevID uint64,
	toRevID uint64,
) (RevisionDiff, error) {
	toRev, ok := findRevisionByID(state.Revisions, toRevID)
	if !ok {
		return RevisionDiff{}, fmt.Errorf("%w: to %d", ErrRevisionNotFound, toRevID)
	}
	currentOnto := mutationEffectiveOntology(ancestorOntologies, state, "")
	toOnto := revisionEffectiveOntology(toRev, currentOnto)
	var baseline []BaselineFact
	beforeSnap, err := revisionBaselineSnapshot(state, fromRevID, toOnto, currentOnto, baseline)
	if err != nil {
		return RevisionDiff{}, err
	}
	afterSnap, err := EvaluateSpace(toOnto, baseline, state.Ledger, EvalOptions{AsOfSeq: toRev.CommittedAtSeq})
	if err != nil {
		return RevisionDiff{}, err
	}
	return RevisionDiff{
		FromRevID: fromRevID,
		ToRevID:   toRevID,
		Changes:   buildRevisionChanges(beforeSnap, afterSnap),
	}, nil
}

func revisionBaselineSnapshot(
	state SpaceState,
	fromRevID uint64,
	baselineOntology EffectiveOntology,
	fallbackOntology EffectiveOntology,
	baseline []BaselineFact,
) (EvalSnapshot, error) {
	if fromRevID == 0 {
		return EvaluateSpace(baselineOntology, baseline, NewSpaceLedger(), EvalOptions{})
	}
	fromRev, ok := findRevisionByID(state.Revisions, fromRevID)
	if !ok {
		return EvalSnapshot{}, fmt.Errorf("%w: from %d", ErrRevisionNotFound, fromRevID)
	}
	onto := revisionEffectiveOntology(fromRev, fallbackOntology)
	return EvaluateSpace(onto, baseline, state.Ledger, EvalOptions{AsOfSeq: fromRev.CommittedAtSeq})
}

func revisionEffectiveOntology(rev Revision, fallback EffectiveOntology) EffectiveOntology {
	if rev.EffectiveOntology == nil {
		return cloneEffectiveOntology(fallback)
	}
	return cloneEffectiveOntology(*rev.EffectiveOntology)
}

func findRevisionByID(revisions []Revision, revID uint64) (Revision, bool) {
	for _, rev := range revisions {
		if rev.RevID == revID {
			return rev, true
		}
	}
	return Revision{}, false
}

func buildRevisionChanges(before, after EvalSnapshot) []FactStatusDiff {
	keys := make(map[string]bool, len(before.Facts)+len(after.Facts))
	for key := range before.Facts {
		keys[key] = true
	}
	for key := range after.Facts {
		keys[key] = true
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	slices.Sort(ordered)
	var changes []FactStatusDiff
	for _, key := range ordered {
		beforeFact, hasBefore := before.Facts[key]
		afterFact, hasAfter := after.Facts[key]
		beforeStatus := StatusUnknown
		if hasBefore {
			beforeStatus = beforeFact.Status
		}
		afterStatus := StatusUnknown
		if hasAfter {
			afterStatus = afterFact.Status
		}
		added, removed := revisionRootDelta(beforeFact, afterFact, hasBefore, hasAfter)
		if beforeStatus == afterStatus && len(added) == 0 && len(removed) == 0 {
			continue
		}
		changes = append(changes, FactStatusDiff{
			FactKey:      key,
			BeforeStatus: beforeStatus,
			AfterStatus:  afterStatus,
			AddedRoots:   added,
			RemovedRoots: removed,
		})
	}
	return changes
}

func revisionRootDelta(before, after GroundedFact, hasBefore, hasAfter bool) ([]string, []string) {
	beforeRoots := map[string]bool{}
	if hasBefore {
		addFactRoots(beforeRoots, before)
	}
	afterRoots := map[string]bool{}
	if hasAfter {
		addFactRoots(afterRoots, after)
	}
	var added, removed []string
	for root := range afterRoots {
		if !beforeRoots[root] {
			added = append(added, root)
		}
	}
	for root := range beforeRoots {
		if !afterRoots[root] {
			removed = append(removed, root)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func addFactRoots(dst map[string]bool, fact GroundedFact) {
	for _, root := range fact.SupportingRootObsIDs {
		dst[root] = true
	}
	for _, root := range fact.RefutingRootObsIDs {
		dst[root] = true
	}
}

func RollbackAgentBatch(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	admin protocol.CallerPrincipal,
	req BotRollbackReq,
) (SpaceState, BotRollbackResult, error) {
	if err := requireHumanGovernance(admin); err != nil {
		return state, BotRollbackResult{}, err
	}
	if err := requireGovernancePermission(cat, admin, state.SpacePath); err != nil {
		return state, BotRollbackResult{}, err
	}
	if err := validateRollbackAgentAndSelector(req); err != nil {
		return state, BotRollbackResult{}, err
	}
	selected, rolledBackIDs, skippedIDs := selectRollbackRevisions(state.Revisions, req)
	targets := collectRollbackTargets(state.Ledger, selected)
	if len(targets) == 0 {
		return state, BotRollbackResult{
			RolledBackRevIDs:   rolledBackIDs,
			SkippedApprovedIDs: skippedIDs,
			TombstoneCount:     0,
		}, nil
	}
	return runBotRollback(ancestorOntologies, state, admin, req, targets, rolledBackIDs, skippedIDs, !req.DryRun)
}

func validateRollbackAgentAndSelector(req BotRollbackReq) error {
	agentPrincipal := protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: req.AgentIdentity}
	if err := agentPrincipal.Validate(); err != nil {
		return fmt.Errorf("rollback agent identity: %w", err)
	}
	if req.BatchID == "" && req.FromRevID == 0 && req.ToRevID == 0 {
		return fmt.Errorf("%w: rollback selector is empty", ErrEmptyMutation)
	}
	return nil
}

func runBotRollback(
	ancestors []OntologyLayer,
	state SpaceState,
	admin protocol.CallerPrincipal,
	req BotRollbackReq,
	targets []rollbackTarget,
	rolledBackIDs, skippedIDs []uint64,
	persist bool,
) (SpaceState, BotRollbackResult, error) {
	next := state.Clone()
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	next.NextSeq = seq + 1
	reason := rollbackReason(req)
	tombstoneIDs, err := appendRollbackTombstones(&next, admin, targets, seq, reason)
	if err != nil {
		return state, BotRollbackResult{}, err
	}
	revID := next.NextRevID
	if revID == 0 {
		revID = 1
	}
	next.NextRevID = revID + 1
	summary := rollbackSummary(req, reason)
	rollbackOnto := cloneEffectiveOntology(mutationEffectiveOntology(ancestors, next, ""))
	rev := Revision{
		RevID:             revID,
		SpacePath:         next.SpacePath,
		Author:            admin,
		IsBot:             false,
		Summary:           summary,
		EffectiveOntology: &rollbackOnto,
		CommittedAtSeq:    seq,
		AddedTombstoneIDs: slices.Clone(tombstoneIDs),
	}
	next.Revisions = append(next.Revisions, cloneRevision(rev))
	finalized, flagged, reopened, _, err := finalizeSpaceEvaluation(ancestors, next, "")
	if err != nil {
		return state, BotRollbackResult{}, err
	}
	result := BotRollbackResult{
		RolledBackRevIDs:   rolledBackIDs,
		SkippedApprovedIDs: skippedIDs,
		TombstoneCount:     len(tombstoneIDs),
		FlaggedReceiptIDs:  flagged,
		ReopenedInquiries:  reopened,
	}
	if !persist {
		return state, result, nil
	}
	revCopy := cloneRevision(rev)
	result.RollbackRevision = &revCopy
	return finalized, result, nil
}

func selectRollbackRevisions(
	revisions []Revision,
	req BotRollbackReq,
) ([]Revision, []uint64, []uint64) {
	ordered := make([]Revision, len(revisions))
	copy(ordered, revisions)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].RevID < ordered[j].RevID })
	var selected []Revision
	var rolledBack, skipped []uint64
	for _, rev := range ordered {
		if !rev.IsBot || rev.Author.IdentityID != req.AgentIdentity {
			continue
		}
		if req.BatchID != "" && rev.BatchID != req.BatchID {
			continue
		}
		if req.FromRevID > 0 && rev.RevID < req.FromRevID {
			continue
		}
		if req.ToRevID > 0 && rev.RevID > req.ToRevID {
			continue
		}
		if rev.ApprovedBy != nil && !req.IncludeHumanApproved {
			skipped = append(skipped, rev.RevID)
			continue
		}
		rolledBack = append(rolledBack, rev.RevID)
		selected = append(selected, rev)
	}
	return selected, rolledBack, skipped
}

type rollbackTarget struct {
	kind TombstoneTargetKind
	id   string
}

func collectRollbackTargets(ledger SpaceLedger, revisions []Revision) []rollbackTarget {
	seen := make(map[string]bool)
	var out []rollbackTarget
	for _, rev := range revisions {
		for _, id := range rev.AddedObsIDs {
			out = appendRollbackTargetIfNeeded(ledger, seen, TargetObservation, id, out)
		}
		for _, id := range rev.AddedClaimIDs {
			out = appendRollbackTargetIfNeeded(ledger, seen, TargetClaim, id, out)
		}
		for _, id := range rev.AddedLinkIDs {
			out = appendRollbackTargetIfNeeded(ledger, seen, TargetMentionLink, id, out)
		}
	}
	return out
}

func appendRollbackTargetIfNeeded(
	ledger SpaceLedger,
	seen map[string]bool,
	kind TombstoneTargetKind,
	id string,
	out []rollbackTarget,
) []rollbackTarget {
	if id == "" {
		return out
	}
	key := string(kind) + "\x00" + id
	if seen[key] {
		return out
	}
	seen[key] = true
	if ledgerHasEffectiveTombstone(ledger, kind, id, 0) {
		return out
	}
	return append(out, rollbackTarget{kind: kind, id: id})
}

func appendRollbackTombstones(
	next *SpaceState,
	admin protocol.CallerPrincipal,
	targets []rollbackTarget,
	seq uint64,
	reason string,
) ([]string, error) {
	ids := make([]string, 0, len(targets))
	for i, target := range targets {
		tombstone := Tombstone{
			ID:         fmt.Sprintf("tb-rollback-%d-%d", seq, i+1),
			TargetKind: target.kind,
			TargetID:   target.id,
			Reason:     reason,
			Seq:        seq,
			Author:     admin,
		}
		updated, err := AppendTombstone(next.Ledger, tombstone)
		if err != nil {
			return nil, err
		}
		next.Ledger = updated
		ids = append(ids, tombstone.ID)
	}
	return ids, nil
}

func rollbackReason(req BotRollbackReq) string {
	if strings.TrimSpace(req.Reason) != "" {
		return req.Reason
	}
	return "bot rollback for " + req.AgentIdentity
}

func rollbackSummary(req BotRollbackReq, fallback string) string {
	if strings.TrimSpace(req.Reason) != "" {
		return req.Reason
	}
	return fallback
}

func requireGovernancePermission(cat CatalogState, actor protocol.CallerPrincipal, path string) error {
	perm, err := EffectivePermissions(cat, actor, path)
	if err != nil {
		return err
	}
	if !perm.Has(PermGovern) {
		return fmt.Errorf("%w: %s lacks PermGovern on %q", ErrPermissionDenied, actor.IdentityID, path)
	}
	return nil
}

func mutationEffectiveOntology(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	caseID string,
) EffectiveOntology {
	if caseID != "" {
		overlay, ok := state.CaseOverlays[caseID]
		if !ok {
			overlay = NewOntologyLayer()
		}
		return ResolveEffectiveOntology(ancestorOntologies, state.Ontology, &overlay, caseID)
	}
	return ResolveEffectiveOntology(ancestorOntologies, state.Ontology, nil, "")
}

func applyMutationOntology(ancestors []OntologyLayer, next *SpaceState, mut WriteMutation) error {
	if len(mut.Terms) == 0 && len(mut.Rules) == 0 {
		return nil
	}
	layer := next.Ontology
	validationAncestors := ancestors
	if mut.CaseID != "" {
		if overlay, ok := next.CaseOverlays[mut.CaseID]; ok {
			layer = overlay
		} else {
			layer = NewOntologyLayer()
		}
		validationAncestors = make([]OntologyLayer, 0, len(ancestors)+1)
		validationAncestors = append(validationAncestors, ancestors...)
		validationAncestors = append(validationAncestors, next.Ontology)
	}
	for _, term := range mut.Terms {
		updated, err := RegisterTerm(validationAncestors, layer, term)
		if err != nil {
			return err
		}
		layer = updated
	}
	for _, rule := range mut.Rules {
		updated, err := RegisterRule(validationAncestors, layer, rule)
		if err != nil {
			return err
		}
		layer = updated
	}
	if mut.CaseID != "" {
		next.CaseOverlays[mut.CaseID] = layer
	} else {
		next.Ontology = layer
	}
	return nil
}

type mutationAdded struct {
	obs        []string
	claims     []string
	links      []string
	tombstones []string
}

func applyMutationLedger(
	ancestors []OntologyLayer,
	next *SpaceState,
	mut WriteMutation,
	seq uint64,
) (mutationAdded, error) {
	onto := mutationEffectiveOntology(ancestors, *next, mut.CaseID)
	var added mutationAdded
	for _, obs := range mut.Observations {
		if _, existed := next.Ledger.Observations[obs.ID]; existed {
			continue
		}
		obs.Seq = seq
		if err := appendObservationInPlace(&next.Ledger, obs); err != nil {
			return mutationAdded{}, err
		}
		added.obs = append(added.obs, obs.ID)
	}
	for _, mention := range mut.Mentions {
		mention.Seq = seq
		if err := registerMentionInPlace(&next.Ledger, onto, mention); err != nil {
			return mutationAdded{}, err
		}
	}
	for _, claim := range mut.Claims {
		claim.Seq = seq
		_, existed := next.Ledger.Claims[claim.ID]
		if err := appendClaimInPlace(&next.Ledger, onto, claim); err != nil {
			return mutationAdded{}, err
		}
		if !existed {
			added.claims = append(added.claims, claim.ID)
		}
	}
	for _, link := range mut.MentionLinks {
		link.Seq = seq
		_, existed := next.Ledger.MentionLinks[link.ID]
		if err := appendMentionLinkInPlace(&next.Ledger, link); err != nil {
			return mutationAdded{}, err
		}
		if !existed {
			added.links = append(added.links, link.ID)
		}
	}
	for _, tombstone := range mut.Tombstones {
		tombstone.Seq = seq
		_, existed := next.Ledger.Tombstones[tombstone.ID]
		if err := appendTombstoneInPlace(&next.Ledger, tombstone); err != nil {
			return mutationAdded{}, err
		}
		if !existed {
			added.tombstones = append(added.tombstones, tombstone.ID)
		}
	}
	for _, tombstone := range mut.ArchiveTombstones {
		tombstone.Seq = seq
		_, existed := next.Ledger.Tombstones[tombstone.ID]
		if err := appendArchiveTombstoneInPlace(&next.Ledger, tombstone); err != nil {
			return mutationAdded{}, err
		}
		if !existed {
			added.tombstones = append(added.tombstones, tombstone.ID)
		}
	}
	return added, nil
}

func commitMutationOntoState(
	ancestors []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	summary string,
	mut WriteMutation,
	approvedBy *ReviewAnnotation,
) (SpaceState, Revision, error) {
	next := state.Clone()
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	next.NextSeq = seq + 1
	if err := applyMutationOntology(ancestors, &next, mut); err != nil {
		return state, Revision{}, err
	}
	added, err := applyMutationLedger(ancestors, &next, mut, seq)
	if err != nil {
		return state, Revision{}, err
	}
	revID := next.NextRevID
	if revID == 0 {
		revID = 1
	}
	next.NextRevID = revID + 1
	effectiveSnapshot := cloneEffectiveOntology(mutationEffectiveOntology(ancestors, next, mut.CaseID))
	rev := Revision{
		RevID:             revID,
		SpacePath:         next.SpacePath,
		Author:            principal,
		IsBot:             principal.Kind == protocol.PrincipalAgent,
		BatchID:           principal.BatchID,
		Summary:           summary,
		ApprovedBy:        cloneReviewAnnotation(approvedBy),
		EffectiveOntology: &effectiveSnapshot,
		CommittedAtSeq:    seq,
		AddedObsIDs:       slices.Clone(added.obs),
		AddedClaimIDs:     slices.Clone(added.claims),
		AddedLinkIDs:      slices.Clone(added.links),
		AddedTombstoneIDs: slices.Clone(added.tombstones),
	}
	next.Revisions = append(next.Revisions, cloneRevision(rev))
	return next, rev, nil
}

func finalizeSpaceEvaluation(
	ancestors []OntologyLayer,
	state SpaceState,
	caseID string,
) (SpaceState, []string, []string, []string, error) {
	return finalizeSpaceEvaluationWithOptions(ancestors, state, caseID, EvalOptions{})
}

func finalizeSpaceEvaluationWithOptions(
	ancestors []OntologyLayer,
	state SpaceState,
	caseID string,
	opts EvalOptions,
) (SpaceState, []string, []string, []string, error) {
	finalized, flagged, reopened, superseded, _, _, err := finalizeSpaceEvaluationWithSnapshot(
		ancestors, state, caseID, opts,
	)
	return finalized, flagged, reopened, superseded, err
}

func finalizeSpaceEvaluationWithSnapshot(
	ancestors []OntologyLayer,
	state SpaceState,
	caseID string,
	opts EvalOptions,
) (SpaceState, []string, []string, []string, *EvalSnapshot, bool, error) {
	onto := mutationEffectiveOntology(ancestors, state, caseID)
	usedFootprintFallback := mergeMissingTermsWithFallback(&onto, footprintOntology(state))
	snap, err := EvaluateSpace(onto, nil, state.Ledger, opts)
	if err != nil {
		return state, nil, nil, nil, nil, usedFootprintFallback, err
	}
	inquiries, receipts, flagged, reopened, superseded := ReconcileInquiriesAndReceipts(
		state.Ledger, snap, state.Inquiries, state.Receipts,
	)
	state.Inquiries = inquiries
	state.Receipts = receipts
	slices.Sort(flagged)
	slices.Sort(reopened)
	slices.Sort(superseded)
	state.Adjacency = RebuildSpaceAdjacency(onto, state)
	return state, flagged, reopened, superseded, &snap, usedFootprintFallback, nil
}

func mergeMissingTermsWithFallback(dst *EffectiveOntology, src EffectiveOntology) bool {
	if len(src.Terms) == 0 {
		return false
	}
	if dst.Terms == nil {
		dst.Terms = make(map[string]TermDef)
	}
	inserted := false
	for name, term := range src.Terms {
		if _, ok := dst.Terms[name]; !ok {
			dst.Terms[name] = term
			inserted = true
		}
	}
	return inserted
}

// ErrAgentObservationRequired reports that an independent or delegated agent
// attempted to record or trigger an event without an explicit active Observation.
var ErrAgentObservationRequired = errors.New("domain: agent event requires explicit observation binding")

// SpawnEffectKind classifies the projected effect of one [[spawn:...]] rule
// during PR preview and pre-approval drift verification.
type SpawnEffectKind string

const (
	SpawnEffectCreateInstance  SpawnEffectKind = "CREATE_INSTANCE"
	SpawnEffectAdvanceExisting SpawnEffectKind = "ADVANCE_EXISTING"
	SpawnEffectAmbiguous       SpawnEffectKind = "AMBIGUOUS"
	SpawnEffectBlocked         SpawnEffectKind = "BLOCKED"
	SpawnEffectNoOp            SpawnEffectKind = "NO_OP"
)

// SpawnPolicyInput carries the three conjunctive policy gates for auto-spawn.
type SpawnPolicyInput struct {
	SpaceAllowsAutoSpawn       bool `json:"space_allows_auto_spawn"`
	ProcessDefAllowsAutoSpawn  bool `json:"process_def_allows_auto_spawn"`
	StrictNoAutoSpawn          bool `json:"strict_no_auto_spawn"`
	PersistedStrictNoAutoSpawn bool `json:"persisted_strict_no_auto_spawn,omitempty"`
}

// SpawnPolicyDecision reports whether the 3-way conjunctive auto-spawn gate passes.
type SpawnPolicyDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// EvaluateSpawnConjunctivePolicy enforces:
//
//	space_allows_auto_spawn ∧ process_def_allows_auto_spawn ∧ ¬strict_no_auto_spawn
//
// Request flags can only tighten policy and can never relax a persisted strict
// decision or a disabled space/process-definition policy.
func EvaluateSpawnConjunctivePolicy(in SpawnPolicyInput) SpawnPolicyDecision {
	if in.PersistedStrictNoAutoSpawn || in.StrictNoAutoSpawn {
		return SpawnPolicyDecision{Allowed: false, Reason: "STRICT_NO_AUTO_SPAWN"}
	}
	if !in.SpaceAllowsAutoSpawn {
		return SpawnPolicyDecision{Allowed: false, Reason: "SPACE_AUTO_SPAWN_DISABLED"}
	}
	if !in.ProcessDefAllowsAutoSpawn {
		return SpawnPolicyDecision{Allowed: false, Reason: "PROCESS_DEF_AUTO_SPAWN_DISABLED"}
	}
	return SpawnPolicyDecision{Allowed: true}
}

// SpawnProposalEffect summarizes the projected outcome of a single spawn rule
// for an event proposal before approval.
type SpawnProposalEffect struct {
	ProcessDefID          string          `json:"process_def_id"`
	ProcessDefVersion     uint64          `json:"process_def_version"`
	ManifestDigest        string          `json:"manifest_digest,omitempty"`
	RuleID                string          `json:"rule_id"`
	TriggerEventID        string          `json:"trigger_event_id"`
	NormalizedBusinessKey string          `json:"normalized_business_key,omitempty"`
	EffectKind            SpawnEffectKind `json:"effect_kind"`
	TargetInstanceID      string          `json:"target_instance_id,omitempty"`
	InitStateID           string          `json:"init_state_id,omitempty"`
	CandidateInstanceIDs  []string        `json:"candidate_instance_ids,omitempty"`
	Reason                string          `json:"reason,omitempty"`
}

// SpawnProposalSummary captures the frozen spawn effect preview attached to a
// pending PR proposal and re-evaluated before approval.
type SpawnProposalSummary struct {
	EventEntityID     string                `json:"event_entity_id"`
	SpacePath         string                `json:"space_path"`
	StrictNoAutoSpawn bool                  `json:"strict_no_auto_spawn,omitempty"`
	PolicyAllowed     bool                  `json:"policy_allowed"`
	PolicyReason      string                `json:"policy_reason,omitempty"`
	Effects           []SpawnProposalEffect `json:"effects"`
}

// SpawnWriteGateDecision extends WriteGateDecision with an optional spawn
// proposal effect summary for PR preview and pre-approval drift verification.
type SpawnWriteGateDecision struct {
	WriteGateDecision
	SpawnSummary *SpawnProposalSummary `json:"spawn_summary,omitempty"`
}

// EvaluateV2WriteGateWithSpawn evaluates the standard V2 write gate and
// attaches a canonicalized spawn effect summary when present.
func EvaluateV2WriteGateWithSpawn(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
	summary *SpawnProposalSummary,
) (SpawnWriteGateDecision, error) {
	base, err := EvaluateV2WriteGate(cat, principal, spacePath)
	if err != nil {
		return SpawnWriteGateDecision{}, err
	}
	out := SpawnWriteGateDecision{WriteGateDecision: base}
	if summary != nil {
		canonical := CanonicalizeSpawnProposalSummary(*summary)
		out.SpawnSummary = &canonical
	}
	return out, nil
}

// BuildSpawnProposalEffect projects a pure SpawnEvalResult into a deterministic
// SpawnProposalEffect for PR preview and drift comparison.
func BuildSpawnProposalEffect(
	rule SpawnRuleSpec,
	manifest SemanticManifest,
	eventID string,
	eval SpawnEvalResult,
) SpawnProposalEffect {
	effect := SpawnProposalEffect{
		ProcessDefID:          rule.ProcessDefID,
		ProcessDefVersion:     manifest.Version,
		ManifestDigest:        manifest.SemanticDigest,
		RuleID:                rule.RuleID,
		TriggerEventID:        eventID,
		NormalizedBusinessKey: eval.NormalizedBusinessKey,
	}
	switch eval.Outcome {
	case SpawnOutcomeSpawn:
		effect.EffectKind = SpawnEffectCreateInstance
		if eval.Decision != nil {
			effect.InitStateID = eval.Decision.InitStateID
			if effect.NormalizedBusinessKey == "" {
				effect.NormalizedBusinessKey = eval.Decision.NormalizedBusinessKey
			}
		}
	case SpawnOutcomeReuseActive:
		effect.EffectKind = SpawnEffectAdvanceExisting
		effect.TargetInstanceID = eval.ReusedInstanceID
	case SpawnOutcomeAmbiguousActiveInstances:
		effect.EffectKind = SpawnEffectAmbiguous
		effect.CandidateInstanceIDs = sortedNonEmptyCopy(eval.CandidateInstanceIDs)
	case SpawnOutcomeNoMatch:
		effect.EffectKind = SpawnEffectNoOp
		effect.Reason = string(eval.Outcome)
	default:
		effect.EffectKind = SpawnEffectBlocked
		effect.Reason = eval.DeferredReason
		if effect.Reason == "" {
			effect.Reason = string(eval.Outcome)
		}
	}
	return effect
}

// CanonicalizeSpawnProposalSummary returns a deep copy with effects and
// candidate IDs sorted deterministically.
func CanonicalizeSpawnProposalSummary(summary SpawnProposalSummary) SpawnProposalSummary {
	out := summary
	out.Effects = make([]SpawnProposalEffect, len(summary.Effects))
	for i, eff := range summary.Effects {
		eff.CandidateInstanceIDs = sortedNonEmptyCopy(eff.CandidateInstanceIDs)
		out.Effects[i] = eff
	}
	sort.Slice(out.Effects, func(i, j int) bool {
		if out.Effects[i].ProcessDefID != out.Effects[j].ProcessDefID {
			return out.Effects[i].ProcessDefID < out.Effects[j].ProcessDefID
		}
		if out.Effects[i].RuleID != out.Effects[j].RuleID {
			return out.Effects[i].RuleID < out.Effects[j].RuleID
		}
		return out.Effects[i].NormalizedBusinessKey < out.Effects[j].NormalizedBusinessKey
	})
	return out
}

// SpawnEffectDrift describes a single rule whose projected effect drifted
// between PR submission/re-preview and administrator approval.
type SpawnEffectDrift struct {
	ProcessDefID          string               `json:"process_def_id"`
	RuleID                string               `json:"rule_id"`
	NormalizedBusinessKey string               `json:"normalized_business_key,omitempty"`
	Before                *SpawnProposalEffect `json:"before,omitempty"`
	After                 *SpawnProposalEffect `json:"after,omitempty"`
	Reason                string               `json:"reason"`
}

// SpawnProposalDriftResult captures the full comparison between the original
// PR spawn preview and the freshly re-evaluated state at approval time.
type SpawnProposalDriftResult struct {
	Drifted bool                 `json:"drifted"`
	Drifts  []SpawnEffectDrift   `json:"drifts"`
	Before  SpawnProposalSummary `json:"before"`
	After   SpawnProposalSummary `json:"after"`
}

// CheckSpawnProposalDrift compares original and current SpawnProposalSummary
// values and reports every semantic drift (target instance, effect kind,
// definition version/digest, business key, policy, or rule set changes).
func CheckSpawnProposalDrift(original, current SpawnProposalSummary) SpawnProposalDriftResult {
	before := CanonicalizeSpawnProposalSummary(original)
	after := CanonicalizeSpawnProposalSummary(current)
	res := SpawnProposalDriftResult{Before: before, After: after}
	if before.PolicyAllowed != after.PolicyAllowed || before.StrictNoAutoSpawn != after.StrictNoAutoSpawn {
		res.Drifted = true
		res.Drifts = append(res.Drifts, SpawnEffectDrift{
			Reason: "POLICY_CHANGED",
		})
	}
	beforeMap := indexSpawnProposalEffects(before.Effects)
	afterMap := indexSpawnProposalEffects(after.Effects)
	keys := mergedSpawnEffectKeys(beforeMap, afterMap)
	for _, key := range keys {
		bEff, hasBefore := beforeMap[key]
		aEff, hasAfter := afterMap[key]
		if drift, changed := diffSpawnProposalEffect(bEff, hasBefore, aEff, hasAfter); changed {
			res.Drifted = true
			res.Drifts = append(res.Drifts, drift)
		}
	}
	return res
}

func indexSpawnProposalEffects(effects []SpawnProposalEffect) map[string]SpawnProposalEffect {
	idx := make(map[string]SpawnProposalEffect, len(effects))
	for _, eff := range effects {
		idx[eff.ProcessDefID+"\x00"+eff.RuleID] = eff
	}
	return idx
}

func mergedSpawnEffectKeys(a, b map[string]SpawnProposalEffect) []string {
	seen := make(map[string]bool, len(a)+len(b))
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range b {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func diffSpawnProposalEffect(
	before SpawnProposalEffect,
	hasBefore bool,
	after SpawnProposalEffect,
	hasAfter bool,
) (SpawnEffectDrift, bool) {
	if !hasBefore && hasAfter {
		aCopy := after
		return SpawnEffectDrift{
			ProcessDefID:          after.ProcessDefID,
			RuleID:                after.RuleID,
			NormalizedBusinessKey: after.NormalizedBusinessKey,
			After:                 &aCopy,
			Reason:                "RULE_ADDED",
		}, true
	}
	if hasBefore && !hasAfter {
		bCopy := before
		return SpawnEffectDrift{
			ProcessDefID:          before.ProcessDefID,
			RuleID:                before.RuleID,
			NormalizedBusinessKey: before.NormalizedBusinessKey,
			Before:                &bCopy,
			Reason:                "RULE_REMOVED",
		}, true
	}
	reason := spawnEffectDriftReason(before, after)
	if reason == "" {
		return SpawnEffectDrift{}, false
	}
	bCopy, aCopy := before, after
	return SpawnEffectDrift{
		ProcessDefID:          after.ProcessDefID,
		RuleID:                after.RuleID,
		NormalizedBusinessKey: after.NormalizedBusinessKey,
		Before:                &bCopy,
		After:                 &aCopy,
		Reason:                reason,
	}, true
}

func spawnEffectDriftReason(before, after SpawnProposalEffect) string {
	switch {
	case before.EffectKind != after.EffectKind:
		return "EFFECT_KIND_CHANGED"
	case before.TargetInstanceID != after.TargetInstanceID:
		return "TARGET_INSTANCE_CHANGED"
	case before.ProcessDefVersion != after.ProcessDefVersion || before.ManifestDigest != after.ManifestDigest:
		return "DEFINITION_VERSION_CHANGED"
	case before.NormalizedBusinessKey != after.NormalizedBusinessKey:
		return "BUSINESS_KEY_CHANGED"
	case before.InitStateID != after.InitStateID:
		return "INIT_STATE_CHANGED"
	case !slices.Equal(before.CandidateInstanceIDs, after.CandidateInstanceIDs):
		return "CANDIDATES_CHANGED"
	default:
		return ""
	}
}

// EvaluateSpawnEvidenceOrigin enforces the CE-22 evidence red line:
// human reporters may rely on self-attestation, whereas independent or
// delegated agents MUST bind at least one explicit active Observation.
func EvaluateSpawnEvidenceOrigin(
	principal protocol.CallerPrincipal,
	boundObsIDs []string,
	delegationID string,
) error {
	if err := principal.Validate(); err != nil {
		return err
	}
	if principal.Kind != protocol.PrincipalAgent {
		return nil
	}
	for _, id := range boundObsIDs {
		if strings.TrimSpace(id) != "" {
			return nil
		}
	}
	if strings.TrimSpace(delegationID) != "" {
		return fmt.Errorf(
			"%w: delegated agent %s (delegation %s) cannot fabricate human self-report without an explicit Observation",
			ErrAgentObservationRequired, principal.IdentityID, delegationID,
		)
	}
	return fmt.Errorf(
		"%w: agent %s cannot fabricate human self-report without an explicit Observation",
		ErrAgentObservationRequired, principal.IdentityID,
	)
}

func sortedNonEmptyCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
