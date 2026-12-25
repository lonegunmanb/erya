package domain

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type Visibility string

const (
	VisibilityPublic   Visibility = "PUBLIC"
	VisibilityInternal Visibility = "INTERNAL"
	VisibilityPrivate  Visibility = "PRIVATE"
)

func (v Visibility) Valid() bool {
	switch v {
	case VisibilityPublic, VisibilityInternal, VisibilityPrivate:
		return true
	default:
		return false
	}
}

func normalizeVisibility(raw Visibility, field string) (Visibility, error) {
	if raw == "" {
		return VisibilityInternal, nil
	}
	if !raw.Valid() {
		return "", fmt.Errorf("%w: %s must be PUBLIC, INTERNAL, or PRIVATE", ErrInvalidInput, field)
	}
	return raw, nil
}

// ObjectKind identifies the ontological category of a catalog entity.
type ObjectKind string

const (
	ObjectKindEntity            ObjectKind = "entity"
	ObjectKindType              ObjectKind = "type"
	ObjectKindEvent             ObjectKind = "event"
	ObjectKindProcessDefinition ObjectKind = "process_definition"
	ObjectKindProcessInstance   ObjectKind = "process_instance"

	// DefaultObjectKind is applied to legacy entities that carry no explicit kind.
	DefaultObjectKind ObjectKind = ObjectKindEntity
)

// Valid reports whether the kind is one of the five Stage 7 object kinds.
func (k ObjectKind) Valid() bool {
	switch k {
	case ObjectKindEntity,
		ObjectKindType,
		ObjectKindEvent,
		ObjectKindProcessDefinition,
		ObjectKindProcessInstance:
		return true
	default:
		return false
	}
}

// Effective returns the persisted kind or the backward-compatible default.
func (k ObjectKind) Effective() ObjectKind {
	if k == "" {
		return DefaultObjectKind
	}
	return k
}

// NormalizeObjectKind validates a kind and defaults the empty legacy value to entity.
func NormalizeObjectKind(raw ObjectKind) (ObjectKind, error) {
	if raw == "" {
		return DefaultObjectKind, nil
	}
	if !raw.Valid() {
		return "", fmt.Errorf("%w: object_kind must be entity, type, event, process_definition, or process_instance", ErrInvalidInput)
	}
	return raw, nil
}

// ParseObjectKind parses and validates a wire-level object kind string.
func ParseObjectKind(raw string) (ObjectKind, error) {
	return NormalizeObjectKind(ObjectKind(raw))
}

// AllObjectKinds returns the frozen Wave A object kind order.
func AllObjectKinds() []ObjectKind {
	return []ObjectKind{
		ObjectKindEntity,
		ObjectKindType,
		ObjectKindEvent,
		ObjectKindProcessDefinition,
		ObjectKindProcessInstance,
	}
}

type ImportMode string

const (
	ImportOntologyAndRules      ImportMode = "ONTOLOGY_AND_RULES"
	ImportOntologyRulesAndFacts ImportMode = "ONTOLOGY_RULES_AND_FACTS"
)

func (m ImportMode) Valid() bool {
	switch m {
	case ImportOntologyAndRules, ImportOntologyRulesAndFacts:
		return true
	default:
		return false
	}
}

type PackageImport struct {
	SpacePath        string            `json:"space_path"`
	Mode             ImportMode        `json:"mode,omitempty"`
	PredicateAliases map[string]string `json:"predicate_aliases,omitempty"`
}

type EntityMeta struct {
	EntityID        string     `json:"entity_id"`
	OwnerSpacePath  string     `json:"owner_space_path"`
	Visibility      Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks bool       `json:"auto_accept_links,omitempty"`
	Archived        bool       `json:"archived,omitempty"`
	ArchivedAtSeq   uint64     `json:"archived_at_seq,omitempty"`
	ArchivedBy      string     `json:"archived_by,omitempty"`
	ArchiveBatchID  string     `json:"archive_batch_id,omitempty"`
	ArchiveMode     string     `json:"archive_mode,omitempty"`
	ObjectKind      ObjectKind `json:"object_kind,omitempty"`
}

