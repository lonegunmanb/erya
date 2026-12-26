package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type wikiError struct {
	Status  int
	Code    string
	Message string
	Details any
}

func internalWikiError() *wikiError {
	return &wikiError{Status: http.StatusInternalServerError, Code: "INTERNAL_ERROR", Message: "internal server error"}
}

func wikiPermissionError() *wikiError {
	return &wikiError{Status: http.StatusForbidden, Code: "PERMISSION_DENIED", Message: "permission denied"}
}

func wikiValidationError(diags []collab.ValidationError) *wikiError {
	return &wikiError{
		Status:  http.StatusBadRequest,
		Code:    ErrCodeInvalidWikiSyntax,
		Message: "invalid wiki syntax",
		Details: WikiValidationDetails{Errors: diags},
	}
}

func wikiPokaYokeError(result collab.PokaYokeResult) *wikiError {
	publishable := result.Publishable
	return &wikiError{
		Status:  http.StatusBadRequest,
		Code:    ErrCodeInvalidWikiSyntax,
		Message: "invalid wiki syntax",
		Details: processPublishValidationDetails{
			Publishable:  &publishable,
			Diagnostics:  result.Diagnostics,
			StateMachine: result.StateMachine,
		},
	}
}

func writeWikiFailure(w http.ResponseWriter, err *wikiError) {
	if err == nil {
		return
	}
	if err.Status >= http.StatusInternalServerError || err.Status == 0 {
		writeInternalError(w)
		return
	}
	if err.Details != nil {
		WriteErrorWithDetails(w, err.Status, err.Code, err.Message, err.Details)
		return
	}
	WriteError(w, err.Status, err.Code, err.Message)
}

func wikiCommandError(code string) *wikiError {
	status := statusForErrorCode(code)
	if status == http.StatusInternalServerError || code == "" {
		return internalWikiError()
	}
	if status == http.StatusForbidden {
		return &wikiError{Status: status, Code: code, Message: "permission denied"}
	}
	return &wikiError{Status: status, Code: code, Message: "wiki command rejected"}
}

type wikiRevokeOp struct {
	LinkID          string
	SourceSpacePath string
	Reason          string
}

type wikiProposeOp struct {
	Req *domain.ProposePeerLinkReq
}

type wikiPlan struct {
	EntityID           string
	OwnerSpacePath     string
	BaseVersion        uint64
	TargetVersion      uint64
	BackfilledMarkdown string
	Primitives         []collab.ParsedPrimitive
	Mutation           domain.WriteMutation
	Revokes            []wikiRevokeOp
	Proposes           []wikiProposeOp
	PendingAdds        []collab.PendingLedgerAddSpec
	Layers             []domain.OntologyLayer
	Manifest           *domain.SemanticManifest
	ManifestTypeRefs   []string
	ObjectKind         domain.ObjectKind
	PokaYoke           collab.PokaYokeResult
	EffectiveOntology  domain.EffectiveOntology
}

var wikiSystemPrincipal = protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:wiki"}

// wikiStoresByClient lets publish preflight resolve Wiki documents (for example
// an event's owning process instance binding) without changing the existing
// buildWikiPlan call signature in handlers_wiki.go.
var wikiStoresByClient sync.Map

func registerWikiStoreForClient(client *ActorClient, store collab.Store) {
	if client != nil && store != nil {
		wikiStoresByClient.Store(client, store)
	}
}

func unregisterWikiStoreForClient(client *ActorClient) {
	if client != nil {
		wikiStoresByClient.Delete(client)
	}
}

func wikiStoreForClient(client *ActorClient) collab.Store {
	if client == nil {
		return nil
	}
	if value, ok := wikiStoresByClient.Load(client); ok {
		return value.(collab.Store)
	}
	return nil
}

type wikiStagedManifest struct {
	manifest  domain.SemanticManifest
	committed bool
}

// wikiManifestCommitStore defers immutable SemanticManifest registration until
// the Wiki document commit has succeeded, so a failed store write cannot leave
// an orphan manifest addressable in the catalog.
type wikiManifestCommitStore struct {
	collab.Store
	client    *ActorClient
	spawnSaga *SpawnSagaCoordinator
	mu        sync.Mutex
	staged    map[string]wikiStagedManifest
}

func attachSpawnSaga(store collab.Store, saga *SpawnSagaCoordinator) {
	if stager, ok := store.(*wikiManifestCommitStore); ok {
		stager.spawnSaga = saga
	}
}

func newWikiManifestCommitStore(store collab.Store, client *ActorClient) collab.Store {
	if store == nil {
		return nil
	}
	return &wikiManifestCommitStore{
		Store:  store,
		client: client,
		staged: make(map[string]wikiStagedManifest),
	}
}

func wikiManifestStageKey(entityID string, version uint64) string {
	return fmt.Sprintf("%s@%d", entityID, version)
}

func (s *wikiManifestCommitStore) stage(plan *wikiPlan) {
	if s == nil || plan == nil || plan.ObjectKind != domain.ObjectKindProcessDefinition || plan.Manifest == nil {
		return
	}
	s.mu.Lock()
	s.staged[wikiManifestStageKey(plan.EntityID, plan.TargetVersion)] = wikiStagedManifest{
		manifest: plan.Manifest.Clone(),
	}
	s.mu.Unlock()
}

func (s *wikiManifestCommitStore) discard(entityID string, version uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.staged, wikiManifestStageKey(entityID, version))
	s.mu.Unlock()
}

func (s *wikiManifestCommitStore) markCommitted(entityID string, version uint64) *domain.SemanticManifest {
	if s == nil {
		return nil
	}
	key := wikiManifestStageKey(entityID, version)
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.staged[key]
	if !ok {
		return nil
	}
	entry.committed = true
	s.staged[key] = entry
	copied := entry.manifest.Clone()
	return &copied
}

func (s *wikiManifestCommitStore) complete(entityID string, version uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.staged, wikiManifestStageKey(entityID, version))
	s.mu.Unlock()
}

func (s *wikiManifestCommitStore) finalizeCommitted(ctx context.Context, entityID string, version uint64) error {
	if s == nil || s.client == nil {
		return nil
	}
	key := wikiManifestStageKey(entityID, version)
	s.mu.Lock()
	entry, ok := s.staged[key]
	shouldFinalize := ok && entry.committed
	if shouldFinalize {
		entry.committed = false
		s.staged[key] = entry
	}
	s.mu.Unlock()
	if !shouldFinalize {
		return nil
	}
	if err := wikiRegisterProcessManifest(ctx, s.client, entry.manifest); err != nil {
		// Keep the committed entry staged so a later read or publish can retry
		// finalization after a transient catalog failure.
		s.mu.Lock()
		entry.committed = true
		s.staged[key] = entry
		s.mu.Unlock()
		return err
	}
	s.complete(entityID, version)
	return nil
}

func (s *wikiManifestCommitStore) PutWikiDocument(ctx context.Context, base uint64, doc collab.WikiDocument) (collab.WikiDocument, error) {
	stored, err := s.Store.PutWikiDocument(ctx, base, doc)
	if err != nil {
		s.discard(doc.EntityID, doc.Version)
		return collab.WikiDocument{}, err
	}
	if s.markCommitted(doc.EntityID, doc.Version) != nil {
		if finalizeErr := s.finalizeCommitted(ctx, doc.EntityID, doc.Version); finalizeErr != nil {
			return collab.WikiDocument{}, finalizeErr
		}
	}
	if s.spawnSaga != nil {
		_, _ = s.spawnSaga.EvaluateAndSpawnForEvent(ctx, doc.AuthorPrincipal, doc.EntityID)
	}
	return stored, nil
}

func (s *wikiManifestCommitStore) CommitProposalApproval(
	ctx context.Context,
	lease collab.ProposalApprovalLease,
	doc collab.WikiDocument,
	reviewer protocol.CallerPrincipal,
	comment string,
) (collab.WikiDocument, collab.WikiProposal, error) {
	stored, proposal, err := s.Store.CommitProposalApproval(ctx, lease, doc, reviewer, comment)
	if err != nil {
		s.discard(doc.EntityID, doc.Version)
		return collab.WikiDocument{}, collab.WikiProposal{}, err
	}
	if s.markCommitted(doc.EntityID, doc.Version) != nil {
		if finalizeErr := s.finalizeCommitted(ctx, doc.EntityID, doc.Version); finalizeErr != nil {
			return collab.WikiDocument{}, collab.WikiProposal{}, finalizeErr
		}
	}
	if s.spawnSaga != nil {
		_, _ = s.spawnSaga.EvaluateAndSpawnForEvent(ctx, doc.AuthorPrincipal, doc.EntityID)
	}
	return stored, proposal, nil
}

func (s *wikiManifestCommitStore) GetWikiDocument(ctx context.Context, entityID string, version uint64) (collab.WikiDocument, error) {
	doc, err := s.Store.GetWikiDocument(ctx, entityID, version)
	if err != nil {
		return doc, err
	}
	if version == 0 {
		_ = s.finalizeCommitted(ctx, entityID, doc.Version)
	}
	return doc, nil
}

func stageWikiManifest(store collab.Store, plan *wikiPlan) {
	if stager, ok := store.(*wikiManifestCommitStore); ok {
		stager.stage(plan)
	}
}

func discardWikiManifest(store collab.Store, plan *wikiPlan) {
	if stager, ok := store.(*wikiManifestCommitStore); ok && plan != nil {
		stager.discard(plan.EntityID, plan.TargetVersion)
	}
}

