package collab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// PokaYokeOptions supplies static guard facts and the optional caller view.
// Nil Redaction requests an unfiltered analysis for trusted callers.
type PokaYokeOptions struct {
	ResolveGuard func(predicate string) (GuardConstraint, bool)
	Redaction    *RedactionContext
}

// RuleRedactionPolicy extends RedactionPolicy for visibility of rule predicates.
// When rendering a restricted view, a missing rule policy denies rule visibility.
type RuleRedactionPolicy interface {
	RedactionPolicy
	CanReadRule(predicate string) bool
}

// GuardConstraint describes a known comparison or set membership. Operand
// holds the literal for comparisons; Values holds the alternatives for in.
type GuardConstraint struct {
	Field    string   `json:"field"`
	Operator string   `json:"operator"`
	Operand  string   `json:"operand,omitempty"`
	Values   []string `json:"values,omitempty"`
}

// SourcePosition uses one-based lines and Unicode code point columns, with a
// zero-based UTF-16 offset from the start of the original Markdown document.
type SourcePosition struct {
	Line        int `json:"line"`
	Col         int `json:"col"`
	UTF16Offset int `json:"utf16_offset"`
}

// PokaYokeDiagnostic is a caller-visible finding on one of the four axes.
type PokaYokeDiagnostic struct {
	Axis           int              `json:"axis"`
	Code           string           `json:"code"`
	Severity       string           `json:"severity"`
	Message        string           `json:"message"`
	Position       SourcePosition   `json:"position"`
	Related        []SourcePosition `json:"related,omitempty"`
	Counterexample string           `json:"counterexample,omitempty"`
}

// StateMachineNode is one declared state or an unresolved endpoint.
type StateMachineNode struct {
	ID       string `json:"id"`
	Initial  bool   `json:"initial,omitempty"`
	Terminal bool   `json:"terminal,omitempty"`
	Ghost    bool   `json:"ghost,omitempty"`
}

