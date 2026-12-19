package daprhost_test

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dapr/go-sdk/actor"
	daprclient "github.com/dapr/go-sdk/client"
	host "github.com/lonegunmanb/erya/internal/daprhost"
)

type stubDaprClient struct {
	daprclient.Client
	mu            sync.Mutex
	remote        map[string][]byte
	saveCalls     int
	getCalls      int
	lastActorType string
	lastActorID   string
	lastOps       []*daprclient.ActorStateOperation
	saveErr       error
	getErr        error
}

func (s *stubDaprClient) GetActorState(_ context.Context, req *daprclient.GetActorStateRequest) (*daprclient.GetActorStateResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls++
	if s.getErr != nil {
		return nil, s.getErr
	}
	if req == nil {
		return nil, errors.New("nil request")
	}
	data, ok := s.remote[req.KeyName]
	if !ok {
		return &daprclient.GetActorStateResponse{}, nil
	}
	return &daprclient.GetActorStateResponse{Data: append([]byte(nil), data...)}, nil
}

func (s *stubDaprClient) SaveStateTransactionally(_ context.Context, actorType, actorID string, operations []*daprclient.ActorStateOperation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveCalls++
	s.lastActorType = actorType
	s.lastActorID = actorID
	s.lastOps = make([]*daprclient.ActorStateOperation, len(operations))
	for i, op := range operations {
		cp := *op
		cp.Value = append([]byte(nil), op.Value...)
		if op.TTLInSeconds != nil {
			ttl := *op.TTLInSeconds
			cp.TTLInSeconds = &ttl
		}
		s.lastOps[i] = &cp
	}
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.remote == nil {
		s.remote = make(map[string][]byte)
	}
	for _, op := range operations {
		switch op.OperationType {
		case "upsert":
			s.remote[op.Key] = append([]byte(nil), op.Value...)
		case "delete":
			delete(s.remote, op.Key)
		default:
			return errors.New("unexpected operation type: " + op.OperationType)
		}
	}
	return nil
}

func (s *stubDaprClient) snapshotOps() []*daprclient.ActorStateOperation {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]*daprclient.ActorStateOperation, len(s.lastOps))
	copy(cp, s.lastOps)
	return cp
}

func (s *stubDaprClient) counts() (saveCalls, getCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveCalls, s.getCalls
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertContainsAll(t *testing.T, label, content string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(content, want) {
			t.Errorf("%s missing %q\n--- content ---\n%s", label, want, content)
		}
	}
}

func TestRenderComponents_SQLiteAndCleanupIntervalZero(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	m, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	wantComponents := filepath.Join(stateDir, "components")
	if got := m.ComponentsDir(); got != wantComponents {
		t.Fatalf("ComponentsDir = %q, want %q", got, wantComponents)
	}

	slashDir := filepath.ToSlash(stateDir)
	cfg := readTestFile(t, filepath.Join(stateDir, "config.yaml"))
	assertContainsAll(t, "config.yaml", cfg,
		"apiVersion: dapr.io/v1alpha1",
		"kind: Configuration",
		"name: erya-dapr-config",
		"enabled: false",
		"features:",
		"- name: ActorStateTTL\n    enabled: true",
		`component: "sqlite"`,
		`cleanupInterval: "0s"`,
		slashDir+"/dapr-nameresolution.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)",
	)

	stateYAML := readTestFile(t, filepath.Join(wantComponents, "statestore.yaml"))
	assertContainsAll(t, "statestore.yaml", stateYAML,
		"apiVersion: dapr.io/v1alpha1",
		"kind: Component",
		"name: statestore",
		"type: state.sqlite",
		"version: v1",
		"- name: connectionString",
		slashDir+"/erya-state.db",
		"- name: actorStateStore\n    value: \"true\"",
		"- name: busyTimeout\n    value: \"5s\"",
	)

	pubsubYAML := readTestFile(t, filepath.Join(wantComponents, "pubsub.yaml"))
	assertContainsAll(t, "pubsub.yaml", pubsubYAML,
		"apiVersion: dapr.io/v1alpha1",
		"kind: Component",
		"name: eryapubsub",
		"type: pubsub.in-memory",
		"version: v1",
	)

	if host.StateStoreName != "statestore" || host.PubSubName != "eryapubsub" {
		t.Fatalf("unexpected constants: state=%q pubsub=%q", host.StateStoreName, host.PubSubName)
	}

	appToken, daprToken := m.AppAPIToken(), m.DaprAPIToken()
	if len(appToken) != 64 || len(daprToken) != 64 {
		t.Fatalf("token lengths = %d, %d; want 64, 64", len(appToken), len(daprToken))
	}
	if appToken == daprToken {
		t.Fatal("generated APP_API_TOKEN and DAPR_API_TOKEN must differ")
	}
	for name, tok := range map[string]string{"app": appToken, "dapr": daprToken} {
		if tok != strings.ToLower(tok) {
			t.Errorf("%s token must be lowercase hex: %q", name, tok)
		}
		decoded, decodeErr := hex.DecodeString(tok)
		if decodeErr != nil || len(decoded) != 32 {
			t.Errorf("%s token must be 32 random bytes hex, got %q (err=%v, len=%d)", name, tok, decodeErr, len(decoded))
		}
	}
}

