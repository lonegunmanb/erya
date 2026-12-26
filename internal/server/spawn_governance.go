package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// ErrCodeSpawnProposalDrifted is returned (409) when a pending spawn PR's
	// target or effect drifted between submission/re-preview and approval.
	ErrCodeSpawnProposalDrifted = "SPAWN_PROPOSAL_DRIFTED"
	// ErrCodeAgentObservationRequired is returned (403) when an independent or
	// delegated agent attempts to record/trigger an event without an explicit
	// active Observation binding (CE-22 red line).
	ErrCodeAgentObservationRequired = "AGENT_OBSERVATION_REQUIRED"
	// ErrCodeSpawnProposalPreviewMissing is returned (409) when an event proposal
	// lacks its required persisted spawn preview/strictness record at approval time.
	ErrCodeSpawnProposalPreviewMissing = "SPAWN_PROPOSAL_PREVIEW_MISSING"
	// ErrCodeSpawnExecutionIncomplete is returned (503) when a committed event or
	// approved proposal's spawn execution fails and requires idempotent recovery.
	ErrCodeSpawnExecutionIncomplete = "SPAWN_EXECUTION_INCOMPLETE"

	spawnSpacePolicyOpPrefix    = "__spawn_space_policy__:"
	spawnEventStrictOpPrefix    = "__spawn_event_strict__:"
	spawnProposalRecordOpPrefix = "__spawn_proposal_preview__:"

	spawnPolicyVersionAllowed    uint64 = 1
	spawnPolicyVersionDisallowed uint64 = 2
	spawnStrictVersionEnabled    uint64 = 1
)

type wikiPutWithSpawnReq struct {
	WikiPutReq
	StrictNoAutoSpawn bool `json:"strict_no_auto_spawn,omitempty"`
}

type wikiPublishDraftWithSpawnReq struct {
	WikiPublishDraftReq
	StrictNoAutoSpawn bool `json:"strict_no_auto_spawn,omitempty"`
}

type wikiReviewWithSpawnReq struct {
	WikiReviewReq
	PreviewDigest         string                       `json:"preview_digest,omitempty"`
	ConfirmedSpawnSummary *domain.SpawnProposalSummary `json:"confirmed_spawn_summary,omitempty"`
}

type wikiPutSpawnResp struct {
	Document      *collab.WikiDocument         `json:"document,omitempty"`
	Proposal      *collab.WikiProposal         `json:"proposal,omitempty"`
	CanonicalURI  string                       `json:"canonical_uri,omitempty"`
	DisplayURI    string                       `json:"display_uri,omitempty"`
	SpawnSummary  *domain.SpawnProposalSummary `json:"spawn_summary,omitempty"`
	PreviewDigest string                       `json:"preview_digest,omitempty"`
	SpawnResults  []SpawnSagaResult            `json:"spawn_results"`
}

type wikiReviewSpawnResp struct {
	Proposal     collab.WikiProposal  `json:"proposal"`
	Document     *collab.WikiDocument `json:"document,omitempty"`
	SpawnResults []SpawnSagaResult    `json:"spawn_results"`
}

// SpaceSpawnPolicyResp is returned by GET/PUT /api/v1/spaces/spawn-policy.
type SpaceSpawnPolicyResp struct {
	SpacePath      string `json:"space_path"`
	AllowAutoSpawn bool   `json:"allow_auto_spawn"`
}

type setSpaceSpawnPolicyReq struct {
	SpacePath      string `json:"space_path"`
	AllowAutoSpawn *bool  `json:"allow_auto_spawn"`
}

// SpawnProposalDriftDetails is the structured 409 SPAWN_PROPOSAL_DRIFTED payload
// consumed by ReviewInboxView / SpawnDriftReviewCard for re-preview confirmation.
type SpawnProposalDriftDetails struct {
	ProposalID         string                      `json:"proposal_id"`
	Before             domain.SpawnProposalSummary `json:"before"`
	After              domain.SpawnProposalSummary `json:"after"`
	Drifts             []domain.SpawnEffectDrift   `json:"drifts"`
	FreshPreviewDigest string                      `json:"fresh_preview_digest"`
}

// SpawnExecutionIncompleteDetails is returned (503) when an approved proposal
// or committed event's spawn execution fails and can be idempotently recovered.
type SpawnExecutionIncompleteDetails struct {
	ProposalID  string            `json:"proposal_id,omitempty"`
	EntityID    string            `json:"entity_id"`
	Approved    bool              `json:"approved,omitempty"`
	Recoverable bool              `json:"recoverable"`
	Error       string            `json:"error"`
	Completed   []SpawnSagaResult `json:"completed,omitempty"`
}

// SpawnProposalPreviewResp is returned by GET .../spawn-preview and POST .../repreview.
type SpawnProposalPreviewResp struct {
	ProposalID        string                       `json:"proposal_id"`
	SpawnSummary      domain.SpawnProposalSummary  `json:"spawn_summary"`
	PreviewDigest     string                       `json:"preview_digest"`
	LiveSummary       *domain.SpawnProposalSummary `json:"live_summary,omitempty"`
	Drifted           bool                         `json:"drifted,omitempty"`
	EditorPrincipal   string                       `json:"editor_principal,omitempty"`
	DelegationID      string                       `json:"delegation_id,omitempty"`
	ReviewerPrincipal string                       `json:"reviewer_principal,omitempty"`
	BoundObsIDs       []string                     `json:"bound_obs_ids"`
}

