package daprhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
)

type managerState int

const (
	stateIdle managerState = iota
	stateStarting
	stateRunning
	stateFailed
)

const (
	watchBufferSize        = 16
	schedulerHealthTimeout = 20 * time.Second
	daprdHealthTimeout     = 20 * time.Second
	actorReadyTimeout      = 20 * time.Second
	clientReadyTimeout     = 10 * time.Second
	healthPollInterval     = 100 * time.Millisecond
	cleanupTimeout         = 10 * time.Second
	daprdStopGrace         = 4 * time.Second
	schedulerStopGrace     = 3 * time.Second
	processKillWait        = 2 * time.Second
	logTailBytes           = 4096
)

type Manager struct {
	appID                 string
	stateDir              string
	appPort               int
	store                 StoreBackend
	postgresConnectionStr string
	daprdBin              string
	schedulerBin          string
	externalSchedulerAddr string
	appAPIToken           string
	daprAPIToken          string
	componentsDir         string
	configPath            string

	opMu sync.Mutex

	mu               sync.RWMutex
	state            managerState
	client           daprclient.Client
	httpPort         int
	grpcPort         int
	schedulerAddress string
	schedulerProc    *managedProcess
	daprProc         *managedProcess

	watchMu sync.Mutex
	watchCh chan error
	watchWG sync.WaitGroup
}

type managedProcess struct {
	name     string
	cmd      *exec.Cmd
	logFile  *os.File
	logPath  string
	done     chan struct{}
	stopping atomic.Bool

	mu      sync.Mutex
	exitErr error
}

func (p *managedProcess) exit() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr
}

func (p *managedProcess) exitText() string {
	if err := p.exit(); err != nil {
		return err.Error()
	}
	return "exit status unavailable"
}

func (m *Manager) Start(ctx context.Context) (daprclient.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.checkStartable(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.state = stateStarting
	m.mu.Unlock()

	client, httpPort, grpcPort, schedulerAddress, err := m.startProcesses(ctx)
	if err != nil {
		m.cleanupFailedStart()
		m.mu.Lock()
		m.state = stateFailed
		m.mu.Unlock()
		return nil, err
	}

	m.mu.Lock()
	m.client = client
	m.httpPort = httpPort
	m.grpcPort = grpcPort
	m.schedulerAddress = schedulerAddress
	m.state = stateRunning
	daprProc := m.daprProc
	schedulerProc := m.schedulerProc
	m.mu.Unlock()

	m.startWatcher(daprProc)
	m.startWatcher(schedulerProc)
	return client, nil
}

func (m *Manager) checkStartable() error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch m.state {
	case stateIdle:
		return nil
	case stateRunning, stateStarting:
		return errors.New("daprhost: manager is already started")
	case stateFailed:
		return errors.New("daprhost: previous start already failed; stop before retrying")
	default:
		return errors.New("daprhost: manager is in an unknown state")
	}
}

func (m *Manager) startProcesses(ctx context.Context) (daprclient.Client, int, int, string, error) {
	daprdPath, err := resolveBinary(m.daprdBin, "daprd")
	if err != nil {
		return nil, 0, 0, "", err
	}
	schedulerPath := ""
	if m.externalSchedulerAddr == "" {
		schedulerPath, err = resolveBinary(m.schedulerBin, "scheduler")
		if err != nil {
			return nil, 0, 0, "", err
		}
	}
	schedulerAddress := m.externalSchedulerAddr
	if schedulerPath != "" {
		schedulerAddress, err = m.launchScheduler(ctx, schedulerPath)
		if err != nil {
			return nil, 0, 0, "", err
		}
	}
	client, httpPort, grpcPort, err := m.launchDaprd(ctx, daprdPath, schedulerAddress)
	if err != nil {
		return nil, 0, 0, "", err
	}
	return client, httpPort, grpcPort, schedulerAddress, nil
}

