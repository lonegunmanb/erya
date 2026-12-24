package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// RolePredicate is the generic Stage 7 role binding predicate name.
	RolePredicate = "role"
	// RoleArity is the fixed arity of role(Subject, RoleName, Object).
	RoleArity = 3
)

// ErrTypeCycle reports a cycle in the type subtype closure.
var ErrTypeCycle = errors.New("type hierarchy cycle")

// RoleFact is the generic role(Subject, RoleName, Object) binding fact.
type RoleFact struct {
	Subject  string `json:"subject"`
	RoleName string `json:"role_name"`
	Object   string `json:"object"`
}

func NewRoleFact(subject, roleName, object string) RoleFact {
	return RoleFact{Subject: subject, RoleName: roleName, Object: object}
}

func (f RoleFact) Predicate() string { return RolePredicate }

func (f RoleFact) Arity() int { return RoleArity }

func (f RoleFact) Args() []string {
	return []string{f.Subject, f.RoleName, f.Object}
}

func (f RoleFact) Validate() error {
	if err := requireNonBlankFields(
		"subject", f.Subject,
		"role_name", f.RoleName,
		"object", f.Object,
	); err != nil {
		return err
	}
	return nil
}

// RoleSpec declares the allowed target type(s) and cardinality of a role name.
type RoleSpec struct {
	Name           string   `json:"name"`
	TargetType     string   `json:"target_type,omitempty"`
	TargetTypes    []string `json:"target_types,omitempty"`
	Required       bool     `json:"required,omitempty"`
	MinCardinality int      `json:"min_cardinality,omitempty"`
	MaxCardinality int      `json:"max_cardinality,omitempty"`
}

func (s RoleSpec) Validate() error {
	if strings.TrimSpace(s.Name) == "" {
		return fmt.Errorf("%w: role spec name is required", ErrInvalidInput)
	}
	if s.MinCardinality < 0 || s.MaxCardinality < 0 {
		return fmt.Errorf("%w: role %q cardinality bounds must be non-negative", ErrInvalidInput, s.Name)
	}
	if s.MaxCardinality > 0 && s.MinCardinality > s.MaxCardinality {
		return fmt.Errorf("%w: role %q min cardinality exceeds max cardinality", ErrInvalidInput, s.Name)
	}
	if s.TargetType != "" && strings.TrimSpace(s.TargetType) == "" {
		return fmt.Errorf("%w: role %q target type must be non-blank", ErrInvalidInput, s.Name)
	}
	for _, target := range s.TargetTypes {
		if strings.TrimSpace(target) == "" {
			return fmt.Errorf("%w: role %q target type must be non-blank", ErrInvalidInput, s.Name)
		}
	}
	return nil
}

func (s RoleSpec) AllowedTargetTypes() []string {
	set := make(map[string]bool, len(s.TargetTypes)+1)
	if target := strings.TrimSpace(s.TargetType); target != "" {
		set[target] = true
	}
	for _, target := range s.TargetTypes {
		if trimmed := strings.TrimSpace(target); trimmed != "" {
			set[trimmed] = true
		}
	}
	out := make([]string, 0, len(set))
	for target := range set {
		out = append(out, target)
	}
	sort.Strings(out)
	return out
}

func (s RoleSpec) EffectiveMinCardinality() int {
	if s.MinCardinality > 0 {
		return s.MinCardinality
	}
	if s.Required {
		return 1
	}
	return 0
}

const (
	typeHierarchyInstanceOfKey = "instance_of"
	typeHierarchySubtypeOfKey  = "subtype_of"
)

// TypeHierarchy holds the frozen instance_of and subtype_of relations used to
// expand is_a checks deterministically. It is a map-backed value collection so
// pointer-receiver insertions persist even on zero or JSON-decoded values.
type TypeHierarchy map[string]map[string][]string

func NewTypeHierarchy() TypeHierarchy {
	return make(TypeHierarchy)
}

func (h TypeHierarchy) InstanceOf() map[string][]string {
	if h == nil {
		return nil
	}
	return h[typeHierarchyInstanceOfKey]
}

func (h TypeHierarchy) SubtypeOf() map[string][]string {
	if h == nil {
		return nil
	}
	return h[typeHierarchySubtypeOfKey]
}

func (h TypeHierarchy) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		InstanceOf map[string][]string `json:"instance_of,omitempty"`
		SubtypeOf  map[string][]string `json:"subtype_of,omitempty"`
	}{
		InstanceOf: h.InstanceOf(),
		SubtypeOf:  h.SubtypeOf(),
	})
}

