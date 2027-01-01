package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/lonegunmanb/sofa/nib/model"
)

const ingestAPIPath = "/api/v1/overlays/ingest"

type fakeIngestDispatcher struct {
	mu           sync.Mutex
	submits      []ingest.IngestTaskSpec
	statuses     map[string]ingest.TaskStatus
	canceled     []string
	nextID       int
	resultStatus model.TaskStatus
	overlayID    string
	submitErr    error
	cancelErr    error

	statusCalls      map[string]int
	statusFailOnCall map[string]int
	statusErr        error
	cancelTerminal   map[string]model.TaskStatus
}

func newFakeIngestDispatcher() *fakeIngestDispatcher {
	return &fakeIngestDispatcher{
		statuses:         make(map[string]ingest.TaskStatus),
		resultStatus:     model.TaskStatusQueued,
		statusCalls:      make(map[string]int),
		statusFailOnCall: make(map[string]int),
		cancelTerminal:   make(map[string]model.TaskStatus),
	}
}

func (f *fakeIngestDispatcher) setResult(status model.TaskStatus, overlayID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resultStatus = status
	f.overlayID = overlayID
}

func (f *fakeIngestDispatcher) seedStatus(status ingest.TaskStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[status.TaskID] = status
}

func (f *fakeIngestDispatcher) failStatusOnCall(taskID string, call int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusFailOnCall[taskID] = call
}

func (f *fakeIngestDispatcher) setCancelTerminal(taskID string, status model.TaskStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelTerminal[taskID] = status
}

func (f *fakeIngestDispatcher) SubmitIngest(_ context.Context, spec ingest.IngestTaskSpec) (ingest.TaskHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return ingest.TaskHandle{}, f.submitErr
	}
	f.nextID++
	taskID := fmt.Sprintf("task-%d", f.nextID)
	f.submits = append(f.submits, spec)
	status := f.resultStatus
	if status == "" {
		status = model.TaskStatusQueued
	}
	f.statuses[taskID] = ingest.TaskStatus{
		TaskID:          taskID,
		SpacePath:       spec.SpacePath,
		AuthorPrincipal: spec.AuthorPrincipal,
		Status:          status,
		OverlayID:       f.overlayID,
	}
	return ingest.TaskHandle{TaskID: taskID, Status: status}, nil
}

func (f *fakeIngestDispatcher) GetIngestStatus(_ context.Context, taskID string) (ingest.TaskStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, ok := f.statuses[taskID]
	if !ok {
		return ingest.TaskStatus{}, ingest.ErrIngestTaskNotFound
	}
	f.statusCalls[taskID]++
	if failOn := f.statusFailOnCall[taskID]; failOn > 0 && f.statusCalls[taskID] >= failOn {
		if f.statusErr != nil {
			return ingest.TaskStatus{}, f.statusErr
		}
		return ingest.TaskStatus{}, errors.New("ingest status transport unavailable")
	}
	return status, nil
}

func (f *fakeIngestDispatcher) CancelIngest(_ context.Context, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return f.cancelErr
	}
	status, ok := f.statuses[taskID]
	if !ok {
		return ingest.ErrIngestTaskNotFound
	}
	f.canceled = append(f.canceled, taskID)
	if terminal, ok := f.cancelTerminal[taskID]; ok {
		status.Status = terminal
		f.statuses[taskID] = status
		return nil
	}
	if !status.Status.IsTerminal() {
		status.Status = model.TaskStatusCanceled
		f.statuses[taskID] = status
	}
	return nil
}

func (f *fakeIngestDispatcher) submissions() []ingest.IngestTaskSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ingest.IngestTaskSpec(nil), f.submits...)
}

func (f *fakeIngestDispatcher) canceledIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.canceled...)
}

// reconcilingIngestDispatcher mirrors the real dispatcher's canonical replay
// contract: replays for the same (space, idempotency key) must provide the exact
// same normalized worker spec, including the internal TaskID.
type reconcilingIngestDispatcher struct {
	mu      sync.Mutex
	jobs    map[string]reconciledIngestJob
	submits []ingest.IngestTaskSpec
	nextID  int
}

type reconciledIngestJob struct {
	spec   ingest.IngestTaskSpec
	taskID string
	status ingest.TaskStatus
}

func newReconcilingIngestDispatcher() *reconcilingIngestDispatcher {
	return &reconcilingIngestDispatcher{jobs: make(map[string]reconciledIngestJob)}
}

func (d *reconcilingIngestDispatcher) SubmitIngest(_ context.Context, spec ingest.IngestTaskSpec) (ingest.TaskHandle, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	normalized, err := spec.Normalize()
	if err != nil {
		return ingest.TaskHandle{}, err
	}
	key := normalized.SpacePath + "\x00" + normalized.IdempotencyKey
	if existing, ok := d.jobs[key]; ok {
		if !reflect.DeepEqual(existing.spec, normalized) {
			return ingest.TaskHandle{}, fmt.Errorf("%w: %w", ingest.ErrIngestIdempotencyConflict, domain.ErrConflictingID)
		}
		d.submits = append(d.submits, normalized)
		return ingest.TaskHandle{TaskID: existing.taskID, Status: model.TaskStatusQueued}, nil
	}
	d.nextID++
	taskID := fmt.Sprintf("canonical-%d", d.nextID)
	status := ingest.TaskStatus{
		TaskID:          taskID,
		SpacePath:       normalized.SpacePath,
		AuthorPrincipal: normalized.AuthorPrincipal,
		Status:          model.TaskStatusQueued,
	}
	d.jobs[key] = reconciledIngestJob{spec: normalized, taskID: taskID, status: status}
	d.submits = append(d.submits, normalized)
	return ingest.TaskHandle{TaskID: taskID, Status: model.TaskStatusQueued}, nil
}

func (d *reconcilingIngestDispatcher) GetIngestStatus(_ context.Context, taskID string) (ingest.TaskStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, job := range d.jobs {
		if job.taskID == taskID {
			return job.status, nil
		}
	}
	return ingest.TaskStatus{}, ingest.ErrIngestTaskNotFound
}

