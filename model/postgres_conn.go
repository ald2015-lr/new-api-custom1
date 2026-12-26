package model

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

var postgresTimeZone = regexp.MustCompile("(time_zone|TimeZone)=(.*?)($|&| )")

// openPostgres opens the pool that postgres.Dialector opens for dsn with
// PreferSimpleProtocol, with connections that know a lost answer.
func openPostgres(dsn string) (*sql.DB, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if match := postgresTimeZone.FindStringSubmatch(dsn); len(match) > 2 {
		config.RuntimeParams["timezone"] = match[2]
	}
	return sql.OpenDB(postgresConnector{stdlib.GetConnector(*config)}), nil
}

type postgresConnector struct{ driver.Connector }

func (c postgresConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &postgresConn{conn.(*stdlib.Conn)}, nil
}

// postgresConn corrects what pgx reports when the connection ends while the
// server works on a statement or a COMMIT of the simple protocol. pgx drops
// that error and reports "conn closed" instead, the error of a statement that
// was never sent. database/sql then sends the statement once more on another
// connection, and everything that relies on the error (IsWriteResultUnknown)
// does the same: a charge counts twice.
type postgresConn struct{ *stdlib.Conn }

// lostAnswer returns the error of something sent on the connection, which was
// closed before or not. When the connection closed meanwhile, an error that
// claims that nothing was sent, or that does not tell, becomes one that leaves
// the result open.
func (c *postgresConn) lostAnswer(ctx context.Context, closedBefore bool, err error) error {
	if err == nil || closedBefore || !c.Conn.Conn().IsClosed() || errors.As(err, new(*pgconn.PgError)) {
		return err
	}
	return fmt.Errorf("the connection was lost before the answer (%v): %w", err, cmp.Or(ctx.Err(), io.ErrUnexpectedEOF))
}

func (c *postgresConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	closedBefore := c.Conn.Conn().IsClosed()
	result, err := c.Conn.ExecContext(ctx, query, args)
	return result, c.lostAnswer(ctx, closedBefore, err)
}

// QueryContext also runs INSERT … RETURNING. database/sql may repeat a SELECT.
func (c *postgresConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	closedBefore := c.Conn.Conn().IsClosed()
	rows, err := c.Conn.QueryContext(ctx, query, args)
	if verb, _, _ := strings.Cut(strings.TrimSpace(query), " "); strings.EqualFold(verb, "SELECT") {
		return rows, err
	}
	return rows, c.lostAnswer(ctx, closedBefore, err)
}

func (c *postgresConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &postgresTx{Tx: tx, ctx: ctx, conn: c}, nil
}

type postgresTx struct {
	driver.Tx
	ctx  context.Context
	conn *postgresConn
}

func (t *postgresTx) Commit() error {
	closedBefore := t.conn.Conn.Conn().IsClosed()
	return t.conn.lostAnswer(t.ctx, closedBefore, t.Tx.Commit())
}