func (h *TypeHierarchy) UnmarshalJSON(data []byte) error {
	return unmarshalTypeHierarchy(h, data)
}

func unmarshalTypeHierarchy(h *TypeHierarchy, data []byte) error {
	if h == nil {
		return fmt.Errorf("%w: nil type hierarchy receiver", ErrInvalidInput)
	}
	var wire struct {
		InstanceOf map[string][]string `json:"instance_of"`
		SubtypeOf  map[string][]string `json:"subtype_of"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	parsed := NewTypeHierarchy()
	if len(wire.InstanceOf) > 0 {
		parsed[typeHierarchyInstanceOfKey] = make(map[string][]string, len(wire.InstanceOf))
		for entityID, types := range wire.InstanceOf {
			parsed[typeHierarchyInstanceOfKey][entityID] = stage7SortedUniqueStrings(types)
		}
	}
	if len(wire.SubtypeOf) > 0 {
		parsed[typeHierarchySubtypeOfKey] = make(map[string][]string, len(wire.SubtypeOf))
		for subtypeID, supertypes := range wire.SubtypeOf {
			parsed[typeHierarchySubtypeOfKey][subtypeID] = stage7SortedUniqueStrings(supertypes)
		}
	}
	if err := parsed.Validate(); err != nil {
		return err
	}
	*h = parsed
	return nil
}

func (h TypeHierarchy) Clone() TypeHierarchy {
	out := NewTypeHierarchy()
	if len(h.InstanceOf()) > 0 {
		out[typeHierarchyInstanceOfKey] = make(map[string][]string, len(h.InstanceOf()))
		for entityID, types := range h.InstanceOf() {
			out[typeHierarchyInstanceOfKey][entityID] = stage7SortedUniqueStrings(types)
		}
	}
	if len(h.SubtypeOf()) > 0 {
		out[typeHierarchySubtypeOfKey] = make(map[string][]string, len(h.SubtypeOf()))
		for subtypeID, supertypes := range h.SubtypeOf() {
			out[typeHierarchySubtypeOfKey][subtypeID] = stage7SortedUniqueStrings(supertypes)
		}
	}
	return out
}

func (h *TypeHierarchy) AddInstanceOf(entityID, typeID string) error {
	if h == nil {
		return fmt.Errorf("%w: nil type hierarchy receiver", ErrInvalidInput)
	}
	if strings.TrimSpace(entityID) == "" || strings.TrimSpace(typeID) == "" {
		return fmt.Errorf("%w: instance_of requires non-blank entity and type", ErrInvalidInput)
	}
	return addTypeHierarchyInstanceOf(h, entityID, typeID)
}

func addTypeHierarchyInstanceOf(h *TypeHierarchy, entityID, typeID string) error {
	if *h == nil {
		*h = NewTypeHierarchy()
	}
	instanceOf := (*h)[typeHierarchyInstanceOfKey]
	if instanceOf == nil {
		instanceOf = make(map[string][]string)
		(*h)[typeHierarchyInstanceOfKey] = instanceOf
	}
	instanceOf[entityID] = stage7SortedUniqueStrings(append(instanceOf[entityID], typeID))
	return nil
}

func (h *TypeHierarchy) AddSubtypeOf(subtypeID, supertypeID string) error {
	if h == nil {
		return fmt.Errorf("%w: nil type hierarchy receiver", ErrInvalidInput)
	}
	if strings.TrimSpace(subtypeID) == "" || strings.TrimSpace(supertypeID) == "" {
		return fmt.Errorf("%w: subtype_of requires non-blank subtype and supertype", ErrInvalidInput)
	}
	if subtypeID == supertypeID {
		return fmt.Errorf("%w: %s cannot be its own subtype", ErrTypeCycle, subtypeID)
	}
	if h.IsSubtypeOf(supertypeID, subtypeID) {
		return fmt.Errorf("%w: adding %s subtype_of %s closes a cycle", ErrTypeCycle, subtypeID, supertypeID)
	}
	return addTypeHierarchySubtypeOf(h, subtypeID, supertypeID)
}

func addTypeHierarchySubtypeOf(h *TypeHierarchy, subtypeID, supertypeID string) error {
	if *h == nil {
		*h = NewTypeHierarchy()
	}
	subtypeOf := (*h)[typeHierarchySubtypeOfKey]
	if subtypeOf == nil {
		subtypeOf = make(map[string][]string)
		(*h)[typeHierarchySubtypeOfKey] = subtypeOf
	}
	subtypeOf[subtypeID] = stage7SortedUniqueStrings(append(subtypeOf[subtypeID], supertypeID))
	return nil
}

func (h TypeHierarchy) Validate() error {
	subtypeOf := h.SubtypeOf()
	instanceOf := h.InstanceOf()
	subtypeKeys := stage7SortedStringKeys(subtypeOf)
	for _, subtypeID := range subtypeKeys {
		if strings.TrimSpace(subtypeID) == "" {
			return fmt.Errorf("%w: subtype_of has a blank subtype", ErrInvalidInput)
		}
		for _, supertypeID := range subtypeOf[subtypeID] {
			if strings.TrimSpace(supertypeID) == "" {
				return fmt.Errorf("%w: subtype_of for %q has a blank supertype", ErrInvalidInput, subtypeID)
			}
		}
	}
	for _, entityID := range stage7SortedStringKeys(instanceOf) {
		if strings.TrimSpace(entityID) == "" {
			return fmt.Errorf("%w: instance_of has a blank entity", ErrInvalidInput)
		}
		for _, typeID := range instanceOf[entityID] {
			if strings.TrimSpace(typeID) == "" {
				return fmt.Errorf("%w: instance_of for %q has a blank type", ErrInvalidInput, entityID)
			}
		}
	}
	for _, subtypeID := range subtypeKeys {
		if _, err := h.supertypeClosure(subtypeID); err != nil {
			return err
		}
	}
	return nil
}

func (h TypeHierarchy) supertypeClosure(typeID string) ([]string, error) {
	visited := map[string]bool{typeID: true}
	stack := []string{typeID}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		supertypes := stage7SortedUniqueStrings(h.SubtypeOf()[current])
		for _, next := range supertypes {
			if next == typeID {
				return nil, fmt.Errorf("%w: %s participates in a subtype cycle", ErrTypeCycle, typeID)
			}
			if visited[next] {
				continue
			}
			visited[next] = true
			stack = append(stack, next)
		}
	}
	out := make([]string, 0, len(visited))
	for typeID := range visited {
		out = append(out, typeID)
	}
	sort.Strings(out)
	return out, nil
}

func (h TypeHierarchy) IsSubtypeOf(subtypeID, supertypeID string) bool {
	if subtypeID == "" || supertypeID == "" {
		return false
	}
	if subtypeID == supertypeID {
		return true
	}
	visited := map[string]bool{subtypeID: true}
	stack := []string{subtypeID}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, next := range h.SubtypeOf()[current] {
			if next == supertypeID {
				return true
			}
			if visited[next] {
				continue
			}
			visited[next] = true
			stack = append(stack, next)
		}
	}
	return false
}

// TypesOf expands an entity's direct instance_of types and subtype_of parents
// together with their subtype closure.
func (h TypeHierarchy) TypesOf(entityID string) []string {
	if strings.TrimSpace(entityID) == "" {
		return nil
	}
	direct := make([]string, 0, len(h.InstanceOf()[entityID])+len(h.SubtypeOf()[entityID]))
	direct = append(direct, h.InstanceOf()[entityID]...)
	direct = append(direct, h.SubtypeOf()[entityID]...)
	set := make(map[string]bool)
	queue := direct
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if set[current] {
			continue
		}
		set[current] = true
		queue = append(queue, h.SubtypeOf()[current]...)
	}
	out := make([]string, 0, len(set))
	for typeID := range set {
		out = append(out, typeID)
	}
	sort.Strings(out)
	return out
}

// IsA reports whether entityID is an instance/subtype of typeID.
func (h TypeHierarchy) IsA(entityID, typeID string) bool {
	if strings.TrimSpace(entityID) == "" || strings.TrimSpace(typeID) == "" {
		return false
	}
	if entityID == typeID {
		return true
	}
	if h.IsSubtypeOf(entityID, typeID) {
		return true
	}
	for _, candidate := range h.TypesOf(entityID) {
		if candidate == typeID {
			return true
		}
	}
	return false
}

// CommonTypes returns the sorted intersection of the two objects' on-demand
// type closures without materializing pairwise sibling edges.
func (h TypeHierarchy) CommonTypes(firstID, secondID string) []string {
	first := h.TypesOf(firstID)
	if len(first) == 0 {
		return nil
	}
	second := h.TypesOf(secondID)
	if len(second) == 0 {
		return nil
	}
	lookup := make(map[string]bool, len(second))
	for _, typeID := range second {
		lookup[typeID] = true
	}
	shared := make([]string, 0, len(first))
	for _, typeID := range first {
		if lookup[typeID] {
			shared = append(shared, typeID)
		}
	}
	return shared
}

type typeEndpointReadable func(string) (bool, error)

func scopeHierarchyInstanceOf(h TypeHierarchy, scoped *TypeHierarchy, isReadable typeEndpointReadable) error {
	for _, entityID := range stage7SortedStringKeys(h.InstanceOf()) {
		entityOK, err := isReadable(entityID)
		if err != nil {
			return err
		}
		if !entityOK {
			continue
		}
		for _, typeID := range h.InstanceOf()[entityID] {
			typeOK, err := isReadable(typeID)
			if err != nil {
				return err
			}
			if !typeOK {
				continue
			}
			if err := addTypeHierarchyInstanceOf(scoped, entityID, typeID); err != nil {
				return err
			}
		}
	}
	return nil
}

func scopeHierarchySubtypeOf(h TypeHierarchy, scoped *TypeHierarchy, isReadable typeEndpointReadable) error {
	for _, subtypeID := range stage7SortedStringKeys(h.SubtypeOf()) {
		subtypeOK, err := isReadable(subtypeID)
		if err != nil {
			return err
		}
		if !subtypeOK {
			continue
		}
		for _, supertypeID := range h.SubtypeOf()[subtypeID] {
			supertypeOK, err := isReadable(supertypeID)
			if err != nil {
				return err
			}
			if !supertypeOK {
				continue
			}
			if err := addTypeHierarchySubtypeOf(scoped, subtypeID, supertypeID); err != nil {
				return err
			}
		}
	}
	return nil
}

// ScopedTypeHierarchy returns a copy of h restricted to relation endpoints the
// caller can read from viewerSpace. Unreadable endpoints are removed before any
// traversal so a visible ancestor reachable only through a clipped type is
// never inferred.
func ScopedTypeHierarchy(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	h TypeHierarchy,
) (TypeHierarchy, error) {
	if _, err := NormalizeSpacePath(viewerSpace); err != nil {
		return nil, err
	}
	readable := make(map[string]bool)
	isReadable := func(id string) (bool, error) {
		if ok, cached := readable[id]; cached {
			return ok, nil
		}
		ok, err := entityReadableForCaller(cat, caller, viewerSpace, id)
		if err != nil {
			return false, err
		}
		readable[id] = ok
		return ok, nil
	}
	scoped := NewTypeHierarchy()
	if err := scopeHierarchyInstanceOf(h, &scoped, isReadable); err != nil {
		return nil, err
	}
	if err := scopeHierarchySubtypeOf(h, &scoped, isReadable); err != nil {
		return nil, err
	}
	return scoped, nil
}

// IsA is the package-level helper mirroring TypeHierarchy.IsA.
func IsA(hierarchy TypeHierarchy, entityID, typeID string) bool {
	return hierarchy.IsA(entityID, typeID)
}

// ValidateRoleFact checks a role/3 fact against a declared RoleSpec and the
// subtype closure of the effective ontology.
func ValidateRoleFact(hierarchy TypeHierarchy, fact RoleFact, spec RoleSpec) error {
	if err := fact.Validate(); err != nil {
		return err
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	if fact.RoleName != spec.Name {
		return fmt.Errorf("%w: role fact %q does not match spec %q", ErrInvalidInput, fact.RoleName, spec.Name)
	}
	targets := spec.AllowedTargetTypes()
	if len(targets) == 0 {
		return nil
	}
	for _, target := range targets {
		if hierarchy.IsA(fact.Object, target) {
			return nil
		}
	}
	return fmt.Errorf("%w: role %q target %q is not one of the declared target types", ErrInvalidInput, fact.RoleName, fact.Object)
}

type roleSubjectKey struct {
	subject string
	role    string
}

// ValidateRoleFacts validates role facts and cardinality constraints for the
// subjects discovered from the supplied facts. Callers that need to validate a
// subject with zero facts should use ValidateRoleFactsForSubjects.
func ValidateRoleFacts(hierarchy TypeHierarchy, facts []RoleFact, specs []RoleSpec) error {
	return ValidateRoleFactsForSubjects(hierarchy, nil, facts, specs)
}

// ValidateRoleFactsForSubjects validates every supplied subject, including
// subjects with no role facts, and counts distinct bound objects per
// (subject, role) rather than raw fact repetitions.
func ValidateRoleFactsForSubjects(hierarchy TypeHierarchy, explicitSubjects []string, facts []RoleFact, specs []RoleSpec) error {
	specByName, sortedSpecs, err := validateRoleSpecs(specs)
	if err != nil {
		return err
	}
	subjects, err := roleValidationSubjects(explicitSubjects)
	if err != nil {
		return err
	}
	boundObjects, err := collectRoleBindings(hierarchy, specByName, facts, subjects)
	if err != nil {
		return err
	}
	sortedSubjects := sortedRoleSubjects(subjects)
	if len(sortedSubjects) == 0 {
		return validateRequiredRolesWithoutSubjects(sortedSpecs)
	}
	return validateRoleCardinality(sortedSubjects, sortedSpecs, boundObjects)
}

func validateRoleSpecs(specs []RoleSpec) (map[string]RoleSpec, []RoleSpec, error) {
	specByName := make(map[string]RoleSpec, len(specs))
	for _, spec := range specs {
		if err := spec.Validate(); err != nil {
			return nil, nil, err
		}
		if _, exists := specByName[spec.Name]; exists {
			return nil, nil, fmt.Errorf("%w: duplicate role spec %q", ErrInvalidInput, spec.Name)
		}
		specByName[spec.Name] = spec
	}
	sortedSpecs := make([]RoleSpec, 0, len(specByName))
	for _, spec := range specByName {
		sortedSpecs = append(sortedSpecs, spec)
	}
	sort.Slice(sortedSpecs, func(i, j int) bool { return sortedSpecs[i].Name < sortedSpecs[j].Name })
	return specByName, sortedSpecs, nil
}

func roleValidationSubjects(explicitSubjects []string) (map[string]bool, error) {
	subjects := make(map[string]bool, len(explicitSubjects))
	for _, subject := range explicitSubjects {
		if strings.TrimSpace(subject) == "" {
			return nil, fmt.Errorf("%w: role validation subject must be non-blank", ErrInvalidInput)
		}
		subjects[subject] = true
	}
	return subjects, nil
}

func collectRoleBindings(
	hierarchy TypeHierarchy,
	specByName map[string]RoleSpec,
	facts []RoleFact,
	subjects map[string]bool,
) (map[roleSubjectKey]map[string]struct{}, error) {
	boundObjects := make(map[roleSubjectKey]map[string]struct{})
	for _, fact := range facts {
		spec, ok := specByName[fact.RoleName]
		if !ok {
			return nil, fmt.Errorf("%w: role %q is not declared by any RoleSpec", ErrInvalidInput, fact.RoleName)
		}
		if err := ValidateRoleFact(hierarchy, fact, spec); err != nil {
			return nil, err
		}
		subjects[fact.Subject] = true
		key := roleSubjectKey{subject: fact.Subject, role: fact.RoleName}
		if boundObjects[key] == nil {
			boundObjects[key] = make(map[string]struct{})
		}
		boundObjects[key][fact.Object] = struct{}{}
	}
	return boundObjects, nil
}

func sortedRoleSubjects(subjects map[string]bool) []string {
	sorted := make([]string, 0, len(subjects))
	for subject := range subjects {
		sorted = append(sorted, subject)
	}
	sort.Strings(sorted)
	return sorted
}

func validateRequiredRolesWithoutSubjects(sortedSpecs []RoleSpec) error {
	for _, spec := range sortedSpecs {
		if spec.EffectiveMinCardinality() > 0 {
			return fmt.Errorf("%w: role %q requires at least %d binding but no subject was supplied", ErrInvalidInput, spec.Name, spec.EffectiveMinCardinality())
		}
	}
	return nil
}

func validateRoleCardinality(
	sortedSubjects []string,
	sortedSpecs []RoleSpec,
	boundObjects map[roleSubjectKey]map[string]struct{},
) error {
	for _, subject := range sortedSubjects {
		for _, spec := range sortedSpecs {
			count := len(boundObjects[roleSubjectKey{subject: subject, role: spec.Name}])
			minCardinality := spec.EffectiveMinCardinality()
			if count < minCardinality {
				return fmt.Errorf("%w: role %q for subject %q has %d bindings, minimum is %d", ErrInvalidInput, spec.Name, subject, count, minCardinality)
			}
			if spec.MaxCardinality > 0 && count > spec.MaxCardinality {
				return fmt.Errorf("%w: role %q for subject %q has %d bindings, maximum is %d", ErrInvalidInput, spec.Name, subject, count, spec.MaxCardinality)
			}
		}
	}
	return nil
}

func stage7SortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
