package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
	"github.com/dapr/go-sdk/service/common"
	gentask "github.com/lonegunmanb/sofa/nib/actor/gen/task"
	tasktypes "github.com/lonegunmanb/sofa/nib/actor/task"
	nibclient "github.com/lonegunmanb/sofa/nib/client"
	"github.com/lonegunmanb/sofa/nib/model"
	nibserver "github.com/lonegunmanb/sofa/nib/server"
	nibworker "github.com/lonegunmanb/sofa/nib/worker"
	"github.com/lonegunmanb/sofa/nib/worker/executor"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// IngestAgentID is the fixed delegated agent identity used by ingest workers.
	IngestAgentID = "agent:erya-ingest"
	// IngestDelegationTTL bounds every ingest worker delegation token.
	IngestDelegationTTL = 15 * time.Minute

	ingestOwnerNamespace = "erya"
	ingestOwnerKind      = "erya.ingest"
	ingestTaskGeneration = uint64(1)
	ingestTaskStartTTL   = 60 * time.Second
	requestBodyLimit     = 4 << 20

	reconcileAttempts       = 6
	reconcileRetryDelay     = 25 * time.Millisecond
	watchPollInterval       = 100 * time.Millisecond
	terminalRecoveryTimeout = 10 * time.Second
	revocationRetryInitial  = 100 * time.Millisecond
	revocationRetryMax      = 2 * time.Second
)

var (
	// ErrIngestTaskNotFound reports a task id unknown to the configured nib plane.
	ErrIngestTaskNotFound = errors.New("ingest: task not found")
	// ErrIngestIdempotencyConflict reports a same-space idempotency key reused
	// by a different principal or with conflicting ingest inputs.
	ErrIngestIdempotencyConflict = errors.New("ingest: idempotency key conflict")
	delegationTokenRE            = regexp.MustCompile(`erya_dlg_[A-Za-z0-9._~-]+`)
)

// TaskHandle identifies an accepted ingest task.
type TaskHandle struct {
	TaskID     string           `json:"task_id"`
	Generation uint64           `json:"generation,omitempty"`
	Status     model.TaskStatus `json:"status"`
}

// TaskStatus is the frozen ingest status view returned by the REST/CLI surfaces.
type TaskStatus struct {
	TaskID          string                   `json:"task_id"`
	SpacePath       string                   `json:"space_path"`
	AuthorPrincipal protocol.CallerPrincipal `json:"author_principal"`
	Status          model.TaskStatus         `json:"status"`
	OverlayID       string                   `json:"overlay_id,omitempty"`
	ErrorSummary    string                   `json:"error_summary,omitempty"`
}

// IngestDispatcher schedules document and link compilation tasks.
type IngestDispatcher interface {
	SubmitIngest(ctx context.Context, spec IngestTaskSpec) (TaskHandle, error)
	GetIngestStatus(ctx context.Context, taskID string) (TaskStatus, error)
	CancelIngest(ctx context.Context, taskID string) error
}

// OverlayIDResolver optionally maps an ingest idempotency key to its overlay id.
type OverlayIDResolver func(ctx context.Context, spacePath, idempotencyKey string) (string, error)

// DispatcherOptions configures delegation issuance and status projection.
type DispatcherOptions struct {
	Delegations       collab.DelegationStore
	ServerURL         string
	Harness           HarnessConfig
	Now               func() time.Time
	OverlayIDResolver OverlayIDResolver
	HTTPClient        *http.Client
}

// EmbeddedDispatcherOptions configures an in-process nib dispatcher and worker.
type EmbeddedDispatcherOptions struct {
	DispatcherOptions
	ExecutorOptions []ExecutorOption
	WorkerProcessID string
	WorkerAppID     string
	WorkerCapacity  nibworker.Capacity
}

type remoteTaskClient interface {
	SubmitTask(ctx context.Context, spec model.TaskSpec, opts nibclient.SubmitTaskOptions) (*tasktypes.SubmitTaskResp, error)
	GetTask(ctx context.Context, taskID string, generation uint64) (*tasktypes.GetTaskResp, error)
	CancelTask(ctx context.Context, req tasktypes.CancelTaskReq) (*tasktypes.CancelTaskResp, error)
	WaitTask(ctx context.Context, taskID string, generation uint64) (*tasktypes.GetTaskResp, error)
}

type taskRecord struct {
	taskID       string
	generation   uint64
	owner        model.OwnerRef
	ownerUserID  string
	delegationID string
	token        string
	spec         IngestTaskSpec
	status       model.TaskStatus
	expiresAt    time.Time
	terminal     bool
}

type revocationState struct {
	mu           sync.Mutex
	done         bool
	running      bool
	ownerUserID  string
	delegationID string
	expiresAt    time.Time
	attempts     int
}

type canonicalIngestTask struct {
	taskID       string
	generation   uint64
	owner        model.OwnerRef
	ownerUserID  string
	delegationID string
	token        string
	spec         IngestTaskSpec
	status       model.TaskStatus
	terminal     bool
	snapshot     *tasktypes.GetTaskResp
}

type dispatcherBase struct {
	opts DispatcherOptions

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wgMu   sync.Mutex
	closed bool

	mu       sync.Mutex
	records  map[string]*taskRecord
	revokers map[string]*revocationState
	watchers map[string]struct{}

	clientMu       sync.Mutex
	snapshotClient remoteTaskClient
}

func newDispatcherBase(opts DispatcherOptions) *dispatcherBase {
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	opts.ServerURL = strings.TrimRight(strings.TrimSpace(opts.ServerURL), "/")
	ctx, cancel := context.WithCancel(context.Background())
	return &dispatcherBase{
		opts:     opts,
		ctx:      ctx,
		cancel:   cancel,
		records:  make(map[string]*taskRecord),
		revokers: make(map[string]*revocationState),
		watchers: make(map[string]struct{}),
	}
}

func validateDispatcherOptions(opts DispatcherOptions) error {
	if opts.Delegations == nil {
		return errors.New("ingest: delegation store is required for nib dispatch")
	}
	if strings.TrimSpace(opts.ServerURL) == "" {
		return errors.New("ingest: server URL is required for ingest worker payloads")
	}
	parsed, err := url.Parse(strings.TrimSpace(opts.ServerURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return fmt.Errorf("ingest: invalid server URL %q", opts.ServerURL)
	}
	return nil
}

func (b *dispatcherBase) now() time.Time {
	if b == nil || b.opts.Now == nil {
		return time.Now().UTC()
	}
	return b.opts.Now().UTC()
}

func (b *dispatcherBase) setSnapshotClient(client remoteTaskClient) {
	if b == nil {
		return
	}
	b.clientMu.Lock()
	b.snapshotClient = client
	b.clientMu.Unlock()
}

func (b *dispatcherBase) snapshotClientRef() remoteTaskClient {
	if b == nil {
		return nil
	}
	b.clientMu.Lock()
	defer b.clientMu.Unlock()
	return b.snapshotClient
}

func (b *dispatcherBase) startBackground(fn func()) bool {
	if b == nil || fn == nil {
		return false
	}
	b.wgMu.Lock()
	defer b.wgMu.Unlock()
	if b.closed {
		return false
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		fn()
	}()
	return true
}

func (b *dispatcherBase) pruneLocked(now time.Time) {
	for taskID, rec := range b.records {
		if rec == nil {
			delete(b.records, taskID)
			continue
		}
		if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
			delete(b.records, taskID)
		}
	}
	for delegationID, state := range b.revokers {
		if state == nil {
			delete(b.revokers, delegationID)
			continue
		}
		state.mu.Lock()
		expired := !state.expiresAt.IsZero() && !now.Before(state.expiresAt)
		running := state.running
		done := state.done
		state.mu.Unlock()
		if expired && (done || !running) {
			delete(b.revokers, delegationID)
		}
	}
}

func (b *dispatcherBase) storeRecord(rec *taskRecord) {
	if b == nil || rec == nil || rec.taskID == "" {
		return
	}
	b.mu.Lock()
	b.pruneLocked(b.now())
	b.records[rec.taskID] = rec
	b.mu.Unlock()
}

func (b *dispatcherBase) record(taskID string) *taskRecord {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(b.now())
	return b.records[strings.TrimSpace(taskID)]
}

