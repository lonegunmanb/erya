package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultEvalTimeout       = 5 * time.Second
	maxEvalTimeout           = 5 * time.Second
	maxEvalPageRows          = 256
	maxEvalClaimChunk        = 64
	candidatePredicate       = "$possibly_same"
	handoffReserveCap        = 150 * time.Millisecond
	unboundedLimit           = 1 << 30
	minActorWireBytes        = 64
	defaultMaxSchemaRowsRead = 1024
)

var errQueryBudgetExhausted = errors.New("eval space query budget exhausted")

// EvalCostMetrics captures bounded I/O accounting for one evaluation request.
type EvalCostMetrics struct {
	RowsRead       int   `json:"rows_read"`
	SchemaRowsRead int   `json:"schema_rows_read"`
	PayloadBytes   int   `json:"payload_bytes"`
	ActorWaitMs    int64 `json:"actor_wait_ms"`
	TotalElapsedMs int64 `json:"total_elapsed_ms"`

	schemaRows int
	actorWait  time.Duration
	mu         *sync.Mutex
	inflight   map[int64]time.Time
	nextRPC    int64
}

func newEvalCostMetrics() *EvalCostMetrics {
	return &EvalCostMetrics{mu: &sync.Mutex{}}
}

func (m *EvalCostMetrics) add(rows, payload int, wait time.Duration) {
	if m == nil {
		return
	}
	if m.mu == nil {
		m.RowsRead += rows
		m.PayloadBytes += payload
		m.actorWait += wait
		return
	}
	m.mu.Lock()
	m.RowsRead += rows
	m.PayloadBytes += payload
	m.actorWait += wait
	m.mu.Unlock()
}

// addSchemaRows records schema dependency rows separately from business rows.
// Callers also charge the same rows to RowsRead so the total stays inclusive.
func (m *EvalCostMetrics) addSchemaRows(rows int) {
	if m == nil || rows <= 0 {
		return
	}
	if m.mu == nil {
		m.schemaRows += rows
		return
	}
	m.mu.Lock()
	m.schemaRows += rows
	m.mu.Unlock()
}