//nolint:funlen,gocognit // Preflight validates every wiki primitive form in one ordered pass.
func buildWikiPlan(
	ctx context.Context,
	client *ActorClient,
	snap *catalog.GetCatalogResp,
	meta domain.EntityMeta,
	acting protocol.CallerPrincipal,
	markdown string,
	retracts []collab.RetractLinkSpec,
	baseVersion uint64,
	baseDoc *collab.WikiDocument,
) (*wikiPlan, *wikiError) {
	cat := snap.Catalog
	entityID := meta.EntityID
	ownerSpace := meta.OwnerSpacePath
	targetVersion := baseVersion + 1

	layers, err := client.CollectImportedOntologies(ctx, cat, wikiSystemPrincipal, ownerSpace)
	if err != nil {
		return nil, internalWikiError()
	}
	terms := map[string]domain.TermDef{}
	for _, layer := range layers {
		for name, term := range layer.Terms {
			if _, exists := terms[name]; !exists {
				terms[name] = term
			}
		}
	}
	ownerState, err := client.rawState(ctx, ownerSpace)
	if err != nil || ownerState == nil {
		return nil, internalWikiError()
	}
	ownerLedger := ownerState.Ledger

	markdownArity := func(predicate string) (int, bool) {
		if predicate == domain.RolePredicate {
			return domain.RoleArity, true
		}
		term, ok := terms[predicate]
		if !ok || term.Kind != domain.TermPredicate {
			return 0, false
		}
		return len(term.Roles), true
	}
	parsed, parseDiags := collab.ParseWikiMarkdown(markdown, markdownArity)
	diags := make([]collab.ValidationError, 0, len(parseDiags))
	for _, d := range parseDiags {
		diags = append(diags, normalizeWikiDiag(d))
	}
	if len(diags) > 0 {
		return nil, wikiValidationError(diags)
	}

	var baseParsed []collab.ParsedPrimitive
	if baseDoc != nil && strings.TrimSpace(baseDoc.ContentMarkdown) != "" {
		baseParsed, _ = collab.ParseWikiMarkdown(baseDoc.ContentMarkdown, markdownArity)
	}
	baseByClaim := make(map[string]collab.ParsedPrimitive)
	baseByLink := make(map[string]collab.ParsedPrimitive)
	for _, p := range baseParsed {
		if p.ClaimID != "" {
			baseByClaim[p.ClaimID] = p
		}
		if p.LinkID != "" {
			baseByLink[p.LinkID] = p
		}
	}

	requestClaims := make(map[string]struct{})
	requestLinks := make(map[string]struct{})
	for _, p := range parsed {
		if p.ClaimID != "" {
			requestClaims[p.ClaimID] = struct{}{}
		}
		if p.LinkID != "" {
			requestLinks[p.LinkID] = struct{}{}
		}
	}

	effectiveOntology, werr := wikiCollectEffectiveOntology(ctx, client, cat, ownerSpace)
	if werr != nil {
		return nil, werr
	}
	plan := &wikiPlan{
		EntityID:          entityID,
		OwnerSpacePath:    ownerSpace,
		BaseVersion:       baseVersion,
		TargetVersion:     targetVersion,
		Layers:            layers,
		Primitives:        make([]collab.ParsedPrimitive, len(parsed)),
		PendingAdds:       make([]collab.PendingLedgerAddSpec, 0),
		ObjectKind:        wikiObjectKind(meta),
		EffectiveOntology: effectiveOntology,
	}
	copy(plan.Primitives, parsed)
	selfKind := wikiEntityKindForMeta(meta)

	resolveGuard := wikiGuardResolver(plan.EffectiveOntology)
	pokaYoke := collab.AnalyzeWikiMarkdown(markdown, collab.PokaYokeOptions{ResolveGuard: resolveGuard})
	plan.PokaYoke = pokaYoke
	if wikiObjectKindRequiresPokaYoke(plan.ObjectKind) && !pokaYoke.Publishable {
		redactionPolicy := processPublishPolicyForOntology(cat, acting, plan.EffectiveOntology)
		redacted := collab.AnalyzeWikiMarkdown(markdown, collab.PokaYokeOptions{
			ResolveGuard: resolveGuard,
			Redaction:    &collab.RedactionContext{EntityID: entityID, Policy: redactionPolicy},
		})
		return nil, wikiPokaYokeError(redacted)
	}
	bindings := wikiProcessBindings(parsed)
	if bindingDiags := wikiValidateProcessBindings(ctx, client, cat, acting, parsed); len(bindingDiags) > 0 {
		return nil, wikiValidationError(bindingDiags)
	}
	roleMaxCardinality := make(map[wikiRoleProjectionKey]int)
	if werr := wikiPrepareProcessManifest(ctx, client, cat, meta, plan, parsed, ownerLedger); werr != nil {
		return nil, werr
	}

	fallbackObsID := fmt.Sprintf("obs-wiki-%s-v%d", entityID, targetVersion)
	needFallbackObs := false

	addDiag := func(p collab.ParsedPrimitive, code, message string) {
		line, col := p.Line, p.Col
		if line < 1 {
			line = 1
		}
		if col < 1 {
			col = 1
		}
		diags = append(diags, collab.ValidationError{Line: line, Col: col, Code: code, Message: message})
	}

	validateBinding := func(p collab.ParsedPrimitive) bool {
		if p.ClaimID != "" {
			base, ok := baseByClaim[p.ClaimID]
			if !ok {
				addDiag(p, "UNKNOWN_BINDING", "claim binding is not present in the base document")
				return false
			}
			if !sameBindingShape(base, p) {
				addDiag(p, "MISMATCHED_BINDING", "claim binding does not match the base primitive")
				return false
			}
			if code, message := wikiValidateBoundClaim(p, entityID, ownerLedger, terms); code != "" {
				addDiag(p, code, message)
				return false
			}
		}
		if base, ok := baseByClaim[p.ClaimID]; ok && base.Kind == collab.PrimitiveRelation &&
			base.LinkID != "" && p.LinkID != base.LinkID {
			addDiag(p, "MISSING_LINK_BINDING", "relation claim binding requires its original catalog link anchor")
			return false
		}
		if p.LinkID != "" {
			base, ok := baseByLink[p.LinkID]
			if !ok {
				addDiag(p, "UNKNOWN_BINDING", "link binding is not present in the base document")
				return false
			}
			if !sameBindingShape(base, p) {
				addDiag(p, "MISMATCHED_BINDING", "link binding does not match the base primitive")
				return false
			}
			if p.Kind != collab.PrimitiveRelation || p.ClaimID == "" {
				addDiag(p, "MISMATCHED_LINK", "link binding must be paired with its claim binding")
				return false
			}
			link, exists := cat.PeerLinks[p.LinkID]
			if !exists {
				addDiag(p, "UNKNOWN_LINK", "link binding is not present in the catalog")
				return false
			}
			if link.Predicate != p.Predicate {
				addDiag(p, "MISMATCHED_LINK", "link predicate does not match the catalog link")
				return false
			}
			if link.EvidenceClaimID != p.ClaimID || link.EvidenceOriginSpace != ownerSpace {
				addDiag(p, "MISMATCHED_LINK", "link evidence does not match the bound claim")
				return false
			}
			if p.Direction == collab.DirectionIncoming {
				if link.SourceEntityID != p.EntityID || link.TargetEntityID != entityID {
					addDiag(p, "MISMATCHED_LINK", "link endpoints do not match the incoming relation")
					return false
				}
			} else if link.SourceEntityID != entityID || link.TargetEntityID != p.EntityID {
				addDiag(p, "MISMATCHED_LINK", "link endpoints do not match the outgoing relation")
				return false
			}
		}
		return true
	}

	for i, p := range parsed {
		switch p.Kind {
		case collab.PrimitiveEntity, collab.PrimitiveObservation:
			continue
		case collab.PrimitiveRelation:
			if !validateBinding(p) {
				continue
			}
			term, ok := terms[p.Predicate]
			if !ok || term.Kind != domain.TermPredicate || term.Lifecycle != domain.LifecycleActive {
				addDiag(p, "UNKNOWN_PREDICATE", "relation predicate is not active in the ontology")
				continue
			}
			if len(term.Roles) != 2 {
				addDiag(p, "ARITY_MISMATCH", "relation predicate must have two roles")
				continue
			}
			targetMeta, targetOK := wikiLiveMeta(cat, p.EntityID)
			if !targetOK || !wikiCanReadEntity(cat, acting, p.EntityID) {
				addDiag(p, "UNKNOWN_TARGET", "relation target entity is not readable")
				continue
			}
			targetKind := wikiEntityKindForMeta(targetMeta)
			sourceKind, destKind := selfKind, targetKind
			if p.Direction == collab.DirectionIncoming {
				sourceKind, destKind = targetKind, selfKind
			}
			if wikiRoleIsScalar(term.Roles[0].EntityKind) || wikiRoleIsScalar(term.Roles[1].EntityKind) ||
				term.Roles[0].EntityKind != sourceKind || term.Roles[1].EntityKind != destKind {
				addDiag(p, "ROLE_MISMATCH", "relation roles must be entity roles matching the entity kinds")
				continue
			}
			if errMsg := wikiCheckObservation(ownerLedger, p.ObservationID, acting); errMsg != "" {
				addDiag(p, "INVALID_OBSERVATION", errMsg)
				continue
			}

			isNew := p.ClaimID == ""
			claimID, linkID := p.ClaimID, p.LinkID
			obsID := p.ObservationID
			if isNew {
				claimID = fmt.Sprintf("clm-wiki-%s-v%d-%d", entityID, targetVersion, i)
				if !p.Negative && targetMeta.OwnerSpacePath != ownerSpace {
					linkID = fmt.Sprintf("lnk-wiki-%s-v%d-%d", entityID, targetVersion, i)
					sourceSpace, sourceEntity, targetSpace, targetEntity := ownerSpace, entityID, targetMeta.OwnerSpacePath, p.EntityID
					if p.Direction == collab.DirectionIncoming {
						sourceSpace, sourceEntity, targetSpace, targetEntity = targetMeta.OwnerSpacePath, p.EntityID, ownerSpace, entityID
					}
					perm, permErr := domain.EffectivePermissions(cat, acting, sourceSpace)
					if permErr != nil || (!perm.Has(domain.PermWrite) && !perm.Has(domain.PermGovern)) {
						return nil, wikiPermissionError()
					}
					req := &domain.ProposePeerLinkReq{
						LinkID:              linkID,
						SourceSpacePath:     sourceSpace,
						SourceEntityID:      sourceEntity,
						TargetSpacePath:     targetSpace,
						TargetEntityID:      targetEntity,
						Predicate:           p.Predicate,
						EvidenceOriginSpace: ownerSpace,
						EvidenceClaimID:     claimID,
					}
					plan.Proposes = append(plan.Proposes, wikiProposeOp{Req: req})
				}
			}
			if obsID == "" && acting.Kind != protocol.PrincipalAgent {
				obsID = fallbackObsID
				needFallbackObs = true
			}
			if isNew {
				args := []string{entityID, p.EntityID}
				if p.Direction == collab.DirectionIncoming {
					args = []string{p.EntityID, entityID}
				}
				polarity := domain.PolarityPositive
				if p.Negative {
					polarity = domain.PolarityNegative
				}
				plan.Mutation.Claims = append(plan.Mutation.Claims, domain.Claim{
					ID:            claimID,
					ObsID:         obsID,
					Predicate:     p.Predicate,
					ArgMentionIDs: args,
					Polarity:      polarity,
					Author:        acting,
				})
				plan.PendingAdds = append(plan.PendingAdds, collab.PendingLedgerAddSpec{
					Kind:          collab.PrimitiveRelation,
					Predicate:     p.Predicate,
					Direction:     p.Direction,
					EntityID:      p.EntityID,
					Args:          append([]collab.PrimitiveArg(nil), p.Args...),
					Negative:      p.Negative,
					ObservationID: obsID,
				})
			}
			plan.Primitives[i].ClaimID = claimID
			plan.Primitives[i].LinkID = linkID
			plan.Primitives[i].ObservationID = obsID

		case collab.PrimitiveClaim:
			if !validateBinding(p) {
				continue
			}
			term, ok := terms[p.Predicate]
			if !ok || term.Kind != domain.TermPredicate || term.Lifecycle != domain.LifecycleActive {
				addDiag(p, "UNKNOWN_PREDICATE", "claim predicate is not active in the ontology")
				continue
			}
			if len(p.Args) != len(term.Roles) {
				addDiag(p, "ARITY_MISMATCH", "claim argument count does not match predicate arity")
				continue
			}
			if p.Predicate == domain.RolePredicate && len(p.Args) == domain.RoleArity {
				if code, message, maxCardinality := wikiValidateRoleClaim(
					ctx, client, cat, meta, acting, bindings, ownerLedger, p,
				); code != "" {
					addDiag(p, code, message)
					continue
				} else if !p.Negative {
					roleMaxCardinality[wikiRoleProjectionKeyForClaim(p, entityID)] = maxCardinality
				}
				argValues, scalarIndexes := wikiClaimArgValues(p, entityID)
				if errMsg := wikiCheckObservation(ownerLedger, p.ObservationID, acting); errMsg != "" {
					addDiag(p, "INVALID_OBSERVATION", errMsg)
					continue
				}
				isNew := p.ClaimID == ""
				claimID := p.ClaimID
				obsID := p.ObservationID
				if isNew {
					claimID = fmt.Sprintf("clm-wiki-%s-v%d-%d", entityID, targetVersion, i)
				}
				if obsID == "" && acting.Kind != protocol.PrincipalAgent {
					obsID = fallbackObsID
					needFallbackObs = true
				}
				if isNew {
					polarity := domain.PolarityPositive
					if p.Negative {
						polarity = domain.PolarityNegative
					}
					plan.Mutation.Claims = append(plan.Mutation.Claims, domain.Claim{
						ID:               claimID,
						ObsID:            obsID,
						Predicate:        p.Predicate,
						ArgMentionIDs:    argValues,
						ScalarArgIndexes: scalarIndexes,
						Polarity:         polarity,
						Author:           acting,
					})
					plan.PendingAdds = append(plan.PendingAdds, collab.PendingLedgerAddSpec{
						Kind:          collab.PrimitiveClaim,
						Predicate:     p.Predicate,
						Args:          append([]collab.PrimitiveArg(nil), p.Args...),
						Negative:      p.Negative,
						ObservationID: obsID,
					})
				}
				plan.Primitives[i].ClaimID = claimID
				plan.Primitives[i].ObservationID = obsID
				continue
			}
			roleOK := true
			argValues := make([]string, len(p.Args))
			scalarIndexes := make([]int, 0)
			for ai, arg := range p.Args {
				role := term.Roles[ai]
				switch arg.Kind {
				case collab.PrimitiveArgSelf:
					if !wikiRoleAcceptsKind(role.EntityKind, selfKind) {
						roleOK = false
					}
					argValues[ai] = entityID
				case collab.PrimitiveArgEntity:
					targetMeta, targetOK := wikiLiveMeta(cat, arg.Value)
					if !targetOK || !wikiCanReadEntity(cat, acting, arg.Value) {
						roleOK = false
						break
					}
					if !wikiRoleAcceptsKind(role.EntityKind, wikiEntityKindForMeta(targetMeta)) {
						roleOK = false
					}
					argValues[ai] = arg.Value
				default:
					if strings.TrimSpace(arg.Value) == "" {
						roleOK = false
					}
					if !wikiRoleIsScalar(role.EntityKind) {
						roleOK = false
					}
					argValues[ai] = arg.Value
					scalarIndexes = append(scalarIndexes, ai)
				}
			}
			if !roleOK {
				addDiag(p, "ROLE_MISMATCH", "claim arguments do not satisfy predicate roles")
				continue
			}
			if errMsg := wikiCheckObservation(ownerLedger, p.ObservationID, acting); errMsg != "" {
				addDiag(p, "INVALID_OBSERVATION", errMsg)
				continue
			}

			isNew := p.ClaimID == ""
			claimID := p.ClaimID
			obsID := p.ObservationID
			if isNew {
				claimID = fmt.Sprintf("clm-wiki-%s-v%d-%d", entityID, targetVersion, i)
			}
			if obsID == "" && acting.Kind != protocol.PrincipalAgent {
				obsID = fallbackObsID
				needFallbackObs = true
			}
			if isNew {
				polarity := domain.PolarityPositive
				if p.Negative {
					polarity = domain.PolarityNegative
				}
				plan.Mutation.Claims = append(plan.Mutation.Claims, domain.Claim{
					ID:               claimID,
					ObsID:            obsID,
					Predicate:        p.Predicate,
					ArgMentionIDs:    argValues,
					ScalarArgIndexes: scalarIndexes,
					Polarity:         polarity,
					Author:           acting,
				})
				plan.PendingAdds = append(plan.PendingAdds, collab.PendingLedgerAddSpec{
					Kind:          collab.PrimitiveClaim,
					Predicate:     p.Predicate,
					Args:          append([]collab.PrimitiveArg(nil), p.Args...),
					Negative:      p.Negative,
					ObservationID: obsID,
				})
			}
			plan.Primitives[i].ClaimID = claimID
			plan.Primitives[i].ObservationID = obsID
		}
	}

	for ri, spec := range retracts {
		reason := strings.TrimSpace(spec.Reason)
		if reason == "" {
			diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "retraction reason is required"})
			continue
		}
		switch spec.Kind {
		case collab.RetractClaim:
			if spec.ClaimID == "" {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "claim retraction requires a claim id"})
				continue
			}
			if _, ok := baseByClaim[spec.ClaimID]; !ok {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "claim retraction target is not in the base document"})
				continue
			}
			if _, retained := requestClaims[spec.ClaimID]; retained {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "claim retraction target is still present in the document"})
				continue
			}
			plan.Mutation.Tombstones = append(plan.Mutation.Tombstones, domain.Tombstone{
				ID:         fmt.Sprintf("tb-wiki-%s-v%d-%d", entityID, targetVersion, ri),
				TargetKind: domain.TargetClaim,
				TargetID:   spec.ClaimID,
				Reason:     spec.Reason,
				Author:     acting,
			})
		case collab.RetractPeerLink:
			if spec.LinkID == "" {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "peer link retraction requires a link id"})
				continue
			}
			baseAnchor, ok := baseByLink[spec.LinkID]
			if !ok {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "peer link retraction target is not in the base document"})
				continue
			}
			if _, retained := requestLinks[spec.LinkID]; retained {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "peer link retraction target is still present in the document"})
				continue
			}
			catLink, exists := cat.PeerLinks[spec.LinkID]
			if !exists {
				diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "peer link retraction target is not in the catalog"})
				continue
			}
			claimID := baseAnchor.ClaimID
			if claimID == "" {
				claimID = catLink.EvidenceClaimID
			}
			if claimID != "" {
				plan.Mutation.Tombstones = append(plan.Mutation.Tombstones, domain.Tombstone{
					ID:         fmt.Sprintf("tb-wiki-%s-v%d-%d", entityID, targetVersion, ri),
					TargetKind: domain.TargetClaim,
					TargetID:   claimID,
					Reason:     spec.Reason,
					Author:     acting,
				})
			}
			plan.Revokes = append(plan.Revokes, wikiRevokeOp{
				LinkID:          spec.LinkID,
				SourceSpacePath: catLink.SourceSpacePath,
				Reason:          spec.Reason,
			})
		default:
			diags = append(diags, collab.ValidationError{Line: 1, Col: 1, Code: "INVALID_RETRACT", Message: "unknown retraction kind"})
		}
	}

	if len(diags) > 0 {
		return nil, wikiValidationError(diags)
	}
	if roleDiags := wikiValidateProjectedRoleCardinality(parsed, retracts, entityID, ownerLedger, roleMaxCardinality); len(roleDiags) > 0 {
		return nil, wikiValidationError(roleDiags)
	}

	if needFallbackObs {
		plan.Mutation.Observations = append(plan.Mutation.Observations, domain.Observation{
			ID:         fallbackObsID,
			SpacePath:  ownerSpace,
			SourceID:   fmt.Sprintf("wiki:%s:v%d", entityID, targetVersion),
			SourceKind: domain.SourceFirsthandWitness,
			Excerpt:    fmt.Sprintf("Wiki edit v%d by %s", targetVersion, acting.IdentityID),
			Author:     acting,
		})
	}

	backfilled, err := collab.BackfillWikiMarkdown(markdown, plan.Primitives)
	if err != nil {
		return nil, wikiValidationError([]collab.ValidationError{{Line: 1, Col: 1, Code: ErrCodeInvalidWikiSyntax, Message: "unable to bind wiki markup"}})
	}
	if plan.ObjectKind == domain.ObjectKindProcessInstance {
		preserved, provErr := enforceReadOnlySpawnProvenance(baseDoc, backfilled)
		if provErr != nil {
			return nil, provErr
		}
		backfilled = preserved
	}
	plan.BackfilledMarkdown = backfilled
	return plan, nil
}

