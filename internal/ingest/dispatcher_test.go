package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dapr/go-sdk/actor"
	actorconfig "github.com/dapr/go-sdk/actor/config"
	daprclient "github.com/dapr/go-sdk/client"
	"github.com/dapr/go-sdk/service/common"
	"github.com/lonegunmanb/sofa/nib/actor/registry"
	"github.com/lonegunmanb/sofa/nib/actor/task"
	nibclient "github.com/lonegunmanb/sofa/nib/client"
	"github.com/lonegunmanb/sofa/nib/model"
	nibserver "github.com/lonegunmanb/sofa/nib/server"
	nibworker "github.com/lonegunmanb/sofa/nib/worker"
	nibexecutor "github.com/lonegunmanb/sofa/nib/worker/executor"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type fakeDelegationStore struct {
	mu              sync.Mutex
	next            int
	created         []collab.CreateDelegationRequest
	credentials     map[string]collab.DelegationCredential
	tokens          map[string]string
	revoked         map[string]int
	revokeAt        map[string]time.Time
	revokeFailures  map[string]int
	revokeAttempts  chan string
	revokedWaiters  map[string][]chan struct{}
	getLookupErrors map[string]error
	tokenOverride   string
}

func newFakeDelegationStore() *fakeDelegationStore {
	return &fakeDelegationStore{
		credentials:     make(map[string]collab.DelegationCredential),
		tokens:          make(map[string]string),
		revoked:         make(map[string]int),
		revokeAt:        make(map[string]time.Time),
		revokeFailures:  make(map[string]int),
		revokeAttempts:  make(chan string, 128),
		revokedWaiters:  make(map[string][]chan struct{}),
		getLookupErrors: make(map[string]error),
	}
}

func (s *fakeDelegationStore) CreateDelegation(_ context.Context, req collab.CreateDelegationRequest) (collab.IssuedDelegation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	id := fmt.Sprintf("dlg-test-%03d", s.next)
	token := fmt.Sprintf("erya_dlg_test_secret_token_%03d", s.next)
	if s.tokenOverride != "" {
		token = s.tokenOverride
		s.tokenOverride = ""
	}
	cred := collab.DelegationCredential{
		DelegationID: id,
		OwnerUserID:  req.OwnerUserID,
		AgentID:      req.AgentID,
		Scopes:       append([]collab.DelegationScope(nil), req.Scopes...),
		SpacePrefix:  req.SpacePrefix,
		CreatedAt:    req.Now,
		ExpiresAt:    req.ExpiresAt,
	}
	s.created = append(s.created, req)
	s.credentials[id] = cred
	s.tokens[token] = id
	return collab.IssuedDelegation{Credential: cred, Token: token}, nil
}

func (s *fakeDelegationStore) seedCredential(ownerUserID, delegationID string, expiresAt time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	token := "erya_dlg_seed_" + delegationID
	s.credentials[delegationID] = collab.DelegationCredential{
		DelegationID: delegationID,
		OwnerUserID:  ownerUserID,
		AgentID:      IngestAgentID,
		Scopes:       []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
		SpacePrefix:  "/research",
		ExpiresAt:    expiresAt,
	}
	s.tokens[token] = delegationID
	return token
}

func (s *fakeDelegationStore) VerifyDelegationToken(_ context.Context, token string, now time.Time) (collab.DelegationCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.tokens[token]
	if !ok {
		return collab.DelegationCredential{}, collab.ErrNotFound
	}
	cred, ok := s.credentials[id]
	if !ok || cred.RevokedAt != nil || (!cred.ExpiresAt.IsZero() && !now.Before(cred.ExpiresAt)) {
		return collab.DelegationCredential{}, collab.ErrNotFound
	}
	return cred, nil
}

func (s *fakeDelegationStore) tokenValid(token string, now time.Time) bool {
	_, err := s.VerifyDelegationToken(context.Background(), token, now)
	return err == nil
}

func (s *fakeDelegationStore) ListDelegations(context.Context, string) ([]collab.DelegationCredential, error) {
	return nil, nil
}

func (s *fakeDelegationStore) GetDelegation(_ context.Context, ownerUserID, delegationID string) (collab.DelegationCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.getLookupErrors[delegationID]; err != nil {
		return collab.DelegationCredential{}, err
	}
	cred, ok := s.credentials[delegationID]
	if !ok || cred.OwnerUserID != ownerUserID {
		return collab.DelegationCredential{}, collab.ErrNotFound
	}
	return cred, nil
}

func (s *fakeDelegationStore) RevokeDelegation(_ context.Context, ownerUserID, delegationID string, revokedAt time.Time) (collab.DelegationCredential, error) {
	s.mu.Lock()
	if s.revokeFailures[delegationID] > 0 {
		s.revokeFailures[delegationID]--
		s.mu.Unlock()
		select {
		case s.revokeAttempts <- delegationID:
		default:
		}
		return collab.DelegationCredential{}, errors.New("transient delegation store failure")
	}
	cred, ok := s.credentials[delegationID]
	if !ok || cred.OwnerUserID != ownerUserID {
		s.mu.Unlock()
		return collab.DelegationCredential{}, collab.ErrNotFound
	}
	s.revoked[delegationID]++
	s.revokeAt[delegationID] = revokedAt
	if cred.RevokedAt == nil {
		cred.RevokedAt = &revokedAt
		s.credentials[delegationID] = cred
	}
	waiters := s.revokedWaiters[delegationID]
	delete(s.revokedWaiters, delegationID)
	s.mu.Unlock()
	for _, waiter := range waiters {
		close(waiter)
	}
	select {
	case s.revokeAttempts <- delegationID:
	default:
	}
	return cred, nil
}

func (s *fakeDelegationStore) failNextRevokes(delegationID string, count int) {
	s.mu.Lock()
	s.revokeFailures[delegationID] = count
	s.mu.Unlock()
}

func (s *fakeDelegationStore) createdRequests() []collab.CreateDelegationRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]collab.CreateDelegationRequest(nil), s.created...)
}

func (s *fakeDelegationStore) waitRevoked(t *testing.T, delegationID string, timeout time.Duration) {
	t.Helper()
	s.mu.Lock()
	if s.revoked[delegationID] > 0 {
		s.mu.Unlock()
		return
	}
	waiter := make(chan struct{})
	s.revokedWaiters[delegationID] = append(s.revokedWaiters[delegationID], waiter)
	s.mu.Unlock()
	select {
	case <-waiter:
	case <-time.After(timeout):
		t.Fatalf("delegation %s was not revoked before timeout", delegationID)
	}
}

func (s *fakeDelegationStore) revocationCount(delegationID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked[delegationID]
}

type fakeLease struct {
	leaseID   string
	appID     string
	processID string
	attempt   uint64
}

type fakeTaskClient struct {
	mu                  sync.Mutex
	specs               map[string]model.TaskSpec
	statuses            map[string]model.TaskStatus
	terminals           map[string]*task.TerminalReceipt
	generations         map[string]uint64
	controlVersions     map[string]uint64
	leases              map[string]fakeLease
	terminalNotify      map[string]chan struct{}
	submitted           []model.TaskSpec
	cancels             []task.CancelTaskReq
	getCalls            int
	waitCalls           int
	waitStarted         chan string
	commitThenResetOnce bool
	getHook             func(context.Context, string, uint64) (*task.GetTaskResp, error)
	submitHook          func(context.Context, model.TaskSpec) (*task.SubmitTaskResp, error)
	cancelHook          func(context.Context, task.CancelTaskReq) (*task.CancelTaskResp, error)
	waitHook            func(context.Context, string, uint64) (*task.GetTaskResp, error)
}

func newFakeTaskClient() *fakeTaskClient {
	return &fakeTaskClient{
		specs:           make(map[string]model.TaskSpec),
		statuses:        make(map[string]model.TaskStatus),
		terminals:       make(map[string]*task.TerminalReceipt),
		generations:     make(map[string]uint64),
		controlVersions: make(map[string]uint64),
		leases:          make(map[string]fakeLease),
		terminalNotify:  make(map[string]chan struct{}),
		waitStarted:     make(chan string, 64),
	}
}

func (c *fakeTaskClient) SubmitTask(ctx context.Context, spec model.TaskSpec, _ nibclient.SubmitTaskOptions) (*task.SubmitTaskResp, error) {
	c.mu.Lock()
	c.submitted = append(c.submitted, spec)
	hook := c.submitHook
	c.mu.Unlock()
	if hook != nil {
		return hook(ctx, spec)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.submitLocked(spec)
}

func (c *fakeTaskClient) submitLocked(spec model.TaskSpec) (*task.SubmitTaskResp, error) {
	if existing, ok := c.specs[spec.TaskID]; ok {
		status := c.statuses[spec.TaskID]
		return &task.SubmitTaskResp{
			Accepted:   true,
			TaskID:     existing.TaskID,
			Generation: existing.Generation,
			Status:     status,
			Reason:     "idempotent duplicate submission",
		}, nil
	}
	c.specs[spec.TaskID] = spec
	c.statuses[spec.TaskID] = model.TaskStatusQueued
	c.generations[spec.TaskID] = spec.Generation
	c.controlVersions[spec.TaskID] = 1
	c.terminalNotify[spec.TaskID] = make(chan struct{})
	if c.commitThenResetOnce {
		c.commitThenResetOnce = false
		return nil, errors.New("simulated response reset after durable commit")
	}
	return &task.SubmitTaskResp{
		Accepted:   true,
		TaskID:     spec.TaskID,
		Generation: spec.Generation,
		Status:     model.TaskStatusQueued,
	}, nil
}

func (c *fakeTaskClient) GetTask(ctx context.Context, taskID string, generation uint64) (*task.GetTaskResp, error) {
	c.mu.Lock()
	c.getCalls++
	hook := c.getHook
	c.mu.Unlock()
	if hook != nil {
		return hook(ctx, taskID, generation)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked(taskID), nil
}

func (c *fakeTaskClient) snapshotLocked(taskID string) *task.GetTaskResp {
	spec, ok := c.specs[taskID]
	if !ok {
		return &task.GetTaskResp{Found: false}
	}
	resp := &task.GetTaskResp{
		Found:          true,
		Spec:           spec,
		Status:         c.statuses[taskID],
		Generation:     c.generations[taskID],
		ControlVersion: c.controlVersions[taskID],
	}
	if terminal := c.terminals[taskID]; terminal != nil {
		copyTerminal := *terminal
		resp.Terminal = &copyTerminal
	}
	if lease, ok := c.leases[taskID]; ok {
		resp.LeaseID = lease.leaseID
		resp.AppID = lease.appID
		resp.ProcessID = lease.processID
		resp.Attempt = lease.attempt
	}
	return resp
}

func (c *fakeTaskClient) CancelTask(ctx context.Context, req task.CancelTaskReq) (*task.CancelTaskResp, error) {
	c.mu.Lock()
	c.cancels = append(c.cancels, req)
	hook := c.cancelHook
	c.mu.Unlock()
	if hook != nil {
		return hook(ctx, req)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if terminal := c.terminals[req.TaskID]; terminal != nil {
		return &task.CancelTaskResp{Accepted: false, Reason: "task already terminal"}, nil
	}
	if _, ok := c.specs[req.TaskID]; !ok {
		return &task.CancelTaskResp{Accepted: false, Reason: "unknown task"}, nil
	}
	c.mu.Unlock()
	c.setTerminal(req.TaskID, model.TaskStatusCanceled, "canceled")
	c.mu.Lock()
	resp := &task.CancelTaskResp{Accepted: true}
	if lease, ok := c.leases[req.TaskID]; ok {
		resp.CanceledLeaseID = lease.leaseID
		resp.CanceledGeneration = c.generations[req.TaskID]
		resp.CanceledAttempt = lease.attempt
		resp.CanceledProcessID = lease.processID
		resp.CanceledAppID = lease.appID
	}
	return resp, nil
}

func (c *fakeTaskClient) WaitTask(ctx context.Context, taskID string, generation uint64) (*task.GetTaskResp, error) {
	c.mu.Lock()
	c.waitCalls++
	hook := c.waitHook
	notify := c.terminalNotify[taskID]
	c.mu.Unlock()
	select {
	case c.waitStarted <- taskID:
	default:
	}
	if hook != nil {
		return hook(ctx, taskID, generation)
	}
	if notify == nil {
		return nil, ErrIngestTaskNotFound
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-notify:
		return c.GetTask(ctx, taskID, generation)
	}
}

func (c *fakeTaskClient) setStatus(taskID string, status model.TaskStatus) {
	c.mu.Lock()
	c.statuses[taskID] = status
	c.mu.Unlock()
}

// sweepTask models nib retention dropping a completed task so a later submit
// for the same idempotency key is accepted as a fresh task incarnation.
func (c *fakeTaskClient) sweepTask(taskID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.specs, taskID)
	delete(c.statuses, taskID)
	delete(c.terminals, taskID)
	delete(c.generations, taskID)
	delete(c.controlVersions, taskID)
	delete(c.leases, taskID)
	delete(c.terminalNotify, taskID)
}

func (c *fakeTaskClient) setLease(taskID string, lease fakeLease) {
	c.mu.Lock()
	c.leases[taskID] = lease
	c.mu.Unlock()
}

func (c *fakeTaskClient) setTerminal(taskID string, status model.TaskStatus, terminationReason string) {
	c.setTerminalWithError(taskID, status, "", terminationReason)
}

func (c *fakeTaskClient) setTerminalWithError(taskID string, status model.TaskStatus, errorMessage, terminationReason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.specs[taskID]; !ok {
		return
	}
	c.statuses[taskID] = status
	c.terminals[taskID] = &task.TerminalReceipt{
		TaskID:            taskID,
		Generation:        c.generations[taskID],
		Status:            status,
		ErrorMessage:      errorMessage,
		TerminationReason: terminationReason,
	}
	if ch := c.terminalNotify[taskID]; ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}

func (c *fakeTaskClient) submittedSpecs() []model.TaskSpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.TaskSpec(nil), c.submitted...)
}