// StateMachineEdge is one parsed transition and its explicit references.
type StateMachineEdge struct {
	ID          string   `json:"id"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	EventTypeID string   `json:"event_type_id"`
	MatchRoles  []string `json:"match_roles,omitempty"`
	Guard       string   `json:"guard,omitempty"`
}

// StateMachineRole is a role name and its referenced type.
type StateMachineRole struct {
	Name   string `json:"name"`
	TypeID string `json:"type_id"`
}

// StateMachineIR is the read-only, caller-visible state machine projection.
type StateMachineIR struct {
	ProcessDefID string             `json:"process_def_id"`
	Nodes        []StateMachineNode `json:"nodes"`
	Edges        []StateMachineEdge `json:"edges"`
	Roles        []StateMachineRole `json:"roles,omitempty"`
}

// PokaYokeResult carries publishability, diagnostics, and the graph projection.
type PokaYokeResult struct {
	Publishable    bool                 `json:"publishable"`
	Diagnostics    []PokaYokeDiagnostic `json:"diagnostics"`
	StateMachine   StateMachineIR       `json:"state_machine"`
	SemanticDigest string               `json:"semantic_digest,omitempty"`
}

const (
	pokaYokeSeverityError   = "error"
	pokaYokeSeverityWarning = "warning"

	pokaYokeCodeUndefinedState        = "UNDEFINED_STATE"
	pokaYokeCodeDuplicateState        = "DUPLICATE_STATE"
	pokaYokeCodeDuplicateTransition   = "DUPLICATE_TRANSITION"
	pokaYokeCodeDuplicateRole         = "DUPLICATE_ROLE"
	pokaYokeCodeMissingInitial        = "MISSING_INITIAL"
	pokaYokeCodeMultipleInitials      = "MULTIPLE_INITIALS"
	pokaYokeCodeTerminalOutedge       = "TERMINAL_OUTEDGE"
	pokaYokeCodeUnreachableState      = "UNREACHABLE_STATE"
	pokaYokeCodeIsolatedState         = "ISOLATED_STATE"
	pokaYokeCodeGuardConflict         = "GUARD_CONFLICT"
	pokaYokeCodeRuntimeDisambiguation = "REQUIRES_RUNTIME_DISAMBIGUATION"
	pokaYokeCodeConflictingProcessID  = "CONFLICTING_PROCESS_IDENTITY"
)

type stage7Transition struct {
	ID          string
	From        string
	To          string
	EventTypeID string
	MatchRoles  []string
	Guard       string
	Pos         SourcePosition
}

type diagnosticPartKind int

const (
	diagnosticPartLiteral diagnosticPartKind = iota
	diagnosticPartEntity
	diagnosticPartRule
)

type diagnosticPart struct {
	kind  diagnosticPartKind
	value string
}

type diagnosticTemplate struct {
	axis                 int
	code                 string
	severity             string
	parts                []diagnosticPart
	counterexample       string
	counterexampleGuards []string
	counterexampleSuffix []diagnosticPart
	position             SourcePosition
	related              []SourcePosition
}

func lit(value string) diagnosticPart {
	return diagnosticPart{kind: diagnosticPartLiteral, value: value}
}

func entityRef(value string) diagnosticPart {
	return diagnosticPart{kind: diagnosticPartEntity, value: value}
}

func ruleRef(value string) diagnosticPart {
	return diagnosticPart{kind: diagnosticPartRule, value: value}
}

type processModel struct {
	processDefID        string
	processMetaPos      SourcePosition
	firstProcessMetaPos SourcePosition
	hasProcessMeta      bool
	types               []string
	props               []semanticProp
	binds               []semanticBind
	roles               []StateMachineRole
	roleFirst           map[string]SourcePosition
	declaredNodes       []StateMachineNode
	declaredStates      map[string]SourcePosition
	ghostNodes          []StateMachineNode
	edges               []stage7Transition
	edgeFirst           map[string]SourcePosition
	diagnostics         []diagnosticTemplate
}

// AnalyzeWikiMarkdown runs the four static checks and projects the state machine.
func AnalyzeWikiMarkdown(markdown string, opts PokaYokeOptions) PokaYokeResult {
	parsed, syntax := scanPrimitivesWithPositions(markdown, nil, true)
	model := buildProcessModel(markdown, parsed)
	if len(syntax) > 0 {
		result := PokaYokeResult{
			Publishable:    false,
			Diagnostics:    syntaxDiagnostics(markdown, syntax),
			StateMachine:   model.ir(),
			SemanticDigest: semanticDigest(parsed),
		}
		return applyRedaction(parsed, result, opts.Redaction)
	}
	result := analyzeProcessModel(parsed, model, opts.ResolveGuard, opts.Redaction)
	return applyRedaction(parsed, result, opts.Redaction)
}

func buildProcessModel(markdown string, parsed []ParsedPrimitive) *processModel {
	model := &processModel{
		roleFirst:      make(map[string]SourcePosition),
		declaredStates: make(map[string]SourcePosition),
		edgeFirst:      make(map[string]SourcePosition),
	}
	for _, primitive := range parsed {
		model.consumePrimitive(markdown, primitive)
	}
	model.resolveGhostStates()
	return model
}

func (m *processModel) consumePrimitive(markdown string, primitive ParsedPrimitive) {
	pos := primitivePosition(markdown, primitive)
	switch primitive.Kind {
	case PrimitiveProcessMeta:
		m.consumeProcessMeta(primitive, pos)
	case PrimitiveTypeMeta:
		m.types = append(m.types, primitive.EntityID)
	case PrimitiveProp:
		m.props = append(m.props, semanticProp{Name: primitive.Predicate, TargetID: primitive.EntityID})
	case PrimitiveProcessBind:
		if version, ok := stage7Version(primitive); ok {
			m.binds = append(m.binds, semanticBind{TargetID: primitive.EntityID, Version: version})
		}
	case PrimitiveRole:
		m.consumeRole(primitive, pos)
	case PrimitiveState:
		m.consumeState(primitive, pos)
	case PrimitiveTransition:
		m.consumeTransition(primitive, pos)
	}
}

func (m *processModel) consumeProcessMeta(primitive ParsedPrimitive, pos SourcePosition) {
	if !m.hasProcessMeta {
		m.hasProcessMeta = true
		m.processDefID = primitive.EntityID
		m.processMetaPos = pos
		m.firstProcessMetaPos = pos
		return
	}
	if primitive.EntityID == m.processDefID {
		return
	}
	m.diagnostics = append(m.diagnostics, diagnosticTemplate{
		axis:     2,
		code:     pokaYokeCodeConflictingProcessID,
		severity: pokaYokeSeverityError,
		parts: []diagnosticPart{
			lit("conflicting process_meta declarations \""),
			entityRef(m.processDefID),
			lit("\" and \""),
			entityRef(primitive.EntityID),
			lit("\""),
		},
		position: pos,
		related:  []SourcePosition{m.firstProcessMetaPos},
	})
	if primitive.EntityID < m.processDefID {
		m.processDefID = primitive.EntityID
		m.processMetaPos = pos
	}
}

func (m *processModel) consumeRole(primitive ParsedPrimitive, pos SourcePosition) {
	if first, exists := m.roleFirst[primitive.Predicate]; exists {
		m.diagnostics = append(m.diagnostics, diagnosticTemplate{
			axis:     2,
			code:     pokaYokeCodeDuplicateRole,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit(fmt.Sprintf("duplicate role %q", primitive.Predicate))},
			position: pos,
			related:  []SourcePosition{first},
		})
		return
	}
	m.roleFirst[primitive.Predicate] = pos
	m.roles = append(m.roles, StateMachineRole{Name: primitive.Predicate, TypeID: primitive.EntityID})
}

func (m *processModel) consumeState(primitive ParsedPrimitive, pos SourcePosition) {
	if first, exists := m.declaredStates[primitive.Predicate]; exists {
		m.diagnostics = append(m.diagnostics, diagnosticTemplate{
			axis:     2,
			code:     pokaYokeCodeDuplicateState,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit(fmt.Sprintf("duplicate state %q", primitive.Predicate))},
			position: pos,
			related:  []SourcePosition{first},
		})
		return
	}
	m.declaredStates[primitive.Predicate] = pos
	mode := stage7StateMode(primitive)
	m.declaredNodes = append(m.declaredNodes, StateMachineNode{
		ID:       primitive.Predicate,
		Initial:  mode == "initial",
		Terminal: mode == "terminal",
	})
}

func (m *processModel) consumeTransition(primitive ParsedPrimitive, pos SourcePosition) {
	fields, ok := decodeStage7Transition(primitive)
	if !ok {
		return
	}
	transition := stage7Transition{
		ID:          primitive.Predicate,
		From:        fields.From,
		To:          fields.To,
		EventTypeID: fields.EventTypeID,
		MatchRoles:  slices.Clone(fields.MatchRoles),
		Guard:       fields.Guard,
		Pos:         pos,
	}
	if first, exists := m.edgeFirst[transition.ID]; exists {
		m.diagnostics = append(m.diagnostics, diagnosticTemplate{
			axis:     2,
			code:     pokaYokeCodeDuplicateTransition,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit(fmt.Sprintf("duplicate transition %q", transition.ID))},
			position: pos,
			related:  []SourcePosition{first},
		})
		return
	}
	m.edgeFirst[transition.ID] = pos
	m.edges = append(m.edges, transition)
}

func (m *processModel) resolveGhostStates() {
	seen := make(map[string]bool)
	for _, transition := range m.edges {
		m.resolveGhostEndpoint(transition, transition.From, seen)
		m.resolveGhostEndpoint(transition, transition.To, seen)
	}
}

func (m *processModel) resolveGhostEndpoint(transition stage7Transition, stateID string, seen map[string]bool) {
	if _, declared := m.declaredStates[stateID]; declared {
		return
	}
	if !seen[stateID] {
		seen[stateID] = true
		m.ghostNodes = append(m.ghostNodes, StateMachineNode{ID: stateID, Ghost: true})
	}
	m.diagnostics = append(m.diagnostics, diagnosticTemplate{
		axis:     2,
		code:     pokaYokeCodeUndefinedState,
		severity: pokaYokeSeverityError,
		parts:    []diagnosticPart{lit(fmt.Sprintf("transition %q references undefined state %q", transition.ID, stateID))},
		position: transition.Pos,
	})
}

func (m *processModel) ir() StateMachineIR {
	nodes := make([]StateMachineNode, 0, len(m.declaredNodes)+len(m.ghostNodes))
	nodes = append(nodes, m.declaredNodes...)
	nodes = append(nodes, m.ghostNodes...)
	edges := make([]StateMachineEdge, 0, len(m.edges))
	for _, transition := range m.edges {
		edges = append(edges, StateMachineEdge{
			ID:          transition.ID,
			From:        transition.From,
			To:          transition.To,
			EventTypeID: transition.EventTypeID,
			MatchRoles:  slices.Clone(transition.MatchRoles),
			Guard:       transition.Guard,
		})
	}
	return StateMachineIR{
		ProcessDefID: m.processDefID,
		Nodes:        nodes,
		Edges:        edges,
		Roles:        slices.Clone(m.roles),
	}
}

func analyzeProcessModel(parsed []ParsedPrimitive, model *processModel, resolve func(string) (GuardConstraint, bool), redaction *RedactionContext) PokaYokeResult {
	templates := slices.Clone(model.diagnostics)
	if model.hasProcessMeta || len(model.declaredNodes) > 0 || len(model.edges) > 0 {
		runTopologyChecks(&templates, model)
	}
	runGuardChecks(&templates, model.edges, resolve)
	result := PokaYokeResult{
		Diagnostics:    renderDiagnostics(templates, redaction),
		StateMachine:   model.ir(),
		SemanticDigest: semanticDigest(parsed),
	}
	result.Publishable = !hasBlockingDiagnostic(result.Diagnostics)
	return result
}

func hasBlockingDiagnostic(diagnostics []PokaYokeDiagnostic) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == pokaYokeSeverityError {
			return true
		}
	}
	return false
}

func runTopologyChecks(templates *[]diagnosticTemplate, model *processModel) {
	nodesByID := make(map[string]StateMachineNode, len(model.declaredNodes))
	for _, node := range model.declaredNodes {
		nodesByID[node.ID] = node
	}
	runInitialChecks(templates, model)
	runTerminalChecks(templates, model, nodesByID)
	runReachabilityChecks(templates, model)
}

func runInitialChecks(templates *[]diagnosticTemplate, model *processModel) {
	var initials []SourcePosition
	for _, node := range model.declaredNodes {
		if node.Initial {
			initials = append(initials, model.declaredStates[node.ID])
		}
	}
	switch {
	case len(initials) == 0:
		pos := model.processMetaPos
		if !model.hasProcessMeta || pos == (SourcePosition{}) {
			if len(model.declaredNodes) > 0 {
				pos = model.declaredStates[model.declaredNodes[0].ID]
			} else if len(model.edges) > 0 {
				pos = model.edges[0].Pos
			}
		}
		*templates = append(*templates, diagnosticTemplate{
			axis:     3,
			code:     pokaYokeCodeMissingInitial,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit("process definition must declare exactly one *initial state")},
			position: pos,
		})
	case len(initials) > 1:
		*templates = append(*templates, diagnosticTemplate{
			axis:     3,
			code:     pokaYokeCodeMultipleInitials,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit(fmt.Sprintf("process definition declares %d *initial states", len(initials)))},
			position: initials[1],
		})
	}
}

func runTerminalChecks(templates *[]diagnosticTemplate, model *processModel, nodesByID map[string]StateMachineNode) {
	for _, transition := range model.edges {
		node, exists := nodesByID[transition.From]
		if !exists || !node.Terminal {
			continue
		}
		*templates = append(*templates, diagnosticTemplate{
			axis:     3,
			code:     pokaYokeCodeTerminalOutedge,
			severity: pokaYokeSeverityError,
			parts:    []diagnosticPart{lit(fmt.Sprintf("terminal state %q has outgoing transition %q", transition.From, transition.ID))},
			position: transition.Pos,
		})
	}
}

func runReachabilityChecks(templates *[]diagnosticTemplate, model *processModel) {
	outgoing := make(map[string][]string, len(model.declaredNodes))
	incoming := make(map[string][]string, len(model.declaredNodes))
	traversalOutgoing := make(map[string][]string, len(model.declaredNodes))
	for _, transition := range model.edges {
		outgoing[transition.From] = append(outgoing[transition.From], transition.To)
		incoming[transition.To] = append(incoming[transition.To], transition.From)
		if _, declared := model.declaredStates[transition.From]; !declared {
			continue
		}
		if _, declared := model.declaredStates[transition.To]; !declared {
			continue
		}
		traversalOutgoing[transition.From] = append(traversalOutgoing[transition.From], transition.To)
	}
	initialIDs := initialNodeIDs(model.declaredNodes)
	reachable := reachableStates(initialIDs, traversalOutgoing)
	for _, node := range model.declaredNodes {
		inDegree, outDegree := len(incoming[node.ID]), len(outgoing[node.ID])
		pos := model.declaredStates[node.ID]
		switch {
		case inDegree == 0 && outDegree == 0:
			*templates = append(*templates, diagnosticTemplate{
				axis:     3,
				code:     pokaYokeCodeIsolatedState,
				severity: pokaYokeSeverityWarning,
				parts:    []diagnosticPart{lit(fmt.Sprintf("state %q has no incoming or outgoing transitions", node.ID))},
				position: pos,
			})
		case len(initialIDs) > 0 && !reachable[node.ID]:
			*templates = append(*templates, diagnosticTemplate{
				axis:     3,
				code:     pokaYokeCodeUnreachableState,
				severity: pokaYokeSeverityWarning,
				parts:    []diagnosticPart{lit(fmt.Sprintf("state %q is not reachable from any *initial state", node.ID))},
				position: pos,
			})
		}
	}
}

func initialNodeIDs(nodes []StateMachineNode) []string {
	var ids []string
	for _, node := range nodes {
		if node.Initial {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

func reachableStates(initialIDs []string, outgoing map[string][]string) map[string]bool {
	reachable := make(map[string]bool, len(initialIDs))
	queue := slices.Clone(initialIDs)
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if reachable[current] {
			continue
		}
		reachable[current] = true
		queue = append(queue, outgoing[current]...)
	}
	return reachable
}

type guardGroupKey struct {
	from  string
	event string
}

func runGuardChecks(templates *[]diagnosticTemplate, edges []stage7Transition, resolve func(string) (GuardConstraint, bool)) {
	groups := make(map[guardGroupKey][]int)
	var order []guardGroupKey
	for i, edge := range edges {
		key := guardGroupKey{from: edge.From, event: edge.EventTypeID}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	for _, key := range order {
		indices := groups[key]
		if len(indices) < 2 {
			continue
		}
		runGuardGroupChecks(templates, edges, indices, resolve)
	}
}

func runGuardGroupChecks(templates *[]diagnosticTemplate, edges []stage7Transition, indices []int, resolve func(string) (GuardConstraint, bool)) {
	for i := 0; i < len(indices); i++ {
		for j := i + 1; j < len(indices); j++ {
			first, second := edges[indices[i]], edges[indices[j]]
			if first.Guard == "" && second.Guard == "" {
				*templates = append(*templates, unconditionalConflictTemplate(first, second))
				continue
			}
			if first.To == second.To {
				continue
			}
			outcome := compareGuards(first, second, resolve)
			switch outcome.kind {
			case guardOutcomeConflict:
				*templates = append(*templates, guardConflictTemplate(first, second, outcome.counterexample))
			case guardOutcomeRuntime:
				*templates = append(*templates, guardRuntimeTemplate(first, second))
			case guardOutcomeDisjoint:
			}
		}
	}
}

type guardOutcomeKind int

const (
	guardOutcomeDisjoint guardOutcomeKind = iota
	guardOutcomeConflict
	guardOutcomeRuntime
)

type guardOutcome struct {
	kind           guardOutcomeKind
	counterexample string
}

func compareGuards(first, second stage7Transition, resolve func(string) (GuardConstraint, bool)) guardOutcome {
	if first.Guard != "" && first.Guard == second.Guard {
		return guardOutcome{kind: guardOutcomeConflict}
	}
	if first.Guard == "" || second.Guard == "" {
		guard := firstNonEmpty(first.Guard, second.Guard)
		if resolve == nil {
			return guardOutcome{kind: guardOutcomeRuntime}
		}
		constraint, ok := resolve(guard)
		if !ok || !guardConstraintKnown(constraint) {
			return guardOutcome{kind: guardOutcomeRuntime}
		}
		return guardOutcome{kind: guardOutcomeConflict}
	}
	if resolve == nil {
		return guardOutcome{kind: guardOutcomeRuntime}
	}
	firstConstraint, firstOK := resolve(first.Guard)
	secondConstraint, secondOK := resolve(second.Guard)
	if !firstOK || !secondOK {
		return guardOutcome{kind: guardOutcomeRuntime}
	}
	overlap, comparable, counterexample := compareGuardConstraints(firstConstraint, secondConstraint)
	if !comparable {
		return guardOutcome{kind: guardOutcomeRuntime}
	}
	if overlap {
		return guardOutcome{kind: guardOutcomeConflict, counterexample: counterexample}
	}
	return guardOutcome{kind: guardOutcomeDisjoint}
}

func guardConstraintKnown(constraint GuardConstraint) bool {
	if strings.TrimSpace(constraint.Field) == "" {
		return false
	}
	switch normalizeGuardOperator(constraint.Operator) {
	case "in":
		return len(constraint.Values) > 0
	case "=":
		return strings.TrimSpace(constraint.Operand) != ""
	case ">", ">=", "<", "<=":
		_, _, ok := parseNumericOperand(constraint.Operand)
		return ok
	default:
		return false
	}
}

func guardConflictTemplate(first, second stage7Transition, counterexample string) diagnosticTemplate {
	switch {
	case first.Guard == "" && second.Guard == "":
		return unconditionalConflictTemplate(first, second)
	case first.Guard == "" || second.Guard == "":
		return mixedGuardConflictTemplate(first, second)
	case first.Guard == second.Guard:
		return sameGuardConflictTemplate(first, second)
	default:
		return overlapGuardConflictTemplate(first, second, counterexample)
	}
}

func unconditionalConflictTemplate(first, second stage7Transition) diagnosticTemplate {
	parts := []diagnosticPart{
		lit("transitions "),
		lit(fmt.Sprintf("%q", first.ID)),
		lit(" and "),
		lit(fmt.Sprintf("%q", second.ID)),
		lit(" on ("),
		lit(first.From),
		lit(", "),
		entityRef(first.EventTypeID),
		lit(") are both unconditional and "),
	}
	if first.To == second.To {
		parts = append(parts,
			lit("target the same state "),
			lit(fmt.Sprintf("%q", first.To)),
		)
	} else {
		parts = append(parts,
			lit("target different states "),
			lit(fmt.Sprintf("%q", first.To)),
			lit(" and "),
			lit(fmt.Sprintf("%q", second.To)),
		)
	}
	return diagnosticTemplate{
		axis:     4,
		code:     pokaYokeCodeGuardConflict,
		severity: pokaYokeSeverityError,
		parts:    parts,
		position: second.Pos,
	}
}

func mixedGuardConflictTemplate(first, second stage7Transition) diagnosticTemplate {
	unconditional, guarded := first, second
	if first.Guard != "" {
		unconditional, guarded = second, first
	}
	return diagnosticTemplate{
		axis:     4,
		code:     pokaYokeCodeGuardConflict,
		severity: pokaYokeSeverityError,
		parts: []diagnosticPart{
			lit("unconditional transition "),
			lit(fmt.Sprintf("%q", unconditional.ID)),
			lit(" conflicts with guarded transition "),
			lit(fmt.Sprintf("%q", guarded.ID)),
			lit(" on ("),
			lit(first.From),
			lit(", "),
			entityRef(first.EventTypeID),
			lit(") targeting "),
			lit(fmt.Sprintf("%q", first.To)),
			lit(" and "),
			lit(fmt.Sprintf("%q", second.To)),
		},
		position: second.Pos,
	}
}

func sameGuardConflictTemplate(first, second stage7Transition) diagnosticTemplate {
	return diagnosticTemplate{
		axis:     4,
		code:     pokaYokeCodeGuardConflict,
		severity: pokaYokeSeverityError,
		parts: []diagnosticPart{
			lit("transitions "),
			lit(fmt.Sprintf("%q", first.ID)),
			lit(" and "),
			lit(fmt.Sprintf("%q", second.ID)),
			lit(" on ("),
			lit(first.From),
			lit(", "),
			entityRef(first.EventTypeID),
			lit(") share guard \""),
			ruleRef(first.Guard),
			lit("\" but target different states "),
			lit(fmt.Sprintf("%q", first.To)),
			lit(" and "),
			lit(fmt.Sprintf("%q", second.To)),
		},
		position: second.Pos,
	}
}

func overlapGuardConflictTemplate(first, second stage7Transition, counterexample string) diagnosticTemplate {
	return diagnosticTemplate{
		axis:     4,
		code:     pokaYokeCodeGuardConflict,
		severity: pokaYokeSeverityError,
		parts: []diagnosticPart{
			lit("transitions "),
			lit(fmt.Sprintf("%q", first.ID)),
			lit(" and "),
			lit(fmt.Sprintf("%q", second.ID)),
			lit(" on ("),
			lit(first.From),
			lit(", "),
			entityRef(first.EventTypeID),
			lit(") with guards \""),
			ruleRef(first.Guard),
			lit("\" and \""),
			ruleRef(second.Guard),
			lit("\" overlap"),
		},
		counterexample:       counterexample,
		counterexampleGuards: []string{first.Guard, second.Guard},
		counterexampleSuffix: []diagnosticPart{
			lit(" with counterexample "),
			lit(fmt.Sprintf("%q", counterexample)),
		},
		position: second.Pos,
	}
}

func guardRuntimeTemplate(first, second stage7Transition) diagnosticTemplate {
	parts := []diagnosticPart{
		lit("transitions "),
		lit(fmt.Sprintf("%q", first.ID)),
		lit(" and "),
		lit(fmt.Sprintf("%q", second.ID)),
		lit(" on ("),
		lit(first.From),
		lit(", "),
		entityRef(first.EventTypeID),
		lit(") "),
	}
	switch {
	case first.Guard == "" && second.Guard == "":
		parts = append(parts, lit("are both unconditional and require runtime disambiguation"))
	case first.Guard == "" || second.Guard == "":
		parts = append(parts,
			lit("pair an unconditional transition with guarded transition \""),
			ruleRef(firstNonEmpty(first.Guard, second.Guard)),
			lit("\" and require runtime disambiguation"),
		)
	default:
		parts = append(parts,
			lit("with guards \""),
			ruleRef(first.Guard),
			lit("\" and \""),
			ruleRef(second.Guard),
			lit("\" require runtime disambiguation"),
		)
	}
	return diagnosticTemplate{
		axis:     4,
		code:     pokaYokeCodeRuntimeDisambiguation,
		severity: pokaYokeSeverityWarning,
		parts:    parts,
		position: second.Pos,
	}
}

func compareGuardConstraints(first, second GuardConstraint) (bool, bool, string) {
	fieldFirst, fieldSecond := strings.TrimSpace(first.Field), strings.TrimSpace(second.Field)
	if fieldFirst == "" || fieldFirst != fieldSecond {
		return false, false, ""
	}
	opFirst, opSecond := normalizeGuardOperator(first.Operator), normalizeGuardOperator(second.Operator)
	if opFirst == "in" || opSecond == "in" {
		return compareGuardEnums(opFirst, first, opSecond, second)
	}
	intervalFirst, okFirst := guardInterval(opFirst, first.Operand)
	intervalSecond, okSecond := guardInterval(opSecond, second.Operand)
	if okFirst && okSecond {
		return intersectGuardIntervals(intervalFirst, intervalSecond)
	}
	if okFirst || okSecond {
		return false, false, ""
	}
	if opFirst == "=" && opSecond == "=" {
		firstValue, secondValue := strings.TrimSpace(first.Operand), strings.TrimSpace(second.Operand)
		if firstValue == "" || secondValue == "" {
			return false, false, ""
		}
		if firstValue == secondValue {
			return true, true, firstValue
		}
		return false, true, ""
	}
	return false, false, ""
}

func normalizeGuardOperator(operator string) string {
	operator = strings.TrimSpace(operator)
	if operator == "==" {
		return "="
	}
	return operator
}

func compareGuardEnums(opFirst string, first GuardConstraint, opSecond string, second GuardConstraint) (bool, bool, string) {
	valuesFirst, okFirst := enumGuardValues(opFirst, first)
	valuesSecond, okSecond := enumGuardValues(opSecond, second)
	if !okFirst || !okSecond {
		return false, false, ""
	}
	secondValues := make(map[string]struct{}, len(valuesSecond))
	for _, value := range valuesSecond {
		secondValues[value] = struct{}{}
	}
	for _, value := range valuesFirst {
		if _, exists := secondValues[value]; exists {
			return true, true, value
		}
	}
	return false, true, ""
}

func enumGuardValues(operator string, constraint GuardConstraint) ([]string, bool) {
	switch operator {
	case "in":
		if len(constraint.Values) == 0 {
			return nil, false
		}
		return constraint.Values, true
	case "=":
		operand := strings.TrimSpace(constraint.Operand)
		if operand == "" {
			return nil, false
		}
		return []string{operand}, true
	default:
		return nil, false
	}
}

type guardBound struct {
	set       bool
	value     *big.Rat
	inclusive bool
	text      string
}

type numericInterval struct {
	lower guardBound
	upper guardBound
	unit  string
}

func guardInterval(operator, operand string) (numericInterval, bool) {
	value, unit, ok := parseNumericOperand(operand)
	if !ok {
		return numericInterval{}, false
	}
	bound := guardBound{set: true, value: value, inclusive: true, text: strings.TrimSpace(operand)}
	switch operator {
	case ">":
		bound.inclusive = false
		return numericInterval{lower: bound, unit: unit}, true
	case ">=":
		return numericInterval{lower: bound, unit: unit}, true
	case "<":
		bound.inclusive = false
		return numericInterval{upper: bound, unit: unit}, true
	case "<=":
		return numericInterval{upper: bound, unit: unit}, true
	case "=":
		return numericInterval{lower: bound, upper: bound, unit: unit}, true
	default:
		return numericInterval{}, false
	}
}

func intersectGuardIntervals(first, second numericInterval) (bool, bool, string) {
	if first.unit != second.unit {
		return false, false, ""
	}
	lower := stricterLower(first.lower, second.lower)
	upper := stricterUpper(first.upper, second.upper)
	if lower.set && upper.set {
		comparison := lower.value.Cmp(upper.value)
		if comparison > 0 || (comparison == 0 && (!lower.inclusive || !upper.inclusive)) {
			return false, true, ""
		}
		if comparison == 0 {
			return true, true, firstNonEmpty(lower.text, upper.text)
		}
	}
	if lower.set && lower.inclusive {
		return true, true, lower.text
	}
	if upper.set && upper.inclusive {
		return true, true, upper.text
	}
	return true, true, formatIntervalWitness(openIntervalWitness(lower, upper), first.unit, lower, upper)
}

func stricterLower(first, second guardBound) guardBound {
	if !first.set {
		return second
	}
	if !second.set {
		return first
	}
	switch comparison := first.value.Cmp(second.value); {
	case comparison > 0:
		return first
	case comparison < 0:
		return second
	default:
		return guardBound{set: true, value: first.value, inclusive: first.inclusive && second.inclusive, text: firstNonEmpty(first.text, second.text)}
	}
}

func stricterUpper(first, second guardBound) guardBound {
	if !first.set {
		return second
	}
	if !second.set {
		return first
	}
	switch comparison := first.value.Cmp(second.value); {
	case comparison < 0:
		return first
	case comparison > 0:
		return second
	default:
		return guardBound{set: true, value: first.value, inclusive: first.inclusive && second.inclusive, text: firstNonEmpty(first.text, second.text)}
	}
}

func openIntervalWitness(lower, upper guardBound) *big.Rat {
	switch {
	case lower.set && upper.set:
		sum := new(big.Rat).Add(lower.value, upper.value)
		return sum.Quo(sum, big.NewRat(2, 1))
	case lower.set:
		return new(big.Rat).Add(lower.value, big.NewRat(1, 1))
	case upper.set:
		return new(big.Rat).Sub(upper.value, big.NewRat(1, 1))
	default:
		return new(big.Rat)
	}
}

func formatIntervalWitness(value *big.Rat, unit string, lower, upper guardBound) string {
	if value == nil {
		return unit
	}
	if text, ok := exactDecimalString(value); ok {
		return text + unit
	}
	for precision := 6; precision <= 64; precision++ {
		text := trimDecimal(value.FloatString(precision))
		candidate, ok := new(big.Rat).SetString(text)
		if ok && guardWitnessWithinBounds(candidate, lower, upper) {
			return text + unit
		}
	}
	return trimDecimal(value.FloatString(64)) + unit
}

func exactDecimalString(value *big.Rat) (string, bool) {
	if value == nil {
		return "", false
	}
	if value.IsInt() {
		return value.Num().String(), true
	}
	denom := new(big.Int).Set(value.Denom())
	twos, fives := 0, 0
	two := big.NewInt(2)
	five := big.NewInt(5)
	remainder := new(big.Int)
	for {
		quotient := new(big.Int)
		quotient.QuoRem(denom, two, remainder)
		if remainder.Sign() != 0 {
			break
		}
		denom = quotient
		twos++
	}
	for {
		quotient := new(big.Int)
		quotient.QuoRem(denom, five, remainder)
		if remainder.Sign() != 0 {
			break
		}
		denom = quotient
		fives++
	}
	if denom.Cmp(big.NewInt(1)) != 0 {
		return "", false
	}
	precision := max(twos, fives)
	text := trimDecimal(value.FloatString(precision))
	if text == "" || text == "-" || text == "-0" {
		text = "0"
	}
	return text, true
}

func trimDecimal(text string) string {
	if !strings.Contains(text, ".") {
		return text
	}
	text = strings.TrimRight(text, "0")
	text = strings.TrimRight(text, ".")
	if text == "" || text == "-" || text == "-0" {
		return "0"
	}
	return text
}

func guardWitnessWithinBounds(value *big.Rat, lower, upper guardBound) bool {
	if lower.set {
		comparison := value.Cmp(lower.value)
		if comparison < 0 || (comparison == 0 && !lower.inclusive) {
			return false
		}
	}
	if upper.set {
		comparison := value.Cmp(upper.value)
		if comparison > 0 || (comparison == 0 && !upper.inclusive) {
			return false
		}
	}
	return true
}

func parseNumericOperand(operand string) (*big.Rat, string, bool) {
	operand = strings.TrimSpace(operand)
	if operand == "" {
		return nil, "", false
	}
	index := 0
	negative := false
	if operand[index] == '+' || operand[index] == '-' {
		negative = operand[index] == '-'
		index++
	}
	integerStart := index
	for index < len(operand) && operand[index] >= '0' && operand[index] <= '9' {
		index++
	}
	integerPart := operand[integerStart:index]
	fractionPart := ""
	if index < len(operand) && operand[index] == '.' {
		index++
		fractionStart := index
		for index < len(operand) && operand[index] >= '0' && operand[index] <= '9' {
			index++
		}
		fractionPart = operand[fractionStart:index]
	}
	if integerPart == "" && fractionPart == "" {
		return nil, "", false
	}
	if integerPart == "" {
		integerPart = "0"
	}
	numberText := integerPart
	if fractionPart != "" {
		numberText += "." + fractionPart
	}
	if negative {
		numberText = "-" + numberText
	}
	value, ok := new(big.Rat).SetString(numberText)
	if !ok {
		return nil, "", false
	}
	return value, strings.TrimSpace(operand[index:]), true
}

func firstNonEmpty(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

type semanticProp struct {
	Name     string `json:"name"`
	TargetID string `json:"target_id"`
}

type semanticBind struct {
	TargetID string `json:"target_id"`
	Version  uint64 `json:"version"`
}

type semanticTransition struct {
	ID          string   `json:"id"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	EventTypeID string   `json:"event_type_id"`
	MatchRoles  []string `json:"match_roles,omitempty"`
	Guard       string   `json:"guard,omitempty"`
}

