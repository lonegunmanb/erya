package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/daprhost"
	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/pgtest"
	"github.com/lonegunmanb/erya/internal/search"
)

type stage10ComponentManifest struct {
	name     string
	typ      string
	version  string
	metadata map[string]string
}

func parseStage10ComponentManifest(t *testing.T, path string) stage10ComponentManifest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read component manifest %s: %v", path, err)
	}
	doc := stage10ComponentManifest{metadata: map[string]string{}}
	pendingMetadataName := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "  type: "):
			doc.typ = strings.TrimSpace(strings.TrimPrefix(line, "  type: "))
		case strings.HasPrefix(line, "  version: "):
			doc.version = strings.TrimSpace(strings.TrimPrefix(line, "  version: "))
		case strings.HasPrefix(line, "  name: "):
			doc.name = strings.TrimSpace(strings.TrimPrefix(line, "  name: "))
		case strings.HasPrefix(trimmed, "- name: "):
			pendingMetadataName = strings.TrimSpace(strings.TrimPrefix(trimmed, "- name: "))
		case strings.HasPrefix(trimmed, "value: ") && pendingMetadataName != "":
			value := strings.TrimSpace(strings.TrimPrefix(trimmed, "value: "))
			if unquoted, unquoteErr := strconv.Unquote(value); unquoteErr == nil {
				value = unquoted
			}
			doc.metadata[pendingMetadataName] = value
			pendingMetadataName = ""
		}
	}
	return doc
}

func stage10WriteManifests(t *testing.T, dsn string) (map[string]stage10ComponentManifest, string) {
	t.Helper()
	stateDir := t.TempDir()
	if _, err := daprhost.NewManager(daprhost.Options{
		AppID:                 "erya-server",
		StateDir:              stateDir,
		Store:                 daprhost.StorePostgreSQL,
		PostgresConnectionStr: dsn,
		EnableEmbeddedNib:     true,
	}); err != nil {
		t.Fatalf("daprhost.NewManager: %v", err)
	}
	componentsDir := filepath.Join(stateDir, "components")
	entries, err := os.ReadDir(componentsDir)
	if err != nil {
		t.Fatalf("read components dir %s: %v", componentsDir, err)
	}
	docs := make(map[string]stage10ComponentManifest, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		docs[entry.Name()] = parseStage10ComponentManifest(t, filepath.Join(componentsDir, entry.Name()))
	}
	return docs, componentsDir
}

