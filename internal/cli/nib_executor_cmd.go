package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/sofa/nib/grpcutf8"
	"github.com/lonegunmanb/sofa/nib/model"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/lonegunmanb/sofa/nib/worker/executor"
	"github.com/lonegunmanb/sofa/nib/worker/executor/grpccontrol"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const (
	nibExecutorEndpointEnv     = "NIB_EXECUTOR_ENDPOINT"
	nibExecutorProtocolVersion = uint32(2)
	nibExecutorPluginName      = "erya"
	nibExecutorShutdownTimeout = 5 * time.Second
)

type nibEndpoint struct {
	network string
	address string
	raw     string
}

func (e nibEndpoint) String() string {
	if e.network == "unix" {
		return "unix://" + e.address
	}
	return "tcp://" + e.address
}

func parseNibEndpoint(raw string, allowPortZero bool) (nibEndpoint, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nibEndpoint{}, errors.New("endpoint is required")
	}
	switch {
	case strings.HasPrefix(trimmed, "unix://"):
		path := strings.TrimPrefix(trimmed, "unix://")
		if path == "" || path == "/" || strings.HasSuffix(path, "/") || !strings.HasPrefix(path, "/") || strings.ContainsRune(path, '\x00') {
			return nibEndpoint{}, errors.New("unix endpoint must be an absolute path (unix:///...)")
		}
		return nibEndpoint{network: "unix", address: path, raw: trimmed}, nil
	case strings.HasPrefix(trimmed, "tcp://"):
		hostPort := strings.TrimPrefix(trimmed, "tcp://")
		host, portText, err := net.SplitHostPort(hostPort)
		if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(portText) == "" {
			return nibEndpoint{}, errors.New("tcp endpoint must use tcp://127.0.0.1:port")
		}
		if !strings.EqualFold(host, "localhost") {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return nibEndpoint{}, errors.New("tcp endpoint must use a loopback address")
			}
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 0 || port > 65535 || (!allowPortZero && port == 0) {
			return nibEndpoint{}, errors.New("tcp endpoint port is invalid")
		}
		return nibEndpoint{network: "tcp", address: net.JoinHostPort(host, portText), raw: trimmed}, nil
	default:
		return nibEndpoint{}, errors.New("endpoint must use a unix:/// absolute path or tcp://127.0.0.1:port address")
	}
}

func listenNibEndpoint(ctx context.Context, endpoint nibEndpoint) (net.Listener, error) {
	if endpoint.network == "unix" {
		if err := os.MkdirAll(filepath.Dir(endpoint.address), 0o700); err != nil {
			return nil, fmt.Errorf("prepare unix endpoint directory: %w", err)
		}
	}
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, endpoint.network, endpoint.address)
	if err != nil && endpoint.network == "unix" {
		dialer := net.Dialer{Timeout: 100 * time.Millisecond}
		if conn, dialErr := dialer.DialContext(ctx, "unix", endpoint.address); dialErr == nil {
			_ = conn.Close()
			return nil, err
		}
		info, statErr := os.Lstat(endpoint.address)
		if statErr == nil && info.Mode()&os.ModeSocket != 0 {
			if removeErr := os.Remove(endpoint.address); removeErr != nil {
				return nil, fmt.Errorf("remove stale unix endpoint: %w", removeErr)
			}
			listener, err = listenConfig.Listen(ctx, endpoint.network, endpoint.address)
		}
	}
	if err != nil {
		return nil, err
	}
	if endpoint.network == "unix" {
		if chmodErr := os.Chmod(endpoint.address, 0o600); chmodErr != nil {
			_ = listener.Close()
			_ = os.Remove(endpoint.address)
			return nil, fmt.Errorf("secure unix endpoint: %w", chmodErr)
		}
	}
	return listener, nil
}