type semanticDigestDocument struct {
	ProcessDefID string               `json:"process_def_id"`
	Types        []string             `json:"types,omitempty"`
	Props        []semanticProp       `json:"props,omitempty"`
	Binds        []semanticBind       `json:"binds,omitempty"`
	Roles        []StateMachineRole   `json:"roles,omitempty"`
	States       []StateMachineNode   `json:"states,omitempty"`
	Transitions  []semanticTransition `json:"transitions,omitempty"`
}

func semanticDigest(parsed []ParsedPrimitive) string {
	document := semanticDigestDocument{}
	for _, primitive := range parsed {
		collectSemanticPrimitive(&document, primitive)
	}
	sortSemanticDigest(&document)
	raw, err := json.Marshal(document)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("erya.stage7.semantic.v1\n"), raw...))
	return hex.EncodeToString(sum[:])
}

func collectSemanticPrimitive(document *semanticDigestDocument, primitive ParsedPrimitive) {
	switch primitive.Kind {
	case PrimitiveProcessMeta:
		if document.ProcessDefID == "" || primitive.EntityID < document.ProcessDefID {
			document.ProcessDefID = primitive.EntityID
		}
	case PrimitiveTypeMeta:
		document.Types = append(document.Types, primitive.EntityID)
	case PrimitiveProp:
		document.Props = append(document.Props, semanticProp{Name: primitive.Predicate, TargetID: primitive.EntityID})
	case PrimitiveProcessBind:
		if version, ok := stage7Version(primitive); ok {
			document.Binds = append(document.Binds, semanticBind{TargetID: primitive.EntityID, Version: version})
		}
	case PrimitiveRole:
		document.Roles = append(document.Roles, StateMachineRole{Name: primitive.Predicate, TypeID: primitive.EntityID})
	case PrimitiveState:
		mode := stage7StateMode(primitive)
		document.States = append(document.States, StateMachineNode{
			ID:       primitive.Predicate,
			Initial:  mode == "initial",
			Terminal: mode == "terminal",
		})
	case PrimitiveTransition:
		fields, ok := decodeStage7Transition(primitive)
		if !ok {
			return
		}
		roles := slices.Clone(fields.MatchRoles)
		slices.Sort(roles)
		document.Transitions = append(document.Transitions, semanticTransition{
			ID:          primitive.Predicate,
			From:        fields.From,
			To:          fields.To,
			EventTypeID: fields.EventTypeID,
			MatchRoles:  roles,
			Guard:       fields.Guard,
		})
	}
}

