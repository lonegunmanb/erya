package domain_test

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// MemNeighborCall records a BatchReadEntityNeighbors invocation.
type MemNeighborCall struct {
	EntityIDs []string
	MaxEdges  int
}

// MemFactCall records a BatchReadEntityFacts invocation.
type MemFactCall struct {
	EntityIDs []string
	MaxFacts  int
}

// MemOntologyEntry pairs a space epoch with its ontology layer.
type MemOntologyEntry struct {
	Epoch uint64
	Layer domain.OntologyLayer
}

// MemBudgetCall records a request-bound reader invocation and its limits.
type MemBudgetCall struct {
	Method    string
	EntityIDs []string
	SpacePath string
	Limits    domain.ReadLimits
}

// MemGraphReader is an in-memory BoundedGraphReader test double shared by
// scope collector, union evaluation and preview tests.
type MemGraphReader struct {
	EpochOntology  map[string]MemOntologyEntry
	NeighborEdges  map[string][]domain.EntityNeighborEdge
	EntityFacts    map[string][]domain.SignedFactRecord
	SpaceFacts     map[string][]domain.SignedFactRecord
	NeighborCalls  []MemNeighborCall
	FactCalls      []MemFactCall
	BudgetCalls    []MemBudgetCall
	SpaceFactCalls map[string]int
	OntologyCalls  map[string]int
	Ledgers        map[string]domain.SpaceLedger
	OnEpochRead    func(spacePath string)
	FailMethod     string
	FailErr        error
	IgnoreBudget   bool
}

// NewMemGraphReader returns an initialized in-memory graph reader.
func NewMemGraphReader() *MemGraphReader {
	return &MemGraphReader{
		EpochOntology:  make(map[string]MemOntologyEntry),
		NeighborEdges:  make(map[string][]domain.EntityNeighborEdge),
		EntityFacts:    make(map[string][]domain.SignedFactRecord),
		SpaceFacts:     make(map[string][]domain.SignedFactRecord),
		SpaceFactCalls: make(map[string]int),
		OntologyCalls:  make(map[string]int),
		Ledgers:        make(map[string]domain.SpaceLedger),
	}
}

// SetSpaceOntology registers the epoch and ontology layer for a space.
func (r *MemGraphReader) SetSpaceOntology(spacePath string, epoch uint64, layer domain.OntologyLayer) {
	r.EpochOntology[spacePath] = MemOntologyEntry{Epoch: epoch, Layer: layer}
}

// SetNeighbors registers the outgoing neighbor edges of an entity.
func (r *MemGraphReader) SetNeighbors(entityID string, edges ...domain.EntityNeighborEdge) {
	r.NeighborEdges[entityID] = append(r.NeighborEdges[entityID], edges...)
}

// SetEntityFacts registers facts associated with an entity.
func (r *MemGraphReader) SetEntityFacts(entityID string, facts ...domain.SignedFactRecord) {
	r.EntityFacts[entityID] = append(r.EntityFacts[entityID], facts...)
}

// SetSpaceFacts registers facts stored in a space.
func (r *MemGraphReader) SetSpaceFacts(spacePath string, facts ...domain.SignedFactRecord) {
	r.SpaceFacts[spacePath] = append(r.SpaceFacts[spacePath], facts...)
}

// FailOn makes the named reader method return err.
func (r *MemGraphReader) FailOn(method string, err error) {
	r.FailMethod = method
	r.FailErr = err
}

func (r *MemGraphReader) ensureMaps() {
	if r.EpochOntology == nil {
		r.EpochOntology = make(map[string]MemOntologyEntry)
	}
	if r.NeighborEdges == nil {
		r.NeighborEdges = make(map[string][]domain.EntityNeighborEdge)
	}
	if r.EntityFacts == nil {
		r.EntityFacts = make(map[string][]domain.SignedFactRecord)
	}
	if r.SpaceFacts == nil {
		r.SpaceFacts = make(map[string][]domain.SignedFactRecord)
	}
	if r.SpaceFactCalls == nil {
		r.SpaceFactCalls = make(map[string]int)
	}
	if r.OntologyCalls == nil {
		r.OntologyCalls = make(map[string]int)
	}
	if r.Ledgers == nil {
		r.Ledgers = make(map[string]domain.SpaceLedger)
	}
}