func TestRenderComponents_PostgreSQLV2(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	dsn := "postgres://erya:secret@127.0.0.1:5432/erya?sslmode=disable"
	m, err := host.NewManager(host.Options{
		AppID:                 "erya-server",
		StateDir:              stateDir,
		Store:                 host.StorePostgreSQL,
		PostgresConnectionStr: dsn,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	stateYAML := readTestFile(t, filepath.Join(m.ComponentsDir(), "statestore.yaml"))
	assertContainsAll(t, "statestore.yaml", stateYAML,
		"name: statestore",
		"type: state.postgresql",
		"version: v2",
		"- name: connectionString\n    value: \""+dsn+"\"",
		"- name: actorStateStore\n    value: \"true\"",
	)
	if strings.Contains(stateYAML, "state.sqlite") {
		t.Errorf("postgresql statestore must not reference state.sqlite:\n%s", stateYAML)
	}
	if strings.Contains(stateYAML, "busyTimeout") {
		t.Errorf("postgresql statestore must not include SQLite busyTimeout:\n%s", stateYAML)
	}

	cfg := readTestFile(t, filepath.Join(stateDir, "config.yaml"))
	assertContainsAll(t, "config.yaml", cfg, `cleanupInterval: "0s"`, `component: "sqlite"`)

	for _, emptyDSN := range []string{"", "   "} {
		failDir := t.TempDir()
		if _, err := host.NewManager(host.Options{
			AppID:                 "erya-server",
			StateDir:              failDir,
			Store:                 host.StorePostgreSQL,
			PostgresConnectionStr: emptyDSN,
		}); err == nil {
			t.Fatalf("NewManager with empty DSN %q must fail closed", emptyDSN)
		}
		if _, statErr := os.Stat(filepath.Join(failDir, "components")); !os.IsNotExist(statErr) {
			t.Fatalf("failed NewManager must not create components dir, stat err=%v", statErr)
		}
	}
}

func TestActorStateManager_StagedSaveAndFlush(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stub := &stubDaprClient{remote: map[string][]byte{}}
	mgr := host.NewActorStateManager(stub, "EryaActor", "actor-1")

	if err := mgr.Set(ctx, "k1", map[string]string{"a": "b"}); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if ok, err := mgr.Contains(ctx, "k1"); err != nil || !ok {
		t.Fatalf("Contains staged k1 = (%v, %v), want (true, nil)", ok, err)
	}
	var got map[string]string
	if err := mgr.Get(ctx, "k1", &got); err != nil {
		t.Fatalf("Get staged k1: %v", err)
	}
	if got["a"] != "b" {
		t.Fatalf("Get staged k1 = %v, want a=b", got)
	}
	if saveCalls, _ := stub.counts(); saveCalls != 0 {
		t.Fatalf("Set must not call SaveStateTransactionally, calls=%d", saveCalls)
	}

	stub.saveErr = errors.New("save failed")
	if err := mgr.Save(ctx); err == nil {
		t.Fatal("Save must return injected error")
	}
	saveCalls, _ := stub.counts()
	if saveCalls != 1 {
		t.Fatalf("saveCalls = %d, want 1", saveCalls)
	}
	if stub.lastActorType != "EryaActor" || stub.lastActorID != "actor-1" {
		t.Fatalf("transaction target = %s/%s, want EryaActor/actor-1", stub.lastActorType, stub.lastActorID)
	}
	if ok, err := mgr.Contains(ctx, "k1"); err != nil || !ok {
		t.Fatalf("failed Save must retain staged k1, Contains=(%v, %v)", ok, err)
	}

	mgr.Flush(ctx)
	if ok, err := mgr.Contains(ctx, "k1"); err != nil || ok {
		t.Fatalf("Flush must clear staged k1, Contains=(%v, %v)", ok, err)
	}
	if len(stub.remote) != 0 {
		t.Fatalf("failed Save must not write remote state: %v", stub.remote)
	}

	stub.saveErr = nil
	if err := mgr.Set(ctx, "k1", map[string]string{"a": "c"}); err != nil {
		t.Fatalf("Set k1: %v", err)
	}
	if err := mgr.SetWithTTL(ctx, "k2", "ttl-value", 5*time.Second); err != nil {
		t.Fatalf("SetWithTTL k2: %v", err)
	}
	if err := mgr.Remove(ctx, "k3"); err != nil {
		t.Fatalf("Remove k3: %v", err)
	}
	if err := mgr.Save(ctx); err != nil {
		t.Fatalf("Save: %v", err)
	}
	ops := stub.snapshotOps()
	if len(ops) != 3 {
		t.Fatalf("transaction ops = %d, want 3", len(ops))
	}
	wantKeys := []string{"k1", "k2", "k3"}
	for i, wantKey := range wantKeys {
		if ops[i].Key != wantKey {
			t.Fatalf("op[%d].Key = %q, want %q", i, ops[i].Key, wantKey)
		}
	}
	if ops[0].OperationType != "upsert" || ops[1].OperationType != "upsert" || ops[2].OperationType != "delete" {
		t.Fatalf("op types = %s,%s,%s; want upsert,upsert,delete", ops[0].OperationType, ops[1].OperationType, ops[2].OperationType)
	}
	if ops[1].TTLInSeconds == nil || *ops[1].TTLInSeconds != 5 {
		t.Fatalf("k2 TTL = %v, want 5", ops[1].TTLInSeconds)
	}
	if ops[0].TTLInSeconds != nil {
		t.Fatalf("k1 TTL = %v, want nil", *ops[0].TTLInSeconds)
	}
	if len(ops[2].Value) != 0 || ops[2].TTLInSeconds != nil {
		t.Fatalf("delete op must have no value/ttl: value=%q ttl=%v", ops[2].Value, ops[2].TTLInSeconds)
	}
	if _, ok := stub.remote["k3"]; ok {
		t.Fatal("delete op must remove k3 from stub remote state")
	}

	saveCallsBeforeReplay, _ := stub.counts()
	if err := mgr.Save(ctx); err != nil {
		t.Fatalf("second Save after success: %v", err)
	}
	if saveCallsAfterReplay, _ := stub.counts(); saveCallsAfterReplay != saveCallsBeforeReplay {
		t.Fatalf("second Save must not replay committed transaction: calls %d -> %d", saveCallsBeforeReplay, saveCallsAfterReplay)
	}
	if _, ok := stub.remote["k3"]; ok {
		t.Fatal("committed delete must not be replayed or leave k3 remote")
	}

	mgr.Flush(ctx)
	var remoteK2 string
	if err := mgr.Get(ctx, "k2", &remoteK2); err != nil {
		t.Fatalf("Get remote k2: %v", err)
	}
	if remoteK2 != "ttl-value" {
		t.Fatalf("remote k2 = %q, want ttl-value", remoteK2)
	}
	if _, getCalls := stub.counts(); getCalls == 0 {
		t.Fatal("expected remote GetActorState calls after Flush")
	}
}

func TestDaprHost_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("option_validation", func(t *testing.T) {
		cases := []struct {
			name string
			opts func(stateDir string) host.Options
		}{
			{"empty_app_id", func(d string) host.Options { return host.Options{AppID: "", StateDir: d} }},
			{"whitespace_app_id", func(d string) host.Options { return host.Options{AppID: "  \t", StateDir: d} }},
			{"empty_state_dir", func(string) host.Options { return host.Options{AppID: "app", StateDir: ""} }},
			{"whitespace_state_dir", func(string) host.Options { return host.Options{AppID: "app", StateDir: "  "} }},
			{"unknown_store", func(d string) host.Options {
				return host.Options{AppID: "app", StateDir: d, Store: host.StoreBackend("redis")}
			}},
			{"postgres_missing_dsn", func(d string) host.Options {
				return host.Options{AppID: "app", StateDir: d, Store: host.StorePostgreSQL}
			}},
			{"postgres_whitespace_dsn", func(d string) host.Options {
				return host.Options{AppID: "app", StateDir: d, Store: host.StorePostgreSQL, PostgresConnectionStr: "  "}
			}},
			{"negative_app_port", func(d string) host.Options {
				return host.Options{AppID: "app", StateDir: d, AppPort: -1}
			}},
			{"equal_provided_tokens", func(d string) host.Options {
				return host.Options{AppID: "app", StateDir: d, AppAPIToken: "same-token", DaprAPIToken: "same-token"}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				stateDir := t.TempDir()
				if _, err := host.NewManager(tc.opts(stateDir)); err == nil {
					t.Fatalf("NewManager(%s) must fail closed", tc.name)
				}
			})
		}

		fileAsDir := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(fileAsDir, []byte("file"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		if _, err := host.NewManager(host.Options{AppID: "app", StateDir: fileAsDir}); err == nil {
			t.Fatal("NewManager with file StateDir must fail closed")
		}
	})

	t.Run("token_generation_and_provided_tokens", func(t *testing.T) {
		m1, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: t.TempDir()})
		if err != nil {
			t.Fatalf("NewManager m1: %v", err)
		}
		m2, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: t.TempDir()})
		if err != nil {
			t.Fatalf("NewManager m2: %v", err)
		}
		for _, m := range []*host.Manager{m1, m2} {
			appTok, daprTok := m.AppAPIToken(), m.DaprAPIToken()
			if len(appTok) != 64 || len(daprTok) != 64 {
				t.Fatalf("token lengths = %d, %d; want 64", len(appTok), len(daprTok))
			}
			if appTok == daprTok {
				t.Fatal("APP_API_TOKEN and DAPR_API_TOKEN must differ")
			}
			for _, tok := range []string{appTok, daprTok} {
				if tok != strings.ToLower(tok) {
					t.Fatalf("token must be lowercase hex: %q", tok)
				}
			}
		}
		if m1.AppAPIToken() == m2.AppAPIToken() {
			t.Fatal("separate Manager instances must get distinct generated tokens")
		}

		provided, err := host.NewManager(host.Options{
			AppID:        "erya-server",
			StateDir:     t.TempDir(),
			AppAPIToken:  "app-token",
			DaprAPIToken: "dapr-token",
		})
		if err != nil {
			t.Fatalf("NewManager provided tokens: %v", err)
		}
		if provided.AppAPIToken() != "app-token" || provided.DaprAPIToken() != "dapr-token" {
			t.Fatalf("provided tokens not preserved: app=%q dapr=%q", provided.AppAPIToken(), provided.DaprAPIToken())
		}
	})

	t.Run("pre_start_accessors_and_idempotent_stop", func(t *testing.T) {
		stateDir := t.TempDir()
		m, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: stateDir})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		if m.Client() != nil {
			t.Fatal("Client before Start must be nil")
		}
		if m.HTTPPort() != 0 || m.GRPCPort() != 0 || m.GRPCAddress() != "" || m.SchedulerAddress() != "" {
			t.Fatalf("pre-start ports/addresses must be zero/empty: http=%d grpc=%d addr=%q sched=%q",
				m.HTTPPort(), m.GRPCPort(), m.GRPCAddress(), m.SchedulerAddress())
		}
		if m.ComponentsDir() != filepath.Join(stateDir, "components") {
			t.Fatalf("ComponentsDir = %q", m.ComponentsDir())
		}
		watch := m.Watch()
		if watch == nil {
			t.Fatal("Watch channel must be non-nil")
		}
		select {
		case watchErr := <-watch:
			t.Fatalf("unexpected watch event before Start: %v", watchErr)
		default:
		}
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("Stop before Start must be idempotent nil, got %v", err)
		}
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("second Stop before Start must be nil, got %v", err)
		}
	})

	t.Run("duplicate_start_interception_and_failed_reset", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-daprd")
		m, err := host.NewManager(host.Options{
			AppID:    "erya-server",
			StateDir: t.TempDir(),
			DaprdBin: missing,
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		ctx := context.Background()
		if _, err := m.Start(ctx); err == nil {
			t.Fatal("Start with missing DaprdBin override must fail")
		}
		if _, err := m.Start(ctx); err == nil || !strings.Contains(err.Error(), "already") {
			t.Fatalf("duplicate Start must be intercepted as already attempted, got %v", err)
		}
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("Stop after failed Start: %v", err)
		}
		if m.HTTPPort() != 0 || m.GRPCPort() != 0 || m.GRPCAddress() != "" || m.Client() != nil {
			t.Fatal("Stop must reset accessors after failed Start")
		}
		if _, err := m.Start(ctx); err == nil || strings.Contains(err.Error(), "already") {
			t.Fatalf("Start after Stop must retry fresh and fail on missing binary, got %v", err)
		}
		if err := m.Stop(ctx); err != nil {
			t.Fatalf("final Stop: %v", err)
		}
	})

	t.Run("binary_override_rejects_directory", func(t *testing.T) {
		dirOverride := t.TempDir()
		m, err := host.NewManager(host.Options{
			AppID:    "erya-server",
			StateDir: t.TempDir(),
			DaprdBin: dirOverride,
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		if _, err := m.Start(context.Background()); err == nil {
			t.Fatal("Start with directory DaprdBin override must fail")
		}
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})

	t.Run("yaml_escaping", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "weird dir 中文")
		dsn := "postgres://u:p\"w\\x@host/db?sslmode=disable\nline2"
		m, err := host.NewManager(host.Options{
			AppID:                 "erya-server",
			StateDir:              stateDir,
			Store:                 host.StorePostgreSQL,
			PostgresConnectionStr: dsn,
		})
		if err != nil {
			t.Fatalf("NewManager portable state path: %v", err)
		}
		stateYAML := readTestFile(t, filepath.Join(m.ComponentsDir(), "statestore.yaml"))
		if strings.Contains(stateYAML, dsn) {
			t.Errorf("raw DSN must be YAML-escaped:\n%s", stateYAML)
		}
		assertContainsAll(t, "statestore.yaml", stateYAML, `\"`, `\\`, `\n`)
		cfg := readTestFile(t, filepath.Join(stateDir, "config.yaml"))
		assertContainsAll(t, "config.yaml", cfg, filepath.ToSlash(stateDir)+"/dapr-nameresolution.db")
	})

	t.Run("existing_manifest_permissions_hardened", func(t *testing.T) {
		stateDir := t.TempDir()
		componentsDir := filepath.Join(stateDir, "components")
		if err := os.MkdirAll(componentsDir, 0o755); err != nil {
			t.Fatalf("mkdir components: %v", err)
		}
		stateManifest := filepath.Join(componentsDir, "statestore.yaml")
		if err := os.WriteFile(stateManifest, []byte("stale: true\n"), 0o644); err != nil {
			t.Fatalf("seed statestore manifest: %v", err)
		}
		if _, err := host.NewManager(host.Options{
			AppID:                 "erya-server",
			StateDir:              stateDir,
			Store:                 host.StorePostgreSQL,
			PostgresConnectionStr: "postgres://user:secret@127.0.0.1:5432/erya",
		}); err != nil {
			t.Fatalf("NewManager over existing manifest: %v", err)
		}
		if runtime.GOOS == "windows" {
			return
		}
		for _, path := range []string{
			stateManifest,
			filepath.Join(componentsDir, "pubsub.yaml"),
			filepath.Join(stateDir, "config.yaml"),
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat %s: %v", path, err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %o, want 600", path, info.Mode().Perm())
			}
		}
	})

	t.Run("add_after_staged_delete_and_multi_adapter_visibility", func(t *testing.T) {
		ctx := context.Background()
		stub := &stubDaprClient{remote: map[string][]byte{"existing": []byte(`"remote"`)}}
		writer := host.NewActorStateManager(stub, "EryaActor", "actor-1")

		if err := writer.Remove(ctx, "existing"); err != nil {
			t.Fatalf("Remove existing: %v", err)
		}
		if err := writer.Add(ctx, "existing", "re-added"); err != nil {
			t.Fatalf("Add after staged delete must treat delete as authoritative: %v", err)
		}
		if saveCalls, getCalls := stub.counts(); saveCalls != 0 || getCalls != 0 {
			t.Fatalf("staged delete Add must not consult remote: save=%d get=%d", saveCalls, getCalls)
		}
		if err := writer.Add(ctx, "existing", "duplicate"); err == nil {
			t.Fatal("duplicate Add after staged delete re-add must fail")
		}
		if err := writer.Save(ctx); err != nil {
			t.Fatalf("Save re-added key: %v", err)
		}
		ops := stub.snapshotOps()
		if len(ops) != 1 || ops[0].Key != "existing" || ops[0].OperationType != "upsert" || string(ops[0].Value) != `"re-added"` {
			t.Fatalf("transaction after staged delete Add = %+v", ops)
		}

		readerB := host.NewActorStateManager(stub, "EryaActor", "actor-1")
		readerC := host.NewActorStateManager(stub, "EryaActor", "actor-1")
		var gotB, gotC string
		if err := readerB.Get(ctx, "existing", &gotB); err != nil || gotB != "re-added" {
			t.Fatalf("readerB Get = (%q, %v), want re-added", gotB, err)
		}
		if err := readerC.Get(ctx, "existing", &gotC); err != nil || gotC != "re-added" {
			t.Fatalf("readerC Get = (%q, %v), want re-added", gotC, err)
		}

		if err := writer.Remove(ctx, "existing"); err != nil {
			t.Fatalf("Remove committed key: %v", err)
		}
		if err := writer.Save(ctx); err != nil {
			t.Fatalf("Save committed delete: %v", err)
		}
		saveCallsAfterDelete, _ := stub.counts()
		if _, ok := stub.remote["existing"]; ok {
			t.Fatal("committed delete must remove remote key")
		}
		if err := writer.Save(ctx); err != nil {
			t.Fatalf("Save after committed delete: %v", err)
		}
		if saveCallsAfterReplay, _ := stub.counts(); saveCallsAfterReplay != saveCallsAfterDelete {
			t.Fatalf("committed delete replayed on next Save: calls %d -> %d", saveCallsAfterDelete, saveCallsAfterReplay)
		}
	})

	t.Run("state_manager_fail_closed_matrix", func(t *testing.T) {
		ctx := context.Background()
		callAll := func(mgr actor.StateManagerContext) []struct {
			name string
			err  error
		} {
			var reply any
			return []struct {
				name string
				err  error
			}{
				{"Add", mgr.Add(ctx, "k", "v")},
				{"Get", mgr.Get(ctx, "k", &reply)},
				{"Set", mgr.Set(ctx, "k", "v")},
				{"SetWithTTL", mgr.SetWithTTL(ctx, "k", "v", time.Second)},
				{"Remove", mgr.Remove(ctx, "k")},
				{"Contains", func() error { _, err := mgr.Contains(ctx, "k"); return err }()},
				{"Save", mgr.Save(ctx)},
			}
		}
		assertAllFail := func(t *testing.T, mgr actor.StateManagerContext) {
			t.Helper()
			for _, call := range callAll(mgr) {
				if call.err == nil {
					t.Errorf("%s must fail closed", call.name)
				}
			}
			mgr.Flush(ctx)
		}

		t.Run("nil_client", func(t *testing.T) {
			assertAllFail(t, host.NewActorStateManager(nil, "EryaActor", "actor-1"))
		})
		t.Run("empty_actor_type", func(t *testing.T) {
			assertAllFail(t, host.NewActorStateManager(&stubDaprClient{}, "", "actor-1"))
		})
		t.Run("empty_actor_id", func(t *testing.T) {
			assertAllFail(t, host.NewActorStateManager(&stubDaprClient{}, "EryaActor", "  "))
		})

		emptyKeyCalls := []struct {
			name string
			call func(actor.StateManagerContext) error
		}{
			{"Add", func(m actor.StateManagerContext) error { return m.Add(ctx, "", "v") }},
			{"Get", func(m actor.StateManagerContext) error { var r any; return m.Get(ctx, "", &r) }},
			{"Set", func(m actor.StateManagerContext) error { return m.Set(ctx, "", "v") }},
			{"SetWithTTL", func(m actor.StateManagerContext) error { return m.SetWithTTL(ctx, "", "v", time.Second) }},
			{"Remove", func(m actor.StateManagerContext) error { return m.Remove(ctx, "") }},
			{"Contains", func(m actor.StateManagerContext) error { _, err := m.Contains(ctx, ""); return err }},
		}
		for _, tc := range emptyKeyCalls {
			t.Run("empty_key_"+tc.name, func(t *testing.T) {
				stub := &stubDaprClient{remote: map[string][]byte{}}
				mgr := host.NewActorStateManager(stub, "EryaActor", "actor-1")
				if err := tc.call(mgr); err == nil {
					t.Fatalf("%s with empty key must fail closed", tc.name)
				}
				if saveCalls, getCalls := stub.counts(); saveCalls != 0 || getCalls != 0 {
					t.Fatalf("empty key must not hit remote: save=%d get=%d", saveCalls, getCalls)
				}
			})
		}
	})

	t.Run("state_manager_operations_ordering_and_remote_errors", func(t *testing.T) {
		ctx := context.Background()
		stub := &stubDaprClient{remote: map[string][]byte{"existing": []byte(`"remote"`)}}
		mgr := host.NewActorStateManager(stub, "EryaActor", "actor-1")

		var existing string
		if err := mgr.Get(ctx, "existing", &existing); err != nil || existing != "remote" {
			t.Fatalf("remote Get = (%q, %v), want remote", existing, err)
		}
		if ok, err := mgr.Contains(ctx, "existing"); err != nil || !ok {
			t.Fatalf("remote Contains = (%v, %v), want true", ok, err)
		}
		if err := mgr.Add(ctx, "existing", "dup"); err == nil {
			t.Fatal("Add on existing remote key must fail")
		}
		if err := mgr.Add(ctx, "fresh", "new"); err != nil {
			t.Fatalf("Add fresh: %v", err)
		}
		if err := mgr.Add(ctx, "fresh", "dup"); err == nil {
			t.Fatal("Add on staged key must fail")
		}
		if saveCalls, _ := stub.counts(); saveCalls != 0 {
			t.Fatalf("failed Add must not trigger remote save, calls=%d", saveCalls)
		}
		if err := mgr.Save(ctx); err != nil {
			t.Fatalf("Save fresh: %v", err)
		}
		mgr.Flush(ctx)

		var fresh string
		if err := mgr.Get(ctx, "fresh", &fresh); err != nil || fresh != "new" {
			t.Fatalf("saved fresh Get = (%q, %v), want new", fresh, err)
		}
		if err := mgr.Get(ctx, "missing", &fresh); err == nil {
			t.Fatal("Get missing key must fail")
		}
		var nilReply any
		if err := mgr.Get(ctx, "existing", nilReply); err == nil {
			t.Fatal("Get into nil reply must fail")
		}

		if err := mgr.SetWithTTL(ctx, "badttl", "v", -time.Second); err == nil {
			t.Fatal("negative TTL must fail")
		}
		if ok, err := mgr.Contains(ctx, "badttl"); err != nil || ok {
			t.Fatalf("negative TTL key must not be staged, Contains=(%v, %v)", ok, err)
		}
		if err := mgr.Set(ctx, "bad-marshal", func() {}); err == nil {
			t.Fatal("Set with unmarshalable value must fail")
		}
		if err := mgr.Set(ctx, "wrong-type", "not-a-number"); err != nil {
			t.Fatalf("Set wrong-type: %v", err)
		}
		var intReply int
		if err := mgr.Get(ctx, "wrong-type", &intReply); err == nil {
			t.Fatal("Get into incompatible reply type must fail")
		}
		if err := mgr.Remove(ctx, "wrong-type"); err != nil {
			t.Fatalf("Remove wrong-type: %v", err)
		}

		if err := mgr.SetWithTTL(ctx, "zero-ttl", "z", 0); err != nil {
			t.Fatalf("zero TTL: %v", err)
		}
		if err := mgr.SetWithTTL(ctx, "subsec-ttl", "s", 1500*time.Millisecond); err != nil {
			t.Fatalf("sub-second TTL: %v", err)
		}
		if err := mgr.Remove(ctx, "existing"); err != nil {
			t.Fatalf("Remove existing: %v", err)
		}
		if err := mgr.Set(ctx, "late", "l"); err != nil {
			t.Fatalf("Set late: %v", err)
		}
		if ok, err := mgr.Contains(ctx, "existing"); err != nil || ok {
			t.Fatalf("staged delete must hide existing key, Contains=(%v, %v)", ok, err)
		}
		if err := mgr.Get(ctx, "existing", &existing); err == nil {
			t.Fatal("Get on staged delete must fail closed")
		}
		if err := mgr.Save(ctx); err != nil {
			t.Fatalf("Save mixed operations: %v", err)
		}
		ops := stub.snapshotOps()
		wantKeys := []string{"existing", "late", "subsec-ttl", "wrong-type", "zero-ttl"}
		if len(ops) != len(wantKeys) {
			t.Fatalf("ops len = %d, want %d", len(ops), len(wantKeys))
		}
		for i, wantKey := range wantKeys {
			if ops[i].Key != wantKey {
				t.Fatalf("ops[%d].Key = %q, want %q (ops must be sorted)", i, ops[i].Key, wantKey)
			}
		}
		// bad-marshal must not be staged, so the first sorted op is the delete.
		if ops[0].Key != "existing" || ops[0].OperationType != "delete" {
			t.Fatalf("ops[0] = (%q,%s), want (existing,delete)", ops[0].Key, ops[0].OperationType)
		}
		if ops[1].Key != "late" || ops[1].OperationType != "upsert" {
			t.Fatalf("ops[1] = (%q,%s), want (late,upsert)", ops[1].Key, ops[1].OperationType)
		}
		if ops[2].Key != "subsec-ttl" || ops[2].OperationType != "upsert" {
			t.Fatalf("ops[2] = (%q,%s), want (subsec-ttl,upsert)", ops[2].Key, ops[2].OperationType)
		}
		if ops[3].Key != "wrong-type" || ops[3].OperationType != "delete" {
			t.Fatalf("ops[3] = (%q,%s), want (wrong-type,delete)", ops[3].Key, ops[3].OperationType)
		}
		if ops[4].Key != "zero-ttl" || ops[4].OperationType != "upsert" {
			t.Fatalf("ops[4] = (%q,%s), want (zero-ttl,upsert)", ops[4].Key, ops[4].OperationType)
		}
		if ops[1].TTLInSeconds != nil {
			t.Fatalf("late must have no TTL, got %v", *ops[1].TTLInSeconds)
		}
		if ops[2].TTLInSeconds == nil || *ops[2].TTLInSeconds != 2 {
			t.Fatalf("subsec TTL must ceil to 2s, got %v", ops[2].TTLInSeconds)
		}
		if ops[4].TTLInSeconds != nil {
			t.Fatalf("zero TTL must be nil, got %v", *ops[4].TTLInSeconds)
		}
		mgr.Flush(ctx)
		if _, ok := stub.remote["existing"]; ok {
			t.Fatal("delete op must remove existing from remote")
		}

		emptyStub := &stubDaprClient{remote: map[string][]byte{}}
		emptyMgr := host.NewActorStateManager(emptyStub, "EryaActor", "actor-1")
		if err := emptyMgr.Save(ctx); err != nil {
			t.Fatalf("Save with empty staged must be nil, got %v", err)
		}
		if saveCalls, _ := emptyStub.counts(); saveCalls != 0 {
			t.Fatalf("empty Save must not call remote, calls=%d", saveCalls)
		}

		stub.getErr = errors.New("remote unavailable")
		var reply any
		if err := mgr.Get(ctx, "existing", &reply); err == nil {
			t.Fatal("Get must propagate remote error")
		}
		if _, err := mgr.Contains(ctx, "existing"); err == nil {
			t.Fatal("Contains must propagate remote error")
		}
		if err := mgr.Add(ctx, "another", "v"); err == nil {
			t.Fatal("Add must propagate remote error")
		}
	})
}