func TestStage10CE35_PostgresConfigAndRedactionGuard(t *testing.T) {
	const (
		dsnSecret   = "TopSecret/with+chars"
		dsnEncoded  = "TopSecret%2Fwith%2Bchars"
		dsnTemplate = "postgres://erya_user:" + dsnEncoded + "@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1"
	)

	t.Run("dapr_manifests_single_actor_state_store_and_nib_isolation", func(t *testing.T) {
		docs, componentsDir := stage10WriteManifests(t, dsnTemplate)
		actorTrue := make([]string, 0, 1)
		for name, doc := range docs {
			if doc.metadata["actorStateStore"] == "true" {
				actorTrue = append(actorTrue, name)
			}
			if doc.typ == "state.sqlite" || strings.Contains(doc.metadata["connectionString"], "state.sqlite") {
				t.Fatalf("component %s still renders SQLite: %+v", name, doc)
			}
		}
		if len(actorTrue) != 1 || actorTrue[0] != "statestore.yaml" {
			t.Fatalf("actorStateStore=true components = %v, want only statestore.yaml", actorTrue)
		}

		stateStore, ok := docs["statestore.yaml"]
		if !ok {
			t.Fatal("statestore.yaml manifest missing")
		}
		if stateStore.typ != "state.postgresql" || stateStore.version != "v2" {
			t.Fatalf("statestore manifest type/version = %q/%q, want state.postgresql/v2", stateStore.typ, stateStore.version)
		}
		if stateStore.metadata["actorStateStore"] != "true" {
			t.Fatalf("statestore actorStateStore = %q, want true", stateStore.metadata["actorStateStore"])
		}

		nibStore, ok := docs["nib-statestore.yaml"]
		if !ok {
			t.Fatal("nib-statestore.yaml manifest missing")
		}
		if nibStore.typ != "state.postgresql" || nibStore.version != "v2" {
			t.Fatalf("nib-statestore type/version = %q/%q, want state.postgresql/v2", nibStore.typ, nibStore.version)
		}
		for key, want := range map[string]string{
			"actorStateStore":   "false",
			"tablePrefix":       "nib_",
			"metadataTableName": "nib_metadata",
		} {
			if got := nibStore.metadata[key]; got != want {
				t.Fatalf("nib-statestore metadata %s = %q, want %q", key, got, want)
			}
		}
		rawBytes, err := os.ReadFile(filepath.Join(componentsDir, "nib-statestore.yaml"))
		if err != nil {
			t.Fatalf("read nib-statestore.yaml: %v", err)
		}
		nibText := string(rawBytes)
		for _, forbidden := range []string{"- name: tableName", "busyTimeout", "state.sqlite"} {
			if strings.Contains(nibText, forbidden) {
				t.Fatalf("nib-statestore.yaml still contains %q:\n%s", forbidden, nibText)
			}
		}
	})

	t.Run("conflicting_startup_flags_fail_closed", func(t *testing.T) {
		stage10ClearServerEnv(t)
		cases := []struct {
			name string
			args []string
		}{
			{name: "in_memory_postgres", args: []string{"--in-memory", "--store", "postgresql"}},
			{name: "in_memory_auto_migrate_false", args: []string{"--in-memory", "--auto-migrate=false"}},
			{name: "postgres_search_db", args: []string{"--store", "postgresql", "--postgres-dsn", dsnTemplate, "--search-db", filepath.Join(t.TempDir(), "search.sqlite")}},
			{name: "postgres_missing_dsn", args: []string{"--store", "postgresql"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				args := append([]string{"server"}, tc.args...)
				args = append(args, "--state-dir", t.TempDir(), "--listen", "127.0.0.1:0", "--disable-nib")
				var stdout, stderr bytes.Buffer
				err := cli.ExecuteContext(ctx, args, nil, &stdout, &stderr)
				if err == nil {
					t.Fatal("expected conflicting flags to fail closed, got nil error")
				}
				if code := cli.ExitCode(err); code != cli.ExitUsage {
					t.Fatalf("exit code = %d, want ExitUsage(%d); err=%v stderr=%s", code, cli.ExitUsage, err, stderr.String())
				}
				if strings.Contains(err.Error(), dsnSecret) || strings.Contains(err.Error(), dsnEncoded) {
					t.Fatalf("error leaked DSN secret: %v", err)
				}
			})
		}
	})

	t.Run("unreachable_dsn_errors_and_stderr_are_redacted", func(t *testing.T) {
		stage10ClearServerEnv(t)
		cases := []struct {
			name    string
			dsn     string
			secrets []string
		}{
			{
				name:    "postgres_url_special_chars",
				dsn:     "postgres://erya_user:S3cr%40t%2Fpass%2B9@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1",
				secrets: []string{"S3cr@t/pass+9", "S3cr%40t%2Fpass%2B9"},
			},
			{
				name:    "postgresql_url_encoded_quote",
				dsn:     "postgresql://erya_user:pa%27ss%2Fword@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1",
				secrets: []string{"pa'ss/word", "pa%27ss%2Fword"},
			},
			{
				name:    "invalid_authority_section",
				dsn:     "postgres://erya_user:Bad%40uthor%2Fity@bad host:5432/erya",
				secrets: []string{"Bad@uthor/ity", "Bad%40uthor%2Fity"},
			},
			{
				name:    "libpq_single_quoted_password",
				dsn:     `host=127.0.0.1 port=1 user=erya dbname=erya connect_timeout=1 password='S3cr\'et / pass'`,
				secrets: []string{`S3cr\'et / pass`, "S3cr'et / pass"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				redacted := pgutil.RedactDSN(tc.dsn)
				sanitized := pgutil.SanitizeError(errors.New("failed to connect: "+tc.dsn), tc.dsn)
				if sanitized == nil {
					t.Fatal("pgutil.SanitizeError returned nil")
				}
				for _, secret := range tc.secrets {
					if strings.Contains(redacted, secret) {
						t.Fatalf("RedactDSN leaked %q: %q", secret, redacted)
					}
					if strings.Contains(sanitized.Error(), secret) {
						t.Fatalf("SanitizeError leaked %q: %q", secret, sanitized.Error())
					}
				}

				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				var stdout, stderr bytes.Buffer
				err := cli.ExecuteContext(ctx, []string{
					"server",
					"--store", "postgresql",
					"--postgres-dsn", tc.dsn,
					"--state-dir", t.TempDir(),
					"--listen", "127.0.0.1:0",
					"--disable-nib",
				}, nil, &stdout, &stderr)
				if err == nil {
					t.Fatal("expected unreachable PostgreSQL DSN to fail")
				}
				if code := cli.ExitCode(err); code == cli.ExitOK {
					t.Fatalf("exit code = %d, want failure", code)
				}
				output := err.Error() + "\n" + stderr.String() + "\n" + stdout.String()
				for _, secret := range tc.secrets {
					if strings.Contains(output, secret) {
						t.Fatalf("CLI output leaked %q: %q", secret, output)
					}
				}
			})
		}
	})
}