// ReadSpaceEpoch implements domain.SpaceEpochReader without loading ontology.
func (r *MemGraphReader) ReadSpaceEpoch(spacePath string) (uint64, error) {
	r.ensureMaps()
	if r.FailMethod == "ReadSpaceEpoch" {
		return 0, r.FailErr
	}
	if r.OnEpochRead != nil {
		r.OnEpochRead(spacePath)
	}
	return r.EpochOntology[spacePath].Epoch, nil
}

func memLedgerAuthor() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:test"}
}

// RegisterLedgerClaim records an active source-qualified claim and observation in a space ledger.
func (r *MemGraphReader) RegisterLedgerClaim(spacePath, claimID, obsID string) {
	r.ensureMaps()
	ledger, ok := r.Ledgers[spacePath]
	if !ok {
		ledger = domain.NewSpaceLedger()
	}
	author := memLedgerAuthor()
	ledger.Observations[obsID] = domain.Observation{
		ID: obsID, SpacePath: spacePath, SourceID: "src:" + obsID,
		SourceKind: domain.SourceFirsthandWitness, Excerpt: "evidence " + obsID,
		Seq: 1, Author: author,
	}
	ledger.Claims[claimID] = domain.Claim{
		ID: claimID, ObsID: obsID, Predicate: "related",
		Polarity: domain.PolarityPositive, Seq: 1, Author: author,
	}
	r.Ledgers[spacePath] = ledger
}

// WithdrawClaim tombstones a source-qualified claim in its space ledger.
func (r *MemGraphReader) WithdrawClaim(originSpacePath, claimID string) {
	r.ensureMaps()
	ledger, ok := r.Ledgers[originSpacePath]
	if !ok {
		ledger = domain.NewSpaceLedger()
	}
	next, err := domain.AppendTombstone(ledger, domain.Tombstone{
		ID: "tombstone-" + claimID, TargetKind: domain.TargetClaim, TargetID: claimID,
		Reason: "withdrawn in test", Seq: 2, Author: memLedgerAuthor(),
	})
	if err != nil {
		panic(err)
	}
	r.Ledgers[originSpacePath] = next
}

func (r *MemGraphReader) claimActive(originSpacePath, claimID string) bool {
	if claimID == "" {
		return true
	}
	ledger, ok := r.Ledgers[originSpacePath]
	if !ok {
		return true
	}
	if _, registered := ledger.Claims[claimID]; !registered {
		return true
	}
	return domain.IsClaimActive(ledger, claimID, 0)
}

func (r *MemGraphReader) activeEdges(edges []domain.EntityNeighborEdge) []domain.EntityNeighborEdge {
	kept := make([]domain.EntityNeighborEdge, 0, len(edges))
	for _, edge := range edges {
		if r.claimActive(edge.OriginSpacePath, edge.ClaimID) {
			kept = append(kept, edge)
		}
	}
	return kept
}

func (r *MemGraphReader) activeFacts(facts []domain.SignedFactRecord) []domain.SignedFactRecord {
	kept := make([]domain.SignedFactRecord, 0, len(facts))
	for _, fact := range facts {
		if r.claimActive(fact.OriginSpacePath, fact.ClaimID) {
			kept = append(kept, fact)
		}
	}
	return kept
}

func (r *MemGraphReader) withdrawnFacts(facts []domain.SignedFactRecord) []domain.SignedFactRecord {
	kept := make([]domain.SignedFactRecord, 0, len(facts))
	for _, fact := range facts {
		if !r.claimActive(fact.OriginSpacePath, fact.ClaimID) {
			kept = append(kept, fact)
		}
	}
	return kept
}

// ReadWithdrawnEntityFacts implements domain.WithdrawalHistoryReader.
func (r *MemGraphReader) ReadWithdrawnEntityFacts(entityIDs []string) ([]domain.SignedFactRecord, error) {
	r.ensureMaps()
	if r.FailMethod == "ReadWithdrawnEntityFacts" {
		return nil, r.FailErr
	}
	out := make([]domain.SignedFactRecord, 0)
	for _, id := range entityIDs {
		out = append(out, r.withdrawnFacts(r.EntityFacts[id])...)
	}
	return out, nil
}

