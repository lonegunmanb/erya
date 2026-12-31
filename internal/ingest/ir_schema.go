package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	extractedActionNewEntity        = "NEW_ENTITY"
	extractedActionAppendExisting   = "APPEND_EXISTING"
	extractedActionAmbiguousMention = "AMBIGUOUS_MENTION"

	irPolaritySupport = "SUPPORT"
	irPolarityRefute  = "REFUTE"

	irRelationOutgoing = "->"
	irRelationIncoming = "<-"
)

type ExtractedSource struct {
	SourceID    string                  `json:"source_id"`
	SourceKind  domain.SourceKind       `json:"source_kind,omitempty"`
	BlobID      string                  `json:"blob_id,omitempty"`
	ExternalURL string                  `json:"external_url,omitempty"`
	Excerpt     string                  `json:"excerpt"`
	Timestamps  []domain.MediaTimestamp `json:"timestamps,omitempty"`
}

type ExtractedEntity struct {
	Action              string            `json:"action"`
	EntityID            string            `json:"entity_id,omitempty"`
	SurfaceText         string            `json:"surface_text,omitempty"`
	ObjectKind          domain.ObjectKind `json:"object_kind,omitempty"`
	EntityKind          string            `json:"entity_kind,omitempty"`
	SourceRef           string            `json:"source_ref,omitempty"`
	PossiblySameTargets []string          `json:"possibly_same_targets,omitempty"`
}

type ExtractedArg struct {
	EntityID string `json:"entity_id,omitempty"`
	Scalar   string `json:"scalar,omitempty"`
}

type ExtractedClaim struct {
	Predicate  string                  `json:"predicate"`
	Args       []ExtractedArg          `json:"args"`
	Polarity   string                  `json:"polarity"`
	SourceRef  string                  `json:"source_ref"`
	Excerpt    string                  `json:"excerpt"`
	Timestamps []domain.MediaTimestamp `json:"timestamps,omitempty"`
}

type ExtractedRelation struct {
	Predicate       string `json:"predicate"`
	Dir             string `json:"dir"`
	Polarity        string `json:"polarity"`
	SubjectEntityID string `json:"subject_entity_id,omitempty"`
	TargetSpacePath string `json:"target_space_path,omitempty"`
	TargetEntityID  string `json:"target_entity_id"`
	SourceRef       string `json:"source_ref"`
	Excerpt         string `json:"excerpt"`
}

type ExtractionIR struct {
	Sources       []ExtractedSource   `json:"sources"`
	Entities      []ExtractedEntity   `json:"entities"`
	Claims        []ExtractedClaim    `json:"claims"`
	Relations     []ExtractedRelation `json:"relations"`
	ProposedTerms []domain.TermDef    `json:"proposed_terms,omitempty"`
	ProposedRules []domain.RuleDef    `json:"proposed_rules,omitempty"`
}

