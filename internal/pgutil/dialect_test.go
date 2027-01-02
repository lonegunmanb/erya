package pgutil

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "modernc.org/sqlite"
)

func TestRebind_PreservesQuotesDollarQuotesEscapeStringsAndNestedComments(t *testing.T) {
	t.Parallel()
	query := `SELECT 'a''?b', E'it\'s ?', e'c\\?x', $$?$$, $tag$? $other$ ?$tag$, "col""?", ? -- ? line comment
FROM metrics /* outer /* ? nested */ still ? */ WHERE a = ? AND b = ?`
	want := `SELECT 'a''?b', E'it\'s ?', e'c\\?x', $$?$$, $tag$? $other$ ?$tag$, "col""?", $1 -- ? line comment
FROM metrics /* outer /* ? nested */ still ? */ WHERE a = $2 AND b = $3`
	if got := Rebind(DialectPostgres, query); got != want {
		t.Fatalf("Rebind(DialectPostgres) mismatch:\n got: %s\nwant: %s", got, want)
	}
	if got := Rebind(DialectSQLite, query); got != query {
		t.Fatalf("Rebind(DialectSQLite) must return query unchanged:\n got: %s\nwant: %s", got, query)
	}
}

func TestRebind_HandlesEdgeLexemes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"plain_placeholders", "SELECT ?, ?", "SELECT $1, $2"},
		{"identifier_e_not_escape_string", "SELECT E, ?, e, ?", "SELECT E, $1, e, $2"},
		{"case_adjacent_string_is_not_escape_string", "SELECT CASE'?', ?", "SELECT CASE'?', $1"},
		{"dollar_digit_is_not_dollar_quote", "SELECT 'cost $5', ?", "SELECT 'cost $5', $1"},
		{"empty_dollar_quote", "SELECT $$?$$, ?", "SELECT $$?$$, $1"},
		{"escaped_backslash_before_quote", `SELECT E'a\\', ?`, `SELECT E'a\\', $1`},
		{"walrus_operator", "SELECT a ?| b, ?", "SELECT a $1| b, $2"},
		{"identifier_with_dollar_sign", "SELECT item$tag$, ? FROM inventory", "SELECT item$tag$, $1 FROM inventory"},
		{"cr_terminated_line_comment", "SELECT 1 -- comment ?\r, ?", "SELECT 1 -- comment ?\r, $1"},
		{"escaped_string_continuation", "SELECT E'one'\n 'it\\'s ?', ?", "SELECT E'one'\n 'it\\'s ?', $1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Rebind(DialectPostgres, tc.query); got != tc.want {
				t.Fatalf("Rebind(%q) = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}

func TestPoolOptions_DefaultsAreDeterministic(t *testing.T) {
	t.Parallel()
	got := (PoolOptions{}).withDefaults()
	if got.MaxOpenConns != 10 || got.MaxIdleConns != 5 ||
		got.ConnMaxLifetime != 30*time.Minute || got.PingTimeout != 5*time.Second {
		t.Fatalf("zero PoolOptions defaults = %+v, want 10/5/30m/5s", got)
	}
	custom := PoolOptions{
		MaxOpenConns:    4,
		MaxIdleConns:    2,
		ConnMaxLifetime: time.Minute,
		PingTimeout:     time.Second,
	}
	if got := custom.withDefaults(); got != custom {
		t.Fatalf("explicit PoolOptions changed: got %+v want %+v", got, custom)
	}
}

func TestOpenDB_RejectsEmptyDSNAndSanitizesParseFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, dsn := range []string{"", "   "} {
		db, err := OpenDB(ctx, dsn, PoolOptions{})
		if err == nil {
			_ = db.Close()
			t.Fatalf("OpenDB(%q) must fail closed", dsn)
		}
	}
	cases := []struct {
		name    string
		dsn     string
		secrets []string
	}{
		{
			name:    "url_invalid_sslmode",
			dsn:     "postgres://erya:s3cr3t@127.0.0.1:1/erya?sslmode=bogus",
			secrets: []string{"s3cr3t", "postgres://erya:s3cr3t@127.0.0.1:1/erya?sslmode=bogus"},
		},
		{
			name:    "url_encoded_invalid_sslmode",
			dsn:     "postgresql://erya:p%40ss%2Fword@127.0.0.1:1/erya?sslmode=bogus",
			secrets: []string{"p%40ss%2Fword", "p@ss/word"},
		},
		{
			name:    "url_malformed_slash_percent",
			dsn:     `postgres://u:alpha/fixture-tail%zz@localhost/db`,
			secrets: []string{"fixture-tail", `postgres://u:alpha/fixture-tail%zz@localhost/db`},
		},
		{
			name:    "url_malformed_userinfo_percent",
			dsn:     "postgres://erya:sec%zzret@127.0.0.1:1/erya?sslmode=bogus",
			secrets: []string{"sec%zzret"},
		},
		{
			name:    "libpq_invalid_sslmode_unquoted",
			dsn:     "host=127.0.0.1 port=1 user=erya password=plainlibpqsecret dbname=erya sslmode=bogus",
			secrets: []string{"plainlibpqsecret"},
		},
		{
			name:    "libpq_invalid_sslmode_quoted",
			dsn:     `host=127.0.0.1 port=1 user=erya password='my pass\'word' dbname=erya sslmode=bogus`,
			secrets: []string{`my pass\'word`, `my pass'word`, "my pass"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := OpenDB(ctx, tc.dsn, PoolOptions{PingTimeout: 2 * time.Second})
			if err == nil {
				_ = db.Close()
				t.Fatalf("OpenDB with invalid DSN %q must fail", tc.dsn)
			}
			msg := err.Error()
			for _, secret := range tc.secrets {
				if strings.Contains(msg, secret) {
					t.Fatalf("OpenDB error leaked %q: %s", secret, msg)
				}
			}
		})
	}
}

func TestRedactDSN_MasksURLAndLibpqPasswords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		dsn          string
		forbidden    []string
		wantContains []string
	}{
		{
			name:         "url",
			dsn:          "postgres://erya:s3cr3t@db.example:5432/erya?sslmode=disable",
			forbidden:    []string{"s3cr3t"},
			wantContains: []string{"postgres://erya:xxxxx@db.example:5432/erya", "sslmode=disable"},
		},
		{
			name:         "url_postgresql_encoded",
			dsn:          "postgresql://erya:p%40ss@db/erya",
			forbidden:    []string{"p%40ss", "p@ss"},
			wantContains: []string{"postgresql://erya:xxxxx@db/erya"},
		},
		{
			name:         "url_query_password",
			dsn:          "postgres://erya@db/erya?password=querysecret&sslmode=disable",
			forbidden:    []string{"querysecret"},
			wantContains: []string{"password=xxxxx", "sslmode=disable"},
		},
		{
			name:         "url_malformed_authority",
			dsn:          `postgres://erya:sec"ret@db/erya`,
			forbidden:    []string{`sec"ret`, "erya:sec"},
			wantContains: []string{"postgres://xxxxx/erya"},
		},
		{
			name:         "url_malformed_newline",
			dsn:          "postgres://erya:line\nsecret@db/erya",
			forbidden:    []string{"line", "secret"},
			wantContains: []string{"postgres://xxxxx/erya"},
		},
		{
			name:         "libpq_unquoted",
			dsn:          "host=db user=erya password=libpqsecret dbname=erya",
			forbidden:    []string{"libpqsecret"},
			wantContains: []string{"password='xxxxx'"},
		},
		{
			name:         "libpq_quoted",
			dsn:          `host=db password='my pass\'word' dbname=erya`,
			forbidden:    []string{"my pass", "word'"},
			wantContains: []string{"password='xxxxx'"},
		},
		{
			name:         "libpq_without_password",
			dsn:          "host=db dbname=erya",
			wantContains: []string{"host=db dbname=erya"},
		},
		{
			name:         "url_encoded_query_key",
			dsn:          "postgres://u@localhost/db?pass%77ord=fixture%2Btoken",
			forbidden:    []string{"fixture%2Btoken", "fixture+token"},
			wantContains: []string{"pass%77ord=xxxxx"},
		},
		{
			name:         "url_malformed_userinfo_slash_quote",
			dsn:          `postgres://u:alpha/fixture-tail"key@localhost/db`,
			forbidden:    []string{"fixture-tail", "fixture", "tail", "alpha"},
			wantContains: []string{"postgres://xxxxx"},
		},
		{
			name:         "url_multi_host",
			dsn:          "postgres://u@db1:5432,db2/db?sslmode=disable",
			wantContains: []string{"postgres://u@db1:5432,db2/db?sslmode=disable"},
		},
		{
			name:         "url_semicolon_query",
			dsn:          "postgres://u@db/db?sslmode=disable&application_name=a;b",
			wantContains: []string{"application_name=a;b", "sslmode=disable"},
		},
		{
			name:         "libpq_escaped_space_before_sslmode",
			dsn:          `host=localhost user=u dbname=db password=fixture\ tail sslmode=disable`,
			forbidden:    []string{"fixture", "tail"},
			wantContains: []string{"password='xxxxx'", "sslmode=disable"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := RedactDSN(tc.dsn)
			for _, secret := range tc.forbidden {
				if strings.Contains(got, secret) {
					t.Fatalf("RedactDSN leaked %q: %s", secret, got)
				}
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(got, want) {
					t.Fatalf("RedactDSN(%q) = %q, want substring %q", tc.dsn, got, want)
				}
			}
		})
	}
}

