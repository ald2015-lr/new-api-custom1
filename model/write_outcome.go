package model

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	sqlitedriver "github.com/glebarez/go-sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// A write to a database behind a network fails in one of two ways. Either the
// failure shows that nothing was changed; then the write may run again. Or the
// connection was lost after the statement was sent, and nobody can tell from
// here whether it took effect: running it again could count an amount twice.

const writeAttempts = 3

// writeRepeatPause is the pause before the second attempt of a write; the one
// before the third is twice as long.
var writeRepeatPause = 200 * time.Millisecond

// undoneTransactionError is a write that left nothing behind although its
// connection was lost: the loss came before COMMIT was sent, and the server
// undoes such a transaction, or a look at the database showed it.
type undoneTransactionError struct{ error }

func (e undoneTransactionError) Unwrap() error { return e.error }

// transact runs fn in a transaction. Unlike with DB.Transaction, the error
// tells whether a lost connection leaves the result open: only when the COMMIT
// had been sent does IsWriteResultUnknown report true. A single statement needs
// it as much as several do: gorm sends START TRANSACTION before and COMMIT after
// it, and a pooled connection that died unnoticed fails at the first of them.
func transact(fn func(tx *gorm.DB) error) error {
	return transactOn(DB, fn)
}

func transactOn(db *gorm.DB, fn func(tx *gorm.DB) error) error {
	commitSent := false
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := fn(tx); err != nil {
			return err
		}
		commitSent = true
		return nil
	})
	if !commitSent && IsWriteResultUnknown(err) {
		return undoneTransactionError{err}
	}
	return err
}

// repeatTransaction runs fn in a transaction, and up to two times more like
// RepeatFailedWrite. fn must not leave anything behind outside tx.
func repeatTransaction(fn func(tx *gorm.DB) error) error {
	return RepeatFailedWrite(func() error { return transact(fn) })
}

// RepeatFailedWrite runs write, and up to two times more as long as it fails
// with an error that shows that nothing was changed and that may be gone a
// moment later: a deadlock, a lock timeout, no connection. A write whose result
// is unknown is never run again.
func RepeatFailedWrite(write func() error) error {
	for attempt := 1; ; attempt++ {
		err := write()
		if err == nil || attempt == writeAttempts || !writeMayBeRepeated(err) {
			return err
		}
		time.Sleep(time.Duration(attempt) * writeRepeatPause)
	}
}

// IsWriteResultUnknown reports whether err leaves open whether the write took
// effect: the connection was lost while its answer was outstanding.
func IsWriteResultUnknown(err error) bool {
	if err == nil || writeNeverSent(err) || errors.As(err, new(undoneTransactionError)) {
		return false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		// Server shutting down, statement interrupted, error during COMMIT,
		// connection killed.
		return slices.Contains([]uint16{1053, 1317, 1180, 1927}, mysqlErr.Number)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return slices.Contains([]string{"57P01", "57P02", "40003", "08006", "08007"}, pgErr.Code)
	}
	return connectionLost(err)
}

// IsDatabaseFailure reports whether err comes from the database or the way to
// it, and not from the data: a missing row or a refused amount stays as it is,
// a failed database may answer later.
func IsDatabaseFailure(err error) bool {
	return writeNeverSent(err) || connectionLost(err) ||
		errors.As(err, new(*mysql.MySQLError)) || errors.As(err, new(*pgconn.PgError)) || errors.As(err, new(*sqlitedriver.Error))
}

func writeMayBeRepeated(err error) bool {
	if writeNeverSent(err) || errors.As(err, new(undoneTransactionError)) {
		return true
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		// Too many connections (of all, of this user), lock wait timeout,
		// deadlock, server read-only for the moment (failover).
		return slices.Contains([]uint16{1040, 1203, 1205, 1213, 1290, 1836}, mysqlErr.Number)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return slices.Contains([]string{"40001", "40P01", "55P03", "53300", "57P03", "25006"}, pgErr.Code)
	}
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) {
		primary := sqliteErr.Code() & 0xff
		return primary == 5 || primary == 6 // busy, locked
	}
	return false
}

// takenUniqueIndex reports whether err means that a unique value exists already,
// and names the index or column.
func takenUniqueIndex(err error) (index string, taken bool) {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		// Duplicate entry 'value' for key 'table.index'
		return mysqlErr.Message[max(strings.LastIndex(mysqlErr.Message, "for key"), 0):], mysqlErr.Number == 1062
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName, pgErr.Code == "23505"
	}
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) {
		// UNIQUE constraint failed: table.column
		return sqliteErr.Error(), sqliteErr.Code() == 2067 || sqliteErr.Code() == 1555
	}
	return "", false
}

// writeNeverSent reports whether err is about getting a connection.
func writeNeverSent(err error) bool {
	if errors.Is(err, driver.ErrBadConn) {
		return true
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	var netErr *net.OpError
	return errors.As(err, &netErr) && netErr.Op == "dial"
}

func connectionLost(err error) bool {
	for _, lost := range []error{
		mysql.ErrInvalidConn, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, context.DeadlineExceeded, context.Canceled,
	} {
		if errors.Is(err, lost) {
			return true
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}
