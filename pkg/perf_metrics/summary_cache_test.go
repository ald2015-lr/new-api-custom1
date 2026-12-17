package perfmetrics

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// useSummaryCache empties the summary cache, gives it a clock the test moves,
// and points model.DB, for the rest of the test, at one handle that counts
// statements. The handle stays the same, so the cache can answer from it.
func useSummaryCache(t *testing.T) (counter *statementCounter, clock *time.Time) {
	t.Helper()
	clearSummaryCache := func() {
		summaryCacheMu.Lock()
		clear(summaryCache)
		summaryCacheMu.Unlock()
	}
	clearSummaryCache()
	start := time.Now()
	clock = &start
	previousNow, previousDB := summaryCacheNow, model.DB
	summaryCacheNow = func() time.Time { return *clock }
	counter = &statementCounter{Interface: logger.Discard}
	model.DB = model.DB.Session(&gorm.Session{Logger: counter})
	t.Cleanup(func() {
		summaryCacheNow, model.DB = previousNow, previousDB
		clearSummaryCache()
	})
	return counter, clock
}

func seedSummaryCacheRows(t *testing.T) {
	t.Helper()
	ts := time.Now().Add(-2 * time.Hour).Unix()
	require.NoError(t, model.DB.Create(&[]model.PerfMetric{
		{ModelName: "chat", Group: "default", BucketTs: ts, RequestCount: 4, SuccessCount: 4, TotalLatencyMs: 400},
		{ModelName: "chat", Group: "vip", BucketTs: ts, RequestCount: 4, SuccessCount: 0, TotalLatencyMs: 800},
		{ModelName: "vip-only", Group: "vip", BucketTs: ts, RequestCount: 2, SuccessCount: 1, TotalLatencyMs: 200},
	}).Error)
}

// TestQuerySummaryAllCachedSharesOnlyEqualRequests: requests share a summary
// exactly when they ask for the same hours, groups and models.
func TestQuerySummaryAllCachedSharesOnlyEqualRequests(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)
	statementsOf := func(fn func()) int64 {
		before := counter.statements.Load()
		fn()
		return counter.statements.Load() - before
	}
	query := func(hours int, groups []string, recent ...string) SummaryAllResult {
		t.Helper()
		result, err := QuerySummaryAllCached(hours, groups, recent...)
		require.NoError(t, err)
		return result
	}

	var first SummaryAllResult
	require.Equal(t, int64(2), statementsOf(func() { first = query(24, []string{"default", "vip"}, "chat", "vip-only") }))
	require.Len(t, first.Models, 2)
	for _, same := range []func() SummaryAllResult{
		func() SummaryAllResult { return query(24, []string{"default", "vip"}, "chat", "vip-only") },
		// The same set of groups, in another order and repeated.
		func() SummaryAllResult { return query(24, []string{"vip", "default", "vip"}, "chat", "vip-only") },
		// Empty and repeated names, which the summary leaves out.
		func() SummaryAllResult { return query(24, []string{"default", "vip"}, "", "chat", "vip-only", "chat") },
	} {
		var again SummaryAllResult
		require.Equal(t, int64(0), statementsOf(func() { again = same() }))
		require.Equal(t, first, again)
	}

	// Other groups are never answered from a summary of these.
	var defaultOnly, every SummaryAllResult
	require.Equal(t, int64(2), statementsOf(func() { defaultOnly = query(24, []string{"default"}, "chat", "vip-only") }))
	require.Len(t, defaultOnly.Models, 1)
	require.Equal(t, 100.0, defaultOnly.Models[0].SuccessRate)
	require.NotContains(t, defaultOnly.RecentSuccessSeries, "vip-only")
	require.Equal(t, int64(2), statementsOf(func() { every = query(24, nil, "chat", "vip-only") }))
	require.Equal(t, first.Models, every.Models)
	// No group allowed: nothing to read, nothing kept.
	var none SummaryAllResult
	require.Equal(t, int64(0), statementsOf(func() { none = query(24, []string{}, "chat", "vip-only") }))
	require.Empty(t, none.Models)
	require.Equal(t, int64(2), statementsOf(func() { query(24, []string{"default"}, "vip-only", "chat") }), "another order of models")
	require.Equal(t, int64(2), statementsOf(func() { query(6, []string{"default", "vip"}, "chat", "vip-only") }), "other hours")
	require.Equal(t, int64(1), statementsOf(func() { query(24, []string{"default", "vip"}) }), "no models")

	// A summary read from another database handle is not used.
	model.DB = model.DB.Session(&gorm.Session{Logger: counter})
	require.Equal(t, int64(2), statementsOf(func() { query(24, []string{"default", "vip"}, "chat", "vip-only") }))
}

// TestQuerySummaryAllCachedExpires: a summary is read again once it is
// summaryCacheTTL old, and sees what was recorded since.
func TestQuerySummaryAllCachedExpires(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, clock := useSummaryCache(t)
	groups := []string{"default", "vip"}

	first, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, int64(8), first.Models[0].RequestCount)
	Record(Sample{Model: "chat", Group: "default", LatencyMs: 100, Success: true})

	*clock = clock.Add(summaryCacheTTL - time.Second)
	cached, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, first, cached)
	require.Equal(t, int64(2), counter.statements.Load())

	*clock = clock.Add(time.Second)
	fresh, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, int64(4), counter.statements.Load())
	require.Equal(t, int64(9), fresh.Models[0].RequestCount)
}

// TestQuerySummaryAllCachedKeepsNoFailure: rejected and failed requests are
// answered as QuerySummaryAll answers them, and not kept.
func TestQuerySummaryAllCachedKeepsNoFailure(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	useSummaryCache(t)

	_, err := QuerySummaryAllCached(24, nil, make([]string, MaxRecentModels+1)...)
	require.EqualError(t, err, "Invalid parameters")

	require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics", "perf_metrics_away"))
	_, err = QuerySummaryAllCached(24, nil, "chat")
	require.Error(t, err)
	require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics_away", "perf_metrics"))
	result, err := QuerySummaryAllCached(24, nil, "chat")
	require.NoError(t, err)
	require.Len(t, result.Models, 2)
}

// TestQuerySummaryAllCachedReadsOnceForConcurrentRequests: requests arriving
// together for a summary not yet kept wait for one reading.
func TestQuerySummaryAllCachedReadsOnceForConcurrentRequests(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)

	results := make([]SummaryAllResult, 16)
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = QuerySummaryAllCached(24, []string{"vip", "default"}, "chat", "vip-only")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int64(2), counter.statements.Load())
	for _, result := range results[1:] {
		require.Equal(t, results[0], result)
	}
}

// TestQuerySummaryAllCachedHoldsBoundedEntries: the cache holds at most
// summaryCacheMaxEntries summaries.
func TestQuerySummaryAllCachedHoldsBoundedEntries(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)

	for i := range summaryCacheMaxEntries + 10 {
		_, err := QuerySummaryAllCached(24, nil, fmt.Sprintf("model-%d", i))
		require.NoError(t, err)
		summaryCacheMu.Lock()
		held := len(summaryCache)
		summaryCacheMu.Unlock()
		require.LessOrEqual(t, held, summaryCacheMaxEntries)
	}
	// The latest is still held, the first one gave way.
	before := counter.statements.Load()
	_, err := QuerySummaryAllCached(24, nil, fmt.Sprintf("model-%d", summaryCacheMaxEntries+9))
	require.NoError(t, err)
	require.Equal(t, before, counter.statements.Load())
	_, err = QuerySummaryAllCached(24, nil, "model-0")
	require.NoError(t, err)
	require.Greater(t, counter.statements.Load(), before)
}
