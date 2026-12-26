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

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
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

// MissingDependenciesError reports every missing manifest dependency found in a
// single publication or replay closure validation pass.
type MissingDependenciesError struct {
	Dependencies []MissingDependencyError
}

func (e MissingDependenciesError) Error() string {
	parts := make([]string, 0, len(e.Dependencies))
	for i := range e.Dependencies {
		parts = append(parts, e.Dependencies[i].Error())
	}
	return strings.Join(parts, "; ")
}

func (e MissingDependenciesError) Unwrap() []error {
	errs := make([]error, 0, len(e.Dependencies))
	for i := range e.Dependencies {
		dep := e.Dependencies[i]
		errs = append(errs, &dep)
	}
	return errs
}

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
	if err := validateManifestStructure(m); err != nil {
		return err
	}
	if err := validateManifestClosure(m); err != nil {
		return err
	}
	return validateManifestDigest(m)
}

func validateManifestStructure(m SemanticManifest) error {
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
	return validateManifestRoleSpecs(m.RoleSpecs)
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
	for _, name := range slices.Sorted(maps.Keys(signatures)) {
		signature := signatures[name]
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

func validateManifestClosure(m SemanticManifest) error {
	_, err := resolveManifestClosure(m)
	return err
}

func resolveManifestClosure(m SemanticManifest) (manifestClosureAnalysis, error) {
	if err := validateManifestTypeVersionKeys(m.TypeVersions); err != nil {
		return manifestClosureAnalysis{}, err
	}
	if err := validateManifestRuleVersionKeys(m.RuleVersions); err != nil {
		return manifestClosureAnalysis{}, err
	}
	analysis, err := analyzeManifestClosure(m)
	if err != nil {
		return manifestClosureAnalysis{}, err
	}
	missing := append([]MissingDependencyError{}, analysis.missing...)
	missing = append(missing, collectManifestTypeClosureMissing(m.TypeVersions, m.TypeHierarchy, m.RoleSpecs)...)
	if err := manifestMissingDependencyError(missing); err != nil {
		return manifestClosureAnalysis{}, err
	}
	return analysis, nil
}

func validateManifestTypeVersionKeys(typeVersions map[string]uint64) error {
	for _, typeID := range stage7SortedStringKeys(typeVersions) {
		if strings.TrimSpace(typeID) == "" {
			return fmt.Errorf("%w: manifest type_versions has a blank type key", ErrInvalidInput)
		}
		if typeVersions[typeID] == 0 {
			return fmt.Errorf("%w: manifest type_versions[%q] must be positive", ErrInvalidInput, typeID)
		}
	}
	return nil
}

func validateManifestRuleVersionKeys(ruleVersions map[string]uint64) error {
	for _, ruleID := range stage7SortedStringKeys(ruleVersions) {
		if strings.TrimSpace(ruleID) == "" {
			return fmt.Errorf("%w: manifest rule_versions has a blank rule key", ErrInvalidInput)
		}
		if ruleVersions[ruleID] == 0 {
			return fmt.Errorf("%w: manifest rule_versions[%q] must be positive", ErrInvalidInput, ruleID)
		}
	}
	return nil
}

func collectManifestTypeClosureMissing(
	typeVersions map[string]uint64,
	hierarchy TypeHierarchy,
	roleSpecs []RoleSpec,
) []MissingDependencyError {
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
	if len(typeVersions) > 0 {
		for _, spec := range roleSpecs {
			for _, targetType := range spec.AllowedTargetTypes() {
				if strings.TrimSpace(targetType) != "" {
					referencedTypes[targetType] = struct{}{}
				}
			}
		}
	}
	missing := make([]MissingDependencyError, 0)
	for _, typeID := range stage7SortedStringKeys(referencedTypes) {
		if _, ok := typeVersions[typeID]; !ok {
			missing = append(missing, MissingDependencyError{
				Kind:   "type",
				ID:     typeID,
				Reason: "referenced type is not pinned in type_versions",
			})
		}
	}
	return missing
}

type manifestMissingDependencyKey struct {
	kind    string
	id      string
	version uint64
}

func manifestMissingDependencyError(items []MissingDependencyError) error {
	if len(items) == 0 {
		return nil
	}
	unique := make(map[manifestMissingDependencyKey]MissingDependencyError, len(items))
	for _, item := range items {
		key := manifestMissingDependencyKey{kind: item.Kind, id: item.ID, version: item.Version}
		existing, ok := unique[key]
		if !ok || item.Error() < existing.Error() {
			unique[key] = item
		}
	}
	ordered := make([]MissingDependencyError, 0, len(unique))
	for _, item := range unique {
		ordered = append(ordered, item)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Kind != ordered[j].Kind {
			return ordered[i].Kind < ordered[j].Kind
		}
		if ordered[i].ID != ordered[j].ID {
			return ordered[i].ID < ordered[j].ID
		}
		if ordered[i].Version != ordered[j].Version {
			return ordered[i].Version < ordered[j].Version
		}
		return ordered[i].Reason < ordered[j].Reason
	})
	if len(ordered) == 1 {
		dep := ordered[0]
		return &dep
	}
	return MissingDependenciesError{Dependencies: ordered}
}

type manifestPredicateUse struct {
	Name  string
	Arity int
}

type manifestPredicateAliases struct {
	canonical map[string]string
	aliased   map[string]bool
}

func buildManifestPredicateAliases(imports []ManifestImportAlias) manifestPredicateAliases {
	adjacency := make(map[string]map[string]bool)
	addEdge := func(left, right string) {
		if adjacency[left] == nil {
			adjacency[left] = make(map[string]bool)
		}
		if adjacency[right] == nil {
			adjacency[right] = make(map[string]bool)
		}
		adjacency[left][right] = true
		adjacency[right][left] = true
	}
	for _, imp := range imports {
		for original, alias := range imp.PredicateAliases {
			left := strings.TrimSpace(original)
			right := strings.TrimSpace(alias)
			if left == "" || right == "" || left == right {
				continue
			}
			addEdge(left, right)
		}
	}
	aliases := manifestPredicateAliases{
		canonical: make(map[string]string),
		aliased:   make(map[string]bool),
	}
	visited := make(map[string]bool)
	for _, start := range stage7SortedStringKeys(adjacency) {
		if visited[start] {
			continue
		}
		visited[start] = true
		queue := []string{start}
		component := make([]string, 0, 2)
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			component = append(component, current)
			for next := range adjacency[current] {
				if !visited[next] {
					visited[next] = true
					queue = append(queue, next)
				}
			}
		}
		sort.Strings(component)
		representative := component[0]
		for _, member := range component {
			aliases.canonical[member] = representative
			aliases.aliased[member] = true
		}
	}
	return aliases
}

