package domain_test

import (
	"bytes"
	"encoding/json"
	"fmt"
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

// Remove this switch and its guards when the implementation worker enables the assertions.
// Keep it as a variable so static analysis still checks the pending assertions.
var twoPhaseImplementationPending = true

type twoPhaseReader struct {
	*MemGraphReader
	schemaBySubject   map[string][]domain.SignedFactRecord
	schemaLookups     []string
	schemaLimits      []domain.ReadLimits
	schemaRowsScanned int
	withdrawalLookups []string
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

func (r *twoPhaseReader) ReadWithdrawnEntityFacts(ids []string) ([]domain.SignedFactRecord, error) {
	r.withdrawalLookups = append(r.withdrawalLookups, ids...)
	return r.MemGraphReader.ReadWithdrawnEntityFacts(ids)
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
	}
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
	}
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
	}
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

			if twoPhaseImplementationPending {
				t.Skip("pending implementation in next worker")
			}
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
	}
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
	}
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

	if twoPhaseImplementationPending {
		t.Skip("pending implementation in next worker")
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
