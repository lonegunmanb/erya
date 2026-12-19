//go:build integration

package daprhost_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
	host "github.com/lonegunmanb/erya/internal/daprhost"
)

func startIntegrationManager(t *testing.T, opts host.Options) (*host.Manager, daprclient.Client) {
	t.Helper()
	m, err := host.NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	startCtx, cancelStart := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelStart()
	client, err := m.Start(startCtx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancelStop := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelStop()
		_ = m.Stop(stopCtx)
	})
	return m, client
}

func stopIntegrationManager(t *testing.T, m *host.Manager) {
	t.Helper()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelStop()
	if err := m.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func startLoopbackApp(t *testing.T, handler http.Handler) (int, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback app: %v", err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = server.Serve(listener)
	}()
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = server.Close()
		t.Fatalf("unexpected app listener address %T", listener.Addr())
	}
	return tcpAddr.Port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}
}

func startBasicActorApp(t *testing.T, entitiesJSON string) (int, func()) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/dapr/config", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(entitiesJSON))
	})
	mux.HandleFunc("/dapr/subscribe", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/actors/EryaActor/qc-instance/method/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`"pong-actor"`))
	})
	return startLoopbackApp(t, mux)
}

func invokeActorMethod(t *testing.T, ctx context.Context, m *host.Manager, actorType, actorID, method string) (int, string) {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(m.HTTPPort()) + "/v1.0/actors/" + actorType + "/" + actorID + "/method/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		t.Fatalf("NewRequest actor invoke: %v", err)
	}
	req.Header.Set("dapr-api-token", m.DaprAPIToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("actor invoke request: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read actor invoke response: %v", readErr)
	}
	return resp.StatusCode, string(body)
}

func TestDaprHostIntegration_SQLiteStartAuthStateAndCleanStop(t *testing.T) {
	stateDir := t.TempDir()
	m, client := startIntegrationManager(t, host.Options{
		AppID:    "erya-integration",
		StateDir: stateDir,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url := "http://127.0.0.1:" + strconv.Itoa(m.HTTPPort()) + "/v1.0/metadata"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unauthenticated metadata request: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("close metadata response: %v", closeErr)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /v1.0/metadata status = %d, want 401", resp.StatusCode)
	}

	key := "integration-key"
	value := []byte(`"value"`)
	if err := client.SaveState(ctx, host.StateStoreName, key, value, nil); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	item, err := client.GetState(ctx, host.StateStoreName, key, nil)
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if string(item.Value) != string(value) {
		t.Fatalf("GetState value = %q, want %q", item.Value, value)
	}

	stopIntegrationManager(t, m)
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatalf("RemoveAll stateDir after Stop: %v", err)
	}
}

func TestDaprHostIntegration_ActorStateTransactionsAndTTL(t *testing.T) {
	stateDir := t.TempDir()
	appPort, closeApp := startBasicActorApp(t, `{"entities":["EryaActor"]}`)
	defer closeApp()

	m, client := startIntegrationManager(t, host.Options{
		AppID:    "erya-integration-actors",
		StateDir: stateDir,
		AppPort:  appPort,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	status, body := invokeActorMethod(t, ctx, m, "EryaActor", "qc-instance", "ping")
	if status != http.StatusOK || body != `"pong-actor"` {
		t.Fatalf("activation invoke = (%d, %s), want (200, \"pong-actor\")", status, body)
	}
	writer := host.NewActorStateManager(client, "EryaActor", "qc-instance")
	if err := writer.Set(ctx, "save-key", "v1"); err != nil {
		t.Fatalf("Set save-key: %v", err)
	}
	if err := writer.Set(ctx, "existing", "old"); err != nil {
		t.Fatalf("Set existing: %v", err)
	}
	if err := writer.Save(ctx); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reader := host.NewActorStateManager(client, "EryaActor", "qc-instance")
	var got string
	if err := reader.Get(ctx, "save-key", &got); err != nil || got != "v1" {
		t.Fatalf("Get save-key = (%q, %v), want v1", got, err)
	}
	// Save must clear staged state so a repeated Save is a no-op and does not replay.
	if err := writer.Save(ctx); err != nil {
		t.Fatalf("repeated Save must be no-op: %v", err)
	}

	if err := writer.Remove(ctx, "existing"); err != nil {
		t.Fatalf("Remove existing: %v", err)
	}
	if err := writer.Add(ctx, "existing", "new"); err != nil {
		t.Fatalf("Add after staged delete: %v", err)
	}
	if err := writer.Save(ctx); err != nil {
		t.Fatalf("Save delete+add: %v", err)
	}
	got = ""
	if err := reader.Get(ctx, "existing", &got); err != nil || got != "new" {
		t.Fatalf("Get existing after delete+add = (%q, %v), want new", got, err)
	}

	if err := writer.SetWithTTL(ctx, "ttl-key", "ephemeral", 2*time.Second); err != nil {
		t.Fatalf("SetWithTTL ttl-key: %v", err)
	}
	if err := writer.Set(ctx, "persist-key", "stable"); err != nil {
		t.Fatalf("Set persist-key: %v", err)
	}
	if err := writer.Save(ctx); err != nil {
		t.Fatalf("Save TTL transaction: %v", err)
	}
	ttlReader := host.NewActorStateManager(client, "EryaActor", "qc-instance")
	if err := ttlReader.Get(ctx, "ttl-key", &got); err != nil || got != "ephemeral" {
		t.Fatalf("Get ttl-key immediately = (%q, %v), want ephemeral", got, err)
	}
	waitForActorStateExpiry(t, ctx, ttlReader, "ttl-key")
	if err := ttlReader.Get(ctx, "persist-key", &got); err != nil || got != "stable" {
		t.Fatalf("Get persist-key after TTL expiry = (%q, %v), want stable", got, err)
	}

	stopIntegrationManager(t, m)
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatalf("RemoveAll stateDir after Stop: %v", err)
	}
}

func waitForActorStateExpiry(t *testing.T, ctx context.Context, mgr interface {
	Get(context.Context, string, any) error
}, key string) {
	t.Helper()
	deadlineCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		var value string
		if err := mgr.Get(deadlineCtx, key, &value); err != nil {
			return
		}
		select {
		case <-deadlineCtx.Done():
			t.Fatalf("actor state key %q did not expire before deadline", key)
		case <-ticker.C:
		}
	}
}

