package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

var (
	// ErrMissingDependency reports a pinned manifest dependency that cannot be
	// resolved from the manifest's frozen definitions and type versions.
	ErrMissingDependency = errors.New("missing manifest dependency")
	// ErrSnapshotUnlocatable reports a verified snapshot that cannot select a
	// consistent historical cut for every participating directory.
	ErrSnapshotUnlocatable = errors.New("SNAPSHOT_UNLOCATABLE")
)

// MissingDependencyError identifies the dependency that failed closure
// validation.
type MissingDependencyError struct {
	Kind    string
	ID      string
	Version uint64
	Reason  string
}

func (e *MissingDependencyError) Error() string {
	dependency := e.ID
	if e.Version > 0 {
		dependency = fmt.Sprintf("%s@%d", e.ID, e.Version)
	}
	if strings.TrimSpace(e.Reason) != "" {
		return fmt.Sprintf("%v: %s %s: %s", ErrMissingDependency, e.Kind, dependency, e.Reason)
	}
	return fmt.Sprintf("%v: %s %s", ErrMissingDependency, e.Kind, dependency)
}

func (e *MissingDependencyError) Unwrap() error { return ErrMissingDependency }

// PredicateSignature freezes a predicate's arity and argument shape at manifest
// registration time.
type PredicateSignature struct {
	Predicate string    `json:"predicate"`
	Arity     int       `json:"arity"`
	ArgTypes  []string  `json:"arg_types,omitempty"`
	Roles     []RoleDef `json:"roles,omitempty"`
	Version   uint64    `json:"version,omitempty"`
}

func (s PredicateSignature) Validate() error {
	if strings.TrimSpace(s.Predicate) == "" {
		return fmt.Errorf("%w: predicate signature predicate is required", ErrInvalidInput)
	}
	if s.Arity < 0 {
		return fmt.Errorf("%w: predicate %q arity must be non-negative", ErrInvalidInput, s.Predicate)
	}
	if s.Predicate == RolePredicate && s.Arity != RoleArity {
		return fmt.Errorf("%w: predicate %q arity must be %d, got %d", ErrInvalidInput, RolePredicate, RoleArity, s.Arity)
	}
	if s.ArgTypes != nil && len(s.ArgTypes) != s.Arity {
		return fmt.Errorf("%w: predicate %q arg_types length %d does not match arity %d", ErrInvalidInput, s.Predicate, len(s.ArgTypes), s.Arity)
	}
	if s.Roles != nil && len(s.Roles) != s.Arity {
		return fmt.Errorf("%w: predicate %q roles length %d does not match arity %d", ErrInvalidInput, s.Predicate, len(s.Roles), s.Arity)
	}
	return nil
}

func (s PredicateSignature) MarshalJSON() ([]byte, error) {
	type signatureWire struct {
		Predicate string     `json:"predicate"`
		Arity     int        `json:"arity"`
		ArgTypes  *[]string  `json:"arg_types,omitempty"`
		Roles     *[]RoleDef `json:"roles,omitempty"`
		Version   uint64     `json:"version,omitempty"`
	}
	payload := signatureWire{Predicate: s.Predicate, Arity: s.Arity, Version: s.Version}
	if s.ArgTypes != nil {
		payload.ArgTypes = &s.ArgTypes
	}
	if s.Roles != nil {
		payload.Roles = &s.Roles
	}
	return json.Marshal(payload)
}

func (s PredicateSignature) Clone() PredicateSignature {
	out := s
	if s.ArgTypes != nil {
		out.ArgTypes = make([]string, len(s.ArgTypes))
		copy(out.ArgTypes, s.ArgTypes)
	} else {
		out.ArgTypes = nil
	}
	if s.Roles != nil {
		out.Roles = make([]RoleDef, len(s.Roles))
		copy(out.Roles, s.Roles)
	} else {
		out.Roles = nil
	}
	return out
}

// ManifestImportAlias freezes one import alias binding and its predicate aliases.
type ManifestImportAlias struct {
	Alias            string            `json:"alias"`
	TargetSpacePath  string            `json:"target_space_path,omitempty"`
	PredicateAliases map[string]string `json:"predicate_aliases,omitempty"`
}

func (a ManifestImportAlias) Validate() error {
	if strings.TrimSpace(a.Alias) == "" {
		return fmt.Errorf("%w: manifest import alias is required", ErrInvalidInput)
	}
	return nil
}

