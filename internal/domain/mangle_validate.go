package domain

import (
	"fmt"
	"strings"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/builtin"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/symbols"
)

// ValidateMangleRuleClause checks one candidate clause together with all active rules in effectiveTerms/effectiveRules.
func ValidateMangleRuleClause(
	clauseText string,
	effectiveTerms map[string]TermDef,
	existingActiveRules []RuleDef,
) (headPred string, headArity int, err error) {
	single, err := parseSourceUnit(clauseText)
	if err != nil {
		return "", 0, err
	}
	if err := validateSingleRuleUnit(single); err != nil {
		return "", 0, err
	}
	clause := single.Clauses[0]
	if err := validateClausePredicates(clause, effectiveTerms); err != nil {
		return "", 0, err
	}
	if err := validateCombinedStratification(clauseText, effectiveTerms, existingActiveRules); err != nil {
		return "", 0, err
	}
	return clause.Head.Predicate.Symbol, clause.Head.Predicate.Arity, nil
}

func parseSourceUnit(source string) (parse.SourceUnit, error) {
	unit, err := parse.Unit(strings.NewReader(source))
	if err != nil {
		return parse.SourceUnit{}, fmt.Errorf("%w: %w", ErrInvalidMangleRule, err)
	}
	return unit, nil
}

func invalidMangleRule(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidMangleRule, reason)
}

func validateUnitDecls(unit parse.SourceUnit) error {
	for _, decl := range unit.Decls {
		if decl.DeclaredAtom.Predicate != symbols.Package || decl.PackageID() != "" {
			return invalidMangleRule("rule text must not contain package, use or predicate declarations")
		}
	}
	return nil
}

func validateSingleRuleUnit(unit parse.SourceUnit) error {
	if err := validateUnitDecls(unit); err != nil {
		return err
	}
	if len(unit.Clauses) != 1 {
		return invalidMangleRule("rule text must contain exactly one clause")
	}
	clause := unit.Clauses[0]
	if len(clause.Premises) == 0 {
		return invalidMangleRule("rule must have a non-empty body")
	}
	if clauseContainsTimeNow(clause) {
		return invalidMangleRule("non-deterministic fn:time:now is forbidden in rules")
	}
	return validateHeadFunctions(clause.Head)
}

func validateHeadFunctions(atom ast.Atom) error {
	for _, arg := range atom.Args {
		if err := validateTermFunctions(arg); err != nil {
			return err
		}
	}
	return nil
}

func validateTermFunctions(term ast.BaseTerm) error {
	fn, ok := term.(ast.ApplyFn)
	if !ok {
		return nil
	}
	if fn.Function.Symbol == symbols.TimeNow.Symbol {
		return invalidMangleRule("non-deterministic fn:time:now is forbidden in rules")
	}
	sym := ast.FunctionSym{Symbol: fn.Function.Symbol, Arity: len(fn.Args)}
	if !builtin.IsBuiltinFunction(sym) {
		return invalidMangleRule(fmt.Sprintf("unsupported function %q with %d arguments", fn.Function.Symbol, len(fn.Args)))
	}
	for _, arg := range fn.Args {
		if err := validateTermFunctions(arg); err != nil {
			return err
		}
	}
	return nil
}

func clauseContainsTimeNow(clause ast.Clause) bool {
	if atomContainsTimeNow(clause.Head) {
		return true
	}
	for _, premise := range clause.Premises {
		if termContainsTimeNow(premise) {
			return true
		}
	}
	return transformContainsTimeNow(clause.Transform)
}

func atomContainsTimeNow(atom ast.Atom) bool {
	for _, arg := range atom.Args {
		if baseTermContainsTimeNow(arg) {
			return true
		}
	}
	return false
}

func baseTermContainsTimeNow(term ast.BaseTerm) bool {
	fn, ok := term.(ast.ApplyFn)
	if !ok {
		return false
	}
	if fn.Function.Symbol == symbols.TimeNow.Symbol {
		return true
	}
	for _, arg := range fn.Args {
		if baseTermContainsTimeNow(arg) {
			return true
		}
	}
	return false
}