func TestSanitizeError_RemovesPlaintextAndEncodedVariants(t *testing.T) {
	t.Parallel()
	dsn := "postgres://erya:p%40ss%2Fword@db/erya"
	err := fmt.Errorf("connect failed for %s (raw password p@ss/word, encoded p%%40ss%%2Fword, full %s)", dsn, dsn)
	sanitized := SanitizeError(err, dsn)
	msg := sanitized.Error()
	for _, secret := range []string{"p@ss/word", "p%40ss%2Fword", dsn} {
		if strings.Contains(msg, secret) {
			t.Fatalf("SanitizeError leaked %q: %s", secret, msg)
		}
	}
	if !errors.Is(sanitized, err) {
		t.Fatalf("SanitizeError must preserve error wrapping: %v", sanitized)
	}

	libpq := `host=db password='my pass\'word'`
	err2 := errors.New(`cannot use password my pass'word or my pass\'word`)
	msg2 := SanitizeError(err2, libpq).Error()
	for _, secret := range []string{"my pass'word", `my pass\'word`} {
		if strings.Contains(msg2, secret) {
			t.Fatalf("SanitizeError leaked libpq secret %q: %s", secret, msg2)
		}
	}

	encodedQuery := "postgres://u@localhost/db?pass%77ord=fixture%2Btoken"
	encodedMsg := SanitizeError(fmt.Errorf("credential: fixture+token"), encodedQuery).Error()
	if strings.Contains(encodedMsg, "fixture+token") || strings.Contains(encodedMsg, "fixture%2Btoken") {
		t.Fatalf("SanitizeError leaked percent-encoded query secret: %s", encodedMsg)
	}

	malformedQuery := "postgres://u@localhost/db?password=fixture%zzsecret"
	malformedMsg := SanitizeError(fmt.Errorf("cannot use fixture%%zzsecret"), malformedQuery).Error()
	if strings.Contains(malformedMsg, "fixture%zzsecret") {
		t.Fatalf("SanitizeError leaked malformed query secret: %s", malformedMsg)
	}

	escapedSpace := `host=localhost user=u dbname=db password=fixture\ tail sslmode=disable`
	spaceErr := fmt.Errorf(
		"raw %s decoded %s encoded %s plus %s",
		`fixture\ tail`, "fixture tail", "fixture%20tail", "fixture+tail",
	)
	spaceMsg := SanitizeError(spaceErr, escapedSpace).Error()
	for _, secret := range []string{`fixture\ tail`, "fixture tail", "fixture%20tail", "fixture+tail"} {
		if strings.Contains(spaceMsg, secret) {
			t.Fatalf("SanitizeError leaked escaped-space secret %q: %s", secret, spaceMsg)
		}
	}

	if SanitizeError(nil, dsn) != nil {
		t.Fatal("SanitizeError(nil, dsn) must return nil")
	}
	unrelated := errors.New("boom connection refused")
	if got := SanitizeError(unrelated, "postgres://erya:@db/erya?sslmode=disable"); got.Error() != unrelated.Error() {
		t.Fatalf("empty password must not redact unrelated text: %q", got.Error())
	}
}