func TestDaprHostIntegration_AppPortDelayedConfigReadiness(t *testing.T) {
	configEntered := make(chan struct{})
	releaseConfig := make(chan struct{})
	var enterOnce sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("/dapr/config", func(w http.ResponseWriter, _ *http.Request) {
		enterOnce.Do(func() { close(configEntered) })
		<-releaseConfig
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entities":["QCActor"]}`))
	})
	mux.HandleFunc("/dapr/subscribe", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/actors/QCActor/qc-instance/method/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`"pong"`))
	})
	appPort, closeApp := startLoopbackApp(t, mux)
	defer closeApp()

	stateDir := t.TempDir()
	m, err := host.NewManager(host.Options{
		AppID:    "erya-integration-delayed",
		StateDir: stateDir,
		AppPort:  appPort,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	startCtx, cancelStart := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelStart()
	type startResult struct {
		client daprclient.Client
		err    error
	}
	startDone := make(chan startResult, 1)
	go func() {
		client, startErr := m.Start(startCtx)
		startDone <- startResult{client: client, err: startErr}
	}()
	defer func() {
		stopCtx, cancelStop := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelStop()
		_ = m.Stop(stopCtx)
	}()

	select {
	case <-configEntered:
	case res := <-startDone:
		close(releaseConfig)
		t.Fatalf("Start returned before app config callback: %v", res.err)
	case <-time.After(60 * time.Second):
		close(releaseConfig)
		t.Fatal("timed out waiting for Dapr to call /dapr/config")
	}
	select {
	case res := <-startDone:
		close(releaseConfig)
		t.Fatalf("Start returned while /dapr/config was still blocked: %v", res.err)
	case <-time.After(500 * time.Millisecond):
	}
	close(releaseConfig)

	var client daprclient.Client
	select {
	case res := <-startDone:
		if res.err != nil {
			t.Fatalf("Start after config release: %v", res.err)
		}
		client = res.client
	case <-time.After(60 * time.Second):
		t.Fatal("timed out waiting for Start after releasing /dapr/config")
	}
	if client == nil {
		t.Fatal("Start returned nil client")
	}

	invokeCtx, cancelInvoke := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelInvoke()
	status, body := invokeActorMethod(t, invokeCtx, m, "QCActor", "qc-instance", "ping")
	if status != http.StatusOK || body != `"pong"` {
		t.Fatalf("actor invoke = (%d, %s), want (200, \"pong\")", status, body)
	}

	stopIntegrationManager(t, m)
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatalf("RemoveAll stateDir after Stop: %v", err)
	}
}

func TestDaprHostIntegration_RelativeStatePaths(t *testing.T) {
	root := t.TempDir()
	callerDir := filepath.Join(root, "caller", "deep")
	if err := os.MkdirAll(callerDir, 0o755); err != nil {
		t.Fatalf("mkdir caller dir: %v", err)
	}
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(originalWD); chdirErr != nil {
			t.Errorf("restore working directory: %v", chdirErr)
		}
	})
	if err := os.Chdir(callerDir); err != nil {
		t.Fatalf("Chdir caller dir: %v", err)
	}

	relativeStateDir := filepath.Join("..", "..", "state-root", "nested")
	wantStateDir := filepath.Join(root, "state-root", "nested")
	m, client := startIntegrationManager(t, host.Options{
		AppID:    "erya-integration-relative",
		StateDir: relativeStateDir,
	})
	if m.ComponentsDir() != filepath.Join(wantStateDir, "components") {
		t.Fatalf("ComponentsDir = %q, want %q", m.ComponentsDir(), filepath.Join(wantStateDir, "components"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.SaveState(ctx, host.StateStoreName, "relative-key", []byte(`"relative"`), nil); err != nil {
		t.Fatalf("SaveState relative: %v", err)
	}
	item, err := client.GetState(ctx, host.StateStoreName, "relative-key", nil)
	if err != nil {
		t.Fatalf("GetState relative: %v", err)
	}
	if string(item.Value) != `"relative"` {
		t.Fatalf("GetState relative value = %q, want \"relative\"", item.Value)
	}

	stopIntegrationManager(t, m)
	if err := os.RemoveAll(wantStateDir); err != nil {
		t.Fatalf("RemoveAll resolved state dir after Stop: %v", err)
	}
}
