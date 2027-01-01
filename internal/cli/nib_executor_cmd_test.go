package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/lonegunmanb/sofa/nib/worker/executor"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	nibTestHelperEnv   = "ERYA_NIB_EXECUTOR_TEST_HELPER"
	nibTestMarkerEnv   = "ERYA_NIB_EXECUTOR_TEST_MARKER"
	nibTestReadyEnv    = "ERYA_NIB_EXECUTOR_TEST_READY"
	nibTestHelperRun   = "^TestNibExecutor_HelperProcess$"
	nibTestRuntimeWait = 3 * time.Second
)

type nibTestExecutorFunc func(context.Context, executor.AssignedTask, executor.Runtime) (executor.Outcome, error)

func (f nibTestExecutorFunc) Execute(ctx context.Context, task executor.AssignedTask, rt executor.Runtime) (executor.Outcome, error) {
	return f(ctx, task, rt)
}

type nibTestRuntimeServer struct {
	nibexecutorv1.UnimplementedRuntimeServiceServer

	mu       sync.Mutex
	events   []*nibexecutorv1.EmitEventRequest
	eventsCh chan *nibexecutorv1.EmitEventRequest
	server   *grpc.Server
	listener net.Listener
	stopOnce sync.Once
}

func startNibTestRuntimeServer(t *testing.T) (string, *nibTestRuntimeServer) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock runtime: %v", err)
	}
	state := &nibTestRuntimeServer{
		eventsCh: make(chan *nibexecutorv1.EmitEventRequest, 16),
		server:   grpc.NewServer(),
		listener: listener,
	}
	nibexecutorv1.RegisterRuntimeServiceServer(state.server, state)
	go func() {
		_ = state.server.Serve(listener)
	}()
	t.Cleanup(state.stop)
	return "tcp://" + listener.Addr().String(), state
}

func (s *nibTestRuntimeServer) EmitEvent(_ context.Context, req *nibexecutorv1.EmitEventRequest) (*nibexecutorv1.EmitEventResponse, error) {
	clone := &nibexecutorv1.EmitEventRequest{
		Type:              req.GetType(),
		Payload:           append([]byte(nil), req.GetPayload()...),
		CreatedAtUnixNano: req.GetCreatedAtUnixNano(),
	}
	s.mu.Lock()
	s.events = append(s.events, clone)
	s.mu.Unlock()
	select {
	case s.eventsCh <- clone:
	default:
	}
	return &nibexecutorv1.EmitEventResponse{}, nil
}

func (s *nibTestRuntimeServer) stop() {
	s.stopOnce.Do(func() {
		s.server.Stop()
		_ = s.listener.Close()
	})
}

func (s *nibTestRuntimeServer) eventCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

type nibTestServer struct {
	t        *testing.T
	endpoint nibEndpoint
	conn     *grpc.ClientConn
	client   nibexecutorv1.ExecutorPluginClient
	cancel   context.CancelFunc
	done     chan error
	stopOnce sync.Once
}