func (m *EvalCostMetrics) schemaSnapshot() int {
	if m == nil {
		return 0
	}
	if m.mu == nil {
		return m.schemaRows
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.schemaRows
}

// beginRPC records the invocation start so an RPC still blocked at the
// deadline is visible to a metrics snapshot without waiting for completion.
func (m *EvalCostMetrics) beginRPC() int64 {
	if m == nil {
		return 0
	}
	if m.mu == nil {
		if m.inflight == nil {
			m.inflight = make(map[int64]time.Time)
		}
		m.nextRPC++
		id := m.nextRPC
		m.inflight[id] = time.Now()
		return id
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight == nil {
		m.inflight = make(map[int64]time.Time)
	}
	m.nextRPC++
	id := m.nextRPC
	m.inflight[id] = time.Now()
	return id
}

// endRPC completes an invocation and records its measured rows, payload and
// wait. Removing the in-flight entry before adding the measured wait keeps a
// snapshot from double charging the same call.
func (m *EvalCostMetrics) endRPC(id int64, rows, payload int, wait time.Duration) {
	if m == nil {
		return
	}
	if m.mu == nil {
		delete(m.inflight, id)
		m.RowsRead += rows
		m.PayloadBytes += payload
		m.actorWait += wait
		return
	}
	m.mu.Lock()
	delete(m.inflight, id)
	m.RowsRead += rows
	m.PayloadBytes += payload
	m.actorWait += wait
	m.mu.Unlock()
}

func (m *EvalCostMetrics) snapshot() (int, int, time.Duration) {
	if m == nil {
		return 0, 0, 0
	}
	if m.mu == nil {
		return m.RowsRead, m.PayloadBytes, m.actorWait + m.inflightWait(time.Now())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.RowsRead, m.PayloadBytes, m.actorWait + m.inflightWait(time.Now())
}

func (m *EvalCostMetrics) inflightWait(now time.Time) time.Duration {
	var wait time.Duration
	for _, start := range m.inflight {
		wait += now.Sub(start)
	}
	return wait
}

func (r *actorBoundedGraphReader) costRows() int {
	if r == nil {
		return 0
	}
	rows, _, _ := r.cost.snapshot()
	return rows
}

func (r *actorBoundedGraphReader) costPayload() int {
	if r == nil {
		return 0
	}
	_, payload, _ := r.cost.snapshot()
	return payload
}

// evalIOBudget enforces one remaining row and payload budget across collection,
// consistency verification, evaluation and retry attempts of a request.
type evalIOBudget struct {
	mu          sync.Mutex
	maxRows     int
	maxSchema   int
	maxPayload  int
	usedRows    int
	usedSchema  int
	usedPayload int
}

func newEvalIOBudget(budget domain.EvalBudget) *evalIOBudget {
	rows := budget.MaxRowsScanned
	if rows <= 0 {
		rows = domain.DefaultMaxRowsScanned
	}
	schema := budget.MaxSchemaRowsRead
	if schema == 0 {
		schema = defaultMaxSchemaRowsRead
	}
	payload := budget.MaxPayloadBytes
	if payload <= 0 {
		payload = domain.DefaultMaxPayloadBytes
	}
	return &evalIOBudget{maxRows: rows, maxSchema: schema, maxPayload: payload}
}

func (b *evalIOBudget) remaining() (int, int) {
	if b == nil {
		return unboundedLimit, unboundedLimit
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := b.maxRows - b.usedRows
	if rows < 0 {
		rows = 0
	}
	payload := b.maxPayload - b.usedPayload
	if payload < 0 {
		payload = 0
	}
	return rows, payload
}

func (b *evalIOBudget) consume(rows, payload int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if rows > 0 {
		b.usedRows += rows
	}
	if payload > 0 {
		b.usedPayload += payload
	}
	b.mu.Unlock()
}

func (b *evalIOBudget) consumeSchema(rows int) {
	if b == nil || rows <= 0 {
		return
	}
	b.mu.Lock()
	b.usedSchema += rows
	b.mu.Unlock()
}

func (b *evalIOBudget) schemaRemaining() int {
	if b == nil {
		return unboundedLimit
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rows := b.maxSchema - b.usedSchema
	if rows < 0 {
		rows = 0
	}
	return rows
}

func (b *evalIOBudget) reason() string {
	rows, payload := b.remaining()
	b.mu.Lock()
	schemaRemaining := b.maxSchema - b.usedSchema
	b.mu.Unlock()
	if rows <= 0 {
		return "max_rows_scanned"
	}
	if schemaRemaining <= 0 {
		return "max_schema_rows_read"
	}
	if payload <= 0 {
		return "max_payload_bytes"
	}
	return ""
}

// exceeded reports whether actual measured traffic has overrun the request
// budget. Callers must stop non-publishably and issue no further probes.
func (b *evalIOBudget) exceeded() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usedRows > b.maxRows || b.usedPayload > b.maxPayload
}

// EvalCoordinator enforces bounded evaluation, snapshot consistency and retry.
type EvalCoordinator struct {
	client         *ActorClient
	timeout        time.Duration
	delegator      domain.NibDelegator
	afterTransport func()
}

func newEvalCoordinator(client *ActorClient, opts Options) *EvalCoordinator {
	timeout := opts.EvalTimeout
	if timeout <= 0 || timeout > maxEvalTimeout {
		timeout = defaultEvalTimeout
	}
	return &EvalCoordinator{client: client, timeout: timeout, delegator: opts.NibDelegator}
}

func (c *EvalCoordinator) newReader(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	viewer string,
	cost *EvalCostMetrics,
) *actorBoundedGraphReader {
	return &actorBoundedGraphReader{
		ctx:            ctx,
		client:         c.client,
		cat:            cat,
		caller:         principal,
		viewer:         normalizeViewerSpace(viewer),
		cost:           cost,
		epochs:         make(map[string]uint64),
		metaMemo:       make(map[string]spaceMeta),
		afterTransport: c.afterTransport,
	}
}

func (c *EvalCoordinator) newPreviewReader(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	viewer string,
	cost *EvalCostMetrics,
) *actorBoundedGraphReader {
	reader := c.newReader(ctx, cat, principal, viewer, cost)
	reader.includeUnreadablePeerLinks = true
	return reader
}

type evalAttemptState struct {
	cat    domain.CatalogState
	reader *actorBoundedGraphReader
	scope  *domain.CollectedScope
}

func handoffReserve(timeout time.Duration) time.Duration {
	reserve := timeout / 5
	if reserve > handoffReserveCap {
		reserve = handoffReserveCap
	}
	return reserve
}

// Evaluate executes a bounded union evaluation with snapshot consistency checks.
func validateEvalBudget(budget domain.EvalBudget) error {
	if budget.MaxVisitedEntities < 0 || budget.MaxEdgesRead < 0 || budget.MaxFactsRead < 0 ||
		budget.MaxRowsScanned < 0 || budget.MaxSchemaRowsRead < 0 || budget.MaxPayloadBytes < 0 ||
		budget.MaxCreatedFacts < 0 {
		return fmt.Errorf("%w: budget limits must be non-negative", domain.ErrInvalidInput)
	}
	if budget.MaxHops != nil && (*budget.MaxHops < 0 || *budget.MaxHops > domain.MaxExpandHops) {
		return fmt.Errorf("%w: max_hops must be between 0 and %d", domain.ErrInvalidInput, domain.MaxExpandHops)
	}
	return nil
}

func (c *EvalCoordinator) Evaluate(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	req domain.ScopeRequest,
) (domain.UnionEvalResult, EvalCostMetrics, error) {
	start := time.Now()
	if err := validateEvalBudget(req.Budget); err != nil {
		return domain.UnionEvalResult{}, EvalCostMetrics{}, err
	}
	if req.Budget.MaxSchemaRowsRead == 0 {
		req.Budget.MaxSchemaRowsRead = defaultMaxSchemaRowsRead
	}
	deadlineCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	workTimeout := c.timeout - handoffReserve(c.timeout)
	if workTimeout <= 0 {
		workTimeout = c.timeout
	}
	workCtx, workCancel := context.WithTimeout(deadlineCtx, workTimeout)
	defer workCancel()
	cost := newEvalCostMetrics()
	budget := newEvalIOBudget(req.Budget)
	gate := &handoffGate{}
	for attempt := 0; attempt < 2; attempt++ {
		state := evalAttemptState{}
		result, retry, err := c.evaluateAttempt(
			workCtx, deadlineCtx, principal, req, cost, budget, &state, gate,
		)
		if retry {
			continue
		}
		if err != nil {
			return c.evalErrorResult(
				ctx, workCtx, deadlineCtx, req, &state, cost, budget, err, start,
			)
		}
		return result, finalizeEvalCost(cost, start), nil
	}
	return domain.UnionEvalResult{}, finalizeEvalCost(cost, start), domain.ErrSnapshotConflict
}

// ReplayScopeCollection carries the bounded two-phase scope, the merged
// catalog metadata and the measured cost used by dual-time process replay.
type ReplayScopeCollection struct {
	Scope           domain.CollectedScope
	Cat             domain.CatalogState
	Meta            domain.EntityMeta
	Cost            EvalCostMetrics
	Budget          *evalIOBudget
	EvidenceClipped bool
}

func replayMembershipEntityIDs(scope domain.CollectedScope) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, facts := range [][]domain.SignedFactRecord{scope.Facts, scope.WithdrawnFacts} {
		for _, fact := range facts {
			if strings.TrimSpace(fact.Predicate) != "part_of" {
				continue
			}
			indexes := fact.EntityArgIndexes
			if len(indexes) == 0 {
				for i := range fact.Args {
					indexes = append(indexes, i)
				}
			}
			for _, idx := range indexes {
				if idx < 0 || idx >= len(fact.Args) {
					continue
				}
				id := strings.TrimSpace(fact.Args[idx])
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// CollectReplayScope runs the two-phase bounded collector rooted at one
// process instance. The root entity and its owner space are resolved from a
// single scoped catalog read so every wire read stays inside the caller's
// shared deadline and IO budget.
func (c *EvalCoordinator) CollectReplayScope(
	workCtx context.Context,
	principal protocol.CallerPrincipal,
	instanceID string,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (ReplayScopeCollection, error) {
	hops := 2
	req := domain.ScopeRequest{
		Mode:          domain.ScopeModeRoots,
		RootEntityIDs: []string{instanceID},
		Budget: domain.EvalBudget{
			MaxHops:           &hops,
			MaxSchemaRowsRead: defaultMaxSchemaRowsRead,
		},
	}
	if cost == nil {
		cost = newEvalCostMetrics()
	}
	if budget == nil {
		budget = newEvalIOBudget(req.Budget)
	}
	catalogReq := scopedCatalogRequest(principal, req, nil)
	snap, err := runBoundedCatalogSnapshot(workCtx, c.client, catalogReq, cost, budget)
	if err != nil {
		return ReplayScopeCollection{Cost: finalizeEvalCost(cost, time.Now()), Budget: budget}, err
	}
	meta, ok := snap.Catalog.EntityRegistry[instanceID]
	if !ok || meta.EntityID == "" || !wikiCanReadEntity(snap.Catalog, principal, instanceID) {
		return ReplayScopeCollection{Cost: finalizeEvalCost(cost, time.Now()), Budget: budget}, domain.ErrEntityNotFound
	}
	req.ViewerSpacePath = meta.OwnerSpacePath
	scopeCatalog := replayScopeCatalog(snap.Catalog, principal)
	reader := c.newReader(workCtx, scopeCatalog, principal, req.ViewerSpacePath, cost)
	reader.replayScope = true
	reader.budget = budget
	reader.enableScopedCatalog(snap.Generation, snap.ScopedEntityIDs, catalogReq.EntityIDs)
	scope, err := runBoundedCollection(workCtx, reader, scopeCatalog, principal, req)
	if err != nil {
		return ReplayScopeCollection{Cat: reader.catalogSnapshot(), Meta: meta, Cost: finalizeEvalCost(cost, time.Now()), Budget: budget}, err
	}
	if budget.exceeded() && !scope.Usage.Truncated {
		scope.Usage.Truncated = true
		scope.Usage.TruncationReason = budget.reason()
	}
	if membershipIDs := replayMembershipEntityIDs(scope); len(membershipIDs) > 0 {
		if err := reader.ensureCatalogEntities(membershipIDs); err != nil {
			if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
				if !scope.Usage.Truncated {
					scope.Usage.Truncated = true
					scope.Usage.TruncationReason = budget.reason()
				}
			} else {
				return ReplayScopeCollection{Cat: reader.catalogSnapshot(), Meta: meta, Cost: finalizeEvalCost(cost, time.Now()), Budget: budget}, err
			}
		}
	}
	return ReplayScopeCollection{
		Scope:  scope,
		Cat:    reader.catalogSnapshot(),
		Meta:   meta,
		Cost:   finalizeEvalCost(cost, time.Now()),
		Budget: budget,
	}, nil
}

func replayScopeCatalog(cat domain.CatalogState, principal protocol.CallerPrincipal) domain.CatalogState {
	out := cat.Clone()
	normalizeReplayScopeCatalog(&out, principal)
	return out
}

func normalizeReplayScopeCatalog(cat *domain.CatalogState, principal protocol.CallerPrincipal) {
	if cat == nil {
		return
	}
	readableSpaces := make(map[string]bool, len(cat.Spaces))
	for path := range cat.Spaces {
		perm, err := domain.EffectivePermissions(*cat, principal, path)
		if err == nil && perm.Has(domain.PermRead) {
			readableSpaces[path] = true
		}
	}
	for path, node := range cat.Spaces {
		if !readableSpaces[path] || node.PackageVisibility != domain.VisibilityPrivate {
			continue
		}
		node.PackageVisibility = domain.VisibilityPublic
		cat.Spaces[path] = node
	}
	for id, meta := range cat.EntityRegistry {
		if !readableSpaces[meta.OwnerSpacePath] || meta.Visibility != domain.VisibilityPrivate {
			continue
		}
		meta.Visibility = domain.VisibilityPublic
		cat.EntityRegistry[id] = meta
	}
}

func (r *actorBoundedGraphReader) catalogSnapshot() domain.CatalogState {
	if r == nil {
		return domain.CatalogState{}
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	return r.cat.Clone()
}

func (c *EvalCoordinator) evaluateAttempt(
	workCtx, deadlineCtx context.Context,
	principal protocol.CallerPrincipal,
	req domain.ScopeRequest,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
	state *evalAttemptState,
	gate *handoffGate,
) (domain.UnionEvalResult, bool, error) {
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	catalogReq := scopedCatalogRequest(principal, req, nil)
	snap, err := runBoundedCatalogSnapshot(workCtx, c.client, catalogReq, cost, budget)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
			return c.budgetStopResult(req, state, budget, nil), false, nil
		}
		return domain.UnionEvalResult{}, false, err
	}
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	state.cat = snap.Catalog
	state.reader = c.newReader(workCtx, snap.Catalog, principal, req.ViewerSpacePath, cost)
	state.reader.budget = budget
	state.reader.enableScopedCatalog(snap.Generation, snap.ScopedEntityIDs, catalogReq.EntityIDs)
	scope, err := runBoundedCollection(workCtx, state.reader, snap.Catalog, principal, req)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
			return c.budgetStopResult(req, state, budget, nil), false, nil
		}
		return domain.UnionEvalResult{}, false, err
	}
	state.scope = &scope
	if budget.exceeded() {
		return c.budgetStopResult(req, state, budget, &scope), false, nil
	}
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	var staging *stagingNibDelegator
	var evaluator domain.NibDelegator
	if c.delegator != nil {
		staging = &stagingNibDelegator{}
		evaluator = staging
	}
	result, err := runBoundedEvaluation(workCtx, scope, evaluator)
	if err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	if payload, captured := staging.capturedPayload(); captured {
		return c.dispatchVerifiedHandoff(
			workCtx, deadlineCtx, snap.Catalog, scope, req, state, budget, gate, result, payload,
		)
	}
	if result.Publishable {
		res, retry, stop, err := c.confirmPublishable(
			workCtx, snap.Catalog, scope, state.reader, req, state, budget,
		)
		if err != nil {
			return domain.UnionEvalResult{}, false, err
		}
		if retry {
			return domain.UnionEvalResult{}, true, nil
		}
		if stop {
			return res, false, nil
		}
		if err := workCtx.Err(); err != nil {
			return domain.UnionEvalResult{}, false, err
		}
	}
	return result, false, nil
}

func (c *EvalCoordinator) dispatchVerifiedHandoff(
	workCtx, deadlineCtx context.Context,
	cat domain.CatalogState,
	scope domain.CollectedScope,
	req domain.ScopeRequest,
	state *evalAttemptState,
	budget *evalIOBudget,
	gate *handoffGate,
	result domain.UnionEvalResult,
	payload domain.NibHandoffPayload,
) (domain.UnionEvalResult, bool, error) {
	if budget != nil && budget.exceeded() {
		return c.budgetStopResult(req, state, budget, &scope), false, nil
	}
	res, retry, stop, err := c.consistencyGate(
		workCtx, cat, scope, state.reader, req, state, budget,
	)
	if err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	if retry {
		return domain.UnionEvalResult{}, true, nil
	}
	if stop {
		return res, false, nil
	}
	if budget != nil && budget.exceeded() {
		return c.budgetStopResult(req, state, budget, &scope), false, nil
	}
	reason := ""
	if deadlineCtx.Err() != nil {
		reason = "nib handoff admission missed the evaluation deadline; retry or narrow scope"
	} else if taskID, admitErr := c.admitVerifiedHandoff(deadlineCtx, gate, payload); admitErr != nil {
		reason = "nib handoff was not acknowledged before the evaluation deadline; retry or narrow scope"
	} else {
		result.DelegationTaskID = taskID
		return result, false, nil
	}
	return incompleteHandoffResult(result, reason), false, nil
}

func (c *EvalCoordinator) admitVerifiedHandoff(
	ctx context.Context,
	gate *handoffGate,
	payload domain.NibHandoffPayload,
) (string, error) {
	delegator := c.boundedDelegator(ctx, gate)
	if delegator == nil {
		return "", errors.New("nib delegator unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return delegator.Delegate(payload)
}

func incompleteHandoffResult(
	result domain.UnionEvalResult,
	retryHint string,
) domain.UnionEvalResult {
	result.Status = domain.EvalIncompleteBudgetExceeded
	result.Publishable = false
	result.DelegationTaskID = ""
	result.RetryHint = retryHint
	return result
}

func (c *EvalCoordinator) confirmPublishable(
	workCtx context.Context,
	cat domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	req domain.ScopeRequest,
	state *evalAttemptState,
	budget *evalIOBudget,
) (domain.UnionEvalResult, bool, bool, error) {
	if budget.exceeded() {
		return c.budgetStopResult(req, state, budget, &scope), false, true, nil
	}
	res, retry, stop, err := c.consistencyGate(workCtx, cat, scope, reader, req, state, budget)
	if err != nil {
		return domain.UnionEvalResult{}, false, false, err
	}
	if retry || stop {
		return res, retry, stop, nil
	}
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, false, err
	}
	if budget.exceeded() {
		return c.budgetStopResult(req, state, budget, &scope), false, true, nil
	}
	return domain.UnionEvalResult{}, false, false, nil
}

func (c *EvalCoordinator) consistencyGate(
	workCtx context.Context,
	cat domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	req domain.ScopeRequest,
	state *evalAttemptState,
	budget *evalIOBudget,
) (domain.UnionEvalResult, bool, bool, error) {
	status, _, err := c.runBoundedConsistentAfter(workCtx, cat, scope, reader, false, nil)
	if err != nil {
		return domain.UnionEvalResult{}, false, false, err
	}
	if status == consistencyDrifted {
		return domain.UnionEvalResult{}, true, false, nil
	}
	if status == consistencyBudgetStop {
		return c.budgetStopResult(req, state, budget, &scope), false, true, nil
	}
	return domain.UnionEvalResult{}, false, false, nil
}

type evalCollectionOutcome struct {
	scope domain.CollectedScope
	err   error
}

func runBoundedCollection(
	ctx context.Context,
	reader domain.BoundedGraphReader,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req domain.ScopeRequest,
) (domain.CollectedScope, error) {
	if err := ctx.Err(); err != nil {
		return domain.CollectedScope{}, err
	}
	done := make(chan evalCollectionOutcome, 1)
	go func() {
		scope, err := domain.CollectEvalScope(reader, cat, principal, req)
		done <- evalCollectionOutcome{scope: scope, err: err}
	}()
	select {
	case <-ctx.Done():
		return domain.CollectedScope{}, ctx.Err()
	case out := <-done:
		return out.scope, out.err
	}
}

type consistencyStatus int

const (
	consistencyVerified consistencyStatus = iota
	consistencyDrifted
	consistencyBudgetStop
)

func (c *EvalCoordinator) budgetStopResult(
	req domain.ScopeRequest,
	state *evalAttemptState,
	budget *evalIOBudget,
	scope *domain.CollectedScope,
) domain.UnionEvalResult {
	reason := budget.reason()
	if reason == "" {
		reason = "max_rows_scanned"
	}
	usage := domain.BudgetUsage{}
	var manifest domain.SnapshotManifest
	if state != nil && state.reader != nil {
		usage.RowsRead = state.reader.costRows()
		usage.PayloadBytes = state.reader.costPayload()
		usage.Truncated = true
		usage.TruncationReason = reason
		manifest = timeoutManifest(req, state.cat, state.reader)
	}
	if scope != nil {
		manifest = incompleteManifest(scope.Manifest, reason)
		if manifest.ScopeMode == "" || manifest.ViewerSpace == "" {
			manifest = timeoutManifest(req, state.cat, state.reader)
		}
		usage.RowsRead = scope.Usage.RowsRead
		usage.SchemaRowsRead = scope.Usage.SchemaRowsRead
		usage.PayloadBytes = scope.Usage.PayloadBytes
	}
	return domain.UnionEvalResult{
		Status:      domain.EvalIncompleteBudgetExceeded,
		Publishable: false,
		Manifest:    manifest,
		Usage:       usage,
		RetryHint:   "evaluation I/O budget exhausted; retry with a larger budget or narrower scope",
	}
}

type evalOutcome struct {
	result domain.UnionEvalResult
	err    error
}

func runBoundedEvaluation(
	ctx context.Context,
	scope domain.CollectedScope,
	delegator domain.NibDelegator,
) (domain.UnionEvalResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.UnionEvalResult{}, err
	}
	done := make(chan evalOutcome, 1)
	go func() {
		result, err := domain.EvaluateCollectedScope(scope, delegator)
		done <- evalOutcome{result: result, err: err}
	}()
	select {
	case <-ctx.Done():
		return domain.UnionEvalResult{}, ctx.Err()
	case out := <-done:
		return out.result, out.err
	}
}

func (c *EvalCoordinator) evalErrorResult(
	parent, workCtx, deadlineCtx context.Context,
	req domain.ScopeRequest,
	state *evalAttemptState,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
	err error,
	start time.Time,
) (domain.UnionEvalResult, EvalCostMetrics, error) {
	if parentErr := parent.Err(); parentErr != nil && !errors.Is(parentErr, context.DeadlineExceeded) {
		return domain.UnionEvalResult{}, finalizeEvalCost(cost, start), parentErr
	}
	if isEvalTimeout(workCtx, deadlineCtx, err) {
		result := c.timeoutResult(req, state, cost, budget)
		return result, finalizeEvalCost(cost, start), nil
	}
	return domain.UnionEvalResult{}, finalizeEvalCost(cost, start), err
}

func isEvalTimeout(workCtx, deadlineCtx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(workCtx.Err(), context.DeadlineExceeded) ||
		errors.Is(deadlineCtx.Err(), context.DeadlineExceeded)
}

func (c *EvalCoordinator) timeoutResult(
	req domain.ScopeRequest,
	state *evalAttemptState,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) domain.UnionEvalResult {
	rowsRead, payloadBytes, _ := cost.snapshot()
	usage := domain.BudgetUsage{
		RowsRead:         rowsRead,
		PayloadBytes:     payloadBytes,
		Truncated:        true,
		TruncationReason: "eval_timeout",
	}
	manifest := timeoutManifest(req, state.cat, state.reader)
	if state.scope != nil {
		manifest = incompleteManifest(state.scope.Manifest, "eval_timeout")
		if manifest.ScopeMode == "" || manifest.ViewerSpace == "" {
			manifest = timeoutManifest(req, state.cat, state.reader)
		}
	}
	if budget != nil && budget.exceeded() {
		return domain.UnionEvalResult{
			Status:      domain.EvalIncompleteBudgetExceeded,
			Publishable: false,
			Manifest:    manifest,
			Usage:       usage,
			RetryHint:   "evaluation I/O budget exhausted; retry with a larger budget or narrower scope",
		}
	}
	return domain.UnionEvalResult{
		Status:      domain.EvalIncompleteBudgetExceeded,
		Publishable: false,
		Manifest:    manifest,
		Usage:       usage,
		RetryHint:   "evaluation exceeded time budget; retry or narrow scope",
	}
}

func incompleteManifest(manifest domain.SnapshotManifest, reason string) domain.SnapshotManifest {
	manifest.Complete = false
	manifest.CoverageStatus = domain.ScopeCoverageIncompleteBudgetExceeded
	manifest.TruncatedBy = reason
	return manifest
}

const stagedHandoffTaskID = "staged-pending-verification"

type stagingNibDelegator struct {
	mu       sync.Mutex
	payload  domain.NibHandoffPayload
	captured bool
}

func (s *stagingNibDelegator) Delegate(payload domain.NibHandoffPayload) (string, error) {
	if s == nil {
		return "", errors.New("nib delegator unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.captured {
		return "", errors.New("nib handoff already staged")
	}
	s.payload = payload
	s.captured = true
	return stagedHandoffTaskID, nil
}

func (s *stagingNibDelegator) capturedPayload() (domain.NibHandoffPayload, bool) {
	if s == nil {
		return domain.NibHandoffPayload{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.payload, s.captured
}

type handoffGate struct {
	attempted atomic.Bool
}

type boundedNibDelegator struct {
	ctx   context.Context
	inner domain.NibDelegator
	gate  *handoffGate
}

func (c *EvalCoordinator) boundedDelegator(
	ctx context.Context,
	gate *handoffGate,
) domain.NibDelegator {
	if c.delegator == nil {
		return nil
	}
	return &boundedNibDelegator{
		ctx:   ctx,
		inner: c.delegator,
		gate:  gate,
	}
}

func (d *boundedNibDelegator) Delegate(payload domain.NibHandoffPayload) (string, error) {
	if d.inner == nil {
		return "", errors.New("nib delegator unavailable")
	}
	if payload.Manifest.Complete {
		return "", fmt.Errorf("%w: complete scope cannot be delegated", domain.ErrInvalidInput)
	}
	if _, err := domain.ResolveNibHandoffInput(payload); err != nil {
		return "", err
	}
	if err := d.ctx.Err(); err != nil {
		return "", err
	}
	if d.gate != nil && !d.gate.attempted.CompareAndSwap(false, true) {
		return "", errors.New("nib handoff already attempted")
	}
	done := make(chan struct {
		taskID string
		err    error
	}, 1)
	go func() {
		taskID, err := d.inner.Delegate(payload)
		done <- struct {
			taskID string
			err    error
		}{taskID: taskID, err: err}
	}()
	select {
	case <-d.ctx.Done():
		return "", d.ctx.Err()
	case out := <-done:
		if err := d.ctx.Err(); err != nil {
			return "", err
		}
		if out.err != nil {
			return "", out.err
		}
		taskID := strings.TrimSpace(out.taskID)
		if taskID == "" {
			return "", errors.New("nib delegator returned empty task id")
		}
		return taskID, nil
	}
}

func timeoutManifest(
	req domain.ScopeRequest,
	cat domain.CatalogState,
	reader *actorBoundedGraphReader,
) domain.SnapshotManifest {
	epochs := map[string]uint64{}
	if reader != nil {
		epochs = reader.epochSnapshot()
	}
	roots := append([]string(nil), req.RootEntityIDs...)
	if req.Mode == domain.ScopeModeDirectory {
		roots = nil
	}
	return domain.SnapshotManifest{
		ScopeMode:      req.Mode,
		ViewerSpace:    normalizeViewerSpace(req.ViewerSpacePath),
		CaseID:         req.CaseID,
		RootEntityIDs:  roots,
		CatalogEpoch:   cat.Generation,
		SpaceEpochs:    epochs,
		Budget:         req.Budget,
		CoverageStatus: domain.ScopeCoverageIncompleteBudgetExceeded,
		Complete:       false,
		TruncatedBy:    "eval_timeout",
	}
}

type evalCatalogOutcome struct {
	raw  []byte
	acct SpaceQueryAccounting
	err  error
}

func scopedCatalogRequest(
	principal protocol.CallerPrincipal,
	req domain.ScopeRequest,
	extraIDs []string,
) catalog.GetCatalogReq {
	out := catalog.GetCatalogReq{Caller: &principal, Scoped: true}
	seen := make(map[string]bool)
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out.EntityIDs = append(out.EntityIDs, id)
	}
	if req.Mode == domain.ScopeModeRoots {
		for _, id := range req.RootEntityIDs {
			add(id)
		}
	}
	for _, id := range extraIDs {
		add(id)
	}
	sort.Strings(out.EntityIDs)
	return out
}

func scopeCatalogEntityIDs(scope domain.CollectedScope, extraIDs []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(scope.SelectedEntities)+len(extraIDs))
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range scope.Manifest.RootEntityIDs {
		add(id)
	}
	for _, id := range scope.SelectedEntities {
		add(id)
	}
	for _, fact := range append(slices.Clone(scope.Facts), scope.WithdrawnFacts...) {
		for _, idx := range fact.EntityArgIndexes {
			if idx >= 0 && idx < len(fact.Args) {
				add(fact.Args[idx])
			}
		}
	}
	for _, id := range extraIDs {
		add(id)
	}
	sort.Strings(out)
	return out
}

func catalogResponseRows(req catalog.GetCatalogReq, resp *catalog.GetCatalogResp) int {
	if req.GenerationOnly || resp == nil {
		return 0
	}
	if req.Scoped {
		return len(resp.ScopedEntityIDs)
	}
	return len(resp.Catalog.EntityRegistry)
}

// runBoundedCatalogSnapshot retrieves, meters and decodes one catalog RPC
// within the evaluation context, transport budget and row budget.
func meterCatalogSnapshotRequest(
	ctx context.Context,
	req catalog.GetCatalogReq,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (int, int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	reqRaw, err := json.Marshal(req)
	if err != nil {
		return 0, 0, fmt.Errorf("server: marshal GetCatalogSnapshot request: %w", err)
	}
	reqBytes := len(reqRaw)
	if budget != nil {
		rows, payload := budget.remaining()
		minRows := 1
		if req.GenerationOnly {
			minRows = 0
		}
		if rows < minRows || payload < reqBytes {
			return 0, 0, errQueryBudgetExhausted
		}
	}
	var rpcID int64
	if cost != nil {
		rpcID = cost.beginRPC()
		cost.add(0, reqBytes, 0)
	}
	if budget != nil {
		budget.consume(0, reqBytes)
	}
	return reqBytes, rpcID, nil
}

func finishCatalogSnapshotResponse(
	ctx context.Context,
	out evalCatalogOutcome,
	req catalog.GetCatalogReq,
	reqBytes int,
	rpcID int64,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (*catalog.GetCatalogResp, error) {
	respBytes := out.acct.WireBytes - reqBytes
	if respBytes < 0 {
		respBytes = 0
	}
	if cost != nil {
		cost.endRPC(rpcID, 0, respBytes, out.acct.Wait)
	}
	if budget != nil {
		budget.consume(0, respBytes)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if out.err != nil {
		if budget != nil && budget.exceeded() {
			return nil, errQueryBudgetExhausted
		}
		return nil, out.err
	}
	var snap catalog.GetCatalogResp
	if decodeErr := json.Unmarshal(out.raw, &snap); decodeErr != nil {
		if budget != nil && budget.exceeded() {
			return nil, errQueryBudgetExhausted
		}
		return nil, fmt.Errorf("server: decode GetCatalogSnapshot response: %w", decodeErr)
	}
	rows := catalogResponseRows(req, &snap)
	if rows > 0 {
		if cost != nil {
			cost.add(rows, 0, 0)
		}
		if budget != nil {
			budget.consume(rows, 0)
		}
	}
	if budget != nil && budget.exceeded() {
		return nil, errQueryBudgetExhausted
	}
	return &snap, nil
}

func runBoundedCatalogSnapshot(
	ctx context.Context,
	client *ActorClient,
	req catalog.GetCatalogReq,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (*catalog.GetCatalogResp, error) {
	reqBytes, rpcID, err := meterCatalogSnapshotRequest(ctx, req, cost, budget)
	if err != nil {
		return nil, err
	}
	done := make(chan evalCatalogOutcome, 1)
	go func() {
		raw, acct, callErr := client.GetCatalogSnapshotRawMeasured(ctx, req)
		done <- evalCatalogOutcome{raw: raw, acct: acct, err: callErr}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-done:
		return finishCatalogSnapshotResponse(ctx, out, req, reqBytes, rpcID, cost, budget)
	}
}

// LoadReplayCatalogEntities refreshes scoped authorization and ownership
// metadata for entities discovered while reading historical replay claims.
func (c *EvalCoordinator) LoadReplayCatalogEntities(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	cat *domain.CatalogState,
	entityIDs []string,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) error {
	if c == nil || cat == nil || len(entityIDs) == 0 {
		return nil
	}
	missing := make([]string, 0, len(entityIDs))
	seen := make(map[string]bool)
	for _, raw := range entityIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, ok := cat.EntityRegistry[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	req := catalog.GetCatalogReq{Caller: &principal, Scoped: true, EntityIDs: missing}
	resp, err := runBoundedCatalogSnapshot(ctx, c.client, req, cost, budget)
	if err != nil {
		return err
	}
	if resp != nil {
		mergeCatalogSnapshotMaps(cat, resp.Catalog)
	}
	return nil
}

type evalConsistencyOutcome struct {
	status consistencyStatus
	cat    domain.CatalogState
	err    error
}

// runBoundedConsistentAfter bounds the caller wait for consistency
// verification so decode and projection hashing near the deadline cannot
// delay the response or publish after expiry.
func (c *EvalCoordinator) runBoundedConsistentAfter(
	ctx context.Context,
	initial domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	fetchFreshOnDrift bool,
	extraFreshIDs []string,
) (consistencyStatus, domain.CatalogState, error) {
	if err := ctx.Err(); err != nil {
		return consistencyDrifted, domain.CatalogState{}, err
	}
	done := make(chan evalConsistencyOutcome, 1)
	go func() {
		status, fresh, err := c.consistentAfter(ctx, initial, scope, reader, fetchFreshOnDrift, extraFreshIDs)
		done <- evalConsistencyOutcome{status: status, cat: fresh, err: err}
	}()
	select {
	case <-ctx.Done():
		return consistencyDrifted, domain.CatalogState{}, ctx.Err()
	case out := <-done:
		if err := ctx.Err(); err != nil {
			return consistencyDrifted, domain.CatalogState{}, err
		}
		return out.status, out.cat, out.err
	}
}

func (c *EvalCoordinator) driftWithFreshCatalog(
	ctx context.Context,
	initial domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	extraFreshIDs []string,
) (consistencyStatus, domain.CatalogState, error) {
	principal := reader.caller
	ids := scopeCatalogEntityIDs(scope, extraFreshIDs)
	freshReq := catalog.GetCatalogReq{Caller: &principal, Scoped: true, EntityIDs: ids}
	fresh, err := runBoundedCatalogSnapshot(ctx, c.client, freshReq, reader.cost, reader.budget)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || (reader.budget != nil && reader.budget.exceeded()) {
			return consistencyBudgetStop, initial, nil
		}
		return consistencyDrifted, domain.CatalogState{}, err
	}
	return consistencyDrifted, fresh.Catalog, nil
}

func verifySpaceEpochsFresh(
	ctx context.Context,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	freshCat domain.CatalogState,
) (consistencyStatus, domain.CatalogState, error) {
	paths := make([]string, 0, len(scope.Manifest.SpaceEpochs))
	for path := range scope.Manifest.SpaceEpochs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return consistencyDrifted, freshCat, err
		}
		if reader.budget != nil && reader.budget.exceeded() {
			return consistencyBudgetStop, freshCat, nil
		}
		fresh, err := reader.readSpaceEpochFresh(path)
		if err != nil {
			if errors.Is(err, errQueryBudgetExhausted) || (reader.budget != nil && reader.budget.exceeded()) {
				return consistencyBudgetStop, freshCat, nil
			}
			return consistencyDrifted, freshCat, err
		}
		if reader.budget != nil && reader.budget.exceeded() {
			return consistencyBudgetStop, freshCat, nil
		}
		if fresh != scope.Manifest.SpaceEpochs[path] {
			return consistencyDrifted, freshCat, nil
		}
	}
	return consistencyVerified, freshCat, nil
}

func (c *EvalCoordinator) consistentAfter(
	ctx context.Context,
	initial domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	fetchFreshOnDrift bool,
	extraFreshIDs []string,
) (consistencyStatus, domain.CatalogState, error) {
	if reader.budget != nil && reader.budget.exceeded() {
		return consistencyBudgetStop, initial, nil
	}
	principal := reader.caller
	if reader.catalogHasDrifted() {
		if !fetchFreshOnDrift {
			return consistencyDrifted, domain.CatalogState{}, nil
		}
		return c.driftWithFreshCatalog(ctx, initial, scope, reader, extraFreshIDs)
	}
	snap, err := runBoundedCatalogSnapshot(ctx, c.client, catalog.GetCatalogReq{Caller: &principal, GenerationOnly: true}, reader.cost, reader.budget)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || (reader.budget != nil && reader.budget.exceeded()) {
			return consistencyBudgetStop, initial, nil
		}
		return consistencyDrifted, domain.CatalogState{}, err
	}
	if initial.Generation != snap.Generation {
		if !fetchFreshOnDrift {
			return consistencyDrifted, domain.CatalogState{}, nil
		}
		return c.driftWithFreshCatalog(ctx, initial, scope, reader, extraFreshIDs)
	}
	return verifySpaceEpochsFresh(ctx, scope, reader, initial)
}

func (c *EvalCoordinator) revalidateAttempt(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	currentReq domain.ScopeRequest,
	prior domain.AsyncEvalResult,
	cost *EvalCostMetrics,
	budget *evalIOBudget,
) (consistencyStatus, domain.CollectedScope, domain.CatalogState, error) {
	catalogReq := scopedCatalogRequest(principal, currentReq, prior.ReferencedEntityIDs)
	snap, err := runBoundedCatalogSnapshot(ctx, c.client, catalogReq, cost, budget)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
			return consistencyBudgetStop, domain.CollectedScope{}, domain.CatalogState{}, nil
		}
		return consistencyDrifted, domain.CollectedScope{}, domain.CatalogState{}, err
	}
	reader := c.newReader(ctx, snap.Catalog, principal, currentReq.ViewerSpacePath, cost)
	reader.budget = budget
	reader.enableScopedCatalog(snap.Generation, snap.ScopedEntityIDs, catalogReq.EntityIDs)
	scope, err := runBoundedCollection(ctx, reader, snap.Catalog, principal, currentReq)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
			return consistencyBudgetStop, scope, snap.Catalog, nil
		}
		return consistencyDrifted, scope, snap.Catalog, err
	}
	if budget.exceeded() {
		return consistencyBudgetStop, scope, snap.Catalog, nil
	}
	status, freshCat, err := c.runBoundedConsistentAfter(
		ctx, snap.Catalog, scope, reader, true, prior.ReferencedEntityIDs,
	)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
			return consistencyBudgetStop, scope, freshCat, nil
		}
		return consistencyDrifted, scope, freshCat, err
	}
	return status, scope, freshCat, nil
}

