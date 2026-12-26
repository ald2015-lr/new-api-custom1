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

	"gorm.io/gorm"
)

// summaryCacheTTL is how long the pricing page's summary, and that of the
// dashboard, is answered from memory after it was read. Its status points are
// one or more buckets of the configured size (five minutes by default), what
// other nodes record reaches the database once per flush interval (a minute by
// default), and the page asks again every minute, so a summary up to thirty
// seconds old adds little delay. Within that time, visitors with the same
// groups share one reading, which is one statement. ClearSummaryCache empties
// the cache after an administrator's check recorded new samples on this node.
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

// One connection to a remote database can hang for tens of seconds while
// others answer at once, so no visitor waits for a single reading:
//   - a summary past its time still answers for summaryStaleTTL when the
//     reading that replaces it takes longer than summaryStaleWait;
//   - without one to show, as after a restart, a reading that has no answer
//     after summarySecondReadAfter is tried once more, on another connection,
//     and the first answer counts.
const (
	summaryStaleTTL        = 10 * time.Minute
	summaryStaleWait       = 2 * time.Second
	summarySecondReadAfter = 3 * time.Second
)

// summaryCacheMaxEntries bounds the memory held: a summary of 200 models with
// 72 status points each takes about 250 KB, so about 16 MB.
const summaryCacheMaxEntries = 64

// summaryCacheKey holds everything a summary depends on besides the data:
// the database handle it was read from (so tests on another database never
// share one; the key keeps the handle alive, so its address is not reused),
// the status bucket size, the window, the set of allowed groups, and whether it
// is the dashboard's (querySummaryTotals) or the pricing page's
// (queryStatusSummary).
type summaryCacheKey struct {
	db            *gorm.DB
	bucketSeconds int64
	windowHours   int
	groups        string
	dashboard     bool
}

func (key summaryCacheKey) read(groups []string) (SummaryAllResult, error) {
	if key.dashboard {
		return querySummaryTotals(time.Now(), key.windowHours, groups, key.bucketSeconds)
	}
	return queryStatusSummary(time.Now(), groups, key.bucketSeconds, key.windowHours)
}

type summaryCacheEntry struct {
	result    SummaryAllResult
	expiresAt time.Time
	stored    uint64 // the order entries were stored in
}

// summaryReading is one reading of a summary, shared by every request that
// arrives before it ends.
type summaryReading struct {
	began  time.Time
	done   chan struct{} // closed once result and err are set
	result SummaryAllResult
	err    error
}

var (
	summaryCacheMu     sync.Mutex
	summaryCache       = map[summaryCacheKey]summaryCacheEntry{}
	summaryCacheStores uint64
	// summaryReadings are the readings under way whose result will be kept.
	summaryReadings = map[summaryCacheKey]*summaryReading{}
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
// read share that reading, unless ClearSummaryCache ran since it began; they
// wait for it only as long as summaryStaleWait when an earlier summary is
// left. A failed reading is not kept. The result is shared: callers must not
// change it.
func QuerySummaryAllCached(_ int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	if len(recentModels) > MaxRecentModels {
		return SummaryAllResult{}, common.NewMessage("Invalid parameters")
	}
	result, err := cachedSummary(newSummaryCacheKey(model.DB, perf_metrics_setting.GetBucketSeconds(), perf_metrics_setting.GetStatusWindowHours(), groups), groups)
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

// QueryDashboardSummary is the administrator's overview: the numbers of every
// model over the last hours, answered from memory like QuerySummaryAllCached,
// without status points. Only a request that names recentModels, for which the
// console has no use, is answered by QuerySummaryAll.
func QueryDashboardSummary(hours int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	if len(recentModels) > 0 {
		return QuerySummaryAll(hours, groups, recentModels...)
	}
	key := newSummaryCacheKey(model.DB, perf_metrics_setting.GetBucketSeconds(), hours, groups)
	key.dashboard = true
	return cachedSummary(key, groups)
}

func cachedSummary(key summaryCacheKey, groups []string) (SummaryAllResult, error) {
	if groups != nil && len(groups) == 0 {
		// Nothing allowed: answered without the database.
		return key.read(groups)
	}
	now := summaryCacheNow()
	summaryCacheMu.Lock()
	entry, kept := summaryCache[key]
	if kept && now.Before(entry.expiresAt) {
		summaryCacheMu.Unlock()
		return entry.result, nil
	}
	usable := kept && now.Before(entry.expiresAt.Add(summaryStaleTTL))
	reading := summaryReadings[key]
	if reading == nil {
		reading = &summaryReading{began: time.Now(), done: make(chan struct{})}
		summaryReadings[key] = reading
		go reading.run(key, groups, !usable)
	}
	summaryCacheMu.Unlock()
	if !usable {
		<-reading.done
		return reading.result, reading.err
	}
	select {
	case <-reading.done:
		if reading.err == nil {
			return reading.result, nil
		}
	case <-time.After(summaryStaleWait - time.Since(reading.began)):
	}
	return entry.result, nil
}

// run reads the summary and keeps it unless ClearSummaryCache dropped this
// reading. When requests wait for it, it is read a second time in parallel if
// the first attempt hangs; otherwise that would only double the load of a
// window that is slow to read.
func (reading *summaryReading) run(key summaryCacheKey, groups []string, waitedFor bool) {
	var secondRead <-chan time.Time
	if waitedFor {
		secondRead = time.After(summarySecondReadAfter)
	}
	attempts := make(chan summaryAttempt, 2)
	go readSummary(key, groups, summaryCacheNow(), attempts)
	var attempt summaryAttempt
	select {
	case attempt = <-attempts:
	case <-secondRead:
		go readSummary(key, groups, summaryCacheNow(), attempts)
		if attempt = <-attempts; attempt.err != nil {
			attempt = <-attempts
		}
	}
	reading.result, reading.err = attempt.result, attempt.err

	summaryCacheMu.Lock()
	defer summaryCacheMu.Unlock()
	defer close(reading.done)
	if summaryReadings[key] != reading {
		return
	}
	delete(summaryReadings, key)
	if attempt.err == nil {
		ended := summaryCacheNow()
		ttl := min(max(summaryCacheTTL, summaryCacheReadFactor*ended.Sub(attempt.began)), summaryCacheMaxTTL)
		storeSummary(key, summaryCacheEntry{result: attempt.result, expiresAt: ended.Add(ttl)})
	}
}

type summaryAttempt struct {
	began  time.Time // by the cache's clock
	result SummaryAllResult
	err    error
}

// readSummary sends one reading's outcome to attempts. It runs outside
// any request, so a panic becomes an error instead of ending the process.
func readSummary(key summaryCacheKey, groups []string, began time.Time, attempts chan<- summaryAttempt) {
	attempt := summaryAttempt{began: began}
	defer func() {
		if cause := recover(); cause != nil {
			attempt.err = fmt.Errorf("panic: %v", cause)
		}
		attempts <- attempt
	}()
	attempt.result, attempt.err = key.read(groups)
}

// ClearSummaryCache drops every summary this node keeps, and the result of
// every reading under way, so the next request reads what was just recorded.
// Other nodes keep theirs until they expire.
func ClearSummaryCache() {
	summaryCacheMu.Lock()
	defer summaryCacheMu.Unlock()
	clear(summaryCache)
	clear(summaryReadings)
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

// storeSummary keeps entry; the caller holds summaryCacheMu.
func storeSummary(key summaryCacheKey, entry summaryCacheEntry) {
	now := summaryCacheNow()
	for cached, value := range summaryCache {
		if !now.Before(value.expiresAt.Add(summaryStaleTTL)) {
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
