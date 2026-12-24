package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	twoPhaseViewer = "/general"
	twoPhaseTarget = "person:jordan"
	twoPhasePerson = "type:person"
	twoPhaseParent = "type:agent"
)

type twoPhaseReader struct {
	*MemGraphReader
	schemaBySubject    map[string][]domain.SignedFactRecord
	schemaLookups      []string
	schemaLimits       []domain.ReadLimits
	schemaRowsScanned  int
	withdrawalLookups  []string
	withdrawalExamined []string
	locatorCalls       []domain.FactLocator
	locatorCaseCalls   map[string][]string
	locatorLookupCalls []string
	locatorLookupCount int
}

// A named field keeps the bounded schema method out of this adapter's method set.
type twoPhaseRecordReader struct {
	*MemGraphReader
	schema *twoPhaseReader
}

func (r *twoPhaseRecordReader) LoadSchemaDependencies(ids []string, maxRecords int) ([]domain.SignedFactRecord, int, bool, error) {
	facts, rows, _, truncated, err := r.schema.LoadSchemaDependenciesBounded(ids, domain.ReadLimits{
		MaxRecords: maxRecords, MaxRows: maxRecords, MaxPayloadBytes: math.MaxInt,
	})
	return facts, rows, truncated, err
}

func (r *twoPhaseRecordReader) ReadBusinessEntityFactsBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadBusinessEntityFactsBounded(entityIDs, limits)
}

func (r *twoPhaseRecordReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadBusinessSpaceFactsBounded(spacePath, caseID, limits)
}

func (r *twoPhaseRecordReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadBusinessFactsByLocatorsBounded(locators, caseID, limits)
}

func (r *twoPhaseRecordReader) LookupBusinessFactLocators(entityIDs []string) []domain.FactLocator {
	return r.schema.LookupBusinessFactLocators(entityIDs)
}

func (r *twoPhaseRecordReader) ReadTwoPhaseWithdrawnEntityFactsBounded(
	entityIDs, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligibleEntityIDs, limits)
}

func (r *twoPhaseRecordReader) ReadTwoPhaseWithdrawnSpaceFactsBounded(
	spacePath string, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath, eligibleEntityIDs, limits)
}

func (r *twoPhaseReader) ReadWithdrawnEntityFacts(ids []string) ([]domain.SignedFactRecord, error) {
	r.withdrawalLookups = append(r.withdrawalLookups, ids...)
	return r.MemGraphReader.ReadWithdrawnEntityFacts(ids)
}

func twoPhaseBusinessPredicate(predicate string) bool {
	return predicate != "instance_of" && predicate != "subtype_of" && predicate != "process_bind"
}

func twoPhaseFactCaseEligible(fact domain.SignedFactRecord, caseID string) bool {
	return fact.CaseID == "" || (caseID != "" && fact.CaseID == caseID)
}

func twoPhaseFactEntityIDs(fact domain.SignedFactRecord) []string {
	if len(fact.EntityArgIndexes) == 0 {
		return slices.Clone(fact.Args)
	}
	ids := make([]string, 0, len(fact.EntityArgIndexes))
	for _, idx := range fact.EntityArgIndexes {
		if idx >= 0 && idx < len(fact.Args) {
			ids = append(ids, fact.Args[idx])
		}
	}
	return ids
}

func (r *twoPhaseReader) LookupBusinessFactLocators(entityIDs []string) []domain.FactLocator {
	r.ensureMaps()
	r.locatorLookupCount++
	r.locatorLookupCalls = append(r.locatorLookupCalls, entityIDs...)
	requested := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		requested[id] = true
	}
	var candidates []domain.SignedFactRecord
	spacePaths := slices.Sorted(maps.Keys(r.SpaceFacts))
	for _, spacePath := range spacePaths {
		candidates = append(candidates, r.SpaceFacts[spacePath]...)
	}
	for _, id := range slices.Sorted(maps.Keys(requested)) {
		candidates = append(candidates, r.EntityFacts[id]...)
	}
	seen := make(map[string]bool)
	type keyedLocator struct {
		key     string
		locator domain.FactLocator
	}
	var out []keyedLocator
	for _, fact := range r.activeFacts(candidates) {
		if !twoPhaseBusinessPredicate(fact.Predicate) {
			continue
		}
		ids := twoPhaseFactEntityIDs(fact)
		hit := false
		for _, id := range ids {
			if requested[id] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		locator := domain.FactLocator{
			OriginSpacePath: fact.OriginSpacePath,
			ClaimID:         fact.ClaimID,
			Predicate:       fact.Predicate,
			Polarity:        fact.Polarity,
			EntityArgIDs:    slices.Clone(ids),
			PeerLinkID:      fact.PeerLinkID,
		}
		key := strings.Join([]string{
			locator.OriginSpacePath, locator.ClaimID, locator.Predicate,
			string(locator.Polarity), locator.PeerLinkID, strings.Join(ids, "\x00"),
		}, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, keyedLocator{key: key, locator: locator})
	}
	slices.SortFunc(out, func(a, b keyedLocator) int {
		return strings.Compare(a.key, b.key)
	})
	locators := make([]domain.FactLocator, 0, len(out))
	for _, entry := range out {
		locators = append(locators, entry.locator)
	}
	return locators
}

func (r *twoPhaseReader) ReadBusinessEntityFactsBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.FactCalls = append(r.FactCalls, MemFactCall{EntityIDs: slices.Clone(entityIDs), MaxFacts: limits.MaxRecords})
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadBusinessEntityFactsBounded", EntityIDs: slices.Clone(entityIDs), Limits: limits,
	})
	seen := make(map[string]bool)
	var all []domain.SignedFactRecord
	for _, id := range entityIDs {
		for _, fact := range r.EntityFacts[id] {
			if !twoPhaseBusinessPredicate(fact.Predicate) {
				continue
			}
			sig := memFactSignature(fact)
			if seen[sig] {
				continue
			}
			seen[sig] = true
			all = append(all, fact)
		}
	}
	all = r.activeFacts(all)
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *twoPhaseReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.SpaceFactCalls[spacePath]++
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadBusinessSpaceFactsBounded", SpacePath: spacePath, Limits: limits,
	})
	var all []domain.SignedFactRecord
	for _, fact := range r.SpaceFacts[spacePath] {
		if !twoPhaseBusinessPredicate(fact.Predicate) || !twoPhaseFactCaseEligible(fact, caseID) {
			continue
		}
		all = append(all, fact)
	}
	all = r.activeFacts(all)
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *twoPhaseReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.locatorCalls = append(r.locatorCalls, slices.Clone(locators)...)
	origins := make(map[string]bool)
	for _, loc := range locators {
		origins[loc.OriginSpacePath] = true
	}
	if r.locatorCaseCalls == nil {
		r.locatorCaseCalls = make(map[string][]string)
	}
	for origin := range origins {
		r.SpaceFactCalls[origin]++
		r.locatorCaseCalls[origin] = append(r.locatorCaseCalls[origin], caseID)
	}
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadBusinessFactsByLocatorsBounded", Limits: limits,
	})
	want := make(map[string]bool, len(locators))
	for _, loc := range locators {
		want[loc.OriginSpacePath+"\x00"+loc.ClaimID+"\x00"+loc.Predicate+"\x00"+string(loc.Polarity)] = true
	}
	seen := make(map[string]bool)
	var all []domain.SignedFactRecord
	collect := func(facts []domain.SignedFactRecord) {
		for _, fact := range facts {
			key := fact.OriginSpacePath + "\x00" + fact.ClaimID + "\x00" +
				fact.Predicate + "\x00" + string(fact.Polarity)
			if !want[key] || seen[key] {
				continue
			}
			if !twoPhaseBusinessPredicate(fact.Predicate) || !twoPhaseFactCaseEligible(fact, caseID) {
				continue
			}
			seen[key] = true
			all = append(all, fact)
		}
	}
	for _, loc := range locators {
		collect(r.SpaceFacts[loc.OriginSpacePath])
		for _, id := range loc.EntityArgIDs {
			collect(r.EntityFacts[id])
		}
	}
	all = r.activeFacts(all)
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *twoPhaseReader) ReadTwoPhaseWithdrawnEntityFactsBounded(
	entityIDs, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.withdrawalLookups = append(r.withdrawalLookups, entityIDs...)
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadTwoPhaseWithdrawnEntityFactsBounded", EntityIDs: slices.Clone(entityIDs), Limits: limits,
	})
	query := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		query[id] = true
	}
	eligible := make(map[string]bool, len(eligibleEntityIDs))
	for _, id := range eligibleEntityIDs {
		eligible[id] = true
	}
	seen := make(map[string]bool)
	var all []domain.SignedFactRecord
	collect := func(facts []domain.SignedFactRecord) {
		for _, fact := range facts {
			sig := memFactSignature(fact)
			if seen[sig] {
				continue
			}
			ids := twoPhaseFactEntityIDs(fact)
			if twoPhaseBusinessPredicate(fact.Predicate) {
				hit := false
				for _, id := range ids {
					if query[id] {
						hit = true
						break
					}
				}
				if !hit {
					continue
				}
			} else {
				if len(ids) < 2 || !query[ids[0]] {
					continue
				}
				allEligible := true
				for _, id := range ids {
					if !eligible[id] {
						allEligible = false
						break
					}
				}
				if !allEligible {
					continue
				}
			}
			r.withdrawalExamined = append(r.withdrawalExamined, fact.ClaimID)
			seen[sig] = true
			all = append(all, fact)
		}
	}
	for _, id := range entityIDs {
		collect(r.withdrawnFacts(r.EntityFacts[id]))
	}
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *twoPhaseReader) ReadTwoPhaseWithdrawnSpaceFactsBounded(
	spacePath string, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadTwoPhaseWithdrawnSpaceFactsBounded", SpacePath: spacePath, Limits: limits,
	})
	eligible := make(map[string]bool, len(eligibleEntityIDs))
	for _, id := range eligibleEntityIDs {
		eligible[id] = true
	}
	seen := make(map[string]bool)
	var all []domain.SignedFactRecord
	collect := func(facts []domain.SignedFactRecord) {
		for _, fact := range facts {
			sig := memFactSignature(fact)
			if seen[sig] {
				continue
			}
			ids := twoPhaseFactEntityIDs(fact)
			if !twoPhaseBusinessPredicate(fact.Predicate) {
				if len(ids) < 2 || !eligible[ids[0]] {
					continue
				}
				allEligible := true
				for _, id := range ids {
					if !eligible[id] {
						allEligible = false
						break
					}
				}
				if !allEligible {
					continue
				}
			}
			r.withdrawalExamined = append(r.withdrawalExamined, fact.ClaimID)
			seen[sig] = true
			all = append(all, fact)
		}
	}
	collect(r.withdrawnFacts(r.SpaceFacts[spacePath]))
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

// The schema port follows outgoing bindings only. Every lookup and consumed
// row is observable, even when the caller discards that row.
func (r *twoPhaseReader) LoadSchemaDependenciesBounded(
	ids []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.schemaLimits = append(r.schemaLimits, limits)
	pending := slices.Clone(ids)
	seen := make(map[string]bool)
	var facts []domain.SignedFactRecord
	payload := 0
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		r.schemaLookups = append(r.schemaLookups, id)
		for _, fact := range r.schemaBySubject[id] {
			if len(facts) >= limits.MaxRecords || len(facts) >= limits.MaxRows {
				return facts, len(facts), payload, true, nil
			}
			size := memJSONSize(fact)
			if payload+size > limits.MaxPayloadBytes {
				return facts, len(facts), payload, true, nil
			}
			facts = append(facts, fact)
			r.schemaRowsScanned++
			payload += size
			if fact.Predicate != "process_bind" {
				pending = append(pending, fact.Args[1])
			}
		}
	}
	return facts, len(facts), payload, false, nil
}

func twoPhaseBuild(t *testing.T, path string, ledger domain.SpaceLedger) (*twoPhaseReader, domain.AdjacencyIndex) {
	t.Helper()
	layer := gpLayer()
	for _, predicate := range []string{"instance_of", "subtype_of", "process_bind"} {
		term := layer.Terms["related"]
		term.Name, term.OriginSpace, term.Visibility = predicate, path, domain.VisibilityPublic
		layer.Terms[predicate] = term
	}
	state := gpState(t, path, layer, ledger)
	adj := domain.RebuildSpaceAdjacency(domain.ResolveEffectiveOntology(nil, layer, nil, ""), state)
	if len(adj.ActiveClaimIDs) != len(ledger.Claims) {
		t.Fatalf("fixture has %d active claims for %d seeded claims", len(adj.ActiveClaimIDs), len(ledger.Claims))
	}
	reader := &twoPhaseReader{MemGraphReader: NewMemGraphReader(), schemaBySubject: make(map[string][]domain.SignedFactRecord)}
	reader.SetSpaceOntology(path, 7, layer)
	claims := make(map[[3]string]string)
	for _, id := range adj.ActiveClaimIDs {
		claim := ledger.Claims[id]
		from, to := claim.ArgMentionIDs[0], claim.ArgMentionIDs[1]
		fact := scFact(claim.Predicate, claim.ArgMentionIDs, []int{0, 1}, []string{path + "#" + claim.ObsID}, path, id)
		claims[[3]string{claim.Predicate, from, to}] = id
		claims[[3]string{claim.Predicate, to, from}] = id
		if claim.Predicate == "related" {
			reader.SetEntityFacts(from, fact)
			reader.SetEntityFacts(to, fact)
		} else {
			reader.schemaBySubject[from] = append(reader.schemaBySubject[from], fact)
		}
	}
	for from, edges := range adj.NeighborsByEntity {
		for _, edge := range edges {
			reader.SetNeighbors(from, domain.EntityNeighborEdge{
				EdgeID: from + ">" + edge.ToEntity, NeighborEntityID: edge.ToEntity,
				Predicate: edge.Predicate, OriginSpacePath: path,
				ClaimID: claims[[3]string{edge.Predicate, from, edge.ToEntity}],
			})
		}
	}
	return reader, adj
}

func twoPhaseCatalog(adjacency domain.AdjacencyIndex, owner string) domain.CatalogState {
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), twoPhaseViewer: scPublicSpace(twoPhaseViewer), owner: scPublicSpace(owner),
	})
	cat.Generation = 1
	for id := range adjacency.EntityClaims {
		meta := scEntity(owner, id, domain.VisibilityPublic)
		switch {
		case strings.HasPrefix(id, "type:"):
			meta.ObjectKind = domain.ObjectKindType
		case id == "process:registration":
			meta.ObjectKind = domain.ObjectKindProcessDefinition
		}
		cat.EntityRegistry[id] = meta
	}
	return cat
}

func twoPhaseRequest(roots ...string) domain.ScopeRequest {
	return domain.ScopeRequest{
		Mode: domain.ScopeModeRoots, ViewerSpacePath: twoPhaseViewer, RootEntityIDs: roots,
		Budget: domain.EvalBudget{MaxHops: scHops(2), MaxSchemaRowsRead: 32},
	}
}

func twoPhaseCollect(
	t *testing.T, reader domain.BoundedGraphReader, cat domain.CatalogState, caller protocol.CallerPrincipal, req domain.ScopeRequest,
) domain.CollectedScope {
	t.Helper()
	scope, err := domain.CollectEvalScope(reader, cat, caller, req)
	if err != nil {
		t.Fatalf("CollectEvalScope: %v", err)
	}
	return scope
}

func twoPhaseEvaluate(t *testing.T, scope domain.CollectedScope) domain.UnionEvalResult {
	t.Helper()
	result, err := domain.EvaluateCollectedScope(scope, nil)
	if err != nil {
		t.Fatalf("EvaluateCollectedScope: %v", err)
	}
	return result
}

func twoPhaseWire(t *testing.T, value any, decoded any) []byte {
	t.Helper()
	wire, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wire, decoded); err != nil {
		t.Fatal(err)
	}
	return wire
}

func twoPhaseAssertComplete(t *testing.T, scope domain.CollectedScope, want ...string) {
	t.Helper()
	if scope.Usage.Truncated || !scope.Manifest.Complete || scope.Manifest.CoverageStatus != domain.ScopeCoverageComplete {
		t.Errorf("scope should be complete, usage=%+v coverage=%s", scope.Usage, scope.Manifest.CoverageStatus)
	}
	if len(scope.SelectedEntities) != len(want) || !slices.Equal(scope.SelectedEntities, want) {
		t.Errorf("selected %d entities with roots %v, want exactly %v", len(scope.SelectedEntities), scope.Request.RootEntityIDs, want)
	}
}

func twoPhaseAssertSupported(t *testing.T, result domain.UnionEvalResult, predicate string, args ...string) {
	t.Helper()
	if result.Status != domain.EvalComplete || !result.Publishable || result.Snapshot == nil {
		t.Fatalf("expected publishable evaluation, got %s, usage=%+v", result.Status, result.Usage)
	}
	if got := domain.QueryFactStatus(*result.Snapshot, predicate, args...).Status; got != domain.StatusSupported {
		t.Errorf("%s%v status = %s, want SUPPORTED", predicate, args, got)
	}
}

func twoPhasePersonLedger(siblings int) domain.SpaceLedger {
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
	gpAddClaim(ledger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
	gpAddClaim(ledger, "claim:process", "process_bind", twoPhaseTarget, "process:registration")
	for i := range siblings {
		gpAddClaim(ledger, fmt.Sprintf("claim:sibling-%05d", i), "instance_of", fmt.Sprintf("person:sibling-%05d", i), twoPhasePerson)
	}
	return ledger
}

func TestTwoPhaseScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"two_phase_scope_loads_types_without_bfs_fanout", twoPhaseLoadsTypes},
		{"business_edges_unaffected_by_schema_isolation", twoPhaseBusinessParity},
		{"schema_dep_budget_exceeded_marks_truncated_unpublishable", twoPhaseSchemaBudget},
		{"record_limited_schema_reader_loads_root_binding", twoPhaseRecordLimitedSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func twoPhaseLoadsTypes(t *testing.T) {
	t.Helper()
	caller := userPrincipal("user:viewer")
	req := twoPhaseRequest(twoPhaseTarget)
	smallReader, smallAdj := twoPhaseBuild(t, twoPhaseViewer, twoPhasePersonLedger(0))
	small := twoPhaseCollect(t, smallReader, twoPhaseCatalog(smallAdj, twoPhaseViewer), caller, req)
	reader, adj := twoPhaseBuild(t, twoPhaseViewer, twoPhasePersonLedger(10_000))
	large := twoPhaseCollect(t, reader, twoPhaseCatalog(adj, twoPhaseViewer), caller, req)
	result := twoPhaseEvaluate(t, large)

	twoPhaseAssertComplete(t, large, twoPhaseTarget)
	if large.Usage.SchemaRowsRead != 3 || large.Usage.RowsRead < large.Usage.SchemaRowsRead ||
		large.Usage.RowsRead != small.Usage.RowsRead || large.Usage.PayloadBytes != small.Usage.PayloadBytes ||
		len(reader.NeighborCalls) != len(smallReader.NeighborCalls) || len(reader.FactCalls) != len(smallReader.FactCalls) ||
		len(reader.schemaLimits) != len(smallReader.schemaLimits) || !slices.Equal(reader.schemaLookups, smallReader.schemaLookups) {
		t.Errorf("sibling count changed read costs or schema rows were miscounted: small=%+v large=%+v", small.Usage, large.Usage)
	}
	twoPhaseAssertBusinessReads(t, reader, twoPhaseTarget)
	for _, id := range reader.schemaLookups {
		if !slices.Contains([]string{twoPhaseTarget, twoPhasePerson, twoPhaseParent, "process:registration"}, id) {
			t.Errorf("schema reader touched unrelated entity %q", id)
			break
		}
	}
	twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, twoPhasePerson)
	twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
	twoPhaseAssertSupported(t, result, "process_bind", twoPhaseTarget, "process:registration")
}

func twoPhaseAssertBusinessReads(t *testing.T, reader *twoPhaseReader, allowed ...string) {
	t.Helper()
	for _, call := range reader.NeighborCalls {
		for _, id := range call.EntityIDs {
			if !slices.Contains(allowed, id) {
				t.Fatalf("business BFS read %q, allowed entities %v", id, allowed)
			}
		}
	}
	for _, call := range reader.FactCalls {
		for _, id := range call.EntityIDs {
			if !slices.Contains(allowed, id) {
				t.Fatalf("business fact read %q, allowed entities %v", id, allowed)
			}
		}
	}
	for _, id := range reader.withdrawalLookups {
		if !slices.Contains(allowed, id) {
			t.Fatalf("withdrawal history read %q, allowed entities %v", id, allowed)
		}
	}
	if len(reader.SpaceFactCalls) != 0 {
		t.Errorf("ROOTS queried space facts: %v", reader.SpaceFactCalls)
	}
}