func sortSemanticDigest(document *semanticDigestDocument) {
	slices.Sort(document.Types)
	slices.SortFunc(document.Props, func(a, b semanticProp) int {
		if order := strings.Compare(a.Name, b.Name); order != 0 {
			return order
		}
		return strings.Compare(a.TargetID, b.TargetID)
	})
	slices.SortFunc(document.Binds, func(a, b semanticBind) int {
		if order := strings.Compare(a.TargetID, b.TargetID); order != 0 {
			return order
		}
		return compareUint64(a.Version, b.Version)
	})
	slices.SortFunc(document.Roles, func(a, b StateMachineRole) int {
		if order := strings.Compare(a.Name, b.Name); order != 0 {
			return order
		}
		return strings.Compare(a.TypeID, b.TypeID)
	})
	slices.SortFunc(document.States, func(a, b StateMachineNode) int {
		if order := strings.Compare(a.ID, b.ID); order != 0 {
			return order
		}
		if a.Initial != b.Initial {
			return compareBool(a.Initial, b.Initial)
		}
		return compareBool(a.Terminal, b.Terminal)
	})
	slices.SortFunc(document.Transitions, compareSemanticTransitions)
}

func compareUint64(first, second uint64) int {
	switch {
	case first < second:
		return -1
	case first > second:
		return 1
	default:
		return 0
	}
}

