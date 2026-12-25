package collab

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

// AnalyzeWikiMarkdown runs the four static checks and projects the state machine.
// This scaffold does not perform analysis and cannot approve publication.
func AnalyzeWikiMarkdown(string, PokaYokeOptions) PokaYokeResult {
	return PokaYokeResult{}
}
