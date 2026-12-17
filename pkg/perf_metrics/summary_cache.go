package perfmetrics

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/model"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// summaryCacheTTL is how long the pricing page's summary is answered from
// memory. Its figures and status bars are per hour, and what other nodes
// record reaches the database only once per flush interval (five minutes by
// default), so a summary up to thirty seconds old shows the same picture; the
// page itself keeps a summary for a minute before asking again. Within that
// time, visitors of the same page with the same groups share one reading,
// which costs some 2 to 3 times the dashboard's summary.
const summaryCacheTTL = 30 * time.Second

// summaryCacheMaxEntries bounds the memory held: a summary of some 200 models
// with fifty status series takes about 150 KB, so at most about 10 MB.
const summaryCacheMaxEntries = 64

// summaryCacheMaxNameBytes is the longest requested model name a summary is
// kept for: the model_name column holds 128 characters of at most 4 bytes.
// Requests naming a longer model are read every time, so the names a visitor
// sends can make the cache keys hold at most 64 × 50 × 512 bytes.
const summaryCacheMaxNameBytes = 512

// summaryCacheKey holds everything a summary depends on besides the data:
// the database handle it was read from (so tests on another database never
// share one; the key keeps the handle alive, so its address is not reused),
// the hours asked for, the set of allowed groups and the requested models.
type summaryCacheKey struct {
	db     *gorm.DB
	hours  int
	groups string
	models string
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
	summaryCacheReads  singleflight.Group
	// summaryCacheNow is the cache's clock; tests move it.
	summaryCacheNow = time.Now
)

// QuerySummaryAllCached is QuerySummaryAll for the public pricing page,
// answered from memory for summaryCacheTTL after it was read. Requests share
// a summary when they ask for the same hours, the same set of allowed groups
// (in any order) and the same models (empty and repeated names left out, as
// QuerySummaryAll leaves them out); requests with other allowed groups never
// share one. Requests that arrive while it is being read wait for that
// reading. A failed reading is not kept. The result is shared: callers must
// not change it.
func QuerySummaryAllCached(hours int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	if len(recentModels) > MaxRecentModels || (groups != nil && len(groups) == 0) {
		// Rejected, or nothing allowed: answered without the database.
		return QuerySummaryAll(hours, groups, recentModels...)
	}
	for _, name := range recentModels {
		if len(name) > summaryCacheMaxNameBytes {
			return QuerySummaryAll(hours, groups, recentModels...)
		}
	}
	key := newSummaryCacheKey(model.DB, hours, groups, recentModels)
	if result, ok := cachedSummary(key); ok {
		return result, nil
	}
	flight := fmt.Sprintf("%p|%d|%s|%s", key.db, key.hours, key.groups, key.models)
	value, err, _ := summaryCacheReads.Do(flight, func() (any, error) {
		// A reading that ended after the check above has kept its result.
		if result, ok := cachedSummary(key); ok {
			return result, nil
		}
		readAt := summaryCacheNow()
		result, err := QuerySummaryAll(hours, groups, recentModels...)
		if err != nil {
			return nil, err
		}
		storeSummary(key, summaryCacheEntry{result: result, expiresAt: readAt.Add(summaryCacheTTL)})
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

func newSummaryCacheKey(db *gorm.DB, hours int, groups []string, recentModels []string) summaryCacheKey {
	key := summaryCacheKey{db: db, hours: hours, groups: "all"}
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

func storeSummary(key summaryCacheKey, entry summaryCacheEntry) {
	now := summaryCacheNow()
	summaryCacheMu.Lock()
	defer summaryCacheMu.Unlock()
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