func twoPhaseBusinessParity(t *testing.T) {
	t.Helper()
	const account, firm = "account:checking", "firm:acme"
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:ja", "related", twoPhaseTarget, account)
	gpAddClaim(ledger, "claim:af", "related", account, firm)
	reader, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	caller := userPrincipal("user:viewer")
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	oneHop := twoPhaseRequest(twoPhaseTarget)
	oneHop.Budget.MaxHops = scHops(1)
	one := twoPhaseCollect(t, reader, cat, caller, oneHop)
	twoPhaseAssertComplete(t, one, account, twoPhaseTarget)
	if len(one.Facts) != 1 || one.Facts[0].ClaimID != "claim:ja" {
		t.Fatalf("one hop facts = %v, want claim:ja only", one.Facts)
	}
	baseline := twoPhaseCollect(t, reader, cat, caller, twoPhaseRequest(twoPhaseTarget))
	twoPhaseAssertComplete(t, baseline, account, firm, twoPhaseTarget)
	if len(baseline.Facts) != 2 {
		t.Fatalf("two hop baseline facts = %v, want both business facts", baseline.Facts)
	}
	ordered := twoPhaseCollect(t, reader, cat, caller, twoPhaseRequest(account, twoPhaseTarget))
	retried := twoPhaseCollect(t, reader, cat, caller, twoPhaseRequest(twoPhaseTarget, account, twoPhaseTarget))
	var decoded domain.CollectedScope
	if !bytes.Equal(twoPhaseWire(t, ordered, &decoded), twoPhaseWire(t, retried, &decoded)) {
		t.Fatal("permuted and repeated roots changed the serialized scope")
	}

	gpAddClaim(ledger, "claim:type", "instance_of", firm, "type:organization")
	gpAddClaim(ledger, "claim:shared-type", "instance_of", "firm:unrelated", "type:organization")
	withSchemaReader, withSchemaAdj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	withSchema := twoPhaseCollect(t, withSchemaReader, twoPhaseCatalog(withSchemaAdj, twoPhaseViewer), caller, twoPhaseRequest(twoPhaseTarget))
	result := twoPhaseEvaluate(t, withSchema)

	twoPhaseAssertComplete(t, withSchema, account, firm, twoPhaseTarget)
	if withSchema.Usage.EdgesRead != baseline.Usage.EdgesRead {
		t.Errorf("business edges read changed from %d to %d", baseline.Usage.EdgesRead, withSchema.Usage.EdgesRead)
	}
	var businessFacts []string
	for _, fact := range withSchema.Facts {
		if fact.Predicate == "related" {
			businessFacts = append(businessFacts, memFactSignature(fact))
		}
	}
	if !slices.Equal(businessFacts, []string{memFactSignature(baseline.Facts[0]), memFactSignature(baseline.Facts[1])}) {
		t.Errorf("business facts changed after adding schema: %v", businessFacts)
	}
	twoPhaseAssertSupported(t, result, "related", twoPhaseTarget, account)
	twoPhaseAssertSupported(t, result, "related", account, firm)
	twoPhaseAssertBusinessReads(t, withSchemaReader, account, firm, twoPhaseTarget)

	twoPhaseAssertSupported(t, result, "instance_of", firm, "type:organization")
}

func twoPhaseRecordLimitedSchema(t *testing.T) {
	t.Helper()
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
	storage, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	var reader domain.BoundedGraphReader = &twoPhaseRecordReader{MemGraphReader: storage.MemGraphReader, schema: storage}
	if _, bounded := reader.(domain.BoundedSchemaDependencyReader); bounded || !domain.HasSchemaDependencyReader(reader) {
		t.Fatal("fixture must expose only the record-limited schema capability")
	}
	scope := twoPhaseCollect(t, reader, twoPhaseCatalog(adj, twoPhaseViewer), userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
	result := twoPhaseEvaluate(t, scope)

	if len(storage.schemaLimits) == 0 || scope.Usage.SchemaRowsRead != 1 {
		t.Errorf("expected one schema row via LoadSchemaDependencies, limits=%v usage=%+v", storage.schemaLimits, scope.Usage)
	}
	twoPhaseAssertComplete(t, scope, twoPhaseTarget)
	twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, twoPhasePerson)
}

func twoPhaseSchemaBudget(t *testing.T) {
	t.Helper()
	ledger := twoPhasePersonLedger(0)
	caller := userPrincipal("user:viewer")
	for _, name := range []string{"schema_record_limit", "total_row_limit"} {
		t.Run(name, func(t *testing.T) {
			reader, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
			cat := twoPhaseCatalog(adj, twoPhaseViewer)
			request := twoPhaseRequest(twoPhaseTarget)
			control := twoPhaseCollect(t, reader, cat, caller, request)
			reader.schemaLimits = nil
			reader.schemaRowsScanned = 0
			if name == "schema_record_limit" {
				request.Budget.MaxSchemaRowsRead = 1
			} else {
				request.Budget.MaxRowsScanned = control.Usage.RowsRead - control.Usage.SchemaRowsRead + 1
			}
			scope := twoPhaseCollect(t, reader, cat, caller, request)
			result := twoPhaseEvaluate(t, scope)
			var decoded domain.UnionEvalResult
			wire := twoPhaseWire(t, result, &decoded)

			twoPhaseAssertComplete(t, control, twoPhaseTarget)
			if control.Usage.SchemaRowsRead != 3 {
				t.Errorf("unrestricted control read %d schema rows, want 3", control.Usage.SchemaRowsRead)
			}
			if len(reader.schemaLimits) == 0 || scope.Usage.SchemaRowsRead != 1 || !scope.Usage.Truncated {
				t.Errorf("expected truncation after one schema row, limits=%v usage=%+v", reader.schemaLimits, scope.Usage)
			}
			if name == "schema_record_limit" && len(reader.schemaLimits) > 0 && reader.schemaLimits[0].MaxRecords != 1 {
				t.Errorf("schema reader got MaxRecords=%d, want 1", reader.schemaLimits[0].MaxRecords)
			}
			if name == "total_row_limit" && reader.schemaRowsScanned != 1 {
				t.Errorf("schema reader scanned %d rows across calls, want the one remaining row (limits=%v)", reader.schemaRowsScanned, reader.schemaLimits)
			}
			if decoded.Status != domain.EvalIncompleteBudgetExceeded || decoded.Publishable || decoded.Snapshot != nil ||
				decoded.Manifest.Complete || decoded.Manifest.CoverageStatus != domain.ScopeCoverageIncompleteBudgetExceeded ||
				!decoded.Usage.Truncated || decoded.Usage.SchemaRowsRead != 1 ||
				!bytes.Contains(wire, []byte(`"publishable":false`)) || !bytes.Contains(wire, []byte(`"schema_rows_read":1`)) ||
				bytes.Contains(wire, []byte(`"snapshot":`)) {
				t.Errorf("expected incomplete unpublishable result on the wire, got %s", wire)
			}
		})
	}
}

func TestTwoPhaseScope_Adversarial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"imported_type_has_no_reverse_fanout", twoPhaseImportedType},
		{"unreadable_and_unimported_parent_types_are_clipped", twoPhaseVisibility},
		{"write_side_excludes_schema_predicates", twoPhaseWriteIsolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func twoPhaseImportedType(t *testing.T) {
	t.Helper()
	const schemaSpace = "/schema"
	ledger := gpLedger(schemaSpace)
	gpAddClaim(ledger, "claim:sibling", "instance_of", "person:sibling", twoPhasePerson)
	gpAddClaim(ledger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
	reader, adj := twoPhaseBuild(t, schemaSpace, ledger)
	cat := twoPhaseCatalog(adj, schemaSpace)
	viewer := cat.Spaces[twoPhaseViewer]
	viewer.Imports = []domain.PackageImport{{SpacePath: schemaSpace, Mode: domain.ImportOntologyAndRules}}
	cat.Spaces[twoPhaseViewer] = viewer
	// A persisted pre-isolation index can still contain reverse schema edges.
	// Inject one independently of the builder so the read guard is exercised.
	reader.SetNeighbors(twoPhasePerson, domain.EntityNeighborEdge{
		EdgeID: "legacy-reverse", NeighborEntityID: "person:sibling", Predicate: "instance_of",
		OriginSpacePath: schemaSpace, ClaimID: "claim:sibling",
	})
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhasePerson))
	result := twoPhaseEvaluate(t, scope)

	twoPhaseAssertComplete(t, scope, twoPhasePerson)
	twoPhaseAssertBusinessReads(t, reader, twoPhasePerson)
	twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
}

func twoPhaseVisibility(t *testing.T) {
	t.Helper()
	const hiddenParent, unimportedParent = "type:vault_parent", "type:unimported_parent"
	const hiddenSpace, unimportedSpace = "/vault", "/unimported"
	ledger := twoPhasePersonLedger(0)
	gpAddClaim(ledger, "claim:vault", "subtype_of", twoPhasePerson, hiddenParent)
	gpAddClaim(ledger, "claim:unimported", "subtype_of", twoPhasePerson, unimportedParent)
	reader, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	vault := scPublicSpace(hiddenSpace)
	vault.VaultFence = true
	vault.UserGrants = map[string]domain.PermissionMask{"user:privileged": domain.PermRead}
	cat.Spaces[hiddenSpace] = vault
	cat.Spaces[unimportedSpace] = scPublicSpace(unimportedSpace)
	for id, owner := range map[string]string{hiddenParent: hiddenSpace, unimportedParent: unimportedSpace} {
		meta := cat.EntityRegistry[id]
		meta.OwnerSpacePath = owner
		cat.EntityRegistry[id] = meta
	}
	viewer := cat.Spaces[twoPhaseViewer]
	viewer.UserGrants["user:privileged"] = domain.PermRead
	viewer.Imports = []domain.PackageImport{{SpacePath: hiddenSpace, Mode: domain.ImportOntologyAndRules}}
	cat.Spaces[twoPhaseViewer] = viewer
	reader.SetSpaceOntology(hiddenSpace, 8, domain.NewOntologyLayer())
	reader.SetSpaceOntology(unimportedSpace, 9, domain.NewOntologyLayer())
	caller := userPrincipal("user:viewer")
	for id, want := range map[string]bool{hiddenParent: false, unimportedParent: true} {
		meta := cat.EntityRegistry[id]
		allowed, err := domain.CanCallerReadObject(cat, caller, twoPhaseViewer, meta.OwnerSpacePath, meta.Visibility)
		if err != nil || allowed != want {
			t.Fatalf("ACL fixture for %s returned %v, %v; want %v", id, allowed, err, want)
		}
	}
	req := twoPhaseRequest(twoPhaseTarget)
	privileged := twoPhaseCollect(t, reader, cat, userPrincipal("user:privileged"), req)
	clipped := twoPhaseCollect(t, reader, cat, caller, req)
	withImport := cat.Clone()
	viewer = withImport.Spaces[twoPhaseViewer]
	viewer.Imports = append(viewer.Imports, domain.PackageImport{SpacePath: unimportedSpace, Mode: domain.ImportOntologyAndRules})
	withImport.Spaces[twoPhaseViewer] = viewer
	imported := twoPhaseCollect(t, reader, withImport, caller, req)
	privilegedResult := twoPhaseEvaluate(t, privileged)
	clippedResult := twoPhaseEvaluate(t, clipped)
	importedResult := twoPhaseEvaluate(t, imported)
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, clipped, &decoded)

	twoPhaseAssertComplete(t, decoded, twoPhaseTarget)
	for _, hidden := range []string{hiddenParent, unimportedParent, hiddenSpace, unimportedSpace, "claim:vault", "claim:unimported"} {
		if bytes.Contains(wire, []byte(hidden)) {
			t.Errorf("clipped schema identifier %q leaked into scope JSON", hidden)
		}
	}
	twoPhaseAssertSupported(t, clippedResult, "subtype_of", twoPhasePerson, twoPhaseParent)
	twoPhaseAssertSupported(t, privilegedResult, "subtype_of", twoPhasePerson, hiddenParent)
	twoPhaseAssertSupported(t, importedResult, "subtype_of", twoPhasePerson, unimportedParent)
}

func twoPhaseWriteIsolation(t *testing.T) {
	t.Helper()
	ledger := twoPhasePersonLedger(0)
	gpAddClaim(ledger, "claim:business", "related", twoPhaseTarget, "account:checking")
	_, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	if adj.DegreeByEntity[twoPhaseTarget] == 0 || adj.DegreeByEntity["account:checking"] == 0 {
		t.Fatal("business control did not build bidirectional adjacency")
	}

	for _, id := range []string{twoPhaseTarget, "account:checking"} {
		if adj.DegreeByEntity[id] != 1 {
			t.Errorf("business endpoint %q has degree %d, want 1", id, adj.DegreeByEntity[id])
		}
	}
	for _, edges := range adj.NeighborsByEntity {
		for _, edge := range edges {
			if edge.Predicate != "related" {
				t.Errorf("schema predicate produced business adjacency: %+v", edge)
			}
		}
	}
	for _, id := range []string{twoPhasePerson, twoPhaseParent, "process:registration"} {
		if adj.DegreeByEntity[id] != 0 {
			t.Errorf("schema-only endpoint %q has business degree %d", id, adj.DegreeByEntity[id])
		}
	}
}

func twoPhaseSchemaLayer(path string) domain.OntologyLayer {
	layer := gpLayer()
	for _, predicate := range []string{"instance_of", "subtype_of", "process_bind"} {
		term := layer.Terms["related"]
		term.Name = predicate
		term.OriginSpace = path
		term.Visibility = domain.VisibilityPublic
		layer.Terms[predicate] = term
	}
	return layer
}

type twoPhaseRowCostReader struct {
	*MemGraphReader
	schemaBySubject   map[string][]domain.SignedFactRecord
	rowsPerBinding    int
	schemaLimits      []domain.ReadLimits
	schemaLookups     []string
	schemaRowsScanned int
}

func (r *twoPhaseRowCostReader) businessReader() *twoPhaseReader {
	return &twoPhaseReader{MemGraphReader: r.MemGraphReader, schemaBySubject: r.schemaBySubject}
}

func (r *twoPhaseRowCostReader) LookupBusinessFactLocators(entityIDs []string) []domain.FactLocator {
	return r.businessReader().LookupBusinessFactLocators(entityIDs)
}

func (r *twoPhaseRowCostReader) ReadBusinessEntityFactsBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.businessReader().ReadBusinessEntityFactsBounded(entityIDs, limits)
}

func (r *twoPhaseRowCostReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.businessReader().ReadBusinessSpaceFactsBounded(spacePath, caseID, limits)
}

func (r *twoPhaseRowCostReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.businessReader().ReadBusinessFactsByLocatorsBounded(locators, caseID, limits)
}

func (r *twoPhaseRowCostReader) ReadTwoPhaseWithdrawnEntityFactsBounded(
	entityIDs, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.businessReader().ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligibleEntityIDs, limits)
}

func (r *twoPhaseRowCostReader) ReadTwoPhaseWithdrawnSpaceFactsBounded(
	spacePath string, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.businessReader().ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath, eligibleEntityIDs, limits)
}

// twoPhaseNoBusinessReader is schema-capable but lacks the business-only
// two-phase read contract, used to assert explicit fail-closed compatibility.
type twoPhaseNoBusinessReader struct {
	*MemGraphReader
	schema *twoPhaseReader
}

func (r *twoPhaseNoBusinessReader) LoadSchemaDependenciesBounded(
	ids []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.LoadSchemaDependenciesBounded(ids, limits)
}

func (r *twoPhaseNoBusinessReader) ReadTwoPhaseWithdrawnEntityFactsBounded(
	entityIDs, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligibleEntityIDs, limits)
}

func (r *twoPhaseNoBusinessReader) ReadTwoPhaseWithdrawnSpaceFactsBounded(
	spacePath string, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.schema.ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath, eligibleEntityIDs, limits)
}

// twoPhaseFilteredOnlyReader exposes only the frozen BoundedGraphReader,
// bounded schema, business, and filtered two-phase history contracts. The
// named field deliberately keeps legacy history and mixed budgeted methods out
// of its method set.
type twoPhaseFilteredOnlyReader struct {
	inner *twoPhaseReader
}

func (r *twoPhaseFilteredOnlyReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	return r.inner.ReadSpaceEpochAndOntology(spacePath, caseID)
}

func (r *twoPhaseFilteredOnlyReader) BatchReadEntityNeighbors(
	entityIDs []string, maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	return r.inner.BatchReadEntityNeighbors(entityIDs, maxEdges)
}

func (r *twoPhaseFilteredOnlyReader) BatchReadEntityFacts(
	entityIDs []string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.BatchReadEntityFacts(entityIDs, maxFacts)
}

func (r *twoPhaseFilteredOnlyReader) ReadSpaceFacts(
	spacePath, caseID string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.ReadSpaceFacts(spacePath, caseID, maxFacts)
}

func (r *twoPhaseFilteredOnlyReader) LoadSchemaDependenciesBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.LoadSchemaDependenciesBounded(entityIDs, limits)
}

func (r *twoPhaseFilteredOnlyReader) LookupBusinessFactLocators(
	entityIDs []string,
) []domain.FactLocator {
	return r.inner.LookupBusinessFactLocators(entityIDs)
}

func (r *twoPhaseFilteredOnlyReader) ReadBusinessEntityFactsBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessEntityFactsBounded(entityIDs, limits)
}

func (r *twoPhaseFilteredOnlyReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessSpaceFactsBounded(spacePath, caseID, limits)
}

func (r *twoPhaseFilteredOnlyReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessFactsByLocatorsBounded(locators, caseID, limits)
}

func (r *twoPhaseFilteredOnlyReader) ReadTwoPhaseWithdrawnEntityFactsBounded(
	entityIDs, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligibleEntityIDs, limits)
}

func (r *twoPhaseFilteredOnlyReader) ReadTwoPhaseWithdrawnSpaceFactsBounded(
	spacePath string, eligibleEntityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath, eligibleEntityIDs, limits)
}

// twoPhaseLegacyHistoryReader exposes the legacy WithdrawalHistoryReader
// alongside the two-phase business/schema contracts but omits the filtered
// history routes, so two-phase collection must fail closed instead of reading
// mixed history.
type twoPhaseLegacyHistoryReader struct {
	inner *twoPhaseReader
}

func (r *twoPhaseLegacyHistoryReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	return r.inner.ReadSpaceEpochAndOntology(spacePath, caseID)
}

func (r *twoPhaseLegacyHistoryReader) BatchReadEntityNeighbors(
	entityIDs []string, maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	return r.inner.BatchReadEntityNeighbors(entityIDs, maxEdges)
}

func (r *twoPhaseLegacyHistoryReader) BatchReadEntityFacts(
	entityIDs []string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.BatchReadEntityFacts(entityIDs, maxFacts)
}

func (r *twoPhaseLegacyHistoryReader) ReadSpaceFacts(
	spacePath, caseID string, maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	return r.inner.ReadSpaceFacts(spacePath, caseID, maxFacts)
}

func (r *twoPhaseLegacyHistoryReader) LoadSchemaDependenciesBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.LoadSchemaDependenciesBounded(entityIDs, limits)
}

func (r *twoPhaseLegacyHistoryReader) LookupBusinessFactLocators(
	entityIDs []string,
) []domain.FactLocator {
	return r.inner.LookupBusinessFactLocators(entityIDs)
}

func (r *twoPhaseLegacyHistoryReader) ReadBusinessEntityFactsBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessEntityFactsBounded(entityIDs, limits)
}

func (r *twoPhaseLegacyHistoryReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessSpaceFactsBounded(spacePath, caseID, limits)
}

func (r *twoPhaseLegacyHistoryReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator, caseID string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.inner.ReadBusinessFactsByLocatorsBounded(locators, caseID, limits)
}

func (r *twoPhaseLegacyHistoryReader) ReadWithdrawnEntityFacts(
	entityIDs []string,
) ([]domain.SignedFactRecord, error) {
	return r.inner.ReadWithdrawnEntityFacts(entityIDs)
}

func (r *twoPhaseLegacyHistoryReader) ReadWithdrawnSpaceFacts(
	spacePath string,
) ([]domain.SignedFactRecord, error) {
	return r.inner.ReadWithdrawnSpaceFacts(spacePath)
}

func (r *twoPhaseRowCostReader) LoadSchemaDependenciesBounded(
	entityIDs []string, limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.schemaLimits = append(r.schemaLimits, limits)
	r.schemaLookups = append(r.schemaLookups, entityIDs...)
	cost := r.rowsPerBinding
	if cost <= 0 {
		cost = 2
	}
	var facts []domain.SignedFactRecord
	rows := 0
	payload := 0
	pending := slices.Clone(entityIDs)
	seen := map[string]bool{}
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		for _, fact := range r.schemaBySubject[id] {
			if len(facts) >= limits.MaxRecords || len(facts) >= limits.MaxRows {
				return facts, rows, payload, true, nil
			}
			size := memJSONSize(fact)
			if payload+size > limits.MaxPayloadBytes {
				return facts, rows, payload, true, nil
			}
			for step := 0; step < cost; step++ {
				if rows+1 > limits.MaxRows {
					return facts, rows, payload, true, nil
				}
				rows++
				r.schemaRowsScanned++
			}
			facts = append(facts, fact)
			payload += size
			if fact.Predicate != "process_bind" && len(fact.Args) > 1 {
				pending = append(pending, fact.Args[1])
			}
		}
	}
	return facts, rows, payload, false, nil
}