// Revalidate evaluates current scope and applies RevalidateAsyncResult only from
// a version-consistent snapshot.
func (c *EvalCoordinator) Revalidate(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	currentReq domain.ScopeRequest,
	prior domain.AsyncEvalResult,
) (domain.RevalidationVerdict, error) {
	evalCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	cost := newEvalCostMetrics()
	budget := newEvalIOBudget(currentReq.Budget)
	var lastFresh domain.CatalogState
	var lastManifest domain.SnapshotManifest
	haveManifest := false
	for attempt := 0; attempt < 2; attempt++ {
		status, scope, freshCat, err := c.revalidateAttempt(evalCtx, principal, currentReq, prior, cost, budget)
		if err != nil {
			if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
				return domain.VerdictStaleMustReeval, nil
			}
			return "", err
		}
		if status == consistencyBudgetStop || budget.exceeded() {
			return domain.VerdictStaleMustReeval, nil
		}
		if status == consistencyVerified {
			if err := evalCtx.Err(); err != nil {
				return "", err
			}
			return domain.RevalidateAsyncResult(scope.Manifest, prior, freshCat, principal)
		}
		lastFresh = freshCat
		lastManifest = scope.Manifest
		haveManifest = true
	}
	if haveManifest {
		verdict, err := domain.RevalidateAsyncResult(lastManifest, prior, lastFresh, principal)
		if err != nil {
			return "", err
		}
		if verdict == domain.VerdictPermissionDenied {
			return verdict, nil
		}
	}
	return domain.VerdictStaleMustReeval, nil
}

