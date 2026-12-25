package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type wikiValidateReq struct {
	ContentMarkdown string `json:"content_markdown"`
}

type processPublishValidationDetails struct {
	Publishable  *bool                       `json:"publishable"`
	Diagnostics  []collab.PokaYokeDiagnostic `json:"diagnostics"`
	StateMachine collab.StateMachineIR       `json:"state_machine"`
}

type processDiffUpgradeReq struct {
	TargetDefVersion uint64    `json:"target_def_version"`
	EffectiveAt      time.Time `json:"effective_at"`
	KnownAt          time.Time `json:"known_at"`
}

type processChangedGuard struct {
	ID         string `json:"id"`
	OldVersion uint64 `json:"old_version"`
	NewVersion uint64 `json:"new_version"`
}

type processChangedRole struct {
	Name      string `json:"name"`
	OldTypeID string `json:"old_type_id,omitempty"`
	NewTypeID string `json:"new_type_id,omitempty"`
}

type processChangedTransition struct {
	ID       string `json:"id,omitempty"`
	OldID    string `json:"old_id,omitempty"`
	Change   string `json:"change"`
	OldFrom  string `json:"old_from_state,omitempty"`
	OldTo    string `json:"old_to_state,omitempty"`
	OldEvent string `json:"old_event_kind,omitempty"`
	OldGuard string `json:"old_guard_rule_id,omitempty"`
	OldMatch string `json:"old_match_clause,omitempty"`
	NewFrom  string `json:"new_from_state,omitempty"`
	NewTo    string `json:"new_to_state,omitempty"`
	NewEvent string `json:"new_event_kind,omitempty"`
	NewGuard string `json:"new_guard_rule_id,omitempty"`
	NewMatch string `json:"new_match_clause,omitempty"`
}

type processReplaySide struct {
	ProcessDefVersion uint64                        `json:"process_def_version"`
	State             string                        `json:"state"`
	Projections       []domain.TransitionProjection `json:"projections"`
}

type processDiffReplay struct {
	Pinned *processReplaySide `json:"pinned"`
	Target *processReplaySide `json:"target"`
}

type processDiffUpgradeResp struct {
	ChangedGuards      []processChangedGuard      `json:"changed_guards"`
	ChangedRoles       []processChangedRole       `json:"changed_roles"`
	ChangedTransitions []processChangedTransition `json:"changed_transitions"`
	Replay             processDiffReplay          `json:"replay"`
}

const processReplayPerspective = "process"

type processPublishPolicy struct {
	cat       domain.CatalogState
	principal protocol.CallerPrincipal
	effective domain.EffectiveOntology
	rules     map[string]domain.RuleDef
	view      *wikiReadView
}

func (p processPublishPolicy) CanReadEntity(entityID string) bool {
	return wikiCanReadEntity(p.cat, p.principal, entityID)
}

func (p processPublishPolicy) CanReadObservation(observationID string) bool {
	return p.view != nil && p.view.CanReadObservation(observationID)
}

func (p processPublishPolicy) CanSeeActiveLink(linkID string) bool {
	return p.view != nil && p.view.CanSeeActiveLink(linkID)
}

func (p processPublishPolicy) CanReadClaim(claimID string) bool {
	if p.view == nil {
		return false
	}
	claim, ok := p.view.claims[claimID]
	if !ok {
		return false
	}
	spacePath, ok := p.view.claimSpaces[claimID]
	if !ok {
		return false
	}
	ledger, ok := p.view.ledgers[spacePath]
	if !ok || !domain.IsClaimActive(ledger, claimID, 0) {
		return false
	}
	for i, arg := range claim.ArgMentionIDs {
		if wikiScalarArgIndex(claim.ScalarArgIndexes, i) {
			continue
		}
		if _, registered := wikiLiveMeta(p.cat, arg); !registered {
			continue
		}
		if !p.CanReadEntity(arg) {
			return false
		}
	}
	return true
}

func (p processPublishPolicy) CanReadRule(predicate string) bool {
	rule, ok := p.rules[predicate]
	if !ok {
		return false
	}
	return wikiRuleReadable(p.cat, p.principal, rule)
}

func wikiRuleReadable(cat domain.CatalogState, principal protocol.CallerPrincipal, rule domain.RuleDef) bool {
	space := strings.TrimSpace(rule.OriginSpace)
	if space == "" {
		return true
	}
	readable, err := domain.CanCallerReadObject(cat, principal, space, space, rule.Visibility)
	return err == nil && readable
}

