package model

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"

	sqlitedriver "github.com/glebarez/go-sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// notAppliedError is the error of a transaction that failed before its COMMIT
// was sent: whatever the cause, the database keeps nothing of it.
type notAppliedError struct{ err error }

func (e *notAppliedError) Error() string { return e.err.Error() }

func (e *notAppliedError) Unwrap() error { return e.err }

// inTransaction is db.Transaction whose error tells whether COMMIT was sent. Only
// then can the changes be in the database in spite of the error; every other
// error is a notAppliedError.
func inTransaction(db *gorm.DB, change func(tx *gorm.DB) error) error {
	committing := false
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := change(tx); err != nil {
			return err
		}
		committing = true
		return nil
	})
	if err != nil && !committing {
		return &notAppliedError{err}
	}
	return err
}

// certainlyNotApplied reports whether a write that failed with err changed
// nothing: the database refused it, or it was never sent. Such a write may be
// repeated. Everything else, above all a connection that was lost while it
// waited for the answer, has an unknown result: the write may be in the
// database, or arrive there later, so repeating it could count it twice.
//
// err is that of one statement outside a transaction, or that of inTransaction.
func certainlyNotApplied(err error) bool {
	if notApplied := (*notAppliedError)(nil); errors.As(err, &notApplied) {
		return true
	}
	// Both drivers report ErrBadConn for a statement they never sent; for pgx
	// postgresConn sees to that.
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, mysql.ErrPktTooLarge) || pgconn.SafeToRetry(err) ||
		errors.As(err, new(*pgconn.ConnectError)) {
		return true
	}
	if mysqlErr := (*mysql.MySQLError)(nil); errors.As(err, &mysqlErr) {
		switch mysqlErr.Number {
		case 1105, // no cause given; proxies in front of the server use it for anything
			1152, 1158, 1159, 1160, 1161, 1184, // the server lost a connection
			1180: // error during COMMIT
			return false
		}
		// The errors of the server itself. A proxy reports the loss of its own
		// connection to the server with a client error, 2000 to 2999.
		return mysqlErr.Number < 2000 || mysqlErr.Number >= 3000 && mysqlErr.Number < 5000
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		return !strings.HasPrefix(pgErr.Code, "08") && pgErr.Code != "40003"
	}
	if sqliteErr := (*sqlitedriver.Error)(nil); errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case 1, 5, 6, 8, 13, 14, 19: // SQL error, busy, locked, read-only, full, cannot open, constraint
			return true
		}
		return false
	}
	if dnsErr := (*net.DNSError)(nil); errors.As(err, &dnsErr) {
		return true
	}
	netErr := (*net.OpError)(nil)
	return errors.As(err, &netErr) && netErr.Op == "dial"
}

// lockConflict reports whether the database ended a transaction because it and
// another one waited for each other. The same transaction succeeds when it runs
// again.
func lockConflict(err error) bool {
	if mysqlErr := (*mysql.MySQLError)(nil); errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1213
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		return pgErr.Code == "40P01" || pgErr.Code == "40001"
	}
	return false
}

// databaseConnectionLost reports whether err says that the connection to the database
// broke or could not be opened, and nothing about the statement.
func databaseConnectionLost(err error) bool {
	for _, lost := range []error{driver.ErrBadConn, mysql.ErrInvalidConn, sql.ErrConnDone, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed} {
		if errors.Is(err, lost) {
			return true
		}
	}
	if mysqlErr := (*mysql.MySQLError)(nil); errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1053 // the server shuts down
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "57P") || strings.HasPrefix(pgErr.Code, "08")
	}
	netErr := net.Error(nil)
	return pgconn.SafeToRetry(err) || errors.As(err, &netErr)
}
