package perfmetrics

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// summaryCacheTTL is how long the pricing page's summary is answered from
// memory. Its status points are one or more buckets of the configured size
// (five minutes by default), what other nodes record reaches the database
// once per flush interval (a minute by default), and the page asks again
// every minute, so a summary up to thirty seconds old adds little delay.
// Within that time, visitors with the same groups share one reading (one
// statement; older pages that name their models share it per page, with a
// second statement). ClearSummaryCache empties it after an administrator's
// check recorded new samples on this node.
const summaryCacheTTL = 30 * time.Second

// summaryCacheMaxEntries bounds the memory held: a summary of some 200 models
// with fifty status series of up to 72 points takes about 300 to 350 KB, so
// at most about 20 to 25 MB.
const summaryCacheMaxEntries = 64

// summaryCacheMaxNameBytes is the longest requested model name a summary is
// kept for: the model_name column holds 128 characters of at most 4 bytes.
// Requests naming a longer model are read every time, so the names a visitor
// sends can make the cache keys hold at most 64 × 50 × 512 bytes.
const summaryCacheMaxNameBytes = 512

// summaryCacheKey holds everything a summary depends on besides the data:
// the database handle it was read from (so tests on another database never
// share one; the key keeps the handle alive, so its address is not reused),
// the status bucket size, the status window, the hours asked for, the set of
// allowed groups and the requested models.
type summaryCacheKey struct {
	db            *gorm.DB
	bucketSeconds int64
	windowHours   int
	hours         int
	groups        string
	models        string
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
// over the status window (querySummaryAll with statusWindowOnly), answered
// from memory for summaryCacheTTL after it was read. The page asks without
// models, so all its visitors with the same groups share one summary; older
// pages name the models they show, which then also get recent_success_series.
// Requests share a summary when they ask for the same hours, the same set of
// allowed groups (in any order) and the same models (empty and repeated names
// left out, as querySummaryAll leaves them out) while the same bucket size
// and status window are configured;
// requests with other allowed groups never share one. Requests that arrive
// while it is being read wait for that reading, unless ClearSummaryCache ran
// since it began. A failed reading is not kept. The result is shared:
// callers must not change it.
func QuerySummaryAllCached(hours int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	bucketSeconds, windowHours := perf_metrics_setting.GetBucketSeconds(), perf_metrics_setting.GetStatusWindowHours()
	if len(recentModels) > MaxRecentModels || (groups != nil && len(groups) == 0) {
		// Rejected, or nothing allowed: answered without the database.
		return querySummaryAll(time.Now(), hours, groups, recentModels, bucketSeconds, windowHours, true)
	}
	for _, name := range recentModels {
		if len(name) > summaryCacheMaxNameBytes {
			return querySummaryAll(time.Now(), hours, groups, recentModels, bucketSeconds, windowHours, true)
		}
	}
	key := newSummaryCacheKey(model.DB, bucketSeconds, windowHours, hours, groups, recentModels)
	if result, ok := cachedSummary(key); ok {
		return result, nil
	}
	summaryCacheMu.Lock()
	generation := summaryCacheGeneration
	summaryCacheMu.Unlock()
	// The generation is part of the flight, so a request made after a clear
	// never waits for a reading that began before it.
	flight := fmt.Sprintf("%p|%d|%d|%d|%d|%s|%s", key.db, generation, key.bucketSeconds, key.windowHours, key.hours, key.groups, key.models)
	value, err, _ := summaryCacheReads.Do(flight, func() (any, error) {
		// A reading that ended after the check above has kept its result.
		if result, ok := cachedSummary(key); ok {
			return result, nil
		}
		readAt := summaryCacheNow()
		result, err := querySummaryAll(time.Now(), hours, groups, recentModels, key.bucketSeconds, key.windowHours, true)
		if err != nil {
			return nil, err
		}
		storeSummary(key, generation, summaryCacheEntry{result: result, expiresAt: readAt.Add(summaryCacheTTL)})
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

func newSummaryCacheKey(db *gorm.DB, bucketSeconds int64, windowHours int, hours int, groups []string, recentModels []string) summaryCacheKey {
	key := summaryCacheKey{db: db, bucketSeconds: bucketSeconds, windowHours: windowHours, hours: hours, groups: "all"}
	if groups != nil {
		set := slices.Clone(groups)
		slices.Sort(set)
		key.groups = encodeSummaryCacheNames(slices.Compact(set))
	}
	seen := make(map[string]struct{}, len(recentModels))
	models := make([]string, 0, len(recentModels))
	for _, name := range recentModels {
		if _, ok := seen[name]; ok || name == "" {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, name)
	}
	key.models = encodeSummaryCacheNames(models)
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
