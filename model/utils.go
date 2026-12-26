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
	// BatchUpdateTypeWalletSpent holds the wallet usage debits (W) per user and
	// BatchUpdateTypeWalletUse their number; BatchUpdateTypeWalletRefund holds
	// the usage refunds with a known charge time and BatchUpdateTypeWalletRefundAt
	// the earliest of those charge times (a minimum, not a sum). They are only
	// written together with the matching quota delta, by addWalletUsageDebitRecord
	// and addWalletRefundRecord.
	BatchUpdateTypeWalletSpent
	BatchUpdateTypeWalletUse
	BatchUpdateTypeWalletRefund
	BatchUpdateTypeWalletRefundAt
	BatchUpdateTypeCount // if you add a new type, you need to add a new map and a new lock
)

var batchUpdateStores []map[int]int
var batchUpdateLocks []sync.Mutex

func init() {
	for range BatchUpdateTypeCount {
		batchUpdateStores = append(batchUpdateStores, make(map[int]int))
		batchUpdateLocks = append(batchUpdateLocks, sync.Mutex{})
	}
}

func InitBatchUpdater() {
	gopool.Go(func() {
		for {
			time.Sleep(time.Duration(common.BatchUpdateInterval) * time.Second)
			batchUpdate()
		}
	})
}

func addNewRecord(type_ int, id int, value int) {
	batchUpdateLocks[type_].Lock()
	defer batchUpdateLocks[type_].Unlock()
	addLocked(type_, id, value)
}

// addWalletUsageDebitRecord queues a wallet usage debit so that the quota
// delta and its usage delta always land in the same flush. Locks are taken in
// ascending store order, the same order batchUpdate uses.
func addWalletUsageDebitRecord(id int, quota int) {
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	batchUpdateLocks[BatchUpdateTypeWalletSpent].Lock()
	batchUpdateLocks[BatchUpdateTypeWalletUse].Lock()
	defer batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
	defer batchUpdateLocks[BatchUpdateTypeWalletSpent].Unlock()
	defer batchUpdateLocks[BatchUpdateTypeWalletUse].Unlock()
	addLocked(BatchUpdateTypeUserQuota, id, -quota)
	addLocked(BatchUpdateTypeWalletSpent, id, quota)
	addLocked(BatchUpdateTypeWalletUse, id, 1)
}

// addWalletRefundRecord queues a usage refund of a charge applied at or after
// chargedAt (> 0). The flush books all of a user's refunds by the earliest
// charge time, which can only make more of them paid balance.
func addWalletRefundRecord(id int, quota int, chargedAt int64) {
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	batchUpdateLocks[BatchUpdateTypeWalletRefund].Lock()
	batchUpdateLocks[BatchUpdateTypeWalletRefundAt].Lock()
	defer batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
	defer batchUpdateLocks[BatchUpdateTypeWalletRefund].Unlock()
	defer batchUpdateLocks[BatchUpdateTypeWalletRefundAt].Unlock()
	addLocked(BatchUpdateTypeUserQuota, id, quota)
	addLocked(BatchUpdateTypeWalletRefund, id, quota)
	keepEarliestRefundLocked(id, int(chargedAt))
}

// keepEarliestRefundLocked lowers the charge time of a user's queued refunds
// to chargedAt. The caller holds the store's lock.
func keepEarliestRefundLocked(id int, chargedAt int) {
	earliest := batchUpdateStores[BatchUpdateTypeWalletRefundAt]
	if at, ok := earliest[id]; !ok || chargedAt < at {
		earliest[id] = chargedAt
	}
}

// addLocked adds value to a store entry with overflow saturation. The caller
// holds the store's lock.
func addLocked(type_ int, id int, value int) {
	old, ok := batchUpdateStores[type_][id]
	if !ok {
		batchUpdateStores[type_][id] = value
		return
	}

	sum := old + value
	if (value > 0 && sum < old) || (value < 0 && sum > old) {
		common.SysError(common.LogText("batch update overflow: type=%d id=%d old=%d value=%d", type_, id, old, value))
		if value > 0 {
			sum = math.MaxInt
		} else {
			sum = math.MinInt
		}
	}
	batchUpdateStores[type_][id] = sum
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
