package daprhost

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type StoreBackend string

const (
	StoreSQLite     StoreBackend = "sqlite"
	StorePostgreSQL StoreBackend = "postgresql"
)

const StateStoreName = "statestore"
const PubSubName = "eryapubsub"

type Options struct {
	AppID                 string
	StateDir              string
	AppPort               int
	Store                 StoreBackend
	PostgresConnectionStr string
	DaprdBin              string
	SchedulerBin          string
	ExternalSchedulerAddr string
	AppAPIToken           string
	DaprAPIToken          string
}

type hostConfig struct {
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
}

func NewManager(opts Options) (*Manager, error) {
	cfg, err := normalizeOptions(opts)
	if err != nil {
		return nil, err
	}
	if err := writeManifests(cfg); err != nil {
		return nil, err
	}
	return &Manager{
		appID:                 cfg.appID,
		stateDir:              cfg.stateDir,
		appPort:               cfg.appPort,
		store:                 cfg.store,
		postgresConnectionStr: cfg.postgresConnectionStr,
		daprdBin:              cfg.daprdBin,
		schedulerBin:          cfg.schedulerBin,
		externalSchedulerAddr: cfg.externalSchedulerAddr,
		appAPIToken:           cfg.appAPIToken,
		daprAPIToken:          cfg.daprAPIToken,
		componentsDir:         filepath.Join(cfg.stateDir, "components"),
		configPath:            filepath.Join(cfg.stateDir, "config.yaml"),
		state:                 stateIdle,
		watchCh:               make(chan error, watchBufferSize),
	}, nil
}

func normalizeOptions(opts Options) (hostConfig, error) {
	appID := strings.TrimSpace(opts.AppID)
	if appID == "" {
		return hostConfig{}, fmt.Errorf("daprhost: AppID is required")
	}
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		return hostConfig{}, fmt.Errorf("daprhost: StateDir is required")
	}
	absStateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return hostConfig{}, fmt.Errorf("daprhost: resolve StateDir %q: %w", stateDir, err)
	}
	stateDir = absStateDir
	daprdBin, err := absoluteOverridePath(opts.DaprdBin)
	if err != nil {
		return hostConfig{}, err
	}
	schedulerBin, err := absoluteOverridePath(opts.SchedulerBin)
	if err != nil {
		return hostConfig{}, err
	}
	store := opts.Store
	if store == "" {
		store = StoreSQLite
	}
	if err := validateStore(store, opts.PostgresConnectionStr); err != nil {
		return hostConfig{}, err
	}
	if opts.AppPort < 0 {
		return hostConfig{}, fmt.Errorf("daprhost: AppPort must be >= 0, got %d", opts.AppPort)
	}
	appToken, daprToken, err := resolveTokens(opts.AppAPIToken, opts.DaprAPIToken)
	if err != nil {
		return hostConfig{}, err
	}
	return hostConfig{
		appID:                 appID,
		stateDir:              stateDir,
		appPort:               opts.AppPort,
		store:                 store,
		postgresConnectionStr: opts.PostgresConnectionStr,
		daprdBin:              daprdBin,
		schedulerBin:          schedulerBin,
		externalSchedulerAddr: strings.TrimSpace(opts.ExternalSchedulerAddr),
		appAPIToken:           appToken,
		daprAPIToken:          daprToken,
	}, nil
}

func absoluteOverridePath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("daprhost: resolve binary override %q: %w", path, err)
	}
	return absPath, nil
}

func validateStore(store StoreBackend, dsn string) error {
	switch store {
	case StoreSQLite:
		return nil
	case StorePostgreSQL:
		if strings.TrimSpace(dsn) == "" {
			return fmt.Errorf("daprhost: PostgresConnectionStr is required when Store is %q", StorePostgreSQL)
		}
		return nil
	default:
		return fmt.Errorf("daprhost: unknown store backend %q", store)
	}
}