func (c *fakeTaskClient) cancelRequests() []task.CancelTaskReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]task.CancelTaskReq(nil), c.cancels...)
}

func (c *fakeTaskClient) callCounts() (gets, waits int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getCalls, c.waitCalls
}

type fakeNibActorService struct {
	common.Service
	mu            sync.Mutex
	factories     int
	subscriptions int
}

func (s *fakeNibActorService) RegisterActorImplFactoryContext(actor.FactoryContext, ...actorconfig.Option) {
	s.mu.Lock()
	s.factories++
	s.mu.Unlock()
}

func (s *fakeNibActorService) AddTopicEventHandler(*common.Subscription, common.TopicEventHandler) error {
	s.mu.Lock()
	s.subscriptions++
	s.mu.Unlock()
	return nil
}

func validRemoteSpec() IngestTaskSpec {
	return IngestTaskSpec{
		TaskID:    "task:ingest-1",
		SpacePath: "/research",
		Mode:      IngestModeSingleDoc,
		Sources:   []IngestSource{{SourceID: "src-1", Filename: "paper.pdf"}},
		AuthorPrincipal: protocol.CallerPrincipal{
			Kind:       protocol.PrincipalUser,
			IdentityID: "user:alice",
		},
		OwnerUserID:    "user:alice",
		IdempotencyKey: "ingest:ingest-1",
	}
}

const testServerURL = "http://127.0.0.1:43210"

func newRemoteTestDispatcher(
	t *testing.T,
	client *fakeTaskClient,
	store *fakeDelegationStore,
	now time.Time,
	mutate func(*DispatcherOptions),
) *RemoteDispatcher {
	t.Helper()
	opts := DispatcherOptions{
		Delegations: store,
		ServerURL:   testServerURL,
		Now:         func() time.Time { return now },
	}
	if mutate != nil {
		mutate(&opts)
	}
	dispatcher := newRemoteDispatcherWithClient(client, opts)
	t.Cleanup(func() { _ = dispatcher.Close() })
	return dispatcher
}

func newEmbeddedTestDispatcher(
	t *testing.T,
	client *fakeTaskClient,
	store *fakeDelegationStore,
	now time.Time,
) *EmbeddedDispatcher {
	t.Helper()
	dispatcher := &EmbeddedDispatcher{
		dispatcherBase: newDispatcherBase(DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}),
		taskClient:  client,
		nibDispatch: &nibserver.Dispatcher{Workers: &fakeNibWorkerInvoker{}},
	}
	dispatcher.setSnapshotClient(client)
	t.Cleanup(func() { _ = dispatcher.Close() })
	return dispatcher
}

func TestIngestDispatcher_RemoteSubmitAndTerminalRevoke(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, func(opts *DispatcherOptions) {
		opts.Harness = HarnessConfig{BinPath: "/opt/erya/harness", Model: "claude-test", PermissionMode: "safe"}
	})

	handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("SubmitIngest: %v", err)
	}
	if handle.TaskID == "" || handle.Status != model.TaskStatusQueued {
		t.Fatalf("handle = %+v, want queued task with id", handle)
	}
	created := store.createdRequests()
	if len(created) != 1 {
		t.Fatalf("created delegations = %d, want 1", len(created))
	}
	if created[0].AgentID != IngestAgentID || created[0].OwnerUserID != "user:alice" || created[0].SpacePrefix != "/research" {
		t.Fatalf("delegation request = %+v", created[0])
	}
	if created[0].ExpiresAt.Sub(created[0].Now) != 15*time.Minute {
		t.Fatalf("delegation ttl = %s, want 15m", created[0].ExpiresAt.Sub(created[0].Now))
	}
	if len(created[0].Scopes) != 2 || created[0].Scopes[0] != collab.DelegationScopeDraftRead || created[0].Scopes[1] != collab.DelegationScopeDraftWrite {
		t.Fatalf("delegation scopes = %v, want draft:read,draft:write", created[0].Scopes)
	}
	submitted := client.submittedSpecs()
	if len(submitted) != 1 {
		t.Fatalf("submitted tasks = %d, want 1", len(submitted))
	}
	if submitted[0].Owner.Namespace != "erya" || submitted[0].Owner.Kind != ingestOwnerKind || submitted[0].Executor != ExecutorName {
		t.Fatalf("submitted owner/executor = %+v/%q", submitted[0].Owner, submitted[0].Executor)
	}
	if submitted[0].Owner.CorrelationID != "dlg-test-001" {
		t.Fatalf("owner correlation id = %q, want first delegation", submitted[0].Owner.CorrelationID)
	}
	if submitted[0].TaskID != model.TaskID(submitted[0].Owner, submitted[0].Generation) {
		t.Fatalf("submitted task id = %q, want deterministic owner-derived id", submitted[0].TaskID)
	}
	payload, err := DecodeIngestTaskPayload(submitted[0].Payload)
	if err != nil {
		t.Fatalf("DecodeIngestTaskPayload: %v", err)
	}
	if payload.ServerURL != testServerURL || payload.DelegationToken != "erya_dlg_test_secret_token_001" {
		t.Fatalf("payload server/token = %q/%q", payload.ServerURL, payload.DelegationToken)
	}
	if payload.Harness.BinPath != "/opt/erya/harness" || payload.Harness.Model != "claude-test" {
		t.Fatalf("payload harness = %+v", payload.Harness)
	}
	select {
	case got := <-client.waitStarted:
		if got != handle.TaskID {
			t.Fatalf("WaitTask task id = %q, want %q", got, handle.TaskID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("remote WaitTask watcher did not start")
	}

	client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "")
	store.waitRevoked(t, "dlg-test-001", 3*time.Second)
	if store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("terminal watcher left worker token valid")
	}
	store.mu.Lock()
	revokedAt := store.revokeAt["dlg-test-001"]
	store.mu.Unlock()
	if !revokedAt.Equal(now) {
		t.Fatalf("revoked_at = %s, want %s", revokedAt, now)
	}
}

func TestIngestDispatcher_IdempotentDuplicateKeepsCanonicalCredential(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

	first, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("first SubmitIngest: %v", err)
	}
	client.setStatus(first.TaskID, model.TaskStatusRunning)

	second, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("running duplicate SubmitIngest: %v", err)
	}
	if second.TaskID != first.TaskID {
		t.Fatalf("duplicate handle = %q, want canonical %q", second.TaskID, first.TaskID)
	}
	if store.tokenValid("erya_dlg_test_secret_token_001", now) != true {
		t.Fatal("duplicate replay revoked canonical worker token")
	}
	if store.tokenValid("erya_dlg_test_secret_token_002", now) {
		t.Fatal("duplicate replay left unused tentative token valid")
	}
	submitted := client.submittedSpecs()
	if len(submitted) != 2 {
		t.Fatalf("submitted calls = %d, want 2", len(submitted))
	}
	firstPayload, err := DecodeIngestTaskPayload(submitted[0].Payload)
	if err != nil {
		t.Fatalf("decode first payload: %v", err)
	}
	secondPayload, err := DecodeIngestTaskPayload(submitted[1].Payload)
	if err != nil {
		t.Fatalf("decode second payload: %v", err)
	}
	if firstPayload.DelegationToken == secondPayload.DelegationToken {
		t.Fatal("duplicate replay did not mint a tentative token to revoke")
	}

	client.setTerminal(first.TaskID, model.TaskStatusSucceeded, "")
	store.waitRevoked(t, "dlg-test-001", 3*time.Second)
	if store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("canonical worker token stayed valid after terminal completion")
	}
	_, waits := client.callCounts()
	if waits == 0 {
		t.Fatal("terminal completion was not watched without status polling")
	}

	third, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("terminal duplicate SubmitIngest: %v", err)
	}
	if third.TaskID != first.TaskID || third.Status != model.TaskStatusSucceeded {
		t.Fatalf("terminal duplicate handle = %+v, want succeeded %q", third, first.TaskID)
	}
	if store.tokenValid("erya_dlg_test_secret_token_003", now) {
		t.Fatal("terminal duplicate left unused tentative token valid")
	}
	if client.getCalls < 2 {
		t.Fatalf("duplicate reconciliation GET calls = %d, want at least 2", client.getCalls)
	}
}

