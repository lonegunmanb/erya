//go:build integration

package ingest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	common "github.com/dapr/go-sdk/service/common"
	genregistry "github.com/lonegunmanb/sofa/nib/actor/gen/registry"
	gentask "github.com/lonegunmanb/sofa/nib/actor/gen/task"
	"github.com/lonegunmanb/sofa/nib/actor/registry"
	"github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/actorrt"
	nibserver "github.com/lonegunmanb/sofa/nib/server"
	nibworker "github.com/lonegunmanb/sofa/nib/worker"
	"github.com/lonegunmanb/sofa/nib/worker/executor"
	processexecutor "github.com/lonegunmanb/sofa/nib/worker/executor/process"

	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/search"
	"github.com/lonegunmanb/erya/internal/server"
	nibmodel "github.com/lonegunmanb/sofa/nib/model"
)

const (
	stage9DualSpacePath   = "/research"
	stage9DualIdempotency = "ingest:stage9-dual-mode"
	stage9DualSourceID    = "src-a"
	stage9DualEntityID    = "entity:x"
	stage9DualNewEntityID = "entity:y"
	stage9DualConstruct   = "# Report\n\nAcme acquired Beta and reports revenue 10.\n"
	stage9DualBaseWiki    = "# X\n\nExisting entity.\n"

	stage9NibToken        = "stage9-dual-nib-token"
	stage9AppToken        = "stage9-dual-app-token"
	stage9DualServerToken = "stage9-dual-server-token-fixture"
	stage9WorkerApp       = "stage9-dual-worker-app"
	stage9WorkerProc      = "stage9-dual-worker"
)

// stage9DualIR is the deterministic mock harness output shared by both modes.
// It intentionally omits blob_id so the compiler reconciles the uploaded blob
// identity from the submitted task material.
const stage9DualIR = `{"sources":[{"source_id":"src-a","excerpt":"Acme acquired Beta and reports revenue 10."}],"entities":[{"action":"APPEND_EXISTING","entity_id":"entity:x"},{"action":"NEW_ENTITY","entity_id":"entity:y","surface_text":"Beta","object_kind":"entity"},{"action":"AMBIGUOUS_MENTION","surface_text":"Acme","source_ref":"src-a","possibly_same_targets":["entity:x"]}],"claims":[{"predicate":"revenue","args":[{"entity_id":"entity:x"},{"scalar":"10"}],"polarity":"SUPPORT","source_ref":"src-a","excerpt":"Acme reports revenue 10."}]}`

func TestStage9DualMode_EmbeddedVsRemoteNibParity(t *testing.T) {
	daprdBin, schedulerBin, err := stage9ResolveDualModeBinaries()
	if err != nil {
		if errors.Is(err, errStage9DaprUnavailable) {
			t.Skipf("Stage 9 dual-mode integration requires daprd and scheduler: %v", err)
		}
		t.Fatalf("resolve Dapr binaries: %v", err)
	}
	stage9DisableProcessProxy(t)
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}
	binDir := t.TempDir()
	eryaBin := filepath.Join(binDir, "erya")
	stage9GoBuild(t, moduleRoot, eryaBin, "./cmd/erya")
	harnessBin := filepath.Join(binDir, "stage9-harness")
	stage9BuildHarness(t, moduleRoot, harnessBin)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	var embedded, remote stage9SemanticSnapshot
	t.Run("embedded", func(t *testing.T) {
		subCtx, subCancel := context.WithTimeout(ctx, 3*time.Minute)
		defer subCancel()
		snapshot, err := stage9RunEmbeddedMode(subCtx, t, daprdBin, schedulerBin)
		if err != nil {
			t.Fatalf("embedded mode: %v", err)
		}
		embedded = snapshot
	})
	t.Run("remote_nib", func(t *testing.T) {
		subCtx, subCancel := context.WithTimeout(ctx, 3*time.Minute)
		defer subCancel()
		snapshot, rig, err := stage9RunRemoteMode(subCtx, t, daprdBin, schedulerBin, eryaBin, harnessBin)
		if err != nil {
			t.Fatalf("remote nib mode: %v", err)
		}
		specs := rig.submittedSpecs()
		if len(specs) == 0 {
			t.Fatalf("remote nib endpoint received no ingest task")
		}
		foundIngest := false
		for _, spec := range specs {
			if spec.Executor != ingest.ExecutorName {
				continue
			}
			payload, decErr := ingest.DecodeIngestTaskPayload(spec.Payload)
			if decErr != nil {
				t.Fatalf("decode remote ingest payload: %v", decErr)
			}
			if payload.Spec.SpacePath != stage9DualSpacePath {
				continue
			}
			if payload.Harness.BinPath == "" {
				t.Fatalf("remote ingest payload lost harness bin path: %+v", payload.Harness)
			}
			if !strings.HasPrefix(payload.DelegationToken, ingest.DelegationTokenPrefix) {
				t.Fatalf("remote ingest payload delegation token prefix = %q", payload.DelegationToken)
			}
			if !strings.HasPrefix(payload.ServerURL, "http://") {
				t.Fatalf("remote ingest payload server URL = %q", payload.ServerURL)
			}
			foundIngest = true
		}
		if !foundIngest {
			t.Fatalf("remote nib endpoint did not receive %s task for %s: %+v",
				ingest.ExecutorName, stage9DualSpacePath, specs)
		}
		remote = snapshot
	})
	if !reflect.DeepEqual(embedded, remote) {
		t.Fatalf("embedded vs remote nib parity mismatch:\nembedded=%s\nremote=%s",
			stage9FormatSnapshot(embedded), stage9FormatSnapshot(remote))
	}
	if len(embedded.Entities) == 0 || len(embedded.Observations) == 0 || len(embedded.Claims) == 0 {
		t.Fatalf("parity snapshot is missing semantic content: %+v", embedded)
	}
	if !stage9SnapshotHasEntity(embedded, stage9DualEntityID) || !stage9SnapshotHasEntity(embedded, stage9DualNewEntityID) {
		t.Fatalf("parity snapshot missing seeded or new entity: %+v", embedded.Entities)
	}
	wiki := embedded.Wikis[stage9DualEntityID]
	if !strings.Contains(wiki.Markdown, "Existing entity.") ||
		!strings.Contains(wiki.Markdown, "revenue") {
		t.Fatalf("applied wiki markdown missing base or appended claim: %q", wiki.Markdown)
	}
}

