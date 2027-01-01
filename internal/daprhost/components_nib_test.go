package daprhost_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	host "github.com/lonegunmanb/erya/internal/daprhost"
)

type componentDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Type     string `yaml:"type"`
		Version  string `yaml:"version"`
		Metadata []struct {
			Name  string `yaml:"name"`
			Value string `yaml:"value"`
		} `yaml:"metadata"`
	} `yaml:"spec"`
}

func (d componentDoc) metadataValue(name string) (string, bool) {
	for _, item := range d.Spec.Metadata {
		if item.Name == name {
			return item.Value, true
		}
	}
	return "", false
}

func readComponentManifests(t *testing.T, componentsDir string) map[string]componentDoc {
	t.Helper()
	entries, err := os.ReadDir(componentsDir)
	if err != nil {
		t.Fatalf("read components dir %s: %v", componentsDir, err)
	}
	docs := make(map[string]componentDoc)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(componentsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read component %s: %v", entry.Name(), err)
		}
		var doc componentDoc
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("component %s is not valid YAML: %v\n%s", entry.Name(), err, raw)
		}
		if doc.APIVersion != "dapr.io/v1alpha1" || doc.Kind != "Component" || doc.Metadata.Name == "" {
			t.Fatalf("component %s has invalid header: %+v", entry.Name(), doc)
		}
		docs[entry.Name()] = doc
	}
	return docs
}

func assertSingleActorStateStoreInvariant(t *testing.T, docs map[string]componentDoc) {
	t.Helper()
	var actorStores []string
	for fileName, doc := range docs {
		if value, ok := doc.metadataValue("actorStateStore"); ok && value == "true" {
			actorStores = append(actorStores, fileName+":"+doc.Metadata.Name)
		}
	}
	if len(actorStores) != 1 || actorStores[0] != "statestore.yaml:statestore" {
		t.Fatalf("actorStateStore components = %v, want exactly [statestore.yaml:statestore]", actorStores)
	}
}