func dialNibEndpoint(endpoint nibEndpoint) (*grpc.ClientConn, error) {
	dialer := func(ctx context.Context, _ string) (net.Conn, error) {
		var netDialer net.Dialer
		return netDialer.DialContext(ctx, endpoint.network, endpoint.address)
	}
	conn, err := grpc.NewClient(
		"passthrough:///nib-executor",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer),
		grpc.WithChainUnaryInterceptor(
			grpccontrol.UnaryClientInterceptor(),
			grpcutf8.UnaryClientInterceptor(),
		),
		grpc.WithChainStreamInterceptor(
			grpccontrol.StreamClientInterceptor(),
			grpcutf8.StreamClientInterceptor(),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create grpc client: %w", err)
	}
	return conn, nil
}

func newNibExecutorCmd(rt *Runtime) *cobra.Command {
	return newNibExecutorCmdWithFactory(rt, nil)
}

func newNibExecutorCmdWithFactory(rt *Runtime, factory func() executor.TaskExecutor) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "nib-executor",
		Short:  "run the nib gRPC executor plugin host",
		Hidden: true,
		Long: `Run the nib executor gRPC plugin host on NIB_EXECUTOR_ENDPOINT.

This operational command skips the regular ERYA_* configuration and credential
checks because nib launches it with only its allowlisted environment plus
NIB_EXECUTOR_ENDPOINT. It advertises "erya.ingest.v1" with executor plugin
protocol version 2.

nib executes the configured plugin path without shell argument splitting: mount
this command through a thin executable shim such as
` + "`exec erya nib-executor \"$@\"`" + ` or PluginConfig{Command: "erya",
Args: []string{"nib-executor"}}.`,
		Args: noPositionalArgs,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runNibExecutorWithFactory(cmd.Context(), rt, factory)
		},
	}
	return cmd
}

func runNibExecutorWithFactory(ctx context.Context, rt *Runtime, factory func() executor.TaskExecutor) error {
	if ctx == nil {
		ctx = context.Background()
	}
	rawEndpoint := os.Getenv(nibExecutorEndpointEnv)
	if strings.TrimSpace(rawEndpoint) == "" {
		return usageError("%s is required", nibExecutorEndpointEnv)
	}
	endpoint, err := parseNibEndpoint(rawEndpoint, true)
	if err != nil {
		return usageError("invalid %s: %v", nibExecutorEndpointEnv, err)
	}
	listener, err := listenNibEndpoint(ctx, endpoint)
	if err != nil {
		return generalError(err, "listen on %s", endpoint.raw)
	}
	defer func() {
		_ = listener.Close()
		if endpoint.network == "unix" {
			_ = os.Remove(endpoint.address) //nolint:gosec // G703: endpoint path validated by parseNibEndpoint
		}
	}()
	if rt != nil && rt.onListening != nil {
		if endpoint.network == "tcp" {
			rt.onListening(listener.Addr().String())
		} else {
			rt.onListening(endpoint.String())
		}
	}

	plugin := newNibExecutorPlugin(rt, factory)
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			grpcutf8.UnaryServerInterceptor(),
			grpccontrol.UnaryServerInterceptor(),
		),
		grpc.ChainStreamInterceptor(
			grpcutf8.StreamServerInterceptor(),
			grpccontrol.StreamServerInterceptor(),
		),
	)
	nibexecutorv1.RegisterExecutorPluginServer(server, plugin)

	signalCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- server.Serve(listener)
	}()

	var serveErr error
	select {
	case <-signalCtx.Done():
	case serveErr = <-serveDone:
	}
	plugin.cancelAll()
	stopNibExecutorServer(server, nibExecutorShutdownTimeout)
	if serveErr == nil {
		select {
		case serveErr = <-serveDone:
		case <-time.After(nibExecutorShutdownTimeout):
		}
	}
	if serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
		return generalError(serveErr, "serve nib executor on %s", endpoint.raw)
	}
	return nil
}

func stopNibExecutorServer(server *grpc.Server, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		server.Stop()
		<-done
	}
}

func defaultNibExecutorFactory() executor.TaskExecutor {
	return ingest.NewExecutor()
}

type nibExecutorPlugin struct {
	nibexecutorv1.UnimplementedExecutorPluginServer

	pluginVersion string
	newExecutor   func() executor.TaskExecutor

	mu     sync.Mutex
	nextID uint64
	active map[string][]nibActiveTask
}