// TestStage9DualMode_PreflightDiscoversUserDaprBin locks in the preflight
// contract that binaries installed under ~/.dapr/bin are discovered even when
// overrides are unset and PATH omits them, while an invalid explicit override
// is reported as an error instead of being misclassified as a missing dependency.
func TestStage9DualMode_PreflightDiscoversUserDaprBin(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".dapr", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("create isolated ~/.dapr/bin: %v", err)
	}
	daprdName, schedulerName := "daprd", "scheduler"
	if runtime.GOOS == "windows" {
		daprdName += ".exe"
		schedulerName += ".exe"
	}
	daprdPath := filepath.Join(binDir, daprdName)
	schedulerPath := filepath.Join(binDir, schedulerName)
	for _, path := range []string{daprdPath, schedulerPath} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write executable %s: %v", path, err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ERYA_DAPRD_BIN", "")
	t.Setenv("ERYA_SCHEDULER_BIN", "")
	t.Setenv("PATH", t.TempDir())

	gotDaprd, gotScheduler, err := stage9ResolveDualModeBinaries()
	if err != nil {
		if errors.Is(err, errStage9DaprUnavailable) {
			t.Fatalf("preflight chose the skip branch despite installed ~/.dapr/bin binaries: %v", err)
		}
		t.Fatalf("preflight failed to resolve ~/.dapr/bin binaries: %v", err)
	}
	if filepath.Clean(filepath.Dir(gotDaprd)) != filepath.Clean(binDir) {
		t.Fatalf("preflight daprd = %q, want binary in %q", gotDaprd, binDir)
	}
	if filepath.Clean(filepath.Dir(gotScheduler)) != filepath.Clean(binDir) {
		t.Fatalf("preflight scheduler = %q, want binary in %q", gotScheduler, binDir)
	}

	missing := filepath.Join(t.TempDir(), "missing-daprd")
	t.Setenv("ERYA_DAPRD_BIN", missing)
	_, _, err = stage9ResolveDualModeBinaries()
	if err == nil {
		t.Fatalf("invalid explicit override %q was accepted", missing)
	}
	if errors.Is(err, errStage9DaprUnavailable) {
		t.Fatalf("invalid explicit override was misclassified as missing dependency: %v", err)
	}
}

func stage9SnapshotHasEntity(snapshot stage9SemanticSnapshot, entityID string) bool {
	for _, entity := range snapshot.Entities {
		if entity.EntityID == entityID {
			return true
		}
	}
	return false
}

func stage9RoutableIPv4(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("list interface addresses: %v", err)
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() {
			continue
		}
		if v4 := ipNet.IP.To4(); v4 != nil {
			return v4.String()
		}
	}
	t.Skip("Stage 9 dual-mode integration requires a routable non-loopback IPv4 interface for shared nib mode")
	return ""
}

var (
	errStage9BinaryNotFound  = errors.New("stage9: binary not found")
	errStage9DaprUnavailable = errors.New("stage9: daprd or scheduler unavailable")
)

func stage9ResolveDualModeBinaries() (string, string, error) {
	daprd, err := stage9ResolveBinary("ERYA_DAPRD_BIN", "daprd")
	if err != nil {
		if errors.Is(err, errStage9BinaryNotFound) {
			return "", "", fmt.Errorf("%w: %v", errStage9DaprUnavailable, err)
		}
		return "", "", err
	}
	scheduler, err := stage9ResolveBinary("ERYA_SCHEDULER_BIN", "scheduler")
	if err != nil {
		if errors.Is(err, errStage9BinaryNotFound) {
			return "", "", fmt.Errorf("%w: %v", errStage9DaprUnavailable, err)
		}
		return "", "", err
	}
	return daprd, scheduler, nil
}

func stage9ResolveBinary(envName, name string) (string, error) {
	if explicit := strings.TrimSpace(os.Getenv(envName)); explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("resolve explicit %s binary %q: %w", name, explicit, err)
		}
		if !stage9UsableBinary(abs) {
			return "", fmt.Errorf("explicit %s binary %q is not an executable file", name, explicit)
		}
		return abs, nil
	}

	candidates := []string{name}
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		candidates = []string{name + ".exe", name}
	}
	if executable, err := os.Executable(); err == nil {
		if resolved, ok := stage9BinaryInDir(filepath.Dir(executable), candidates); ok {
			return resolved, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		if resolved, ok := stage9BinaryInDir(filepath.Join(home, ".dapr", "bin"), candidates); ok {
			return resolved, nil
		}
	}
	if resolved, err := exec.LookPath(name); err == nil {
		return resolved, nil
	}
	return "", fmt.Errorf("%w: %s not found alongside executable, in ~/.dapr/bin, or in PATH", errStage9BinaryNotFound, name)
}

func stage9BinaryInDir(dir string, candidates []string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	for _, candidate := range candidates {
		path := filepath.Join(dir, candidate)
		if stage9UsableBinary(path) {
			return path, true
		}
	}
	return "", false
}

func stage9UsableBinary(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func stage9DisableProcessProxy(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy",
	} {
		t.Setenv(key, "")
	}
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		direct := transport.Clone()
		direct.Proxy = nil
		http.DefaultTransport = direct
	}
}

func stage9GoBuild(t *testing.T, dir, output string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"build", "-o", output}, args...)...)
	cmd.Dir = dir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %v: %v\n%s", args, err, raw)
	}
}

