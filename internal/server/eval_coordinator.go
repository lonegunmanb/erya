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
	defaultEvalTimeout = 5 * time.Second
	maxEvalTimeout     = 5 * time.Second
	maxEvalPageRows    = 256
	maxEvalClaimChunk  = 64
	candidatePredicate = "$possibly_same"
	handoffReserveCap  = 150 * time.Millisecond
	unboundedLimit     = 1 << 30
	minActorWireBytes  = 64
)

var errQueryBudgetExhausted = errors.New("eval space query budget exhausted")

// EvalCostMetrics captures bounded I/O accounting for one evaluation request.
type EvalCostMetrics struct {
	RowsRead       int   `json:"rows_read"`
	PayloadBytes   int   `json:"payload_bytes"`
	ActorWaitMs    int64 `json:"actor_wait_ms"`
	TotalElapsedMs int64 `json:"total_elapsed_ms"`

	actorWait time.Duration
	mu        *sync.Mutex
	inflight  map[int64]time.Time
	nextRPC   int64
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
	maxPayload  int
	usedRows    int
	usedPayload int
}

func newEvalIOBudget(budget domain.EvalBudget) *evalIOBudget {
	rows := budget.MaxRowsScanned
	if rows <= 0 {
		rows = domain.DefaultMaxRowsScanned
	}
	payload := budget.MaxPayloadBytes
	if payload <= 0 {
		payload = domain.DefaultMaxPayloadBytes
	}
	return &evalIOBudget{maxRows: rows, maxPayload: payload}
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

func (b *evalIOBudget) reason() string {
	rows, payload := b.remaining()
	if rows <= 0 {
		return "max_rows_scanned"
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
func (c *EvalCoordinator) Evaluate(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	req domain.ScopeRequest,
) (domain.UnionEvalResult, EvalCostMetrics, error) {
	start := time.Now()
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
	snap, err := runBoundedCatalogSnapshot(workCtx, c.client, catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	if err := workCtx.Err(); err != nil {
		return domain.UnionEvalResult{}, false, err
	}
	state.cat = snap.Catalog
	state.reader = c.newReader(workCtx, snap.Catalog, principal, req.ViewerSpacePath, cost)
	state.reader.budget = budget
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
	status, _, err := c.runBoundedConsistentAfter(workCtx, cat, scope, reader, false)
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
	snap *catalog.GetCatalogResp
	err  error
}

// runBoundedCatalogSnapshot bounds the caller wait for catalog read and decode
// so a large reply near the deadline cannot delay the HTTP response.
func runBoundedCatalogSnapshot(
	ctx context.Context,
	client *ActorClient,
	req catalog.GetCatalogReq,
) (*catalog.GetCatalogResp, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	done := make(chan evalCatalogOutcome, 1)
	go func() {
		snap, err := client.GetCatalogSnapshot(ctx, req)
		done <- evalCatalogOutcome{snap: snap, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return out.snap, out.err
	}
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
) (consistencyStatus, domain.CatalogState, error) {
	if err := ctx.Err(); err != nil {
		return consistencyDrifted, domain.CatalogState{}, err
	}
	done := make(chan evalConsistencyOutcome, 1)
	go func() {
		status, fresh, err := c.consistentAfter(ctx, initial, scope, reader, fetchFreshOnDrift)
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

func (c *EvalCoordinator) consistentAfter(
	ctx context.Context,
	initial domain.CatalogState,
	scope domain.CollectedScope,
	reader *actorBoundedGraphReader,
	fetchFreshOnDrift bool,
) (consistencyStatus, domain.CatalogState, error) {
	if reader.budget != nil && reader.budget.exceeded() {
		return consistencyBudgetStop, initial, nil
	}
	principal := reader.caller
	snap, err := c.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal, GenerationOnly: true})
	if err != nil {
		return consistencyDrifted, domain.CatalogState{}, err
	}
	if initial.Generation != snap.Generation {
		if fetchFreshOnDrift {
			full, fullErr := c.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
			if fullErr != nil {
				return consistencyDrifted, domain.CatalogState{}, fullErr
			}
			return consistencyDrifted, full.Catalog, nil
		}
		return consistencyDrifted, domain.CatalogState{}, nil
	}
	freshCat := initial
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

func catalogEpochStable(initial, fresh domain.CatalogState) bool {
	return initial.Generation == fresh.Generation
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
		snap, err := runBoundedCatalogSnapshot(evalCtx, c.client, catalog.GetCatalogReq{Caller: &principal})
		if err != nil {
			return "", err
		}
		reader := c.newReader(evalCtx, snap.Catalog, principal, currentReq.ViewerSpacePath, cost)
		reader.budget = budget
		scope, err := runBoundedCollection(evalCtx, reader, snap.Catalog, principal, currentReq)
		if err != nil {
			if errors.Is(err, errQueryBudgetExhausted) || budget.exceeded() {
				return domain.VerdictStaleMustReeval, nil
			}
			return "", err
		}
		if budget.exceeded() {
			return domain.VerdictStaleMustReeval, nil
		}
		status, freshCat, err := c.runBoundedConsistentAfter(evalCtx, snap.Catalog, scope, reader, true)
		if err != nil {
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

func epochOfState(state *domain.SpaceState) uint64 {
	if state == nil {
		return 0
	}
	return epochOfFields(state.NextSeq, state.NextRevID)
}

func epochOfFields(nextSeq, nextRevID uint64) uint64 {
	return domain.SpaceEpoch(nextSeq, nextRevID)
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

type locatorGroup struct {
	locators  map[string]domain.FactLocator
	entityIDs []string
}

func (r *actorBoundedGraphReader) visibleLocatorGroups(
	entityIDs []string,
) map[string]*locatorGroup {
	return r.locatorGroups(entityIDs, false)
}

// visibleNeighborLocatorGroups keeps only locators that can yield a confirmed
// edge. Unary and candidate claims cannot produce a neighbor edge, so querying
// them would only add actor traffic.
func (r *actorBoundedGraphReader) visibleNeighborLocatorGroups(
	entityIDs []string,
) map[string]*locatorGroup {
	return r.locatorGroups(entityIDs, true)
}

func (r *actorBoundedGraphReader) locatorGroups(
	entityIDs []string,
	neighborsOnly bool,
) map[string]*locatorGroup {
	groups := make(map[string]*locatorGroup)
	entitySeen := make(map[string]map[string]bool)
	for _, entityID := range entityIDs {
		for _, loc := range r.cat.EntityFactIndex[entityID] {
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
		s.facts = append(s.facts, fact)
	}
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
	groups := r.visibleLocatorGroups(entityIDs)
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
	groups := r.visibleNeighborLocatorGroups(entityIDs)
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

func nonScalarIndexes(argCount int, scalar []int) []int {
	if len(scalar) == 0 {
		out := make([]int, 0, argCount)
		for i := 0; i < argCount; i++ {
			out = append(out, i)
		}
		return out
	}
	skip := make(map[int]bool, len(scalar))
	for _, idx := range scalar {
		skip[idx] = true
	}
	out := make([]int, 0, argCount-len(scalar))
	for i := 0; i < argCount; i++ {
		if !skip[i] {
			out = append(out, i)
		}
	}
	return out
}

func namespaceRoot(origin, root string) string {
	if root == "" || origin == "" || strings.Contains(root, "#") {
		return root
	}
	return origin + "#" + root
}

func (r *actorBoundedGraphReader) readableLocatorsForOrigin(
	spacePath string,
) map[string]domain.FactLocator {
	out := make(map[string]domain.FactLocator)
	for _, locators := range r.cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != spacePath {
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
	reader    *actorBoundedGraphReader
	spacePath string
	caseID    string
	limits    domain.ReadLimits
	locators  map[string]domain.FactLocator
	facts     []domain.SignedFactRecord
	rows      int
	payload   int
	truncated bool
}

func (r *actorBoundedGraphReader) ReadSpaceFactsBounded(
	spacePath, caseID string,
	limits domain.ReadLimits,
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
		reader:    r,
		spacePath: spacePath,
		caseID:    caseID,
		limits:    limits,
		locators:  r.readableLocatorsForOrigin(spacePath),
		facts:     make([]domain.SignedFactRecord, 0),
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
		resp, acct, err := s.reader.querySpaceMeasured(s.spacePath, space.QuerySpaceReq{
			Kind:                 space.QueryActiveClaims,
			IncludeGroundedFacts: true,
			Offset:               offset,
			Limit:                limit,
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

func (r *actorBoundedGraphReader) appendSpaceGroundedFacts(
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