func TestRedactDSN_LibpqEscapedSpaceMatchesDriver(t *testing.T) {
	t.Parallel()
	dsn := `host=localhost user=u dbname=db password=fixture\ tail sslmode=disable`
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgconn.ParseConfig(%q): %v", dsn, err)
	}
	if cfg.Password != "fixture tail" {
		t.Fatalf("driver-decoded password = %q, want %q", cfg.Password, "fixture tail")
	}
	redacted := RedactDSN(dsn)
	for _, secret := range []string{"fixture", "tail"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("RedactDSN leaked %q: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "sslmode=disable") {
		t.Fatalf("RedactDSN lost following sslmode option: %s", redacted)
	}
	forms := []string{`fixture\ tail`, "fixture tail", url.PathEscape("fixture tail"), url.QueryEscape("fixture tail")}
	rawErr := fmt.Errorf("driver said %s / %s / %s / %s", forms[0], forms[1], forms[2], forms[3])
	sanitized := SanitizeError(rawErr, dsn).Error()
	for _, secret := range forms {
		if strings.Contains(sanitized, secret) {
			t.Fatalf("SanitizeError leaked %q: %s", secret, sanitized)
		}
	}
}

func TestErrorClassifiers_MatchPGSQLStateAndSQLiteErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		err       error
		unique    bool
		foreign   bool
		retryable bool
	}{
		{name: "nil", err: nil},
		{name: "pg_unique", err: &pgconn.PgError{Code: "23505"}, unique: true},
		{name: "pg_foreign_key", err: &pgconn.PgError{Code: "23503"}, foreign: true},
		{name: "pg_serialization", err: &pgconn.PgError{Code: "40001"}, retryable: true},
		{name: "pg_deadlock", err: &pgconn.PgError{Code: "40P01"}, retryable: true},
		{name: "pg_wrapped_unique", err: fmt.Errorf("insert failed: %w", &pgconn.PgError{Code: "23505"}), unique: true},
		{
			name: "pg_check_misleading_text",
			err: fmt.Errorf("insert failed: %w", &pgconn.PgError{
				Code:    "23514",
				Message: "violates check constraint: UNIQUE constraint failed foreign key constraint failed deadlock detected could not serialize access",
			}),
		},
		{name: "sqlite_code_trigger_duplicate_wording", err: testCodedError{"UNIQUE constraint failed foreign key constraint failed", 1811}},
		{name: "sqlite_code_unique", err: fmt.Errorf("wrapped: %w", testCodedError{"boom", 2067}), unique: true},
		{name: "sqlite_code_primary_key", err: testCodedError{"boom", 1555}, unique: true},
		{name: "sqlite_code_foreign_key", err: testCodedError{"boom", 787}, foreign: true},
		{name: "sqlite_code_busy", err: testCodedError{"boom", 5}, retryable: true},
		{name: "sqlite_code_locked", err: testCodedError{"UNIQUE constraint failed", 6}, retryable: true},
		{name: "sqlite_code_busy_extended", err: testCodedError{"database is locked", 517}, retryable: true},
		{name: "sqlite_code_locked_sharedcache", err: testCodedError{"boom", 262}, retryable: true},
		{name: "sqlite_unique", err: errors.New("constraint failed: UNIQUE constraint failed: users.email (2067)"), unique: true},
		{name: "sqlite_primary_key", err: errors.New("PRIMARY KEY constraint failed"), unique: true},
		{name: "sqlite_foreign_key", err: errors.New("FOREIGN KEY constraint failed"), foreign: true},
		{name: "sqlite_busy", err: errors.New("database is locked (SQLITE_BUSY)"), retryable: true},
		{name: "generic", err: errors.New("boom")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsUniqueViolation(tc.err); got != tc.unique {
				t.Fatalf("IsUniqueViolation(%v) = %v, want %v", tc.err, got, tc.unique)
			}
			if got := IsForeignKeyViolation(tc.err); got != tc.foreign {
				t.Fatalf("IsForeignKeyViolation(%v) = %v, want %v", tc.err, got, tc.foreign)
			}
			if got := IsRetryable(tc.err); got != tc.retryable {
				t.Fatalf("IsRetryable(%v) = %v, want %v", tc.err, got, tc.retryable)
			}
		})
	}
}