func (a ManifestImportAlias) Clone() ManifestImportAlias {
	out := a
	out.PredicateAliases = maps.Clone(a.PredicateAliases)
	return out
}

// ExecutableDefinition freezes one executable rule/process definition addressable
// inside a SemanticManifest.
type ExecutableDefinition struct {
	DefinitionID string   `json:"definition_id"`
	Kind         string   `json:"kind,omitempty"`
	Predicate    string   `json:"predicate,omitempty"`
	Version      uint64   `json:"version,omitempty"`
	Rule         *RuleDef `json:"rule,omitempty"`
	Clause       string   `json:"clause,omitempty"`
}

func (d ExecutableDefinition) Validate() error {
	if strings.TrimSpace(d.DefinitionID) == "" {
		return fmt.Errorf("%w: executable definition_id is required", ErrInvalidInput)
	}
	if d.Rule != nil && d.Version != 0 && d.Rule.Version != 0 && d.Rule.Version != d.Version {
		return fmt.Errorf("%w: executable definition %q version %d disagrees with rule version %d", ErrInvalidInput, d.DefinitionID, d.Version, d.Rule.Version)
	}
	ruleBody := ""
	if d.Rule != nil {
		ruleBody = strings.TrimSpace(d.Rule.MangleClause)
	}
	clauseBody := strings.TrimSpace(d.Clause)
	if ruleBody != "" && clauseBody != "" {
		return fmt.Errorf("%w: executable definition %q carries both rule and clause bodies", ErrInvalidInput, d.DefinitionID)
	}
	if executableDefinitionRequiresBody(d) && ruleBody == "" && clauseBody == "" {
		return fmt.Errorf("%w: executable definition %q requires nonblank executable content", ErrInvalidInput, d.DefinitionID)
	}
	return nil
}

// executableDefinitionRequiresBody reports whether a state or transition
// definition must carry a usable frozen body.
func executableDefinitionRequiresBody(d ExecutableDefinition) bool {
	kind := strings.ToLower(strings.TrimSpace(d.Kind))
	if kind == "state" || kind == "transition" {
		return true
	}
	id := strings.ToLower(strings.TrimSpace(d.DefinitionID))
	return strings.HasPrefix(id, "state:") || strings.HasPrefix(id, "transition:")
}

func (d ExecutableDefinition) Clone() ExecutableDefinition {
	out := d
	if d.Rule != nil {
		ruleCopy := cloneRuleDef(*d.Rule)
		out.Rule = &ruleCopy
	}
	return out
}

// SemanticManifest is the immutable process-definition snapshot registered in
// the catalog. Missing or mismatched dependencies fail closed at registration.
type SemanticManifest struct {
	ProcessDefID          string                        `json:"process_def_id"`
	Version               uint64                        `json:"version"`
	SemanticDigest        string                        `json:"semantic_digest"`
	TypeVersions          map[string]uint64             `json:"type_versions,omitempty"`
	RuleVersions          map[string]uint64             `json:"rule_versions,omitempty"`
	TypeHierarchy         TypeHierarchy                 `json:"type_hierarchy,omitempty"`
	PredicateSignatures   map[string]PredicateSignature `json:"predicate_signatures,omitempty"`
	ImportAliases         map[string]string             `json:"import_aliases,omitempty"`
	Imports               []ManifestImportAlias         `json:"imports,omitempty"`
	ExecutableDefinitions []ExecutableDefinition        `json:"executable_definitions,omitempty"`
	RoleSpecs             []RoleSpec                    `json:"role_specs,omitempty"`
}

func (m SemanticManifest) Clone() SemanticManifest {
	out := m
	out.TypeVersions = maps.Clone(m.TypeVersions)
	out.RuleVersions = maps.Clone(m.RuleVersions)
	out.TypeHierarchy = m.TypeHierarchy.Clone()
	if len(m.PredicateSignatures) > 0 {
		out.PredicateSignatures = make(map[string]PredicateSignature, len(m.PredicateSignatures))
		for name, signature := range m.PredicateSignatures {
			out.PredicateSignatures[name] = signature.Clone()
		}
	} else {
		out.PredicateSignatures = nil
	}
	out.ImportAliases = maps.Clone(m.ImportAliases)
	if len(m.Imports) > 0 {
		out.Imports = make([]ManifestImportAlias, len(m.Imports))
		for i, alias := range m.Imports {
			out.Imports[i] = alias.Clone()
		}
	} else {
		out.Imports = nil
	}
	if len(m.ExecutableDefinitions) > 0 {
		out.ExecutableDefinitions = make([]ExecutableDefinition, len(m.ExecutableDefinitions))
		for i, definition := range m.ExecutableDefinitions {
			out.ExecutableDefinitions[i] = definition.Clone()
		}
	} else {
		out.ExecutableDefinitions = nil
	}
	if len(m.RoleSpecs) > 0 {
		out.RoleSpecs = make([]RoleSpec, len(m.RoleSpecs))
		for i, spec := range m.RoleSpecs {
			spec.TargetTypes = slices.Clone(spec.TargetTypes)
			out.RoleSpecs[i] = spec
		}
	} else {
		out.RoleSpecs = nil
	}
	return out
}