func (d *reconcilingIngestDispatcher) CancelIngest(_ context.Context, taskID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, job := range d.jobs {
		if job.taskID != taskID {
			continue
		}
		if !job.status.Status.IsTerminal() {
			job.status.Status = model.TaskStatusCanceled
		}
		d.jobs[key] = job
		return nil
	}
	return ingest.ErrIngestTaskNotFound
}

func (d *reconcilingIngestDispatcher) jobCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.jobs)
}

func (d *reconcilingIngestDispatcher) submissions() []ingest.IngestTaskSpec {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]ingest.IngestTaskSpec(nil), d.submits...)
}

type toggleCatalogInvoker struct {
	next relay.ActorInvoker
	fail atomic.Bool
}

func (i *toggleCatalogInvoker) InvokeActor(ctx context.Context, actorType, actorID, method string, payload []byte) ([]byte, error) {
	if i.fail.Load() && actorType == "SpaceCatalogActor" {
		return nil, errors.New("catalog transport unavailable")
	}
	return i.next.InvokeActor(ctx, actorType, actorID, method, payload)
}

type fakeIngestBlobs struct {
	mu    sync.Mutex
	metas map[string]blob.BlobMeta
}

func newFakeIngestBlobs() *fakeIngestBlobs {
	return &fakeIngestBlobs{metas: make(map[string]blob.BlobMeta)}
}

func (s *fakeIngestBlobs) add(meta blob.BlobMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metas[meta.BlobID] = meta
}

func (s *fakeIngestBlobs) Put(context.Context, io.Reader, blob.UploadOptions) (blob.BlobMeta, error) {
	return blob.BlobMeta{}, errors.New("fake blob store: Put not implemented")
}

func (s *fakeIngestBlobs) Stat(_ context.Context, blobID string) (blob.BlobMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.metas[blobID]
	if !ok {
		return blob.BlobMeta{}, blob.ErrBlobNotFound
	}
	return meta, nil
}

func (s *fakeIngestBlobs) Open(context.Context, string) (io.ReadSeekCloser, error) {
	return nil, blob.ErrBlobNotFound
}

func (s *fakeIngestBlobs) Close() error { return nil }

type ingestAcceptedResp struct {
	TaskID         string `json:"task_id"`
	SpacePath      string `json:"space_path"`
	IdempotencyKey string `json:"idempotency_key"`
	Status         string `json:"status"`
}

func newIngestAPI(t *testing.T, dispatcher ingest.IngestDispatcher, blobs blob.BlobStore, store collab.Store) *testAPI {
	t.Helper()
	opts := server.Options{IngestDispatcher: dispatcher, BlobStore: blobs}
	if store != nil {
		opts.CollabStore = store
		opts.DelegationStore, _ = store.(collab.DelegationStore)
	}
	api := newStage6APIWithOptions(t, opts)
	setIngestAgentCeiling(t, api, ingest.IngestAgentID, domain.PermRead|domain.PermWrite, "/")
	return api
}

func ingestAgentHeaders(agentID, onBehalfOf string) map[string]string {
	headers := headersFor(protocol.PrincipalAgent, agentID)
	if onBehalfOf != "" {
		headers[server.HeaderOnBehalfOf] = onBehalfOf
	}
	return headers
}

func setIngestAgentCeiling(t *testing.T, api *testAPI, agentID string, maxPerm domain.PermissionMask, prefixes ...string) {
	t.Helper()
	v2Call(t, api, http.MethodPut, "/api/v1/agents/ceilings", adminHeaders(), map[string]any{
		"agent_id":         agentID,
		"max_perm":         int(maxPerm),
		"allowed_prefixes": prefixes,
	}, http.StatusOK)
}

func setIngestSpaceMode(t *testing.T, api *testAPI, spacePath, mode string) {
	t.Helper()
	v2Call(t, api, http.MethodPut, "/api/v1/spaces/mode", adminHeaders(), map[string]any{
		"space_path": spacePath, "explicit_mode": mode,
	}, http.StatusOK)
}

func ensureIngestSpace(t *testing.T, api *testAPI, spacePath string) {
	t.Helper()
	status, raw := api.do(t, http.MethodPost, "/api/v1/spaces", adminHeaders(),
		map[string]any{"space_path": spacePath})
	switch status {
	case http.StatusCreated:
		return
	case http.StatusConflict:
		if envelope := decodeIngestError(t, raw); envelope.Code == "SPACE_ALREADY_EXISTS" {
			return
		}
	}
	t.Fatalf("ensure space %s = %d %s, want 201 or 409 SPACE_ALREADY_EXISTS", spacePath, status, raw)
}

func ingestSubmitPayload(spacePath string, sources ...map[string]any) map[string]any {
	return map[string]any{
		"space_path": spacePath,
		"mode":       "SINGLE_DOC",
		"sources":    sources,
	}
}

func decodeIngestError(t *testing.T, raw []byte) apiErrorEnvelope {
	t.Helper()
	return stage6Decode[apiErrorEnvelope](t, raw)
}

func assertIngestError(t *testing.T, status int, raw []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d body=%s, want %d", status, raw, wantStatus)
	}
	envelope := decodeIngestError(t, raw)
	if envelope.Code != wantCode {
		t.Fatalf("error code = %q body=%s, want %q", envelope.Code, raw, wantCode)
	}
}