func TestIngestDispatcher_IdempotencyKeyIsSpaceScoped(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

	specA := validRemoteSpec()
	specA.SpacePath = "/a"
	specB := validRemoteSpec()
	specB.SpacePath = "/b"

	handleA, err := dispatcher.SubmitIngest(context.Background(), specA)
	if err != nil {
		t.Fatalf("submit /a: %v", err)
	}
	handleB, err := dispatcher.SubmitIngest(context.Background(), specB)
	if err != nil {
		t.Fatalf("submit /b: %v", err)
	}
	if handleA.TaskID == handleB.TaskID {
		t.Fatalf("same idempotency key across /a and /b collapsed to task id %q", handleA.TaskID)
	}
	submitted := client.submittedSpecs()
	if len(submitted) != 2 {
		t.Fatalf("submitted tasks = %d, want 2", len(submitted))
	}
	if submitted[0].Owner.ID == submitted[1].Owner.ID {
		t.Fatal("owner identity was not space scoped")
	}
	payloadA, err := DecodeIngestTaskPayload(submitted[0].Payload)
	if err != nil {
		t.Fatalf("decode payload /a: %v", err)
	}
	payloadB, err := DecodeIngestTaskPayload(submitted[1].Payload)
	if err != nil {
		t.Fatalf("decode payload /b: %v", err)
	}
	if payloadA.Spec.SpacePath != "/a" || payloadB.Spec.SpacePath != "/b" {
		t.Fatalf("payload space paths = %q/%q, want /a and /b", payloadA.Spec.SpacePath, payloadB.Spec.SpacePath)
	}
	created := store.createdRequests()
	if created[0].SpacePrefix != "/a" || created[1].SpacePrefix != "/b" {
		t.Fatalf("delegation scopes = %q/%q, want /a and /b", created[0].SpacePrefix, created[1].SpacePrefix)
	}
	statusA, err := dispatcher.GetIngestStatus(context.Background(), handleA.TaskID)
	if err != nil {
		t.Fatalf("status /a: %v", err)
	}
	statusB, err := dispatcher.GetIngestStatus(context.Background(), handleB.TaskID)
	if err != nil {
		t.Fatalf("status /b: %v", err)
	}
	if statusA.SpacePath != "/a" || statusB.SpacePath != "/b" {
		t.Fatalf("status space paths = %q/%q, want /a and /b", statusA.SpacePath, statusB.SpacePath)
	}

	replayA, err := dispatcher.SubmitIngest(context.Background(), specA)
	if err != nil {
		t.Fatalf("replay /a: %v", err)
	}
	if replayA.TaskID != handleA.TaskID {
		t.Fatalf("replay /a handle = %q, want original %q", replayA.TaskID, handleA.TaskID)
	}
}

func TestIngestDispatcher_EmbeddedWiringAndTerminalRevoke(t *testing.T) {
	store := newFakeDelegationStore()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	tokenSucceeded := store.seedCredential("user:alice", "dlg-succeeded", now.Add(IngestDelegationTTL))
	tokenFailed := store.seedCredential("user:bob", "dlg-failed", now.Add(IngestDelegationTTL))
	dispatcher, err := NewEmbeddedDispatcher(EmbeddedDispatcherOptions{
		DispatcherOptions: DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		},
	})
	if err != nil {
		t.Fatalf("NewEmbeddedDispatcher: %v", err)
	}
	if dispatcher.HostServiceRegistrar() == nil {
		t.Fatal("embedded dispatcher did not expose a host service registrar")
	}

	svc := &fakeNibActorService{}
	cleanup, err := dispatcher.HostServiceRegistrar()(svc, func() daprclient.Client { return nil })
	if err != nil {
		t.Fatalf("HostServiceRegistrar: %v", err)
	}
	if cleanup == nil {
		t.Fatal("HostServiceRegistrar returned a nil cleanup")
	}
	if dispatcher.daprProvider() == nil {
		t.Fatal("embedded registrar did not capture the Dapr client provider")
	}
	svc.mu.Lock()
	factories, subscriptions := svc.factories, svc.subscriptions
	svc.mu.Unlock()
	if factories != 3 || subscriptions != 2 {
		t.Fatalf("registered factories/subscriptions = %d/%d, want 3/2", factories, subscriptions)
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("registrar cleanup: %v", err)
	}

	dispatcher.storeRecord(&taskRecord{
		taskID:       "task-succeeded",
		ownerUserID:  "user:alice",
		delegationID: "dlg-succeeded",
		expiresAt:    now.Add(IngestDelegationTTL),
	})
	dispatcher.storeRecord(&taskRecord{
		taskID:       "task-failed",
		ownerUserID:  "user:bob",
		delegationID: "dlg-failed",
		expiresAt:    now.Add(IngestDelegationTTL),
	})
	dispatcher.notifyTerminal(task.TerminalReceipt{TaskID: "task-succeeded", Status: model.TaskStatusSucceeded}, model.OwnerRef{})
	dispatcher.notifyTerminal(task.TerminalReceipt{TaskID: "task-failed", Status: model.TaskStatusFailed}, model.OwnerRef{})
	store.waitRevoked(t, "dlg-succeeded", 3*time.Second)
	store.waitRevoked(t, "dlg-failed", 3*time.Second)
	if store.tokenValid(tokenSucceeded, now) || store.tokenValid(tokenFailed, now) {
		t.Fatal("terminal notifications left embedded delegation tokens valid")
	}
	if err := dispatcher.BeforeStop(context.Background()); err != nil {
		t.Fatalf("BeforeStop: %v", err)
	}
	if err := dispatcher.BeforeStop(context.Background()); err != nil {
		t.Fatalf("idempotent BeforeStop: %v", err)
	}
}

func TestIngestDispatcher_RemoteCancelAndNotFound(t *testing.T) {
	t.Run("cancel revokes immediately", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		client.setLease(handle.TaskID, fakeLease{leaseID: "lease-1", appID: "worker-a", processID: "proc-a", attempt: 1})
		before := client.cancelRequests()
		if err := dispatcher.CancelIngest(context.Background(), handle.TaskID); err != nil {
			t.Fatalf("CancelIngest: %v", err)
		}
		after := client.cancelRequests()
		if len(after) != len(before)+1 {
			t.Fatalf("CancelTask calls = %d, want %d", len(after), len(before)+1)
		}
		if after[len(after)-1].TaskID != handle.TaskID || after[len(after)-1].Generation != 1 || after[len(after)-1].ControlVersion != 2 {
			t.Fatalf("cancel request = %+v, want task %s generation 1 control_version 2", after[len(after)-1], handle.TaskID)
		}
		if store.tokenValid("erya_dlg_test_secret_token_001", now) {
			t.Fatal("cancel left delegation token valid")
		}
	})

	t.Run("rejected non-terminal cancel is an error and does not revoke", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		client.cancelHook = func(context.Context, task.CancelTaskReq) (*task.CancelTaskResp, error) {
			return &task.CancelTaskResp{Accepted: false, Reason: "stale control version"}, nil
		}
		if err := dispatcher.CancelIngest(context.Background(), handle.TaskID); err == nil {
			t.Fatal("rejected cancel unexpectedly succeeded")
		}
		if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
			t.Fatal("rejected cancel revoked worker token")
		}
	})

	t.Run("unknown task maps to ErrIngestTaskNotFound", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		if _, err := dispatcher.GetIngestStatus(context.Background(), "missing"); !errors.Is(err, ErrIngestTaskNotFound) {
			t.Fatalf("GetIngestStatus error = %v, want ErrIngestTaskNotFound", err)
		}
		if err := dispatcher.CancelIngest(context.Background(), "missing"); !errors.Is(err, ErrIngestTaskNotFound) {
			t.Fatalf("CancelIngest error = %v, want ErrIngestTaskNotFound", err)
		}
		if len(client.cancelRequests()) != 0 {
			t.Fatal("unknown task triggered upstream CancelTask")
		}
	})
}

func TestIngestDispatcher_FreshDispatcherRecoversTerminalIdentity(t *testing.T) {
	for _, mode := range []string{"remote", "embedded"} {
		t.Run(mode, func(t *testing.T) {
			store := newFakeDelegationStore()
			client := newFakeTaskClient()
			now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)

			var handle TaskHandle
			var notify func(task.TerminalReceipt, model.OwnerRef)
			switch mode {
			case "remote":
				first := newRemoteDispatcherWithClient(client, DispatcherOptions{
					Delegations: store,
					ServerURL:   testServerURL,
					Now:         func() time.Time { return now },
				})
				submitted, err := first.SubmitIngest(context.Background(), validRemoteSpec())
				if err != nil {
					t.Fatalf("SubmitIngest: %v", err)
				}
				handle = submitted
				if err := first.Close(); err != nil {
					t.Fatalf("Close first dispatcher: %v", err)
				}
				fresh := newRemoteDispatcherWithClient(client, DispatcherOptions{
					Delegations: store,
					ServerURL:   testServerURL,
					Now:         func() time.Time { return now },
				})
				t.Cleanup(func() { _ = fresh.Close() })
				notify = fresh.notifyTerminal
			case "embedded":
				first := newEmbeddedTestDispatcher(t, client, store, now)
				submitted, err := first.SubmitIngest(context.Background(), validRemoteSpec())
				if err != nil {
					t.Fatalf("SubmitIngest: %v", err)
				}
				handle = submitted
				if err := first.Close(); err != nil {
					t.Fatalf("Close first dispatcher: %v", err)
				}
				fresh := newEmbeddedTestDispatcher(t, client, store, now)
				notify = fresh.notifyTerminal
			}

			if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
				t.Fatal("original worker token was not valid before terminal completion")
			}
			client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "")
			notify(task.TerminalReceipt{
				TaskID:     handle.TaskID,
				Generation: 1,
				Status:     model.TaskStatusSucceeded,
			}, model.OwnerRef{})
			store.waitRevoked(t, "dlg-test-001", 3*time.Second)
			if store.tokenValid("erya_dlg_test_secret_token_001", now) {
				t.Fatal("fresh dispatcher failed to revoke original token from durable snapshot")
			}
			if len(client.cancelRequests()) != 0 {
				t.Fatal("fresh dispatcher terminal recovery invoked CancelTask")
			}
		})
	}
}

