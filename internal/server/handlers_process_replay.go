package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type processReplayReq struct {
	EffectiveAt        string `json:"effective_at"`
	KnownAt            string `json:"known_at"`
	VerifiedSnapshotID string `json:"verified_snapshot_id,omitempty"`
	Dimension          string `json:"dimension,omitempty"`
}

type processReplayResp struct {
	CanonicalURI         string                        `json:"canonical_uri,omitempty"`
	DisplayURI           string                        `json:"display_uri,omitempty"`
	ManifestCanonicalURI string                        `json:"manifest_canonical_uri,omitempty"`
	ManifestDisplayURI   string                        `json:"manifest_display_uri,omitempty"`
	State                string                        `json:"state"`
	Projections          []domain.TransitionProjection `json:"projections"`
	CoverageProof        *domain.CoverageProof         `json:"coverage_proof"`
	InputCoverage        *domain.InputCoverage         `json:"input_coverage"`
	GuardTruth           map[string]domain.GuardTruth  `json:"guard_truth"`
	HeldCandidates       []string                      `json:"held_candidates"`
	DisputedRootObsIDs   []string                      `json:"disputed_root_obs_ids"`
	Conflict             bool                          `json:"conflict"`
	CostMetrics          *EvalCostMetrics              `json:"cost_metrics"`
	SpawnRecord          *domain.SpawnRecord           `json:"spawn_record,omitempty"`
	SpawnBasisStatus     domain.SpawnBasisStatus       `json:"spawn_basis_status,omitempty"`
}

type processReplayHandler struct {
	client      *ActorClient
	coordinator *EvalCoordinator
	store       collab.Store
	workspaceID domain.WorkspaceID
}

type replayInputs struct {
	principal       protocol.CallerPrincipal
	manifest        domain.SemanticManifest
	snapshot        *domain.VerifiedSnapshot
	col             ReplayScopeCollection
	ledger          domain.SpaceLedger
	obsMeta         map[string]ReplayMetadataRecord
	claimMeta       map[string]ReplayMetadataRecord
	tombstoneMeta   map[string]ReplayMetadataRecord
	events          []domain.ProcessEvent
	partOf          domain.PartOfView
	evidenceClipped bool
	transitions     []domain.ProcessTransitionSpec
	initial         string
	dimension       string
	spawnRecord     *domain.SpawnRecord
}

func newProcessReplayHandler(client *ActorClient, coordinator *EvalCoordinator, store collab.Store) *processReplayHandler {
	return &processReplayHandler{client: client, coordinator: coordinator, store: store}
}

func (h *processReplayHandler) handleProcessReplay(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	instanceID := chi.URLParam(r, "entityID")
	var req processReplayReq
	if !decodeV2OrFail(w, r, &req, "effective_at", "known_at") {
		return
	}
	effectiveAt, knownAt, ok := replayCutFromReq(w, req)
	if !ok {
		return
	}
	if h.client == nil || h.coordinator == nil || h.store == nil {
		writeInternalError(w)
		return
	}
	resp, werr := h.executeReplay(r.Context(), principal, instanceID, req, effectiveAt, knownAt)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func replayCutFromReq(w http.ResponseWriter, req processReplayReq) (time.Time, time.Time, bool) {
	effectiveAt, err := time.Parse(time.RFC3339, req.EffectiveAt)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "effective_at must be RFC3339")
		return time.Time{}, time.Time{}, false
	}
	knownAt, err := time.Parse(time.RFC3339, req.KnownAt)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "known_at must be RFC3339")
		return time.Time{}, time.Time{}, false
	}
	return effectiveAt, knownAt, true
}

func (h *processReplayHandler) executeReplay(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	instanceID string,
	req processReplayReq,
	effectiveAt, knownAt time.Time,
) (processReplayResp, *wikiError) {
	inputs, werr := h.loadReplayInputs(ctx, principal, instanceID, req, knownAt)
	if werr != nil {
		return processReplayResp{}, werr
	}
	result, coverage, err := runReplay(inputs, instanceID, effectiveAt, knownAt)
	if err != nil {
		return processReplayResp{}, replayWikiError(err)
	}
	resp := buildReplayResponse(inputs, result, coverage, instanceID)
	title := ""
	if doc, err := h.store.GetWikiDocument(ctx, instanceID, 0); err == nil {
		redacted, _ := collab.RedactWikiMarkdown(doc.ContentMarkdown, collab.RedactionContext{
			EntityID: instanceID,
			Policy: uriRedactionPolicy{
				ctx:    ctx,
				cat:    inputs.col.Cat,
				acting: principal,
			},
		})
		title = extractMarkdownTitle(redacted)
	}
	resp.CanonicalURI, resp.DisplayURI = formatObjectURIs(h.workspaceID, instanceID, title, 0)
	resp.ManifestCanonicalURI, resp.ManifestDisplayURI = formatManifestURIs(h.workspaceID, inputs.manifest.SemanticDigest)
	return resp, nil
}

func (h *processReplayHandler) loadReplayInputs(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	instanceID string,
	req processReplayReq,
	knownAt time.Time,
) (replayInputs, *wikiError) {
	start := time.Now()
	deadlineCtx, cancel := context.WithTimeout(ctx, h.coordinator.timeout)
	defer cancel()
	workTimeout := h.coordinator.timeout - handoffReserve(h.coordinator.timeout)
	if workTimeout <= 0 {
		workTimeout = h.coordinator.timeout
	}
	workCtx, workCancel := context.WithTimeout(deadlineCtx, workTimeout)
	defer workCancel()
	cost := newEvalCostMetrics()
	hops := 2
	budget := newEvalIOBudget(domain.EvalBudget{MaxHops: &hops, MaxSchemaRowsRead: defaultMaxSchemaRowsRead})
	col, err := h.coordinator.CollectReplayScope(workCtx, principal, instanceID, cost, budget)
	if err != nil {
		return replayInputs{}, replayCollectionWikiError(err)
	}
	binding, werr := h.pinnedBinding(workCtx, instanceID)
	if werr != nil {
		return replayInputs{}, werr
	}
	manifest, werr := h.pinnedManifest(workCtx, binding)
	if werr != nil {
		return replayInputs{}, werr
	}
	spawnRecord := h.loadReplaySpawnRecord(workCtx, principal, col, instanceID, binding, manifest)
	snapshot, werr := h.verifiedSnapshot(workCtx, req.VerifiedSnapshotID)
	if werr != nil {
		return replayInputs{}, werr
	}
	ledger, obsMeta, claimMeta, tombstoneMeta, truncated, clipped, err := h.collectReplayLedger(workCtx, principal, &col, cost, budget)
	if err != nil {
		return replayInputs{}, internalWikiError()
	}
	col.Scope.Usage.Truncated = col.Scope.Usage.Truncated || truncated
	col.EvidenceClipped = col.EvidenceClipped || clipped
	col.Cost = finalizeEvalCost(cost, start)
	ledger, obsMeta, claimMeta, tombstoneMeta, err = filterReplayLedgerForCut(
		ledger, obsMeta, claimMeta, tombstoneMeta, snapshot, knownAt,
	)
	if err != nil {
		return replayInputs{}, replayWikiError(err)
	}
	events, partOf, err := replayEventsFromLedger(ledger, instanceID)
	if err != nil {
		return replayInputs{}, &wikiError{Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "invalid part_of graph"}
	}
	transitions, initial, dimension := wikiFrozenTransitionsAndInitial(manifest)
	if req.Dimension != "" && req.Dimension != dimension {
		return replayInputs{}, &wikiError{Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "unsupported replay dimension"}
	}
	return replayInputs{
		principal: principal, manifest: manifest, snapshot: snapshot, col: col,
		ledger: ledger, obsMeta: obsMeta, claimMeta: claimMeta, tombstoneMeta: tombstoneMeta,
		events: events, partOf: partOf, transitions: transitions, initial: initial,
		dimension: dimension, evidenceClipped: col.EvidenceClipped, spawnRecord: spawnRecord,
	}, nil
}