func adminUserPrincipal() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func TestIngestAPI_SubmitStatusAndCancelHappyPath(t *testing.T) {
	t.Parallel()
	blobStore, err := blob.OpenStore(t.TempDir())
	if err != nil {
		t.Fatalf("blob.OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = blobStore.Close() })
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, blobStore, nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")
	setIngestSpaceMode(t, api, "/spacea", "REVIEW_REQUIRED")

	uploaded := uploadBlobBytes(t, api, adminHeaders(), "/spacea", "notes.md", "Notes", []byte("# Notes\n\nSame-space Markdown upload.\n"))
	if uploaded.BlobID == "" || uploaded.SpacePath != "/spacea" {
		t.Fatalf("uploaded blob metadata = %+v", uploaded)
	}

	dispatcher.setResult(model.TaskStatusSucceeded, "overlay-happy")
	payload := ingestSubmitPayload("/spacea",
		map[string]any{"source_id": "src-blob", "blob_id": uploaded.BlobID, "filename": "notes.md"},
		map[string]any{"source_id": "src-url", "external_url": "https://93.184.216.34/doc"},
	)
	payload["mode"] = "TOPIC_BATCH"
	payload["batch_title"] = "Topic batch"
	payload["idempotency_key"] = "ingest:happy"

	status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), payload)
	if status != http.StatusAccepted {
		t.Fatalf("submit ingest = %d %s, want 202", status, raw)
	}
	accepted := stage6Decode[ingestAcceptedResp](t, raw)
	if accepted.TaskID != "task-1" || accepted.SpacePath != "/spacea" ||
		accepted.IdempotencyKey != "ingest:happy" || accepted.Status != "QUEUED" {
		t.Fatalf("accepted response = %+v", accepted)
	}

	submits := dispatcher.submissions()
	if len(submits) != 1 {
		t.Fatalf("SubmitIngest calls = %d, want 1", len(submits))
	}
	if submits[0].Mode != ingest.IngestModeTopicBatch || len(submits[0].Sources) != 2 ||
		submits[0].OwnerUserID != "user:admin" || submits[0].AuthorPrincipal.IdentityID != "user:admin" {
		t.Fatalf("submitted spec = %+v", submits[0])
	}
	if submits[0].Sources[0].BlobID != uploaded.BlobID || submits[0].Sources[0].Filename != "notes.md" {
		t.Fatalf("submitted blob source = %+v, want uploaded blob %q", submits[0].Sources[0], uploaded.BlobID)
	}

	status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/task-1", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("get ingest status = %d %s, want 200", status, raw)
	}
	detail := stage6Decode[ingest.TaskStatus](t, raw)
	if detail.TaskID != "task-1" || detail.SpacePath != "/spacea" ||
		detail.Status != model.TaskStatusSucceeded || detail.OverlayID != "overlay-happy" {
		t.Fatalf("ingest status = %+v", detail)
	}

	dispatcher.setResult(model.TaskStatusQueued, "")
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
		map[string]any{"blob_id": uploaded.BlobID, "filename": "notes.md"},
	))
	if status != http.StatusAccepted {
		t.Fatalf("second submit = %d %s, want 202", status, raw)
	}
	second := stage6Decode[ingestAcceptedResp](t, raw)
	if second.TaskID != "task-2" || second.Status != "QUEUED" {
		t.Fatalf("second accepted = %+v", second)
	}
	status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-2/cancel", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("cancel ingest = %d %s, want 200", status, raw)
	}
	canceled := stage6Decode[ingest.TaskStatus](t, raw)
	if canceled.TaskID != "task-2" || canceled.Status != model.TaskStatusCanceled {
		t.Fatalf("cancel response = %+v", canceled)
	}
	if ids := dispatcher.canceledIDs(); len(ids) != 1 || ids[0] != "task-2" {
		t.Fatalf("canceled task ids = %v, want [task-2]", ids)
	}
}

func TestIngestAPI_AttributedAgentResolvesOwnerUserID(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	blobs := newFakeIngestBlobs()
	api := newIngestAPI(t, dispatcher, blobs, nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")
	setIngestSpaceMode(t, api, "/spacea", "AUTOPILOT")
	grantTestPermission(t, api, adminHeaders(), "/spacea", "user:alice", int(domain.PermRead|domain.PermWrite))
	setIngestAgentCeiling(t, api, "agent:bot", domain.PermRead|domain.PermWrite, "/")

	agent := ingestAgentHeaders("agent:bot", "user:alice")
	status, raw := api.do(t, http.MethodPost, ingestAPIPath, agent, ingestSubmitPayload("/spacea",
		map[string]any{"external_url": "https://93.184.216.34/article"},
	))
	if status != http.StatusAccepted {
		t.Fatalf("attributed agent submit = %d %s, want 202", status, raw)
	}
	submits := dispatcher.submissions()
	if len(submits) != 1 {
		t.Fatalf("SubmitIngest calls = %d, want 1", len(submits))
	}
	if submits[0].OwnerUserID != "user:alice" {
		t.Fatalf("OwnerUserID = %q, want user:alice", submits[0].OwnerUserID)
	}
	if submits[0].AuthorPrincipal.Kind != protocol.PrincipalAgent ||
		submits[0].AuthorPrincipal.IdentityID != "agent:bot" ||
		submits[0].AuthorPrincipal.OnBehalfOfUser != "user:alice" {
		t.Fatalf("AuthorPrincipal = %+v", submits[0].AuthorPrincipal)
	}

	isolated := ingestAgentHeaders("agent:bot", "")
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, isolated, ingestSubmitPayload("/spacea",
		map[string]any{"external_url": "https://93.184.216.34/article"},
	))
	assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeForbidden)
	if got := len(dispatcher.submissions()); got != 1 {
		t.Fatalf("isolated agent dispatched a task: calls = %d", got)
	}
}

func TestIngestAPI_WorkerAuthorizationPreflight(t *testing.T) {
	t.Parallel()
	t.Run("human admin inheriting read-only space is rejected", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
		createTestSpaces(t, api, adminHeaders(), "/team")

		status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/team",
			map[string]any{"external_url": "https://93.184.216.34/team"},
		))
		assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeAgentModeReadOnly)
		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("SubmitIngest calls = %d, want 0", got)
		}
	})

	t.Run("write-only owner cannot run the mandatory worker", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
		createTestSpaces(t, api, adminHeaders(), "/review")
		setIngestSpaceMode(t, api, "/review", "REVIEW_REQUIRED")
		grantTestPermission(t, api, adminHeaders(), "/review", "user:alice", int(domain.PermWrite))
		alice := headersFor(protocol.PrincipalUser, "user:alice")

		status, raw := api.do(t, http.MethodPost, ingestAPIPath, alice, ingestSubmitPayload("/review",
			map[string]any{"external_url": "https://93.184.216.34/review"},
		))
		assertIngestError(t, status, raw, http.StatusForbidden, "PERMISSION_DENIED")
		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("SubmitIngest calls = %d, want 0", got)
		}
	})

	t.Run("proper grants and review required succeed", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
		createTestSpaces(t, api, adminHeaders(), "/review")
		setIngestSpaceMode(t, api, "/review", "REVIEW_REQUIRED")
		grantTestPermission(t, api, adminHeaders(), "/review", "user:alice", int(domain.PermRead|domain.PermWrite))
		alice := headersFor(protocol.PrincipalUser, "user:alice")

		status, raw := api.do(t, http.MethodPost, ingestAPIPath, alice, ingestSubmitPayload("/review",
			map[string]any{"external_url": "https://93.184.216.34/review"},
		))
		if status != http.StatusAccepted {
			t.Fatalf("submit = %d %s, want 202", status, raw)
		}
		if got := len(dispatcher.submissions()); got != 1 {
			t.Fatalf("SubmitIngest calls = %d, want 1", got)
		}
	})
}