func (h *wikiHandlers) newProcessPublishPolicy(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	ownerSpace string,
) (processPublishPolicy, *wikiError) {
	effective, werr := wikiCollectEffectiveOntology(ctx, h.client, cat, ownerSpace)
	if werr != nil {
		return processPublishPolicy{}, werr
	}
	view, werr := h.loadProcessPublishView(ctx, cat, principal)
	if werr != nil {
		return processPublishPolicy{}, werr
	}
	policy := processPublishPolicyForOntology(cat, principal, effective)
	policy.view = view
	return policy, nil
}

func (h *wikiHandlers) loadProcessPublishView(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
) (*wikiReadView, *wikiError) {
	refs := newWikiViewRefs()
	for path := range cat.Spaces {
		refs.spaces[path] = struct{}{}
	}
	return h.loadView(ctx, cat, principal, refs)
}

func processPublishPolicyForOntology(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	effective domain.EffectiveOntology,
) processPublishPolicy {
	rules := make(map[string]domain.RuleDef, len(effective.Rules))
	for id, rule := range effective.Rules {
		rules[id] = rule
		if rule.HeadPredicate != "" {
			if _, exists := rules[rule.HeadPredicate]; !exists {
				rules[rule.HeadPredicate] = rule
			}
		}
		for _, prefix := range []string{"rule:", "guard:"} {
			if trimmed := strings.TrimPrefix(id, prefix); trimmed != id {
				rules[trimmed] = rule
			}
		}
	}
	return processPublishPolicy{
		cat:       cat,
		principal: principal,
		effective: effective,
		rules:     rules,
	}
}

func (h *wikiHandlers) handleValidateWiki(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	entityID := chi.URLParam(r, "entityID")
	var req wikiValidateReq
	if !decodeV2OrFail(w, r, &req, "content_markdown") {
		return
	}
	ctx := r.Context()
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, entityID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	policy, werr := h.newProcessPublishPolicy(ctx, snap.Catalog, principal, meta.OwnerSpacePath)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	result := collab.AnalyzeWikiMarkdown(req.ContentMarkdown, collab.PokaYokeOptions{
		ResolveGuard: wikiGuardResolver(policy.effective),
		Redaction:    &collab.RedactionContext{EntityID: entityID, Policy: policy},
	})
	details := processPublishValidationDetails{
		Publishable:  &result.Publishable,
		Diagnostics:  result.Diagnostics,
		StateMachine: result.StateMachine,
	}
	if details.Diagnostics == nil {
		details.Diagnostics = []collab.PokaYokeDiagnostic{}
	}
	if !result.Publishable {
		writeWikiFailure(w, &wikiError{
			Status:  http.StatusBadRequest,
			Code:    ErrCodeInvalidWikiSyntax,
			Message: "invalid wiki syntax",
			Details: details,
		})
		return
	}
	WriteJSON(w, http.StatusOK, details)
}