var spawnProvenanceKeys = []string{
	"spawned_by_event_id",
	"spawn_operation_id",
	"spawn_rule_id",
	"manifest_digest",
}

var spawnProvenanceLineRe = regexp.MustCompile(`(?m)^<!--\s*(spawned_by_event_id|spawn_operation_id|spawn_rule_id|manifest_digest)\s*:\s*([^\r\n]+?)\s*-->$`)

func extractSpawnProvenance(markdown string) map[string]string {
	matches := spawnProvenanceLineRe.FindAllStringSubmatch(markdown, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]string, len(matches))
	for _, m := range matches {
		if len(m) == 3 {
			if _, exists := out[m[1]]; !exists {
				out[m[1]] = strings.TrimSpace(m[2])
			}
		}
	}
	return out
}

func enforceReadOnlySpawnProvenance(baseDoc *collab.WikiDocument, incoming string) (string, *wikiError) {
	if baseDoc == nil || strings.TrimSpace(baseDoc.ContentMarkdown) == "" {
		return incoming, nil
	}
	baseProv := extractSpawnProvenance(baseDoc.ContentMarkdown)
	if len(baseProv) == 0 {
		return incoming, nil
	}
	incomingMatches := spawnProvenanceLineRe.FindAllStringSubmatch(incoming, -1)
	incomingProv := make(map[string]string, len(incomingMatches))
	for _, m := range incomingMatches {
		if len(m) != 3 {
			continue
		}
		key, val := m[1], strings.TrimSpace(m[2])
		if authVal, ok := baseProv[key]; ok && val != authVal {
			return "", wikiValidationError([]collab.ValidationError{{
				Line:    1,
				Col:     1,
				Code:    "READ_ONLY_SPAWN_PROVENANCE",
				Message: fmt.Sprintf("read-only spawn provenance %q cannot be modified", key),
			}})
		}
		incomingProv[key] = val
	}
	missing := make([]string, 0, len(spawnProvenanceKeys))
	for _, key := range spawnProvenanceKeys {
		authVal, ok := baseProv[key]
		if !ok {
			continue
		}
		if _, present := incomingProv[key]; !present {
			missing = append(missing, fmt.Sprintf("<!-- %s: %s -->", key, authVal))
		}
	}
	if len(missing) == 0 {
		return incoming, nil
	}
	trimmed := strings.TrimRight(incoming, "\n")
	if trimmed == "" {
		return strings.Join(missing, "\n") + "\n", nil
	}
	return trimmed + "\n\n" + strings.Join(missing, "\n") + "\n", nil
}

func normalizeWikiDiag(d collab.ValidationError) collab.ValidationError {
	if d.Line < 1 {
		d.Line = 1
	}
	if d.Col < 1 {
		d.Col = 1
	}
	if strings.TrimSpace(d.Code) == "" {
		d.Code = ErrCodeInvalidWikiSyntax
	}
	if strings.TrimSpace(d.Message) == "" {
		d.Message = "invalid wiki syntax"
	}
	return d
}

func sameBindingShape(a, b collab.ParsedPrimitive) bool {
	if a.Kind != b.Kind || a.Predicate != b.Predicate || a.Direction != b.Direction ||
		a.EntityID != b.EntityID || a.Negative != b.Negative || len(a.Args) != len(b.Args) {
		return false
	}
	for i := range a.Args {
		if a.Args[i].Kind != b.Args[i].Kind || a.Args[i].Value != b.Args[i].Value {
			return false
		}
	}
	return true
}

func wikiEntityKind(entityID string) string {
	if idx := strings.IndexByte(entityID, ':'); idx > 0 {
		return entityID[:idx]
	}
	return ""
}

func wikiObjectKind(meta domain.EntityMeta) domain.ObjectKind {
	kind := meta.EffectiveObjectKind()
	if kind == "" {
		return domain.ObjectKindEntity
	}
	return kind
}

func wikiEntityKindForMeta(meta domain.EntityMeta) string {
	if meta.ObjectKind == "" {
		return wikiEntityKind(meta.EntityID)
	}
	switch meta.ObjectKind {
	case domain.ObjectKindType:
		return "type"
	case domain.ObjectKindEvent:
		return "event"
	case domain.ObjectKindProcessDefinition:
		return "process_def"
	case domain.ObjectKindProcessInstance:
		return "process"
	case domain.ObjectKindEntity:
		if prefix := wikiEntityKind(meta.EntityID); prefix != "" {
			return prefix
		}
		return "entity"
	default:
		return string(meta.ObjectKind)
	}
}

func wikiValidateBoundClaim(
	p collab.ParsedPrimitive,
	entityID string,
	ledger domain.SpaceLedger,
	terms map[string]domain.TermDef,
) (string, string) {
	claim, ok := ledger.Claims[p.ClaimID]
	if !ok {
		return "UNKNOWN_LEDGER_CLAIM", "claim binding is not present in the owner ledger"
	}
	if !domain.IsClaimActive(ledger, p.ClaimID, 0) {
		return "INACTIVE_CLAIM", "claim binding is not active in the owner ledger"
	}
	if claim.Predicate != p.Predicate {
		return "MISMATCHED_BINDING", "claim predicate does not match the owner ledger claim"
	}
	expectedPolarity := domain.PolarityPositive
	if p.Negative {
		expectedPolarity = domain.PolarityNegative
	}
	if claim.Polarity != expectedPolarity {
		return "MISMATCHED_BINDING", "claim polarity does not match the owner ledger claim"
	}
	if claim.ObsID != p.ObservationID {
		return "MISMATCHED_BINDING", "claim observation does not match the owner ledger claim"
	}
	term, hasTerm := terms[p.Predicate]
	expectedArgs, expectedScalar := wikiExpectedClaimShape(p, entityID, term, hasTerm)
	if !slices.Equal(claim.ArgMentionIDs, expectedArgs) || !slices.Equal(claim.ScalarArgIndexes, expectedScalar) {
		return "MISMATCHED_BINDING", "claim arguments do not match the owner ledger claim"
	}
	return "", ""
}

func wikiExpectedClaimShape(
	p collab.ParsedPrimitive,
	entityID string,
	term domain.TermDef,
	hasTerm bool,
) ([]string, []int) {
	var args []string
	if p.Kind == collab.PrimitiveRelation {
		args = []string{entityID, p.EntityID}
		if p.Direction == collab.DirectionIncoming {
			args = []string{p.EntityID, entityID}
		}
	} else {
		args = make([]string, len(p.Args))
		for i, arg := range p.Args {
			if arg.Kind == collab.PrimitiveArgSelf {
				args[i] = entityID
			} else {
				args[i] = arg.Value
			}
		}
	}
	scalarIndexes := make([]int, 0)
	if hasTerm {
		for i, role := range term.Roles {
			if i >= len(args) {
				break
			}
			if wikiRoleIsScalar(role.EntityKind) && wikiIsScopedMentionID(args[i]) {
				scalarIndexes = append(scalarIndexes, i)
			}
		}
	}
	return args, scalarIndexes
}

func wikiIsScopedMentionID(id string) bool {
	idx := strings.IndexByte(id, ':')
	return idx > 0 && idx < len(id)-1 && strings.TrimSpace(id[:idx]) != "" && strings.TrimSpace(id[idx+1:]) != ""
}

func wikiRoleIsScalar(kind string) bool {
	return kind == "" || kind == "string"
}

func wikiRoleAcceptsKind(roleKind, entityKind string) bool {
	if wikiRoleIsScalar(roleKind) {
		return true
	}
	return roleKind == entityKind
}