type testCodedError struct {
	message string
	code    int
}

func (e testCodedError) Error() string { return e.message }

func (e testCodedError) Code() int { return e.code }

func sqliteCodeOf(t *testing.T, err error) int {
	t.Helper()
	var coder interface{ Code() int }
	if !errors.As(err, &coder) {
		t.Fatalf("expected SQLite coded error, got %T: %v", err, err)
	}
	return coder.Code()
}

func TestErrorClassifiers_SQLiteDriverCodesAreAuthoritative(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	schema := `
		PRAGMA foreign_keys = ON;
		CREATE TABLE data (
			id INTEGER PRIMARY KEY,
			x INTEGER UNIQUE CHECK (x > 0),
			parent_id INTEGER REFERENCES data(id)
		);
		CREATE TRIGGER reject_x2 BEFORE INSERT ON data WHEN new.x = 2
		BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed'); END;`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("setup sqlite schema: %v", err)
	}

	assertNoClassification := func(label string, err error, wantCode int) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", label)
		}
		if code := sqliteCodeOf(t, err); code != wantCode {
			t.Fatalf("%s: SQLite code = %d, want %d (%v)", label, code, wantCode, err)
		}
		if IsUniqueViolation(err) || IsForeignKeyViolation(err) || IsRetryable(err) {
			t.Fatalf("%s: code %d was misclassified (unique=%v foreign=%v retry=%v): %v",
				label, wantCode, IsUniqueViolation(err), IsForeignKeyViolation(err), IsRetryable(err), err)
		}
	}

	_, err = db.Exec(`INSERT INTO data (id, x) VALUES (100, 2)`)
	assertNoClassification("trigger 1811 with duplicate wording", err, 1811)

	_, err = db.Exec(`INSERT INTO data (id, x) VALUES (4, -5)`)
	assertNoClassification("check constraint 275", err, 275)

	if _, err := db.Exec(`INSERT INTO data (id, x) VALUES (1, 10)`); err != nil {
		t.Fatalf("seed row: %v", err)
	}
	_, err = db.Exec(`INSERT INTO data (id, x) VALUES (2, 10)`)
	if code := sqliteCodeOf(t, err); code != 2067 {
		t.Fatalf("UNIQUE code = %d, want 2067 (%v)", code, err)
	}
	if !IsUniqueViolation(err) || IsForeignKeyViolation(err) || IsRetryable(err) {
		t.Fatalf("UNIQUE 2067 misclassified: %v", err)
	}

	_, err = db.Exec(`INSERT INTO data (id, x) VALUES (1, 20)`)
	if code := sqliteCodeOf(t, err); code != 1555 {
		t.Fatalf("PRIMARY KEY code = %d, want 1555 (%v)", code, err)
	}
	if !IsUniqueViolation(err) || IsForeignKeyViolation(err) || IsRetryable(err) {
		t.Fatalf("PRIMARY KEY 1555 misclassified: %v", err)
	}

	_, err = db.Exec(`INSERT INTO data (id, x, parent_id) VALUES (3, 30, 999)`)
	if code := sqliteCodeOf(t, err); code != 787 {
		t.Fatalf("FOREIGN KEY code = %d, want 787 (%v)", code, err)
	}
	if IsUniqueViolation(err) || !IsForeignKeyViolation(err) || IsRetryable(err) {
		t.Fatalf("FOREIGN KEY 787 misclassified: %v", err)
	}
}