func TestIngestDispatcher_TerminalReplayCannotRevokeReplacement(t *testing.T) {
	const (
		firstDelegation  = "dlg-test-001"
		secondDelegation = "dlg-test-002"
		secondToken      = "erya_dlg_test_secret_token_002"
	)

	t.Run("warm_record", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		clock := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		now := func() time.Time { return clock }
		dispatcher := newRemoteDispatcherWithClient(client, DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         now,
		})
		t.Cleanup(func() { _ = dispatcher.Close() })

		first, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("first SubmitIngest: %v", err)
		}
		firstSpec := client.submittedSpecs()[0]
		firstOwner := firstSpec.Owner
		if firstOwner.CorrelationID != firstDelegation {
			t.Fatalf("first owner correlation = %q, want %q", firstOwner.CorrelationID, firstDelegation)
		}
		firstReceipt := task.TerminalReceipt{
			TaskID:     first.TaskID,
			Generation: 1,
			Status:     model.TaskStatusSucceeded,
		}
		dispatcher.notifyTerminal(firstReceipt, firstOwner)
		store.waitRevoked(t, firstDelegation, 3*time.Second)

		// Model nib retention sweeping the completed task and local retention
		// expiring the old record before the same key is submitted again.
		client.sweepTask(first.TaskID)
		clock = clock.Add(IngestDelegationTTL + time.Minute)
		replacement, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("replacement SubmitIngest: %v", err)
		}
		if replacement.TaskID != first.TaskID || replacement.Generation != first.Generation {
			t.Fatalf("replacement handle = %+v, want reused task %s generation %d", replacement, first.TaskID, first.Generation)
		}
		replacementOwner := client.submittedSpecs()[1].Owner
		if replacementOwner.CorrelationID != secondDelegation || replacementOwner.CorrelationID == firstOwner.CorrelationID {
			t.Fatalf("replacement owner correlation = %q, want fresh %q", replacementOwner.CorrelationID, secondDelegation)
		}
		client.setStatus(replacement.TaskID, model.TaskStatusRunning)
		if !store.tokenValid(secondToken, clock) {
			t.Fatal("replacement credential was not valid before replay")
		}

		// Replay the first receipt with its original OwnerRef against the warm
		// replacement record.
		dispatcher.notifyTerminal(firstReceipt, firstOwner)
		if !store.tokenValid(secondToken, clock) {
			t.Fatal("replayed old receipt revoked the replacement credential")
		}
		if got := store.revocationCount(secondDelegation); got != 0 {
			t.Fatalf("replayed old receipt revoked replacement %d time(s), want 0", got)
		}
		rec := dispatcher.record(replacement.TaskID)
		if rec == nil || rec.terminal || rec.delegationID != secondDelegation {
			t.Fatalf("replayed old receipt mutated replacement record: %+v", rec)
		}

		replacementReceipt := task.TerminalReceipt{
			TaskID:     replacement.TaskID,
			Generation: replacement.Generation,
			Status:     model.TaskStatusSucceeded,
		}
		dispatcher.notifyTerminal(replacementReceipt, replacementOwner)
		store.waitRevoked(t, secondDelegation, 3*time.Second)
		dispatcher.notifyTerminal(replacementReceipt, replacementOwner)
		time.Sleep(20 * time.Millisecond)
		if got := store.revocationCount(secondDelegation); got != 1 {
			t.Fatalf("replacement credential revoked %d time(s), want exactly 1", got)
		}
		if store.tokenValid(secondToken, clock) {
			t.Fatal("replacement credential remained valid after its own terminal receipt")
		}
	})

	t.Run("cold_snapshot", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		clock := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		now := func() time.Time { return clock }
		seed := newRemoteDispatcherWithClient(client, DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         now,
		})
		first, err := seed.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("first SubmitIngest: %v", err)
		}
		firstOwner := client.submittedSpecs()[0].Owner
		if err := seed.Close(); err != nil {
			t.Fatalf("close seed dispatcher: %v", err)
		}
		firstReceipt := task.TerminalReceipt{
			TaskID:     first.TaskID,
			Generation: 1,
			Status:     model.TaskStatusSucceeded,
		}
		client.sweepTask(first.TaskID)
		clock = clock.Add(IngestDelegationTTL + time.Minute)

		submitter := newRemoteDispatcherWithClient(client, DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         now,
		})
		replacement, err := submitter.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("replacement SubmitIngest: %v", err)
		}
		replacementOwner := client.submittedSpecs()[1].Owner
		if replacementOwner.CorrelationID != secondDelegation {
			t.Fatalf("replacement owner correlation = %q, want %q", replacementOwner.CorrelationID, secondDelegation)
		}
		if err := submitter.Close(); err != nil {
			t.Fatalf("close submitter dispatcher: %v", err)
		}
		client.setStatus(replacement.TaskID, model.TaskStatusRunning)

		cold := newRemoteDispatcherWithClient(client, DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         now,
		})
		t.Cleanup(func() { _ = cold.Close() })
		if cold.record(replacement.TaskID) != nil {
			t.Fatal("cold dispatcher unexpectedly had a warm replacement record")
		}

		cold.notifyTerminal(firstReceipt, firstOwner)
		cold.wg.Wait()
		if !store.tokenValid(secondToken, clock) {
			t.Fatal("cold recovery promoted a running replacement snapshot and revoked its credential")
		}
		if got := store.revocationCount(secondDelegation); got != 0 {
			t.Fatalf("cold replay revoked replacement %d time(s), want 0", got)
		}
		if cold.record(replacement.TaskID) != nil {
			t.Fatal("cold replay adopted the running replacement task as terminal")
		}

		client.setTerminal(replacement.TaskID, model.TaskStatusSucceeded, "")
		replacementReceipt := task.TerminalReceipt{
			TaskID:     replacement.TaskID,
			Generation: replacement.Generation,
			Status:     model.TaskStatusSucceeded,
		}
		cold.notifyTerminal(replacementReceipt, replacementOwner)
		store.waitRevoked(t, secondDelegation, 3*time.Second)
		cold.wg.Wait()
		cold.notifyTerminal(replacementReceipt, replacementOwner)
		time.Sleep(20 * time.Millisecond)
		if got := store.revocationCount(secondDelegation); got != 1 {
			t.Fatalf("cold replacement credential revoked %d time(s), want exactly 1", got)
		}
		if store.tokenValid(secondToken, clock) {
			t.Fatal("cold dispatcher left replacement credential valid after its own terminal receipt")
		}
	})
}

func TestIngestDispatcher_TerminalRevokeRetriesTransientStoreFailure(t *testing.T) {
	for _, mode := range []string{"remote", "embedded"} {
		t.Run(mode, func(t *testing.T) {
			store := newFakeDelegationStore()
			client := newFakeTaskClient()
			now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
			var dispatcher IngestDispatcher
			if mode == "remote" {
				dispatcher = newRemoteTestDispatcher(t, client, store, now, nil)
			} else {
				dispatcher = newEmbeddedTestDispatcher(t, client, store, now)
			}
			handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
			if err != nil {
				t.Fatalf("SubmitIngest: %v", err)
			}
			store.failNextRevokes("dlg-test-001", 1)
			client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "")
			if embedded, ok := dispatcher.(*EmbeddedDispatcher); ok {
				embedded.notifyTerminal(task.TerminalReceipt{
					TaskID:     handle.TaskID,
					Generation: 1,
					Status:     model.TaskStatusSucceeded,
				}, model.OwnerRef{})
			}

			select {
			case got := <-store.revokeAttempts:
				if got != "dlg-test-001" {
					t.Fatalf("first revoke attempt = %q, want dlg-test-001", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("first terminal revoke attempt did not happen")
			}
			store.waitRevoked(t, "dlg-test-001", 3*time.Second)
			if store.tokenValid("erya_dlg_test_secret_token_001", now) {
				t.Fatal("transient terminal revoke error permanently dropped revocation")
			}
		})
	}
}

func TestIngestDispatcher_AmbiguousSubmitPreservesCommittedCanonicalTask(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	client.commitThenResetOnce = true
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

	_, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err == nil {
		t.Fatal("ambiguous transport failure unexpectedly returned success")
	}
	if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("ambiguous submit revoked the credential of a task nib committed")
	}

	handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("retry SubmitIngest: %v", err)
	}
	if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("duplicate retry revoked canonical worker token")
	}
	if store.tokenValid("erya_dlg_test_secret_token_002", now) {
		t.Fatal("duplicate retry left unused tentative token valid")
	}
	client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "")
	store.waitRevoked(t, "dlg-test-001", 3*time.Second)
}

func TestIngestDispatcher_IdempotencyConflictRejectsDifferentAuthor(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

	aliceSpec := validRemoteSpec()
	aliceHandle, err := dispatcher.SubmitIngest(context.Background(), aliceSpec)
	if err != nil {
		t.Fatalf("alice SubmitIngest: %v", err)
	}
	bobSpec := validRemoteSpec()
	bobSpec.OwnerUserID = "user:bob"
	bobSpec.AuthorPrincipal.IdentityID = "user:bob"
	bobHandle, err := dispatcher.SubmitIngest(context.Background(), bobSpec)
	if err == nil {
		t.Fatalf("bob idempotency collision succeeded with handle %+v", bobHandle)
	}
	if !errors.Is(err, ErrIngestIdempotencyConflict) || !errors.Is(err, domain.ErrConflictingID) {
		t.Fatalf("bob collision error = %v, want idempotency conflict/conflicting id", err)
	}
	if bobHandle.TaskID != "" {
		t.Fatalf("bob collision returned handle %+v, want none", bobHandle)
	}
	if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("bob collision mutated/revoked Alice's canonical credential")
	}
	if store.tokenValid("erya_dlg_test_secret_token_002", now) {
		t.Fatal("bob collision left unused tentative credential valid")
	}
	aliceReplay, err := dispatcher.SubmitIngest(context.Background(), aliceSpec)
	if err != nil {
		t.Fatalf("alice replay: %v", err)
	}
	if aliceReplay.TaskID != aliceHandle.TaskID {
		t.Fatalf("alice replay handle = %q, want %q", aliceReplay.TaskID, aliceHandle.TaskID)
	}
	if !store.tokenValid("erya_dlg_test_secret_token_003", now) {
		t.Log("alice replay may preserve canonical token")
	}
	if store.tokenValid("erya_dlg_test_secret_token_003", now) {
		t.Fatal("alice replay left unused tentative token valid")
	}
}

func TestIngestDispatcher_APIClientErrorRedactedAtIngestBoundary(t *testing.T) {
	raw := "upstream failure token erya_dlg_real_secret_value"
	err := fmt.Errorf("ingest: read nib task: %w", redactNibError(&nibclient.APIError{
		StatusCode: http.StatusBadGateway,
		Code:       "TASK_SERVICE_ERROR",
		Message:    raw,
	}, ""))
	if strings.Contains(err.Error(), "erya_dlg_") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("redacted error leaked credential: %q", err.Error())
	}
	var apiErr *nibclient.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway || apiErr.Code != "TASK_SERVICE_ERROR" {
		t.Fatalf("redacted APIError = %#v, want preserved status/code", apiErr)
	}
}

type fakeNibAbortCall struct {
	appID string
	req   nibworker.ControlTaskReq
}

type fakeNibWorkerInvoker struct {
	mu          sync.Mutex
	starts      []nibworker.StartTaskReq
	aborts      []fakeNibAbortCall
	startHook   func(context.Context, string, *nibworker.StartTaskReq) (*nibworker.StartTaskResp, error)
	abortHook   func(context.Context, string, *nibworker.ControlTaskReq) (*nibworker.ControlTaskResp, error)
	startNotify chan string
}

func (w *fakeNibWorkerInvoker) StartTask(
	ctx context.Context,
	appID string,
	req *nibworker.StartTaskReq,
) (*nibworker.StartTaskResp, error) {
	w.mu.Lock()
	w.starts = append(w.starts, *req)
	hook := w.startHook
	notify := w.startNotify
	w.mu.Unlock()
	if notify != nil {
		select {
		case notify <- req.TaskID:
		default:
		}
	}
	if hook != nil {
		return hook(ctx, appID, req)
	}
	return &nibworker.StartTaskResp{Accepted: true, ProcessID: req.ProcessID}, nil
}