func wikiCheckObservation(ledger domain.SpaceLedger, obsID string, acting protocol.CallerPrincipal) string {
	if obsID == "" {
		if acting.Kind == protocol.PrincipalAgent {
			return "agent edits require an explicit active observation binding"
		}
		return ""
	}
	if _, exists := ledger.Observations[obsID]; !exists {
		return "observation is not present in the owner ledger"
	}
	if !domain.IsObservationActive(ledger, obsID, 0) {
		return "observation is not active"
	}
	return ""
}

func wikiReplayConflictError() *wikiError {
	return &wikiError{Status: http.StatusConflict, Code: "CONFLICT", Message: "conflicting wiki replay payload"}
}

func wikiFallbackExcerptVersion(excerpt string) (uint64, bool) {
	rest, ok := strings.CutPrefix(excerpt, "Wiki edit v")
	if !ok {
		return 0, false
	}
	versionPart, _, ok := strings.Cut(rest, " by ")
	if !ok || versionPart == "" {
		return 0, false
	}
	version, err := strconv.ParseUint(versionPart, 10, 64)
	if err != nil {
		return 0, false
	}
	return version, true
}

// wikiObservationPayloadEqual compares semantic observation fields. The
// fallback wiki excerpt and author may differ across reviewers completing the
// same unchanged proposal, so only the excerpt version must match.
func wikiObservationPayloadEqual(existing, planned domain.Observation) bool {
	if existing.ID != planned.ID || existing.SpacePath != planned.SpacePath ||
		existing.SourceID != planned.SourceID || existing.SourceKind != planned.SourceKind ||
		!slices.Equal(existing.CitesObsIDs, planned.CitesObsIDs) ||
		existing.Title != planned.Title || existing.BlobID != planned.BlobID ||
		existing.ExternalURL != planned.ExternalURL ||
		existing.MediaCategory != planned.MediaCategory ||
		!slices.Equal(existing.Timestamps, planned.Timestamps) {
		return false
	}
	if existing.Excerpt == planned.Excerpt && existing.Author == planned.Author {
		return true
	}
	existingVersion, existingOK := wikiFallbackExcerptVersion(existing.Excerpt)
	plannedVersion, plannedOK := wikiFallbackExcerptVersion(planned.Excerpt)
	return existingOK && plannedOK && existingVersion == plannedVersion
}

func wikiClaimPayloadEqual(existing, planned domain.Claim) bool {
	return existing.ID == planned.ID && existing.ObsID == planned.ObsID &&
		existing.Predicate == planned.Predicate &&
		slices.Equal(existing.ArgMentionIDs, planned.ArgMentionIDs) &&
		existing.Polarity == planned.Polarity
}

func wikiTombstonePayloadEqual(existing, planned domain.Tombstone) bool {
	return existing.ID == planned.ID && existing.TargetKind == planned.TargetKind &&
		existing.TargetID == planned.TargetID && existing.Reason == planned.Reason &&
		existing.ArchiveBatchID == planned.ArchiveBatchID
}

func wikiPeerLinkMatchesPropose(link domain.PeerLink, req domain.ProposePeerLinkReq) bool {
	return link.LinkID == req.LinkID && link.Status == domain.PeerLinkActive &&
		link.SourceSpacePath == req.SourceSpacePath &&
		link.SourceEntityID == req.SourceEntityID && link.TargetSpacePath == req.TargetSpacePath &&
		link.TargetEntityID == req.TargetEntityID && link.Predicate == req.Predicate &&
		link.EvidenceOriginSpace == req.EvidenceOriginSpace && link.EvidenceClaimID == req.EvidenceClaimID
}

type wikiOperationRef struct {
	store       collab.Store
	operationID string
	proposalID  string
}

type wikiOperationOwnership struct {
	marker       *collab.WikiSagaOperation
	observations map[string]struct{}
	claims       map[string]struct{}
	tombstones   map[string]struct{}
	links        map[string]struct{}
}

func wikiIDSet(ids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id != "" {
			set[id] = struct{}{}
		}
	}
	return set
}

func wikiSetHas(set map[string]struct{}, id string) bool {
	_, ok := set[id]
	return ok
}

func newWikiOperationOwnership(marker *collab.WikiSagaOperation) *wikiOperationOwnership {
	ownership := &wikiOperationOwnership{marker: marker}
	if marker == nil {
		return ownership
	}
	ownership.observations = wikiIDSet(marker.ObservationIDs)
	ownership.claims = wikiIDSet(marker.ClaimIDs)
	ownership.tombstones = wikiIDSet(marker.TombstoneIDs)
	ownership.links = wikiIDSet(marker.LinkIDs)
	return ownership
}

func wikiRevisionContains(
	state *domain.SpaceState,
	revisionID uint64,
	match func(domain.Revision) bool,
) bool {
	if state == nil || revisionID == 0 {
		return false
	}
	for _, rev := range state.Revisions {
		if rev.RevID == revisionID {
			return match(rev)
		}
	}
	return false
}

func (o *wikiOperationOwnership) ownsObservation(state *domain.SpaceState, id string) bool {
	if o.marker == nil || !wikiSetHas(o.observations, id) {
		return false
	}
	return wikiRevisionContains(state, o.marker.RevisionID, func(rev domain.Revision) bool {
		return slices.Contains(rev.AddedObsIDs, id)
	})
}

func (o *wikiOperationOwnership) ownsClaim(state *domain.SpaceState, id string) bool {
	if o.marker == nil || !wikiSetHas(o.claims, id) {
		return false
	}
	return wikiRevisionContains(state, o.marker.RevisionID, func(rev domain.Revision) bool {
		return slices.Contains(rev.AddedClaimIDs, id)
	})
}

func (o *wikiOperationOwnership) ownsTombstone(state *domain.SpaceState, id string) bool {
	if o.marker == nil || !wikiSetHas(o.tombstones, id) {
		return false
	}
	return wikiRevisionContains(state, o.marker.RevisionID, func(rev domain.Revision) bool {
		return slices.Contains(rev.AddedTombstoneIDs, id)
	})
}

func (o *wikiOperationOwnership) ownsLink(id string) bool {
	return o.marker != nil && wikiSetHas(o.links, id)
}

func loadWikiOperation(
	ctx context.Context,
	op wikiOperationRef,
	plan *wikiPlan,
) (*collab.WikiSagaOperation, *wikiError) {
	if op.store == nil || op.operationID == "" {
		return nil, internalWikiError()
	}
	marker, err := op.store.GetWikiSagaOperation(ctx, op.operationID)
	if errors.Is(err, collab.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, internalWikiError()
	}
	if marker.OperationID != op.operationID || marker.EntityID != plan.EntityID ||
		marker.BaseVersion != plan.BaseVersion || marker.TargetVersion != plan.TargetVersion ||
		marker.OwnerSpacePath != plan.OwnerSpacePath || marker.ProposalID != op.proposalID {
		return nil, wikiReplayConflictError()
	}
	return &marker, nil
}

func wikiMergeOperationIDs(existing, planned []string) []string {
	merged := make([]string, 0, len(existing)+len(planned))
	merged = append(merged, existing...)
	merged = append(merged, planned...)
	slices.Sort(merged)
	return slices.Compact(merged)
}

func wikiPlanObservationIDs(plan *wikiPlan) []string {
	ids := make([]string, 0, len(plan.Mutation.Observations))
	for _, obs := range plan.Mutation.Observations {
		ids = append(ids, obs.ID)
	}
	return ids
}

func wikiPlanClaimIDs(plan *wikiPlan) []string {
	ids := make([]string, 0, len(plan.Mutation.Claims))
	for _, claim := range plan.Mutation.Claims {
		ids = append(ids, claim.ID)
	}
	return ids
}

func wikiPlanTombstoneIDs(plan *wikiPlan) []string {
	ids := make([]string, 0, len(plan.Mutation.Tombstones))
	for _, tomb := range plan.Mutation.Tombstones {
		ids = append(ids, tomb.ID)
	}
	return ids
}

func wikiPlanLinkIDs(plan *wikiPlan) []string {
	ids := make([]string, 0, len(plan.Proposes))
	for _, op := range plan.Proposes {
		if op.Req != nil {
			ids = append(ids, op.Req.LinkID)
		}
	}
	return ids
}

func persistWikiOperation(
	ctx context.Context,
	op wikiOperationRef,
	plan *wikiPlan,
	existing *collab.WikiSagaOperation,
	revisionID uint64,
) *wikiError {
	if op.store == nil || op.operationID == "" {
		return internalWikiError()
	}
	marker := collab.WikiSagaOperation{
		OperationID:    op.operationID,
		ProposalID:     op.proposalID,
		EntityID:       plan.EntityID,
		BaseVersion:    plan.BaseVersion,
		TargetVersion:  plan.TargetVersion,
		OwnerSpacePath: plan.OwnerSpacePath,
		RevisionID:     revisionID,
	}
	if existing != nil {
		marker.ObservationIDs = existing.ObservationIDs
		marker.ClaimIDs = existing.ClaimIDs
		marker.TombstoneIDs = existing.TombstoneIDs
		marker.LinkIDs = existing.LinkIDs
		if marker.RevisionID == 0 {
			marker.RevisionID = existing.RevisionID
		}
	}
	marker.ObservationIDs = wikiMergeOperationIDs(marker.ObservationIDs, wikiPlanObservationIDs(plan))
	marker.ClaimIDs = wikiMergeOperationIDs(marker.ClaimIDs, wikiPlanClaimIDs(plan))
	marker.TombstoneIDs = wikiMergeOperationIDs(marker.TombstoneIDs, wikiPlanTombstoneIDs(plan))
	marker.LinkIDs = wikiMergeOperationIDs(marker.LinkIDs, wikiPlanLinkIDs(plan))
	if err := op.store.PutWikiSagaOperation(ctx, marker); err != nil {
		return internalWikiError()
	}
	return nil
}

func wikiResolveRevisionID(
	ctx context.Context,
	client *ActorClient,
	spacePath string,
	resp *space.ApplyMutationResp,
) uint64 {
	if resp != nil && resp.Result.Revision != nil && resp.Result.Revision.RevID != 0 {
		return resp.Result.Revision.RevID
	}
	state, err := client.rawState(ctx, spacePath)
	if err != nil || state == nil || len(state.Revisions) == 0 {
		return 0
	}
	return state.Revisions[len(state.Revisions)-1].RevID
}