func TestIngestAPI_IdempotentReplayReconcilesExactSpec(t *testing.T) {
	t.Parallel()
	dispatcher := newReconcilingIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	ensureIngestSpace(t, api, "/general")
	setIngestSpaceMode(t, api, "/general", "REVIEW_REQUIRED")
	grantTestPermission(t, api, adminHeaders(), "/general", "user:writer", int(domain.PermRead|domain.PermWrite))
	writer := headersFor(protocol.PrincipalUser, "user:writer")

	payload := ingestSubmitPayload("/general", map[string]any{
		"external_url": "https://93.184.216.34/retry",
	})
	payload["idempotency_key"] = "ingest:retry-1"

	status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, payload)
	if status != http.StatusAccepted {
		t.Fatalf("first submit = %d %s, want 202", status, raw)
	}
	first := stage6Decode[ingestAcceptedResp](t, raw)
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, writer, payload)
	if status != http.StatusAccepted {
		t.Fatalf("replay submit = %d %s, want 202", status, raw)
	}
	second := stage6Decode[ingestAcceptedResp](t, raw)
	if first.TaskID == "" || second.TaskID != first.TaskID {
		t.Fatalf("replay task IDs = %q/%q, want same canonical ID", first.TaskID, second.TaskID)
	}
	if first.Status != "QUEUED" || second.Status != "QUEUED" {
		t.Fatalf("replay statuses = %q/%q, want QUEUED", first.Status, second.Status)
	}
	if jobs := dispatcher.jobCount(); jobs != 1 {
		t.Fatalf("canonical jobs = %d, want 1", jobs)
	}
	submits := dispatcher.submissions()
	if len(submits) != 2 || submits[0].TaskID != submits[1].TaskID {
		t.Fatalf("replayed specs = %+v, want identical internal TaskID", submits)
	}

	changed := ingestSubmitPayload("/general", map[string]any{
		"external_url": "https://93.184.216.34/changed",
	})
	changed["idempotency_key"] = "ingest:retry-1"
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, writer, changed)
	assertIngestError(t, status, raw, http.StatusConflict, "CONFLICT")
	if jobs := dispatcher.jobCount(); jobs != 1 {
		t.Fatalf("canonical jobs after conflict = %d, want 1", jobs)
	}
}

func TestIngestAPI_ClientTaskIDDoesNotAliasEvidenceNamespace(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	blobs := newFakeIngestBlobs()
	blobs.add(blob.BlobMeta{BlobID: "blob-v1", SpacePath: "/general", Visibility: domain.VisibilityInternal, Filename: "v1.md"})
	blobs.add(blob.BlobMeta{BlobID: "blob-v2", SpacePath: "/general", Visibility: domain.VisibilityInternal, Filename: "v2.md"})
	api := newIngestAPI(t, dispatcher, blobs, nil)
	ensureIngestSpace(t, api, "/general")
	setIngestSpaceMode(t, api, "/general", "REVIEW_REQUIRED")
	grantTestPermission(t, api, adminHeaders(), "/general", "user:writer", int(domain.PermRead|domain.PermWrite))
	writer := headersFor(protocol.PrincipalUser, "user:writer")

	first := ingestSubmitPayload("/general", map[string]any{"blob_id": "blob-v1", "filename": "v1.md"})
	first["task_id"] = "report-42"
	first["idempotency_key"] = "ingest:report-v1"
	second := ingestSubmitPayload("/general", map[string]any{"blob_id": "blob-v2", "filename": "v2.md"})
	second["task_id"] = "report-42"
	second["idempotency_key"] = "ingest:report-v2"

	for _, payload := range []map[string]any{first, second} {
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, payload)
		if status != http.StatusAccepted {
			t.Fatalf("submit = %d %s, want 202", status, raw)
		}
	}
	submits := dispatcher.submissions()
	if len(submits) != 2 {
		t.Fatalf("SubmitIngest calls = %d, want 2", len(submits))
	}
	if submits[0].TaskID == "" || submits[1].TaskID == "" || submits[0].TaskID == submits[1].TaskID {
		t.Fatalf("internal spec TaskIDs = %q/%q, want distinct", submits[0].TaskID, submits[1].TaskID)
	}
	if submits[0].TaskID == "report-42" || submits[1].TaskID == "report-42" {
		t.Fatalf("client task_id leaked into worker evidence namespace: %q/%q", submits[0].TaskID, submits[1].TaskID)
	}

	status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, first)
	if status != http.StatusAccepted {
		t.Fatalf("replay submit = %d %s, want 202", status, raw)
	}
	replayed := dispatcher.submissions()
	if len(replayed) != 3 || replayed[2].TaskID != replayed[0].TaskID {
		t.Fatalf("replayed internal TaskID = %q, want stable %q", replayed[2].TaskID, replayed[0].TaskID)
	}
}