func (a manifestPredicateAliases) resolve(name string) string {
	if representative, ok := a.canonical[name]; ok {
		return representative
	}
	return name
}

func (a manifestPredicateAliases) isAliased(name string) bool {
	return a.aliased[name]
}

type manifestSignatureLookup struct {
	byCanonical map[string]PredicateSignature
}

func buildManifestSignatureLookup(
	signatures map[string]PredicateSignature,
	aliases manifestPredicateAliases,
) (manifestSignatureLookup, error) {
	lookup := manifestSignatureLookup{byCanonical: make(map[string]PredicateSignature, len(signatures))}
	for _, name := range stage7SortedStringKeys(signatures) {
		signature := signatures[name]
		if strings.TrimSpace(signature.Predicate) == "" {
			signature.Predicate = name
		}
		canonical := aliases.resolve(name)
		if existing, ok := lookup.byCanonical[canonical]; ok {
			if existing.Arity != signature.Arity {
				return manifestSignatureLookup{}, fmt.Errorf(
					"%w: predicate aliases for %q freeze conflicting arities %d and %d",
					ErrInvalidInput, canonical, existing.Arity, signature.Arity,
				)
			}
			continue
		}
		lookup.byCanonical[canonical] = signature
	}
	return lookup, nil
}

func (l manifestSignatureLookup) lookup(
	name string,
	aliases manifestPredicateAliases,
) (PredicateSignature, bool) {
	signature, ok := l.byCanonical[aliases.resolve(name)]
	return signature, ok
}

type analyzedExecutableDefinition struct {
	definition    ExecutableDefinition
	kind          string
	ruleLike      bool
	factLike      bool
	usable        bool
	headName      string
	headArity     int
	references    []manifestPredicateUse
	providedNames []string
}

type manifestClosureAnalysis struct {
	missing []MissingDependencyError
	pinned  []ExecutableDefinition
}

