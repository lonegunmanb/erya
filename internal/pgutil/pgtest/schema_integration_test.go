//go:build integration

package pgtest

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestOpenTestSchemaDB_IsolatesSearchPathAcrossPool(t *testing.T) {
	db, schemaDSN := OpenTestSchemaDB(t)
	cfg, err := pgconn.ParseConfig(schemaDSN)
	if err != nil {
		t.Fatalf("pgconn.ParseConfig(schemaDSN): %v", err)
	}
	boundSchema := cfg.RuntimeParams["search_path"]
	if !strings.HasPrefix(boundSchema, schemaPrefix) {
		t.Fatalf("bound search_path = %q, want prefix %q", boundSchema, schemaPrefix)
	}

	ctx := context.Background()
	conns := make([]*sql.Conn, 0, 4)
	for i := 0; i < 4; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d: %v", i, err)
		}
		conns = append(conns, conn)
	}
	defer func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}()

	for i, conn := range conns {
		var current string
		if err := conn.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current); err != nil {
			t.Fatalf("query current_schema on connection %d: %v", i, err)
		}
		if current != boundSchema {
			t.Fatalf("connection %d current_schema = %q, want exact isolated schema %q", i, current, boundSchema)
		}
	}

	if _, err := conns[0].ExecContext(ctx, `CREATE TABLE isolation_probe (id INTEGER)`); err != nil {
		t.Fatalf("create isolation probe table: %v", err)
	}
	var count int
	if err := conns[1].QueryRowContext(ctx, `SELECT count(*) FROM isolation_probe`).Scan(&count); err != nil {
		t.Fatalf("query isolation probe from sibling connection: %v", err)
	}
	if count != 0 {
		t.Fatalf("isolation probe row count = %d, want 0", count)
	}
}
