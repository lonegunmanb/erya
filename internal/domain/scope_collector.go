package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	EntityArgIndexes []int    `json:"entity_arg_indexes,omitempty"` //nolint:tmgocheck // canonical NIB replay input digest hashes SignedFactRecord; omitempty preserves wire/digest compatibility for queued zero-arity payloads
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

// SchemaDependencyReader is the legacy record-limited adapter extension used by
// the read-side two-phase scope collector to fetch instance_of, subtype_of, and
// process_bind facts for target entities without mixing schema rows into
// business BFS. Implementations must not scan more than maxRecords storage rows
// and must report rowsScanned; the collector fails closed on reported overruns.
type SchemaDependencyReader interface {
	LoadSchemaDependencies(entityIDs []string, maxRecords int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
}

// BoundedSchemaDependencyReader is the request-bound extension for schema
// dependency loading. Implementations must honor ReadLimits before I/O.
type BoundedSchemaDependencyReader interface {
	LoadSchemaDependenciesBounded(entityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// ErrIncompatibleTwoPhaseReader is returned when a schema-capable reader does
// not implement the business-only two-phase read contract. Two-phase scopes
// fail closed instead of falling back to mixed pages that could include
// reverse schema bindings.
var ErrIncompatibleTwoPhaseReader = errors.New("domain: schema-capable reader lacks two-phase business-only methods")

// BusinessFactReader is the two-phase adapter contract that excludes schema
// bindings (instance_of, subtype_of, process_bind) before storage I/O and row
// accounting. Schema-capable readers must implement it; readers without schema
// capability keep the legacy mixed BudgetedGraphReader fallback.
type BusinessFactReader interface {
	LookupBusinessFactLocators(entityIDs []string) []FactLocator
	ReadBusinessEntityFactsBounded(entityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
	ReadBusinessSpaceFactsBounded(spacePath, caseID string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
	ReadBusinessFactsByLocatorsBounded(locators []FactLocator, caseID string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// TwoPhaseWithdrawalHistoryReader is an optional extension for schema-capable
// readers that exposes retracted ordinary business history plus forward schema
// history without reading reverse schema rows indexed under a target.
type TwoPhaseWithdrawalHistoryReader interface {
	ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligibleEntityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
}

// TwoPhaseWithdrawalSpaceHistoryReader is the space-scoped counterpart for
// DIRECTORY and imported-space history. Implementations return business-only
// history for the space plus forward schema history whose endpoints are
// eligible, excluding reverse schema rows before I/O.
type TwoPhaseWithdrawalSpaceHistoryReader interface {
	ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath string, eligibleEntityIDs []string, limits ReadLimits) (facts []SignedFactRecord, rowsScanned, payloadBytes int, truncated bool, err error)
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
	schemaCapable    bool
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
	schemaCapable := HasSchemaDependencyReader(reader)
	if schemaCapable {
		if _, ok := reader.(BusinessFactReader); !ok {
			return CollectedScope{}, ErrIncompatibleTwoPhaseReader
		}
	}
	col := &scopeCollector{
		reader:           reader,
		schemaCapable:    schemaCapable,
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
	if err := collectSchemaDependencies(col); err != nil {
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
		rows = scopeOntologyRowEstimate(col, layer)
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
	if !scopeEdgeConfirmedForScope(col, from, edge) {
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

type negativeLocatorLookup func(entityIDs []string, origin, claim, predicate string) bool

func scopeEdgeConfirmed(cat CatalogState, from string, edge EntityNeighborEdge) bool {
	return scopeEdgeConfirmedWithLookup(cat, from, edge, func(entityIDs []string, origin, claim, predicate string) bool {
		return negativeLocatorExists(cat, entityIDs, origin, claim, predicate)
	})
}

func scopeEdgeConfirmedForScope(col *scopeCollector, from string, edge EntityNeighborEdge) bool {
	return scopeEdgeConfirmedWithLookup(col.cat, from, edge, func(entityIDs []string, origin, claim, predicate string) bool {
		return scopeNegativeLocatorExists(col, entityIDs, origin, claim, predicate)
	})
}

func scopeEdgeConfirmedWithLookup(
	cat CatalogState,
	from string,
	edge EntityNeighborEdge,
	negative negativeLocatorLookup,
) bool {
	neighbor := strings.TrimSpace(edge.NeighborEntityID)
	if neighbor == "" || edge.Predicate == possiblySamePredicate || isSchemaBindingPredicate(edge.Predicate) {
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
			negative(endpoints, link.EvidenceOriginSpace, link.EvidenceClaimID, link.Predicate) {
			return false
		}
	}
	if edge.ClaimID != "" &&
		negative(endpoints, edge.OriginSpacePath, edge.ClaimID, edge.Predicate) {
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
			if !scopeEdgeConfirmedForScope(col, from, edge) {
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
	if col.usage.Truncated || !hasWithdrawalReader(col) {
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

func hasWithdrawalReader(col *scopeCollector) bool {
	if col.schemaCapable {
		if _, ok := col.reader.(TwoPhaseWithdrawalHistoryReader); ok {
			return true
		}
		if _, ok := col.reader.(TwoPhaseWithdrawalSpaceHistoryReader); ok {
			return true
		}
	}
	if _, ok := col.reader.(BoundedWithdrawalHistoryReader); ok {
		return true
	}
	_, ok := col.reader.(WithdrawalHistoryReader)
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
	if col.schemaCapable {
		tw, ok := col.reader.(TwoPhaseWithdrawalHistoryReader)
		if !ok {
			return func(ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
				return nil, 0, 0, false, ErrIncompatibleTwoPhaseReader
			}
		}
		eligible := slices.Sorted(maps.Keys(col.selected))
		return func(limits ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
			return tw.ReadTwoPhaseWithdrawnEntityFactsBounded(entityIDs, eligible, limits)
		}
	}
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
	if col.schemaCapable {
		tw, ok := col.reader.(TwoPhaseWithdrawalSpaceHistoryReader)
		if !ok {
			return func(ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
				return nil, 0, 0, false, ErrIncompatibleTwoPhaseReader
			}
		}
		eligible := slices.Sorted(maps.Keys(col.selected))
		return func(limits ReadLimits) ([]SignedFactRecord, int, int, bool, error) {
			return tw.ReadTwoPhaseWithdrawnSpaceFactsBounded(spacePath, eligible, limits)
		}
	}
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
		fact, sourcePredicate, ok := acceptWithdrawnFact(col, rawFact, aliases, imported)
		if !ok {
			continue
		}
		key := canonicalFactKey(fact)
		if col.withdrawnKeys[key] {
			continue
		}
		col.withdrawnKeys[key] = true
		col.withdrawn = append(col.withdrawn, fact)
		if col.schemaCapable &&
			(isSchemaBindingPredicate(fact.Predicate) || isSchemaBindingPredicate(sourcePredicate)) {
			markSchemaFactSpaces(col, fact)
		} else {
			markFactSpaces(col, fact)
		}
	}
	return nil
}

func acceptWithdrawnFact(
	col *scopeCollector,
	raw SignedFactRecord,
	aliases map[string]string,
	imported bool,
) (SignedFactRecord, string, bool) {
	fact := normalizeSignedFact(raw)
	sourcePredicate := fact.Predicate
	if replacement := aliases[fact.Predicate]; replacement != "" {
		fact.Predicate = replacement
	}
	if !scopeWithdrawnFactAccepted(col, fact, sourcePredicate, imported) {
		return SignedFactRecord{}, "", false
	}
	if imported {
		if fact.CaseID != "" {
			return SignedFactRecord{}, "", false
		}
	} else if !withdrawnFactCaseVisible(col.req.CaseID, fact) {
		return SignedFactRecord{}, "", false
	}
	return fact, sourcePredicate, true
}

func scopeWithdrawnFactAccepted(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
	imported bool,
) bool {
	if col.schemaCapable && (isSchemaBindingPredicate(fact.Predicate) || isSchemaBindingPredicate(sourcePredicate)) {
		// Historical schema bindings stay eligible for WITHDRAWN attribution,
		// but only through the withdrawal case, ACL and package rules. They
		// never become active facts or selected entities.
		if !schemaFactVisibleWithPredicate(col, fact, sourcePredicate) {
			return false
		}
	} else if !scopeFactSourceCommonAuthorized(col, fact, sourcePredicate) {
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

func businessLocatorsForEntities(col *scopeCollector, entityIDs []string) map[string][]FactLocator {
	out := make(map[string][]FactLocator, len(entityIDs))
	if !col.schemaCapable {
		for _, id := range entityIDs {
			out[id] = col.cat.EntityFactIndex[id]
		}
		return out
	}
	ids := uniqueSortedStrings(entityIDs)
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	reader := col.reader.(BusinessFactReader)
	locators := reader.LookupBusinessFactLocators(ids)
	seen := make(map[string]map[string]bool, len(ids))
	for _, locator := range locators {
		if isSchemaBindingPredicate(locator.Predicate) {
			continue
		}
		key := projectedLocatorKey(locator)
		for _, id := range locator.EntityArgIDs {
			if !requested[id] {
				continue
			}
			if seen[id] == nil {
				seen[id] = make(map[string]bool)
			}
			if seen[id][key] {
				continue
			}
			seen[id][key] = true
			out[id] = append(out[id], locator)
		}
	}
	return out
}

func businessLocators(col *scopeCollector, entityID string) []FactLocator {
	return businessLocatorsForEntities(col, []string{entityID})[entityID]
}

func directoryEntityNeedsFactRead(col *scopeCollector, entityID string) bool {
	meta, ok := col.cat.EntityRegistry[entityID]
	if !ok || meta.OwnerSpacePath != col.req.ViewerSpacePath {
		return true
	}
	var locators []FactLocator
	if col.schemaCapable {
		// Two-phase scopes load schema bindings through Phase 2 for selected
		// entities. Reverse schema locators under a local type are not ordinary
		// external business fact sources and must not schedule sibling reads.
		locators = businessLocators(col, entityID)
	} else {
		locators = col.cat.EntityFactIndex[entityID]
	}
	for _, locator := range locators {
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

type projectedEntityFactPlan struct {
	origins  []string
	expected map[string]map[string]FactLocator
}

func readScopeEntityFacts(col *scopeCollector, entityIDs []string, dedup bool) ([]SignedFactRecord, error) {
	if len(entityIDs) == 0 || col.usage.Truncated {
		return nil, nil
	}
	normalIDs := entityIDs
	var projected projectedEntityFactPlan
	if col.schemaCapable {
		normalIDs, projected = splitSchemaCapableEntityReads(col, entityIDs)
	}
	for _, origin := range projected.origins {
		markSpaceDependency(col, origin)
	}
	if err := samplePendingEpochs(col); err != nil {
		return nil, err
	}
	var out []SignedFactRecord
	if len(normalIDs) > 0 && !col.usage.Truncated {
		facts, err := readScopeEntityFactsPage(col, normalIDs, dedup)
		if err != nil {
			return nil, err
		}
		out = append(out, facts...)
	}
	if len(projected.origins) > 0 && !col.usage.Truncated {
		facts, err := readProjectedBusinessSpaceFacts(col, projected, dedup)
		if err != nil {
			return nil, err
		}
		out = append(out, facts...)
	}
	return out, nil
}

// splitSchemaCapableEntityReads projects schema-capable entity reads onto the
// catalog's ordinary business locator origins. Entities with catalog locators
// are read from those business-only origins instead of the mixed entity page,
// so reverse schema bindings indexed under a target are never fetched.
func splitSchemaCapableEntityReads(
	col *scopeCollector,
	entityIDs []string,
) ([]string, projectedEntityFactPlan) {
	plan := projectedEntityFactPlan{expected: make(map[string]map[string]FactLocator)}
	normal := make([]string, 0, len(entityIDs))
	imported := make(map[string]bool, len(col.factImportSpaces))
	for _, imp := range col.factImportSpaces {
		imported[imp.SpacePath] = true
	}
	origins := make(map[string]bool)
	for _, entityID := range entityIDs {
		if _, hasCatalogLocators := col.cat.EntityFactIndex[entityID]; !hasCatalogLocators {
			normal = append(normal, entityID)
			continue
		}
		for _, locator := range businessLocators(col, entityID) {
			origin, err := NormalizeSpacePath(locator.OriginSpacePath)
			if err != nil || imported[origin] {
				continue
			}
			if col.req.Mode == ScopeModeDirectory && origin == col.req.ViewerSpacePath {
				continue
			}
			readable, err := originSpaceReadable(col.cat, col.caller, origin)
			if err != nil || !readable {
				continue
			}
			origins[origin] = true
			if plan.expected[origin] == nil {
				plan.expected[origin] = make(map[string]FactLocator)
			}
			plan.expected[origin][projectedLocatorKey(locator)] = locator
		}
	}
	plan.origins = slices.Sorted(maps.Keys(origins))
	return normal, plan
}

func readScopeEntityFactsPage(col *scopeCollector, entityIDs []string, dedup bool) ([]SignedFactRecord, error) {
	remaining := col.budget.MaxFactsRead - col.rawFacts
	if remaining <= 0 {
		truncateScope(col, "max_facts_read")
		return nil, nil
	}
	read := func(limits ReadLimits, remaining int) ([]SignedFactRecord, int, int, bool, error) {
		if col.schemaCapable {
			bfr, ok := col.reader.(BusinessFactReader)
			if !ok {
				return nil, 0, 0, false, ErrIncompatibleTwoPhaseReader
			}
			return bfr.ReadBusinessEntityFactsBounded(entityIDs, limits)
		}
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

func readProjectedBusinessSpaceFacts(
	col *scopeCollector,
	plan projectedEntityFactPlan,
	dedup bool,
) ([]SignedFactRecord, error) {
	var out []SignedFactRecord
	for _, origin := range plan.origins {
		if col.usage.Truncated {
			break
		}
		expected := plan.expected[origin]
		if len(expected) == 0 {
			continue
		}
		facts, err := readScopeSpaceFactsProjected(col, origin, expected, dedup)
		if err != nil {
			return nil, err
		}
		out = append(out, facts...)
	}
	return out, nil
}

func readScopeSpaceFactsProjected(
	col *scopeCollector,
	spacePath string,
	expected map[string]FactLocator,
	dedup bool,
) ([]SignedFactRecord, error) {
	if col.usage.Truncated {
		return nil, nil
	}
	remaining := col.budget.MaxFactsRead - col.rawFacts
	if remaining <= 0 {
		truncateScope(col, "max_facts_read")
		return nil, nil
	}
	// A viewer case overlay may only contribute projected case-local evidence
	// from the viewer's own base space. Unimported external origins are read
	// globally so a same-named overlay in another space never leaks in.
	caseID := ""
	if spacePath == col.req.ViewerSpacePath {
		caseID = col.req.CaseID
	}
	expectedKeys := make(map[string]bool, len(expected))
	for key := range expected {
		expectedKeys[key] = true
	}
	read := func(limits ReadLimits, remaining int) ([]SignedFactRecord, int, int, bool, error) {
		bfr, ok := col.reader.(BusinessFactReader)
		if !ok {
			return nil, 0, 0, false, ErrIncompatibleTwoPhaseReader
		}
		locators := make([]FactLocator, 0, len(expected))
		for _, key := range slices.Sorted(maps.Keys(expected)) {
			locators = append(locators, expected[key])
		}
		facts, rows, payload, truncated, err := bfr.ReadBusinessFactsByLocatorsBounded(locators, caseID, limits)
		if err != nil {
			return nil, rows, payload, truncated, err
		}
		return filterProjectedBusinessFacts(facts, expectedKeys, spacePath, caseID), rows, payload, truncated, nil
	}
	discover := func(fact SignedFactRecord) bool {
		return scopeFactAcceptedWithSource(col, fact, fact.Predicate, false)
	}
	return readScopeFactPageBound(col, remaining, read, dedup, discover)
}

func filterProjectedBusinessFacts(
	facts []SignedFactRecord,
	expected map[string]bool,
	originSpacePath, activeCaseID string,
) []SignedFactRecord {
	kept := make([]SignedFactRecord, 0, len(facts))
	for _, raw := range facts {
		fact := normalizeSignedFact(raw)
		if fact.OriginSpacePath != originSpacePath {
			continue
		}
		if !expected[projectedFactKey(fact)] {
			continue
		}
		if !withdrawnFactCaseVisible(activeCaseID, fact) {
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

func projectedFactKey(fact SignedFactRecord) string {
	return fact.OriginSpacePath + "\x00" + fact.ClaimID + "\x00" +
		fact.Predicate + "\x00" + string(fact.Polarity)
}

func projectedLocatorKey(locator FactLocator) string {
	return locator.OriginSpacePath + "\x00" + locator.ClaimID + "\x00" +
		locator.Predicate + "\x00" + string(locator.Polarity)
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
		if col.schemaCapable {
			bfr, ok := col.reader.(BusinessFactReader)
			if !ok {
				return nil, 0, 0, false, ErrIncompatibleTwoPhaseReader
			}
			return bfr.ReadBusinessSpaceFactsBounded(spacePath, caseID, limits)
		}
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
	// Two-phase scopes (readers exposing the schema SPI) route schema bindings
	// exclusively through authorized forward schema loading in Phase 2. Legacy
	// readers without the schema SPI keep the historical behavior where schema
	// predicates are ordinary facts in Phase 1.
	if col.schemaCapable && (isSchemaBindingPredicate(fact.Predicate) || isSchemaBindingPredicate(sourcePredicate)) {
		return false
	}
	return scopeFactSourceCommonAuthorized(col, fact, sourcePredicate)
}

// scopeFactSourceCommonAuthorized checks link confirmation, origin readability
// and endpoint ACL without applying the active Phase 1 schema exclusion. It is
// shared with withdrawal history attribution, which must stay independent of
// active fact routing.
func scopeFactSourceCommonAuthorized(col *scopeCollector, fact SignedFactRecord, sourcePredicate string) bool {
	if !scopeFactLinkConfirmedForScope(col, fact, sourcePredicate) {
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
	return scopeFactLinkConfirmedWithLookup(cat, fact, sourcePredicate, func(entityIDs []string, origin, claim, predicate string) bool {
		return negativeLocatorExists(cat, entityIDs, origin, claim, predicate)
	})
}

func scopeFactLinkConfirmedForScope(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
) bool {
	return scopeFactLinkConfirmedWithLookup(col.cat, fact, sourcePredicate, func(entityIDs []string, origin, claim, predicate string) bool {
		return scopeNegativeLocatorExists(col, entityIDs, origin, claim, predicate)
	})
}

func scopeFactLinkConfirmedWithLookup(
	cat CatalogState,
	fact SignedFactRecord,
	sourcePredicate string,
	negative negativeLocatorLookup,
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
			negative(entityIDs, link.EvidenceOriginSpace, link.EvidenceClaimID, link.Predicate) {
			return false
		}
		return true
	}
	if fact.ClaimID != "" && fact.Polarity != PolarityNegative &&
		negative(entityIDs, fact.OriginSpacePath, fact.ClaimID, sourcePredicate) {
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

func scopeNegativeLocatorExists(
	col *scopeCollector,
	entityIDs []string,
	origin, claim, predicate string,
) bool {
	if claim == "" {
		return false
	}
	if !col.schemaCapable {
		return negativeLocatorExists(col.cat, entityIDs, origin, claim, predicate)
	}
	ids := uniqueSortedStrings(entityIDs)
	locators := businessLocatorsForEntities(col, ids)
	for _, entityID := range ids {
		for _, locator := range locators[entityID] {
			if negativeLocatorMatches(locator, origin, claim, predicate) {
				return true
			}
		}
	}
	return false
}

func negativeLocatorMatches(locator FactLocator, origin, claim, predicate string) bool {
	if locator.OriginSpacePath != origin || locator.ClaimID != claim ||
		locator.Polarity != PolarityNegative {
		return false
	}
	if predicate != "" && locator.Predicate != "" && locator.Predicate != predicate {
		return false
	}
	return true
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
			if negativeLocatorMatches(locator, origin, claim, predicate) {
				return true
			}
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

func scopeOntologyRowEstimate(col *scopeCollector, layer OntologyLayer) int {
	if col.schemaCapable {
		if estimateOntologyBytes(layer) > 2 {
			return 1
		}
		return 0
	}
	return estimateOntologyRows(layer)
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

func readableDependencySpace(col *scopeCollector, rawPath string) (string, bool) {
	if strings.TrimSpace(rawPath) == "" {
		return "", false
	}
	path, err := NormalizeSpacePath(rawPath)
	if err != nil {
		return "", false
	}
	if _, ok := col.cat.Spaces[path]; !ok {
		return "", false
	}
	readable, err := originSpaceReadable(col.cat, col.caller, path)
	if err != nil || !readable {
		return "", false
	}
	return path, true
}

func markSpaceDependency(col *scopeCollector, rawPath string) {
	if path, ok := readableDependencySpace(col, rawPath); ok {
		col.dependencySpaces[path] = true
	}
}

func isSchemaTargetEntity(col *scopeCollector, entityID string) bool {
	if meta, ok := col.cat.EntityRegistry[entityID]; ok {
		if meta.ObjectKind == ObjectKindType || meta.ObjectKind == ObjectKindProcessDefinition {
			return true
		}
	}
	return strings.HasPrefix(entityID, "type:") || strings.HasPrefix(entityID, "process:")
}

// markSchemaEntitySpaces records only an entity's owning space for schema
// dependencies. It deliberately avoids incident fact-locator lists and shared
// footprint entries so forward schema closures stay independent of unrelated
// bindings from sibling spaces.
func markSchemaEntitySpaces(col *scopeCollector, entityID string) {
	if meta, ok := col.cat.EntityRegistry[entityID]; ok {
		markSpaceDependency(col, meta.OwnerSpacePath)
		return
	}
	visible, _ := splitEntityFootprints(col.cat, col.caller, col.cat.EntityFootprints[entityID])
	if len(visible) > 0 {
		markSpaceDependency(col, visible[0].SpacePath)
	}
}

func markEntitySpaces(col *scopeCollector, entityID string) {
	if isSchemaTargetEntity(col, entityID) {
		markSchemaEntitySpaces(col, entityID)
		return
	}
	if meta, ok := col.cat.EntityRegistry[entityID]; ok {
		markSpaceDependency(col, meta.OwnerSpacePath)
	}
	visible, _ := splitEntityFootprints(col.cat, col.caller, col.cat.EntityFootprints[entityID])
	for _, fp := range visible {
		markSpaceDependency(col, fp.SpacePath)
	}
	var locators []FactLocator
	if col.schemaCapable {
		locators = businessLocators(col, entityID)
	} else {
		locators = col.cat.EntityFactIndex[entityID]
	}
	for _, locator := range locators {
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

// markSchemaFactSpaces records forward-only schema dependencies: the fact
// origin, endpoints' owning spaces and namespaced evidence roots. It never
// scans incident catalog locator lists, so unrelated bindings in sibling spaces
// cannot inflate schema closure costs or manifest epochs.
func markSchemaFactSpaces(col *scopeCollector, fact SignedFactRecord) {
	spaces, links := schemaFactDependencySpaces(col, fact)
	for _, path := range spaces {
		col.dependencySpaces[path] = true
	}
	for _, linkID := range links {
		col.touchedLinks[linkID] = true
	}
}

func schemaFactDependencySpaces(col *scopeCollector, fact SignedFactRecord) ([]string, []string) {
	spaces := make([]string, 0, len(fact.EntityArgIndexes)+2)
	appendReadable := func(rawPath string) {
		if path, ok := readableDependencySpace(col, rawPath); ok {
			spaces = append(spaces, path)
		}
	}
	appendReadable(fact.OriginSpacePath)
	for _, entityID := range signedFactEntityIDs(fact) {
		if meta, ok := col.cat.EntityRegistry[entityID]; ok {
			appendReadable(meta.OwnerSpacePath)
			continue
		}
		visible, _ := splitEntityFootprints(col.cat, col.caller, col.cat.EntityFootprints[entityID])
		if len(visible) > 0 {
			appendReadable(visible[0].SpacePath)
		}
	}
	for _, root := range fact.NamespacedRoots {
		if idx := strings.IndexByte(root, '#'); idx > 0 {
			appendReadable(root[:idx])
		}
	}
	var links []string
	if strings.TrimSpace(fact.PeerLinkID) != "" {
		links = append(links, fact.PeerLinkID)
		if link, ok := col.cat.PeerLinks[fact.PeerLinkID]; ok {
			appendReadable(link.EvidenceOriginSpace)
			appendReadable(link.SourceSpacePath)
			appendReadable(link.TargetSpacePath)
		}
	}
	return uniqueSortedStrings(spaces), uniqueStrings(links)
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

type schemaReadOutcome struct {
	facts     []SignedFactRecord
	rows      int
	payload   int
	truncated bool
	bounded   bool
}

type schemaDiscoveryBase struct {
	spaces map[string]bool
	epochs map[string]uint64
	links  map[string]bool
}

func snapshotSchemaDiscoveryBase(col *scopeCollector) schemaDiscoveryBase {
	return schemaDiscoveryBase{
		spaces: maps.Clone(col.dependencySpaces),
		epochs: maps.Clone(col.epochs),
		links:  maps.Clone(col.touchedLinks),
	}
}

func collectSchemaDependencies(col *scopeCollector) error {
	if col.usage.Truncated || col.budget.MaxSchemaRowsRead <= 0 || !HasSchemaDependencyReader(col.reader) {
		return nil
	}
	entityIDs := slices.Sorted(maps.Keys(col.selected))
	if len(entityIDs) == 0 {
		return nil
	}
	if err := samplePendingEpochs(col); err != nil {
		return err
	}
	if col.usage.Truncated {
		return nil
	}
	base := snapshotSchemaDiscoveryBase(col)
	retainedSpaces := make(map[string]bool)
	retainedLinks := make(map[string]bool)
	finalized := false
	defer func() {
		if !finalized {
			pruneSchemaDiscovery(col, base, nil, nil, nil)
		}
	}()
	for attempt := 0; attempt <= len(col.cat.Spaces); attempt++ {
		if col.usage.Truncated {
			return nil
		}
		limits, reason := schemaReadLimits(col)
		if reason != "" {
			truncateScope(col, reason)
			return nil
		}
		outcome, err := readScopeSchemaDependencies(col, entityIDs, limits)
		if err != nil {
			return err
		}
		rejected, truncatedReason := chargeSchemaReadOutcome(col, outcome, limits)
		if truncatedReason != "" {
			truncateScope(col, truncatedReason)
		}
		if rejected {
			return nil
		}
		candidates := acceptedSchemaFacts(col, outcome.facts)
		retainSchemaCandidates(col, candidates, retainedSpaces, retainedLinks)
		if hasMissingDependencyEpochs(col) {
			if col.usage.Truncated || outcome.truncated {
				return nil
			}
			if err := samplePendingEpochs(col); err != nil {
				return err
			}
			continue
		}
		finalizeSchemaDependencies(col, base, candidates, retainedSpaces, retainedLinks)
		finalized = true
		return nil
	}
	truncateScope(col, "max_schema_rows_read")
	return nil
}

func retainSchemaCandidates(
	col *scopeCollector,
	candidates []SignedFactRecord,
	retainedSpaces, retainedLinks map[string]bool,
) {
	for _, fact := range candidates {
		// Keep authorized query dependencies sampled during discovery even
		// if a later reread no longer returns the row: the absence is only
		// publishable while those sampled epochs remain validated.
		spaces, links := schemaFactDependencySpaces(col, fact)
		for _, path := range spaces {
			retainedSpaces[path] = true
		}
		for _, linkID := range links {
			retainedLinks[linkID] = true
		}
		markSchemaFactSpaces(col, fact)
	}
}

func schemaReadLimits(col *scopeCollector) (ReadLimits, string) {
	remainingSchema := col.budget.MaxSchemaRowsRead - col.usage.SchemaRowsRead
	remainingRows := col.budget.MaxRowsScanned - col.usage.RowsRead
	remainingPayload := col.budget.MaxPayloadBytes - col.usage.PayloadBytes
	remainingFacts := col.budget.MaxFactsRead - col.rawFacts
	switch {
	case remainingSchema <= 0:
		return ReadLimits{}, "max_schema_rows_read"
	case remainingRows <= 0:
		return ReadLimits{}, "max_rows_scanned"
	case remainingPayload <= 0:
		return ReadLimits{}, "max_payload_bytes"
	case remainingFacts <= 0:
		return ReadLimits{}, "max_facts_read"
	}
	scanCap := minInt(remainingSchema, remainingRows)
	return ReadLimits{
		MaxRecords:      minInt(scanCap, remainingFacts),
		MaxRows:         scanCap,
		MaxPayloadBytes: remainingPayload,
	}, ""
}

func readScopeSchemaDependencies(
	col *scopeCollector,
	entityIDs []string,
	limits ReadLimits,
) (schemaReadOutcome, error) {
	if br, ok := col.reader.(BoundedSchemaDependencyReader); ok {
		facts, rows, payload, truncated, err := br.LoadSchemaDependenciesBounded(entityIDs, limits)
		return schemaReadOutcome{
			facts: facts, rows: rows, payload: payload, truncated: truncated, bounded: true,
		}, err
	}
	sr := col.reader.(SchemaDependencyReader)
	facts, rows, truncated, err := sr.LoadSchemaDependencies(entityIDs, limits.MaxRecords)
	return schemaReadOutcome{
		facts: facts, rows: rows, payload: estimateFactsBytes(facts), truncated: truncated,
	}, err
}

func chargeSchemaReadOutcome(
	col *scopeCollector,
	outcome schemaReadOutcome,
	limits ReadLimits,
) (bool, string) {
	remainingSchema := col.budget.MaxSchemaRowsRead - col.usage.SchemaRowsRead
	remainingRows := col.budget.MaxRowsScanned - col.usage.RowsRead
	remainingFacts := col.budget.MaxFactsRead - col.rawFacts
	rawCount := len(outcome.facts)
	overRows := limits.MaxRows > 0 && outcome.rows > limits.MaxRows
	if !outcome.bounded && limits.MaxRecords > 0 && outcome.rows > limits.MaxRecords {
		overRows = true
	}
	overPayload := outcome.payload > limits.MaxPayloadBytes
	overRecords := limits.MaxRecords > 0 && rawCount > limits.MaxRecords
	switch {
	case overPayload:
		truncateScope(col, "max_payload_bytes")
	case overRecords:
		truncateScope(col, schemaRecordCapReason(remainingSchema, remainingRows, remainingFacts))
	case overRows:
		truncateScope(col, schemaScanCapReason(remainingSchema, remainingRows))
	}
	accountScopeRows(col, outcome.rows)
	accountScopeSchemaRows(col, outcome.rows)
	accountScopePayload(col, outcome.payload)
	col.rawFacts += rawCount
	if overPayload || overRecords || overRows {
		return true, ""
	}
	if rawCount >= remainingFacts {
		truncateScope(col, "max_facts_read")
	}
	if outcome.truncated && !col.usage.Truncated {
		return false, schemaTruncatedReason(outcome, limits, remainingSchema, remainingRows, remainingFacts)
	}
	return false, ""
}

func schemaScanCapReason(remainingSchema, remainingRows int) string {
	if remainingSchema <= remainingRows {
		return "max_schema_rows_read"
	}
	return "max_rows_scanned"
}

func schemaRecordCapReason(remainingSchema, remainingRows, remainingFacts int) string {
	if remainingFacts <= remainingSchema && remainingFacts <= remainingRows {
		return "max_facts_read"
	}
	return schemaScanCapReason(remainingSchema, remainingRows)
}

func schemaTruncatedReason(
	outcome schemaReadOutcome,
	limits ReadLimits,
	remainingSchema, remainingRows, remainingFacts int,
) string {
	rawCount := len(outcome.facts)
	switch {
	case remainingFacts <= remainingSchema && remainingFacts <= remainingRows && rawCount >= remainingFacts:
		return "max_facts_read"
	case remainingSchema <= remainingRows && outcome.rows >= remainingSchema:
		return "max_schema_rows_read"
	case outcome.rows >= remainingRows || (limits.MaxRows > 0 && outcome.rows >= limits.MaxRows):
		return "max_rows_scanned"
	case limits.MaxRecords > 0 && rawCount >= limits.MaxRecords:
		return schemaRecordCapReason(remainingSchema, remainingRows, remainingFacts)
	case outcome.bounded:
		return "max_payload_bytes"
	default:
		return "max_schema_rows_read"
	}
}

func accountScopeSchemaRows(col *scopeCollector, rows int) {
	if rows <= 0 {
		return
	}
	col.usage.SchemaRowsRead += rows
	if col.budget.MaxSchemaRowsRead > 0 && col.usage.SchemaRowsRead >= col.budget.MaxSchemaRowsRead {
		truncateScope(col, "max_schema_rows_read")
	}
}

func acceptedSchemaFacts(col *scopeCollector, facts []SignedFactRecord) []SignedFactRecord {
	visible := make([]SignedFactRecord, 0, len(facts))
	seen := make(map[string]bool, len(facts))
	for _, raw := range facts {
		fact := normalizeSignedFact(raw)
		if !schemaFactVisible(col, fact) {
			continue
		}
		key := canonicalFactKey(fact)
		if seen[key] || col.factKeys[key] {
			continue
		}
		seen[key] = true
		visible = append(visible, fact)
	}
	closure := schemaClosureFromSelected(col, visible)
	accepted := make([]SignedFactRecord, 0, len(closure))
	acceptedKeys := make(map[string]bool, len(closure))
	for _, fact := range closure {
		aliased, source := schemaFactImportAlias(col, fact)
		key := canonicalFactKey(aliased)
		if acceptedKeys[key] || col.factKeys[key] {
			continue
		}
		acceptedKeys[key] = true
		if source != "" && !slices.Contains(col.importedSources, source) {
			col.importedSources = append(col.importedSources, source)
		}
		accepted = append(accepted, aliased)
	}
	if len(col.importedSources) > 0 {
		slices.Sort(col.importedSources)
	}
	return accepted
}

func schemaFactImportAlias(col *scopeCollector, fact SignedFactRecord) (SignedFactRecord, string) {
	origin, err := NormalizeSpacePath(fact.OriginSpacePath)
	if err != nil {
		return fact, ""
	}
	for _, imp := range col.factImportSpaces {
		if imp.SpacePath != origin {
			continue
		}
		if replacement := imp.PredicateAliases[fact.Predicate]; replacement != "" {
			fact.Predicate = replacement
		}
		return fact, imp.SpacePath
	}
	return fact, ""
}

// schemaClosureFromSelected keeps only authorized schema rows reachable by a
// forward chain from the selected entities. An adapter may surface a global
// parent row after traversing a case-local or otherwise filtered binding; that
// branch is unreachable and must not enter the scope or its dependency epochs.
func schemaClosureFromSelected(
	col *scopeCollector,
	accepted []SignedFactRecord,
) []SignedFactRecord {
	reachable := make(map[string]bool, len(col.selected)+len(accepted))
	for id := range col.selected {
		reachable[id] = true
	}
	admitted := make([]bool, len(accepted))
	for {
		changed := false
		for i, fact := range accepted {
			if admitted[i] {
				continue
			}
			subject, target, ok := schemaBindingEdge(fact)
			if !ok || !reachable[subject] {
				continue
			}
			admitted[i] = true
			if !reachable[target] {
				reachable[target] = true
			}
			changed = true
		}
		if !changed {
			break
		}
	}
	closure := make([]SignedFactRecord, 0, len(accepted))
	for i, fact := range accepted {
		if admitted[i] {
			closure = append(closure, fact)
		}
	}
	return closure
}

func schemaBindingEdge(fact SignedFactRecord) (string, string, bool) {
	if !isSchemaBindingPredicate(fact.Predicate) || len(fact.Args) < 2 {
		return "", "", false
	}
	subject, target := strings.TrimSpace(fact.Args[0]), strings.TrimSpace(fact.Args[1])
	if subject == "" || target == "" {
		return "", "", false
	}
	return subject, target, true
}

func finalizeSchemaDependencies(
	col *scopeCollector,
	base schemaDiscoveryBase,
	candidates []SignedFactRecord,
	retainedSpaces, retainedLinks map[string]bool,
) {
	pruneSchemaDiscovery(col, base, candidates, retainedSpaces, retainedLinks)
	for _, fact := range candidates {
		key := canonicalFactKey(fact)
		if col.factKeys[key] {
			continue
		}
		col.factKeys[key] = true
		col.facts = append(col.facts, fact)
	}
}

func pruneSchemaDiscovery(
	col *scopeCollector,
	base schemaDiscoveryBase,
	accepted []SignedFactRecord,
	retainedSpaces, retainedLinks map[string]bool,
) {
	neededSpaces := maps.Clone(base.spaces)
	neededLinks := maps.Clone(base.links)
	for path := range retainedSpaces {
		neededSpaces[path] = true
	}
	for id := range retainedLinks {
		neededLinks[id] = true
	}
	for _, fact := range accepted {
		spaces, links := schemaFactDependencySpaces(col, fact)
		for _, path := range spaces {
			neededSpaces[path] = true
		}
		for _, id := range links {
			neededLinks[id] = true
		}
	}
	for path := range col.dependencySpaces {
		if neededSpaces[path] {
			continue
		}
		delete(col.dependencySpaces, path)
		if _, ok := base.epochs[path]; !ok {
			delete(col.epochs, path)
		}
	}
	for id := range col.touchedLinks {
		if !neededLinks[id] {
			delete(col.touchedLinks, id)
		}
	}
}

func schemaFactVisible(col *scopeCollector, fact SignedFactRecord) bool {
	return schemaFactVisibleWithPredicate(col, fact, fact.Predicate)
}

// schemaFactVisibleWithPredicate authorizes a schema binding using its original
// source predicate while preserving any imported alias on the stored fact.
func schemaFactVisibleWithPredicate(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
) bool {
	if !schemaFactCaseVisible(col, fact) {
		return false
	}
	if !schemaFactSourceAuthorizedWithPredicate(col, fact, sourcePredicate) {
		return false
	}
	for _, entityID := range signedFactEntityIDs(fact) {
		if !schemaEntityPackageCheckRequired(col, fact, entityID) {
			continue
		}
		if !schemaEntityPackageVisible(col, entityID) {
			return false
		}
	}
	return true
}

func schemaFactCaseVisible(col *scopeCollector, fact SignedFactRecord) bool {
	if fact.CaseID == "" {
		return true
	}
	origin := fact.OriginSpacePath
	if strings.TrimSpace(origin) == "" {
		origin = col.req.ViewerSpacePath
	}
	normalized, err := NormalizeSpacePath(origin)
	if err != nil || normalized != col.req.ViewerSpacePath {
		// Imported case-local schema rows follow the global-only visibility policy.
		return false
	}
	return col.req.CaseID != "" && fact.CaseID == col.req.CaseID
}

func schemaEntityPackageCheckRequired(col *scopeCollector, fact SignedFactRecord, entityID string) bool {
	if !col.selected[entityID] || isSchemaTargetEntity(col, entityID) {
		return true
	}
	for idx, arg := range fact.Args {
		if arg == entityID && schemaTargetArgPosition(fact.Predicate, idx) {
			return true
		}
	}
	return false
}

func schemaTargetArgPosition(predicate string, idx int) bool {
	switch predicate {
	case "instance_of", "process_bind":
		return idx == 1
	case "subtype_of":
		return idx == 0 || idx == 1
	}
	return false
}

// schemaFactSourceAuthorizedWithPredicate confirms schema bindings under the
// active-schema adapter contract without scanning reverse catalog locator lists.
func schemaFactSourceAuthorizedWithPredicate(
	col *scopeCollector,
	fact SignedFactRecord,
	sourcePredicate string,
) bool {
	if !isSchemaBindingPredicate(sourcePredicate) || sourcePredicate == possiblySamePredicate {
		return false
	}
	if fact.OriginSpacePath != "" {
		if !archiveSpaceVisible(col.cat, fact.OriginSpacePath) {
			return false
		}
		readable, err := originSpaceReadable(col.cat, col.caller, fact.OriginSpacePath)
		if err != nil || !readable {
			return false
		}
	}
	entityIDs := uniqueStrings(signedFactEntityIDs(fact))
	for _, entityID := range entityIDs {
		if !entityActiveInCatalog(col.cat, entityID) {
			return false
		}
		readable, err := entityReadableForCaller(col.cat, col.caller, col.req.ViewerSpacePath, entityID)
		if err != nil || !readable {
			return false
		}
	}
	if fact.PeerLinkID != "" {
		link, ok := col.cat.PeerLinks[fact.PeerLinkID]
		if !ok || link.Status != PeerLinkActive || link.Predicate != sourcePredicate {
			return false
		}
		if !factMatchesLinkEntities(link, entityIDs) || linkEvidenceMismatch(link, fact) {
			return false
		}
	}
	return true
}

func schemaEntityPackageVisible(col *scopeCollector, entityID string) bool {
	viewer := col.req.ViewerSpacePath
	if meta, ok := col.cat.EntityRegistry[entityID]; ok && meta.OwnerSpacePath != "" {
		owner, err := NormalizeSpacePath(meta.OwnerSpacePath)
		if err != nil {
			return false
		}
		return schemaSpaceInPackageScope(col, viewer, owner)
	}
	for _, entry := range col.cat.EntityFootprints[entityID] {
		owner, err := NormalizeSpacePath(entry.SpacePath)
		if err != nil {
			continue
		}
		if schemaSpaceInPackageScope(col, viewer, owner) {
			return true
		}
	}
	return false
}

func schemaSpaceInPackageScope(col *scopeCollector, viewer, owner string) bool {
	if owner == viewer || IsStrictAncestor(owner, viewer) {
		return true
	}
	node := col.cat.Spaces[viewer]
	for _, imp := range node.Imports {
		if imp.SpacePath == owner {
			return true
		}
	}
	return false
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
	if !chargeSpaceEpochCost(col, scopeOntologyRowEstimate(col, layer), estimateOntologyBytes(layer), limits, false) {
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