// EffectiveObjectKind returns the entity's explicit kind or the legacy default.
func (m EntityMeta) EffectiveObjectKind() ObjectKind {
	return m.ObjectKind.Effective()
}

type PredicateConflict struct {
	Predicate string   `json:"predicate"`
	Spaces    []string `json:"spaces"`
}

type PredicateConflictError struct {
	Conflicts []PredicateConflict `json:"conflicts"`
}

func (e PredicateConflictError) Error() string {
	if len(e.Conflicts) == 0 {
		return ErrPredicateConflict.Error()
	}
	parts := make([]string, len(e.Conflicts))
	for i, conflict := range e.Conflicts {
		parts[i] = fmt.Sprintf("%s [%s]", conflict.Predicate, strings.Join(conflict.Spaces, ","))
	}
	return fmt.Sprintf("%s: %s", ErrPredicateConflict.Error(), strings.Join(parts, "; "))
}

func (e PredicateConflictError) Unwrap() error {
	return ErrPredicateConflict
}

func clonePackageImports(imports []PackageImport) []PackageImport {
	if imports == nil {
		return nil
	}
	cloned := make([]PackageImport, len(imports))
	for i, imp := range imports {
		imp.PredicateAliases = maps.Clone(imp.PredicateAliases)
		cloned[i] = imp
	}
	return cloned
}

func EffectiveObjectVisibility(pkgVis, objVis Visibility) Visibility {
	pkg := pkgVis
	if pkg == "" {
		pkg = VisibilityInternal
	}
	if pkg == VisibilityPrivate || !pkg.Valid() {
		return VisibilityPrivate
	}
	obj := objVis
	if obj == "" {
		obj = VisibilityInternal
	}
	if !obj.Valid() {
		return VisibilityPrivate
	}
	return obj
}

func CanSpaceReferenceObject(
	cat CatalogState,
	viewerSpace string,
	ownerSpace string,
	objVis Visibility,
) (bool, error) {
	viewer, err := NormalizeSpacePath(viewerSpace)
	if err != nil {
		return false, err
	}
	owner, err := NormalizeSpacePath(ownerSpace)
	if err != nil {
		return false, err
	}
	viewerNode, ok := cat.Spaces[viewer]
	if !ok {
		return false, spaceNotFound(viewer)
	}
	if viewerNode.Archived || !archiveSpaceVisible(cat, viewer) {
		return false, nil
	}
	ownerNode, ok := cat.Spaces[owner]
	if !ok {
		return false, spaceNotFound(owner)
	}
	if ownerNode.Archived || !archiveSpaceVisible(cat, owner) {
		return false, nil
	}
	if (objVis != "" && !objVis.Valid()) ||
		(ownerNode.PackageVisibility != "" && !ownerNode.PackageVisibility.Valid()) {
		return false, nil
	}
	if viewer == owner {
		return true, nil
	}
	effective := EffectiveObjectVisibility(ownerNode.PackageVisibility, objVis)
	switch effective {
	case VisibilityPublic:
		return true, nil
	case VisibilityInternal:
		return IsStrictAncestor(owner, viewer), nil
	case VisibilityPrivate:
		return false, nil
	default:
		return false, nil
	}
}

func CanCallerReadObject(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	ownerSpace string,
	objVis Visibility,
) (bool, error) {
	referenceable, err := CanSpaceReferenceObject(cat, viewerSpace, ownerSpace, objVis)
	if err != nil || !referenceable {
		return false, err
	}
	owner, err := NormalizeSpacePath(ownerSpace)
	if err != nil {
		return false, err
	}
	perm, err := EffectivePermissions(cat, caller, owner)
	if err != nil {
		return false, err
	}
	return perm.Has(PermRead), nil
}