func runReplay(
	inputs replayInputs,
	instanceID string,
	effectiveAt, knownAt time.Time,
) (domain.ProcessReadOnlyReplayResult, domain.CoverageProof, error) {
	coverage := replayCoverageProof(inputs)
	records := replayLedgerRecords(inputs.obsMeta, inputs.claimMeta)
	tombstoneRecords, err := replayTombstoneRecords(inputs.ledger, inputs.snapshot, inputs.tombstoneMeta, knownAt)
	if err != nil {
		return domain.ProcessReadOnlyReplayResult{}, coverage, err
	}
	records = append(tombstoneRecords, records...)
	eventTimes := replayEventTimes(inputs.ledger, inputs.events, inputs.obsMeta, inputs.claimMeta)
	replayManifest := replayGuardBridgeManifest(inputs.manifest)
	result, err := domain.ReplayProcessReadOnly(domain.ProcessReadOnlyReplayInput{
		ProcessReplayInput: domain.ProcessReplayInput{
			Manifest:      replayManifest,
			Ontology:      inputs.col.Scope.Ontology,
			Ledger:        inputs.ledger,
			Cut:           domain.BitemporalCut{EffectiveAt: effectiveAt, KnownAt: knownAt},
			LedgerRecords: records,
			Snapshot:      inputs.snapshot,
			PartOf:        inputs.partOf,
			Coverage:      coverage,
			Instances: []domain.ProcessInstance{{
				ID:     instanceID,
				States: map[string]string{inputs.dimension: inputs.initial},
			}},
			Events:        inputs.events,
			EventTimes:    eventTimes,
			Transitions:   inputs.transitions,
			PerspectiveID: processReplayPerspective,
			EvalOptions:   domain.EvalOptions{},
		},
		SpawnRecord: inputs.spawnRecord,
	})
	return result, coverage, err
}

func buildReplayResponse(
	inputs replayInputs,
	result domain.ProcessReadOnlyReplayResult,
	coverage domain.CoverageProof,
	instanceID string,
) processReplayResp {
	projections := result.Projections
	if projections == nil {
		projections = []domain.TransitionProjection{}
	}
	for i := range projections {
		wireClaims := make([]string, len(projections[i].SupportingClaimIDs))
		for j, id := range projections[i].SupportingClaimIDs {
			wireClaims[j] = replayWireRecordID(id)
		}
		projections[i].SupportingClaimIDs = wireClaims
	}
	disputed := make([]string, len(result.DisputedRootObsIDs))
	for i, id := range result.DisputedRootObsIDs {
		disputed[i] = replayWireRecordID(id)
	}
	guardTruth := result.GuardTruth
	if guardTruth == nil {
		guardTruth = map[string]domain.GuardTruth{}
	}
	inputCoverage := replayInputCoverage(inputs.snapshot, coverage)
	cost := inputs.col.Cost
	return processReplayResp{
		State:              wikiReplayFinalState(inputs.initial, instanceID, projections),
		Projections:        projections,
		CoverageProof:      &coverage,
		InputCoverage:      &inputCoverage,
		GuardTruth:         guardTruth,
		HeldCandidates:     result.HeldCandidates,
		DisputedRootObsIDs: disputed,
		Conflict:           result.Conflict,
		CostMetrics:        &cost,
		SpawnRecord:        result.SpawnRecord,
		SpawnBasisStatus:   result.SpawnBasisStatus,
	}
}

func (h *processReplayHandler) pinnedBinding(ctx context.Context, instanceID string) (wikiProcessBinding, *wikiError) {
	doc, err := h.store.GetWikiDocument(ctx, instanceID, 0)
	if errors.Is(err, collab.ErrNotFound) {
		return wikiProcessBinding{}, &wikiError{
			Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "process instance not found",
		}
	}
	if err != nil {
		return wikiProcessBinding{}, internalWikiError()
	}
	binding, ok := wikiDocProcessBinding(doc.ContentMarkdown)
	if !ok || strings.TrimSpace(binding.DefinitionID) == "" || binding.Version == 0 {
		return wikiProcessBinding{}, &wikiError{
			Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "process instance has no process_bind",
		}
	}
	return binding, nil
}

func (h *processReplayHandler) loadReplaySpawnRecord(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	col ReplayScopeCollection,
	instanceID string,
	binding wikiProcessBinding,
	manifest domain.SemanticManifest,
) *domain.SpawnRecord {
	ownerSpace := strings.TrimSpace(col.Meta.OwnerSpacePath)
	rev1Doc, rev1Err := h.store.GetWikiDocument(ctx, instanceID, 1)
	var recordedAt time.Time
	if rev1Err == nil {
		recordedAt = rev1Doc.CreatedAt
	}
	if ownerSpace != "" && replaySpaceReadable(col.Cat, principal, ownerSpace) {
		resp, err := h.client.ListActiveProcessSpawns(ctx, ownerSpace, space.ListProcessSpawnsReq{
			StableSpaceID: ownerSpace,
			ProcessDefID:  binding.DefinitionID,
		})
		if err == nil && resp != nil {
			for _, res := range resp.Spawns {
				if res.ReservedInstanceID != instanceID {
					continue
				}
				rec := spawnRecordFromReservation(res, binding, manifest, recordedAt)
				rec.TriggerEventKind = h.resolvePinnedSpawnEventKind(ctx, binding, ownerSpace, rec.RuleID)
				if rec.Validate() == nil {
					return &rec
				}
			}
		}
	}
	if rev1Err != nil {
		return nil
	}
	return h.verifiedRev1SpawnRecord(ctx, instanceID, ownerSpace, binding, manifest, rev1Doc)
}

func (h *processReplayHandler) verifiedRev1SpawnRecord(
	ctx context.Context,
	instanceID, ownerSpace string,
	binding wikiProcessBinding,
	manifest domain.SemanticManifest,
	rev1Doc collab.WikiDocument,
) *domain.SpawnRecord {
	opID := extractSpawnCommentValue(rev1Doc.ContentMarkdown, "spawn_operation_id")
	if opID == "" {
		return nil
	}
	marker, err := h.store.GetWikiSagaOperation(ctx, opID)
	if err != nil {
		return nil
	}
	if marker.OperationID != opID || marker.EntityID != instanceID || marker.BaseVersion != 0 || marker.TargetVersion != 1 {
		return nil
	}
	if ownerSpace != "" && marker.OwnerSpacePath != "" && marker.OwnerSpacePath != ownerSpace {
		return nil
	}
	rec := parseReplaySpawnRecordFromMarkdown(instanceID, ownerSpace, binding, manifest, rev1Doc.ContentMarkdown, rev1Doc.CreatedAt)
	if rec == nil {
		return nil
	}
	rec.TriggerEventKind = h.resolvePinnedSpawnEventKind(ctx, binding, ownerSpace, rec.RuleID)
	return rec
}

func (h *processReplayHandler) resolvePinnedSpawnEventKind(
	ctx context.Context,
	binding wikiProcessBinding,
	ownerSpace, ruleID string,
) string {
	ruleID = strings.TrimSpace(ruleID)
	if ruleID == "" {
		return ""
	}
	defDoc, err := h.store.GetWikiDocument(ctx, binding.DefinitionID, binding.Version)
	if err != nil {
		defDoc, err = h.store.GetWikiDocument(ctx, binding.DefinitionID, 0)
		if err != nil {
			return ""
		}
	}
	parsed, _ := collab.ParseWikiMarkdown(defDoc.ContentMarkdown, nil)
	for _, rule := range extractSpawnRuleSpecs(parsed, binding.DefinitionID, ownerSpace) {
		if rule.RuleID == ruleID {
			return strings.TrimSpace(rule.EventTypeID)
		}
	}
	return ""
}