func analyzeManifestClosure(m SemanticManifest) (manifestClosureAnalysis, error) {
	if _, _, err := indexManifestExecutables(m.ExecutableDefinitions); err != nil {
		return manifestClosureAnalysis{}, err
	}
	aliases := buildManifestPredicateAliases(m.Imports)
	signatures, err := buildManifestSignatureLookup(m.PredicateSignatures, aliases)
	if err != nil {
		return manifestClosureAnalysis{}, err
	}
	analyzed, err := analyzeManifestExecutableDefinitions(m.ExecutableDefinitions, aliases, signatures)
	if err != nil {
		return manifestClosureAnalysis{}, err
	}
	ruleProviders, factProviders := indexManifestProviders(analyzed, aliases)
	resolved, matchedByPin, pinnedMissing, err := resolveManifestPinnedDefinitions(m, analyzed, aliases)
	if err != nil {
		return manifestClosureAnalysis{}, err
	}
	analysis := manifestClosureAnalysis{missing: pinnedMissing}
	analysis.missing = append(analysis.missing, unpinnedManifestRuleDependencies(analyzed, matchedByPin)...)
	referenceMissing, err := validateManifestReferences(analyzed, aliases, signatures, ruleProviders, factProviders)
	if err != nil {
		return manifestClosureAnalysis{}, err
	}
	analysis.missing = append(analysis.missing, referenceMissing...)
	analysis.pinned = sortedPinnedManifestDefinitions(resolved)
	return analysis, nil
}

func analyzeManifestExecutableDefinitions(
	definitions []ExecutableDefinition,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
) ([]analyzedExecutableDefinition, error) {
	ordered := sortedExecutableDefinitions(definitions)
	analyzed := make([]analyzedExecutableDefinition, 0, len(ordered))
	for _, definition := range ordered {
		item, err := analyzeManifestExecutableDefinition(definition, aliases, signatures)
		if err != nil {
			return nil, err
		}
		analyzed = append(analyzed, item)
	}
	return analyzed, nil
}

func indexManifestProviders(
	analyzed []analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
) (map[string][]int, map[string][]int) {
	ruleProviders := make(map[string][]int)
	factProviders := make(map[string][]int)
	for i := range analyzed {
		item := analyzed[i]
		if !item.ruleLike && !item.factLike {
			continue
		}
		target := ruleProviders
		if item.factLike {
			target = factProviders
		}
		for _, canonical := range canonicalManifestNames(item.providedNames, aliases) {
			target[canonical] = append(target[canonical], i)
		}
	}
	return ruleProviders, factProviders
}

func canonicalManifestNames(names []string, aliases manifestPredicateAliases) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		canonical := aliases.resolve(name)
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out
}

func resolveManifestPinnedDefinitions(
	m SemanticManifest,
	analyzed []analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
) (map[string]ExecutableDefinition, map[int]bool, []MissingDependencyError, error) {
	matchedByPin := make(map[int]bool, len(analyzed))
	resolved := make(map[string]ExecutableDefinition, len(m.RuleVersions))
	missing := make([]MissingDependencyError, 0)
	for _, ruleID := range stage7SortedStringKeys(m.RuleVersions) {
		pinnedVersion := m.RuleVersions[ruleID]
		index, found, err := resolvePinnedDefinitionIndex(ruleID, analyzed, aliases)
		if err != nil {
			return nil, nil, nil, err
		}
		if !found {
			missing = append(missing, MissingDependencyError{
				Kind:    "rule",
				ID:      ruleID,
				Version: pinnedVersion,
				Reason:  "no executable definition provides this pinned rule version",
			})
			continue
		}
		matchedByPin[index] = true
		item := analyzed[index]
		if dependency, usable := validatePinnedManifestDefinition(ruleID, pinnedVersion, item); !usable {
			missing = append(missing, dependency)
			continue
		}
		resolved[item.definition.DefinitionID] = item.definition.Clone()
	}
	return resolved, matchedByPin, missing, nil
}

