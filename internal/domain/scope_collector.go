package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type ScopeMode string

const (
	ScopeModeRoots     ScopeMode = "ROOTS"
	ScopeModeDirectory ScopeMode = "DIRECTORY"
)

const (
	DefaultExpandHops         = 3
	MaxExpandHops             = 6
	DefaultMaxVisitedEntities = 256
	DefaultMaxEdgesRead       = 1024
	DefaultMaxFactsRead       = 2000
	DefaultMaxRowsScanned     = 10000
	DefaultMaxPayloadBytes    = 4 << 20
)

const (
	ScopeCoverageComplete                 = "COMPLETE"
	ScopeCoverageIncompleteBudgetExceeded = "INCOMPLETE_BUDGET_EXCEEDED"
)

const possiblySamePredicate = "$possibly_same"

type EvalBudget struct {
	MaxHops            *int `json:"max_hops,omitempty"`
	MaxVisitedEntities int  `json:"max_visited_entities,omitempty"`
	MaxEdgesRead       int  `json:"max_edges_read,omitempty"`
	MaxFactsRead       int  `json:"max_facts_read,omitempty"`
	MaxRowsScanned     int  `json:"max_rows_scanned,omitempty"`
	MaxPayloadBytes    int  `json:"max_payload_bytes,omitempty"`
	MaxCreatedFacts    int  `json:"max_created_facts,omitempty"`
	MaxSchemaRowsRead  int  `json:"max_schema_rows_read,omitempty"`
}

type ScopeRequest struct {
	Mode            ScopeMode  `json:"mode"`
	ViewerSpacePath string     `json:"viewer_space_path"`
	RootEntityIDs   []string   `json:"root_entity_ids,omitempty"`
	CaseID          string     `json:"case_id,omitempty"`
	Budget          EvalBudget `json:"budget,omitempty"`
}

type BudgetUsage struct {
	RowsRead         int    `json:"rows_read"`
	SchemaRowsRead   int    `json:"schema_rows_read,omitempty"`
	PayloadBytes     int    `json:"payload_bytes"`
	EntitiesVisited  int    `json:"entities_visited"`
	FactsLoaded      int    `json:"facts_loaded"`
	EdgesRead        int    `json:"edges_read,omitempty"`
	Truncated        bool   `json:"truncated,omitempty"`
	TruncationReason string `json:"truncation_reason,omitempty"`
}

type SnapshotManifest struct {
	ScopeMode      ScopeMode         `json:"scope_mode"`
	ViewerSpace    string            `json:"viewer_space"`
	CaseID         string            `json:"case_id,omitempty"`
	RootEntityIDs  []string          `json:"root_entity_ids,omitempty"`
	ExpandHops     int               `json:"expand_hops"`
	CatalogEpoch   uint64            `json:"catalog_epoch"`
	SpaceEpochs    map[string]uint64 `json:"space_epochs"`
	RuleVersions   map[string]string `json:"rule_versions,omitempty"`
	Budget         EvalBudget        `json:"budget"`
	CoverageStatus string            `json:"coverage_status"`
	InputDigest    string            `json:"input_digest"`
	Complete       bool              `json:"complete"`
	TruncatedBy    string            `json:"truncated_by,omitempty"`
}

type EntityNeighborEdge struct {
	EdgeID            string `json:"edge_id"`
	NeighborEntityID  string `json:"neighbor_entity_id"`
	NeighborSpacePath string `json:"neighbor_space_path"`
	Predicate         string `json:"predicate"`
	OriginSpacePath   string `json:"origin_space_path"`
	ClaimID           string `json:"claim_id"`
	PeerLinkID        string `json:"peer_link_id,omitempty"`
}

type SignedFactRecord struct {
	Predicate        string   `json:"predicate"`
	Args             []string `json:"args"`
	EntityArgIndexes []int    `json:"entity_arg_indexes,omitempty"`
	Polarity         Polarity `json:"polarity"`
	NamespacedRoots  []string `json:"namespaced_roots"`
	OriginSpacePath  string   `json:"origin_space_path"`
	ClaimID          string   `json:"claim_id"`
	PeerLinkID       string   `json:"peer_link_id,omitempty"`
	CaseID           string   `json:"case_id,omitempty"`
}

// ReadLimits binds remaining record, row, and payload-byte budgets before I/O.
type ReadLimits struct {
	MaxRecords      int `json:"max_records"`
	MaxRows         int `json:"max_rows"`
	MaxPayloadBytes int `json:"max_payload_bytes"`
}