func twoPhaseFootprintCatalog(t *testing.T, withBindings bool) domain.CatalogState {
	t.Helper()
	_, adj := twoPhaseBuild(t, twoPhaseViewer, twoPhasePersonLedger(0))
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	for i := 1; i <= 5; i++ {
		pkg := fmt.Sprintf("/pkg%d", i)
		cat.Spaces[pkg] = scPublicSpace(pkg)
		ledger := gpLedger(pkg)
		if withBindings {
			gpAddClaim(ledger, fmt.Sprintf("claim:sibling-%d", i), "instance_of",
				fmt.Sprintf("person:sibling-%d", i), twoPhasePerson)
		}
		cat = domain.SyncCatalogFootprint(cat, gpState(t, pkg, twoPhaseSchemaLayer(pkg), ledger))
	}
	if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
		meta.OwnerSpacePath = twoPhaseViewer
		cat.EntityRegistry[twoPhasePerson] = meta
	}
	return cat
}

func twoPhaseCollectTraced(
	t *testing.T, cat domain.CatalogState, roots ...string,
) (domain.CollectedScope, []string, *twoPhaseReader) {
	t.Helper()
	reader, _ := twoPhaseBuild(t, twoPhaseViewer, twoPhasePersonLedger(0))
	var epochs []string
	reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(roots...))
	return scope, epochs, reader
}

func twoPhaseDirectoryCollectTraced(
	t *testing.T, cat domain.CatalogState,
) (domain.CollectedScope, []string, *twoPhaseReader) {
	t.Helper()
	reader, _ := twoPhaseBuild(t, twoPhaseViewer, twoPhasePersonLedger(0))
	reader.SetSpaceFacts(twoPhaseViewer, scFact("has_scalar",
		[]string{twoPhasePerson, "Person"}, []int{0},
		[]string{twoPhaseViewer + "#obs-scalar"}, twoPhaseViewer, "claim:local-scalar"))
	var epochs []string
	reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
	req := twoPhaseRequest()
	req.Mode = domain.ScopeModeDirectory
	req.RootEntityIDs = nil
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
	return scope, epochs, reader
}

func TestTwoPhaseScope_QC001_ReverseCatalogIsolation(t *testing.T) {
	t.Parallel()
	zeroCat := twoPhaseFootprintCatalog(t, false)
	fiveCat := twoPhaseFootprintCatalog(t, true)
	if len(zeroCat.EntityFactIndex[twoPhasePerson]) != 0 || len(fiveCat.EntityFactIndex[twoPhasePerson]) != 5 {
		t.Fatalf("reverse catalog fixture locators: zero=%d five=%d, want 0 and 5",
			len(zeroCat.EntityFactIndex[twoPhasePerson]), len(fiveCat.EntityFactIndex[twoPhasePerson]))
	}
	for _, roots := range [][]string{{twoPhaseTarget}, {twoPhaseTarget, twoPhasePerson}} {
		zero, zeroEpochs, zeroReader := twoPhaseCollectTraced(t, zeroCat, roots...)
		five, fiveEpochs, fiveReader := twoPhaseCollectTraced(t, fiveCat, roots...)
		want := slices.Clone(roots)
		slices.Sort(want)
		twoPhaseAssertComplete(t, zero, want...)
		twoPhaseAssertComplete(t, five, want...)
		if zero.Usage.RowsRead != five.Usage.RowsRead ||
			zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
			zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
			t.Errorf("roots %v: unrelated bindings changed usage zero=%+v five=%+v", roots, zero.Usage, five.Usage)
		}
		if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
			t.Errorf("roots %v: space epochs differ zero=%v five=%v", roots, zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
		}
		if !slices.Equal(zeroEpochs, fiveEpochs) || !slices.Equal(zeroReader.schemaLookups, fiveReader.schemaLookups) {
			t.Errorf("roots %v: reads differ epochs zero=%v five=%v lookups zero=%v five=%v",
				roots, zeroEpochs, fiveEpochs, zeroReader.schemaLookups, fiveReader.schemaLookups)
		}
		for path := range five.Manifest.SpaceEpochs {
			if strings.HasPrefix(path, "/pkg") {
				t.Errorf("roots %v: unrelated space %q entered manifest epochs", roots, path)
			}
		}
		for _, path := range fiveEpochs {
			if strings.HasPrefix(path, "/pkg") {
				t.Errorf("roots %v: unrelated space %q was read for epoch", roots, path)
			}
		}
		for _, id := range fiveReader.schemaLookups {
			if strings.HasPrefix(id, "person:sibling-") {
				t.Errorf("roots %v: schema loader looked up unrelated %q", roots, id)
			}
		}
		for path := range fiveReader.OntologyCalls {
			if strings.HasPrefix(path, "/pkg") {
				t.Errorf("roots %v: ontology read of unrelated space %q", roots, path)
			}
		}
		result := twoPhaseEvaluate(t, five)
		twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, twoPhasePerson)
		twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
		twoPhaseAssertSupported(t, result, "process_bind", twoPhaseTarget, "process:registration")
	}
}

func TestTwoPhaseScope_QC002_SchemaScanCap(t *testing.T) {
	t.Parallel()
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
	storage, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	reader := &twoPhaseRowCostReader{
		MemGraphReader:  storage.MemGraphReader,
		schemaBySubject: storage.schemaBySubject,
		rowsPerBinding:  2,
	}
	req := twoPhaseRequest(twoPhaseTarget)
	req.Budget.MaxSchemaRowsRead = 1
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
	result := twoPhaseEvaluate(t, scope)
	if len(reader.schemaLimits) == 0 || reader.schemaLimits[0].MaxRows != 1 || reader.schemaLimits[0].MaxRecords != 1 {
		t.Fatalf("schema reader limits = %+v, want MaxRows=1 MaxRecords=1", reader.schemaLimits)
	}
	if reader.schemaRowsScanned > 1 {
		t.Errorf("adapter scanned %d schema rows, want <=1", reader.schemaRowsScanned)
	}
	if len(scope.Facts) != 0 || scope.Usage.SchemaRowsRead != 1 || !scope.Usage.Truncated ||
		scope.Usage.TruncationReason != "max_schema_rows_read" ||
		scope.Manifest.Complete || scope.Manifest.TruncatedBy != "max_schema_rows_read" {
		t.Errorf("expected schema row cap truncation, facts=%v usage=%+v manifest=%+v",
			scope.Facts, scope.Usage, scope.Manifest)
	}
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable || result.Snapshot != nil {
		t.Errorf("result status=%s publishable=%v snapshot=%v", result.Status, result.Publishable, result.Snapshot)
	}
}

func TestTwoPhaseScope_QC003_SharedFactCap(t *testing.T) {
	t.Parallel()
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:business", "related", twoPhaseTarget, "account:checking")
	gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
	gpAddClaim(ledger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
	storage, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	storage.EntityFacts["account:checking"] = nil
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	req := twoPhaseRequest(twoPhaseTarget)
	req.Budget.MaxFactsRead = 2
	scope := twoPhaseCollect(t, storage, cat, userPrincipal("user:viewer"), req)
	result := twoPhaseEvaluate(t, scope)
	if len(storage.schemaLimits) == 0 || storage.schemaLimits[0].MaxRecords != 1 {
		t.Fatalf("schema reader limits = %+v, want MaxRecords=1", storage.schemaLimits)
	}
	if len(scope.Facts) > 2 {
		t.Errorf("scope retained %d facts, want <=2", len(scope.Facts))
	}
	for _, fact := range scope.Facts {
		if fact.Predicate == "subtype_of" {
			t.Errorf("excess schema fact retained under shared fact cap: %+v", fact)
		}
	}
	if !scope.Usage.Truncated || scope.Manifest.Complete || scope.Manifest.TruncatedBy != "max_facts_read" {
		t.Errorf("expected max_facts_read truncation, usage=%+v manifest=%+v", scope.Usage, scope.Manifest)
	}
	if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable || result.Snapshot != nil {
		t.Errorf("result status=%s publishable=%v snapshot=%v", result.Status, result.Publishable, result.Snapshot)
	}
}

func TestTwoPhaseScope_QC004_SchemaPayloadLimit(t *testing.T) {
	t.Parallel()
	t.Run("bounded_reader_reports_payload_limit", func(t *testing.T) {
		t.Parallel()
		ledger := gpLedger(twoPhaseViewer)
		gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
		storage, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
		cat := twoPhaseCatalog(adj, twoPhaseViewer)
		caller := userPrincipal("user:viewer")
		controlReq := twoPhaseRequest(twoPhaseTarget)
		controlReq.Budget.MaxSchemaRowsRead = 0
		control := twoPhaseCollect(t, storage, cat, caller, controlReq)
		if control.Usage.SchemaRowsRead != 0 {
			t.Fatalf("control read %d schema rows, want 0", control.Usage.SchemaRowsRead)
		}
		reader, _ := twoPhaseBuild(t, twoPhaseViewer, ledger)
		req := twoPhaseRequest(twoPhaseTarget)
		req.Budget.MaxPayloadBytes = control.Usage.PayloadBytes + 1
		scope := twoPhaseCollect(t, reader, cat, caller, req)
		result := twoPhaseEvaluate(t, scope)
		if len(reader.schemaLimits) == 0 || reader.schemaLimits[len(reader.schemaLimits)-1].MaxPayloadBytes != 1 {
			t.Errorf("schema reader limits = %+v, want MaxPayloadBytes=1", reader.schemaLimits)
		}
		if len(scope.Facts) != 0 || !scope.Usage.Truncated || scope.Usage.TruncationReason != "max_payload_bytes" ||
			scope.Manifest.Complete || scope.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Errorf("expected bounded payload truncation, facts=%v usage=%+v manifest=%+v",
				scope.Facts, scope.Usage, scope.Manifest)
		}
		if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable || result.Snapshot != nil {
			t.Errorf("result status=%s publishable=%v snapshot=%v", result.Status, result.Publishable, result.Snapshot)
		}
	})
	t.Run("record_only_reader_rejects_oversized_page", func(t *testing.T) {
		t.Parallel()
		ledger := gpLedger(twoPhaseViewer)
		gpAddClaim(ledger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
		storage, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
		cat := twoPhaseCatalog(adj, twoPhaseViewer)
		caller := userPrincipal("user:viewer")
		controlReq := twoPhaseRequest(twoPhaseTarget)
		controlReq.Budget.MaxSchemaRowsRead = 0
		control := twoPhaseCollect(t, storage, cat, caller, controlReq)
		fact := storage.schemaBySubject[twoPhaseTarget][0]
		fact.NamespacedRoots = []string{twoPhaseViewer + "#" + strings.Repeat("x", 4096)}
		storage.schemaBySubject[twoPhaseTarget][0] = fact
		reader := &twoPhaseRecordReader{MemGraphReader: storage.MemGraphReader, schema: storage}
		req := twoPhaseRequest(twoPhaseTarget)
		req.Budget.MaxPayloadBytes = control.Usage.PayloadBytes + 2000
		scope := twoPhaseCollect(t, reader, cat, caller, req)
		result := twoPhaseEvaluate(t, scope)
		if len(scope.Facts) != 0 || !scope.Usage.Truncated || scope.Usage.TruncationReason != "max_payload_bytes" ||
			scope.Manifest.Complete || scope.Manifest.TruncatedBy != "max_payload_bytes" {
			t.Errorf("expected legacy payload rejection, facts=%v usage=%+v manifest=%+v",
				scope.Facts, scope.Usage, scope.Manifest)
		}
		if result.Status != domain.EvalIncompleteBudgetExceeded || result.Publishable || result.Snapshot != nil {
			t.Errorf("result status=%s publishable=%v snapshot=%v", result.Status, result.Publishable, result.Snapshot)
		}
	})
}

func TestTwoPhaseScope_QC005_Phase1SchemaBypass(t *testing.T) {
	t.Parallel()
	t.Run("directory_does_not_seed_or_walk_schema_rows", func(t *testing.T) {
		t.Parallel()
		const bizRoot, foreignType, behind = "biz:root", "type:foreign", "firm:behind"
		for _, recordOnly := range []bool{false, true} {
			cat := scCatalogWithEntities(map[string]domain.SpaceNode{
				"/": scPublicSpace("/"), twoPhaseViewer: scPublicSpace(twoPhaseViewer), "/foreign": scPublicSpace("/foreign"),
			})
			cat.Generation = 1
			cat.EntityRegistry[bizRoot] = scEntity(twoPhaseViewer, bizRoot, domain.VisibilityPublic)
			foreignMeta := scEntity("/foreign", foreignType, domain.VisibilityPublic)
			foreignMeta.ObjectKind = domain.ObjectKindType
			cat.EntityRegistry[foreignType] = foreignMeta
			cat.EntityRegistry[behind] = scEntity(twoPhaseViewer, behind, domain.VisibilityPublic)
			cat.EntityFootprints[bizRoot] = []domain.FootprintEntry{{SpacePath: twoPhaseViewer, LinkKind: domain.FootprintNative}}
			cat.EntityFootprints[foreignType] = []domain.FootprintEntry{{SpacePath: "/foreign", LinkKind: domain.FootprintNative}}
			cat.EntityFootprints[behind] = []domain.FootprintEntry{{SpacePath: twoPhaseViewer, LinkKind: domain.FootprintNative}}
			storage := NewMemGraphReader()
			storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
			storage.SetSpaceOntology("/foreign", 8, domain.NewOntologyLayer())
			ordinary := scFact("has_scalar", []string{bizRoot, "label"}, []int{0}, []string{twoPhaseViewer + "#obs"}, twoPhaseViewer, "claim:ordinary")
			binding := scFact("instance_of", []string{bizRoot, foreignType}, []int{0, 1}, []string{twoPhaseViewer + "#obs"}, twoPhaseViewer, "claim:foreign-binding")
			storage.SetSpaceFacts(twoPhaseViewer, ordinary, binding)
			storage.SetEntityFacts(bizRoot, ordinary, binding)
			storage.SetNeighbors(foreignType, domain.EntityNeighborEdge{
				EdgeID: foreignType + ">" + behind, NeighborEntityID: behind, Predicate: "related",
				OriginSpacePath: twoPhaseViewer, ClaimID: "claim:behind",
			})
			schema := &twoPhaseReader{MemGraphReader: storage, schemaBySubject: map[string][]domain.SignedFactRecord{bizRoot: {binding}}}
			var reader domain.BoundedGraphReader = schema
			if recordOnly {
				reader = &twoPhaseRecordReader{MemGraphReader: storage, schema: schema}
			}
			var epochs []string
			storage.OnEpochRead = func(path string) { epochs = append(epochs, path) }
			req := domain.ScopeRequest{
				Mode: domain.ScopeModeDirectory, ViewerSpacePath: twoPhaseViewer,
				Budget: domain.EvalBudget{MaxHops: scHops(2), MaxSchemaRowsRead: 32},
			}
			scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
			twoPhaseAssertComplete(t, scope, bizRoot)
			if len(scope.Facts) != 1 || scope.Facts[0].Predicate != "has_scalar" || scope.Facts[0].ClaimID != "claim:ordinary" {
				t.Errorf("recordOnly=%v facts=%v, want only ordinary directory fact", recordOnly, scope.Facts)
			}
			for _, call := range storage.NeighborCalls {
				if slices.Contains(call.EntityIDs, foreignType) {
					t.Errorf("recordOnly=%v business BFS read foreign schema target: %+v", recordOnly, call)
				}
			}
			for _, path := range epochs {
				if path == "/foreign" {
					t.Errorf("recordOnly=%v read foreign space epoch", recordOnly)
				}
			}
			if _, ok := scope.Manifest.SpaceEpochs["/foreign"]; ok {
				t.Errorf("recordOnly=%v manifest includes foreign space epoch", recordOnly)
			}
			if storage.OntologyCalls["/foreign"] != 0 {
				t.Errorf("recordOnly=%v read foreign ontology", recordOnly)
			}
			var decoded domain.CollectedScope
			wire := twoPhaseWire(t, scope, &decoded)
			for _, leaked := range []string{foreignType, "claim:foreign-binding", behind} {
				if bytes.Contains(wire, []byte(leaked)) {
					t.Errorf("recordOnly=%v leaked %q into scope wire", recordOnly, leaked)
				}
			}
		}
	})
	t.Run("roots_import_keeps_schema_rows_out_of_phase1", func(t *testing.T) {
		t.Parallel()
		const schemaSpace, unimported, localType, parentType = "/schema", "/unimported", "type:local_type", "type:unimported_parent"
		const importedAccount = "account:imported"
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), twoPhaseViewer: scPublicSpace(twoPhaseViewer),
			schemaSpace: scPublicSpace(schemaSpace), unimported: scPublicSpace(unimported),
		})
		cat.Generation = 1
		cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		localMeta := scEntity(twoPhaseViewer, localType, domain.VisibilityPublic)
		localMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[localType] = localMeta
		parentMeta := scEntity(unimported, parentType, domain.VisibilityPublic)
		parentMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[parentType] = parentMeta
		cat.EntityRegistry[importedAccount] = scEntity(schemaSpace, importedAccount, domain.VisibilityPublic)
		for id, owner := range map[string]string{
			twoPhaseTarget: twoPhaseViewer, localType: twoPhaseViewer, parentType: unimported, importedAccount: schemaSpace,
		} {
			cat.EntityFootprints[id] = []domain.FootprintEntry{{SpacePath: owner, LinkKind: domain.FootprintNative}}
		}
		viewer := cat.Spaces[twoPhaseViewer]
		viewer.Imports = []domain.PackageImport{{SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts}}
		cat.Spaces[twoPhaseViewer] = viewer
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
		storage.SetSpaceOntology(unimported, 9, domain.NewOntologyLayer())
		ordinary := scFact("related", []string{twoPhaseTarget, importedAccount}, []int{0, 1}, []string{schemaSpace + "#obs-ordinary"}, schemaSpace, "claim:imported-ordinary")
		subtype := scFact("subtype_of", []string{localType, parentType}, []int{0, 1}, []string{schemaSpace + "#obs-subtype"}, schemaSpace, "claim:imported-subtype")
		storage.SetSpaceFacts(schemaSpace, ordinary, subtype)
		authorized := scFact("instance_of", []string{twoPhaseTarget, localType}, []int{0, 1}, []string{twoPhaseViewer + "#obs-schema"}, twoPhaseViewer, "claim:local-schema")
		schema := &twoPhaseReader{MemGraphReader: storage, schemaBySubject: map[string][]domain.SignedFactRecord{twoPhaseTarget: {authorized}}}
		var epochs []string
		storage.OnEpochRead = func(path string) { epochs = append(epochs, path) }
		scope := twoPhaseCollect(t, schema, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, twoPhaseTarget)
		if len(scope.Facts) != 2 {
			t.Errorf("facts=%v, want imported ordinary and authorized schema facts", scope.Facts)
		}
		for _, fact := range scope.Facts {
			if fact.Predicate == "subtype_of" || fact.ClaimID == "claim:imported-subtype" {
				t.Errorf("imported subtype schema row bypassed phase 2: %+v", fact)
			}
		}
		for _, path := range epochs {
			if path == unimported {
				t.Errorf("read unimported parent space epoch %q", path)
			}
		}
		if _, ok := scope.Manifest.SpaceEpochs[unimported]; ok {
			t.Errorf("manifest included unimported parent space epoch")
		}
		var decoded domain.CollectedScope
		wire := twoPhaseWire(t, scope, &decoded)
		for _, leaked := range []string{parentType, "claim:imported-subtype", unimported} {
			if bytes.Contains(wire, []byte(leaked)) {
				t.Errorf("leaked %q into scope wire", leaked)
			}
		}
		twoPhaseAssertSupported(t, result, "related", twoPhaseTarget, importedAccount)
		twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, localType)
	})
}

