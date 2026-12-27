package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

type stubTx struct{ pgx.Tx }

func (stubTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (stubTx) Commit(context.Context) error   { return nil }
func (stubTx) Rollback(context.Context) error { return pgx.ErrTxClosed }

type stubPool struct{ err error }

func (p stubPool) Begin(context.Context) (pgx.Tx, error) { return stubTx{}, p.err }

// Large changes of the catalog must leave database connections to the shop.
func TestCatalogChangesTakeTurns(t *testing.T) {
	ctx := context.Background()
	var running []pgx.Tx
	for range cap(catalogWrites) {
		tx, err := beginCatalogTx(ctx, stubPool{})
		require.NoError(t, err)
		running = append(running, tx)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err := beginCatalogTx(short, stubPool{})
	require.ErrorIs(t, err, context.DeadlineExceeded, "no place is free")

	for _, tx := range running {
		require.NoError(t, tx.Commit(ctx))
		_ = tx.Rollback(ctx) // as handlers do; the place is given back once
	}
	require.Empty(t, catalogWrites)
	_, err = beginCatalogTx(ctx, stubPool{err: errors.New("no connection")})
	require.Error(t, err)
	require.Empty(t, catalogWrites)
}