func finalizeEvalCost(cost *EvalCostMetrics, start time.Time) EvalCostMetrics {
	rows, payload, wait := cost.snapshot()
	return EvalCostMetrics{
		RowsRead:       rows,
		SchemaRowsRead: cost.schemaSnapshot(),
		PayloadBytes:   payload,
		ActorWaitMs:    wait.Milliseconds(),
		TotalElapsedMs: time.Since(start).Milliseconds(),
	}
}

func normalizeViewerSpace(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	norm, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return trimmed
	}
	return norm
}

type spaceMeta struct {
	epoch uint64
	layer domain.OntologyLayer
}

type actorBoundedGraphReader struct {
	ctx                        context.Context
	client                     *ActorClient
	cat                        domain.CatalogState
	caller                     protocol.CallerPrincipal
	viewer                     string
	cost                       *EvalCostMetrics
	budget                     *evalIOBudget
	mu                         sync.Mutex
	epochs                     map[string]uint64
	metaMemo                   map[string]spaceMeta
	includeUnreadablePeerLinks bool
	afterTransport             func()
	replayScope                bool

	catMu             sync.Mutex
	scopedCatalog     bool
	initialGeneration uint64
	loadedCatalogIDs  map[string]bool
	loadedEvidence    map[string]bool
	catalogDrifted    bool
}

