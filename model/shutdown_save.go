package model

import (
	"errors"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// shutdownSaveInterval is the pause between two saves while the server waits
// for its last requests.
var shutdownSaveInterval = 2 * time.Second

// SaveUsageDuringShutdown writes what exists only in this process, the batched
// usage of users, tokens and channels, that of limited channels, the dashboard
// data and the addresses of the users: at once, then every
// shutdownSaveInterval, because the last answers can take longer than the time
// the process is given to stop. It also looks up the charges nobody could look
// up yet (settleUnknownPreConsumes). The addresses are written on their own:
// what users paid does not wait for them.
//
// finish is called when no request runs any more. It saves the rest, for at
// most limit, and logs every amount that did not reach the database. ended is
// closed when nothing is written any more, which can be after that.
func SaveUsageDuringShutdown() (finish func(limit time.Duration) (ended <-chan struct{})) {
	interval, drained, givenUp, saved := shutdownSaveInterval, make(chan struct{}), make(chan struct{}), make(chan struct{})
	saveUntilTheEnd := func(save func(), unsaved func() bool) {
		for last := false; ; {
			save()
			if last && !unsaved() {
				return
			}
			next := drained
			if last {
				next = givenUp
			}
			select {
			case <-next:
				if last {
					return
				}
				last = true
			case <-time.After(interval):
			}
		}
	}
	var saves sync.WaitGroup
	saves.Go(func() { saveUntilTheEnd(saveUsageNow, usageUnsaved) })
	saves.Go(func() { saveUntilTheEnd(SaveUserIps, userIpsUnsaved) })
	go func() {
		saves.Wait()
		close(saved)
	}()
	return func(limit time.Duration) <-chan struct{} {
		close(drained)
		select {
		case <-saved:
		case <-time.After(limit):
		}
		close(givenUp)
		logUnsavedUsage()
		return saved
	}
}

func saveUsageNow() {
	FlushBatchUpdates()
	FlushChannelQuotaLimitUsage()
	if quotaDataUnsaved() {
		SaveQuotaDataCache()
	}
	settleUnknownPreConsumes()
}

func quotaDataUnsaved() bool {
	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	return len(CacheQuotaData) > 0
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
	limited := len(channelQuotaPending)
	channelQuotaLimitMu.Unlock()
	return limited > 0 || quotaDataUnsaved() || len(openUnknownPreConsumes()) > 0
}

// errStoppedBeforeSave is the reason for which an amount was not saved at exit.
var errStoppedBeforeSave = errors.New("the server stopped")

// logUnsavedUsage logs the amounts that never reached the database, for the
// operator to correct, those a flush is still writing, and the charges that
// could not be looked up. It takes the amounts away, so that nothing writes
// them after they were logged.
func logUnsavedUsage() {
	for _, charge := range openUnknownPreConsumes() {
		charge.giveUp(errStoppedBeforeLookup)
	}
	logUnsavedQuotaData()
	logUnsavedUserIps()
	logUnsavedChannelQuotaUsage()
	// Under one lock, so that a flush cannot put a row back in between, which
	// would neither be written nor logged.
	batchFlushUnfinishedMu.Lock()
	defer batchFlushUnfinishedMu.Unlock()
	takeBatchedRowsLocked() // adds what is queued to batchFlushUnfinished
	for row := range batchFlushUnfinished {
		if row.sent {
			common.SysError(common.LogText("usage at exit: it is not known whether it was written, please check: %s", row))
		} else {
			common.SysError(common.LogText("usage at exit: not written, please correct it: %s", row))
		}
	}
	clear(batchFlushUnfinished)
}