func stage9BuildHarness(t *testing.T, moduleRoot, output string) {
	t.Helper()
	sourceDir := t.TempDir()
	sourcePath := filepath.Join(sourceDir, "main.go")
	source := `package main

import (
	"context"

	sdk "github.com/lonegunmanb/sofa/nib/sdk/go"
	harnessv2 "github.com/lonegunmanb/sofa/nib/sdk/go/harnessv2"
)

const irJSON = ` + "`" + stage9DualIR + "`" + `

type stage9HarnessServer struct {
	harnessv2.UnimplementedAgentHarnessServer
}

func (s *stage9HarnessServer) GetCapabilities(context.Context, *harnessv2.GetCapabilitiesRequest) (*harnessv2.GetCapabilitiesResponse, error) {
	return &harnessv2.GetCapabilitiesResponse{
		HarnessName:     "erya-stage9-dual-mode",
		ProtocolVersion: 2,
		BuiltinTools: []*harnessv2.BuiltinToolSpec{{
			Name:     "read",
			Category: harnessv2.ToolCategory_TOOL_CATEGORY_READ,
		}},
	}, nil
}

func (s *stage9HarnessServer) OpenSession(_ context.Context, req *harnessv2.OpenSessionRequest) (*harnessv2.OpenSessionResponse, error) {
	return &harnessv2.OpenSessionResponse{SessionId: req.GetSessionId()}, nil
}

func (s *stage9HarnessServer) RunTurn(stream harnessv2.AgentHarness_RunTurnServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	turnID := ""
	if start := frame.GetStartTurn(); start != nil {
		turnID = start.GetTurnId()
	}
	if err := stream.Send(&harnessv2.PluginTurnFrame{Payload: &harnessv2.PluginTurnFrame_Event{Event: &harnessv2.SessionEvent{
		EventId: "evt-stage9-dual",
		Kind:    harnessv2.SessionEventKind_SESSION_EVENT_KIND_MODEL_STEP_STARTED,
	}}}); err != nil {
		return err
	}
	return stream.Send(&harnessv2.PluginTurnFrame{Payload: &harnessv2.PluginTurnFrame_TurnResult{
		TurnResult: &harnessv2.TurnResult{TurnId: turnID, FinalContent: irJSON},
	}})
}

func (s *stage9HarnessServer) CloseSession(context.Context, *harnessv2.CloseSessionRequest) (*harnessv2.CloseSessionResponse, error) {
	return &harnessv2.CloseSessionResponse{}, nil
}

func main() {
	sdk.Serve(&stage9HarnessServer{})
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o600); err != nil {
		t.Fatalf("write harness source: %v", err)
	}
	stage9GoBuild(t, moduleRoot, output, sourcePath)
}

type stage9StaticHarness struct {
	ir string
}

func (h stage9StaticHarness) Run(context.Context, ingest.HarnessRunRequest) (string, error) {
	return h.ir, nil
}

type stage9SemanticSnapshot struct {
	Entities     []stage9EntitySnap
	Observations []stage9ObservationSnap
	Mentions     []stage9MentionSnap
	MentionLinks []stage9MentionLinkSnap
	Claims       []stage9ClaimSnap
	WikiVersion  uint64
	WikiMarkdown string
	Wikis        map[string]stage9WikiSnap
}

type stage9WikiSnap struct {
	Version  uint64
	Markdown string
}

type stage9EntitySnap struct {
	EntityID  string
	Owner     string
	Vis       domain.Visibility
	Kind      domain.ObjectKind
	Archived  bool
	AutoLinks bool
}

type stage9ObservationSnap struct {
	ID          string
	SpacePath   string
	SourceID    string
	SourceKind  domain.SourceKind
	Excerpt     string
	Title       string
	Blob        string
	MediaCat    string
	AuthorKind  protocol.PrincipalKind
	AuthorID    string
	Timestamps  []domain.MediaTimestamp
	CitesObsIDs []string
}

type stage9MentionSnap struct {
	ID          string
	ObsID       string
	EntityKind  string
	SurfaceText string
	SurfaceOnly bool
}

type stage9MentionLinkSnap struct {
	ID            string
	Kind          domain.MentionLinkKind
	LeftMentionID string
	RightMention  string
	ObsID         string
}

type stage9ClaimSnap struct {
	ID               string
	ObsID            string
	Predicate        string
	ArgMentionIDs    []string
	ScalarArgIndexes []int
	Polarity         domain.Polarity
	AuthorKind       protocol.PrincipalKind
	AuthorID         string
}

func stage9FormatSnapshot(snapshot stage9SemanticSnapshot) string {
	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return fmt.Sprintf("%+v", snapshot)
	}
	return string(raw)
}

func stage9RunEmbeddedMode(
	ctx context.Context,
	t *testing.T,
	daprdBin, schedulerBin string,
) (stage9SemanticSnapshot, error) {
	t.Helper()
	stateDir := t.TempDir()
	store, err := collab.OpenSQLiteStore(ctx, ":memory:")
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("open collab store: %w", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobStore, err := blob.OpenStore(filepath.Join(stateDir, "blobs"))
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("open blob store: %w", err)
	}
	t.Cleanup(func() { _ = blobStore.Close() })

	handler, serverURL := stage9DeferredHTTPServer(t)
	dispatcherOpts, err := stage9DispatcherOptions(store, serverURL, ingest.HarnessConfig{
		WorkDir: filepath.Join(stateDir, "harness-work"),
	})
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	embedded, err := ingest.NewEmbeddedDispatcher(ingest.EmbeddedDispatcherOptions{
		DispatcherOptions: dispatcherOpts,
		ExecutorOptions:   []ingest.ExecutorOption{ingest.WithHarnessRunner(stage9StaticHarness{ir: stage9DualIR})},
		WorkerProcessID:   stage9WorkerProc + "-embedded",
		WorkerAppID:       stage9WorkerApp + "-embedded",
	})
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("new embedded dispatcher: %w", err)
	}
	host, err := actorhost.StartDaprActorHost(ctx, actorhost.HostOptions{
		AppID:                 "erya-stage9-dual-embedded",
		StateDir:              filepath.Join(stateDir, "actorhost"),
		BootstrapAdminUserID:  "user:admin",
		DaprdBin:              daprdBin,
		SchedulerBin:          schedulerBin,
		EnableEmbeddedNib:     true,
		ExtraServiceRegistrar: embedded.HostServiceRegistrar(),
		BeforeStop:            embedded.BeforeStop,
	})
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("start embedded actor host: %w", err)
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if stopErr := host.Stop(stopCtx); stopErr != nil {
			t.Errorf("stop embedded actor host: %v", stopErr)
		}
	})
	if err := embedded.Start(ctx); err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("start embedded dispatcher: %w", err)
	}
	overlayStore, ok := store.(collab.OverlayStore)
	if !ok {
		return stage9SemanticSnapshot{}, fmt.Errorf("collab store does not implement OverlayStore")
	}
	delegationStore, ok := store.(collab.DelegationStore)
	if !ok {
		return stage9SemanticSnapshot{}, fmt.Errorf("collab store does not implement DelegationStore")
	}
	api, err := server.NewServer(host.Invoker(), server.Options{
		BlobStore:         blobStore,
		CollabStore:       store,
		OverlayStore:      overlayStore,
		DelegationStore:   delegationStore,
		IngestDispatcher:  embedded,
		SearchBackend:     stage9NoopSearchBackend{},
		EventPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("new control-plane server: %w", err)
	}
	handler.set(api.Handler())
	client := &http.Client{Timeout: 30 * time.Second}
	snapshot, flowErr := stage9ExecuteParityFlow(
		ctx, t, client, serverURL, stage9AdminHeadersWithToken(""), stateDir,
	)
	stopCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	stopErr := host.Stop(stopCtx)
	cancel()
	stopped = true
	if stopErr != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("stop embedded actor host: %w", stopErr)
	}
	if flowErr != nil {
		return stage9SemanticSnapshot{}, flowErr
	}
	return snapshot, nil
}

func stage9RunRemoteMode(
	ctx context.Context,
	t *testing.T,
	daprdBin, schedulerBin, eryaBin, harnessBin string,
) (stage9SemanticSnapshot, *stage9NibRig, error) {
	t.Helper()
	rig, err := stage9StartNibServer(ctx, t, eryaBin)
	if err != nil {
		return stage9SemanticSnapshot{}, nil, err
	}
	routableIP := stage9RoutableIPv4(t)
	rig.routableIP = routableIP
	stateDir := t.TempDir()

	serverCtx, serverCancel := context.WithCancel(ctx)
	addrCh := make(chan string, 1)
	var addrOnce sync.Once
	errCh := make(chan error, 1)
	args := []string{
		"server",
		"--listen", "0.0.0.0:0",
		"--allow-non-loopback",
		"--auth-token", stage9DualServerToken,
		"--bootstrap-admin", "user:admin",
		"--state-dir", stateDir,
		"--store", "sqlite",
		"--disable-search",
		"--daprd-bin", daprdBin,
		"--scheduler-bin", schedulerBin,
		"--nib-endpoint", rig.url,
		"--nib-token", stage9NibToken,
		"--ingest-harness-bin", harnessBin,
		"--ingest-harness-workdir", filepath.Join(stateDir, "harness-work"),
		"--advertised-address", routableIP,
	}
	go func() {
		errCh <- cli.ExecuteContext(serverCtx, args, nil, io.Discard, io.Discard,
			cli.WithOnListening(func(addr string) {
				addrOnce.Do(func() { addrCh <- addr })
			}))
	}()
	var boundAddr string
	select {
	case boundAddr = <-addrCh:
	case execErr := <-errCh:
		serverCancel()
		return stage9SemanticSnapshot{}, nil, fmt.Errorf("start remote erya server: %w", execErr)
	case <-ctx.Done():
		serverCancel()
		return stage9SemanticSnapshot{}, nil, ctx.Err()
	}
	_, port, err := net.SplitHostPort(boundAddr)
	if err != nil {
		serverCancel()
		return stage9SemanticSnapshot{}, nil, fmt.Errorf("parse remote server listen address %q: %w", boundAddr, err)
	}
	baseURL := "http://" + net.JoinHostPort(routableIP, port)
	client := &http.Client{Timeout: 30 * time.Second}
	if err := stage9WaitHealth(ctx, client, baseURL); err != nil {
		serverCancel()
		return stage9SemanticSnapshot{}, nil, err
	}
	serverStopped := false
	stopServer := func() error {
		if serverStopped {
			return nil
		}
		serverStopped = true
		serverCancel()
		select {
		case execErr := <-errCh:
			if execErr != nil && !errors.Is(execErr, context.Canceled) && ctx.Err() == nil {
				return fmt.Errorf("remote erya server exited with error: %w", execErr)
			}
			return nil
		case <-time.After(45 * time.Second):
			return fmt.Errorf("remote erya server did not shut down within 45s")
		}
	}
	t.Cleanup(func() {
		if stopErr := stopServer(); stopErr != nil {
			t.Errorf("stop remote erya server: %v", stopErr)
		}
	})
	admin := stage9AdminHeadersWithToken(stage9DualServerToken)
	snapshot, flowErr := stage9ExecuteParityFlow(ctx, t, client, baseURL, admin, stateDir)
	if stopErr := stopServer(); stopErr != nil {
		return stage9SemanticSnapshot{}, nil, stopErr
	}
	if flowErr != nil {
		return stage9SemanticSnapshot{}, nil, flowErr
	}
	return snapshot, rig, nil
}

func stage9DispatcherOptions(
	store collab.Store,
	serverURL string,
	harness ingest.HarnessConfig,
) (ingest.DispatcherOptions, error) {
	delegations, ok := store.(collab.DelegationStore)
	if !ok {
		return ingest.DispatcherOptions{}, fmt.Errorf("collab store does not implement DelegationStore")
	}
	overlays, ok := store.(collab.OverlayStore)
	if !ok {
		return ingest.DispatcherOptions{}, fmt.Errorf("collab store does not implement OverlayStore")
	}
	return ingest.DispatcherOptions{
		Delegations: delegations,
		ServerURL:   serverURL,
		Harness:     harness,
		OverlayIDResolver: func(ctx context.Context, spacePath, idempotencyKey string) (string, error) {
			list, err := overlays.ListOverlays(ctx, spacePath, nil)
			if err != nil {
				return "", err
			}
			for _, overlay := range list {
				if overlay.IdempotencyKey == idempotencyKey {
					return overlay.OverlayID, nil
				}
			}
			return "", nil
		},
	}, nil
}

func stage9ExecuteParityFlow(
	ctx context.Context,
	t *testing.T,
	client *http.Client,
	baseURL string,
	admin map[string]string,
	stateDir string,
) (stage9SemanticSnapshot, error) {
	t.Helper()
	blobID, err := stage9SeedControlPlane(ctx, client, baseURL, admin)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	registered, err := stage9EntityRegistered(ctx, client, baseURL, admin, stage9DualNewEntityID)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	if registered {
		return stage9SemanticSnapshot{}, fmt.Errorf("new entity %s registered before ingest", stage9DualNewEntityID)
	}

	status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPost,
		"/api/v1/overlays/ingest", admin, map[string]any{
			"space_path":      stage9DualSpacePath,
			"batch_title":     "Stage 9 dual-mode parity",
			"mode":            ingest.IngestModeSingleDoc,
			"idempotency_key": stage9DualIdempotency,
			"sources": []map[string]any{{
				"source_id": stage9DualSourceID,
				"blob_id":   blobID,
				"filename":  "report.md",
			}},
		})
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("submit ingest: %w", err)
	}
	if status != http.StatusAccepted {
		return stage9SemanticSnapshot{}, fmt.Errorf("submit ingest: %d %s", status, raw)
	}
	var submitResp struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(raw, &submitResp); err != nil || strings.TrimSpace(submitResp.TaskID) == "" {
		return stage9SemanticSnapshot{}, fmt.Errorf("decode ingest submit %s: %v", raw, err)
	}
	overlayID, err := stage9WaitRESTIngestOverlay(ctx, client, baseURL, admin, submitResp.TaskID)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	detail, err := stage9WaitPendingReview(ctx, client, baseURL, admin, overlayID)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	registered, err = stage9EntityRegistered(ctx, client, baseURL, admin, stage9DualNewEntityID)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	if registered {
		return stage9SemanticSnapshot{}, fmt.Errorf("new entity %s registered while overlay %s is pending review", stage9DualNewEntityID, overlayID)
	}
	status, raw, err = stage9HTTPRequest(ctx, client, baseURL, http.MethodPost,
		"/api/v1/overlays/"+url.PathEscape(overlayID)+"/apply", admin,
		map[string]any{"expected_overlay_rev": detail.CurrentRev})
	if err != nil {
		return stage9SemanticSnapshot{}, fmt.Errorf("apply overlay %s: %w", overlayID, err)
	}
	if status != http.StatusOK {
		return stage9SemanticSnapshot{}, fmt.Errorf("apply overlay %s: %d %s", overlayID, status, raw)
	}
	if err := stage9WaitApplied(ctx, client, baseURL, admin); err != nil {
		return stage9SemanticSnapshot{}, err
	}
	snapshot, err := stage9CaptureSnapshot(ctx, client, baseURL, admin, blobID, stateDir)
	if err != nil {
		return stage9SemanticSnapshot{}, err
	}
	if err := stage9AssertAppliedSemantics(snapshot, blobID); err != nil {
		return stage9SemanticSnapshot{}, err
	}
	return snapshot, nil
}

type stage9HandlerSlot struct {
	mu      sync.RWMutex
	handler http.Handler
}

func (s *stage9HandlerSlot) set(handler http.Handler) {
	s.mu.Lock()
	s.handler = handler
	s.mu.Unlock()
}

func (s *stage9HandlerSlot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	handler := s.handler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "control plane not ready", http.StatusServiceUnavailable)
		return
	}
	handler.ServeHTTP(w, r)
}

func stage9DeferredHTTPServer(t *testing.T) (*stage9HandlerSlot, string) {
	t.Helper()
	slot := &stage9HandlerSlot{}
	srv := httptest.NewServer(slot)
	t.Cleanup(srv.Close)
	return slot, srv.URL
}

func stage9AdminHeadersWithToken(token string) map[string]string {
	headers := map[string]string{
		server.HeaderPrincipalKind: string(protocol.PrincipalUser),
		server.HeaderIdentityID:    "user:admin",
	}
	if strings.TrimSpace(token) != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return headers
}

func stage9HTTPRequest(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	method, path string,
	headers map[string]string,
	body any,
) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(baseURL, "/")+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

func stage9UploadBlobHTTP(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	headers map[string]string,
	spacePath, filename string,
	data []byte,
) (int, []byte, error) {
	var frame bytes.Buffer
	writer := multipart.NewWriter(&frame)
	if err := writer.WriteField("space_path", spacePath); err != nil {
		return 0, nil, err
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return 0, nil, err
	}
	if _, err := part.Write(data); err != nil {
		return 0, nil, err
	}
	if err := writer.Close(); err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(baseURL, "/")+"/api/v1/blobs", &frame)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

func stage9WaitHealth(ctx context.Context, client *http.Client, baseURL string) error {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		status, _, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodGet, "/healthz", nil, nil)
		if err == nil && status == http.StatusOK {
			return nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return fmt.Errorf("control plane %s did not become healthy: %v", baseURL, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func stage9SeedControlPlane(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	admin map[string]string,
) (string, error) {
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPost, "/api/v1/spaces", admin,
		map[string]any{"space_path": stage9DualSpacePath}); status != http.StatusCreated {
		return "", fmt.Errorf("create space: %d %s (%v)", status, raw, err)
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPut, "/api/v1/spaces/grants", admin,
		map[string]any{
			"space_path": stage9DualSpacePath,
			"subject_id": "user:admin",
			"perm_mask":  int(domain.PermAll),
		}); status != http.StatusOK {
		return "", fmt.Errorf("grant admin space permission: %d %s (%v)", status, raw, err)
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPut, "/api/v1/agents/ceilings", admin,
		map[string]any{
			"agent_id":         ingest.IngestAgentID,
			"max_perm":         int(domain.PermRead | domain.PermWrite),
			"allowed_prefixes": []string{"/"},
		}); status != http.StatusOK {
		return "", fmt.Errorf("set ingest agent ceiling: %d %s (%v)", status, raw, err)
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPut, "/api/v1/spaces/mode", admin,
		map[string]any{
			"space_path":    stage9DualSpacePath,
			"explicit_mode": "REVIEW_REQUIRED",
		}); status != http.StatusOK {
		return "", fmt.Errorf("set space mode: %d %s (%v)", status, raw, err)
	}
	terms := []domain.TermDef{
		{
			Name:        "entity",
			Kind:        domain.TermEntityKind,
			Lifecycle:   domain.LifecycleActive,
			OriginSpace: stage9DualSpacePath,
			Version:     1,
		},
		{
			Name:        "revenue",
			Kind:        domain.TermPredicate,
			Roles:       []domain.RoleDef{{Name: "subject", EntityKind: "entity"}, {Name: "amount", EntityKind: "string"}},
			Lifecycle:   domain.LifecycleActive,
			OriginSpace: stage9DualSpacePath,
			Version:     1,
		},
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPost, "/api/v1/spaces/mutations", admin,
		map[string]any{
			"space_path": stage9DualSpacePath,
			"summary":    "seed Stage 9 dual-mode ontology",
			"mutation":   domain.WriteMutation{Terms: terms},
		}); status != http.StatusOK {
		return "", fmt.Errorf("seed ontology: %d %s (%v)", status, raw, err)
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPost, "/api/v1/entities", admin,
		map[string]any{
			"entity_id":        stage9DualEntityID,
			"owner_space_path": stage9DualSpacePath,
			"object_kind":      domain.ObjectKindEntity,
			"visibility":       domain.VisibilityPublic,
		}); status != http.StatusCreated {
		return "", fmt.Errorf("register entity: %d %s (%v)", status, raw, err)
	}
	if status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPut, "/api/v1/wiki/"+url.PathEscape(stage9DualEntityID), admin,
		server.WikiPutReq{
			BaseVersion:     0,
			ContentMarkdown: stage9DualBaseWiki,
			Summary:         "seed base wiki",
		}); status != http.StatusOK {
		return "", fmt.Errorf("seed base wiki: %d %s (%v)", status, raw, err)
	}
	status, raw, err := stage9UploadBlobHTTP(ctx, client, baseURL, admin, stage9DualSpacePath, "report.md", []byte(stage9DualConstruct))
	if err != nil {
		return "", fmt.Errorf("upload blob: %w", err)
	}
	if status != http.StatusCreated {
		return "", fmt.Errorf("upload blob: %d %s", status, raw)
	}
	var meta blob.BlobMeta
	if err := json.Unmarshal(raw, &meta); err != nil || meta.BlobID == "" {
		return "", fmt.Errorf("decode blob meta %s: %v", raw, err)
	}
	if meta.SpacePath != stage9DualSpacePath {
		return "", fmt.Errorf("blob space = %q", meta.SpacePath)
	}
	status, raw, err = stage9HTTPRequest(ctx, client, baseURL, http.MethodGet,
		"/api/v1/blobs/"+url.PathEscape(meta.BlobID), admin, nil)
	if err != nil {
		return "", fmt.Errorf("download uploaded blob: %w", err)
	}
	if status != http.StatusOK || string(raw) != stage9DualConstruct {
		return "", fmt.Errorf("verify uploaded blob: status=%d body=%q", status, raw)
	}
	return meta.BlobID, nil
}

func stage9WaitRESTIngestOverlay(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	admin map[string]string,
	taskID string,
) (string, error) {
	deadline := time.Now().Add(90 * time.Second)
	var last ingest.TaskStatus
	var lastStatus int
	var lastRaw []byte
	var lastErr error
	for {
		status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodGet,
			"/api/v1/overlays/ingest/"+url.PathEscape(taskID), admin, nil)
		lastStatus, lastRaw, lastErr = status, raw, err
		if err == nil && status == http.StatusOK {
			var decoded ingest.TaskStatus
			if decErr := json.Unmarshal(raw, &decoded); decErr == nil {
				last = decoded
				if decoded.Status.IsTerminal() {
					if !strings.Contains(strings.ToUpper(string(decoded.Status)), "SUCCEED") {
						return "", fmt.Errorf("ingest task %s terminal %s: %s", taskID, decoded.Status, decoded.ErrorSummary)
					}
					if strings.TrimSpace(decoded.OverlayID) == "" {
						return "", fmt.Errorf("ingest task %s succeeded without overlay id: %+v", taskID, decoded)
					}
					return decoded.OverlayID, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("wait ingest %s: http=%d err=%v raw=%s last=%+v",
				taskID, lastStatus, lastErr, lastRaw, last)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func stage9WaitPendingReview(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	admin map[string]string,
	overlayID string,
) (server.OverlayDetail, error) {
	deadline := time.Now().Add(30 * time.Second)
	var last server.OverlayDetail
	for {
		status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodGet,
			"/api/v1/overlays/"+url.PathEscape(overlayID), admin, nil)
		if err == nil && status == http.StatusOK {
			var detail server.OverlayDetail
			if decErr := json.Unmarshal(raw, &detail); decErr != nil {
				return server.OverlayDetail{}, fmt.Errorf("decode overlay detail: %v (%s)", decErr, raw)
			}
			last = detail
			if detail.Status == domain.OverlayPendingReview {
				return detail, nil
			}
		}
		if time.Now().After(deadline) {
			return server.OverlayDetail{}, fmt.Errorf("overlay %s not pending review: %+v", overlayID, last)
		}
		select {
		case <-ctx.Done():
			return server.OverlayDetail{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func stage9WaitApplied(ctx context.Context, client *http.Client, baseURL string, admin map[string]string) error {
	deadline := time.Now().Add(30 * time.Second)
	var lastStatus int
	var lastRaw []byte
	for {
		status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodPost, "/api/v1/spaces/query", admin,
			map[string]any{"space_path": stage9DualSpacePath, "kind": string(space.QueryRawState)})
		lastStatus, lastRaw = status, raw
		if err == nil && status == http.StatusOK {
			var resp space.QuerySpaceResp
			if err := json.Unmarshal(raw, &resp); err == nil && resp.State != nil && len(resp.State.Ledger.Claims) > 0 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("applied claims did not reach %s: %d %s", stage9DualSpacePath, lastStatus, lastRaw)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func stage9EntityRegistered(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	admin map[string]string,
	entityID string,
) (bool, error) {
	status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodGet, "/api/v1/catalog", admin, nil)
	if err != nil {
		return false, fmt.Errorf("read catalog: %w", err)
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("read catalog: %d %s", status, raw)
	}
	var catalogResp struct {
		Catalog domain.CatalogState `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &catalogResp); err != nil {
		return false, fmt.Errorf("decode catalog: %v", err)
	}
	_, ok := catalogResp.Catalog.EntityRegistry[entityID]
	return ok, nil
}

