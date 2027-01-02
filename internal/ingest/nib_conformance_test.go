package ingest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lonegunmanb/sofa/nib/actor/registry"
	"github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/conformance"
	harnessruntime "github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/model"
	nibworker "github.com/lonegunmanb/sofa/nib/worker"
	nibexecutor "github.com/lonegunmanb/sofa/nib/worker/executor"

	"github.com/lonegunmanb/erya/internal/collab"
)

const (
	ingestConformanceProcessID     = "proc-ingest-conformance"
	ingestConformanceAppID         = "erya-ingest-conformance"
	ingestConformanceLeaseID       = "lease-ingest-conformance"
	ingestConformanceInteractionID = "ingest-conformance-interaction"
	ingestConformanceCleanupWait   = 5 * time.Second
	ingestConformanceTaskTimeout   = 30 * time.Second
)

var ingestConformanceSecretKeys = []string{
	"NIB_CONFORMANCE_TOKEN",
	"NIB_CONFORMANCE_API_KEY",
	"NIB_CONFORMANCE_SECRET",
}

// TestIngestExecutorNibConformance dogfoods nib/conformance.VerifyExecutor
// against the erya.ingest.v1 TaskExecutor through the real nib worker and
// harness launcher boundaries.
func TestIngestExecutorNibConformance(t *testing.T) {
	conformance.VerifyExecutor(t, newIngestConformanceExecutorFixture)
}

// TestIngestTerminalNotifierNibConformance dogfoods
// nib/conformance.VerifyTerminalNotifier against IngestDispatcher's terminal
// notification handler.
func TestIngestTerminalNotifierNibConformance(t *testing.T) {
	conformance.VerifyTerminalNotifier(t, newIngestConformanceNotifierFixture)
}

type ingestConformanceLockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *ingestConformanceLockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *ingestConformanceLockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

type ingestConformanceExecutorFixture struct {
	t       *testing.T
	tempDir string

	controlPlane *fakeControlPlane
	cpServer     *httptest.Server
	taskInput    json.RawMessage

	secretsExecutor *Executor

	// Interaction path: a real nib TaskWorker running a probe executor that
	// delegates Execute unchanged to the real ingest Executor and drives frames
	// from its own InteractiveExecutor adapter. The production Executor is
	// intentionally batch-only and does not implement InteractiveExecutor, so
	// the shared executor plugin reports ErrUnsupportedCapability for direct
	// interaction. Keeping the probe above the real Executor lets the test
	// exercise the real worker admission, task cancellation, and harness
	// opener/session lifecycle without claiming the batch plugin is interactive.
	interactionOnce sync.Once
	interactionErr  error
	interactionSrv  *httptest.Server
	interactionW    *nibworker.TaskWorker
	interaction     nibworker.InteractTaskReq
	startOnce       sync.Once
	startErr        error

	finishInteractionCh chan struct{}
	finishOnce          sync.Once
	harnessStarted      chan struct{}
	harnessStartedOnce  sync.Once
	taskDone            chan struct{}
	taskDoneOnce        sync.Once

	taskGoroutines        atomic.Int32
	interactionGoroutines atomic.Int32
	openerHandles         atomic.Int32
	sessionHandles        atomic.Int32

	// Secrets path: every valid execution gets a fresh real TaskWorker so the
	// same task identity can be replayed deterministically, while the actual
	// harness launcher runs the test binary as a gRPC plugin.
	secretsMu        sync.Mutex
	launchSeq        int
	launchCount      int
	lastChildEnvPath string

	logBuf ingestConformanceLockedBuffer
}

func newIngestConformanceExecutorFixture(t *testing.T) conformance.ExecutorFixture {
	t.Helper()
	f := newIngestConformanceExecutorState(t)
	return f.fixture()
}