func (h *wikiHandlers) handleDiffUpgrade(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	instanceID := chi.URLParam(r, "entityID")
	var req processDiffUpgradeReq
	if !decodeV2OrFail(w, r, &req, "target_def_version", "effective_at", "known_at") {
		return
	}
	if req.TargetDefVersion == 0 || req.EffectiveAt.IsZero() || req.KnownAt.IsZero() {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid diff-upgrade request")
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, instanceID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "process instance not found")
		return
	}
	pinnedManifest, targetManifest, werr := h.wikiDiffUpgradeManifests(ctx, instanceID, req.TargetDefVersion)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	policy, werr := h.newProcessPublishPolicy(ctx, snap.Catalog, principal, meta.OwnerSpacePath)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	cut := domain.BitemporalCut{EffectiveAt: req.EffectiveAt, KnownAt: req.KnownAt}
	pinnedOutcome, werr := wikiReplayProcessManifest(ctx, h.client, policy, meta.OwnerSpacePath, instanceID, pinnedManifest, cut)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	targetOutcome, werr := wikiReplayProcessManifest(ctx, h.client, policy, meta.OwnerSpacePath, instanceID, targetManifest, cut)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	resp := processDiffUpgradeResp{
		ChangedGuards:      wikiChangedGuards(policy, pinnedManifest, targetManifest),
		ChangedRoles:       wikiChangedRoles(policy, pinnedManifest, targetManifest),
		ChangedTransitions: wikiChangedTransitions(policy, pinnedManifest, targetManifest),
		Replay: processDiffReplay{
			Pinned: wikiReplaySide(policy, instanceID, pinnedManifest, pinnedOutcome),
			Target: wikiReplaySide(policy, instanceID, targetManifest, targetOutcome),
		},
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *wikiHandlers) wikiDiffUpgradeManifests(
	ctx context.Context,
	instanceID string,
	targetVersion uint64,
) (domain.SemanticManifest, domain.SemanticManifest, *wikiError) {
	doc, err := h.store.GetWikiDocument(ctx, instanceID, 0)
	if errors.Is(err, collab.ErrNotFound) {
		return domain.SemanticManifest{}, domain.SemanticManifest{}, &wikiError{
			Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "process instance not found",
		}
	}
	if err != nil {
		return domain.SemanticManifest{}, domain.SemanticManifest{}, internalWikiError()
	}
	binding, ok := wikiDocProcessBinding(doc.ContentMarkdown)
	if !ok {
		return domain.SemanticManifest{}, domain.SemanticManifest{}, &wikiError{
			Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "process instance has no process_bind",
		}
	}
	pinnedResp, err := h.client.GetManifest(ctx, catalog.GetManifestReq{
		ProcessDefID: binding.DefinitionID,
		Version:      binding.Version,
	})
	if err != nil || pinnedResp == nil {
		return domain.SemanticManifest{}, domain.SemanticManifest{}, &wikiError{
			Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "pinned process manifest not found",
		}
	}
	targetResp, err := h.client.GetManifest(ctx, catalog.GetManifestReq{
		ProcessDefID: binding.DefinitionID,
		Version:      targetVersion,
	})
	if err != nil || targetResp == nil {
		return domain.SemanticManifest{}, domain.SemanticManifest{}, &wikiError{
			Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "target process manifest not found",
		}
	}
	return pinnedResp.Manifest, targetResp.Manifest, nil
}

func wikiDocProcessBinding(markdown string) (wikiProcessBinding, bool) {
	parsed, _ := collab.ParseWikiMarkdown(markdown, nil)
	bindings := wikiProcessBindings(parsed)
	if len(bindings) == 0 {
		return wikiProcessBinding{}, false
	}
	return bindings[0], true
}

type wikiReplayOutcome struct {
	state       string
	projections []domain.TransitionProjection
}

func wikiReplayProcessManifest(
	ctx context.Context,
	client *ActorClient,
	policy processPublishPolicy,
	ownerSpace string,
	instanceID string,
	manifest domain.SemanticManifest,
	cut domain.BitemporalCut,
) (wikiReplayOutcome, *wikiError) {
	state, err := client.rawState(ctx, ownerSpace)
	if err != nil || state == nil {
		return wikiReplayOutcome{}, internalWikiError()
	}
	ledger := wikiVisibleReplayLedger(policy, state.Ledger)
	ontology := wikiVisibleReplayOntology(policy)
	transitions, initial, dimension := wikiFrozenTransitionsAndInitial(manifest)
	transitions = wikiVisibleReplayTransitions(policy, manifest, transitions)
	events, partOf, werr := wikiReplayEvents(policy, ledger, instanceID)
	if werr != nil {
		return wikiReplayOutcome{}, werr
	}
	instances := []domain.ProcessInstance{{
		ID:     instanceID,
		States: map[string]string{dimension: initial},
	}}
	result, err := domain.ReplayProcess(domain.ProcessReplayInput{
		Manifest:      manifest,
		Ontology:      ontology,
		Ledger:        ledger,
		Cut:           cut,
		Coverage:      wikiReplayCoverage(ledger, ownerSpace),
		Instances:     instances,
		Events:        events,
		Transitions:   transitions,
		PartOf:        partOf,
		PerspectiveID: processReplayPerspective,
		EvalOptions:   domain.EvalOptions{},
	})
	if err != nil {
		return wikiReplayOutcome{}, &wikiError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_INPUT",
			Message: "process replay failed",
		}
	}
	projections := make([]domain.TransitionProjection, 0, len(result.Projections))
	projections = append(projections, result.Projections...)
	finalState := wikiReplayFinalState(initial, instanceID, projections)
	return wikiReplayOutcome{state: finalState, projections: projections}, nil
}

func wikiReplayFinalState(initial, instanceID string, projections []domain.TransitionProjection) string {
	state := initial
	used := make([]bool, len(projections))
	for step := 0; step < len(projections); step++ {
		next := -1
		for i, projection := range projections {
			if used[i] || projection.InstanceID != instanceID || projection.NextStateID == "" ||
				projection.PrevStateID != state {
				continue
			}
			next = i
			break
		}
		if next < 0 {
			break
		}
		used[next] = true
		state = projections[next].NextStateID
	}
	return state
}