func validatePinnedManifestDefinition(
	ruleID string,
	pinnedVersion uint64,
	item analyzedExecutableDefinition,
) (MissingDependencyError, bool) {
	if !item.ruleLike {
		return MissingDependencyError{
			Kind:    "rule",
			ID:      ruleID,
			Version: pinnedVersion,
			Reason:  fmt.Sprintf("pinned executable definition %q is not a rule or guard", item.definition.DefinitionID),
		}, false
	}
	if actual := executableDefinitionVersion(item.definition); actual != pinnedVersion {
		return MissingDependencyError{
			Kind:    "rule",
			ID:      ruleID,
			Version: pinnedVersion,
			Reason:  fmt.Sprintf("pinned executable version does not match, found version %d", actual),
		}, false
	}
	if !item.usable {
		return MissingDependencyError{
			Kind:    "rule",
			ID:      ruleID,
			Version: pinnedVersion,
			Reason:  "pinned executable definition has no nonblank supported rule body",
		}, false
	}
	return MissingDependencyError{}, true
}

func unpinnedManifestRuleDependencies(
	analyzed []analyzedExecutableDefinition,
	matchedByPin map[int]bool,
) []MissingDependencyError {
	missing := make([]MissingDependencyError, 0)
	for i := range analyzed {
		item := analyzed[i]
		if !item.ruleLike || matchedByPin[i] {
			continue
		}
		missing = append(missing, MissingDependencyError{
			Kind:    "rule",
			ID:      executableRuleIdentity(item.definition),
			Version: executableDefinitionVersion(item.definition),
			Reason:  "executable rule/guard is not pinned in rule_versions",
		})
	}
	return missing
}

func validateManifestReferences(
	analyzed []analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
	ruleProviders map[string][]int,
	factProviders map[string][]int,
) ([]MissingDependencyError, error) {
	missing := make([]MissingDependencyError, 0)
	for i := range analyzed {
		item := analyzed[i]
		if !item.ruleLike || !item.usable {
			continue
		}
		for _, reference := range item.references {
			dependencies, err := validateManifestReference(i, item, reference, analyzed, aliases, signatures, ruleProviders, factProviders)
			if err != nil {
				return nil, err
			}
			missing = append(missing, dependencies...)
		}
	}
	return missing, nil
}

func validateManifestReference(
	index int,
	item analyzedExecutableDefinition,
	reference manifestPredicateUse,
	analyzed []analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
	ruleProviders map[string][]int,
	factProviders map[string][]int,
) ([]MissingDependencyError, error) {
	if signature, ok := signatures.lookup(reference.Name, aliases); ok && signature.Arity != reference.Arity {
		return []MissingDependencyError{{
			Kind:    "rule",
			ID:      reference.Name,
			Version: signature.Version,
			Reason: fmt.Sprintf(
				"referenced predicate %s/%d does not match frozen signature arity %d",
				reference.Name, reference.Arity, signature.Arity,
			),
		}}, nil
	}
	canonicalReference := aliases.resolve(reference.Name)
	providers := ruleProviders[canonicalReference]
	otherProviders := make([]int, 0, len(providers))
	for _, provider := range providers {
		if provider != index {
			otherProviders = append(otherProviders, provider)
		}
	}
	if len(otherProviders) > 1 {
		return nil, fmt.Errorf(
			"%w: predicate %q resolves to multiple executable rule providers",
			ErrInvalidInput, reference.Name,
		)
	}
	if len(otherProviders) == 1 {
		return validateManifestRuleProvider(reference, analyzed[otherProviders[0]]), nil
	}
	if len(providers) > 0 {
		return validateManifestRecursiveReference(item, reference), nil
	}
	if facts := factProviders[canonicalReference]; len(facts) > 0 {
		return validateManifestFactProviders(reference, facts, analyzed), nil
	}
	return validateManifestUnprovidedReference(reference, canonicalReference, aliases, signatures), nil
}

func validateManifestRuleProvider(
	reference manifestPredicateUse,
	provider analyzedExecutableDefinition,
) []MissingDependencyError {
	if !provider.usable {
		return []MissingDependencyError{{
			Kind:    "rule",
			ID:      executableRuleIdentity(provider.definition),
			Version: executableDefinitionVersion(provider.definition),
			Reason:  "provider executable definition has no usable rule body",
		}}
	}
	if provider.headArity != reference.Arity {
		return []MissingDependencyError{{
			Kind:    "rule",
			ID:      executableRuleIdentity(provider.definition),
			Version: executableDefinitionVersion(provider.definition),
			Reason: fmt.Sprintf(
				"provider predicate %s/%d does not match referenced arity %d",
				provider.headName, provider.headArity, reference.Arity,
			),
		}}
	}
	return nil
}