func TestIngestAPI_RejectsInvalidOverlayIdempotencyKeys(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	ensureIngestSpace(t, api, "/general")
	setIngestSpaceMode(t, api, "/general", "REVIEW_REQUIRED")
	grantTestPermission(t, api, adminHeaders(), "/general", "user:writer", int(domain.PermRead|domain.PermWrite))
	writer := headersFor(protocol.PrincipalUser, "user:writer")

	for _, invalidKey := range []string{"report.2027", strings.Repeat("a", 129), "   "} {
		payload := ingestSubmitPayload("/general", map[string]any{"external_url": "https://93.184.216.34/key"})
		payload["idempotency_key"] = invalidKey
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, payload)
		assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
	}
	if got := len(dispatcher.submissions()); got != 0 {
		t.Fatalf("invalid keys dispatched %d tasks, want 0", got)
	}

	allowed := ingestSubmitPayload("/general", map[string]any{"external_url": "https://93.184.216.34/key"})
	allowed["idempotency_key"] = strings.Repeat("a", 128)
	status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, allowed)
	if status != http.StatusAccepted {
		t.Fatalf("128-byte key submit = %d %s, want 202", status, raw)
	}

	withInvalidClientTaskID := ingestSubmitPayload("/general", map[string]any{"external_url": "https://93.184.216.34/key"})
	withInvalidClientTaskID["task_id"] = "report.2027"
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, writer, withInvalidClientTaskID)
	if status != http.StatusAccepted {
		t.Fatalf("client task_id submit = %d %s, want 202 with server-derived key", status, raw)
	}
	submits := dispatcher.submissions()
	if len(submits) != 2 || domain.ValidateOverlayIdempotencyKey(submits[1].IdempotencyKey) != nil {
		t.Fatalf("derived default key = %q, want valid server-derived key", submits[1].IdempotencyKey)
	}
}

func TestIngestAPI_RawExternalURLValidation(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	ensureIngestSpace(t, api, "/general")
	setIngestSpaceMode(t, api, "/general", "REVIEW_REQUIRED")
	grantTestPermission(t, api, adminHeaders(), "/general", "user:writer", int(domain.PermRead|domain.PermWrite))
	writer := headersFor(protocol.PrincipalUser, "user:writer")

	const validURL = "https://93.184.216.34/page"
	for _, rawURL := range []string{" " + validURL, validURL + "\n", validURL + "\x00"} {
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, ingestSubmitPayload("/general",
			map[string]any{"external_url": rawURL},
		))
		assertIngestError(t, status, raw, http.StatusBadRequest, server.ErrCodeForbiddenExternalURL)
	}
	exclusive := ingestSubmitPayload("/general", map[string]any{
		"blob_id": "blob-x", "filename": "x.md", "external_url": " " + validURL,
	})
	status, raw := api.do(t, http.MethodPost, ingestAPIPath, writer, exclusive)
	assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
	if got := len(dispatcher.submissions()); got != 0 {
		t.Fatalf("forbidden URL inputs dispatched %d tasks, want 0", got)
	}

	status, raw = api.do(t, http.MethodPost, ingestAPIPath, writer, ingestSubmitPayload("/general",
		map[string]any{"external_url": validURL},
	))
	if status != http.StatusAccepted {
		t.Fatalf("clean URL submit = %d %s, want 202", status, raw)
	}
	submits := dispatcher.submissions()
	if len(submits) != 1 || submits[0].Sources[0].ExternalURL != validURL {
		t.Fatalf("submitted clean URL = %+v", submits)
	}
}

func TestIngestAPI_SubmitStatusContractAlwaysQueued(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")
	setIngestSpaceMode(t, api, "/spacea", "REVIEW_REQUIRED")

	for i, tc := range []struct {
		status   model.TaskStatus
		overlay  string
		publicID string
	}{
		{model.TaskStatusRunning, "", "task-1"},
		{model.TaskStatusSucceeded, "overlay-done", "task-2"},
	} {
		dispatcher.setResult(tc.status, tc.overlay)
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
			map[string]any{"external_url": fmt.Sprintf("https://93.184.216.34/status-%d", i)},
		))
		if status != http.StatusAccepted {
			t.Fatalf("case %s submit = %d %s, want 202", tc.status, status, raw)
		}
		accepted := stage6Decode[ingestAcceptedResp](t, raw)
		if accepted.TaskID != tc.publicID || accepted.Status != "QUEUED" {
			t.Fatalf("case %s accepted = %+v, want ID %q and QUEUED", tc.status, accepted, tc.publicID)
		}
		status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/"+tc.publicID, adminHeaders(), nil)
		if status != http.StatusOK {
			t.Fatalf("case %s GET = %d %s, want 200", tc.status, status, raw)
		}
		live := stage6Decode[ingest.TaskStatus](t, raw)
		if live.Status != tc.status || live.OverlayID != tc.overlay {
			t.Fatalf("case %s GET status = %+v, want %s/%q", tc.status, live, tc.status, tc.overlay)
		}
	}
}

func TestIngestAPI_CancelNeverFabricatesTerminalState(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")

	dispatcher.seedStatus(ingest.TaskStatus{
		TaskID: "task-succeeded", SpacePath: "/spacea", AuthorPrincipal: adminUserPrincipal(),
		Status: model.TaskStatusSucceeded,
	})
	dispatcher.failStatusOnCall("task-succeeded", 2)
	status, raw := api.do(t, http.MethodPost, ingestAPIPath+"/task-succeeded/cancel", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("succeeded cancel = %d %s, want 200", status, raw)
	}
	succeeded := stage6Decode[ingest.TaskStatus](t, raw)
	if succeeded.Status == model.TaskStatusCanceled || succeeded.Status != model.TaskStatusSucceeded {
		t.Fatalf("succeeded cancel status = %q, want preserved SUCCEEDED", succeeded.Status)
	}

	dispatcher.seedStatus(ingest.TaskStatus{
		TaskID: "task-running", SpacePath: "/spacea", AuthorPrincipal: adminUserPrincipal(),
		Status: model.TaskStatusRunning,
	})
	dispatcher.setCancelTerminal("task-running", model.TaskStatusSucceeded)
	dispatcher.failStatusOnCall("task-running", 2)
	status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-running/cancel", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("racing cancel = %d %s, want 200", status, raw)
	}
	racing := stage6Decode[ingest.TaskStatus](t, raw)
	if racing.Status == model.TaskStatusCanceled {
		t.Fatalf("racing cancel fabricated CANCELED: %+v", racing)
	}

	dispatcher.seedStatus(ingest.TaskStatus{
		TaskID: "task-queued", SpacePath: "/spacea", AuthorPrincipal: adminUserPrincipal(),
		Status: model.TaskStatusQueued,
	})
	status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-queued/cancel", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("queued cancel = %d %s, want 200", status, raw)
	}
	queued := stage6Decode[ingest.TaskStatus](t, raw)
	if queued.Status != model.TaskStatusCanceled {
		t.Fatalf("queued cancel status = %q, want CANCELED", queued.Status)
	}
}