func spawnRecordFromReservation(
	res space.SpawnReservation,
	binding wikiProcessBinding,
	manifest domain.SemanticManifest,
	recordedAt time.Time,
) domain.SpawnRecord {
	version := res.ProcessDefVersion
	if version == 0 {
		version = binding.Version
	}
	digest := strings.TrimSpace(res.ManifestDigest)
	if digest == "" {
		digest = strings.TrimSpace(manifest.SemanticDigest)
	}
	return domain.SpawnRecord{
		InstanceID:            res.ReservedInstanceID,
		OperationID:           res.OperationID,
		RuleID:                res.SpawnRuleID,
		ProcessDefID:          res.ProcessDefID,
		ProcessDefVersion:     version,
		ManifestDigest:        digest,
		Origin:                domain.ProcessInstanceOrigin{DefinitionOriginSpace: res.StableSpaceID, InstanceOwnerSpace: res.StableSpaceID},
		TriggerEventID:        res.TriggerEventID,
		NormalizedBusinessKey: res.NormalizedBusinessKey,
		InitStateID:           res.InitStateID,
		RoleBindings:          cloneSpawnRoleBindings(res.RoleBindings),
		SupportingRootObsIDs:  uniqueSortedStrings(res.SupportingRootObsIDs),
		RecordedAt:            recordedAt,
		RecordedSeq:           res.ReservedSeq,
	}
}

func parseReplaySpawnRecordFromMarkdown(
	instanceID, ownerSpace string,
	binding wikiProcessBinding,
	manifest domain.SemanticManifest,
	markdown string,
	recordedAt time.Time,
) *domain.SpawnRecord {
	triggerEventID := extractSpawnCommentValue(markdown, "spawned_by_event_id")
	ruleID := extractSpawnCommentValue(markdown, "spawn_rule_id")
	if triggerEventID == "" || ruleID == "" {
		return nil
	}
	digest := extractSpawnCommentValue(markdown, "manifest_digest")
	if digest == "" {
		digest = strings.TrimSpace(manifest.SemanticDigest)
	}
	rec := domain.SpawnRecord{
		InstanceID:        instanceID,
		OperationID:       extractSpawnCommentValue(markdown, "spawn_operation_id"),
		RuleID:            ruleID,
		ProcessDefID:      binding.DefinitionID,
		ProcessDefVersion: binding.Version,
		ManifestDigest:    digest,
		Origin:            domain.ProcessInstanceOrigin{DefinitionOriginSpace: ownerSpace, InstanceOwnerSpace: ownerSpace},
		TriggerEventID:    triggerEventID,
		RoleBindings:      extractSpawnRoleBindingsFromMarkdown(markdown, triggerEventID),
		RecordedAt:        recordedAt,
	}
	if rec.Validate() != nil {
		return nil
	}
	return &rec
}

func extractSpawnCommentValue(markdown, key string) string {
	prefix := "<!-- " + key + ": "
	idx := strings.Index(markdown, prefix)
	if idx < 0 {
		return ""
	}
	rest := markdown[idx+len(prefix):]
	end := strings.Index(rest, " -->")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

func extractSpawnRoleBindingsFromMarkdown(markdown, triggerEventID string) []domain.SpawnRoleBinding {
	lines := strings.Split(markdown, "\n")
	var bindings []domain.SpawnRoleBinding
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		const rolePrefix = "- Role `"
		if !strings.HasPrefix(trimmed, rolePrefix) {
			continue
		}
		rest := trimmed[len(rolePrefix):]
		roleEnd := strings.Index(rest, "`: [[entity:")
		if roleEnd <= 0 {
			continue
		}
		roleName := strings.TrimSpace(rest[:roleEnd])
		targetPart := rest[roleEnd+len("`: [[entity:"):]
		targetEnd := strings.IndexAny(targetPart, "|]")
		if targetEnd <= 0 {
			continue
		}
		targetID := strings.TrimSpace(targetPart[:targetEnd])
		if roleName != "" && targetID != "" {
			bindings = append(bindings, domain.SpawnRoleBinding{
				RoleName:      roleName,
				TargetID:      targetID,
				SourceEventID: triggerEventID,
			})
		}
	}
	return bindings
}

func (h *processReplayHandler) pinnedManifest(
	ctx context.Context,
	binding wikiProcessBinding,
) (domain.SemanticManifest, *wikiError) {
	resp, err := h.client.GetManifest(ctx, catalog.GetManifestReq{
		ProcessDefID: binding.DefinitionID,
		Version:      binding.Version,
	})
	if err != nil || resp == nil || resp.Manifest.Version != binding.Version {
		return domain.SemanticManifest{}, &wikiError{
			Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "pinned process manifest not found",
		}
	}
	if err := resp.Manifest.Validate(); err != nil {
		if errors.Is(err, domain.ErrMissingDependency) {
			return domain.SemanticManifest{}, &wikiError{
				Status: http.StatusUnprocessableEntity, Code: "MISSING_DEPENDENCY", Message: err.Error(),
			}
		}
		return domain.SemanticManifest{}, &wikiError{
			Status: http.StatusUnprocessableEntity, Code: "INVALID_INPUT", Message: err.Error(),
		}
	}
	return resp.Manifest, nil
}

func (h *processReplayHandler) verifiedSnapshot(
	ctx context.Context,
	snapshotID string,
) (*domain.VerifiedSnapshot, *wikiError) {
	id := strings.TrimSpace(snapshotID)
	if id == "" {
		return nil, nil
	}
	resp, err := h.client.GetVerifiedSnapshot(ctx, catalog.GetVerifiedSnapshotReq{SnapshotID: id})
	if err != nil || resp == nil {
		return nil, &wikiError{
			Status: http.StatusUnprocessableEntity, Code: domain.ErrSnapshotUnlocatable.Error(),
			Message: "verified snapshot cannot be located",
		}
	}
	snapshot := resp.Snapshot
	if err := snapshot.Validate(); err != nil {
		if errors.Is(err, domain.ErrSnapshotUnlocatable) {
			return nil, &wikiError{
				Status: http.StatusUnprocessableEntity, Code: domain.ErrSnapshotUnlocatable.Error(), Message: err.Error(),
			}
		}
		return nil, &wikiError{
			Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: err.Error(),
		}
	}
	return &snapshot, nil
}

func replayCollectionWikiError(err error) *wikiError {
	switch {
	case errors.Is(err, domain.ErrEntityNotFound),
		errors.Is(err, domain.ErrPermissionDenied),
		errors.Is(err, domain.ErrSpaceNotFound):
		return &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "process instance not found"}
	case errors.Is(err, context.DeadlineExceeded):
		return &wikiError{Status: http.StatusGatewayTimeout, Code: "EVAL_TIMEOUT", Message: "replay collection timed out"}
	default:
		return internalWikiError()
	}
}

func replayWikiError(err error) *wikiError {
	switch {
	case errors.Is(err, domain.ErrSnapshotUnlocatable):
		return &wikiError{Status: http.StatusUnprocessableEntity, Code: domain.ErrSnapshotUnlocatable.Error(), Message: err.Error()}
	case errors.Is(err, domain.ErrMissingDependency):
		return &wikiError{Status: http.StatusUnprocessableEntity, Code: "MISSING_DEPENDENCY", Message: err.Error()}
	case errors.Is(err, domain.ErrBitemporalOrderAmbiguous):
		return &wikiError{Status: http.StatusUnprocessableEntity, Code: domain.ErrBitemporalOrderAmbiguous.Error(), Message: err.Error()}
	default:
		return &wikiError{Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: err.Error()}
	}
}