func (r *actorBoundedGraphReader) enableScopedCatalog(
	generation uint64,
	scopedIDs, requestedIDs []string,
) {
	if r == nil {
		return
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	r.scopedCatalog = true
	r.initialGeneration = generation
	r.loadedCatalogIDs = make(map[string]bool, len(scopedIDs)+len(requestedIDs))
	r.loadedEvidence = make(map[string]bool)
	for _, id := range scopedIDs {
		r.loadedCatalogIDs[id] = true
	}
	for _, id := range requestedIDs {
		r.loadedCatalogIDs[id] = true
	}
}

func (r *actorBoundedGraphReader) catalogHasDrifted() bool {
	if r == nil {
		return false
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	return r.catalogDrifted
}

func (r *actorBoundedGraphReader) ensureCatalogEntities(entityIDs []string) error {
	if r == nil || len(entityIDs) == 0 {
		return nil
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	if !r.scopedCatalog {
		return nil
	}
	missing := make([]string, 0)
	seen := make(map[string]bool, len(entityIDs))
	for _, raw := range entityIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] || r.loadedCatalogIDs[id] {
			continue
		}
		seen[id] = true
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	req := catalog.GetCatalogReq{
		Caller:    &r.caller,
		Scoped:    true,
		EntityIDs: missing,
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := runBoundedCatalogSnapshot(ctx, r.client, req, r.cost, r.budget)
	if err != nil {
		return err
	}
	if resp.Generation != r.initialGeneration {
		r.catalogDrifted = true
	}
	mergeCatalogSnapshotMaps(&r.cat, resp.Catalog)
	if r.replayScope {
		normalizeReplayScopeCatalog(&r.cat, r.caller)
	}
	for _, id := range missing {
		r.loadedCatalogIDs[id] = true
	}
	for _, id := range resp.ScopedEntityIDs {
		r.loadedCatalogIDs[id] = true
	}
	return nil
}

// ensureCatalogEvidence loads authorization metadata and fact locators for
// entities referenced by a peer link's supporting evidence claim. The lookup is
// keyed by (origin, claim ID) and metered like any other catalog RPC so a link
// whose evidence names independent entities remains traversable without
// restoring full catalog copies.
func (r *actorBoundedGraphReader) ensureCatalogEvidence(origin, claimID string) error {
	if r == nil || origin == "" || claimID == "" {
		return nil
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	if !r.scopedCatalog {
		return nil
	}
	key := origin + "\x00" + claimID
	if r.loadedEvidence[key] {
		return nil
	}
	req := catalog.GetCatalogReq{
		Caller:              &r.caller,
		Scoped:              true,
		EvidenceOriginSpace: origin,
		EvidenceClaimID:     claimID,
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := runBoundedCatalogSnapshot(ctx, r.client, req, r.cost, r.budget)
	if err != nil {
		return err
	}
	if resp.Generation != r.initialGeneration {
		r.catalogDrifted = true
	}
	mergeCatalogSnapshotMaps(&r.cat, resp.Catalog)
	if r.replayScope {
		normalizeReplayScopeCatalog(&r.cat, r.caller)
	}
	if r.loadedEvidence == nil {
		r.loadedEvidence = make(map[string]bool)
	}
	r.loadedEvidence[key] = true
	// Evidence-only snapshots carry metadata and fact locators but omit
	// incident PeerLinks, so they must not mark entities as fully catalog
	// loaded; a later traversal hop still fetches their peer links.
	return nil
}

func mergeCatalogSnapshotMaps(dst *domain.CatalogState, src domain.CatalogState) {
	if dst.Spaces == nil {
		dst.Spaces = make(map[string]domain.SpaceNode)
	}
	if dst.AgentCeilings == nil {
		dst.AgentCeilings = make(map[string]domain.AgentCeiling)
	}
	if dst.EntityRegistry == nil {
		dst.EntityRegistry = make(map[string]domain.EntityMeta)
	}
	if dst.EntityFootprints == nil {
		dst.EntityFootprints = make(map[string][]domain.FootprintEntry)
	}
	if dst.EntityFactIndex == nil {
		dst.EntityFactIndex = make(map[string][]domain.FactLocator)
	}
	if dst.PeerLinks == nil {
		dst.PeerLinks = make(map[string]domain.PeerLink)
	}
	for k, v := range src.Spaces {
		dst.Spaces[k] = v
	}
	for k, v := range src.AgentCeilings {
		dst.AgentCeilings[k] = v
	}
	for k, v := range src.EntityRegistry {
		dst.EntityRegistry[k] = v
	}
	for k, v := range src.EntityFootprints {
		dst.EntityFootprints[k] = v
	}
	for k, v := range src.EntityFactIndex {
		dst.EntityFactIndex[k] = v
	}
	for k, v := range src.PeerLinks {
		dst.PeerLinks[k] = v
	}
	*dst = dst.WithDerivedIndexes()
}

func locatorGroupEndpointIDs(groups map[string]*locatorGroup) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, group := range groups {
		for _, loc := range group.locators {
			for _, id := range loc.EntityArgIDs {
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

func factEntityArgIDs(facts []domain.SignedFactRecord) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, fact := range facts {
		for _, idx := range fact.EntityArgIndexes {
			if idx < 0 || idx >= len(fact.Args) {
				continue
			}
			id := fact.Args[idx]
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (r *actorBoundedGraphReader) runAfterTransport() {
	if r.afterTransport != nil {
		r.afterTransport()
	}
}

// chargeRequest records the request wire bytes and RPC start before the call is
// issued so an attempt abandoned at the deadline still accounts for the
// attempted call and its in-flight wait.
func (r *actorBoundedGraphReader) chargeRequest(spacePath string, req space.QuerySpaceReq) (int, int64) {
	reqBytes := r.requestWireBytes(spacePath, req) - minActorWireBytes
	if reqBytes < 0 {
		reqBytes = 0
	}
	var rpcID int64
	if r.cost != nil {
		rpcID = r.cost.beginRPC()
		r.cost.add(0, reqBytes, 0)
	}
	if r.budget != nil {
		r.budget.consume(0, reqBytes)
	}
	return reqBytes, rpcID
}

// chargeTransport records the completed RPC wait and reply wire bytes at the
// transport boundary, before local decoding or hashing can consume time.
func (r *actorBoundedGraphReader) chargeTransport(
	acct SpaceQueryAccounting,
	reqBytes int,
	rpcID int64,
) {
	respBytes := acct.WireBytes - reqBytes
	if respBytes < 0 {
		respBytes = 0
	}
	if r.cost != nil {
		r.cost.endRPC(rpcID, 0, respBytes, acct.Wait)
	}
	if r.budget != nil {
		r.budget.consume(0, respBytes)
	}
}

func (r *actorBoundedGraphReader) chargeDecodedRows(rows int) {
	if rows <= 0 {
		return
	}
	if r.cost != nil {
		r.cost.add(rows, 0, 0)
	}
	if r.budget != nil {
		r.budget.consume(rows, 0)
	}
}

func (r *actorBoundedGraphReader) budgetExceeded() bool {
	return r.budget != nil && r.budget.exceeded()
}

func (r *actorBoundedGraphReader) clipLimits(limits domain.ReadLimits) (domain.ReadLimits, bool) {
	if r.budget == nil {
		return limits, limits.MaxRecords <= 0 || limits.MaxRows <= 0 || limits.MaxPayloadBytes <= 0
	}
	rows, payload := r.budget.remaining()
	if rows < limits.MaxRows {
		limits.MaxRows = rows
	}
	if payload < limits.MaxPayloadBytes {
		limits.MaxPayloadBytes = payload
	}
	if limits.MaxRecords <= 0 || limits.MaxRows <= 0 || limits.MaxPayloadBytes <= 0 {
		return limits, true
	}
	return limits, false
}

func (r *actorBoundedGraphReader) requestWireBytes(spacePath string, req space.QuerySpaceReq) int {
	req.SpacePath = spacePath
	raw, err := json.Marshal(req)
	if err != nil {
		return minActorWireBytes
	}
	return len(raw) + minActorWireBytes
}

func (r *actorBoundedGraphReader) canAffordQuery(spacePath string, req space.QuerySpaceReq) bool {
	if r.budget == nil {
		return true
	}
	rows, payload := r.budget.remaining()
	return rows >= 1 && payload >= r.requestWireBytes(spacePath, req)
}

func (r *actorBoundedGraphReader) epochSnapshot() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]uint64, len(r.epochs))
	for path, epoch := range r.epochs {
		out[path] = epoch
	}
	return out
}

func (r *actorBoundedGraphReader) recordEpoch(spacePath string, epoch uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epochs[spacePath] = epoch
}

func (r *actorBoundedGraphReader) checkContext() error {
	if r.ctx == nil {
		return nil
	}
	return r.ctx.Err()
}

func (r *actorBoundedGraphReader) readSpaceEpochFresh(spacePath string) (uint64, error) {
	if err := r.checkContext(); err != nil {
		return 0, err
	}
	resp, _, err := r.querySpaceMeasured(spacePath, space.QuerySpaceReq{Kind: space.QueryEpoch})
	if err != nil {
		return 0, err
	}
	epoch := resp.Epoch
	r.recordEpoch(spacePath, epoch)
	return epoch, nil
}

func (r *actorBoundedGraphReader) readSpaceMeta(
	spacePath, caseID string,
) (spaceMeta, int, int, error) {
	if err := r.checkContext(); err != nil {
		return spaceMeta{}, 0, 0, err
	}
	key := spacePath + "\x1f" + caseID
	r.mu.Lock()
	cached, ok := r.metaMemo[key]
	r.mu.Unlock()
	if ok {
		return cached, 0, 0, nil
	}
	resp, acct, err := r.querySpaceMeasured(spacePath, space.QuerySpaceReq{
		Kind:   space.QueryOntology,
		CaseID: caseID,
	})
	if err != nil {
		return spaceMeta{}, 0, 0, err
	}
	layer := domain.NewOntologyLayer()
	if resp.Ontology != nil {
		layer = resp.Ontology.Clone()
	}
	r.recordEpoch(spacePath, resp.Epoch)
	meta := spaceMeta{epoch: resp.Epoch, layer: layer}
	r.mu.Lock()
	r.metaMemo[key] = meta
	r.mu.Unlock()
	return meta, resp.RowsRead, acct.WireBytes, nil
}

// ReadSpaceEpochAndOntologyBounded reads bounded ontology metadata for a space.
func (r *actorBoundedGraphReader) ReadSpaceEpochAndOntologyBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
) (uint64, domain.OntologyLayer, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return 0, domain.NewOntologyLayer(), 0, 0, false, err
	}
	if limits.MaxRecords <= 0 || limits.MaxRows <= 0 || limits.MaxPayloadBytes <= 0 {
		return 0, domain.NewOntologyLayer(), 0, 0, true, nil
	}
	meta, rows, payload, err := r.readSpaceMeta(spacePath, caseID)
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) {
			return 0, domain.NewOntologyLayer(), rows, payload, true, nil
		}
		return 0, domain.NewOntologyLayer(), rows, payload, false, err
	}
	truncated := rows > limits.MaxRows || payload > limits.MaxPayloadBytes
	return meta.epoch, meta.layer, rows, payload, truncated, nil
}

// ReadSpaceEpochAndOntology reads bounded ontology metadata for a space.
func (r *actorBoundedGraphReader) ReadSpaceEpochAndOntology(
	spacePath, caseID string,
) (uint64, domain.OntologyLayer, error) {
	meta, _, _, err := r.readSpaceMeta(spacePath, caseID)
	if err != nil {
		return 0, domain.NewOntologyLayer(), err
	}
	return meta.epoch, meta.layer, nil
}

func (r *actorBoundedGraphReader) querySpaceMeasured(
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, SpaceQueryAccounting, error) {
	if err := r.checkContext(); err != nil {
		return nil, SpaceQueryAccounting{}, err
	}
	req.SpacePath = spacePath
	if !r.canAffordQuery(spacePath, req) {
		return nil, SpaceQueryAccounting{}, errQueryBudgetExhausted
	}
	reqBytes, rpcID := r.chargeRequest(spacePath, req)
	raw, acct, err := r.client.QuerySpaceRawMeasured(r.ctx, spacePath, req)
	r.chargeTransport(acct, reqBytes, rpcID)
	if err != nil {
		if r.budgetExceeded() {
			return nil, acct, errQueryBudgetExhausted
		}
		return nil, acct, err
	}
	r.runAfterTransport()
	var resp space.QuerySpaceResp
	if decodeErr := json.Unmarshal(raw, &resp); decodeErr != nil {
		if r.budgetExceeded() {
			return nil, acct, errQueryBudgetExhausted
		}
		return nil, acct, fmt.Errorf("server: decode QuerySpace response: %w", decodeErr)
	}
	r.chargeDecodedRows(resp.RowsRead)
	if r.budgetExceeded() {
		return nil, acct, errQueryBudgetExhausted
	}
	return &resp, acct, nil
}

func (r *actorBoundedGraphReader) querySliceMeasured(
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, SpaceQueryAccounting, error) {
	req.Kind = space.QueryEntitySlice
	return r.querySpaceMeasured(spacePath, req)
}

// queryBusinessClaimsMeasured reads the phase-1 business-only page through the
// dedicated QueryBusinessClaims RPC implemented on both the in-memory router
// and the persistent SpaceActorServer. The actor excludes instance_of,
// subtype_of and process_bind before scanning or serializing rows, so schema
// postings never consume Phase 1 allowance on either host.
func (r *actorBoundedGraphReader) queryBusinessClaimsMeasured(
	spacePath string,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, SpaceQueryAccounting, error) {
	req.Kind = space.QueryActiveClaims
	if err := r.checkContext(); err != nil {
		return nil, SpaceQueryAccounting{}, err
	}
	req.SpacePath = spacePath
	if !r.canAffordQuery(spacePath, req) {
		return nil, SpaceQueryAccounting{}, errQueryBudgetExhausted
	}
	reqBytes, rpcID := r.chargeRequest(spacePath, req)
	raw, acct, err := r.client.QueryBusinessClaimsRawMeasured(r.ctx, spacePath, req)
	r.chargeTransport(acct, reqBytes, rpcID)
	if err != nil {
		if r.budgetExceeded() {
			return nil, acct, errQueryBudgetExhausted
		}
		return nil, acct, err
	}
	r.runAfterTransport()
	var resp space.QuerySpaceResp
	if decodeErr := json.Unmarshal(raw, &resp); decodeErr != nil {
		if r.budgetExceeded() {
			return nil, acct, errQueryBudgetExhausted
		}
		return nil, acct, fmt.Errorf("server: decode QueryBusinessClaims response: %w", decodeErr)
	}
	r.chargeDecodedRows(resp.RowsRead)
	if r.budgetExceeded() {
		return nil, acct, errQueryBudgetExhausted
	}
	return &resp, acct, nil
}

type locatorGroup struct {
	locators  map[string]domain.FactLocator
	entityIDs []string
}

func (r *actorBoundedGraphReader) visibleLocatorGroups(
	entityIDs []string,
) map[string]*locatorGroup {
	return r.locatorGroups(entityIDs, false)
}

func (r *actorBoundedGraphReader) indexedLocatorEntityIDsMode(
	entityIDs []string,
	neighborsOnly, businessOnly bool,
) []string {
	r.catMu.Lock()
	defer r.catMu.Unlock()
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, entityID := range entityIDs {
		for _, loc := range r.cat.EntityFactIndex[entityID] {
			if businessOnly && isSchemaBindingLocatorPredicate(loc.Predicate) {
				continue
			}
			if neighborsOnly && (len(loc.EntityArgIDs) < 2 ||
				loc.Predicate == "" || strings.HasPrefix(loc.Predicate, candidatePredicate)) {
				continue
			}
			for _, id := range loc.EntityArgIDs {
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (r *actorBoundedGraphReader) locatorGroups(
	entityIDs []string,
	neighborsOnly bool,
) map[string]*locatorGroup {
	return r.locatorGroupsMode(entityIDs, neighborsOnly, false)
}

func (r *actorBoundedGraphReader) businessLocatorGroups(
	entityIDs []string,
) map[string]*locatorGroup {
	return r.locatorGroupsMode(entityIDs, false, true)
}

func (r *actorBoundedGraphReader) locatorGroupsMode(
	entityIDs []string,
	neighborsOnly, businessOnly bool,
) map[string]*locatorGroup {
	groups := make(map[string]*locatorGroup)
	entitySeen := make(map[string]map[string]bool)
	for _, entityID := range entityIDs {
		for _, loc := range r.cat.EntityFactIndex[entityID] {
			if businessOnly && isSchemaBindingLocatorPredicate(loc.Predicate) {
				continue
			}
			if neighborsOnly && (len(loc.EntityArgIDs) < 2 ||
				loc.Predicate == "" || strings.HasPrefix(loc.Predicate, candidatePredicate)) {
				continue
			}
			if !r.locatorReadable(loc) {
				continue
			}
			group := groups[loc.OriginSpacePath]
			if group == nil {
				group = &locatorGroup{locators: make(map[string]domain.FactLocator)}
				groups[loc.OriginSpacePath] = group
				entitySeen[loc.OriginSpacePath] = make(map[string]bool)
			}
			if _, exists := group.locators[loc.ClaimID]; !exists {
				group.locators[loc.ClaimID] = loc
			}
			if !entitySeen[loc.OriginSpacePath][entityID] {
				entitySeen[loc.OriginSpacePath][entityID] = true
				group.entityIDs = append(group.entityIDs, entityID)
			}
		}
	}
	for _, group := range groups {
		sort.Strings(group.entityIDs)
	}
	return groups
}

func isSchemaBindingLocatorPredicate(predicate string) bool {
	switch predicate {
	case "instance_of", "subtype_of", "process_bind":
		return true
	default:
		return false
	}
}

func (r *actorBoundedGraphReader) locatorReadable(loc domain.FactLocator) bool {
	ok, err := domain.CanReadFactLocator(r.cat, r.caller, r.viewer, loc)
	return err == nil && ok
}

func (r *actorBoundedGraphReader) originReadable(spacePath string) bool {
	perm, err := domain.EffectivePermissions(r.cat, r.caller, spacePath)
	return err == nil && perm.Has(domain.PermRead)
}

func (r *actorBoundedGraphReader) entityReadable(entityID string) bool {
	if meta, ok := r.cat.EntityRegistry[entityID]; ok {
		readable, err := domain.CanCallerReadObject(
			r.cat, r.caller, r.viewer, meta.OwnerSpacePath, meta.Visibility,
		)
		return err == nil && readable
	}
	for _, entry := range r.cat.EntityFootprints[entityID] {
		if _, exists := r.cat.Spaces[entry.SpacePath]; !exists {
			continue
		}
		perm, err := domain.EffectivePermissions(r.cat, r.caller, entry.SpacePath)
		if err == nil && perm.Has(domain.PermRead) {
			return true
		}
	}
	return false
}

func sortedClaimIDs(locators map[string]domain.FactLocator) []string {
	ids := make([]string, 0, len(locators))
	for id := range locators {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func sortedGroups(groups map[string]*locatorGroup) []string {
	spaces := make([]string, 0, len(groups))
	for sp := range groups {
		spaces = append(spaces, sp)
	}
	sort.Strings(spaces)
	return spaces
}

func budgetExhausted(records, rows, payload int, limits domain.ReadLimits) bool {
	return records >= limits.MaxRecords || rows >= limits.MaxRows || payload >= limits.MaxPayloadBytes
}

type groupClaimFetch struct {
	reader          *actorBoundedGraphReader
	spacePath       string
	group           *locatorGroup
	limits          domain.ReadLimits
	claims          []domain.Claim
	facts           []domain.SignedFactRecord
	seen            map[string]bool
	seenFacts       map[string]bool
	includeGrounded bool
	rows            int
	payload         int
	truncated       bool
}

func (s *groupClaimFetch) recordCount() int {
	if s.includeGrounded {
		return len(s.facts)
	}
	return len(s.claims)
}

func (r *actorBoundedGraphReader) fetchGroupClaimsBounded(
	spacePath string,
	group *locatorGroup,
	limits domain.ReadLimits,
) ([]domain.Claim, int, int, bool, error) {
	state, err := r.fetchGroupBounded(spacePath, group, limits, false)
	if err != nil {
		return nil, state.rows, state.payload, false, err
	}
	return state.claims, state.rows, state.payload, state.truncated, nil
}

func (r *actorBoundedGraphReader) fetchGroupGroundedFactsBounded(
	spacePath string,
	group *locatorGroup,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	state, err := r.fetchGroupBounded(spacePath, group, limits, true)
	if err != nil {
		return nil, state.rows, state.payload, false, err
	}
	return state.facts, state.rows, state.payload, state.truncated, nil
}

func (r *actorBoundedGraphReader) fetchGroupBounded(
	spacePath string,
	group *locatorGroup,
	limits domain.ReadLimits,
	includeGrounded bool,
) (*groupClaimFetch, error) {
	allowed := sortedClaimIDs(group.locators)
	state := &groupClaimFetch{
		reader:          r,
		spacePath:       spacePath,
		group:           group,
		limits:          limits,
		claims:          make([]domain.Claim, 0),
		facts:           make([]domain.SignedFactRecord, 0),
		seen:            make(map[string]bool, len(allowed)),
		seenFacts:       make(map[string]bool, len(allowed)),
		includeGrounded: includeGrounded,
	}
	if len(allowed) == 0 {
		return state, nil
	}
	clipped, exhausted := r.clipLimits(limits)
	state.limits = clipped
	if exhausted {
		state.truncated = true
		return state, nil
	}
	for start := 0; start < len(allowed) && !state.truncated; {
		if state.budgetExhausted() {
			state.truncated = true
			return state, nil
		}
		rowRemain := state.limits.MaxRows - state.rows
		recordRemain := state.limits.MaxRecords - state.recordCount()
		chunkLen := min(maxEvalClaimChunk, len(allowed)-start, rowRemain, recordRemain)
		if chunkLen <= 0 {
			state.truncated = true
			return state, nil
		}
		chunk := allowed[start : start+chunkLen]
		if err := state.fetchChunk(chunk); err != nil {
			return state, err
		}
		start += chunkLen
	}
	if !state.truncated && !includeGrounded &&
		len(state.claims) >= limits.MaxRecords && len(state.seen) < len(allowed) {
		state.truncated = true
	}
	if !state.truncated && includeGrounded &&
		len(state.facts) >= limits.MaxRecords && len(state.facts) < len(allowed) {
		state.truncated = true
	}
	return state, nil
}

func (s *groupClaimFetch) budgetExhausted() bool {
	return budgetExhausted(s.recordCount(), s.rows, s.payload, s.limits)
}

func (s *groupClaimFetch) pageMax(remainingCandidates int) int {
	pageMax := min(
		remainingCandidates,
		s.limits.MaxRecords-s.recordCount(),
		maxEvalPageRows,
		s.limits.MaxRows-s.rows,
	)
	if pageMax < remainingCandidates && pageMax >= s.limits.MaxRows-s.rows {
		// QueryEntitySlice reads one lookahead candidate after filling MaxRows
		// matches to report HasMore; reserve that scan row within the budget.
		pageMax = s.limits.MaxRows - s.rows - 1
	}
	return pageMax
}

func (s *groupClaimFetch) fetchChunk(chunk []string) error {
	offset := 0
	for {
		if s.budgetExhausted() {
			s.truncated = true
			return nil
		}
		remainingCandidates := len(chunk) - offset
		if remainingCandidates <= 0 {
			return nil
		}
		pageMax := s.pageMax(remainingCandidates)
		if pageMax <= 0 {
			s.truncated = true
			return nil
		}
		resp, acct, err := s.reader.querySliceMeasured(s.spacePath, space.QuerySpaceReq{
			EntityIDs:            s.group.entityIDs,
			AllowedClaimIDs:      chunk,
			IncludeGroundedFacts: s.includeGrounded,
			MaxRows:              pageMax,
			Offset:               offset,
		})
		if err != nil {
			if errors.Is(err, errQueryBudgetExhausted) {
				s.truncated = true
				return nil
			}
			return err
		}
		s.rows += resp.RowsRead
		s.payload += acct.WireBytes
		if s.includeGrounded {
			s.appendGroundedFacts(resp.GroundedFacts)
		} else {
			s.appendClaims(resp.Claims)
		}
		if s.rows > s.limits.MaxRows || s.payload > s.limits.MaxPayloadBytes {
			s.truncated = true
			return nil
		}
		if s.truncated || !resp.HasMore {
			return nil
		}
		if resp.NextOffset <= offset {
			s.truncated = true
			return nil
		}
		offset = resp.NextOffset
	}
}

func (s *groupClaimFetch) appendClaims(claims []domain.Claim) {
	for _, claim := range claims {
		if _, allowedClaim := s.group.locators[claim.ID]; !allowedClaim || s.seen[claim.ID] {
			continue
		}
		if len(s.claims) >= s.limits.MaxRecords {
			s.truncated = true
			return
		}
		s.seen[claim.ID] = true
		s.claims = append(s.claims, claim)
	}
}

func (s *groupClaimFetch) appendGroundedFacts(facts []domain.SignedFactRecord) {
	for _, fact := range facts {
		loc, allowedClaim := s.group.locators[fact.ClaimID]
		if !allowedClaim || s.seenFacts[fact.ClaimID] {
			continue
		}
		if factsLimit := s.limits.MaxRecords - len(s.facts); factsLimit <= 0 {
			s.truncated = true
			return
		}
		if fact.OriginSpacePath != "" && fact.OriginSpacePath != s.spacePath {
			continue
		}
		if !s.reader.locatorReadable(loc) {
			continue
		}
		s.seen[fact.ClaimID] = true
		s.seenFacts[fact.ClaimID] = true
		fact.PeerLinkID = loc.PeerLinkID
		fact.EntityArgIndexes = groundedEntityArgIndexes(fact, loc)
		s.facts = append(s.facts, fact)
	}
}

func groundedEntityArgIndexes(fact domain.SignedFactRecord, loc domain.FactLocator) []int {
	if len(loc.EntityArgIDs) == 0 {
		return fact.EntityArgIndexes
	}
	entityArgs := make(map[string]bool, len(loc.EntityArgIDs))
	for _, id := range loc.EntityArgIDs {
		entityArgs[id] = true
	}
	indexes := make([]int, 0, len(loc.EntityArgIDs))
	for i, arg := range fact.Args {
		if entityArgs[arg] {
			indexes = append(indexes, i)
		}
	}
	if len(indexes) == 0 {
		return fact.EntityArgIndexes
	}
	return indexes
}

type entityFactRead struct {
	reader    *actorBoundedGraphReader
	limits    domain.ReadLimits
	facts     []domain.SignedFactRecord
	rows      int
	payload   int
	truncated bool
}

// BatchReadEntityFactsBounded fetches active fact slices within ReadLimits.
func (r *actorBoundedGraphReader) BatchReadEntityFactsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.readEntityFactsBounded(entityIDs, limits, false)
}

// ReadBusinessEntityFactsBounded fetches active non-schema fact slices for
// selected entities. Schema bindings are excluded before storage I/O so Phase
// 1 of the two-phase scope collector cannot pull reverse type postings.
func (r *actorBoundedGraphReader) ReadBusinessEntityFactsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.readEntityFactsBounded(entityIDs, limits, true)
}

func (r *actorBoundedGraphReader) readEntityFactsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
	businessOnly bool,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, 0, false, err
	}
	if len(entityIDs) == 0 {
		return nil, 0, 0, false, nil
	}
	clipped, exhausted := r.clipLimits(limits)
	if exhausted {
		return nil, 0, 0, true, nil
	}
	limits = clipped
	if err := r.ensureCatalogEntities(entityIDs); err != nil {
		return nil, 0, 0, false, err
	}
	if err := r.ensureCatalogEntities(r.indexedLocatorEntityIDsMode(entityIDs, false, businessOnly)); err != nil {
		return nil, 0, 0, false, err
	}
	groups := r.visibleLocatorGroups(entityIDs)
	if businessOnly {
		groups = r.businessLocatorGroups(entityIDs)
	}
	if err := r.ensureCatalogEntities(locatorGroupEndpointIDs(groups)); err != nil {
		return nil, 0, 0, false, err
	}
	acc := &entityFactRead{
		reader: r,
		limits: limits,
		facts:  make([]domain.SignedFactRecord, 0),
	}
	for _, sp := range sortedGroups(groups) {
		if budgetExhausted(len(acc.facts), acc.rows, acc.payload, limits) {
			acc.truncated = true
			break
		}
		if err := acc.readGroup(sp, groups[sp]); err != nil {
			return nil, acc.rows, acc.payload, false, err
		}
		if acc.truncated {
			break
		}
	}
	if err := r.ensureCatalogEntities(factEntityArgIDs(acc.facts)); err != nil {
		return nil, acc.rows, acc.payload, false, err
	}
	return acc.facts, acc.rows, acc.payload, acc.truncated, nil
}

// LookupBusinessFactLocators returns readable non-schema locators for entityIDs.
func (r *actorBoundedGraphReader) LookupBusinessFactLocators(entityIDs []string) []domain.FactLocator {
	if r == nil || len(entityIDs) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]domain.FactLocator, 0)
	for _, entityID := range uniqueSortedStrings(entityIDs) {
		for _, loc := range r.cat.EntityFactIndex[entityID] {
			if isSchemaBindingLocatorPredicate(loc.Predicate) || !r.locatorReadable(loc) {
				continue
			}
			key := loc.OriginSpacePath + "\x00" + loc.ClaimID + "\x00" + loc.Predicate + "\x00" + string(loc.Polarity)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, loc)
		}
	}
	return out
}

// ReadBusinessSpaceFactsBounded reads bounded non-schema space facts.
func (r *actorBoundedGraphReader) ReadBusinessSpaceFactsBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.readSpaceFactsBoundedMode(spacePath, caseID, limits, true)
}

// ReadBusinessFactsByLocatorsBounded reads the exact business locators within
// ReadLimits, grouped by origin space.
func (r *actorBoundedGraphReader) ReadBusinessFactsByLocatorsBounded(
	locators []domain.FactLocator,
	caseID string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, 0, false, err
	}
	if len(locators) == 0 {
		return nil, 0, 0, false, nil
	}
	clipped, exhausted := r.clipLimits(limits)
	if exhausted {
		return nil, 0, 0, true, nil
	}
	limits = clipped
	groups := make(map[string]*locatorGroup)
	for _, loc := range locators {
		if isSchemaBindingLocatorPredicate(loc.Predicate) || !r.locatorReadable(loc) {
			continue
		}
		group := groups[loc.OriginSpacePath]
		if group == nil {
			group = &locatorGroup{locators: make(map[string]domain.FactLocator)}
			groups[loc.OriginSpacePath] = group
		}
		group.locators[loc.ClaimID] = loc
		for _, id := range loc.EntityArgIDs {
			if id != "" && !slices.Contains(group.entityIDs, id) {
				group.entityIDs = append(group.entityIDs, id)
			}
		}
	}
	for _, group := range groups {
		sort.Strings(group.entityIDs)
	}
	acc := &entityFactRead{
		reader: r,
		limits: limits,
		facts:  make([]domain.SignedFactRecord, 0),
	}
	for _, sp := range sortedGroups(groups) {
		if budgetExhausted(len(acc.facts), acc.rows, acc.payload, limits) {
			acc.truncated = true
			break
		}
		if err := acc.readGroup(sp, groups[sp]); err != nil {
			return nil, acc.rows, acc.payload, false, err
		}
		if acc.truncated {
			break
		}
	}
	return acc.facts, acc.rows, acc.payload, acc.truncated, nil
}