func stage10ClearServerEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"ERYA_STORE",
		"ERYA_POSTGRES_DSN",
		"ERYA_IN_MEMORY",
		"ERYA_AUTO_MIGRATE",
		"ERYA_SEARCH_DB",
		"ERYA_STATE_DIR",
		"ERYA_LISTEN",
		"ERYA_DISABLE_NIB",
	} {
		t.Setenv(key, "")
	}
}

func TestStage10PGUtilLexicalAndErrorClassificationMatrix(t *testing.T) {
	t.Run("rebind_lexical_boundaries", func(t *testing.T) {
		cases := []struct {
			name       string
			query      string
			wantPG     string
			wantSQLite string
		}{
			{
				name:       "positional_placeholders",
				query:      "SELECT * FROM t WHERE a = ? AND b = ?",
				wantPG:     "SELECT * FROM t WHERE a = $1 AND b = $2",
				wantSQLite: "SELECT * FROM t WHERE a = ? AND b = ?",
			},
			{
				name:       "single_quoted_literals_and_escaped_quotes",
				query:      "SELECT '?' AS q, 'it''s ?' AS q2 FROM t WHERE a = ? AND b = '?'",
				wantPG:     "SELECT '?' AS q, 'it''s ?' AS q2 FROM t WHERE a = $1 AND b = '?'",
				wantSQLite: "SELECT '?' AS q, 'it''s ?' AS q2 FROM t WHERE a = ? AND b = '?'",
			},
			{
				name:       "escape_strings",
				query:      `SELECT E'it\'s ?', e'no ?', E'a''b ?' WHERE x = ? AND y = ?`,
				wantPG:     `SELECT E'it\'s ?', e'no ?', E'a''b ?' WHERE x = $1 AND y = $2`,
				wantSQLite: `SELECT E'it\'s ?', e'no ?', E'a''b ?' WHERE x = ? AND y = ?`,
			},
			{
				name:       "dollar_quoted_literals",
				query:      "SELECT $$?$$, $tag$?$tag$, col$tag FROM t WHERE a = ? AND b = $tag$_other$tag$ AND c = ?",
				wantPG:     "SELECT $$?$$, $tag$?$tag$, col$tag FROM t WHERE a = $1 AND b = $tag$_other$tag$ AND c = $2",
				wantSQLite: "SELECT $$?$$, $tag$?$tag$, col$tag FROM t WHERE a = ? AND b = $tag$_other$tag$ AND c = ?",
			},
			{
				name:       "unterminated_dollar_quote_consumes_rest",
				query:      "SELECT $$ ? not_a_placeholder",
				wantPG:     "SELECT $$ ? not_a_placeholder",
				wantSQLite: "SELECT $$ ? not_a_placeholder",
			},
			{
				name:       "double_quoted_identifiers",
				query:      `SELECT "col?", "a""?b" FROM t WHERE x = ?`,
				wantPG:     `SELECT "col?", "a""?b" FROM t WHERE x = $1`,
				wantSQLite: `SELECT "col?", "a""?b" FROM t WHERE x = ?`,
			},
			{
				name:       "line_comments_lf_and_crlf",
				query:      "SELECT 1 -- keep ? here\nFROM t WHERE a = ? -- tail ?\r\nAND b = ?",
				wantPG:     "SELECT 1 -- keep ? here\nFROM t WHERE a = $1 -- tail ?\r\nAND b = $2",
				wantSQLite: "SELECT 1 -- keep ? here\nFROM t WHERE a = ? -- tail ?\r\nAND b = ?",
			},
			{
				name:       "nested_block_comments",
				query:      "SELECT /* outer ? /* inner ? */ still ? */ ?",
				wantPG:     "SELECT /* outer ? /* inner ? */ still ? */ $1",
				wantSQLite: "SELECT /* outer ? /* inner ? */ still ? */ ?",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := pgutil.Rebind(pgutil.DialectPostgres, tc.query); got != tc.wantPG {
					t.Fatalf("Rebind(postgres) = %q, want %q", got, tc.wantPG)
				}
				if got := pgutil.Rebind(pgutil.DialectSQLite, tc.query); got != tc.wantSQLite {
					t.Fatalf("Rebind(sqlite) = %q, want %q", got, tc.wantSQLite)
				}
			})
		}
	})

	t.Run("sqlstate_classification", func(t *testing.T) {
		cases := []struct {
			code   string
			unique bool
			fk     bool
			retry  bool
		}{
			{code: "23505", unique: true},
			{code: "23503", fk: true},
			{code: "40001", retry: true},
			{code: "40P01", retry: true},
			{code: "23502"},
			{code: "42601"},
		}
		for _, tc := range cases {
			t.Run(tc.code, func(t *testing.T) {
				pgErr := &pgconn.PgError{Code: tc.code}
				wrapped := fmt.Errorf("statement failed: %w", pgErr)
				for _, err := range []error{pgErr, wrapped} {
					if got := pgutil.IsUniqueViolation(err); got != tc.unique {
						t.Fatalf("IsUniqueViolation(%v) = %v, want %v", err, got, tc.unique)
					}
					if got := pgutil.IsForeignKeyViolation(err); got != tc.fk {
						t.Fatalf("IsForeignKeyViolation(%v) = %v, want %v", err, got, tc.fk)
					}
					if got := pgutil.IsRetryable(err); got != tc.retry {
						t.Fatalf("IsRetryable(%v) = %v, want %v", err, got, tc.retry)
					}
				}
			})
		}
		for _, err := range []error{
			nil,
			errors.New("SQLSTATE 23505 in plain text"),
			errors.New("connection refused"),
		} {
			if pgutil.IsUniqueViolation(err) || pgutil.IsForeignKeyViolation(err) || pgutil.IsRetryable(err) {
				t.Fatalf("non-PgError %v was misclassified", err)
			}
		}
	})
}