//nolint:funlen,gocognit // Replay evidence collection keeps budget, visibility, and membership passes in one ordered flow.
func (h *processReplayHandler) collectReplayLedger(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	col *ReplayScopeCollection,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (domain.SpaceLedger, map[string]ReplayMetadataRecord, map[string]ReplayMetadataRecord, map[string]ReplayMetadataRecord, bool, bool, error) {
	claimIDsBySpace := make(map[string][]string)
	entityIDsBySpace := make(map[string][]string)
	clipped := collectReplayFactClaimIDs(col.Scope.Facts, col.Meta.OwnerSpacePath, col.Cat, principal, claimIDsBySpace)
	clipped = collectReplayFactClaimIDs(col.Scope.WithdrawnFacts, col.Meta.OwnerSpacePath, col.Cat, principal, claimIDsBySpace) || clipped
	clipped = collectReplayEntitySpaces(*col, principal, entityIDsBySpace) || clipped
	clipped = collectReplayMembershipEntities(col.Scope.Facts, col.Meta.OwnerSpacePath, col.Cat, principal, entityIDsBySpace) || clipped
	clipped = collectReplayMembershipEntities(col.Scope.WithdrawnFacts, col.Meta.OwnerSpacePath, col.Cat, principal, entityIDsBySpace) || clipped
	ledger := domain.NewSpaceLedger()
	obsMeta := make(map[string]ReplayMetadataRecord)
	claimMeta := make(map[string]ReplayMetadataRecord)
	truncated := false
	requestedEntities := make(map[string]bool)
	for space, ids := range entityIDsBySpace {
		for _, id := range ids {
			requestedEntities[space+"\x00"+id] = true
		}
	}
	for pass := 0; pass < 2; pass++ {
		for _, space := range replayLedgerSpaces(col.Cat, principal, claimIDsBySpace, entityIDsBySpace) {
			ids := uniqueSortedStrings(claimIDsBySpace[space])
			entities := uniqueSortedStrings(entityIDsBySpace[space])
			if len(ids) == 0 && len(entities) == 0 {
				continue
			}
			remRows, remPayload := budget.remaining()
			if remRows <= 0 || remPayload <= 0 {
				truncated = true
				break
			}
			req := ReplayLedgerReq{
				SpacePath: space, ClaimIDs: ids, EntityIDs: entities,
				MaxRows: remRows, MaxRecords: remRows, MaxPayloadBytes: remPayload,
			}
			var rpcID int64
			if cost != nil {
				rpcID = cost.beginRPC()
			}
			resp, acct, err := h.client.QueryReplayLedgerMeasured(ctx, space, req)
			rows := 0
			if resp != nil {
				rows = resp.RowsRead
			}
			if cost != nil {
				cost.endRPC(rpcID, rows, acct.WireBytes, acct.Wait)
			}
			if budget != nil {
				budget.consume(rows, acct.WireBytes)
			}
			if err != nil {
				if ctx.Err() != nil {
					return domain.SpaceLedger{}, nil, nil, nil, truncated, clipped, ctx.Err()
				}
				if (budget != nil && budget.exceeded()) || errors.Is(err, errQueryBudgetExhausted) {
					truncated = true
					break
				}
				return domain.SpaceLedger{}, nil, nil, nil, truncated, clipped, err
			}
			if resp == nil {
				continue
			}
			mergeReplayLedger(&ledger, translateReplayLedgerForSpace(space, resp.Ledger))
			mergeReplayMetadata(obsMeta, translateReplayMetadataForSpace(space, resp.Observations))
			mergeReplayMetadata(claimMeta, translateReplayMetadataForSpace(space, resp.Claims))
			if resp.Truncated {
				truncated = true
			}
			if budget != nil && budget.exceeded() {
				truncated = true
				break
			}
			if resp.Truncated {
				break
			}
		}
		if pass == 0 && !truncated {
			before := len(requestedEntities)
			candidates := collectReplayMembershipCandidates(&ledger)
			if err := h.coordinator.LoadReplayCatalogEntities(ctx, principal, &col.Cat, candidates, cost, budget); err != nil {
				if errors.Is(err, errQueryBudgetExhausted) || (budget != nil && budget.exceeded()) {
					truncated = true
				} else {
					return domain.SpaceLedger{}, nil, nil, nil, truncated, clipped, err
				}
			}
			clipped = collectReplayLedgerMembershipEntities(&ledger, col.Cat, principal, entityIDsBySpace, requestedEntities) || clipped
			if len(requestedEntities) == before {
				break
			}
		}
		if truncated {
			break
		}
	}
	if filterReplayLedgerVisibility(&ledger, col.Cat, principal) {
		clipped = true
	}
	obsMeta = filterReplayMetadata(obsMeta, ledger.Observations)
	claimMeta = filterReplayMetadata(claimMeta, ledger.Claims)
	tombstoneMeta := deriveReplayTombstoneMeta(ledger, obsMeta, claimMeta)
	tombstoneMeta = filterReplayMetadata(tombstoneMeta, ledger.Tombstones)
	return ledger, obsMeta, claimMeta, tombstoneMeta, truncated, clipped, nil
}

func collectReplayMembershipCandidates(ledger *domain.SpaceLedger) []string {
	if ledger == nil {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, claim := range ledger.Claims {
		if claim.Predicate != "part_of" {
			continue
		}
		for _, raw := range replayClaimArgs(*ledger, claim) {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// collectReplayLedgerMembershipEntities follows part_of endpoints already
// present in the selected ledger so a historical membership withdrawal cannot
// hide the event's other claims from an earlier cut.
func collectReplayLedgerMembershipEntities(
	ledger *domain.SpaceLedger,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityIDsBySpace map[string][]string,
	requested map[string]bool,
) bool {
	if ledger == nil {
		return false
	}
	clipped := false
	for _, claim := range ledger.Claims {
		if claim.Predicate != "part_of" {
			continue
		}
		args := replayClaimArgs(*ledger, claim)
		for _, raw := range args {
			entityID := strings.TrimSpace(raw)
			if entityID == "" {
				continue
			}
			meta, registered := cat.EntityRegistry[entityID]
			if !registered {
				continue
			}
			space := strings.TrimSpace(meta.OwnerSpacePath)
			if space == "" {
				if obs, ok := ledger.Observations[claim.ObsID]; ok {
					space = strings.TrimSpace(obs.SpacePath)
				}
			}
			if space == "" {
				continue
			}
			if !replaySpaceReadable(cat, principal, space) || !wikiCanReadEntity(cat, principal, entityID) {
				clipped = true
				continue
			}
			key := space + "\x00" + entityID
			if requested[key] {
				continue
			}
			requested[key] = true
			entityIDsBySpace[space] = append(entityIDsBySpace[space], entityID)
		}
	}
	return clipped
}

func collectReplayFactClaimIDs(
	facts []domain.SignedFactRecord,
	fallbackSpace string,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	out map[string][]string,
) bool {
	clipped := false
	for _, fact := range facts {
		id := strings.TrimSpace(fact.ClaimID)
		if id == "" {
			continue
		}
		space := strings.TrimSpace(fact.OriginSpacePath)
		if space == "" {
			space = fallbackSpace
		}
		if space == "" {
			continue
		}
		if !replaySpaceReadable(cat, principal, space) || !replayFactEndpointsVisible(fact, cat, principal) {
			clipped = true
			continue
		}
		out[space] = append(out[space], id)
	}
	return clipped
}

// collectReplayMembershipEntities recovers entities whose membership fact has
// since been withdrawn. Historical replay still needs their claims at the
// requested cut, but the present-day scope collector no longer traverses them.
//
//nolint:gocognit // Membership discovery walks ledger references while enforcing origin and endpoint visibility.
func collectReplayMembershipEntities(
	facts []domain.SignedFactRecord,
	fallbackSpace string,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	out map[string][]string,
) bool {
	clipped := false
	for _, fact := range facts {
		if strings.TrimSpace(fact.Predicate) != "part_of" {
			continue
		}
		space := strings.TrimSpace(fact.OriginSpacePath)
		if space == "" {
			space = fallbackSpace
		}
		if space == "" {
			continue
		}
		if !replaySpaceReadable(cat, principal, space) {
			clipped = true
			continue
		}
		indexes := fact.EntityArgIndexes
		if len(indexes) == 0 {
			for i := range fact.Args {
				indexes = append(indexes, i)
			}
		}
		for _, idx := range indexes {
			if idx < 0 || idx >= len(fact.Args) {
				continue
			}
			entityID := strings.TrimSpace(fact.Args[idx])
			if entityID == "" {
				continue
			}
			meta, registered := cat.EntityRegistry[entityID]
			if !registered {
				continue
			}
			if !wikiCanReadEntity(cat, principal, entityID) {
				clipped = true
				continue
			}
			targetSpace := strings.TrimSpace(meta.OwnerSpacePath)
			if targetSpace == "" {
				targetSpace = space
			}
			out[targetSpace] = append(out[targetSpace], entityID)
		}
	}
	return clipped
}

func collectReplayEntitySpaces(
	col ReplayScopeCollection,
	principal protocol.CallerPrincipal,
	out map[string][]string,
) bool {
	clipped := false
	add := func(entityID, space string) {
		space = strings.TrimSpace(space)
		if entityID == "" || space == "" {
			return
		}
		if !replaySpaceReadable(col.Cat, principal, space) {
			clipped = true
			return
		}
		// Unregistered mention labels are not catalog objects; they carry no
		// directory metadata to read and must not turn an otherwise complete
		// replay into clipped coverage. Registered objects still require full
		// object-level visibility.
		if _, registered := col.Cat.EntityRegistry[entityID]; !registered {
			return
		}
		if !wikiCanReadEntity(col.Cat, principal, entityID) {
			clipped = true
			return
		}
		out[space] = append(out[space], entityID)
	}
	for _, entityID := range col.Scope.SelectedEntities {
		if meta, ok := col.Cat.EntityRegistry[entityID]; ok {
			add(entityID, meta.OwnerSpacePath)
		}
		for _, entry := range col.Cat.EntityFootprints[entityID] {
			add(entityID, entry.SpacePath)
		}
		for _, loc := range col.Cat.EntityFactIndex[entityID] {
			add(entityID, loc.OriginSpacePath)
		}
	}
	return clipped
}

func replayFactEndpointsVisible(fact domain.SignedFactRecord, cat domain.CatalogState, principal protocol.CallerPrincipal) bool {
	for _, idx := range fact.EntityArgIndexes {
		if idx < 0 || idx >= len(fact.Args) {
			continue
		}
		entityID := strings.TrimSpace(fact.Args[idx])
		if entityID == "" {
			continue
		}
		if _, registered := cat.EntityRegistry[entityID]; registered && !wikiCanReadEntity(cat, principal, entityID) {
			return false
		}
	}
	return true
}

func replayLedgerSpaces(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	claimIDsBySpace, entityIDsBySpace map[string][]string,
) []string {
	capacity := len(claimIDsBySpace) + len(entityIDsBySpace)
	seen := make(map[string]bool, capacity)
	spaces := make([]string, 0, capacity)
	for space := range claimIDsBySpace {
		if !seen[space] && replaySpaceReadable(cat, principal, space) {
			seen[space] = true
			spaces = append(spaces, space)
		}
	}
	for space := range entityIDsBySpace {
		if !seen[space] && replaySpaceReadable(cat, principal, space) {
			seen[space] = true
			spaces = append(spaces, space)
		}
	}
	sort.Strings(spaces)
	return spaces
}

func mergeReplayMetadata(dst map[string]ReplayMetadataRecord, records []ReplayMetadataRecord) {
	for _, rec := range records {
		dst[rec.ID] = rec
	}
}

func mergeReplayLedger(dst *domain.SpaceLedger, src domain.SpaceLedger) {
	for id, obs := range src.Observations {
		dst.Observations[id] = obs
	}
	for id, mention := range src.Mentions {
		dst.Mentions[id] = mention
	}
	for id, claim := range src.Claims {
		dst.Claims[id] = claim
	}
	for id, link := range src.MentionLinks {
		dst.MentionLinks[id] = link
	}
	for id, tombstone := range src.Tombstones {
		dst.Tombstones[id] = tombstone
	}
}

func replayWireRecordID(qualified string) string {
	if idx := strings.LastIndexByte(qualified, 0); idx >= 0 {
		return qualified[idx+1:]
	}
	return qualified
}

func replaySpaceRecordID(space, id string) string {
	space = strings.TrimSpace(space)
	id = strings.TrimSpace(id)
	if id == "" || space == "" {
		return id
	}
	return space + "\x00" + id
}

func translateReplayLedgerForSpace(space string, src domain.SpaceLedger) domain.SpaceLedger {
	out := domain.NewSpaceLedger()
	for id, obs := range src.Observations {
		obs.ID = replaySpaceRecordID(space, id)
		for i, cite := range obs.CitesObsIDs {
			obs.CitesObsIDs[i] = replaySpaceRecordID(space, cite)
		}
		out.Observations[obs.ID] = obs
	}
	for id, mention := range src.Mentions {
		mention.ObsID = replaySpaceRecordID(space, mention.ObsID)
		out.Mentions[id] = mention
	}
	for id, claim := range src.Claims {
		claim.ID = replaySpaceRecordID(space, id)
		claim.ObsID = replaySpaceRecordID(space, claim.ObsID)
		out.Claims[claim.ID] = claim
	}
	for id, link := range src.MentionLinks {
		link.ID = replaySpaceRecordID(space, id)
		link.ObsID = replaySpaceRecordID(space, link.ObsID)
		out.MentionLinks[link.ID] = link
	}
	for id, tombstone := range src.Tombstones {
		tombstone.ID = replaySpaceRecordID(space, id)
		switch tombstone.TargetKind {
		case domain.TargetObservation, domain.TargetClaim, domain.TargetMentionLink, domain.TargetTombstone:
			tombstone.TargetID = replaySpaceRecordID(space, tombstone.TargetID)
		}
		out.Tombstones[tombstone.ID] = tombstone
	}
	return out
}

func translateReplayMetadataForSpace(space string, records []ReplayMetadataRecord) []ReplayMetadataRecord {
	out := make([]ReplayMetadataRecord, len(records))
	for i, rec := range records {
		rec.ID = replaySpaceRecordID(space, rec.ID)
		out[i] = rec
	}
	return out
}

func filterReplayMetadata[T any](meta map[string]ReplayMetadataRecord, records map[string]T) map[string]ReplayMetadataRecord {
	out := make(map[string]ReplayMetadataRecord, len(meta))
	for id, rec := range meta {
		if _, ok := records[id]; ok {
			out[id] = rec
		}
	}
	return out
}

func deriveReplayTombstoneMeta(
	ledger domain.SpaceLedger,
	obsMeta, claimMeta map[string]ReplayMetadataRecord,
) map[string]ReplayMetadataRecord {
	type seqKey struct {
		space string
		seq   uint64
	}
	bySeq := make(map[seqKey]ReplayMetadataRecord)
	for id, rec := range obsMeta {
		if obs, ok := ledger.Observations[id]; ok && obs.Seq > 0 && !rec.KnownAt.IsZero() {
			bySeq[seqKey{space: strings.TrimSpace(obs.SpacePath), seq: obs.Seq}] = rec
		}
	}
	for id, rec := range claimMeta {
		if claim, ok := ledger.Claims[id]; ok && claim.Seq > 0 && !rec.KnownAt.IsZero() {
			if obs, ok := ledger.Observations[claim.ObsID]; ok {
				bySeq[seqKey{space: strings.TrimSpace(obs.SpacePath), seq: claim.Seq}] = rec
			}
		}
	}
	out := make(map[string]ReplayMetadataRecord, len(ledger.Tombstones))
	for id, tombstone := range ledger.Tombstones {
		space, ok := replayTombstoneTargetSpace(ledger, tombstone)
		if !ok {
			continue
		}
		if rec, ok := bySeq[seqKey{space: strings.TrimSpace(space), seq: tombstone.Seq}]; ok {
			rec.ID = id
			out[id] = rec
		}
	}
	return out
}

//nolint:funlen,gocognit // Visibility filtering keeps origin, endpoint, and dependency authorization checks together.
func filterReplayLedgerVisibility(
	ledger *domain.SpaceLedger,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
) bool {
	if ledger == nil {
		return false
	}
	resolution := domain.ResolveCanonicalMentions(*ledger, 0)
	droppedClaims := make(map[string]bool)
	clipped := false
	for id, claim := range ledger.Claims {
		obs, ok := ledger.Observations[claim.ObsID]
		if !ok || !replaySpaceReadable(cat, principal, obs.SpacePath) {
			delete(ledger.Claims, id)
			droppedClaims[id] = true
			clipped = true
			continue
		}
		visible := true
		for i, arg := range claim.ArgMentionIDs {
			if replayClaimArgScalar(claim, i) || strings.TrimSpace(arg) == "" {
				continue
			}
			canonical := resolution.CanonicalByMention[arg]
			if canonical == "" {
				canonical = arg
			}
			if _, registered := cat.EntityRegistry[canonical]; registered && !wikiCanReadEntity(cat, principal, canonical) {
				visible = false
				break
			}
			if mention, ok := ledger.Mentions[arg]; ok {
				mentionObs, mentionObsOK := ledger.Observations[mention.ObsID]
				if mentionObsOK && !replaySpaceReadable(cat, principal, mentionObs.SpacePath) {
					visible = false
					break
				}
				if !mentionObsOK {
					if _, registered := cat.EntityRegistry[arg]; registered {
						visible = false
						break
					}
				}
			}
		}
		if !visible {
			delete(ledger.Claims, id)
			droppedClaims[id] = true
			clipped = true
		}
	}
	keptObs := make(map[string]bool)
	keptMentions := make(map[string]bool)
	for _, claim := range ledger.Claims {
		keptObs[claim.ObsID] = true
		for _, arg := range claim.ArgMentionIDs {
			if _, ok := ledger.Mentions[arg]; ok {
				keptMentions[arg] = true
			}
		}
	}
	for id := range ledger.Observations {
		if !keptObs[id] {
			delete(ledger.Observations, id)
		}
	}
	for id := range ledger.Mentions {
		if !keptMentions[id] {
			delete(ledger.Mentions, id)
			continue
		}
		if _, registered := cat.EntityRegistry[id]; registered && !wikiCanReadEntity(cat, principal, id) {
			delete(ledger.Mentions, id)
			clipped = true
		}
	}
	for id, link := range ledger.MentionLinks {
		if !keptObs[link.ObsID] {
			delete(ledger.MentionLinks, id)
			continue
		}
		_, leftOK := ledger.Mentions[link.LeftMentionID]
		_, rightOK := ledger.Mentions[link.RightMentionID]
		if !leftOK && !rightOK {
			delete(ledger.MentionLinks, id)
			clipped = true
		}
	}
	droppedTombstones := make(map[string]bool)
	for id, tombstone := range ledger.Tombstones {
		keep := false
		switch tombstone.TargetKind {
		case domain.TargetObservation:
			_, keep = ledger.Observations[tombstone.TargetID]
		case domain.TargetClaim:
			_, keep = ledger.Claims[tombstone.TargetID]
			if droppedClaims[tombstone.TargetID] {
				clipped = true
			}
		case domain.TargetMentionLink:
			_, keep = ledger.MentionLinks[tombstone.TargetID]
		case domain.TargetTombstone:
			_, keep = ledger.Tombstones[tombstone.TargetID]
			if droppedTombstones[tombstone.TargetID] {
				keep = false
			}
		}
		if !keep {
			delete(ledger.Tombstones, id)
			droppedTombstones[id] = true
		}
	}
	return clipped
}

func replayClaimArgScalar(claim domain.Claim, index int) bool {
	for _, scalar := range claim.ScalarArgIndexes {
		if scalar == index {
			return true
		}
	}
	return false
}

func replayGuardBridgeManifest(manifest domain.SemanticManifest) domain.SemanticManifest {
	out := manifest.Clone()
	heads := make(map[string]bool)
	type premiseKey struct {
		predicate string
		arity     int
	}
	premises := make(map[premiseKey]bool)
	for _, definition := range out.ExecutableDefinitions {
		if definition.Rule == nil {
			continue
		}
		head := strings.TrimSpace(definition.Rule.HeadPredicate)
		if head == "" {
			if clauseHead, _, found := strings.Cut(strings.TrimSpace(definition.Rule.MangleClause), "("); found {
				head = strings.TrimSpace(clauseHead)
			}
		}
		if head != "" {
			heads[head] = true
		}
		for _, premise := range replayGuardPremiseAtoms(definition.Rule.MangleClause) {
			name := strings.TrimSpace(premise.Predicate.Symbol)
			if name == "" || strings.HasPrefix(name, "confirmed_") {
				continue
			}
			premises[premiseKey{predicate: name, arity: premise.Predicate.Arity}] = true
		}
	}
	for key := range premises {
		if key.predicate == "" || heads[key.predicate] || key.arity <= 0 {
			continue
		}
		vars := make([]string, key.arity)
		for i := range vars {
			vars[i] = fmt.Sprintf("X%d", i)
		}
		args := strings.Join(vars, ", ")
		clause := fmt.Sprintf("%s(%s) :- confirmed_%s(%s).", key.predicate, args, key.predicate, args)
		rule := domain.RuleDef{
			ID:            "guard_bridge:" + key.predicate,
			MangleClause:  clause,
			HeadPredicate: key.predicate,
			HeadArity:     key.arity,
			Lifecycle:     domain.LifecycleActive,
			Version:       1,
		}
		out.ExecutableDefinitions = append(out.ExecutableDefinitions, domain.ExecutableDefinition{
			DefinitionID: "guard_bridge:" + key.predicate,
			Kind:         "guard",
			Predicate:    key.predicate,
			Version:      1,
			Rule:         &rule,
		})
	}
	return out
}

func replayGuardPremiseAtoms(clause string) []ast.Atom {
	unit, err := parse.Unit(strings.NewReader(clause))
	if err != nil {
		return nil
	}
	atoms := make([]ast.Atom, 0)
	var collect func(ast.Term)
	collect = func(term ast.Term) {
		switch typed := term.(type) {
		case ast.Atom:
			if typed.Predicate.Symbol != "" && !typed.Predicate.IsBuiltin() {
				atoms = append(atoms, typed)
			}
		case ast.NegAtom:
			if typed.Atom.Predicate.Symbol != "" && !typed.Atom.Predicate.IsBuiltin() {
				atoms = append(atoms, typed.Atom)
			}
		case ast.TemporalAtom:
			if typed.Atom.Predicate.Symbol != "" && !typed.Atom.Predicate.IsBuiltin() {
				atoms = append(atoms, typed.Atom)
			}
		case ast.TemporalLiteral:
			collect(typed.Literal)
		}
	}
	for _, parsedClause := range unit.Clauses {
		for _, premise := range parsedClause.Premises {
			collect(premise)
		}
	}
	return atoms
}

func replayEventsFromLedger(
	ledger domain.SpaceLedger,
	instanceID string,
) ([]domain.ProcessEvent, domain.PartOfView, error) {
	edges := make([]domain.PartOfEdge, 0)
	eventParents := make(map[string]map[string]bool)
	eventTypes := make(map[string][]string)
	for id, claim := range ledger.Claims {
		if claim.Polarity != domain.PolarityPositive || !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		args := replayClaimArgs(ledger, claim)
		switch claim.Predicate {
		case "part_of":
			if len(args) != 2 {
				continue
			}
			child, parent := args[0], args[1]
			edges = append(edges, domain.PartOfEdge{
				ID: id, PerspectiveID: processReplayPerspective, ChildID: child, ParentID: parent, Basis: "part_of",
			})
			if eventParents[child] == nil {
				eventParents[child] = make(map[string]bool)
			}
			eventParents[child][parent] = true
		case "instance_of":
			if len(args) != 2 {
				continue
			}
			eventTypes[args[0]] = append(eventTypes[args[0]], args[1])
		}
	}
	partOf, err := domain.BuildPartOfView(edges)
	if err != nil {
		return nil, domain.PartOfView{}, err
	}
	eventIDs := make([]string, 0)
	for eventID, parents := range eventParents {
		if parents[instanceID] {
			eventIDs = append(eventIDs, eventID)
		}
	}
	sort.Strings(eventIDs)
	events := make([]domain.ProcessEvent, 0, len(eventIDs))
	for _, eventID := range eventIDs {
		kinds := uniqueSortedStrings(eventTypes[eventID])
		kind := "event"
		if len(kinds) > 0 {
			kind = kinds[0]
		}
		events = append(events, domain.ProcessEvent{ID: eventID, Kind: kind})
	}
	return events, partOf, nil
}

func replayClaimArgs(ledger domain.SpaceLedger, claim domain.Claim) []string {
	resolution := domain.ResolveCanonicalMentions(ledger, 0)
	args := make([]string, len(claim.ArgMentionIDs))
	for i, mentionID := range claim.ArgMentionIDs {
		if canonical := strings.TrimSpace(resolution.CanonicalByMention[mentionID]); canonical != "" {
			args[i] = canonical
			continue
		}
		args[i] = mentionID
	}
	return args
}

//nolint:funlen,gocognit // Historical cut filtering keeps sequence and knowledge-time cuts aligned across ledger kinds.
func filterReplayLedgerForCut(
	ledger domain.SpaceLedger,
	obsMeta, claimMeta, tombstoneMeta map[string]ReplayMetadataRecord,
	snapshot *domain.VerifiedSnapshot,
	knownAt time.Time,
) (domain.SpaceLedger, map[string]ReplayMetadataRecord, map[string]ReplayMetadataRecord, map[string]ReplayMetadataRecord, error) {
	out := ledger.Clone()
	cut := knownAt
	if snapshot != nil && !snapshot.KnownAt.IsZero() {
		cut = snapshot.KnownAt
	}
	allowed := func(space string, seq uint64, recKnownAt time.Time) bool {
		if !cut.IsZero() && !recKnownAt.IsZero() && recKnownAt.After(cut) {
			return false
		}
		if snapshot == nil {
			return true
		}
		if coord, ok := snapshot.TimeMapping[space]; ok && coord.Resolved {
			return seq <= coord.Sequence
		}
		return true
	}
	for id, obs := range out.Observations {
		rec := obsMeta[id]
		if !allowed(obs.SpacePath, obs.Seq, rec.KnownAt) {
			delete(out.Observations, id)
			delete(obsMeta, id)
		}
	}
	for id, claim := range out.Claims {
		obs, ok := out.Observations[claim.ObsID]
		if !ok {
			delete(out.Claims, id)
			delete(claimMeta, id)
			continue
		}
		rec := claimMeta[id]
		if !allowed(obs.SpacePath, claim.Seq, rec.KnownAt) {
			delete(out.Claims, id)
			delete(claimMeta, id)
		}
	}
	for id, mention := range out.Mentions {
		obs, ok := out.Observations[mention.ObsID]
		if !ok {
			delete(out.Mentions, id)
			continue
		}
		rec := obsMeta[mention.ObsID]
		if !allowed(obs.SpacePath, mention.Seq, rec.KnownAt) {
			delete(out.Mentions, id)
		}
	}
	for id, link := range out.MentionLinks {
		obs, ok := out.Observations[link.ObsID]
		if !ok {
			delete(out.MentionLinks, id)
			continue
		}
		rec := obsMeta[link.ObsID]
		if !allowed(obs.SpacePath, link.Seq, rec.KnownAt) {
			delete(out.MentionLinks, id)
		}
	}
	for id, tombstone := range out.Tombstones {
		space, ok := replayTombstoneTargetSpace(out, tombstone)
		if !ok {
			delete(out.Tombstones, id)
			delete(tombstoneMeta, id)
			continue
		}
		rec := tombstoneMeta[id]
		if !allowed(space, tombstone.Seq, rec.KnownAt) {
			delete(out.Tombstones, id)
			delete(tombstoneMeta, id)
		}
	}
	referencedObs := make(map[string]bool)
	for _, claim := range out.Claims {
		referencedObs[claim.ObsID] = true
	}
	for _, mention := range out.Mentions {
		referencedObs[mention.ObsID] = true
	}
	for _, link := range out.MentionLinks {
		referencedObs[link.ObsID] = true
	}
	for _, tombstone := range out.Tombstones {
		if tombstone.TargetKind == domain.TargetObservation {
			referencedObs[tombstone.TargetID] = true
		}
	}
	for id := range out.Observations {
		if !referencedObs[id] {
			delete(out.Observations, id)
			delete(obsMeta, id)
		}
	}
	return out, obsMeta, claimMeta, tombstoneMeta, nil
}

func replayTombstoneTargetSpace(ledger domain.SpaceLedger, tombstone domain.Tombstone) (string, bool) {
	visited := map[string]bool{tombstone.ID: true}
	current := tombstone
	for {
		switch current.TargetKind {
		case domain.TargetObservation:
			obs, ok := ledger.Observations[current.TargetID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case domain.TargetClaim:
			claim, ok := ledger.Claims[current.TargetID]
			if !ok {
				return "", false
			}
			obs, ok := ledger.Observations[claim.ObsID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case domain.TargetMentionLink:
			link, ok := ledger.MentionLinks[current.TargetID]
			if !ok {
				return "", false
			}
			obs, ok := ledger.Observations[link.ObsID]
			if !ok || strings.TrimSpace(obs.SpacePath) == "" {
				return "", false
			}
			return obs.SpacePath, true
		case domain.TargetTombstone:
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

func replayCoverageProof(inputs replayInputs) domain.CoverageProof {
	snapshot := inputs.snapshot
	col := inputs.col
	ledger := inputs.ledger
	principal := inputs.principal
	var base domain.CoverageProof
	if snapshot != nil {
		base = snapshot.Coverage
	} else {
		base = replayLiveCoverage(inputs.manifest, ledger, col.Meta.OwnerSpacePath)
	}
	spaces := make(map[string]bool)
	for space := range base.SourceWatermarks {
		spaces[space] = true
	}
	for space := range base.RequiredWatermarks {
		spaces[space] = true
	}
	if snapshot != nil {
		for space := range snapshot.VersionVector {
			spaces[space] = true
		}
		for space := range snapshot.TimeMapping {
			spaces[space] = true
		}
	}
	if col.Meta.OwnerSpacePath != "" {
		spaces[col.Meta.OwnerSpacePath] = true
	}
	for _, obs := range ledger.Observations {
		if obs.SpacePath != "" {
			spaces[obs.SpacePath] = true
		}
	}
	permissionsComplete := true
	for space := range spaces {
		if !replaySpaceReadable(col.Cat, principal, space) {
			permissionsComplete = false
		}
	}
	for _, entityID := range col.Scope.SelectedEntities {
		for _, loc := range col.Cat.EntityFactIndex[entityID] {
			if !replaySpaceReadable(col.Cat, principal, loc.OriginSpacePath) {
				permissionsComplete = false
			}
		}
	}
	source := make(map[string]uint64, len(base.SourceWatermarks))
	for space, seq := range base.SourceWatermarks {
		if replaySpaceReadable(col.Cat, principal, space) {
			source[space] = seq
		}
	}
	required := make(map[string]uint64, len(base.RequiredWatermarks))
	for space, seq := range base.RequiredWatermarks {
		if replaySpaceReadable(col.Cat, principal, space) {
			required[space] = seq
		}
	}
	base.SourceWatermarks = source
	base.RequiredWatermarks = required
	base.PermissionsComplete = base.PermissionsComplete && permissionsComplete && !inputs.evidenceClipped
	base.NotTruncated = base.NotTruncated && !col.Scope.Usage.Truncated
	return base
}

func replaySpaceReadable(cat domain.CatalogState, principal protocol.CallerPrincipal, space string) bool {
	space = strings.TrimSpace(space)
	if space == "" {
		return true
	}
	perm, err := domain.EffectivePermissions(cat, principal, space)
	return err == nil && perm.Has(domain.PermRead)
}

func replayLiveCoverage(manifest domain.SemanticManifest, ledger domain.SpaceLedger, ownerSpace string) domain.CoverageProof {
	maxBySpace := make(map[string]uint64)
	note := func(space string, seq uint64) {
		if space == "" {
			return
		}
		if seq > maxBySpace[space] {
			maxBySpace[space] = seq
		}
	}
	for _, obs := range ledger.Observations {
		note(obs.SpacePath, obs.Seq)
	}
	for _, claim := range ledger.Claims {
		if obs, ok := ledger.Observations[claim.ObsID]; ok {
			note(obs.SpacePath, claim.Seq)
		}
	}
	if len(maxBySpace) == 0 && ownerSpace != "" {
		maxBySpace[ownerSpace] = 0
	}
	source := make(map[string]uint64, len(maxBySpace))
	for space, seq := range maxBySpace {
		source[space] = seq
	}
	required := make(map[string]uint64, len(source))
	for space, seq := range source {
		required[space] = seq
	}
	guardPredicates := replayGuardPremisePredicates(manifest)
	windowClosed := len(guardPredicates) == 0
	for id, claim := range ledger.Claims {
		if claim.Polarity != domain.PolarityPositive || !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		if guardPredicates[claim.Predicate] {
			windowClosed = true
			break
		}
	}
	return domain.CoverageProof{
		WindowClosed: windowClosed, SourceWatermarks: source, RequiredWatermarks: required,
		PermissionsComplete: true, NotTruncated: true,
	}
}

func replayGuardPremisePredicates(manifest domain.SemanticManifest) map[string]bool {
	predicates := make(map[string]bool)
	for _, definition := range manifest.ExecutableDefinitions {
		if definition.Rule == nil || !strings.Contains(definition.Rule.MangleClause, ":-") {
			continue
		}
		for _, premise := range replayGuardPremiseAtoms(definition.Rule.MangleClause) {
			name := strings.TrimSpace(premise.Predicate.Symbol)
			if name == "" {
				continue
			}
			if base, found := strings.CutPrefix(name, "confirmed_"); found && base != "" {
				predicates[base] = true
				continue
			}
			predicates[name] = true
		}
	}
	return predicates
}

func replayInputCoverage(snapshot *domain.VerifiedSnapshot, proof domain.CoverageProof) domain.InputCoverage {
	live := proof.ToInputCoverage()
	if !live.Complete && live.Outcome == domain.CoverageOutcomePendingObservation {
		if !proof.PermissionsComplete {
			live.Outcome = domain.CoverageOutcomeInsufficientCoverage
			live.Reason = domain.CoverageReasonPermissionsIncomplete
		} else if !proof.NotTruncated {
			live.Outcome = domain.CoverageOutcomeInsufficientCoverage
			live.Reason = domain.CoverageReasonTruncated
		}
	}
	if snapshot == nil {
		return live
	}
	snap := snapshot.Coverage.ToInputCoverage()
	if !snap.Complete {
		return snap
	}
	if !live.Complete {
		return live
	}
	return snap
}

func replayTombstoneRecords(
	ledger domain.SpaceLedger,
	snapshot *domain.VerifiedSnapshot,
	tombstoneMeta map[string]ReplayMetadataRecord,
	cutKnownAt time.Time,
) ([]domain.BitemporalRecord, error) {
	records := make([]domain.BitemporalRecord, 0, len(ledger.Tombstones))
	for _, id := range slices.Sorted(maps.Keys(ledger.Tombstones)) {
		knownAt := time.Time{}
		if rec, ok := tombstoneMeta[id]; ok {
			knownAt = rec.KnownAt
		}
		if knownAt.IsZero() && snapshot != nil && !snapshot.KnownAt.IsZero() {
			knownAt = snapshot.KnownAt
		}
		if knownAt.IsZero() && !cutKnownAt.IsZero() {
			return nil, fmt.Errorf("%w: tombstone %q has no reliable knowledge-time coordinate", domain.ErrBitemporalOrderAmbiguous, id)
		}
		records = append(records, domain.BitemporalRecord{
			RecordID: id, RecordKind: "tombstone", KnownAt: knownAt,
		})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].RecordID < records[j].RecordID })
	return records, nil
}

func replayLedgerRecords(
	obsMeta map[string]ReplayMetadataRecord,
	claimMeta map[string]ReplayMetadataRecord,
) []domain.BitemporalRecord {
	records := make([]domain.BitemporalRecord, 0, len(obsMeta)+len(claimMeta))
	for _, rec := range obsMeta {
		records = append(records, domain.BitemporalRecord{
			RecordID: rec.ID, RecordKind: "observation", Effective: rec.Effective, KnownAt: rec.KnownAt,
		})
	}
	for _, rec := range claimMeta {
		records = append(records, domain.BitemporalRecord{
			RecordID: rec.ID, RecordKind: "claim", Effective: rec.Effective, KnownAt: rec.KnownAt,
		})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].RecordKind != records[j].RecordKind {
			return records[i].RecordKind < records[j].RecordKind
		}
		return records[i].RecordID < records[j].RecordID
	})
	return records
}

func replayEventTimes(
	ledger domain.SpaceLedger,
	events []domain.ProcessEvent,
	obsMeta map[string]ReplayMetadataRecord,
	claimMeta map[string]ReplayMetadataRecord,
) []domain.ProcessEventTime {
	claims := make([]domain.Claim, 0, len(ledger.Claims))
	for _, claim := range ledger.Claims {
		claims = append(claims, claim)
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].ID < claims[j].ID })
	out := make([]domain.ProcessEventTime, 0, len(events))
	for _, event := range events {
		rec, ok := replayEventMetadata(event.ID, claims, obsMeta, claimMeta)
		if !ok {
			continue
		}
		item := domain.ProcessEventTime{EventID: event.ID, KnownAt: rec.KnownAt}
		if rec.Effective != nil {
			item.Effective = *rec.Effective
		}
		out = append(out, item)
	}
	return out
}

func replayEventMetadata(
	eventID string,
	claims []domain.Claim,
	obsMeta map[string]ReplayMetadataRecord,
	claimMeta map[string]ReplayMetadataRecord,
) (ReplayMetadataRecord, bool) {
	var best ReplayMetadataRecord
	found := false
	consider := func(rec ReplayMetadataRecord) {
		if rec.KnownAt.IsZero() && rec.Effective == nil {
			return
		}
		if !found || (!rec.KnownAt.IsZero() && (best.KnownAt.IsZero() || rec.KnownAt.Before(best.KnownAt))) {
			best = rec
			found = true
		}
	}
	for _, claim := range claims {
		if !replayClaimReferencesEvent(claim, eventID) {
			continue
		}
		if rec, ok := claimMeta[claim.ID]; ok {
			consider(rec)
		}
		if rec, ok := obsMeta[claim.ObsID]; ok {
			consider(rec)
		}
		if found && (claim.Predicate == "part_of" || claim.Predicate == "instance_of") {
			break
		}
	}
	return best, found
}

func replayClaimReferencesEvent(claim domain.Claim, eventID string) bool {
	for _, arg := range claim.ArgMentionIDs {
		if arg == eventID {
			return true
		}
	}
	return false
}
