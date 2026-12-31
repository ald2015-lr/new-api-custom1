package model

import (
	"errors"
	"math"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
)

const (
	BatchUpdateTypeUserQuota = iota
	BatchUpdateTypeTokenQuota
	BatchUpdateTypeUsedQuota
	BatchUpdateTypeChannelUsedQuota
	BatchUpdateTypeRequestCount
	BatchUpdateTypeCount
)

// Aggregate all counters for one database row, including usage and requests.
type batchRow struct{ kind, id int }

// batchDelta is what is queued for a row. That of a token or a channel is a
// quota only.
type batchDelta = batchedUserDeltas

var (
	batchUpdateMu     sync.Mutex
	batchUpdateStores = make(map[batchRow]batchDelta)
	// writingBatch holds the rows taken out of the queue and not yet written, put
	// back or logged. An exit in the middle of a flush logs them.
	writingBatch = make(map[*batchWrite]struct{})
	// batchGeneration counts the flushes that have begun.
	batchGeneration uint64
)

// InitBatchUpdater writes the queued deltas every BatchUpdateInterval. When the
// server stops, SaveUsageDuringShutdown writes them beside it.
func InitBatchUpdater() {
	gopool.Go(func() {
		for range time.Tick(time.Duration(max(1, common.BatchUpdateInterval)) * time.Second) {
			_ = FlushBatchUpdates()
		}
	})
}

func addNewRecord(kind, id, value int) {
	if value == 0 {
		return
	}
	switch kind {
	case BatchUpdateTypeUsedQuota:
		queueBatchDelta(batchRow{BatchUpdateTypeUserQuota, id}, batchDelta{usedQuota: value})
	case BatchUpdateTypeRequestCount:
		queueBatchDelta(batchRow{BatchUpdateTypeUserQuota, id}, batchDelta{requestCount: value})
	default:
		queueBatchDelta(batchRow{kind, id}, batchDelta{quota: value})
	}
}

// addWalletUsageDebitRecord queues a wallet usage debit: the change of the
// balance and the wallet usage (W) that it counts as, which one statement writes.
func addWalletUsageDebitRecord(id int, quota int) {
	queueBatchDelta(batchRow{BatchUpdateTypeUserQuota, id}, batchDelta{quota: -quota, walletSpent: quota, walletUses: 1})
}

// addWalletRefundRecord queues a usage refund of a charge applied at or after
// chargedAt (> 0).
func addWalletRefundRecord(id int, quota int, chargedAt int64) {
	queueBatchDelta(batchRow{BatchUpdateTypeUserQuota, id}, batchDelta{quota: quota, refund: quota, refundAt: int(chargedAt)})
}

func queueBatchDelta(row batchRow, delta batchDelta) {
	batchUpdateMu.Lock()
	defer batchUpdateMu.Unlock()
	mergeBatchDelta(row, delta)
}

// Caller holds batchUpdateMu, including when a failed write rejoins newer usage.
func mergeBatchDelta(row batchRow, delta batchDelta) {
	v := batchUpdateStores[row]
	v.quota = sumBatchDelta(row.kind, row.id, v.quota, delta.quota)
	v.usedQuota = sumBatchDelta(BatchUpdateTypeUsedQuota, row.id, v.usedQuota, delta.usedQuota)
	v.requestCount = sumBatchDelta(BatchUpdateTypeRequestCount, row.id, v.requestCount, delta.requestCount)
	v.walletSpent = sumBatchDelta(row.kind, row.id, v.walletSpent, delta.walletSpent)
	v.walletUses = sumBatchDelta(row.kind, row.id, v.walletUses, delta.walletUses)
	if delta.refund != 0 {
		// A flush books all of a user's refunds by the earliest charge time,
		// which can only make more of them paid balance.
		if v.refund == 0 || delta.refundAt < v.refundAt {
			v.refundAt = delta.refundAt
		}
		v.refund = sumBatchDelta(row.kind, row.id, v.refund, delta.refund)
	}
	batchUpdateStores[row] = v
}

func sumBatchDelta(kind, id, old, value int) int {
	sum := old + value
	if (value > 0 && sum < old) || (value < 0 && sum > old) {
		common.SysError(common.LogText("batch update overflow: type=%d id=%d old=%d value=%d", kind, id, old, value))
		if value > 0 {
			return math.MaxInt
		}
		return math.MinInt
	}
	return sum
}

func RecordExist(err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return false, err
}

func shouldUpdateRedis(fromDB bool, err error) bool {
	return common.RedisEnabled && fromDB && err == nil
}