func newIngestConformanceExecutorState(t *testing.T) *ingestConformanceExecutorFixture {
	t.Helper()
	cp := newFakeControlPlane(t)
	srv := cp.server()
	f := &ingestConformanceExecutorFixture{
		t:                   t,
		tempDir:             t.TempDir(),
		controlPlane:        cp,
		cpServer:            srv,
		finishInteractionCh: make(chan struct{}),
		harnessStarted:      make(chan struct{}),
		taskDone:            make(chan struct{}),
		interaction: nibworker.InteractTaskReq{
			TaskID:        executorTestSpec().TaskID,
			Generation:    1,
			Attempt:       1,
			LeaseID:       ingestConformanceLeaseID,
			ProcessID:     ingestConformanceProcessID,
			InteractionID: ingestConformanceInteractionID,
			Channel:       "ask",
			Method:        "ask",
			Payload:       json.RawMessage(`{"question":"conformance"}`),
			Stream:        true,
		},
	}
	payload, err := json.Marshal(IngestTaskPayload{
		Spec:            executorTestSpec(),
		ServerURL:       srv.URL,
		DelegationToken: testExecutorToken,
		Harness: HarnessConfig{
			BinPath: os.Args[0],
			WorkDir: f.tempDir,
		},
	})
	if err != nil {
		t.Fatalf("marshal conformance ingest payload: %v", err)
	}
	f.taskInput = payload
	f.secretsExecutor = NewExecutor(
		WithHTTPClient(srv.Client()),
		WithHarnessOpener(f.openRealHarness),
	)

	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&f.logBuf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
		f.finishInteraction()
		if f.interactionW != nil {
			f.interactionW.Stop()
		}
		if f.interactionSrv != nil {
			f.interactionSrv.Close()
		}
	})
	return f
}

func (f *ingestConformanceExecutorFixture) fixture() conformance.ExecutorFixture {
	return conformance.ExecutorFixture{
		InteractTask:      f.interactTask,
		Interaction:       f.interaction,
		FinishInteraction: f.finishInteraction,
		Resources:         f.resources,
		ExecuteTask:       f.executeTask,
		TaskInput:         bytes.Clone(f.taskInput),
		ChildLaunches:     f.childLaunches,
		ChildEnvironment:  f.childEnvironment,
		Logs:              f.logsSnapshot,
	}
}

// ---- Interaction conformance through the real nib TaskWorker ----

func (f *ingestConformanceExecutorFixture) ensureInteractionWorker() error {
	f.interactionOnce.Do(func() {
		realExecutor := NewExecutor(
			WithHTTPClient(f.cpServer.Client()),
			WithHarnessOpener(f.openBlockingHarness),
		)
		builtin := nibexecutor.NewBuiltinExecutor()
		probe := &ingestConformanceProbeExecutor{
			TaskExecutor: realExecutor,
			fixture:      f,
		}
		if err := builtin.Register(ExecutorName, probe); err != nil {
			f.interactionErr = err
			return
		}
		worker, err := nibworker.NewTaskWorker(nibworker.Options{
			ProcessID: ingestConformanceProcessID,
			AppID:     ingestConformanceAppID,
			Executors: builtin,
			Capacity:  nibworker.Capacity{MaxConcurrency: 4},
			Registry:  &ingestConformanceRegistryClient{},
			Tasks:     &ingestConformanceWorkerTaskClient{},
		})
		if err != nil {
			f.interactionErr = err
			return
		}
		f.interactionW = worker
		f.interactionSrv = httptest.NewServer(worker.Handler())
	})
	return f.interactionErr
}

type ingestConformanceProbeExecutor struct {
	nibexecutor.TaskExecutor
	fixture *ingestConformanceExecutorFixture
}

func (p *ingestConformanceProbeExecutor) Execute(
	ctx context.Context,
	assigned nibexecutor.AssignedTask,
	rt nibexecutor.Runtime,
) (nibexecutor.Outcome, error) {
	p.fixture.taskGoroutines.Add(1)
	defer func() {
		p.fixture.taskGoroutines.Add(-1)
		p.fixture.taskDoneOnce.Do(func() { close(p.fixture.taskDone) })
	}()
	return p.TaskExecutor.Execute(ctx, assigned, rt)
}