func stage9AssertAppliedSemantics(snapshot stage9SemanticSnapshot, blobID string) error {
	if !stage9SnapshotHasEntity(snapshot, stage9DualNewEntityID) {
		return fmt.Errorf("new entity %s was not registered in %s after apply", stage9DualNewEntityID, stage9DualSpacePath)
	}
	obsID := ""
	for _, obs := range snapshot.Observations {
		if obs.Blob == "<blob>" && blobID != "" {
			obsID = obs.ID
			break
		}
	}
	if obsID == "" {
		return fmt.Errorf("no observation references uploaded blob %s", blobID)
	}
	linked := false
	for _, claim := range snapshot.Claims {
		if claim.ObsID == obsID {
			linked = true
			break
		}
	}
	if !linked {
		return fmt.Errorf("no claim links to observation %s", obsID)
	}
	return nil
}

func stage9CaptureSnapshot(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	admin map[string]string,
	blobID, stateDir string,
) (stage9SemanticSnapshot, error) {
	normalize := func(text string) string {
		if blobID != "" {
			text = strings.ReplaceAll(text, blobID, "<blob>")
		}
		if stateDir != "" {
			text = strings.ReplaceAll(text, stateDir, "<state>")
		}
		return text
	}
	var snapshot stage9SemanticSnapshot
	status, raw, err := stage9HTTPRequest(ctx, client, baseURL, http.MethodGet, "/api/v1/catalog", admin, nil)
	if err != nil {
		return snapshot, fmt.Errorf("read catalog: %w", err)
	}
	if status != http.StatusOK {
		return snapshot, fmt.Errorf("read catalog: %d %s", status, raw)
	}
	var catalogResp struct {
		Catalog domain.CatalogState `json:"catalog"`
	}
	if err := json.Unmarshal(raw, &catalogResp); err != nil {
		return snapshot, fmt.Errorf("decode catalog: %v", err)
	}
	for entityID, meta := range catalogResp.Catalog.EntityRegistry {
		if meta.OwnerSpacePath != stage9DualSpacePath {
			continue
		}
		snapshot.Entities = append(snapshot.Entities, stage9EntitySnap{
			EntityID:  entityID,
			Owner:     meta.OwnerSpacePath,
			Vis:       meta.Visibility,
			Kind:      meta.ObjectKind,
			Archived:  meta.Archived,
			AutoLinks: meta.AutoAcceptLinks,
		})
	}
	sort.Slice(snapshot.Entities, func(i, j int) bool {
		return snapshot.Entities[i].EntityID < snapshot.Entities[j].EntityID
	})

	status, raw, err = stage9HTTPRequest(ctx, client, baseURL, http.MethodPost, "/api/v1/spaces/query", admin,
		map[string]any{"space_path": stage9DualSpacePath, "kind": string(space.QueryRawState)})
	if err != nil {
		return snapshot, fmt.Errorf("query raw state: %w", err)
	}
	if status != http.StatusOK {
		return snapshot, fmt.Errorf("query raw state: %d %s", status, raw)
	}
	var query space.QuerySpaceResp
	if err := json.Unmarshal(raw, &query); err != nil || query.State == nil {
		return snapshot, fmt.Errorf("decode raw state %s: %v", raw, err)
	}
	for _, obs := range query.State.Ledger.Observations {
		cites := append([]string(nil), obs.CitesObsIDs...)
		sort.Strings(cites)
		snapshot.Observations = append(snapshot.Observations, stage9ObservationSnap{
			ID:          obs.ID,
			SpacePath:   obs.SpacePath,
			SourceID:    obs.SourceID,
			SourceKind:  obs.SourceKind,
			Excerpt:     normalize(obs.Excerpt),
			Title:       normalize(obs.Title),
			Blob:        normalize(obs.BlobID),
			MediaCat:    obs.MediaCategory,
			AuthorKind:  obs.Author.Kind,
			AuthorID:    obs.Author.IdentityID,
			Timestamps:  obs.Timestamps,
			CitesObsIDs: cites,
		})
	}
	sort.Slice(snapshot.Observations, func(i, j int) bool {
		return snapshot.Observations[i].ID < snapshot.Observations[j].ID
	})
	for _, mention := range query.State.Ledger.Mentions {
		snapshot.Mentions = append(snapshot.Mentions, stage9MentionSnap{
			ID:          mention.ID,
			ObsID:       mention.ObsID,
			EntityKind:  mention.EntityKind,
			SurfaceText: normalize(mention.SurfaceText),
			SurfaceOnly: mention.SurfaceOnly,
		})
	}
	sort.Slice(snapshot.Mentions, func(i, j int) bool {
		return snapshot.Mentions[i].ID < snapshot.Mentions[j].ID
	})
	for _, link := range query.State.Ledger.MentionLinks {
		snapshot.MentionLinks = append(snapshot.MentionLinks, stage9MentionLinkSnap{
			ID:            link.ID,
			Kind:          link.Kind,
			LeftMentionID: link.LeftMentionID,
			RightMention:  link.RightMentionID,
			ObsID:         link.ObsID,
		})
	}
	sort.Slice(snapshot.MentionLinks, func(i, j int) bool {
		return snapshot.MentionLinks[i].ID < snapshot.MentionLinks[j].ID
	})
	for _, claim := range query.State.Ledger.Claims {
		snapshot.Claims = append(snapshot.Claims, stage9ClaimSnap{
			ID:               claim.ID,
			ObsID:            claim.ObsID,
			Predicate:        claim.Predicate,
			ArgMentionIDs:    append([]string(nil), claim.ArgMentionIDs...),
			ScalarArgIndexes: append([]int(nil), claim.ScalarArgIndexes...),
			Polarity:         claim.Polarity,
			AuthorKind:       claim.Author.Kind,
			AuthorID:         claim.Author.IdentityID,
		})
	}
	sort.Slice(snapshot.Claims, func(i, j int) bool {
		return snapshot.Claims[i].ID < snapshot.Claims[j].ID
	})

	snapshot.Wikis = map[string]stage9WikiSnap{}
	for _, entityID := range []string{stage9DualEntityID, stage9DualNewEntityID} {
		status, raw, err = stage9HTTPRequest(ctx, client, baseURL, http.MethodGet,
			"/api/v1/wiki/"+url.PathEscape(entityID), admin, nil)
		if err != nil {
			return snapshot, fmt.Errorf("read applied wiki %s: %w", entityID, err)
		}
		if status == http.StatusNotFound && entityID == stage9DualNewEntityID {
			continue
		}
		if status != http.StatusOK {
			return snapshot, fmt.Errorf("read applied wiki %s: %d %s", entityID, status, raw)
		}
		var wiki server.WikiReadResp
		if err := json.Unmarshal(raw, &wiki); err != nil {
			return snapshot, fmt.Errorf("decode wiki %s: %v", entityID, err)
		}
		snapshot.Wikis[entityID] = stage9WikiSnap{
			Version:  wiki.Version,
			Markdown: normalize(wiki.ContentMarkdown),
		}
		if entityID == stage9DualEntityID {
			snapshot.WikiVersion = wiki.Version
			snapshot.WikiMarkdown = normalize(wiki.ContentMarkdown)
		}
	}
	return snapshot, nil
}

