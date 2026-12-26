package domain

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"codeberg.org/TauCeti/mangle-go/provenance"
)

const (
	defaultMaxCreatedFacts  = 10000
	defaultMaxProofsPerGoal = 16
	defaultMaxProofDepth    = 32
)

type EvalOptions struct {
	AsOfSeq          uint64
	MaxCreatedFacts  int
	MaxProofsPerGoal int
	MaxProofDepth    int
}

type EvalSnapshot struct {
	AsOfSeq              uint64                  `json:"as_of_seq"`
	Mentions             MentionResolution       `json:"mentions"`
	Facts                map[string]GroundedFact `json:"facts"`
	OrderedFacts         []GroundedFact          `json:"ordered_facts"`
	RuleHitCounts        map[string]uint64       `json:"rule_hit_counts,omitempty"` //nolint:tmgocheck // round-tripped eval snapshot in revalidate request; omitempty avoids emitting JSON null rejected by decodeV2ValidatedBody
	SafeFactKeys         map[string]bool         `json:"-"`
	UnsafeRootsByFactKey map[string][]string     `json:"-"`
}

type factMeta struct {
	predicate string
	args      []string
}

type evalEDB struct {
	store             factstore.SimpleInMemoryStore
	edbPosRoots       map[string]map[string]bool
	negRootsByFactKey map[string]map[string]bool
	factMeta          map[string]factMeta
}

type evalCoreResult struct {
	store                factstore.SimpleInMemoryStore
	edbPosRoots          map[string]map[string]bool
	negRootsByFactKey    map[string]map[string]bool
	factMeta             map[string]factMeta
	posRootsByFactKey    map[string]map[string]bool
	triggeredRuleIDs     map[string][]string
	proofCounts          map[string]int
	ruleHitCounts        map[string]uint64
	mentions             MentionResolution
	safeFactKeys         map[string]bool
	unsafeRootsByFactKey map[string]map[string]bool
}

type rootResolution struct {
	roots      []string
	ruleIDs    []string
	proofCount int
}

type atomRootResolver struct {
	rec            *provenance.MemoryRecorder
	edbPosRoots    map[string]map[string]bool
	clauseToRuleID map[string]string
	maxProofs      int
	maxDepth       int
	memo           map[string]rootResolution
	onStack        map[string]bool
}

func normalizeEvalOptions(opts EvalOptions) EvalOptions {
	if opts.MaxCreatedFacts <= 0 {
		opts.MaxCreatedFacts = defaultMaxCreatedFacts
	}
	if opts.MaxProofsPerGoal <= 0 {
		opts.MaxProofsPerGoal = defaultMaxProofsPerGoal
	}
	if opts.MaxProofDepth <= 0 {
		opts.MaxProofDepth = defaultMaxProofDepth
	}
	return opts
}

func EvaluateSpace(onto EffectiveOntology, baseline []BaselineFact, ledger SpaceLedger, opts EvalOptions) (EvalSnapshot, error) {
	opts = normalizeEvalOptions(opts)
	res, err := evaluateCore(onto, baseline, ledger, opts)
	if err != nil {
		return EvalSnapshot{}, err
	}
	historical := make(map[string]bool)
	if len(ledger.Tombstones) > 0 {
		ghost := ledger.Clone()
		ghost.Tombstones = nil
		ghostRes, ghostErr := evaluateCore(onto, baseline, ghost, opts)
		if ghostErr != nil {
			return EvalSnapshot{}, ghostErr
		}
		collectHistoricalGrounded(historical, ghostRes, &res)
	}
	return assembleGroundedSnapshot(opts.AsOfSeq, res, historical), nil
}

func evaluateCore(onto EffectiveOntology, baseline []BaselineFact, ledger SpaceLedger, opts EvalOptions) (evalCoreResult, error) {
	mentions := ResolveCanonicalMentions(ledger, opts.AsOfSeq)
	edb := collectActiveEDBAndNegatives(onto, baseline, ledger, mentions, opts.AsOfSeq)
	return evaluateFromEDB(onto, edb, opts, mentions)
}

func evaluateUnionCore(onto EffectiveOntology, facts []UnionFact, opts EvalOptions) (evalCoreResult, error) {
	opts = normalizeEvalOptions(opts)
	edb := collectUnionEDB(facts)
	return evaluateFromEDB(onto, edb, opts, MentionResolution{})
}