// ReadWithdrawnSpaceFacts implements domain.WithdrawalHistoryReader.
func (r *MemGraphReader) ReadWithdrawnSpaceFacts(spacePath string) ([]domain.SignedFactRecord, error) {
	r.ensureMaps()
	if r.FailMethod == "ReadWithdrawnSpaceFacts" {
		return nil, r.FailErr
	}
	return r.withdrawnFacts(r.SpaceFacts[spacePath]), nil
}

func (r *MemGraphReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	r.ensureMaps()
	r.OntologyCalls[spacePath]++
	if r.FailMethod == "ReadSpaceEpochAndOntology" {
		return 0, domain.OntologyLayer{}, r.FailErr
	}
	entry, ok := r.EpochOntology[spacePath]
	if !ok {
		return 0, domain.NewOntologyLayer(), nil
	}
	return entry.Epoch, entry.Layer.Clone(), nil
}

func (r *MemGraphReader) BatchReadEntityNeighbors(
	entityIDs []string,
	maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	r.ensureMaps()
	r.NeighborCalls = append(r.NeighborCalls, MemNeighborCall{
		EntityIDs: slices.Clone(entityIDs),
		MaxEdges:  maxEdges,
	})
	if r.FailMethod == "BatchReadEntityNeighbors" {
		return nil, 0, false, r.FailErr
	}
	all := make([]domain.EntityNeighborEdge, 0)
	for _, id := range entityIDs {
		all = append(all, r.NeighborEdges[id]...)
	}
	all = r.activeEdges(all)
	rows := len(all)
	if maxEdges >= 0 && len(all) > maxEdges {
		return all[:maxEdges], rows, true, nil
	}
	return all, rows, false, nil
}

func (r *MemGraphReader) ReadSpaceEpochAndOntologyBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
) (uint64, domain.OntologyLayer, int, int, bool, error) {
	r.ensureMaps()
	r.OntologyCalls[spacePath]++
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadSpaceEpochAndOntologyBounded", SpacePath: spacePath, Limits: limits,
	})
	if r.FailMethod == "ReadSpaceEpochAndOntologyBounded" || r.FailMethod == "ReadSpaceEpochAndOntology" {
		return 0, domain.NewOntologyLayer(), 0, 0, false, r.FailErr
	}
	entry, ok := r.EpochOntology[spacePath]
	if !ok {
		return 0, domain.NewOntologyLayer(), 0, 0, false, nil
	}
	layer := entry.Layer.Clone()
	payload := memJSONSize(layer)
	rows := 0
	if payload > 2 {
		rows = 1
	}
	if r.IgnoreBudget {
		return entry.Epoch, layer, rows, payload, false, nil
	}
	if limits.MaxRows >= 0 && rows > limits.MaxRows {
		return entry.Epoch, domain.NewOntologyLayer(), rows, payload, true, nil
	}
	if limits.MaxPayloadBytes >= 0 && payload > limits.MaxPayloadBytes {
		return entry.Epoch, domain.NewOntologyLayer(), rows, payload, true, nil
	}
	return entry.Epoch, layer, rows, payload, false, nil
}