type nibActiveTask struct {
	id      uint64
	leaseID string
	cancel  context.CancelFunc
}

func newNibExecutorPlugin(rt *Runtime, factory func() executor.TaskExecutor) *nibExecutorPlugin {
	version := "dev"
	if rt != nil && strings.TrimSpace(rt.buildInfo.Version) != "" {
		version = strings.TrimSpace(rt.buildInfo.Version)
	}
	if factory == nil {
		factory = defaultNibExecutorFactory
	}
	return &nibExecutorPlugin{
		pluginVersion: version,
		newExecutor:   factory,
		active:        make(map[string][]nibActiveTask),
	}
}

func (p *nibExecutorPlugin) Handshake(_ context.Context, req *nibexecutorv1.HandshakeRequest) (*nibexecutorv1.HandshakeResponse, error) {
	if version := req.GetProtocolVersion(); version != 0 && version != nibExecutorProtocolVersion {
		return nil, status.Errorf(codes.FailedPrecondition, "unsupported executor protocol version %d", version)
	}
	return &nibexecutorv1.HandshakeResponse{
		PluginName:         nibExecutorPluginName,
		PluginVersion:      p.pluginVersion,
		ProtocolVersion:    nibExecutorProtocolVersion,
		SupportedExecutors: []string{ingest.ExecutorName},
	}, nil
}

func (p *nibExecutorPlugin) Execute(req *nibexecutorv1.ExecuteRequest, stream grpc.ServerStreamingServer[nibexecutorv1.ExecuteEvent]) error {
	task, err := decodeNibExecuteTask(req)
	if err != nil {
		return err
	}
	runtimeEndpoint, err := parseNibEndpoint(req.GetRuntimeEndpoint(), false)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "invalid runtime_endpoint: %v", err)
	}
	conn, err := dialNibEndpoint(runtimeEndpoint)
	if err != nil {
		return status.Errorf(codes.Unavailable, "dial runtime_endpoint: %v", err)
	}
	defer func() { _ = conn.Close() }()

	taskCtx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	executionID := p.registerTask(task.TaskID, task.LeaseID, cancel)
	defer p.unregisterTask(task.TaskID, executionID)

	output := &nibExecuteStream{stream: stream, taskID: task.TaskID}
	rt := newNibReverseRuntime(nibexecutorv1.NewRuntimeServiceClient(conn), output.progress)
	outcome, execErr := p.newExecutor().Execute(taskCtx, task, rt)
	if execErr != nil {
		outcome = executor.Outcome{
			Status:       model.TaskStatusFailed,
			ErrorMessage: execErr.Error(),
			FinishedAt:   time.Now().UTC(),
		}
	}
	if !nibTerminalOutcomeStatus(outcome.Status) {
		if outcome.ErrorMessage == "" {
			outcome.ErrorMessage = fmt.Sprintf("executor returned invalid outcome status %q", outcome.Status)
		}
		outcome.Status = model.TaskStatusFailed
	}
	if outcome.ErrorMessage != "" {
		_ = output.progress(outcome.ErrorMessage)
	}
	if sendErr := output.outcome(outcome); sendErr != nil {
		if taskCtx.Err() != nil || stream.Context().Err() != nil {
			return nil
		}
		return status.Errorf(codes.Internal, "send execute outcome: %v", sendErr)
	}
	return nil
}

func (p *nibExecutorPlugin) Cancel(_ context.Context, req *nibexecutorv1.CancelRequest) (*nibexecutorv1.CancelResponse, error) {
	accepted := p.cancelTask(req.GetTaskId(), req.GetLeaseId())
	if !accepted {
		return &nibexecutorv1.CancelResponse{Accepted: false, Reason: "task not active"}, nil
	}
	reason := strings.TrimSpace(req.GetReason())
	if reason == "" {
		reason = "task canceled"
	}
	return &nibexecutorv1.CancelResponse{Accepted: true, Reason: reason}, nil
}