func TestIngestAPI_CancelCatalogFailureNoExistenceLeak(t *testing.T) {
	t.Parallel()
	cluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatalf("NewMemCluster: %v", err)
	}
	t.Cleanup(func() {
		if err := cluster.WaitOutboxDrained(4 * time.Second); err != nil {
			t.Error(err)
		}
		if err := cluster.Close(); err != nil {
			t.Error(err)
		}
	})
	dispatcher := newFakeIngestDispatcher()
	invoker := &toggleCatalogInvoker{next: cluster.Invoker()}
	srv, err := server.NewServer(invoker, server.Options{
		IngestDispatcher:  dispatcher,
		EventPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	api := &testAPI{cluster: cluster, handler: srv.Handler()}
	setIngestAgentCeiling(t, api, ingest.IngestAgentID, domain.PermRead|domain.PermWrite, "/")
	createTestSpaces(t, api, adminHeaders(), "/spacea")

	dispatcher.seedStatus(ingest.TaskStatus{
		TaskID: "task-stored", SpacePath: "/spacea", AuthorPrincipal: adminUserPrincipal(),
		Status: model.TaskStatusQueued,
	})
	charlie := headersFor(protocol.PrincipalUser, "user:charlie")
	invoker.fail.Store(true)
	defer invoker.fail.Store(false)

	storedStatus, storedBody := api.do(t, http.MethodPost, ingestAPIPath+"/task-stored/cancel", charlie, nil)
	missingStatus, missingBody := api.do(t, http.MethodPost, ingestAPIPath+"/task-missing/cancel", charlie, nil)
	if storedStatus != http.StatusNotFound || missingStatus != http.StatusNotFound {
		t.Fatalf("cancel statuses = %d/%d, want 404/404 (bodies %s / %s)", storedStatus, missingStatus, storedBody, missingBody)
	}
	storedEnvelope := decodeIngestError(t, storedBody)
	missingEnvelope := decodeIngestError(t, missingBody)
	if storedEnvelope != missingEnvelope || storedEnvelope.Code != "NOT_FOUND" {
		t.Fatalf("cancel envelopes = %+v / %+v, want identical NOT_FOUND", storedEnvelope, missingEnvelope)
	}
	if ids := dispatcher.canceledIDs(); len(ids) != 0 {
		t.Fatalf("failed-closed cancel reached dispatcher: %v", ids)
	}
}

func TestIngestAPI_BlocksSSRFURLBeforeDispatch(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	blobs := newFakeIngestBlobs()
	api := newIngestAPI(t, dispatcher, blobs, nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")

	for _, rawURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1:8080/",
		"http://[::ffff:169.254.169.254]/",
		"file:///etc/passwd",
	} {
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
			map[string]any{"external_url": rawURL},
		))
		assertIngestError(t, status, raw, http.StatusBadRequest, server.ErrCodeForbiddenExternalURL)
	}
	if got := len(dispatcher.submissions()); got != 0 {
		t.Fatalf("SubmitIngest calls = %d, want 0 after SSRF rejection", got)
	}
}

func TestIngestAPI_BlocksCrossSpaceAndUnreadableBlobs(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	blobs := newFakeIngestBlobs()
	api := newIngestAPI(t, dispatcher, blobs, nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea", "/spacea/secret", "/spaceb", "/spacec")
	bob := headersFor(protocol.PrincipalUser, "user:bob")
	for _, space := range []string{"/spacea", "/spacea/secret", "/spaceb"} {
		grantTestPermission(t, api, adminHeaders(), space, "user:bob", int(domain.PermRead|domain.PermWrite))
	}
	blobs.add(blob.BlobMeta{BlobID: "blob-cross", SpacePath: "/spaceb", Visibility: domain.VisibilityInternal, Filename: "cross.md"})
	blobs.add(blob.BlobMeta{BlobID: "blob-child", SpacePath: "/spacea/secret", Visibility: domain.VisibilityInternal, Filename: "child.md"})
	blobs.add(blob.BlobMeta{BlobID: "blob-private", SpacePath: "/spacec", Visibility: domain.VisibilityInternal, Filename: "private.md"})

	status, raw := api.do(t, http.MethodPost, ingestAPIPath, bob, ingestSubmitPayload("/spacea",
		map[string]any{"blob_id": "blob-cross", "filename": "cross.md"},
	))
	assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")

	status, raw = api.do(t, http.MethodPost, ingestAPIPath, bob, ingestSubmitPayload("/spacea",
		map[string]any{"blob_id": "blob-child", "filename": "child.md"},
	))
	assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")

	status, raw = api.do(t, http.MethodPost, ingestAPIPath, bob, ingestSubmitPayload("/spacea",
		map[string]any{"blob_id": "blob-private", "filename": "private.md"},
	))
	assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")

	status, raw = api.do(t, http.MethodPost, ingestAPIPath, bob, ingestSubmitPayload("/spacea",
		map[string]any{"blob_id": "blob-missing", "filename": "missing.md"},
	))
	assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")

	if got := len(dispatcher.submissions()); got != 0 {
		t.Fatalf("SubmitIngest calls = %d, want 0 after attachment rejection", got)
	}
}

func TestIngestAPI_ServiceUnavailableAndReadOnlyAgent(t *testing.T) {
	t.Parallel()
	t.Run("nil dispatcher returns 503", func(t *testing.T) {
		api := newStage6APIWithOptions(t, server.Options{})
		createTestSpaces(t, api, adminHeaders(), "/spacea")
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
			map[string]any{"external_url": "https://93.184.216.34/a"},
		))
		assertIngestError(t, status, raw, http.StatusServiceUnavailable, server.ErrCodeNibUnavailable)
		status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/task-1", adminHeaders(), nil)
		assertIngestError(t, status, raw, http.StatusServiceUnavailable, server.ErrCodeNibUnavailable)
		status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-1/cancel", adminHeaders(), nil)
		assertIngestError(t, status, raw, http.StatusServiceUnavailable, server.ErrCodeNibUnavailable)
	})

	t.Run("read only space agent returns 403", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
		createTestSpaces(t, api, adminHeaders(), "/spacea")
		setIngestSpaceMode(t, api, "/spacea", "READ_ONLY")
		grantTestPermission(t, api, adminHeaders(), "/spacea", "user:alice", int(domain.PermRead|domain.PermWrite))
		setIngestAgentCeiling(t, api, "agent:bot", domain.PermRead|domain.PermWrite, "/")

		status, raw := api.do(t, http.MethodPost, ingestAPIPath, ingestAgentHeaders("agent:bot", "user:alice"),
			ingestSubmitPayload("/spacea", map[string]any{"external_url": "https://93.184.216.34/a"}))
		assertIngestError(t, status, raw, http.StatusForbidden, "AGENT_MODE_READ_ONLY")
		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("SubmitIngest calls = %d, want 0", got)
		}
	})
}