func validateManifestRecursiveReference(
	item analyzedExecutableDefinition,
	reference manifestPredicateUse,
) []MissingDependencyError {
	if item.headArity == reference.Arity {
		return nil
	}
	return []MissingDependencyError{{
		Kind:    "rule",
		ID:      executableRuleIdentity(item.definition),
		Version: executableDefinitionVersion(item.definition),
		Reason: fmt.Sprintf(
			"recursive predicate %s/%d does not match referenced arity %d",
			item.headName, item.headArity, reference.Arity,
		),
	}}
}

func validateManifestFactProviders(
	reference manifestPredicateUse,
	factIndexes []int,
	analyzed []analyzedExecutableDefinition,
) []MissingDependencyError {
	missing := make([]MissingDependencyError, 0)
	for _, factIndex := range factIndexes {
		fact := analyzed[factIndex]
		if !fact.usable || fact.headArity == reference.Arity {
			continue
		}
		missing = append(missing, MissingDependencyError{
			Kind:    "rule",
			ID:      executableRuleIdentity(fact.definition),
			Version: executableDefinitionVersion(fact.definition),
			Reason: fmt.Sprintf(
				"fact predicate %s/%d does not match referenced arity %d",
				fact.headName, fact.headArity, reference.Arity,
			),
		})
	}
	return missing
}

func validateManifestUnprovidedReference(
	reference manifestPredicateUse,
	canonicalReference string,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
) []MissingDependencyError {
	if canonicalReference == aliases.resolve(RolePredicate) {
		if reference.Arity == RoleArity {
			return nil
		}
		return []MissingDependencyError{{
			Kind:   "rule",
			ID:     reference.Name,
			Reason: fmt.Sprintf("role predicate must have arity %d, got %d", RoleArity, reference.Arity),
		}}
	}
	if signature, ok := signatures.lookup(reference.Name, aliases); ok {
		return []MissingDependencyError{{
			Kind:    "rule",
			ID:      reference.Name,
			Version: signature.Version,
			Reason:  "declared derived predicate has no frozen executable provider",
		}}
	}
	if aliases.isAliased(reference.Name) {
		return []MissingDependencyError{{
			Kind:   "rule",
			ID:     reference.Name,
			Reason: "aliased predicate has no frozen executable provider",
		}}
	}
	return nil
}

func sortedPinnedManifestDefinitions(resolved map[string]ExecutableDefinition) []ExecutableDefinition {
	pinned := make([]ExecutableDefinition, 0, len(resolved))
	for _, definition := range resolved {
		pinned = append(pinned, definition)
	}
	sort.Slice(pinned, func(i, j int) bool {
		return pinned[i].DefinitionID < pinned[j].DefinitionID
	})
	return pinned
}

func analyzeManifestExecutableDefinition(
	definition ExecutableDefinition,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
) (analyzedExecutableDefinition, error) {
	kind := strings.ToLower(strings.TrimSpace(definition.Kind))
	body := strings.TrimSpace(executableDefinitionBody(definition))
	factLike := kind == "fact" || kind == "evidence" ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(definition.DefinitionID)), "fact:") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(definition.DefinitionID)), "evidence:")
	ruleLike := kind == "rule" || kind == "guard" || (kind == "" && definition.Rule != nil)
	item := analyzedExecutableDefinition{
		definition: definition,
		kind:       kind,
		ruleLike:   ruleLike,
		factLike:   factLike,
	}
	if body == "" {
		item.providedNames = manifestProvidedNames(definition, "", false)
		return item, nil
	}
	unit, err := parseManifestExecutableUnit(body)
	if err != nil {
		return item, manifestInvalidExecutableBodyError(definition, ruleLike, err)
	}
	if err := validateUnitDecls(unit); err != nil {
		return item, manifestInvalidExecutableBodyError(definition, ruleLike, err)
	}
	if len(unit.Clauses) == 0 {
		return item, manifestInvalidExecutableBodyError(definition, ruleLike, invalidMangleRule("rule text must contain at least one clause"))
	}
	if !item.ruleLike && kind == "" && definition.Rule == nil {
		for _, clause := range unit.Clauses {
			if len(clause.Premises) > 0 {
				item.ruleLike = true
				break
			}
		}
	}
	if item.ruleLike {
		if err := validateSingleRuleUnit(unit); err != nil {
			return item, manifestInvalidExecutableBodyError(definition, true, err)
		}
	}
	head := unit.Clauses[0].Head
	item.headName = head.Predicate.Symbol
	item.headArity = head.Predicate.Arity
	item.usable = true
	item.references = collectManifestClauseReferences(unit)
	if item.ruleLike {
		if err := validateManifestExecutableMetadata(definition, item.headName, item.headArity, aliases, signatures); err != nil {
			return item, err
		}
	}
	item.providedNames = manifestProvidedNames(definition, item.headName, true)
	return item, nil
}