// SpawnRecomputeResp is returned by POST /api/v1/events/{entityID}/recompute-spawns.
type SpawnRecomputeResp struct {
	EventEntityID     string            `json:"event_entity_id"`
	StrictNoAutoSpawn bool              `json:"strict_no_auto_spawn"`
	SpawnResults      []SpawnSagaResult `json:"spawn_results"`
}

type spawnProposalRecord struct {
	Summary              domain.SpawnProposalSummary `json:"summary"`
	StrictNoAutoSpawn    bool                        `json:"strict_no_auto_spawn,omitempty"`
	EditorPrincipal      string                      `json:"editor_principal,omitempty"`
	DelegationID         string                      `json:"delegation_id,omitempty"`
	ReviewerPrincipal    string                      `json:"reviewer_principal,omitempty"`
	BoundObsIDs          []string                    `json:"bound_obs_ids"`
	SpawnPendingRecovery bool                        `json:"spawn_pending_recovery,omitempty"`
	LastSpawnError       string                      `json:"last_spawn_error,omitempty"`
}

// SpawnGovernance enforces 3-way conjunctive auto-spawn policy, durable
// strict_no_auto_spawn persistence, PR drift re-verification, and the
// human self-report vs delegated Agent Observation red line (Slice 080).
type SpawnGovernance struct {
	client      *ActorClient
	store       collab.Store
	spawnSaga   *SpawnSagaCoordinator
	workspaceID domain.WorkspaceID

	mu             sync.RWMutex
	memSpacePolicy map[string]bool
	memEventStrict map[string]bool
	memProposals   map[string]spawnProposalRecord
}

func newSpawnGovernance(
	client *ActorClient,
	store collab.Store,
	spawnSaga *SpawnSagaCoordinator,
) *SpawnGovernance {
	return &SpawnGovernance{
		client:         client,
		store:          store,
		spawnSaga:      spawnSaga,
		memSpacePolicy: make(map[string]bool),
		memEventStrict: make(map[string]bool),
		memProposals:   make(map[string]spawnProposalRecord),
	}
}

// --- Space-level allow_auto_spawn policy persistence & REST ---

// SpaceAllowsAutoSpawn returns the durable space-level allow_auto_spawn policy.
// Unset spaces default to true; store read errors fail closed (false, err).
func (g *SpawnGovernance) SpaceAllowsAutoSpawn(ctx context.Context, spacePath string) (bool, error) {
	if g == nil {
		return true, nil
	}
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return false, err
	}
	if g.store != nil {
		op, err := g.store.GetWikiSagaOperation(ctx, spawnSpacePolicyOpPrefix+norm)
		if err == nil {
			return op.TargetVersion != spawnPolicyVersionDisallowed, nil
		}
		if !errors.Is(err, collab.ErrNotFound) {
			return false, err
		}
		return true, nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	allowed, ok := g.memSpacePolicy[norm]
	if !ok {
		return true, nil
	}
	return allowed, nil
}

// SetSpaceAllowsAutoSpawn durably persists the space-level allow_auto_spawn policy.
func (g *SpawnGovernance) SetSpaceAllowsAutoSpawn(ctx context.Context, spacePath string, allow bool) error {
	if g == nil {
		return errors.New("server: spawn governance not initialized")
	}
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return err
	}
	if g.store != nil {
		ver := spawnPolicyVersionAllowed
		if !allow {
			ver = spawnPolicyVersionDisallowed
		}
		return g.store.PutWikiSagaOperation(ctx, collab.WikiSagaOperation{
			OperationID:    spawnSpacePolicyOpPrefix + norm,
			EntityID:       norm,
			OwnerSpacePath: norm,
			TargetVersion:  ver,
		})
	}
	g.mu.Lock()
	g.memSpacePolicy[norm] = allow
	g.mu.Unlock()
	return nil
}

func (g *SpawnGovernance) handleGetSpaceSpawnPolicy(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	rawSpace := strings.TrimSpace(query.Get("space_path"))
	norm, err := domain.NormalizeSpacePath(rawSpace)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid space_path")
		return
	}
	snap, err := g.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		writeInternalError(w)
		return
	}
	node, exists := snap.Catalog.Spaces[norm]
	if !exists || node.Archived {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "space not found")
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, norm)
	if err != nil || !perm.Has(domain.PermRead) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	allow, err := g.SpaceAllowsAutoSpawn(r.Context(), norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, SpaceSpawnPolicyResp{SpacePath: norm, AllowAutoSpawn: allow})
}

func (g *SpawnGovernance) handleSetSpaceSpawnPolicy(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req setSpaceSpawnPolicyReq
	if !decodeV2OrFail(w, r, &req, "space_path", "allow_auto_spawn") {
		return
	}
	if req.AllowAutoSpawn == nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "allow_auto_spawn is required")
		return
	}
	allowAutoSpawn := *req.AllowAutoSpawn
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid space_path")
		return
	}
	if principal.Kind != protocol.PrincipalUser {
		WriteError(w, http.StatusForbidden, ErrCodeGovernanceHumanOnly, "only human governors may update space spawn policy")
		return
	}
	snap, err := g.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		writeInternalError(w)
		return
	}
	node, exists := snap.Catalog.Spaces[norm]
	if !exists || node.Archived {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "space not found")
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, norm)
	if err != nil || !perm.Has(domain.PermGovern) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	if err := g.SetSpaceAllowsAutoSpawn(r.Context(), norm, allowAutoSpawn); err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, SpaceSpawnPolicyResp{SpacePath: norm, AllowAutoSpawn: allowAutoSpawn})
}

