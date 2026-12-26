package model

import (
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

// batchFlushMu runs one flush of the batched deltas at a time, so a flush
// returns only after a flush the updater had already started has written its
// deltas too.
var batchFlushMu sync.Mutex

// batchFlushRow is what one flush writes to one row of the database.
type batchFlushRow struct {
	kind  int // BatchUpdateTypeTokenQuota, BatchUpdateTypeChannelUsedQuota, or BatchUpdateTypeUserQuota for all stores of a user
	id    int
	value int
	user  batchedUserDeltas
	sent  bool // its statement may have reached the database; guarded by batchFlushUnfinishedMu
}

// batchFlushUnfinished holds the rows taken out of the stores and not yet
// written, put back or logged. An exit in the middle of a flush logs them. Its
// lock is taken before those of the stores.
var (
	batchFlushUnfinished   = map[*batchFlushRow]struct{}{}
	batchFlushUnfinishedMu sync.Mutex
)

// FlushBatchUpdates writes every batched delta to the database now, as the
// next periodic flush would.
func FlushBatchUpdates() {
	batchUpdate()
}

// batchUpdate writes the batched deltas, each row in one statement: the users
// first, because their rows hold the money, then the tokens and the channels.
// Statements for different rows cannot deadlock, since each one locks its row
// only.
func batchUpdate() {
	batchFlushMu.Lock()
	defer batchFlushMu.Unlock()
	batchFlushUnfinishedMu.Lock()
	rows := takeBatchedRowsLocked()
	batchFlushUnfinishedMu.Unlock()
	if len(rows) == 0 {
		return
	}
	common.SysLog(common.LogText("batch update started"))
	writeBatchFlushRows(rows)
	common.SysLog(common.LogText("batch update finished"))
}

// takeBatchedRowsLocked empties every store under all locks (ascending order),
// so a wallet quota delta and its usage delta can never be split across two
// flushes. The caller holds batchFlushUnfinishedMu.
func takeBatchedRowsLocked() []*batchFlushRow {
	stores := make([]map[int]int, BatchUpdateTypeCount)
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
	}
	for i := range BatchUpdateTypeCount {
		stores[i] = batchUpdateStores[i]
		batchUpdateStores[i] = make(map[int]int)
	}
	for i := BatchUpdateTypeCount - 1; i >= 0; i-- {
		batchUpdateLocks[i].Unlock()
	}
	userIDs := map[int]struct{}{}
	for _, type_ := range batchedUserStores {
		for id := range stores[type_] {
			userIDs[id] = struct{}{}
		}
	}
	rows := make([]*batchFlushRow, 0, len(userIDs)+len(stores[BatchUpdateTypeTokenQuota])+len(stores[BatchUpdateTypeChannelUsedQuota]))
	for _, id := range slices.Sorted(maps.Keys(userIDs)) {
		if deltas := userDeltasOf(stores, id); deltas != (batchedUserDeltas{}) {
			rows = append(rows, &batchFlushRow{kind: BatchUpdateTypeUserQuota, id: id, user: deltas})
		}
	}
	for _, type_ := range []int{BatchUpdateTypeTokenQuota, BatchUpdateTypeChannelUsedQuota} {
		for id, value := range stores[type_] {
			rows = append(rows, &batchFlushRow{kind: type_, id: id, value: value})
		}
	}
	for _, row := range rows {
		batchFlushUnfinished[row] = struct{}{}
	}
	return rows
}

// batchedUserStores are the stores keyed by user id, in ascending lock order.
var batchedUserStores = []int{
	BatchUpdateTypeUserQuota, BatchUpdateTypeUsedQuota, BatchUpdateTypeRequestCount,
	BatchUpdateTypeWalletSpent, BatchUpdateTypeWalletUse, BatchUpdateTypeWalletRefund, BatchUpdateTypeWalletRefundAt,
}

func userDeltasOf(stores []map[int]int, id int) batchedUserDeltas {
	return batchedUserDeltas{
		quota:        stores[BatchUpdateTypeUserQuota][id],
		usedQuota:    stores[BatchUpdateTypeUsedQuota][id],
		requestCount: stores[BatchUpdateTypeRequestCount][id],
		walletSpent:  stores[BatchUpdateTypeWalletSpent][id],
		walletUses:   stores[BatchUpdateTypeWalletUse][id],
		refund:       stores[BatchUpdateTypeWalletRefund][id],
		refundAt:     stores[BatchUpdateTypeWalletRefundAt][id],
	}
}

// flushUserBatchedDeltas writes this process's batched deltas of one user now,
// exactly as the next batch flush would. A wallet grant calls it before its
// transaction, so wallet usage this node queued before the grant is settled
// before the grant exists. The caller must not hold a transaction.
func flushUserBatchedDeltas(userId int) {
	if !common.BatchUpdateEnabled {
		return
	}
	batchFlushUnfinishedMu.Lock()
	lockBatchedUserStores()
	row := &batchFlushRow{kind: BatchUpdateTypeUserQuota, id: userId, user: userDeltasOf(batchUpdateStores, userId)}
	for _, type_ := range batchedUserStores {
		delete(batchUpdateStores[type_], userId)
	}
	unlockBatchedUserStores()
	queued := row.user != (batchedUserDeltas{})
	if queued {
		batchFlushUnfinished[row] = struct{}{}
	}
	batchFlushUnfinishedMu.Unlock()
	if queued {
		writeBatchFlushRows([]*batchFlushRow{row})
	}
}

