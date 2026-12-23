package collab

import (
	"context"
	"errors"
)

// OpenSQLiteStore opens the collaboration store at dbPath.
func OpenSQLiteStore(_ context.Context, _ string) (Store, error) {
	return nil, errors.New("collab: SQLite store is not implemented")
}