// ParseAndValidateExtractionIR strictly decodes and validates a harness
// extraction IR payload. On any error it returns the zero ExtractionIR.
func ParseAndValidateExtractionIR(raw []byte, effectiveOnto domain.EffectiveOntology) (ExtractionIR, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ExtractionIR{}, fmt.Errorf("%w: extraction IR must be a JSON object", domain.ErrInvalidInput)
	}
	if err := rejectDuplicateJSONMembers(trimmed); err != nil {
		return ExtractionIR{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var ir ExtractionIR
	if err := decoder.Decode(&ir); err != nil {
		return ExtractionIR{}, fmt.Errorf("%w: decode extraction IR: %w", domain.ErrInvalidInput, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ExtractionIR{}, fmt.Errorf("%w: extraction IR contains trailing JSON data", domain.ErrInvalidInput)
	}
	if err := validateAndNormalizeExtractionIR(&ir, effectiveOnto); err != nil {
		return ExtractionIR{}, err
	}
	return ir, nil
}

func rejectDuplicateJSONMembers(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := walkJSONValue(decoder); err != nil {
		return fmt.Errorf("%w: decode extraction IR: %w", domain.ErrInvalidInput, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%w: extraction IR contains trailing JSON data", domain.ErrInvalidInput)
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkJSONObject(decoder)
	case '[':
		return walkJSONArray(decoder)
	default:
		return fmt.Errorf("unexpected JSON delimiter %v", delim)
	}
}

func walkJSONObject(decoder *json.Decoder) error {
	seen := make(map[string]bool)
	for decoder.More() {
		key, err := decodeJSONMemberName(decoder)
		if err != nil {
			return err
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON member %q", key)
		}
		seen[key] = true
		if err := walkJSONValue(decoder); err != nil {
			return err
		}
	}
	return expectJSONEnd(decoder, '}', "object")
}

func decodeJSONMemberName(decoder *json.Decoder) (string, error) {
	keyToken, err := decoder.Token()
	if err != nil {
		return "", err
	}
	key, ok := keyToken.(string)
	if !ok {
		return "", fmt.Errorf("object member name must be a string")
	}
	return key, nil
}

func walkJSONArray(decoder *json.Decoder) error {
	for decoder.More() {
		if err := walkJSONValue(decoder); err != nil {
			return err
		}
	}
	return expectJSONEnd(decoder, ']', "array")
}

func expectJSONEnd(decoder *json.Decoder, want json.Delim, label string) error {
	end, err := decoder.Token()
	if err != nil {
		return err
	}
	if end != want {
		return fmt.Errorf("expected %s end", label)
	}
	return nil
}

func irPolarity(raw string) (domain.Polarity, error) {
	switch strings.TrimSpace(raw) {
	case irPolaritySupport:
		return domain.PolarityPositive, nil
	case irPolarityRefute:
		return domain.PolarityNegative, nil
	default:
		return "", fmt.Errorf("%w: extraction polarity %q must be SUPPORT or REFUTE", domain.ErrInvalidInput, raw)
	}
}

func normalizeOntologyName(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func validateAndNormalizeExtractionIR(ir *ExtractionIR, effectiveOnto domain.EffectiveOntology) error {
	if ir == nil {
		return fmt.Errorf("%w: extraction IR must not be nil", domain.ErrInvalidInput)
	}
	sources, err := validateExtractionSources(ir)
	if err != nil {
		return err
	}
	if err := validateExtractionEntities(ir, sources); err != nil {
		return err
	}
	if err := validateExtractionClaims(ir, sources); err != nil {
		return err
	}
	if err := validateExtractionRelations(ir, sources); err != nil {
		return err
	}
	if err := validateProposedTerms(ir, effectiveOnto); err != nil {
		return err
	}
	return validateProposedRules(ir, effectiveOnto)
}

func validateExtractionSources(ir *ExtractionIR) (map[string]bool, error) {
	sources := make(map[string]bool, len(ir.Sources))
	for i := range ir.Sources {
		src := &ir.Sources[i]
		src.SourceID = strings.TrimSpace(src.SourceID)
		src.BlobID = strings.TrimSpace(src.BlobID)
		src.ExternalURL = strings.TrimSpace(src.ExternalURL)
		if src.SourceID == "" {
			return nil, fmt.Errorf("%w: extraction source %d is missing source_id", domain.ErrInvalidInput, i)
		}
		if sources[src.SourceID] {
			return nil, fmt.Errorf("%w: duplicate extraction source_id %q", domain.ErrInvalidInput, src.SourceID)
		}
		sources[src.SourceID] = true
		if strings.TrimSpace(src.Excerpt) == "" {
			return nil, fmt.Errorf("%w: extraction source %q is missing excerpt", domain.ErrInvalidInput, src.SourceID)
		}
		if src.SourceKind == "" {
			src.SourceKind = domain.SourceDirectRecord
		}
		switch src.SourceKind {
		case domain.SourceDirectRecord, domain.SourceFirsthandWitness, domain.SourceHearsayRepost:
		default:
			return nil, fmt.Errorf("%w: extraction source %q has unsupported source_kind %q", domain.ErrInvalidInput, src.SourceID, src.SourceKind)
		}
	}
	return sources, nil
}

func validateExtractionEntities(ir *ExtractionIR, sources map[string]bool) error {
	declaredEntities := make(map[string]string, len(ir.Entities))
	for i := range ir.Entities {
		if err := validateExtractionEntity(&ir.Entities[i], i, declaredEntities, sources); err != nil {
			return err
		}
	}
	return nil
}

func validateExtractionEntity(ent *ExtractedEntity, index int, declaredEntities map[string]string, sources map[string]bool) error {
	ent.Action = strings.TrimSpace(ent.Action)
	ent.EntityID = strings.TrimSpace(ent.EntityID)
	ent.EntityKind = strings.TrimSpace(ent.EntityKind)
	ent.SourceRef = strings.TrimSpace(ent.SourceRef)
	switch ent.Action {
	case extractedActionNewEntity, extractedActionAppendExisting:
		if ent.EntityID == "" {
			return fmt.Errorf("%w: extraction entity %d (%s) is missing entity_id", domain.ErrInvalidInput, index, ent.Action)
		}
		if ent.Action == extractedActionNewEntity && strings.TrimSpace(ent.SurfaceText) == "" {
			ent.SurfaceText = ent.EntityID
		}
		if previous, ok := declaredEntities[ent.EntityID]; ok && previous != ent.Action {
			return fmt.Errorf("%w: extraction entity %q has conflicting actions %s and %s", domain.ErrInvalidInput, ent.EntityID, previous, ent.Action)
		}
		declaredEntities[ent.EntityID] = ent.Action
	case extractedActionAmbiguousMention:
		if strings.TrimSpace(ent.SurfaceText) == "" {
			return fmt.Errorf("%w: ambiguous mention %d is missing surface_text", domain.ErrInvalidInput, index)
		}
		if ent.SourceRef != "" && !sources[ent.SourceRef] {
			return fmt.Errorf("%w: ambiguous mention %d references unknown source_ref %q", domain.ErrInvalidInput, index, ent.SourceRef)
		}
		if err := normalizeAmbiguousMentionTargets(ent, index); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: extraction entity %d has unsupported action %q", domain.ErrInvalidInput, index, ent.Action)
	}
	if ent.Action == extractedActionNewEntity || ent.ObjectKind != "" {
		kind, err := domain.NormalizeObjectKind(ent.ObjectKind)
		if err != nil {
			return fmt.Errorf("%w: extraction entity %q: %w", domain.ErrInvalidInput, ent.EntityID, err)
		}
		ent.ObjectKind = kind
	}
	return nil
}

func normalizeAmbiguousMentionTargets(ent *ExtractedEntity, index int) error {
	seen := make(map[string]bool, len(ent.PossiblySameTargets))
	for j, target := range ent.PossiblySameTargets {
		trimmed := strings.TrimSpace(target)
		if trimmed == "" {
			return fmt.Errorf("%w: ambiguous mention %q has blank possibly_same_targets[%d]", domain.ErrInvalidInput, ent.SurfaceText, j)
		}
		if seen[trimmed] {
			return fmt.Errorf("%w: ambiguous mention %q repeats possibly_same_targets[%d] %q", domain.ErrInvalidInput, ent.SurfaceText, j, trimmed)
		}
		seen[trimmed] = true
		ent.PossiblySameTargets[j] = trimmed
	}
	return nil
}

func validateExtractionClaims(ir *ExtractionIR, sources map[string]bool) error {
	for i := range ir.Claims {
		if err := validateExtractionClaim(&ir.Claims[i], i, sources); err != nil {
			return err
		}
	}
	return nil
}

func validateExtractionClaim(claim *ExtractedClaim, index int, sources map[string]bool) error {
	claim.Predicate = strings.TrimSpace(claim.Predicate)
	claim.SourceRef = strings.TrimSpace(claim.SourceRef)
	if claim.Predicate == "" {
		return fmt.Errorf("%w: extraction claim %d is missing predicate", domain.ErrInvalidInput, index)
	}
	if len(claim.Args) == 0 {
		return fmt.Errorf("%w: extraction claim %d for predicate %q has no args", domain.ErrInvalidInput, index, claim.Predicate)
	}
	for j := range claim.Args {
		arg := &claim.Args[j]
		arg.EntityID = strings.TrimSpace(arg.EntityID)
		if arg.EntityID == "" && arg.Scalar == "" {
			return fmt.Errorf("%w: extraction claim %d arg %d is empty", domain.ErrInvalidInput, index, j)
		}
		if arg.EntityID != "" && arg.Scalar != "" {
			return fmt.Errorf("%w: extraction claim %d arg %d cannot set both entity_id and scalar", domain.ErrInvalidInput, index, j)
		}
		if arg.EntityID == "" {
			if strings.TrimSpace(arg.Scalar) == "" {
				return fmt.Errorf("%w: extraction claim %d arg %d scalar must not be blank", domain.ErrInvalidInput, index, j)
			}
			if strings.ContainsAny(arg.Scalar, "\r\n") {
				return fmt.Errorf("%w: extraction claim %d arg %d scalar contains unsupported line break", domain.ErrInvalidInput, index, j)
			}
		}
	}
	if _, err := irPolarity(claim.Polarity); err != nil {
		return fmt.Errorf("extraction claim %d: %w", index, err)
	}
	if claim.SourceRef == "" || !sources[claim.SourceRef] {
		return fmt.Errorf("%w: extraction claim %d references unknown source_ref %q", domain.ErrInvalidInput, index, claim.SourceRef)
	}
	if strings.TrimSpace(claim.Excerpt) == "" {
		return fmt.Errorf("%w: extraction claim %d is missing excerpt", domain.ErrInvalidInput, index)
	}
	return nil
}

func validateExtractionRelations(ir *ExtractionIR, sources map[string]bool) error {
	for i := range ir.Relations {
		if err := validateExtractionRelation(&ir.Relations[i], i, sources); err != nil {
			return err
		}
	}
	return nil
}

func validateExtractionRelation(rel *ExtractedRelation, index int, sources map[string]bool) error {
	rel.Predicate = strings.TrimSpace(rel.Predicate)
	rel.Dir = strings.TrimSpace(rel.Dir)
	rel.SourceRef = strings.TrimSpace(rel.SourceRef)
	rel.SubjectEntityID = strings.TrimSpace(rel.SubjectEntityID)
	rel.TargetEntityID = strings.TrimSpace(rel.TargetEntityID)
	if rel.Predicate == "" {
		return fmt.Errorf("%w: extraction relation %d is missing predicate", domain.ErrInvalidInput, index)
	}
	if rel.Dir != irRelationOutgoing && rel.Dir != irRelationIncoming {
		return fmt.Errorf("%w: extraction relation %d dir %q must be -> or <-", domain.ErrInvalidInput, index, rel.Dir)
	}
	if _, err := irPolarity(rel.Polarity); err != nil {
		return fmt.Errorf("extraction relation %d: %w", index, err)
	}
	if rel.TargetEntityID == "" {
		return fmt.Errorf("%w: extraction relation %d is missing target_entity_id", domain.ErrInvalidInput, index)
	}
	if rel.TargetSpacePath != "" {
		normalized, err := domain.NormalizeSpacePath(rel.TargetSpacePath)
		if err != nil {
			return fmt.Errorf("%w: extraction relation %d target_space_path: %w", domain.ErrInvalidInput, index, err)
		}
		rel.TargetSpacePath = normalized
	}
	if rel.SourceRef == "" || !sources[rel.SourceRef] {
		return fmt.Errorf("%w: extraction relation %d references unknown source_ref %q", domain.ErrInvalidInput, index, rel.SourceRef)
	}
	if strings.TrimSpace(rel.Excerpt) == "" {
		return fmt.Errorf("%w: extraction relation %d is missing excerpt", domain.ErrInvalidInput, index)
	}
	return nil
}

func validateProposedTerms(ir *ExtractionIR, effectiveOnto domain.EffectiveOntology) error {
	existingTerms, entityKinds := collectExistingOntologyTerms(effectiveOnto)
	if err := validateProposedTermDeclarations(ir, existingTerms, entityKinds); err != nil {
		return err
	}
	return validateProposedPredicateRoles(ir, entityKinds)
}

func collectExistingOntologyTerms(effectiveOnto domain.EffectiveOntology) (map[string]bool, map[string]bool) {
	existingTerms := make(map[string]bool, len(effectiveOnto.Terms))
	entityKinds := make(map[string]bool, len(effectiveOnto.Terms))
	for key, term := range effectiveOnto.Terms {
		if normalized := normalizeOntologyName(key); normalized != "" {
			existingTerms[normalized] = true
		}
		if normalized := normalizeOntologyName(term.Name); normalized != "" {
			existingTerms[normalized] = true
		}
		if term.Kind == domain.TermEntityKind && term.Lifecycle != domain.LifecycleDeprecated {
			if name := strings.TrimSpace(term.Name); name != "" {
				entityKinds[name] = true
			} else if name := strings.TrimSpace(key); name != "" {
				entityKinds[name] = true
			}
		}
	}
	return existingTerms, entityKinds
}

func validateProposedTermDeclarations(ir *ExtractionIR, existingTerms, entityKinds map[string]bool) error {
	seenTerms := make(map[string]bool, len(ir.ProposedTerms))
	for i := range ir.ProposedTerms {
		term := &ir.ProposedTerms[i]
		term.Name = strings.TrimSpace(term.Name)
		if term.Name == "" {
			return fmt.Errorf("%w: proposed term %d is missing name", domain.ErrInvalidInput, i)
		}
		if !isValidIngestOntologyIdentifier(term.Name) {
			return fmt.Errorf("%w: proposed term %q is not a valid ontology identifier", domain.ErrInvalidInput, term.Name)
		}
		if term.Kind != domain.TermEntityKind && term.Kind != domain.TermPredicate {
			return fmt.Errorf("%w: proposed term %q has unsupported kind %q", domain.ErrInvalidInput, term.Name, term.Kind)
		}
		if term.Lifecycle == "" {
			term.Lifecycle = domain.LifecycleActive
		}
		if term.Lifecycle != domain.LifecycleActive {
			return fmt.Errorf("%w: proposed term %q must be %s", domain.ErrInvalidInput, term.Name, domain.LifecycleActive)
		}
		if term.BoundCaseID != "" {
			return fmt.Errorf("%w: proposed term %q is ACTIVE and must not be case-bound", domain.ErrInvalidInput, term.Name)
		}
		if term.Version == 0 {
			term.Version = 1
		}
		normalized := normalizeOntologyName(term.Name)
		if existingTerms[normalized] {
			return fmt.Errorf("%w: proposed term %q conflicts with an existing ontology term", domain.ErrInvalidInput, term.Name)
		}
		if seenTerms[normalized] {
			return fmt.Errorf("%w: duplicate proposed term %q", domain.ErrInvalidInput, term.Name)
		}
		seenTerms[normalized] = true
		if term.Kind == domain.TermEntityKind {
			if len(term.Roles) != 0 {
				return fmt.Errorf("%w: proposed entity kind %q must not declare roles", domain.ErrInvalidInput, term.Name)
			}
			entityKinds[term.Name] = true
		}
	}
	return nil
}

func validateProposedPredicateRoles(ir *ExtractionIR, entityKinds map[string]bool) error {
	for i := range ir.ProposedTerms {
		term := &ir.ProposedTerms[i]
		if term.Kind != domain.TermPredicate {
			continue
		}
		if len(term.Roles) == 0 {
			return fmt.Errorf("%w: proposed predicate %q must declare at least one role", domain.ErrInvalidInput, term.Name)
		}
		roleNames := make(map[string]bool, len(term.Roles))
		for j := range term.Roles {
			role := &term.Roles[j]
			if err := validateProposedPredicateRole(term.Name, j, role, roleNames, entityKinds); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateProposedPredicateRole(termName string, roleIndex int, role *domain.RoleDef, roleNames, entityKinds map[string]bool) error {
	role.Name = strings.TrimSpace(role.Name)
	role.EntityKind = strings.TrimSpace(role.EntityKind)
	if role.Name == "" {
		return fmt.Errorf("%w: proposed predicate %q role %d is missing name", domain.ErrInvalidInput, termName, roleIndex)
	}
	if !isValidIngestOntologyIdentifier(role.Name) {
		return fmt.Errorf("%w: proposed predicate %q role %q is not a valid ontology identifier", domain.ErrInvalidInput, termName, role.Name)
	}
	if roleNames[role.Name] {
		return fmt.Errorf("%w: proposed predicate %q has duplicate role %q", domain.ErrInvalidInput, termName, role.Name)
	}
	roleNames[role.Name] = true
	if isScalarRoleKind(role.EntityKind) {
		return nil
	}
	if !isValidIngestOntologyIdentifier(role.EntityKind) || !entityKinds[role.EntityKind] {
		return fmt.Errorf("%w: proposed predicate %q role %q references unknown entity kind %q", domain.ErrInvalidInput, termName, role.Name, role.EntityKind)
	}
	return nil
}

func isValidIngestOntologyIdentifier(name string) bool {
	if name == "" {
		return false
	}
	first := name[0]
	if first < 'a' || first > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' {
			continue
		}
		return false
	}
	return true
}

func validateProposedRules(ir *ExtractionIR, effectiveOnto domain.EffectiveOntology) error {
	existingRules := existingRuleNames(effectiveOnto)
	terms := effectiveTermsWithProposals(effectiveOnto, ir)
	existingRuleDefs := existingRuleDefinitions(effectiveOnto)
	seenRules := make(map[string]bool, len(ir.ProposedRules))
	for i := range ir.ProposedRules {
		rule := &ir.ProposedRules[i]
		if err := validateProposedRuleIdentity(rule, i, existingRules, seenRules); err != nil {
			return err
		}
		headPredicate, headArity, err := domain.ValidateMangleRuleClause(rule.MangleClause, terms, existingRuleDefs)
		if err != nil {
			return fmt.Errorf("%w: proposed rule %q: %w", domain.ErrInvalidInput, rule.ID, err)
		}
		rule.HeadPredicate = headPredicate
		rule.HeadArity = headArity
		existingRuleDefs = append(existingRuleDefs, *rule)
	}
	return nil
}

func existingRuleNames(effectiveOnto domain.EffectiveOntology) map[string]bool {
	existingRules := make(map[string]bool, len(effectiveOnto.Rules))
	for key, rule := range effectiveOnto.Rules {
		if normalized := normalizeOntologyName(key); normalized != "" {
			existingRules[normalized] = true
		}
		if normalized := normalizeOntologyName(rule.ID); normalized != "" {
			existingRules[normalized] = true
		}
	}
	return existingRules
}

func effectiveTermsWithProposals(effectiveOnto domain.EffectiveOntology, ir *ExtractionIR) map[string]domain.TermDef {
	terms := make(map[string]domain.TermDef, len(effectiveOnto.Terms)+len(ir.ProposedTerms))
	for name, term := range effectiveOnto.Terms {
		terms[name] = term
	}
	for _, term := range ir.ProposedTerms {
		terms[term.Name] = term
	}
	return terms
}

func existingRuleDefinitions(effectiveOnto domain.EffectiveOntology) []domain.RuleDef {
	ruleKeys := make([]string, 0, len(effectiveOnto.Rules))
	for key := range effectiveOnto.Rules {
		ruleKeys = append(ruleKeys, key)
	}
	slices.Sort(ruleKeys)
	existingRuleDefs := make([]domain.RuleDef, 0, len(effectiveOnto.Rules))
	for _, key := range ruleKeys {
		existingRuleDefs = append(existingRuleDefs, effectiveOnto.Rules[key])
	}
	return existingRuleDefs
}

func validateProposedRuleIdentity(rule *domain.RuleDef, index int, existingRules, seenRules map[string]bool) error {
	rule.ID = strings.TrimSpace(rule.ID)
	if rule.ID == "" {
		return fmt.Errorf("%w: proposed rule %d is missing id", domain.ErrInvalidInput, index)
	}
	if rule.Lifecycle == "" {
		if rule.BoundCaseID != "" {
			rule.Lifecycle = domain.LifecycleDraftLocal
		} else {
			rule.Lifecycle = domain.LifecycleActive
		}
	}
	switch rule.Lifecycle {
	case domain.LifecycleDraftLocal, domain.LifecycleActive, domain.LifecycleDeprecated:
	default:
		return fmt.Errorf("%w: proposed rule %q has invalid lifecycle %q", domain.ErrInvalidInput, rule.ID, rule.Lifecycle)
	}
	if rule.BoundCaseID != "" && rule.Lifecycle != domain.LifecycleDraftLocal && rule.Lifecycle != domain.LifecycleDeprecated {
		return fmt.Errorf("%w: case-bound proposed rule %q must be %s or %s", domain.ErrInvalidInput, rule.ID, domain.LifecycleDraftLocal, domain.LifecycleDeprecated)
	}
	if rule.Version == 0 {
		rule.Version = 1
	}
	normalized := normalizeOntologyName(rule.ID)
	if existingRules[normalized] {
		return fmt.Errorf("%w: proposed rule %q conflicts with an existing ontology rule", domain.ErrInvalidInput, rule.ID)
	}
	if seenRules[normalized] {
		return fmt.Errorf("%w: duplicate proposed rule %q", domain.ErrInvalidInput, rule.ID)
	}
	seenRules[normalized] = true
	return nil
}