func SetSpaceVisibility(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	packageVisibility Visibility,
	defaultObjectVisibility Visibility,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	pkgVis, err := normalizeVisibility(packageVisibility, "package_visibility")
	if err != nil {
		return cat, err
	}
	objVis, err := normalizeVisibility(defaultObjectVisibility, "default_object_visibility")
	if err != nil {
		return cat, err
	}
	node, ok := cat.Spaces[norm]
	if !ok {
		return cat, spaceNotFound(norm)
	}
	if err := authorizeGovernance(cat, actor, norm); err != nil {
		return cat, err
	}
	next := cat.Clone()
	node = node.Clone()
	node.PackageVisibility = pkgVis
	node.DefaultObjectVisibility = objVis
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func SetSpaceImports(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	spacePath string,
	imports []PackageImport,
) (CatalogState, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, err
	}
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return cat, err
	}
	node, ok := cat.Spaces[norm]
	if !ok {
		return cat, spaceNotFound(norm)
	}
	if err := authorizeGovernance(cat, actor, norm); err != nil {
		return cat, err
	}
	normalized, err := normalizeSpaceImports(cat, actor, norm, imports)
	if err != nil {
		return cat, err
	}
	next := cat.Clone()
	node = node.Clone()
	node.Imports = normalized
	next.Spaces[norm] = node
	next.Generation++
	return next, nil
}

func normalizeSpaceImports(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	selfPath string,
	imports []PackageImport,
) ([]PackageImport, error) {
	if len(imports) == 0 {
		return clonePackageImports(imports), nil
	}
	byPath := make(map[string]PackageImport, len(imports))
	for _, imp := range imports {
		normalized, err := normalizeOneImport(cat, actor, selfPath, imp)
		if err != nil {
			return nil, err
		}
		existing, exists := byPath[normalized.SpacePath]
		if exists {
			if existing.Mode != normalized.Mode ||
				!maps.Equal(existing.PredicateAliases, normalized.PredicateAliases) {
				return nil, fmt.Errorf("%w: conflicting duplicate import for %q", ErrInvalidInput, normalized.SpacePath)
			}
			continue
		}
		byPath[normalized.SpacePath] = normalized
	}
	result := make([]PackageImport, 0, len(byPath))
	for _, imp := range byPath {
		result = append(result, imp)
	}
	slices.SortFunc(result, func(a, b PackageImport) int {
		return strings.Compare(a.SpacePath, b.SpacePath)
	})
	return result, nil
}

func normalizeOneImport(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	selfPath string,
	imp PackageImport,
) (PackageImport, error) {
	target, err := NormalizeSpacePath(imp.SpacePath)
	if err != nil {
		return PackageImport{}, err
	}
	if target == selfPath {
		return PackageImport{}, fmt.Errorf("%w: space %q cannot import itself", ErrInvalidInput, selfPath)
	}
	mode := imp.Mode
	if mode == "" {
		mode = ImportOntologyAndRules
	}
	if !mode.Valid() {
		return PackageImport{}, fmt.Errorf("%w: invalid import mode %q", ErrInvalidInput, imp.Mode)
	}
	if err := validateImportAliases(imp.PredicateAliases); err != nil {
		return PackageImport{}, err
	}
	if err := requireImportTargetReadable(cat, actor, target); err != nil {
		return PackageImport{}, err
	}
	return PackageImport{
		SpacePath:        target,
		Mode:             mode,
		PredicateAliases: maps.Clone(imp.PredicateAliases),
	}, nil
}

func requireImportTargetReadable(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	target string,
) error {
	if _, ok := cat.Spaces[target]; !ok {
		return spaceNotFound(target)
	}
	perm, err := EffectivePermissions(cat, actor, target)
	if err != nil {
		return err
	}
	if !perm.Has(PermRead) {
		return spaceNotFound(target)
	}
	return nil
}

func validateImportAliases(aliases map[string]string) error {
	if len(aliases) == 0 {
		return nil
	}
	names := make([]string, 0, len(aliases))
	for oldName := range aliases {
		names = append(names, oldName)
	}
	slices.Sort(names)
	for _, oldName := range names {
		newName := aliases[oldName]
		if !isValidPredicateAliasName(oldName) || !isValidPredicateAliasName(newName) {
			return fmt.Errorf("%w: invalid predicate alias %q -> %q", ErrInvalidInput, oldName, newName)
		}
	}
	return nil
}