func TestErrorClassifiers_SQLiteBusyDriverCode(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "busy.db")
	first, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open first sqlite: %v", err)
	}
	defer func() { _ = first.Close() }()
	first.SetMaxOpenConns(1)
	second, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open second sqlite: %v", err)
	}
	defer func() { _ = second.Close() }()
	second.SetMaxOpenConns(1)

	ctx := context.Background()
	if _, err := first.ExecContext(ctx, `PRAGMA busy_timeout = 0; CREATE TABLE busy_t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatalf("setup busy db: %v", err)
	}
	if _, err := second.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		t.Fatalf("set second busy timeout: %v", err)
	}
	conn, err := first.Conn(ctx)
	if err != nil {
		t.Fatalf("first conn: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("begin immediate: %v", err)
	}
	defer func() { _, _ = conn.ExecContext(ctx, `ROLLBACK`) }()

	_, err = second.ExecContext(ctx, `INSERT INTO busy_t (v) VALUES ('blocked')`)
	if err == nil {
		t.Fatal("expected SQLITE_BUSY from concurrent writer")
	}
	if code := sqliteCodeOf(t, err); code&0xff != 5 {
		t.Fatalf("busy code = %d, want SQLITE_BUSY primary code 5 (%v)", code, err)
	}
	if !IsRetryable(err) || IsUniqueViolation(err) || IsForeignKeyViolation(err) {
		t.Fatalf("SQLITE_BUSY misclassified: %v", err)
	}
}

func TestPGUtil_Adversarial(t *testing.T) {
	t.Parallel()
	// Probe 1 (sibling entrypoints/background loops): N/A -- pure stateless functions, no mutable owner, lifecycle hooks, or loops.
	// Probe 2 (shared key/quota collision): special_character_password_never_leaks + rebind tagged/nested delimiter collision cases.
	// Probe 3 (independent oracles/lifecycle survival): malformed_url_authority_fails_closed + pgtest pgconn.ParseConfig parity and schema isolation tests.
	// Probe 4 (fault/rollback/context isolation): TestErrorClassifiers_MatchPGSQLStateAndSQLiteErrors + TestErrorClassifiers_SQLiteDriverCodesAreAuthoritative.
	// Probe 5 (zero-bypass external seam): pgtest pgconn/database/sql schema seams + daprhost TestComponents_EmbeddedNibPostgreSQL_TablePrefixAndSingleActorStore manifest round trip.
	t.Run("special_character_password_never_leaks", func(t *testing.T) {
		t.Parallel()
		passwords := []string{
			`p@ss:w"rd\`,
			"multi\nline\"pass@word",
			"space pass'quote",
		}
		for _, password := range passwords {
			dsn := "postgres://erya:" + url.QueryEscape(password) + "@db:5432/erya?sslmode=disable"
			redacted := RedactDSN(dsn)
			err := SanitizeError(fmt.Errorf("failed on %s with password %s and %s", dsn, password, url.QueryEscape(password)), dsn)
			variants := []string{password, url.QueryEscape(password), url.PathEscape(password), dsn}
			for _, variant := range variants {
				if variant == "" {
					continue
				}
				if strings.Contains(redacted, variant) {
					t.Fatalf("RedactDSN leaked %q in %q", variant, redacted)
				}
				if strings.Contains(err.Error(), variant) {
					t.Fatalf("SanitizeError leaked %q in %q", variant, err.Error())
				}
			}
		}
	})

	t.Run("malformed_url_authority_fails_closed", func(t *testing.T) {
		t.Parallel()
		dsn := `postgres://erya:a@b"c\d@db/erya?sslmode=disable`
		redacted := RedactDSN(dsn)
		if redacted == dsn {
			t.Fatal("RedactDSN must never return a malformed URL unchanged")
		}
		for _, leak := range []string{`a@b"c\d`, `b"c`, `erya:a`, "a@b"} {
			if strings.Contains(redacted, leak) {
				t.Fatalf("RedactDSN leaked %q in %q", leak, redacted)
			}
		}
	})

	t.Run("unterminated_lexical_units_end_safely", func(t *testing.T) {
		t.Parallel()
		cases := []string{
			"SELECT 'unterminated ?",
			"SELECT E'it\\'s still open ?",
			"SELECT $tag$ unterminated ?",
			"SELECT $$ unterminated ?",
			`SELECT "unterminated ?`,
			"SELECT /* unterminated ?",
			"SELECT /* outer /* inner */ still open ?",
			"SELECT 1 -- unterminated comment ?",
		}
		for _, query := range cases {
			if got := Rebind(DialectPostgres, query); got != query {
				t.Fatalf("unterminated query %q changed to %q", query, got)
			}
		}
	})
}
