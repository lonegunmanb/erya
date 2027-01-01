package pgtest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestWithSchemaSearchPath_BindsAndPreservesSettings(t *testing.T) {
	t.Parallel()
	const schema = "erya_test_0123456789ab"
	cases := []struct {
		name         string
		baseDSN      string
		wantPassword string
		wantContains string
		wantAbsent   string
	}{
		{
			name:         "url_no_query",
			baseDSN:      "postgres://u:p@db:5432/erya?sslmode=disable",
			wantPassword: "p",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "url_existing_search_path",
			baseDSN:      "postgresql://u:p@db/erya?search_path=public&sslmode=disable",
			wantPassword: "p",
			wantContains: "search_path=erya_test_0123456789ab",
			wantAbsent:   "search_path=public",
		},
		{
			name:         "url_percent20_password",
			baseDSN:      "postgres://u@db/db?sslmode=disable&password=fixture%20pass",
			wantPassword: "fixture pass",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "url_multi_host_fallbacks",
			baseDSN:      "postgres://u@db1:5432,db2/db?sslmode=disable",
			wantPassword: "",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "url_semicolon_application_name",
			baseDSN:      "postgres://u@db/db?sslmode=disable&application_name=a;b",
			wantPassword: "",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "libpq_append",
			baseDSN:      "host=db user=u password=p dbname=erya",
			wantPassword: "p",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "libpq_replace",
			baseDSN:      "host=db search_path=public user=u",
			wantPassword: "",
			wantContains: "search_path=erya_test_0123456789ab",
			wantAbsent:   "search_path=public",
		},
		{
			name:         "libpq_escaped_space_before_search_path_text",
			baseDSN:      `host=db user=u dbname=db sslmode=disable password=fixture\ search_path=original`,
			wantPassword: "fixture search_path=original",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "libpq_trailing_empty_password",
			baseDSN:      `host=db user=u dbname=db sslmode=disable password=`,
			wantPassword: "",
			wantContains: "search_path=erya_test_0123456789ab",
		},
		{
			name:         "libpq_empty_quoted_search_path_adjacent_password",
			baseDSN:      `host=db user=u dbname=db sslmode=disable search_path=''password=fixture`,
			wantPassword: "fixture",
			wantContains: "search_path=erya_test_0123456789ab",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before, err := pgconn.ParseConfig(tc.baseDSN)
			if err != nil {
				t.Fatalf("pgconn.ParseConfig(%q): %v", tc.baseDSN, err)
			}
			got, err := WithSchemaSearchPath(tc.baseDSN, schema)
			if err != nil {
				t.Fatalf("WithSchemaSearchPath(%q, %q): %v", tc.baseDSN, schema, err)
			}
			if tc.wantAbsent != "" && strings.Contains(got, tc.wantAbsent) {
				t.Fatalf("bound DSN %q still contains %q", got, tc.wantAbsent)
			}
			if !strings.Contains(got, tc.wantContains) {
				t.Fatalf("bound DSN %q does not contain %q", got, tc.wantContains)
			}
			after, err := pgconn.ParseConfig(got)
			if err != nil {
				t.Fatalf("pgconn.ParseConfig(%q): %v", got, err)
			}
			assertBoundConfigParity(t, before, after, tc.wantPassword, schema)
		})
	}

	invalid := []struct {
		name   string
		base   string
		schema string
	}{
		{name: "empty_schema", base: "postgres://u@db/erya", schema: ""},
		{name: "injection_schema", base: "postgres://u@db/erya", schema: `bad"; DROP`},
		{name: "digit_leading_schema", base: "postgres://u@db/erya", schema: "1bad"},
		{name: "uppercase_schema", base: "postgres://u@db/erya", schema: "Erya_Test"},
		{name: "overlong_schema", base: "postgres://u@db/erya", schema: strings.Repeat("a", 64)},
		{name: "empty_base_dsn", base: "   ", schema: "erya_test_0123456789ab"},
	}
	for _, tc := range invalid {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := WithSchemaSearchPath(tc.base, tc.schema); err == nil {
				t.Fatalf("WithSchemaSearchPath(%q, %q) must fail", tc.base, tc.schema)
			}
		})
	}
}

func assertBoundConfigParity(t *testing.T, before, after *pgconn.Config, wantPassword, schema string) {
	t.Helper()
	if before.Password != wantPassword {
		t.Fatalf("fixture password = %q, want %q", before.Password, wantPassword)
	}
	if after.Password != before.Password {
		t.Fatalf("bound password = %q, want unchanged %q", after.Password, before.Password)
	}
	if after.User != before.User || after.Database != before.Database {
		t.Fatalf("bound user/database changed: got %q/%q want %q/%q", after.User, after.Database, before.User, before.Database)
	}
	if after.Host != before.Host || after.Port != before.Port || !reflect.DeepEqual(after.Fallbacks, before.Fallbacks) {
		t.Fatalf("bound hosts/fallbacks changed: got host=%q port=%d fallbacks=%+v want host=%q port=%d fallbacks=%+v",
			after.Host, after.Port, after.Fallbacks, before.Host, before.Port, before.Fallbacks)
	}
	wantParams := make(map[string]string, len(before.RuntimeParams)+1)
	for key, value := range before.RuntimeParams {
		if key != "search_path" {
			wantParams[key] = value
		}
	}
	wantParams["search_path"] = schema
	if !reflect.DeepEqual(after.RuntimeParams, wantParams) {
		t.Fatalf("bound runtime params = %#v, want %#v", after.RuntimeParams, wantParams)
	}
	if after.RuntimeParams["search_path"] != schema {
		t.Fatalf("bound search_path = %q, want %q", after.RuntimeParams["search_path"], schema)
	}
}

func TestOpenTestSchemaDB_SkipsWhenEnvUnset(t *testing.T) {
	t.Setenv(envPostgresDSN, "postgres://unusable:unusable@192.0.2.1:1/unusable")
	t.Setenv(envPostgresDSN, "")
	db, dsn := OpenTestSchemaDB(t)
	t.Fatalf("OpenTestSchemaDB returned without skipping: db=%v dsn=%q", db, dsn)
}