func (w *fakeNibWorkerInvoker) PauseTask(
	_ context.Context,
	appID string,
	req *nibworker.ControlTaskReq,
) (*nibworker.ControlTaskResp, error) {
	return &nibworker.ControlTaskResp{Accepted: true, ProcessID: req.ProcessID}, nil
}

func (w *fakeNibWorkerInvoker) AbortTask(
	ctx context.Context,
	appID string,
	req *nibworker.ControlTaskReq,
) (*nibworker.ControlTaskResp, error) {
	w.mu.Lock()
	w.aborts = append(w.aborts, fakeNibAbortCall{appID: appID, req: *req})
	hook := w.abortHook
	w.mu.Unlock()
	if hook != nil {
		return hook(ctx, appID, req)
	}
	return &nibworker.ControlTaskResp{Accepted: true, ProcessID: req.ProcessID}, nil
}

func (w *fakeNibWorkerInvoker) EnqueueDecision(
	_ context.Context,
	_ string,
	_ *nibworker.EnqueueDecisionReq,
) (*nibworker.EnqueueDecisionResp, error) {
	return &nibworker.EnqueueDecisionResp{Accepted: true}, nil
}

func (w *fakeNibWorkerInvoker) abortsSnapshot() []fakeNibAbortCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]fakeNibAbortCall(nil), w.aborts...)
}

func (w *fakeNibWorkerInvoker) startsSnapshot() []nibworker.StartTaskReq {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]nibworker.StartTaskReq(nil), w.starts...)
}

type fakeNibTaskStore struct {
	mu          sync.Mutex
	specs       map[string]model.TaskSpec
	statuses    map[string]model.TaskStatus
	generations map[string]uint64
	attempts    map[string]uint64
	leases      map[string]fakeLease
	pendingKeys map[string]string
	terminals   map[string]*task.TerminalReceipt
	binds       []task.BindLeaseReq
	recorded    []task.RecordPendingClaimReq
}

func newFakeNibTaskStore() *fakeNibTaskStore {
	return &fakeNibTaskStore{
		specs:       make(map[string]model.TaskSpec),
		statuses:    make(map[string]model.TaskStatus),
		generations: make(map[string]uint64),
		attempts:    make(map[string]uint64),
		leases:      make(map[string]fakeLease),
		pendingKeys: make(map[string]string),
		terminals:   make(map[string]*task.TerminalReceipt),
	}
}

func (s *fakeNibTaskStore) SubmitTask(
	_ context.Context,
	req *task.SubmitTaskReq,
) (*task.SubmitTaskResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.specs[req.Spec.TaskID]; ok {
		return &task.SubmitTaskResp{
			Accepted:   true,
			TaskID:     existing.TaskID,
			Generation: existing.Generation,
			Status:     s.statuses[req.Spec.TaskID],
			Reason:     "idempotent duplicate submission",
		}, nil
	}
	generation := req.Spec.Generation
	if generation == 0 {
		generation = 1
	}
	s.specs[req.Spec.TaskID] = req.Spec
	s.statuses[req.Spec.TaskID] = model.TaskStatusQueued
	s.generations[req.Spec.TaskID] = generation
	return &task.SubmitTaskResp{
		Accepted:   true,
		TaskID:     req.Spec.TaskID,
		Generation: generation,
		Status:     model.TaskStatusQueued,
	}, nil
}

func (s *fakeNibTaskStore) GetTask(_ context.Context, req *task.GetTaskReq) (*task.GetTaskResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[req.TaskID]
	if !ok {
		return &task.GetTaskResp{Found: false}, nil
	}
	resp := &task.GetTaskResp{
		Found:           true,
		Spec:            spec,
		Status:          s.statuses[req.TaskID],
		Generation:      s.generations[req.TaskID],
		Attempt:         s.attempts[req.TaskID],
		PendingClaimKey: s.pendingKeys[req.TaskID],
		ControlVersion:  1,
	}
	if lease, ok := s.leases[req.TaskID]; ok {
		resp.LeaseID = lease.leaseID
		resp.AppID = lease.appID
		resp.ProcessID = lease.processID
		resp.Attempt = lease.attempt
	}
	if terminal := s.terminals[req.TaskID]; terminal != nil {
		copyTerminal := *terminal
		resp.Terminal = &copyTerminal
	}
	return resp, nil
}

func (s *fakeNibTaskStore) PauseTask(context.Context, *task.PauseTaskReq) (*task.PauseTaskResp, error) {
	return &task.PauseTaskResp{}, nil
}

func (s *fakeNibTaskStore) ResumeTask(context.Context, *task.ResumeTaskReq) (*task.ResumeTaskResp, error) {
	return &task.ResumeTaskResp{}, nil
}

func (s *fakeNibTaskStore) CancelTask(
	_ context.Context,
	req *task.CancelTaskReq,
) (*task.CancelTaskResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.specs[req.TaskID]; !ok {
		return &task.CancelTaskResp{Accepted: false, Reason: "unknown task"}, nil
	}
	s.statuses[req.TaskID] = model.TaskStatusCanceled
	s.terminals[req.TaskID] = &task.TerminalReceipt{
		TaskID:     req.TaskID,
		Generation: s.generations[req.TaskID],
		Status:     model.TaskStatusCanceled,
	}
	return &task.CancelTaskResp{Accepted: true, Status: model.TaskStatusCanceled}, nil
}

func (s *fakeNibTaskStore) AckTaskTerminal(
	context.Context,
	*task.AckTaskTerminalReq,
) (*task.AckTaskTerminalResp, error) {
	return &task.AckTaskTerminalResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) SubmitDecision(
	context.Context,
	*task.SubmitDecisionReq,
) (*task.SubmitDecisionResp, error) {
	return &task.SubmitDecisionResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) WaitHuman(context.Context, *task.WaitHumanReq) (*task.WaitHumanResp, error) {
	return &task.WaitHumanResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) BindLease(_ context.Context, req *task.BindLeaseReq) (*task.BindLeaseResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.binds = append(s.binds, *req)
	attempt := req.Attempt
	if attempt == 0 {
		attempt = 1
	}
	s.attempts[req.TaskID] = attempt
	s.leases[req.TaskID] = fakeLease{
		leaseID:   req.LeaseID,
		appID:     req.AppID,
		processID: req.ProcessID,
		attempt:   attempt,
	}
	s.statuses[req.TaskID] = model.TaskStatusLaunching
	return &task.BindLeaseResp{Accepted: true, Attempt: attempt}, nil
}

func (s *fakeNibTaskStore) StartExecution(
	_ context.Context,
	req *task.StartExecutionReq,
) (*task.StartExecutionResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses[req.TaskID] = model.TaskStatusRunning
	return &task.StartExecutionResp{Accepted: true, Status: model.TaskStatusRunning}, nil
}

func (s *fakeNibTaskStore) Checkpoint(
	context.Context,
	*task.CheckpointReq,
) (*task.CheckpointResp, error) {
	return &task.CheckpointResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) CompleteTask(
	_ context.Context,
	req *task.CompleteTaskReq,
) (*task.CompleteTaskResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Status != "" {
		s.statuses[req.TaskID] = req.Status
	} else {
		s.statuses[req.TaskID] = model.TaskStatusSucceeded
	}
	return &task.CompleteTaskResp{Accepted: true, Terminal: true}, nil
}

func (s *fakeNibTaskStore) WaitForHuman(
	context.Context,
	*task.WaitForHumanReq,
) (*task.WaitForHumanResp, error) {
	return &task.WaitForHumanResp{Accepted: true, Status: model.TaskStatusWaitingHuman}, nil
}

func (s *fakeNibTaskStore) RecordPendingClaim(
	_ context.Context,
	req *task.RecordPendingClaimReq,
) (*task.RecordPendingClaimResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorded = append(s.recorded, *req)
	s.pendingKeys[req.TaskID] = req.LeaseKey
	return &task.RecordPendingClaimResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) ClearPendingClaim(
	_ context.Context,
	req *task.ClearPendingClaimReq,
) (*task.ClearPendingClaimResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pendingKeys, req.TaskID)
	return &task.ClearPendingClaimResp{Accepted: true}, nil
}

func (s *fakeNibTaskStore) WorkerDead(
	_ context.Context,
	taskID string,
	_ *task.WorkerDeadReq,
) (*task.WorkerDeadResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses[taskID] = model.TaskStatusQueued
	return &task.WorkerDeadResp{Accepted: true, Requeued: true}, nil
}

type fakeNibRegistry struct {
	mu           sync.Mutex
	available    bool
	claimErr     error
	claims       []registry.ClaimSlotReq
	releases     []registry.ReleaseSlotReq
	pendingQueue []registry.PendingClaim
	leases       []registry.SlotLease
	nextLease    int
}

func (r *fakeNibRegistry) RegisterProcess(
	context.Context,
	*registry.RegisterProcessReq,
) (*registry.RegisterProcessResp, error) {
	return &registry.RegisterProcessResp{
		Registered:          true,
		Status:              registry.StatusHealthy,
		HeartbeatIntervalMs: 1000,
	}, nil
}

func (r *fakeNibRegistry) Heartbeat(
	context.Context,
	*registry.HeartbeatReq,
) (*registry.HeartbeatResp, error) {
	return &registry.HeartbeatResp{Status: registry.StatusHealthy}, nil
}

func (r *fakeNibRegistry) ClaimSlot(
	_ context.Context,
	req *registry.ClaimSlotReq,
) (*registry.ClaimSlotResp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claims = append(r.claims, *req)
	if r.claimErr != nil {
		err := r.claimErr
		r.claimErr = nil
		return nil, err
	}
	if !r.available {
		r.pendingQueue = append(r.pendingQueue, registry.PendingClaim{
			LeaseKey:       req.LeaseKey,
			OwnerActorType: req.OwnerActorType,
			OwnerActorID:   req.OwnerActorID,
			OwnerNamespace: req.OwnerNamespace,
			OwnerKind:      req.OwnerKind,
			RunID:          req.RunID,
			NodeAddr:       req.NodeAddr,
			Executor:       req.Executor,
			TaskKind:       req.TaskKind,
			MilliCPU:       req.MilliCPU,
			MemoryBytes:    req.MemoryBytes,
		})
		return &registry.ClaimSlotResp{Pending: true, RetryAfter: time.Hour}, nil
	}
	r.nextLease++
	leaseID := fmt.Sprintf("lease-%d", r.nextLease)
	kept := r.pendingQueue[:0]
	for _, pending := range r.pendingQueue {
		if pending.LeaseKey != req.LeaseKey {
			kept = append(kept, pending)
		}
	}
	r.pendingQueue = kept
	r.leases = append(r.leases, registry.SlotLease{
		LeaseID:        leaseID,
		LeaseKey:       req.LeaseKey,
		ProcessID:      "proc-1",
		AppID:          "app-1",
		OwnerActorType: req.OwnerActorType,
		OwnerActorID:   req.OwnerActorID,
		OwnerNamespace: req.OwnerNamespace,
		OwnerKind:      req.OwnerKind,
		RunID:          req.RunID,
		NodeAddr:       req.NodeAddr,
	})
	return &registry.ClaimSlotResp{
		Granted:        true,
		LeaseID:        leaseID,
		LeaseKey:       req.LeaseKey,
		ProcessID:      "proc-1",
		AppID:          "app-1",
		OwnerNamespace: req.OwnerNamespace,
		OwnerKind:      req.OwnerKind,
		RunID:          req.RunID,
		NodeAddr:       req.NodeAddr,
	}, nil
}