func startNibTestExecutor(t *testing.T, endpointRaw string, factory func() executor.TaskExecutor) *nibTestServer {
	t.Helper()
	t.Setenv(nibExecutorEndpointEnv, endpointRaw)
	addrCh := make(chan string, 1)
	rt := newRuntime(WithOnListening(func(addr string) {
		select {
		case addrCh <- addr:
		default:
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	cmd := newNibExecutorCmdWithFactory(rt, factory)
	cmd.SetContext(ctx)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	go func() {
		done <- cmd.ExecuteContext(ctx)
	}()

	endpointRaw = strings.TrimSpace(endpointRaw)
	if endpointRaw == "tcp://127.0.0.1:0" {
		select {
		case addr := <-addrCh:
			endpointRaw = "tcp://" + addr
		case err := <-done:
			cancel()
			t.Fatalf("nib-executor exited before listening: %v", err)
		case <-time.After(nibTestRuntimeWait):
			cancel()
			t.Fatalf("nib-executor did not report listening address")
		}
	}
	endpoint, err := parseNibEndpoint(endpointRaw, false)
	if err != nil {
		cancel()
		t.Fatalf("parse test endpoint: %v", err)
	}
	conn, client := waitForNibTestPlugin(t, endpoint, nibTestRuntimeWait, done)
	server := &nibTestServer{
		t:        t,
		endpoint: endpoint,
		conn:     conn,
		client:   client,
		cancel:   cancel,
		done:     done,
	}
	t.Cleanup(server.stop)
	return server
}

func waitForNibTestPlugin(
	t *testing.T,
	endpoint nibEndpoint,
	timeout time.Duration,
	done <-chan error,
) (*grpc.ClientConn, nibexecutorv1.ExecutorPluginClient) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("nib-executor exited before handshake completed: %v", err)
		default:
		}
		conn, err := dialNibEndpoint(endpoint)
		if err != nil {
			lastErr = err
			time.Sleep(10 * time.Millisecond)
			continue
		}
		client := nibexecutorv1.NewExecutorPluginClient(conn)
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		resp, err := client.Handshake(ctx, &nibexecutorv1.HandshakeRequest{ProtocolVersion: nibExecutorProtocolVersion})
		cancel()
		if err == nil && resp.GetProtocolVersion() == nibExecutorProtocolVersion {
			return conn, client
		}
		lastErr = err
		_ = conn.Close()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nib-executor endpoint %s did not become ready: %v", endpoint.String(), lastErr)
	return nil, nil
}

func (s *nibTestServer) stop() {
	s.stopOnce.Do(func() {
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.cancel()
		select {
		case err := <-s.done:
			if err != nil {
				s.t.Errorf("nib-executor exited with error: %v", err)
			}
		case <-time.After(nibExecutorShutdownTimeout):
			s.t.Errorf("nib-executor did not stop within %s", nibExecutorShutdownTimeout)
		}
		if s.endpoint.network == "unix" {
			if _, err := os.Stat(s.endpoint.address); !errors.Is(err, os.ErrNotExist) {
				s.t.Errorf("unix socket %s was not removed after shutdown: %v", s.endpoint.address, err)
			}
		}
	})
}

func nibTestSpecJSON(t *testing.T, taskID, executorName string, payload json.RawMessage) []byte {
	t.Helper()
	raw, err := json.Marshal(model.TaskSpec{
		TaskID:   taskID,
		Executor: executorName,
		Payload:  payload,
	})
	if err != nil {
		t.Fatalf("marshal task spec: %v", err)
	}
	return raw
}

func nibTestExecuteRequest(taskID string, specJSON []byte, runtimeEndpoint string) *nibexecutorv1.ExecuteRequest {
	return &nibexecutorv1.ExecuteRequest{
		Task: &nibexecutorv1.AssignedTask{
			TaskId:             taskID,
			SpecJson:           specJSON,
			Generation:         3,
			Attempt:            1,
			LeaseId:            "lease-" + taskID,
			LeaseKey:           "lease-key-" + taskID,
			ProcessId:          "proc-1",
			AppId:              "app-1",
			CheckpointSeq:      7,
			CheckpointDigest:   "checkpoint-digest",
			CheckpointBlobKey:  "checkpoint-blob",
			DecisionAnswerJson: []byte(`{"answer":true}`),
			LastAttemptReason:  "retry reason",
		},
		RuntimeEndpoint: runtimeEndpoint,
	}
}

type nibTestExecuteResult struct {
	progresses      []string
	progressTaskIDs []string
	outcome         *nibexecutorv1.Outcome
	err             error
}

func nibTestDrainExecute(t *testing.T, stream nibexecutorv1.ExecutorPlugin_ExecuteClient) nibTestExecuteResult {
	t.Helper()
	result := nibTestExecuteResult{}
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return result
		}
		if err != nil {
			result.err = err
			return result
		}
		if progress := event.GetProgress(); progress != nil {
			result.progresses = append(result.progresses, progress.GetMessage())
			result.progressTaskIDs = append(result.progressTaskIDs, progress.GetTaskId())
		}
		if outcome := event.GetOutcome(); outcome != nil {
			if result.outcome != nil {
				t.Errorf("received duplicate terminal outcome")
			}
			result.outcome = outcome
		}
	}
}

func nibTestWaitEvent(t *testing.T, state *nibTestRuntimeServer, wantType string) *nibexecutorv1.EmitEventRequest {
	t.Helper()
	timer := time.NewTimer(nibTestRuntimeWait)
	defer timer.Stop()
	for {
		select {
		case event := <-state.eventsCh:
			if event.GetType() == wantType {
				return event
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for runtime event %q", wantType)
		}
	}
}

func nibTestContainsProgress(progresses []string, needle string) bool {
	for _, progress := range progresses {
		if strings.Contains(progress, needle) {
			return true
		}
	}
	return false
}

func TestNibExecutor_HandshakeAdvertisesEryaIngestV1ProtocolV2(t *testing.T) {
	root := NewRootCmd()
	command, _, err := root.Find([]string{"nib-executor"})
	if err != nil || command == nil || command.Name() != "nib-executor" || !command.Hidden {
		t.Fatalf("nib-executor command not registered hidden: command=%v err=%v", command, err)
	}
	if strings.Contains(root.UsageString(), "nib-executor") {
		t.Fatalf("hidden nib-executor command leaked into root usage")
	}

	t.Setenv(nibExecutorEndpointEnv, "tcp://127.0.0.1:0")
	t.Setenv("ERYA_SERVER", "://not-a-valid-server-url")
	t.Setenv("ERYA_IDENTITY", "bad\nidentity")
	addrCh := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	stopped := false
	go func() {
		done <- ExecuteContext(
			ctx,
			[]string{"nib-executor"},
			strings.NewReader(""),
			io.Discard,
			io.Discard,
			WithOnListening(func(addr string) {
				select {
				case addrCh <- addr:
				default:
				}
			}),
		)
	}()
	defer func() {
		cancel()
		if !stopped {
			select {
			case err := <-done:
				_ = err
			case <-time.After(nibExecutorShutdownTimeout):
			}
		}
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case err := <-done:
		t.Fatalf("nib-executor exited before listening: %v", err)
	case <-time.After(nibTestRuntimeWait):
		t.Fatal("nib-executor did not report listening address")
	}
	endpoint, err := parseNibEndpoint("tcp://"+addr, false)
	if err != nil {
		t.Fatalf("parse bound endpoint: %v", err)
	}
	conn, client := waitForNibTestPlugin(t, endpoint, nibTestRuntimeWait, done)
	defer func() { _ = conn.Close() }()

	resp, err := client.Handshake(context.Background(), &nibexecutorv1.HandshakeRequest{ProtocolVersion: nibExecutorProtocolVersion})
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if resp.GetProtocolVersion() != 2 {
		t.Fatalf("ProtocolVersion = %d, want 2", resp.GetProtocolVersion())
	}
	if resp.GetPluginName() != nibExecutorPluginName {
		t.Fatalf("PluginName = %q, want %q", resp.GetPluginName(), nibExecutorPluginName)
	}
	if strings.TrimSpace(resp.GetPluginVersion()) == "" {
		t.Fatal("PluginVersion is empty")
	}
	foundIngest := false
	for _, name := range resp.GetSupportedExecutors() {
		if name == ingest.ExecutorName {
			foundIngest = true
		}
	}
	if !foundIngest {
		t.Fatalf("SupportedExecutors = %v, want %q", resp.GetSupportedExecutors(), ingest.ExecutorName)
	}
	if _, err := client.Handshake(context.Background(), &nibexecutorv1.HandshakeRequest{ProtocolVersion: 1}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Handshake protocol v1 code = %v, want FailedPrecondition", status.Code(err))
	}

	cancel()
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatalf("nib-executor shutdown error: %v", err)
		}
	case <-time.After(nibExecutorShutdownTimeout):
		t.Fatal("nib-executor did not stop after context cancellation")
	}
	if check, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
		_ = check.Close()
		t.Fatal("tcp listener still accepting connections after shutdown")
	}
}

