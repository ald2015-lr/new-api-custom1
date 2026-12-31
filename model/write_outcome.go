package model

import (
	"context"
	"database/sql"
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
// undoes such a transaction, or a look at the database showed it. A read that
// failed is one too.
type undoneTransactionError struct{ error }

func (e undoneTransactionError) Unwrap() error { return e.error }

// nothingWritten marks err, the failure of a read next to a write, so that
// IsWriteResultUnknown does not take it for that of the write.
func nothingWritten(err error) error {
	if IsWriteResultUnknown(err) {
		return undoneTransactionError{err}
	}
	return err
}

// errNothingToCommit ends a transaction that changed nothing, which is no error.
// It is rolled back, so a connection lost at its end leaves nothing open.
var errNothingToCommit = errors.New("nothing to commit")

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
	if errors.Is(err, errNothingToCommit) {
		return nil
	}
	if !commitSent {
		return nothingWritten(err)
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
// effect: the connection was lost while its answer was outstanding, or the
// answer does not tell. Every other error means that nothing was changed.
//
// err is that of one writing statement outside a transaction or that of transact.
// The error of DB.Transaction does not tell whether COMMIT had been sent, and that
// of a read goes through nothingWritten first.
func IsWriteResultUnknown(err error) bool {
	if err == nil || writeNeverSent(err) || errors.As(err, new(undoneTransactionError)) {
		return false
	}
	if connectionLost(err) {
		return true
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		switch mysqlErr.Number {
		case 1105, // no cause given; proxies in front of the server use it for anything
			1152, 1158, 1159, 1160, 1161, 1184, // the server lost a connection
			1180, // error during COMMIT
			1317: // statement interrupted
			return true
		}
		// The errors of the server itself are below 2000 and from 3000 on. A
		// proxy reports the loss of its own connection to the server with a
		// client error, 2000 to 2999, or a number of its own.
		return mysqlErr.Number >= 2000 && mysqlErr.Number < 3000 || mysqlErr.Number >= 5000
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "40003" // statement completion unknown
	}
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) {
		// SQL error, busy, locked, read-only, full, cannot open, constraint. The
		// others are about reading and writing the file.
		return !slices.Contains([]int{1, 5, 6, 8, 13, 14, 19}, sqliteErr.Code()&0xff)
	}
	return false
}

// IsDatabaseFailure reports whether err comes from the database or the way to
// it, and not from the data: a missing row or a refused amount stays as it is,
// a failed database may answer later.
func IsDatabaseFailure(err error) bool {
	return databaseUnreachable(err) || errors.As(err, new(*databaseError)) ||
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

// IsUniqueConflict reports whether err means that a unique value exists already.
func IsUniqueConflict(err error) bool {
	_, taken := takenUniqueIndex(err)
	return taken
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

// databaseUnreachable reports whether err says that the connection to the
// database broke or could not be opened, and nothing about the statement.
func databaseUnreachable(err error) bool {
	return writeNeverSent(err) || connectionLost(err)
}

// writeNeverSent reports whether err is about getting a connection, or about one
// that was found closed before the statement was sent. For MySQL mysqlConnector
// marks every failure to connect with a dial error; for pgx postgresConn sees to
// it that an error that claims this is right.
func writeNeverSent(err error) bool {
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || pgconn.SafeToRetry(err) ||
		errors.As(err, new(*pgconn.ConnectError)) {
		return true
	}
	var netErr *net.OpError
	return errors.As(err, &netErr) && netErr.Op == "dial"
}

// connectionLost reports whether the connection broke after the statement was
// sent, or the wait for the answer ended.
func connectionLost(err error) bool {
	for _, lost := range []error{
		mysql.ErrInvalidConn, mysql.ErrMalformPkt, mysql.ErrPktSync, mysql.ErrPktSyncMul,
		io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, context.DeadlineExceeded, context.Canceled,
	} {
		if errors.Is(err, lost) {
			return true
		}
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1053 || mysqlErr.Number == 1927 // server shutting down, connection killed
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Connection failure; ended by the administrator or by a crash.
		return strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "57P01" || pgErr.Code == "57P02"
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}