func parseManifestExecutableUnit(body string) (parse.SourceUnit, error) {
	unit, err := parseSourceUnit(body)
	if err == nil {
		return unit, nil
	}
	normalized := normalizeLegacyMangleConstants(body)
	if normalized == body {
		return parse.SourceUnit{}, err
	}
	return parseSourceUnit(normalized)
}

// normalizeLegacyMangleConstants accepts legacy snapshots that wrote bare
// lowercase constants inside argument lists instead of Mangle's /name form.
func normalizeLegacyMangleConstants(source string) string {
	var builder strings.Builder
	builder.Grow(len(source) + 8)
	inString := false
	escaped := false
	for i := 0; i < len(source); {
		current := source[i]
		if inString {
			builder.WriteByte(current)
			switch {
			case escaped:
				escaped = false
			case current == '\\':
				escaped = true
			case current == '"':
				inString = false
			}
			i++
			continue
		}
		if current == '"' {
			inString = true
			builder.WriteByte(current)
			i++
			continue
		}
		if isLegacyIdentifierStart(current) {
			end := scanLegacyIdentifier(source, i)
			if shouldPrefixLegacyConstant(source, i, end) {
				builder.WriteByte('/')
			}
			builder.WriteString(source[i:end])
			i = end
			continue
		}
		builder.WriteByte(current)
		i++
	}
	return builder.String()
}

func isLegacyIdentifierStart(ch byte) bool {
	return ch >= 'a' && ch <= 'z'
}

func isLegacyIdentifierChar(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
}

func scanLegacyIdentifier(source string, start int) int {
	end := start
	for end < len(source) && isLegacyIdentifierChar(source[end]) {
		end++
	}
	return end
}

func nextSignificantByte(source string, after int) byte {
	for i := after; i < len(source); i++ {
		if source[i] != ' ' && source[i] != '\t' && source[i] != '\n' && source[i] != '\r' {
			return source[i]
		}
	}
	return 0
}

func previousSignificantByte(source string, before int) byte {
	for i := before - 1; i >= 0; i-- {
		if source[i] != ' ' && source[i] != '\t' && source[i] != '\n' && source[i] != '\r' {
			return source[i]
		}
	}
	return 0
}

func shouldPrefixLegacyConstant(source string, start, end int) bool {
	next := nextSignificantByte(source, end)
	if next == '(' {
		return false
	}
	previous := previousSignificantByte(source, start)
	return (previous == '(' || previous == ',') && (next == ',' || next == ')')
}

func manifestInvalidExecutableBodyError(
	definition ExecutableDefinition,
	ruleLike bool,
	cause error,
) error {
	if ruleLike {
		dependency := &MissingDependencyError{
			Kind:    "rule",
			ID:      executableRuleIdentity(definition),
			Version: executableDefinitionVersion(definition),
			Reason:  fmt.Sprintf("invalid executable Mangle body: %v", cause),
		}
		return fmt.Errorf("%w: %w", ErrInvalidMangleRule, dependency)
	}
	return fmt.Errorf("%w: executable definition %q: %w", ErrInvalidMangleRule, definition.DefinitionID, cause)
}