func wikiFrozenTransitionsAndInitial(
	manifest domain.SemanticManifest,
) ([]domain.ProcessTransitionSpec, string, string) {
	const dimension = "state"
	declared, declaredInitial := wikiFrozenDeclaredStates(manifest)
	transitions := make([]domain.ProcessTransitionSpec, 0)
	toStates := make(map[string]bool)
	for _, definition := range manifest.ExecutableDefinitions {
		kind := strings.ToLower(strings.TrimSpace(definition.Kind))
		if kind == "state" || strings.HasPrefix(definition.DefinitionID, "state:") {
			continue
		}
		if kind != "transition" && !strings.HasPrefix(definition.DefinitionID, "transition:") {
			continue
		}
		spec, ok := wikiFrozenTransition(definition, dimension)
		if !ok {
			continue
		}
		transitions = append(transitions, spec)
		toStates[spec.ToState] = true
	}
	initial := declaredInitial
	if initial == "" {
		initial = wikiInferredInitialState(transitions, toStates, declared)
	}
	return transitions, initial, dimension
}

func wikiFrozenDeclaredStates(manifest domain.SemanticManifest) ([]string, string) {
	declared := make([]string, 0)
	initial := ""
	for _, definition := range manifest.ExecutableDefinitions {
		kind := strings.ToLower(strings.TrimSpace(definition.Kind))
		if kind != "state" && !strings.HasPrefix(definition.DefinitionID, "state:") {
			continue
		}
		id, marker := wikiFrozenState(definition)
		if id == "" {
			continue
		}
		declared = append(declared, id)
		if marker == "initial" && initial == "" {
			initial = id
		}
	}
	return declared, initial
}

func wikiFrozenTransition(definition domain.ExecutableDefinition, dimension string) (domain.ProcessTransitionSpec, bool) {
	clause := definition.Clause
	if definition.Rule != nil && strings.TrimSpace(definition.Rule.MangleClause) != "" {
		clause = definition.Rule.MangleClause
	}
	args, ok := wikiTransitionClauseArgs(clause)
	if !ok {
		return domain.ProcessTransitionSpec{}, false
	}
	spec := domain.ProcessTransitionSpec{
		ID:        strings.TrimPrefix(definition.DefinitionID, "transition:"),
		Dimension: dimension,
		FromState: args[1],
		ToState:   args[2],
	}
	if len(args) >= 4 {
		spec.EventKind = args[3]
	}
	if len(args) >= 5 {
		spec.GuardRuleID = args[4]
	}
	if len(args) >= 6 && args[5] != "" {
		spec.MatchClause = "#match:" + args[5]
	}
	return spec, true
}

func wikiInferredInitialState(
	transitions []domain.ProcessTransitionSpec,
	toStates map[string]bool,
	declared []string,
) string {
	for _, transition := range transitions {
		if !toStates[transition.FromState] {
			return transition.FromState
		}
	}
	if len(transitions) > 0 {
		return transitions[0].FromState
	}
	if len(declared) > 0 {
		return declared[0]
	}
	return ""
}

func wikiFrozenState(definition domain.ExecutableDefinition) (string, string) {
	clause := strings.TrimSpace(definition.Clause)
	if clause != "" {
		trimmed := strings.TrimSuffix(strings.TrimSpace(clause), ".")
		if strings.HasPrefix(trimmed, "state(") && strings.HasSuffix(trimmed, ")") {
			inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "state("), ")")
			if fields, ok := wikiClauseFields(inner); ok && len(fields) >= 1 && fields[0] != "" {
				marker := ""
				if len(fields) >= 2 {
					marker = fields[1]
				}
				return fields[0], marker
			}
		}
	}
	return strings.TrimPrefix(definition.DefinitionID, "state:"), ""
}

func wikiTransitionClauseArgs(clause string) ([]string, bool) {
	trimmed := strings.TrimSpace(clause)
	trimmed = strings.TrimSuffix(trimmed, ".")
	trimmed = strings.TrimSpace(trimmed)
	if !strings.HasPrefix(trimmed, "transition(") || !strings.HasSuffix(trimmed, ")") {
		return nil, false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "transition("), ")")
	out, ok := wikiClauseFields(inner)
	if !ok || len(out) < 3 {
		return nil, false
	}
	return out, true
}

