package accessgate_test

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// fakeDB is account_blocks without Postgres: EXISTS answers recorded.
type fakeDB struct {
	recorded bool
	readErr  bool
}

func (f *fakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (f *fakeDB) QueryRow(context.Context, string, ...any) pgx.Row { return fakeRow{f} }

type fakeRow struct{ db *fakeDB }

func (r fakeRow) Scan(dest ...any) error {
	if r.db.readErr {
		return errors.New("database down")
	}
	*dest[0].(*bool) = r.db.recorded
	return nil
}