func resolveTokens(appToken, daprToken string) (string, string, error) {
	if appToken == "" {
		generated, err := generateAPIToken()
		if err != nil {
			return "", "", err
		}
		appToken = generated
	}
	if daprToken == "" {
		for {
			generated, err := generateAPIToken()
			if err != nil {
				return "", "", err
			}
			if generated != appToken {
				daprToken = generated
				break
			}
		}
	}
	if appToken == daprToken {
		return "", "", fmt.Errorf("daprhost: AppAPIToken and DaprAPIToken must differ")
	}
	return appToken, daprToken, nil
}

func generateAPIToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("daprhost: generate api token: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

func writeManifests(cfg hostConfig) error {
	componentsDir := filepath.Join(cfg.stateDir, "components")
	if err := os.MkdirAll(componentsDir, 0o755); err != nil {
		return fmt.Errorf("daprhost: create components directory: %w", err)
	}
	slashStateDir := filepath.ToSlash(cfg.stateDir)
	files := []struct {
		path    string
		content string
	}{
		{filepath.Join(cfg.stateDir, "config.yaml"), renderConfigYAML(slashStateDir)},
		{filepath.Join(componentsDir, "statestore.yaml"), renderStateStoreYAML(cfg, slashStateDir)},
		{filepath.Join(componentsDir, "pubsub.yaml"), renderPubSubYAML()},
	}
	for _, file := range files {
		if err := writeManifestFile(file.path, file.content); err != nil {
			return fmt.Errorf("daprhost: write %s: %w", file.path, err)
		}
	}
	return nil
}

func writeManifestFile(path, content string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func renderConfigYAML(slashStateDir string) string {
	connectionString := slashStateDir + "/dapr-nameresolution.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	var b strings.Builder
	b.WriteString("apiVersion: dapr.io/v1alpha1\n")
	b.WriteString("kind: Configuration\n")
	b.WriteString("metadata:\n")
	b.WriteString("  name: erya-dapr-config\n")
	b.WriteString("spec:\n")
	b.WriteString("  mtls:\n")
	b.WriteString("    enabled: false\n")
	b.WriteString("  features:\n")
	b.WriteString("  - name: ActorStateTTL\n")
	b.WriteString("    enabled: true\n")
	b.WriteString("  nameResolution:\n")
	b.WriteString("    component: \"sqlite\"\n")
	b.WriteString("    configuration:\n")
	b.WriteString("      connectionString: " + yamlQuote(connectionString) + "\n")
	b.WriteString("      cleanupInterval: \"0s\"\n")
	return b.String()
}

func renderStateStoreYAML(cfg hostConfig, slashStateDir string) string {
	var b strings.Builder
	b.WriteString("apiVersion: dapr.io/v1alpha1\n")
	b.WriteString("kind: Component\n")
	b.WriteString("metadata:\n")
	b.WriteString("  name: " + StateStoreName + "\n")
	b.WriteString("spec:\n")
	if cfg.store == StorePostgreSQL {
		b.WriteString("  type: state.postgresql\n")
		b.WriteString("  version: v2\n")
		b.WriteString("  metadata:\n")
		b.WriteString("  - name: connectionString\n")
		b.WriteString("    value: " + yamlQuote(cfg.postgresConnectionStr) + "\n")
		b.WriteString("  - name: actorStateStore\n")
		b.WriteString("    value: \"true\"\n")
		return b.String()
	}
	b.WriteString("  type: state.sqlite\n")
	b.WriteString("  version: v1\n")
	b.WriteString("  metadata:\n")
	b.WriteString("  - name: connectionString\n")
	b.WriteString("    value: " + yamlQuote(slashStateDir+"/erya-state.db") + "\n")
	b.WriteString("  - name: actorStateStore\n")
	b.WriteString("    value: \"true\"\n")
	b.WriteString("  - name: busyTimeout\n")
	b.WriteString("    value: \"5s\"\n")
	return b.String()
}

func renderPubSubYAML() string {
	var b strings.Builder
	b.WriteString("apiVersion: dapr.io/v1alpha1\n")
	b.WriteString("kind: Component\n")
	b.WriteString("metadata:\n")
	b.WriteString("  name: " + PubSubName + "\n")
	b.WriteString("spec:\n")
	b.WriteString("  type: pubsub.in-memory\n")
	b.WriteString("  version: v1\n")
	return b.String()
}

func yamlQuote(value string) string {
	return strconv.Quote(value)
}