//nolint:funlen,gocognit // Execution applies ordered idempotent ledger and catalog mutations.
func executeWikiPlan(
	ctx context.Context,
	client *ActorClient,
	operation wikiOperationRef,
	acting protocol.CallerPrincipal,
	plan *wikiPlan,
	summary string,
) *wikiError {
	marker, werr := loadWikiOperation(ctx, operation, plan)
	if werr != nil {
		return werr
	}
	stageWikiManifest(operation.store, plan)
	stagedOK := false
	defer func() {
		if !stagedOK {
			discardWikiManifest(operation.store, plan)
		}
	}()
	ownership := newWikiOperationOwnership(marker)
	state, err := client.rawState(ctx, plan.OwnerSpacePath)
	if err != nil || state == nil {
		return internalWikiError()
	}
	ledger := state.Ledger
	filtered := domain.WriteMutation{}
	for _, obs := range plan.Mutation.Observations {
		if existing, exists := ledger.Observations[obs.ID]; exists {
			if !wikiObservationPayloadEqual(existing, obs) ||
				!domain.IsObservationActive(ledger, obs.ID, 0) ||
				!ownership.ownsObservation(state, obs.ID) {
				return wikiReplayConflictError()
			}
			continue
		}
		filtered.Observations = append(filtered.Observations, obs)
	}
	for _, claim := range plan.Mutation.Claims {
		if existing, exists := ledger.Claims[claim.ID]; exists {
			if !wikiClaimPayloadEqual(existing, claim) ||
				!domain.IsClaimActive(ledger, claim.ID, 0) ||
				!ownership.ownsClaim(state, claim.ID) {
				return wikiReplayConflictError()
			}
			continue
		}
		filtered.Claims = append(filtered.Claims, claim)
	}
	for _, tomb := range plan.Mutation.Tombstones {
		if existing, exists := ledger.Tombstones[tomb.ID]; exists {
			if !wikiTombstonePayloadEqual(existing, tomb) ||
				!domain.IsTombstoneEffective(ledger, tomb.ID, 0) ||
				!ownership.ownsTombstone(state, tomb.ID) {
				return wikiReplayConflictError()
			}
			continue
		}
		duplicateTarget := false
		for _, existingID := range slices.Sorted(maps.Keys(ledger.Tombstones)) {
			existing := ledger.Tombstones[existingID]
			if existing.TargetKind == tomb.TargetKind && existing.TargetID == tomb.TargetID &&
				domain.IsTombstoneEffective(ledger, existing.ID, 0) {
				if !ownership.ownsTombstone(state, existing.ID) {
					return wikiReplayConflictError()
				}
				duplicateTarget = true
				break
			}
		}
		if !duplicateTarget {
			filtered.Tombstones = append(filtered.Tombstones, tomb)
		}
	}
	if len(plan.Proposes) > 0 {
		snap, snapErr := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &acting})
		if snapErr != nil {
			return internalWikiError()
		}
		for _, op := range plan.Proposes {
			if op.Req == nil {
				continue
			}
			if existing, exists := snap.Catalog.PeerLinks[op.Req.LinkID]; exists &&
				(!wikiPeerLinkMatchesPropose(existing, *op.Req) || !ownership.ownsLink(op.Req.LinkID)) {
				return wikiReplayConflictError()
			}
		}
	}
	if !filtered.IsEmpty() || len(plan.Proposes) > 0 {
		if werr := persistWikiOperation(ctx, operation, plan, marker, 0); werr != nil {
			return werr
		}
	}
	if !filtered.IsEmpty() {
		snap, snapErr := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &acting})
		if snapErr != nil {
			return internalWikiError()
		}
		resp, applyErr := client.ApplySpaceMutation(ctx, plan.OwnerSpacePath, space.ApplyMutationReq{
			SpacePath:          plan.OwnerSpacePath,
			Catalog:            snap.Catalog,
			AncestorOntologies: plan.Layers,
			Principal:          acting,
			Summary:            summary,
			Mutation:           filtered,
		})
		if applyErr != nil || resp == nil {
			return internalWikiError()
		}
		if !resp.Accepted {
			return wikiCommandError(resp.ErrorCode)
		}
		revisionID := wikiResolveRevisionID(ctx, client, plan.OwnerSpacePath, resp)
		if revisionID == 0 {
			return internalWikiError()
		}
		if werr := persistWikiOperation(ctx, operation, plan, marker, revisionID); werr != nil {
			return werr
		}
	}
	for _, rev := range plan.Revokes {
		snap, snapErr := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &acting})
		if snapErr != nil {
			return internalWikiError()
		}
		link, exists := snap.Catalog.PeerLinks[rev.LinkID]
		if exists && link.Status == domain.PeerLinkRevoked {
			continue
		}
		spacePath := rev.SourceSpacePath
		if exists && link.SourceSpacePath != "" {
			spacePath = link.SourceSpacePath
		}
		resp, cmdErr := client.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind:              catalog.CmdRevokePeerLink,
			Actor:             acting,
			SpacePath:         spacePath,
			RevokePeerLinkReq: &domain.RevokePeerLinkReq{LinkID: rev.LinkID, Reason: rev.Reason},
		})
		if cmdErr != nil || resp == nil {
			return internalWikiError()
		}
		if !resp.Accepted {
			return wikiCommandError(resp.ErrorCode)
		}
	}
	for _, op := range plan.Proposes {
		if op.Req == nil {
			continue
		}
		snap, snapErr := client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &acting})
		if snapErr != nil {
			return internalWikiError()
		}
		if existing, exists := snap.Catalog.PeerLinks[op.Req.LinkID]; exists {
			if !wikiPeerLinkMatchesPropose(existing, *op.Req) || !ownership.ownsLink(op.Req.LinkID) {
				return wikiReplayConflictError()
			}
			continue
		}
		resp, cmdErr := client.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind:               catalog.CmdProposePeerLink,
			Actor:              acting,
			SpacePath:          op.Req.SourceSpacePath,
			ProposePeerLinkReq: op.Req,
		})
		if cmdErr != nil || resp == nil {
			return internalWikiError()
		}
		if !resp.Accepted {
			return wikiCommandError(resp.ErrorCode)
		}
	}
	stagedOK = true
	return nil
}

func wikiStoreError(err error, notFoundMessage string) *wikiError {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, collab.ErrNotFound):
		return &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: notFoundMessage}
	case errors.Is(err, collab.ErrStaleWikiVersion):
		return &wikiError{Status: http.StatusConflict, Code: ErrCodeStaleWikiVersion, Message: "stale wiki version"}
	case errors.Is(err, collab.ErrProposalNotPending):
		return &wikiError{Status: http.StatusConflict, Code: "PROPOSAL_NOT_PENDING", Message: "proposal not pending"}
	default:
		return internalWikiError()
	}
}

func wikiObjectKindRequiresPokaYoke(kind domain.ObjectKind) bool {
	switch kind {
	case domain.ObjectKindType, domain.ObjectKindProcessDefinition, domain.ObjectKindProcessInstance:
		return true
	default:
		return false
	}
}

func wikiSpaceEffectiveLayer(
	cat domain.CatalogState,
	spacePath string,
	layer domain.OntologyLayer,
) domain.OntologyLayer {
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		return layer
	}
	node, ok := cat.Spaces[norm]
	if !ok || node.DefaultObjectVisibility == "" {
		return layer
	}
	out := layer.Clone()
	for name, term := range out.Terms {
		if strings.TrimSpace(string(term.Visibility)) == "" {
			term.Visibility = node.DefaultObjectVisibility
			out.Terms[name] = term
		}
	}
	for id, rule := range out.Rules {
		if strings.TrimSpace(string(rule.Visibility)) == "" {
			rule.Visibility = node.DefaultObjectVisibility
			out.Rules[id] = rule
		}
	}
	return out
}

func wikiCollectEffectiveOntology(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	ownerSpace string,
) (domain.EffectiveOntology, *wikiError) {
	owner, err := domain.NormalizeSpacePath(ownerSpace)
	if err != nil {
		return domain.EffectiveOntology{}, internalWikiError()
	}
	ownerState, err := client.rawState(ctx, owner)
	if err != nil || ownerState == nil {
		return domain.EffectiveOntology{}, internalWikiError()
	}
	local := wikiSpaceEffectiveLayer(cat, owner, ownerState.Ontology)
	imports := make([]domain.ImportedOntology, 0)
	if node, ok := cat.Spaces[owner]; ok {
		for _, imp := range node.Imports {
			target, normErr := domain.NormalizeSpacePath(imp.SpacePath)
			if normErr != nil {
				return domain.EffectiveOntology{}, internalWikiError()
			}
			if _, exists := cat.Spaces[target]; !exists {
				continue
			}
			targetState, stateErr := client.rawState(ctx, target)
			if stateErr != nil || targetState == nil {
				return domain.EffectiveOntology{}, internalWikiError()
			}
			imports = append(imports, domain.ImportedOntology{
				SpacePath: target,
				Import:    imp,
				Layer:     wikiSpaceEffectiveLayer(cat, target, targetState.Ontology),
			})
		}
	}
	merged, mergeErr := domain.MergeImportedOntologies(cat, wikiSystemPrincipal, owner, local, imports)
	if mergeErr != nil {
		return domain.EffectiveOntology{}, internalWikiError()
	}
	return domain.ResolveEffectiveOntology([]domain.OntologyLayer{merged}, domain.NewOntologyLayer(), nil, ""), nil
}

func wikiGuardResolver(onto domain.EffectiveOntology) func(string) (collab.GuardConstraint, bool) {
	return func(predicate string) (collab.GuardConstraint, bool) {
		rule, ok := wikiLookupOntologyRule(onto, predicate)
		if !ok {
			return collab.GuardConstraint{}, false
		}
		return wikiGuardConstraint(rule.MangleClause)
	}
}

func wikiLookupOntologyRule(onto domain.EffectiveOntology, name string) (domain.RuleDef, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.RuleDef{}, false
	}
	if rule, ok := onto.Rules[name]; ok && rule.Lifecycle == domain.LifecycleActive {
		return rule, true
	}
	ids := make([]string, 0, len(onto.Rules))
	for id := range onto.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rule := onto.Rules[id]
		if rule.Lifecycle != domain.LifecycleActive {
			continue
		}
		if rule.HeadPredicate == name ||
			strings.TrimPrefix(id, "rule:") == name ||
			strings.TrimPrefix(id, "guard:") == name {
			return rule, true
		}
	}
	return domain.RuleDef{}, false
}

func wikiLookupOntologyTerm(onto domain.EffectiveOntology, names ...string) (domain.TermDef, bool) {
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if term, ok := onto.Terms[name]; ok && term.Kind == domain.TermPredicate {
			return term, true
		}
	}
	return domain.TermDef{}, false
}

var (
	wikiGuardAtomPattern    = regexp.MustCompile(`([a-z][a-z0-9_]*)\s*\(([^()]*)\)`)
	wikiGuardComparePattern = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*(>=|<=|!=|==|=|>|<)\s*("(?:[^"\\]|\\.)*"|-?[0-9]+(?:\.[0-9]+)?|[A-Za-z_][A-Za-z0-9_:.-]*)`)
)

func wikiGuardConstraint(clause string) (collab.GuardConstraint, bool) {
	bodyStart := strings.Index(clause, ":-")
	if bodyStart < 0 {
		return collab.GuardConstraint{}, false
	}
	body := clause[bodyStart+2:]
	varByPredicate := make(map[string]string)
	for _, match := range wikiGuardAtomPattern.FindAllStringSubmatch(body, -1) {
		predicate, args := match[1], match[2]
		if predicate == domain.RolePredicate {
			continue
		}
		for _, rawArg := range strings.Split(args, ",") {
			token := strings.TrimSpace(rawArg)
			if token == "" || !wikiIsMangleVariable(token) {
				continue
			}
			if _, exists := varByPredicate[token]; !exists {
				varByPredicate[token] = predicate
			}
		}
	}
	for _, match := range wikiGuardComparePattern.FindAllStringSubmatch(body, -1) {
		left, op, right := match[1], match[2], match[3]
		field, operand, normalizedOp := "", "", op
		switch {
		case wikiIsMangleVariable(left) && !wikiIsMangleVariable(right):
			field, operand = varByPredicate[left], wikiTrimGuardLiteral(right)
		case wikiIsMangleVariable(right) && !wikiIsMangleVariable(left):
			field, operand = varByPredicate[right], wikiTrimGuardLiteral(left)
			normalizedOp = wikiReverseInequality(op)
		default:
			continue
		}
		if field == "" || operand == "" {
			continue
		}
		if normalizedOp == "==" {
			normalizedOp = "="
		}
		return collab.GuardConstraint{Field: field, Operator: normalizedOp, Operand: operand}, true
	}
	return collab.GuardConstraint{}, false
}

func wikiIsMangleVariable(token string) bool {
	if token == "" {
		return false
	}
	first := token[0]
	return (first >= 'A' && first <= 'Z') || first == '_'
}

func wikiTrimGuardLiteral(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		if unquoted, err := strconv.Unquote(trimmed); err == nil {
			return unquoted
		}
		return trimmed[1 : len(trimmed)-1]
	}
	return trimmed
}

func wikiReverseInequality(op string) string {
	switch op {
	case ">":
		return "<"
	case ">=":
		return "<="
	case "<":
		return ">"
	case "<=":
		return ">="
	default:
		return op
	}
}