// ---- remote nib server rig ----

type stage9NibRig struct {
	url        string
	routableIP string
	tasks      *stage9Tasks
}

func (r *stage9NibRig) submittedSpecs() []nibmodel.TaskSpec {
	if r == nil || r.tasks == nil {
		return nil
	}
	return r.tasks.submittedSpecs()
}

func stage9StartNibServer(ctx context.Context, t *testing.T, eryaBin string) (*stage9NibRig, error) {
	t.Helper()
	now := func() time.Time { return time.Now().UTC() }
	tasks := newStage9Tasks(ctx)
	reg := genregistry.NewProcessRegistryActor(genregistry.Options{
		Clock:             now,
		Now:               now,
		ReminderScheduler: stage9Reminders{},
		SuspectTimeout:    time.Minute,
		DeadThreshold:     1,
		Prober:            stage9Prober{},
		DeadNotifier:      tasks,
		BaseContext:       func() context.Context { return ctx },
	})
	reg.SetID(registry.GlobalActorID)
	reg.SetStateManager(actorrt.NewMemStateManager())
	tasks.registry = reg

	workerInvoker := newStage9WorkerInvoker(stage9AppToken)
	disp := &nibserver.Dispatcher{
		Tasks:    tasks,
		Registry: reg,
		Workers:  workerInvoker,
		Clock:    now,
	}
	nibSrv, err := nibserver.New(nibserver.Config{
		PublicAddr:     "127.0.0.1:0",
		APIToken:       stage9NibToken,
		AppAPIToken:    stage9AppToken,
		Tasks:          tasks,
		Registry:       reg,
		Workers:        workerInvoker,
		Dispatcher:     disp,
		Clock:          now,
		DisableWebUI:   true,
		BlobSigningKey: bytes.Repeat([]byte{7}, 32),
		Decisions:      nibserver.NewMemoryDecisionStore(now),
		EventJournal:   nibserver.NewMemoryEventJournalStore(nibserver.EventJournalConfig{Clock: now}),
		Runs:           nibserver.NewMemoryRunStore(nibserver.RunStoreConfig{Clock: now}),
		Schemas:        nibserver.NewMemorySchemaStore(nibserver.SchemaStoreConfig{Clock: now}),
	})
	if err != nil {
		return nil, fmt.Errorf("new nib server: %w", err)
	}
	tasks.srv = nibSrv
	t.Cleanup(func() { _ = nibSrv.Stop(context.Background()) })

	proc, err := processexecutor.New(processexecutor.Config{Plugins: []processexecutor.PluginConfig{{
		Name:    "erya",
		Command: eryaBin,
		Args:    []string{"nib-executor"},
	}}})
	if err != nil {
		return nil, fmt.Errorf("new process executor: %w", err)
	}
	if err := proc.Start(ctx); err != nil {
		_ = proc.Close(context.Background())
		return nil, fmt.Errorf("start erya nib-executor plugin: %w", err)
	}
	t.Cleanup(func() { _ = proc.Close(context.Background()) })

	executors := executor.NewCompositeExecutor(executor.NewBuiltinExecutor(), proc)
	worker, err := nibworker.NewTaskWorker(nibworker.Options{
		ProcessID: stage9WorkerProc,
		AppID:     stage9WorkerApp,
		Executors: executors,
		Registry:  reg,
		Tasks:     tasks,
		Capacity: nibworker.Capacity{
			MaxConcurrency:         2,
			TotalMilliCPU:          2000,
			AllocatableMilliCPU:    2000,
			TotalMemoryBytes:       1 << 30,
			AllocatableMemoryBytes: 1 << 30,
			Attributes:             map[string]string{"runtime": "host"},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("new nib task worker: %w", err)
	}
	t.Cleanup(worker.Stop)
	if _, err := worker.RegisterOnce(ctx); err != nil {
		return nil, fmt.Errorf("register nib task worker: %w", err)
	}
	workerInvoker.setHandler(stage9WorkerApp, worker.MuxWithAppToken(stage9AppToken))

	runCtx, runCancel := context.WithCancel(ctx)
	t.Cleanup(runCancel)
	go disp.Run(runCtx)
	nibHTTP := httptest.NewServer(nibSrv.PublicHandler())
	t.Cleanup(nibHTTP.Close)
	return &stage9NibRig{url: nibHTTP.URL, tasks: tasks}, nil
}

type stage9Reminders struct{}

func (stage9Reminders) RegisterReminder(context.Context, string, string, string, time.Duration, time.Duration) error {
	return nil
}
func (stage9Reminders) UnregisterReminder(context.Context, string, string, string) error { return nil }
func (stage9Reminders) EnsureProbeReminder(context.Context, string, string, string, time.Duration, time.Duration) error {
	return nil
}

type stage9Prober struct{}

func (stage9Prober) Ping(context.Context, string, string) error { return nil }

type stage9Tasks struct {
	mu        sync.Mutex
	actors    map[string]*gentask.TaskActor
	submitted []nibmodel.TaskSpec
	registry  *genregistry.ProcessRegistryActor
	srv       *nibserver.Server
	base      context.Context
}

func newStage9Tasks(base context.Context) *stage9Tasks {
	return &stage9Tasks{actors: make(map[string]*gentask.TaskActor), base: base}
}

func (r *stage9Tasks) actor(id string) *gentask.TaskActor {
	r.mu.Lock()
	defer r.mu.Unlock()
	if actor, ok := r.actors[id]; ok {
		return actor
	}
	actor := gentask.NewTaskActor(gentask.Options{
		Clock:             func() time.Time { return time.Now().UTC() },
		ReminderScheduler: stage9Reminders{},
		Releaser:          r,
		TerminalNotifier:  r.srv.TaskTerminalNotifier(),
		ReadinessNotifier: r.srv.TaskReadinessNotifier(),
		JournalNotifier:   r.srv.TaskJournalNotifier(),
		BaseContext:       func() context.Context { return r.base },
	})
	actor.SetID(id)
	actor.SetStateManager(actorrt.NewMemStateManager())
	r.actors[id] = actor
	return actor
}

func (r *stage9Tasks) ReleaseClaim(ctx context.Context, req task.ReleaseClaimReq) (task.ReleaseClaimResp, error) {
	_, err := r.registry.ReleaseSlot(ctx, &registry.ReleaseSlotReq{LeaseID: req.LeaseID, LeaseKey: req.LeaseKey})
	return task.ReleaseClaimResp{Closed: err == nil}, err
}

func (r *stage9Tasks) SubmitTask(ctx context.Context, req *task.SubmitTaskReq) (*task.SubmitTaskResp, error) {
	r.mu.Lock()
	spec := req.Spec
	spec.Payload = append(json.RawMessage(nil), req.Spec.Payload...)
	r.submitted = append(r.submitted, spec)
	r.mu.Unlock()
	return r.actor(req.Spec.TaskID).SubmitTask(ctx, req)
}

func (r *stage9Tasks) submittedSpecs() []nibmodel.TaskSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]nibmodel.TaskSpec, len(r.submitted))
	for i, spec := range r.submitted {
		out[i] = spec
		out[i].Payload = append(json.RawMessage(nil), spec.Payload...)
	}
	return out
}
func (r *stage9Tasks) GetTask(ctx context.Context, req *task.GetTaskReq) (*task.GetTaskResp, error) {
	return r.actor(req.TaskID).GetTask(ctx, req)
}
func (r *stage9Tasks) PauseTask(ctx context.Context, req *task.PauseTaskReq) (*task.PauseTaskResp, error) {
	return r.actor(req.TaskID).PauseTask(ctx, req)
}
func (r *stage9Tasks) ResumeTask(ctx context.Context, req *task.ResumeTaskReq) (*task.ResumeTaskResp, error) {
	return r.actor(req.TaskID).ResumeTask(ctx, req)
}
func (r *stage9Tasks) CancelTask(ctx context.Context, req *task.CancelTaskReq) (*task.CancelTaskResp, error) {
	return r.actor(req.TaskID).CancelTask(ctx, req)
}
func (r *stage9Tasks) AckTaskTerminal(ctx context.Context, req *task.AckTaskTerminalReq) (*task.AckTaskTerminalResp, error) {
	return r.actor(req.TaskID).AckTaskTerminal(ctx, req)
}
func (r *stage9Tasks) SubmitDecision(ctx context.Context, req *task.SubmitDecisionReq) (*task.SubmitDecisionResp, error) {
	return r.actor(req.TaskID).SubmitDecision(ctx, req)
}
func (r *stage9Tasks) WaitHuman(ctx context.Context, req *task.WaitHumanReq) (*task.WaitHumanResp, error) {
	return r.actor(req.TaskID).WaitHuman(ctx, req)
}
func (r *stage9Tasks) BindLease(ctx context.Context, req *task.BindLeaseReq) (*task.BindLeaseResp, error) {
	return r.actor(req.TaskID).BindLease(ctx, req)
}
func (r *stage9Tasks) RecordPendingClaim(ctx context.Context, req *task.RecordPendingClaimReq) (*task.RecordPendingClaimResp, error) {
	return r.actor(req.TaskID).RecordPendingClaim(ctx, req)
}
func (r *stage9Tasks) ClearPendingClaim(ctx context.Context, req *task.ClearPendingClaimReq) (*task.ClearPendingClaimResp, error) {
	return r.actor(req.TaskID).ClearPendingClaim(ctx, req)
}
func (r *stage9Tasks) StartExecution(ctx context.Context, req *task.StartExecutionReq) (*task.StartExecutionResp, error) {
	return r.actor(req.TaskID).StartExecution(ctx, req)
}
func (r *stage9Tasks) Checkpoint(ctx context.Context, req *task.CheckpointReq) (*task.CheckpointResp, error) {
	return r.actor(req.TaskID).Checkpoint(ctx, req)
}
func (r *stage9Tasks) CompleteTask(ctx context.Context, req *task.CompleteTaskReq) (*task.CompleteTaskResp, error) {
	return r.actor(req.TaskID).CompleteTask(ctx, req)
}
func (r *stage9Tasks) WaitForHuman(ctx context.Context, req *task.WaitForHumanReq) (*task.WaitForHumanResp, error) {
	return r.actor(req.TaskID).WaitForHuman(ctx, req)
}
func (r *stage9Tasks) ReportReadiness(ctx context.Context, req *task.ReportReadinessReq) (*task.ReportReadinessResp, error) {
	return r.actor(req.TaskID).ReportReadiness(ctx, req)
}
func (r *stage9Tasks) DependenciesSatisfied(ctx context.Context, req *task.DependenciesSatisfiedReq) (*task.DependenciesSatisfiedResp, error) {
	return r.actor(req.TaskID).DependenciesSatisfied(ctx, req)
}
func (r *stage9Tasks) DependencyFailed(ctx context.Context, req *task.DependencyFailedReq) (*task.DependencyFailedResp, error) {
	return r.actor(req.TaskID).DependencyFailed(ctx, req)
}
func (r *stage9Tasks) WorkerDead(ctx context.Context, taskID string, req *task.WorkerDeadReq) (*task.WorkerDeadResp, error) {
	return r.actor(taskID).OnWorkerDead(ctx, req)
}
func (r *stage9Tasks) NotifyWorkerDead(ctx context.Context, actorType, id string, notice registry.WorkerDeadNotification) error {
	if actorType != task.ActorType {
		return fmt.Errorf("unexpected death notification target %q", actorType)
	}
	resp, err := r.WorkerDead(ctx, id, &task.WorkerDeadReq{
		LeaseID: notice.LeaseID, LeaseKey: notice.LeaseKey, ProcessID: notice.ProcessID,
		AppID: notice.AppID, Reason: notice.Reason,
	})
	if err == nil && (resp == nil || !resp.Accepted) {
		return fmt.Errorf("death notification rejected for %s", id)
	}
	return err
}