// LoadSchemaDependenciesBounded implements domain.BoundedSchemaDependencyReader.
// It queries SpaceActor.QuerySchemaDependencies for selected business entities
// and follows discovered forward schema targets (types, parents, process
// definitions) without re-enqueueing them into business traversal.
func (r *actorBoundedGraphReader) LoadSchemaDependenciesBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, 0, false, err
	}
	if len(entityIDs) == 0 {
		return nil, 0, 0, false, nil
	}
	if limits.MaxRows <= 0 || limits.MaxRecords <= 0 {
		return nil, 0, 0, true, nil
	}
	state := schemaDependencyReadState{
		limits: limits, queried: make(map[string]bool), seenFacts: make(map[string]bool),
	}
	frontier := uniqueSortedStrings(entityIDs)
	originSpaces := make(map[string]map[string]bool)
	for len(frontier) > 0 {
		batches := r.schemaBatchesForFrontier(frontier, originSpaces, state.queried)
		if len(batches) == 0 {
			break
		}
		nextFrontier, nextOrigins, stop, err := r.loadSchemaBatches(batches, &state)
		if err != nil || stop {
			return state.facts, state.rowsRead, state.payload, state.truncated, err
		}
		frontier = uniqueSortedStrings(nextFrontier)
		originSpaces = nextOrigins
	}
	return state.facts, state.rowsRead, state.payload, state.truncated, nil
}

type schemaDependencyReadState struct {
	limits    domain.ReadLimits
	queried   map[string]bool
	seenFacts map[string]bool
	facts     []domain.SignedFactRecord
	rowsRead  int
	payload   int
	truncated bool
}

func (r *actorBoundedGraphReader) loadSchemaBatches(
	batches map[string][]string,
	state *schemaDependencyReadState,
) ([]string, map[string]map[string]bool, bool, error) {
	nextFrontier := make([]string, 0)
	nextOrigins := make(map[string]map[string]bool)
	for _, spacePath := range sortedMapKeys(batches) {
		frontier, origins, stop, err := r.loadSchemaBatch(spacePath, batches[spacePath], state)
		if err != nil || stop {
			return frontier, origins, stop, err
		}
		nextFrontier = append(nextFrontier, frontier...)
		mergeSchemaOrigins(nextOrigins, origins)
	}
	return nextFrontier, nextOrigins, false, nil
}

func (r *actorBoundedGraphReader) loadSchemaBatch(
	spacePath string,
	batch []string,
	state *schemaDependencyReadState,
) ([]string, map[string]map[string]bool, bool, error) {
	if len(batch) == 0 {
		return nil, nil, false, nil
	}
	for _, id := range batch {
		state.queried[spacePath+"\x00"+id] = true
	}
	if !r.spaceHasSchemaOntology(spacePath) {
		return nil, nil, false, nil
	}
	limit := r.schemaBatchLimit(state)
	if limit <= 0 {
		state.truncated = true
		return nil, nil, true, nil
	}
	resp, payload, err := r.querySchemaDepsMeasured(spacePath, space.QuerySchemaDepsReq{EntityIDs: batch, Limit: limit})
	state.payload += payload
	if err != nil {
		if errors.Is(err, errQueryBudgetExhausted) {
			state.truncated = true
			return nil, nil, true, nil
		}
		return nil, nil, false, err
	}
	r.recordSchemaTargetFootprints(resp.Facts, spacePath)
	state.rowsRead += resp.RowsRead
	nextFrontier, nextOrigins := state.ingestSchemaFacts(resp.Facts, spacePath)
	if resp.Truncated || resp.NextCursor != "" {
		state.truncated = true
	}
	if !state.exhausted() {
		return nextFrontier, nextOrigins, false, nil
	}
	if len(nextFrontier) > 0 || alreadyQueuedTargets(nextOrigins, state.queried) {
		state.truncated = true
	}
	return nil, nil, true, nil
}

func (r *actorBoundedGraphReader) schemaBatchLimit(state *schemaDependencyReadState) int {
	limit := state.limits.MaxRows - state.rowsRead
	if remainingRecords := state.limits.MaxRecords - len(state.facts); remainingRecords < limit {
		limit = remainingRecords
	}
	if r.budget != nil {
		if schemaRemaining := r.budget.schemaRemaining(); schemaRemaining < limit {
			limit = schemaRemaining
		}
	}
	return limit
}

// spaceHasSchemaOntology reports whether the cached ontology for a space (or
// any of its imported ontologies) declares a schema-binding predicate. Spaces
// without one cannot hold valid instance_of, subtype_of or process_bind claims,
// so Phase 2 can skip a schema RPC that would only scan and return no rows.
func (r *actorBoundedGraphReader) spaceHasSchemaOntology(spacePath string) bool {
	seen := make(map[string]bool)
	queue := []string{spacePath}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if r.cachedOntologyHasSchemaPredicate(path) {
			return true
		}
		if node, ok := r.cat.Spaces[path]; ok {
			for _, imp := range node.Imports {
				queue = append(queue, imp.SpacePath)
			}
		}
	}
	return false
}

func (r *actorBoundedGraphReader) cachedOntologyHasSchemaPredicate(spacePath string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	prefix := spacePath + "\x1f"
	for key, meta := range r.metaMemo {
		if key != spacePath && !strings.HasPrefix(key, prefix) {
			continue
		}
		if ontologyHasSchemaPredicate(meta.layer) {
			return true
		}
	}
	return false
}

func ontologyHasSchemaPredicate(layer domain.OntologyLayer) bool {
	for _, predicate := range []string{"instance_of", "subtype_of", "process_bind"} {
		if _, ok := layer.Terms[predicate]; ok {
			return true
		}
	}
	return false
}

func (s *schemaDependencyReadState) exhausted() bool {
	return s.rowsRead >= s.limits.MaxRows || len(s.facts) >= s.limits.MaxRecords
}

func (s *schemaDependencyReadState) ingestSchemaFacts(
	source []domain.SignedFactRecord,
	spacePath string,
) ([]string, map[string]map[string]bool) {
	nextFrontier := make([]string, 0)
	nextOrigins := make(map[string]map[string]bool)
	for _, fact := range source {
		key := fact.Predicate + "\x00" + strings.Join(fact.Args, "\x00") + "\x00" + string(fact.Polarity)
		if s.seenFacts[key] {
			continue
		}
		if len(s.facts) >= s.limits.MaxRecords {
			s.truncated = true
			break
		}
		s.seenFacts[key] = true
		s.facts = append(s.facts, fact)
		s.recordSchemaTargets(fact, spacePath, &nextFrontier, nextOrigins)
	}
	return nextFrontier, nextOrigins
}

func (s *schemaDependencyReadState) recordSchemaTargets(
	fact domain.SignedFactRecord,
	spacePath string,
	nextFrontier *[]string,
	nextOrigins map[string]map[string]bool,
) {
	for _, target := range schemaDependencyTargets(fact) {
		if target == "" {
			continue
		}
		if nextOrigins[target] == nil {
			nextOrigins[target] = make(map[string]bool)
		}
		if fact.OriginSpacePath != "" {
			nextOrigins[target][fact.OriginSpacePath] = true
		}
		nextOrigins[target][spacePath] = true
		if !slices.Contains(*nextFrontier, target) {
			*nextFrontier = append(*nextFrontier, target)
		}
	}
}

func mergeSchemaOrigins(dst, src map[string]map[string]bool) {
	for target, spaces := range src {
		if dst[target] == nil {
			dst[target] = make(map[string]bool)
		}
		for spacePath := range spaces {
			dst[target][spacePath] = true
		}
	}
}

// recordSchemaTargetFootprints makes schema targets discovered in Phase 2
// visible to the domain collector's package/ACL checks without issuing a
// catalog read that would pull reverse instance_of postings for a type.
func (r *actorBoundedGraphReader) recordSchemaTargetFootprints(
	facts []domain.SignedFactRecord,
	fallbackSpace string,
) {
	if r == nil || len(facts) == 0 {
		return
	}
	r.catMu.Lock()
	defer r.catMu.Unlock()
	if r.cat.EntityFootprints == nil {
		r.cat.EntityFootprints = make(map[string][]domain.FootprintEntry)
	}
	for _, fact := range facts {
		if !isSchemaBindingLocatorPredicate(fact.Predicate) {
			continue
		}
		origin := strings.TrimSpace(fact.OriginSpacePath)
		if origin == "" {
			origin = fallbackSpace
		}
		if origin == "" {
			continue
		}
		for _, id := range schemaFactEntityIDs(fact) {
			if id == "" {
				continue
			}
			if _, ok := r.cat.EntityRegistry[id]; ok {
				continue
			}
			if hasFootprintSpace(r.cat.EntityFootprints[id], origin) {
				continue
			}
			r.cat.EntityFootprints[id] = append(r.cat.EntityFootprints[id], domain.FootprintEntry{
				SpacePath: origin,
				LinkKind:  domain.FootprintNative,
				EdgeCount: 1,
			})
		}
	}
}

