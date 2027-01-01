//go:build integration

package pgutil

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestOpenDB_ValidDSNsFailSanitized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name    string
		dsn     string
		secrets []string
	}{
		{
			name:    "url_postgres",
			dsn:     "postgres://erya:s3cr3t@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1",
			secrets: []string{"s3cr3t"},
		},
		{
			name:    "url_postgresql_encoded",
			dsn:     "postgresql://erya:p%40ss%2Fword@127.0.0.1:1/erya?sslmode=disable&connect_timeout=1",
			secrets: []string{"p%40ss%2Fword", "p@ss/word"},
		},
		{
			name:    "url_malformed_quote",
			dsn:     `postgres://erya:sec"ret@127.0.0.1:1/erya`,
			secrets: []string{`sec"ret`},
		},
		{
			name:    "url_malformed_newline",
			dsn:     "postgres://erya:secret\npass@127.0.0.1:1/erya",
			secrets: []string{"secret\npass", "secret"},
		},
		{
			name:    "libpq_quoted",
			dsn:     `host=127.0.0.1 port=1 user=erya password='my pass\'word' dbname=erya connect_timeout=1 sslmode=disable`,
			secrets: []string{`my pass\'word`, `my pass'word`, "my pass"},
		},
		{
			name:    "libpq_unquoted",
			dsn:     "host=127.0.0.1 port=1 user=erya password=plainlibpqsecret dbname=erya connect_timeout=1 sslmode=disable",
			secrets: []string{"plainlibpqsecret"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := OpenDB(ctx, tc.dsn, PoolOptions{PingTimeout: 2 * time.Second})
			if err == nil {
				_ = db.Close()
				t.Fatalf("OpenDB with unreachable DSN %q must fail", tc.dsn)
			}
			msg := err.Error()
			if strings.Contains(msg, tc.dsn) {
				t.Fatalf("OpenDB error echoed raw DSN: %s", msg)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(msg, secret) {
					t.Fatalf("OpenDB error leaked %q: %s", secret, msg)
				}
			}
		})
	}
}