func TestDaprHost_RelativePathsResolved(t *testing.T) {
	root := t.TempDir()
	originalWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	t.Cleanup(func() {
		if chdirErr := os.Chdir(originalWD); chdirErr != nil {
			t.Errorf("restore working directory: %v", chdirErr)
		}
	})
	if err := os.Chdir(root); err != nil {
		t.Fatalf("Chdir root: %v", err)
	}

	m, err := host.NewManager(host.Options{
		AppID:    "erya-server",
		StateDir: "relative-state",
		DaprdBin: "relative-bin/daprd",
	})
	if err != nil {
		t.Fatalf("NewManager relative paths: %v", err)
	}
	wantStateDir := filepath.Join(root, "relative-state")
	if m.ComponentsDir() != filepath.Join(wantStateDir, "components") {
		t.Fatalf("ComponentsDir = %q, want %q", m.ComponentsDir(), filepath.Join(wantStateDir, "components"))
	}
	cfg := readTestFile(t, filepath.Join(wantStateDir, "config.yaml"))
	assertContainsAll(t, "config.yaml", cfg, filepath.ToSlash(wantStateDir)+"/dapr-nameresolution.db")
	stateYAML := readTestFile(t, filepath.Join(m.ComponentsDir(), "statestore.yaml"))
	assertContainsAll(t, "statestore.yaml", stateYAML, filepath.ToSlash(wantStateDir)+"/erya-state.db")

	if _, err := m.Start(context.Background()); err == nil {
		t.Fatal("Start with missing relative DaprdBin override must fail")
	} else if !strings.Contains(err.Error(), filepath.Join(root, "relative-bin", "daprd")) {
		t.Fatalf("missing override error must reference resolved absolute path, got %v", err)
	}
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop after failed Start: %v", err)
	}
}