func compareBool(first, second bool) int {
	switch {
	case first == second:
		return 0
	case !first:
		return -1
	default:
		return 1
	}
}

func compareSemanticTransitions(first, second semanticTransition) int {
	for _, pair := range [][2]string{
		{first.ID, second.ID},
		{first.From, second.From},
		{first.To, second.To},
		{first.EventTypeID, second.EventTypeID},
		{first.Guard, second.Guard},
	} {
		if order := strings.Compare(pair[0], pair[1]); order != 0 {
			return order
		}
	}
	return slices.Compare(first.MatchRoles, second.MatchRoles)
}

func primitivePosition(markdown string, primitive ParsedPrimitive) SourcePosition {
	return SourcePosition{
		Line:        primitive.Line,
		Col:         primitive.Col,
		UTF16Offset: utf16Offset(markdown, primitive.Start),
	}
}

func syntaxDiagnostics(markdown string, diagnostics []scannerDiagnostic) []PokaYokeDiagnostic {
	result := make([]PokaYokeDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		result = append(result, PokaYokeDiagnostic{
			Axis:     1,
			Code:     validationCodeInvalidWikiSyntax,
			Severity: pokaYokeSeverityError,
			Message:  diagnostic.message,
			Position: SourcePosition{
				Line:        diagnostic.line,
				Col:         diagnostic.col,
				UTF16Offset: utf16Offset(markdown, diagnostic.pos),
			},
		})
	}
	return result
}