// --- Monotonic event-level strict_no_auto_spawn persistence ---

// EventStrictNoAutoSpawn reports whether strict_no_auto_spawn=true was
// persisted for eventEntityID. Store read errors fail closed (true, err).
func (g *SpawnGovernance) EventStrictNoAutoSpawn(ctx context.Context, eventEntityID string) (bool, error) {
	if g == nil {
		return false, nil
	}
	id := strings.TrimSpace(eventEntityID)
	if id == "" {
		return false, nil
	}
	if g.store != nil {
		op, err := g.store.GetWikiSagaOperation(ctx, spawnEventStrictOpPrefix+id)
		if err == nil {
			return op.TargetVersion >= spawnStrictVersionEnabled, nil
		}
		if !errors.Is(err, collab.ErrNotFound) {
			return true, err
		}
		return false, nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.memEventStrict[id], nil
}

// PersistEventStrictNoAutoSpawn monotonically persists strict_no_auto_spawn=true
// for eventEntityID so future recomputations or definition upgrades emit zero spawns.
func (g *SpawnGovernance) PersistEventStrictNoAutoSpawn(ctx context.Context, eventEntityID, ownerSpace string) error {
	if g == nil {
		return nil
	}
	id := strings.TrimSpace(eventEntityID)
	if id == "" {
		return nil
	}
	if g.store != nil {
		return g.store.PutWikiSagaOperation(ctx, collab.WikiSagaOperation{
			OperationID:    spawnEventStrictOpPrefix + id,
			EntityID:       id,
			OwnerSpacePath: ownerSpace,
			TargetVersion:  spawnStrictVersionEnabled,
		})
	}
	g.mu.Lock()
	g.memEventStrict[id] = true
	g.mu.Unlock()
	return nil
}

// processDefAllowsAutoSpawn reports whether a process definition's Markdown
// permits automatic spawning (defaults to true unless explicitly disabled
// outside fenced code blocks).
func processDefAllowsAutoSpawn(markdown string) bool {
	inFence := false
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "allow_auto_spawn: false") ||
			strings.Contains(lower, "allow_auto_spawn=false") {
			return false
		}
	}
	return true
}

// --- Agent evidence red line (CE-22) ---

// validateAgentEvidence enforces that independent or delegated Agents bind at
// least one explicit active non-synthetic Observation on event mutations.
// Personal delegation tokens NEVER downgrade an Agent into a human self-reporter.
func (g *SpawnGovernance) validateAgentEvidence(
	ctx context.Context,
	meta domain.EntityMeta,
	view *wikiReadView,
	markdown string,
	plan *wikiPlan,
) *wikiError {
	if g == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil
	}
	authCtx, ok := AuthContextFromContext(ctx)
	if !ok {
		return nil
	}
	if authCtx.ActualPrincipal.Kind != protocol.PrincipalAgent {
		return nil
	}
	boundObsIDs := collectExplicitAgentObsIDs(view, meta.OwnerSpacePath, markdown, plan)
	if err := domain.EvaluateSpawnEvidenceOrigin(authCtx.ActualPrincipal, boundObsIDs, authCtx.DelegationID); err != nil {
		return &wikiError{
			Status:  http.StatusForbidden,
			Code:    ErrCodeAgentObservationRequired,
			Message: err.Error(),
		}
	}
	return nil
}

func collectExplicitAgentObsIDs(
	view *wikiReadView,
	ownerSpace string,
	markdown string,
	plan *wikiPlan,
) []string {
	var ledger domain.SpaceLedger
	if view != nil {
		ledger = view.ledgers[ownerSpace]
	}
	seen := make(map[string]bool)
	var valid []string
	addIfValid := func(obsID string) {
		id := strings.TrimSpace(obsID)
		if id == "" || seen[id] {
			return
		}
		obs, exists := ledger.Observations[id]
		if !exists || !domain.IsObservationActive(ledger, id, 0) {
			return
		}
		if _, syntheticFallback := wikiFallbackExcerptVersion(obs.Excerpt); syntheticFallback {
			return
		}
		seen[id] = true
		valid = append(valid, id)
	}
	if plan != nil {
		for _, cl := range plan.Mutation.Claims {
			addIfValid(cl.ObsID)
		}
	}
	parsed, _ := collab.ParseWikiMarkdown(markdown, nil)
	for _, p := range parsed {
		if p.ObservationID != "" {
			addIfValid(p.ObservationID)
		}
	}
	slices.Sort(valid)
	return valid
}

func validateEventLedgerAgentEvidence(eventEntityID string, ledger domain.SpaceLedger) error {
	hasAgentClaim := false
	hasExplicitActiveObs := false
	for id, cl := range ledger.Claims {
		if cl.Polarity != domain.PolarityPositive || !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		if len(cl.ArgMentionIDs) == 0 || cl.ArgMentionIDs[0] != eventEntityID {
			continue
		}
		if cl.Author.Kind == protocol.PrincipalAgent {
			hasAgentClaim = true
			if obs, ok := ledger.Observations[cl.ObsID]; ok && domain.IsObservationActive(ledger, cl.ObsID, 0) {
				if _, fallback := wikiFallbackExcerptVersion(obs.Excerpt); !fallback {
					hasExplicitActiveObs = true
				}
			}
		}
	}
	if hasAgentClaim && !hasExplicitActiveObs {
		return domain.ErrAgentObservationRequired
	}
	return nil
}