func TestComponents_WithEmbeddedNibPreservesSingleActorStateStoreInvariant(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := host.NewManager(host.Options{
		AppID:             "erya-server",
		StateDir:          stateDir,
		EnableEmbeddedNib: true,
	}); err != nil {
		t.Fatalf("NewManager with embedded nib: %v", err)
	}

	componentsDir := filepath.Join(stateDir, "components")
	docs := readComponentManifests(t, componentsDir)
	assertSingleActorStateStoreInvariant(t, docs)
	if host.NibStateStoreName != "sofa-statestore" || host.NibSecretStoreName != "sofa-secrets" || host.NibPubSubName != "sofa-pubsub" {
		t.Fatalf("embedded nib component names = %q/%q/%q, want sofa-statestore/sofa-secrets/sofa-pubsub",
			host.NibStateStoreName, host.NibSecretStoreName, host.NibPubSubName)
	}

	nibStateStore, ok := docs["nib-statestore.yaml"]
	if !ok {
		t.Fatal("nib-statestore.yaml was not generated")
	}
	if nibStateStore.Metadata.Name != "sofa-statestore" {
		t.Fatalf("nib statestore name = %q, want %q", nibStateStore.Metadata.Name, "sofa-statestore")
	}
	if nibStateStore.Spec.Type != "state.sqlite" || nibStateStore.Spec.Version != "v1" {
		t.Fatalf("nib statestore spec = %s/%s, want state.sqlite/v1", nibStateStore.Spec.Type, nibStateStore.Spec.Version)
	}
	if actorStore, ok := nibStateStore.metadataValue("actorStateStore"); ok && actorStore != "false" {
		t.Fatalf("nib statestore actorStateStore = %q, want omitted or \"false\"", actorStore)
	}
	connection, ok := nibStateStore.metadataValue("connectionString")
	if !ok || !strings.HasSuffix(connection, "/nib-kv-state.db") {
		t.Fatalf("nib statestore connectionString = %q, want suffix /nib-kv-state.db", connection)
	}

	nibSecrets, ok := docs["nib-secrets.yaml"]
	if !ok {
		t.Fatal("nib-secrets.yaml was not generated")
	}
	if nibSecrets.Metadata.Name != "sofa-secrets" {
		t.Fatalf("nib secrets name = %q, want %q", nibSecrets.Metadata.Name, "sofa-secrets")
	}
	if nibSecrets.Spec.Type != "secretstores.local.file" {
		t.Fatalf("nib secrets type = %q, want secretstores.local.file", nibSecrets.Spec.Type)
	}
	secretsFile, ok := nibSecrets.metadataValue("secretsFile")
	wantKeyPath := filepath.ToSlash(filepath.Join(stateDir, "keys", "master-key.json"))
	if !ok || secretsFile != wantKeyPath {
		t.Fatalf("nib secretsFile = %q, want %q", secretsFile, wantKeyPath)
	}

	nibPubSub, ok := docs["nib-pubsub.yaml"]
	if !ok {
		t.Fatal("nib-pubsub.yaml was not generated")
	}
	if nibPubSub.Metadata.Name != "sofa-pubsub" {
		t.Fatalf("nib pubsub name = %q, want %q", nibPubSub.Metadata.Name, "sofa-pubsub")
	}
	if nibPubSub.Spec.Type != "pubsub.in-memory" {
		t.Fatalf("nib pubsub type = %q, want pubsub.in-memory", nibPubSub.Spec.Type)
	}

	keyPath := filepath.Join(stateDir, "keys", "master-key.json")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat master key: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("master-key.json mode = %04o, want 0600", info.Mode().Perm())
	}
	rawKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read master key: %v", err)
	}
	var keyDoc map[string]string
	if err := json.Unmarshal(rawKey, &keyDoc); err != nil {
		t.Fatalf("master-key.json is not valid JSON: %v\n%s", err, rawKey)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(keyDoc["masterEncryptionKey"]) {
		t.Fatalf("masterEncryptionKey = %q, want 64 lowercase hex chars", keyDoc["masterEncryptionKey"])
	}

	statestoreBefore := readTestFile(t, filepath.Join(componentsDir, "statestore.yaml"))
	pubsubBefore := readTestFile(t, filepath.Join(componentsDir, "pubsub.yaml"))
	configBefore := readTestFile(t, filepath.Join(stateDir, "config.yaml"))

	// A fresh disabled state dir must not create any nib manifest or key.
	baselineDir := t.TempDir()
	if _, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: baselineDir}); err != nil {
		t.Fatalf("NewManager baseline: %v", err)
	}
	if _, err := os.Stat(filepath.Join(baselineDir, "keys", "master-key.json")); !os.IsNotExist(err) {
		t.Fatalf("master key was created with embedded nib disabled: stat err=%v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(baselineDir, "components", "nib-*.yaml")); len(matches) != 0 {
		t.Fatalf("nib manifests generated with embedded nib disabled: %v", matches)
	}

	residual := filepath.Join(componentsDir, "nib-orphan.yaml")
	if err := os.WriteFile(residual, []byte("stale: true\n"), 0o600); err != nil {
		t.Fatalf("write residual nib manifest: %v", err)
	}
	if _, err := host.NewManager(host.Options{AppID: "erya-server", StateDir: stateDir}); err != nil {
		t.Fatalf("NewManager with embedded nib disabled: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(componentsDir, "nib-*.yaml")); err != nil {
		t.Fatalf("glob residual nib manifests: %v", err)
	} else if len(matches) != 0 {
		t.Fatalf("residual nib manifests were not cleaned: %v", matches)
	}
	if got := readTestFile(t, filepath.Join(componentsDir, "statestore.yaml")); got != statestoreBefore {
		t.Fatalf("statestore.yaml changed after disabling embedded nib\n--- got ---\n%s\n--- want ---\n%s", got, statestoreBefore)
	}
	if got := readTestFile(t, filepath.Join(componentsDir, "pubsub.yaml")); got != pubsubBefore {
		t.Fatalf("pubsub.yaml changed after disabling embedded nib\n--- got ---\n%s\n--- want ---\n%s", got, pubsubBefore)
	}
	if got := readTestFile(t, filepath.Join(stateDir, "config.yaml")); got != configBefore {
		t.Fatalf("config.yaml changed after disabling embedded nib\n--- got ---\n%s\n--- want ---\n%s", got, configBefore)
	}
}

func TestComponents_EmbeddedNib_Adversarial(t *testing.T) {
	// Adversarial probe map (.agents/skills/adversarial-testing):
	// 1. Sibling-method interference: toggling_preserves_key_and_single_actor_store checks that
	//    enabling/disabling nib never rewrites erya's sibling statestore/pubsub/config files.
	// 2. Key/quota collisions: TestComponents_DisabledCleanupHandlesLiteralGlobCharactersInStateDir
	//    isolates the nib-*.yaml namespace inside a literal directory name containing glob
	//    metacharacters ("project [dev]").
	// 3. Weak oracles: tests unmarshal every manifest and compare exact file bytes, not just existence.
	// 4. Fault/rollback pollution: invalid_master_key_fails_closed_without_overwrite proves a failed
	//    enable leaves the existing key byte-identical.
	// 5. In-memory seam bypass: not applicable to pure filesystem manifest generation; the real
	//    daprd sidecar smoke lives in internal/actorhost/dapr_host_nib_integration_test.go.
	t.Run("toggling_preserves_key_and_single_actor_store", func(t *testing.T) {
		stateDir := t.TempDir()
		keyPath := filepath.Join(stateDir, "keys", "master-key.json")
		var firstKey string
		for _, enabled := range []bool{true, false, true} {
			if _, err := host.NewManager(host.Options{
				AppID:             "erya-server",
				StateDir:          stateDir,
				EnableEmbeddedNib: enabled,
			}); err != nil {
				t.Fatalf("NewManager(embedded=%v): %v", enabled, err)
			}
			docs := readComponentManifests(t, filepath.Join(stateDir, "components"))
			assertSingleActorStateStoreInvariant(t, docs)
			if enabled {
				if _, ok := docs["nib-statestore.yaml"]; !ok {
					t.Fatalf("embedded=%v missing nib-statestore.yaml", enabled)
				}
				raw, err := os.ReadFile(keyPath)
				if err != nil {
					t.Fatalf("read master key with embedded=%v: %v", enabled, err)
				}
				if firstKey == "" {
					firstKey = string(raw)
				} else if string(raw) != firstKey {
					t.Fatalf("master key rotated across toggles:\n%s\n!=\n%s", firstKey, raw)
				}
			} else if matches, _ := filepath.Glob(filepath.Join(stateDir, "components", "nib-*.yaml")); len(matches) != 0 {
				t.Fatalf("embedded=false left nib manifests: %v", matches)
			}
		}
	})

	t.Run("invalid_master_key_fails_closed_without_overwrite", func(t *testing.T) {
		stateDir := t.TempDir()
		keysDir := filepath.Join(stateDir, "keys")
		if err := os.MkdirAll(keysDir, 0o700); err != nil {
			t.Fatalf("mkdir keys: %v", err)
		}
		keyPath := filepath.Join(keysDir, "master-key.json")
		invalid := []byte(`{"masterEncryptionKey":"not-a-valid-key"}`)
		if err := os.WriteFile(keyPath, invalid, 0o600); err != nil {
			t.Fatalf("write invalid master key: %v", err)
		}
		if _, err := host.NewManager(host.Options{
			AppID:             "erya-server",
			StateDir:          stateDir,
			EnableEmbeddedNib: true,
		}); err == nil {
			t.Fatal("NewManager with invalid embedded nib master key must fail closed")
		}
		raw, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatalf("read invalid master key after failure: %v", err)
		}
		if string(raw) != string(invalid) {
			t.Fatalf("invalid master key was overwritten: %q", raw)
		}
	})
}