type redactionCandidates struct {
	entities map[string]struct{}
	rules    map[string]struct{}
}

func renderDiagnostics(templates []diagnosticTemplate, redaction *RedactionContext) []PokaYokeDiagnostic {
	diagnostics := make([]PokaYokeDiagnostic, 0, len(templates))
	for _, template := range templates {
		diagnostics = append(diagnostics, renderDiagnostic(template, redaction))
	}
	return diagnostics
}

func renderDiagnostic(template diagnosticTemplate, redaction *RedactionContext) PokaYokeDiagnostic {
	counterexample := template.counterexample
	if redaction != nil && counterexample != "" {
		for _, guard := range template.counterexampleGuards {
			if !canReadRule(*redaction, guard) {
				counterexample = ""
				break
			}
		}
	}
	var message strings.Builder
	for _, part := range template.parts {
		message.WriteString(renderDiagnosticPart(part, redaction))
	}
	if counterexample != "" {
		for _, part := range template.counterexampleSuffix {
			message.WriteString(renderDiagnosticPart(part, redaction))
		}
	}
	return PokaYokeDiagnostic{
		Axis:           template.axis,
		Code:           template.code,
		Severity:       template.severity,
		Message:        message.String(),
		Position:       template.position,
		Related:        slices.Clone(template.related),
		Counterexample: counterexample,
	}
}