func evaluateFromEDB(
	onto EffectiveOntology,
	edb evalEDB,
	opts EvalOptions,
	mentions MentionResolution,
) (evalCoreResult, error) {
	baseFactCount := edb.store.EstimateFactCount()
	clauseToRuleID, rec, hitCounts, err := runMangleWithProvenance(onto, &edb.store, opts)
	if err != nil {
		return evalCoreResult{}, err
	}
	if opts.MaxCreatedFacts > 0 &&
		edb.store.EstimateFactCount()-baseFactCount > opts.MaxCreatedFacts {
		return evalCoreResult{}, fmt.Errorf(
			"%w: created facts exceeded max_created_facts=%d",
			ErrEvalFactLimitExceeded, opts.MaxCreatedFacts,
		)
	}
	posRoots, metas, triggered, proofs, err := extractDerivedProofRoots(
		&edb.store, rec, edb.edbPosRoots, clauseToRuleID, opts,
	)
	if err != nil {
		return evalCoreResult{}, err
	}
	for key, meta := range metas {
		if _, ok := edb.factMeta[key]; !ok {
			edb.factMeta[key] = meta
		}
	}
	safeFactKeys, unsafeRootsByFactKey := computeDerivationSafety(
		rec, edb.factMeta, posRoots, edb.edbPosRoots, edb.negRootsByFactKey,
	)
	return evalCoreResult{
		store:                edb.store,
		edbPosRoots:          edb.edbPosRoots,
		negRootsByFactKey:    edb.negRootsByFactKey,
		factMeta:             edb.factMeta,
		posRootsByFactKey:    posRoots,
		triggeredRuleIDs:     triggered,
		proofCounts:          proofs,
		ruleHitCounts:        hitCounts,
		mentions:             mentions,
		safeFactKeys:         safeFactKeys,
		unsafeRootsByFactKey: unsafeRootsByFactKey,
	}, nil
}

func collectUnionEDB(facts []UnionFact) evalEDB {
	edb := evalEDB{
		store:             factstore.NewSimpleInMemoryStore(),
		edbPosRoots:       make(map[string]map[string]bool),
		negRootsByFactKey: make(map[string]map[string]bool),
		factMeta:          make(map[string]factMeta),
	}
	for _, fact := range facts {
		key := CanonicalFactKey(fact.Predicate, fact.Args)
		edb.factMeta[key] = factMeta{predicate: fact.Predicate, args: slices.Clone(fact.Args)}
		if len(fact.SupportingRootObsIDs) > 0 {
			atom := buildFactAtom(fact.Predicate, fact.Args)
			mergeRootsInto(edb.edbPosRoots, atom.String(), fact.SupportingRootObsIDs)
			edb.store.Add(atom)
		}
		if len(fact.RefutingRootObsIDs) > 0 {
			mergeRootsInto(edb.negRootsByFactKey, key, fact.RefutingRootObsIDs)
		}
	}
	return edb
}

func collectActiveEDBAndNegatives(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	mentions MentionResolution,
	asOfSeq uint64,
) evalEDB {
	edb := evalEDB{
		store:             factstore.NewSimpleInMemoryStore(),
		edbPosRoots:       make(map[string]map[string]bool),
		negRootsByFactKey: make(map[string]map[string]bool),
		factMeta:          make(map[string]factMeta),
	}
	collectClaimsIntoEDB(&edb, onto, ledger, mentions, asOfSeq)
	collectBaselineIntoEDB(&edb, baseline)
	return edb
}