// --- PR Proposal Spawn Preview & Drift Re-Verification ---

func (g *SpawnGovernance) saveProposalRecord(ctx context.Context, proposalID, entityID, ownerSpace string, rec spawnProposalRecord) error {
	if g == nil {
		return nil
	}
	rec.Summary = domain.CanonicalizeSpawnProposalSummary(rec.Summary)
	if g.store != nil {
		raw, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		return g.store.PutWikiSagaOperation(ctx, collab.WikiSagaOperation{
			OperationID:    spawnProposalRecordOpPrefix + proposalID,
			ProposalID:     proposalID,
			EntityID:       entityID,
			OwnerSpacePath: ownerSpace,
			TargetVersion:  1,
			ObservationIDs: []string{string(raw)},
		})
	}
	g.mu.Lock()
	g.memProposals[proposalID] = rec
	g.mu.Unlock()
	return nil
}

func (g *SpawnGovernance) loadProposalRecord(ctx context.Context, proposalID string) (spawnProposalRecord, bool, error) {
	if g == nil {
		return spawnProposalRecord{}, false, nil
	}
	if g.store != nil {
		op, err := g.store.GetWikiSagaOperation(ctx, spawnProposalRecordOpPrefix+proposalID)
		if errors.Is(err, collab.ErrNotFound) {
			return spawnProposalRecord{}, false, nil
		}
		if err != nil {
			return spawnProposalRecord{}, false, err
		}
		if len(op.ObservationIDs) == 0 {
			return spawnProposalRecord{}, false, nil
		}
		var rec spawnProposalRecord
		if err := json.Unmarshal([]byte(op.ObservationIDs[0]), &rec); err != nil {
			return spawnProposalRecord{}, false, err
		}
		return rec, true, nil
	}
	g.mu.RLock()
	rec, ok := g.memProposals[proposalID]
	g.mu.RUnlock()
	return rec, ok, nil
}

// ComputeSpawnProposalDigest computes a deterministic SHA-256 hex digest of a
// canonicalized SpawnProposalSummary for re-preview confirmation handshakes.
func ComputeSpawnProposalDigest(summary domain.SpawnProposalSummary) string {
	canonical := domain.CanonicalizeSpawnProposalSummary(summary)
	raw, _ := json.Marshal(canonical)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PreviewEventProposal computes the deterministic SpawnProposalSummary for an
// event mutation (either before commit on a simulated ledger, or live on the
// current ledger + plan).
func (g *SpawnGovernance) PreviewEventProposal(
	ctx context.Context,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	plan *wikiPlan,
	strictNoAutoSpawn bool,
) (domain.SpawnProposalSummary, error) {
	summary := domain.SpawnProposalSummary{
		EventEntityID:     meta.EntityID,
		SpacePath:         meta.OwnerSpacePath,
		StrictNoAutoSpawn: strictNoAutoSpawn,
		Effects:           []domain.SpawnProposalEffect{},
	}
	if g == nil || g.client == nil || g.spawnSaga == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		summary.PolicyAllowed = false
		summary.PolicyReason = "NOT_EVENT"
		return summary, nil
	}
	persistedStrict, err := g.EventStrictNoAutoSpawn(ctx, meta.EntityID)
	if err != nil {
		return summary, err
	}
	spaceAllows, err := g.SpaceAllowsAutoSpawn(ctx, meta.OwnerSpacePath)
	if err != nil {
		return summary, err
	}
	topPolicy := domain.EvaluateSpawnConjunctivePolicy(domain.SpawnPolicyInput{
		SpaceAllowsAutoSpawn:       spaceAllows,
		ProcessDefAllowsAutoSpawn:  true,
		StrictNoAutoSpawn:          strictNoAutoSpawn,
		PersistedStrictNoAutoSpawn: persistedStrict,
	})
	summary.StrictNoAutoSpawn = strictNoAutoSpawn || persistedStrict
	summary.PolicyAllowed = topPolicy.Allowed
	summary.PolicyReason = topPolicy.Reason
	if !topPolicy.Allowed {
		return domain.CanonicalizeSpawnProposalSummary(summary), nil
	}

	simLedger, err := g.buildSimulatedLedger(ctx, meta.OwnerSpacePath, plan)
	if err != nil {
		return summary, err
	}
	eventInfo, hasEvent := buildProcessEventFromLedger(meta.EntityID, simLedger)
	if !hasEvent {
		return domain.CanonicalizeSpawnProposalSummary(summary), nil
	}
	facts := buildSpawnEvalSnapshot(simLedger)
	defIDs := sameSpaceProcessDefinitionIDs(cat, meta.OwnerSpacePath)
	for _, defID := range defIDs {
		effects := g.previewEffectsForDef(ctx, meta.OwnerSpacePath, defID, eventInfo, facts)
		summary.Effects = append(summary.Effects, effects...)
	}
	return domain.CanonicalizeSpawnProposalSummary(summary), nil
}