func isValidPredicateAliasName(name string) bool {
	if !isValidOntologyIdentifier(name) {
		return false
	}
	parsed, err := parse.PredicateName(name)
	return err == nil && parsed == name
}

type ImportedOntology struct {
	SpacePath string
	Import    PackageImport
	Layer     OntologyLayer
}

type predicateDefinition struct {
	space      string
	originName string
	term       TermDef
}

type ruleOrigin struct {
	space    string
	sourceID string
	local    bool
}

func MergeImportedOntologies(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	local OntologyLayer,
	imports []ImportedOntology,
) (OntologyLayer, error) {
	viewer, err := NormalizeSpacePath(viewerSpace)
	if err != nil {
		return OntologyLayer{}, err
	}
	sorted := slices.Clone(imports)
	slices.SortFunc(sorted, func(a, b ImportedOntology) int {
		return strings.Compare(importSpacePath(a), importSpacePath(b))
	})
	merged := local.Clone()
	defs := make(map[string][]predicateDefinition)
	origins := make(map[string]ruleOrigin, len(merged.Rules))
	registerLocalDefinitions(merged, viewer, defs)
	registerLocalRuleOrigins(merged.Rules, viewer, origins)
	for _, imp := range sorted {
		if err := mergeOneImport(cat, caller, viewer, imp, &merged, defs, origins); err != nil {
			return OntologyLayer{}, err
		}
	}
	conflicts := collectPredicateConflicts(defs)
	if len(conflicts) > 0 {
		return OntologyLayer{}, &PredicateConflictError{Conflicts: conflicts}
	}
	return merged, nil
}

func registerLocalDefinitions(
	merged OntologyLayer,
	viewer string,
	defs map[string][]predicateDefinition,
) {
	for _, key := range sortedTermKeys(merged.Terms) {
		term := cloneTermDef(merged.Terms[key])
		name := term.Name
		if name == "" {
			name = key
			term.Name = name
		}
		defs[name] = append(defs[name], predicateDefinition{
			space:      viewer,
			originName: name,
			term:       term,
		})
	}
}

func registerLocalRuleOrigins(rules map[string]RuleDef, viewer string, origins map[string]ruleOrigin) {
	for key := range rules {
		origins[key] = ruleOrigin{space: viewer, sourceID: key, local: true}
	}
}

func importSpacePath(imp ImportedOntology) string {
	if imp.SpacePath != "" {
		return imp.SpacePath
	}
	return imp.Import.SpacePath
}

func mergeOneImport(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer string,
	imp ImportedOntology,
	merged *OntologyLayer,
	defs map[string][]predicateDefinition,
	origins map[string]ruleOrigin,
) error {
	owner, err := NormalizeSpacePath(importSpacePath(imp))
	if err != nil {
		return err
	}
	if _, ok := cat.Spaces[owner]; !ok {
		return spaceNotFound(owner)
	}
	aliases := imp.Import.PredicateAliases
	if err := validateImportAliases(aliases); err != nil {
		return err
	}
	if err := mergeImportedTerms(cat, caller, viewer, owner, imp.Layer, aliases, merged, defs); err != nil {
		return err
	}
	return mergeImportedRules(cat, caller, viewer, owner, imp.Layer, aliases, merged, origins)
}

func mergeImportedTerms(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer string,
	owner string,
	layer OntologyLayer,
	aliases map[string]string,
	merged *OntologyLayer,
	defs map[string][]predicateDefinition,
) error {
	for _, key := range sortedTermKeys(layer.Terms) {
		term := cloneTermDef(layer.Terms[key])
		visible, err := CanCallerReadObject(cat, caller, viewer, owner, term.Visibility)
		if err != nil {
			return err
		}
		if !visible {
			continue
		}
		originalName := term.Name
		if originalName == "" {
			originalName = key
		}
		term.Name = originalName
		if newName, ok := aliases[originalName]; ok && newName != "" {
			term.Name = newName
		}
		name := term.Name
		defs[name] = append(defs[name], predicateDefinition{
			space:      owner,
			originName: originalName,
			term:       term,
		})
		if _, exists := merged.Terms[name]; !exists {
			merged.Terms[name] = term
		}
	}
	return nil
}

