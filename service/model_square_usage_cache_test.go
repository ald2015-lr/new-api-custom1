package service

import (
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeModelUsageLoads replaces the model usage query for one test, as
// fakeRankingBuilds does for the rankings: each query counts, waits for
// release when it is set, and returns new totals.
type fakeModelUsageLoads struct {
	loads       atomic.Int32
	finished    atomic.Int32
	started     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	err         atomic.Pointer[error]
}

// releaseLoads lets the held queries finish; it may be called more than once.
func (f *fakeModelUsageLoads) releaseLoads() {
	if f.release != nil {
		f.releaseOnce.Do(func() { close(f.release) })
	}
}

func useFakeModelUsageLoads(t *testing.T, blocking bool) *fakeModelUsageLoads {
	t.Helper()
	fake := &fakeModelUsageLoads{started: make(chan struct{}, 64)}
	if blocking {
		fake.release = make(chan struct{})
	}
	previousLoad, previousDataExport := loadModelUsageTotals, common.DataExportEnabled
	loadModelUsageTotals = func(startTime, endTime int64) ([]model.ModelUsageTotal, error) {
		fake.loads.Add(1)
		defer fake.finished.Add(1)
		select {
		case fake.started <- struct{}{}:
		default:
		}
		if fake.release != nil {
			<-fake.release
		}
		if err := fake.err.Load(); err != nil {
			return nil, *err
		}
		return []model.ModelUsageTotal{{ModelName: "fresh", Requests: time.Now().UnixNano(), Tokens: 1}}, nil
	}
	common.DataExportEnabled = true
	resetModelUsageCache()
	t.Cleanup(func() {
		// Background queries the test started may still be running, or not
		// have reached loadModelUsageTotals yet: wait until every query the
		// group still holds has returned before it changes back.
		fake.releaseLoads()
		for _, days := range []int{1, 7, 30} {
			_, _, _ = modelUsageLoads.Do(strconv.Itoa(days), func() (any, error) { return nil, nil })
		}
		loadModelUsageTotals, common.DataExportEnabled = previousLoad, previousDataExport
		resetModelUsageCache()
	})
	return fake
}

func resetModelUsageCache() {
	modelUsageCacheMu.Lock()
	defer modelUsageCacheMu.Unlock()
	modelUsageCache = map[int]modelUsageCacheItem{}
}

func setModelUsageCacheItem(days int, totals []model.ModelUsageTotal, expiresAt time.Time) {
	modelUsageCacheMu.Lock()
	defer modelUsageCacheMu.Unlock()
	modelUsageCache[days] = modelUsageCacheItem{expiresAt: expiresAt, totals: totals}
}

// /api/pricing builds the model square order on every visit, and the prices
// never wait for it: without totals the order is empty while one query runs for
// all visitors, and later it follows the last totals, whatever their age.
func TestModelSquareOrderNeverWaitsForUsage(t *testing.T) {
	fake := useFakeModelUsageLoads(t, true)
	setting := operation_setting.GetModelSquareSetting()
	previous := *setting
	t.Cleanup(func() { *setting = previous })
	*setting = operation_setting.ModelSquareSetting{SortMode: "usage", SortMetric: "requests", SortDays: 7}
	pricing := []model.Pricing{{ModelName: "fresh"}, {ModelName: "idle"}, {ModelName: "stale"}}
	waitForOrder := func(want ...string) {
		t.Helper()
		require.Eventually(t, func() bool { return slices.Equal(want, BuildModelSquareOrder(pricing).Recommended) }, 5*time.Second, time.Millisecond)
	}

	// The query is held, so an answer proves that nobody waits for it.
	WarmModelSquareOrder()
	for range 16 {
		assert.Empty(t, BuildModelSquareOrder(pricing).Recommended)
	}
	<-fake.started
	fake.releaseLoads()
	waitForOrder("fresh")
	assert.EqualValues(t, 1, fake.loads.Load(), "one query for the start and all visitors")

	fake = useFakeModelUsageLoads(t, true)
	setModelUsageCacheItem(7, []model.ModelUsageTotal{{ModelName: "stale", Requests: 1}}, time.Now().Add(-30*24*time.Hour))
	for range 16 {
		assert.Equal(t, []string{"stale"}, BuildModelSquareOrder(pricing).Recommended)
	}
	fake.releaseLoads()
	waitForOrder("fresh")
	assert.EqualValues(t, 1, fake.loads.Load())

	// A query that hit the time limit is not tried again for a while, and the
	// last totals stay in use.
	setModelUsageCacheItem(7, []model.ModelUsageTotal{{ModelName: "stale", Requests: 1}}, time.Now().Add(-time.Hour))
	tooLong := error(model.ErrQuotaDataTooLong)
	fake.err.Store(&tooLong)
	_, err := GetModelUsageTotals(7)
	assert.ErrorIs(t, err, model.ErrQuotaDataTooLong, "the administrator's preview is told")
	for range 3 {
		assert.Equal(t, []string{"stale"}, BuildModelSquareOrder(pricing).Recommended)
	}
	_, _, _ = modelUsageLoads.Do("7", func() (any, error) { return nil, nil })
	assert.EqualValues(t, 2, fake.loads.Load())
}

// The administrator's preview waits for usable totals, and shares the query.
func TestModelUsageColdRequestsShareOneQuery(t *testing.T) {
	fake := useFakeModelUsageLoads(t, true)
	const callers = 16
	totals := make([][]model.ModelUsageTotal, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { totals[i], _ = GetModelUsageTotals(7) })
	}
	<-fake.started
	fake.releaseLoads()
	wg.Wait()

	assert.EqualValues(t, 1, fake.loads.Load(), "one query for all requests")
	for i := range callers {
		require.Len(t, totals[i], 1)
		assert.Equal(t, totals[0], totals[i])
	}
}

// A failed query returns its error and caches nothing. Without dashboard data
// nothing is queried.
func TestModelUsageQueryErrors(t *testing.T) {
	fake := useFakeModelUsageLoads(t, false)
	queryErr := errors.New("quota_data query failed")
	fake.err.Store(&queryErr)

	_, err := GetModelUsageTotals(1)
	assert.ErrorIs(t, err, queryErr)
	_, err = GetModelUsageTotals(1)
	assert.ErrorIs(t, err, queryErr)
	assert.EqualValues(t, 2, fake.loads.Load(), "errors are not cached")

	common.DataExportEnabled = false
	totals, err := GetModelUsageTotals(1)
	require.NoError(t, err)
	assert.Nil(t, totals)
	assert.Empty(t, BuildModelSquareOrder([]model.Pricing{{ModelName: "fresh"}}).Requests)
	assert.EqualValues(t, 2, fake.loads.Load(), "no query without dashboard data")
}