func wikiRuleReferences(clause string) []string {
	unit, err := parse.Unit(strings.NewReader(clause))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	addAtom := func(atom ast.Atom) {
		if atom.Predicate.IsBuiltin() || atom.Predicate.Symbol == "" {
			return
		}
		seen[atom.Predicate.Symbol] = true
	}
	var collect func(ast.Term)
	collect = func(term ast.Term) {
		switch typed := term.(type) {
		case ast.Atom:
			addAtom(typed)
		case ast.NegAtom:
			addAtom(typed.Atom)
		case ast.TemporalAtom:
			addAtom(typed.Atom)
		case ast.TemporalLiteral:
			collect(typed.Literal)
		}
	}
	for _, clause := range unit.Clauses {
		for _, premise := range clause.Premises {
			collect(premise)
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

type wikiProcessBinding struct {
	DefinitionID string
	Version      uint64
}

func wikiProcessBindings(parsed []collab.ParsedPrimitive) []wikiProcessBinding {
	out := make([]wikiProcessBinding, 0)
	for _, p := range parsed {
		if p.Kind != collab.PrimitiveProcessBind || strings.TrimSpace(p.EntityID) == "" {
			continue
		}
		version, ok := wikiProcessBindVersion(p)
		if !ok {
			continue
		}
		out = append(out, wikiProcessBinding{DefinitionID: p.EntityID, Version: version})
	}
	return out
}

func wikiProcessBindVersion(p collab.ParsedPrimitive) (uint64, bool) {
	for _, arg := range p.Args {
		if arg.Kind != collab.PrimitiveArgKind("VERSION") {
			continue
		}
		version, err := strconv.ParseUint(arg.Value, 10, 64)
		if err != nil || version == 0 {
			return 0, false
		}
		return version, true
	}
	return 0, false
}

func wikiValidateProcessBindings(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	parsed []collab.ParsedPrimitive,
) []collab.ValidationError {
	bindings := make([]collab.ParsedPrimitive, 0, 1)
	for _, p := range parsed {
		if p.Kind == collab.PrimitiveProcessBind {
			bindings = append(bindings, p)
		}
	}
	if len(bindings) == 0 {
		return nil
	}
	diags := make([]collab.ValidationError, 0, len(bindings))
	addDiag := func(p collab.ParsedPrimitive, code, message string) {
		line, col := p.Line, p.Col
		if line < 1 {
			line = 1
		}
		if col < 1 {
			col = 1
		}
		diags = append(diags, collab.ValidationError{Line: line, Col: col, Code: code, Message: message})
	}
	if len(bindings) > 1 {
		addDiag(bindings[1], "AMBIGUOUS_PROCESS_BIND", "a document may bind at most one process definition")
	}
	for _, p := range bindings {
		version, ok := wikiProcessBindVersion(p)
		if !ok || strings.TrimSpace(p.EntityID) == "" {
			addDiag(p, "INVALID_PROCESS_BIND", "process binding requires a definition id and positive version")
			continue
		}
		meta, found := wikiLiveMeta(cat, p.EntityID)
		if !found || meta.EffectiveObjectKind() != domain.ObjectKindProcessDefinition || !wikiCanReadEntity(cat, acting, p.EntityID) {
			addDiag(p, "UNKNOWN_PROCESS_DEFINITION", "process binding target is not a readable process definition")
			continue
		}
		resp, err := client.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: p.EntityID, Version: version})
		if err != nil || resp == nil || resp.Manifest.Version != version {
			addDiag(p, "UNKNOWN_PROCESS_MANIFEST", fmt.Sprintf("process definition %q has no published manifest version %d", p.EntityID, version))
		}
	}
	return diags
}

func wikiClaimArgValues(p collab.ParsedPrimitive, entityID string) ([]string, []int) {
	args := make([]string, len(p.Args))
	scalars := make([]int, 0, 1)
	for i, arg := range p.Args {
		switch arg.Kind {
		case collab.PrimitiveArgSelf:
			args[i] = entityID
		case collab.PrimitiveArgEntity:
			args[i] = arg.Value
		default:
			args[i] = arg.Value
			scalars = append(scalars, i)
		}
	}
	return args, scalars
}

type wikiRoleProjectionKey struct {
	subject string
	role    string
}

func wikiRoleProjectionKeyForClaim(p collab.ParsedPrimitive, entityID string) wikiRoleProjectionKey {
	if len(p.Args) != domain.RoleArity {
		return wikiRoleProjectionKey{}
	}
	subject := p.Args[0].Value
	if p.Args[0].Kind == collab.PrimitiveArgSelf {
		subject = entityID
	}
	return wikiRoleProjectionKey{subject: subject, role: strings.TrimSpace(p.Args[1].Value)}
}

func wikiValidateRoleClaim(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	acting protocol.CallerPrincipal,
	bindings []wikiProcessBinding,
	ledger domain.SpaceLedger,
	p collab.ParsedPrimitive,
) (string, string, int) {
	subjectID, subjectMeta, code, message := wikiRoleSubject(cat, meta, acting, p.Args[0])
	if code != "" {
		return code, message, 0
	}
	if p.Args[1].Kind != collab.PrimitiveArgScalar || strings.TrimSpace(p.Args[1].Value) == "" {
		return "INVALID_ROLE", "role name must be a scalar value", 0
	}
	roleName := strings.TrimSpace(p.Args[1].Value)
	if p.Args[2].Kind != collab.PrimitiveArgEntity {
		return "INVALID_ROLE", "role object must be an entity reference", 0
	}
	objectID := p.Args[2].Value
	if _, ok := wikiReadableMeta(cat, acting, objectID); !ok {
		return "UNKNOWN_TARGET", "role object is not readable", 0
	}
	subjectKind := subjectMeta.EffectiveObjectKind()
	if subjectKind != domain.ObjectKindProcessInstance && subjectKind != domain.ObjectKindEvent {
		return "ROLE_SUBJECT_KIND", "role subject must be a process instance or event", 0
	}
	ownerID := subjectID
	if subjectKind == domain.ObjectKindEvent {
		owners := wikiEventOwningInstances(cat, ledger, subjectID)
		switch len(owners) {
		case 0:
			return "MISSING_PROCESS_BIND", "event role subject has no owning process instance", 0
		case 1:
			ownerID = owners[0]
		default:
			return "AMBIGUOUS_PROCESS_OWNER", "event role subject has more than one owning process instance", 0
		}
	}
	binding, code, message := wikiBindingForInstance(
		ctx, client, meta.EntityID, ownerID, bindings,
	)
	if code != "" {
		return code, message, 0
	}
	manifestResp, err := client.GetManifest(ctx, catalog.GetManifestReq{
		ProcessDefID: binding.DefinitionID,
		Version:      binding.Version,
	})
	if err != nil || manifestResp == nil {
		return "UNKNOWN_PROCESS_MANIFEST", "bound process definition manifest is not available", 0
	}
	var spec *domain.RoleSpec
	for i := range manifestResp.Manifest.RoleSpecs {
		if manifestResp.Manifest.RoleSpecs[i].Name == roleName {
			spec = &manifestResp.Manifest.RoleSpecs[i]
			break
		}
	}
	if spec == nil {
		return "UNKNOWN_ROLE", fmt.Sprintf("role %q is not declared by the bound process definition", roleName), 0
	}
	maxCardinality := spec.MaxCardinality
	if maxCardinality <= 0 {
		maxCardinality = 1
	}
	if code, message := wikiValidateRoleTargetType(
		ctx, client, cat, meta, objectID, spec.AllowedTargetTypes(), ledger,
	); code != "" {
		return code, message, 0
	}
	return "", "", maxCardinality
}

func wikiValidateRoleTargetType(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	objectID string,
	allowed []string,
	ledger domain.SpaceLedger,
) (string, string) {
	if len(allowed) == 0 {
		return "", ""
	}
	hierarchy, werr := wikiCollectLiveTypeHierarchy(
		ctx, client, cat, meta.OwnerSpacePath, objectID, allowed, ledger,
	)
	if werr != nil {
		return "TYPE_HIERARCHY_INVALID", werr.Message
	}
	for _, targetType := range allowed {
		if hierarchy.IsA(objectID, targetType) {
			return "", ""
		}
	}
	return "ROLE_TYPE_MISMATCH", fmt.Sprintf("role object %q does not satisfy its declared target type", objectID)
}

func wikiRoleSubject(
	cat domain.CatalogState,
	meta domain.EntityMeta,
	acting protocol.CallerPrincipal,
	arg collab.PrimitiveArg,
) (string, domain.EntityMeta, string, string) {
	switch arg.Kind {
	case collab.PrimitiveArgSelf:
		return meta.EntityID, meta, "", ""
	case collab.PrimitiveArgEntity:
		target, ok := wikiReadableMeta(cat, acting, arg.Value)
		if !ok {
			return "", domain.EntityMeta{}, "UNKNOWN_TARGET", "role subject is not readable"
		}
		return target.EntityID, target, "", ""
	default:
		return "", domain.EntityMeta{}, "INVALID_ROLE", "role subject must be self or an entity reference"
	}
}

func wikiEventOwningInstances(cat domain.CatalogState, ledger domain.SpaceLedger, eventID string) []string {
	owners := make(map[string]bool)
	for id, claim := range ledger.Claims {
		if claim.Predicate != "part_of" || claim.Polarity != domain.PolarityPositive ||
			len(claim.ArgMentionIDs) != 2 || claim.ArgMentionIDs[0] != eventID ||
			!domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		if meta, ok := wikiLiveMeta(cat, claim.ArgMentionIDs[1]); ok && meta.EffectiveObjectKind() == domain.ObjectKindProcessInstance {
			owners[claim.ArgMentionIDs[1]] = true
		}
	}
	return wikiSortedSet(owners)
}

func wikiBindingForInstance(
	ctx context.Context,
	client *ActorClient,
	pageID, subjectID string,
	pageBindings []wikiProcessBinding,
) (wikiProcessBinding, string, string) {
	var bindings []wikiProcessBinding
	if subjectID == pageID {
		bindings = pageBindings
	} else {
		store := wikiStoreForClient(client)
		if store == nil {
			return wikiProcessBinding{}, "MISSING_PROCESS_BIND", "process instance document store is unavailable"
		}
		doc, err := store.GetWikiDocument(ctx, subjectID, 0)
		if err != nil {
			return wikiProcessBinding{}, "MISSING_PROCESS_BIND", "process instance has no published document binding"
		}
		parsed, _ := collab.ParseWikiMarkdown(doc.ContentMarkdown, nil)
		bindings = wikiProcessBindings(parsed)
	}
	switch len(bindings) {
	case 0:
		return wikiProcessBinding{}, "MISSING_PROCESS_BIND", "role subject requires a bound process definition version"
	case 1:
		return bindings[0], "", ""
	default:
		return wikiProcessBinding{}, "AMBIGUOUS_PROCESS_BIND", "role subject has more than one process definition binding"
	}
}

func wikiValidateProjectedRoleCardinality(
	parsed []collab.ParsedPrimitive,
	retracts []collab.RetractLinkSpec,
	entityID string,
	ledger domain.SpaceLedger,
	maxByKey map[wikiRoleProjectionKey]int,
) []collab.ValidationError {
	retracted := make(map[string]bool)
	for _, spec := range retracts {
		if spec.Kind == collab.RetractClaim {
			retracted[spec.ClaimID] = true
		}
	}
	active := make(map[wikiRoleProjectionKey]int)
	for id, claim := range ledger.Claims {
		if claim.Predicate != domain.RolePredicate || claim.Polarity != domain.PolarityPositive ||
			len(claim.ArgMentionIDs) != domain.RoleArity || !domain.IsClaimActive(ledger, id, 0) || retracted[id] {
			continue
		}
		key := wikiRoleProjectionKey{subject: claim.ArgMentionIDs[0], role: strings.TrimSpace(claim.ArgMentionIDs[1])}
		active[key]++
	}
	added := make(map[wikiRoleProjectionKey][]collab.ParsedPrimitive)
	parsedByKey := make(map[wikiRoleProjectionKey][]collab.ParsedPrimitive)
	for _, p := range parsed {
		if p.Kind != collab.PrimitiveClaim || p.Predicate != domain.RolePredicate ||
			len(p.Args) != domain.RoleArity || p.Negative {
			continue
		}
		key := wikiRoleProjectionKeyForClaim(p, entityID)
		parsedByKey[key] = append(parsedByKey[key], p)
		if p.ClaimID == "" {
			added[key] = append(added[key], p)
		}
	}
	diags := make([]collab.ValidationError, 0)
	for key, claims := range parsedByKey {
		maxCardinality := maxByKey[key]
		if maxCardinality <= 0 {
			maxCardinality = 1
		}
		projected := active[key] + len(added[key])
		if projected <= maxCardinality {
			continue
		}
		offending := added[key]
		if len(offending) == 0 {
			offending = claims
		}
		for _, p := range offending {
			line, col := p.Line, p.Col
			if line < 1 {
				line = 1
			}
			if col < 1 {
				col = 1
			}
			diags = append(diags, collab.ValidationError{
				Line: line, Col: col, Code: "ROLE_CARDINALITY",
				Message: fmt.Sprintf("role %q for subject %q exceeds maximum cardinality %d", key.role, key.subject, maxCardinality),
			})
		}
	}
	sort.Slice(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		return diags[i].Col < diags[j].Col
	})
	return diags
}