func wikiClauseFields(inner string) ([]string, bool) {
	fields := make([]string, 0, 6)
	var current strings.Builder
	quoted := false
	escaped := false
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if quoted {
			current.WriteByte(ch)
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				quoted = false
			}
			continue
		}
		switch ch {
		case '"':
			quoted = true
			current.WriteByte(ch)
		case ',':
			fields = append(fields, wikiClauseFieldValue(current.String()))
			current.Reset()
		default:
			current.WriteByte(ch)
		}
	}
	if quoted {
		return nil, false
	}
	fields = append(fields, wikiClauseFieldValue(current.String()))
	return fields, true
}

func wikiClauseFieldValue(raw string) string {
	token := strings.TrimSpace(raw)
	if unquoted, err := strconv.Unquote(token); err == nil {
		return unquoted
	}
	return token
}

func wikiReplayEvents(
	policy processPublishPolicy,
	ledger domain.SpaceLedger,
	instanceID string,
) ([]domain.ProcessEvent, domain.PartOfView, *wikiError) {
	edges := make([]domain.PartOfEdge, 0)
	eventParents := make(map[string]map[string]bool)
	eventTypes := make(map[string][]string)
	for id, claim := range ledger.Claims {
		if claim.Polarity != domain.PolarityPositive || !domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		switch claim.Predicate {
		case "part_of":
			if len(claim.ArgMentionIDs) != 2 {
				continue
			}
			child, parent := claim.ArgMentionIDs[0], claim.ArgMentionIDs[1]
			if !policy.CanReadEntity(child) || !policy.CanReadEntity(parent) {
				continue
			}
			edges = append(edges, domain.PartOfEdge{
				ID:            id,
				PerspectiveID: processReplayPerspective,
				ChildID:       child,
				ParentID:      parent,
				Basis:         "part_of",
			})
			if eventParents[child] == nil {
				eventParents[child] = make(map[string]bool)
			}
			eventParents[child][parent] = true
		case "instance_of":
			if len(claim.ArgMentionIDs) != 2 {
				continue
			}
			if !policy.CanReadEntity(claim.ArgMentionIDs[0]) || !policy.CanReadEntity(claim.ArgMentionIDs[1]) {
				continue
			}
			eventTypes[claim.ArgMentionIDs[0]] = append(eventTypes[claim.ArgMentionIDs[0]], claim.ArgMentionIDs[1])
		}
	}
	partOf, err := domain.BuildPartOfView(edges)
	if err != nil {
		return nil, domain.PartOfView{}, &wikiError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_INPUT",
			Message: "invalid part_of graph",
		}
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
		kinds := wikiUniqueSorted(eventTypes[eventID])
		if len(kinds) == 0 {
			kinds = []string{"event"}
		}
		events = append(events, domain.ProcessEvent{ID: eventID, Kind: kinds[0]})
	}
	return events, partOf, nil
}

func wikiReplayCoverage(ledger domain.SpaceLedger, ownerSpace string) domain.CoverageProof {
	maxSeq := uint64(0)
	for _, claim := range ledger.Claims {
		if claim.Seq > maxSeq {
			maxSeq = claim.Seq
		}
	}
	for _, obs := range ledger.Observations {
		if obs.Seq > maxSeq {
			maxSeq = obs.Seq
		}
	}
	watermarks := map[string]uint64{ownerSpace: maxSeq}
	required := map[string]uint64{ownerSpace: maxSeq}
	return domain.CoverageProof{
		WindowClosed:        true,
		SourceWatermarks:    watermarks,
		RequiredWatermarks:  required,
		PermissionsComplete: true,
		NotTruncated:        true,
	}
}

type wikiGuardInfo struct {
	version uint64
	rule    *domain.RuleDef
}

func wikiCollectManifestGuards(manifest domain.SemanticManifest) map[string]wikiGuardInfo {
	out := make(map[string]wikiGuardInfo)
	for _, definition := range manifest.ExecutableDefinitions {
		if strings.ToLower(strings.TrimSpace(definition.Kind)) != "guard" {
			continue
		}
		version := definition.Version
		if pinned, ok := manifest.RuleVersions[definition.DefinitionID]; ok {
			version = pinned
		}
		var rule *domain.RuleDef
		if definition.Rule != nil {
			copied := *definition.Rule
			rule = &copied
		}
		out[definition.DefinitionID] = wikiGuardInfo{version: version, rule: rule}
	}
	return out
}