func (r *fakeNibRegistry) ReleaseSlot(
	_ context.Context,
	req *registry.ReleaseSlotReq,
) (*registry.ReleaseSlotResp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releases = append(r.releases, *req)
	return &registry.ReleaseSlotResp{Released: true}, nil
}

func (r *fakeNibRegistry) ReportSuspect(
	_ context.Context,
	req *registry.ReportSuspectReq,
) (*registry.ReportSuspectResp, error) {
	return &registry.ReportSuspectResp{Status: registry.StatusSuspect}, nil
}

func (r *fakeNibRegistry) ListProcesses(
	_ context.Context,
	_ *registry.ListProcessesReq,
) (*registry.ListProcessesResp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	resp := &registry.ListProcessesResp{
		PendingQueue: append([]registry.PendingClaim(nil), r.pendingQueue...),
		Leases:       append([]registry.SlotLease(nil), r.leases...),
	}
	if r.available {
		resp.Processes = []registry.ProcessRecord{{
			ProcessID:              "proc-1",
			AppID:                  "app-1",
			MaxConcurrency:         1,
			TotalMilliCPU:          1000,
			AllocatableMilliCPU:    1000,
			TotalMemoryBytes:       1 << 30,
			AllocatableMemoryBytes: 1 << 30,
			SupportedExecutors:     []string{ExecutorName},
			Status:                 registry.StatusHealthy,
		}}
	}
	return resp, nil
}

func (r *fakeNibRegistry) UpdateTaints(
	_ context.Context,
	req *registry.UpdateTaintsReq,
) (*registry.UpdateTaintsResp, error) {
	return &registry.UpdateTaintsResp{ProcessID: req.ProcessID, Taints: req.Taints, Updated: true}, nil
}

func writeNibJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func taskIDFromNibPath(path, suffix string) string {
	trimmed := strings.TrimPrefix(path, "/api/v1/tasks/")
	trimmed = strings.TrimSuffix(trimmed, suffix)
	decoded, err := url.PathUnescape(trimmed)
	if err != nil {
		return trimmed
	}
	return decoded
}

func waitWatcherRemoved(t *testing.T, dispatcher *dispatcherBase, taskID string, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		dispatcher.mu.Lock()
		_, active := dispatcher.watchers[taskID]
		dispatcher.mu.Unlock()
		if !active {
			return
		}
		select {
		case <-timer.C:
			t.Fatalf("watcher for %s remained active after terminal revocation", taskID)
		case <-ticker.C:
		}
	}
}

func TestIngestDispatcher_EmbeddedEnsureQueuedDurableSurvivesRestart(t *testing.T) {
	store := newFakeDelegationStore()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	taskStore := newFakeNibTaskStore()
	registryStore := &fakeNibRegistry{}
	taskClient := newNibActorTaskClient(taskStore, func() time.Time { return now })
	firstDispatch := &nibserver.Dispatcher{Tasks: taskStore, Registry: registryStore}
	first := &EmbeddedDispatcher{
		dispatcherBase: newDispatcherBase(DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}),
		taskClient:  taskClient,
		nibDispatch: firstDispatch,
	}

	handle, err := first.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("SubmitIngest: %v", err)
	}
	if handle.TaskID == "" {
		t.Fatal("SubmitIngest returned empty handle")
	}
	registryStore.mu.Lock()
	pendingCount := len(registryStore.pendingQueue)
	claimCount := len(registryStore.claims)
	registryStore.mu.Unlock()
	if pendingCount == 0 || claimCount == 0 {
		t.Fatalf("durable admission pending=%d claims=%d, want pending registry discovery before ack", pendingCount, claimCount)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close first dispatcher: %v", err)
	}

	registryStore.mu.Lock()
	registryStore.available = true
	registryStore.mu.Unlock()
	workers := &fakeNibWorkerInvoker{}
	freshDispatch := &nibserver.Dispatcher{
		Tasks:    taskStore,
		Registry: registryStore,
		Workers:  workers,
		Interval: time.Millisecond,
	}
	freshDispatch.Rehydrate(context.Background())
	for attempt := 0; attempt < 3; attempt++ {
		if err := freshDispatch.Step(context.Background()); err != nil {
			t.Fatalf("fresh Step %d: %v", attempt+1, err)
		}
	}
	starts := workers.startsSnapshot()
	if len(starts) == 0 || starts[0].TaskID != handle.TaskID {
		t.Fatalf("fresh dispatcher did not place recovered task %s: starts=%+v", handle.TaskID, starts)
	}
}

func TestIngestDispatcher_EmbeddedEnsureQueuedDurableErrorPropagatesForRetry(t *testing.T) {
	store := newFakeDelegationStore()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	taskStore := newFakeNibTaskStore()
	registryStore := &fakeNibRegistry{claimErr: errors.New("registry unavailable")}
	taskClient := newNibActorTaskClient(taskStore, func() time.Time { return now })
	dispatcher := &EmbeddedDispatcher{
		dispatcherBase: newDispatcherBase(DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}),
		taskClient:  taskClient,
		nibDispatch: &nibserver.Dispatcher{Tasks: taskStore, Registry: registryStore},
	}
	t.Cleanup(func() { _ = dispatcher.Close() })

	if _, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec()); err == nil {
		t.Fatal("durable admission failure was acknowledged as success")
	}
	retry, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("retry SubmitIngest: %v", err)
	}
	if retry.TaskID == "" {
		t.Fatal("retry returned empty task handle")
	}
	if store.tokenValid("erya_dlg_test_secret_token_002", now) {
		t.Fatal("retry left unused tentative credential valid")
	}
}

func TestIngestDispatcher_EmbeddedCancelForwardsFencedAbort(t *testing.T) {
	t.Run("accepted cancel aborts assigned worker and revokes", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		workers := &fakeNibWorkerInvoker{}
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := &EmbeddedDispatcher{
			dispatcherBase: newDispatcherBase(DispatcherOptions{
				Delegations: store,
				ServerURL:   testServerURL,
				Now:         func() time.Time { return now },
			}),
			taskClient:  client,
			nibDispatch: &nibserver.Dispatcher{Workers: workers},
		}
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		client.setLease(handle.TaskID, fakeLease{
			leaseID:   "lease-7",
			appID:     "worker-a",
			processID: "proc-a",
			attempt:   3,
		})
		if err := dispatcher.CancelIngest(context.Background(), handle.TaskID); err != nil {
			t.Fatalf("CancelIngest: %v", err)
		}
		aborts := workers.abortsSnapshot()
		if len(aborts) != 1 {
			t.Fatalf("AbortTask calls = %d, want 1", len(aborts))
		}
		got := aborts[0]
		if got.appID != "worker-a" || got.req.TaskID != handle.TaskID || got.req.Generation != 1 ||
			got.req.Attempt != 3 || got.req.LeaseID != "lease-7" || got.req.ProcessID != "proc-a" {
			t.Fatalf("fenced abort = appID=%q req=%+v, want worker-a task %s gen 1 attempt 3 lease-7 proc-a",
				got.appID, got.req, handle.TaskID)
		}
		if store.tokenValid("erya_dlg_test_secret_token_001", now) {
			t.Fatal("accepted cancel left worker token valid")
		}
	})

	t.Run("rejected cancel is an error and does not abort or revoke", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		workers := &fakeNibWorkerInvoker{}
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := &EmbeddedDispatcher{
			dispatcherBase: newDispatcherBase(DispatcherOptions{
				Delegations: store,
				ServerURL:   testServerURL,
				Now:         func() time.Time { return now },
			}),
			taskClient:  client,
			nibDispatch: &nibserver.Dispatcher{Workers: workers},
		}
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		client.setLease(handle.TaskID, fakeLease{leaseID: "lease-7", appID: "worker-a", processID: "proc-a", attempt: 1})
		client.cancelHook = func(context.Context, task.CancelTaskReq) (*task.CancelTaskResp, error) {
			return &task.CancelTaskResp{Accepted: false, Reason: "stale control version"}, nil
		}
		if err := dispatcher.CancelIngest(context.Background(), handle.TaskID); err == nil {
			t.Fatal("rejected actor cancel was reported as success")
		}
		if len(workers.abortsSnapshot()) != 0 {
			t.Fatalf("rejected cancel forwarded %d aborts, want 0", len(workers.abortsSnapshot()))
		}
		if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
			t.Fatal("rejected cancel revoked worker token")
		}
	})
}

type testTaskExecutorFunc func(
	ctx context.Context,
	task nibexecutor.AssignedTask,
	rt nibexecutor.Runtime,
) (nibexecutor.Outcome, error)

func (f testTaskExecutorFunc) Execute(
	ctx context.Context,
	task nibexecutor.AssignedTask,
	rt nibexecutor.Runtime,
) (nibexecutor.Outcome, error) {
	return f(ctx, task, rt)
}

func waitForActiveTasks(t *testing.T, worker *nibworker.TaskWorker, want int) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if worker.ActiveTasks() == want {
			return
		}
		select {
		case <-timer.C:
			t.Fatalf("worker active tasks = %d, want %d", worker.ActiveTasks(), want)
		case <-ticker.C:
		}
	}
}