func termContainsTimeNow(term ast.Term) bool {
	switch t := term.(type) {
	case ast.Atom:
		return atomContainsTimeNow(t)
	case ast.NegAtom:
		return atomContainsTimeNow(t.Atom)
	case ast.ApplyFn:
		return baseTermContainsTimeNow(t)
	case ast.Eq:
		return baseTermContainsTimeNow(t.Left) || baseTermContainsTimeNow(t.Right)
	case ast.Ineq:
		return baseTermContainsTimeNow(t.Left) || baseTermContainsTimeNow(t.Right)
	case ast.TemporalAtom:
		return atomContainsTimeNow(t.Atom)
	case ast.TemporalLiteral:
		return termContainsTimeNow(t.Literal)
	default:
		return false
	}
}

func transformContainsTimeNow(transform *ast.Transform) bool {
	for transform != nil {
		for _, stmt := range transform.Statements {
			if baseTermContainsTimeNow(stmt.Fn) {
				return true
			}
		}
		transform = transform.Next
	}
	return false
}

func validateClausePredicates(clause ast.Clause, effectiveTerms map[string]TermDef) error {
	head := clause.Head.Predicate
	if head.IsBuiltin() {
		return invalidMangleRule("rule head must not be a built-in predicate")
	}
	if err := validatePredicateSym(head, effectiveTerms); err != nil {
		return err
	}
	for _, premise := range clause.Premises {
		if err := validatePremisePredicates(premise, effectiveTerms); err != nil {
			return err
		}
	}
	return nil
}

func validatePremisePredicates(term ast.Term, effectiveTerms map[string]TermDef) error {
	switch t := term.(type) {
	case ast.Atom:
		return validateOptionalPredicate(t.Predicate, effectiveTerms)
	case ast.NegAtom:
		return validateOptionalPredicate(t.Atom.Predicate, effectiveTerms)
	case ast.TemporalAtom:
		return validateOptionalPredicate(t.Atom.Predicate, effectiveTerms)
	case ast.TemporalLiteral:
		return validatePremisePredicates(t.Literal, effectiveTerms)
	default:
		return nil
	}
}

func validateOptionalPredicate(sym ast.PredicateSym, effectiveTerms map[string]TermDef) error {
	if sym.IsBuiltin() {
		return nil
	}
	return validatePredicateSym(sym, effectiveTerms)
}

func validatePredicateSym(sym ast.PredicateSym, effectiveTerms map[string]TermDef) error {
	term, ok := effectiveTerms[sym.Symbol]
	if !ok {
		return invalidMangleRule(fmt.Sprintf("predicate %q is not declared", sym.Symbol))
	}
	if term.Kind != TermPredicate {
		return invalidMangleRule(fmt.Sprintf("predicate %q is not a PREDICATE term", sym.Symbol))
	}
	if term.Lifecycle != LifecycleActive && term.Lifecycle != LifecycleDraftLocal {
		return invalidMangleRule(fmt.Sprintf("predicate %q is not active or draft-local", sym.Symbol))
	}
	if len(term.Roles) != sym.Arity {
		return invalidMangleRule(fmt.Sprintf("predicate %q expects arity %d but was used with %d", sym.Symbol, len(term.Roles), sym.Arity))
	}
	return nil
}

func validateCombinedStratification(
	clauseText string,
	effectiveTerms map[string]TermDef,
	existingActiveRules []RuleDef,
) error {
	parts := make([]string, 0, len(existingActiveRules)+1)
	parts = append(parts, clauseText)
	for _, rule := range existingActiveRules {
		parts = append(parts, rule.MangleClause)
	}
	return validateCombinedProgram(strings.Join(parts, "\n"), effectiveTerms)
}