func TestIngestAPI_Adversarial(t *testing.T) {
	// Five-probe adversarial coverage map:
	//  1. sibling-method interference: "idor 404 and cancel 403 boundaries"
	//     (GET status vs POST cancel share authorization and cannot cross privilege).
	//  2. key/quota collisions: "sources bounds and exclusive fields",
	//     TestIngestAPI_IdempotentReplayReconcilesExactSpec, and
	//     TestIngestAPI_RejectsInvalidOverlayIdempotencyKeys.
	//  3. weak oracles: TestIngestAPI_SubmitStatusContractAlwaysQueued,
	//     TestIngestAPI_DispatcherErrorMapping, and
	//     TestIngestAPI_StatusProjectionReturnsTerminalState.
	//  4. fault-rollback pollution: "mixed batch ssrf never dispatches",
	//     TestIngestAPI_CancelCatalogFailureNoExistenceLeak, and
	//     TestIngestAPI_CancelNeverFabricatesTerminalState.
	//  5. in-memory seam bypass: TestIngestAPI_SubmitStatusAndCancelHappyPath
	//     (real multipart blob upload) and TestIngestAPI_WorkerAuthorizationPreflight.
	t.Parallel()
	t.Run("idor 404 and cancel 403 boundaries", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
		createTestSpaces(t, api, adminHeaders(), "/spacea", "/spaceb")
		setIngestSpaceMode(t, api, "/spacea", "REVIEW_REQUIRED")
		alice := headersFor(protocol.PrincipalUser, "user:alice")
		bob := headersFor(protocol.PrincipalUser, "user:bob")
		charlie := headersFor(protocol.PrincipalUser, "user:charlie")
		grantTestPermission(t, api, adminHeaders(), "/spacea", "user:alice", int(domain.PermRead|domain.PermWrite))
		grantTestPermission(t, api, adminHeaders(), "/spacea", "user:bob", int(domain.PermRead))
		status, raw := api.do(t, http.MethodPost, ingestAPIPath, alice, ingestSubmitPayload("/spacea",
			map[string]any{"external_url": "https://93.184.216.34/a"},
		))
		if status != http.StatusAccepted {
			t.Fatalf("submit = %d %s, want 202", status, raw)
		}

		// Readable non-author non-governor can observe but cannot cancel.
		status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/task-1", bob, nil)
		if status != http.StatusOK {
			t.Fatalf("bob status = %d %s, want 200", status, raw)
		}
		status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-1/cancel", bob, nil)
		assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeForbidden)
		if got := len(dispatcher.canceledIDs()); got != 0 {
			t.Fatalf("unauthorized cancel reached dispatcher: %v", dispatcher.canceledIDs())
		}

		// A caller without PermRead cannot enumerate existence via status or cancel.
		status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/task-1", charlie, nil)
		assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")
		status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-1/cancel", charlie, nil)
		assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")
		status, raw = api.do(t, http.MethodGet, ingestAPIPath+"/missing-task", charlie, nil)
		assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")

		// The admin governor (distinct from the alice author) may cancel the task.
		status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-1/cancel", adminHeaders(), nil)
		if status != http.StatusOK {
			t.Fatalf("governor cancel = %d %s, want 200", status, raw)
		}
		if ids := dispatcher.canceledIDs(); len(ids) != 1 || ids[0] != "task-1" {
			t.Fatalf("canceled ids = %v, want [task-1]", ids)
		}
	})

	t.Run("delegation recursion blocked for pure and bearer forms", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		store := newOverlayStore(t)
		api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), store)
		createTestSpaces(t, api, adminHeaders(), "/spacea")

		now := time.Now().UTC()
		issued, err := store.(collab.DelegationStore).CreateDelegation(context.Background(), collab.CreateDelegationRequest{
			OwnerUserID: "user:alice",
			AgentID:     "agent:bot",
			Scopes:      []collab.DelegationScope{collab.DelegationScopeDraftRead, collab.DelegationScopeDraftWrite},
			SpacePrefix: "/spacea",
			Now:         now,
			ExpiresAt:   now.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateDelegation: %v", err)
		}

		pureHeaders := map[string]string{server.HeaderDelegationToken: issued.Token}
		for _, req := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, ingestAPIPath, ingestSubmitPayload("/spacea", map[string]any{"external_url": "https://93.184.216.34/a"})},
			{http.MethodGet, ingestAPIPath + "/task-1", nil},
			{http.MethodPost, ingestAPIPath + "/task-1/cancel", nil},
		} {
			status, raw := api.do(t, req.method, req.path, pureHeaders, req.body)
			assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeForbidden)
		}

		delegationStore, _ := store.(collab.DelegationStore)
		bearerAPI := newStage6APIWithOptions(t, server.Options{
			IngestDispatcher: dispatcher,
			BlobStore:        newFakeIngestBlobs(),
			CollabStore:      store,
			DelegationStore:  delegationStore,
			Authenticator:    cli.NewBearerTokenAuthenticator("server-token"),
		})
		bearerHeaders := ingestAgentHeaders("agent:bot", "user:alice")
		bearerHeaders["Authorization"] = "Bearer server-token"
		bearerHeaders[server.HeaderDelegationToken] = issued.Token
		for _, req := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, ingestAPIPath, ingestSubmitPayload("/spacea", map[string]any{"external_url": "https://93.184.216.34/a"})},
			{http.MethodGet, ingestAPIPath + "/task-1", nil},
			{http.MethodPost, ingestAPIPath + "/task-1/cancel", nil},
		} {
			status, raw := bearerAPI.do(t, req.method, req.path, bearerHeaders, req.body)
			assertIngestError(t, status, raw, http.StatusForbidden, server.ErrCodeForbidden)
		}

		wrongBearer := ingestAgentHeaders("agent:bot", "user:alice")
		wrongBearer["Authorization"] = "Bearer wrong-token"
		wrongBearer[server.HeaderDelegationToken] = issued.Token
		status, raw := bearerAPI.do(t, http.MethodPost, ingestAPIPath, wrongBearer,
			ingestSubmitPayload("/spacea", map[string]any{"external_url": "https://93.184.216.34/a"}))
		assertIngestError(t, status, raw, http.StatusUnauthorized, "UNAUTHORIZED")

		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("delegated ingest dispatched a task: calls = %d", got)
		}
	})

	t.Run("sources bounds and exclusive fields", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		blobs := newFakeIngestBlobs()
		blobs.add(blob.BlobMeta{BlobID: "blob-ok", SpacePath: "/spacea", Visibility: domain.VisibilityInternal, Filename: "ok.md"})
		api := newIngestAPI(t, dispatcher, blobs, nil)
		createTestSpaces(t, api, adminHeaders(), "/spacea")

		cases := []struct {
			name    string
			payload map[string]any
		}{
			{"empty_sources", ingestSubmitPayload("/spacea")},
			{"too_many_sources", func() map[string]any {
				sources := make([]map[string]any, 0, 21)
				for i := range 21 {
					sources = append(sources, map[string]any{"external_url": fmt.Sprintf("https://93.184.216.34/%d", i)})
				}
				return ingestSubmitPayload("/spacea", sources...)
			}()},
			{"both_blob_and_url", ingestSubmitPayload("/spacea", map[string]any{
				"blob_id": "blob-ok", "filename": "ok.md", "external_url": "https://93.184.216.34/a",
			})},
			{"neither_blob_nor_url", ingestSubmitPayload("/spacea", map[string]any{"source_id": "s1"})},
			{"blob_without_filename", ingestSubmitPayload("/spacea", map[string]any{"blob_id": "blob-ok"})},
			{"filename_with_url", ingestSubmitPayload("/spacea", map[string]any{
				"filename": "ok.md", "external_url": "https://93.184.216.34/a",
			})},
			{"invalid_mode", map[string]any{
				"space_path": "/spacea", "mode": "INVALID", "sources": []map[string]any{{"external_url": "https://93.184.216.34/a"}},
			}},
		}
		for _, tc := range cases {
			status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), tc.payload)
			assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")
		}
		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("invalid source requests dispatched tasks: %d", got)
		}
	})

	t.Run("mixed batch ssrf never dispatches", func(t *testing.T) {
		dispatcher := newFakeIngestDispatcher()
		blobs := newFakeIngestBlobs()
		blobs.add(blob.BlobMeta{BlobID: "blob-ok", SpacePath: "/spacea", Visibility: domain.VisibilityInternal, Filename: "ok.md"})
		api := newIngestAPI(t, dispatcher, blobs, nil)
		createTestSpaces(t, api, adminHeaders(), "/spacea")

		status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
			map[string]any{"blob_id": "blob-ok", "filename": "ok.md"},
			map[string]any{"external_url": "http://169.254.169.254/latest/meta-data/"},
		))
		assertIngestError(t, status, raw, http.StatusBadRequest, server.ErrCodeForbiddenExternalURL)
		if got := len(dispatcher.submissions()); got != 0 {
			t.Fatalf("mixed SSRF batch dispatched a task: calls = %d", got)
		}
	})
}