func (r *MemGraphReader) BatchReadEntityNeighborsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.EntityNeighborEdge, int, int, bool, error) {
	r.ensureMaps()
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "BatchReadEntityNeighborsBounded", EntityIDs: slices.Clone(entityIDs), Limits: limits,
	})
	r.NeighborCalls = append(r.NeighborCalls, MemNeighborCall{
		EntityIDs: slices.Clone(entityIDs), MaxEdges: limits.MaxRecords,
	})
	if r.FailMethod == "BatchReadEntityNeighborsBounded" || r.FailMethod == "BatchReadEntityNeighbors" {
		return nil, 0, 0, false, r.FailErr
	}
	all := make([]domain.EntityNeighborEdge, 0)
	for _, id := range entityIDs {
		all = append(all, r.NeighborEdges[id]...)
	}
	all = r.activeEdges(all)
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *MemGraphReader) BatchReadEntityFactsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "BatchReadEntityFactsBounded", EntityIDs: slices.Clone(entityIDs), Limits: limits,
	})
	r.FactCalls = append(r.FactCalls, MemFactCall{
		EntityIDs: slices.Clone(entityIDs), MaxFacts: limits.MaxRecords,
	})
	if r.FailMethod == "BatchReadEntityFactsBounded" || r.FailMethod == "BatchReadEntityFacts" {
		return nil, 0, 0, false, r.FailErr
	}
	all := make([]domain.SignedFactRecord, 0)
	seen := make(map[string]bool)
	for _, id := range entityIDs {
		for _, fact := range r.EntityFacts[id] {
			key := memFactSignature(fact)
			if seen[key] {
				continue
			}
			seen[key] = true
			all = append(all, fact)
		}
	}
	all = r.activeFacts(all)
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func (r *MemGraphReader) ReadSpaceFactsBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	r.ensureMaps()
	r.SpaceFactCalls[spacePath]++
	r.BudgetCalls = append(r.BudgetCalls, MemBudgetCall{
		Method: "ReadSpaceFactsBounded", SpacePath: spacePath, Limits: limits,
	})
	if r.FailMethod == "ReadSpaceFactsBounded" || r.FailMethod == "ReadSpaceFacts" {
		return nil, 0, 0, false, r.FailErr
	}
	all := r.activeFacts(slices.Clone(r.SpaceFacts[spacePath]))
	kept, rows, payload, truncated := limitMemRecords(all, limits, r.IgnoreBudget)
	return kept, rows, payload, truncated, nil
}

func limitMemRecords[T any](
	items []T,
	limits domain.ReadLimits,
	ignoreBudget bool,
) ([]T, int, int, bool) {
	if ignoreBudget {
		return slices.Clone(items), len(items), memJSONSize(items), false
	}
	rowCap := len(items)
	if limits.MaxRecords >= 0 && limits.MaxRecords < rowCap {
		rowCap = limits.MaxRecords
	}
	if limits.MaxRows >= 0 && limits.MaxRows < rowCap {
		rowCap = limits.MaxRows
	}
	kept := make([]T, 0, rowCap)
	payload := 0
	for _, item := range items[:rowCap] {
		size := memJSONSize(item)
		if limits.MaxPayloadBytes >= 0 && payload+size > limits.MaxPayloadBytes {
			break
		}
		payload += size
		kept = append(kept, item)
	}
	payload += 0
	if len(kept) == 0 {
		payload = 0
	}
	return kept, len(kept), payload, len(kept) < len(items)
}

func memJSONSize(value any) int {
	encoded, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return len(encoded)
}

func (r *MemGraphReader) BatchReadEntityFacts(
	entityIDs []string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	r.ensureMaps()
	r.FactCalls = append(r.FactCalls, MemFactCall{
		EntityIDs: slices.Clone(entityIDs),
		MaxFacts:  maxFacts,
	})
	if r.FailMethod == "BatchReadEntityFacts" {
		return nil, 0, false, r.FailErr
	}
	all := make([]domain.SignedFactRecord, 0)
	seen := make(map[string]bool)
	for _, id := range entityIDs {
		for _, fact := range r.EntityFacts[id] {
			key := memFactSignature(fact)
			if seen[key] {
				continue
			}
			seen[key] = true
			all = append(all, fact)
		}
	}
	all = r.activeFacts(all)
	rows := len(all)
	if maxFacts >= 0 && len(all) > maxFacts {
		return all[:maxFacts], rows, true, nil
	}
	return all, rows, false, nil
}

func (r *MemGraphReader) ReadSpaceFacts(
	spacePath, caseID string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	r.ensureMaps()
	r.SpaceFactCalls[spacePath]++
	if r.FailMethod == "ReadSpaceFacts" {
		return nil, 0, false, r.FailErr
	}
	all := r.activeFacts(slices.Clone(r.SpaceFacts[spacePath]))
	rows := len(all)
	if maxFacts >= 0 && len(all) > maxFacts {
		return all[:maxFacts], rows, true, nil
	}
	return all, rows, false, nil
}

func memFactSignature(fact domain.SignedFactRecord) string {
	encoded, err := json.Marshal(fact)
	if err != nil {
		return fmt.Sprintf("marshal-error:%v", err)
	}
	return string(encoded)
}