func lockBatchedUserStores() {
	for _, type_ := range batchedUserStores {
		batchUpdateLocks[type_].Lock()
	}
}

func unlockBatchedUserStores() {
	for _, type_ := range slices.Backward(batchedUserStores) {
		batchUpdateLocks[type_].Unlock()
	}
}

// errBatchFlushEnded is the error of a row that the exit has logged before its
// statement was sent.
var errBatchFlushEnded = errors.New("the server stopped before the row was written")

// startBatchFlushRow marks a row whose statement is sent now.
func startBatchFlushRow(row *batchFlushRow) error {
	batchFlushUnfinishedMu.Lock()
	defer batchFlushUnfinishedMu.Unlock()
	if _, unfinished := batchFlushUnfinished[row]; !unfinished {
		return errBatchFlushEnded
	}
	row.sent = true
	return nil
}

// finishBatchFlushRow ends the flush of a row, whose deltas go back to the
// stores when putBack is set. Rows an exit has already logged stay out.
func finishBatchFlushRow(row *batchFlushRow, putBack bool) {
	batchFlushUnfinishedMu.Lock()
	defer batchFlushUnfinishedMu.Unlock()
	if _, unfinished := batchFlushUnfinished[row]; !unfinished {
		return
	}
	delete(batchFlushUnfinished, row)
	if putBack {
		row.putBack()
	}
}

// writeBatchFlushRows writes rows and settles each of them. A statement that
// certainly did not run gives its deltas back to the stores for the next
// flush. One with an unknown result is not repeated, because it may have
// counted: its deltas are logged for the operator.
func writeBatchFlushRows(rows []*batchFlushRow) {
	untried, err := writeEach(rows, func(db *gorm.DB, row *batchFlushRow) error {
		if err := startBatchFlushRow(row); err != nil {
			return err
		}
		return row.write(db)
	}, func(row *batchFlushRow, err error) {
		if err == nil || errors.Is(err, errBatchFlushEnded) {
			finishBatchFlushRow(row, false)
			return
		}
		if !IsWriteResultUnknown(err) {
			common.SysError(common.LogText("batch update: not written and kept for the next flush: %s: %v", row, err))
			finishBatchFlushRow(row, true)
			return
		}
		common.SysError(common.LogText("batch update: the connection was lost during a write, it is not known whether it counted and it is not written again, please check: %s: %v", row, err))
		finishBatchFlushRow(row, false)
	})
	if len(untried) == 0 {
		return
	}
	for _, row := range untried {
		finishBatchFlushRow(row, true)
	}
	common.SysError(common.LogText("batch update: the database cannot be reached, %d rows are kept for the next flush: %v", len(untried), err))
}

func (r *batchFlushRow) write(db *gorm.DB) error {
	switch r.kind {
	case BatchUpdateTypeTokenQuota:
		return db.Model(&Token{}).Where("id = ?", r.id).Updates(map[string]any{
			"remain_quota":  gorm.Expr("remain_quota + ?", r.value),
			"used_quota":    gorm.Expr("used_quota - ?", r.value),
			"accessed_time": common.GetTimestamp(),
		}).Error
	case BatchUpdateTypeChannelUsedQuota:
		return db.Model(&Channel{}).Where("id = ?", r.id).Update("used_quota", gorm.Expr("used_quota + ?", r.value)).Error
	default:
		return updateUserQuotaUsedQuotaAndRequestCount(db, r.id, r.user)
	}
}

func (r *batchFlushRow) putBack() {
	if r.kind != BatchUpdateTypeUserQuota {
		addNewRecord(r.kind, r.id, r.value)
		return
	}
	lockBatchedUserStores()
	defer unlockBatchedUserStores()
	for _, delta := range []struct{ type_, value int }{
		{BatchUpdateTypeUserQuota, r.user.quota},
		{BatchUpdateTypeUsedQuota, r.user.usedQuota},
		{BatchUpdateTypeRequestCount, r.user.requestCount},
		{BatchUpdateTypeWalletSpent, r.user.walletSpent},
		{BatchUpdateTypeWalletUse, r.user.walletUses},
		{BatchUpdateTypeWalletRefund, r.user.refund},
	} {
		if delta.value != 0 {
			addLocked(delta.type_, r.id, delta.value)
		}
	}
	if r.user.refund != 0 {
		keepEarliestRefundLocked(r.id, r.user.refundAt)
	}
}

// String names the row and its amounts for the operator.
func (r *batchFlushRow) String() string {
	switch r.kind {
	case BatchUpdateTypeTokenQuota:
		return common.LogText("token %d: remaining quota %+d", r.id, r.value)
	case BatchUpdateTypeChannelUsedQuota:
		return common.LogText("channel %d: used quota %+d", r.id, r.value)
	default:
		return common.LogText("user %d: balance %+d, used quota %+d, requests %+d, wallet usage %+d, wallet refunds %d",
			r.id, r.user.quota, r.user.usedQuota, r.user.requestCount, r.user.walletSpent, r.user.refund)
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