func TestIngestDispatcher_EmbeddedCancelFreesContextAwareCapacityOneWorker(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	workerTasks := newFakeNibTaskStore()
	workerRegistry := &fakeNibRegistry{}

	started := make(chan string, 4)
	canceled := make(chan string, 4)
	exec := testTaskExecutorFunc(func(
		ctx context.Context,
		task nibexecutor.AssignedTask,
		_ nibexecutor.Runtime,
	) (nibexecutor.Outcome, error) {
		started <- task.TaskID
		<-ctx.Done()
		canceled <- task.TaskID
		return nibexecutor.Outcome{Status: model.TaskStatusCanceled}, nil
	})
	executors := nibexecutor.NewBuiltinExecutor()
	if err := executors.Register(ExecutorName, exec); err != nil {
		t.Fatalf("register test executor: %v", err)
	}
	worker, err := nibworker.NewTaskWorker(nibworker.Options{
		ProcessID: "proc-1",
		AppID:     "worker-app",
		Executors: executors,
		Capacity: nibworker.Capacity{
			MaxConcurrency:         1,
			TotalMilliCPU:          1000,
			AllocatableMilliCPU:    1000,
			TotalMemoryBytes:       512 << 20,
			AllocatableMemoryBytes: 512 << 20,
		},
		Registry: workerRegistry,
		Tasks:    workerTasks,
	})
	if err != nil {
		t.Fatalf("NewTaskWorker: %v", err)
	}
	t.Cleanup(worker.Stop)
	if _, err := worker.RegisterOnce(context.Background()); err != nil {
		t.Fatalf("worker RegisterOnce: %v", err)
	}
	workers := processLocalWorkerInvoker{worker: worker}
	dispatcher := &EmbeddedDispatcher{
		dispatcherBase: newDispatcherBase(DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}),
		taskClient:  client,
		nibDispatch: &nibserver.Dispatcher{Workers: workers},
	}
	t.Cleanup(func() { _ = dispatcher.Close() })

	firstHandle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("SubmitIngest first: %v", err)
	}
	client.setStatus(firstHandle.TaskID, model.TaskStatusRunning)
	client.setLease(firstHandle.TaskID, fakeLease{
		leaseID:   "lease-1",
		appID:     "worker-app",
		processID: "proc-1",
		attempt:   1,
	})
	firstStart, err := workers.StartTask(context.Background(), "worker-app", &nibworker.StartTaskReq{
		TaskID:     firstHandle.TaskID,
		Spec:       model.TaskSpec{TaskID: firstHandle.TaskID, Generation: 1, Executor: ExecutorName},
		Generation: 1,
		Attempt:    1,
		LeaseID:    "lease-1",
		LeaseKey:   "claim-lease-1",
		ProcessID:  "proc-1",
	})
	if err != nil || !firstStart.Accepted {
		t.Fatalf("StartTask first = %+v, err=%v", firstStart, err)
	}
	select {
	case got := <-started:
		if got != firstHandle.TaskID {
			t.Fatalf("first started task = %q, want %q", got, firstHandle.TaskID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first context-aware task never started")
	}
	if got := worker.ActiveTasks(); got != 1 {
		t.Fatalf("active tasks while first runs = %d, want 1", got)
	}

	if err := dispatcher.CancelIngest(context.Background(), firstHandle.TaskID); err != nil {
		t.Fatalf("CancelIngest first: %v", err)
	}
	select {
	case got := <-canceled:
		if got != firstHandle.TaskID {
			t.Fatalf("canceled task = %q, want %q", got, firstHandle.TaskID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fenced abort did not cancel the first task context")
	}
	waitForActiveTasks(t, worker, 0)
	if store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("canceled task left first worker token valid")
	}

	secondTaskID := model.TaskID(model.OwnerRef{
		Namespace: ingestOwnerNamespace,
		Kind:      ingestOwnerKind,
		ID:        ingestOwnerID("/research", "ingest:capacity-second"),
	}, ingestTaskGeneration)
	secondStart, err := workers.StartTask(context.Background(), "worker-app", &nibworker.StartTaskReq{
		TaskID:     secondTaskID,
		Spec:       model.TaskSpec{TaskID: secondTaskID, Generation: 1, Executor: ExecutorName},
		Generation: 1,
		Attempt:    1,
		LeaseID:    "lease-2",
		LeaseKey:   "claim-lease-2",
		ProcessID:  "proc-1",
	})
	if err != nil || !secondStart.Accepted {
		t.Fatalf("StartTask second after cancel = %+v, err=%v", secondStart, err)
	}
	select {
	case got := <-started:
		if got != secondTaskID {
			t.Fatalf("second started task = %q, want %q", got, secondTaskID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second task did not run after first slot was freed")
	}
	if _, err := workers.AbortTask(context.Background(), "worker-app", &nibworker.ControlTaskReq{
		TaskID:     secondTaskID,
		Generation: 1,
		Attempt:    1,
		LeaseID:    "lease-2",
		ProcessID:  "proc-1",
	}); err != nil {
		t.Fatalf("AbortTask second cleanup: %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("second task did not stop after cleanup abort")
	}
	waitForActiveTasks(t, worker, 0)
}

func TestIngestDispatcher_SharedTaskClassificationRejectsForeignSnapshots(t *testing.T) {
	store := newFakeDelegationStore()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	const (
		foreignNamespaceTask = "foreign-namespace-task"
		foreignExecutorTask  = "foreign-executor-task"
	)
	var mu sync.Mutex
	specs := map[string]model.TaskSpec{}
	statuses := map[string]model.TaskStatus{}
	cancels := []task.CancelTaskReq{}
	foreignNamespaceSpec := model.TaskSpec{
		TaskID:     foreignNamespaceTask,
		Generation: 1,
		Executor:   ExecutorName,
		Owner: model.OwnerRef{
			Namespace: "other-namespace",
			Kind:      ingestOwnerKind,
			ID:        ingestOwnerID("/research", "foreign-key"),
		},
	}
	foreignOwner := model.OwnerRef{
		Namespace: ingestOwnerNamespace,
		Kind:      ingestOwnerKind,
		ID:        ingestOwnerID("/research", "foreign-executor-key"),
	}
	foreignExecutorSpec := model.TaskSpec{
		TaskID:     model.TaskID(foreignOwner, 1),
		Generation: 1,
		Executor:   "erya.foreign.v1",
		Owner:      foreignOwner,
	}
	specs[foreignNamespaceTask] = foreignNamespaceSpec
	specs[foreignExecutorSpec.TaskID] = foreignExecutorSpec
	statuses[foreignNamespaceTask] = model.TaskStatusQueued
	statuses[foreignExecutorSpec.TaskID] = model.TaskStatusQueued

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req task.SubmitTaskReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			if _, exists := specs[req.Spec.TaskID]; !exists {
				specs[req.Spec.TaskID] = req.Spec
				statuses[req.Spec.TaskID] = model.TaskStatusQueued
			} else {
				req.Spec = specs[req.Spec.TaskID]
			}
			status := statuses[req.Spec.TaskID]
			mu.Unlock()
			writeNibJSON(w, task.SubmitTaskResp{
				Accepted:   true,
				TaskID:     req.Spec.TaskID,
				Generation: req.Spec.Generation,
				Status:     status,
				Reason:     "idempotent duplicate submission",
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			taskID := taskIDFromNibPath(r.URL.Path, "")
			mu.Lock()
			spec, ok := specs[taskID]
			status := statuses[taskID]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				writeNibJSON(w, map[string]string{"code": "TASK_NOT_FOUND", "message": "task not found"})
				return
			}
			writeNibJSON(w, task.GetTaskResp{
				Found:      true,
				Spec:       spec,
				Status:     status,
				Generation: spec.Generation,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			taskID := taskIDFromNibPath(r.URL.Path, "/cancel")
			var req task.CancelTaskReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			cancels = append(cancels, req)
			statuses[taskID] = model.TaskStatusCanceled
			mu.Unlock()
			writeNibJSON(w, task.CancelTaskResp{Accepted: true, Status: model.TaskStatusCanceled})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	client := nibclient.New(ts.URL, "multi-reader-token")
	dispatcher := newRemoteDispatcherWithClient(client, DispatcherOptions{
		Delegations: store,
		ServerURL:   testServerURL,
		Now:         func() time.Time { return now },
	})
	t.Cleanup(func() { _ = dispatcher.Close() })

	validHandle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("SubmitIngest valid task: %v", err)
	}
	for _, foreignID := range []string{foreignNamespaceTask, foreignExecutorSpec.TaskID} {
		if _, err := dispatcher.GetIngestStatus(context.Background(), foreignID); !errors.Is(err, ErrIngestTaskNotFound) {
			t.Fatalf("GetIngestStatus(%s) error = %v, want ErrIngestTaskNotFound", foreignID, err)
		}
		if err := dispatcher.CancelIngest(context.Background(), foreignID); !errors.Is(err, ErrIngestTaskNotFound) {
			t.Fatalf("CancelIngest(%s) error = %v, want ErrIngestTaskNotFound", foreignID, err)
		}
	}
	mu.Lock()
	cancelCount := len(cancels)
	mu.Unlock()
	if cancelCount != 0 {
		t.Fatalf("foreign tasks triggered %d upstream CancelTask calls, want 0", cancelCount)
	}
	if len(store.createdRequests()) != 1 {
		t.Fatalf("foreign task inspection issued %d delegations, want 1", len(store.createdRequests()))
	}
	if len(store.revoked) != 0 {
		t.Fatalf("foreign task inspection mutated delegations: %v", store.revoked)
	}

	status, err := dispatcher.GetIngestStatus(context.Background(), validHandle.TaskID)
	if err != nil {
		t.Fatalf("GetIngestStatus valid: %v", err)
	}
	if status.SpacePath != "/research" || status.AuthorPrincipal.IdentityID != "user:alice" {
		t.Fatalf("valid status = %+v", status)
	}
	if err := dispatcher.CancelIngest(context.Background(), validHandle.TaskID); err != nil {
		t.Fatalf("CancelIngest valid: %v", err)
	}
	mu.Lock()
	cancelCount = len(cancels)
	mu.Unlock()
	if cancelCount != 1 || cancels[0].TaskID != validHandle.TaskID {
		t.Fatalf("valid cancel requests = %+v, want one for %s", cancels, validHandle.TaskID)
	}
	if store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("valid cancel left delegation token valid")
	}
}

func TestIngestDispatcher_RemoteWatchFallsBackToSnapshotsWhenWebSocketRejected(t *testing.T) {
	store := newFakeDelegationStore()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	var mu sync.Mutex
	var persisted model.TaskSpec
	gets := 0
	wsAttempted := false
	cancels := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/ws":
			mu.Lock()
			wsAttempted = true
			mu.Unlock()
			http.Error(w, "websocket upgrade unavailable", http.StatusUpgradeRequired)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var req task.SubmitTaskReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			persisted = req.Spec
			mu.Unlock()
			writeNibJSON(w, task.SubmitTaskResp{
				Accepted:   true,
				TaskID:     req.Spec.TaskID,
				Generation: req.Spec.Generation,
				Status:     model.TaskStatusQueued,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			taskID := taskIDFromNibPath(r.URL.Path, "")
			mu.Lock()
			gets++
			getNumber := gets
			spec := persisted
			mu.Unlock()
			if spec.TaskID == "" {
				w.WriteHeader(http.StatusNotFound)
				writeNibJSON(w, map[string]string{"code": "TASK_NOT_FOUND", "message": "task not found"})
				return
			}
			resp := &task.GetTaskResp{
				Found:      true,
				Spec:       spec,
				Status:     model.TaskStatusRunning,
				Generation: 1,
			}
			if getNumber >= 2 {
				resp.Status = model.TaskStatusSucceeded
				resp.Terminal = &task.TerminalReceipt{
					TaskID:     taskID,
					Generation: 1,
					Status:     model.TaskStatusSucceeded,
				}
			}
			writeNibJSON(w, resp)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			mu.Lock()
			cancels++
			mu.Unlock()
			writeNibJSON(w, task.CancelTaskResp{Accepted: true, Status: model.TaskStatusCanceled})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	dispatcher := newRemoteDispatcherWithClient(nibclient.New(ts.URL, "token"), DispatcherOptions{
		Delegations: store,
		ServerURL:   testServerURL,
		Now:         func() time.Time { return now },
	})
	handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
	if err != nil {
		t.Fatalf("SubmitIngest: %v", err)
	}
	if !store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("token was revoked before terminal status")
	}
	store.waitRevoked(t, "dlg-test-001", 3*time.Second)
	if store.tokenValid("erya_dlg_test_secret_token_001", now) {
		t.Fatal("snapshot fallback failed to revoke token when WebSocket was unavailable")
	}
	waitWatcherRemoved(t, dispatcher.dispatcherBase, handle.TaskID, 2*time.Second)
	mu.Lock()
	gotWS, gotCancels := wsAttempted, cancels
	mu.Unlock()
	if !gotWS {
		t.Fatal("WaitTask primary watcher never attempted the WebSocket stream")
	}
	if gotCancels != 0 {
		t.Fatalf("snapshot fallback triggered %d upstream cancels, want 0", gotCancels)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- dispatcher.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dispatcher watcher did not stop after terminal revocation")
	}
}

func TestIngestDispatcher_RealHTTPAPIErrorRedactsCredentialText(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	t.Run("non-2xx submit rejection", func(t *testing.T) {
		store := newFakeDelegationStore()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			writeNibJSON(w, map[string]string{
				"code":    "INVALID_TASK",
				"message": "rejected credential erya_dlg_test_secret_token_001",
			})
		}))
		defer ts.Close()
		dispatcher := newRemoteDispatcherWithClient(nibclient.New(ts.URL, ""), DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		})
		t.Cleanup(func() { _ = dispatcher.Close() })
		_, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err == nil {
			t.Fatal("non-2xx submit unexpectedly succeeded")
		}
		if strings.Contains(err.Error(), "erya_dlg_") || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("submit error leaked credential: %q", err.Error())
		}
		var apiErr *nibclient.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Code != "INVALID_TASK" {
			t.Fatalf("submit APIError = %#v, want 400 INVALID_TASK", apiErr)
		}
		store.waitRevoked(t, "dlg-test-001", 3*time.Second)
	})
	t.Run("non-2xx task read preserves status and code", func(t *testing.T) {
		store := newFakeDelegationStore()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			writeNibJSON(w, map[string]string{
				"code":    "TASK_SERVICE_ERROR",
				"message": "upstream failure token erya_dlg_real_secret_value",
			})
		}))
		defer ts.Close()
		dispatcher := newRemoteDispatcherWithClient(nibclient.New(ts.URL, ""), DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		})
		t.Cleanup(func() { _ = dispatcher.Close() })
		_, err := dispatcher.GetIngestStatus(context.Background(), "task-1")
		if err == nil {
			t.Fatal("non-2xx status read unexpectedly succeeded")
		}
		if strings.Contains(err.Error(), "erya_dlg_") || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("status error leaked credential: %q", err.Error())
		}
		var apiErr *nibclient.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway || apiErr.Code != "TASK_SERVICE_ERROR" {
			t.Fatalf("status APIError = %#v, want 502 TASK_SERVICE_ERROR", apiErr)
		}
	})
}