// BudgetedGraphReader is an optional extension implemented by adapters that can
// enforce the request-bound ReadLimits before touching storage.
type BudgetedGraphReader interface {
	ReadSpaceEpochAndOntologyBounded(spacePath, caseID string, limits ReadLimits) (epoch uint64, onto OntologyLayer, rowsScanned, payloadBytes int, truncated bool, err error)
	BatchReadEntityNeighborsBounded(entityIDs []string, limits ReadLimits) (edges []EntityNeighborEdge, rowsScanned, payloadBytes int, truncated bool, err error)
	BatchReadEntityFactsBounded(entityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
	ReadSpaceFactsBounded(spacePath, caseID string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// SpaceEpochReader is an optional extension that reads only a space epoch without
// loading or accounting ontology payloads.
type SpaceEpochReader interface {
	ReadSpaceEpoch(spacePath string) (epoch uint64, err error)
}

// BoundedGraphReader is the frozen bounded I/O SPI. Implementations must only
// return confirmed active relations: local candidate identity rows (such as
// "$possibly_same" produced by RebuildSpaceAdjacency), retracted claims, and
// inactive PeerLink edges are excluded from the confirmed neighbor stream.
type BoundedGraphReader interface {
	ReadSpaceEpochAndOntology(spacePath, caseID string) (epoch uint64, onto OntologyLayer, err error)
	BatchReadEntityNeighbors(entityIDs []string, maxEdges int) (edges []EntityNeighborEdge, rowsScanned int, truncated bool, err error)
	BatchReadEntityFacts(entityIDs []string, maxFacts int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
	ReadSpaceFacts(spacePath, caseID string, maxFacts int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
}

// WithdrawalHistoryReader is an optional adapter extension that exposes
// retracted fact records for authorized WITHDRAWN attribution. Implementations
// must retain origin space and claim identity so the collector can re-apply
// current caller authorization and never leak hidden history.
type WithdrawalHistoryReader interface {
	ReadWithdrawnEntityFacts(entityIDs []string) ([]SignedFactRecord, error)
	ReadWithdrawnSpaceFacts(spacePath string) ([]SignedFactRecord, error)
}

// BoundedWithdrawalHistoryReader is the request-bound extension for retracted
// fact history. Implementations must honor ReadLimits before returning history.
type BoundedWithdrawalHistoryReader interface {
	ReadWithdrawnEntityFactsBounded(entityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
	ReadWithdrawnSpaceFactsBounded(spacePath string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// SchemaDependencyReader is an optional adapter extension used by the read-side
// two-phase scope collector to fetch instance_of, subtype_of, and process_bind
// facts for target entities without mixing schema rows into business BFS.
type SchemaDependencyReader interface {
	LoadSchemaDependencies(entityIDs []string, maxRecords int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
}

// BoundedSchemaDependencyReader is the request-bound extension for schema
// dependency loading. Implementations must honor ReadLimits before I/O.
type BoundedSchemaDependencyReader interface {
	LoadSchemaDependenciesBounded(entityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// HasSchemaDependencyReader reports whether a graph reader supports the optional
// schema dependency SPI. Readers without it remain valid and are treated as
// having no schema dependency capability.
func HasSchemaDependencyReader(reader BoundedGraphReader) bool {
	if reader == nil {
		return false
	}
	if _, ok := reader.(BoundedSchemaDependencyReader); ok {
		return true
	}
	_, ok := reader.(SchemaDependencyReader)
	return ok
}

type CollectedScope struct {
	Request             ScopeRequest       `json:"request"`
	Manifest            SnapshotManifest   `json:"manifest"`
	Usage               BudgetUsage        `json:"usage"`
	SelectedEntities    []string           `json:"selected_entities,omitempty"`
	Facts               []SignedFactRecord `json:"facts,omitempty"`
	WithdrawnFacts      []SignedFactRecord `json:"withdrawn_facts,omitempty"`
	ImportedFactSources []string           `json:"imported_fact_sources,omitempty"`
	Ontology            EffectiveOntology  `json:"ontology"`
}

type scopeCollector struct {
	reader           BoundedGraphReader
	cat              CatalogState
	caller           protocol.CallerPrincipal
	req              ScopeRequest
	budget           EvalBudget
	hops             int
	usage            BudgetUsage
	rawFacts         int
	epochs           map[string]uint64
	dependencySpaces map[string]bool
	selected         map[string]bool
	touchedLinks     map[string]bool
	factKeys         map[string]bool
	facts            []SignedFactRecord
	withdrawn        []SignedFactRecord
	withdrawnKeys    map[string]bool
	factImportSpaces []PackageImport
	importedSources  []string
	ontology         EffectiveOntology
	ruleVersions     map[string]string
}

// CollectEvalScope resolves a bounded ROOTS or DIRECTORY evaluation scope through the
// BoundedGraphReader SPI without scanning unrelated same-directory spaces in ROOTS mode.
func CollectEvalScope(
	reader BoundedGraphReader,
	cat CatalogState,
	caller protocol.CallerPrincipal,
	req ScopeRequest,
) (CollectedScope, error) {
	if reader == nil {
		return CollectedScope{}, fmt.Errorf("%w: reader is required", ErrInvalidInput)
	}
	normalized, budget, hops, err := normalizeScopeRequest(cat, caller, req)
	if err != nil {
		return CollectedScope{}, err
	}
	col := &scopeCollector{
		reader:           reader,
		cat:              cat,
		caller:           caller,
		req:              normalized,
		budget:           budget,
		hops:             hops,
		epochs:           make(map[string]uint64),
		dependencySpaces: make(map[string]bool),
		selected:         make(map[string]bool),
		touchedLinks:     make(map[string]bool),
		factKeys:         make(map[string]bool),
		withdrawnKeys:    make(map[string]bool),
		ruleVersions:     make(map[string]string),
	}
	if err := loadScopeOntology(col); err != nil {
		return CollectedScope{}, err
	}
	seeds, dirFacts, err := collectScopeSeeds(col)
	if err != nil {
		return CollectedScope{}, err
	}
	if err := expandScopeNeighbors(col, seeds); err != nil {
		return CollectedScope{}, err
	}
	if err := collectScopeFacts(col, dirFacts); err != nil {
		return CollectedScope{}, err
	}
	if err := collectWithdrawalHistory(col); err != nil {
		return CollectedScope{}, err
	}
	if err := recordScopeDependencies(col); err != nil {
		return CollectedScope{}, err
	}
	return finishScope(col), nil
}

func normalizeScopeRequest(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	req ScopeRequest,
) (ScopeRequest, EvalBudget, int, error) {
	if err := caller.Validate(); err != nil {
		return ScopeRequest{}, EvalBudget{}, 0, err
	}
	if req.Mode != ScopeModeRoots && req.Mode != ScopeModeDirectory {
		return ScopeRequest{}, EvalBudget{}, 0, fmt.Errorf("%w: mode must be ROOTS or DIRECTORY", ErrInvalidInput)
	}
	viewer, err := NormalizeSpacePath(req.ViewerSpacePath)
	if err != nil {
		return ScopeRequest{}, EvalBudget{}, 0, fmt.Errorf("%w: viewer_space_path: %w", ErrInvalidInput, err)
	}
	if _, ok := cat.Spaces[viewer]; !ok {
		return ScopeRequest{}, EvalBudget{}, 0, spaceNotFound(viewer)
	}
	if !archiveSpaceVisible(cat, viewer) {
		return ScopeRequest{}, EvalBudget{}, 0, fmt.Errorf("%w: viewer space %q is archived", ErrPermissionDenied, viewer)
	}
	perm, err := EffectivePermissions(cat, caller, viewer)
	if err != nil {
		return ScopeRequest{}, EvalBudget{}, 0, err
	}
	if !perm.Has(PermRead) {
		return ScopeRequest{}, EvalBudget{}, 0, fmt.Errorf("%w: caller cannot read viewer space", ErrPermissionDenied)
	}
	budget, hops, err := normalizeScopeBudget(req.Budget)
	if err != nil {
		return ScopeRequest{}, EvalBudget{}, 0, err
	}
	req.ViewerSpacePath = viewer
	req.CaseID = strings.TrimSpace(req.CaseID)
	req.Budget = budget
	if err := normalizeScopeRoots(cat, caller, viewer, &req); err != nil {
		return ScopeRequest{}, EvalBudget{}, 0, err
	}
	return req, budget, hops, nil
}

func normalizeScopeRoots(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer string,
	req *ScopeRequest,
) error {
	if req.Mode == ScopeModeDirectory {
		if len(req.RootEntityIDs) != 0 {
			return fmt.Errorf("%w: DIRECTORY mode forbids root_entity_ids", ErrInvalidInput)
		}
		req.RootEntityIDs = nil
		return nil
	}
	if len(req.RootEntityIDs) == 0 {
		return fmt.Errorf("%w: ROOTS requires at least one root_entity_id", ErrInvalidInput)
	}
	roots := make([]string, 0, len(req.RootEntityIDs))
	for _, raw := range req.RootEntityIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return fmt.Errorf("%w: root_entity_id must not be blank", ErrInvalidInput)
		}
		if !slices.Contains(roots, id) {
			roots = append(roots, id)
		}
	}
	slices.Sort(roots)
	for _, id := range roots {
		readable, err := entityReadableForCaller(cat, caller, viewer, id)
		if err != nil {
			return err
		}
		if !readable {
			return scopeEntityUnavailable()
		}
	}
	req.RootEntityIDs = roots
	return nil
}

func normalizeScopeBudget(budget EvalBudget) (EvalBudget, int, error) {
	// MaxSchemaRowsRead follows the same non-negative limit contract as every
	// other EvalBudget counter; zero remains accepted as the omitted/default
	// value (no positive schema-row allocation is requested).
	if budget.MaxVisitedEntities < 0 || budget.MaxEdgesRead < 0 || budget.MaxFactsRead < 0 ||
		budget.MaxRowsScanned < 0 || budget.MaxSchemaRowsRead < 0 || budget.MaxPayloadBytes < 0 || budget.MaxCreatedFacts < 0 {
		return EvalBudget{}, 0, fmt.Errorf("%w: budget limits must be non-negative", ErrInvalidInput)
	}
	hops := DefaultExpandHops
	if budget.MaxHops != nil {
		hops = *budget.MaxHops
	}
	if hops < 0 || hops > MaxExpandHops {
		return EvalBudget{}, 0, fmt.Errorf("%w: max_hops must be between 0 and %d", ErrInvalidInput, MaxExpandHops)
	}
	h := hops
	budget.MaxHops = &h
	if budget.MaxVisitedEntities == 0 {
		budget.MaxVisitedEntities = DefaultMaxVisitedEntities
	}
	if budget.MaxEdgesRead == 0 {
		budget.MaxEdgesRead = DefaultMaxEdgesRead
	}
	if budget.MaxFactsRead == 0 {
		budget.MaxFactsRead = DefaultMaxFactsRead
	}
	if budget.MaxRowsScanned == 0 {
		budget.MaxRowsScanned = DefaultMaxRowsScanned
	}
	if budget.MaxPayloadBytes == 0 {
		budget.MaxPayloadBytes = DefaultMaxPayloadBytes
	}
	if budget.MaxCreatedFacts == 0 {
		budget.MaxCreatedFacts = defaultMaxCreatedFacts
	}
	return budget, hops, nil
}

func scopeEntityUnavailable() error {
	return fmt.Errorf("%w: entity unavailable", ErrEntityNotFound)
}

func entityReadableForCaller(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace, entityID string,
) (bool, error) {
	if strings.TrimSpace(entityID) == "" {
		return false, nil
	}
	if !archiveSpaceVisible(cat, viewerSpace) {
		return false, nil
	}
	if meta, ok := cat.EntityRegistry[entityID]; ok {
		if meta.Archived || !archiveSpaceVisible(cat, meta.OwnerSpacePath) {
			return false, nil
		}
		return CanCallerReadObject(cat, caller, viewerSpace, meta.OwnerSpacePath, meta.Visibility)
	}
	for _, entry := range cat.EntityFootprints[entityID] {
		if _, ok := cat.Spaces[entry.SpacePath]; !ok {
			continue
		}
		if !archiveSpaceVisible(cat, entry.SpacePath) {
			continue
		}
		perm, err := EffectivePermissions(cat, caller, entry.SpacePath)
		if err != nil {
			return false, err
		}
		if perm.Has(PermRead) {
			return true, nil
		}
	}
	return false, nil
}

func loadScopeOntology(col *scopeCollector) error {
	viewer := col.req.ViewerSpacePath
	epoch, layer, retained, epochKnown, err := readScopeOntologyLayer(col, viewer, col.req.CaseID)
	if err != nil {
		return err
	}
	if epochKnown {
		col.epochs[viewer] = epoch
	}
	local := NewOntologyLayer()
	if retained {
		local = layer
	}
	if col.usage.Truncated {
		col.ontology = resolveValidationOntology(nil, local, col.req.CaseID)
		recordScopeRuleVersions(col)
		return nil
	}
	imported, err := readScopeImports(col, viewer)
	if err != nil {
		return err
	}
	merged, err := MergeImportedOntologies(col.cat, col.caller, viewer, local, imported)
	if err != nil {
		return err
	}
	col.ontology = resolveValidationOntology(nil, merged, col.req.CaseID)
	recordScopeRuleVersions(col)
	return nil
}

func recordScopeRuleVersions(col *scopeCollector) {
	for _, id := range slices.Sorted(maps.Keys(col.ontology.Rules)) {
		col.ruleVersions[id] = strconv.FormatUint(col.ontology.Rules[id].Version, 10)
	}
}

func readScopeOntologyLayer(col *scopeCollector, spacePath, caseID string) (uint64, OntologyLayer, bool, bool, error) {
	if !archiveSpaceVisible(col.cat, spacePath) {
		return 0, NewOntologyLayer(), false, false, nil
	}
	if col.usage.Truncated {
		return 0, NewOntologyLayer(), false, false, nil
	}
	limits, reason := remainingLimits(col, 1)
	if reason != "" {
		truncateScope(col, reason)
		return 0, NewOntologyLayer(), false, false, nil
	}
	var epoch uint64
	var layer OntologyLayer
	var rows, payload int
	var truncated bool
	var err error
	if br, ok := col.reader.(BudgetedGraphReader); ok {
		epoch, layer, rows, payload, truncated, err = br.ReadSpaceEpochAndOntologyBounded(spacePath, caseID, limits)
	} else {
		epoch, layer, err = col.reader.ReadSpaceEpochAndOntology(spacePath, caseID)
		rows = estimateOntologyRows(layer)
		payload = estimateOntologyBytes(layer)
	}
	if err != nil {
		return 0, OntologyLayer{}, false, false, err
	}
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	if (truncated || rows >= limits.MaxRows || payload >= limits.MaxPayloadBytes) && !col.usage.Truncated {
		inferScopeTruncation(col, limits, 1, 1, "")
	}
	over := col.usage.RowsRead > col.budget.MaxRowsScanned || col.usage.PayloadBytes > col.budget.MaxPayloadBytes
	return epoch, layer, !over, true, nil
}

func readScopeImports(col *scopeCollector, viewer string) ([]ImportedOntology, error) {
	node := col.cat.Spaces[viewer]
	imports := slices.Clone(node.Imports)
	slices.SortFunc(imports, func(a, b PackageImport) int {
		return strings.Compare(a.SpacePath, b.SpacePath)
	})
	out := make([]ImportedOntology, 0, len(imports))
	for _, imp := range imports {
		if col.usage.Truncated {
			break
		}
		normalized, layer, retained, err := readOneScopeImport(col, imp)
		if err != nil {
			return nil, err
		}
		if !retained {
			continue
		}
		out = append(out, ImportedOntology{SpacePath: normalized.SpacePath, Import: normalized, Layer: layer})
		if normalized.Mode == ImportOntologyRulesAndFacts {
			col.factImportSpaces = append(col.factImportSpaces, normalized)
		}
	}
	return out, nil
}

func readOneScopeImport(
	col *scopeCollector,
	imp PackageImport,
) (PackageImport, OntologyLayer, bool, error) {
	target, err := NormalizeSpacePath(imp.SpacePath)
	if err != nil {
		return PackageImport{}, OntologyLayer{}, false, fmt.Errorf("%w: import space path: %w", ErrInvalidInput, err)
	}
	if _, ok := col.cat.Spaces[target]; !ok {
		return PackageImport{}, OntologyLayer{}, false, spaceNotFound(target)
	}
	if !archiveSpaceVisible(col.cat, target) {
		return imp, NewOntologyLayer(), false, nil
	}
	if imp.Mode == "" {
		imp.Mode = ImportOntologyAndRules
	}
	imp.SpacePath = target
	perm, err := EffectivePermissions(col.cat, col.caller, target)
	if err != nil {
		return PackageImport{}, OntologyLayer{}, false, err
	}
	if !perm.Has(PermRead) {
		return imp, NewOntologyLayer(), false, nil
	}
	epoch, layer, retained, epochKnown, err := readScopeOntologyLayer(col, target, "")
	if err != nil {
		return PackageImport{}, OntologyLayer{}, false, err
	}
	if epochKnown {
		col.epochs[target] = epoch
	}
	return imp, layer, retained, nil
}

func collectScopeSeeds(col *scopeCollector) ([]string, []SignedFactRecord, error) {
	if col.req.Mode == ScopeModeRoots {
		seeds := capScopeSeeds(col, slices.Clone(col.req.RootEntityIDs))
		return seeds, nil, nil
	}
	raw, err := readScopeSpaceFacts(col, col.req.ViewerSpacePath, col.req.CaseID)
	if err != nil {
		return nil, nil, err
	}
	seeds, err := seedsFromScopeFacts(col, raw)
	if err != nil {
		return nil, nil, err
	}
	seeds = capScopeSeeds(col, seeds)
	return seeds, raw, nil
}

func capScopeSeeds(col *scopeCollector, seeds []string) []string {
	if len(seeds) > col.budget.MaxVisitedEntities {
		truncateScope(col, "max_visited_entities")
		seeds = seeds[:col.budget.MaxVisitedEntities]
	}
	for _, id := range seeds {
		col.selected[id] = true
		markEntitySpaces(col, id)
	}
	if !col.usage.Truncated && len(col.selected) >= col.budget.MaxVisitedEntities {
		truncateScope(col, "max_visited_entities")
	}
	return seeds
}

func seedsFromScopeFacts(col *scopeCollector, facts []SignedFactRecord) ([]string, error) {
	seen := make(map[string]bool)
	for _, raw := range facts {
		fact := normalizeSignedFact(raw)
		if !scopeFactSourceAuthorized(col, fact, fact.Predicate) {
			continue
		}
		for _, id := range signedFactEntityIDs(fact) {
			if id != "" {
				seen[id] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func signedFactEntityIDs(fact SignedFactRecord) []string {
	if len(fact.EntityArgIndexes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(fact.EntityArgIndexes))
	for _, idx := range fact.EntityArgIndexes {
		if idx >= 0 && idx < len(fact.Args) {
			ids = append(ids, fact.Args[idx])
		}
	}
	return ids
}

func expandScopeNeighbors(col *scopeCollector, seeds []string) error {
	if col.hops == 0 || col.usage.Truncated {
		return nil
	}
	frontier := slices.Clone(seeds)
	for depth := 0; depth < col.hops && len(frontier) > 0 && !col.usage.Truncated; depth++ {
		next, err := expandScopeFrontier(col, frontier)
		if err != nil {
			return err
		}
		slices.Sort(next)
		frontier = next
	}
	return nil
}

func expandScopeFrontier(col *scopeCollector, frontier []string) ([]string, error) {
	next := make([]string, 0)
	for _, from := range frontier {
		if col.usage.Truncated {
			break
		}
		edges, err := readScopeNeighborBatch(col, []string{from})
		if err != nil {
			return nil, err
		}
		for _, edge := range edges {
			if col.usage.Truncated {
				break
			}
			neighbor, err := scopeConfirmedNeighbor(col, from, edge)
			if err != nil {
				return nil, err
			}
			if neighbor == "" || col.selected[neighbor] {
				continue
			}
			if !addSelectedScopeEntity(col, neighbor) {
				break
			}
			if err := samplePendingEpochs(col); err != nil {
				return nil, err
			}
			next = append(next, neighbor)
		}
	}
	return next, nil
}

func scopeConfirmedNeighbor(col *scopeCollector, from string, edge EntityNeighborEdge) (string, error) {
	if !scopeEdgeConfirmed(col.cat, from, edge) {
		return "", nil
	}
	neighbor := edge.NeighborEntityID
	readable, err := entityReadableForCaller(col.cat, col.caller, col.req.ViewerSpacePath, neighbor)
	if err != nil || !readable {
		return "", err
	}
	if edge.OriginSpacePath != "" {
		originReadable, err := originSpaceReadable(col.cat, col.caller, edge.OriginSpacePath)
		if err != nil || !originReadable {
			return "", err
		}
	}
	markEdgeSpaces(col, from, edge)
	if err := samplePendingEpochs(col); err != nil {
		return "", err
	}
	return neighbor, nil
}

func scopeEdgeConfirmed(cat CatalogState, from string, edge EntityNeighborEdge) bool {
	neighbor := strings.TrimSpace(edge.NeighborEntityID)
	if neighbor == "" || edge.Predicate == possiblySamePredicate {
		return false
	}
	if edge.PeerLinkID == "" && edge.ClaimID == "" {
		return false
	}
	if edge.OriginSpacePath != "" && !archiveSpaceVisible(cat, edge.OriginSpacePath) {
		return false
	}
	if !entityActiveInCatalog(cat, from) || !entityActiveInCatalog(cat, neighbor) {
		return false
	}
	endpoints := uniqueSortedStrings([]string{from, neighbor})
	if edge.PeerLinkID != "" {
		link, ok := cat.PeerLinks[edge.PeerLinkID]
		if !ok || link.Status != PeerLinkActive || !peerLinkBindsEntities(link, from, neighbor) {
			return false
		}
		if link.Predicate != "" && edge.Predicate != "" && link.Predicate != edge.Predicate {
			return false
		}
		if link.EvidenceClaimID != "" &&
			negativeLocatorExists(cat, endpoints, link.EvidenceOriginSpace, link.EvidenceClaimID, link.Predicate) {
			return false
		}
	}
	if edge.ClaimID != "" &&
		negativeLocatorExists(cat, endpoints, edge.OriginSpacePath, edge.ClaimID, edge.Predicate) {
		return false
	}
	return true
}

// entityActiveInCatalog reports whether an entity is not archived and remains
// attached to at least one active directory in the current catalog.
func entityActiveInCatalog(cat CatalogState, entityID string) bool {
	if meta, ok := cat.EntityRegistry[entityID]; ok {
		return !meta.Archived && archiveSpaceVisible(cat, meta.OwnerSpacePath)
	}
	entries := cat.EntityFootprints[entityID]
	if len(entries) == 0 {
		return true
	}
	for _, entry := range entries {
		if archiveSpaceVisible(cat, entry.SpacePath) {
			return true
		}
	}
	return false
}

func addSelectedScopeEntity(col *scopeCollector, entityID string) bool {
	if col.selected[entityID] {
		return true
	}
	if len(col.selected) >= col.budget.MaxVisitedEntities {
		truncateScope(col, "max_visited_entities")
		return false
	}
	col.selected[entityID] = true
	markEntitySpaces(col, entityID)
	if len(col.selected) >= col.budget.MaxVisitedEntities {
		truncateScope(col, "max_visited_entities")
	}
	return true
}

func readScopeNeighborBatch(col *scopeCollector, entityIDs []string) ([]EntityNeighborEdge, error) {
	if col.usage.Truncated {
		return nil, nil
	}
	if err := samplePendingEpochs(col); err != nil {
		return nil, err
	}
	if col.usage.Truncated {
		return nil, nil
	}
	remaining := col.budget.MaxEdgesRead - col.usage.EdgesRead
	if remaining <= 0 {
		truncateScope(col, "max_edges_read")
		return nil, nil
	}
	return readScopeNeighborPageBound(col, entityIDs, remaining)
}

func readScopeNeighborPageBound(
	col *scopeCollector,
	entityIDs []string,
	remaining int,
) ([]EntityNeighborEdge, error) {
	for attempt := 0; attempt <= len(col.cat.Spaces); attempt++ {
		if col.usage.Truncated {
			return nil, nil
		}
		if remaining <= 0 {
			truncateScope(col, "max_edges_read")
			return nil, nil
		}
		limits, reason := remainingLimits(col, remaining)
		if reason != "" {
			truncateScope(col, reason)
			return nil, nil
		}
		edges, rows, payload, truncated, err := readScopeNeighborPage(col, entityIDs, remaining, limits)
		if err != nil {
			return nil, err
		}
		if scopePageOverLimit(col, rows, payload, limits.MaxRows) {
			return finalizeScopeEdgeRead(col, edges, rows, payload, truncated, remaining, limits.MaxRows), nil
		}
		candidates := edges
		if len(candidates) > remaining {
			candidates = candidates[:remaining]
		}
		markScopeNeighborPageDependencies(col, entityIDs, candidates)
		if !hasMissingDependencyEpochs(col) {
			return finalizeScopeEdgeRead(col, edges, rows, payload, truncated, remaining, limits.MaxRows), nil
		}
		if !chargeScopeDiscoveryPage(col, len(edges), rows, payload, limits.MaxRows, remaining, "max_edges_read") {
			return nil, nil
		}
		if truncated {
			inferScopeTruncation(col, limits, len(edges), remaining, "max_edges_read")
			return nil, nil
		}
		remaining = col.budget.MaxEdgesRead - col.usage.EdgesRead
		if remaining <= 0 {
			truncateScope(col, "max_edges_read")
			return nil, nil
		}
		if err := samplePendingEpochs(col); err != nil {
			return nil, err
		}
		if col.usage.Truncated || hasMissingDependencyEpochs(col) {
			return nil, nil
		}
	}
	return nil, nil
}

func readScopeNeighborPage(
	col *scopeCollector,
	entityIDs []string,
	remaining int,
	limits ReadLimits,
) ([]EntityNeighborEdge, int, int, bool, error) {
	if br, ok := col.reader.(BudgetedGraphReader); ok {
		return br.BatchReadEntityNeighborsBounded(entityIDs, limits)
	}
	maxRecords := minInt(remaining, limits.MaxRows)
	edges, rows, truncated, err := col.reader.BatchReadEntityNeighbors(entityIDs, maxRecords)
	return edges, rows, estimateEdgesBytes(edges), truncated, err
}

func scopePageOverLimit(col *scopeCollector, rows, payload, maxRows int) bool {
	overRows := maxRows > 0 && rows > maxRows
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	return overRows || payload > remainingPayload
}

func chargeScopeDiscoveryPage(
	col *scopeCollector,
	rawRecords, rows, payload, maxRows, remaining int,
	recordReason string,
) bool {
	overRows := maxRows > 0 && rows > maxRows
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	overPayload := payload > remainingPayload
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	if recordReason == "max_facts_read" {
		col.rawFacts += rawRecords
	} else {
		col.usage.EdgesRead += rawRecords
	}
	if overRows {
		truncateScope(col, "max_rows_scanned")
	}
	if overPayload {
		truncateScope(col, "max_payload_bytes")
	}
	if rawRecords >= remaining {
		truncateScope(col, recordReason)
	}
	return !col.usage.Truncated && !overRows && !overPayload
}

func hasMissingDependencyEpochs(col *scopeCollector) bool {
	for path := range col.dependencySpaces {
		if _, ok := col.cat.Spaces[path]; !ok {
			continue
		}
		if _, ok := col.epochs[path]; !ok {
			return true
		}
	}
	return false
}

func markScopeNeighborPageDependencies(
	col *scopeCollector,
	entityIDs []string,
	edges []EntityNeighborEdge,
) {
	for _, from := range entityIDs {
		for _, edge := range edges {
			if !scopeEdgeConfirmed(col.cat, from, edge) {
				continue
			}
			readable, err := entityReadableForCaller(col.cat, col.caller, col.req.ViewerSpacePath, edge.NeighborEntityID)
			if err != nil || !readable {
				continue
			}
			if edge.OriginSpacePath != "" {
				originReadable, err := originSpaceReadable(col.cat, col.caller, edge.OriginSpacePath)
				if err != nil || !originReadable {
					continue
				}
			}
			markEdgeSpaces(col, from, edge)
		}
	}
}

func finalizeScopeEdgeRead(
	col *scopeCollector,
	raw []EntityNeighborEdge,
	rows, payload int,
	truncated bool,
	remaining, maxRows int,
) []EntityNeighborEdge {
	originalLen := len(raw)
	overRows := maxRows > 0 && rows > maxRows
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	overPayload := payload > remainingPayload
	if overRows || overPayload {
		raw = nil
	}
	if len(raw) > remaining {
		raw = raw[:remaining]
	}
	kept := retainEdgesInPayload(col, raw)
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	if overRows {
		truncateScope(col, "max_rows_scanned")
	}
	if overPayload {
		truncateScope(col, "max_payload_bytes")
	}
	if originalLen >= remaining {
		truncateScope(col, "max_edges_read")
	}
	if truncated && !col.usage.Truncated {
		inferScopeTruncation(col, ReadLimits{MaxRecords: remaining}, originalLen, remaining, "max_edges_read")
	}
	col.usage.EdgesRead += len(kept)
	return kept
}

func collectScopeFacts(col *scopeCollector, dirFacts []SignedFactRecord) error {
	if col.req.Mode == ScopeModeRoots {
		facts, err := readScopeEntityFacts(col, slices.Sorted(maps.Keys(col.selected)), false)
		if err != nil {
			return err
		}
		addScopeFacts(col, facts, false)
	} else {
		addScopeFacts(col, dirFacts, false)
		if !col.usage.Truncated {
			targets := directoryEntityFactTargets(col)
			facts, err := readScopeEntityFacts(col, targets, true)
			if err != nil {
				return err
			}
			addScopeFacts(col, facts, false)
		}
	}
	if !col.usage.Truncated {
		return loadImportedScopeFacts(col)
	}
	return nil
}

type withdrawalHistoryPage func(limits ReadLimits) (
	[]SignedFactRecord, int, int, bool, error)

func collectWithdrawalHistory(col *scopeCollector) error {
	if col.usage.Truncated || !hasWithdrawalReader(col.reader) {
		return nil
	}
	if col.req.Mode == ScopeModeDirectory {
		if err := appendWithdrawalPage(col, withdrawalSpacePage(col, col.req.ViewerSpacePath), nil, false); err != nil {
			return err
		}
	}
	if err := collectWithdrawnEntityHistory(col); err != nil {
		return err
	}
	for _, imp := range col.factImportSpaces {
		if col.usage.Truncated {
			break
		}
		page := withdrawalSpacePage(col, imp.SpacePath)
		if err := appendWithdrawalPage(col, page, imp.PredicateAliases, true); err != nil {
			return err
		}
	}
	if len(col.withdrawn) > 0 {
		slices.SortFunc(col.withdrawn, func(a, b SignedFactRecord) int {
			return strings.Compare(canonicalFactKey(a), canonicalFactKey(b))
		})
	}
	return nil
}

func hasWithdrawalReader(reader BoundedGraphReader) bool {
	if _, ok := reader.(BoundedWithdrawalHistoryReader); ok {
		return true
	}
	_, ok := reader.(WithdrawalHistoryReader)
	return ok
}

func collectWithdrawnEntityHistory(col *scopeCollector) error {
	if col.usage.Truncated {
		return nil
	}
	entityIDs := slices.Sorted(maps.Keys(col.selected))
	if col.req.Mode == ScopeModeDirectory {
		entityIDs = directoryEntityFactTargets(col)
	}
	if len(entityIDs) == 0 {
		return nil
	}
	return appendWithdrawalPage(col, withdrawalEntityPage(col, entityIDs), nil, false)
}

func withdrawalEntityPage(col *scopeCollector, entityIDs []string) withdrawalHistoryPage {
	if br, ok := col.reader.(BoundedWithdrawalHistoryReader); ok {
		return func(limits ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
			return br.ReadWithdrawnEntityFactsBounded(entityIDs, limits)
		}
	}
	hr := col.reader.(WithdrawalHistoryReader)
	return func(ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
		facts, err := hr.ReadWithdrawnEntityFacts(entityIDs)
		if err != nil {
			return nil, 0, 0, false, err
		}
		return facts, len(facts), estimateFactsBytes(facts), false, nil
	}
}

func withdrawalSpacePage(col *scopeCollector, spacePath string) withdrawalHistoryPage {
	if br, ok := col.reader.(BoundedWithdrawalHistoryReader); ok {
		return func(limits ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
			return br.ReadWithdrawnSpaceFactsBounded(spacePath, limits)
		}
	}
	hr := col.reader.(WithdrawalHistoryReader)
	return func(ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
		facts, err := hr.ReadWithdrawnSpaceFacts(spacePath)
		if err != nil {
			return nil, 0, 0, false, err
		}
		return facts, len(facts), estimateFactsBytes(facts), false, nil
	}
}

func appendWithdrawalPage(
	col *scopeCollector,
	read withdrawalHistoryPage,
	aliases map[string]string,
	imported bool,
) error {
	if col.usage.Truncated {
		return nil
	}
	remaining := col.budget.MaxFactsRead - col.rawFacts
	if remaining <= 0 {
		truncateScope(col, "max_facts_read")
		return nil
	}
	limits, reason := remainingLimits(col, remaining)
	if reason != "" {
		truncateScope(col, reason)
		return nil
	}
	raw, rows, payload, truncated, err := read(limits)
	if err != nil {
		return err
	}
	rawLen := len(raw)
	overRows := limits.MaxRows > 0 && rows > limits.MaxRows
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	overPayload := payload > remainingPayload
	if overRows || overPayload {
		raw = nil
	}
	if len(raw) > remaining {
		raw = raw[:remaining]
	}
	kept := retainFactsInPayload(col, raw)
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	if overRows {
		truncateScope(col, "max_rows_scanned")
	}
	if overPayload {
		truncateScope(col, "max_payload_bytes")
	}
	if rawLen >= remaining {
		truncateScope(col, "max_facts_read")
	}
	if truncated && !col.usage.Truncated {
		inferScopeTruncation(col, limits, rawLen, remaining, "max_facts_read")
	}
	col.rawFacts += rawLen
	for _, rawFact := range kept {
		fact, ok := acceptWithdrawnFact(col, rawFact, aliases, imported)
		if !ok {
			continue
		}
		key := canonicalFactKey(fact)
		if col.withdrawnKeys[key] {
			continue
		}
		col.withdrawnKeys[key] = true
		col.withdrawn = append(col.withdrawn, fact)
		markFactSpaces(col, fact)
	}
	return nil
}

func acceptWithdrawnFact(
	col *scopeCollector,
	raw SignedFactRecord,
	aliases map[string]string,
	imported bool,
) (SignedFactRecord, bool) {
	fact := normalizeSignedFact(raw)
	sourcePredicate := fact.Predicate
	if replacement := aliases[fact.Predicate]; replacement != "" {
		fact.Predicate = replacement
	}
	if !scopeWithdrawnFactAccepted(col, fact, sourcePredicate, imported) {
		return SignedFactRecord{}, false
	}
	if imported {
		if fact.CaseID != "" {
			return SignedFactRecord{}, false
		}
	} else if !withdrawnFactCaseVisible(col.req.CaseID, fact) {
		return SignedFactRecord{}, false
	}
	return fact, true
}

func scopeWithdrawnFactAccepted(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
	imported bool,
) bool {
	if !scopeFactSourceAuthorized(col, fact, sourcePredicate) {
		return false
	}
	entityIDs := signedFactEntityIDs(fact)
	if !imported {
		for _, entityID := range entityIDs {
			if !col.selected[entityID] && col.req.Mode != ScopeModeDirectory {
				return false
			}
		}
		if col.req.Mode == ScopeModeRoots && col.hops == 0 && len(entityIDs) > 1 {
			return false
		}
	}
	return true
}

func withdrawnFactCaseVisible(activeCaseID string, fact SignedFactRecord) bool {
	if fact.CaseID == "" {
		return true
	}
	return activeCaseID != "" && fact.CaseID == activeCaseID
}

func directoryEntityFactTargets(col *scopeCollector) []string {
	ids := make([]string, 0)
	for id := range col.selected {
		if directoryEntityNeedsFactRead(col, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func directoryEntityNeedsFactRead(col *scopeCollector, entityID string) bool {
	meta, ok := col.cat.EntityRegistry[entityID]
	if !ok || meta.OwnerSpacePath != col.req.ViewerSpacePath {
		return true
	}
	for _, locator := range col.cat.EntityFactIndex[entityID] {
		origin, err := NormalizeSpacePath(locator.OriginSpacePath)
		if err != nil || origin == col.req.ViewerSpacePath {
			continue
		}
		readable, err := originSpaceReadable(col.cat, col.caller, origin)
		if err == nil && readable {
			markSpaceDependency(col, origin)
			return true
		}
	}
	return false
}

type scopeFactPageReader func(limits ReadLimits, remaining int) ([]SignedFactRecord, int, int, bool, error)

func readScopeEntityFacts(col *scopeCollector, entityIDs []string, dedup bool) ([]SignedFactRecord, error) {
	if len(entityIDs) == 0 || col.usage.Truncated {
		return nil, nil
	}
	if err := samplePendingEpochs(col); err != nil {
		return nil, err
	}
	remaining := col.budget.MaxFactsRead - col.rawFacts
	if remaining <= 0 {
		truncateScope(col, "max_facts_read")
		return nil, nil
	}
	read := func(limits ReadLimits, remaining int) ([]SignedFactRecord, int, int, bool, error) {
		if br, ok := col.reader.(BudgetedGraphReader); ok {
			return br.BatchReadEntityFactsBounded(entityIDs, limits)
		}
		maxRecords := minInt(remaining, limits.MaxRows)
		facts, rows, truncated, err := col.reader.BatchReadEntityFacts(entityIDs, maxRecords)
		return facts, rows, estimateFactsBytes(facts), truncated, err
	}
	discover := func(fact SignedFactRecord) bool {
		return scopeFactAcceptedWithSource(col, fact, fact.Predicate, false)
	}
	return readScopeFactPageBound(col, remaining, read, dedup, discover)
}

func readScopeSpaceFacts(col *scopeCollector, spacePath, caseID string) ([]SignedFactRecord, error) {
	if col.usage.Truncated {
		return nil, nil
	}
	if err := samplePendingEpochs(col); err != nil {
		return nil, err
	}
	remaining := col.budget.MaxFactsRead - col.rawFacts
	if remaining <= 0 {
		truncateScope(col, "max_facts_read")
		return nil, nil
	}
	read := func(limits ReadLimits, remaining int) ([]SignedFactRecord, int, int, bool, error) {
		if br, ok := col.reader.(BudgetedGraphReader); ok {
			return br.ReadSpaceFactsBounded(spacePath, caseID, limits)
		}
		maxRecords := minInt(remaining, limits.MaxRows)
		facts, rows, truncated, err := col.reader.ReadSpaceFacts(spacePath, caseID, maxRecords)
		return facts, rows, estimateFactsBytes(facts), truncated, err
	}
	discover := func(fact SignedFactRecord) bool {
		return scopeFactSourceAuthorized(col, fact, fact.Predicate)
	}
	return readScopeFactPageBound(col, remaining, read, false, discover)
}

func readScopeFactPageBound(
	col *scopeCollector,
	remaining int,
	read scopeFactPageReader,
	dedup bool,
	discover func(SignedFactRecord) bool,
) ([]SignedFactRecord, error) {
	for attempt := 0; attempt <= len(col.cat.Spaces); attempt++ {
		if col.usage.Truncated {
			return nil, nil
		}
		if remaining <= 0 {
			truncateScope(col, "max_facts_read")
			return nil, nil
		}
		limits, reason := remainingLimits(col, remaining)
		if reason != "" {
			truncateScope(col, reason)
			return nil, nil
		}
		raw, rows, payload, truncated, err := read(limits, remaining)
		if err != nil {
			return nil, err
		}
		if scopePageOverLimit(col, rows, payload, limits.MaxRows) {
			return finalizeScopeFactRead(col, raw, rows, payload, truncated, remaining, limits.MaxRows, dedup), nil
		}
		candidates := raw
		if dedup {
			candidates = dropKnownScopeFacts(col, candidates)
		}
		if len(candidates) > remaining {
			candidates = candidates[:remaining]
		}
		markScopeFactPageDependencies(col, candidates, discover)
		if !hasMissingDependencyEpochs(col) {
			return finalizeScopeFactRead(col, raw, rows, payload, truncated, remaining, limits.MaxRows, dedup), nil
		}
		if !chargeScopeDiscoveryPage(col, len(raw), rows, payload, limits.MaxRows, remaining, "max_facts_read") {
			return nil, nil
		}
		if truncated {
			inferScopeTruncation(col, limits, len(raw), remaining, "max_facts_read")
			return nil, nil
		}
		remaining = col.budget.MaxFactsRead - col.rawFacts
		if remaining <= 0 {
			truncateScope(col, "max_facts_read")
			return nil, nil
		}
		if err := samplePendingEpochs(col); err != nil {
			return nil, err
		}
		if col.usage.Truncated || hasMissingDependencyEpochs(col) {
			return nil, nil
		}
	}
	return nil, nil
}

func markScopeFactPageDependencies(
	col *scopeCollector,
	facts []SignedFactRecord,
	discover func(SignedFactRecord) bool,
) {
	for _, raw := range facts {
		fact := normalizeSignedFact(raw)
		if discover != nil && !discover(fact) {
			continue
		}
		markFactSpaces(col, fact)
	}
}

func finalizeScopeFactRead(
	col *scopeCollector,
	raw []SignedFactRecord,
	rows, payload int,
	truncated bool,
	remaining, maxRows int,
	dedup bool,
) []SignedFactRecord {
	rawLen := len(raw)
	overRows := maxRows > 0 && rows > maxRows
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	overPayload := payload > remainingPayload
	if overRows || overPayload {
		raw = nil
	}
	if dedup {
		raw = dropKnownScopeFacts(col, raw)
	}
	if len(raw) > remaining {
		raw = raw[:remaining]
	}
	kept := retainFactsInPayload(col, raw)
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	if overRows {
		truncateScope(col, "max_rows_scanned")
	}
	if overPayload {
		truncateScope(col, "max_payload_bytes")
	}
	if rawLen >= remaining {
		truncateScope(col, "max_facts_read")
	}
	if truncated && !col.usage.Truncated {
		inferScopeTruncation(col, ReadLimits{MaxRecords: remaining}, rawLen, remaining, "max_facts_read")
	}
	col.rawFacts += rawLen
	return kept
}

func dropKnownScopeFacts(col *scopeCollector, facts []SignedFactRecord) []SignedFactRecord {
	kept := make([]SignedFactRecord, 0, len(facts))
	for _, raw := range facts {
		normalized := normalizeSignedFact(raw)
		if col.factKeys[canonicalFactKey(normalized)] {
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

func loadImportedScopeFacts(col *scopeCollector) error {
	for _, imp := range col.factImportSpaces {
		if col.usage.Truncated {
			break
		}
		facts, err := readScopeSpaceFacts(col, imp.SpacePath, "")
		if err != nil {
			return err
		}
		sourcePreds := sourcePredicates(facts)
		rewritten := rewriteImportedScopeFacts(facts, imp.PredicateAliases)
		accepted := addScopeFactsWithSources(col, rewritten, sourcePreds, true)
		if accepted > 0 && !slices.Contains(col.importedSources, imp.SpacePath) {
			col.importedSources = append(col.importedSources, imp.SpacePath)
		}
	}
	slices.Sort(col.importedSources)
	return nil
}

func rewriteImportedScopeFacts(facts []SignedFactRecord, aliases map[string]string) []SignedFactRecord {
	if len(aliases) == 0 {
		return facts
	}
	out := make([]SignedFactRecord, len(facts))
	for i, fact := range facts {
		if replacement := aliases[fact.Predicate]; replacement != "" {
			fact.Predicate = replacement
		}
		out[i] = fact
	}
	return out
}

func sourcePredicates(facts []SignedFactRecord) []string {
	out := make([]string, len(facts))
	for i, fact := range facts {
		out[i] = fact.Predicate
	}
	return out
}

func addScopeFacts(col *scopeCollector, facts []SignedFactRecord, imported bool) int {
	return addScopeFactsWithSources(col, facts, nil, imported)
}

func addScopeFactsWithSources(
	col *scopeCollector,
	facts []SignedFactRecord,
	sourcePreds []string,
	imported bool,
) int {
	accepted := 0
	for i, raw := range facts {
		fact := normalizeSignedFact(raw)
		sourcePredicate := fact.Predicate
		if i < len(sourcePreds) && sourcePreds[i] != "" {
			sourcePredicate = sourcePreds[i]
		}
		if !scopeFactAcceptedWithSource(col, fact, sourcePredicate, imported) {
			continue
		}
		key := canonicalFactKey(fact)
		if col.factKeys[key] {
			continue
		}
		col.factKeys[key] = true
		col.facts = append(col.facts, fact)
		markFactSpaces(col, fact)
		accepted++
	}
	return accepted
}

func normalizeSignedFact(fact SignedFactRecord) SignedFactRecord {
	out := fact
	out.Args = slices.Clone(fact.Args)
	out.EntityArgIndexes = slices.Clone(fact.EntityArgIndexes)
	roots := slices.Clone(fact.NamespacedRoots)
	slices.Sort(roots)
	out.NamespacedRoots = slices.Compact(roots)
	return out
}

func scopeFactSourceAuthorized(col *scopeCollector, fact SignedFactRecord, sourcePredicate string) bool {
	if !scopeFactLinkConfirmedWithSource(col.cat, fact, sourcePredicate) {
		return false
	}
	if fact.OriginSpacePath != "" {
		readable, err := originSpaceReadable(col.cat, col.caller, fact.OriginSpacePath)
		if err != nil || !readable {
			return false
		}
	}
	for _, entityID := range signedFactEntityIDs(fact) {
		readable, err := entityReadableForCaller(col.cat, col.caller, col.req.ViewerSpacePath, entityID)
		if err != nil || !readable {
			return false
		}
	}
	return true
}

func scopeFactAcceptedWithSource(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
	imported bool,
) bool {
	if !scopeFactSourceAuthorized(col, fact, sourcePredicate) {
		return false
	}
	entityIDs := signedFactEntityIDs(fact)
	for _, entityID := range entityIDs {
		if !imported && !col.selected[entityID] {
			return false
		}
	}
	if !imported && col.req.Mode == ScopeModeRoots && col.hops == 0 && len(entityIDs) > 1 {
		return false
	}
	return true
}

func scopeFactLinkConfirmed(cat CatalogState, fact SignedFactRecord) bool {
	return scopeFactLinkConfirmedWithSource(cat, fact, fact.Predicate)
}

func scopeFactLinkConfirmedWithSource(
	cat CatalogState,
	fact SignedFactRecord,
	sourcePredicate string,
) bool {
	if fact.Predicate == possiblySamePredicate || sourcePredicate == possiblySamePredicate {
		return false
	}
	if fact.OriginSpacePath != "" && !archiveSpaceVisible(cat, fact.OriginSpacePath) {
		return false
	}
	entityIDs := uniqueStrings(signedFactEntityIDs(fact))
	for _, entityID := range entityIDs {
		if !entityActiveInCatalog(cat, entityID) {
			return false
		}
	}
	if fact.PeerLinkID != "" {
		link, ok := cat.PeerLinks[fact.PeerLinkID]
		if !ok || link.Status != PeerLinkActive || link.Predicate != sourcePredicate {
			return false
		}
		if !factMatchesLinkEntities(link, entityIDs) {
			return false
		}
		if linkEvidenceMismatch(link, fact) {
			return false
		}
		if link.EvidenceClaimID != "" &&
			negativeLocatorExists(cat, entityIDs, link.EvidenceOriginSpace, link.EvidenceClaimID, link.Predicate) {
			return false
		}
		return true
	}
	if fact.ClaimID != "" && fact.Polarity != PolarityNegative &&
		negativeLocatorExists(cat, entityIDs, fact.OriginSpacePath, fact.ClaimID, sourcePredicate) {
		return false
	}
	return true
}

func factMatchesLinkEntities(link PeerLink, entityIDs []string) bool {
	if link.SourceEntityID == "" || link.TargetEntityID == "" {
		return false
	}
	roles := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		roles[id] = true
	}
	return roles[link.SourceEntityID] && roles[link.TargetEntityID]
}

func linkEvidenceMismatch(link PeerLink, fact SignedFactRecord) bool {
	if link.EvidenceOriginSpace != "" && fact.OriginSpacePath != link.EvidenceOriginSpace {
		return true
	}
	if link.EvidenceClaimID != "" && fact.ClaimID != link.EvidenceClaimID {
		return true
	}
	return false
}

func negativeLocatorExists(
	cat CatalogState,
	entityIDs []string,
	origin, claim, predicate string,
) bool {
	if claim == "" {
		return false
	}
	for _, entityID := range uniqueSortedStrings(entityIDs) {
		for _, locator := range cat.EntityFactIndex[entityID] {
			if locator.OriginSpacePath != origin || locator.ClaimID != claim ||
				locator.Polarity != PolarityNegative {
				continue
			}
			if predicate != "" && locator.Predicate != "" && locator.Predicate != predicate {
				continue
			}
			return true
		}
	}
	return false
}

func peerLinkBindsEntities(link PeerLink, first, second string) bool {
	return (link.SourceEntityID == first && link.TargetEntityID == second) ||
		(link.SourceEntityID == second && link.TargetEntityID == first)
}

func finishScope(col *scopeCollector) CollectedScope {
	selected := slices.Sorted(maps.Keys(col.selected))
	slices.SortFunc(col.facts, func(a, b SignedFactRecord) int {
		return strings.Compare(canonicalFactKey(a), canonicalFactKey(b))
	})
	usage := col.usage
	usage.EntitiesVisited = len(selected)
	usage.FactsLoaded = len(col.facts)
	if usage.Truncated && usage.TruncationReason == "" {
		usage.TruncationReason = "budget_exceeded"
	}
	coverage := ScopeCoverageComplete
	if usage.Truncated {
		coverage = ScopeCoverageIncompleteBudgetExceeded
	}
	manifest := SnapshotManifest{
		ScopeMode:      col.req.Mode,
		ViewerSpace:    col.req.ViewerSpacePath,
		CaseID:         col.req.CaseID,
		RootEntityIDs:  slices.Clone(col.req.RootEntityIDs),
		ExpandHops:     col.hops,
		CatalogEpoch:   touchedCatalogEpoch(col),
		SpaceEpochs:    maps.Clone(col.epochs),
		RuleVersions:   maps.Clone(col.ruleVersions),
		Budget:         cloneEvalBudget(col.budget),
		CoverageStatus: coverage,
		InputDigest:    computeScopeInputDigest(col, manifestInput{selected: selected, facts: col.facts, withdrawn: col.withdrawn}),
		Complete:       !usage.Truncated,
		TruncatedBy:    usage.TruncationReason,
	}
	if len(manifest.RuleVersions) == 0 {
		manifest.RuleVersions = nil
	}
	return CollectedScope{
		Request:             col.req,
		Manifest:            manifest,
		Usage:               usage,
		SelectedEntities:    selected,
		Facts:               col.facts,
		WithdrawnFacts:      col.withdrawn,
		ImportedFactSources: col.importedSources,
		Ontology:            col.ontology,
	}
}

type manifestInput struct {
	selected  []string
	facts     []SignedFactRecord
	withdrawn []SignedFactRecord
}

func cloneEvalBudget(budget EvalBudget) EvalBudget {
	out := budget
	if budget.MaxHops != nil {
		hops := *budget.MaxHops
		out.MaxHops = &hops
	}
	return out
}

func computeScopeInputDigest(col *scopeCollector, in manifestInput) string {
	var b strings.Builder
	writeDigestField(&b, "mode", string(col.req.Mode))
	writeDigestField(&b, "case", col.req.CaseID)
	writeDigestField(&b, "hops", strconv.Itoa(col.hops))
	for _, root := range col.req.RootEntityIDs {
		writeDigestField(&b, "root", root)
	}
	for _, rule := range sortedRuleDigestLines(col) {
		writeDigestField(&b, "rule", rule)
	}
	for _, entityID := range in.selected {
		writeDigestField(&b, "entity", entityID)
	}
	for _, factID := range sortedFactDigestLines(in.facts) {
		writeDigestField(&b, "fact", factID)
	}
	for _, withdrawnID := range sortedWithdrawnDigestLines(in.withdrawn) {
		writeDigestField(&b, "withdrawn", withdrawnID)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func sortedWithdrawnDigestLines(facts []SignedFactRecord) []string {
	seen := make(map[string]bool, len(facts))
	for _, fact := range facts {
		encoded, err := json.Marshal(normalizeSignedFact(fact))
		if err != nil {
			continue
		}
		seen[string(encoded)] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

func sortedRuleDigestLines(col *scopeCollector) []string {
	seen := make(map[string]bool, len(col.ontology.Rules))
	for _, rule := range col.ontology.Rules {
		seen[ruleDigestIdentity(rule)] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

func ruleDigestIdentity(rule RuleDef) string {
	encoded, err := json.Marshal(rule)
	if err != nil {
		return fmt.Sprintf("rule_marshal_error:%v", err)
	}
	return string(encoded)
}

func sortedFactDigestLines(facts []SignedFactRecord) []string {
	seen := make(map[string]bool, len(facts))
	for _, fact := range facts {
		seen[canonicalFactKey(fact)] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

type canonicalScopeFact struct {
	Predicate        string   `json:"predicate"`
	Args             []string `json:"args"`
	EntityArgIndexes []int    `json:"entity_arg_indexes,omitempty"`
	Polarity         Polarity `json:"polarity"`
	NamespacedRoots  []string `json:"namespaced_roots"`
	OriginSpacePath  string   `json:"origin_space_path,omitempty"`
	ClaimID          string   `json:"claim_id,omitempty"`
}

func canonicalFactKey(fact SignedFactRecord) string {
	normalized := normalizeSignedFact(fact)
	encoded, err := json.Marshal(canonicalScopeFact{
		Predicate:        normalized.Predicate,
		Args:             normalized.Args,
		EntityArgIndexes: normalized.EntityArgIndexes,
		Polarity:         normalized.Polarity,
		NamespacedRoots:  normalized.NamespacedRoots,
		OriginSpacePath:  normalized.OriginSpacePath,
		ClaimID:          normalized.ClaimID,
	})
	if err != nil {
		return fmt.Sprintf("fact_marshal_error:%v", err)
	}
	return string(encoded)
}

func writeDigestField(b *strings.Builder, key, value string) {
	b.WriteString(key)
	b.WriteByte('=')
	b.WriteString(strconv.Itoa(len(value)))
	b.WriteByte(':')
	b.WriteString(value)
	b.WriteByte('\n')
}

func remainingLimits(col *scopeCollector, maxRecords int) (ReadLimits, string) {
	rows := col.budget.MaxRowsScanned - col.usage.RowsRead
	if rows <= 0 {
		return ReadLimits{}, "max_rows_scanned"
	}
	payload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	if payload <= 0 {
		return ReadLimits{}, "max_payload_bytes"
	}
	if maxRecords <= 0 {
		return ReadLimits{}, "max_facts_read"
	}
	return ReadLimits{MaxRecords: maxRecords, MaxRows: rows, MaxPayloadBytes: payload}, ""
}

func inferScopeTruncation(
	col *scopeCollector,
	limits ReadLimits,
	recordCount, recordLimit int,
	recordReason string,
) {
	if col.usage.Truncated {
		return
	}
	switch {
	case col.usage.RowsRead >= col.budget.MaxRowsScanned:
		truncateScope(col, "max_rows_scanned")
	case col.usage.PayloadBytes >= col.budget.MaxPayloadBytes:
		truncateScope(col, "max_payload_bytes")
	case recordLimit > 0 && recordCount >= recordLimit:
		truncateScope(col, recordReason)
	default:
		if limits.MaxRows > 0 && col.usage.RowsRead >= limits.MaxRows {
			truncateScope(col, "max_rows_scanned")
			return
		}
		truncateScope(col, "max_payload_bytes")
	}
}

func accountScopeRows(col *scopeCollector, rows int) {
	if rows <= 0 {
		return
	}
	col.usage.RowsRead += rows
	if col.usage.RowsRead >= col.budget.MaxRowsScanned {
		truncateScope(col, "max_rows_scanned")
	}
}

func accountScopePayload(col *scopeCollector, payloadBytes int) {
	if payloadBytes <= 0 {
		return
	}
	col.usage.PayloadBytes += payloadBytes
	if col.usage.PayloadBytes >= col.budget.MaxPayloadBytes {
		truncateScope(col, "max_payload_bytes")
	}
}

func truncateScope(col *scopeCollector, reason string) {
	if col.usage.Truncated {
		return
	}
	col.usage.Truncated = true
	col.usage.TruncationReason = reason
}

func retainFactsInPayload(col *scopeCollector, facts []SignedFactRecord) []SignedFactRecord {
	remaining := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	if remaining < 0 {
		remaining = 0
	}
	kept := make([]SignedFactRecord, 0, len(facts))
	used := 0
	for _, fact := range facts {
		size := estimateFactBytes(fact)
		if used+size > remaining {
			truncateScope(col, "max_payload_bytes")
			break
		}
		used += size
		kept = append(kept, fact)
		if used == remaining {
			truncateScope(col, "max_payload_bytes")
			break
		}
	}
	return kept
}

func retainEdgesInPayload(col *scopeCollector, edges []EntityNeighborEdge) []EntityNeighborEdge {
	remaining := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	if remaining < 0 {
		remaining = 0
	}
	kept := make([]EntityNeighborEdge, 0, len(edges))
	used := 0
	for _, edge := range edges {
		size := estimateEdgeBytes(edge)
		if used+size > remaining {
			truncateScope(col, "max_payload_bytes")
			break
		}
		used += size
		kept = append(kept, edge)
		if used == remaining {
			truncateScope(col, "max_payload_bytes")
			break
		}
	}
	return kept
}

func estimateOntologyRows(layer OntologyLayer) int {
	return len(layer.Terms) + len(layer.Rules)
}

func estimateOntologyBytes(layer OntologyLayer) int {
	encoded, err := json.Marshal(layer)
	if err != nil {
		return len(layer.Terms)*64 + len(layer.Rules)*128
	}
	return len(encoded)
}

func estimateFactBytes(fact SignedFactRecord) int {
	total := len(fact.Predicate) + len(fact.OriginSpacePath) + len(fact.ClaimID) + len(fact.PeerLinkID) + 32
	for _, arg := range fact.Args {
		total += len(arg)
	}
	for _, root := range fact.NamespacedRoots {
		total += len(root)
	}
	total += len(fact.EntityArgIndexes) * 8
	return total
}

func estimateFactsBytes(facts []SignedFactRecord) int {
	total := 0
	for _, fact := range facts {
		total += estimateFactBytes(fact)
	}
	return total
}

func estimateEdgeBytes(edge EntityNeighborEdge) int {
	return len(edge.EdgeID) + len(edge.NeighborEntityID) + len(edge.NeighborSpacePath) +
		len(edge.Predicate) + len(edge.OriginSpacePath) + len(edge.ClaimID) + len(edge.PeerLinkID) + 32
}

func estimateEdgesBytes(edges []EntityNeighborEdge) int {
	total := 0
	for _, edge := range edges {
		total += estimateEdgeBytes(edge)
	}
	return total
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func uniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || slices.Contains(out, value) {
			continue
		}
		out = append(out, value)
	}
	return out
}

func uniqueSortedStrings(values []string) []string {
	out := uniqueStrings(values)
	slices.Sort(out)
	return out
}

func markSpaceDependency(col *scopeCollector, rawPath string) {
	if strings.TrimSpace(rawPath) == "" {
		return
	}
	path, err := NormalizeSpacePath(rawPath)
	if err != nil {
		return
	}
	if _, ok := col.cat.Spaces[path]; !ok {
		return
	}
	readable, err := originSpaceReadable(col.cat, col.caller, path)
	if err != nil || !readable {
		return
	}
	col.dependencySpaces[path] = true
}

func markEntitySpaces(col *scopeCollector, entityID string) {
	if meta, ok := col.cat.EntityRegistry[entityID]; ok {
		markSpaceDependency(col, meta.OwnerSpacePath)
	}
	visible, _ := splitEntityFootprints(col.cat, col.caller, col.cat.EntityFootprints[entityID])
	for _, fp := range visible {
		markSpaceDependency(col, fp.SpacePath)
	}
	for _, locator := range col.cat.EntityFactIndex[entityID] {
		markSpaceDependency(col, locator.OriginSpacePath)
	}
}

func markEdgeSpaces(col *scopeCollector, from string, edge EntityNeighborEdge) {
	markEntitySpaces(col, from)
	markEntitySpaces(col, edge.NeighborEntityID)
	markSpaceDependency(col, edge.OriginSpacePath)
	markSpaceDependency(col, edge.NeighborSpacePath)
	if strings.TrimSpace(edge.PeerLinkID) != "" {
		col.touchedLinks[edge.PeerLinkID] = true
	}
	if link, ok := col.cat.PeerLinks[edge.PeerLinkID]; ok {
		markSpaceDependency(col, link.EvidenceOriginSpace)
		markSpaceDependency(col, link.SourceSpacePath)
		markSpaceDependency(col, link.TargetSpacePath)
	}
}

func markFactSpaces(col *scopeCollector, fact SignedFactRecord) {
	markSpaceDependency(col, fact.OriginSpacePath)
	for _, entityID := range signedFactEntityIDs(fact) {
		markEntitySpaces(col, entityID)
	}
	for _, root := range fact.NamespacedRoots {
		if idx := strings.IndexByte(root, '#'); idx > 0 {
			markSpaceDependency(col, root[:idx])
		}
	}
	if strings.TrimSpace(fact.PeerLinkID) != "" {
		col.touchedLinks[fact.PeerLinkID] = true
	}
	if link, ok := col.cat.PeerLinks[fact.PeerLinkID]; ok {
		markSpaceDependency(col, link.EvidenceOriginSpace)
		markSpaceDependency(col, link.SourceSpacePath)
		markSpaceDependency(col, link.TargetSpacePath)
	}
}

func samplePendingEpochs(col *scopeCollector) error {
	if col.usage.Truncated {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(col.dependencySpaces)) {
		if col.usage.Truncated {
			break
		}
		if _, ok := col.epochs[path]; ok {
			continue
		}
		if _, ok := col.cat.Spaces[path]; !ok {
			continue
		}
		epoch, ok, err := readSpaceEpochDependency(col, path)
		if err != nil {
			return err
		}
		if ok {
			col.epochs[path] = epoch
		}
	}
	return nil
}

func recordScopeDependencies(col *scopeCollector) error {
	if col.usage.Truncated {
		return nil
	}
	return samplePendingEpochs(col)
}

func readSpaceEpochDependency(col *scopeCollector, path string) (uint64, bool, error) {
	if col.usage.Truncated {
		return 0, false, nil
	}
	limits, reason := remainingLimits(col, 1)
	if reason != "" {
		truncateScope(col, reason)
		return 0, false, nil
	}
	if reader, ok := col.reader.(SpaceEpochReader); ok {
		epoch, err := reader.ReadSpaceEpoch(path)
		if err != nil {
			return 0, false, err
		}
		if !chargeSpaceEpochCost(col, 1, len(path)+16, limits, false) {
			return 0, false, nil
		}
		return epoch, true, nil
	}
	if br, ok := col.reader.(BudgetedGraphReader); ok {
		epoch, _, rows, payload, truncated, err := br.ReadSpaceEpochAndOntologyBounded(path, "", limits)
		if err != nil {
			return 0, false, err
		}
		if !chargeSpaceEpochCost(col, rows, payload, limits, truncated) {
			return 0, false, nil
		}
		return epoch, true, nil
	}
	epoch, layer, err := col.reader.ReadSpaceEpochAndOntology(path, "")
	if err != nil {
		return 0, false, err
	}
	if !chargeSpaceEpochCost(col, estimateOntologyRows(layer), estimateOntologyBytes(layer), limits, false) {
		return 0, false, nil
	}
	return epoch, true, nil
}

func chargeSpaceEpochCost(
	col *scopeCollector,
	rows, payload int,
	limits ReadLimits,
	truncated bool,
) bool {
	accountScopeRows(col, rows)
	accountScopePayload(col, payload)
	overRows := rows > limits.MaxRows
	overPayload := payload > limits.MaxPayloadBytes
	if overRows || overPayload {
		if overRows {
			truncateScope(col, "max_rows_scanned")
		}
		if overPayload {
			truncateScope(col, "max_payload_bytes")
		}
		return false
	}
	if truncated && !col.usage.Truncated {
		inferScopeTruncation(col, limits, 1, 1, "")
	}
	return true
}

type catalogTouches struct {
	spaces   map[string]bool
	entities map[string]bool
	links    map[string]bool
}

func touchedCatalogEpoch(col *scopeCollector) uint64 {
	entities := make(map[string]bool, len(col.selected)+len(col.req.RootEntityIDs))
	for id := range col.selected {
		entities[id] = true
	}
	for _, root := range col.req.RootEntityIDs {
		entities[root] = true
	}
	spaces := make(map[string]bool, len(col.dependencySpaces)+1)
	spaces[col.req.ViewerSpacePath] = true
	for path := range col.dependencySpaces {
		spaces[path] = true
	}
	for path := range col.epochs {
		spaces[path] = true
	}
	return catalogEpochOf(col.cat, catalogTouches{
		spaces:   spaces,
		entities: entities,
		links:    col.touchedLinks,
	})
}

func catalogEpochOf(cat CatalogState, touches catalogTouches) uint64 {
	if cat.Generation > 0 {
		return versionedCatalogEpoch(cat)
	}
	encoded, err := json.Marshal(buildCatalogDigest(cat, touches))
	if err != nil {
		encoded = []byte(fmt.Sprintf("catalog-marshal-error:%v", err))
	}
	sum := sha256.Sum256(encoded)
	return binary.BigEndian.Uint64(sum[:8])
}

// versionedCatalogEpoch keeps the epoch bounded to catalog-level metadata for
// generation-bearing catalogs. Per-entity maps such as PeerLinks and
// EntityFactIndex are never scanned; domain mutations advance Generation.
func versionedCatalogEpoch(cat CatalogState) uint64 {
	digest := struct {
		Generation uint64 `json:"generation"`
	}{
		Generation: cat.Generation,
	}
	encoded, err := json.Marshal(digest)
	if err != nil {
		encoded = []byte(fmt.Sprintf("catalog-marshal-error:%v", err))
	}
	sum := sha256.Sum256(encoded)
	return binary.BigEndian.Uint64(sum[:8])
}

type catalogDigest struct {
	Generation           uint64                   `json:"generation,omitempty"`
	Spaces               []catalogSpaceDigest     `json:"spaces"`
	AgentCeilings        []catalogCeilingDigest   `json:"agent_ceilings"`
	EntityFootprints     []catalogFootprintDigest `json:"entity_footprints"`
	EntityRegistry       []catalogEntityDigest    `json:"entity_registry"`
	PeerLinks            []catalogPeerLinkDigest  `json:"peer_links"`
	EntityFactIndex      []catalogFactIndexDigest `json:"entity_fact_index"`
	PeerLinkCount        int                      `json:"peer_link_count"`
	EntityFactIndexCount int                      `json:"entity_fact_index_count"`
}

type catalogSpaceDigest struct {
	Path                    string                `json:"path"`
	VaultFence              bool                  `json:"vault_fence"`
	ExplicitAgentMode       string                `json:"explicit_agent_mode,omitempty"`
	UserGrants              []catalogGrantDigest  `json:"user_grants"`
	PackageVisibility       Visibility            `json:"package_visibility,omitempty"`
	DefaultObjectVisibility Visibility            `json:"default_object_visibility,omitempty"`
	Imports                 []catalogImportDigest `json:"imports"`
	Archived                bool                  `json:"archived,omitempty"`
	ArchivedAtSeq           uint64                `json:"archived_at_seq,omitempty"`
	ArchivedBy              string                `json:"archived_by,omitempty"`
	ArchiveBatchID          string                `json:"archive_batch_id,omitempty"`
	ArchiveMode             string                `json:"archive_mode,omitempty"`
}

type catalogGrantDigest struct {
	UserID string         `json:"user_id"`
	Mask   PermissionMask `json:"mask"`
}

type catalogImportDigest struct {
	SpacePath        string         `json:"space_path"`
	Mode             ImportMode     `json:"mode,omitempty"`
	PredicateAliases []catalogAlias `json:"predicate_aliases"`
}

type catalogAlias struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type catalogCeilingDigest struct {
	AgentID         string         `json:"agent_id"`
	MaxPerm         PermissionMask `json:"max_perm"`
	AllowedPrefixes []string       `json:"allowed_prefixes"`
}

type catalogFootprintDigest struct {
	EntityID string           `json:"entity_id"`
	Entries  []FootprintEntry `json:"entries"`
}

type catalogEntityDigest struct {
	EntityID        string     `json:"entity_id"`
	OwnerSpacePath  string     `json:"owner_space_path"`
	Visibility      Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks bool       `json:"auto_accept_links"`
	Archived        bool       `json:"archived,omitempty"`
	ArchivedAtSeq   uint64     `json:"archived_at_seq,omitempty"`
	ArchivedBy      string     `json:"archived_by,omitempty"`
	ArchiveBatchID  string     `json:"archive_batch_id,omitempty"`
	ArchiveMode     string     `json:"archive_mode,omitempty"`
	ObjectKind      ObjectKind `json:"object_kind,omitempty"`
}

type catalogPeerLinkDigest struct {
	LinkID              string                   `json:"link_id"`
	SourceSpacePath     string                   `json:"source_space_path"`
	SourceEntityID      string                   `json:"source_entity_id"`
	TargetSpacePath     string                   `json:"target_space_path"`
	TargetEntityID      string                   `json:"target_entity_id"`
	Predicate           string                   `json:"predicate"`
	EvidenceOriginSpace string                   `json:"evidence_origin_space"`
	EvidenceClaimID     string                   `json:"evidence_claim_id"`
	Version             uint64                   `json:"version"`
	Status              PeerLinkStatus           `json:"status"`
	AutoAccepted        bool                     `json:"auto_accepted"`
	ProposedByPrincipal protocol.CallerPrincipal `json:"proposed_by_principal"`
	LastModifiedBy      string                   `json:"last_modified_by"`
	SourceApprovedBy    string                   `json:"source_approved_by"`
	TargetReviewedBy    string                   `json:"target_reviewed_by"`
	ReviewComment       string                   `json:"review_comment"`
	RevokedBySpace      string                   `json:"revoked_by_space"`
	RevokedByActor      string                   `json:"revoked_by_actor"`
	RevokeReason        string                   `json:"revoke_reason"`
}

type catalogFactIndexDigest struct {
	EntityID string        `json:"entity_id"`
	Locators []FactLocator `json:"locators"`
}

func buildCatalogDigest(cat CatalogState, touches catalogTouches) catalogDigest {
	return catalogDigest{
		Generation:           cat.Generation,
		Spaces:               buildCatalogSpaces(cat.Spaces, touches.spaces),
		AgentCeilings:        buildCatalogCeilings(cat.AgentCeilings),
		EntityFootprints:     buildCatalogFootprints(cat.EntityFootprints, touches.entities),
		EntityRegistry:       buildCatalogEntities(cat.EntityRegistry, touches.entities),
		PeerLinks:            buildCatalogPeerLinks(cat.PeerLinks, touches),
		EntityFactIndex:      buildCatalogFactIndex(cat.EntityFactIndex, touches.entities),
		PeerLinkCount:        len(cat.PeerLinks),
		EntityFactIndexCount: len(cat.EntityFactIndex),
	}
}

func catalogDigestKeys(touched map[string]bool, full func() []string) []string {
	if touched == nil {
		return full()
	}
	keys := make([]string, 0, len(touched))
	for key := range touched {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func buildCatalogSpaces(spaces map[string]SpaceNode, touched map[string]bool) []catalogSpaceDigest {
	keys := catalogDigestKeys(touched, func() []string { return slices.Sorted(maps.Keys(spaces)) })
	out := make([]catalogSpaceDigest, 0, len(keys))
	for _, path := range keys {
		node, ok := spaces[path]
		if !ok {
			continue
		}
		out = append(out, catalogSpaceDigest{
			Path: path, VaultFence: node.VaultFence,
			ExplicitAgentMode:       explicitAgentModeString(node.ExplicitAgentMode),
			UserGrants:              buildCatalogGrants(node.UserGrants),
			PackageVisibility:       node.PackageVisibility,
			DefaultObjectVisibility: node.DefaultObjectVisibility,
			Imports:                 buildCatalogImports(node.Imports),
			Archived:                node.Archived,
			ArchivedAtSeq:           node.ArchivedAtSeq,
			ArchivedBy:              node.ArchivedBy,
			ArchiveBatchID:          node.ArchiveBatchID,
			ArchiveMode:             node.ArchiveMode,
		})
	}
	return out
}

func explicitAgentModeString(mode *AgentMode) string {
	if mode == nil {
		return ""
	}
	return string(*mode)
}

func buildCatalogGrants(grants map[string]PermissionMask) []catalogGrantDigest {
	out := make([]catalogGrantDigest, 0, len(grants))
	for _, userID := range slices.Sorted(maps.Keys(grants)) {
		out = append(out, catalogGrantDigest{UserID: userID, Mask: grants[userID]})
	}
	return out
}

func buildCatalogImports(imports []PackageImport) []catalogImportDigest {
	cloned := slices.Clone(imports)
	slices.SortFunc(cloned, func(a, b PackageImport) int {
		if c := strings.Compare(a.SpacePath, b.SpacePath); c != 0 {
			return c
		}
		return strings.Compare(string(a.Mode), string(b.Mode))
	})
	out := make([]catalogImportDigest, 0, len(cloned))
	for _, imp := range cloned {
		aliases := make([]catalogAlias, 0, len(imp.PredicateAliases))
		for _, from := range slices.Sorted(maps.Keys(imp.PredicateAliases)) {
			aliases = append(aliases, catalogAlias{From: from, To: imp.PredicateAliases[from]})
		}
		out = append(out, catalogImportDigest{
			SpacePath: imp.SpacePath, Mode: imp.Mode, PredicateAliases: aliases,
		})
	}
	return out
}

func buildCatalogCeilings(ceilings map[string]AgentCeiling) []catalogCeilingDigest {
	out := make([]catalogCeilingDigest, 0, len(ceilings))
	for _, id := range slices.Sorted(maps.Keys(ceilings)) {
		ceiling := ceilings[id].Clone()
		slices.Sort(ceiling.AllowedPrefixes)
		out = append(out, catalogCeilingDigest(ceiling))
	}
	return out
}

func buildCatalogFootprints(footprints map[string][]FootprintEntry, touched map[string]bool) []catalogFootprintDigest {
	keys := catalogDigestKeys(touched, func() []string { return slices.Sorted(maps.Keys(footprints)) })
	out := make([]catalogFootprintDigest, 0, len(keys))
	for _, entityID := range keys {
		entries, ok := footprints[entityID]
		if !ok {
			continue
		}
		entries = slices.Clone(entries)
		slices.SortFunc(entries, compareFootprintEntry)
		out = append(out, catalogFootprintDigest{EntityID: entityID, Entries: entries})
	}
	return out
}

func buildCatalogEntities(entities map[string]EntityMeta, touched map[string]bool) []catalogEntityDigest {
	keys := catalogDigestKeys(touched, func() []string { return slices.Sorted(maps.Keys(entities)) })
	out := make([]catalogEntityDigest, 0, len(keys))
	for _, id := range keys {
		meta, ok := entities[id]
		if !ok {
			continue
		}
		out = append(out, catalogEntityDigest(meta))
	}
	return out
}

func buildCatalogPeerLinks(links map[string]PeerLink, touches catalogTouches) []catalogPeerLinkDigest {
	// Legacy (zero-generation) fallback only: digest explicitly touched links
	// plus links incident to touched entities. Links are never resolved by
	// touched space, so unrelated links in a shared directory cannot become
	// dependencies of every query.
	matched := make(map[string]bool, len(touches.links))
	for id := range touches.links {
		if _, ok := links[id]; ok {
			matched[id] = true
		}
	}
	for id, link := range links {
		if touches.entities[link.SourceEntityID] || touches.entities[link.TargetEntityID] {
			matched[id] = true
		}
	}
	ids := make([]string, 0, len(matched))
	for id := range matched {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]catalogPeerLinkDigest, 0, len(ids))
	for _, id := range ids {
		out = append(out, catalogPeerLinkDigest(links[id]))
	}
	return out
}

func buildCatalogFactIndex(index map[string][]FactLocator, touched map[string]bool) []catalogFactIndexDigest {
	keys := catalogDigestKeys(touched, func() []string { return slices.Sorted(maps.Keys(index)) })
	out := make([]catalogFactIndexDigest, 0, len(keys))
	for _, entityID := range keys {
		raw, ok := index[entityID]
		if !ok {
			continue
		}
		locators := cloneFactLocators(raw)
		slices.SortFunc(locators, compareFactLocatorDigest)
		out = append(out, catalogFactIndexDigest{EntityID: entityID, Locators: locators})
	}
	return out
}

func compareFactLocatorDigest(a, b FactLocator) int {
	fieldsA := []string{a.OriginSpacePath, a.ClaimID, a.Predicate, string(a.Polarity), a.PeerLinkID, strings.Join(a.EntityArgIDs, "\x00")}
	fieldsB := []string{b.OriginSpacePath, b.ClaimID, b.Predicate, string(b.Polarity), b.PeerLinkID, strings.Join(b.EntityArgIDs, "\x00")}
	for i := range fieldsA {
		if c := strings.Compare(fieldsA[i], fieldsB[i]); c != 0 {
			return c
		}
	}
	return 0
}