func TestIngestAPI_DispatcherErrorMapping(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")
	setIngestSpaceMode(t, api, "/spacea", "REVIEW_REQUIRED")

	dispatcher.mu.Lock()
	dispatcher.submitErr = fmt.Errorf("%w: duplicate", ingest.ErrIngestIdempotencyConflict)
	dispatcher.mu.Unlock()
	status, raw := api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
		map[string]any{"external_url": "https://93.184.216.34/a"},
	))
	assertIngestError(t, status, raw, http.StatusConflict, "CONFLICT")

	dispatcher.mu.Lock()
	dispatcher.submitErr = fmt.Errorf("%w: bad mode", domain.ErrInvalidInput)
	dispatcher.mu.Unlock()
	status, raw = api.do(t, http.MethodPost, ingestAPIPath, adminHeaders(), ingestSubmitPayload("/spacea",
		map[string]any{"external_url": "https://93.184.216.34/a"},
	))
	assertIngestError(t, status, raw, http.StatusBadRequest, "INVALID_INPUT")

	dispatcher.mu.Lock()
	dispatcher.submitErr = nil
	dispatcher.statuses["task-404"] = ingest.TaskStatus{
		TaskID: "task-404", SpacePath: "/spacea",
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		Status:          model.TaskStatusQueued,
	}
	dispatcher.cancelErr = ingest.ErrIngestTaskNotFound
	dispatcher.mu.Unlock()
	status, raw = api.do(t, http.MethodPost, ingestAPIPath+"/task-404/cancel", adminHeaders(), nil)
	assertIngestError(t, status, raw, http.StatusNotFound, "NOT_FOUND")
}

func TestIngestAPI_StatusProjectionReturnsTerminalState(t *testing.T) {
	t.Parallel()
	dispatcher := newFakeIngestDispatcher()
	api := newIngestAPI(t, dispatcher, newFakeIngestBlobs(), nil)
	createTestSpaces(t, api, adminHeaders(), "/spacea")
	dispatcher.mu.Lock()
	dispatcher.statuses["task-failed"] = ingest.TaskStatus{
		TaskID: "task-failed", SpacePath: "/spacea",
		AuthorPrincipal: protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"},
		Status:          model.TaskStatusFailed,
		ErrorSummary:    "executor exited without credentials",
	}
	dispatcher.mu.Unlock()
	status, raw := api.do(t, http.MethodGet, ingestAPIPath+"/task-failed", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", status, raw)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(decoded["status"]) != `"FAILED"` {
		t.Fatalf("status field = %s", decoded["status"])
	}
	if string(decoded["error_summary"]) != `"executor exited without credentials"` {
		t.Fatalf("error_summary field = %s", decoded["error_summary"])
	}
}