func (g *SpawnGovernance) buildSimulatedLedger(
	ctx context.Context,
	ownerSpace string,
	plan *wikiPlan,
) (domain.SpaceLedger, error) {
	state, err := g.client.rawState(ctx, ownerSpace)
	if err != nil {
		return domain.SpaceLedger{}, err
	}
	var ledger domain.SpaceLedger
	if state != nil {
		ledger = state.Clone().Ledger
	} else {
		ledger = domain.NewSpaceLedger()
	}
	if plan == nil {
		return ledger, nil
	}
	for _, obs := range plan.Mutation.Observations {
		if obs.ID != "" {
			ledger.Observations[obs.ID] = obs
		}
	}
	for _, cl := range plan.Mutation.Claims {
		if cl.ID != "" {
			ledger.Claims[cl.ID] = cl
		}
	}
	for _, tb := range plan.Mutation.Tombstones {
		if tb.ID != "" {
			ledger.Tombstones[tb.ID] = tb
		}
	}
	return ledger, nil
}

func (g *SpawnGovernance) previewEffectsForDef(
	ctx context.Context,
	ownerSpace, defID string,
	eventInfo spawnEventInfo,
	facts domain.EvalSnapshot,
) []domain.SpawnProposalEffect {
	defDoc, manifest, ok := g.spawnSaga.loadProcessDefForSpawn(ctx, defID)
	if !ok {
		return nil
	}
	parsed, _ := collab.ParseWikiMarkdown(defDoc.ContentMarkdown, nil)
	rules := extractSpawnRuleSpecs(parsed, defID, ownerSpace)
	if len(rules) == 0 {
		return nil
	}
	defAllows := processDefAllowsAutoSpawn(defDoc.ContentMarkdown)
	transitions, defaultInit := extractProcessTransitionsFromMarkdown(defDoc.ContentMarkdown)
	effects := make([]domain.SpawnProposalEffect, 0, len(rules))
	for _, rule := range rules {
		if rule.EventTypeID != eventInfo.event.Kind {
			continue
		}
		if !defAllows {
			effects = append(effects, domain.SpawnProposalEffect{
				ProcessDefID:      defID,
				ProcessDefVersion: manifest.Version,
				ManifestDigest:    manifest.SemanticDigest,
				RuleID:            rule.RuleID,
				TriggerEventID:    eventInfo.event.ID,
				EffectKind:        domain.SpawnEffectNoOp,
				Reason:            "PROCESS_DEF_AUTO_SPAWN_DISABLED",
			})
			continue
		}
		lookup := g.spawnSaga.lookupActiveCandidates(ctx, ownerSpace, defID, rule, eventInfo.roles)
		evalRes, evalErr := domain.EvaluateSpawn(domain.SpawnEvalInput{
			Rule:               rule,
			Manifest:           manifest,
			Event:              eventInfo.event,
			EventFactPredicate: eventInfo.predicate,
			EventFactArgs:      eventInfo.args,
			Facts:              facts,
			Coverage:           domain.InputCoverage{Complete: true},
			Lookup:             lookup,
			DefaultInitStateID: defaultInit,
			Transitions:        transitions,
			PerspectiveID:      processReplayPerspective,
		})
		if evalErr != nil {
			effects = append(effects, domain.SpawnProposalEffect{
				ProcessDefID:      defID,
				ProcessDefVersion: manifest.Version,
				ManifestDigest:    manifest.SemanticDigest,
				RuleID:            rule.RuleID,
				TriggerEventID:    eventInfo.event.ID,
				EffectKind:        domain.SpawnEffectBlocked,
				Reason:            evalErr.Error(),
			})
			continue
		}
		effects = append(effects, domain.BuildSpawnProposalEffect(rule, manifest, eventInfo.event.ID, evalRes))
	}
	return effects
}

// proposalAuthorPrincipal returns the effective author principal for a proposal,
// pinning OnBehalfOfUser to the verified delegation owner for delegated agents.
func proposalAuthorPrincipal(ctx context.Context, fallback protocol.CallerPrincipal) protocol.CallerPrincipal {
	if authCtx, ok := AuthContextFromContext(ctx); ok {
		return authCtx.EffectiveActorPrincipal()
	}
	return fallback
}

// preserveProposalClaimProvenance ensures that approving an agent-authored
// event proposal preserves the original agent submitter as Claim.Author while
// human approval is recorded separately on the proposal and audit record.
func preserveProposalClaimProvenance(meta domain.EntityMeta, proposal collab.WikiProposal, plan *wikiPlan) {
	if plan == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return
	}
	if proposal.AuthorPrincipal.Kind != protocol.PrincipalAgent {
		return
	}
	for i := range plan.Mutation.Claims {
		plan.Mutation.Claims[i].Author = proposal.AuthorPrincipal
	}
}