func mergeImportedRules(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer string,
	owner string,
	layer OntologyLayer,
	aliases map[string]string,
	merged *OntologyLayer,
	origins map[string]ruleOrigin,
) error {
	for _, key := range sortedRuleKeys(layer.Rules) {
		rule := cloneRuleDef(layer.Rules[key])
		visible, err := CanCallerReadObject(cat, caller, viewer, owner, rule.Visibility)
		if err != nil {
			return err
		}
		if !visible {
			continue
		}
		rewritten, err := rewriteRuleAliases(rule, aliases)
		if err != nil {
			return err
		}
		sourceID := rewritten.ID
		if sourceID == "" {
			sourceID = key
		}
		assignedID, keep := assignImportedRuleID(origins, owner, sourceID)
		if !keep {
			continue
		}
		rewritten.ID = assignedID
		merged.Rules[assignedID] = rewritten
		origins[assignedID] = ruleOrigin{space: owner, sourceID: sourceID}
	}
	return nil
}

func assignImportedRuleID(
	origins map[string]ruleOrigin,
	owner string,
	sourceID string,
) (string, bool) {
	if existing, exists := origins[sourceID]; exists {
		if !existing.local && existing.space == owner && existing.sourceID == sourceID {
			return "", false
		}
		base := owner + ":" + sourceID
		candidate := base
		for suffix := 2; ; suffix++ {
			existing, exists = origins[candidate]
			if !exists {
				return candidate, true
			}
			if !existing.local && existing.space == owner && existing.sourceID == sourceID {
				return "", false
			}
			candidate = fmt.Sprintf("%s#%d", base, suffix)
		}
	}
	return sourceID, true
}

