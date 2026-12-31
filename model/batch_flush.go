package model

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const (
	// parallelWriters is how many rows writeEach writes at the same time. The
	// database is a network round trip away, which is nearly all of the time a
	// row takes.
	parallelWriters = 8
	// connectLimit bounds the search for a connection that answers, and
	// answerLimit the wait for one of them.
	connectLimit = 12 * time.Second
	answerLimit  = 3 * time.Second
)

// batchWrite is what one flush writes to one row of the database.
type batchWrite struct {
	batchRow
	delta batchDelta
	sent  bool // its statement may have reached the database; guarded by batchUpdateMu
}

// FlushBatchUpdates writes every queued delta to the database now, each row in
// one statement: the users first, because their rows hold the money, then the
// tokens and the channels. Statements for different rows cannot deadlock, since
// each one locks its row only. A flush that runs already does not hold it up.
// The error is that of the rows it did not write, which are logged.
func FlushBatchUpdates() error {
	batchUpdateMu.Lock()
	writes := takeBatchLocked()
	batchUpdateMu.Unlock()
	if len(writes) == 0 {
		return nil
	}
	common.SysLog(common.LogText("batch update started"))
	err := writeBatch(writes)
	common.SysLog(common.LogText("batch update finished"))
	return err
}

// takeBatchLocked moves the whole queue to writingBatch. The caller holds
// batchUpdateMu.
func takeBatchLocked() []*batchWrite {
	rows := slices.SortedFunc(maps.Keys(batchUpdateStores), func(a, b batchRow) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id))
	})
	writes := make([]*batchWrite, 0, len(rows))
	for _, row := range rows {
		if write := takeBatchRowLocked(row); write != nil {
			writes = append(writes, write)
		}
	}
	return writes
}

// takeBatchRowLocked moves what is queued for one row to writingBatch. It
// returns nil when there is nothing to write.
func takeBatchRowLocked(row batchRow) *batchWrite {
	delta, queued := batchUpdateStores[row]
	delete(batchUpdateStores, row)
	if !queued || row.kind == BatchUpdateTypeUserQuota && delta == (batchDelta{}) {
		return nil
	}
	write := &batchWrite{batchRow: row, delta: delta}
	if writingBatch == nil {
		writingBatch = make(map[*batchWrite]struct{})
	}
	writingBatch[write] = struct{}{}
	batchGeneration++
	return write
}

// flushUserBatchedDeltas writes this process's queued deltas of one user now,
// exactly as the next batch flush would. A wallet grant calls it before its
// transaction, so wallet usage this node queued before the grant is settled
// before the grant exists. That holds for usage a flush is just writing, too: it
// waits for that, for as long as a database that answers takes. The caller must
// not hold a transaction.
func flushUserBatchedDeltas(userId int) {
	if !common.BatchUpdateEnabled {
		return
	}
	for deadline := time.Now().Add(connectLimit); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, writing, _ := batchedUserQuota(userId); !writing {
			break
		}
	}
	batchUpdateMu.Lock()
	write := takeBatchRowLocked(batchRow{BatchUpdateTypeUserQuota, userId})
	batchUpdateMu.Unlock()
	if write != nil {
		_ = writeBatch([]*batchWrite{write})
	}
}

// batchedUserQuota returns the balance change of a user that waits for the next
// flush, and whether a flush is writing one now. generation is another one
// after each flush that has begun.
func batchedUserQuota(userId int) (queued int, writing bool, generation uint64) {
	row := batchRow{BatchUpdateTypeUserQuota, userId}
	batchUpdateMu.Lock()
	defer batchUpdateMu.Unlock()
	for write := range writingBatch {
		writing = writing || write.batchRow == row && write.delta.quota != 0
	}
	return batchUpdateStores[row].quota, writing, batchGeneration
}

// errBatchFlushEnded is the error of a row that the exit has logged before its
// statement was sent.
var errBatchFlushEnded = errors.New("the server stopped before the row was written")

// start marks a row whose statement is sent now.
func (w *batchWrite) start() error {
	batchUpdateMu.Lock()
	defer batchUpdateMu.Unlock()
	if _, open := writingBatch[w]; !open {
		return errBatchFlushEnded
	}
	w.sent = true
	return nil
}

// finish ends the write of a row, whose deltas go back to the queue when
// putBack is set. Rows an exit has already logged stay out.
func (w *batchWrite) finish(putBack bool) {
	batchUpdateMu.Lock()
	defer batchUpdateMu.Unlock()
	if _, open := writingBatch[w]; !open {
		return
	}
	delete(writingBatch, w)
	if putBack {
		mergeBatchDelta(w.batchRow, w.delta)
	}
}