func (m *Manager) launchScheduler(ctx context.Context, bin string) (string, error) {
	ports, err := reserveLoopbackPorts(ctx, 5)
	if err != nil {
		return "", err
	}
	schedulerDir := filepath.Join(m.stateDir, "scheduler")
	if err := os.MkdirAll(schedulerDir, 0o750); err != nil {
		return "", fmt.Errorf("daprhost: create scheduler data dir: %w", err)
	}
	logPath := filepath.Join(m.stateDir, "scheduler.log")
	proc, err := startManagedProcess("scheduler", bin, schedulerArgs(schedulerDir, ports), os.Environ(), m.stateDir, logPath)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.schedulerProc = proc
	m.mu.Unlock()

	healthURL := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[1])) + "/healthz"
	if err := waitForHTTPHealth(ctx, healthURL, nil, []int{http.StatusOK}, schedulerHealthTimeout, proc); err != nil {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[0])), nil
}

func (m *Manager) launchDaprd(ctx context.Context, bin, schedulerAddress string) (daprclient.Client, int, int, error) {
	ports, err := reserveLoopbackPorts(ctx, 5)
	if err != nil {
		return nil, 0, 0, err
	}
	env := daprdEnvironment(os.Environ(), m.appAPIToken, m.daprAPIToken)
	args := m.daprdArgs(schedulerAddress, ports)
	logPath := filepath.Join(m.stateDir, "daprd.log")
	proc, err := startManagedProcess("daprd", bin, args, env, m.stateDir, logPath)
	if err != nil {
		return nil, 0, 0, err
	}
	m.mu.Lock()
	m.daprProc = proc
	m.mu.Unlock()

	httpPort, grpcPort := ports[0], ports[1]
	healthURL := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(httpPort)) + "/v1.0/healthz/outbound"
	headers := map[string]string{"dapr-api-token": m.daprAPIToken}
	if err := waitForHTTPHealth(ctx, healthURL, headers, []int{http.StatusOK, http.StatusNoContent}, daprdHealthTimeout, proc); err != nil {
		return nil, 0, 0, err
	}
	grpcAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(grpcPort))
	client, err := daprclient.NewClientWithAddressContext(ctx, grpcAddress)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("daprhost: create dapr client for %s: %w", grpcAddress, err)
	}
	client.WithAuthToken(m.daprAPIToken)
	waitCtx, cancel := context.WithTimeout(ctx, clientReadyTimeout)
	defer cancel()
	if err := client.Wait(waitCtx, clientReadyTimeout); err != nil {
		client.Close()
		return nil, 0, 0, fmt.Errorf("daprhost: wait for dapr client at %s: %w", grpcAddress, err)
	}
	if m.appPort > 0 {
		metadataURL := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(httpPort)) + "/v1.0/metadata"
		if err := waitForActorRuntimeReady(ctx, metadataURL, m.daprAPIToken, actorReadyTimeout, proc); err != nil {
			client.Close()
			return nil, 0, 0, err
		}
	}
	return client, httpPort, grpcPort, nil
}

func (m *Manager) cleanupFailedStart() {
	m.mu.Lock()
	client := m.client
	daprProc := m.daprProc
	schedulerProc := m.schedulerProc
	m.client = nil
	m.daprProc = nil
	m.schedulerProc = nil
	m.mu.Unlock()

	if client != nil {
		client.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	_ = stopManagedProcess(ctx, daprProc, daprdStopGrace)
	_ = stopManagedProcess(ctx, schedulerProc, schedulerStopGrace)

	m.mu.Lock()
	m.httpPort = 0
	m.grpcPort = 0
	m.schedulerAddress = ""
	m.mu.Unlock()
}

func (m *Manager) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.RLock()
	state := m.state
	m.mu.RUnlock()
	if state == stateIdle {
		return nil
	}

	m.markProcessesStopping()
	m.mu.Lock()
	client := m.client
	daprProc := m.daprProc
	schedulerProc := m.schedulerProc
	m.client = nil
	m.daprProc = nil
	m.schedulerProc = nil
	m.mu.Unlock()

	if client != nil {
		client.Close()
	}
	var firstErr error
	if err := stopManagedProcess(ctx, daprProc, daprdStopGrace); err != nil {
		firstErr = err
	}
	if err := stopManagedProcess(ctx, schedulerProc, schedulerStopGrace); err != nil && firstErr == nil {
		firstErr = err
	}
	m.watchWG.Wait()

	m.mu.Lock()
	m.httpPort = 0
	m.grpcPort = 0
	m.schedulerAddress = ""
	m.state = stateIdle
	m.mu.Unlock()
	return firstErr
}