func TestNibExecutor_ExecuteStreamsEventsAndDelegatesToIngestExecutor(t *testing.T) {
	runtimeEndpoint, runtimeState := startNibTestRuntimeServer(t)
	gotTask := make(chan executor.AssignedTask, 1)
	factory := func() executor.TaskExecutor {
		return nibTestExecutorFunc(func(ctx context.Context, task executor.AssignedTask, rt executor.Runtime) (executor.Outcome, error) {
			select {
			case gotTask <- task:
			default:
			}
			if executor.IsNilCapability(rt) || executor.IsNilCapability(rt.Events()) {
				return executor.Outcome{}, errors.New("reverse runtime event sink is missing")
			}
			if err := rt.Events().Emit(ctx, executor.Event{
				Type:      "ingest.fixture.progress",
				Payload:   json.RawMessage(`{"step":1}`),
				CreatedAt: time.Now().UTC(),
			}); err != nil {
				return executor.Outcome{}, err
			}
			return executor.Outcome{
				Status:        model.TaskStatusSucceeded,
				OutcomeDigest: "outcome-digest-1",
				ArtifactRefs: []model.ArtifactRef{{
					Name:      "report.md",
					BlobKey:   "blobs/report",
					Digest:    "sha256:abc",
					SizeBytes: 42,
				}},
				FinishedAt: time.Now().UTC(),
			}, nil
		})
	}
	server := startNibTestExecutor(t, "tcp://127.0.0.1:0", factory)
	specJSON := nibTestSpecJSON(t, "task-happy", ingest.ExecutorName, json.RawMessage(`{"fixture":true}`))
	req := nibTestExecuteRequest("task-happy", specJSON, runtimeEndpoint)
	stream, err := server.client.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	result := nibTestDrainExecute(t, stream)
	if result.err != nil {
		t.Fatalf("Execute stream: %v", result.err)
	}
	if result.outcome == nil {
		t.Fatal("Execute stream did not deliver a terminal outcome")
	}
	if result.outcome.GetStatus() != string(model.TaskStatusSucceeded) {
		t.Fatalf("outcome status = %q, want %q", result.outcome.GetStatus(), model.TaskStatusSucceeded)
	}
	if result.outcome.GetOutcomeDigest() != "outcome-digest-1" {
		t.Fatalf("outcome digest = %q", result.outcome.GetOutcomeDigest())
	}
	if result.outcome.GetFinishedAtUnixNano() <= 0 {
		t.Fatalf("outcome finished_at_unix_nano = %d", result.outcome.GetFinishedAtUnixNano())
	}
	if !nibTestContainsProgress(result.progresses, "ingest.fixture.progress") {
		t.Fatalf("progresses = %v, want ingest.fixture.progress", result.progresses)
	}
	if len(result.progressTaskIDs) == 0 {
		t.Fatal("progress events did not carry task_id")
	}
	for _, taskID := range result.progressTaskIDs {
		if taskID != "task-happy" {
			t.Fatalf("progress task_id = %q, want task-happy", taskID)
		}
	}
	refs := result.outcome.GetArtifactRefs()
	if len(refs) != 1 || refs[0].GetName() != "report.md" || refs[0].GetBlobKey() != "blobs/report" || refs[0].GetDigest() != "sha256:abc" || refs[0].GetSizeBytes() != 42 {
		t.Fatalf("artifact refs = %+v", refs)
	}

	select {
	case task := <-gotTask:
		if task.TaskID != "task-happy" || task.Generation != 3 || task.Attempt != 1 || task.LeaseID != "lease-task-happy" {
			t.Fatalf("assigned identity = %+v", task)
		}
		if task.Spec.Executor != ingest.ExecutorName || string(task.Spec.Payload) != `{"fixture":true}` {
			t.Fatalf("assigned spec = %+v", task.Spec)
		}
		if task.CheckpointSeq != 7 || task.CheckpointDigest != "checkpoint-digest" || task.CheckpointBlobKey != "checkpoint-blob" {
			t.Fatalf("checkpoint metadata = %+v", task)
		}
		if string(task.DecisionAnswer) != `{"answer":true}` || task.LastAttemptReason != "retry reason" {
			t.Fatalf("decision/retry metadata = %+v", task)
		}
	case <-time.After(nibTestRuntimeWait):
		t.Fatal("fake executor did not receive the task")
	}

	event := nibTestWaitEvent(t, runtimeState, "ingest.fixture.progress")
	if string(event.GetPayload()) != `{"step":1}` {
		t.Fatalf("runtime event payload = %q", event.GetPayload())
	}
	if event.GetCreatedAtUnixNano() <= 0 {
		t.Fatalf("runtime event created_at_unix_nano = %d", event.GetCreatedAtUnixNano())
	}
}