func schemaFactEntityIDs(fact domain.SignedFactRecord) []string {
	if len(fact.EntityArgIndexes) == 0 {
		if len(fact.Args) < 2 {
			return nil
		}
		return []string{strings.TrimSpace(fact.Args[0]), strings.TrimSpace(fact.Args[1])}
	}
	out := make([]string, 0, len(fact.EntityArgIndexes))
	for _, idx := range fact.EntityArgIndexes {
		if idx < 0 || idx >= len(fact.Args) {
			continue
		}
		if id := strings.TrimSpace(fact.Args[idx]); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func hasFootprintSpace(entries []domain.FootprintEntry, spacePath string) bool {
	for _, entry := range entries {
		if entry.SpacePath == spacePath {
			return true
		}
	}
	return false
}

func alreadyQueuedTargets(origins map[string]map[string]bool, queried map[string]bool) bool {
	for target, spaces := range origins {
		for spacePath := range spaces {
			if !queried[spacePath+"\x00"+target] {
				return true
			}
		}
	}
	return false
}

func (r *actorBoundedGraphReader) schemaBatchesForFrontier(
	frontier []string,
	originSpaces map[string]map[string]bool,
	queried map[string]bool,
) map[string][]string {
	batches := make(map[string][]string)
	for _, entityID := range frontier {
		for _, spacePath := range r.schemaSpacesForEntity(entityID, originSpaces[entityID]) {
			if queried[spacePath+"\x00"+entityID] {
				continue
			}
			batches[spacePath] = append(batches[spacePath], entityID)
		}
	}
	for spacePath, batch := range batches {
		batches[spacePath] = uniqueSortedStrings(batch)
	}
	return batches
}

func (r *actorBoundedGraphReader) schemaSpacesForEntity(entityID string, origins map[string]bool) []string {
	seen := make(map[string]bool)
	spaces := make([]string, 0)
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		spaces = append(spaces, path)
	}
	for _, loc := range r.cat.EntityFactIndex[entityID] {
		if !isSchemaBindingLocatorPredicate(loc.Predicate) || !r.locatorReadable(loc) {
			continue
		}
		if len(loc.EntityArgIDs) > 0 && loc.EntityArgIDs[0] != entityID {
			continue
		}
		add(loc.OriginSpacePath)
	}
	for path := range origins {
		add(path)
	}
	if meta, ok := r.cat.EntityRegistry[entityID]; ok {
		add(meta.OwnerSpacePath)
	}
	base := slices.Clone(spaces)
	for _, path := range base {
		if node, ok := r.cat.Spaces[path]; ok {
			for _, imp := range node.Imports {
				add(imp.SpacePath)
			}
		}
	}
	if len(spaces) == 0 {
		for path := range r.cat.Spaces {
			add(path)
		}
	}
	sort.Strings(spaces)
	return spaces
}

func sortedMapKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func schemaDependencyTargets(fact domain.SignedFactRecord) []string {
	if !isSchemaBindingLocatorPredicate(fact.Predicate) || len(fact.Args) < 2 {
		return nil
	}
	if len(fact.EntityArgIndexes) > 0 && !slices.Contains(fact.EntityArgIndexes, 1) {
		return nil
	}
	target := strings.TrimSpace(fact.Args[1])
	if target == "" {
		return nil
	}
	return []string{target}
}

func (r *actorBoundedGraphReader) querySchemaDepsMeasured(
	spacePath string,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, int, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, err
	}
	if len(req.EntityIDs) == 0 || req.Limit <= 0 {
		return &space.QuerySchemaDepsResp{}, 0, nil
	}
	reqRaw, err := json.Marshal(req)
	if err != nil {
		return nil, 0, fmt.Errorf("server: marshal schema dependency request: %w", err)
	}
	if r.budget != nil {
		rows, payload := r.budget.remaining()
		if rows < 1 || r.budget.schemaRemaining() < 1 || payload < len(reqRaw) {
			return nil, 0, errQueryBudgetExhausted
		}
	}
	var rpcID int64
	if r.cost != nil {
		rpcID = r.cost.beginRPC()
	}
	resp, acct, err := r.client.QuerySchemaDependenciesMeasured(r.ctx, spacePath, req)
	if r.cost != nil {
		r.cost.endRPC(rpcID, 0, acct.WireBytes, acct.Wait)
	}
	if r.budget != nil {
		r.budget.consume(0, acct.WireBytes)
	}
	if err != nil {
		if r.budget != nil && r.budget.exceeded() {
			return nil, acct.WireBytes, errQueryBudgetExhausted
		}
		return nil, acct.WireBytes, err
	}
	if resp == nil {
		return &space.QuerySchemaDepsResp{}, acct.WireBytes, nil
	}
	if resp.RowsRead > 0 {
		if r.cost != nil {
			r.cost.add(resp.RowsRead, 0, 0)
			r.cost.addSchemaRows(resp.RowsRead)
		}
		if r.budget != nil {
			r.budget.consume(resp.RowsRead, 0)
			r.budget.consumeSchema(resp.RowsRead)
		}
	}
	if r.budget != nil && r.budget.exceeded() {
		return nil, acct.WireBytes, errQueryBudgetExhausted
	}
	r.runAfterTransport()
	return resp, acct.WireBytes, nil
}

func (s *entityFactRead) readGroup(sp string, group *locatorGroup) error {
	scanRows := s.limits.MaxRows - s.rows
	if scanRows <= 0 {
		s.truncated = true
		return nil
	}
	rem := domain.ReadLimits{
		MaxRecords:      s.limits.MaxRecords - len(s.facts),
		MaxRows:         scanRows,
		MaxPayloadBytes: s.limits.MaxPayloadBytes - s.payload,
	}
	facts, cRows, cPayload, cTrunc, err := s.reader.fetchGroupGroundedFactsBounded(sp, group, rem)
	if err != nil {
		return err
	}
	s.rows += cRows
	s.payload += cPayload
	if cTrunc {
		s.truncated = true
	}
	if s.rows > s.limits.MaxRows || s.payload > s.limits.MaxPayloadBytes {
		s.truncated = true
		return nil
	}
	for _, fact := range facts {
		if len(s.facts) >= s.limits.MaxRecords {
			s.truncated = true
			break
		}
		loc, allowed := group.locators[fact.ClaimID]
		if !allowed || !s.reader.locatorReadable(loc) || loc.OriginSpacePath != sp {
			continue
		}
		fact.PeerLinkID = loc.PeerLinkID
		s.facts = append(s.facts, fact)
	}
	return nil
}

// BatchReadEntityFacts fetches active fact slices for visible locators.
func (r *actorBoundedGraphReader) BatchReadEntityFacts(
	entityIDs []string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	if maxFacts <= 0 {
		return nil, 0, false, nil
	}
	facts, rows, _, truncated, err := r.BatchReadEntityFactsBounded(entityIDs, domain.ReadLimits{
		MaxRecords:      maxFacts,
		MaxRows:         unboundedLimit,
		MaxPayloadBytes: unboundedLimit,
	})
	return facts, rows, truncated, err
}

// BatchReadEntityNeighborsBounded fetches confirmed local edges and active peer
// links within ReadLimits.
func (r *actorBoundedGraphReader) BatchReadEntityNeighborsBounded(
	entityIDs []string,
	limits domain.ReadLimits,
) ([]domain.EntityNeighborEdge, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, 0, false, err
	}
	if len(entityIDs) == 0 {
		return nil, 0, 0, false, nil
	}
	clipped, exhausted := r.clipLimits(limits)
	if exhausted {
		return nil, 0, 0, true, nil
	}
	limits = clipped
	groups, err := r.preloadNeighborEntities(entityIDs)
	if err != nil {
		return nil, 0, 0, false, err
	}
	edges := make([]domain.EntityNeighborEdge, 0)
	seen := make(map[string]bool)
	rows := 0
	payload := 0
	truncated := false
	for _, sp := range sortedGroups(groups) {
		if budgetExhausted(len(edges), rows, payload, limits) {
			truncated = true
			break
		}
		group := groups[sp]
		rem := domain.ReadLimits{
			MaxRecords:      limits.MaxRecords - len(edges),
			MaxRows:         limits.MaxRows - rows,
			MaxPayloadBytes: limits.MaxPayloadBytes - payload,
		}
		claims, cRows, cPayload, cTrunc, err := r.fetchGroupClaimsBounded(sp, group, rem)
		if err != nil {
			return nil, rows, payload, false, err
		}
		rows += cRows
		payload += cPayload
		if cTrunc {
			truncated = true
		}
		for _, claim := range claims {
			if len(edges) >= limits.MaxRecords {
				truncated = true
				break
			}
			loc := group.locators[claim.ID]
			r.appendClaimEdges(&edges, seen, claim, loc, entityIDs, limits.MaxRecords)
		}
		if truncated {
			break
		}
	}
	if budgetExhausted(len(edges), rows, payload, limits) {
		return edges, rows, payload, truncated, nil
	}
	if err := r.ensureCatalogEntities(r.peerEndpointIDs(entityIDs)); err != nil {
		return nil, rows, payload, false, err
	}
	pRows, pPayload, pTrunc, err := r.appendPeerEdgesBounded(
		&edges, seen, entityIDs, limits, rows, payload,
	)
	if err != nil {
		return nil, rows + pRows, payload + pPayload, false, err
	}
	rows += pRows
	payload += pPayload
	if pTrunc {
		truncated = true
	}
	return edges, rows, payload, truncated, nil
}

func (r *actorBoundedGraphReader) preloadNeighborEntities(entityIDs []string) (map[string]*locatorGroup, error) {
	if err := r.ensureCatalogEntities(entityIDs); err != nil {
		return nil, err
	}
	if err := r.ensureCatalogEntities(r.indexedLocatorEntityIDsMode(entityIDs, true, true)); err != nil {
		return nil, err
	}
	groups := r.locatorGroupsMode(entityIDs, true, true)
	if err := r.ensureCatalogEntities(locatorGroupEndpointIDs(groups)); err != nil {
		return nil, err
	}
	return groups, nil
}

func (r *actorBoundedGraphReader) peerEndpointIDs(entityIDs []string) []string {
	requested := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		requested[id] = true
	}
	peerEndpointIDs := make([]string, 0)
	for _, link := range r.cat.PeerLinks {
		if requested[link.SourceEntityID] || requested[link.TargetEntityID] {
			peerEndpointIDs = append(peerEndpointIDs, link.SourceEntityID, link.TargetEntityID)
		}
	}
	return peerEndpointIDs
}

// BatchReadEntityNeighbors fetches confirmed local edges and active peer links.
func (r *actorBoundedGraphReader) BatchReadEntityNeighbors(
	entityIDs []string,
	maxEdges int,
) ([]domain.EntityNeighborEdge, int, bool, error) {
	if maxEdges <= 0 {
		return nil, 0, false, nil
	}
	edges, rows, _, truncated, err := r.BatchReadEntityNeighborsBounded(entityIDs, domain.ReadLimits{
		MaxRecords:      maxEdges,
		MaxRows:         unboundedLimit,
		MaxPayloadBytes: unboundedLimit,
	})
	return edges, rows, truncated, err
}

func (r *actorBoundedGraphReader) appendClaimEdges(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	claim domain.Claim,
	loc domain.FactLocator,
	entityIDs []string,
	maxEdges int,
) int {
	if strings.HasPrefix(claim.Predicate, candidatePredicate) || loc.Predicate == "" {
		return 0
	}
	endpoints := loc.EntityArgIDs
	if len(endpoints) < 2 {
		return 0
	}
	requested := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		requested[id] = true
	}
	added := 0
	for _, from := range endpoints {
		if !requested[from] {
			continue
		}
		for _, to := range endpoints {
			if to == from || len(*edges) >= maxEdges {
				continue
			}
			edge := r.buildClaimEdge(claim, loc, from, to)
			if seen[edge.EdgeID] {
				continue
			}
			seen[edge.EdgeID] = true
			*edges = append(*edges, edge)
			added++
		}
	}
	return added
}

func (r *actorBoundedGraphReader) buildClaimEdge(
	claim domain.Claim,
	loc domain.FactLocator,
	from, to string,
) domain.EntityNeighborEdge {
	neighborSpace := loc.OriginSpacePath
	if meta, ok := r.cat.EntityRegistry[to]; ok && meta.OwnerSpacePath != "" {
		neighborSpace = meta.OwnerSpacePath
	}
	edgeID := loc.OriginSpacePath + "|" + loc.ClaimID + "|" + from + "|" + to
	return domain.EntityNeighborEdge{
		EdgeID:            edgeID,
		NeighborEntityID:  to,
		NeighborSpacePath: neighborSpace,
		Predicate:         loc.Predicate,
		OriginSpacePath:   loc.OriginSpacePath,
		ClaimID:           claim.ID,
		PeerLinkID:        loc.PeerLinkID,
	}
}

func (r *actorBoundedGraphReader) appendPeerEdgesBounded(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	entityIDs []string,
	limits domain.ReadLimits,
	rowsUsed, payloadUsed int,
) (int, int, bool, error) {
	linkIDs := make([]string, 0, len(r.cat.PeerLinks))
	for id := range r.cat.PeerLinks {
		linkIDs = append(linkIDs, id)
	}
	sort.Strings(linkIDs)
	requested := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		requested[id] = true
	}
	rowsAdd := 0
	payloadAdd := 0
	for _, linkID := range linkIDs {
		link := r.cat.PeerLinks[linkID]
		if !r.peerLinkEligible(link) {
			continue
		}
		pairs := peerLinkPairs(link, requested)
		if len(pairs) == 0 {
			continue
		}
		if len(*edges) >= limits.MaxRecords {
			return rowsAdd, payloadAdd, true, nil
		}
		if rowsUsed+rowsAdd >= limits.MaxRows || payloadUsed+payloadAdd >= limits.MaxPayloadBytes {
			return rowsAdd, payloadAdd, true, nil
		}
		if r.previewEvidenceUnreadable(link) {
			stubPairs := r.previewUnreadablePairs(link, pairs)
			if len(stubPairs) > 0 {
				if appendPeerLinksToEdgesWithPredicate(
					edges, seen, link, stubPairs, limits.MaxRecords, "",
				) {
					return rowsAdd, payloadAdd, true, nil
				}
			}
			continue
		}
		live, vRows, vPayload, budgetStop, err := r.verifyPeerEvidence(
			link, limits, rowsUsed+rowsAdd, payloadUsed+payloadAdd,
		)
		rowsAdd += vRows
		payloadAdd += vPayload
		if err != nil {
			return rowsAdd, payloadAdd, false, err
		}
		if budgetStop {
			return rowsAdd, payloadAdd, true, nil
		}
		if !live {
			continue
		}
		if appendPeerLinksToEdges(edges, seen, link, pairs, limits.MaxRecords) {
			return rowsAdd, payloadAdd, true, nil
		}
	}
	return rowsAdd, payloadAdd, false, nil
}