func sortedTermKeys(terms map[string]TermDef) []string {
	keys := make([]string, 0, len(terms))
	for key := range terms {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func sortedRuleKeys(rules map[string]RuleDef) []string {
	keys := make([]string, 0, len(rules))
	for key := range rules {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func rewriteRuleAliases(rule RuleDef, aliases map[string]string) (RuleDef, error) {
	if len(aliases) == 0 {
		return rule, nil
	}
	unit, err := parseSourceUnit(rule.MangleClause)
	if err != nil {
		return RuleDef{}, err
	}
	if len(unit.Clauses) != 1 {
		return RuleDef{}, invalidMangleRule("imported rule must contain exactly one clause")
	}
	rewritten, changed, expectedReplaced := rewriteClausePredicates(unit.Clauses[0], aliases)
	if !changed {
		return rule, nil
	}
	clauseText, replaced := rewritePredicateTokens(rule.MangleClause, aliases)
	if replaced != expectedReplaced || expectedReplaced == 0 {
		return RuleDef{}, invalidMangleRule("imported rule alias rewrite did not match parsed predicates")
	}
	reparsed, err := parseSourceUnit(clauseText)
	if err != nil {
		return RuleDef{}, err
	}
	if len(reparsed.Clauses) != 1 ||
		reparsed.Clauses[0].Head.Predicate.Symbol != rewritten.Head.Predicate.Symbol ||
		reparsed.Clauses[0].Head.Predicate.Arity != rewritten.Head.Predicate.Arity {
		return RuleDef{}, invalidMangleRule("rewritten imported rule failed parser validation")
	}
	rule.MangleClause = clauseText
	rule.HeadPredicate = rewritten.Head.Predicate.Symbol
	rule.HeadArity = rewritten.Head.Predicate.Arity
	return rule, nil
}

func rewriteClausePredicates(clause ast.Clause, aliases map[string]string) (ast.Clause, bool, int) {
	head, changed := rewriteAtomPredicate(clause.Head, aliases)
	clause.Head = head
	replaced := 0
	if changed {
		replaced++
	}
	if clause.Premises == nil {
		return clause, changed, replaced
	}
	premises := make([]ast.Term, len(clause.Premises))
	for i, premise := range clause.Premises {
		rewritten, premiseChanged := rewriteTermPredicate(premise, aliases)
		if premiseChanged {
			changed = true
			replaced++
		}
		premises[i] = rewritten
	}
	clause.Premises = premises
	return clause, changed, replaced
}

func rewriteAtomPredicate(atom ast.Atom, aliases map[string]string) (ast.Atom, bool) {
	replacement, ok := aliases[atom.Predicate.Symbol]
	if !ok || replacement == "" || replacement == atom.Predicate.Symbol {
		return atom, false
	}
	atom.Predicate.Symbol = replacement
	return atom, true
}

func rewriteTermPredicate(term ast.Term, aliases map[string]string) (ast.Term, bool) {
	switch t := term.(type) {
	case ast.Atom:
		atom, changed := rewriteAtomPredicate(t, aliases)
		return atom, changed
	case ast.NegAtom:
		atom, changed := rewriteAtomPredicate(t.Atom, aliases)
		return ast.NegAtom{Atom: atom}, changed
	case ast.TemporalAtom:
		atom, changed := rewriteAtomPredicate(t.Atom, aliases)
		return ast.TemporalAtom{Atom: atom, Interval: t.Interval}, changed
	case ast.TemporalLiteral:
		literal, changed := rewriteTermPredicate(t.Literal, aliases)
		return ast.TemporalLiteral{Literal: literal, Operator: t.Operator, Interval: t.Interval}, changed
	default:
		return term, false
	}
}

func rewritePredicateTokens(source string, aliases map[string]string) (string, int) {
	var out strings.Builder
	last := 0
	replacements := 0
	for i := 0; i < len(source); {
		next, replacement, replaced := scanMangleToken(source, i, aliases)
		if replaced {
			out.WriteString(source[last:i])
			out.WriteString(replacement)
			last = next
			replacements++
		}
		i = next
	}
	if replacements == 0 {
		return source, 0
	}
	out.WriteString(source[last:])
	return out.String(), replacements
}

func scanMangleToken(src string, i int, aliases map[string]string) (int, string, bool) {
	c := src[i]
	switch {
	case isMangleSpace(c):
		return i + 1, "", false
	case c == '#':
		return scanMangleComment(src, i), "", false
	case c == '"' || c == '\'' || c == '`':
		return scanMangleString(src, i), "", false
	case c == '/':
		return scanMangleConstant(src, i), "", false
	case isMangleDigit(c):
		return scanMangleNumber(src, i), "", false
	case c == '-':
		if i+1 < len(src) && (isMangleDigit(src[i+1]) || src[i+1] == '.') {
			return scanMangleNumber(src, i), "", false
		}
		return i + 1, "", false
	case c == '.':
		if i+1 < len(src) && isMangleDigit(src[i+1]) {
			return scanMangleNumber(src, i), "", false
		}
		return i + 1, "", false
	case c >= 'A' && c <= 'Z':
		return scanMangleWord(src, i+1), "", false
	case c == '_':
		return scanMangleWord(src, i+1), "", false
	case c == ':':
		if i+1 < len(src) && src[i+1] >= 'a' && src[i+1] <= 'z' {
			return scanMangleWord(src, i+2), "", false
		}
		return i + 1, "", false
	case c >= 'a' && c <= 'z':
		return scanMangleLowerToken(src, i, aliases)
	default:
		return i + 1, "", false
	}
}

func scanMangleLowerToken(src string, i int, aliases map[string]string) (int, string, bool) {
	if src[i] == 'b' && i+1 < len(src) && (src[i+1] == '"' || src[i+1] == '\'' || src[i+1] == '`') {
		return scanMangleString(src, i+1), "", false
	}
	end := scanMangleWord(src, i+1)
	token := src[i:end]
	if isMangleReservedKeyword(token) || !manglePredicateFollows(src, end) {
		return end, "", false
	}
	replacement, ok := aliases[token]
	if !ok || replacement == "" || replacement == token {
		return end, "", false
	}
	return end, replacement, true
}

func scanMangleWord(src string, i int) int {
	j := i
	for j < len(src) {
		if isMangleNameChar(src[j]) {
			j++
			continue
		}
		if src[j] == '.' && j+1 < len(src) && isMangleNameChar(src[j+1]) {
			j += 2
			continue
		}
		break
	}
	return j
}

func scanMangleNumber(src string, i int) int {
	j := i
	for j < len(src) && isMangleNumberChar(src[j]) {
		j++
	}
	return j
}

func scanMangleConstant(src string, i int) int {
	j := i + 1
	for j < len(src) && (isMangleConstantChar(src[j]) || src[j] == '/') {
		j++
	}
	return j
}

func scanMangleComment(src string, i int) int {
	j := i + 1
	for j < len(src) && src[j] != '\n' {
		j++
	}
	return j
}

func scanMangleString(src string, i int) int {
	quote := src[i]
	j := i + 1
	if quote == '`' {
		if offset := strings.IndexByte(src[j:], '`'); offset >= 0 {
			return j + offset + 1
		}
		return len(src)
	}
	for j < len(src) {
		if src[j] == '\\' && j+1 < len(src) {
			j += 2
			continue
		}
		if src[j] == quote {
			return j + 1
		}
		j++
	}
	return len(src)
}

func manglePredicateFollows(src string, i int) bool {
	j := i
	for j < len(src) {
		if isMangleSpace(src[j]) {
			j++
			continue
		}
		if src[j] == '#' {
			j = scanMangleComment(src, j)
			continue
		}
		break
	}
	return j < len(src) && src[j] == '('
}

func isMangleSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f'
}

func isMangleDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isMangleNameChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
		isMangleDigit(c) || c == ':' || c == '_'
}

func isMangleNumberChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
		isMangleDigit(c) || c == '.' || c == ':' || c == '+' || c == '-'
}

func isMangleConstantChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
		isMangleDigit(c) || c == '.' || c == '-' || c == '_' || c == '~' || c == '%'
}