func TestNibExecutor_ExecuteDelegatesToRealIngestExecutor(t *testing.T) {
	runtimeEndpoint, runtimeState := startNibTestRuntimeServer(t)
	server := startNibTestExecutor(t, "tcp://127.0.0.1:0", nil)
	specJSON := nibTestSpecJSON(t, "task-real", ingest.ExecutorName, json.RawMessage(`[]`))
	stream, err := server.client.Execute(context.Background(), nibTestExecuteRequest("task-real", specJSON, runtimeEndpoint))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	result := nibTestDrainExecute(t, stream)
	if result.err != nil {
		t.Fatalf("Execute stream: %v", result.err)
	}
	if result.outcome == nil || result.outcome.GetStatus() != string(model.TaskStatusFailed) {
		t.Fatalf("outcome = %v, want FAILED", result.outcome)
	}
	if !nibTestContainsProgress(result.progresses, "ingest task payload must be a JSON object") {
		t.Fatalf("progresses = %v, want ingest payload failure message", result.progresses)
	}
	if runtimeState.eventCount() != 0 {
		t.Fatalf("runtime events = %d, want 0 for invalid payload", runtimeState.eventCount())
	}
}

func TestNibExecutor_InvalidOutcomeStatusBecomesFailed(t *testing.T) {
	runtimeEndpoint, _ := startNibTestRuntimeServer(t)
	server := startNibTestExecutor(t, "tcp://127.0.0.1:0", func() executor.TaskExecutor {
		return nibTestExecutorFunc(func(context.Context, executor.AssignedTask, executor.Runtime) (executor.Outcome, error) {
			return executor.Outcome{}, nil
		})
	})
	specJSON := nibTestSpecJSON(t, "task-invalid-outcome", ingest.ExecutorName, json.RawMessage(`{}`))
	stream, err := server.client.Execute(context.Background(), nibTestExecuteRequest("task-invalid-outcome", specJSON, runtimeEndpoint))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	result := nibTestDrainExecute(t, stream)
	if result.err != nil {
		t.Fatalf("Execute stream: %v", result.err)
	}
	if result.outcome == nil || result.outcome.GetStatus() != string(model.TaskStatusFailed) {
		t.Fatalf("outcome = %v, want FAILED", result.outcome)
	}
	if !nibTestContainsProgress(result.progresses, "invalid outcome status") {
		t.Fatalf("progresses = %v, want invalid outcome status diagnostic", result.progresses)
	}
}

func TestNibExecutor_DefaultFactoryReturnsIngestExecutor(t *testing.T) {
	if _, ok := defaultNibExecutorFactory().(*ingest.Executor); !ok {
		t.Fatalf("default factory returned %T, want *ingest.Executor", defaultNibExecutorFactory())
	}
}

func TestNibExecutor_InteractReturnsUnimplemented(t *testing.T) {
	socketDir := t.TempDir()
	socketPath := filepath.Join(socketDir, "nib.sock")
	server := startNibTestExecutor(t, "unix://"+socketPath, nil)
	if _, err := os.Stat(socketPath); err != nil {
		t.Fatalf("unix socket was not created: %v", err)
	}
	stream, err := server.client.Interact(context.Background(), &nibexecutorv1.InteractRequest{
		TaskId: "task-1",
		Method: "ask",
	})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("Interact code = %v, want Unimplemented (err=%v)", status.Code(err), err)
	}
	server.stop()
}

func TestNibExecutor_RejectsMissingOrInvalidEndpointEnv(t *testing.T) {
	t.Setenv("ERYA_SERVER", "://not-a-valid-server-url")
	tests := []struct {
		name string
		raw  string
	}{
		{name: "missing", raw: ""},
		{name: "whitespace", raw: "   "},
		{name: "invalid scheme", raw: "http://127.0.0.1:9000"},
		{name: "relative unix", raw: "unix://relative.sock"},
		{name: "non loopback tcp", raw: "tcp://0.0.0.0:9000"},
		{name: "tcp missing port", raw: "tcp://127.0.0.1"},
		{name: "tcp invalid port", raw: "tcp://127.0.0.1:70000"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(nibExecutorEndpointEnv, test.raw)
			result := runCLI(t, []string{"nib-executor"})
			if result.code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (stderr=%q err=%v)", result.code, ExitUsage, result.stderr, result.err)
			}
			if !strings.Contains(result.stderr, nibExecutorEndpointEnv) {
				t.Fatalf("stderr = %q, want endpoint env name", result.stderr)
			}
		})
	}
}

