package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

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

func (e *wikiError) Error() string {
	return e.Code + ": " + e.Message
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
}

var wikiSystemPrincipal = protocol.CallerPrincipal{Kind: protocol.PrincipalSystem, IdentityID: "system:wiki"}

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

	parsed, parseDiags := collab.ParseWikiMarkdown(markdown, nil)
	diags := make([]collab.ValidationError, 0, len(parseDiags))
	for _, d := range parseDiags {
		diags = append(diags, normalizeWikiDiag(d))
	}
	if len(diags) > 0 {
		return nil, wikiValidationError(diags)
	}

	var baseParsed []collab.ParsedPrimitive
	if baseDoc != nil && strings.TrimSpace(baseDoc.ContentMarkdown) != "" {
		baseParsed, _ = collab.ParseWikiMarkdown(baseDoc.ContentMarkdown, nil)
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

	plan := &wikiPlan{
		EntityID:       entityID,
		OwnerSpacePath: ownerSpace,
		BaseVersion:    baseVersion,
		TargetVersion:  targetVersion,
		Layers:         layers,
		Primitives:     make([]collab.ParsedPrimitive, len(parsed)),
		PendingAdds:    make([]collab.PendingLedgerAddSpec, 0),
	}
	copy(plan.Primitives, parsed)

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
			selfKind := wikiEntityKind(entityID)
			targetKind := wikiEntityKind(targetMeta.EntityID)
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
			roleOK := true
			argValues := make([]string, len(p.Args))
			scalarIndexes := make([]int, 0)
			for ai, arg := range p.Args {
				role := term.Roles[ai]
				switch arg.Kind {
				case collab.PrimitiveArgSelf:
					if !wikiRoleAcceptsKind(role.EntityKind, wikiEntityKind(entityID)) {
						roleOK = false
					}
					argValues[ai] = entityID
				case collab.PrimitiveArgEntity:
					targetMeta, targetOK := wikiLiveMeta(cat, arg.Value)
					if !targetOK || !wikiCanReadEntity(cat, acting, arg.Value) {
						roleOK = false
						break
					}
					if !wikiRoleAcceptsKind(role.EntityKind, wikiEntityKind(targetMeta.EntityID)) {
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
	plan.BackfilledMarkdown = backfilled
	return plan, nil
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
		for _, existing := range ledger.Tombstones {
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