func validateManifestExecutableMetadata(
	definition ExecutableDefinition,
	headName string,
	headArity int,
	aliases manifestPredicateAliases,
	signatures manifestSignatureLookup,
) error {
	if predicate := strings.TrimSpace(definition.Predicate); predicate != "" &&
		!manifestPredicateNamesEquivalent(aliases, predicate, headName) {
		return fmt.Errorf(
			"%w: executable definition %q predicate %q disagrees with rule head %q",
			ErrInvalidInput, definition.DefinitionID, predicate, headName,
		)
	}
	if definition.Rule != nil {
		if headPredicate := strings.TrimSpace(definition.Rule.HeadPredicate); headPredicate != "" &&
			!manifestPredicateNamesEquivalent(aliases, headPredicate, headName) {
			return fmt.Errorf(
				"%w: executable definition %q rule head predicate %q disagrees with body head %q",
				ErrInvalidInput, definition.DefinitionID, headPredicate, headName,
			)
		}
		if definition.Rule.HeadArity > 0 && definition.Rule.HeadArity != headArity {
			return fmt.Errorf(
				"%w: executable definition %q rule head arity %d disagrees with body arity %d",
				ErrInvalidInput, definition.DefinitionID, definition.Rule.HeadArity, headArity,
			)
		}
	}
	if signature, ok := signatures.lookup(headName, aliases); ok && signature.Arity != headArity {
		return &MissingDependencyError{
			Kind:    "rule",
			ID:      executableRuleIdentity(definition),
			Version: executableDefinitionVersion(definition),
			Reason: fmt.Sprintf(
				"predicate %s/%d does not match frozen signature arity %d",
				headName, headArity, signature.Arity,
			),
		}
	}
	return nil
}

func manifestPredicateNamesEquivalent(aliases manifestPredicateAliases, left, right string) bool {
	return aliases.resolve(strings.TrimSpace(left)) == aliases.resolve(strings.TrimSpace(right))
}

func manifestProvidedNames(definition ExecutableDefinition, headName string, parsed bool) []string {
	names := make(map[string]bool)
	add := func(name string) {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			names[trimmed] = true
		}
	}
	if parsed {
		add(headName)
	}
	add(definition.Predicate)
	if definition.Rule != nil {
		add(definition.Rule.HeadPredicate)
	}
	if len(names) == 0 {
		add(stripExecutableIDPrefix(definition.DefinitionID))
		if definition.Rule != nil {
			add(stripExecutableIDPrefix(definition.Rule.ID))
		}
	}
	return stage7SortedStringKeys(names)
}

func collectManifestClauseReferences(unit parse.SourceUnit) []manifestPredicateUse {
	seen := make(map[manifestPredicateUse]bool)
	addAtom := func(atom ast.Atom) {
		if atom.Predicate.IsBuiltin() || atom.Predicate.Symbol == "" {
			return
		}
		seen[manifestPredicateUse{Name: atom.Predicate.Symbol, Arity: atom.Predicate.Arity}] = true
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
	references := make([]manifestPredicateUse, 0, len(seen))
	for reference := range seen {
		references = append(references, reference)
	}
	sort.Slice(references, func(i, j int) bool {
		if references[i].Name != references[j].Name {
			return references[i].Name < references[j].Name
		}
		return references[i].Arity < references[j].Arity
	})
	return references
}

func resolvePinnedDefinitionIndex(
	ruleID string,
	analyzed []analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
) (int, bool, error) {
	exactMatches := make([]int, 0, 1)
	for i := range analyzed {
		for _, exactID := range executableExactIDs(analyzed[i].definition) {
			if exactID == ruleID {
				exactMatches = append(exactMatches, i)
				break
			}
		}
	}
	if len(exactMatches) > 1 {
		return 0, false, fmt.Errorf(
			"%w: pinned rule dependency %q resolves to multiple executable definitions",
			ErrInvalidInput, ruleID,
		)
	}
	if len(exactMatches) == 1 {
		return exactMatches[0], true, nil
	}
	normalized := aliases.resolve(stripExecutableIDPrefix(ruleID))
	matches := make([]int, 0, 1)
	for i := range analyzed {
		if executableNormalizedKeys(analyzed[i], aliases)[normalized] {
			matches = append(matches, i)
		}
	}
	if len(matches) > 1 {
		return 0, false, fmt.Errorf(
			"%w: pinned rule dependency %q resolves to multiple executable definitions",
			ErrInvalidInput, ruleID,
		)
	}
	if len(matches) == 1 {
		return matches[0], true, nil
	}
	return 0, false, nil
}

func executableExactIDs(definition ExecutableDefinition) []string {
	ids := make(map[string]bool)
	if id := strings.TrimSpace(definition.DefinitionID); id != "" {
		ids[id] = true
	}
	if definition.Rule != nil {
		if id := strings.TrimSpace(definition.Rule.ID); id != "" {
			ids[id] = true
		}
	}
	return stage7SortedStringKeys(ids)
}

func executableNormalizedKeys(
	item analyzedExecutableDefinition,
	aliases manifestPredicateAliases,
) map[string]bool {
	keys := make(map[string]bool)
	add := func(name string) {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			keys[aliases.resolve(trimmed)] = true
		}
	}
	add(stripExecutableIDPrefix(item.definition.DefinitionID))
	if item.definition.Rule != nil {
		add(stripExecutableIDPrefix(item.definition.Rule.ID))
	}
	for _, name := range item.providedNames {
		add(name)
	}
	return keys
}