func TestNibExecutor_ParseEndpoint(t *testing.T) {
	valid := []struct {
		raw          string
		allowPort0   bool
		wantNetwork  string
		wantAddress  string
		wantEndpoint string
	}{
		{raw: "unix:///tmp/nib.sock", allowPort0: false, wantNetwork: "unix", wantAddress: "/tmp/nib.sock", wantEndpoint: "unix:///tmp/nib.sock"},
		{raw: "tcp://127.0.0.1:0", allowPort0: true, wantNetwork: "tcp", wantAddress: "127.0.0.1:0", wantEndpoint: "tcp://127.0.0.1:0"},
		{raw: "tcp://127.0.0.1:8080", allowPort0: false, wantNetwork: "tcp", wantAddress: "127.0.0.1:8080", wantEndpoint: "tcp://127.0.0.1:8080"},
		{raw: "tcp://[::1]:8080", allowPort0: false, wantNetwork: "tcp", wantAddress: "[::1]:8080", wantEndpoint: "tcp://[::1]:8080"},
		{raw: "tcp://localhost:8080", allowPort0: false, wantNetwork: "tcp", wantAddress: "localhost:8080", wantEndpoint: "tcp://localhost:8080"},
	}
	for _, test := range valid {
		endpoint, err := parseNibEndpoint(test.raw, test.allowPort0)
		if err != nil {
			t.Fatalf("parseNibEndpoint(%q): %v", test.raw, err)
		}
		if endpoint.network != test.wantNetwork || endpoint.address != test.wantAddress || endpoint.String() != test.wantEndpoint {
			t.Fatalf("parseNibEndpoint(%q) = %+v, want network=%q address=%q endpoint=%q", test.raw, endpoint, test.wantNetwork, test.wantAddress, test.wantEndpoint)
		}
	}
	invalid := []struct {
		raw        string
		allowPort0 bool
	}{
		{raw: ""},
		{raw: "unix://relative.sock"},
		{raw: "unix:///"},
		{raw: "tcp://127.0.0.1:0", allowPort0: false},
		{raw: "tcp://0.0.0.0:9000"},
		{raw: "tcp://[2001:db8::1]:9000"},
		{raw: "tcp://127.0.0.1"},
		{raw: "tcp://127.0.0.1:not-a-port"},
		{raw: "tcp://127.0.0.1:65536"},
		{raw: "http://127.0.0.1:9000"},
		{raw: "pipe://nib"},
	}
	for _, test := range invalid {
		if endpoint, err := parseNibEndpoint(test.raw, test.allowPort0); err == nil {
			t.Fatalf("parseNibEndpoint(%q, allowPort0=%v) = %+v, want error", test.raw, test.allowPort0, endpoint)
		}
	}
}

func TestNibExecutor_OverlappingLeaseCleanupPreservesNewLease(t *testing.T) {
	type leaseRegistration struct {
		id     uint64
		ctx    context.Context
		cancel *atomic.Int32
	}
	registerLease := func(t *testing.T, p *nibExecutorPlugin, taskID, leaseID string) leaseRegistration {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		id := p.registerTask(taskID, leaseID, func() {
			calls.Add(1)
			cancel()
		})
		t.Cleanup(cancel)
		return leaseRegistration{id: id, ctx: ctx, cancel: &calls}
	}
	controls := []struct {
		name string
		call func(p *nibExecutorPlugin, taskID, leaseID string) (bool, error)
	}{
		{
			name: "cancel",
			call: func(p *nibExecutorPlugin, taskID, leaseID string) (bool, error) {
				resp, err := p.Cancel(context.Background(), &nibexecutorv1.CancelRequest{
					TaskId:  taskID,
					LeaseId: leaseID,
					Reason:  "overlapping lease control",
				})
				if err != nil {
					return false, err
				}
				return resp.GetAccepted(), nil
			},
		},
		{
			name: "pause",
			call: func(p *nibExecutorPlugin, taskID, leaseID string) (bool, error) {
				resp, err := p.Pause(context.Background(), &nibexecutorv1.PauseRequest{
					TaskId:  taskID,
					LeaseId: leaseID,
					Reason:  "overlapping lease control",
				})
				if err != nil {
					return false, err
				}
				return resp.GetAccepted(), nil
			},
		},
	}
	for _, control := range controls {
		t.Run(control.name+" lease-B survives lease-A cleanup", func(t *testing.T) {
			p := newNibExecutorPlugin(nil, nil)
			leaseA := registerLease(t, p, "task-1", "lease-A")
			leaseB := registerLease(t, p, "task-1", "lease-B")
			if leaseA.id == leaseB.id {
				t.Fatalf("overlapping registrations share execution id %d", leaseA.id)
			}

			p.unregisterTask("task-1", leaseA.id)

			accepted, err := control.call(p, "task-1", "lease-A")
			if err != nil {
				t.Fatalf("%s(lease-A): %v", control.name, err)
			}
			if accepted {
				t.Fatalf("%s(lease-A) accepted after lease-A cleanup", control.name)
			}
			if leaseB.ctx.Err() != nil || leaseB.cancel.Load() != 0 {
				t.Fatalf("%s(lease-A) canceled lease-B: err=%v calls=%d", control.name, leaseB.ctx.Err(), leaseB.cancel.Load())
			}

			accepted, err = control.call(p, "task-1", "lease-B")
			if err != nil {
				t.Fatalf("%s(lease-B): %v", control.name, err)
			}
			if !accepted {
				t.Fatalf("%s(lease-B) rejected after lease-A cleanup", control.name)
			}
			if !errors.Is(leaseB.ctx.Err(), context.Canceled) || leaseB.cancel.Load() != 1 {
				t.Fatalf("%s(lease-B) did not cancel lease-B: err=%v calls=%d", control.name, leaseB.ctx.Err(), leaseB.cancel.Load())
			}
			if leaseA.ctx.Err() != nil || leaseA.cancel.Load() != 0 {
				t.Fatalf("%s(lease-B) affected cleaned-up lease-A: err=%v calls=%d", control.name, leaseA.ctx.Err(), leaseA.cancel.Load())
			}
		})
	}
}

