package model

import (
	"time"

	"github.com/QuantumNous/new-api/common"
)

// shutdownSaveInterval is the pause between two saves while the server waits
// for its last requests.
var shutdownSaveInterval = 2 * time.Second

// SaveUsageDuringShutdown writes what exists only in this process, the batched
// usage of users, tokens and channels, that of limited channels and the
// dashboard data: at once, then every shutdownSaveInterval, because the last
// answers can take longer than the time the process is given to stop.
//
// finish is called when no request runs any more. It saves the rest, for at
// most limit, and logs every amount that did not reach the database.
func SaveUsageDuringShutdown() (finish func(limit time.Duration)) {
	interval, ended, saved := shutdownSaveInterval, make(chan struct{}), make(chan struct{})
	go func() {
		defer close(saved)
		for last := false; ; {
			saveUsageNow()
			if last && !usageUnsaved() {
				return
			}
			if last {
				time.Sleep(interval)
				continue
			}
			select {
			case <-ended:
				last = true
			case <-time.After(interval):
			}
		}
	}()
	return func(limit time.Duration) {
		close(ended)
		select {
		case <-saved:
		case <-time.After(limit):
		}
		logUnsavedUsage()
	}
}

func saveUsageNow() {
	FlushBatchUpdates()
	FlushChannelQuotaLimitUsage()
	CacheQuotaDataLock.Lock()
	dashboard := len(CacheQuotaData)
	CacheQuotaDataLock.Unlock()
	if dashboard > 0 {
		SaveQuotaDataCache()
	}
}

func usageUnsaved() bool {
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
		queued := len(batchUpdateStores[i])
		batchUpdateLocks[i].Unlock()
		if queued > 0 {
			return true
		}
	}
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	return len(channelQuotaPending) > 0
}

// logUnsavedUsage logs the amounts that never reached the database, for the
// operator to correct, and those a flush is still writing. It takes them away,
// so that nothing writes them after they were logged.
func logUnsavedUsage() {
	takeBatchedRows() // adds what is queued to batchFlushUnfinished
	batchFlushUnfinishedMu.Lock()
	defer batchFlushUnfinishedMu.Unlock()
	for row := range batchFlushUnfinished {
		if row.sent {
			common.SysError(common.LogText("usage at exit: it is not known whether it was written, please check: %s", row))
		} else {
			common.SysError(common.LogText("usage at exit: not written, please correct it: %s", row))
		}
	}
	clear(batchFlushUnfinished)
}