func (m *Manager) markProcessesStopping() {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if m.daprProc != nil {
		m.daprProc.stopping.Store(true)
	}
	if m.schedulerProc != nil {
		m.schedulerProc.stopping.Store(true)
	}
}

func (m *Manager) startWatcher(proc *managedProcess) {
	if proc == nil {
		return
	}
	m.watchWG.Add(1)
	go func() {
		defer m.watchWG.Done()
		<-proc.done
		m.reportProcessExit(proc)
	}()
}

func (m *Manager) reportProcessExit(proc *managedProcess) {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if proc.stopping.Load() {
		return
	}
	event := fmt.Errorf("daprhost: %s exited unexpectedly: %s", proc.name, proc.exitText())
	select {
	case m.watchCh <- event:
	default:
	}
}

func (m *Manager) Client() daprclient.Client {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.client
}

func (m *Manager) HTTPPort() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.httpPort
}

func (m *Manager) GRPCPort() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.grpcPort
}

func (m *Manager) GRPCAddress() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.grpcPort == 0 {
		return ""
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(m.grpcPort))
}

func (m *Manager) SchedulerAddress() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.schedulerAddress
}

func (m *Manager) AppAPIToken() string {
	return m.appAPIToken
}

func (m *Manager) DaprAPIToken() string {
	return m.daprAPIToken
}

func (m *Manager) ComponentsDir() string {
	return m.componentsDir
}

func (m *Manager) Watch() <-chan error {
	return m.watchCh
}

func startManagedProcess(name, bin string, args, env []string, workDir, logPath string) (*managedProcess, error) {
	//nolint:gosec // G304: logPath is built from the validated absolute StateDir and a fixed daemon log filename.
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("daprhost: open %s log: %w", name, err)
	}
	// The process lifetime is managed explicitly by Stop; bind to a background
	// context so a short-lived Start ctx cannot terminate a long-running daemon.
	//nolint:gosec // G204: bin is resolved from a validated dapr/scheduler override or PATH and args are fixed daemon flags.
	cmd := exec.CommandContext(context.Background(), bin, args...)
	cmd.Env = env
	cmd.Dir = workDir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("daprhost: start %s: %w", name, err)
	}
	proc := &managedProcess{name: name, cmd: cmd, logFile: logFile, logPath: logPath, done: make(chan struct{})}
	go func() {
		waitErr := cmd.Wait()
		proc.mu.Lock()
		proc.exitErr = waitErr
		proc.mu.Unlock()
		_ = proc.logFile.Close()
		close(proc.done)
	}()
	return proc, nil
}

func stopManagedProcess(ctx context.Context, proc *managedProcess, grace time.Duration) error {
	if proc == nil {
		return nil
	}
	select {
	case <-proc.done:
		return nil
	default:
	}
	_ = proc.cmd.Process.Signal(os.Interrupt)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-proc.done:
		return nil
	case <-timer.C:
	case <-ctx.Done():
	}
	if err := proc.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		select {
		case <-proc.done:
			return nil
		default:
			return fmt.Errorf("daprhost: kill %s: %w", proc.name, err)
		}
	}
	killTimer := time.NewTimer(processKillWait)
	defer killTimer.Stop()
	select {
	case <-proc.done:
		return nil
	case <-killTimer.C:
		return fmt.Errorf("daprhost: %s did not exit after kill", proc.name)
	}
}

func reserveLoopbackPorts(ctx context.Context, count int) ([]int, error) {
	const maxLoopbackPorts = 64
	if count <= 0 || count > maxLoopbackPorts {
		return nil, fmt.Errorf("daprhost: invalid loopback port count %d", count)
	}
	capHint := min(count, maxLoopbackPorts)
	listeners := make([]net.Listener, 0, capHint)
	defer func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}()
	lc := net.ListenConfig{}
	ports := make([]int, 0, capHint)
	for i := 0; i < count; i++ {
		ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("daprhost: reserve loopback port: %w", err)
		}
		listeners = append(listeners, ln)
		tcpAddr, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			return nil, fmt.Errorf("daprhost: reserved listener has unexpected address type %T", ln.Addr())
		}
		ports = append(ports, tcpAddr.Port)
	}
	return ports, nil
}