func TestTwoPhaseScope_QC006_SchemaEpochOrder(t *testing.T) {
	t.Parallel()
	const parentType = "type:parent"
	newFixture := func(t *testing.T) (*twoPhaseReader, domain.CatalogState) {
		t.Helper()
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/": scPublicSpace("/"), twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		})
		cat.Generation = 1
		cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
		personMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[twoPhasePerson] = personMeta
		parentMeta := scEntity("/", parentType, domain.VisibilityPublic)
		parentMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[parentType] = parentMeta
		cat.EntityFootprints[twoPhaseTarget] = []domain.FootprintEntry{{SpacePath: twoPhaseViewer, LinkKind: domain.FootprintNative}}
		cat.EntityFootprints[twoPhasePerson] = []domain.FootprintEntry{{SpacePath: twoPhaseViewer, LinkKind: domain.FootprintNative}}
		cat.EntityFootprints[parentType] = []domain.FootprintEntry{{SpacePath: "/", LinkKind: domain.FootprintNative}}
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.SetSpaceOntology("/", 7, twoPhaseSchemaLayer("/"))
		instanceFact := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
			[]string{twoPhaseViewer + "#obs"}, twoPhaseViewer, "claim:target")
		oldParent := scFact("subtype_of", []string{twoPhasePerson, parentType}, []int{0, 1},
			[]string{"/#obs-old"}, "/", "claim:parent-old")
		reader := &twoPhaseReader{
			MemGraphReader: storage,
			schemaBySubject: map[string][]domain.SignedFactRecord{
				twoPhaseTarget: {instanceFact},
				twoPhasePerson: {oldParent},
			},
		}
		return reader, cat
	}
	newParent := scFact("subtype_of", []string{twoPhasePerson, parentType}, []int{0, 1},
		[]string{"/#obs-new"}, "/", "claim:parent-new")
	concurrent := func(reader *twoPhaseReader) *int {
		count := 0
		reader.OnEpochRead = func(path string) {
			if path != "/" {
				return
			}
			count++
			reader.SetSpaceOntology("/", 8, twoPhaseSchemaLayer("/"))
			reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{newParent}
		}
		return &count
	}

	controlReader, controlCat := newFixture(t)
	controlReq := twoPhaseRequest(twoPhaseTarget)
	controlReq.Budget.MaxSchemaRowsRead = 0
	control := twoPhaseCollect(t, controlReader, controlCat, userPrincipal("user:viewer"), controlReq)

	generousReader, generousCat := newFixture(t)
	parentEpochs := concurrent(generousReader)
	generous := twoPhaseCollect(t, generousReader, generousCat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
	generousResult := twoPhaseEvaluate(t, generous)
	twoPhaseAssertComplete(t, generous, twoPhaseTarget)
	if generous.Manifest.SpaceEpochs["/"] != 8 || *parentEpochs != 1 {
		t.Errorf("epoch=%d samples=%d, want epoch 8 sampled once", generous.Manifest.SpaceEpochs["/"], *parentEpochs)
	}
	if generous.Usage.SchemaRowsRead != 4 || generous.Usage.RowsRead != control.Usage.RowsRead+5 {
		t.Errorf("schema=%d total=%d, want schema 4 total %d", generous.Usage.SchemaRowsRead, generous.Usage.RowsRead, control.Usage.RowsRead+5)
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, generous, &decoded)
	if bytes.Contains(wire, []byte("claim:parent-old")) {
		t.Error("stale parent claim paired with new manifest epoch")
	}
	if !bytes.Contains(wire, []byte("claim:parent-new")) {
		t.Error("new parent claim missing from complete scope")
	}
	twoPhaseAssertSupported(t, generousResult, "subtype_of", twoPhasePerson, parentType)

	tightSchemaReader, tightSchemaCat := newFixture(t)
	concurrent(tightSchemaReader)
	tightSchemaReq := twoPhaseRequest(twoPhaseTarget)
	tightSchemaReq.Budget.MaxSchemaRowsRead = 3
	tightSchema := twoPhaseCollect(t, tightSchemaReader, tightSchemaCat, userPrincipal("user:viewer"), tightSchemaReq)
	tightSchemaResult := twoPhaseEvaluate(t, tightSchema)
	if !tightSchema.Usage.Truncated || tightSchema.Manifest.Complete || tightSchema.Manifest.TruncatedBy != "max_schema_rows_read" {
		t.Errorf("tight schema cap: usage=%+v manifest=%+v", tightSchema.Usage, tightSchema.Manifest)
	}
	if tightSchemaResult.Status != domain.EvalIncompleteBudgetExceeded || tightSchemaResult.Publishable || tightSchemaResult.Snapshot != nil {
		t.Errorf("tight schema result status=%s publishable=%v snapshot=%v",
			tightSchemaResult.Status, tightSchemaResult.Publishable, tightSchemaResult.Snapshot)
	}
	if tightSchema.Usage.SchemaRowsRead > 3 {
		t.Errorf("tight schema cap read %d rows, want <=3", tightSchema.Usage.SchemaRowsRead)
	}

	tightRowsReader, tightRowsCat := newFixture(t)
	concurrent(tightRowsReader)
	tightRowsReq := twoPhaseRequest(twoPhaseTarget)
	tightRowsReq.Budget.MaxRowsScanned = control.Usage.RowsRead + 4
	tightRows := twoPhaseCollect(t, tightRowsReader, tightRowsCat, userPrincipal("user:viewer"), tightRowsReq)
	tightRowsResult := twoPhaseEvaluate(t, tightRows)
	if !tightRows.Usage.Truncated || tightRows.Manifest.Complete || tightRows.Manifest.TruncatedBy != "max_rows_scanned" {
		t.Errorf("tight rows cap: usage=%+v manifest=%+v", tightRows.Usage, tightRows.Manifest)
	}
	if tightRowsResult.Status != domain.EvalIncompleteBudgetExceeded || tightRowsResult.Publishable || tightRowsResult.Snapshot != nil {
		t.Errorf("tight rows result status=%s publishable=%v snapshot=%v",
			tightRowsResult.Status, tightRowsResult.Publishable, tightRowsResult.Snapshot)
	}
	if tightRows.Usage.RowsRead > tightRowsReq.Budget.MaxRowsScanned {
		t.Errorf("tight rows cap read %d rows, want <=%d", tightRows.Usage.RowsRead, tightRowsReq.Budget.MaxRowsScanned)
	}
}

func TestTwoPhaseScope_QC007_SelectedSubjectNotClipped(t *testing.T) {
	t.Parallel()
	const firm, localType, otherType, otherSpace = "firm:external", "type:local_type", "type:unimported_type", "/other"
	ledger := gpLedger(twoPhaseViewer)
	gpAddClaim(ledger, "claim:related", "related", twoPhaseTarget, firm)
	gpAddClaim(ledger, "claim:local-type", "instance_of", firm, localType)
	gpAddClaim(ledger, "claim:unimported-type", "instance_of", firm, otherType)
	reader, adj := twoPhaseBuild(t, twoPhaseViewer, ledger)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	cat.Spaces["/unimported"] = scPublicSpace("/unimported")
	cat.Spaces[otherSpace] = scPublicSpace(otherSpace)
	firmMeta := cat.EntityRegistry[firm]
	firmMeta.OwnerSpacePath = "/unimported"
	cat.EntityRegistry[firm] = firmMeta
	otherMeta := cat.EntityRegistry[otherType]
	otherMeta.OwnerSpacePath = otherSpace
	cat.EntityRegistry[otherType] = otherMeta
	reader.SetSpaceOntology("/unimported", 9, domain.NewOntologyLayer())
	reader.SetSpaceOntology(otherSpace, 10, domain.NewOntologyLayer())
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
	result := twoPhaseEvaluate(t, scope)
	if !slices.Contains(scope.SelectedEntities, firm) {
		t.Errorf("selected entities=%v, want selected public firm", scope.SelectedEntities)
	}
	if !scope.Manifest.Complete || scope.Usage.Truncated {
		t.Errorf("expected complete scope, usage=%+v manifest=%+v", scope.Usage, scope.Manifest)
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, scope, &decoded)
	for _, leaked := range []string{otherType, "claim:unimported-type", otherSpace} {
		if bytes.Contains(wire, []byte(leaked)) {
			t.Errorf("unimported type binding leaked %q into scope wire", leaked)
		}
	}
	twoPhaseAssertSupported(t, result, "related", twoPhaseTarget, firm)
	twoPhaseAssertSupported(t, result, "instance_of", firm, localType)
}

func TestTwoPhaseScope_QC008_SchemaCaseScope(t *testing.T) {
	t.Parallel()
	const caseA, caseB = "case-A", "case-B"
	const globalType, caseType, importedType, schemaSpace = "type:global_type", "type:case_type", "type:imported_case_type", "/schema"
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/": scPublicSpace("/"), twoPhaseViewer: scPublicSpace(twoPhaseViewer), schemaSpace: scPublicSpace(schemaSpace),
	})
	cat.Generation = 1
	cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
	cat.EntityFootprints[twoPhaseTarget] = []domain.FootprintEntry{{SpacePath: twoPhaseViewer, LinkKind: domain.FootprintNative}}
	for id, owner := range map[string]string{globalType: twoPhaseViewer, caseType: twoPhaseViewer, importedType: schemaSpace} {
		meta := scEntity(owner, id, domain.VisibilityPublic)
		meta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[id] = meta
		cat.EntityFootprints[id] = []domain.FootprintEntry{{SpacePath: owner, LinkKind: domain.FootprintNative}}
	}
	storage := NewMemGraphReader()
	storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
	globalFact := scFact("instance_of", []string{twoPhaseTarget, globalType}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-global"}, twoPhaseViewer, "claim:global")
	caseFact := scFact("instance_of", []string{twoPhaseTarget, caseType}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-case-a"}, twoPhaseViewer, "claim:case-a")
	caseFact.CaseID = caseA
	importedCaseFact := scFact("instance_of", []string{twoPhaseTarget, importedType}, []int{0, 1},
		[]string{schemaSpace + "#obs-imported-case"}, schemaSpace, "claim:imported-case-a")
	importedCaseFact.CaseID = caseA
	reader := &twoPhaseReader{
		MemGraphReader: storage,
		schemaBySubject: map[string][]domain.SignedFactRecord{
			twoPhaseTarget: {globalFact, caseFact, importedCaseFact},
		},
	}
	for _, tc := range []struct {
		name     string
		caseID   string
		wantCase bool
	}{
		{name: "base", caseID: "", wantCase: false},
		{name: "case_a", caseID: caseA, wantCase: true},
		{name: "case_b", caseID: caseB, wantCase: false},
	} {
		req := twoPhaseRequest(twoPhaseTarget)
		req.CaseID = tc.caseID
		scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, twoPhaseTarget)
		var decoded domain.CollectedScope
		wire := twoPhaseWire(t, scope, &decoded)
		if !bytes.Contains(wire, []byte("claim:global")) {
			t.Errorf("%s: global binding missing from scope", tc.name)
		}
		hasCase := bytes.Contains(wire, []byte("claim:case-a"))
		if hasCase != tc.wantCase {
			t.Errorf("%s: case-A binding present=%v, want %v", tc.name, hasCase, tc.wantCase)
		}
		for _, leaked := range []string{"claim:imported-case-a", importedType} {
			if bytes.Contains(wire, []byte(leaked)) {
				t.Errorf("%s: imported case-local schema row leaked %q", tc.name, leaked)
			}
		}
		if tc.wantCase {
			if !bytes.Contains(wire, []byte(caseType)) {
				t.Errorf("%s: case-A type missing", tc.name)
			}
		} else if bytes.Contains(wire, []byte(caseType)) {
			t.Errorf("%s: case-A type leaked", tc.name)
		}
		twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, globalType)
		if tc.wantCase {
			twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, caseType)
		} else if got := domain.QueryFactStatus(*result.Snapshot, "instance_of", twoPhaseTarget, caseType).Status; got != domain.StatusUnknown {
			t.Errorf("%s: case-A binding status=%s, want UNKNOWN", tc.name, got)
		}
	}
}

func TestTwoPhaseScope_QC001_DirectoryReverseCatalogIsolation(t *testing.T) {
	t.Parallel()
	zeroCat := twoPhaseFootprintCatalog(t, false)
	fiveCat := twoPhaseFootprintCatalog(t, true)
	if len(zeroCat.EntityFactIndex[twoPhasePerson]) != 0 {
		t.Fatalf("zero fixture type locators=%d, want 0", len(zeroCat.EntityFactIndex[twoPhasePerson]))
	}
	if len(fiveCat.EntityFactIndex[twoPhasePerson]) != 5 {
		t.Fatalf("five fixture type locators=%d, want 5", len(fiveCat.EntityFactIndex[twoPhasePerson]))
	}
	zero, zeroEpochs, zeroReader := twoPhaseDirectoryCollectTraced(t, zeroCat)
	five, fiveEpochs, fiveReader := twoPhaseDirectoryCollectTraced(t, fiveCat)
	twoPhaseAssertComplete(t, zero, twoPhasePerson)
	twoPhaseAssertComplete(t, five, twoPhasePerson)
	if zero.Usage.RowsRead != five.Usage.RowsRead ||
		zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
		zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
		t.Fatalf("directory usage changed with unrelated bindings: zero=%+v five=%+v", zero.Usage, five.Usage)
	}
	if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
		t.Fatalf("directory epochs changed: zero=%v five=%v", zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
	}
	if !slices.Equal(zeroEpochs, fiveEpochs) {
		t.Fatalf("directory epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
	}
	if len(zeroReader.FactCalls) != len(fiveReader.FactCalls) {
		t.Fatalf("entity fact calls changed: zero=%d five=%d", len(zeroReader.FactCalls), len(fiveReader.FactCalls))
	}
	for i := range zeroReader.FactCalls {
		if !slices.Equal(zeroReader.FactCalls[i].EntityIDs, fiveReader.FactCalls[i].EntityIDs) {
			t.Fatalf("entity fact call %d changed: zero=%v five=%v", i, zeroReader.FactCalls[i].EntityIDs, fiveReader.FactCalls[i].EntityIDs)
		}
	}
	if len(fiveReader.FactCalls) != 0 {
		t.Fatalf("schema type triggered entity fact reads: %v", fiveReader.FactCalls)
	}
	for _, path := range append(slices.Clone(zeroEpochs), fiveEpochs...) {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch read: %q", path)
		}
	}
	for _, path := range slices.Collect(maps.Keys(five.Manifest.SpaceEpochs)) {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch recorded: %q", path)
		}
	}
	for _, lookup := range fiveReader.schemaLookups {
		if strings.Contains(lookup, "sibling") {
			t.Fatalf("sibling schema lookup leaked: %q", lookup)
		}
	}
	for i := 1; i <= 5; i++ {
		sibling := fmt.Sprintf("person:sibling-%d", i)
		for _, call := range fiveReader.FactCalls {
			if slices.Contains(call.EntityIDs, sibling) {
				t.Fatalf("sibling fact call leaked: %v", call.EntityIDs)
			}
		}
		for _, call := range fiveReader.NeighborCalls {
			if slices.Contains(call.EntityIDs, sibling) {
				t.Fatalf("sibling neighbor call leaked: %v", call.EntityIDs)
			}
		}
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, five, &decoded)
	if !bytes.Contains(wire, []byte("has_scalar")) {
		t.Fatal("DIRECTORY local has_scalar seed missing from serialized scope")
	}
	result := twoPhaseEvaluate(t, five)
	twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
}

func TestTwoPhaseScope_QC006_RetractedRowKeepsSampledEpoch(t *testing.T) {
	t.Parallel()
	const parentType = "type:agent"
	targetMeta := scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
	personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
	personMeta.ObjectKind = domain.ObjectKindType
	parentMeta := scEntity("/", parentType, domain.VisibilityPublic)
	parentMeta.ObjectKind = domain.ObjectKindType
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/":            scPublicSpace("/"),
		twoPhaseViewer: scPublicSpace(twoPhaseViewer),
	}, targetMeta, personMeta, parentMeta)
	cat.Generation = 1
	storage := NewMemGraphReader()
	storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	storage.SetSpaceOntology("/", 7, twoPhaseSchemaLayer("/"))
	instanceFact := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-instance"}, twoPhaseViewer, "claim:target")
	oldParent := scFact("subtype_of", []string{twoPhasePerson, parentType}, []int{0, 1},
		[]string{"/#obs-old"}, "/", "claim:parent-old")
	reader := &twoPhaseReader{
		MemGraphReader: storage,
		schemaBySubject: map[string][]domain.SignedFactRecord{
			twoPhaseTarget: {instanceFact},
			twoPhasePerson: {oldParent},
		},
	}
	samples := 0
	reader.OnEpochRead = func(path string) {
		if path != "/" {
			return
		}
		samples++
		if samples == 1 {
			delete(reader.schemaBySubject, twoPhasePerson)
			reader.SetSpaceOntology("/", 8, twoPhaseSchemaLayer("/"))
		}
	}
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
	result := twoPhaseEvaluate(t, scope)
	twoPhaseAssertComplete(t, scope, twoPhaseTarget)
	if samples != 1 {
		t.Fatalf("sampled / epochs=%d, want 1", samples)
	}
	if scope.Usage.SchemaRowsRead != 3 {
		t.Fatalf("schema rows=%d, want 3 (reread after retraction)", scope.Usage.SchemaRowsRead)
	}
	if got := scope.Manifest.SpaceEpochs["/"]; got != 8 {
		t.Fatalf("manifest / epoch=%d, want 8", got)
	}
	if len(scope.Facts) != 1 {
		t.Fatalf("live facts=%d, want only the local instance", len(scope.Facts))
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, scope, &decoded)
	for _, absent := range []string{"claim:parent-old", parentType, "#obs-old"} {
		if bytes.Contains(wire, []byte(absent)) {
			t.Fatalf("retracted parent row leaked %q", absent)
		}
	}
	twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, twoPhasePerson)
	if got := domain.QueryFactStatus(*result.Snapshot, "subtype_of", twoPhasePerson, parentType).Status; got != domain.StatusUnknown {
		t.Fatalf("retracted subtype status=%s, want UNKNOWN", got)
	}
	reader.SetSpaceOntology("/", 9, twoPhaseSchemaLayer("/"))
	later := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhaseTarget))
	twoPhaseAssertComplete(t, later, twoPhaseTarget)
	verdict, err := domain.RevalidateAsyncResult(later.Manifest, domain.AsyncEvalResult{
		PriorManifest:       scope.Manifest,
		Snapshot:            result.Snapshot,
		ReferencedEntityIDs: []string{twoPhaseTarget},
	}, cat, userPrincipal("user:viewer"))
	if err != nil {
		t.Fatalf("revalidate later epoch: %v", err)
	}
	if verdict != domain.VerdictStaleMustReeval {
		t.Fatalf("later / epoch verdict=%s, want %s", verdict, domain.VerdictStaleMustReeval)
	}
}

func TestTwoPhaseScope_QC008_ForwardClosureCaseScope(t *testing.T) {
	t.Parallel()
	const (
		caseA     = "case-A"
		caseB     = "case-B"
		processID = "process:registration"
	)
	targetMeta := scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
	personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
	personMeta.ObjectKind = domain.ObjectKindType
	agentMeta := scEntity(twoPhaseViewer, twoPhaseParent, domain.VisibilityPublic)
	agentMeta.ObjectKind = domain.ObjectKindType
	processMeta := scEntity(twoPhaseViewer, processID, domain.VisibilityPublic)
	processMeta.ObjectKind = domain.ObjectKindProcessDefinition
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/":            scPublicSpace("/"),
		twoPhaseViewer: scPublicSpace(twoPhaseViewer),
	}, targetMeta, personMeta, agentMeta, processMeta)
	cat.Generation = 1
	storage := NewMemGraphReader()
	storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	caseInstance := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-case-a"}, twoPhaseViewer, "claim:case-a-instance")
	caseInstance.CaseID = caseA
	processBind := scFact("process_bind", []string{twoPhaseTarget, processID}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-process"}, twoPhaseViewer, "claim:process-bind")
	subtype := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-subtype"}, twoPhaseViewer, "claim:subtype-person-agent")
	reader := &twoPhaseReader{
		MemGraphReader: storage,
		schemaBySubject: map[string][]domain.SignedFactRecord{
			twoPhaseTarget: {caseInstance, processBind},
			twoPhasePerson: {subtype},
		},
	}
	rootSets := [][]string{{twoPhaseTarget}, {twoPhaseTarget, twoPhasePerson}}
	cases := []struct {
		name            string
		caseID          string
		wantCaseBinding bool
	}{
		{name: "base", caseID: "", wantCaseBinding: false},
		{name: "case_a", caseID: caseA, wantCaseBinding: true},
		{name: "case_b", caseID: caseB, wantCaseBinding: false},
	}
	for _, roots := range rootSets {
		wantSelected := slices.Clone(roots)
		slices.Sort(wantSelected)
		typeSelected := slices.Contains(roots, twoPhasePerson)
		for _, tc := range cases {
			req := twoPhaseRequest(roots...)
			req.CaseID = tc.caseID
			scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
			result := twoPhaseEvaluate(t, scope)
			twoPhaseAssertComplete(t, scope, wantSelected...)
			var decoded domain.CollectedScope
			wire := twoPhaseWire(t, scope, &decoded)
			for _, token := range []string{"claim:process-bind", processID, "#obs-process"} {
				if !bytes.Contains(wire, []byte(token)) {
					t.Fatalf("roots=%v %s: process binding token %q missing", roots, tc.name, token)
				}
			}
			if got := bytes.Contains(wire, []byte("claim:case-a-instance")); got != tc.wantCaseBinding {
				t.Fatalf("roots=%v %s: case-A binding present=%v, want %v", roots, tc.name, got, tc.wantCaseBinding)
			}
			wantSubtype := typeSelected || tc.wantCaseBinding
			for _, token := range []string{"claim:subtype-person-agent", twoPhaseParent, "#obs-subtype"} {
				if got := bytes.Contains(wire, []byte(token)); got != wantSubtype {
					t.Fatalf("roots=%v %s: subtype token %q present=%v, want %v", roots, tc.name, token, got, wantSubtype)
				}
			}
			if !typeSelected {
				if got := bytes.Contains(wire, []byte(twoPhasePerson)); got != tc.wantCaseBinding {
					t.Fatalf("roots=%v %s: type:person present=%v, want %v", roots, tc.name, got, tc.wantCaseBinding)
				}
			}
			twoPhaseAssertSupported(t, result, "process_bind", twoPhaseTarget, processID)
			if tc.wantCaseBinding {
				twoPhaseAssertSupported(t, result, "instance_of", twoPhaseTarget, twoPhasePerson)
			} else if got := domain.QueryFactStatus(*result.Snapshot, "instance_of", twoPhaseTarget, twoPhasePerson).Status; got != domain.StatusUnknown {
				t.Fatalf("roots=%v %s: case-A binding status=%s, want UNKNOWN", roots, tc.name, got)
			}
			if wantSubtype {
				twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
			} else if got := domain.QueryFactStatus(*result.Snapshot, "subtype_of", twoPhasePerson, twoPhaseParent).Status; got != domain.StatusUnknown {
				t.Fatalf("roots=%v %s: subtype status=%s, want UNKNOWN", roots, tc.name, got)
			}
		}
	}
}