func wikiGuardChangeVisible(policy processPublishPolicy, name string, infos ...wikiGuardInfo) bool {
	sawRule := false
	for _, info := range infos {
		if info.rule == nil {
			continue
		}
		sawRule = true
		if !wikiRuleReadable(policy.cat, policy.principal, *info.rule) {
			return false
		}
	}
	if !sawRule {
		return policy.CanReadRule(name)
	}
	return true
}

func wikiChangedGuards(
	policy processPublishPolicy,
	oldManifest, newManifest domain.SemanticManifest,
) []processChangedGuard {
	oldGuards := wikiCollectManifestGuards(oldManifest)
	newGuards := wikiCollectManifestGuards(newManifest)
	nameSet := make(map[string]bool)
	for id := range oldGuards {
		nameSet[id] = true
	}
	for id := range newGuards {
		nameSet[id] = true
	}
	changes := make([]processChangedGuard, 0)
	for _, name := range wikiSortedSet(nameSet) {
		oldInfo, oldOK := oldGuards[name]
		newInfo, newOK := newGuards[name]
		oldVersion, newVersion := uint64(0), uint64(0)
		if oldOK {
			oldVersion = oldInfo.version
		}
		if newOK {
			newVersion = newInfo.version
		}
		if oldVersion == newVersion {
			continue
		}
		if !wikiGuardChangeVisible(policy, name, oldInfo, newInfo) {
			continue
		}
		changes = append(changes, processChangedGuard{ID: name, OldVersion: oldVersion, NewVersion: newVersion})
	}
	return changes
}

func wikiChangedRoles(
	policy processPublishPolicy,
	oldManifest, newManifest domain.SemanticManifest,
) []processChangedRole {
	collect := func(manifest domain.SemanticManifest) map[string]domain.RoleSpec {
		out := make(map[string]domain.RoleSpec, len(manifest.RoleSpecs))
		for _, spec := range manifest.RoleSpecs {
			out[spec.Name] = spec
		}
		return out
	}
	oldRoles, newRoles := collect(oldManifest), collect(newManifest)
	nameSet := make(map[string]bool)
	for name := range oldRoles {
		nameSet[name] = true
	}
	for name := range newRoles {
		nameSet[name] = true
	}
	names := wikiSortedSet(nameSet)
	changes := make([]processChangedRole, 0)
	for _, name := range names {
		oldSpec, oldOK := oldRoles[name]
		newSpec, newOK := newRoles[name]
		oldType, newType := "", ""
		if oldOK {
			oldType = wikiPrimaryRoleTarget(oldSpec)
		}
		if newOK {
			newType = wikiPrimaryRoleTarget(newSpec)
		}
		if oldType == newType {
			continue
		}
		if oldType != "" && !policy.CanReadEntity(oldType) {
			continue
		}
		if newType != "" && !policy.CanReadEntity(newType) {
			continue
		}
		changes = append(changes, processChangedRole{Name: name, OldTypeID: oldType, NewTypeID: newType})
	}
	return changes
}

func wikiChangedTransitions(
	policy processPublishPolicy,
	oldManifest, newManifest domain.SemanticManifest,
) []processChangedTransition {
	collect := func(manifest domain.SemanticManifest) map[string]domain.ProcessTransitionSpec {
		transitions, _, _ := wikiFrozenTransitionsAndInitial(manifest)
		visible := wikiVisibleReplayTransitions(policy, manifest, transitions)
		out := make(map[string]domain.ProcessTransitionSpec, len(visible))
		for _, spec := range visible {
			out[spec.ID] = spec
		}
		return out
	}
	oldTransitions, newTransitions := collect(oldManifest), collect(newManifest)
	idSet := make(map[string]bool)
	for id := range oldTransitions {
		idSet[id] = true
	}
	for id := range newTransitions {
		idSet[id] = true
	}
	changes := make([]processChangedTransition, 0)
	for _, id := range wikiSortedSet(idSet) {
		oldSpec, oldOK := oldTransitions[id]
		newSpec, newOK := newTransitions[id]
		switch {
		case oldOK && !newOK:
			changes = append(changes, processChangedTransition{
				OldID: id, Change: "removed",
				OldFrom: oldSpec.FromState, OldTo: oldSpec.ToState,
				OldEvent: oldSpec.EventKind, OldGuard: oldSpec.GuardRuleID, OldMatch: oldSpec.MatchClause,
			})
		case !oldOK && newOK:
			changes = append(changes, processChangedTransition{
				ID: id, Change: "added",
				NewFrom: newSpec.FromState, NewTo: newSpec.ToState,
				NewEvent: newSpec.EventKind, NewGuard: newSpec.GuardRuleID, NewMatch: newSpec.MatchClause,
			})
		case oldOK && newOK && !wikiSameTransitionSpec(oldSpec, newSpec):
			changes = append(changes, processChangedTransition{
				ID: id, Change: "modified",
				OldFrom: oldSpec.FromState, OldTo: oldSpec.ToState,
				OldEvent: oldSpec.EventKind, OldGuard: oldSpec.GuardRuleID, OldMatch: oldSpec.MatchClause,
				NewFrom: newSpec.FromState, NewTo: newSpec.ToState,
				NewEvent: newSpec.EventKind, NewGuard: newSpec.GuardRuleID, NewMatch: newSpec.MatchClause,
			})
		}
	}
	return changes
}