func isMangleReservedKeyword(token string) bool {
	switch token {
	case "temporal", "descr", "inclusion", "now", "opt", "bound", "let", "do":
		return true
	default:
		return false
	}
}

func collectPredicateConflicts(defs map[string][]predicateDefinition) []PredicateConflict {
	conflicts := make([]PredicateConflict, 0)
	names := make([]string, 0, len(defs))
	for name := range defs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		list := defs[name]
		if !hasSignatureConflict(list) {
			continue
		}
		conflicts = append(conflicts, PredicateConflict{
			Predicate: name,
			Spaces:    uniqueSortedSpaces(list),
		})
	}
	return conflicts
}

func hasSignatureConflict(defs []predicateDefinition) bool {
	for i := 0; i < len(defs); i++ {
		for j := i + 1; j < len(defs); j++ {
			if predicateDefinitionsConflict(defs[i], defs[j]) {
				return true
			}
		}
	}
	return false
}

func predicateDefinitionsConflict(a, b predicateDefinition) bool {
	if a.space == b.space {
		if a.originName == b.originName {
			return signaturesConflict(a.term, b.term)
		}
		return true
	}
	return signaturesConflict(a.term, b.term)
}

func signaturesConflict(a, b TermDef) bool {
	if a.Kind != b.Kind || len(a.Roles) != len(b.Roles) {
		return true
	}
	for i := range a.Roles {
		if a.Roles[i].EntityKind != b.Roles[i].EntityKind {
			return true
		}
	}
	return false
}

func uniqueSortedSpaces(defs []predicateDefinition) []string {
	spaces := make([]string, 0, len(defs))
	for _, def := range defs {
		if !slices.Contains(spaces, def.space) {
			spaces = append(spaces, def.space)
		}
	}
	slices.Sort(spaces)
	return spaces
}