func (m SemanticManifest) Validate() error {
	if err := validateManifestBasics(m); err != nil {
		return err
	}
	if err := m.TypeHierarchy.Validate(); err != nil {
		return err
	}
	if err := validateManifestPredicateSignatures(m.PredicateSignatures); err != nil {
		return err
	}
	if err := validateManifestImports(m.ImportAliases, m.Imports); err != nil {
		return err
	}
	executableByDefinitionID, executableByRuleID, err := indexManifestExecutables(m.ExecutableDefinitions)
	if err != nil {
		return err
	}
	if err := validateManifestRoleSpecs(m.RoleSpecs); err != nil {
		return err
	}
	if err := validateManifestTypeClosure(m.TypeVersions, m.TypeHierarchy); err != nil {
		return err
	}
	if err := validateManifestRuleClosure(m.RuleVersions, executableByDefinitionID, executableByRuleID); err != nil {
		return err
	}
	return validateManifestDigest(m)
}

func validateManifestBasics(m SemanticManifest) error {
	if strings.TrimSpace(m.ProcessDefID) == "" {
		return fmt.Errorf("%w: semantic manifest process_def_id is required", ErrInvalidInput)
	}
	if m.Version == 0 {
		return fmt.Errorf("%w: semantic manifest version must be positive", ErrInvalidInput)
	}
	if strings.TrimSpace(m.SemanticDigest) == "" {
		return fmt.Errorf("%w: semantic manifest semantic_digest is required", ErrInvalidInput)
	}
	return nil
}

