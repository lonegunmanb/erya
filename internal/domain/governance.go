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
	FlaggedReceiptIDs   []string         `json:"flagged_receipt_ids,omitempty"`
	ReopenedInquiries   []string         `json:"reopened_inquiries,omitempty"`
	SupersededInquiries []string         `json:"superseded_inquiries,omitempty"`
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
	RolledBackRevIDs   []uint64  `json:"rolled_back_rev_ids,omitempty"`
	SkippedApprovedIDs []uint64  `json:"skipped_approved_ids,omitempty"`
	TombstoneCount     int       `json:"tombstone_count"`
	FlaggedReceiptIDs  []string  `json:"flagged_receipt_ids,omitempty"`
	ReopenedInquiries  []string  `json:"reopened_inquiries,omitempty"`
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

// PendingOrigin carries provenance and write-through projection metadata that
// must survive persistence when a mutation is queued for human review.
type PendingOrigin struct {
	FromSpace        string
	NotifyViaSpace   string
	NotifyLinkID     string
	HoistOpID        string
	HoistOldHostPath string
	HoistNewHostPath string
	HoistOldEntityID string
	HoistNewAnchorID string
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
	return ApplySpaceMutationWithOrigin(
		cat, ancestorOntologies, state, principal, viaSymlink, summary, mut, PendingOrigin{},
	)
}

func ApplySpaceMutationWithOrigin(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
	origin PendingOrigin,
) (SpaceState, ApplyResult, error) {
	if mut.IsEmpty() {
		return state, ApplyResult{}, fmt.Errorf("%w: space %q", ErrEmptyMutation, state.SpacePath)
	}
	if err := requireWritePermission(cat, principal, state.SpacePath, viaSymlink); err != nil {
		return state, ApplyResult{}, err
	}
	if principal.Kind == protocol.PrincipalAgent {
		return applyAgentSpaceMutation(cat, ancestorOntologies, state, principal, viaSymlink, summary, mut, origin)
	}
	return applyDirectSpaceMutation(ancestorOntologies, state, principal, viaSymlink, summary, mut)
}

func EvaluateV2WriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) (WriteGateDecision, error) {
	return evaluateV2WriteGate(cat, principal, spacePath, "")
}

func evaluateV2WriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	hostPath string,
	viaSymlink string,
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
		return evaluateHumanWriteGate(cat, principal, host, viaSymlink)
	case protocol.PrincipalAgent:
		return evaluateAgentWriteGate(cat, principal, host, viaSymlink)
	default:
		return evaluateSystemWriteGate(cat, principal, host), nil
	}
}

func evaluateHumanWriteGate(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	host string,
	viaSymlink string,
) (WriteGateDecision, error) {
	perm, err := EffectivePermissions(cat, principal, host)
	if err != nil {
		return WriteGateDecision{}, err
	}
	decision := humanWriteGateForPerm(perm)
	if decision.Outcome == WriteGateReject || viaSymlink == "" {
		return decision, nil
	}
	symPerm, err := EffectivePermissions(cat, principal, viaSymlink)
	if err != nil {
		return WriteGateDecision{}, err
	}
	if !symPerm.Has(PermWrite) && !symPerm.Has(PermGovern) {
		return WriteGateDecision{Outcome: WriteGateReject, Reason: "missing symlink write permission"}, nil
	}
	return decision, nil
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
	viaSymlink string,
) (WriteGateDecision, error) {
	mode, err := EffectiveAgentMode(cat, host)
	if err != nil {
		return WriteGateDecision{}, err
	}
	if viaSymlink != "" {
		viaMode, err := EffectiveAgentMode(cat, viaSymlink)
		if err != nil {
			return WriteGateDecision{}, err
		}
		if viaMode == AgentModeReadOnly {
			return WriteGateDecision{
				Outcome:   WriteGateReject,
				AgentMode: AgentModeReadOnly,
				Reason:    "symlink entry is READ_ONLY",
			}, nil
		}
	}
	if mode == AgentModeReadOnly {
		return WriteGateDecision{
			Outcome:   WriteGateReject,
			AgentMode: AgentModeReadOnly,
			Reason:    "host space is READ_ONLY",
		}, nil
	}
	hasWrite, err := agentHasWritePerms(cat, principal, host, viaSymlink)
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
	host, viaSymlink string,
) (bool, error) {
	perm, err := EffectivePermissions(cat, principal, host)
	if err != nil {
		return false, err
	}
	if !perm.Has(PermWrite) {
		return false, nil
	}
	if viaSymlink == "" {
		return true, nil
	}
	symPerm, err := EffectivePermissions(cat, principal, viaSymlink)
	if err != nil {
		return false, err
	}
	return symPerm.Has(PermWrite), nil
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
	viaSymlink string,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, error) {
	return ApplySpaceMutationV2WithOrigin(
		cat, ancestorOntologies, state, principal, viaSymlink, summary, mut, writeDiffMaxFacts, PendingOrigin{},
	)
}