func resolveBinary(explicit, name string) (string, error) {
	if explicit != "" {
		absExplicit, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("daprhost: resolve %s binary override %q: %w", name, explicit, err)
		}
		if !isUsableBinary(absExplicit) {
			return "", fmt.Errorf("daprhost: %s binary override %q is not an executable file", name, explicit)
		}
		return absExplicit, nil
	}
	candidates := make([]string, 0, 2)
	if exePath, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exePath), binaryFileName(name)))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dapr", "bin", binaryFileName(name)))
	}
	for _, candidate := range candidates {
		if isUsableBinary(candidate) {
			if absCandidate, absErr := filepath.Abs(candidate); absErr == nil {
				return absCandidate, nil
			}
			return candidate, nil
		}
	}
	if found, err := exec.LookPath(binaryFileName(name)); err == nil {
		if absFound, absErr := filepath.Abs(found); absErr == nil {
			return absFound, nil
		}
		return found, nil
	}
	return "", fmt.Errorf("daprhost: %s binary not found; set its override or install Dapr under ~/.dapr/bin", name)
}

func binaryFileName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func isUsableBinary(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func schedulerArgs(schedulerDir string, ports []int) []string {
	schedulerPort, healthzPort, metricsPort, etcdClientPort, etcdPeerPort := ports[0], ports[1], ports[2], ports[3], ports[4]
	return []string{
		"--mode=standalone",
		"--id=dapr-scheduler-server-0",
		"--etcd-embed=true",
		"--etcd-data-dir=" + schedulerDir,
		"--placement-enabled=true",
		"--listen-address=127.0.0.1",
		"--port=" + strconv.Itoa(schedulerPort),
		"--healthz-listen-address=127.0.0.1",
		"--healthz-port=" + strconv.Itoa(healthzPort),
		"--metrics-listen-address=127.0.0.1",
		"--metrics-port=" + strconv.Itoa(metricsPort),
		"--enable-metrics=false",
		"--etcd-client-listen-address=127.0.0.1",
		"--etcd-client-port=" + strconv.Itoa(etcdClientPort),
		"--etcd-initial-cluster=dapr-scheduler-server-0=http://127.0.0.1:" + strconv.Itoa(etcdPeerPort),
		"--log-level=info",
	}
}

func (m *Manager) daprdArgs(schedulerAddress string, ports []int) []string {
	httpPort, grpcPort, internalGRPCPort, publicPort, metricsPort := ports[0], ports[1], ports[2], ports[3], ports[4]
	args := []string{
		"--mode=standalone",
		"--app-id=" + m.appID,
		"--dapr-listen-addresses=127.0.0.1",
		"--dapr-http-port=" + strconv.Itoa(httpPort),
		"--dapr-grpc-port=" + strconv.Itoa(grpcPort),
		"--dapr-internal-grpc-listen-address=127.0.0.1",
		"--dapr-internal-grpc-port=" + strconv.Itoa(internalGRPCPort),
		"--dapr-public-listen-address=127.0.0.1",
		"--dapr-public-port=" + strconv.Itoa(publicPort),
		"--metrics-listen-address=127.0.0.1",
		"--metrics-port=" + strconv.Itoa(metricsPort),
		"--enable-metrics=false",
		"--scheduler-host-address=" + schedulerAddress,
		"--resources-path=" + m.componentsDir,
		"--config=" + m.configPath,
		"--disable-builtin-k8s-secret-store=true",
		"--enable-mtls=false",
		"--dapr-graceful-shutdown-seconds=2",
		"--log-level=info",
	}
	if m.appPort > 0 {
		args = append(args,
			"--app-port="+strconv.Itoa(m.appPort),
			"--app-channel-address=127.0.0.1",
			"--app-protocol=http",
		)
	}
	return args
}

func daprdEnvironment(parent []string, appToken, daprToken string) []string {
	env := make([]string, 0, len(parent)+2)
	for _, entry := range parent {
		key := entry
		if idx := strings.IndexByte(entry, '='); idx >= 0 {
			key = entry[:idx]
		}
		if strings.EqualFold(key, "DAPR_API_TOKEN") || strings.EqualFold(key, "APP_API_TOKEN") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "DAPR_API_TOKEN="+daprToken, "APP_API_TOKEN="+appToken)
	return env
}

func waitForHTTPHealth(ctx context.Context, target string, headers map[string]string, acceptedStatuses []int, timeout time.Duration, proc *managedProcess) error {
	healthCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	ticker := time.NewTicker(healthPollInterval)
	defer ticker.Stop()
	var lastStatus int
	var lastErrText string
	for {
		if processExited(proc) {
			return fmt.Errorf("daprhost: %s exited before becoming healthy (%s): %s", proc.name, proc.exitText(), readLogTail(proc.logPath))
		}
		status, requestErr := probeHealth(healthCtx, client, target, headers)
		if requestErr == nil {
			if statusAccepted(status, acceptedStatuses) {
				return nil
			}
			lastStatus = status
			lastErrText = ""
		} else {
			lastErrText = requestErr.Error()
		}
		select {
		case <-proc.done:
			return fmt.Errorf("daprhost: %s exited before becoming healthy (%s): %s", proc.name, proc.exitText(), readLogTail(proc.logPath))
		case <-healthCtx.Done():
			return fmt.Errorf("daprhost: %s health check timed out (last status=%d, last error=%s): %w", proc.name, lastStatus, lastErrText, healthCtx.Err())
		case <-ticker.C:
		}
	}
}

type actorRuntimeMetadata struct {
	ActorRuntime struct {
		RuntimeStatus string `json:"runtimeStatus"`
		HostReady     bool   `json:"hostReady"`
	} `json:"actorRuntime"`
}

func waitForActorRuntimeReady(ctx context.Context, target, token string, timeout time.Duration, proc *managedProcess) error {
	readyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	ticker := time.NewTicker(healthPollInterval)
	defer ticker.Stop()
	var lastDetail string
	for {
		if processExited(proc) {
			return fmt.Errorf("daprhost: %s exited before actor runtime became ready (%s): %s", proc.name, proc.exitText(), readLogTail(proc.logPath))
		}
		ready, detail, err := probeActorRuntimeReady(readyCtx, client, target, token)
		if err == nil {
			if ready {
				return nil
			}
			lastDetail = detail
		} else {
			lastDetail = err.Error()
		}
		select {
		case <-proc.done:
			return fmt.Errorf("daprhost: %s exited before actor runtime became ready (%s): %s", proc.name, proc.exitText(), readLogTail(proc.logPath))
		case <-readyCtx.Done():
			return fmt.Errorf("daprhost: %s actor runtime readiness timed out (%s): %w", proc.name, lastDetail, readyCtx.Err())
		case <-ticker.C:
		}
	}
}

func probeActorRuntimeReady(ctx context.Context, client *http.Client, target, token string) (bool, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, "", err
	}
	request.Header.Set("dapr-api-token", token)
	response, err := client.Do(request)
	if err != nil {
		return false, "", err
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	closeErr := response.Body.Close()
	if err != nil {
		return false, "", err
	}
	if closeErr != nil {
		return false, "", closeErr
	}
	if response.StatusCode != http.StatusOK {
		return false, "status=" + strconv.Itoa(response.StatusCode), nil
	}
	var metadata actorRuntimeMetadata
	if err := json.Unmarshal(body, &metadata); err != nil {
		return false, "", fmt.Errorf("decode actor runtime metadata: %w", err)
	}
	status := metadata.ActorRuntime.RuntimeStatus
	ready := status == "RUNNING" && metadata.ActorRuntime.HostReady
	detail := "runtimeStatus=" + status + " hostReady=" + strconv.FormatBool(metadata.ActorRuntime.HostReady)
	return ready, detail, nil
}

func probeHealth(ctx context.Context, client *http.Client, target string, headers map[string]string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	_, copyErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if copyErr != nil {
		return response.StatusCode, copyErr
	}
	if closeErr != nil {
		return response.StatusCode, closeErr
	}
	return response.StatusCode, nil
}

func statusAccepted(status int, accepted []int) bool {
	for _, candidate := range accepted {
		if status == candidate {
			return true
		}
	}
	return false
}

func processExited(proc *managedProcess) bool {
	if proc == nil {
		return false
	}
	select {
	case <-proc.done:
		return true
	default:
		return false
	}
}

func readLogTail(path string) string {
	//nolint:gosec // G304: path is the managed daemon log path created under the validated StateDir.
	data, err := os.ReadFile(path)
	if err != nil {
		return "<log unavailable: " + err.Error() + ">"
	}
	if len(data) > logTailBytes {
		data = data[len(data)-logTailBytes:]
	}
	return strings.TrimSpace(string(data))
}