func (p *nibExecutorPlugin) Pause(_ context.Context, req *nibexecutorv1.PauseRequest) (*nibexecutorv1.PauseResponse, error) {
	accepted := p.cancelTask(req.GetTaskId(), req.GetLeaseId())
	if !accepted {
		return &nibexecutorv1.PauseResponse{Accepted: false, Reason: "task not active"}, nil
	}
	reason := strings.TrimSpace(req.GetReason())
	if reason == "" {
		reason = "task canceled for pause"
	}
	return &nibexecutorv1.PauseResponse{Accepted: true, Reason: reason}, nil
}

func (p *nibExecutorPlugin) Interact(*nibexecutorv1.InteractRequest, grpc.ServerStreamingServer[nibexecutorv1.InteractEvent]) error {
	return status.Error(codes.Unimplemented, "erya nib executor does not support interactive sessions")
}

func (p *nibExecutorPlugin) registerTask(taskID, leaseID string, cancel context.CancelFunc) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	executionID := p.nextID
	p.active[taskID] = append(p.active[taskID], nibActiveTask{
		id:      executionID,
		leaseID: leaseID,
		cancel:  cancel,
	})
	return executionID
}

func (p *nibExecutorPlugin) unregisterTask(taskID string, executionID uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entries := p.active[taskID]
	for i := range entries {
		if entries[i].id != executionID {
			continue
		}
		copy(entries[i:], entries[i+1:])
		entries[len(entries)-1] = nibActiveTask{}
		entries = entries[:len(entries)-1]
		if len(entries) == 0 {
			delete(p.active, taskID)
			return
		}
		p.active[taskID] = entries
		return
	}
}

func (p *nibExecutorPlugin) cancelTask(taskID, leaseID string) bool {
	p.mu.Lock()
	entries := p.active[taskID]
	cancels := make([]context.CancelFunc, 0, len(entries))
	if len(entries) > 0 {
		if leaseID == "" {
			cancels = append(cancels, entries[len(entries)-1].cancel)
		} else {
			for _, entry := range entries {
				if entry.leaseID == leaseID {
					cancels = append(cancels, entry.cancel)
				}
			}
			if len(cancels) == 0 {
				current := entries[len(entries)-1]
				if current.leaseID == "" {
					cancels = append(cancels, current.cancel)
				}
			}
		}
	}
	p.mu.Unlock()
	if len(cancels) == 0 {
		return false
	}
	for _, cancel := range cancels {
		cancel()
	}
	return true
}

func (p *nibExecutorPlugin) cancelAll() {
	p.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(p.active))
	for _, entries := range p.active {
		for _, entry := range entries {
			cancels = append(cancels, entry.cancel)
		}
	}
	p.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func decodeNibExecuteTask(req *nibexecutorv1.ExecuteRequest) (executor.AssignedTask, error) {
	if req == nil || req.GetTask() == nil {
		return executor.AssignedTask{}, status.Error(codes.InvalidArgument, "assigned task is required")
	}
	protoTask := req.GetTask()
	var spec model.TaskSpec
	if err := json.Unmarshal(protoTask.GetSpecJson(), &spec); err != nil {
		return executor.AssignedTask{}, status.Errorf(codes.InvalidArgument, "decode task spec: %v", err)
	}
	if strings.TrimSpace(spec.Executor) != ingest.ExecutorName {
		return executor.AssignedTask{}, status.Errorf(codes.InvalidArgument, "unknown executor %q", spec.Executor)
	}
	taskID := strings.TrimSpace(protoTask.GetTaskId())
	if taskID == "" {
		taskID = strings.TrimSpace(spec.TaskID)
	}
	if taskID == "" {
		return executor.AssignedTask{}, status.Error(codes.InvalidArgument, "task_id is required")
	}
	return executor.AssignedTask{
		TaskID:            taskID,
		Spec:              spec,
		Generation:        protoTask.GetGeneration(),
		Attempt:           protoTask.GetAttempt(),
		LeaseID:           protoTask.GetLeaseId(),
		LeaseKey:          protoTask.GetLeaseKey(),
		ProcessID:         protoTask.GetProcessId(),
		AppID:             protoTask.GetAppId(),
		CheckpointSeq:     protoTask.GetCheckpointSeq(),
		CheckpointDigest:  protoTask.GetCheckpointDigest(),
		CheckpointBlobKey: protoTask.GetCheckpointBlobKey(),
		DecisionAnswer:    json.RawMessage(append([]byte(nil), protoTask.GetDecisionAnswerJson()...)),
		LastAttemptReason: protoTask.GetLastAttemptReason(),
	}, nil
}