func twoPhaseBusinessFootprintCatalog(t *testing.T, withBindings bool) domain.CatalogState {
	t.Helper()
	const ordinary = "/ordinary"
	viewerLedger := gpLedger(twoPhaseViewer)
	gpAddClaim(viewerLedger, "claim:local-scalar", "has_scalar", twoPhasePerson, "Person")
	gpAddClaim(viewerLedger, "claim:target", "instance_of", twoPhaseTarget, twoPhasePerson)
	gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
	gpAddClaim(viewerLedger, "claim:process", "process_bind", twoPhaseTarget, "process:registration")
	viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
	viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
	adj := domain.RebuildSpaceAdjacency(domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	cat = domain.SyncCatalogFootprint(cat, viewerState)
	cat.Spaces[ordinary] = scPublicSpace(ordinary)
	ordinaryLedger := gpLedger(ordinary)
	gpAddClaim(ordinaryLedger, "claim:external-scalar", "has_scalar", twoPhasePerson, "External")
	ordinaryState := gpState(t, ordinary, twoPhaseSchemaLayer(ordinary), ordinaryLedger)
	cat = domain.SyncCatalogFootprint(cat, ordinaryState)
	for i := 1; i <= 5; i++ {
		pkg := fmt.Sprintf("/pkg%d", i)
		cat.Spaces[pkg] = scPublicSpace(pkg)
		ledger := gpLedger(pkg)
		if withBindings {
			gpAddClaim(ledger, fmt.Sprintf("claim:sibling-%d", i), "instance_of",
				fmt.Sprintf("person:sibling-%d", i), twoPhasePerson)
		}
		cat = domain.SyncCatalogFootprint(cat, gpState(t, pkg, twoPhaseSchemaLayer(pkg), ledger))
	}
	if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
		meta.OwnerSpacePath = twoPhaseViewer
		cat.EntityRegistry[twoPhasePerson] = meta
	}
	return cat
}

func twoPhaseBusinessDirectoryCollectTraced(
	t *testing.T, cat domain.CatalogState, withBindings bool,
) (domain.CollectedScope, []string, *twoPhaseReader) {
	t.Helper()
	const ordinary = "/ordinary"
	reader := &twoPhaseReader{
		MemGraphReader:  NewMemGraphReader(),
		schemaBySubject: make(map[string][]domain.SignedFactRecord),
	}
	reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	reader.SetSpaceOntology(ordinary, 8, twoPhaseSchemaLayer(ordinary))
	localScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
		[]string{twoPhaseViewer + "#obs-scalar"}, twoPhaseViewer, "claim:local-scalar")
	externalScalar := scFact("has_scalar", []string{twoPhasePerson, "External"}, []int{0},
		[]string{ordinary + "#obs-external"}, ordinary, "claim:external-scalar")
	reader.SetSpaceFacts(twoPhaseViewer, localScalar)
	reader.SetSpaceFacts(ordinary, externalScalar)
	instance := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-instance"}, twoPhaseViewer, "claim:target")
	parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
	process := scFact("process_bind", []string{twoPhaseTarget, "process:registration"}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-process"}, twoPhaseViewer, "claim:process")
	reader.schemaBySubject[twoPhaseTarget] = []domain.SignedFactRecord{instance, process}
	reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
	mixed := []domain.SignedFactRecord{localScalar, externalScalar, instance, parent, process}
	for i := 1; i <= 5; i++ {
		pkg := fmt.Sprintf("/pkg%d", i)
		reader.SetSpaceOntology(pkg, uint64(8+i), twoPhaseSchemaLayer(pkg))
		if !withBindings {
			continue
		}
		sibling := scFact("instance_of",
			[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
			[]string{pkg + "#obs-sibling"}, pkg, fmt.Sprintf("claim:sibling-%d", i))
		reader.SetSpaceFacts(pkg, sibling)
		mixed = append(mixed, sibling)
	}
	reader.SetEntityFacts(twoPhasePerson, mixed...)
	var epochs []string
	reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
	req := twoPhaseRequest()
	req.Mode = domain.ScopeModeDirectory
	req.RootEntityIDs = nil
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
	return scope, epochs, reader
}

func TestTwoPhaseScope_QC001_DirectoryBusinessOnlyProjection(t *testing.T) {
	t.Parallel()
	const ordinary = "/ordinary"
	zeroCat := twoPhaseBusinessFootprintCatalog(t, false)
	fiveCat := twoPhaseBusinessFootprintCatalog(t, true)
	if len(fiveCat.EntityFactIndex[twoPhasePerson]) != len(zeroCat.EntityFactIndex[twoPhasePerson])+5 {
		t.Fatalf("fixture type locators zero=%d five=%d, want five to add 5",
			len(zeroCat.EntityFactIndex[twoPhasePerson]), len(fiveCat.EntityFactIndex[twoPhasePerson]))
	}
	zero, zeroEpochs, zeroReader := twoPhaseBusinessDirectoryCollectTraced(t, zeroCat, false)
	five, fiveEpochs, fiveReader := twoPhaseBusinessDirectoryCollectTraced(t, fiveCat, true)
	twoPhaseAssertComplete(t, zero, twoPhasePerson)
	twoPhaseAssertComplete(t, five, twoPhasePerson)
	if zero.Usage.RowsRead != five.Usage.RowsRead ||
		zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
		zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
		t.Fatalf("directory business usage changed with sibling bindings: zero=%+v five=%+v", zero.Usage, five.Usage)
	}
	if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
		t.Fatalf("directory business epochs changed: zero=%v five=%v", zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
	}
	if !slices.Equal(zeroEpochs, fiveEpochs) {
		t.Fatalf("directory business epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
	}
	if len(zeroReader.FactCalls) != len(fiveReader.FactCalls) {
		t.Fatalf("entity fact calls changed: zero=%d five=%d", len(zeroReader.FactCalls), len(fiveReader.FactCalls))
	}
	for i := range zeroReader.FactCalls {
		if !slices.Equal(zeroReader.FactCalls[i].EntityIDs, fiveReader.FactCalls[i].EntityIDs) {
			t.Fatalf("entity fact call %d changed: zero=%v five=%v", i, zeroReader.FactCalls[i].EntityIDs, fiveReader.FactCalls[i].EntityIDs)
		}
	}
	for _, reader := range []*twoPhaseReader{zeroReader, fiveReader} {
		for _, call := range reader.FactCalls {
			if slices.Contains(call.EntityIDs, twoPhasePerson) {
				t.Fatalf("mixed entity page read for %q: %+v", twoPhasePerson, call.EntityIDs)
			}
			for _, id := range call.EntityIDs {
				if strings.Contains(id, "sibling") {
					t.Fatalf("sibling locator read: %v", call.EntityIDs)
				}
			}
		}
	}
	for _, path := range append(slices.Clone(zeroEpochs), fiveEpochs...) {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch read: %q", path)
		}
	}
	for _, path := range slices.Collect(maps.Keys(five.Manifest.SpaceEpochs)) {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch recorded: %q", path)
		}
	}
	for path := range fiveReader.SpaceFactCalls {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package space fact read: %q", path)
		}
	}
	for _, lookup := range fiveReader.schemaLookups {
		if strings.Contains(lookup, "sibling") {
			t.Fatalf("sibling schema lookup leaked: %q", lookup)
		}
	}
	if fiveReader.SpaceFactCalls[ordinary] == 0 {
		t.Fatal("external ordinary space facts were not read")
	}
	if zeroReader.SpaceFactCalls[ordinary] != fiveReader.SpaceFactCalls[ordinary] {
		t.Fatalf("ordinary space fact call counts differ: zero=%d five=%d",
			zeroReader.SpaceFactCalls[ordinary], fiveReader.SpaceFactCalls[ordinary])
	}
	if !slices.Equal(zeroReader.schemaLookups, fiveReader.schemaLookups) {
		t.Fatalf("schema lookups differ: zero=%v five=%v", zeroReader.schemaLookups, fiveReader.schemaLookups)
	}
	for _, tc := range []struct {
		name  string
		scope domain.CollectedScope
	}{
		{"zero", zero},
		{"five", five},
	} {
		result := twoPhaseEvaluate(t, tc.scope)
		twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
		twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "External")
		twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
	}
}

func TestTwoPhaseScope_QC012_ImportedAliasWithdrawalHistory(t *testing.T) {
	t.Parallel()
	const schemaSpace, endpointA, endpointB = "/schema", "schema:endpoint-a", "schema:endpoint-b"
	const claimID, obsID = "claim:imported-withdrawn", "obs-imported-withdrawn"
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/":            scPublicSpace("/"),
		twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		schemaSpace:    scPublicSpace(schemaSpace),
	})
	cat.Generation = 1
	cat.EntityRegistry[endpointA] = scEntity(schemaSpace, endpointA, domain.VisibilityPublic)
	cat.EntityRegistry[endpointB] = scEntity(schemaSpace, endpointB, domain.VisibilityPublic)
	cat.EntityFootprints[endpointA] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
	cat.EntityFootprints[endpointB] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
	viewer := cat.Spaces[twoPhaseViewer]
	viewer.Imports = []domain.PackageImport{{
		SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts,
		PredicateAliases: map[string]string{"instance_of": "is_member"},
	}}
	cat.Spaces[twoPhaseViewer] = viewer
	storage := NewMemGraphReader()
	storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
	storage.RegisterLedgerClaim(schemaSpace, claimID, obsID)
	storage.WithdrawClaim(schemaSpace, claimID)
	withdrawn := scFact("instance_of", []string{endpointA, endpointB}, []int{0, 1},
		[]string{schemaSpace + "#" + obsID}, schemaSpace, claimID)
	storage.SetSpaceFacts(schemaSpace, withdrawn)
	reader := &twoPhaseReader{
		MemGraphReader:  storage,
		schemaBySubject: make(map[string][]domain.SignedFactRecord),
	}
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(endpointA, endpointB))
	result := twoPhaseEvaluate(t, scope)
	twoPhaseAssertComplete(t, scope, endpointA, endpointB)
	if len(scope.Facts) != 0 {
		t.Fatalf("active facts=%d, want 0", len(scope.Facts))
	}
	if len(scope.WithdrawnFacts) != 1 {
		t.Fatalf("withdrawn facts=%+v, want exactly one aliased history row", scope.WithdrawnFacts)
	}
	history := scope.WithdrawnFacts[0]
	if history.ClaimID != claimID || history.Predicate != "is_member" {
		t.Fatalf("history row=%+v, want claim %s aliased to is_member", history, claimID)
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, scope, &decoded)
	if !bytes.Contains(wire, []byte(claimID)) {
		t.Fatal("authorized imported withdrawal history missing from serialized scope")
	}
	if got := domain.QueryFactStatus(*result.Snapshot, "is_member", endpointA, endpointB).Status; got != domain.StatusWithdrawn {
		t.Fatalf("is_member status=%s, want WITHDRAWN", got)
	}
	if result.Status != domain.EvalComplete || !result.Publishable {
		t.Fatalf("result status=%s publishable=%v, want complete publishable", result.Status, result.Publishable)
	}
	const caseClaim, caseObs = "claim:imported-case-local", "obs-imported-case-local"
	storage.RegisterLedgerClaim(schemaSpace, caseClaim, caseObs)
	storage.WithdrawClaim(schemaSpace, caseClaim)
	caseLocal := scFact("instance_of", []string{endpointA, endpointB}, []int{0, 1},
		[]string{schemaSpace + "#" + caseObs}, schemaSpace, caseClaim)
	caseLocal.CaseID = "case-A"
	storage.SetSpaceFacts(schemaSpace, caseLocal)
	caseScope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(endpointA, endpointB))
	twoPhaseAssertComplete(t, caseScope, endpointA, endpointB)
	if len(caseScope.Facts) != 0 || len(caseScope.WithdrawnFacts) != 1 || caseScope.WithdrawnFacts[0].ClaimID != claimID {
		t.Fatalf("case-local history leaked: live=%d withdrawn=%+v", len(caseScope.Facts), caseScope.WithdrawnFacts)
	}
	var caseDecoded domain.CollectedScope
	caseWire := twoPhaseWire(t, caseScope, &caseDecoded)
	for _, leaked := range []string{caseClaim, caseObs, "case-A"} {
		if bytes.Contains(caseWire, []byte(leaked)) {
			t.Fatalf("case-local imported history leaked %q", leaked)
		}
	}
}

func TestTwoPhaseScope_QC012_WithdrawalHistorySchemaBinding(t *testing.T) {
	t.Parallel()
	const caseA, caseB = "case-A", "case-B"
	newFixture := func(t *testing.T, claimID, obsID, caseID string) (*twoPhaseReader, domain.CatalogState) {
		t.Helper()
		targetMeta := scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
		personMeta.ObjectKind = domain.ObjectKindType
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		}, targetMeta, personMeta)
		cat.Generation = 1
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: map[string][]domain.SignedFactRecord{},
		}
		reader.RegisterLedgerClaim(twoPhaseViewer, claimID, obsID)
		reader.WithdrawClaim(twoPhaseViewer, claimID)
		fact := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
			[]string{twoPhaseViewer + "#" + obsID}, twoPhaseViewer, claimID)
		fact.CaseID = caseID
		reader.SetEntityFacts(twoPhaseTarget, fact)
		reader.SetEntityFacts(twoPhasePerson, fact)
		return reader, cat
	}
	reader, cat := newFixture(t, "claim:local-withdrawn", "obs-local-withdrawn", "")
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"),
		twoPhaseRequest(twoPhaseTarget, twoPhasePerson))
	result := twoPhaseEvaluate(t, scope)
	twoPhaseAssertComplete(t, scope, twoPhaseTarget, twoPhasePerson)
	if len(scope.Facts) != 0 {
		t.Fatalf("live facts=%d, want 0", len(scope.Facts))
	}
	if len(scope.WithdrawnFacts) != 1 || scope.WithdrawnFacts[0].ClaimID != "claim:local-withdrawn" {
		t.Fatalf("withdrawn facts=%+v, want one claim:local-withdrawn", scope.WithdrawnFacts)
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, scope, &decoded)
	if !bytes.Contains(wire, []byte("claim:local-withdrawn")) {
		t.Fatal("authorized withdrawal history missing from serialized scope")
	}
	if got := domain.QueryFactStatus(*result.Snapshot, "instance_of", twoPhaseTarget, twoPhasePerson).Status; got != domain.StatusWithdrawn {
		t.Fatalf("withdrawn binding status=%s, want WITHDRAWN", got)
	}
	if result.Status != domain.EvalComplete || !result.Publishable {
		t.Fatalf("withdrawal result status=%s publishable=%v, want complete publishable", result.Status, result.Publishable)
	}
	caseBReader, caseBCat := newFixture(t, "claim:case-b-history", "obs-case-b-history", caseB)
	req := twoPhaseRequest(twoPhaseTarget, twoPhasePerson)
	req.CaseID = caseA
	caseBScope := twoPhaseCollect(t, caseBReader, caseBCat, userPrincipal("user:viewer"), req)
	caseBResult := twoPhaseEvaluate(t, caseBScope)
	twoPhaseAssertComplete(t, caseBScope, twoPhaseTarget, twoPhasePerson)
	if len(caseBScope.Facts) != 0 || len(caseBScope.WithdrawnFacts) != 0 {
		t.Fatalf("case-B history leaked into case-A: live=%d withdrawn=%d", len(caseBScope.Facts), len(caseBScope.WithdrawnFacts))
	}
	var caseBDecoded domain.CollectedScope
	caseBWire := twoPhaseWire(t, caseBScope, &caseBDecoded)
	for _, leaked := range []string{"claim:case-b-history", "obs-case-b-history", caseB} {
		if bytes.Contains(caseBWire, []byte(leaked)) {
			t.Fatalf("case-B history leaked %q into serialized case-A scope", leaked)
		}
	}
	if got := domain.QueryFactStatus(*caseBResult.Snapshot, "instance_of", twoPhaseTarget, twoPhasePerson).Status; got != domain.StatusUnknown {
		t.Fatalf("case-A query with case-B history status=%s, want UNKNOWN", got)
	}
}

func twoPhaseSamePackageCatalog(t *testing.T, siblings int, siblingSpace string) domain.CatalogState {
	t.Helper()
	const ordinary, importSpace = "/ordinary", "/import"
	viewerLedger := gpLedger(twoPhaseViewer)
	gpAddClaim(viewerLedger, "claim:local-scalar", "has_scalar", twoPhasePerson, "Person")
	gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
	for i := 1; i <= siblings; i++ {
		if siblingSpace == twoPhaseViewer {
			gpAddClaim(viewerLedger, fmt.Sprintf("claim:sibling-%d", i), "instance_of",
				fmt.Sprintf("person:sibling-%d", i), twoPhasePerson)
		}
	}
	viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
	viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
	adj := domain.RebuildSpaceAdjacency(
		domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	cat = domain.SyncCatalogFootprint(cat, viewerState)
	cat.Spaces[ordinary] = scPublicSpace(ordinary)
	ordinaryLedger := gpLedger(ordinary)
	gpAddClaim(ordinaryLedger, "claim:external-scalar", "has_scalar", twoPhasePerson, "External")
	for i := 1; i <= siblings; i++ {
		if siblingSpace == ordinary {
			gpAddClaim(ordinaryLedger, fmt.Sprintf("claim:sibling-%d", i), "instance_of",
				fmt.Sprintf("person:sibling-%d", i), twoPhasePerson)
		}
	}
	cat = domain.SyncCatalogFootprint(cat, gpState(t, ordinary, twoPhaseSchemaLayer(ordinary), ordinaryLedger))
	if siblingSpace == importSpace {
		cat.Spaces[importSpace] = scPublicSpace(importSpace)
		importLedger := gpLedger(importSpace)
		gpAddClaim(importLedger, "claim:imported-scalar", "has_scalar", twoPhasePerson, "Imported")
		for i := 1; i <= siblings; i++ {
			gpAddClaim(importLedger, fmt.Sprintf("claim:sibling-%d", i), "instance_of",
				fmt.Sprintf("person:sibling-%d", i), twoPhasePerson)
		}
		cat = domain.SyncCatalogFootprint(cat, gpState(t, importSpace, twoPhaseSchemaLayer(importSpace), importLedger))
		viewer := cat.Spaces[twoPhaseViewer]
		viewer.Imports = []domain.PackageImport{{
			SpacePath: importSpace, Mode: domain.ImportOntologyRulesAndFacts,
		}}
		cat.Spaces[twoPhaseViewer] = viewer
	}
	if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
		meta.OwnerSpacePath = twoPhaseViewer
		cat.EntityRegistry[twoPhasePerson] = meta
	}
	return cat
}