func TestNibExecutor_OverlappingLeaseControlsStayIsolated(t *testing.T) {
	p := newNibExecutorPlugin(nil, nil)
	ctxA, cancelA := context.WithCancel(context.Background())
	var callsA atomic.Int32
	p.registerTask("task-1", "lease-A", func() {
		callsA.Add(1)
		cancelA()
	})
	ctxB, cancelB := context.WithCancel(context.Background())
	var callsB atomic.Int32
	p.registerTask("task-1", "lease-B", func() {
		callsB.Add(1)
		cancelB()
	})
	t.Cleanup(cancelA)
	t.Cleanup(cancelB)

	resp, err := p.Cancel(context.Background(), &nibexecutorv1.CancelRequest{TaskId: "task-1", LeaseId: "lease-A"})
	if err != nil || !resp.GetAccepted() {
		t.Fatalf("Cancel(lease-A) = %+v err=%v, want Accepted=true", resp, err)
	}
	if !errors.Is(ctxA.Err(), context.Canceled) || callsA.Load() != 1 {
		t.Fatalf("Cancel(lease-A) did not cancel lease-A: err=%v calls=%d", ctxA.Err(), callsA.Load())
	}
	if ctxB.Err() != nil || callsB.Load() != 0 {
		t.Fatalf("Cancel(lease-A) canceled lease-B: err=%v calls=%d", ctxB.Err(), callsB.Load())
	}

	pauseResp, err := p.Pause(context.Background(), &nibexecutorv1.PauseRequest{TaskId: "task-1", LeaseId: "lease-B"})
	if err != nil || !pauseResp.GetAccepted() {
		t.Fatalf("Pause(lease-B) = %+v err=%v, want Accepted=true", pauseResp, err)
	}
	if !errors.Is(ctxB.Err(), context.Canceled) || callsB.Load() != 1 {
		t.Fatalf("Pause(lease-B) did not cancel lease-B: err=%v calls=%d", ctxB.Err(), callsB.Load())
	}
	if callsA.Load() != 1 {
		t.Fatalf("Pause(lease-B) re-invoked lease-A cancel: calls=%d", callsA.Load())
	}

	ctxA2, cancelA2 := context.WithCancel(context.Background())
	var callsA2 atomic.Int32
	p.registerTask("task-2", "lease-A", func() {
		callsA2.Add(1)
		cancelA2()
	})
	ctxB2, cancelB2 := context.WithCancel(context.Background())
	idB2 := p.registerTask("task-2", "lease-B", func() {
		cancelB2()
	})
	t.Cleanup(cancelA2)
	t.Cleanup(cancelB2)
	p.unregisterTask("task-2", idB2)
	if resp, err := p.Cancel(context.Background(), &nibexecutorv1.CancelRequest{TaskId: "task-2", LeaseId: "lease-A"}); err != nil || !resp.GetAccepted() {
		t.Fatalf("Cancel(lease-A) after lease-B cleanup = %+v err=%v, want Accepted=true", resp, err)
	}
	if !errors.Is(ctxA2.Err(), context.Canceled) || callsA2.Load() != 1 {
		t.Fatalf("Cancel(lease-A) after lease-B cleanup did not cancel lease-A: err=%v calls=%d", ctxA2.Err(), callsA2.Load())
	}
	if ctxB2.Err() != nil {
		t.Fatalf("cleaned-up lease-B context canceled unexpectedly")
	}
}