func TestIngestDispatcher_PrunesFinishedRecordsAndRevokers(t *testing.T) {
	store := newFakeDelegationStore()
	client := newFakeTaskClient()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
	for index := 0; index < 3; index++ {
		spec := validRemoteSpec()
		spec.TaskID = fmt.Sprintf("task:ingest-%d", index)
		spec.IdempotencyKey = fmt.Sprintf("ingest:key-%d", index)
		handle, err := dispatcher.SubmitIngest(context.Background(), spec)
		if err != nil {
			t.Fatalf("SubmitIngest %d: %v", index, err)
		}
		client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "")
		store.waitRevoked(t, fmt.Sprintf("dlg-test-%03d", index+1), 3*time.Second)
	}
	if err := dispatcher.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	dispatcher.mu.Lock()
	records := len(dispatcher.records)
	revokers := len(dispatcher.revokers)
	watchers := len(dispatcher.watchers)
	dispatcher.mu.Unlock()
	if records != 0 || revokers != 0 || watchers != 0 {
		t.Fatalf("finished task cache retained records=%d revokers=%d watchers=%d, want 0", records, revokers, watchers)
	}

	t.Run("expired records are pruned", func(t *testing.T) {
		clock := now
		pruned := newDispatcherBase(DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return clock },
		})
		t.Cleanup(pruned.closeBase)
		pruned.storeRecord(&taskRecord{
			taskID:       "task-expiring",
			ownerUserID:  "user:alice",
			delegationID: "dlg-expiring",
			expiresAt:    clock.Add(time.Minute),
		})
		clock = clock.Add(2 * time.Minute)
		if rec := pruned.record("task-expiring"); rec != nil {
			t.Fatalf("expired record retained: %+v", rec)
		}
	})
}

// TestIngestDispatcher_Adversarial maps the five adversarial probes onto
// concrete dispatcher subtests:
//   - probe_1_sibling_method_interference: concurrent CancelIngest and
//     TerminalNotifier racing on the same delegation.
//   - probe_2_key_and_quota_collisions: same idempotency key across spaces and
//     across principals.
//   - probe_3_weak_oracles: raw VerifyDelegationToken plus redacted status text.
//   - probe_4_fault_rollback_pollution: rejected submit/cancel leave no stray
//     delegation, abort, or token mutation.
//   - probe_5_in_memory_seam_bypass: real nib HTTP client snapshot
//     classification through the wire seam.
func TestIngestDispatcher_Adversarial(t *testing.T) {
	t.Run("probe_1_sibling_method_interference", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		submitted := client.submittedSpecs()

		var wg sync.WaitGroup
		wg.Add(9)
		go func() {
			defer wg.Done()
			_ = dispatcher.CancelIngest(context.Background(), handle.TaskID)
		}()
		for range 8 {
			go func() {
				defer wg.Done()
				dispatcher.notifyTerminal(task.TerminalReceipt{
					TaskID:     handle.TaskID,
					Generation: 1,
					Status:     model.TaskStatusFailed,
				}, submitted[0].Owner)
			}()
		}
		wg.Wait()
		if _, err := store.VerifyDelegationToken(context.Background(), "erya_dlg_test_secret_token_001", now); err == nil {
			t.Fatal("concurrent cancel/terminal left token valid")
		}
	})

	t.Run("probe_2_key_and_quota_collisions", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		specA := validRemoteSpec()
		specA.SpacePath = "/a"
		specB := validRemoteSpec()
		specB.SpacePath = "/b"
		handleA, err := dispatcher.SubmitIngest(context.Background(), specA)
		if err != nil {
			t.Fatalf("submit /a: %v", err)
		}
		handleB, err := dispatcher.SubmitIngest(context.Background(), specB)
		if err != nil {
			t.Fatalf("submit /b: %v", err)
		}
		if handleA.TaskID == handleB.TaskID {
			t.Fatalf("cross-space idempotency collision: both mapped to %s", handleA.TaskID)
		}
		bob := validRemoteSpec()
		bob.SpacePath = "/a"
		bob.OwnerUserID = "user:bob"
		bob.AuthorPrincipal.IdentityID = "user:bob"
		if handle, err := dispatcher.SubmitIngest(context.Background(), bob); err == nil || handle.TaskID != "" {
			t.Fatalf("different-principal collision returned handle=%+v err=%v", handle, err)
		} else if !errors.Is(err, ErrIngestIdempotencyConflict) {
			t.Fatalf("different-principal collision error = %v, want ErrIngestIdempotencyConflict", err)
		}
		if _, err := store.VerifyDelegationToken(context.Background(), "erya_dlg_test_secret_token_001", now); err != nil {
			t.Fatalf("cross-principal collision mutated Alice credential: %v", err)
		}
	})

	t.Run("probe_3_weak_oracles", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		overlayStarted := make(chan struct{})
		releaseOverlay := make(chan struct{})
		dispatcher := newRemoteTestDispatcher(t, client, store, now, func(opts *DispatcherOptions) {
			opts.OverlayIDResolver = func(context.Context, string, string) (string, error) {
				close(overlayStarted)
				<-releaseOverlay
				return "ovl-42", nil
			}
		})
		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		client.setTerminalWithError(handle.TaskID, model.TaskStatusFailed, "upstream rejected erya_dlg_test_secret_token_001", "")
		statusDone := make(chan TaskStatus, 1)
		statusErr := make(chan error, 1)
		go func() {
			status, err := dispatcher.GetIngestStatus(context.Background(), handle.TaskID)
			if err != nil {
				statusErr <- err
				return
			}
			statusDone <- status
		}()
		select {
		case <-overlayStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("overlay resolver did not start")
		}
		store.waitRevoked(t, "dlg-test-001", 3*time.Second)
		close(releaseOverlay)
		select {
		case err := <-statusErr:
			t.Fatalf("GetIngestStatus: %v", err)
		case status := <-statusDone:
			if strings.Contains(status.ErrorSummary, "erya_dlg_") || !strings.Contains(status.ErrorSummary, "[REDACTED]") {
				t.Fatalf("status leaked token: %q", status.ErrorSummary)
			}
			if status.SpacePath != "/research" || status.AuthorPrincipal.IdentityID != "user:alice" || status.OverlayID != "ovl-42" {
				t.Fatalf("status = %+v", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("GetIngestStatus did not finish after overlay release")
		}
	})

	t.Run("probe_4_fault_rollback_pollution", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		client.submitHook = func(context.Context, model.TaskSpec) (*task.SubmitTaskResp, error) {
			return &task.SubmitTaskResp{
				Accepted: false,
				Reason:   "rejected token erya_dlg_test_secret_token_001 and erya_dlg_foreign_secret",
			}, nil
		}
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)
		_, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err == nil {
			t.Fatal("expected rejected submission error")
		}
		if strings.Contains(err.Error(), "erya_dlg_") || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("submission error leaked delegation token: %q", err.Error())
		}
		store.waitRevoked(t, "dlg-test-001", 3*time.Second)
		if _, err := store.VerifyDelegationToken(context.Background(), "erya_dlg_test_secret_token_001", now); err == nil {
			t.Fatal("rejected submit left issued delegation valid")
		}
	})

	t.Run("probe_5_in_memory_seam_bypass", func(t *testing.T) {
		store := newFakeDelegationStore()
		now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		foreignOwner := model.OwnerRef{Namespace: "other", Kind: ingestOwnerKind, ID: "foreign"}
		foreignSpec := model.TaskSpec{
			TaskID:     model.TaskID(foreignOwner, 1),
			Generation: 1,
			Executor:   ExecutorName,
			Owner:      foreignOwner,
		}
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				writeNibJSON(w, task.GetTaskResp{
					Found:      true,
					Spec:       foreignSpec,
					Status:     model.TaskStatusQueued,
					Generation: 1,
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer ts.Close()
		dispatcher := newRemoteDispatcherWithClient(nibclient.New(ts.URL, "credential"), DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		})
		t.Cleanup(func() { _ = dispatcher.Close() })
		if _, err := dispatcher.GetIngestStatus(context.Background(), foreignSpec.TaskID); !errors.Is(err, ErrIngestTaskNotFound) {
			t.Fatalf("real HTTP client bypassed snapshot classification: %v", err)
		}
	})
}