func TestStage10Postgres_Adversarial(t *testing.T) {
	// Probe 1: mixed special-character DSNs (invalid URL authority + libpq
	// single-quoted escapes) never leak decoded or encoded credentials.
	// Probe 2: Rebind handles every lexical boundary without rewriting literals.
	// Probe 3: repeated Close on nil/zero search.PostgresBackend is idempotent.
	// Probe 4: pgtest.OpenTestSchemaDB skips cleanly when ERYA_TEST_POSTGRES_DSN is unset.
	// Probe 5: compound error messages containing multiple credential
	// representations are fully redacted.

	t.Run("probe1_mixed_dsn_redaction", func(t *testing.T) {
		dsns := []struct {
			name    string
			dsn     string
			secrets []string
		}{
			{
				name:    "invalid_authority_and_percent_password",
				dsn:     "postgres://user:M1x%40ed%2FSecret@bad authority:5432/db?password=Other%2FSecret",
				secrets: []string{"M1x@ed/Secret", "M1x%40ed%2FSecret", "Other/Secret", "Other%2FSecret"},
			},
			{
				name:    "libpq_quoted_escape_and_backslash",
				dsn:     `host=127.0.0.1 user=u dbname=d password='Li\'b pq\\Secret'`,
				secrets: []string{`Li\'b pq\\Secret`, `Li'b pq\Secret`},
			},
			{
				name:    "postgresql_scheme_encoded_slash_plus",
				dsn:     "postgresql://u:Pa%2Fss%2BWord@127.0.0.1:1/db",
				secrets: []string{"Pa/ss+Word", "Pa%2Fss%2BWord"},
			},
		}
		for _, tc := range dsns {
			t.Run(tc.name, func(t *testing.T) {
				redacted := pgutil.RedactDSN(tc.dsn)
				sanitized := pgutil.SanitizeError(errors.New("dial failed for "+tc.dsn), tc.dsn)
				for _, secret := range tc.secrets {
					if strings.Contains(redacted, secret) {
						t.Fatalf("RedactDSN leaked %q in %q", secret, redacted)
					}
					if sanitized == nil || strings.Contains(sanitized.Error(), secret) {
						t.Fatalf("SanitizeError leaked %q in %v", secret, sanitized)
					}
				}
			})
		}
	})

	t.Run("probe2_rebind_omnibus_lexical_boundaries", func(t *testing.T) {
		query := "SELECT '?' AS s, E'\\' ?', e'?', $$?$$, $tag$?$tag$, \"col?\", /* ? /* ? */ ? */ 1 -- ?\nFROM t WHERE a = ? AND b = ?"
		want := "SELECT '?' AS s, E'\\' ?', e'?', $$?$$, $tag$?$tag$, \"col?\", /* ? /* ? */ ? */ 1 -- ?\nFROM t WHERE a = $1 AND b = $2"
		if got := pgutil.Rebind(pgutil.DialectPostgres, query); got != want {
			t.Fatalf("omnibus Rebind = %q, want %q", got, want)
		}
		if got := pgutil.Rebind(pgutil.DialectSQLite, query); got != query {
			t.Fatalf("SQLite Rebind mutated query: %q", got)
		}
	})

	t.Run("probe3_repeated_close_is_idempotent", func(t *testing.T) {
		var nilBackend *search.PostgresBackend
		if err := nilBackend.Close(); err != nil {
			t.Fatalf("nil PostgresBackend.Close: %v", err)
		}
		zero := &search.PostgresBackend{}
		if err := zero.Close(); err != nil {
			t.Fatalf("first zero PostgresBackend.Close: %v", err)
		}
		if err := zero.Close(); err != nil {
			t.Fatalf("second zero PostgresBackend.Close: %v", err)
		}
	})

	t.Run("probe4_pgtest_skips_when_dsn_unset", func(t *testing.T) {
		t.Setenv("ERYA_TEST_POSTGRES_DSN", "")
		ok := t.Run("unset_dsn", func(t *testing.T) {
			db, dsn := pgtest.OpenTestSchemaDB(t)
			t.Fatalf("OpenTestSchemaDB returned without skipping: db=%v dsn=%q", db, dsn)
		})
		if !ok {
			t.Fatal("pgtest.OpenTestSchemaDB failed instead of safely skipping")
		}
	})

	t.Run("probe5_compound_error_message_redaction", func(t *testing.T) {
		const dsn = "postgres://agent:Compound%2FSecret%27@127.0.0.1:1/erya"
		compound := errors.New("connect " + dsn + ": password=Compound/Secret' encoded=Compound%2FSecret%27")
		sanitized := pgutil.SanitizeError(compound, dsn)
		if sanitized == nil {
			t.Fatal("SanitizeError returned nil")
		}
		for _, secret := range []string{"Compound/Secret'", "Compound%2FSecret%27", dsn} {
			if strings.Contains(sanitized.Error(), secret) {
				t.Fatalf("compound sanitize leaked %q: %q", secret, sanitized.Error())
			}
		}
	})
}