func wikiPrepareProcessManifest(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	meta domain.EntityMeta,
	plan *wikiPlan,
	parsed []collab.ParsedPrimitive,
	ownerLedger domain.SpaceLedger,
) *wikiError {
	if plan.ObjectKind != domain.ObjectKindProcessDefinition {
		return nil
	}
	roles, typeRefs, guardNames := wikiManifestRolesAndRefs(plan.PokaYoke.StateMachine, parsed)
	manifest := domain.SemanticManifest{
		ProcessDefID:        plan.EntityID,
		Version:             plan.TargetVersion,
		RoleSpecs:           roles,
		RuleVersions:        map[string]uint64{},
		TypeHierarchy:       domain.NewTypeHierarchy(),
		PredicateSignatures: map[string]domain.PredicateSignature{},
	}
	if werr := wikiAppendGuardClosure(&manifest, plan.EffectiveOntology, guardNames); werr != nil {
		return werr
	}
	manifest.ExecutableDefinitions = append(
		manifest.ExecutableDefinitions,
		wikiStateMachineDefinitions(plan.PokaYoke.StateMachine)...,
	)
	manifest.Imports = wikiManifestImports(cat, meta.OwnerSpacePath)
	plan.ManifestTypeRefs = wikiUniqueSorted(typeRefs)
	hierarchy, werr := wikiCollectTypeHierarchy(ctx, client, cat, meta.OwnerSpacePath, plan, parsed, ownerLedger)
	if werr != nil {
		return werr
	}
	manifest.TypeHierarchy = hierarchy
	typeVersions, werr := wikiResolveManifestTypeVersions(ctx, client, cat, manifest, plan.ManifestTypeRefs, parsed)
	if werr != nil {
		return werr
	}
	manifest.TypeVersions = typeVersions
	plan.Manifest = &manifest
	return nil
}

func wikiResolveManifestTypeVersions(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	manifest domain.SemanticManifest,
	refs []string,
	parsed []collab.ParsedPrimitive,
) (map[string]uint64, *wikiError) {
	ids := wikiManifestTypeIDs(manifest, refs)
	versions := make(map[string]uint64, len(ids))
	store := wikiStoreForClient(client)
	for _, typeID := range ids {
		line, col := wikiTypeReferencePosition(parsed, typeID)
		meta, ok := wikiLiveMeta(cat, typeID)
		if !ok || meta.EffectiveObjectKind() != domain.ObjectKindType {
			return nil, wikiValidationError([]collab.ValidationError{{
				Line: line, Col: col, Code: "UNKNOWN_TYPE",
				Message: fmt.Sprintf("referenced type %q is not registered as an ObjectKindType", typeID),
			}})
		}
		if store == nil {
			return nil, wikiValidationError([]collab.ValidationError{{
				Line: line, Col: col, Code: "UNKNOWN_TYPE",
				Message: fmt.Sprintf("referenced type %q has no resolvable published version", typeID),
			}})
		}
		doc, err := store.GetWikiDocument(ctx, typeID, 0)
		if errors.Is(err, collab.ErrNotFound) || (err == nil && doc.Version == 0) {
			return nil, wikiValidationError([]collab.ValidationError{{
				Line: line, Col: col, Code: "UNKNOWN_TYPE",
				Message: fmt.Sprintf("referenced type %q has no published immutable version", typeID),
			}})
		}
		if err != nil {
			return nil, internalWikiError()
		}
		versions[typeID] = doc.Version
	}
	return versions, nil
}

