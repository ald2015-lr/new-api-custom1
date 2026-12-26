package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	sqlitedriver "github.com/glebarez/go-sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const (
	saveAttempts = 3
	// saveAttemptLimit bounds one attempt of a save, so that a connection that
	// hangs or a row somebody else holds costs one attempt and not the save:
	// all attempts together end before a proxy gives up after 60 seconds.
	saveAttemptLimit = 15 * time.Second
	saveLookLimit    = 4 * time.Second
)

// saveRetryPause waits before attempt runs again; two saves that got in each
// other's way must not meet again.
var saveRetryPause = func(attempt int) {
	time.Sleep(time.Duration(attempt) * time.Duration(50+rand.Intn(200)) * time.Millisecond)
}

// runSave stores one save completely or not at all, in one transaction, and
// tells which: nil means that it is stored, an error that it is not. (One
// error says that nobody knows: the connection dropped during COMMIT and the
// database could not be asked afterwards.)
//
// save does everything the save reads and writes on tx. It runs again, up to
// saveAttempts times, after a deadlock, a lock wait timeout and a connection
// that dropped or hung, so it must set every variable it fills in anew, change
// nothing in memory and wait for nothing but the database.
//
// stored tells on db whether an earlier attempt is in the database. It is
// asked when the connection dropped during COMMIT, which may have arrived or
// may still arrive. A save that repeating would store twice must therefore
// write something that can exist only once, such as a row with a unique id made
// before runSave: then the attempt that is too many fails, and stored finds
// the first.
//
// The statements of save go out without GORM's prepared statements: prepared
// inside a transaction they cost one more round trip each time. ctx ends the
// save early; a save an administrator waits for passes one that does not end.
func runSave(ctx context.Context, save func(tx *gorm.DB) error, stored func(db *gorm.DB) (bool, error)) error {
	unanswered := false
	for attempt := 1; ; attempt++ {
		committing, err := trySave(ctx, save)
		if err == nil {
			return nil
		}
		dropped := connectionDropped(err)
		if unanswered = unanswered || committing && dropped; unanswered {
			found, lookErr := lookForSave(stored)
			if found {
				return nil
			}
			if lookErr != nil {
				return saveUncertain(err)
			}
		}
		if !unanswered && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		if !dropped && !repeatAfterServerError(err) || !unanswered && ctx.Err() != nil {
			return err
		}
		if attempt == saveAttempts {
			if unanswered {
				return saveUncertain(err)
			}
			return fmt.Errorf("%w (%w)", common.NewMessage("The database was busy or did not answer. Nothing was saved, please try again"), err)
		}
		common.SysLog(common.LogText("a save is tried again after a database error (attempt %d of %d): %v", attempt, saveAttempts, sanitizeDBError(err)))
		saveRetryPause(attempt)
	}
}

func saveUncertain(err error) error {
	return fmt.Errorf("%w (%w)", common.NewMessage("The database connection dropped while saving and it is not known whether the change was stored. Reload before you try again"), err)
}

// trySave runs save in one transaction. committing tells that the error, if
// any, is that of the COMMIT.
func trySave(ctx context.Context, save func(tx *gorm.DB) error) (committing bool, err error) {
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, saveAttemptLimit)
		defer cancel()
	}
	tx := unprepared(ctx).Begin()
	if tx.Error != nil {
		return false, tx.Error
	}
	defer func() {
		if !committing {
			tx.Rollback()
		}
	}()
	if err := save(tx); err != nil {
		return false, err
	}
	committing = true
	return committing, tx.Commit().Error
}

// lookForSave asks stored on another connection, more than once: the
// connection that dropped is often not the only one.
func lookForSave(stored func(db *gorm.DB) (bool, error)) (bool, error) {
	if stored == nil {
		return false, errors.New("no way to look for the save")
	}
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), saveLookLimit)
		found, err := stored(unprepared(ctx))
		cancel()
		if err == nil || attempt == saveAttempts {
			return found && err == nil, err
		}
		saveRetryPause(attempt)
	}
}

// unprepared is DB without GORM's prepared statements and default transaction.
// The statements in the database's text protocol take one round trip each
// (on MySQL with interpolateParams, which chooseDB sets).
func unprepared(ctx context.Context) *gorm.DB {
	db := DB.Session(&gorm.Session{NewDB: true, Context: ctx, SkipDefaultTransaction: true})
	if prepared, ok := db.Statement.ConnPool.(*gorm.PreparedStmtDB); ok {
		db.Statement.ConnPool = prepared.ConnPool
	}
	return db
}

// autocommit is db for one statement that needs no transaction: GORM wraps
// every write in one of its own, four round trips instead of one, and the rows
// stay locked in between. Not for ClickHouse, which has no transactions to
// save and its own insert path.
func autocommit(db *gorm.DB) *gorm.DB {
	return db.Session(&gorm.Session{SkipDefaultTransaction: true})
}

// repeatAfterServerError tells a database error after which the same
// transaction can succeed: a deadlock, a lock or serialization conflict, or a
// server that is restarting.
func repeatAfterServerError(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		switch mysqlErr.Number {
		case 1205, 1213, 1053: // lock wait timeout, deadlock, shutdown in progress
			return true
		}
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01", "55P03", "57P01", "57P02", "57P03":
			return true
		}
		return strings.HasPrefix(pgErr.Code, "08")
	}
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) {
		primary := sqliteErr.Code() & 0xff
		return primary == 5 || primary == 6 // busy, locked
	}
	return false
}

// connectionDropped tells an error of the connection, not of the database: it
// closed, or gave no answer within the limit of the attempt.
func connectionDropped(err error) bool {
	for _, dropped := range []error{
		driver.ErrBadConn, mysql.ErrInvalidConn, sql.ErrConnDone, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed,
		context.DeadlineExceeded, sql.ErrTxDone,
	} {
		if errors.Is(err, dropped) {
			return true
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr) || pgconn.SafeToRetry(err)
}