// QC-006 regression: disabling embedded nib must remove nib manifests even when
// the literal StateDir contains glob metacharacters such as "project [dev]".
func TestComponents_DisabledCleanupHandlesLiteralGlobCharactersInStateDir(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "project [dev]")
	if err := os.MkdirAll(stateDir, 0o750); err != nil {
		t.Fatalf("mkdir literal [dev] state dir: %v", err)
	}
	if _, err := host.NewManager(host.Options{
		AppID:             "erya-server",
		StateDir:          stateDir,
		EnableEmbeddedNib: true,
	}); err != nil {
		t.Fatalf("NewManager with embedded nib in literal [dev] dir: %v", err)
	}
	componentsDir := filepath.Join(stateDir, "components")
	statestoreBefore := readTestFile(t, filepath.Join(componentsDir, "statestore.yaml"))
	pubsubBefore := readTestFile(t, filepath.Join(componentsDir, "pubsub.yaml"))
	if err := os.WriteFile(filepath.Join(componentsDir, "nib-orphan.yaml"), []byte("stale: true\n"), 0o600); err != nil {
		t.Fatalf("write residual nib-orphan.yaml: %v", err)
	}

	if _, err := host.NewManager(host.Options{
		AppID:    "erya-server",
		StateDir: stateDir,
	}); err != nil {
		t.Fatalf("NewManager disabling embedded nib in literal [dev] dir: %v", err)
	}
	entries, err := os.ReadDir(componentsDir)
	if err != nil {
		t.Fatalf("read components dir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "nib-") && strings.HasSuffix(name, ".yaml") {
			t.Fatalf("nib manifest %q survived disabled cleanup in literal [dev] state dir", name)
		}
	}
	if got := readTestFile(t, filepath.Join(componentsDir, "statestore.yaml")); got != statestoreBefore {
		t.Fatalf("statestore.yaml changed after disabled cleanup\n--- got ---\n%s\n--- want ---\n%s", got, statestoreBefore)
	}
	if got := readTestFile(t, filepath.Join(componentsDir, "pubsub.yaml")); got != pubsubBefore {
		t.Fatalf("pubsub.yaml changed after disabled cleanup\n--- got ---\n%s\n--- want ---\n%s", got, pubsubBefore)
	}
}