func wikiTypeReferencePosition(parsed []collab.ParsedPrimitive, typeID string) (int, int) {
	for _, p := range parsed {
		matched := p.EntityID == typeID
		if !matched {
			for _, arg := range p.Args {
				if arg.Kind == collab.PrimitiveArgEntity && arg.Value == typeID {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		line, col := p.Line, p.Col
		if line < 1 {
			line = 1
		}
		if col < 1 {
			col = 1
		}
		return line, col
	}
	return 1, 1
}

func wikiManifestRolesAndRefs(
	ir collab.StateMachineIR,
	parsed []collab.ParsedPrimitive,
) ([]domain.RoleSpec, []string, []string) {
	roles := make([]domain.RoleSpec, 0, len(ir.Roles))
	typeRefs := make([]string, 0)
	guardSet := make(map[string]bool)
	for _, role := range ir.Roles {
		if strings.TrimSpace(role.Name) == "" {
			continue
		}
		roles = append(roles, domain.RoleSpec{
			Name:           role.Name,
			TargetType:     role.TypeID,
			MaxCardinality: 1,
		})
		if role.TypeID != "" {
			typeRefs = append(typeRefs, role.TypeID)
		}
	}
	slices.SortFunc(roles, func(a, b domain.RoleSpec) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, edge := range ir.Edges {
		if edge.EventTypeID != "" {
			typeRefs = append(typeRefs, edge.EventTypeID)
		}
		if guard := strings.TrimSpace(edge.Guard); guard != "" {
			guardSet[guard] = true
		}
	}
	for _, p := range parsed {
		if p.Kind == collab.PrimitiveTypeMeta && p.EntityID != "" {
			typeRefs = append(typeRefs, p.EntityID)
		}
		if p.Kind == collab.PrimitiveSpawn {
			if fields, ok := p.SpawnFields(); ok {
				if fields.EventTypeID != "" {
					typeRefs = append(typeRefs, fields.EventTypeID)
				}
				if guard := strings.TrimSpace(fields.GuardPredicate); guard != "" {
					guardSet[guard] = true
				}
			}
		}
	}
	guardNames := make([]string, 0, len(guardSet))
	for guard := range guardSet {
		guardNames = append(guardNames, guard)
	}
	sort.Strings(guardNames)
	return roles, typeRefs, guardNames
}

type wikiRuleWork struct {
	name     string
	guard    bool
	required bool
}

type wikiRuleOccurrence struct {
	key       string
	canonical string
	base      string
	mapKey    string
	head      string
	rule      domain.RuleDef
}

func wikiOntologyRuleOccurrences(onto domain.EffectiveOntology) []wikiRuleOccurrence {
	keys := make([]string, 0, len(onto.Rules))
	for key := range onto.Rules {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	occurrences := make([]wikiRuleOccurrence, 0, len(keys))
	for _, key := range keys {
		rule := onto.Rules[key]
		if rule.Lifecycle != domain.LifecycleActive {
			continue
		}
		canonical := strings.TrimSpace(rule.ID)
		if canonical == "" {
			canonical = strings.TrimSpace(key)
		}
		if canonical == "" {
			canonical = strings.TrimSpace(rule.HeadPredicate)
		}
		if canonical == "" {
			continue
		}
		base := wikiManifestRuleID(rule)
		if base == "" {
			base = canonical
		}
		head := strings.TrimSpace(rule.HeadPredicate)
		occurrences = append(occurrences, wikiRuleOccurrence{
			key:       canonical + "\x00" + strings.TrimSpace(rule.OriginSpace) + "\x00" + head + "\x00" + strconv.FormatUint(rule.Version, 10),
			canonical: canonical,
			base:      base,
			mapKey:    strings.TrimSpace(key),
			head:      head,
			rule:      rule,
		})
	}
	return occurrences
}

func wikiLookupRuleOccurrences(occurrences []wikiRuleOccurrence, name string) []wikiRuleOccurrence {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	seen := make(map[string]bool)
	matched := make([]wikiRuleOccurrence, 0, 1)
	for _, occurrence := range occurrences {
		if occurrence.base != name && occurrence.canonical != name && occurrence.mapKey != name && occurrence.head != name {
			continue
		}
		if seen[occurrence.key] {
			continue
		}
		seen[occurrence.key] = true
		matched = append(matched, occurrence)
	}
	return matched
}

func wikiAppendGuardClosure(
	manifest *domain.SemanticManifest,
	onto domain.EffectiveOntology,
	guardNames []string,
) *wikiError {
	processed, order, guardKinds, werr := wikiCollectGuardOccurrences(onto, guardNames)
	if werr != nil {
		return werr
	}
	wikiFreezeGuardOccurrences(manifest, onto, processed, order, guardKinds)
	return nil
}

func wikiCollectGuardOccurrences(
	onto domain.EffectiveOntology,
	guardNames []string,
) (map[string]wikiRuleOccurrence, []string, map[string]bool, *wikiError) {
	occurrences := wikiOntologyRuleOccurrences(onto)
	guardSet := make(map[string]bool, len(guardNames))
	queue := make([]wikiRuleWork, 0, len(guardNames)+4)
	for _, guard := range guardNames {
		guardSet[strings.TrimSpace(guard)] = true
		queue = append(queue, wikiRuleWork{name: guard, guard: true, required: true})
	}
	processed := make(map[string]wikiRuleOccurrence)
	order := make([]string, 0)
	guardKinds := make(map[string]bool)
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		next, werr := wikiProcessGuardWork(occurrences, guardSet, processed, &order, guardKinds, item)
		if werr != nil {
			return nil, nil, nil, werr
		}
		queue = append(queue, next...)
	}
	return processed, order, guardKinds, nil
}

func wikiProcessGuardWork(
	occurrences []wikiRuleOccurrence,
	guardSet map[string]bool,
	processed map[string]wikiRuleOccurrence,
	order *[]string,
	guardKinds map[string]bool,
	item wikiRuleWork,
) ([]wikiRuleWork, *wikiError) {
	if strings.TrimSpace(item.name) == "" {
		return nil, nil
	}
	matched := wikiLookupRuleOccurrences(occurrences, item.name)
	if len(matched) == 0 {
		if !item.required {
			return nil, nil
		}
		return nil, wikiValidationError([]collab.ValidationError{{
			Line:    1,
			Col:     1,
			Code:    "UNKNOWN_GUARD",
			Message: fmt.Sprintf("process guard %q is not defined in the effective ontology", item.name),
		}})
	}
	next := make([]wikiRuleWork, 0)
	for _, occurrence := range matched {
		directGuard := item.guard || guardSet[occurrence.base] || guardSet[occurrence.canonical] ||
			guardSet[occurrence.mapKey] || guardSet[occurrence.head] || guardSet[item.name]
		if directGuard {
			guardKinds[occurrence.key] = true
		}
		if _, exists := processed[occurrence.key]; exists {
			continue
		}
		processed[occurrence.key] = occurrence
		*order = append(*order, occurrence.key)
		for _, ref := range wikiRuleReferences(occurrence.rule.MangleClause) {
			if len(wikiLookupRuleOccurrences(occurrences, ref)) > 0 {
				next = append(next, wikiRuleWork{name: ref})
			}
		}
	}
	return next, nil
}

func wikiFreezeGuardOccurrences(
	manifest *domain.SemanticManifest,
	onto domain.EffectiveOntology,
	processed map[string]wikiRuleOccurrence,
	order []string,
	guardKinds map[string]bool,
) {
	baseCounts := make(map[string]int)
	for _, key := range order {
		baseCounts[processed[key].base]++
	}
	usedIDs := make(map[string]bool)
	for _, key := range order {
		occurrence := processed[key]
		frozen := occurrence.rule.ImmutableRule()
		if frozen.Version == 0 {
			frozen.Version = 1
		}
		defID := occurrence.base
		if baseCounts[occurrence.base] > 1 {
			defID = wikiPreferredRuleID(occurrence)
		}
		defID = wikiUniqueRuleID(defID, occurrence, usedIDs)
		usedIDs[defID] = true
		kind := "rule"
		if guardKinds[occurrence.key] {
			kind = "guard"
		}
		ruleCopy := frozen
		manifest.RuleVersions[defID] = frozen.Version
		manifest.ExecutableDefinitions = append(manifest.ExecutableDefinitions, domain.ExecutableDefinition{
			DefinitionID: defID,
			Kind:         kind,
			Predicate:    frozen.HeadPredicate,
			Version:      frozen.Version,
			Rule:         &ruleCopy,
		})
		if term, termOK := wikiLookupOntologyTerm(onto, frozen.HeadPredicate, defID, occurrence.base, occurrence.canonical); termOK {
			sigKey := strings.TrimSpace(frozen.HeadPredicate)
			if sigKey == "" {
				sigKey = defID
			}
			manifest.PredicateSignatures[sigKey] = wikiSignatureForTerm(sigKey, term)
		}
	}
}

func wikiPreferredRuleID(occurrence wikiRuleOccurrence) string {
	if candidate := strings.TrimSpace(occurrence.canonical); candidate != "" {
		return candidate
	}
	return strings.TrimSpace(occurrence.base)
}

func wikiUniqueRuleID(candidate string, occurrence wikiRuleOccurrence, used map[string]bool) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		candidate = strings.TrimSpace(occurrence.base)
	}
	if candidate == "" {
		candidate = occurrence.head
	}
	if !used[candidate] {
		return candidate
	}
	origin := strings.Trim(occurrence.rule.OriginSpace, "/")
	if origin == "" {
		origin = "rule"
	}
	candidate = origin + ":" + occurrence.base
	if !used[candidate] {
		return candidate
	}
	candidate = fmt.Sprintf("%s#%d", candidate, occurrence.rule.Version)
	for suffix := 2; used[candidate]; suffix++ {
		candidate = fmt.Sprintf("%s#%d-%d", origin+":"+occurrence.base, occurrence.rule.Version, suffix)
	}
	return candidate
}

func wikiManifestRuleID(rule domain.RuleDef) string {
	id := strings.TrimSpace(rule.ID)
	if id == "" {
		return strings.TrimSpace(rule.HeadPredicate)
	}
	for _, prefix := range []string{"rule:", "guard:"} {
		if strings.HasPrefix(id, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(id, prefix))
		}
	}
	if strings.HasPrefix(id, "/") {
		if idx := strings.LastIndex(id, ":"); idx >= 0 && idx+1 < len(id) {
			id = id[idx+1:]
		}
		if idx := strings.Index(id, "#"); idx > 0 {
			id = id[:idx]
		}
	}
	if id != "" {
		return id
	}
	return strings.TrimSpace(rule.HeadPredicate)
}

func wikiSignatureForTerm(name string, term domain.TermDef) domain.PredicateSignature {
	roles := slices.Clone(term.Roles)
	argTypes := make([]string, len(roles))
	for i, role := range roles {
		argTypes[i] = role.EntityKind
	}
	return domain.PredicateSignature{
		Predicate: name,
		Arity:     len(roles),
		ArgTypes:  argTypes,
		Roles:     roles,
	}
}

func wikiStateMachineDefinitions(ir collab.StateMachineIR) []domain.ExecutableDefinition {
	out := make([]domain.ExecutableDefinition, 0, len(ir.Nodes)+len(ir.Edges))
	for _, node := range ir.Nodes {
		if node.Ghost || strings.TrimSpace(node.ID) == "" {
			continue
		}
		clause := fmt.Sprintf("state(%q).", node.ID)
		if node.Initial {
			clause = fmt.Sprintf("state(%q, %q).", node.ID, "initial")
		}
		out = append(out, domain.ExecutableDefinition{
			DefinitionID: "state:" + node.ID,
			Kind:         "state",
			Predicate:    "state",
			Clause:       clause,
		})
	}
	for _, edge := range ir.Edges {
		if strings.TrimSpace(edge.ID) == "" {
			continue
		}
		clause := fmt.Sprintf(
			"transition(%s, %s, %s, %q, %q, %q).",
			edge.ID, edge.From, edge.To, edge.EventTypeID, edge.Guard, strings.Join(edge.MatchRoles, ","),
		)
		out = append(out, domain.ExecutableDefinition{
			DefinitionID: "transition:" + edge.ID,
			Kind:         "transition",
			Predicate:    "transition",
			Clause:       clause,
		})
	}
	return out
}

func wikiManifestImports(cat domain.CatalogState, ownerSpace string) []domain.ManifestImportAlias {
	node, ok := cat.Spaces[ownerSpace]
	if !ok {
		return nil
	}
	usedAliases := make(map[string]bool)
	entries := make([]domain.ManifestImportAlias, 0, len(node.Imports))
	for _, imp := range node.Imports {
		norm, err := domain.NormalizeSpacePath(imp.SpacePath)
		if err != nil {
			continue
		}
		alias := strings.Trim(norm, "/")
		if alias == "" {
			alias = "root"
		}
		alias = strings.ReplaceAll(alias, "/", "-")
		baseAlias := alias
		for suffix := 2; usedAliases[alias]; suffix++ {
			alias = fmt.Sprintf("%s-%d", baseAlias, suffix)
		}
		usedAliases[alias] = true
		entry := domain.ManifestImportAlias{Alias: alias, TargetSpacePath: norm}
		if len(imp.PredicateAliases) > 0 {
			entry.PredicateAliases = make(map[string]string, len(imp.PredicateAliases))
			for k, v := range imp.PredicateAliases {
				entry.PredicateAliases[k] = v
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Alias < entries[j].Alias
	})
	return entries
}

type wikiTypeHierarchyBuilder struct {
	hierarchy         domain.TypeHierarchy
	seenEdges         map[string]bool
	ids               map[string]bool
	includeInstanceOf bool
}

func newWikiTypeHierarchyBuilder(includeInstanceOf bool) *wikiTypeHierarchyBuilder {
	return &wikiTypeHierarchyBuilder{
		hierarchy:         domain.NewTypeHierarchy(),
		seenEdges:         make(map[string]bool),
		ids:               make(map[string]bool),
		includeInstanceOf: includeInstanceOf,
	}
}

func (b *wikiTypeHierarchyBuilder) addID(id string) {
	if strings.TrimSpace(id) != "" {
		b.ids[id] = true
	}
}

func (b *wikiTypeHierarchyBuilder) addEdge(predicate, left, right string) *wikiError {
	if left == "" || right == "" {
		return nil
	}
	if predicate == "instance_of" && !b.includeInstanceOf {
		return nil
	}
	key := predicate + "\x00" + left + "\x00" + right
	if b.seenEdges[key] {
		return nil
	}
	b.seenEdges[key] = true
	var err error
	if predicate == "subtype_of" {
		err = b.hierarchy.AddSubtypeOf(left, right)
	} else {
		err = b.hierarchy.AddInstanceOf(left, right)
	}
	if err != nil {
		return wikiValidationError([]collab.ValidationError{{
			Line:    1,
			Col:     1,
			Code:    "TYPE_HIERARCHY_INVALID",
			Message: err.Error(),
		}})
	}
	return nil
}

func wikiCollectTypeHierarchy(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	ownerSpace string,
	plan *wikiPlan,
	parsed []collab.ParsedPrimitive,
	ownerLedger domain.SpaceLedger,
) (domain.TypeHierarchy, *wikiError) {
	return wikiCollectTypeHierarchyInternal(ctx, client, cat, ownerSpace, plan, parsed, ownerLedger, false)
}

func wikiCollectLiveTypeHierarchy(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	ownerSpace string,
	objectID string,
	targetTypes []string,
	ownerLedger domain.SpaceLedger,
) (domain.TypeHierarchy, *wikiError) {
	refs := make([]string, 0, len(targetTypes)+1)
	if strings.TrimSpace(objectID) != "" {
		refs = append(refs, objectID)
	}
	refs = append(refs, targetTypes...)
	plan := &wikiPlan{ManifestTypeRefs: wikiUniqueSorted(refs)}
	return wikiCollectTypeHierarchyInternal(ctx, client, cat, ownerSpace, plan, nil, ownerLedger, true)
}

func wikiCollectTypeHierarchyInternal(
	ctx context.Context,
	client *ActorClient,
	cat domain.CatalogState,
	ownerSpace string,
	plan *wikiPlan,
	parsed []collab.ParsedPrimitive,
	ownerLedger domain.SpaceLedger,
	includeInstanceOf bool,
) (domain.TypeHierarchy, *wikiError) {
	builder := newWikiTypeHierarchyBuilder(includeInstanceOf)
	for _, ref := range plan.ManifestTypeRefs {
		builder.addID(ref)
	}
	for _, p := range parsed {
		builder.addID(p.EntityID)
		for _, arg := range p.Args {
			if arg.Kind == collab.PrimitiveArgEntity {
				builder.addID(arg.Value)
			}
		}
	}
	spaces := wikiSchemaSpaces(cat, ownerSpace, plan.ManifestTypeRefs, parsed)
	ledgers := map[string]domain.SpaceLedger{ownerSpace: ownerLedger}
	for _, spacePath := range spaces {
		ledger, ok := ledgers[spacePath]
		if !ok {
			state, err := client.rawState(ctx, spacePath)
			if err != nil || state == nil {
				continue
			}
			ledger = state.Ledger
			ledgers[spacePath] = ledger
		}
		if werr := wikiAddLedgerTypeEdges(builder, ledger); werr != nil {
			return domain.TypeHierarchy{}, werr
		}
	}
	for round := 0; round < 8; round++ {
		idList := wikiSortedSet(builder.ids)
		if len(idList) == 0 || len(spaces) == 0 {
			break
		}
		before := len(builder.ids)
		if werr := wikiQuerySchemaTypeRound(ctx, client, spaces, idList, builder); werr != nil {
			return domain.TypeHierarchy{}, werr
		}
		if len(builder.ids) == before {
			break
		}
	}
	return builder.hierarchy, nil
}

func wikiAddLedgerTypeEdges(builder *wikiTypeHierarchyBuilder, ledger domain.SpaceLedger) *wikiError {
	for _, id := range slices.Sorted(maps.Keys(ledger.Claims)) {
		claim := ledger.Claims[id]
		if claim.Predicate != "instance_of" && claim.Predicate != "subtype_of" {
			continue
		}
		if claim.Polarity != domain.PolarityPositive || len(claim.ArgMentionIDs) != 2 ||
			!domain.IsClaimActive(ledger, id, 0) {
			continue
		}
		builder.addID(claim.ArgMentionIDs[0])
		builder.addID(claim.ArgMentionIDs[1])
		if werr := builder.addEdge(claim.Predicate, claim.ArgMentionIDs[0], claim.ArgMentionIDs[1]); werr != nil {
			return werr
		}
	}
	return nil
}

func wikiQuerySchemaTypeRound(
	ctx context.Context,
	client *ActorClient,
	spaces, idList []string,
	builder *wikiTypeHierarchyBuilder,
) *wikiError {
	for _, spacePath := range spaces {
		cursor := ""
		for page := 0; page < 16; page++ {
			resp, err := client.QuerySchemaDependencies(ctx, spacePath, space.QuerySchemaDepsReq{
				EntityIDs: idList,
				Limit:     200,
				Cursor:    cursor,
			})
			if err != nil || resp == nil {
				break
			}
			for _, fact := range resp.Facts {
				if fact.Polarity != domain.PolarityPositive || len(fact.Args) != 2 ||
					(fact.Predicate != "instance_of" && fact.Predicate != "subtype_of") {
					continue
				}
				builder.addID(fact.Args[0])
				builder.addID(fact.Args[1])
				if werr := builder.addEdge(fact.Predicate, fact.Args[0], fact.Args[1]); werr != nil {
					return werr
				}
			}
			if !resp.Truncated || resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
		}
	}
	return nil
}

func wikiSchemaSpaces(
	cat domain.CatalogState,
	ownerSpace string,
	typeRefs []string,
	parsed []collab.ParsedPrimitive,
) []string {
	seen := make(map[string]bool)
	spaces := make([]string, 0)
	work := make([]string, 0)
	add := func(path string) {
		norm, err := domain.NormalizeSpacePath(path)
		if err != nil || seen[norm] {
			return
		}
		seen[norm] = true
		spaces = append(spaces, norm)
		work = append(work, norm)
	}
	add(ownerSpace)
	for len(work) > 0 {
		spacePath := work[0]
		work = work[1:]
		node, ok := cat.Spaces[spacePath]
		if !ok {
			continue
		}
		for _, imp := range node.Imports {
			add(imp.SpacePath)
		}
	}
	for _, ref := range typeRefs {
		if meta, ok := wikiLiveMeta(cat, ref); ok {
			add(meta.OwnerSpacePath)
		}
	}
	for _, p := range parsed {
		if meta, ok := wikiLiveMeta(cat, p.EntityID); ok {
			add(meta.OwnerSpacePath)
		}
		for _, arg := range p.Args {
			if arg.Kind == collab.PrimitiveArgEntity {
				if meta, ok := wikiLiveMeta(cat, arg.Value); ok {
					add(meta.OwnerSpacePath)
				}
			}
		}
	}
	sort.Strings(spaces)
	return spaces
}

func wikiRegisterProcessManifest(
	ctx context.Context,
	client *ActorClient,
	candidate domain.SemanticManifest,
) error {
	if latest, err := client.GetManifest(ctx, catalog.GetManifestReq{ProcessDefID: candidate.ProcessDefID}); err == nil && latest != nil {
		compare := candidate.Clone()
		compare.Version = latest.Manifest.Version
		compare.SemanticDigest = ""
		if digest, derr := compare.ComputeSemanticDigest(); derr == nil && digest == latest.Manifest.SemanticDigest {
			return nil
		}
		if candidate.Version <= latest.Manifest.Version {
			candidate.Version = latest.Manifest.Version + 1
		}
	}
	built, err := domain.BuildSemanticManifest(candidate)
	if err != nil {
		return err
	}
	_, err = client.RegisterManifest(ctx, catalog.RegisterManifestReq{Manifest: built})
	return err
}

func wikiManifestTypeIDs(manifest domain.SemanticManifest, refs []string) []string {
	set := make(map[string]bool)
	add := func(id string) {
		if strings.TrimSpace(id) != "" {
			set[id] = true
		}
	}
	for _, ref := range refs {
		add(ref)
	}
	for _, spec := range manifest.RoleSpecs {
		for _, target := range spec.AllowedTargetTypes() {
			add(target)
		}
	}
	for _, types := range manifest.TypeHierarchy.InstanceOf() {
		for _, typeID := range types {
			add(typeID)
		}
	}
	for subtype, supers := range manifest.TypeHierarchy.SubtypeOf() {
		add(subtype)
		for _, super := range supers {
			add(super)
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func wikiUniqueSorted(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func wikiSortedSet(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