func wikiSameTransitionSpec(a, b domain.ProcessTransitionSpec) bool {
	return a.FromState == b.FromState &&
		a.ToState == b.ToState &&
		a.EventKind == b.EventKind &&
		a.GuardRuleID == b.GuardRuleID &&
		a.MatchClause == b.MatchClause &&
		a.Comparison == b.Comparison &&
		a.Dimension == b.Dimension
}

func wikiPrimaryRoleTarget(spec domain.RoleSpec) string {
	if target := strings.TrimSpace(spec.TargetType); target != "" {
		return target
	}
	targets := spec.AllowedTargetTypes()
	if len(targets) == 0 {
		return ""
	}
	return targets[0]
}

func wikiReplaySide(
	policy processPublishPolicy,
	instanceID string,
	manifest domain.SemanticManifest,
	outcome wikiReplayOutcome,
) *processReplaySide {
	if manifest.ProcessDefID != "" && !policy.CanReadEntity(manifest.ProcessDefID) {
		return &processReplaySide{Projections: []domain.TransitionProjection{}}
	}
	transitions, initial, _ := wikiFrozenTransitionsAndInitial(manifest)
	transitions = wikiVisibleReplayTransitions(policy, manifest, transitions)
	specs := make(map[string]domain.ProcessTransitionSpec, len(transitions))
	for _, transition := range transitions {
		specs[transition.ID] = transition
	}
	projections := make([]domain.TransitionProjection, 0, len(outcome.projections))
	for _, projection := range outcome.projections {
		if projection.InstanceID != "" && !policy.CanReadEntity(projection.InstanceID) {
			continue
		}
		if projection.EventID != "" && !policy.CanReadEntity(projection.EventID) {
			continue
		}
		if projection.ProcessDefID != "" && !policy.CanReadEntity(projection.ProcessDefID) {
			continue
		}
		if spec, ok := specs[projection.RuleID]; ok {
			if spec.GuardRuleID != "" && !policy.CanReadRule(spec.GuardRuleID) {
				continue
			}
			if !wikiReplayMatchVisible(policy, manifest, spec.MatchClause) {
				continue
			}
		}
		projection.SupportingClaimIDs = wikiVisibleSupportingClaims(policy, projection.SupportingClaimIDs)
		projections = append(projections, projection)
	}
	return &processReplaySide{
		ProcessDefVersion: manifest.Version,
		State:             wikiReplayFinalState(initial, instanceID, projections),
		Projections:       projections,
	}
}

func wikiVisibleReplayLedger(policy processPublishPolicy, ledger domain.SpaceLedger) domain.SpaceLedger {
	out := domain.NewSpaceLedger()
	for id, observation := range ledger.Observations {
		if policy.CanReadObservation(id) {
			out.Observations[id] = observation
		}
	}
	for id, claim := range ledger.Claims {
		if policy.CanReadClaim(id) {
			out.Claims[id] = claim
		}
	}
	wikiVisibleReplayMentions(policy, ledger, &out)
	wikiVisibleReplayLinks(policy, ledger, &out)
	wikiVisibleReplayTombstones(ledger, &out)
	return out
}

func wikiVisibleReplayMentions(policy processPublishPolicy, ledger domain.SpaceLedger, out *domain.SpaceLedger) {
	for id, mention := range ledger.Mentions {
		if !policy.CanReadEntity(id) {
			continue
		}
		if mention.ObsID != "" {
			if _, ok := out.Observations[mention.ObsID]; !ok {
				continue
			}
		}
		out.Mentions[id] = mention
	}
}