func twoPhaseSamePackageReader(t *testing.T, siblings int, siblingSpace string) *twoPhaseReader {
	t.Helper()
	const ordinary, importSpace = "/ordinary", "/import"
	reader := &twoPhaseReader{
		MemGraphReader:  NewMemGraphReader(),
		schemaBySubject: make(map[string][]domain.SignedFactRecord),
	}
	reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	reader.SetSpaceOntology(ordinary, 8, twoPhaseSchemaLayer(ordinary))
	localScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
		[]string{twoPhaseViewer + "#obs-scalar"}, twoPhaseViewer, "claim:local-scalar")
	externalScalar := scFact("has_scalar", []string{twoPhasePerson, "External"}, []int{0},
		[]string{ordinary + "#obs-external"}, ordinary, "claim:external-scalar")
	parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
		[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
	reader.SetSpaceFacts(twoPhaseViewer, localScalar)
	reader.SetSpaceFacts(ordinary, externalScalar)
	reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
	reader.SetEntityFacts(twoPhasePerson, localScalar, externalScalar, parent)
	if siblingSpace == importSpace {
		reader.SetSpaceOntology(importSpace, 9, twoPhaseSchemaLayer(importSpace))
		importedScalar := scFact("has_scalar", []string{twoPhasePerson, "Imported"}, []int{0},
			[]string{importSpace + "#obs-imported"}, importSpace, "claim:imported-scalar")
		reader.SetSpaceFacts(importSpace, importedScalar)
	}
	for i := 1; i <= siblings; i++ {
		sibling := scFact("instance_of",
			[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
			[]string{siblingSpace + "#obs-sibling"}, siblingSpace, fmt.Sprintf("claim:sibling-%d", i))
		reader.SetSpaceFacts(siblingSpace, sibling)
		reader.SetEntityFacts(twoPhasePerson, sibling)
	}
	return reader
}

func twoPhaseSamePackageCollect(
	t *testing.T, cat domain.CatalogState, directory bool, siblings int, siblingSpace string,
) (domain.CollectedScope, []string, *twoPhaseReader) {
	t.Helper()
	reader := twoPhaseSamePackageReader(t, siblings, siblingSpace)
	var epochs []string
	reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
	req := twoPhaseRequest(twoPhasePerson)
	if directory {
		req = twoPhaseRequest()
		req.Mode = domain.ScopeModeDirectory
		req.RootEntityIDs = nil
	}
	req.Budget.MaxRowsScanned = 7
	if siblingSpace == "/import" {
		req.Budget.MaxRowsScanned = 16
	}
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
	return scope, epochs, reader
}

func TestTwoPhaseScope_QC001_SamePackageAndSeedIsolation(t *testing.T) {
	t.Parallel()
	const ordinary, importSpace = "/ordinary", "/import"
	for _, tc := range []struct {
		name         string
		directory    bool
		siblingSpace string
	}{
		{"roots_same_package", false, ordinary},
		{"directory_same_package", true, ordinary},
		{"directory_seed_page", true, twoPhaseViewer},
		{"roots_fact_import", false, importSpace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			zeroCat := twoPhaseSamePackageCatalog(t, 0, tc.siblingSpace)
			fiveCat := twoPhaseSamePackageCatalog(t, 5, tc.siblingSpace)
			if len(fiveCat.EntityFactIndex[twoPhasePerson]) != len(zeroCat.EntityFactIndex[twoPhasePerson])+5 {
				t.Fatalf("fixture type locators zero=%d five=%d, want five to add 5",
					len(zeroCat.EntityFactIndex[twoPhasePerson]), len(fiveCat.EntityFactIndex[twoPhasePerson]))
			}
			zero, zeroEpochs, zeroReader := twoPhaseSamePackageCollect(t, zeroCat, tc.directory, 0, tc.siblingSpace)
			five, fiveEpochs, fiveReader := twoPhaseSamePackageCollect(t, fiveCat, tc.directory, 5, tc.siblingSpace)
			twoPhaseAssertComplete(t, zero, twoPhasePerson)
			twoPhaseAssertComplete(t, five, twoPhasePerson)
			if zero.Usage.RowsRead != five.Usage.RowsRead ||
				zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
				zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
				t.Fatalf("usage changed with same-package siblings: zero=%+v five=%+v", zero.Usage, five.Usage)
			}
			if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
				t.Fatalf("epochs changed: zero=%v five=%v", zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
			}
			if !slices.Equal(zeroEpochs, fiveEpochs) {
				t.Fatalf("epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
			}
			for _, path := range append(slices.Clone(zeroEpochs), fiveEpochs...) {
				if strings.HasPrefix(path, "/pkg") {
					t.Fatalf("unrelated package epoch read: %q", path)
				}
			}
			for path := range five.Manifest.SpaceEpochs {
				if strings.HasPrefix(path, "/pkg") {
					t.Fatalf("unrelated package epoch recorded: %q", path)
				}
			}
			for _, reader := range []*twoPhaseReader{zeroReader, fiveReader} {
				for _, call := range reader.FactCalls {
					if slices.Contains(call.EntityIDs, twoPhasePerson) {
						t.Fatalf("mixed entity page read for %q: %v", twoPhasePerson, call.EntityIDs)
					}
					for _, id := range call.EntityIDs {
						if strings.Contains(id, "sibling") {
							t.Fatalf("sibling entity fact read: %v", call.EntityIDs)
						}
					}
				}
				for _, loc := range reader.locatorCalls {
					if !twoPhaseBusinessPredicate(loc.Predicate) {
						t.Fatalf("schema locator passed to business read: %+v", loc)
					}
					if strings.Contains(loc.ClaimID, "sibling") {
						t.Fatalf("sibling locator passed to business read: %+v", loc)
					}
				}
				for path := range reader.SpaceFactCalls {
					if strings.HasPrefix(path, "/pkg") {
						t.Fatalf("unrelated package space fact read: %q", path)
					}
				}
				for _, lookup := range reader.schemaLookups {
					if strings.Contains(lookup, "sibling") {
						t.Fatalf("sibling schema lookup leaked: %q", lookup)
					}
				}
			}
			if zeroReader.SpaceFactCalls[ordinary] != fiveReader.SpaceFactCalls[ordinary] {
				t.Fatalf("ordinary space reads differ: zero=%d five=%d",
					zeroReader.SpaceFactCalls[ordinary], fiveReader.SpaceFactCalls[ordinary])
			}
			if !slices.Equal(zeroReader.schemaLookups, fiveReader.schemaLookups) {
				t.Fatalf("schema lookups differ: zero=%v five=%v", zeroReader.schemaLookups, fiveReader.schemaLookups)
			}
			for _, scope := range []domain.CollectedScope{zero, five} {
				result := twoPhaseEvaluate(t, scope)
				twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
				twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "External")
				twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
				if tc.siblingSpace == importSpace {
					twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Imported")
				}
			}
			var decoded domain.CollectedScope
			wire := twoPhaseWire(t, five, &decoded)
			for i := 1; i <= 5; i++ {
				if bytes.Contains(wire, []byte(fmt.Sprintf("claim:sibling-%d", i))) {
					t.Fatalf("sibling claim %d leaked into serialized scope", i)
				}
			}
		})
	}

	t.Run("schema_reader_without_business_contract_fails_closed", func(t *testing.T) {
		t.Parallel()
		cat := twoPhaseSamePackageCatalog(t, 5, ordinary)
		storage := NewMemGraphReader()
		reader := &twoPhaseNoBusinessReader{
			MemGraphReader: storage,
			schema:         twoPhaseSamePackageReader(t, 5, ordinary),
		}
		_, err := domain.CollectEvalScope(reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(twoPhasePerson))
		if !errors.Is(err, domain.ErrIncompatibleTwoPhaseReader) {
			t.Fatalf("schema-capable reader without BusinessFactReader error=%v, want %v",
				err, domain.ErrIncompatibleTwoPhaseReader)
		}
		if len(storage.FactCalls) != 0 || len(storage.SpaceFactCalls) != 0 || len(storage.BudgetCalls) != 0 {
			t.Fatalf("incompatible reader performed mixed reads: facts=%v spaces=%v budget=%v",
				storage.FactCalls, storage.SpaceFactCalls, storage.BudgetCalls)
		}
	})
}

func TestTwoPhaseScope_QC013_ActiveImportedSchemaAlias(t *testing.T) {
	t.Parallel()
	const schemaSpace, unimported = "/schema", "/unimported"
	const endpointA, endpointB, parent = "schema:endpoint-a", "schema:endpoint-b", "type:unimported_parent"
	const claimID, obsID = "claim:imported-active", "obs-imported-active"
	const parentClaim, parentObs = "claim:unimported-parent", "obs-unimported-parent"
	cat := scCatalogWithEntities(map[string]domain.SpaceNode{
		"/":            scPublicSpace("/"),
		twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		schemaSpace:    scPublicSpace(schemaSpace),
		unimported:     scPublicSpace(unimported),
	})
	cat.Generation = 1
	cat.EntityRegistry[endpointA] = scEntity(schemaSpace, endpointA, domain.VisibilityPublic)
	cat.EntityRegistry[endpointB] = scEntity(schemaSpace, endpointB, domain.VisibilityPublic)
	parentMeta := scEntity(unimported, parent, domain.VisibilityPublic)
	parentMeta.ObjectKind = domain.ObjectKindType
	cat.EntityRegistry[parent] = parentMeta
	cat.EntityFootprints[endpointA] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
	cat.EntityFootprints[endpointB] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
	viewer := cat.Spaces[twoPhaseViewer]
	viewer.Imports = []domain.PackageImport{{
		SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts,
		PredicateAliases: map[string]string{"instance_of": "is_member"},
	}}
	cat.Spaces[twoPhaseViewer] = viewer
	storage := NewMemGraphReader()
	storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
	storage.SetSpaceOntology(unimported, 9, twoPhaseSchemaLayer(unimported))
	storage.RegisterLedgerClaim(schemaSpace, claimID, obsID)
	live := scFact("instance_of", []string{endpointA, endpointB}, []int{0, 1},
		[]string{schemaSpace + "#" + obsID}, schemaSpace, claimID)
	parentFact := scFact("subtype_of", []string{endpointB, parent}, []int{0, 1},
		[]string{unimported + "#" + parentObs}, unimported, parentClaim)
	reader := &twoPhaseReader{
		MemGraphReader: storage,
		schemaBySubject: map[string][]domain.SignedFactRecord{
			endpointA: {live},
			endpointB: {parentFact},
		},
	}
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(endpointA, endpointB))
	result := twoPhaseEvaluate(t, scope)
	twoPhaseAssertComplete(t, scope, endpointA, endpointB)
	if len(scope.Facts) != 1 {
		t.Fatalf("live facts=%+v, want exactly one aliased active row", scope.Facts)
	}
	if scope.Facts[0].ClaimID != claimID || scope.Facts[0].Predicate != "is_member" {
		t.Fatalf("active row=%+v, want claim %s aliased to is_member", scope.Facts[0], claimID)
	}
	if !slices.Contains(scope.ImportedFactSources, schemaSpace) {
		t.Fatalf("imported fact sources=%v, want %q", scope.ImportedFactSources, schemaSpace)
	}
	if got := domain.QueryFactStatus(*result.Snapshot, "is_member", endpointA, endpointB).Status; got != domain.StatusSupported {
		t.Fatalf("is_member status=%s, want SUPPORTED", got)
	}
	if result.Status != domain.EvalComplete || !result.Publishable {
		t.Fatalf("result status=%s publishable=%v, want complete publishable", result.Status, result.Publishable)
	}
	var liveDecoded domain.CollectedScope
	liveWire := twoPhaseWire(t, scope, &liveDecoded)
	for _, leaked := range []string{parentClaim, parentObs, parent} {
		if bytes.Contains(liveWire, []byte(leaked)) {
			t.Fatalf("unauthorized parent %q entered active scope", leaked)
		}
	}
	if got := domain.QueryFactStatus(*result.Snapshot, "subtype_of", endpointB, parent).Status; got != domain.StatusUnknown {
		t.Fatalf("unauthorized subtype status=%s, want UNKNOWN", got)
	}

	storage.WithdrawClaim(schemaSpace, claimID)
	storage.SetSpaceFacts(schemaSpace, live)
	delete(reader.schemaBySubject, endpointA)
	withdrawnScope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(endpointA, endpointB))
	withdrawnResult := twoPhaseEvaluate(t, withdrawnScope)
	twoPhaseAssertComplete(t, withdrawnScope, endpointA, endpointB)
	if len(withdrawnScope.Facts) != 0 {
		t.Fatalf("active facts after tombstone=%+v, want none", withdrawnScope.Facts)
	}
	if len(withdrawnScope.WithdrawnFacts) != 1 {
		t.Fatalf("withdrawn facts=%+v, want exactly one aliased history row", withdrawnScope.WithdrawnFacts)
	}
	if history := withdrawnScope.WithdrawnFacts[0]; history.ClaimID != claimID || history.Predicate != "is_member" {
		t.Fatalf("history row=%+v, want claim %s aliased to is_member", history, claimID)
	}
	if got := domain.QueryFactStatus(*withdrawnResult.Snapshot, "is_member", endpointA, endpointB).Status; got != domain.StatusWithdrawn {
		t.Fatalf("is_member status after tombstone=%s, want WITHDRAWN", got)
	}
	if withdrawnResult.Status != domain.EvalComplete || !withdrawnResult.Publishable {
		t.Fatalf("withdrawn result status=%s publishable=%v, want complete publishable",
			withdrawnResult.Status, withdrawnResult.Publishable)
	}
	var withdrawnDecoded domain.CollectedScope
	withdrawnWire := twoPhaseWire(t, withdrawnScope, &withdrawnDecoded)
	for _, leaked := range []string{parentClaim, parentObs, parent} {
		if bytes.Contains(withdrawnWire, []byte(leaked)) {
			t.Fatalf("unauthorized parent %q entered withdrawn scope", leaked)
		}
	}
}

func TestTwoPhaseScope_QC014_ProjectedBusinessCase(t *testing.T) {
	t.Parallel()
	const schemaSpace = "/schema"
	viewerLedger := gpLedger(twoPhaseViewer)
	gpAddClaim(viewerLedger, "claim:local-case-a", "has_scalar", twoPhasePerson, "Case A")
	gpAddClaim(viewerLedger, "claim:local-global", "has_scalar", twoPhasePerson, "Global")
	viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
	viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
	adj := domain.RebuildSpaceAdjacency(
		domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	cat = domain.SyncCatalogFootprint(cat, viewerState)
	cat.Spaces[schemaSpace] = scPublicSpace(schemaSpace)
	schemaLedger := gpLedger(schemaSpace)
	gpAddClaim(schemaLedger, "claim:imported-case-a", "has_scalar", twoPhasePerson, "Imported Case A")
	cat = domain.SyncCatalogFootprint(cat, gpState(t, schemaSpace, twoPhaseSchemaLayer(schemaSpace), schemaLedger))
	viewer := cat.Spaces[twoPhaseViewer]
	viewer.Imports = []domain.PackageImport{{
		SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts,
	}}
	cat.Spaces[twoPhaseViewer] = viewer
	if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
		meta.OwnerSpacePath = twoPhaseViewer
		cat.EntityRegistry[twoPhasePerson] = meta
	}
	reader := &twoPhaseReader{
		MemGraphReader:  NewMemGraphReader(),
		schemaBySubject: make(map[string][]domain.SignedFactRecord),
	}
	reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	reader.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
	localCaseA := scFact("has_scalar", []string{twoPhasePerson, "Case A"}, []int{0},
		[]string{twoPhaseViewer + "#obs-case-a"}, twoPhaseViewer, "claim:local-case-a")
	localCaseA.CaseID = "case-A"
	localGlobal := scFact("has_scalar", []string{twoPhasePerson, "Global"}, []int{0},
		[]string{twoPhaseViewer + "#obs-global"}, twoPhaseViewer, "claim:local-global")
	importedCaseA := scFact("has_scalar", []string{twoPhasePerson, "Imported Case A"}, []int{0},
		[]string{schemaSpace + "#obs-imported-case-a"}, schemaSpace, "claim:imported-case-a")
	importedCaseA.CaseID = "case-A"
	reader.SetSpaceFacts(twoPhaseViewer, localCaseA, localGlobal)
	reader.SetSpaceFacts(schemaSpace, importedCaseA)
	reader.SetEntityFacts(twoPhasePerson, localCaseA, localGlobal, importedCaseA)
	for _, caseID := range []string{"", "case-A", "case-B"} {
		req := twoPhaseRequest(twoPhasePerson)
		req.CaseID = caseID
		req.Budget.MaxRowsScanned = 32
		scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
		twoPhaseAssertComplete(t, scope, twoPhasePerson)
		result := twoPhaseEvaluate(t, scope)
		if result.Status != domain.EvalComplete || !result.Publishable || result.Snapshot == nil {
			t.Fatalf("case %q: expected publishable evaluation, got %s", caseID, result.Status)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "has_scalar", twoPhasePerson, "Global").Status; got != domain.StatusSupported {
			t.Errorf("case %q: global scalar status=%s, want SUPPORTED", caseID, got)
		}
		wantCaseA := domain.StatusUnknown
		if caseID == "case-A" {
			wantCaseA = domain.StatusSupported
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "has_scalar", twoPhasePerson, "Case A").Status; got != wantCaseA {
			t.Errorf("case %q: case-A scalar status=%s, want %s", caseID, got, wantCaseA)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "has_scalar", twoPhasePerson, "Imported Case A").Status; got != domain.StatusUnknown {
			t.Errorf("case %q: imported case-local scalar status=%s, want UNKNOWN", caseID, got)
		}
		for _, call := range reader.FactCalls {
			if slices.Contains(call.EntityIDs, twoPhasePerson) {
				t.Errorf("case %q: mixed entity page read for %q: %v", caseID, twoPhasePerson, call.EntityIDs)
			}
		}
		for _, loc := range reader.locatorCalls {
			if strings.Contains(loc.ClaimID, "imported") {
				t.Errorf("case %q: imported locator read: %+v", caseID, loc)
			}
		}
	}
}

