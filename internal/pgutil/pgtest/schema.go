// Package pgtest provides PostgreSQL test isolation helpers. It lives in a
// separate subpackage so production binaries never link the testing package.
package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/pgutil"
	"github.com/lonegunmanb/erya/internal/pgutil/dsnparse"
)

const (
	envPostgresDSN  = "ERYA_TEST_POSTGRES_DSN"
	schemaPrefix    = "erya_test_"
	schemaRandomLen = 6
	cleanupTimeout  = 15 * time.Second
)

// OpenTestSchemaDB creates an isolated PostgreSQL schema, opens a connection
// pool whose search_path is bound at the connection-parameter level, and
// registers cleanup that closes the pool before dropping the schema. When
// ERYA_TEST_POSTGRES_DSN is unset, the calling test is skipped.
func OpenTestSchemaDB(t testing.TB) (*sql.DB, string) {
	t.Helper()
	baseDSN := strings.TrimSpace(os.Getenv(envPostgresDSN))
	if baseDSN == "" {
		t.Skipf("%s is not set; skipping PostgreSQL test", envPostgresDSN)
	}
	schema, err := newSchemaName()
	if err != nil {
		t.Fatalf("pgtest: generate schema name: %v", err)
	}
	ctx := context.Background()
	adminDB, err := pgutil.OpenDB(ctx, baseDSN, pgutil.PoolOptions{})
	if err != nil {
		t.Fatalf("pgtest: open admin database: %v", err)
	}
	if _, err := adminDB.ExecContext(ctx, `CREATE SCHEMA "`+schema+`"`); err != nil {
		_ = adminDB.Close()
		t.Fatalf("pgtest: create schema %s: %v", schema, err)
	}
	schemaDSN, err := WithSchemaSearchPath(baseDSN, schema)
	if err != nil {
		dropSchemaReported(t, adminDB, schema, baseDSN)
		_ = adminDB.Close()
		t.Fatalf("pgtest: bind search_path for schema %s: %v", schema, err)
	}
	schemaDB, err := pgutil.OpenDB(ctx, schemaDSN, pgutil.PoolOptions{})
	if err != nil {
		dropSchemaReported(t, adminDB, schema, baseDSN)
		_ = adminDB.Close()
		t.Fatalf("pgtest: open schema database %s: %v", schema, err)
	}
	t.Cleanup(func() {
		_ = schemaDB.Close()
		dropSchemaReported(t, adminDB, schema, baseDSN)
		_ = adminDB.Close()
	})
	return schemaDB, schemaDSN
}

func newSchemaName() (string, error) {
	var buf [schemaRandomLen]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return schemaPrefix + hex.EncodeToString(buf[:]), nil
}

func dropSchema(db *sql.DB, schema string) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	_, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS "`+schema+`" CASCADE`)
	return err
}

func dropSchemaReported(t testing.TB, db *sql.DB, schema, baseDSN string) {
	t.Helper()
	if err := dropSchema(db, schema); err != nil {
		t.Errorf("pgtest: drop schema %s: %v", schema, pgutil.SanitizeError(err, baseDSN))
	}
}

// WithSchemaSearchPath returns baseDSN with search_path set to schema for
// both PostgreSQL URL and libpq key=value connection strings. Because pgx
// applies search_path as a runtime connection parameter, every connection
// created by the resulting pool is bound to schema.
func WithSchemaSearchPath(baseDSN, schema string) (string, error) {
	if err := validateSchemaName(schema); err != nil {
		return "", err
	}
	dsn := strings.TrimSpace(baseDSN)
	if dsn == "" {
		return "", fmt.Errorf("pgtest: base DSN is required")
	}
	if dsnparse.IsURL(dsn) {
		return withURLSearchPath(dsn, schema)
	}
	return withKeywordSearchPath(dsn, schema)
}

func withURLSearchPath(dsn, schema string) (string, error) {
	_, rest, ok := dsnparse.SplitScheme(dsn)
	if !ok {
		return "", fmt.Errorf("pgtest: parse base DSN: unsupported URL")
	}
	_, afterUser, hasUser := dsnparse.SplitUserinfo(rest)
	scan := rest
	offset := 0
	if hasUser {
		scan = afterUser
		offset = len(dsn) - len(afterUser)
	}
	q := dsnparse.QueryStart(scan)
	if q < 0 {
		return dsn + "?search_path=" + schema, nil
	}
	queryPos := offset + q
	prefix := dsn[:queryPos+1]
	rawQuery := dsn[queryPos+1:]
	pairs := dsnparse.QueryPairs(rawQuery)
	replaced := false
	for i, pair := range pairs {
		rawKey, _, hasValue := dsnparse.SplitQueryPair(pair)
		if !hasValue {
			continue
		}
		if dsnparse.DecodeURILenient(rawKey) == "search_path" {
			pairs[i] = rawKey + "=" + schema
			replaced = true
		}
	}
	if replaced {
		return prefix + strings.Join(pairs, "&"), nil
	}
	if rawQuery != "" && !strings.HasSuffix(rawQuery, "&") {
		rawQuery += "&"
	}
	return prefix + rawQuery + "search_path=" + schema, nil
}

func withKeywordSearchPath(dsn, schema string) (string, error) {
	tokens, err := dsnparse.ScanKeywords(dsn)
	if err != nil {
		return "", fmt.Errorf("pgtest: parse base DSN: %w", err)
	}
	parts := make([]string, 0, len(tokens)+1)
	for _, tok := range tokens {
		if tok.Key == "search_path" {
			continue
		}
		parts = append(parts, renderKeywordToken(tok))
	}
	parts = append(parts, "search_path="+schema)
	return strings.Join(parts, " "), nil
}

func renderKeywordToken(tok dsnparse.KeywordToken) string {
	if tok.Quoted {
		return tok.Raw
	}
	if tok.RawValue == "" || hasOddTrailingBackslashes(tok.RawValue) {
		return tok.Key + "=" + quoteLibpqValue(tok.DecodedValue)
	}
	return tok.Raw
}

func hasOddTrailingBackslashes(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}
	return count%2 == 1
}

func quoteLibpqValue(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(value); i++ {
		if value[i] == '\'' || value[i] == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(value[i])
	}
	b.WriteByte('\'')
	return b.String()
}

func validateSchemaName(schema string) error {
	if schema == "" {
		return fmt.Errorf("pgtest: schema name is required")
	}
	if len(schema) > 63 {
		return fmt.Errorf("pgtest: schema name %q exceeds 63 bytes", schema)
	}
	for i := 0; i < len(schema); i++ {
		c := schema[i]
		valid := c == '_' ||
			(c >= 'a' && c <= 'z') ||
			(i > 0 && c >= '0' && c <= '9')
		if !valid {
			return fmt.Errorf("pgtest: invalid schema name %q", schema)
		}
	}
	return nil
}