func collectPlanBoundObsIDs(plan *wikiPlan) []string {
	if plan == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, cl := range plan.Mutation.Claims {
		id := strings.TrimSpace(cl.ObsID)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// prepareAndSaveProposalPreview computes and durably persists the event
// proposal's spawn preview and strictness metadata BEFORE CreateWikiProposal
// so a metadata write failure never leaves an orphan unguarded proposal.
func (g *SpawnGovernance) prepareAndSaveProposalPreview(
	ctx context.Context,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	proposalID string,
	plan *wikiPlan,
	strictNoAutoSpawn bool,
) (*domain.SpawnProposalSummary, string, *wikiError) {
	if g == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil, "", nil
	}
	summary, err := g.PreviewEventProposal(ctx, cat, meta, plan, strictNoAutoSpawn)
	if err != nil {
		return nil, "", internalWikiError()
	}
	authCtx, _ := AuthContextFromContext(ctx)
	rec := spawnProposalRecord{
		Summary:           summary,
		StrictNoAutoSpawn: strictNoAutoSpawn,
		EditorPrincipal:   authCtx.ActualPrincipal.IdentityID,
		DelegationID:      authCtx.DelegationID,
		BoundObsIDs:       collectPlanBoundObsIDs(plan),
	}
	if err := g.saveProposalRecord(ctx, proposalID, meta.EntityID, meta.OwnerSpacePath, rec); err != nil {
		return nil, "", internalWikiError()
	}
	return &summary, ComputeSpawnProposalDigest(summary), nil
}

// checkApprovalDriftError re-evaluates the spawn preview on live state under
// the approval lock/lease and fails closed on missing preview metadata or drift.
func (g *SpawnGovernance) checkApprovalDriftError(
	ctx context.Context,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	proposal collab.WikiProposal,
	plan *wikiPlan,
	req wikiReviewWithSpawnReq,
) *wikiError {
	if g == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil
	}
	rec, found, err := g.loadProposalRecord(ctx, proposal.ProposalID)
	if err != nil {
		return internalWikiError()
	}
	if !found {
		return &wikiError{
			Status:  http.StatusConflict,
			Code:    ErrCodeSpawnProposalPreviewMissing,
			Message: "event proposal is missing its persisted spawn preview/strictness record",
		}
	}
	current, err := g.PreviewEventProposal(ctx, cat, meta, plan, rec.StrictNoAutoSpawn)
	if err != nil {
		return internalWikiError()
	}
	freshDigest := ComputeSpawnProposalDigest(current)
	if req.PreviewDigest != "" && req.PreviewDigest == freshDigest {
		return nil
	}
	if req.ConfirmedSpawnSummary != nil && !domain.CheckSpawnProposalDrift(*req.ConfirmedSpawnSummary, current).Drifted {
		return nil
	}
	drift := domain.CheckSpawnProposalDrift(rec.Summary, current)
	if !drift.Drifted {
		return nil
	}
	return &wikiError{
		Status:  http.StatusConflict,
		Code:    ErrCodeSpawnProposalDrifted,
		Message: "spawn proposal drifted since preview; re-preview and confirm before approving",
		Details: SpawnProposalDriftDetails{
			ProposalID:         proposal.ProposalID,
			Before:             drift.Before,
			After:              drift.After,
			Drifts:             drift.Drifts,
			FreshPreviewDigest: freshDigest,
		},
	}
}

// persistStrictBeforeCommit ensures strict_no_auto_spawn=true is durably
// persisted under the entity lock BEFORE any event document or ledger commit.
func (g *SpawnGovernance) persistStrictBeforeCommit(
	ctx context.Context,
	meta domain.EntityMeta,
	strictNoAutoSpawn bool,
) *wikiError {
	if g == nil || !strictNoAutoSpawn || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil
	}
	if err := g.PersistEventStrictNoAutoSpawn(ctx, meta.EntityID, meta.OwnerSpacePath); err != nil {
		return internalWikiError()
	}
	return nil
}

// writeDirectCommitResponse runs governed post-commit spawn evaluation and
// writes either 503 SPAWN_EXECUTION_INCOMPLETE on failure or 200 OK on success.
func (g *SpawnGovernance) writeDirectCommitResponse(
	w http.ResponseWriter,
	ctx context.Context,
	acting protocol.CallerPrincipal,
	meta domain.EntityMeta,
	stored collab.WikiDocument,
	strictNoAutoSpawn bool,
) {
	spawnResults, spawnErr := g.onEventCommitted(ctx, acting, meta, strictNoAutoSpawn)
	if spawnErr != nil {
		WriteErrorWithDetails(w, http.StatusServiceUnavailable, ErrCodeSpawnExecutionIncomplete,
			"event committed but spawn execution failed; retry recompute to recover",
			SpawnExecutionIncompleteDetails{
				EntityID:    meta.EntityID,
				Recoverable: true,
				Error:       spawnErr.Error(),
				Completed:   spawnResults,
			},
		)
		return
	}
	canonical, display := formatObjectURIs(g.workspaceID, stored.EntityID, extractMarkdownTitle(stored.ContentMarkdown), 0)
	WriteJSON(w, http.StatusOK, wikiPutSpawnResp{
		Document:     &stored,
		CanonicalURI: canonical,
		DisplayURI:   display,
		SpawnResults: spawnResults,
	})
}

// createGovernedProposal persists the event's spawn preview/strictness metadata
// before CreateWikiProposal so a metadata write failure never leaves an orphan
// unguarded proposal, and writes the 202 Accepted response.
func (h *wikiHandlers) createGovernedProposal(
	w http.ResponseWriter,
	ctx context.Context,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	baseVersion uint64,
	markdown, summary string,
	retracts []collab.RetractLinkSpec,
	plan *wikiPlan,
	principal protocol.CallerPrincipal,
	strictNoAutoSpawn bool,
) {
	proposalID := nextWikiProposalID()
	spawnSummary, previewDigest, werr := h.spawnGov.prepareAndSaveProposalPreview(
		ctx, cat, meta, proposalID, plan, strictNoAutoSpawn,
	)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	proposal := collab.WikiProposal{
		ProposalID:        proposalID,
		EntityID:          meta.EntityID,
		BaseVersion:       baseVersion,
		ProposedMarkdown:  markdown,
		RetractLinks:      cloneRetractLinks(retracts),
		PendingLedgerAdds: clonePendingAdds(plan.PendingAdds),
		Summary:           summary,
		AuthorPrincipal:   proposalAuthorPrincipal(ctx, principal),
		Status:            collab.ProposalPending,
	}
	stored, err := h.store.CreateWikiProposal(ctx, proposal)
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "proposal not found"))
		return
	}
	canonical, display := formatObjectURIs(h.workspaceID, stored.EntityID, extractMarkdownTitle(stored.ProposedMarkdown), 0)
	WriteJSON(w, http.StatusAccepted, wikiPutSpawnResp{
		Proposal:      &stored,
		CanonicalURI:  canonical,
		DisplayURI:    display,
		SpawnSummary:  spawnSummary,
		PreviewDigest: previewDigest,
	})
}