func sortedClaimIDs(ledger SpaceLedger) []string {
	ids := make([]string, 0, len(ledger.Claims))
	for id := range ledger.Claims {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func collectClaimsIntoEDB(
	edb *evalEDB,
	onto EffectiveOntology,
	ledger SpaceLedger,
	mentions MentionResolution,
	asOfSeq uint64,
) {
	for _, id := range sortedClaimIDs(ledger) {
		claim := ledger.Claims[id]
		if !evidenceWithinSeq(claim.Seq, asOfSeq) {
			continue
		}
		term, ok := findOntologyTerm(onto, claim.Predicate)
		if !ok || !isActivePredicateTerm(term) {
			continue
		}
		args := canonicalClaimArgs(claim, mentions)
		storeClaimArgsInEDB(edb, claim, args, nil)
		if !IsClaimActive(ledger, claim.ID, asOfSeq) {
			continue
		}
		roots := ResolveIndependentRoots(ledger, claim.ObsID, asOfSeq)
		if len(roots) == 0 {
			continue
		}
		storeClaimArgsInEDB(edb, claim, args, roots)
	}
}

func storeClaimArgsInEDB(edb *evalEDB, claim Claim, args, roots []string) {
	key := CanonicalFactKey(claim.Predicate, args)
	edb.factMeta[key] = factMeta{predicate: claim.Predicate, args: args}
	if len(roots) == 0 {
		return
	}
	switch claim.Polarity {
	case PolarityPositive:
		atom := buildFactAtom(claim.Predicate, args)
		mergeRootsInto(edb.edbPosRoots, atom.String(), roots)
		edb.store.Add(atom)
	case PolarityNegative:
		mergeRootsInto(edb.negRootsByFactKey, key, roots)
	}
}

func canonicalClaimArgs(claim Claim, mentions MentionResolution) []string {
	args := make([]string, len(claim.ArgMentionIDs))
	for i, raw := range claim.ArgMentionIDs {
		if claimArgIsScalar(claim, i) {
			args[i] = raw
			continue
		}
		if canonical, ok := mentions.CanonicalByMention[raw]; ok && canonical != "" {
			args[i] = canonical
			continue
		}
		args[i] = raw
	}
	return args
}

func collectBaselineIntoEDB(
	edb *evalEDB,
	baseline []BaselineFact,
) {
	for _, fact := range baseline {
		if len(fact.RootObsIDs) == 0 {
			continue
		}
		key := CanonicalFactKey(fact.Predicate, fact.Args)
		edb.factMeta[key] = factMeta{predicate: fact.Predicate, args: fact.Args}
		atom := buildFactAtom(fact.Predicate, fact.Args)
		mergeRootsInto(edb.edbPosRoots, atom.String(), fact.RootObsIDs)
		edb.store.Add(atom)
	}
}

func buildFactAtom(predicate string, args []string) ast.Atom {
	terms := make([]ast.BaseTerm, len(args))
	for i, arg := range args {
		terms[i] = ast.String(arg)
	}
	return ast.NewAtom(predicate, terms...)
}

func mergeRootsInto(dst map[string]map[string]bool, key string, roots []string) {
	if dst[key] == nil {
		dst[key] = make(map[string]bool)
	}
	for _, root := range roots {
		if root != "" {
			dst[key][root] = true
		}
	}
}

func runMangleWithProvenance(
	onto EffectiveOntology,
	store factstore.FactStore,
	opts EvalOptions,
) (map[string]string, *provenance.MemoryRecorder, map[string]uint64, error) {
	rules := sortedActiveRules(onto.Rules)
	if len(rules) == 0 {
		return map[string]string{}, nil, nil, nil
	}
	unit, err := parseRulesUnit(rules)
	if err != nil {
		return nil, nil, nil, err
	}
	idbSyms := collectIDBPredicates(unit)
	extra := buildExtraPredicates(onto.Terms, idbSyms)
	info, err := analysis.AnalyzeOneUnit(unit, extra)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %w", ErrInvalidMangleRule, err)
	}
	program := analysis.Program{EdbPredicates: info.EdbPredicates, IdbPredicates: info.IdbPredicates, Rules: info.Rules}
	strata, predToStratum, err := analysis.Stratify(program)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %w", ErrInvalidMangleRule, err)
	}
	clauseToRuleID := buildClauseRuleMap(rules, info.Decls)
	rec := provenance.NewMemoryRecorder()
	_, err = engine.EvalStratifiedProgramWithStats(
		info, strata, predToStratum, store,
		engine.WithDeterministicOrder(),
		engine.WithEvaluationTime(time.Unix(0, 0).UTC()),
		engine.WithDerivationRecorder(rec),
		engine.WithCreatedFactLimit(opts.MaxCreatedFacts),
	)
	if err != nil {
		if strings.Contains(err.Error(), "fact size limit reached") {
			return nil, nil, nil, fmt.Errorf("%w: %w", ErrEvalFactLimitExceeded, err)
		}
		return nil, nil, nil, fmt.Errorf("evaluate mangle program: %w", err)
	}
	return clauseToRuleID, rec, computeRuleHitCounts(rec, clauseToRuleID), nil
}