func ApplySpaceMutationV2WithOrigin(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
	origin PendingOrigin,
) (SpaceState, ApplyResult, error) {
	if mut.IsEmpty() {
		return state, ApplyResult{}, fmt.Errorf("%w: space %q", ErrEmptyMutation, state.SpacePath)
	}
	decision, err := evaluateV2WriteGate(cat, principal, state.SpacePath, viaSymlink)
	if err != nil {
		return state, ApplyResult{}, err
	}
	switch decision.Outcome {
	case WriteGateReject:
		return state, ApplyResult{}, writeGateRejectionError(decision)
	case WriteGatePending:
		next, result := enqueuePendingRevision(ancestorOntologies, state, principal, viaSymlink, summary, mut, origin)
		return next, result, nil
	default:
		return applyDirectV2Mutation(
			ancestorOntologies, state, principal, viaSymlink, summary, mut, writeDiffMaxFacts,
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
	viaSymlink string,
	summary string,
	mut WriteMutation,
	writeDiffMaxFacts int,
) (SpaceState, ApplyResult, error) {
	committed, rev, err := commitMutationOntoState(
		ancestorOntologies, state, principal, viaSymlink, summary, mut, nil,
	)
	if err != nil {
		return state, ApplyResult{}, err
	}
	finalized, flagged, reopened, superseded, err := finalizeSpaceEvaluationWithOptions(
		ancestorOntologies, committed, mut.CaseID, EvalOptions{MaxCreatedFacts: writeDiffMaxFacts},
	)
	if err != nil {
		if errors.Is(err, ErrEvalFactLimitExceeded) {
			rebuildBoundedAdjacency(ancestorOntologies, &committed, mut.CaseID)
			return committed, ApplyResult{
				Outcome:     OutcomeCommitted,
				Revision:    &rev,
				NeedsReeval: true,
			}, nil
		}
		return state, ApplyResult{}, err
	}
	return finalized, ApplyResult{
		Outcome:             OutcomeCommitted,
		Revision:            &rev,
		FlaggedReceiptIDs:   flagged,
		ReopenedInquiries:   reopened,
		SupersededInquiries: superseded,
	}, nil
}

func rebuildBoundedAdjacency(ancestors []OntologyLayer, state *SpaceState, caseID string) {
	onto := mutationEffectiveOntology(ancestors, *state, caseID)
	mergeMissingTerms(&onto, footprintOntology(*state))
	state.Adjacency = RebuildSpaceAdjacency(onto, *state)
}

func applyDirectSpaceMutation(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
) (SpaceState, ApplyResult, error) {
	committed, rev, err := commitMutationOntoState(ancestorOntologies, state, principal, viaSymlink, summary, mut, nil)
	if err != nil {
		return state, ApplyResult{}, err
	}
	finalized, flagged, reopened, superseded, err := finalizeSpaceEvaluation(ancestorOntologies, committed, mut.CaseID)
	if err != nil {
		return state, ApplyResult{}, err
	}
	result := ApplyResult{
		Outcome:             OutcomeCommitted,
		Revision:            &rev,
		FlaggedReceiptIDs:   flagged,
		ReopenedInquiries:   reopened,
		SupersededInquiries: superseded,
	}
	return finalized, result, nil
}

func applyAgentSpaceMutation(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
	origin PendingOrigin,
) (SpaceState, ApplyResult, error) {
	if viaSymlink != "" {
		mode, err := EffectiveAgentMode(cat, viaSymlink)
		if err != nil {
			return state, ApplyResult{}, err
		}
		if mode == AgentModeReadOnly {
			return state, ApplyResult{}, fmt.Errorf("%w: entry %q", ErrAgentModeReadOnly, viaSymlink)
		}
	}
	hostMode, err := EffectiveAgentMode(cat, state.SpacePath)
	if err != nil {
		return state, ApplyResult{}, err
	}
	if hostMode == AgentModeReadOnly {
		return state, ApplyResult{}, fmt.Errorf("%w: host %q", ErrAgentModeReadOnly, state.SpacePath)
	}
	committed, rev, err := commitMutationOntoState(ancestorOntologies, state, principal, viaSymlink, summary, mut, nil)
	if err != nil {
		return state, ApplyResult{}, err
	}
	finalized, flagged, reopened, superseded, err := finalizeSpaceEvaluation(ancestorOntologies, committed, mut.CaseID)
	if err != nil {
		return state, ApplyResult{}, err
	}
	if hostMode == AgentModeReviewRequired {
		next, result := enqueuePendingRevision(ancestorOntologies, state, principal, viaSymlink, summary, mut, origin)
		return next, result, nil
	}
	result := ApplyResult{
		Outcome:             OutcomeCommitted,
		Revision:            &rev,
		FlaggedReceiptIDs:   flagged,
		ReopenedInquiries:   reopened,
		SupersededInquiries: superseded,
	}
	return finalized, result, nil
}

func enqueuePendingRevision(
	ancestors []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
	origin PendingOrigin,
) (SpaceState, ApplyResult) {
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
		ID:               fmt.Sprintf("pend-%d", pendingNum),
		SpacePath:        next.SpacePath,
		ViaSymlink:       viaSymlink,
		FromSpace:        origin.FromSpace,
		NotifyViaSpace:   origin.NotifyViaSpace,
		NotifyLinkID:     origin.NotifyLinkID,
		HoistOpID:        origin.HoistOpID,
		HoistOldHostPath: origin.HoistOldHostPath,
		HoistNewHostPath: origin.HoistNewHostPath,
		HoistOldEntityID: origin.HoistOldEntityID,
		HoistNewAnchorID: origin.HoistNewAnchorID,
		Author:           principal,
		Summary:          summary,
		Mutation:         cloneWriteMutation(mut),
		TargetEntityIDs:  extractTargetEntityIDs(ancestors, state, mut),
		QueuedSeq:        seq,
		Status:           PendingQueued,
	}
	next.PendingQueue = append(next.PendingQueue, clonePendingRevision(pending))
	resultPending := clonePendingRevision(pending)
	return next, ApplyResult{Outcome: OutcomeQueuedForReview, Pending: &resultPending}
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
		ancestorOntologies, next, pending.Author, pending.ViaSymlink,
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
		c.collectID(mention.HoistedAnchor)
	}
	for _, claim := range mut.Claims {
		c.collectClaim(claim, false)
	}
	for _, tombstone := range mut.Tombstones {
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
		mutTombstones: make(map[string]Tombstone, len(mut.Tombstones)),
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
	if mention, ok := c.mutMentions[id]; ok {
		c.collectID(mention.HoistedAnchor)
		return
	}
	if mention, ok := c.state.Ledger.Mentions[id]; ok {
		c.collectID(mention.HoistedAnchor)
	}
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
	baseline := EffectiveBaselineFacts(state)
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

func requireWritePermission(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	hostPath string,
	viaSymlink string,
) error {
	perm, err := EffectivePermissions(cat, principal, hostPath)
	if err != nil {
		return err
	}
	if !perm.Has(PermWrite) {
		return fmt.Errorf("%w: %s lacks PermWrite on %q", ErrPermissionDenied, principal.IdentityID, hostPath)
	}
	if viaSymlink == "" {
		return nil
	}
	perm, err = EffectivePermissions(cat, principal, viaSymlink)
	if err != nil {
		return err
	}
	if !perm.Has(PermWrite) {
		return fmt.Errorf("%w: %s lacks PermWrite on %q", ErrPermissionDenied, principal.IdentityID, viaSymlink)
	}
	return nil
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
		obs.Seq = seq
		_, existed := next.Ledger.Observations[obs.ID]
		updated, err := AppendObservation(next.Ledger, obs)
		if err != nil {
			return mutationAdded{}, err
		}
		next.Ledger = updated
		if !existed {
			added.obs = append(added.obs, obs.ID)
		}
	}
	for _, mention := range mut.Mentions {
		mention.Seq = seq
		updated, err := RegisterMention(next.Ledger, onto, mention)
		if err != nil {
			return mutationAdded{}, err
		}
		next.Ledger = updated
	}
	for _, claim := range mut.Claims {
		claim.Seq = seq
		_, existed := next.Ledger.Claims[claim.ID]
		updated, err := AppendClaim(next.Ledger, onto, claim)
		if err != nil {
			return mutationAdded{}, err
		}
		next.Ledger = updated
		if !existed {
			added.claims = append(added.claims, claim.ID)
		}
	}
	for _, link := range mut.MentionLinks {
		link.Seq = seq
		_, existed := next.Ledger.MentionLinks[link.ID]
		updated, err := AppendMentionLink(next.Ledger, link)
		if err != nil {
			return mutationAdded{}, err
		}
		next.Ledger = updated
		if !existed {
			added.links = append(added.links, link.ID)
		}
	}
	for _, tombstone := range mut.Tombstones {
		tombstone.Seq = seq
		_, existed := next.Ledger.Tombstones[tombstone.ID]
		updated, err := AppendTombstone(next.Ledger, tombstone)
		if err != nil {
			return mutationAdded{}, err
		}
		next.Ledger = updated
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
	viaSymlink string,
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
		ViaSymlink:        viaSymlink,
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
	onto := mutationEffectiveOntology(ancestors, state, caseID)
	mergeMissingTerms(&onto, footprintOntology(state))
	snap, err := EvaluateSpace(onto, EffectiveBaselineFacts(state), state.Ledger, opts)
	if err != nil {
		return state, nil, nil, nil, err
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
	return state, flagged, reopened, superseded, nil
}