func validateManifestPredicateSignatures(signatures map[string]PredicateSignature) error {
	for name, signature := range signatures {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: predicate signature key is required", ErrInvalidInput)
		}
		if signature.Predicate != "" && signature.Predicate != name {
			return fmt.Errorf("%w: predicate signature key %q disagrees with predicate %q", ErrInvalidInput, name, signature.Predicate)
		}
		if signature.Predicate == "" {
			signature.Predicate = name
		}
		if err := signature.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func indexManifestExecutables(
	definitions []ExecutableDefinition,
) (map[string]ExecutableDefinition, map[string]ExecutableDefinition, error) {
	executableByDefinitionID := make(map[string]ExecutableDefinition, len(definitions))
	executableByRuleID := make(map[string]ExecutableDefinition, len(definitions))
	for _, definition := range definitions {
		if err := definition.Validate(); err != nil {
			return nil, nil, err
		}
		if _, exists := executableByDefinitionID[definition.DefinitionID]; exists {
			return nil, nil, fmt.Errorf("%w: duplicate executable definition identity %q", ErrInvalidInput, definition.DefinitionID)
		}
		executableByDefinitionID[definition.DefinitionID] = definition
		if definition.Rule == nil {
			continue
		}
		ruleID := strings.TrimSpace(definition.Rule.ID)
		if ruleID == "" {
			continue
		}
		if _, exists := executableByRuleID[ruleID]; exists {
			return nil, nil, fmt.Errorf("%w: duplicate executable rule identity %q", ErrInvalidInput, ruleID)
		}
		executableByRuleID[ruleID] = definition
	}
	return executableByDefinitionID, executableByRuleID, nil
}

func validateManifestRoleSpecs(specs []RoleSpec) error {
	if _, _, err := validateRoleSpecs(specs); err != nil {
		return err
	}
	return nil
}

func validateManifestDigest(m SemanticManifest) error {
	computed, err := m.ComputeSemanticDigest()
	if err != nil {
		return err
	}
	if m.SemanticDigest != computed {
		return fmt.Errorf("%w: semantic manifest semantic_digest mismatch: got %q, canonical %q", ErrInvalidInput, m.SemanticDigest, computed)
	}
	return nil
}

func validateManifestImports(importAliases map[string]string, imports []ManifestImportAlias) error {
	aliasTargets := make(map[string]string, len(importAliases)+len(imports))
	for _, alias := range stage7SortedStringKeys(importAliases) {
		if strings.TrimSpace(alias) == "" {
			return fmt.Errorf("%w: manifest import alias is required", ErrInvalidInput)
		}
		target := importAliases[alias]
		if strings.TrimSpace(target) == "" {
			return fmt.Errorf("%w: manifest import alias %q target space path is required", ErrInvalidInput, alias)
		}
		aliasTargets[alias] = target
	}
	seenImportAliases := make(map[string]bool, len(imports))
	for _, alias := range imports {
		if err := alias.Validate(); err != nil {
			return err
		}
		if seenImportAliases[alias.Alias] {
			return fmt.Errorf("%w: duplicate manifest import alias %q", ErrInvalidInput, alias.Alias)
		}
		seenImportAliases[alias.Alias] = true
		target := alias.TargetSpacePath
		if existing, ok := aliasTargets[alias.Alias]; ok {
			if strings.TrimSpace(target) == "" {
				target = existing
			} else if existing != target {
				return fmt.Errorf("%w: manifest import alias %q maps to conflicting destinations %q and %q", ErrInvalidInput, alias.Alias, existing, target)
			}
		} else if strings.TrimSpace(target) == "" {
			return fmt.Errorf("%w: manifest import alias %q target space path is required", ErrInvalidInput, alias.Alias)
		}
		aliasTargets[alias.Alias] = target
	}
	return nil
}

func canonicalizeManifestImports(manifest *SemanticManifest) {
	type importBinding struct {
		target           string
		predicateAliases map[string]string
	}
	bindings := make(map[string]*importBinding, len(manifest.ImportAliases)+len(manifest.Imports))
	bindingFor := func(alias string) *importBinding {
		binding, ok := bindings[alias]
		if !ok {
			binding = &importBinding{predicateAliases: make(map[string]string)}
			bindings[alias] = binding
		}
		return binding
	}
	for alias, target := range manifest.ImportAliases {
		bindingFor(alias).target = target
	}
	for _, alias := range manifest.Imports {
		binding := bindingFor(alias.Alias)
		if strings.TrimSpace(binding.target) == "" && strings.TrimSpace(alias.TargetSpacePath) != "" {
			binding.target = alias.TargetSpacePath
		}
		for predicateAlias, predicateTarget := range alias.PredicateAliases {
			binding.predicateAliases[predicateAlias] = predicateTarget
		}
	}
	manifest.ImportAliases = nil
	manifest.Imports = nil
	for _, alias := range stage7SortedStringKeys(bindings) {
		binding := bindings[alias]
		predicateAliases := maps.Clone(binding.predicateAliases)
		if len(predicateAliases) == 0 {
			predicateAliases = nil
		}
		manifest.Imports = append(manifest.Imports, ManifestImportAlias{
			Alias:            alias,
			TargetSpacePath:  binding.target,
			PredicateAliases: predicateAliases,
		})
	}
}

func validateManifestTypeClosure(typeVersions map[string]uint64, hierarchy TypeHierarchy) error {
	for _, typeID := range stage7SortedStringKeys(typeVersions) {
		if strings.TrimSpace(typeID) == "" {
			return fmt.Errorf("%w: manifest type_versions has a blank type key", ErrInvalidInput)
		}
		if typeVersions[typeID] == 0 {
			return fmt.Errorf("%w: manifest type_versions[%q] must be positive", ErrInvalidInput, typeID)
		}
	}
	referencedTypes := make(map[string]struct{})
	for _, types := range hierarchy.InstanceOf() {
		for _, typeID := range types {
			referencedTypes[typeID] = struct{}{}
		}
	}
	for subtypeID, supertypes := range hierarchy.SubtypeOf() {
		referencedTypes[subtypeID] = struct{}{}
		for _, supertypeID := range supertypes {
			referencedTypes[supertypeID] = struct{}{}
		}
	}
	for _, typeID := range stage7SortedStringKeys(referencedTypes) {
		if _, ok := typeVersions[typeID]; !ok {
			return &MissingDependencyError{
				Kind:   "type",
				ID:     typeID,
				Reason: "referenced type is not pinned in type_versions",
			}
		}
	}
	return nil
}

func validateManifestRuleClosure(
	ruleVersions map[string]uint64,
	executableByDefinitionID map[string]ExecutableDefinition,
	executableByRuleID map[string]ExecutableDefinition,
) error {
	for _, ruleID := range stage7SortedStringKeys(ruleVersions) {
		if strings.TrimSpace(ruleID) == "" {
			return fmt.Errorf("%w: manifest rule_versions has a blank rule key", ErrInvalidInput)
		}
		pinnedVersion := ruleVersions[ruleID]
		if pinnedVersion == 0 {
			return fmt.Errorf("%w: manifest rule_versions[%q] must be positive", ErrInvalidInput, ruleID)
		}
		matches := make([]ExecutableDefinition, 0, 2)
		seen := make(map[string]bool, 2)
		if definition, ok := executableByDefinitionID[ruleID]; ok {
			matches = append(matches, definition)
			seen[definition.DefinitionID] = true
		}
		if definition, ok := executableByRuleID[ruleID]; ok && !seen[definition.DefinitionID] {
			matches = append(matches, definition)
		}
		if len(matches) == 0 {
			return &MissingDependencyError{
				Kind:    "rule",
				ID:      ruleID,
				Version: pinnedVersion,
				Reason:  "no executable definition provides this pinned rule version",
			}
		}
		if len(matches) > 1 {
			return fmt.Errorf("%w: pinned rule dependency %q resolves to multiple executable definitions", ErrInvalidInput, ruleID)
		}
		if actual := executableDefinitionVersion(matches[0]); actual != pinnedVersion {
			return &MissingDependencyError{
				Kind:    "rule",
				ID:      ruleID,
				Version: pinnedVersion,
				Reason:  fmt.Sprintf("pinned executable version does not match, found version %d", actual),
			}
		}
		if !executableDefinitionHasSupportedBody(matches[0]) {
			return &MissingDependencyError{
				Kind:    "rule",
				ID:      ruleID,
				Version: pinnedVersion,
				Reason:  "pinned executable definition has no nonblank supported rule body",
			}
		}
	}
	return nil
}

func executableDefinitionHasSupportedBody(definition ExecutableDefinition) bool {
	if definition.Rule != nil && strings.TrimSpace(definition.Rule.MangleClause) != "" {
		return true
	}
	return strings.TrimSpace(definition.Clause) != ""
}

func executableDefinitionVersion(definition ExecutableDefinition) uint64 {
	if definition.Version != 0 {
		return definition.Version
	}
	if definition.Rule != nil {
		return definition.Rule.Version
	}
	return 0
}

func stage7SortedStringKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func stage7CanonicalJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ComputeSemanticDigest returns the canonical SHA-256 digest of the manifest
// content excluding the digest field itself. Equivalent declaration orders and
// runtime-only rule telemetry produce the same digest without mutating the
// receiver.
func (m SemanticManifest) ComputeSemanticDigest() (string, error) {
	canonical := m.Clone()
	canonical.SemanticDigest = ""
	for name, signature := range canonical.PredicateSignatures {
		if signature.Predicate == "" {
			signature.Predicate = name
			canonical.PredicateSignatures[name] = signature
		}
	}
	for i := range canonical.RoleSpecs {
		targets := canonical.RoleSpecs[i].AllowedTargetTypes()
		if len(targets) == 0 {
			targets = nil
		}
		canonical.RoleSpecs[i].TargetType = ""
		canonical.RoleSpecs[i].TargetTypes = targets
	}
	for i := range canonical.ExecutableDefinitions {
		if canonical.ExecutableDefinitions[i].Rule != nil {
			canonical.ExecutableDefinitions[i].Rule.Telemetry = RuleTelemetry{}
		}
	}
	canonicalizeManifestImports(&canonical)
	sort.Slice(canonical.ExecutableDefinitions, func(i, j int) bool {
		return stage7CanonicalJSON(canonical.ExecutableDefinitions[i]) < stage7CanonicalJSON(canonical.ExecutableDefinitions[j])
	})
	sort.Slice(canonical.RoleSpecs, func(i, j int) bool {
		return stage7CanonicalJSON(canonical.RoleSpecs[i]) < stage7CanonicalJSON(canonical.RoleSpecs[j])
	})
	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("%w: encode semantic manifest: %w", ErrInvalidInput, err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func ComputeSemanticManifestDigest(manifest SemanticManifest) (string, error) {
	return manifest.ComputeSemanticDigest()
}

// SnapshotSequence records one directory's resolved catalog sequence at a
// verified snapshot's KnownAt knowledge instant. The zero value is unresolved
// and serializes as null so an unresolved cut cannot be confused with sequence 0.
type SnapshotSequence struct {
	Sequence uint64
	Resolved bool
}

func NewSnapshotSequence(sequence uint64) SnapshotSequence {
	return SnapshotSequence{Sequence: sequence, Resolved: true}
}

func (s SnapshotSequence) MarshalJSON() ([]byte, error) {
	if !s.Resolved {
		return []byte("null"), nil
	}
	return json.Marshal(s.Sequence)
}

func (s *SnapshotSequence) UnmarshalJSON(data []byte) error {
	// Alias the receiver so this pure JSON transport detail is not treated as a
	// mutable domain service receiver.
	dst := s
	if strings.TrimSpace(string(data)) == "null" {
		*dst = SnapshotSequence{}
		return nil
	}
	var sequence uint64
	if err := json.Unmarshal(data, &sequence); err != nil {
		return err
	}
	*dst = SnapshotSequence{Sequence: sequence, Resolved: true}
	return nil
}

// VerifiedSnapshot binds a replay/evaluation snapshot to the version vector and
// sequence-to-time mapping that produced it.
type VerifiedSnapshot struct {
	SnapshotID      string                      `json:"snapshot_id"`
	ProcessDefID    string                      `json:"process_def_id,omitempty"`
	ManifestVersion uint64                      `json:"manifest_version,omitempty"`
	SemanticDigest  string                      `json:"semantic_digest,omitempty"`
	CatalogEpoch    uint64                      `json:"catalog_epoch,omitempty"`
	KnownAt         time.Time                   `json:"known_at,omitzero"`
	VersionVector   map[string]uint64           `json:"version_vector,omitempty"`
	TimeMapping     map[string]SnapshotSequence `json:"time_mapping,omitempty"`
	Coverage        CoverageProof               `json:"coverage"`
	SnapshotDigest  string                      `json:"snapshot_digest,omitempty"`
}

func (s VerifiedSnapshot) Clone() VerifiedSnapshot {
	out := s
	out.VersionVector = maps.Clone(s.VersionVector)
	out.TimeMapping = maps.Clone(s.TimeMapping)
	if s.Coverage.SourceWatermarks != nil {
		out.Coverage.SourceWatermarks = maps.Clone(s.Coverage.SourceWatermarks)
	}
	if s.Coverage.RequiredWatermarks != nil {
		out.Coverage.RequiredWatermarks = maps.Clone(s.Coverage.RequiredWatermarks)
	}
	return out
}

func (s VerifiedSnapshot) Validate() error {
	if strings.TrimSpace(s.SnapshotID) == "" {
		return fmt.Errorf("%w: verified snapshot id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(s.ProcessDefID) == "" || s.ManifestVersion == 0 || strings.TrimSpace(s.SemanticDigest) == "" {
		return fmt.Errorf("%w: %w: verified snapshot must bind to process_def_id, manifest_version, and semantic_digest", ErrInvalidInput, ErrSnapshotUnlocatable)
	}
	if s.KnownAt.IsZero() {
		return fmt.Errorf("%w: %w: verified snapshot known_at knowledge instant is required", ErrInvalidInput, ErrSnapshotUnlocatable)
	}
	if len(s.VersionVector) == 0 {
		return fmt.Errorf("%w: %w: verified snapshot requires a non-empty version vector", ErrInvalidInput, ErrSnapshotUnlocatable)
	}
	for _, space := range stage7SortedStringKeys(s.VersionVector) {
		if strings.TrimSpace(space) == "" {
			return fmt.Errorf("%w: verified snapshot version vector has a blank key", ErrInvalidInput)
		}
	}
	for _, source := range stage7SortedStringKeys(s.TimeMapping) {
		if strings.TrimSpace(source) == "" {
			return fmt.Errorf("%w: verified snapshot time mapping has a blank key", ErrInvalidInput)
		}
		if !s.TimeMapping[source].Resolved {
			return fmt.Errorf("%w: %w: verified snapshot time mapping for directory %q is unresolved", ErrInvalidInput, ErrSnapshotUnlocatable, source)
		}
	}
	for _, space := range stage7SortedStringKeys(s.VersionVector) {
		if _, ok := s.TimeMapping[space]; !ok {
			return fmt.Errorf("%w: %w: verified snapshot missing time mapping for directory %q", ErrInvalidInput, ErrSnapshotUnlocatable, space)
		}
	}
	return nil
}