// --- Post-Commit & Recompute Governed Spawn Execution ---

// onEventCommitted persists strict_no_auto_spawn (when true) and executes
// governed auto-spawn evaluation for a committed event document.
func (g *SpawnGovernance) onEventCommitted(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	meta domain.EntityMeta,
	strictNoAutoSpawn bool,
) ([]SpawnSagaResult, error) {
	if g == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil, nil
	}
	if strictNoAutoSpawn {
		if err := g.PersistEventStrictNoAutoSpawn(ctx, meta.EntityID, meta.OwnerSpacePath); err != nil {
			// Fail closed: never auto-spawn if persisting strict mode failed.
			return nil, err
		}
		return nil, nil
	}
	return g.EvaluateAndSpawnForEvent(ctx, acting, meta.EntityID, false)
}

func (g *SpawnGovernance) onProposalCommitted(
	ctx context.Context,
	proposal collab.WikiProposal,
	meta domain.EntityMeta,
	reviewer protocol.CallerPrincipal,
) ([]SpawnSagaResult, error) {
	if g == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return nil, nil
	}
	rec, found, err := g.loadProposalRecord(ctx, proposal.ProposalID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("server: missing persisted spawn proposal record")
	}
	rec.ReviewerPrincipal = reviewer.IdentityID
	results, spawnErr := g.onEventCommitted(ctx, proposal.AuthorPrincipal, meta, rec.StrictNoAutoSpawn)
	if spawnErr != nil {
		rec.SpawnPendingRecovery = true
		rec.LastSpawnError = spawnErr.Error()
		_ = g.saveProposalRecord(ctx, proposal.ProposalID, proposal.EntityID, meta.OwnerSpacePath, rec)
		return results, spawnErr
	}
	rec.SpawnPendingRecovery = false
	rec.LastSpawnError = ""
	_ = g.saveProposalRecord(ctx, proposal.ProposalID, proposal.EntityID, meta.OwnerSpacePath, rec)
	return results, nil
}

// EvaluateAndSpawnForEvent enforces the 3-way conjunctive policy, monotonic
// persisted strict_no_auto_spawn, and Agent Observation red line before
// delegating eligible definitions to SpawnSagaCoordinator.
func (g *SpawnGovernance) EvaluateAndSpawnForEvent(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	eventEntityID string,
	reqStrictNoAutoSpawn bool,
) ([]SpawnSagaResult, error) {
	if g == nil || g.client == nil || g.spawnSaga == nil {
		return nil, nil
	}
	snap, err := g.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &wikiSystemPrincipal})
	if err != nil {
		return nil, err
	}
	eventMeta, ok := wikiLiveMeta(snap.Catalog, eventEntityID)
	if !ok || wikiObjectKind(eventMeta) != domain.ObjectKindEvent {
		return nil, nil
	}
	persistedStrict, err := g.EventStrictNoAutoSpawn(ctx, eventEntityID)
	if err != nil {
		return nil, err
	}
	spaceAllows, err := g.SpaceAllowsAutoSpawn(ctx, eventMeta.OwnerSpacePath)
	if err != nil {
		return nil, err
	}
	topPolicy := domain.EvaluateSpawnConjunctivePolicy(domain.SpawnPolicyInput{
		SpaceAllowsAutoSpawn:       spaceAllows,
		ProcessDefAllowsAutoSpawn:  true,
		StrictNoAutoSpawn:          reqStrictNoAutoSpawn,
		PersistedStrictNoAutoSpawn: persistedStrict,
	})
	if !topPolicy.Allowed {
		return nil, nil
	}
	state, err := g.client.rawState(ctx, eventMeta.OwnerSpacePath)
	if err != nil || state == nil {
		return nil, err
	}
	if err := validateEventLedgerAgentEvidence(eventEntityID, state.Ledger); err != nil {
		return nil, err
	}
	eventInfo, hasEvent := buildProcessEventFromLedger(eventEntityID, state.Ledger)
	if !hasEvent {
		return nil, nil
	}
	facts := buildSpawnEvalSnapshot(state.Ledger)
	defIDs := sameSpaceProcessDefinitionIDs(snap.Catalog, eventMeta.OwnerSpacePath)
	results := make([]SpawnSagaResult, 0)
	var firstErr error
	for _, defID := range defIDs {
		defDoc, _, ok := g.spawnSaga.loadProcessDefForSpawn(ctx, defID)
		if !ok {
			continue
		}
		defPolicy := domain.EvaluateSpawnConjunctivePolicy(domain.SpawnPolicyInput{
			SpaceAllowsAutoSpawn:       spaceAllows,
			ProcessDefAllowsAutoSpawn:  processDefAllowsAutoSpawn(defDoc.ContentMarkdown),
			StrictNoAutoSpawn:          reqStrictNoAutoSpawn,
			PersistedStrictNoAutoSpawn: persistedStrict,
		})
		if !defPolicy.Allowed {
			continue
		}
		defResults, defErr := g.spawnSaga.evaluateProcessDefForEvent(ctx, acting, eventMeta.OwnerSpacePath, defID, eventInfo, facts)
		results = append(results, defResults...)
		if defErr != nil && firstErr == nil {
			firstErr = defErr
		}
	}
	return results, firstErr
}