func TestTwoPhaseScope_QC015_ReverseWithdrawalIsolation(t *testing.T) {
	t.Parallel()
	assertFilteredOnlyContracts := func(t *testing.T, adapter *twoPhaseFilteredOnlyReader) {
		t.Helper()
		var _ domain.BoundedGraphReader = adapter
		var _ domain.BoundedSchemaDependencyReader = adapter
		var _ domain.BusinessFactReader = adapter
		var _ domain.TwoPhaseWithdrawalHistoryReader = adapter
		var _ domain.TwoPhaseWithdrawalSpaceHistoryReader = adapter
		if _, ok := any(adapter).(domain.WithdrawalHistoryReader); ok {
			t.Fatal("filtered-only adapter unexpectedly exposes legacy WithdrawalHistoryReader")
		}
		if _, ok := any(adapter).(domain.BoundedWithdrawalHistoryReader); ok {
			t.Fatal("filtered-only adapter unexpectedly exposes BoundedWithdrawalHistoryReader")
		}
		if _, ok := any(adapter).(domain.BudgetedGraphReader); ok {
			t.Fatal("filtered-only adapter unexpectedly exposes BudgetedGraphReader")
		}
		if _, ok := any(adapter).(domain.SpaceEpochReader); ok {
			t.Fatal("filtered-only adapter unexpectedly exposes SpaceEpochReader")
		}
	}
	newReverseFixture := func(t *testing.T, siblings int) (domain.CatalogState, *twoPhaseReader) {
		t.Helper()
		viewerLedger := gpLedger(twoPhaseViewer)
		gpAddClaim(viewerLedger, "claim:scalar-person", "has_scalar", twoPhasePerson, "Person")
		gpAddClaim(viewerLedger, "claim:scalar-other", "has_scalar", twoPhasePerson, "Other")
		gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
		viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
		viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
		adj := domain.RebuildSpaceAdjacency(
			domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
		cat := twoPhaseCatalog(adj, twoPhaseViewer)
		cat = domain.SyncCatalogFootprint(cat, viewerState)
		if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
			meta.OwnerSpacePath = twoPhaseViewer
			cat.EntityRegistry[twoPhasePerson] = meta
		}
		reader := &twoPhaseReader{
			MemGraphReader:  NewMemGraphReader(),
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		personScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
			[]string{twoPhaseViewer + "#obs-scalar-person"}, twoPhaseViewer, "claim:scalar-person")
		otherScalar := scFact("has_scalar", []string{twoPhasePerson, "Other"}, []int{0},
			[]string{twoPhaseViewer + "#obs-scalar-other"}, twoPhaseViewer, "claim:scalar-other")
		parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
			[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
		reader.SetSpaceFacts(twoPhaseViewer, personScalar, otherScalar)
		reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
		reader.SetEntityFacts(twoPhasePerson, personScalar, otherScalar, parent)
		for i := 1; i <= siblings; i++ {
			pkg := fmt.Sprintf("/pkg%d", i)
			claimID, obsID := fmt.Sprintf("claim:sibling-%d", i), fmt.Sprintf("obs-sibling-%d", i)
			reader.SetSpaceOntology(pkg, uint64(8+i), twoPhaseSchemaLayer(pkg))
			reader.RegisterLedgerClaim(pkg, claimID, obsID)
			reader.WithdrawClaim(pkg, claimID)
			sibling := scFact("instance_of",
				[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
				[]string{pkg + "#" + obsID}, pkg, claimID)
			reader.SetSpaceFacts(pkg, sibling)
			reader.SetEntityFacts(twoPhasePerson, sibling)
		}
		return cat, reader
	}
	collect := func(t *testing.T, cat domain.CatalogState, reader *twoPhaseReader) (domain.CollectedScope, []string) {
		t.Helper()
		var epochs []string
		reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
		req := twoPhaseRequest(twoPhasePerson)
		req.Budget.MaxRowsScanned = 7
		scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
		return scope, epochs
	}
	zeroCat, zeroReader := newReverseFixture(t, 0)
	fiveCat, fiveReader := newReverseFixture(t, 5)
	zero, zeroEpochs := collect(t, zeroCat, zeroReader)
	five, fiveEpochs := collect(t, fiveCat, fiveReader)
	twoPhaseAssertComplete(t, zero, twoPhasePerson)
	twoPhaseAssertComplete(t, five, twoPhasePerson)
	if zero.Usage.RowsRead != five.Usage.RowsRead ||
		zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
		zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
		t.Fatalf("withdrawal usage changed with sibling tombstones: zero=%+v five=%+v", zero.Usage, five.Usage)
	}
	if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
		t.Fatalf("withdrawal epochs changed: zero=%v five=%v", zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
	}
	if !slices.Equal(zeroEpochs, fiveEpochs) {
		t.Fatalf("withdrawal epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
	}
	if !slices.Equal(zeroReader.withdrawalLookups, fiveReader.withdrawalLookups) {
		t.Fatalf("withdrawal lookups changed: zero=%v five=%v", zeroReader.withdrawalLookups, fiveReader.withdrawalLookups)
	}
	if !slices.Equal(zeroReader.withdrawalExamined, fiveReader.withdrawalExamined) {
		t.Fatalf("withdrawal examined set changed: zero=%v five=%v",
			zeroReader.withdrawalExamined, fiveReader.withdrawalExamined)
	}
	for _, path := range append(slices.Clone(zeroEpochs), fiveEpochs...) {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch read: %q", path)
		}
	}
	for path := range five.Manifest.SpaceEpochs {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package epoch recorded: %q", path)
		}
	}
	for _, lookup := range fiveReader.withdrawalLookups {
		if strings.Contains(lookup, "sibling") {
			t.Fatalf("sibling withdrawal lookup leaked: %q", lookup)
		}
	}
	for _, examined := range fiveReader.withdrawalExamined {
		if strings.Contains(examined, "sibling") {
			t.Fatalf("sibling tombstone examined: %q", examined)
		}
	}
	for path := range fiveReader.OntologyCalls {
		if strings.HasPrefix(path, "/pkg") {
			t.Fatalf("unrelated package ontology read: %q", path)
		}
	}
	for _, scope := range []domain.CollectedScope{zero, five} {
		if len(scope.WithdrawnFacts) != 0 {
			t.Fatalf("unrelated sibling tombstones entered scope: %+v", scope.WithdrawnFacts)
		}
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
		twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Other")
		twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, five, &decoded)
	for i := 1; i <= 5; i++ {
		if bytes.Contains(wire, []byte(fmt.Sprintf("claim:sibling-%d", i))) {
			t.Fatalf("sibling tombstone %d leaked into serialized scope", i)
		}
	}

	t.Run("local_eligible_tombstone", func(t *testing.T) {
		t.Parallel()
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		})
		cat.Generation = 1
		cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
		personMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[twoPhasePerson] = personMeta
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.RegisterLedgerClaim(twoPhaseViewer, "claim:eligible-tombstone", "obs-eligible-tombstone")
		storage.WithdrawClaim(twoPhaseViewer, "claim:eligible-tombstone")
		withdrawn := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
			[]string{twoPhaseViewer + "#obs-eligible-tombstone"}, twoPhaseViewer, "claim:eligible-tombstone")
		storage.SetSpaceFacts(twoPhaseViewer, withdrawn)
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		reader.SetEntityFacts(twoPhaseTarget, withdrawn)
		reader.SetEntityFacts(twoPhasePerson, withdrawn)
		scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"),
			twoPhaseRequest(twoPhaseTarget, twoPhasePerson))
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, twoPhaseTarget, twoPhasePerson)
		if len(scope.Facts) != 0 || len(scope.WithdrawnFacts) != 1 ||
			scope.WithdrawnFacts[0].ClaimID != "claim:eligible-tombstone" {
			t.Fatalf("eligible tombstone scope facts=%d withdrawn=%+v", len(scope.Facts), scope.WithdrawnFacts)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "instance_of", twoPhaseTarget, twoPhasePerson).Status; got != domain.StatusWithdrawn {
			t.Fatalf("eligible tombstone status=%s, want WITHDRAWN", got)
		}
		if result.Status != domain.EvalComplete || !result.Publishable {
			t.Fatalf("eligible tombstone result status=%s publishable=%v, want complete publishable",
				result.Status, result.Publishable)
		}
	})

	t.Run("imported_alias_eligible_tombstone", func(t *testing.T) {
		t.Parallel()
		const schemaSpace, endpointA, endpointB = "/schema", "schema:endpoint-a", "schema:endpoint-b"
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
			schemaSpace:    scPublicSpace(schemaSpace),
		})
		cat.Generation = 1
		cat.EntityRegistry[endpointA] = scEntity(schemaSpace, endpointA, domain.VisibilityPublic)
		cat.EntityRegistry[endpointB] = scEntity(schemaSpace, endpointB, domain.VisibilityPublic)
		cat.EntityFootprints[endpointA] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
		cat.EntityFootprints[endpointB] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
		viewer := cat.Spaces[twoPhaseViewer]
		viewer.Imports = []domain.PackageImport{{
			SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts,
			PredicateAliases: map[string]string{"instance_of": "is_member"},
		}}
		cat.Spaces[twoPhaseViewer] = viewer
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
		storage.RegisterLedgerClaim(schemaSpace, "claim:alias-tombstone", "obs-alias-tombstone")
		storage.WithdrawClaim(schemaSpace, "claim:alias-tombstone")
		withdrawn := scFact("instance_of", []string{endpointA, endpointB}, []int{0, 1},
			[]string{schemaSpace + "#obs-alias-tombstone"}, schemaSpace, "claim:alias-tombstone")
		storage.SetSpaceFacts(schemaSpace, withdrawn)
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), twoPhaseRequest(endpointA, endpointB))
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, endpointA, endpointB)
		if len(scope.Facts) != 0 || len(scope.WithdrawnFacts) != 1 ||
			scope.WithdrawnFacts[0].Predicate != "is_member" {
			t.Fatalf("aliased tombstone scope facts=%d withdrawn=%+v", len(scope.Facts), scope.WithdrawnFacts)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "is_member", endpointA, endpointB).Status; got != domain.StatusWithdrawn {
			t.Fatalf("aliased tombstone status=%s, want WITHDRAWN", got)
		}
		if result.Status != domain.EvalComplete || !result.Publishable {
			t.Fatalf("aliased tombstone result status=%s publishable=%v, want complete publishable",
				result.Status, result.Publishable)
		}
	})

	t.Run("directory_viewer_reverse_tombstones", func(t *testing.T) {
		t.Parallel()
		newFixture := func(t *testing.T, siblings int) (domain.CatalogState, *twoPhaseReader) {
			t.Helper()
			viewerLedger := gpLedger(twoPhaseViewer)
			gpAddClaim(viewerLedger, "claim:scalar-person", "has_scalar", twoPhasePerson, "Person")
			gpAddClaim(viewerLedger, "claim:scalar-other", "has_scalar", twoPhasePerson, "Other")
			gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
			viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
			viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
			adj := domain.RebuildSpaceAdjacency(
				domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
			cat := twoPhaseCatalog(adj, twoPhaseViewer)
			cat = domain.SyncCatalogFootprint(cat, viewerState)
			if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
				meta.OwnerSpacePath = twoPhaseViewer
				cat.EntityRegistry[twoPhasePerson] = meta
			}
			reader := &twoPhaseReader{
				MemGraphReader:  NewMemGraphReader(),
				schemaBySubject: make(map[string][]domain.SignedFactRecord),
			}
			reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
			personScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-person"}, twoPhaseViewer, "claim:scalar-person")
			otherScalar := scFact("has_scalar", []string{twoPhasePerson, "Other"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-other"}, twoPhaseViewer, "claim:scalar-other")
			parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
				[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
			reader.SetSpaceFacts(twoPhaseViewer, personScalar, otherScalar)
			reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
			reader.SetEntityFacts(twoPhasePerson, personScalar, otherScalar, parent)
			for i := 1; i <= siblings; i++ {
				claimID, obsID := fmt.Sprintf("claim:sibling-%d", i), fmt.Sprintf("obs-sibling-%d", i)
				reader.RegisterLedgerClaim(twoPhaseViewer, claimID, obsID)
				reader.WithdrawClaim(twoPhaseViewer, claimID)
				sibling := scFact("instance_of",
					[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
					[]string{twoPhaseViewer + "#" + obsID}, twoPhaseViewer, claimID)
				reader.SetSpaceFacts(twoPhaseViewer, sibling)
				reader.SetEntityFacts(twoPhasePerson, sibling)
			}
			return cat, reader
		}
		collect := func(t *testing.T, cat domain.CatalogState, reader *twoPhaseReader) (domain.CollectedScope, []string) {
			t.Helper()
			var epochs []string
			reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
			req := twoPhaseRequest()
			req.Mode = domain.ScopeModeDirectory
			req.RootEntityIDs = nil
			req.Budget.MaxRowsScanned = 7
			scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
			return scope, epochs
		}
		zeroCat, zeroReader := newFixture(t, 0)
		fiveCat, fiveReader := newFixture(t, 5)
		zero, zeroEpochs := collect(t, zeroCat, zeroReader)
		five, fiveEpochs := collect(t, fiveCat, fiveReader)
		twoPhaseAssertComplete(t, zero, twoPhasePerson)
		twoPhaseAssertComplete(t, five, twoPhasePerson)
		if zero.Usage.RowsRead != five.Usage.RowsRead ||
			zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
			zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
			t.Fatalf("directory withdrawal usage changed: zero=%+v five=%+v", zero.Usage, five.Usage)
		}
		if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
			t.Fatalf("directory withdrawal epochs changed: zero=%v five=%v",
				zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
		}
		if !slices.Equal(zeroEpochs, fiveEpochs) {
			t.Fatalf("directory withdrawal epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
		}
		if !slices.Equal(zeroReader.withdrawalExamined, fiveReader.withdrawalExamined) {
			t.Fatalf("directory withdrawal examined set changed: zero=%v five=%v",
				zeroReader.withdrawalExamined, fiveReader.withdrawalExamined)
		}
		for _, examined := range fiveReader.withdrawalExamined {
			if strings.Contains(examined, "sibling") {
				t.Fatalf("directory sibling tombstone examined: %q", examined)
			}
		}
		for _, scope := range []domain.CollectedScope{zero, five} {
			if len(scope.WithdrawnFacts) != 0 {
				t.Fatalf("directory sibling tombstones entered scope: %+v", scope.WithdrawnFacts)
			}
			result := twoPhaseEvaluate(t, scope)
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Other")
			twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
		}
		var decoded domain.CollectedScope
		wire := twoPhaseWire(t, five, &decoded)
		for i := 1; i <= 5; i++ {
			if bytes.Contains(wire, []byte(fmt.Sprintf("claim:sibling-%d", i))) {
				t.Fatalf("directory sibling tombstone %d leaked into serialized scope", i)
			}
		}
	})

	t.Run("roots_fact_import_reverse_tombstones", func(t *testing.T) {
		t.Parallel()
		const importSpace = "/import"
		newFixture := func(t *testing.T, siblings int) (domain.CatalogState, *twoPhaseReader) {
			t.Helper()
			viewerLedger := gpLedger(twoPhaseViewer)
			gpAddClaim(viewerLedger, "claim:scalar-person", "has_scalar", twoPhasePerson, "Person")
			gpAddClaim(viewerLedger, "claim:scalar-other", "has_scalar", twoPhasePerson, "Other")
			gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
			viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
			viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
			adj := domain.RebuildSpaceAdjacency(
				domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
			cat := twoPhaseCatalog(adj, twoPhaseViewer)
			cat = domain.SyncCatalogFootprint(cat, viewerState)
			cat.Spaces[importSpace] = scPublicSpace(importSpace)
			importLedger := gpLedger(importSpace)
			gpAddClaim(importLedger, "claim:imported-scalar", "has_scalar", twoPhasePerson, "Imported")
			cat = domain.SyncCatalogFootprint(cat,
				gpState(t, importSpace, twoPhaseSchemaLayer(importSpace), importLedger))
			viewer := cat.Spaces[twoPhaseViewer]
			viewer.Imports = []domain.PackageImport{{
				SpacePath: importSpace, Mode: domain.ImportOntologyRulesAndFacts,
			}}
			cat.Spaces[twoPhaseViewer] = viewer
			if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
				meta.OwnerSpacePath = twoPhaseViewer
				cat.EntityRegistry[twoPhasePerson] = meta
			}
			reader := &twoPhaseReader{
				MemGraphReader:  NewMemGraphReader(),
				schemaBySubject: make(map[string][]domain.SignedFactRecord),
			}
			reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
			reader.SetSpaceOntology(importSpace, 8, twoPhaseSchemaLayer(importSpace))
			personScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-person"}, twoPhaseViewer, "claim:scalar-person")
			otherScalar := scFact("has_scalar", []string{twoPhasePerson, "Other"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-other"}, twoPhaseViewer, "claim:scalar-other")
			parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
				[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
			importedScalar := scFact("has_scalar", []string{twoPhasePerson, "Imported"}, []int{0},
				[]string{importSpace + "#obs-imported"}, importSpace, "claim:imported-scalar")
			reader.SetSpaceFacts(twoPhaseViewer, personScalar, otherScalar)
			reader.SetSpaceFacts(importSpace, importedScalar)
			reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
			reader.SetEntityFacts(twoPhasePerson, personScalar, otherScalar, importedScalar, parent)
			for i := 1; i <= siblings; i++ {
				claimID, obsID := fmt.Sprintf("claim:sibling-%d", i), fmt.Sprintf("obs-sibling-%d", i)
				reader.RegisterLedgerClaim(importSpace, claimID, obsID)
				reader.WithdrawClaim(importSpace, claimID)
				sibling := scFact("instance_of",
					[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
					[]string{importSpace + "#" + obsID}, importSpace, claimID)
				reader.SetSpaceFacts(importSpace, sibling)
				reader.SetEntityFacts(twoPhasePerson, sibling)
			}
			return cat, reader
		}
		collect := func(t *testing.T, cat domain.CatalogState, reader *twoPhaseReader) (domain.CollectedScope, []string) {
			t.Helper()
			var epochs []string
			reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
			req := twoPhaseRequest(twoPhasePerson)
			req.Budget.MaxRowsScanned = 10
			scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
			return scope, epochs
		}
		zeroCat, zeroReader := newFixture(t, 0)
		fiveCat, fiveReader := newFixture(t, 5)
		zero, zeroEpochs := collect(t, zeroCat, zeroReader)
		five, fiveEpochs := collect(t, fiveCat, fiveReader)
		twoPhaseAssertComplete(t, zero, twoPhasePerson)
		twoPhaseAssertComplete(t, five, twoPhasePerson)
		if zero.Usage.RowsRead != five.Usage.RowsRead ||
			zero.Usage.SchemaRowsRead != five.Usage.SchemaRowsRead ||
			zero.Usage.PayloadBytes != five.Usage.PayloadBytes {
			t.Fatalf("import withdrawal usage changed: zero=%+v five=%+v", zero.Usage, five.Usage)
		}
		if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
			t.Fatalf("import withdrawal epochs changed: zero=%v five=%v",
				zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
		}
		if !slices.Equal(zeroEpochs, fiveEpochs) {
			t.Fatalf("import withdrawal epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
		}
		if !slices.Equal(zeroReader.withdrawalExamined, fiveReader.withdrawalExamined) {
			t.Fatalf("import withdrawal examined set changed: zero=%v five=%v",
				zeroReader.withdrawalExamined, fiveReader.withdrawalExamined)
		}
		for _, examined := range fiveReader.withdrawalExamined {
			if strings.Contains(examined, "sibling") {
				t.Fatalf("import sibling tombstone examined: %q", examined)
			}
		}
		for _, scope := range []domain.CollectedScope{zero, five} {
			if len(scope.WithdrawnFacts) != 0 {
				t.Fatalf("import sibling tombstones entered scope: %+v", scope.WithdrawnFacts)
			}
			result := twoPhaseEvaluate(t, scope)
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Other")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Imported")
			twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
		}
		var decoded domain.CollectedScope
		wire := twoPhaseWire(t, five, &decoded)
		for i := 1; i <= 5; i++ {
			if bytes.Contains(wire, []byte(fmt.Sprintf("claim:sibling-%d", i))) {
				t.Fatalf("import sibling tombstone %d leaked into serialized scope", i)
			}
		}
	})

	t.Run("filtered_only_roots_local_tombstone", func(t *testing.T) {
		t.Parallel()
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		})
		cat.Generation = 1
		cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
		personMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[twoPhasePerson] = personMeta
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.RegisterLedgerClaim(twoPhaseViewer, "claim:eligible-tombstone", "obs-eligible-tombstone")
		storage.WithdrawClaim(twoPhaseViewer, "claim:eligible-tombstone")
		withdrawn := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
			[]string{twoPhaseViewer + "#obs-eligible-tombstone"}, twoPhaseViewer, "claim:eligible-tombstone")
		storage.SetSpaceFacts(twoPhaseViewer, withdrawn)
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		reader.SetEntityFacts(twoPhaseTarget, withdrawn)
		reader.SetEntityFacts(twoPhasePerson, withdrawn)
		adapter := &twoPhaseFilteredOnlyReader{inner: reader}
		assertFilteredOnlyContracts(t, adapter)
		scope := twoPhaseCollect(t, adapter, cat, userPrincipal("user:viewer"),
			twoPhaseRequest(twoPhaseTarget, twoPhasePerson))
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, twoPhaseTarget, twoPhasePerson)
		if len(scope.Facts) != 0 || len(scope.WithdrawnFacts) != 1 ||
			scope.WithdrawnFacts[0].ClaimID != "claim:eligible-tombstone" {
			t.Fatalf("filtered-only tombstone scope facts=%d withdrawn=%+v",
				len(scope.Facts), scope.WithdrawnFacts)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "instance_of", twoPhaseTarget, twoPhasePerson).Status; got != domain.StatusWithdrawn {
			t.Fatalf("filtered-only tombstone status=%s, want WITHDRAWN", got)
		}
		if result.Status != domain.EvalComplete || !result.Publishable {
			t.Fatalf("filtered-only tombstone result status=%s publishable=%v, want complete publishable",
				result.Status, result.Publishable)
		}
	})

	t.Run("filtered_only_imported_alias_tombstone", func(t *testing.T) {
		t.Parallel()
		const schemaSpace, endpointA, endpointB = "/schema", "schema:endpoint-a", "schema:endpoint-b"
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
			schemaSpace:    scPublicSpace(schemaSpace),
		})
		cat.Generation = 1
		cat.EntityRegistry[endpointA] = scEntity(schemaSpace, endpointA, domain.VisibilityPublic)
		cat.EntityRegistry[endpointB] = scEntity(schemaSpace, endpointB, domain.VisibilityPublic)
		cat.EntityFootprints[endpointA] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
		cat.EntityFootprints[endpointB] = []domain.FootprintEntry{{SpacePath: schemaSpace, LinkKind: domain.FootprintNative}}
		viewer := cat.Spaces[twoPhaseViewer]
		viewer.Imports = []domain.PackageImport{{
			SpacePath: schemaSpace, Mode: domain.ImportOntologyRulesAndFacts,
			PredicateAliases: map[string]string{"instance_of": "is_member"},
		}}
		cat.Spaces[twoPhaseViewer] = viewer
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.SetSpaceOntology(schemaSpace, 8, twoPhaseSchemaLayer(schemaSpace))
		storage.RegisterLedgerClaim(schemaSpace, "claim:alias-tombstone", "obs-alias-tombstone")
		storage.WithdrawClaim(schemaSpace, "claim:alias-tombstone")
		withdrawn := scFact("instance_of", []string{endpointA, endpointB}, []int{0, 1},
			[]string{schemaSpace + "#obs-alias-tombstone"}, schemaSpace, "claim:alias-tombstone")
		storage.SetSpaceFacts(schemaSpace, withdrawn)
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		adapter := &twoPhaseFilteredOnlyReader{inner: reader}
		assertFilteredOnlyContracts(t, adapter)
		scope := twoPhaseCollect(t, adapter, cat, userPrincipal("user:viewer"),
			twoPhaseRequest(endpointA, endpointB))
		result := twoPhaseEvaluate(t, scope)
		twoPhaseAssertComplete(t, scope, endpointA, endpointB)
		if len(scope.Facts) != 0 || len(scope.WithdrawnFacts) != 1 ||
			scope.WithdrawnFacts[0].Predicate != "is_member" {
			t.Fatalf("filtered-only aliased tombstone scope facts=%d withdrawn=%+v",
				len(scope.Facts), scope.WithdrawnFacts)
		}
		if got := domain.QueryFactStatus(*result.Snapshot, "is_member", endpointA, endpointB).Status; got != domain.StatusWithdrawn {
			t.Fatalf("filtered-only aliased tombstone status=%s, want WITHDRAWN", got)
		}
		if result.Status != domain.EvalComplete || !result.Publishable {
			t.Fatalf("filtered-only aliased tombstone result status=%s publishable=%v, want complete publishable",
				result.Status, result.Publishable)
		}
	})

	t.Run("filtered_only_directory_reverse_tombstones", func(t *testing.T) {
		t.Parallel()
		newFixture := func(t *testing.T, siblings int) (domain.CatalogState, *twoPhaseFilteredOnlyReader, *twoPhaseReader) {
			t.Helper()
			viewerLedger := gpLedger(twoPhaseViewer)
			gpAddClaim(viewerLedger, "claim:scalar-person", "has_scalar", twoPhasePerson, "Person")
			gpAddClaim(viewerLedger, "claim:scalar-other", "has_scalar", twoPhasePerson, "Other")
			gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
			viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
			viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
			adj := domain.RebuildSpaceAdjacency(
				domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
			cat := twoPhaseCatalog(adj, twoPhaseViewer)
			cat = domain.SyncCatalogFootprint(cat, viewerState)
			if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
				meta.OwnerSpacePath = twoPhaseViewer
				cat.EntityRegistry[twoPhasePerson] = meta
			}
			reader := &twoPhaseReader{
				MemGraphReader:  NewMemGraphReader(),
				schemaBySubject: make(map[string][]domain.SignedFactRecord),
			}
			reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
			personScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-person"}, twoPhaseViewer, "claim:scalar-person")
			otherScalar := scFact("has_scalar", []string{twoPhasePerson, "Other"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-other"}, twoPhaseViewer, "claim:scalar-other")
			parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
				[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
			reader.SetSpaceFacts(twoPhaseViewer, personScalar, otherScalar)
			reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
			reader.SetEntityFacts(twoPhasePerson, personScalar, otherScalar, parent)
			for i := 1; i <= siblings; i++ {
				claimID, obsID := fmt.Sprintf("claim:sibling-%d", i), fmt.Sprintf("obs-sibling-%d", i)
				reader.RegisterLedgerClaim(twoPhaseViewer, claimID, obsID)
				reader.WithdrawClaim(twoPhaseViewer, claimID)
				sibling := scFact("instance_of",
					[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
					[]string{twoPhaseViewer + "#" + obsID}, twoPhaseViewer, claimID)
				reader.SetSpaceFacts(twoPhaseViewer, sibling)
				reader.SetEntityFacts(twoPhasePerson, sibling)
			}
			adapter := &twoPhaseFilteredOnlyReader{inner: reader}
			assertFilteredOnlyContracts(t, adapter)
			return cat, adapter, reader
		}
		collect := func(t *testing.T, cat domain.CatalogState, adapter *twoPhaseFilteredOnlyReader,
			reader *twoPhaseReader) (domain.CollectedScope, []string) {
			t.Helper()
			var epochs []string
			reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
			req := twoPhaseRequest()
			req.Mode = domain.ScopeModeDirectory
			req.RootEntityIDs = nil
			req.Budget.MaxRowsScanned = 7
			scope := twoPhaseCollect(t, adapter, cat, userPrincipal("user:viewer"), req)
			return scope, epochs
		}
		zeroCat, zeroAdapter, zeroReader := newFixture(t, 0)
		fiveCat, fiveAdapter, fiveReader := newFixture(t, 5)
		zero, zeroEpochs := collect(t, zeroCat, zeroAdapter, zeroReader)
		five, fiveEpochs := collect(t, fiveCat, fiveAdapter, fiveReader)
		twoPhaseAssertComplete(t, zero, twoPhasePerson)
		twoPhaseAssertComplete(t, five, twoPhasePerson)
		if zero.Usage != five.Usage {
			t.Fatalf("filtered-only directory usage changed: zero=%+v five=%+v", zero.Usage, five.Usage)
		}
		if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
			t.Fatalf("filtered-only directory epochs changed: zero=%v five=%v",
				zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
		}
		if !slices.Equal(zeroEpochs, fiveEpochs) {
			t.Fatalf("filtered-only directory epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
		}
		if !slices.Equal(zeroReader.withdrawalExamined, fiveReader.withdrawalExamined) {
			t.Fatalf("filtered-only directory examined changed: zero=%v five=%v",
				zeroReader.withdrawalExamined, fiveReader.withdrawalExamined)
		}
		for _, examined := range fiveReader.withdrawalExamined {
			if strings.Contains(examined, "sibling") {
				t.Fatalf("filtered-only directory sibling examined: %q", examined)
			}
		}
		for _, scope := range []domain.CollectedScope{zero, five} {
			if len(scope.WithdrawnFacts) != 0 {
				t.Fatalf("filtered-only directory tombstones entered scope: %+v", scope.WithdrawnFacts)
			}
			result := twoPhaseEvaluate(t, scope)
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Other")
			twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
		}
	})

	t.Run("filtered_only_roots_import_reverse_tombstones", func(t *testing.T) {
		t.Parallel()
		const importSpace = "/import"
		newFixture := func(t *testing.T, siblings int) (domain.CatalogState, *twoPhaseFilteredOnlyReader, *twoPhaseReader) {
			t.Helper()
			viewerLedger := gpLedger(twoPhaseViewer)
			gpAddClaim(viewerLedger, "claim:scalar-person", "has_scalar", twoPhasePerson, "Person")
			gpAddClaim(viewerLedger, "claim:scalar-other", "has_scalar", twoPhasePerson, "Other")
			gpAddClaim(viewerLedger, "claim:parent", "subtype_of", twoPhasePerson, twoPhaseParent)
			viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
			viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
			adj := domain.RebuildSpaceAdjacency(
				domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
			cat := twoPhaseCatalog(adj, twoPhaseViewer)
			cat = domain.SyncCatalogFootprint(cat, viewerState)
			cat.Spaces[importSpace] = scPublicSpace(importSpace)
			importLedger := gpLedger(importSpace)
			gpAddClaim(importLedger, "claim:imported-scalar", "has_scalar", twoPhasePerson, "Imported")
			cat = domain.SyncCatalogFootprint(cat,
				gpState(t, importSpace, twoPhaseSchemaLayer(importSpace), importLedger))
			viewer := cat.Spaces[twoPhaseViewer]
			viewer.Imports = []domain.PackageImport{{
				SpacePath: importSpace, Mode: domain.ImportOntologyRulesAndFacts,
			}}
			cat.Spaces[twoPhaseViewer] = viewer
			if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
				meta.OwnerSpacePath = twoPhaseViewer
				cat.EntityRegistry[twoPhasePerson] = meta
			}
			reader := &twoPhaseReader{
				MemGraphReader:  NewMemGraphReader(),
				schemaBySubject: make(map[string][]domain.SignedFactRecord),
			}
			reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
			reader.SetSpaceOntology(importSpace, 8, twoPhaseSchemaLayer(importSpace))
			personScalar := scFact("has_scalar", []string{twoPhasePerson, "Person"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-person"}, twoPhaseViewer, "claim:scalar-person")
			otherScalar := scFact("has_scalar", []string{twoPhasePerson, "Other"}, []int{0},
				[]string{twoPhaseViewer + "#obs-scalar-other"}, twoPhaseViewer, "claim:scalar-other")
			parent := scFact("subtype_of", []string{twoPhasePerson, twoPhaseParent}, []int{0, 1},
				[]string{twoPhaseViewer + "#obs-parent"}, twoPhaseViewer, "claim:parent")
			importedScalar := scFact("has_scalar", []string{twoPhasePerson, "Imported"}, []int{0},
				[]string{importSpace + "#obs-imported"}, importSpace, "claim:imported-scalar")
			reader.SetSpaceFacts(twoPhaseViewer, personScalar, otherScalar)
			reader.SetSpaceFacts(importSpace, importedScalar)
			reader.schemaBySubject[twoPhasePerson] = []domain.SignedFactRecord{parent}
			reader.SetEntityFacts(twoPhasePerson, personScalar, otherScalar, importedScalar, parent)
			for i := 1; i <= siblings; i++ {
				claimID, obsID := fmt.Sprintf("claim:sibling-%d", i), fmt.Sprintf("obs-sibling-%d", i)
				reader.RegisterLedgerClaim(importSpace, claimID, obsID)
				reader.WithdrawClaim(importSpace, claimID)
				sibling := scFact("instance_of",
					[]string{fmt.Sprintf("person:sibling-%d", i), twoPhasePerson}, []int{0, 1},
					[]string{importSpace + "#" + obsID}, importSpace, claimID)
				reader.SetSpaceFacts(importSpace, sibling)
				reader.SetEntityFacts(twoPhasePerson, sibling)
			}
			adapter := &twoPhaseFilteredOnlyReader{inner: reader}
			assertFilteredOnlyContracts(t, adapter)
			return cat, adapter, reader
		}
		collect := func(t *testing.T, cat domain.CatalogState, adapter *twoPhaseFilteredOnlyReader,
			reader *twoPhaseReader) (domain.CollectedScope, []string) {
			t.Helper()
			var epochs []string
			reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
			req := twoPhaseRequest(twoPhasePerson)
			req.Budget.MaxRowsScanned = 10
			scope := twoPhaseCollect(t, adapter, cat, userPrincipal("user:viewer"), req)
			return scope, epochs
		}
		zeroCat, zeroAdapter, zeroReader := newFixture(t, 0)
		fiveCat, fiveAdapter, fiveReader := newFixture(t, 5)
		zero, zeroEpochs := collect(t, zeroCat, zeroAdapter, zeroReader)
		five, fiveEpochs := collect(t, fiveCat, fiveAdapter, fiveReader)
		twoPhaseAssertComplete(t, zero, twoPhasePerson)
		twoPhaseAssertComplete(t, five, twoPhasePerson)
		if zero.Usage != five.Usage {
			t.Fatalf("filtered-only import usage changed: zero=%+v five=%+v", zero.Usage, five.Usage)
		}
		if !maps.Equal(zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs) {
			t.Fatalf("filtered-only import epochs changed: zero=%v five=%v",
				zero.Manifest.SpaceEpochs, five.Manifest.SpaceEpochs)
		}
		if !slices.Equal(zeroEpochs, fiveEpochs) {
			t.Fatalf("filtered-only import epoch reads changed: zero=%v five=%v", zeroEpochs, fiveEpochs)
		}
		if !slices.Equal(zeroReader.withdrawalExamined, fiveReader.withdrawalExamined) {
			t.Fatalf("filtered-only import examined changed: zero=%v five=%v",
				zeroReader.withdrawalExamined, fiveReader.withdrawalExamined)
		}
		for _, examined := range fiveReader.withdrawalExamined {
			if strings.Contains(examined, "sibling") {
				t.Fatalf("filtered-only import sibling examined: %q", examined)
			}
		}
		for _, scope := range []domain.CollectedScope{zero, five} {
			if len(scope.WithdrawnFacts) != 0 {
				t.Fatalf("filtered-only import tombstones entered scope: %+v", scope.WithdrawnFacts)
			}
			result := twoPhaseEvaluate(t, scope)
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Other")
			twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Imported")
			twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
		}
	})

	t.Run("legacy_history_requires_filtered_route", func(t *testing.T) {
		t.Parallel()
		cat := scCatalogWithEntities(map[string]domain.SpaceNode{
			"/":            scPublicSpace("/"),
			twoPhaseViewer: scPublicSpace(twoPhaseViewer),
		})
		cat.Generation = 1
		cat.EntityRegistry[twoPhaseTarget] = scEntity(twoPhaseViewer, twoPhaseTarget, domain.VisibilityPublic)
		personMeta := scEntity(twoPhaseViewer, twoPhasePerson, domain.VisibilityPublic)
		personMeta.ObjectKind = domain.ObjectKindType
		cat.EntityRegistry[twoPhasePerson] = personMeta
		storage := NewMemGraphReader()
		storage.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
		storage.RegisterLedgerClaim(twoPhaseViewer, "claim:legacy-tombstone", "obs-legacy-tombstone")
		storage.WithdrawClaim(twoPhaseViewer, "claim:legacy-tombstone")
		withdrawn := scFact("instance_of", []string{twoPhaseTarget, twoPhasePerson}, []int{0, 1},
			[]string{twoPhaseViewer + "#obs-legacy-tombstone"}, twoPhaseViewer, "claim:legacy-tombstone")
		storage.SetSpaceFacts(twoPhaseViewer, withdrawn)
		reader := &twoPhaseReader{
			MemGraphReader:  storage,
			schemaBySubject: make(map[string][]domain.SignedFactRecord),
		}
		reader.SetEntityFacts(twoPhaseTarget, withdrawn)
		reader.SetEntityFacts(twoPhasePerson, withdrawn)
		adapter := &twoPhaseLegacyHistoryReader{inner: reader}
		var _ domain.WithdrawalHistoryReader = adapter
		if _, ok := any(adapter).(domain.TwoPhaseWithdrawalHistoryReader); ok {
			t.Fatal("legacy-history adapter unexpectedly exposes filtered entity history")
		}
		if _, ok := any(adapter).(domain.TwoPhaseWithdrawalSpaceHistoryReader); ok {
			t.Fatal("legacy-history adapter unexpectedly exposes filtered space history")
		}
		_, err := domain.CollectEvalScope(adapter, cat, userPrincipal("user:viewer"),
			twoPhaseRequest(twoPhaseTarget, twoPhasePerson))
		if !errors.Is(err, domain.ErrIncompatibleTwoPhaseReader) {
			t.Fatalf("legacy-history adapter error=%v, want ErrIncompatibleTwoPhaseReader", err)
		}
	})
}

func TestTwoPhaseScope_QC001_ReverseIncidenceLookupIndependent(t *testing.T) {
	t.Parallel()
	const ordinary = "/ordinary"
	for _, directory := range []bool{false, true} {
		name := "roots"
		if directory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			zeroCat := twoPhaseSamePackageCatalog(t, 0, ordinary)
			thousandCat := twoPhaseSamePackageCatalog(t, 1000, ordinary)
			if got := len(thousandCat.EntityFactIndex[twoPhasePerson]) -
				len(zeroCat.EntityFactIndex[twoPhasePerson]); got != 1000 {
				t.Fatalf("reverse bindings added=%d, want 1000", got)
			}
			collect := func(t *testing.T, cat domain.CatalogState) (domain.CollectedScope, []string, *twoPhaseReader) {
				t.Helper()
				reader := twoPhaseSamePackageReader(t, 0, ordinary)
				var epochs []string
				reader.OnEpochRead = func(path string) { epochs = append(epochs, path) }
				req := twoPhaseRequest(twoPhasePerson)
				if directory {
					req = twoPhaseRequest()
					req.Mode = domain.ScopeModeDirectory
					req.RootEntityIDs = nil
				}
				req.Budget.MaxRowsScanned = 7
				scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
				return scope, epochs, reader
			}
			zero, zeroEpochs, zeroReader := collect(t, zeroCat)
			thousand, thousandEpochs, thousandReader := collect(t, thousandCat)
			twoPhaseAssertComplete(t, zero, twoPhasePerson)
			twoPhaseAssertComplete(t, thousand, twoPhasePerson)
			if zero.Usage != thousand.Usage {
				t.Fatalf("usage changed with 1000 reverse bindings: zero=%+v thousand=%+v",
					zero.Usage, thousand.Usage)
			}
			if !maps.Equal(zero.Manifest.SpaceEpochs, thousand.Manifest.SpaceEpochs) {
				t.Fatalf("epochs changed with 1000 reverse bindings: zero=%v thousand=%v",
					zero.Manifest.SpaceEpochs, thousand.Manifest.SpaceEpochs)
			}
			if !slices.Equal(zeroEpochs, thousandEpochs) {
				t.Fatalf("epoch reads changed with 1000 reverse bindings: zero=%v thousand=%v",
					zeroEpochs, thousandEpochs)
			}
			if zeroReader.locatorLookupCount == 0 || thousandReader.locatorLookupCount == 0 {
				t.Fatalf("business locator lookup not observed: zero=%d thousand=%d",
					zeroReader.locatorLookupCount, thousandReader.locatorLookupCount)
			}
			if zeroReader.locatorLookupCount != thousandReader.locatorLookupCount {
				t.Fatalf("business locator lookup count changed: zero=%d thousand=%d",
					zeroReader.locatorLookupCount, thousandReader.locatorLookupCount)
			}
			if !slices.Equal(zeroReader.locatorLookupCalls, thousandReader.locatorLookupCalls) {
				t.Fatalf("business locator lookup calls changed: zero=%v thousand=%v",
					zeroReader.locatorLookupCalls, thousandReader.locatorLookupCalls)
			}
			for _, reader := range []*twoPhaseReader{zeroReader, thousandReader} {
				for _, id := range reader.locatorLookupCalls {
					if strings.Contains(id, "sibling") {
						t.Fatalf("reverse sibling entity passed to business lookup: %q", id)
					}
				}
				for _, loc := range reader.locatorCalls {
					if strings.Contains(loc.ClaimID, "sibling") {
						t.Fatalf("reverse sibling locator passed to business read: %+v", loc)
					}
					if !twoPhaseBusinessPredicate(loc.Predicate) {
						t.Fatalf("schema locator passed to business read: %+v", loc)
					}
				}
				for path := range reader.SpaceFactCalls {
					if strings.HasPrefix(path, "/pkg") {
						t.Fatalf("unrelated package space fact read: %q", path)
					}
				}
			}
			for _, path := range append(slices.Clone(zeroEpochs), thousandEpochs...) {
				if strings.HasPrefix(path, "/pkg") {
					t.Fatalf("unrelated package epoch read: %q", path)
				}
			}
			for path := range thousand.Manifest.SpaceEpochs {
				if strings.HasPrefix(path, "/pkg") {
					t.Fatalf("unrelated package epoch recorded: %q", path)
				}
			}
			for _, scope := range []domain.CollectedScope{zero, thousand} {
				result := twoPhaseEvaluate(t, scope)
				twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Person")
				twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "External")
				twoPhaseAssertSupported(t, result, "subtype_of", twoPhasePerson, twoPhaseParent)
			}
		})
	}
}

func TestTwoPhaseScope_QC016_ProjectedForeignCase(t *testing.T) {
	t.Parallel()
	const ordinary, caseA = "/ordinary", "case-A"
	viewerLedger := gpLedger(twoPhaseViewer)
	gpAddClaim(viewerLedger, "claim:local-case", "has_scalar", twoPhasePerson, "Local Case A")
	viewerLayer := twoPhaseSchemaLayer(twoPhaseViewer)
	viewerState := gpState(t, twoPhaseViewer, viewerLayer, viewerLedger)
	adj := domain.RebuildSpaceAdjacency(
		domain.ResolveEffectiveOntology(nil, viewerLayer, nil, ""), viewerState)
	cat := twoPhaseCatalog(adj, twoPhaseViewer)
	cat = domain.SyncCatalogFootprint(cat, viewerState)
	cat.Spaces[ordinary] = scPublicSpace(ordinary)
	ordinaryLedger := gpLedger(ordinary)
	gpAddClaim(ordinaryLedger, "claim:external-case", "has_scalar", twoPhasePerson, "External Case A")
	gpAddClaim(ordinaryLedger, "claim:external-global", "has_scalar", twoPhasePerson, "External Global")
	cat = domain.SyncCatalogFootprint(cat,
		gpState(t, ordinary, twoPhaseSchemaLayer(ordinary), ordinaryLedger))
	if meta, ok := cat.EntityRegistry[twoPhasePerson]; ok {
		meta.OwnerSpacePath = twoPhaseViewer
		cat.EntityRegistry[twoPhasePerson] = meta
	}
	reader := &twoPhaseReader{
		MemGraphReader:  NewMemGraphReader(),
		schemaBySubject: make(map[string][]domain.SignedFactRecord),
	}
	reader.SetSpaceOntology(twoPhaseViewer, 7, twoPhaseSchemaLayer(twoPhaseViewer))
	reader.SetSpaceOntology(ordinary, 8, twoPhaseSchemaLayer(ordinary))
	localCase := scFact("has_scalar", []string{twoPhasePerson, "Local Case A"}, []int{0},
		[]string{twoPhaseViewer + "#obs-local-case"}, twoPhaseViewer, "claim:local-case")
	localCase.CaseID = caseA
	externalCase := scFact("has_scalar", []string{twoPhasePerson, "External Case A"}, []int{0},
		[]string{ordinary + "#obs-external-case"}, ordinary, "claim:external-case")
	externalCase.CaseID = caseA
	externalGlobal := scFact("has_scalar", []string{twoPhasePerson, "External Global"}, []int{0},
		[]string{ordinary + "#obs-external-global"}, ordinary, "claim:external-global")
	reader.SetSpaceFacts(twoPhaseViewer, localCase)
	reader.SetSpaceFacts(ordinary, externalCase, externalGlobal)
	reader.SetEntityFacts(twoPhasePerson, localCase, externalCase, externalGlobal)
	req := twoPhaseRequest(twoPhasePerson)
	req.CaseID = caseA
	req.Budget.MaxRowsScanned = 32
	scope := twoPhaseCollect(t, reader, cat, userPrincipal("user:viewer"), req)
	twoPhaseAssertComplete(t, scope, twoPhasePerson)
	result := twoPhaseEvaluate(t, scope)
	twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "Local Case A")
	twoPhaseAssertSupported(t, result, "has_scalar", twoPhasePerson, "External Global")
	if got := domain.QueryFactStatus(*result.Snapshot, "has_scalar", twoPhasePerson, "External Case A").Status; got != domain.StatusUnknown {
		t.Fatalf("external case-A scalar status=%s, want UNKNOWN", got)
	}
	for _, fact := range scope.Facts {
		if fact.ClaimID == "claim:external-case" {
			t.Fatalf("external case-A fact entered serialized scope: %+v", fact)
		}
	}
	var decoded domain.CollectedScope
	wire := twoPhaseWire(t, scope, &decoded)
	for _, leaked := range []string{"External Case A", "claim:external-case", ordinary + "#obs-external-case"} {
		if bytes.Contains(wire, []byte(leaked)) {
			t.Fatalf("external case-A evidence %q leaked into serialized scope", leaked)
		}
	}
	for _, gotCase := range reader.locatorCaseCalls[ordinary] {
		if gotCase != "" {
			t.Fatalf("external projected lookup received case ID %q, want empty", gotCase)
		}
	}
	if len(reader.locatorCaseCalls[ordinary]) == 0 {
		t.Fatalf("expected projected lookup for external origin %q", ordinary)
	}
	if !slices.Contains(reader.locatorCaseCalls[twoPhaseViewer], caseA) {
		t.Fatalf("local projected lookup case IDs=%v, want %q", reader.locatorCaseCalls[twoPhaseViewer], caseA)
	}
}