func (b *dispatcherBase) markRecordTerminal(taskID string, status model.TaskStatus) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if rec := b.records[strings.TrimSpace(taskID)]; rec != nil {
		rec.terminal = true
		if status != "" {
			rec.status = status
		}
	}
	b.mu.Unlock()
}

func (b *dispatcherBase) settleTerminalRecord(
	receipt tasktypes.TerminalReceipt,
	owner model.OwnerRef,
) (rec *taskRecord, known bool, accepted bool) {
	if b == nil {
		return nil, false, false
	}
	taskID := strings.TrimSpace(receipt.TaskID)
	if taskID == "" {
		return nil, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(b.now())
	rec = b.records[taskID]
	if rec == nil {
		return nil, false, false
	}
	if !ownerCompatible(rec.owner, owner) {
		return rec, true, false
	}
	if !sameTerminalIncarnation(rec, owner) {
		return rec, true, false
	}
	if rec.owner != (model.OwnerRef{}) {
		currentGeneration := rec.generation
		for _, other := range b.records {
			if other != nil && sameOwnerIdentity(other.owner, rec.owner) && other.generation > currentGeneration {
				currentGeneration = other.generation
			}
		}
		if rec.generation < currentGeneration {
			return rec, true, false
		}
	}
	if receipt.Generation != 0 && rec.generation != 0 && receipt.Generation != rec.generation {
		return rec, true, false
	}
	if rec.terminal {
		return rec, true, false
	}
	rec.terminal = true
	if receipt.Status != "" {
		rec.status = receipt.Status
	}
	return rec, true, true
}

func ownerCompatible(recordOwner, callbackOwner model.OwnerRef) bool {
	if recordOwner == (model.OwnerRef{}) || callbackOwner == (model.OwnerRef{}) {
		return true
	}
	return sameOwnerIdentity(recordOwner, callbackOwner)
}

func sameOwnerIdentity(left, right model.OwnerRef) bool {
	return left.Namespace == right.Namespace &&
		left.Kind == right.Kind &&
		left.ID == right.ID &&
		left.SubID == right.SubID
}

// sameTerminalIncarnation fences terminal callbacks on the delegation
// incarnation when the callback carries one. Task IDs intentionally exclude
// Owner.CorrelationID, so a completed task can be reused with a fresh
// delegation; a late receipt for the old delegation must not settle the
// replacement. Callbacks without a correlation retain logical-owner and
// generation fencing for compatibility with non-nib callers.
func sameTerminalIncarnation(rec *taskRecord, callbackOwner model.OwnerRef) bool {
	if rec == nil {
		return false
	}
	callbackCorrelation := strings.TrimSpace(callbackOwner.CorrelationID)
	if callbackCorrelation == "" {
		return true
	}
	recordCorrelation := strings.TrimSpace(rec.owner.CorrelationID)
	if recordCorrelation != "" && callbackCorrelation != recordCorrelation {
		return false
	}
	recordDelegation := strings.TrimSpace(rec.delegationID)
	if recordDelegation != "" && callbackCorrelation != recordDelegation {
		return false
	}
	return recordCorrelation != "" || recordDelegation != ""
}

func (b *dispatcherBase) prepareSubmission(ctx context.Context, spec IngestTaskSpec) (model.TaskSpec, *taskRecord, error) {
	if b == nil || b.opts.Delegations == nil {
		return model.TaskSpec{}, nil, errors.New("ingest: dispatcher delegation store is not configured")
	}
	normalized, err := spec.Normalize()
	if err != nil {
		return model.TaskSpec{}, nil, err
	}
	normalized.OwnerUserID = strings.TrimSpace(normalized.OwnerUserID)
	if normalized.OwnerUserID == "" {
		return model.TaskSpec{}, nil, fmt.Errorf("%w: ingest owner_user_id must not be empty", domain.ErrInvalidInput)
	}
	now := b.now()
	issued, err := b.opts.Delegations.CreateDelegation(ctx, collab.CreateDelegationRequest{
		OwnerUserID: normalized.OwnerUserID,
		AgentID:     IngestAgentID,
		Scopes: []collab.DelegationScope{
			collab.DelegationScopeDraftRead,
			collab.DelegationScopeDraftWrite,
		},
		SpacePrefix: normalized.SpacePath,
		Now:         now,
		ExpiresAt:   now.Add(IngestDelegationTTL),
	})
	if err != nil {
		return model.TaskSpec{}, nil, fmt.Errorf("ingest: issue worker delegation: %w", err)
	}
	if strings.TrimSpace(issued.Token) == "" || strings.TrimSpace(issued.Credential.DelegationID) == "" {
		return model.TaskSpec{}, nil, errors.New("ingest: delegation store returned an empty credential")
	}
	payloadBytes, err := json.Marshal(IngestTaskPayload{
		Spec:            normalized,
		ServerURL:       b.opts.ServerURL,
		DelegationToken: issued.Token,
		Harness:         b.opts.Harness,
	})
	if err != nil {
		tentative := &taskRecord{
			taskID:       ingestTaskID(normalized, issued.Credential.DelegationID),
			generation:   ingestTaskGeneration,
			ownerUserID:  normalized.OwnerUserID,
			delegationID: issued.Credential.DelegationID,
			token:        issued.Token,
			spec:         normalized,
			expiresAt:    now.Add(IngestDelegationTTL),
		}
		_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
		return model.TaskSpec{}, nil, fmt.Errorf("ingest: marshal task payload: %w", err)
	}
	owner := model.OwnerRef{
		Namespace:     ingestOwnerNamespace,
		Kind:          ingestOwnerKind,
		ID:            ingestOwnerID(normalized.SpacePath, normalized.IdempotencyKey),
		CorrelationID: issued.Credential.DelegationID,
	}
	taskID := model.TaskID(owner, ingestTaskGeneration)
	submitted := model.TaskSpec{
		TaskID:     taskID,
		Owner:      owner,
		Executor:   ExecutorName,
		Generation: ingestTaskGeneration,
		Payload:    payloadBytes,
	}
	if err := submitted.Validate(); err != nil {
		_ = b.revokeDelegation(context.Background(), taskID, normalized.OwnerUserID, issued.Credential.DelegationID, now.Add(IngestDelegationTTL))
		return model.TaskSpec{}, nil, fmt.Errorf("ingest: invalid nib task spec: %w", err)
	}
	return submitted, &taskRecord{
		taskID:       taskID,
		generation:   ingestTaskGeneration,
		owner:        owner,
		ownerUserID:  normalized.OwnerUserID,
		delegationID: issued.Credential.DelegationID,
		token:        issued.Token,
		spec:         normalized,
		status:       model.TaskStatusQueued,
		expiresAt:    now.Add(IngestDelegationTTL),
	}, nil
}

func ingestTaskID(spec IngestTaskSpec, delegationID string) string {
	owner := model.OwnerRef{
		Namespace:     ingestOwnerNamespace,
		Kind:          ingestOwnerKind,
		ID:            ingestOwnerID(spec.SpacePath, spec.IdempotencyKey),
		CorrelationID: delegationID,
	}
	return model.TaskID(owner, ingestTaskGeneration)
}

// ingestOwnerID deterministically and unambiguously encodes the normalized
// space path and idempotency key into the nib owner identity.
func ingestOwnerID(spacePath, idempotencyKey string) string {
	raw := strconv.Itoa(len(spacePath)) + ":" + spacePath + ":" +
		strconv.Itoa(len(idempotencyKey)) + ":" + idempotencyKey
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func (b *dispatcherBase) submitWithClient(
	ctx context.Context,
	spec IngestTaskSpec,
	client remoteTaskClient,
	afterAccepted func(taskID string, generation uint64, rec *taskRecord) error,
) (TaskHandle, error) {
	submitted, tentative, err := b.prepareSubmission(ctx, spec)
	if err != nil {
		return TaskHandle{}, err
	}
	now := b.now()
	resp, submitErr := client.SubmitTask(ctx, submitted, nibclient.SubmitTaskOptions{
		IssuedAt:       now,
		SubmitDeadline: now.Add(tasktypes.MaxSubmitLifetime),
	})
	if submitErr != nil {
		return b.handleAmbiguousSubmit(ctx, submitted, tentative, client, submitErr, afterAccepted)
	}
	if resp == nil {
		return b.handleAmbiguousSubmit(ctx, submitted, tentative, client, errors.New("nib returned no submit response"), afterAccepted)
	}
	if !resp.Accepted {
		reason := redactIngestText(resp.Reason, tentative.token)
		if reason == "" {
			reason = "rejected"
		}
		_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
		return TaskHandle{}, fmt.Errorf("ingest: nib rejected task: %s", reason)
	}
	taskID := strings.TrimSpace(resp.TaskID)
	if taskID == "" {
		taskID = submitted.TaskID
	}
	generation := resp.Generation
	if generation == 0 {
		generation = submitted.Generation
	}
	return b.acceptSubmission(ctx, client, taskID, generation, resp, tentative, afterAccepted)
}

func (b *dispatcherBase) handleAmbiguousSubmit(
	ctx context.Context,
	submitted model.TaskSpec,
	tentative *taskRecord,
	client remoteTaskClient,
	submitErr error,
	afterAccepted func(taskID string, generation uint64, rec *taskRecord) error,
) (TaskHandle, error) {
	if isDefinitiveNibRejection(submitErr) {
		_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
		return TaskHandle{}, fmt.Errorf("ingest: submit nib task: %w", redactNibError(submitErr, tentative.token))
	}
	snapshot, reconcileErr := b.fetchSnapshot(ctx, client, submitted.TaskID, submitted.Generation, reconcileAttempts)
	if reconcileErr != nil {
		if errors.Is(reconcileErr, ErrIngestTaskNotFound) {
			_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
			return TaskHandle{}, fmt.Errorf("ingest: submit nib task: %w", redactNibError(submitErr, tentative.token))
		}
		b.storeRecord(tentative)
		b.startWatcher(tentative.taskID, tentative.generation, tentative)
		if afterAccepted != nil {
			_ = afterAccepted(tentative.taskID, tentative.generation, tentative)
		}
		return TaskHandle{}, fmt.Errorf("ingest: submit nib task: %w", redactNibError(submitErr, tentative.token))
	}
	canonical, err := classifySnapshot(submitted.TaskID, snapshot)
	if err != nil {
		b.storeRecord(tentative)
		b.startWatcher(tentative.taskID, tentative.generation, tentative)
		return TaskHandle{}, fmt.Errorf("ingest: submit nib task: %w", redactNibError(submitErr, tentative.token))
	}
	if !canonicalMatchesTentative(canonical, tentative) {
		b.revokeUnusedTentative(context.Background(), tentative, canonical.delegationID)
		return TaskHandle{}, conflictError(canonical.taskID)
	}
	rec := b.adoptCanonical(context.Background(), canonical, tentative)
	if canonical.terminal {
		b.scheduleRevocation(rec.taskID, rec.ownerUserID, rec.delegationID, rec.expiresAt)
	} else if afterAccepted != nil {
		_ = afterAccepted(rec.taskID, rec.generation, rec)
	}
	return TaskHandle{}, fmt.Errorf("ingest: submit nib task: %w", redactNibError(submitErr, tentative.token))
}

func (b *dispatcherBase) acceptSubmission(
	ctx context.Context,
	client remoteTaskClient,
	taskID string,
	generation uint64,
	resp *tasktypes.SubmitTaskResp,
	tentative *taskRecord,
	afterAccepted func(taskID string, generation uint64, rec *taskRecord) error,
) (TaskHandle, error) {
	status := resp.Status
	if status == "" {
		status = model.TaskStatusQueued
	}
	snapshot, snapErr := b.fetchSnapshot(ctx, client, taskID, generation, reconcileAttempts)
	if snapErr == nil {
		canonical, err := classifySnapshot(taskID, snapshot)
		if err != nil {
			_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
			return TaskHandle{}, fmt.Errorf("ingest: accepted nib task %s is not a valid ingest task: %w", taskID, err)
		}
		if !canonicalMatchesTentative(canonical, tentative) {
			b.revokeUnusedTentative(context.Background(), tentative, canonical.delegationID)
			return TaskHandle{}, conflictError(canonical.taskID)
		}
		rec := b.adoptCanonical(context.Background(), canonical, tentative)
		if canonical.terminal {
			b.scheduleRevocation(rec.taskID, rec.ownerUserID, rec.delegationID, rec.expiresAt)
			return TaskHandle{TaskID: canonical.taskID, Generation: canonical.generation, Status: canonical.status}, nil
		}
		if afterAccepted != nil {
			if err := afterAccepted(rec.taskID, rec.generation, rec); err != nil {
				return TaskHandle{}, err
			}
		}
		return TaskHandle{TaskID: canonical.taskID, Generation: canonical.generation, Status: canonical.status}, nil
	}
	if !errors.Is(snapErr, ErrIngestTaskNotFound) {
		if isDuplicateReason(resp.Reason) {
			_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
			return TaskHandle{}, fmt.Errorf("ingest: duplicate nib task %s snapshot unavailable: %w", taskID, redactNibError(snapErr, tentative.token))
		}
		tentative.taskID = taskID
		tentative.generation = generation
		b.storeRecord(tentative)
		if afterAccepted != nil {
			if err := afterAccepted(taskID, generation, tentative); err != nil {
				return TaskHandle{}, err
			}
		}
		return TaskHandle{TaskID: taskID, Generation: generation, Status: status}, nil
	}
	if isDuplicateReason(resp.Reason) {
		_ = b.revokeDelegation(context.Background(), tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
		return TaskHandle{}, fmt.Errorf("ingest: duplicate nib task %s snapshot not found", taskID)
	}
	tentative.taskID = taskID
	tentative.generation = generation
	b.storeRecord(tentative)
	if afterAccepted != nil {
		if err := afterAccepted(taskID, generation, tentative); err != nil {
			return TaskHandle{}, err
		}
	}
	return TaskHandle{TaskID: taskID, Generation: generation, Status: status}, nil
}

func isDuplicateReason(reason string) bool {
	return strings.Contains(strings.ToLower(reason), "duplicate")
}

func canonicalMatchesTentative(canonical canonicalIngestTask, tentative *taskRecord) bool {
	if tentative == nil {
		return false
	}
	if canonical.ownerUserID != tentative.ownerUserID {
		return false
	}
	return reflect.DeepEqual(canonical.spec, tentative.spec)
}

func conflictError(taskID string) error {
	return fmt.Errorf("%w: %w: nib task %s already exists for a different principal or ingest inputs",
		ErrIngestIdempotencyConflict, domain.ErrConflictingID, taskID)
}

func (b *dispatcherBase) adoptCanonical(ctx context.Context, canonical canonicalIngestTask, tentative *taskRecord) *taskRecord {
	expiresAt := b.now().Add(IngestDelegationTTL)
	if tentative != nil && tentative.delegationID == canonical.delegationID && !tentative.expiresAt.IsZero() {
		expiresAt = tentative.expiresAt
	}
	expiresAt = b.delegationExpiry(ctx, canonical.ownerUserID, canonical.delegationID, expiresAt)
	rec := &taskRecord{
		taskID:       canonical.taskID,
		generation:   canonical.generation,
		owner:        canonical.owner,
		ownerUserID:  canonical.ownerUserID,
		delegationID: canonical.delegationID,
		token:        canonical.token,
		spec:         canonical.spec,
		status:       canonical.status,
		expiresAt:    expiresAt,
		terminal:     canonical.terminal,
	}
	if tentative != nil && tentative.delegationID != canonical.delegationID {
		b.revokeUnusedTentative(ctx, tentative, canonical.delegationID)
	}
	b.storeRecord(rec)
	return rec
}

func (b *dispatcherBase) delegationExpiry(
	ctx context.Context,
	ownerUserID, delegationID string,
	fallback time.Time,
) time.Time {
	if b == nil || b.opts.Delegations == nil || strings.TrimSpace(ownerUserID) == "" || strings.TrimSpace(delegationID) == "" {
		return fallback
	}
	lookupCtx := ctx
	if lookupCtx == nil || lookupCtx.Err() != nil {
		lookupCtx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(lookupCtx, 2*time.Second)
	defer cancel()
	credential, err := b.opts.Delegations.GetDelegation(lookupCtx, ownerUserID, delegationID)
	if err == nil && !credential.ExpiresAt.IsZero() {
		return credential.ExpiresAt
	}
	return fallback
}

func (b *dispatcherBase) revokeUnusedTentative(ctx context.Context, tentative *taskRecord, canonicalDelegationID string) {
	if tentative == nil || tentative.delegationID == "" || tentative.delegationID == canonicalDelegationID {
		return
	}
	_ = b.revokeDelegation(ctx, tentative.taskID, tentative.ownerUserID, tentative.delegationID, tentative.expiresAt)
}

func (b *dispatcherBase) fetchSnapshot(
	ctx context.Context,
	client remoteTaskClient,
	taskID string,
	generation uint64,
	attempts int,
) (*tasktypes.GetTaskResp, error) {
	if attempts < 1 {
		attempts = 1
	}
	lastErr := error(ErrIngestTaskNotFound)
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		resp, err := client.GetTask(ctx, taskID, generation)
		if err == nil && resp != nil && resp.Found {
			return resp, nil
		}
		if err == nil || isNibTaskNotFound(err) {
			lastErr = ErrIngestTaskNotFound
		} else {
			lastErr = err
		}
		if attempt == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(reconcileRetryDelay):
		}
	}
	return nil, lastErr
}

func classifySnapshot(taskID string, snapshot *tasktypes.GetTaskResp) (canonicalIngestTask, error) {
	if snapshot == nil || !snapshot.Found {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	taskID = strings.TrimSpace(taskID)
	spec := snapshot.Spec
	if strings.TrimSpace(spec.TaskID) == "" || spec.TaskID != taskID {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	if spec.Owner.Namespace != ingestOwnerNamespace || spec.Owner.Kind != ingestOwnerKind || spec.Executor != ExecutorName {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	if spec.Generation != ingestTaskGeneration || (snapshot.Generation != 0 && snapshot.Generation != spec.Generation) {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	if model.TaskID(spec.Owner, spec.Generation) != taskID {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	delegationID := strings.TrimSpace(spec.Owner.CorrelationID)
	if delegationID == "" {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	payload, err := DecodeIngestTaskPayload(spec.Payload)
	if err != nil {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	normalized, err := payload.Spec.Normalize()
	if err != nil {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	normalized.OwnerUserID = strings.TrimSpace(normalized.OwnerUserID)
	if normalized.OwnerUserID == "" || strings.TrimSpace(payload.DelegationToken) == "" {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	if ingestOwnerID(normalized.SpacePath, normalized.IdempotencyKey) != spec.Owner.ID {
		return canonicalIngestTask{}, ErrIngestTaskNotFound
	}
	status := snapshot.Status
	terminal := false
	if snapshot.Terminal != nil {
		terminal = true
		if snapshot.Terminal.Status != "" {
			status = snapshot.Terminal.Status
		}
	} else if status.IsTerminal() {
		terminal = true
	}
	return canonicalIngestTask{
		taskID:       taskID,
		generation:   spec.Generation,
		owner:        spec.Owner,
		ownerUserID:  normalized.OwnerUserID,
		delegationID: delegationID,
		token:        payload.DelegationToken,
		spec:         normalized,
		status:       status,
		terminal:     terminal,
		snapshot:     snapshot,
	}, nil
}

func (b *dispatcherBase) taskStatus(ctx context.Context, taskID string, canonical canonicalIngestTask) TaskStatus {
	status := TaskStatus{
		TaskID:          taskID,
		SpacePath:       canonical.spec.SpacePath,
		AuthorPrincipal: canonical.spec.AuthorPrincipal,
		Status:          canonical.status,
	}
	if canonical.snapshot != nil {
		if canonical.snapshot.Terminal != nil {
			status.ErrorSummary = canonical.snapshot.Terminal.ErrorMessage
			if status.ErrorSummary == "" {
				status.ErrorSummary = canonical.snapshot.Terminal.TerminationReason
			}
		}
		if status.ErrorSummary == "" {
			status.ErrorSummary = canonical.snapshot.Reason
		}
	}
	status.ErrorSummary = redactIngestText(status.ErrorSummary, canonical.token)
	if canonical.terminal {
		b.markRecordTerminal(taskID, canonical.status)
		expiresAt := b.delegationExpiry(ctx, canonical.ownerUserID, canonical.delegationID, b.now().Add(IngestDelegationTTL))
		b.scheduleRevocation(taskID, canonical.ownerUserID, canonical.delegationID, expiresAt)
	}
	status.OverlayID = b.resolveOverlayID(ctx, canonical.spec.SpacePath, canonical.spec.IdempotencyKey)
	return status
}

func (b *dispatcherBase) resolveOverlayID(ctx context.Context, spacePath, idempotencyKey string) string {
	if b.opts.OverlayIDResolver == nil || spacePath == "" || idempotencyKey == "" {
		return ""
	}
	overlayID, err := b.opts.OverlayIDResolver(ctx, spacePath, idempotencyKey)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(overlayID)
}

func (b *dispatcherBase) startWatcher(taskID string, generation uint64, rec *taskRecord) {
	if b == nil || rec == nil {
		return
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return
	}
	client := b.snapshotClientRef()
	if client == nil {
		return
	}
	b.mu.Lock()
	if _, exists := b.watchers[taskID]; exists {
		b.mu.Unlock()
		return
	}
	b.watchers[taskID] = struct{}{}
	b.mu.Unlock()
	now := b.now()
	expiresAt := rec.expiresAt
	if expiresAt.IsZero() {
		expiresAt = now.Add(IngestDelegationTTL)
	}
	timeout := expiresAt.Sub(now)
	if timeout < 0 {
		timeout = 0
	}
	if !b.startBackground(func() { b.watchTask(client, taskID, generation, rec, timeout) }) {
		b.mu.Lock()
		delete(b.watchers, taskID)
		b.mu.Unlock()
	}
}

func (b *dispatcherBase) watchTask(
	client remoteTaskClient,
	taskID string,
	generation uint64,
	rec *taskRecord,
	timeout time.Duration,
) {
	defer func() {
		b.mu.Lock()
		delete(b.watchers, taskID)
		b.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(b.ctx, timeout)
	defer cancel()
	waitCh := make(chan *tasktypes.GetTaskResp, 1)
	go func() {
		resp, err := client.WaitTask(ctx, taskID, generation)
		if err == nil && resp != nil {
			select {
			case waitCh <- resp:
			default:
			}
		}
	}()
	ticker := time.NewTicker(watchPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case resp := <-waitCh:
			if b.handleTerminalSnapshot(ctx, client, taskID, generation, resp, rec) {
				return
			}
		case <-ticker.C:
			resp, err := client.GetTask(ctx, taskID, generation)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			if b.handleTerminalSnapshot(ctx, client, taskID, generation, resp, rec) {
				return
			}
		}
	}
}

func (b *dispatcherBase) handleTerminalSnapshot(
	ctx context.Context,
	client remoteTaskClient,
	taskID string,
	generation uint64,
	resp *tasktypes.GetTaskResp,
	rec *taskRecord,
) bool {
	if resp == nil {
		return false
	}
	if !resp.Found {
		if resp.Terminal != nil && rec != nil {
			b.markRecordTerminal(taskID, resp.Terminal.Status)
			expiresAt := b.delegationExpiry(ctx, rec.ownerUserID, rec.delegationID, rec.expiresAt)
			b.scheduleRevocation(taskID, rec.ownerUserID, rec.delegationID, expiresAt)
			return true
		}
		return false
	}
	canonical, err := classifySnapshot(taskID, resp)
	if err != nil {
		return true
	}
	if !canonical.terminal {
		return false
	}
	_ = generation
	_ = client
	adopted := b.adoptCanonical(ctx, canonical, rec)
	b.scheduleRevocation(adopted.taskID, adopted.ownerUserID, adopted.delegationID, adopted.expiresAt)
	return true
}

func (b *dispatcherBase) notifyTerminal(receipt tasktypes.TerminalReceipt, owner model.OwnerRef) {
	if b == nil {
		return
	}
	taskID := strings.TrimSpace(receipt.TaskID)
	if taskID == "" {
		return
	}
	if rec, known, accepted := b.settleTerminalRecord(receipt, owner); accepted {
		b.scheduleRevocation(taskID, rec.ownerUserID, rec.delegationID, rec.expiresAt)
		return
	} else if known {
		return
	}
	if b.snapshotClientRef() == nil {
		return
	}
	generation := receipt.Generation
	if generation == 0 {
		generation = ingestTaskGeneration
	}
	now := b.now()
	timeout := terminalRecoveryTimeout
	if expiry := now.Add(IngestDelegationTTL); expiry.Before(now.Add(timeout)) {
		timeout = expiry.Sub(now)
	}
	if timeout < 0 {
		timeout = 0
	}
	b.startBackground(func() { b.recoverTerminalIdentity(receipt, owner, taskID, generation, timeout) })
}

func (b *dispatcherBase) recoverTerminalIdentity(
	receipt tasktypes.TerminalReceipt,
	owner model.OwnerRef,
	taskID string,
	generation uint64,
	timeout time.Duration,
) {
	client := b.snapshotClientRef()
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, timeout)
	defer cancel()
	for {
		resp, err := client.GetTask(ctx, taskID, generation)
		if err == nil && resp != nil && resp.Found {
			canonical, classifyErr := classifySnapshot(taskID, resp)
			if classifyErr != nil {
				return
			}
			if terminalReceiptMatchesSnapshot(receipt, owner, canonical) {
				rec := b.adoptCanonical(ctx, canonical, nil)
				b.scheduleRevocation(rec.taskID, rec.ownerUserID, rec.delegationID, rec.expiresAt)
				return
			}
			if snapshotClaimsDifferentIncarnation(owner, canonical) || canonical.terminal {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(reconcileRetryDelay):
		}
	}
}

// terminalReceiptMatchesSnapshot requires both a terminal canonical snapshot
// and proof that the receipt belongs to that same delegation incarnation. A
// running snapshot is never promoted to terminal.
func terminalReceiptMatchesSnapshot(
	receipt tasktypes.TerminalReceipt,
	owner model.OwnerRef,
	canonical canonicalIngestTask,
) bool {
	if !canonical.terminal {
		return false
	}
	if receipt.Generation != 0 && canonical.generation != 0 && receipt.Generation != canonical.generation {
		return false
	}
	if receipt.Status != "" && canonical.status != "" && receipt.Status != canonical.status {
		return false
	}
	if callbackCorrelation := strings.TrimSpace(owner.CorrelationID); callbackCorrelation != "" {
		if strings.TrimSpace(canonical.delegationID) != callbackCorrelation {
			return false
		}
		if canonicalCorrelation := strings.TrimSpace(canonical.owner.CorrelationID); canonicalCorrelation != "" &&
			canonicalCorrelation != callbackCorrelation {
			return false
		}
	}
	if owner != (model.OwnerRef{}) && !sameOwnerIdentity(owner, canonical.owner) {
		return false
	}
	return true
}

func snapshotClaimsDifferentIncarnation(owner model.OwnerRef, canonical canonicalIngestTask) bool {
	if callbackCorrelation := strings.TrimSpace(owner.CorrelationID); callbackCorrelation != "" {
		canonicalCorrelation := strings.TrimSpace(canonical.owner.CorrelationID)
		if canonicalCorrelation != "" && canonicalCorrelation != callbackCorrelation {
			return true
		}
		if canonicalDelegation := strings.TrimSpace(canonical.delegationID); canonicalDelegation != "" &&
			canonicalDelegation != callbackCorrelation {
			return true
		}
	}
	return owner != (model.OwnerRef{}) && !sameOwnerIdentity(owner, canonical.owner)
}

func (b *dispatcherBase) revokeDelegation(
	ctx context.Context,
	taskID string,
	ownerUserID string,
	delegationID string,
	expiresAt time.Time,
) error {
	if b == nil || b.opts.Delegations == nil {
		return errors.New("ingest: delegation store is not configured")
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	delegationID = strings.TrimSpace(delegationID)
	if ownerUserID == "" || delegationID == "" {
		return nil
	}
	now := b.now()
	if expiresAt.IsZero() {
		expiresAt = now.Add(IngestDelegationTTL)
	}
	b.mu.Lock()
	b.pruneLocked(now)
	state := b.revokers[delegationID]
	if state == nil {
		state = &revocationState{ownerUserID: ownerUserID, delegationID: delegationID, expiresAt: expiresAt}
		b.revokers[delegationID] = state
	}
	b.mu.Unlock()

	state.mu.Lock()
	if state.done {
		state.mu.Unlock()
		return nil
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if callCtx == nil || callCtx.Err() != nil {
		callCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	}
	_, err := b.opts.Delegations.RevokeDelegation(callCtx, ownerUserID, delegationID, b.now())
	if cancel != nil {
		cancel()
	}
	if err == nil || errors.Is(err, collab.ErrNotFound) {
		state.done = true
		state.mu.Unlock()
		return nil
	}
	state.attempts++
	state.mu.Unlock()
	b.scheduleRevocation(taskID, ownerUserID, delegationID, expiresAt)
	return fmt.Errorf("ingest: revoke delegation %s: %w", delegationID, err)
}

func (b *dispatcherBase) scheduleRevocation(taskID, ownerUserID, delegationID string, expiresAt time.Time) {
	if b == nil || b.opts.Delegations == nil {
		return
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	delegationID = strings.TrimSpace(delegationID)
	if ownerUserID == "" || delegationID == "" {
		return
	}
	now := b.now()
	if expiresAt.IsZero() {
		expiresAt = now.Add(IngestDelegationTTL)
	}
	b.mu.Lock()
	b.pruneLocked(now)
	state := b.revokers[delegationID]
	if state == nil {
		state = &revocationState{ownerUserID: ownerUserID, delegationID: delegationID, expiresAt: expiresAt}
		b.revokers[delegationID] = state
	}
	b.mu.Unlock()

	state.mu.Lock()
	if state.expiresAt.IsZero() || (!expiresAt.IsZero() && expiresAt.Before(state.expiresAt)) {
		state.expiresAt = expiresAt
	}
	if state.done || state.running {
		state.mu.Unlock()
		return
	}
	state.running = true
	state.ownerUserID = ownerUserID
	state.delegationID = delegationID
	state.mu.Unlock()
	if !b.startBackground(func() { b.runRevocationLoop(taskID, state) }) {
		state.mu.Lock()
		state.running = false
		state.mu.Unlock()
	}
}

func (b *dispatcherBase) runRevocationLoop(taskID string, state *revocationState) {
	defer func() {
		state.mu.Lock()
		state.running = false
		state.mu.Unlock()
	}()
	delay := revocationRetryInitial
	for {
		state.mu.Lock()
		if state.done {
			state.mu.Unlock()
			return
		}
		if b.ctx.Err() != nil {
			state.mu.Unlock()
			return
		}
		ownerUserID := state.ownerUserID
		delegationID := state.delegationID
		expiresAt := state.expiresAt
		attemptCtx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
		_, err := b.opts.Delegations.RevokeDelegation(attemptCtx, ownerUserID, delegationID, b.now())
		cancel()
		if err == nil || errors.Is(err, collab.ErrNotFound) {
			state.done = true
			state.mu.Unlock()
			return
		}
		state.attempts++
		state.mu.Unlock()
		if !expiresAt.IsZero() && !b.now().Before(expiresAt) {
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-b.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > revocationRetryMax {
			delay = revocationRetryMax
		}
	}
}

func (b *dispatcherBase) closeBase() {
	if b == nil {
		return
	}
	b.wgMu.Lock()
	b.closed = true
	b.cancel()
	b.wgMu.Unlock()
	b.wg.Wait()
	b.mu.Lock()
	clear(b.records)
	clear(b.revokers)
	clear(b.watchers)
	b.mu.Unlock()
}

func redactIngestText(text, token string) string {
	text = strings.TrimSpace(text)
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	return delegationTokenRE.ReplaceAllString(text, "[REDACTED]")
}

func redactNibError(err error, token string) error {
	if err == nil {
		return nil
	}
	var apiErr *nibclient.APIError
	if errors.As(err, &apiErr) {
		sanitized := *apiErr
		sanitized.Code = redactIngestText(sanitized.Code, token)
		sanitized.Message = redactIngestText(sanitized.Message, token)
		sanitized.UnknownTaskID = redactIngestText(sanitized.UnknownTaskID, token)
		if len(sanitized.CyclePath) > 0 {
			path := make([]string, len(sanitized.CyclePath))
			for index, entry := range sanitized.CyclePath {
				path[index] = redactIngestText(entry, token)
			}
			sanitized.CyclePath = path
		}
		return &sanitized
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.New(redactIngestText(err.Error(), token))
}

func isDefinitiveNibRejection(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *nibclient.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == http.StatusRequestTimeout || apiErr.StatusCode == http.StatusTooManyRequests {
		return false
	}
	return apiErr.StatusCode >= http.StatusBadRequest && apiErr.StatusCode < http.StatusInternalServerError
}

func isNibTaskNotFound(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *nibclient.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

func isNibConflict(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *nibclient.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

func (b *dispatcherBase) getStatusWithClient(ctx context.Context, client remoteTaskClient, taskID string) (TaskStatus, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return TaskStatus{}, fmt.Errorf("%w: task id must not be empty", domain.ErrInvalidInput)
	}
	snapshot, err := client.GetTask(ctx, taskID, 0)
	if err != nil {
		if isNibTaskNotFound(err) {
			return TaskStatus{}, ErrIngestTaskNotFound
		}
		return TaskStatus{}, fmt.Errorf("ingest: read nib task: %w", redactNibError(err, ""))
	}
	if snapshot == nil || !snapshot.Found {
		return TaskStatus{}, ErrIngestTaskNotFound
	}
	canonical, err := classifySnapshot(taskID, snapshot)
	if err != nil {
		return TaskStatus{}, ErrIngestTaskNotFound
	}
	return b.taskStatus(ctx, taskID, canonical), nil
}

func (b *dispatcherBase) cancelWithClient(
	ctx context.Context,
	client remoteTaskClient,
	taskID string,
	forwardAbort func(context.Context, string, *nibworker.ControlTaskReq),
) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("%w: task id must not be empty", domain.ErrInvalidInput)
	}
	snapshot, snapshotErr := client.GetTask(ctx, taskID, 0)
	if snapshotErr != nil {
		if isNibTaskNotFound(snapshotErr) {
			return ErrIngestTaskNotFound
		}
		return fmt.Errorf("ingest: read nib task before cancel: %w", redactNibError(snapshotErr, ""))
	}
	if snapshot == nil || !snapshot.Found {
		return ErrIngestTaskNotFound
	}
	canonical, err := classifySnapshot(taskID, snapshot)
	if err != nil {
		return ErrIngestTaskNotFound
	}
	if canonical.terminal {
		b.markRecordTerminal(taskID, canonical.status)
		expiresAt := b.delegationExpiry(ctx, canonical.ownerUserID, canonical.delegationID, b.now().Add(IngestDelegationTTL))
		b.scheduleRevocation(taskID, canonical.ownerUserID, canonical.delegationID, expiresAt)
		return nil
	}
	req := tasktypes.CancelTaskReq{
		TaskID:         taskID,
		Generation:     snapshot.Generation,
		ControlVersion: snapshot.ControlVersion + 1,
		Reason:         "erya ingest canceled",
	}
	if req.Generation == 0 {
		req.Generation = canonical.generation
	}
	resp, cancelErr := client.CancelTask(ctx, req)
	if cancelErr != nil {
		if isNibConflict(cancelErr) && b.terminalAfterRejectedCancel(ctx, client, taskID) {
			return nil
		}
		return fmt.Errorf("ingest: cancel nib task: %w", redactNibError(cancelErr, canonical.token))
	}
	if resp == nil {
		return errors.New("ingest: cancel nib task returned no response")
	}
	if !resp.Accepted {
		if b.terminalAfterRejectedCancel(ctx, client, taskID) {
			return nil
		}
		reason := redactIngestText(resp.Reason, canonical.token)
		if reason == "" {
			reason = "rejected"
		}
		return fmt.Errorf("ingest: nib rejected cancel: %s", reason)
	}
	if forwardAbort != nil {
		abortReq, appID := cancelAbortTarget(taskID, resp, snapshot)
		if abortReq != nil {
			forwardAbort(context.WithoutCancel(ctx), appID, abortReq)
		}
	}
	b.markRecordTerminal(taskID, model.TaskStatusCanceled)
	expiresAt := b.delegationExpiry(ctx, canonical.ownerUserID, canonical.delegationID, b.now().Add(IngestDelegationTTL))
	revokeErr := b.revokeDelegation(ctx, taskID, canonical.ownerUserID, canonical.delegationID, expiresAt)
	return revokeErr
}

func (b *dispatcherBase) terminalAfterRejectedCancel(ctx context.Context, client remoteTaskClient, taskID string) bool {
	snapshot, err := client.GetTask(ctx, taskID, 0)
	if err != nil || snapshot == nil || !snapshot.Found {
		return false
	}
	canonical, err := classifySnapshot(taskID, snapshot)
	if err != nil || !canonical.terminal {
		return false
	}
	b.markRecordTerminal(taskID, canonical.status)
	expiresAt := b.delegationExpiry(ctx, canonical.ownerUserID, canonical.delegationID, b.now().Add(IngestDelegationTTL))
	b.scheduleRevocation(taskID, canonical.ownerUserID, canonical.delegationID, expiresAt)
	return true
}

func cancelAbortTarget(
	taskID string,
	resp *tasktypes.CancelTaskResp,
	snapshot *tasktypes.GetTaskResp,
) (*nibworker.ControlTaskReq, string) {
	var snapReq *nibworker.ControlTaskReq
	var snapAppID string
	if snapshot != nil && strings.TrimSpace(snapshot.LeaseID) != "" && strings.TrimSpace(snapshot.AppID) != "" {
		snapReq = &nibworker.ControlTaskReq{
			TaskID:     taskID,
			Generation: snapshot.Generation,
			Attempt:    snapshot.Attempt,
			LeaseID:    strings.TrimSpace(snapshot.LeaseID),
			ProcessID:  strings.TrimSpace(snapshot.ProcessID),
		}
		snapAppID = strings.TrimSpace(snapshot.AppID)
	}
	if resp == nil || strings.TrimSpace(resp.CanceledLeaseID) == "" {
		return snapReq, snapAppID
	}
	req := &nibworker.ControlTaskReq{
		TaskID:     taskID,
		Generation: resp.CanceledGeneration,
		Attempt:    resp.CanceledAttempt,
		LeaseID:    strings.TrimSpace(resp.CanceledLeaseID),
		ProcessID:  strings.TrimSpace(resp.CanceledProcessID),
	}
	appID := strings.TrimSpace(resp.CanceledAppID)
	if snapReq != nil && snapReq.LeaseID == req.LeaseID {
		if req.ProcessID == "" {
			req.ProcessID = snapReq.ProcessID
		}
		if req.Generation == 0 {
			req.Generation = snapReq.Generation
		}
		if req.Attempt == 0 {
			req.Attempt = snapReq.Attempt
		}
		if appID == "" {
			appID = snapAppID
		}
	}
	return req, appID
}

// RemoteDispatcher submits ingest jobs to a shared nib HTTP endpoint.
type RemoteDispatcher struct {
	*dispatcherBase
	client remoteTaskClient
}

// NewRemoteDispatcher builds a dispatcher backed by a shared nib endpoint.
func NewRemoteDispatcher(endpoint, token string, opts DispatcherOptions) (*RemoteDispatcher, error) {
	if err := validateDispatcherOptions(opts); err != nil {
		return nil, err
	}
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return nil, fmt.Errorf("ingest: invalid nib endpoint %q", endpoint)
	}
	client := nibclient.New(endpoint, token)
	if opts.HTTPClient != nil {
		client.HTTPClient = opts.HTTPClient
	}
	return newRemoteDispatcherWithClient(client, opts), nil
}

func newRemoteDispatcherWithClient(client remoteTaskClient, opts DispatcherOptions) *RemoteDispatcher {
	base := newDispatcherBase(opts)
	base.setSnapshotClient(client)
	return &RemoteDispatcher{dispatcherBase: base, client: client}
}

// SubmitIngest issues a short-lived delegation and submits the task to nib.
func (d *RemoteDispatcher) SubmitIngest(ctx context.Context, spec IngestTaskSpec) (TaskHandle, error) {
	if d == nil || d.client == nil {
		return TaskHandle{}, errors.New("ingest: remote nib client is not configured")
	}
	return d.submitWithClient(ctx, spec, d.client, func(taskID string, generation uint64, rec *taskRecord) error {
		d.startWatcher(taskID, generation, rec)
		return nil
	})
}

// GetIngestStatus reads the remote task snapshot and revokes terminal delegations.
func (d *RemoteDispatcher) GetIngestStatus(ctx context.Context, taskID string) (TaskStatus, error) {
	if d == nil || d.client == nil {
		return TaskStatus{}, errors.New("ingest: remote nib client is not configured")
	}
	return d.getStatusWithClient(ctx, d.client, taskID)
}

// CancelIngest cancels the remote task and revokes its delegation immediately.
func (d *RemoteDispatcher) CancelIngest(ctx context.Context, taskID string) error {
	if d == nil || d.client == nil {
		return errors.New("ingest: remote nib client is not configured")
	}
	return d.cancelWithClient(ctx, d.client, taskID, nil)
}

// Close stops remote watchers and revocation retries.
func (d *RemoteDispatcher) Close() error {
	if d == nil {
		return nil
	}
	d.closeBase()
	return nil
}

// EmbeddedDispatcher runs a local nib TaskWorker and placement dispatcher inside
// erya's single DaprActorHost.
type EmbeddedDispatcher struct {
	*dispatcherBase

	registrar       actorhost.HostServiceRegistrar
	executorOptions []ExecutorOption
	workerProcessID string
	workerAppID     string
	workerCapacity  nibworker.Capacity

	providerMu sync.Mutex
	provider   func() daprclient.Client

	admissionMu     sync.Mutex
	admissionClosed bool

	startMu      sync.Mutex
	started      bool
	worker       *nibworker.TaskWorker
	nibDispatch  *nibserver.Dispatcher
	taskClient   remoteTaskClient
	runCancel    context.CancelFunc
	runDone      chan struct{}
	workerCancel context.CancelFunc
	workerDone   chan struct{}

	drainOnce sync.Once
	drainErr  error
	stopOnce  sync.Once
	stopErr   error
}

// NewEmbeddedDispatcher constructs the embedded dispatcher and its actorhost registrar.
func NewEmbeddedDispatcher(opts EmbeddedDispatcherOptions) (*EmbeddedDispatcher, error) {
	if err := validateDispatcherOptions(opts.DispatcherOptions); err != nil {
		return nil, err
	}
	d := &EmbeddedDispatcher{
		dispatcherBase:  newDispatcherBase(opts.DispatcherOptions),
		executorOptions: append([]ExecutorOption(nil), opts.ExecutorOptions...),
		workerProcessID: strings.TrimSpace(opts.WorkerProcessID),
		workerAppID:     strings.TrimSpace(opts.WorkerAppID),
		workerCapacity:  opts.WorkerCapacity,
	}
	baseRegistrar := actorhost.EmbeddedNibServiceRegistrar(actorhost.EmbeddedNibOptions{
		TerminalNotifier: d.notifyTerminal,
	})
	d.registrar = func(svc common.Service, provider func() daprclient.Client) (func(context.Context) error, error) {
		d.providerMu.Lock()
		d.provider = provider
		d.providerMu.Unlock()
		return baseRegistrar(svc, provider)
	}
	return d, nil
}

// HostServiceRegistrar mounts nib actors and captures the host Dapr client provider.
func (d *EmbeddedDispatcher) HostServiceRegistrar() actorhost.HostServiceRegistrar {
	if d == nil {
		return nil
	}
	return d.registrar
}

// BeforeStop drains the local dispatcher and worker before the actor host stops.
func (d *EmbeddedDispatcher) BeforeStop(ctx context.Context) error {
	return d.Stop(ctx)
}

func (d *EmbeddedDispatcher) daprProvider() func() daprclient.Client {
	d.providerMu.Lock()
	defer d.providerMu.Unlock()
	return d.provider
}

// StopAdmission stops new embedded placement while keeping the HTTP service and
// worker available to finish in-flight tasks.
func (d *EmbeddedDispatcher) StopAdmission() {
	if d == nil {
		return
	}
	d.admissionMu.Lock()
	d.admissionClosed = true
	runCancel := d.runCancel
	d.admissionMu.Unlock()
	if runCancel != nil {
		runCancel()
	}
}

func (d *EmbeddedDispatcher) admissionOpen() bool {
	if d == nil {
		return false
	}
	d.admissionMu.Lock()
	defer d.admissionMu.Unlock()
	return !d.admissionClosed
}

// Drain waits for active embedded tasks while the REST API and actor host stay live.
func (d *EmbeddedDispatcher) Drain(ctx context.Context) error {
	if d == nil || d.worker == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.drainOnce.Do(func() {
		d.drainErr = d.worker.BeginGracefulShutdown(ctx)
		if d.drainErr != nil {
			d.worker.Stop()
		}
	})
	return d.drainErr
}

// Start launches the local worker and placement loop after actorhost starts.
func (d *EmbeddedDispatcher) Start(ctx context.Context) error {
	if d == nil {
		return errors.New("ingest: embedded dispatcher is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.startMu.Lock()
	defer d.startMu.Unlock()
	if d.started {
		return nil
	}
	if !d.admissionOpen() {
		return errors.New("ingest: embedded dispatcher is shutting down")
	}
	provider := d.daprProvider()
	if provider == nil {
		return errors.New("ingest: embedded nib registrar did not capture a Dapr provider")
	}
	serverTasks := &nibserver.DaprTaskClient{ClientProvider: provider}
	workerRegistry := &nibworker.DaprRegistryClient{ClientProvider: provider}
	workerTasks := &nibworker.DaprTaskClient{ClientProvider: provider}
	dispatchRegistry := &nibserver.DaprRegistryClient{ClientProvider: provider}

	localWorker, workerCancel, workerDone, err := d.startLocalWorker(ctx, serverTasks, workerRegistry, workerTasks)
	if err != nil {
		return err
	}

	nibDispatch := &nibserver.Dispatcher{
		Tasks:    serverTasks,
		Registry: dispatchRegistry,
		Workers:  processLocalWorkerInvoker{worker: localWorker},
	}
	runCtx, runCancel := context.WithCancel(d.ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		nibDispatch.Run(runCtx)
	}()

	d.worker = localWorker
	d.nibDispatch = nibDispatch
	d.taskClient = newNibActorTaskClient(serverTasks, d.now)
	d.setSnapshotClient(d.taskClient)
	d.workerCancel = workerCancel
	d.workerDone = workerDone
	d.runCancel = runCancel
	d.runDone = runDone
	d.started = true
	return nil
}

func (d *EmbeddedDispatcher) startLocalWorker(
	ctx context.Context,
	serverTasks *nibserver.DaprTaskClient,
	workerRegistry *nibworker.DaprRegistryClient,
	workerTasks *nibworker.DaprTaskClient,
) (*nibworker.TaskWorker, context.CancelFunc, chan struct{}, error) {
	executors := executor.NewBuiltinExecutor()
	if err := executors.Register(ExecutorName, NewExecutor(d.executorOptions...)); err != nil {
		return nil, nil, nil, fmt.Errorf("ingest: register local executor: %w", err)
	}
	capacity := d.workerCapacity
	if capacity.MaxConcurrency <= 0 {
		capacity.MaxConcurrency = 1
	}
	if capacity.TotalMilliCPU <= 0 {
		capacity.TotalMilliCPU = 1000
	}
	if capacity.AllocatableMilliCPU <= 0 {
		capacity.AllocatableMilliCPU = capacity.TotalMilliCPU
	}
	if capacity.TotalMemoryBytes == 0 {
		capacity.TotalMemoryBytes = 512 << 20
	}
	if capacity.AllocatableMemoryBytes == 0 {
		capacity.AllocatableMemoryBytes = capacity.TotalMemoryBytes
	}
	localWorker, err := nibworker.NewTaskWorker(nibworker.Options{
		ProcessID: d.workerProcessID,
		AppID:     d.workerAppID,
		Executors: executors,
		Capacity:  capacity,
		Registry:  workerRegistry,
		Tasks:     workerTasks,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("ingest: create local nib worker: %w", err)
	}

	workerCtx, workerCancel := context.WithCancel(d.ctx)
	workerDone := make(chan struct{})
	workerStartErr := make(chan error, 1)
	go func() {
		defer close(workerDone)
		if err := localWorker.Start(workerCtx); err != nil {
			workerStartErr <- err
		}
	}()
	select {
	case <-localWorker.Ready():
	case err := <-workerStartErr:
		workerCancel()
		<-workerDone
		localWorker.Stop()
		return nil, nil, nil, fmt.Errorf("ingest: start local nib worker: %w", err)
	case <-ctx.Done():
		workerCancel()
		<-workerDone
		localWorker.Stop()
		return nil, nil, nil, ctx.Err()
	}
	return localWorker, workerCancel, workerDone, nil
}

// SubmitIngest submits directly to the embedded TaskActor and tracks placement.
func (d *EmbeddedDispatcher) SubmitIngest(ctx context.Context, spec IngestTaskSpec) (TaskHandle, error) {
	if d == nil || d.taskClient == nil || d.nibDispatch == nil {
		return TaskHandle{}, errors.New("ingest: embedded nib dispatcher is not started")
	}
	if !d.admissionOpen() {
		return TaskHandle{}, errors.New("ingest: embedded nib dispatcher is shutting down")
	}
	return d.submitWithClient(ctx, spec, d.taskClient, func(taskID string, generation uint64, rec *taskRecord) error {
		if err := d.nibDispatch.EnsureQueuedDurable(ctx, taskID, generation); err != nil {
			d.startWatcher(taskID, generation, rec)
			return fmt.Errorf("ingest: admit embedded nib task: %w", redactNibError(err, rec.token))
		}
		d.nibDispatch.Wake()
		return nil
	})
}

// GetIngestStatus reads the embedded TaskActor snapshot and revokes terminal delegations.
func (d *EmbeddedDispatcher) GetIngestStatus(ctx context.Context, taskID string) (TaskStatus, error) {
	if d == nil || d.taskClient == nil {
		return TaskStatus{}, errors.New("ingest: embedded nib dispatcher is not started")
	}
	return d.getStatusWithClient(ctx, d.taskClient, taskID)
}

// CancelIngest cancels the embedded task, aborts its fenced worker, and revokes
// its delegation immediately.
func (d *EmbeddedDispatcher) CancelIngest(ctx context.Context, taskID string) error {
	if d == nil || d.taskClient == nil {
		return errors.New("ingest: embedded nib dispatcher is not started")
	}
	err := d.cancelWithClient(ctx, d.taskClient, taskID, d.forwardLocalAbort)
	if d.nibDispatch != nil {
		d.nibDispatch.Wake()
	}
	return err
}

func (d *EmbeddedDispatcher) forwardLocalAbort(ctx context.Context, appID string, req *nibworker.ControlTaskReq) {
	if d == nil || req == nil || strings.TrimSpace(req.LeaseID) == "" {
		return
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if d.nibDispatch != nil && d.nibDispatch.Workers != nil {
		_, _ = d.nibDispatch.Workers.AbortTask(callCtx, appID, req)
		return
	}
	if d.worker != nil {
		_, _ = processLocalWorkerInvoker{worker: d.worker}.AbortTask(callCtx, appID, req)
	}
}

// Stop drains the placement loop and local worker before actorhost shutdown.
func (d *EmbeddedDispatcher) Stop(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.stopOnce.Do(func() {
		var errs []error
		d.StopAdmission()
		if d.runDone != nil {
			if err := waitDone(ctx, d.runDone); err != nil {
				errs = append(errs, fmt.Errorf("ingest: stop embedded dispatcher: %w", err))
			}
		}
		if d.worker != nil {
			if err := d.Drain(ctx); err != nil {
				errs = append(errs, fmt.Errorf("ingest: drain embedded worker: %w", err))
			}
			if d.workerCancel != nil {
				d.workerCancel()
			}
			if d.workerDone != nil {
				if err := waitDone(ctx, d.workerDone); err != nil {
					d.worker.Stop()
					errs = append(errs, fmt.Errorf("ingest: stop embedded worker: %w", err))
				}
			}
		}
		d.closeBase()
		d.stopErr = errors.Join(errs...)
	})
	return d.stopErr
}

// Close stops the embedded dispatcher with a bounded background context.
func (d *EmbeddedDispatcher) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return d.Stop(ctx)
}

func waitDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type nibActorTaskClient struct {
	client nibserver.TaskClient
	now    func() time.Time
}

func newNibActorTaskClient(client nibserver.TaskClient, now func() time.Time) *nibActorTaskClient {
	return &nibActorTaskClient{client: client, now: now}
}

func (c *nibActorTaskClient) SubmitTask(
	ctx context.Context,
	spec model.TaskSpec,
	opts nibclient.SubmitTaskOptions,
) (*tasktypes.SubmitTaskResp, error) {
	issuedAt := opts.IssuedAt
	if issuedAt.IsZero() {
		issuedAt = c.now().UTC()
	}
	deadline := opts.SubmitDeadline
	if deadline.IsZero() {
		deadline = issuedAt.Add(tasktypes.MaxSubmitLifetime)
	}
	return c.client.SubmitTask(ctx, &tasktypes.SubmitTaskReq{
		Spec:           spec,
		IssuedAt:       issuedAt,
		SubmitDeadline: deadline,
	})
}

func (c *nibActorTaskClient) GetTask(ctx context.Context, taskID string, generation uint64) (*tasktypes.GetTaskResp, error) {
	return c.client.GetTask(ctx, &tasktypes.GetTaskReq{TaskID: taskID, Generation: generation})
}

func (c *nibActorTaskClient) CancelTask(ctx context.Context, req tasktypes.CancelTaskReq) (*tasktypes.CancelTaskResp, error) {
	return c.client.CancelTask(ctx, &req)
}

func (c *nibActorTaskClient) WaitTask(ctx context.Context, taskID string, generation uint64) (*tasktypes.GetTaskResp, error) {
	ticker := time.NewTicker(watchPollInterval)
	defer ticker.Stop()
	for {
		resp, err := c.GetTask(ctx, taskID, generation)
		if err == nil && resp != nil && resp.Found && (resp.Terminal != nil || resp.Status.IsTerminal()) {
			return resp, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

type processLocalWorkerInvoker struct {
	worker *nibworker.TaskWorker
}

func (i processLocalWorkerInvoker) StartTask(ctx context.Context, _ string, req *nibworker.StartTaskReq) (*nibworker.StartTaskResp, error) {
	var resp nibworker.StartTaskResp
	if err := i.invoke(ctx, "/start_task", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i processLocalWorkerInvoker) PauseTask(ctx context.Context, _ string, req *nibworker.ControlTaskReq) (*nibworker.ControlTaskResp, error) {
	var resp nibworker.ControlTaskResp
	if err := i.invoke(ctx, "/pause_task", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i processLocalWorkerInvoker) AbortTask(ctx context.Context, _ string, req *nibworker.ControlTaskReq) (*nibworker.ControlTaskResp, error) {
	var resp nibworker.ControlTaskResp
	if err := i.invoke(ctx, "/abort_task", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i processLocalWorkerInvoker) EnqueueDecision(ctx context.Context, _ string, req *nibworker.EnqueueDecisionReq) (*nibworker.EnqueueDecisionResp, error) {
	var resp nibworker.EnqueueDecisionResp
	if err := i.invoke(ctx, "/enqueue_decision", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i processLocalWorkerInvoker) invoke(ctx context.Context, route string, req, resp any) error {
	if i.worker == nil {
		return errors.New("ingest: local worker is not configured")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("ingest: marshal local worker request: %w", err)
	}
	httpReq := httptest.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	httpReq.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	i.worker.Handler().ServeHTTP(recorder, httpReq)
	if recorder.Code < http.StatusOK || recorder.Code >= http.StatusMultipleChoices {
		return fmt.Errorf("ingest: local worker %s failed with status %d: %s", route, recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
	if resp != nil && recorder.Body.Len() > 0 {
		if err := json.NewDecoder(recorder.Body).Decode(resp); err != nil {
			return fmt.Errorf("ingest: decode local worker response: %w", err)
		}
	}
	return nil
}

var (
	_ IngestDispatcher         = (*RemoteDispatcher)(nil)
	_ IngestDispatcher         = (*EmbeddedDispatcher)(nil)
	_ gentask.TerminalNotifier = (*dispatcherBase)(nil).notifyTerminal
)