func renderDiagnosticPart(part diagnosticPart, redaction *RedactionContext) string {
	switch part.kind {
	case diagnosticPartEntity:
		if redaction != nil && !canReadEntity(*redaction, part.value) {
			return redactedReference
		}
	case diagnosticPartRule:
		if redaction != nil && !canReadRule(*redaction, part.value) {
			return redactedReference
		}
	}
	return part.value
}

func applyRedaction(parsed []ParsedPrimitive, result PokaYokeResult, redaction *RedactionContext) PokaYokeResult {
	if redaction == nil {
		return result
	}
	candidates := collectRedactionCandidates(parsed, result.StateMachine)
	if len(deniedRedactionCandidates(redaction, candidates)) > 0 || !canReadEntity(*redaction, redaction.EntityID) {
		result.SemanticDigest = ""
	}
	result.StateMachine = redactStateMachineIR(result.StateMachine, redaction)
	return result
}

func collectRedactionCandidates(parsed []ParsedPrimitive, ir StateMachineIR) redactionCandidates {
	candidates := redactionCandidates{
		entities: make(map[string]struct{}),
		rules:    make(map[string]struct{}),
	}
	for _, primitive := range parsed {
		candidates.addEntity(primitive.EntityID)
		for _, arg := range primitive.Args {
			switch arg.Kind {
			case PrimitiveArgEntity:
				candidates.addEntity(arg.Value)
			case primitiveArgGuard:
				candidates.addRule(arg.Value)
			}
		}
	}
	candidates.addEntity(ir.ProcessDefID)
	for _, role := range ir.Roles {
		candidates.addEntity(role.TypeID)
	}
	for _, edge := range ir.Edges {
		candidates.addEntity(edge.EventTypeID)
		candidates.addRule(edge.Guard)
	}
	return candidates
}