func TestComponents_EmbeddedNibPostgreSQL_TablePrefixAndSingleActorStore(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	dsn := "postgres://erya:p\"a\\s\ns@127.0.0.1:5432/erya?sslmode=disable"
	if _, err := host.NewManager(host.Options{
		AppID:                 "erya-server",
		StateDir:              stateDir,
		Store:                 host.StorePostgreSQL,
		PostgresConnectionStr: dsn,
		EnableEmbeddedNib:     true,
	}); err != nil {
		t.Fatalf("NewManager postgres + embedded nib: %v", err)
	}

	componentsDir := filepath.Join(stateDir, "components")
	docs := readComponentManifests(t, componentsDir)
	assertSingleActorStateStoreInvariant(t, docs)

	statestore, ok := docs["statestore.yaml"]
	if !ok {
		t.Fatal("statestore.yaml was not generated")
	}
	if statestore.Spec.Type != "state.postgresql" || statestore.Spec.Version != "v2" {
		t.Fatalf("statestore spec = %s/%s, want state.postgresql/v2", statestore.Spec.Type, statestore.Spec.Version)
	}
	if value, ok := statestore.metadataValue("actorStateStore"); !ok || value != "true" {
		t.Fatalf("statestore actorStateStore = %q/%v, want \"true\"", value, ok)
	}

	nib, ok := docs["nib-statestore.yaml"]
	if !ok {
		t.Fatal("nib-statestore.yaml was not generated")
	}
	if nib.Metadata.Name != "sofa-statestore" {
		t.Fatalf("nib statestore name = %q, want sofa-statestore", nib.Metadata.Name)
	}
	if nib.Spec.Type != "state.postgresql" || nib.Spec.Version != "v2" {
		t.Fatalf("nib statestore spec = %s/%s, want state.postgresql/v2", nib.Spec.Type, nib.Spec.Version)
	}
	if value, ok := nib.metadataValue("actorStateStore"); !ok || value != "false" {
		t.Fatalf("nib statestore actorStateStore = %q/%v, want \"false\"", value, ok)
	}
	if value, ok := nib.metadataValue("tablePrefix"); !ok || value != "nib_" {
		t.Fatalf("nib statestore tablePrefix = %q/%v, want nib_", value, ok)
	}
	if value, ok := nib.metadataValue("metadataTableName"); !ok || value != "nib_metadata" {
		t.Fatalf("nib statestore metadataTableName = %q/%v, want nib_metadata", value, ok)
	}
	connection, ok := nib.metadataValue("connectionString")
	if !ok || connection != dsn {
		t.Fatalf("nib statestore connectionString = %q/%v, want original DSN", connection, ok)
	}

	raw, err := os.ReadFile(filepath.Join(componentsDir, "nib-statestore.yaml"))
	if err != nil {
		t.Fatalf("read nib-statestore.yaml: %v", err)
	}
	rawText := string(raw)
	for _, forbiddenKey := range []string{"tableName", "busyTimeout"} {
		if value, ok := nib.metadataValue(forbiddenKey); ok {
			t.Fatalf("nib statestore must not define metadata %q (got %q):\n%s", forbiddenKey, value, rawText)
		}
	}
	for _, forbidden := range []string{"state.sqlite", "nib-kv-state.db"} {
		if strings.Contains(rawText, forbidden) {
			t.Fatalf("nib-statestore.yaml must not contain %q:\n%s", forbidden, rawText)
		}
	}
	if strings.Contains(rawText, dsn) {
		t.Fatalf("raw DSN must be YAML-escaped:\n%s", rawText)
	}
	assertContainsAll(t, "nib-statestore.yaml", rawText, `\"`, `\\`, `\n`)
}