// RecomputeSpawnsForEvent re-runs governed spawn evaluation for an existing
// event (e.g., after full recomputation or process definition upgrade). Events
// originally recorded with strict_no_auto_spawn=true always emit zero spawns.
func (g *SpawnGovernance) RecomputeSpawnsForEvent(
	ctx context.Context,
	acting protocol.CallerPrincipal,
	eventEntityID string,
) ([]SpawnSagaResult, error) {
	return g.EvaluateAndSpawnForEvent(ctx, acting, eventEntityID, false)
}

// --- Proposal Preview, Re-Preview & Event Recompute HTTP Handlers ---

func (g *SpawnGovernance) handleGetProposalSpawnPreview(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	proposalID := chi.URLParam(r, "proposalID")
	proposal, err := g.store.GetWikiProposal(r.Context(), proposalID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "proposal not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	snap, err := g.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		writeInternalError(w)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, proposal.EntityID)
	if !readable {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	rec, found, err := g.loadProposalRecord(r.Context(), proposalID)
	if err != nil {
		writeInternalError(w)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "spawn preview not found")
		return
	}
	resp := SpawnProposalPreviewResp{
		ProposalID:        proposalID,
		SpawnSummary:      rec.Summary,
		PreviewDigest:     ComputeSpawnProposalDigest(rec.Summary),
		EditorPrincipal:   rec.EditorPrincipal,
		DelegationID:      rec.DelegationID,
		ReviewerPrincipal: rec.ReviewerPrincipal,
		BoundObsIDs:       slices.Clone(rec.BoundObsIDs),
	}
	if plan, werr := buildWikiPlan(r.Context(), g.client, snap, meta, principal, proposal.ProposedMarkdown, proposal.RetractLinks, proposal.BaseVersion, nil); werr == nil {
		if live, lerr := g.PreviewEventProposal(r.Context(), snap.Catalog, meta, plan, rec.StrictNoAutoSpawn); lerr == nil {
			resp.LiveSummary = &live
			resp.Drifted = domain.CheckSpawnProposalDrift(rec.Summary, live).Drifted
		}
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (g *SpawnGovernance) handleRepreviewProposal(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	proposalID := chi.URLParam(r, "proposalID")
	proposal, err := g.store.GetWikiProposal(r.Context(), proposalID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "proposal not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	if proposal.Status != collab.ProposalPending {
		WriteError(w, http.StatusConflict, ErrCodeProposalNotPending, "proposal is not pending")
		return
	}
	snap, err := g.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		writeInternalError(w)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, proposal.EntityID)
	if !readable {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, meta.OwnerSpacePath)
	if err != nil || principal.Kind != protocol.PrincipalUser || !perm.Has(domain.PermGovern) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	rec, _, err := g.loadProposalRecord(r.Context(), proposalID)
	if err != nil {
		writeInternalError(w)
		return
	}
	plan, werr := buildWikiPlan(r.Context(), g.client, snap, meta, principal, proposal.ProposedMarkdown, proposal.RetractLinks, proposal.BaseVersion, nil)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	fresh, err := g.PreviewEventProposal(r.Context(), snap.Catalog, meta, plan, rec.StrictNoAutoSpawn)
	if err != nil {
		writeInternalError(w)
		return
	}
	rec.Summary = fresh
	if err := g.saveProposalRecord(r.Context(), proposalID, proposal.EntityID, meta.OwnerSpacePath, rec); err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, SpawnProposalPreviewResp{
		ProposalID:    proposalID,
		SpawnSummary:  fresh,
		PreviewDigest: ComputeSpawnProposalDigest(fresh),
	})
}

func (g *SpawnGovernance) handleRecomputeEventSpawns(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	entityID := strings.TrimSpace(chi.URLParam(r, "entityID"))
	snap, err := g.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		writeInternalError(w)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, entityID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "event not found")
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, meta.OwnerSpacePath)
	if err != nil || principal.Kind != protocol.PrincipalUser || !perm.Has(domain.PermGovern) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	strict, err := g.EventStrictNoAutoSpawn(r.Context(), entityID)
	if err != nil {
		writeInternalError(w)
		return
	}
	results, err := g.RecomputeSpawnsForEvent(r.Context(), principal, entityID)
	if err != nil {
		if errors.Is(err, domain.ErrAgentObservationRequired) {
			WriteError(w, http.StatusForbidden, ErrCodeAgentObservationRequired, err.Error())
			return
		}
		writeInternalError(w)
		return
	}
	if results == nil {
		results = []SpawnSagaResult{}
	}
	WriteJSON(w, http.StatusOK, SpawnRecomputeResp{
		EventEntityID:     entityID,
		StrictNoAutoSpawn: strict,
		SpawnResults:      results,
	})
}