// writeBatch writes rows and settles each of them. A statement that certainly
// did not run gives its deltas back to the queue for the next flush. One with
// an unknown result is not repeated, because it may have counted: its deltas
// are logged for the operator.
func writeBatch(writes []*batchWrite) error {
	var (
		failures   []error
		failuresMu sync.Mutex
	)
	untried, unreachable := writeEach(writes, func(db *gorm.DB, w *batchWrite) error {
		if err := w.start(); err != nil {
			return err
		}
		return w.write(db)
	}, func(w *batchWrite, err error) {
		if err == nil || errors.Is(err, errBatchFlushEnded) {
			w.finish(false)
			return
		}
		failuresMu.Lock()
		failures = append(failures, err)
		failuresMu.Unlock()
		if !IsWriteResultUnknown(err) {
			common.SysError(common.LogText("batch update: not written and kept for the next flush: %s: %v", w, loggedError(err)))
			w.finish(true)
			return
		}
		common.SysError(common.LogText("batch update: the connection was lost during a write, it is not known whether it counted and it is not written again, please check: %s: %v", w, loggedError(err)))
		w.finish(false)
	})
	if len(untried) > 0 {
		for _, w := range untried {
			w.finish(true)
		}
		common.SysError(common.LogText("batch update: the database cannot be reached, %d rows are kept for the next flush: %v", len(untried), loggedError(unreachable)))
		failures = append(failures, unreachable)
	}
	return errors.Join(failures...)
}

func (w *batchWrite) write(db *gorm.DB) error {
	switch w.kind {
	case BatchUpdateTypeTokenQuota:
		// Unscoped: a token deleted during a request still pays for it.
		return db.Unscoped().Model(&Token{}).Where("id = ?", w.id).Updates(map[string]any{
			"remain_quota":  gorm.Expr("remain_quota + ?", w.delta.quota),
			"used_quota":    gorm.Expr("used_quota - ?", w.delta.quota),
			"accessed_time": common.GetTimestamp(),
		}).Error
	case BatchUpdateTypeChannelUsedQuota:
		return db.Model(&Channel{}).Where("id = ?", w.id).Update("used_quota", gorm.Expr("used_quota + ?", w.delta.quota)).Error
	default:
		return updateUserQuotaUsedQuotaAndRequestCount(db, w.id, w.delta)
	}
}

// String names the row and its amounts for the operator.
func (w *batchWrite) String() string {
	switch w.kind {
	case BatchUpdateTypeTokenQuota:
		return common.LogText("token %d: remaining quota %+d", w.id, w.delta.quota)
	case BatchUpdateTypeChannelUsedQuota:
		return common.LogText("channel %d: used quota %+d", w.id, w.delta.quota)
	default:
		return common.LogText("user %d: balance %+d, used quota %+d, requests %+d, wallet usage %+d, wallet refunds %d",
			w.id, w.delta.quota, w.delta.usedQuota, w.delta.requestCount, w.delta.walletSpent, w.delta.refund)
	}
}

// writeEach calls write for every row, up to parallelWriters at a time, and
// then settled with its error, from several goroutines at once. write gets a
// connection of its own that has just answered and carries no default
// transaction, so a statement is one round trip and is hardly ever sent into a
// connection that is already lost. When no connection answers, writeEach stops
// and returns the rows it did not try, with the error.
func writeEach[T any](rows []T, write func(db *gorm.DB, row T) error, settled func(row T, err error)) (untried []T, unreachable error) {
	if len(rows) == 0 {
		return nil, nil
	}
	pool, err := DB.DB()
	if err != nil {
		return rows, err
	}
	writers := min(parallelWriters, len(rows))
	if limit := pool.Stats().MaxOpenConnections; limit > 0 {
		writers = min(writers, max(limit/2, 1)) // the requests need connections too
	}
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		writers = 1 // it takes one writer at a time
	}
	var (
		next    atomic.Int64
		failed  sync.Once
		stopped atomic.Bool
		wg      sync.WaitGroup
	)
	for range writers {
		wg.Go(func() {
			var conn *sql.Conn
			defer func() {
				if conn != nil {
					_ = conn.Close()
				}
			}()
			for !stopped.Load() && next.Load() < int64(len(rows)) {
				if conn == nil {
					var err error
					if conn, err = answeringConnection(pool); err != nil {
						failed.Do(func() { unreachable = err })
						stopped.Store(true)
						return
					}
				}
				i := next.Add(1) - 1
				if i >= int64(len(rows)) {
					return
				}
				err := write(onConnection(conn), rows[i])
				settled(rows[i], err)
				if err != nil {
					_ = conn.Close()
					conn = nil
				}
			}
		})
	}
	wg.Wait()
	return rows[min(next.Load(), int64(len(rows))):], unreachable
}

// answeringConnection takes a connection from the pool that answers a ping.
func answeringConnection(pool *sql.DB) (*sql.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), connectLimit)
	defer cancel()
	for {
		conn, err := pool.Conn(ctx)
		if err != nil {
			return nil, err
		}
		pingCtx, cancelPing := context.WithTimeout(ctx, answerLimit)
		err = conn.PingContext(pingCtx)
		cancelPing()
		if err == nil {
			return conn, nil
		}
		// Out of the pool with it, whatever the driver thinks of it.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), err)
		}
	}
}

// onConnection is DB on one connection, without GORM's default transaction and
// prepared statements.
func onConnection(conn *sql.Conn) *gorm.DB {
	db := DB.Session(&gorm.Session{NewDB: true, Context: context.Background(), SkipDefaultTransaction: true})
	db.Statement.ConnPool = conn
	return db
}