type nibExecuteStream struct {
	stream nibexecutorv1.ExecutorPlugin_ExecuteServer
	taskID string
	mu     sync.Mutex
}

func (s *nibExecuteStream) progress(message string) error {
	if message == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stream.Send(&nibexecutorv1.ExecuteEvent{
		Kind: &nibexecutorv1.ExecuteEvent_Progress{Progress: &nibexecutorv1.Progress{
			TaskId:  s.taskID,
			Message: message,
		}},
	})
}

func (s *nibExecuteStream) outcome(outcome executor.Outcome) error {
	status := outcome.Status
	if !nibTerminalOutcomeStatus(status) {
		status = model.TaskStatusFailed
	}
	finishedAt := outcome.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	refs := make([]*nibexecutorv1.ArtifactRef, 0, len(outcome.ArtifactRefs))
	for _, ref := range outcome.ArtifactRefs {
		refs = append(refs, &nibexecutorv1.ArtifactRef{
			Name:      ref.Name,
			BlobKey:   ref.BlobKey,
			Digest:    ref.Digest,
			SizeBytes: ref.SizeBytes,
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stream.Send(&nibexecutorv1.ExecuteEvent{
		Kind: &nibexecutorv1.ExecuteEvent_Outcome{Outcome: &nibexecutorv1.Outcome{
			Status:             string(status),
			OutcomeDigest:      outcome.OutcomeDigest,
			ArtifactRefs:       refs,
			FinishedAtUnixNano: finishedAt.UnixNano(),
		}},
	})
}

func nibTerminalOutcomeStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusSucceeded, model.TaskStatusFailed, model.TaskStatusCanceled, model.TaskStatusWaitingHuman:
		return true
	default:
		return false
	}
}

type nibReverseRuntime struct {
	client   nibexecutorv1.RuntimeServiceClient
	progress func(string) error
}

func newNibReverseRuntime(client nibexecutorv1.RuntimeServiceClient, progress func(string) error) *nibReverseRuntime {
	return &nibReverseRuntime{client: client, progress: progress}
}

func (r *nibReverseRuntime) Sandboxes() executor.SandboxManager    { return nil }
func (r *nibReverseRuntime) LLMProxy() executor.LLMProxyManager    { return nil }
func (r *nibReverseRuntime) Artifacts() executor.ArtifactStore     { return nil }
func (r *nibReverseRuntime) Checkpoints() executor.CheckpointStore { return nil }
func (r *nibReverseRuntime) Decisions() executor.DecisionClient    { return nil }
func (r *nibReverseRuntime) PauseRequested() <-chan struct{}       { return nil }
func (r *nibReverseRuntime) Events() executor.EventSink {
	return &nibReverseEventSink{runtime: r}
}

type nibReverseEventSink struct {
	runtime *nibReverseRuntime
}

func (s *nibReverseEventSink) Emit(ctx context.Context, event executor.Event) error {
	if s.runtime.progress != nil {
		_ = s.runtime.progress(event.Type)
	}
	req := &nibexecutorv1.EmitEventRequest{
		Type:    event.Type,
		Payload: append([]byte(nil), event.Payload...),
	}
	if !event.CreatedAt.IsZero() {
		req.CreatedAtUnixNano = event.CreatedAt.UnixNano()
	}
	if _, err := s.runtime.client.EmitEvent(ctx, req); err != nil {
		return fmt.Errorf("emit runtime event %q: %w", event.Type, err)
	}
	return nil
}
