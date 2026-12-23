package perfmetrics

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// summaryCacheTTL is how long the pricing page's summary is answered from
// memory after it was read. Its status points are one or more buckets of the
// configured size (five minutes by default), what other nodes record reaches
// the database once per flush interval (a minute by default), and the page
// asks again every minute, so a summary up to thirty seconds old adds little
// delay. Within that time, visitors with the same groups share one reading,
// which is one statement. ClearSummaryCache empties the cache after an
// administrator's check recorded new samples on this node.
//
// A reading goes through every row of the status window: a week of
// one-minute buckets of a few hundred models takes MySQL many seconds. A
// summary that was slow to read is kept summaryCacheReadFactor times as long
// as its reading took, up to summaryCacheMaxTTL, so that each set of groups
// keeps the database busy for a small part of the time. The points of such
// windows are usually 20 minutes or more, so the page shows little of the
// delay.
const (
	summaryCacheTTL        = 30 * time.Second
	summaryCacheReadFactor = 20
	summaryCacheMaxTTL     = 5 * time.Minute
)

// summaryCacheMaxEntries bounds the memory held: a summary of 200 models with
// 72 status points each takes about 250 KB, so about 16 MB.
const summaryCacheMaxEntries = 64

// summaryCacheKey holds everything a summary depends on besides the data:
// the database handle it was read from (so tests on another database never
// share one; the key keeps the handle alive, so its address is not reused),
// the status bucket size, the status window and the set of allowed groups.
type summaryCacheKey struct {
	db            *gorm.DB
	bucketSeconds int64
	windowHours   int
	groups        string
}

type summaryCacheEntry struct {
	result    SummaryAllResult
	expiresAt time.Time
	stored    uint64 // the order entries were stored in
}

var (
	summaryCacheMu     sync.Mutex
	summaryCache       = map[summaryCacheKey]summaryCacheEntry{}
	summaryCacheStores uint64
	// summaryCacheGeneration counts the times ClearSummaryCache ran. A reading
	// keeps its result only if no clear ran since it began.
	summaryCacheGeneration uint64
	summaryCacheReads      singleflight.Group
	// summaryCacheNow is the cache's clock; tests move it.
	summaryCacheNow = time.Now
)

// QuerySummaryAllCached is the public pricing page's summary: every model
// over the status window (queryStatusSummary), answered from memory for a
// while after it was read (summaryCacheTTL). The hours asked for change
// nothing. The page asks without models; older pages name the models they
// show, which then also get recent_success_series, from the same summary.
// So requests share a summary whenever they have the same set of allowed
// groups (in any order) while the same bucket size and status window are
// configured, whatever hours and models they ask for; requests with other
// allowed groups never share one. Requests that arrive while it is being
// read wait for that reading, unless ClearSummaryCache ran since it began. A
// failed reading is not kept. The result is shared: callers must not change
// it.
func QuerySummaryAllCached(_ int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	if len(recentModels) > MaxRecentModels {
		return SummaryAllResult{}, common.NewMessage("Invalid parameters")
	}
	result, err := cachedStatusSummary(groups)
	if err != nil {
		return result, err
	}
	// Not part of the cached summary, so a change shows on the next request.
	result.IdleStatusColor = perf_metrics_setting.GetIdleStatusColor()
	if len(recentModels) == 0 {
		return result, nil
	}
	return result.withSeriesOf(recentModels), nil
}

func cachedStatusSummary(groups []string) (SummaryAllResult, error) {
	bucketSeconds, windowHours := perf_metrics_setting.GetBucketSeconds(), perf_metrics_setting.GetStatusWindowHours()
	if groups != nil && len(groups) == 0 {
		// Nothing allowed: answered without the database.
		return queryStatusSummary(time.Now(), groups, bucketSeconds, windowHours)
	}
	key := newSummaryCacheKey(model.DB, bucketSeconds, windowHours, groups)
	if result, ok := cachedSummary(key); ok {
		return result, nil
	}
	summaryCacheMu.Lock()
	generation := summaryCacheGeneration
	summaryCacheMu.Unlock()
	// The generation is part of the flight, so a request made after a clear
	// never waits for a reading that began before it.
	flight := fmt.Sprintf("%p|%d|%d|%d|%s", key.db, generation, key.bucketSeconds, key.windowHours, key.groups)
	value, err, _ := summaryCacheReads.Do(flight, func() (any, error) {
		// A reading that ended after the check above has kept its result.
		if result, ok := cachedSummary(key); ok {
			return result, nil
		}
		began := summaryCacheNow()
		result, err := queryStatusSummary(time.Now(), groups, key.bucketSeconds, key.windowHours)
		if err != nil {
			return nil, err
		}
		ended := summaryCacheNow()
		ttl := min(max(summaryCacheTTL, summaryCacheReadFactor*ended.Sub(began)), summaryCacheMaxTTL)
		storeSummary(key, generation, summaryCacheEntry{result: result, expiresAt: ended.Add(ttl)})
		return result, nil
	})
	if err != nil {
		return SummaryAllResult{}, err
	}
	return value.(SummaryAllResult), nil
}

func cachedSummary(key summaryCacheKey) (SummaryAllResult, bool) {
	summaryCacheMu.Lock()
	entry, ok := summaryCache[key]
	summaryCacheMu.Unlock()
	if !ok || !summaryCacheNow().Before(entry.expiresAt) {
		return SummaryAllResult{}, false
	}
	return entry.result, true
}

// ClearSummaryCache drops every summary this node keeps, and the result of
// every reading under way, so the next request reads what was just recorded.
// Other nodes keep theirs until they expire.
func ClearSummaryCache() {
	summaryCacheMu.Lock()
	defer summaryCacheMu.Unlock()
	summaryCacheGeneration++
	clear(summaryCache)
}

func newSummaryCacheKey(db *gorm.DB, bucketSeconds int64, windowHours int, groups []string) summaryCacheKey {
	key := summaryCacheKey{db: db, bucketSeconds: bucketSeconds, windowHours: windowHours, groups: "all"}
	if groups != nil {
		set := slices.Clone(groups)
		slices.Sort(set)
		key.groups = encodeSummaryCacheNames(slices.Compact(set))
	}
	return key
}

// encodeSummaryCacheNames writes each name with its length in front, so no
// two lists of names encode alike whatever characters the names hold.
func encodeSummaryCacheNames(names []string) string {
	var encoded strings.Builder
	encoded.WriteString("[")
	for _, name := range names {
		encoded.WriteString(strconv.Itoa(len(name)))
		encoded.WriteString(":")
		encoded.WriteString(name)
	}
	encoded.WriteString("]")
	return encoded.String()
}

// storeSummary keeps entry, read in generation, unless the cache was
// cleared since.
func storeSummary(key summaryCacheKey, generation uint64, entry summaryCacheEntry) {
	now := summaryCacheNow()
	summaryCacheMu.Lock()
	defer summaryCacheMu.Unlock()
	if generation != summaryCacheGeneration {
		return
	}
	for cached, value := range summaryCache {
		if !now.Before(value.expiresAt) {
			delete(summaryCache, cached)
		}
	}
	if _, replacing := summaryCache[key]; !replacing && len(summaryCache) >= summaryCacheMaxEntries {
		// Make room by dropping the summary stored first.
		var oldest summaryCacheKey
		oldestStored := uint64(0)
		for cached, value := range summaryCache {
			if oldestStored == 0 || value.stored < oldestStored {
				oldest, oldestStored = cached, value.stored
			}
		}
		delete(summaryCache, oldest)
	}
	summaryCacheStores++
	entry.stored = summaryCacheStores
	summaryCache[key] = entry
}