func sortedActiveRules(rules map[string]RuleDef) []RuleDef {
	ids := make([]string, 0, len(rules))
	for id, rule := range rules {
		if rule.Lifecycle == LifecycleActive || rule.Lifecycle == LifecycleDraftLocal {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	ordered := make([]RuleDef, 0, len(ids))
	for _, id := range ids {
		ordered = append(ordered, rules[id])
	}
	return ordered
}

func parseRulesUnit(rules []RuleDef) (parse.SourceUnit, error) {
	parts := make([]string, 0, len(rules))
	for _, rule := range rules {
		parts = append(parts, rule.MangleClause)
	}
	unit, err := parseSourceUnit(strings.Join(parts, "\n"))
	if err != nil {
		return parse.SourceUnit{}, err
	}
	return unit, nil
}

func buildClauseRuleMap(rules []RuleDef, decls map[ast.PredicateSym]*ast.Decl) map[string]string {
	mapping := make(map[string]string, len(rules)*2)
	for _, rule := range rules {
		unit, err := parseSourceUnit(rule.MangleClause)
		if err != nil || len(unit.Clauses) == 0 {
			continue
		}
		clause := unit.Clauses[0]
		mapping[clause.String()] = rule.ID
		rectified := analysis.RewriteClause(decls, clause)
		mapping[rectified.String()] = rule.ID
	}
	return mapping
}

func nonZeroAtoms(atoms []ast.Atom) []ast.Atom {
	out := make([]ast.Atom, 0, len(atoms))
	for _, atom := range atoms {
		if atom.Predicate.Symbol != "" {
			out = append(out, atom)
		}
	}
	return out
}

func eventPositivePremises(ev *provenance.Event) []ast.Atom {
	switch ev.Kind {
	case provenance.EventRule:
		return nonZeroAtoms(ev.PremiseFacts)
	case provenance.EventLet:
		return eventLetPremises(ev)
	case provenance.EventDo:
		return nonZeroAtoms(ev.InputFacts)
	default:
		return nil
	}
}

func eventLetPremises(ev *provenance.Event) []ast.Atom {
	out := make([]ast.Atom, 0, len(ev.Rule.Premises))
	for _, premise := range ev.Rule.Premises {
		atom, ok := premise.(ast.Atom)
		if !ok {
			continue
		}
		applied, ok := atom.ApplySubst(ev.Row).(ast.Atom)
		if ok && applied.IsGround() {
			out = append(out, applied)
		}
	}
	return out
}

func eventSignature(ev *provenance.Event) string {
	var b strings.Builder
	b.WriteString(ev.Rule.String())
	b.WriteByte('|')
	b.WriteString(ev.Output.String())
	for _, premise := range ev.PremiseFacts {
		b.WriteByte('|')
		b.WriteString(premise.String())
	}
	inputs := make([]string, 0, len(ev.InputFacts))
	for _, fact := range ev.InputFacts {
		inputs = append(inputs, fact.String())
	}
	slices.Sort(inputs)
	for _, input := range inputs {
		b.WriteByte('|')
		b.WriteString(input)
	}
	return b.String()
}

func computeRuleHitCounts(rec *provenance.MemoryRecorder, clauseToRuleID map[string]string) map[string]uint64 {
	if rec == nil {
		return nil
	}
	seen := make(map[string]bool)
	counts := make(map[string]uint64)
	for _, ev := range rec.Events() {
		ruleID, ok := clauseToRuleID[ev.Rule.String()]
		if !ok {
			continue
		}
		signature := ruleID + "|" + eventSignature(ev)
		if seen[signature] {
			continue
		}
		seen[signature] = true
		counts[ruleID]++
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

func resolveEDBRoots(key string, edbPosRoots map[string]map[string]bool) rootResolution {
	roots := sortedSetKeys(edbPosRoots[key])
	if len(roots) == 0 {
		return rootResolution{}
	}
	return rootResolution{roots: roots, proofCount: 1}
}

func resolveAtomRoots(r *atomRootResolver, atom ast.Atom, depth int) rootResolution {
	key := atom.String()
	if cached, ok := r.memo[key]; ok {
		return cloneRootResolution(cached)
	}
	if r.onStack[key] {
		return resolveEDBRoots(key, r.edbPosRoots)
	}
	if depth > r.maxDepth {
		return resolveEDBRoots(key, r.edbPosRoots)
	}
	r.onStack[key] = true
	result := resolveAtomRootsUncached(r, atom, key, depth)
	delete(r.onStack, key)
	r.memo[key] = result
	return cloneRootResolution(result)
}

func resolveAtomRootsUncached(r *atomRootResolver, atom ast.Atom, key string, depth int) rootResolution {
	rootsSet := make(map[string]bool)
	ruleSet := make(map[string]bool)
	edbRoots := resolveEDBRoots(key, r.edbPosRoots)
	for _, root := range edbRoots.roots {
		rootsSet[root] = true
	}
	proofCount := edbRoots.proofCount
	if r.rec == nil {
		return buildRootResolution(rootsSet, ruleSet, proofCount)
	}
	seenEvents := make(map[string]bool)
	accepted := 0
	for _, ev := range r.rec.EventsFor(atom) {
		if accepted >= r.maxProofs {
			break
		}
		sig := eventSignature(ev)
		if seenEvents[sig] {
			continue
		}
		seenEvents[sig] = true
		eventRoots, ok := resolveEventRoots(r, ev, depth)
		if !ok {
			continue
		}
		accepted++
		proofCount++
		for root := range eventRoots {
			rootsSet[root] = true
		}
		if ruleID, found := r.clauseToRuleID[ev.Rule.String()]; found {
			ruleSet[ruleID] = true
		}
	}
	return buildRootResolution(rootsSet, ruleSet, proofCount)
}

func resolveEventRoots(r *atomRootResolver, ev *provenance.Event, depth int) (map[string]bool, bool) {
	premises := eventPositivePremises(ev)
	if len(premises) == 0 {
		return nil, false
	}
	roots := make(map[string]bool)
	for _, premise := range premises {
		sub := resolveAtomRoots(r, premise, depth+1)
		if len(sub.roots) == 0 {
			return nil, false
		}
		for _, root := range sub.roots {
			roots[root] = true
		}
	}
	return roots, true
}

func buildRootResolution(rootsSet, ruleSet map[string]bool, proofCount int) rootResolution {
	return rootResolution{
		roots:      sortedSetKeys(rootsSet),
		ruleIDs:    sortedSetKeys(ruleSet),
		proofCount: proofCount,
	}
}

func cloneRootResolution(in rootResolution) rootResolution {
	return rootResolution{
		roots:      slices.Clone(in.roots),
		ruleIDs:    slices.Clone(in.ruleIDs),
		proofCount: in.proofCount,
	}
}

func sortedSetKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func setToBoolMap(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

func comparePredicateSyms(a, b ast.PredicateSym) int {
	if a.Symbol != b.Symbol {
		if a.Symbol < b.Symbol {
			return -1
		}
		return 1
	}
	if a.Arity < b.Arity {
		return -1
	}
	if a.Arity > b.Arity {
		return 1
	}
	return 0
}

func factArgsToStrings(atom ast.Atom) ([]string, bool) {
	args := make([]string, len(atom.Args))
	for i, arg := range atom.Args {
		constant, ok := arg.(ast.Constant)
		if !ok {
			return nil, false
		}
		raw, err := constant.StringValue()
		if err != nil {
			raw = constant.String()
		}
		args[i] = raw
	}
	return args, true
}

func extractDerivedProofRoots(
	store factstore.ReadOnlyFactStore,
	rec *provenance.MemoryRecorder,
	edbPosRoots map[string]map[string]bool,
	clauseToRuleID map[string]string,
	opts EvalOptions,
) (map[string]map[string]bool, map[string]factMeta, map[string][]string, map[string]int, error) {
	resolver := &atomRootResolver{
		rec: rec, edbPosRoots: edbPosRoots, clauseToRuleID: clauseToRuleID,
		maxProofs: opts.MaxProofsPerGoal, maxDepth: opts.MaxProofDepth,
		memo: make(map[string]rootResolution), onStack: make(map[string]bool),
	}
	posRoots := make(map[string]map[string]bool)
	metas := make(map[string]factMeta)
	triggered := make(map[string][]string)
	proofCounts := make(map[string]int)
	preds := store.ListPredicates()
	sort.Slice(preds, func(i, j int) bool { return comparePredicateSyms(preds[i], preds[j]) < 0 })
	for _, pred := range preds {
		err := store.GetFacts(ast.Atom{Predicate: pred}, func(atom ast.Atom) error {
			args, ok := factArgsToStrings(atom)
			if !ok {
				return nil
			}
			key := CanonicalFactKey(pred.Symbol, args)
			metas[key] = factMeta{predicate: pred.Symbol, args: args}
			res := resolveAtomRoots(resolver, atom, 0)
			if len(res.roots) > 0 {
				posRoots[key] = setToBoolMap(res.roots)
			}
			if len(res.ruleIDs) > 0 {
				triggered[key] = res.ruleIDs
			}
			if res.proofCount > 0 {
				proofCounts[key] = res.proofCount
			}
			return nil
		})
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("scan fact store: %w", err)
		}
	}
	return posRoots, metas, triggered, proofCounts, nil
}

type derivationSafetyEvent struct {
	outputKey string
	posKeys   []string
	negKeys   []string
	negOK     bool
}

func computeDerivationSafety(
	rec *provenance.MemoryRecorder,
	factMeta map[string]factMeta,
	posRoots map[string]map[string]bool,
	edbPosRoots map[string]map[string]bool,
	negRoots map[string]map[string]bool,
) (map[string]bool, map[string]map[string]bool) {
	keys := collectDerivationSafetyKeys(factMeta, posRoots, negRoots)
	safe, contested := seedDerivationSafety(keys, factMeta, posRoots, edbPosRoots, negRoots)
	events := collectDerivationSafetyEvents(rec, posRoots)
	propagateDerivationSafety(events, safe, negRoots)
	unsafeRoots := seedContestedUnsafeRoots(contested, safe, posRoots, negRoots)
	eventsByOutput := make(map[string][]int)
	for i, ev := range events {
		eventsByOutput[ev.outputKey] = append(eventsByOutput[ev.outputKey], i)
	}
	collector := derivationRootContext{
		safe:           safe,
		contested:      contested,
		posRoots:       posRoots,
		negRoots:       negRoots,
		events:         events,
		eventsByOutput: eventsByOutput,
		unsafeRoots:    unsafeRoots,
	}
	for key := range keys {
		if !safe[key] && len(posRoots[key]) > 0 {
			collector.collect(key, make(map[string]bool))
		}
	}
	return safe, unsafeRoots
}

func collectDerivationSafetyKeys(
	factMeta map[string]factMeta,
	posRoots map[string]map[string]bool,
	negRoots map[string]map[string]bool,
) map[string]bool {
	keys := make(map[string]bool)
	for key := range factMeta {
		keys[key] = true
	}
	for key := range posRoots {
		keys[key] = true
	}
	for key := range negRoots {
		keys[key] = true
	}
	return keys
}

func seedDerivationSafety(
	keys map[string]bool,
	factMeta map[string]factMeta,
	posRoots map[string]map[string]bool,
	edbPosRoots map[string]map[string]bool,
	negRoots map[string]map[string]bool,
) (map[string]bool, map[string]bool) {
	safe := make(map[string]bool, len(keys))
	contested := make(map[string]bool)
	for key := range keys {
		hasNeg := len(negRoots[key]) > 0
		hasPos := len(posRoots[key]) > 0
		meta, ok := factMeta[key]
		edbHasPos := ok && len(edbPosRoots[buildFactAtom(meta.predicate, meta.args).String()]) > 0
		if edbHasPos && !hasNeg {
			safe[key] = true
		}
		if hasPos && hasNeg {
			contested[key] = true
		}
	}
	return safe, contested
}

func propagateDerivationSafety(
	events []derivationSafetyEvent,
	safe map[string]bool,
	negRoots map[string]map[string]bool,
) {
	waiters := make(map[string][]int)
	remaining := make([]int, len(events))
	eligible := make([]bool, len(events))
	for i, ev := range events {
		if !ev.negOK || len(ev.posKeys) == 0 {
			continue
		}
		eligible[i] = true
		for _, key := range uniqueOrderedStrings(ev.posKeys) {
			if !safe[key] {
				remaining[i]++
				waiters[key] = append(waiters[key], i)
			}
		}
	}
	var queue []string
	for i := range events {
		if !eligible[i] || remaining[i] != 0 {
			continue
		}
		out := events[i].outputKey
		if !safe[out] && len(negRoots[out]) == 0 {
			safe[out] = true
			queue = append(queue, out)
		}
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, idx := range waiters[key] {
			remaining[idx]--
			if remaining[idx] != 0 || !eligible[idx] {
				continue
			}
			out := events[idx].outputKey
			if !safe[out] && len(negRoots[out]) == 0 {
				safe[out] = true
				queue = append(queue, out)
			}
		}
	}
}

func seedContestedUnsafeRoots(
	contested map[string]bool,
	safe map[string]bool,
	posRoots map[string]map[string]bool,
	negRoots map[string]map[string]bool,
) map[string]map[string]bool {
	unsafeRoots := make(map[string]map[string]bool)
	for key := range contested {
		if safe[key] {
			continue
		}
		roots := make(map[string]bool)
		for root := range posRoots[key] {
			roots[root] = true
		}
		for root := range negRoots[key] {
			roots[root] = true
		}
		if len(roots) > 0 {
			unsafeRoots[key] = roots
		}
	}
	return unsafeRoots
}

type derivationRootContext struct {
	safe           map[string]bool
	contested      map[string]bool
	posRoots       map[string]map[string]bool
	negRoots       map[string]map[string]bool
	events         []derivationSafetyEvent
	eventsByOutput map[string][]int
	unsafeRoots    map[string]map[string]bool
}

func (c derivationRootContext) collect(key string, visiting map[string]bool) map[string]bool {
	if roots, ok := c.unsafeRoots[key]; ok {
		return roots
	}
	if c.safe[key] || len(c.posRoots[key]) == 0 || visiting[key] {
		return nil
	}
	visiting[key] = true
	defer delete(visiting, key)
	roots := make(map[string]bool)
	for _, idx := range c.eventsByOutput[key] {
		ev := c.events[idx]
		for _, pk := range ev.posKeys {
			if c.contested[pk] && !c.safe[pk] {
				for root := range c.posRoots[pk] {
					roots[root] = true
				}
				for root := range c.negRoots[pk] {
					roots[root] = true
				}
			} else if !c.safe[pk] && len(c.posRoots[pk]) > 0 {
				for root := range c.collect(pk, visiting) {
					roots[root] = true
				}
			}
		}
	}
	if len(roots) > 0 {
		c.unsafeRoots[key] = roots
	}
	return roots
}

func collectDerivationSafetyEvents(
	rec *provenance.MemoryRecorder,
	posRoots map[string]map[string]bool,
) []derivationSafetyEvent {
	if rec == nil {
		return nil
	}
	var events []derivationSafetyEvent
	for _, ev := range rec.Events() {
		outputKey, ok := atomFactKey(ev.Output)
		if !ok {
			continue
		}
		posKeys := make([]string, 0, len(ev.PremiseFacts))
		valid := true
		for _, atom := range eventPositivePremises(ev) {
			key, ok := atomFactKey(atom)
			if !ok {
				valid = false
				break
			}
			if len(posRoots[key]) == 0 {
				valid = false
				break
			}
			posKeys = append(posKeys, key)
		}
		negKeys, negOK := eventNegatedPremises(ev)
		events = append(events, derivationSafetyEvent{
			outputKey: outputKey,
			posKeys:   posKeys,
			negKeys:   negKeys,
			negOK:     valid && negOK,
		})
	}
	return events
}

func eventNegatedPremises(ev *provenance.Event) ([]string, bool) {
	var subst ast.Subst
	switch ev.Kind {
	case provenance.EventRule:
		subst = ev.Subst
	case provenance.EventLet:
		subst = ev.Row
	case provenance.EventDo:
		for _, premise := range ev.Rule.Premises {
			if _, ok := premise.(ast.NegAtom); ok {
				return nil, false
			}
		}
		return nil, true
	default:
		return nil, false
	}
	var keys []string
	for _, premise := range ev.Rule.Premises {
		neg, ok := premise.(ast.NegAtom)
		if !ok {
			continue
		}
		applied, ok := neg.ApplySubst(subst).(ast.NegAtom)
		if !ok || !applied.IsGround() {
			return nil, false
		}
		key, ok := atomFactKey(applied.Atom)
		if !ok {
			return nil, false
		}
		keys = append(keys, key)
	}
	return keys, true
}

func atomFactKey(atom ast.Atom) (string, bool) {
	args, ok := factArgsToStrings(atom)
	if !ok {
		return "", false
	}
	return CanonicalFactKey(atom.Predicate.Symbol, args), true
}

func uniqueOrderedStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func collectHistoricalGrounded(historical map[string]bool, ghost evalCoreResult, live *evalCoreResult) {
	for key := range ghost.posRootsByFactKey {
		historical[key] = true
	}
	for key := range ghost.negRootsByFactKey {
		historical[key] = true
	}
	for key := range historical {
		if meta, ok := ghost.factMeta[key]; ok {
			if _, exists := live.factMeta[key]; !exists {
				live.factMeta[key] = meta
			}
		}
	}
}

func collectAllFactKeys(res evalCoreResult, historical map[string]bool) []string {
	keySet := make(map[string]bool)
	for key := range res.factMeta {
		keySet[key] = true
	}
	for key := range res.posRootsByFactKey {
		keySet[key] = true
	}
	for key := range res.negRootsByFactKey {
		keySet[key] = true
	}
	for key := range historical {
		keySet[key] = true
	}
	return sortedSetKeys(keySet)
}

func statusForFact(key string, res evalCoreResult, historical map[string]bool) EpistemicStatus {
	hasPos := len(res.posRootsByFactKey[key]) > 0
	hasNeg := len(res.negRootsByFactKey[key]) > 0
	switch {
	case hasPos && !hasNeg:
		return StatusSupported
	case !hasPos && hasNeg:
		return StatusRefuted
	case hasPos && hasNeg:
		return StatusContested
	case historical[key]:
		return StatusWithdrawn
	default:
		return StatusUnknown
	}
}

func assembleGroundedSnapshot(asOfSeq uint64, res evalCoreResult, historical map[string]bool) EvalSnapshot {
	keys := collectAllFactKeys(res, historical)
	facts := make(map[string]GroundedFact, len(keys))
	ordered := make([]GroundedFact, 0, len(keys))
	for _, key := range keys {
		meta := res.factMeta[key]
		grounded := GroundedFact{
			FactKey:              key,
			Predicate:            meta.predicate,
			Args:                 slices.Clone(meta.args),
			Status:               statusForFact(key, res, historical),
			SupportingRootObsIDs: sortedSetKeys(res.posRootsByFactKey[key]),
			RefutingRootObsIDs:   sortedSetKeys(res.negRootsByFactKey[key]),
			TriggeredRuleIDs:     slices.Clone(res.triggeredRuleIDs[key]),
			ProofCount:           res.proofCounts[key],
		}
		facts[key] = grounded
		ordered = append(ordered, grounded)
	}
	return EvalSnapshot{
		AsOfSeq:              asOfSeq,
		Mentions:             res.mentions,
		Facts:                facts,
		OrderedFacts:         ordered,
		RuleHitCounts:        res.ruleHitCounts,
		SafeFactKeys:         res.safeFactKeys,
		UnsafeRootsByFactKey: sortedUnsafeRoots(res.unsafeRootsByFactKey),
	}
}

func sortedUnsafeRoots(in map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(in))
	for key, roots := range in {
		if len(roots) == 0 {
			continue
		}
		out[key] = sortedSetKeys(roots)
	}
	return out
}

// AdjudicatedSafeFacts projects a five-state adjudicated snapshot into the
// guard-safe confirmed_* fact set. Only SUPPORTED facts with at least one
// supporting root and no refuting roots are exported, and only when input
// coverage is complete. Binary boolean facts p(x, "true") collapse to unary
// confirmed_p(x) so guards cannot collide with the raw p/2 predicate.
func AdjudicatedSafeFacts(snap EvalSnapshot, coverage InputCoverage) []BaselineFact {
	if !coverage.Complete {
		return nil
	}
	facts := make([]BaselineFact, 0, len(snap.OrderedFacts))
	seen := make(map[string]bool, len(snap.OrderedFacts))
	for _, fact := range snap.OrderedFacts {
		if !factIsAdjudicatedSafe(snap, fact) {
			continue
		}
		projected := projectConfirmedFact(fact)
		key := CanonicalFactKey(projected.Predicate, projected.Args)
		if seen[key] {
			continue
		}
		seen[key] = true
		facts = append(facts, projected)
	}
	slices.SortFunc(facts, func(a, b BaselineFact) int {
		if c := strings.Compare(a.Predicate, b.Predicate); c != 0 {
			return c
		}
		return strings.Compare(CanonicalFactKey(a.Predicate, a.Args), CanonicalFactKey(b.Predicate, b.Args))
	})
	return facts
}

func factIsAdjudicatedSafe(snap EvalSnapshot, fact GroundedFact) bool {
	if !isSafeAdjudicatedFact(fact) {
		return false
	}
	if snap.SafeFactKeys != nil && !snap.SafeFactKeys[fact.FactKey] {
		return false
	}
	return true
}

func isSafeAdjudicatedFact(fact GroundedFact) bool {
	if fact.Status != StatusSupported {
		return false
	}
	if len(fact.RefutingRootObsIDs) > 0 {
		return false
	}
	return len(fact.SupportingRootObsIDs) > 0
}

func projectConfirmedFact(fact GroundedFact) BaselineFact {
	predicate, args := confirmedProjection(fact.Predicate, fact.Args)
	return BaselineFact{
		Predicate:  predicate,
		Args:       args,
		RootObsIDs: slices.Clone(fact.SupportingRootObsIDs),
	}
}

func confirmedProjection(predicate string, args []string) (string, []string) {
	projected := "confirmed_" + predicate
	projectedArgs := slices.Clone(args)
	if len(args) == 2 && args[1] == "true" {
		projectedArgs = projectedArgs[:1]
	}
	return projected, projectedArgs
}

func QueryFactStatus(snap EvalSnapshot, predicate string, args ...string) GroundedFact {
	key := CanonicalFactKey(predicate, args)
	if fact, ok := snap.Facts[key]; ok {
		return fact
	}
	return GroundedFact{
		FactKey:   key,
		Predicate: predicate,
		Args:      slices.Clone(args),
		Status:    StatusUnknown,
	}
}

func cloneInquiries(inquiries map[string]Inquiry) map[string]Inquiry {
	out := make(map[string]Inquiry, len(inquiries))
	for id, inquiry := range inquiries {
		inquiry.SupersedingFactKeys = slices.Clone(inquiry.SupersedingFactKeys)
		inquiry.AnsweredByObsIDs = slices.Clone(inquiry.AnsweredByObsIDs)
		out[id] = inquiry
	}
	return out
}

func cloneReceipts(receipts map[string]JudgmentReceipt) map[string]JudgmentReceipt {
	out := make(map[string]JudgmentReceipt, len(receipts))
	for id, receipt := range receipts {
		receipt.DependedFactKeys = slices.Clone(receipt.DependedFactKeys)
		receipt.DependedObsIDs = slices.Clone(receipt.DependedObsIDs)
		out[id] = receipt
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func receiptNeedsReview(receipt JudgmentReceipt, ledger SpaceLedger, snap EvalSnapshot) (JudgmentReceipt, bool) {
	reason := ""
	for _, key := range receipt.DependedFactKeys {
		fact, ok := snap.Facts[key]
		if !ok || fact.Status != StatusSupported {
			status := StatusUnknown
			if ok {
				status = fact.Status
			}
			reason = fmt.Sprintf("depended fact %s is %s instead of SUPPORTED", key, status)
			break
		}
	}
	if reason == "" {
		for _, obsID := range receipt.DependedObsIDs {
			if !IsObservationActive(ledger, obsID, snap.AsOfSeq) {
				reason = fmt.Sprintf("depended observation %s is inactive", obsID)
				break
			}
		}
	}
	if reason == "" {
		return receipt, false
	}
	receipt.NeedsReview = true
	receipt.ReviewReason = reason
	return receipt, true
}

func inquirySupersededBy(inquiry Inquiry, snap EvalSnapshot) bool {
	if inquiry.Status == InquirySuperseded {
		return false
	}
	for _, key := range inquiry.SupersedingFactKeys {
		if fact, ok := snap.Facts[key]; ok && fact.Status == StatusSupported {
			return true
		}
	}
	return false
}

func inquiryShouldReopen(inquiry Inquiry, ledger SpaceLedger, snap EvalSnapshot) bool {
	if inquiry.Status != InquiryAnswered {
		return false
	}
	for _, obsID := range inquiry.AnsweredByObsIDs {
		if !IsObservationActive(ledger, obsID, snap.AsOfSeq) {
			return true
		}
	}
	if inquiry.TargetFactKey == "" {
		return false
	}
	fact, ok := snap.Facts[inquiry.TargetFactKey]
	if !ok {
		return true
	}
	return fact.Status != StatusSupported && fact.Status != StatusRefuted
}

func ReconcileInquiriesAndReceipts(
	ledger SpaceLedger,
	snap EvalSnapshot,
	inquiries map[string]Inquiry,
	receipts map[string]JudgmentReceipt,
) (
	nextInquiries map[string]Inquiry,
	nextReceipts map[string]JudgmentReceipt,
	flaggedReceiptIDs []string,
	reopenedInquiryIDs []string,
	supersededInquiryIDs []string,
) {
	nextInquiries = cloneInquiries(inquiries)
	nextReceipts = cloneReceipts(receipts)
	for _, id := range sortedMapKeys(nextReceipts) {
		updated, flagged := receiptNeedsReview(nextReceipts[id], ledger, snap)
		nextReceipts[id] = updated
		if flagged {
			flaggedReceiptIDs = append(flaggedReceiptIDs, id)
		}
	}
	for _, id := range sortedMapKeys(nextInquiries) {
		inquiry := nextInquiries[id]
		if inquirySupersededBy(inquiry, snap) {
			inquiry.Status = InquirySuperseded
			nextInquiries[id] = inquiry
			supersededInquiryIDs = append(supersededInquiryIDs, id)
			continue
		}
		if inquiryShouldReopen(inquiry, ledger, snap) {
			inquiry.Status = InquiryReopenedNeedsReview
			nextInquiries[id] = inquiry
			reopenedInquiryIDs = append(reopenedInquiryIDs, id)
		}
	}
	slices.Sort(flaggedReceiptIDs)
	slices.Sort(reopenedInquiryIDs)
	slices.Sort(supersededInquiryIDs)
	return nextInquiries, nextReceipts, flaggedReceiptIDs, reopenedInquiryIDs, supersededInquiryIDs
}