func stripExecutableIDPrefix(id string) string {
	trimmed := strings.TrimSpace(id)
	for _, prefix := range []string{"rule:", "guard:", "state:", "transition:", "fact:", "evidence:"} {
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return trimmed
}

func executableRuleIdentity(definition ExecutableDefinition) string {
	if definition.Rule != nil {
		if id := strings.TrimSpace(definition.Rule.ID); id != "" {
			return id
		}
	}
	if id := strings.TrimSpace(definition.DefinitionID); id != "" {
		return id
	}
	return strings.TrimSpace(definition.Predicate)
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

func executableDefinitionBody(definition ExecutableDefinition) string {
	if definition.Rule != nil && strings.TrimSpace(definition.Rule.MangleClause) != "" {
		return definition.Rule.MangleClause
	}
	return definition.Clause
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

// BuildSemanticManifest freezes a manifest by cloning the input, computing its
// canonical SemanticDigest, and validating dependency closure. The input is
// never mutated; any missing or mismatched dependency fails closed.
func BuildSemanticManifest(manifest SemanticManifest) (SemanticManifest, error) {
	built := manifest.Clone()
	built.SemanticDigest = ""
	digest, err := built.ComputeSemanticDigest()
	if err != nil {
		return SemanticManifest{}, err
	}
	built.SemanticDigest = digest
	if err := built.Validate(); err != nil {
		return SemanticManifest{}, err
	}
	return built, nil
}

// ResolveExecutableDefinition returns the frozen executable definition with the
// requested id, if present.
func (m SemanticManifest) ResolveExecutableDefinition(definitionID string) (ExecutableDefinition, bool) {
	for _, definition := range m.ExecutableDefinitions {
		if definition.DefinitionID == definitionID {
			return definition.Clone(), true
		}
	}
	return ExecutableDefinition{}, false
}

// ResolveDependencyClosure returns the frozen executable definitions that
// satisfy the manifest's complete validated dependency closure, ordered by
// definition id. Any incomplete or mismatched dependency fails closed with no
// partial executable slice.
func (m SemanticManifest) ResolveDependencyClosure() ([]ExecutableDefinition, error) {
	if err := validateManifestStructure(m); err != nil {
		return nil, err
	}
	analysis, err := resolveManifestClosure(m)
	if err != nil {
		return nil, err
	}
	resolved := make([]ExecutableDefinition, len(analysis.pinned))
	for i := range analysis.pinned {
		resolved[i] = analysis.pinned[i].Clone()
	}
	return resolved, nil
}

func sortedExecutableDefinitions(definitions []ExecutableDefinition) []ExecutableDefinition {
	ordered := make([]ExecutableDefinition, len(definitions))
	copy(ordered, definitions)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].DefinitionID < ordered[j].DefinitionID
	})
	return ordered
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
	VersionVector   map[string]uint64           `json:"version_vector"`
	TimeMapping     map[string]SnapshotSequence `json:"time_mapping"`
	Coverage        CoverageProof               `json:"coverage"`
	SnapshotDigest  string                      `json:"snapshot_digest,omitempty"`
}

func (s VerifiedSnapshot) Clone() VerifiedSnapshot {
	out := s
	out.VersionVector = maps.Clone(s.VersionVector)
	out.TimeMapping = maps.Clone(s.TimeMapping)
	out.Coverage = CoverageProof{
		WindowClosed:        s.Coverage.WindowClosed,
		SourceWatermarks:    maps.Clone(s.Coverage.SourceWatermarks),
		RequiredWatermarks:  maps.Clone(s.Coverage.RequiredWatermarks),
		PermissionsComplete: s.Coverage.PermissionsComplete,
		NotTruncated:        s.Coverage.NotTruncated,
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