func wikiVisibleReplayLinks(policy processPublishPolicy, ledger domain.SpaceLedger, out *domain.SpaceLedger) {
	for id, link := range ledger.MentionLinks {
		if _, ok := out.Observations[link.ObsID]; !ok {
			continue
		}
		if !policy.CanReadEntity(link.LeftMentionID) || !policy.CanReadEntity(link.RightMentionID) {
			continue
		}
		if _, tracked := policy.cat.PeerLinks[id]; tracked && !policy.CanSeeActiveLink(id) {
			continue
		}
		out.MentionLinks[id] = link
	}
}

func wikiVisibleReplayTombstones(ledger domain.SpaceLedger, out *domain.SpaceLedger) {
	for id, tombstone := range ledger.Tombstones {
		if wikiTombstoneTargetVisible(tombstone, ledger, out) {
			out.Tombstones[id] = tombstone
		}
	}
}

func wikiTombstoneTargetVisible(tombstone domain.Tombstone, ledger domain.SpaceLedger, out *domain.SpaceLedger) bool {
	switch tombstone.TargetKind {
	case domain.TargetObservation:
		_, ok := out.Observations[tombstone.TargetID]
		return ok
	case domain.TargetClaim:
		_, ok := out.Claims[tombstone.TargetID]
		return ok
	case domain.TargetMentionLink:
		_, ok := out.MentionLinks[tombstone.TargetID]
		return ok
	case domain.TargetTombstone:
		_, ok := ledger.Tombstones[tombstone.TargetID]
		return ok
	default:
		return false
	}
}

func wikiVisibleReplayOntology(policy processPublishPolicy) domain.EffectiveOntology {
	out := domain.EffectiveOntology{
		Terms:      make(map[string]domain.TermDef, len(policy.effective.Terms)),
		Rules:      make(map[string]domain.RuleDef, len(policy.effective.Rules)),
		Principles: make(map[string]domain.PrincipleCard, len(policy.effective.Principles)),
	}
	for name, term := range policy.effective.Terms {
		if wikiTermReadable(policy.cat, policy.principal, term) {
			out.Terms[name] = term
		}
	}
	for id, rule := range policy.effective.Rules {
		if wikiRuleReadable(policy.cat, policy.principal, rule) {
			out.Rules[id] = rule
		}
	}
	for id, principle := range policy.effective.Principles {
		out.Principles[id] = principle
	}
	return out
}

func wikiTermReadable(cat domain.CatalogState, principal protocol.CallerPrincipal, term domain.TermDef) bool {
	space := strings.TrimSpace(term.OriginSpace)
	if space == "" || strings.TrimSpace(string(term.Visibility)) == "" {
		return true
	}
	readable, err := domain.CanCallerReadObject(cat, principal, space, space, term.Visibility)
	return err == nil && readable
}

func wikiVisibleReplayTransitions(
	policy processPublishPolicy,
	manifest domain.SemanticManifest,
	transitions []domain.ProcessTransitionSpec,
) []domain.ProcessTransitionSpec {
	out := make([]domain.ProcessTransitionSpec, 0, len(transitions))
	for _, transition := range transitions {
		if transition.GuardRuleID != "" && !policy.CanReadRule(transition.GuardRuleID) {
			continue
		}
		if strings.HasPrefix(transition.EventKind, "type:") && !policy.CanReadEntity(transition.EventKind) {
			continue
		}
		if !wikiReplayMatchVisible(policy, manifest, transition.MatchClause) {
			continue
		}
		out = append(out, transition)
	}
	return out
}

func wikiReplayMatchVisible(
	policy processPublishPolicy,
	manifest domain.SemanticManifest,
	matchClause string,
) bool {
	trimmed := strings.TrimSpace(matchClause)
	if trimmed == "" {
		return true
	}
	const prefix = "#match:"
	if !strings.HasPrefix(trimmed, prefix) {
		return true
	}
	roles := make(map[string]domain.RoleSpec, len(manifest.RoleSpecs))
	for _, spec := range manifest.RoleSpecs {
		roles[spec.Name] = spec
	}
	for _, part := range strings.Split(strings.TrimPrefix(trimmed, prefix), ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		spec, ok := roles[name]
		if !ok {
			continue
		}
		if target := wikiPrimaryRoleTarget(spec); target != "" && !policy.CanReadEntity(target) {
			return false
		}
	}
	return true
}

func wikiVisibleSupportingClaims(policy processPublishPolicy, claims []string) []string {
	if len(claims) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(claims))
	out := make([]string, 0, len(claims))
	for _, claimID := range claims {
		if !policy.CanReadClaim(claimID) || seen[claimID] {
			continue
		}
		seen[claimID] = true
		out = append(out, claimID)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}