func (c redactionCandidates) addEntity(id string) {
	if id != "" && id != redactedReference {
		c.entities[id] = struct{}{}
	}
}

func (c redactionCandidates) addRule(predicate string) {
	if predicate != "" && predicate != redactedReference {
		c.rules[predicate] = struct{}{}
	}
}

func deniedRedactionCandidates(redaction *RedactionContext, candidates redactionCandidates) []string {
	var denied []string
	for id := range candidates.entities {
		if !canReadEntity(*redaction, id) {
			denied = append(denied, id)
		}
	}
	for predicate := range candidates.rules {
		if !canReadRule(*redaction, predicate) {
			denied = append(denied, predicate)
		}
	}
	slices.SortFunc(denied, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(denied)
}

func redactStateMachineIR(ir StateMachineIR, redaction *RedactionContext) StateMachineIR {
	if ir.ProcessDefID != "" && !canReadEntity(*redaction, ir.ProcessDefID) {
		ir.ProcessDefID = redactedReference
	}
	ir.Nodes = slices.Clone(ir.Nodes)
	ir.Edges = slices.Clone(ir.Edges)
	for i := range ir.Edges {
		if ir.Edges[i].EventTypeID != "" && !canReadEntity(*redaction, ir.Edges[i].EventTypeID) {
			ir.Edges[i].EventTypeID = redactedReference
		}
		if ir.Edges[i].Guard != "" && !canReadRule(*redaction, ir.Edges[i].Guard) {
			ir.Edges[i].Guard = redactedReference
		}
	}
	ir.Roles = slices.Clone(ir.Roles)
	for i := range ir.Roles {
		if ir.Roles[i].TypeID != "" && !canReadEntity(*redaction, ir.Roles[i].TypeID) {
			ir.Roles[i].TypeID = redactedReference
		}
	}
	return ir
}
