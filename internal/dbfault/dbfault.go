// Package dbfault lets tests lose the connection to the database at a chosen
// moment of a transaction.
package dbfault

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Pool is the connection pool of a gorm database. A lost connection fails like
// that of the MySQL driver, whatever the database is.
type Pool struct {
	*sql.DB
	// LoseCommit loses the connection at the next COMMIT. The database got it and
	// carries it out if Applied; otherwise it undoes the transaction. SkipCommits
	// is how many go through before that.
	LoseCommit, Applied bool
	SkipCommits         int
	// GoAway takes the database Down together with that COMMIT.
	GoAway bool
	// Down: no statement reaches the database.
	Down atomic.Bool
	// LoseBegins is how many of the next transactions lose their connection at
	// the start.
	LoseBegins int

	Begins, Commits int
}

type transaction struct {
	*sql.Tx
	pool *Pool
}

// Use makes db run on a Pool until the end of the test.
func Use(t testing.TB, db *gorm.DB) *Pool {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	pool := &Pool{DB: sqlDB}
	previous, previousStatement := db.ConnPool, db.Statement.ConnPool
	db.ConnPool, db.Statement.ConnPool = pool, pool
	t.Cleanup(func() { db.ConnPool, db.Statement.ConnPool = previous, previousStatement })
	return pool
}

// GetDBConn keeps gorm.DB.DB working.
func (pool *Pool) GetDBConn() (*sql.DB, error) { return pool.DB, nil }

func (pool *Pool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	pool.Begins++
	if pool.LoseBegins > 0 {
		pool.LoseBegins--
		return nil, mysql.ErrInvalidConn
	}
	if pool.Down.Load() {
		return nil, mysql.ErrInvalidConn
	}
	tx, err := pool.DB.BeginTx(ctx, opts)
	return &transaction{tx, pool}, err
}

func (pool *Pool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if pool.Down.Load() {
		return nil, mysql.ErrInvalidConn
	}
	return pool.DB.QueryContext(ctx, query, args...)
}

func (tx *transaction) Commit() error {
	pool := tx.pool
	pool.Commits++
	if !pool.LoseCommit {
		return tx.Tx.Commit()
	}
	if pool.SkipCommits > 0 {
		pool.SkipCommits--
		return tx.Tx.Commit()
	}
	pool.LoseCommit = false
	end := tx.Tx.Rollback
	if pool.Applied {
		end = tx.Tx.Commit
	}
	if err := end(); err != nil {
		return err
	}
	pool.Down.Store(pool.GoAway)
	return mysql.ErrInvalidConn
}