func (p *ingestConformanceProbeExecutor) Interact(
	ctx context.Context,
	req nibexecutor.InteractRequest,
	emit func(nibexecutor.InteractEvent) error,
) error {
	p.fixture.interactionGoroutines.Add(1)
	defer p.fixture.interactionGoroutines.Add(-1)
	select {
	case <-p.fixture.harnessStarted:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := emit(nibexecutor.InteractEvent{
		InteractionID: req.InteractionID,
		EventType:     "delta",
		PayloadJSON:   []byte(`"first"`),
	}); err != nil {
		return err
	}
	select {
	case <-p.fixture.finishInteractionCh:
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, event := range []nibexecutor.InteractEvent{
		{InteractionID: req.InteractionID, EventType: "delta", PayloadJSON: []byte(`"late one"`)},
		{InteractionID: req.InteractionID, EventType: "delta", PayloadJSON: []byte(`"late two"`)},
		{InteractionID: req.InteractionID, EventType: "completed", Terminal: true},
	} {
		if err := emit(event); err != nil {
			return err
		}
	}
	return nil
}

func (f *ingestConformanceExecutorFixture) ensureInteractionTask(ctx context.Context) error {
	if err := f.ensureInteractionWorker(); err != nil {
		return err
	}
	f.startOnce.Do(func() {
		startReq := nibworker.StartTaskReq{
			TaskID:     f.interaction.TaskID,
			Generation: f.interaction.Generation,
			Attempt:    f.interaction.Attempt,
			LeaseID:    f.interaction.LeaseID,
			LeaseKey:   "claim-" + f.interaction.LeaseID,
			ProcessID:  f.interaction.ProcessID,
			Spec: model.TaskSpec{
				TaskID:     f.interaction.TaskID,
				Generation: f.interaction.Generation,
				Executor:   ExecutorName,
				Payload:    bytes.Clone(f.taskInput),
			},
		}
		startCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		body, err := f.postWorkerJSON(startCtx, "/start_task", startReq)
		if err != nil {
			f.startErr = err
			return
		}
		var startResp nibworker.StartTaskResp
		if err := json.Unmarshal(body, &startResp); err != nil {
			f.startErr = fmt.Errorf("decode start_task response: %w", err)
			return
		}
		if !startResp.Accepted || startResp.Duplicate {
			f.startErr = fmt.Errorf("start_task was not accepted: %+v", startResp)
			return
		}
		timer := time.NewTimer(ingestConformanceCleanupWait)
		defer timer.Stop()
		select {
		case <-f.harnessStarted:
		case <-ctx.Done():
			f.startErr = ctx.Err()
		case <-timer.C:
			f.startErr = errors.New("interaction task did not start its harness within timeout")
		}
	})
	return f.startErr
}

func (f *ingestConformanceExecutorFixture) interactTask(
	ctx context.Context,
	caller *http.Client,
	req *nibworker.InteractTaskReq,
	emit func(nibexecutor.InteractEvent) error,
) (*nibworker.InteractTaskResp, error) {
	if req == nil {
		return nil, errors.New("interact request is required")
	}
	if err := f.ensureInteractionTask(ctx); err != nil {
		return nil, err
	}
	streamClient := &http.Client{Timeout: 0}
	if caller != nil {
		clone := *caller
		clone.Timeout = 0
		streamClient = &clone
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode interact request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, f.interactionSrv.URL+"/interact_task", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")

	finished := make(chan struct{})
	var abortOnce sync.Once
	abortTask := func() {
		abortOnce.Do(func() { _ = f.abortInteractionTask() })
	}
	go func() {
		select {
		case <-ctx.Done():
			abortTask()
		case <-finished:
		}
	}()
	defer close(finished)

	resp, err := streamClient.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			abortTask()
			if !f.waitForTaskCleanup() {
				return nil, errors.New("interaction task did not clean up after cancellation")
			}
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("POST interact_task: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if ctx.Err() != nil {
			abortTask()
			if !f.waitForTaskCleanup() {
				return nil, errors.New("interaction task did not clean up after cancellation")
			}
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("interact_task returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event nibexecutor.InteractEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, fmt.Errorf("decode interact_task event: %w", err)
		}
		if err := emit(event); err != nil {
			if ctx.Err() != nil {
				abortTask()
				if !f.waitForTaskCleanup() {
					return nil, errors.New("interaction task did not clean up after cancellation")
				}
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			abortTask()
			if !f.waitForTaskCleanup() {
				return nil, errors.New("interaction task did not clean up after cancellation")
			}
			return nil, ctx.Err()
		}
		return nil, err
	}
	if ctx.Err() != nil {
		abortTask()
		if !f.waitForTaskCleanup() {
			return nil, errors.New("interaction task did not clean up after cancellation")
		}
		return nil, ctx.Err()
	}
	if !f.waitForTaskCleanup() {
		return nil, errors.New("interaction task did not clean up after completion")
	}
	return &nibworker.InteractTaskResp{InteractionID: req.InteractionID}, nil
}

func (f *ingestConformanceExecutorFixture) postWorkerJSON(ctx context.Context, path string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.interactionSrv.URL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.interactionSrv.Client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (f *ingestConformanceExecutorFixture) abortInteractionTask() error {
	if f.interactionSrv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := f.postWorkerJSON(ctx, "/abort_task", nibworker.ControlTaskReq{
		TaskID:     f.interaction.TaskID,
		Generation: f.interaction.Generation,
		Attempt:    f.interaction.Attempt,
		LeaseID:    f.interaction.LeaseID,
		ProcessID:  f.interaction.ProcessID,
		Reason:     "conformance caller canceled interaction",
	})
	return err
}

func (f *ingestConformanceExecutorFixture) finishInteraction() {
	f.finishOnce.Do(func() { close(f.finishInteractionCh) })
}

func (f *ingestConformanceExecutorFixture) waitForTaskCleanup() bool {
	timer := time.NewTimer(ingestConformanceCleanupWait)
	defer timer.Stop()
	select {
	case <-f.taskDone:
		return true
	case <-timer.C:
		return false
	}
}

func (f *ingestConformanceExecutorFixture) resources() conformance.Resources {
	return conformance.Resources{
		Goroutines: int(f.taskGoroutines.Load() + f.interactionGoroutines.Load()),
		Handles:    int(f.openerHandles.Load() + f.sessionHandles.Load()),
	}
}

func (f *ingestConformanceExecutorFixture) openBlockingHarness(
	_ string,
	_ string,
	_ []string,
	_ harnessruntime.OpenerOptions,
) (harnessruntime.Opener, error) {
	f.openerHandles.Add(1)
	return &ingestConformanceBlockingOpener{fixture: f}, nil
}

type ingestConformanceBlockingOpener struct {
	fixture *ingestConformanceExecutorFixture
}

func (o *ingestConformanceBlockingOpener) Capabilities(context.Context) (harnessruntime.Capabilities, error) {
	return harnessruntime.Capabilities{HarnessName: "erya-conformance"}, nil
}

func (o *ingestConformanceBlockingOpener) Open(context.Context, harnessruntime.SessionConfig) (harnessruntime.Session, error) {
	o.fixture.sessionHandles.Add(1)
	return &ingestConformanceBlockingSession{fixture: o.fixture}, nil
}

func (o *ingestConformanceBlockingOpener) Close() error {
	o.fixture.openerHandles.Add(-1)
	return nil
}

type ingestConformanceBlockingSession struct {
	fixture *ingestConformanceExecutorFixture
}

func (s *ingestConformanceBlockingSession) ID() string { return "erya-conformance-session" }

func (s *ingestConformanceBlockingSession) RunTurn(
	ctx context.Context,
	_ string,
	_ func(harnessruntime.Event),
) (harnessruntime.TurnSummary, error) {
	s.fixture.harnessStartedOnce.Do(func() { close(s.fixture.harnessStarted) })
	select {
	case <-s.fixture.finishInteractionCh:
		return harnessruntime.TurnSummary{}, errors.New("conformance interaction finished")
	case <-ctx.Done():
		return harnessruntime.TurnSummary{}, ctx.Err()
	}
}

func (s *ingestConformanceBlockingSession) Abort(context.Context) error { return nil }
func (s *ingestConformanceBlockingSession) Resume(context.Context) error {
	return nil
}
func (s *ingestConformanceBlockingSession) ReadMCPResource(context.Context, string, string) ([]harnessruntime.MCPResourceContent, error) {
	return nil, nil
}
func (s *ingestConformanceBlockingSession) Close(context.Context) error {
	s.fixture.sessionHandles.Add(-1)
	return nil
}

// ---- Secrets and validation conformance through the real worker + launcher ----

func (f *ingestConformanceExecutorFixture) executeTask(
	ctx context.Context,
	raw json.RawMessage,
) (*task.TerminalReceipt, error) {
	assigned := nibexecutor.AssignedTask{
		TaskID:     executorTestSpec().TaskID,
		Generation: 1,
		Attempt:    1,
		LeaseID:    ingestConformanceLeaseID,
		Spec: model.TaskSpec{
			TaskID:     executorTestSpec().TaskID,
			Generation: 1,
			Executor:   ExecutorName,
			Payload:    bytes.Clone(raw),
		},
	}
	if _, _, _, err := decodeTaskForExecution(assigned, f.cpServer.Client()); err != nil {
		_, execErr := f.secretsExecutor.Execute(ctx, assigned, nil)
		return nil, execErr
	}
	return f.executeTaskThroughWorker(ctx, assigned)
}

func (f *ingestConformanceExecutorFixture) executeTaskThroughWorker(
	ctx context.Context,
	assigned nibexecutor.AssignedTask,
) (*task.TerminalReceipt, error) {
	completed := make(chan *task.CompleteTaskReq, 1)
	taskClient := &ingestConformanceCaptureTaskClient{completed: completed}
	execDone := make(chan struct{})
	tracked := &ingestConformanceTrackedExecutor{
		TaskExecutor: f.secretsExecutor,
		done:         func() { close(execDone) },
	}
	builtin := nibexecutor.NewBuiltinExecutor()
	if err := builtin.Register(ExecutorName, tracked); err != nil {
		return nil, err
	}
	worker, err := nibworker.NewTaskWorker(nibworker.Options{
		ProcessID: ingestConformanceProcessID,
		AppID:     ingestConformanceAppID,
		Executors: builtin,
		Capacity:  nibworker.Capacity{MaxConcurrency: 1},
		Registry:  &ingestConformanceRegistryClient{},
		Tasks:     taskClient,
	})
	if err != nil {
		return nil, err
	}
	defer worker.Stop()
	server := httptest.NewServer(worker.Handler())
	defer server.Close()

	startReq := nibworker.StartTaskReq{
		TaskID:     assigned.TaskID,
		Generation: assigned.Generation,
		Attempt:    assigned.Attempt,
		LeaseID:    assigned.LeaseID,
		LeaseKey:   "claim-" + assigned.LeaseID,
		ProcessID:  ingestConformanceProcessID,
		Spec:       assigned.Spec,
	}
	rawStart, err := json.Marshal(startReq)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/start_task", bytes.NewReader(rawStart))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("start_task returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var startResp nibworker.StartTaskResp
	if err := json.Unmarshal(body, &startResp); err != nil {
		return nil, fmt.Errorf("decode start_task response: %w", err)
	}
	if !startResp.Accepted || startResp.Duplicate {
		return nil, fmt.Errorf("start_task was not accepted: %+v", startResp)
	}

	var complete *task.CompleteTaskReq
	timer := time.NewTimer(ingestConformanceTaskTimeout)
	defer timer.Stop()
	select {
	case complete = <-completed:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("ingest worker task did not complete within timeout")
	}
	select {
	case <-execDone:
	case <-time.After(ingestConformanceCleanupWait):
		return nil, errors.New("ingest executor did not return after completion")
	}
	receipt := &task.TerminalReceipt{
		TaskID:        complete.TaskID,
		Generation:    complete.Generation,
		Status:        complete.Status,
		OutcomeDigest: complete.OutcomeDigest,
		ErrorMessage:  complete.ErrorMessage,
		ArtifactRefs:  append([]model.ArtifactRef(nil), complete.ArtifactRefs...),
		FinishedAt:    complete.FinishedAt,
	}
	if complete.Status == model.TaskStatusFailed {
		message := complete.ErrorMessage
		if message == "" {
			message = "ingest task failed"
		}
		return receipt, errors.New(message)
	}
	return receipt, nil
}

type ingestConformanceTrackedExecutor struct {
	nibexecutor.TaskExecutor
	done func()
}

func (e *ingestConformanceTrackedExecutor) Execute(
	ctx context.Context,
	assigned nibexecutor.AssignedTask,
	rt nibexecutor.Runtime,
) (nibexecutor.Outcome, error) {
	defer e.done()
	return e.TaskExecutor.Execute(ctx, assigned, rt)
}

func (f *ingestConformanceExecutorFixture) openRealHarness(
	_ string,
	workDir string,
	baseEnv []string,
	opts harnessruntime.OpenerOptions,
) (harnessruntime.Opener, error) {
	// Launch the re-exec child through nib's real host-plugin client while
	// preserving the exact production-sanitized baseEnv. Reapplying the
	// launcher's sanitizer here would mask a regression in the Executor's own
	// SanitizeHarnessBaseEnv boundary that this conformance probe must observe.
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve conformance child executable: %w", err)
	}
	f.secretsMu.Lock()
	f.launchSeq++
	launch := f.launchSeq
	outPath := filepath.Join(f.tempDir, fmt.Sprintf("child-env-%d.json", launch))
	inputPath := filepath.Join(f.tempDir, fmt.Sprintf("child-trusted-input-%d.json", launch))
	f.secretsMu.Unlock()

	trusted := make(map[string]string, len(ingestConformanceSecretKeys))
	for _, key := range ingestConformanceSecretKeys {
		if value := os.Getenv(key); value != "" {
			trusted[key] = value
		}
	}
	rawTrusted, err := json.Marshal(trusted)
	if err != nil {
		return nil, fmt.Errorf("encode conformance trusted input: %w", err)
	}
	if err := os.WriteFile(inputPath, rawTrusted, 0o600); err != nil {
		return nil, fmt.Errorf("write conformance trusted input: %w", err)
	}

	cmd := exec.Command(executable, "-test.run=^$")
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	cmd.Env = append(append([]string(nil), baseEnv...),
		ingestConformanceChildProbeEnv+"=1",
		ingestConformanceChildOutEnv+"="+outPath,
		ingestConformanceTrustedInEnv+"="+inputPath,
	)
	cfg := harnessruntime.NewClientConfig(opts)
	cfg.Cmd = cmd
	opener, err := harnessruntime.NewOpenerFromClientConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("launch conformance harness plugin: %w", err)
	}
	f.secretsMu.Lock()
	f.launchCount++
	f.lastChildEnvPath = outPath
	f.secretsMu.Unlock()
	return opener, nil
}

func (f *ingestConformanceExecutorFixture) childLaunches() int {
	f.secretsMu.Lock()
	defer f.secretsMu.Unlock()
	return f.launchCount
}

func (f *ingestConformanceExecutorFixture) childEnvironment() []string {
	f.secretsMu.Lock()
	path := f.lastChildEnvPath
	f.secretsMu.Unlock()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var env []string
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil
	}
	return env
}

func (f *ingestConformanceExecutorFixture) logsSnapshot() []byte {
	return f.logBuf.Bytes()
}

type ingestConformanceRegistryClient struct{}

func (c *ingestConformanceRegistryClient) RegisterProcess(
	context.Context,
	*registry.RegisterProcessReq,
) (*registry.RegisterProcessResp, error) {
	return &registry.RegisterProcessResp{
		Registered:          true,
		Status:              registry.StatusHealthy,
		HeartbeatIntervalMs: 1000,
	}, nil
}

func (c *ingestConformanceRegistryClient) Heartbeat(
	context.Context,
	*registry.HeartbeatReq,
) (*registry.HeartbeatResp, error) {
	return &registry.HeartbeatResp{Status: registry.StatusHealthy}, nil
}

func (c *ingestConformanceRegistryClient) ReportSuspect(
	context.Context,
	*registry.ReportSuspectReq,
) (*registry.ReportSuspectResp, error) {
	return &registry.ReportSuspectResp{Status: registry.StatusSuspect}, nil
}

type ingestConformanceWorkerTaskClient struct{}

func (c *ingestConformanceWorkerTaskClient) BindLease(
	_ context.Context,
	req *task.BindLeaseReq,
) (*task.BindLeaseResp, error) {
	return &task.BindLeaseResp{Accepted: true, Attempt: req.Attempt}, nil
}

func (c *ingestConformanceWorkerTaskClient) StartExecution(
	context.Context,
	*task.StartExecutionReq,
) (*task.StartExecutionResp, error) {
	return &task.StartExecutionResp{Accepted: true, Status: model.TaskStatusRunning}, nil
}

func (c *ingestConformanceWorkerTaskClient) Checkpoint(
	context.Context,
	*task.CheckpointReq,
) (*task.CheckpointResp, error) {
	return &task.CheckpointResp{Accepted: true}, nil
}

func (c *ingestConformanceWorkerTaskClient) CompleteTask(
	context.Context,
	*task.CompleteTaskReq,
) (*task.CompleteTaskResp, error) {
	return &task.CompleteTaskResp{Accepted: true, Terminal: true}, nil
}

func (c *ingestConformanceWorkerTaskClient) WaitForHuman(
	context.Context,
	*task.WaitForHumanReq,
) (*task.WaitForHumanResp, error) {
	return &task.WaitForHumanResp{Accepted: true, Status: model.TaskStatusWaitingHuman}, nil
}

func (c *ingestConformanceWorkerTaskClient) SubmitDecision(
	context.Context,
	*task.SubmitDecisionReq,
) (*task.SubmitDecisionResp, error) {
	return &task.SubmitDecisionResp{Accepted: true}, nil
}

func (c *ingestConformanceWorkerTaskClient) GetTask(
	context.Context,
	*task.GetTaskReq,
) (*task.GetTaskResp, error) {
	return &task.GetTaskResp{Found: true}, nil
}

type ingestConformanceCaptureTaskClient struct {
	ingestConformanceWorkerTaskClient
	completed chan *task.CompleteTaskReq
}

func (c *ingestConformanceCaptureTaskClient) CompleteTask(
	_ context.Context,
	req *task.CompleteTaskReq,
) (*task.CompleteTaskResp, error) {
	select {
	case c.completed <- req:
	default:
	}
	return &task.CompleteTaskResp{Accepted: true, Terminal: true}, nil
}

// ---- Terminal notifier conformance ----

func newIngestConformanceNotifierFixture(t *testing.T) conformance.NotifierFixture {
	t.Helper()
	f := newIngestConformanceNotifierState(t)
	return f.fixture()
}

type ingestConformanceNotifierFixture struct {
	t     *testing.T
	base  *dispatcherBase
	store *ingestConformanceRevocationStore
}

func newIngestConformanceNotifierState(t *testing.T) *ingestConformanceNotifierFixture {
	t.Helper()
	store := &ingestConformanceRevocationStore{counts: make(map[string]int)}
	base := newDispatcherBase(DispatcherOptions{Delegations: store})
	t.Cleanup(base.closeBase)
	return &ingestConformanceNotifierFixture{t: t, base: base, store: store}
}

func (f *ingestConformanceNotifierFixture) fixture() conformance.NotifierFixture {
	return conformance.NotifierFixture{
		Notify:   f.notify,
		Activate: f.activate,
		Snapshot: f.snapshot,
	}
}

func (f *ingestConformanceNotifierFixture) activate(owner model.OwnerRef, taskID string, generation uint64) {
	taskID = strings.TrimSpace(taskID)
	delegationID := "conformance-dlg-" + taskID
	f.store.ensure(delegationID)
	f.base.storeRecord(&taskRecord{
		taskID:       taskID,
		generation:   generation,
		owner:        owner,
		ownerUserID:  ingestConformanceOwnerUserID(owner),
		delegationID: delegationID,
		status:       model.TaskStatusRunning,
	})
}

func (f *ingestConformanceNotifierFixture) notify(receipt task.TerminalReceipt, owner model.OwnerRef) {
	f.base.notifyTerminal(receipt, owner)
}

func (f *ingestConformanceNotifierFixture) snapshot(owner model.OwnerRef) map[string]conformance.TaskObservation {
	f.base.wg.Wait()
	f.base.mu.Lock()
	defer f.base.mu.Unlock()
	out := make(map[string]conformance.TaskObservation)
	for taskID, rec := range f.base.records {
		if rec == nil || !sameOwnerIdentity(rec.owner, owner) {
			continue
		}
		status := rec.status
		if status == "" {
			status = model.TaskStatusRunning
		}
		out[taskID] = conformance.TaskObservation{
			Generation:      rec.generation,
			Status:          status,
			TerminalEffects: f.store.count(rec.delegationID),
		}
	}
	return out
}

func ingestConformanceOwnerUserID(owner model.OwnerRef) string {
	return strings.Join([]string{owner.Namespace, owner.Kind, owner.ID, owner.SubID}, "/")
}

type ingestConformanceRevocationStore struct {
	collab.DelegationStore
	mu     sync.Mutex
	counts map[string]int
}

func (s *ingestConformanceRevocationStore) ensure(delegationID string) {
	s.mu.Lock()
	if _, ok := s.counts[delegationID]; !ok {
		s.counts[delegationID] = 0
	}
	s.mu.Unlock()
}

func (s *ingestConformanceRevocationStore) count(delegationID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[delegationID]
}

func (s *ingestConformanceRevocationStore) RevokeDelegation(
	_ context.Context,
	ownerUserID string,
	delegationID string,
	revokedAt time.Time,
) (collab.DelegationCredential, error) {
	s.mu.Lock()
	s.counts[delegationID]++
	s.mu.Unlock()
	return collab.DelegationCredential{
		DelegationID: delegationID,
		OwnerUserID:  ownerUserID,
		RevokedAt:    &revokedAt,
	}, nil
}