func (r *actorBoundedGraphReader) previewEvidenceUnreadable(link domain.PeerLink) bool {
	if !r.includeUnreadablePeerLinks {
		return false
	}
	origin, err := domain.NormalizeSpacePath(link.EvidenceOriginSpace)
	if err != nil {
		return false
	}
	if !r.originReadable(origin) {
		return true
	}
	claimID := strings.TrimSpace(link.EvidenceClaimID)
	if claimID == "" {
		return false
	}
	found := false
	for _, locators := range r.cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != origin || loc.ClaimID != claimID {
				continue
			}
			found = true
			if r.locatorReadable(loc) {
				return false
			}
		}
	}
	// The origin directory is still readable but every indexed locator for the
	// bound evidence names an entity hidden behind current authorization.
	return found
}

func (r *actorBoundedGraphReader) previewUnreadablePairs(
	link domain.PeerLink,
	pairs []peerPair,
) []peerPair {
	out := make([]peerPair, 0, len(pairs))
	for _, pair := range pairs {
		if !r.entityReadableInViewer(pair.to) {
			out = append(out, pair)
		}
	}
	return out
}

func (r *actorBoundedGraphReader) entityReadableInViewer(entityID string) bool {
	if meta, ok := r.cat.EntityRegistry[entityID]; ok {
		readable, err := domain.CanCallerReadObject(
			r.cat, r.caller, r.viewer, meta.OwnerSpacePath, meta.Visibility,
		)
		return err == nil && readable
	}
	return r.entityReadable(entityID)
}

func (r *actorBoundedGraphReader) peerLinkEligible(link domain.PeerLink) bool {
	if link.Status != domain.PeerLinkActive {
		return false
	}
	return r.includeUnreadablePeerLinks || linkReadableBy(r.cat, r.caller, link)
}

func appendPeerLinksToEdges(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	link domain.PeerLink,
	pairs []peerPair,
	maxRecords int,
) bool {
	return appendPeerLinksToEdgesWithPredicate(edges, seen, link, pairs, maxRecords, link.Predicate)
}

func appendPeerLinksToEdgesWithPredicate(
	edges *[]domain.EntityNeighborEdge,
	seen map[string]bool,
	link domain.PeerLink,
	pairs []peerPair,
	maxRecords int,
	predicate string,
) bool {
	for _, pair := range pairs {
		if len(*edges) >= maxRecords {
			return true
		}
		edgeID := "peer|" + link.LinkID + "|" + pair.from + "|" + pair.to
		if seen[edgeID] {
			continue
		}
		seen[edgeID] = true
		*edges = append(*edges, domain.EntityNeighborEdge{
			EdgeID:            edgeID,
			NeighborEntityID:  pair.to,
			NeighborSpacePath: pair.space,
			Predicate:         predicate,
			OriginSpacePath:   link.EvidenceOriginSpace,
			ClaimID:           link.EvidenceClaimID,
			PeerLinkID:        link.LinkID,
		})
	}
	return false
}

func (r *actorBoundedGraphReader) verifyPeerEvidence(
	link domain.PeerLink,
	limits domain.ReadLimits,
	rowsUsed, payloadUsed int,
) (bool, int, int, bool, error) {
	origin, err := domain.NormalizeSpacePath(link.EvidenceOriginSpace)
	if err != nil {
		return false, 0, 0, false, err
	}
	claimID := strings.TrimSpace(link.EvidenceClaimID)
	if claimID == "" || !r.originReadable(origin) {
		return false, 0, 0, false, nil
	}
	if rowsUsed >= limits.MaxRows || payloadUsed >= limits.MaxPayloadBytes {
		return false, 0, 0, true, nil
	}
	if err := r.ensureCatalogEvidence(origin, claimID); err != nil {
		if errors.Is(err, errQueryBudgetExhausted) || (r.budget != nil && r.budget.exceeded()) {
			return false, 0, 0, true, nil
		}
		return false, 0, 0, false, err
	}
	ids := r.evidenceCandidateEntityIDs(origin, claimID)
	if len(ids) == 0 {
		return false, 0, 0, false, nil
	}
	resp, acct, err := r.querySliceMeasured(origin, space.QuerySpaceReq{
		EntityIDs:       ids,
		AllowedClaimIDs: []string{claimID},
		MaxRows:         1,
	})
	if err != nil {
		return false, 0, acct.WireBytes, false, err
	}
	rowsAdd := 0
	if resp != nil {
		rowsAdd = resp.RowsRead
	}
	if resp != nil {
		for _, claim := range resp.Claims {
			if claim.ID == claimID {
				return true, rowsAdd, acct.WireBytes, false, nil
			}
		}
	}
	return false, rowsAdd, acct.WireBytes, false, nil
}

func (r *actorBoundedGraphReader) evidenceCandidateEntityIDs(
	origin, claimID string,
) []string {
	ids := make([]string, 0)
	for entityID, locators := range r.cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != origin || loc.ClaimID != claimID {
				continue
			}
			readable := r.locatorReadable(loc)
			if !readable && r.includeUnreadablePeerLinks {
				readable = r.entityReadable(entityID)
			}
			if readable {
				ids = append(ids, entityID)
			}
			break
		}
	}
	sort.Strings(ids)
	return slices.Compact(ids)
}

type peerPair struct {
	from  string
	to    string
	space string
}

func peerLinkPairs(link domain.PeerLink, requested map[string]bool) []peerPair {
	pairs := make([]peerPair, 0, 2)
	if requested[link.SourceEntityID] && link.SourceEntityID != link.TargetEntityID {
		pairs = append(pairs, peerPair{from: link.SourceEntityID, to: link.TargetEntityID, space: link.TargetSpacePath})
	}
	if requested[link.TargetEntityID] && link.SourceEntityID != link.TargetEntityID {
		pairs = append(pairs, peerPair{from: link.TargetEntityID, to: link.SourceEntityID, space: link.SourceSpacePath})
	}
	return pairs
}

func (r *actorBoundedGraphReader) readableLocatorsForOriginMode(
	spacePath string,
	businessOnly bool,
) map[string]domain.FactLocator {
	out := make(map[string]domain.FactLocator)
	for _, locators := range r.cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != spacePath {
				continue
			}
			if businessOnly && isSchemaBindingLocatorPredicate(loc.Predicate) {
				continue
			}
			if _, exists := out[loc.ClaimID]; exists {
				continue
			}
			if r.locatorReadable(loc) {
				out[loc.ClaimID] = loc
			}
		}
	}
	return out
}

// ReadSpaceFactsBounded reads bounded space-level claims and baselines.
type spaceFactRead struct {
	reader       *actorBoundedGraphReader
	spacePath    string
	caseID       string
	businessOnly bool
	limits       domain.ReadLimits
	locators     map[string]domain.FactLocator
	facts        []domain.SignedFactRecord
	rows         int
	payload      int
	truncated    bool
}

func (r *actorBoundedGraphReader) ReadSpaceFactsBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	return r.readSpaceFactsBoundedMode(spacePath, caseID, limits, false)
}

func (r *actorBoundedGraphReader) readSpaceFactsBoundedMode(
	spacePath, caseID string,
	limits domain.ReadLimits,
	businessOnly bool,
) ([]domain.SignedFactRecord, int, int, bool, error) {
	if err := r.checkContext(); err != nil {
		return nil, 0, 0, false, err
	}
	clipped, exhausted := r.clipLimits(limits)
	if exhausted {
		return nil, 0, 0, true, nil
	}
	limits = clipped
	acc := &spaceFactRead{
		reader:       r,
		spacePath:    spacePath,
		caseID:       caseID,
		businessOnly: businessOnly,
		limits:       limits,
		locators:     r.readableLocatorsForOriginMode(spacePath, businessOnly),
		facts:        make([]domain.SignedFactRecord, 0),
	}
	if err := acc.readClaimPages(); err != nil {
		return nil, acc.rows, acc.payload, false, err
	}
	if acc.truncated {
		return acc.facts, acc.rows, acc.payload, true, nil
	}
	return acc.facts, acc.rows, acc.payload, false, nil
}

func (s *spaceFactRead) readClaimPages() error {
	offset := 0
	for {
		if budgetExhausted(len(s.facts), s.rows, s.payload, s.limits) {
			s.truncated = true
			return nil
		}
		rowRemain := s.limits.MaxRows - s.rows
		recordRemain := s.limits.MaxRecords - len(s.facts)
		if rowRemain <= 2 || recordRemain <= 0 {
			s.truncated = true
			return nil
		}
		// ACTIVE_CLAIMS may consume one lookahead scan row, and grounding the
		// first claim needs the raw ledger row; reserve both within MaxRows.
		limit := min(maxEvalPageRows, recordRemain, rowRemain-2)
		if limit <= 0 {
			s.truncated = true
			return nil
		}
		query := space.QuerySpaceReq{
			Kind:                 space.QueryActiveClaims,
			IncludeGroundedFacts: true,
			Offset:               offset,
			Limit:                limit,
		}
		var resp *space.QuerySpaceResp
		var acct SpaceQueryAccounting
		var err error
		if s.businessOnly {
			resp, acct, err = s.reader.queryBusinessClaimsMeasured(s.spacePath, query)
		} else {
			resp, acct, err = s.reader.querySpaceMeasured(s.spacePath, query)
		}
		if err != nil {
			if errors.Is(err, errQueryBudgetExhausted) {
				s.truncated = true
				return nil
			}
			return err
		}
		s.rows += resp.RowsRead
		s.payload += acct.WireBytes
		if err := s.reader.ensureCatalogEntities(factEntityArgIDs(resp.GroundedFacts)); err != nil {
			return err
		}
		s.locators = s.reader.readableLocatorsForOriginMode(s.spacePath, s.businessOnly)
		var pageTruncated bool
		s.facts, pageTruncated = s.reader.appendSpaceGroundedFacts(
			s.facts, resp.GroundedFacts, s.spacePath, s.locators, s.limits,
		)
		if pageTruncated || s.rows > s.limits.MaxRows || s.payload > s.limits.MaxPayloadBytes {
			s.truncated = true
			return nil
		}
		if !resp.HasMore {
			return nil
		}
		if resp.NextOffset <= offset {
			s.truncated = true
			return nil
		}
		offset = resp.NextOffset
	}
}

func (r *actorBoundedGraphReader) appendSpaceGroundedFacts( //nolint:gocognit // Grounding, visibility and bounds checks stay in one bounded scan.
	facts []domain.SignedFactRecord,
	grounded []domain.SignedFactRecord,
	spacePath string,
	locators map[string]domain.FactLocator,
	limits domain.ReadLimits,
) ([]domain.SignedFactRecord, bool) {
	for _, fact := range grounded {
		if len(facts) >= limits.MaxRecords {
			return facts, true
		}
		if fact.OriginSpacePath != "" && fact.OriginSpacePath != spacePath {
			continue
		}
		loc, authorized := locators[fact.ClaimID]
		if !authorized {
			if !r.originReadable(spacePath) {
				continue
			}
			entities := make([]string, 0, len(fact.EntityArgIndexes))
			valid := true
			for _, idx := range fact.EntityArgIndexes {
				if idx < 0 || idx >= len(fact.Args) {
					valid = false
					break
				}
				entity := fact.Args[idx]
				if entity == "" || !r.entityReadable(entity) {
					valid = false
					break
				}
				entities = append(entities, entity)
			}
			if !valid {
				continue
			}
			loc = domain.FactLocator{
				OriginSpacePath: spacePath,
				ClaimID:         fact.ClaimID,
				Predicate:       fact.Predicate,
				Polarity:        fact.Polarity,
				EntityArgIDs:    entities,
			}
			if !r.locatorReadable(loc) {
				continue
			}
		} else if loc.OriginSpacePath != spacePath {
			continue
		}
		fact.PeerLinkID = loc.PeerLinkID
		facts = append(facts, fact)
	}
	return facts, false
}

// ReadSpaceFacts reads bounded space-level facts for a directory.
func (r *actorBoundedGraphReader) ReadSpaceFacts(
	spacePath, caseID string,
	maxFacts int,
) ([]domain.SignedFactRecord, int, bool, error) {
	if maxFacts <= 0 {
		return nil, 0, false, nil
	}
	facts, rows, _, truncated, err := r.ReadSpaceFactsBounded(spacePath, caseID, domain.ReadLimits{
		MaxRecords:      maxFacts,
		MaxRows:         unboundedLimit,
		MaxPayloadBytes: unboundedLimit,
	})
	return facts, rows, truncated, err
}

func linkReadableBy(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	link domain.PeerLink,
) bool {
	viewer := link.SourceSpacePath
	if viewer == "" {
		viewer = link.TargetSpacePath
	}
	endpoints := []struct{ space, entity string }{
		{link.SourceSpacePath, link.SourceEntityID},
		{link.TargetSpacePath, link.TargetEntityID},
	}
	for _, ep := range endpoints {
		owner := ep.space
		vis := domain.VisibilityPrivate
		if meta, ok := cat.EntityRegistry[ep.entity]; ok {
			if meta.OwnerSpacePath != "" {
				owner = meta.OwnerSpacePath
			}
			vis = meta.Visibility
		}
		readable, err := domain.CanCallerReadObject(cat, principal, viewer, owner, vis)
		if err != nil || !readable {
			return false
		}
	}
	return true
}

func uniqueSortedStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