type stage9WorkerInvoker struct {
	mu       sync.RWMutex
	handlers map[string]http.Handler
	appToken string
}

func newStage9WorkerInvoker(appToken string) *stage9WorkerInvoker {
	return &stage9WorkerInvoker{handlers: make(map[string]http.Handler), appToken: appToken}
}

func (i *stage9WorkerInvoker) setHandler(app string, handler http.Handler) {
	i.mu.Lock()
	i.handlers[app] = handler
	i.mu.Unlock()
}

func (i *stage9WorkerInvoker) call(ctx context.Context, app, path string, body any) (*httptest.ResponseRecorder, error) {
	i.mu.RLock()
	handler, ok := i.handlers[app]
	i.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("stage9: unexpected worker app %q", app)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set(common.APITokenKey, i.appToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code >= 400 {
		return rec, fmt.Errorf("worker %s: %d %s", path, rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	return rec, nil
}

func (i *stage9WorkerInvoker) StartTask(ctx context.Context, app string, req *nibworker.StartTaskReq) (*nibworker.StartTaskResp, error) {
	rec, err := i.call(ctx, app, "/start_task", req)
	if err != nil {
		return nil, err
	}
	var resp nibworker.StartTaskResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i *stage9WorkerInvoker) PauseTask(ctx context.Context, app string, req *nibworker.ControlTaskReq) (*nibworker.ControlTaskResp, error) {
	rec, err := i.call(ctx, app, "/pause_task", req)
	if err != nil {
		return nil, err
	}
	var resp nibworker.ControlTaskResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i *stage9WorkerInvoker) AbortTask(ctx context.Context, app string, req *nibworker.ControlTaskReq) (*nibworker.ControlTaskResp, error) {
	rec, err := i.call(ctx, app, "/abort_task", req)
	if err != nil {
		return nil, err
	}
	var resp nibworker.ControlTaskResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (i *stage9WorkerInvoker) EnqueueDecision(ctx context.Context, app string, req *nibworker.EnqueueDecisionReq) (*nibworker.EnqueueDecisionResp, error) {
	rec, err := i.call(ctx, app, "/enqueue_decision", req)
	if err != nil {
		return nil, err
	}
	var resp nibworker.EnqueueDecisionResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// stage9NoopSearchBackend satisfies search.ProjectionBackend without indexing.
type stage9NoopSearchBackend struct{}

func (stage9NoopSearchBackend) UpsertDocuments(context.Context, []search.SearchDocument) error {
	return nil
}

func (stage9NoopSearchBackend) ReplaceSpaceDocuments(context.Context, string, []search.SearchDocument) error {
	return nil
}

func (stage9NoopSearchBackend) ResetAll(context.Context) error { return nil }

func (stage9NoopSearchBackend) Query(context.Context, search.SearchQuery) (search.SearchResponse, error) {
	return search.SearchResponse{Hits: []search.SearchHit{}}, nil
}

func (stage9NoopSearchBackend) LoadCheckpoint(context.Context) (search.ProjectionCheckpoint, error) {
	return search.ProjectionCheckpoint{}, nil
}

func (stage9NoopSearchBackend) SaveCheckpoint(context.Context, search.ProjectionCheckpoint) error {
	return nil
}

func (stage9NoopSearchBackend) Close() error { return nil }

var _ search.ProjectionBackend = stage9NoopSearchBackend{}