func validateCombinedProgram(source string, effectiveTerms map[string]TermDef) error {
	combined, err := parseSourceUnit(source)
	if err != nil {
		return err
	}
	if err := validateUnitDecls(combined); err != nil {
		return err
	}
	idbSyms := collectIDBPredicates(combined)
	extraPredicates := buildExtraPredicates(effectiveTerms, idbSyms)
	info, err := analysis.AnalyzeOneUnit(combined, extraPredicates)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidMangleRule, err)
	}
	program := analysis.Program{
		EdbPredicates: info.EdbPredicates,
		IdbPredicates: info.IdbPredicates,
		Rules:         info.Rules,
	}
	if _, _, err := analysis.Stratify(program); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidMangleRule, err)
	}
	return nil
}

func validateEffectiveRules(effective EffectiveOntology) error {
	if len(effective.Rules) == 0 {
		return nil
	}
	ordered := sortedExistingRules(effective.Rules, "")
	parts := make([]string, 0, len(ordered))
	for _, rule := range ordered {
		unit, err := parseSourceUnit(rule.MangleClause)
		if err != nil {
			return err
		}
		if err := validateSingleRuleUnit(unit); err != nil {
			return err
		}
		if err := validateClausePredicates(unit.Clauses[0], effective.Terms); err != nil {
			return err
		}
		parts = append(parts, rule.MangleClause)
	}
	return validateCombinedProgram(strings.Join(parts, "\n"), effective.Terms)
}

func collectIDBPredicates(unit parse.SourceUnit) map[ast.PredicateSym]struct{} {
	idb := make(map[ast.PredicateSym]struct{}, len(unit.Clauses))
	for _, clause := range unit.Clauses {
		idb[clause.Head.Predicate] = struct{}{}
	}
	return idb
}

func buildExtraPredicates(
	effectiveTerms map[string]TermDef,
	idbSyms map[ast.PredicateSym]struct{},
) map[ast.PredicateSym]ast.Decl {
	extra := make(map[ast.PredicateSym]ast.Decl)
	for name, term := range effectiveTerms {
		if term.Kind != TermPredicate {
			continue
		}
		if term.Lifecycle != LifecycleActive && term.Lifecycle != LifecycleDraftLocal {
			continue
		}
		sym := ast.PredicateSym{Symbol: name, Arity: len(term.Roles)}
		if _, isIDB := idbSyms[sym]; isIDB {
			continue
		}
		extra[sym] = ast.NewSyntheticDeclFromSym(sym)
	}
	return extra
}

func rulePredicatesAvailable(rule RuleDef, terms map[string]TermDef) bool {
	unit, err := parseSourceUnit(rule.MangleClause)
	if err != nil {
		return false
	}
	for _, clause := range unit.Clauses {
		if !predicateAvailable(clause.Head.Predicate, terms) {
			return false
		}
		for _, premise := range clause.Premises {
			if !premisePredicatesAvailable(premise, terms) {
				return false
			}
		}
	}
	return true
}

func premisePredicatesAvailable(term ast.Term, terms map[string]TermDef) bool {
	switch t := term.(type) {
	case ast.Atom:
		return predicateAvailable(t.Predicate, terms)
	case ast.NegAtom:
		return predicateAvailable(t.Atom.Predicate, terms)
	case ast.TemporalAtom:
		return predicateAvailable(t.Atom.Predicate, terms)
	case ast.TemporalLiteral:
		return premisePredicatesAvailable(t.Literal, terms)
	default:
		return true
	}
}

func predicateAvailable(sym ast.PredicateSym, terms map[string]TermDef) bool {
	if sym.IsBuiltin() {
		return true
	}
	term, ok := terms[sym.Symbol]
	if !ok || term.Kind != TermPredicate {
		return false
	}
	if term.Lifecycle != LifecycleActive && term.Lifecycle != LifecycleDraftLocal {
		return false
	}
	return len(term.Roles) == sym.Arity
}
