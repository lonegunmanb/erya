package search

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

const rowsErrTestDriverName = "erya-search-rows-err-test"

var errInjectedRows = errors.New("injected rows iteration failure")

type rowsErrTestDriver struct{}

func (rowsErrTestDriver) Open(string) (driver.Conn, error) {
	return &rowsErrTestConn{}, nil
}

type rowsErrTestConn struct{}

func (*rowsErrTestConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected Prepare")
}

func (*rowsErrTestConn) Close() error { return nil }

func (*rowsErrTestConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected Begin")
}

func (*rowsErrTestConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &rowsErrTestRows{}, nil
}

type rowsErrTestRows struct {
	nextCalls int
}

func (*rowsErrTestRows) Columns() []string {
	return []string{"doc_id", "space_path", "kind", "entity_id", "title", "body", "rev_id", "score"}
}

func (*rowsErrTestRows) Close() error { return nil }

func (r *rowsErrTestRows) Next(dest []driver.Value) error {
	r.nextCalls++
	if r.nextCalls == 1 {
		dest[0] = "doc-err"
		dest[1] = "/team"
		dest[2] = string(DocEntity)
		dest[3] = "ent-1"
		dest[4] = "title needle"
		dest[5] = "body needle"
		dest[6] = int64(7)
		dest[7] = float64(0.5)
		return nil
	}
	return errInjectedRows
}

func init() {
	sql.Register(rowsErrTestDriverName, rowsErrTestDriver{})
}

func TestSQLiteFTS5_scanHitsPropagatesRowsErr(t *testing.T) {
	t.Parallel()
	db, err := sql.Open(rowsErrTestDriverName, "")
	if err != nil {
		t.Fatalf("sql.Open error: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("db.Close error: %v", closeErr)
		}
	})
	rows, err := db.QueryContext(context.Background(), "select failing rows")
	if err != nil {
		t.Fatalf("QueryContext error: %v", err)
	}
	defer func() { _ = rows.Close() }()

	hits, err := scanHits(rows, queryPlan{allowed: []string{"/"}, query: "needle"})
	if !errors.Is(err, errInjectedRows) {
		t.Fatalf("scanHits error = %v, want wrapped %v", err, errInjectedRows)
	}
	if hits != nil {
		t.Fatalf("scanHits hits = %v, want nil on rows.Err failure", hits)
	}
}

func TestSQLiteFTS5_LoadCheckpointRejectsNegativeStoredValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		epoch  int64
		cursor int64
	}{
		{name: "journal_epoch", epoch: -1, cursor: 0},
		{name: "last_cursor", epoch: 0, cursor: -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := OpenSQLiteFTS5(context.Background(), ":memory:")
			if err != nil {
				t.Fatalf("OpenSQLiteFTS5 error: %v", err)
			}
			t.Cleanup(func() {
				if closeErr := b.Close(); closeErr != nil {
					t.Errorf("Close error: %v", closeErr)
				}
			})
			if _, err := b.db.ExecContext(
				context.Background(),
				`INSERT INTO projection_checkpoint (id, journal_epoch, last_cursor) VALUES (1, ?, ?)`,
				tc.epoch, tc.cursor,
			); err != nil {
				t.Fatalf("seed negative checkpoint error: %v", err)
			}
			if _, err := b.LoadCheckpoint(context.Background()); err == nil {
				t.Fatalf("LoadCheckpoint(%s) error = nil, want negative value error", tc.name)
			}
		})
	}
}