func TestNibExecutorCmd_Adversarial(t *testing.T) {
	t.Run("invalid execute requests are rejected before delegation", func(t *testing.T) {
		runtimeEndpoint, _ := startNibTestRuntimeServer(t)
		var factoryCalls atomic.Int64
		server := startNibTestExecutor(t, "tcp://127.0.0.1:0", func() executor.TaskExecutor {
			factoryCalls.Add(1)
			return nibTestExecutorFunc(func(context.Context, executor.AssignedTask, executor.Runtime) (executor.Outcome, error) {
				return executor.Outcome{Status: model.TaskStatusSucceeded}, nil
			})
		})
		validSpec := nibTestSpecJSON(t, "task-1", ingest.ExecutorName, json.RawMessage(`{}`))
		unknownSpec := nibTestSpecJSON(t, "task-unknown", "unknown.executor.v1", json.RawMessage(`{}`))
		tests := []struct {
			name string
			req  *nibexecutorv1.ExecuteRequest
		}{
			{
				name: "missing task",
				req:  &nibexecutorv1.ExecuteRequest{RuntimeEndpoint: runtimeEndpoint},
			},
			{
				name: "malformed spec json",
				req:  nibTestExecuteRequest("task-bad-json", []byte("{"), runtimeEndpoint),
			},
			{
				name: "unknown executor name",
				req:  nibTestExecuteRequest("task-unknown", unknownSpec, runtimeEndpoint),
			},
			{
				name: "missing task id",
				req:  nibTestExecuteRequest("", nibTestSpecJSON(t, "", ingest.ExecutorName, json.RawMessage(`{}`)), runtimeEndpoint),
			},
			{
				name: "invalid runtime endpoint",
				req:  nibTestExecuteRequest("task-bad-runtime", validSpec, "http://127.0.0.1:1"),
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				stream, err := server.client.Execute(context.Background(), test.req)
				if err == nil {
					_, err = stream.Recv()
				}
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("Execute code = %v, want InvalidArgument (err=%v)", status.Code(err), err)
				}
			})
		}
		if calls := factoryCalls.Load(); calls != 0 {
			t.Fatalf("executor factory called %d times for invalid requests", calls)
		}
	})

	t.Run("cancel pause and lease fencing propagate to task context", func(t *testing.T) {
		baselineGoroutines := runtime.NumGoroutine()
		runtimeEndpoint, runtimeState := startNibTestRuntimeServer(t)
		started := make(chan string, 4)
		canceled := make(chan string, 4)
		factory := func() executor.TaskExecutor {
			return nibTestExecutorFunc(func(ctx context.Context, task executor.AssignedTask, _ executor.Runtime) (executor.Outcome, error) {
				started <- task.TaskID
				<-ctx.Done()
				canceled <- task.TaskID
				return executor.Outcome{
					Status:       model.TaskStatusCanceled,
					ErrorMessage: ctx.Err().Error(),
					FinishedAt:   time.Now().UTC(),
				}, nil
			})
		}
		server := startNibTestExecutor(t, "unix://"+filepath.Join(t.TempDir(), "nib.sock"), factory)
		startTask := func(taskID string) chan nibTestExecuteResult {
			specJSON := nibTestSpecJSON(t, taskID, ingest.ExecutorName, json.RawMessage(`{}`))
			stream, err := server.client.Execute(context.Background(), nibTestExecuteRequest(taskID, specJSON, runtimeEndpoint))
			if err != nil {
				t.Fatalf("Execute %s: %v", taskID, err)
			}
			resultCh := make(chan nibTestExecuteResult, 1)
			go func() {
				resultCh <- nibTestDrainExecute(t, stream)
			}()
			return resultCh
		}
		waitStarted := func(want string) {
			t.Helper()
			select {
			case got := <-started:
				if got != want {
					t.Fatalf("started task = %q, want %q", got, want)
				}
			case <-time.After(nibTestRuntimeWait):
				t.Fatalf("task %q did not start", want)
			}
		}
		waitCanceled := func(want string) {
			t.Helper()
			select {
			case got := <-canceled:
				if got != want {
					t.Fatalf("canceled task = %q, want %q", got, want)
				}
			case <-time.After(nibTestRuntimeWait):
				t.Fatalf("task %q context was not canceled", want)
			}
		}
		waitResult := func(resultCh chan nibTestExecuteResult) {
			t.Helper()
			select {
			case result := <-resultCh:
				if result.err != nil {
					t.Fatalf("Execute result error: %v", result.err)
				}
				if result.outcome == nil || result.outcome.GetStatus() != string(model.TaskStatusCanceled) {
					t.Fatalf("Execute outcome = %v, want CANCELED", result.outcome)
				}
			case <-time.After(nibTestRuntimeWait):
				t.Fatal("Execute stream did not terminate after cancellation")
			}
		}
		// Cancel propagates and is idempotent once the task is no longer active.
		cancelResult := startTask("task-cancel")
		waitStarted("task-cancel")
		resp, err := server.client.Cancel(context.Background(), &nibexecutorv1.CancelRequest{
			TaskId:  "task-cancel",
			LeaseId: "lease-task-cancel",
			Reason:  "adversarial cancel",
		})
		if err != nil || !resp.GetAccepted() || resp.GetReason() != "adversarial cancel" {
			t.Fatalf("Cancel response = %+v err=%v", resp, err)
		}
		waitCanceled("task-cancel")
		waitResult(cancelResult)
		if resp, err := server.client.Cancel(context.Background(), &nibexecutorv1.CancelRequest{TaskId: "task-cancel", LeaseId: "lease-task-cancel"}); err != nil || resp.GetAccepted() {
			t.Fatalf("second Cancel = %+v err=%v, want Accepted=false", resp, err)
		}

		// Pause uses the same context cancellation path.
		pauseResult := startTask("task-pause")
		waitStarted("task-pause")
		pauseResp, err := server.client.Pause(context.Background(), &nibexecutorv1.PauseRequest{
			TaskId:  "task-pause",
			LeaseId: "lease-task-pause",
			Reason:  "adversarial pause",
		})
		if err != nil || !pauseResp.GetAccepted() || pauseResp.GetReason() != "adversarial pause" {
			t.Fatalf("Pause response = %+v err=%v", pauseResp, err)
		}
		waitCanceled("task-pause")
		waitResult(pauseResult)
		if resp, err := server.client.Pause(context.Background(), &nibexecutorv1.PauseRequest{TaskId: "task-pause", LeaseId: "lease-task-pause"}); err != nil || resp.GetAccepted() {
			t.Fatalf("second Pause = %+v err=%v, want Accepted=false", resp, err)
		}

		// A stale lease must not cancel a newly leased execution.
		fenceResult := startTask("task-fence")
		waitStarted("task-fence")
		stale, err := server.client.Cancel(context.Background(), &nibexecutorv1.CancelRequest{
			TaskId:  "task-fence",
			LeaseId: "lease-stale",
			Reason:  "stale lease",
		})
		if err != nil || stale.GetAccepted() {
			t.Fatalf("stale lease Cancel = %+v err=%v, want Accepted=false", stale, err)
		}
		select {
		case got := <-canceled:
			t.Fatalf("stale lease canceled active task %q", got)
		case <-time.After(150 * time.Millisecond):
		}
		current, err := server.client.Cancel(context.Background(), &nibexecutorv1.CancelRequest{
			TaskId:  "task-fence",
			LeaseId: "lease-task-fence",
			Reason:  "current lease",
		})
		if err != nil || !current.GetAccepted() {
			t.Fatalf("current lease Cancel = %+v err=%v, want Accepted=true", current, err)
		}
		waitCanceled("task-fence")
		waitResult(fenceResult)

		server.stop()
		runtimeState.stop()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if runtime.NumGoroutine() <= baselineGoroutines+1 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after nib-executor shutdown: baseline=%d now=%d", baselineGoroutines, runtime.NumGoroutine())
	})

	t.Run("sigterm cancels active task and removes unix socket", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("SIGTERM delivery is POSIX-specific")
		}
		runtimeEndpoint, _ := startNibTestRuntimeServer(t)
		dir, err := os.MkdirTemp("", "nibexec-")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socketPath := filepath.Join(dir, "nib.sock")
		markerPath := filepath.Join(dir, "canceled")
		readyPath := filepath.Join(dir, "ready")

		cmd := exec.Command(os.Args[0], "-test.run="+nibTestHelperRun)
		cmd.Env = append(nibTestChildEnv(),
			nibExecutorEndpointEnv+"=unix://"+socketPath,
			nibTestHelperEnv+"=1",
			nibTestMarkerEnv+"="+markerPath,
			nibTestReadyEnv+"="+readyPath,
		)
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper process: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})

		endpoint, err := parseNibEndpoint("unix://"+socketPath, false)
		if err != nil {
			t.Fatalf("parse unix endpoint: %v", err)
		}
		conn, client := waitForNibTestPlugin(t, endpoint, 5*time.Second, nil)
		defer func() { _ = conn.Close() }()

		specJSON := nibTestSpecJSON(t, "task-sigterm", ingest.ExecutorName, json.RawMessage(`{}`))
		stream, err := client.Execute(context.Background(), nibTestExecuteRequest("task-sigterm", specJSON, runtimeEndpoint))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		streamDone := make(chan nibTestExecuteResult, 1)
		go func() { streamDone <- nibTestDrainExecute(t, stream) }()
		waitForFile(t, readyPath, 5*time.Second, output.String)

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM: %v", err)
		}
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("helper process exit: %v (output=%q)", err, output.String())
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("helper process did not exit after SIGTERM (output=%q)", output.String())
		}
		waitForFile(t, markerPath, 2*time.Second, output.String)
		select {
		case result := <-streamDone:
			if result.err != nil && !errors.Is(result.err, io.EOF) {
				t.Fatalf("Execute stream error after SIGTERM: %v", result.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Execute stream did not close after SIGTERM")
		}
		if _, err := os.Stat(socketPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unix socket %s was not removed after SIGTERM: %v", socketPath, err)
		}
	})
}

func TestNibExecutor_HelperProcess(t *testing.T) {
	if os.Getenv(nibTestHelperEnv) != "1" {
		return
	}
	readyPath := os.Getenv(nibTestReadyEnv)
	markerPath := os.Getenv(nibTestMarkerEnv)
	factory := func() executor.TaskExecutor {
		return nibTestExecutorFunc(func(ctx context.Context, _ executor.AssignedTask, _ executor.Runtime) (executor.Outcome, error) {
			_ = os.WriteFile(readyPath, []byte("ready"), 0o600)
			<-ctx.Done()
			_ = os.WriteFile(markerPath, []byte("canceled"), 0o600)
			return executor.Outcome{
				Status:       model.TaskStatusCanceled,
				ErrorMessage: ctx.Err().Error(),
				FinishedAt:   time.Now().UTC(),
			}, nil
		})
	}
	cmd := newNibExecutorCmdWithFactory(newRuntime(), factory)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func nibTestChildEnv() []string {
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "ERYA_") || strings.HasPrefix(key, "NIB_EXECUTOR_") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func waitForFile(t *testing.T, path string, timeout time.Duration, output func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file %s did not appear within %s (output=%q)", path, timeout, output())
}
