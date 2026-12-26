package model

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ChannelQuotaLimit caps how much quota and/or how many billed requests a
// channel may consume, optionally per calendar day (server local time). A
// channel that reached either limit is skipped by channel selection; when a
// group has nothing else left, callers get Message (or the default text).
type ChannelQuotaLimit struct {
	ChannelId  int    `json:"channel_id" gorm:"primaryKey;autoIncrement:false"`
	LimitQuota int64  `json:"limit_quota" gorm:"type:bigint;not null;default:0"`
	LimitCount int64  `json:"limit_count" gorm:"type:bigint;not null;default:0"`
	DailyReset bool   `json:"daily_reset"`
	Message    string `json:"message" gorm:"type:varchar(255);not null;default:''"`
	// UsedQuota counts usage since PeriodStart when DailyReset is on, and since
	// the limit was created (or last reset) otherwise.
	UsedQuota   int64 `json:"used_quota" gorm:"type:bigint;not null;default:0"`
	UsedCount   int64 `json:"used_count" gorm:"type:bigint;not null;default:0"`
	PeriodStart int64 `json:"period_start" gorm:"type:bigint;not null;default:0"`
	UpdatedAt   int64 `json:"updated_at" gorm:"type:bigint;not null;default:0"`
}

// ChannelQuotaMessageMaxLength bounds the custom error text (characters).
const ChannelQuotaMessageMaxLength = 255

// ChannelQuotaExhaustedError reports that every candidate channel left for a
// request has reached its quota limit. Message is the operator's custom text,
// empty when the default text should be used.
type ChannelQuotaExhaustedError struct {
	Message string
}

func (e *ChannelQuotaExhaustedError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "channel quota limit reached"
}

// channelQuotaPeriodStart returns the start of the local calendar day of now.
func channelQuotaPeriodStart(now time.Time) int64 {
	year, month, day := now.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, now.Location()).Unix()
}

// CurrentUsed returns the usage that counts against the limit at now.
func (l ChannelQuotaLimit) CurrentUsed(now time.Time) int64 {
	if l.DailyReset && l.PeriodStart < channelQuotaPeriodStart(now) {
		return 0
	}
	return l.UsedQuota
}

// CurrentUsedCount returns the billed requests that count against the limit at now.
func (l ChannelQuotaLimit) CurrentUsedCount(now time.Time) int64 {
	if l.DailyReset && l.PeriodStart < channelQuotaPeriodStart(now) {
		return 0
	}
	return l.UsedCount
}

// withUsage returns the limit after usage made on the day that starts at day,
// exactly as channelQuotaRow.write changes its row at now.
func (l ChannelQuotaLimit) withUsage(day int64, usage channelQuotaUsage, now time.Time) ChannelQuotaLimit {
	if l.DailyReset && l.PeriodStart > day && day < channelQuotaPeriodStart(now) {
		return l
	}
	if l.DailyReset && l.PeriodStart < day {
		l.UsedQuota, l.UsedCount, l.PeriodStart = 0, 0, day
	}
	l.UsedQuota = max(l.UsedQuota+usage.quota, 0)
	l.UsedCount = max(l.UsedCount+usage.count, 0)
	return l
}

// Exhausted reports whether the channel has reached either limit at now.
func (l ChannelQuotaLimit) Exhausted(now time.Time) bool {
	return (l.LimitQuota > 0 && l.CurrentUsed(now) >= l.LimitQuota) ||
		(l.LimitCount > 0 && l.CurrentUsedCount(now) >= l.LimitCount)
}

// The selection hot path reads an immutable snapshot that is replaced on every
// change and reloaded from the database at most every refresh interval, so other
// nodes pick up usage within that interval. Channel selection reads it without
// a lock and never waits for the database once the first load is done: a stale
// snapshot is served while one background reload replaces it.
const channelQuotaLimitRefreshInterval = 10 * time.Second

// channelQuotaLimitSnapshot is every channel's limits at loadedAt. complete is
// false while it holds only local changes made before the first load.
type channelQuotaLimitSnapshot struct {
	limits   map[int]ChannelQuotaLimit
	loadedAt time.Time
	complete bool
}

var (
	channelQuotaLimitCurrent   atomic.Pointer[channelQuotaLimitSnapshot]
	channelQuotaLimitReloading atomic.Bool
	// channelQuotaLimitFirstLoad makes the callers that find no snapshot wait
	// for one load instead of each querying the database.
	channelQuotaLimitFirstLoad sync.Mutex
	// channelQuotaLimitMu orders the replacements of the snapshot: local
	// changes, and the reloads that install database rows.
	channelQuotaLimitMu sync.Mutex
	// channelQuotaLimitGeneration counts the local changes, and
	// channelQuotaLimitWrites holds the generation of each channel's last one,
	// so a reload keeps the changes made while its query ran. Both are guarded
	// by channelQuotaLimitMu.
	channelQuotaLimitGeneration int64
	channelQuotaLimitWrites     = map[int]int64{}
)

// channelQuotaFlushDelay is how long usage is added up before it is written.
// Without it every request of a limited channel, on every node, queued for the
// lock of the channel's one row, for longer than the request itself took.
const (
	channelQuotaFlushDelay      = 1500 * time.Millisecond
	channelQuotaFlushRetryDelay = 10 * time.Second
)

// channelQuotaUsage is quota and billed requests, negative for refunds.
type channelQuotaUsage struct {
	quota int64
	count int64
}

func (u channelQuotaUsage) add(other channelQuotaUsage) channelQuotaUsage {
	return channelQuotaUsage{quota: u.quota + other.quota, count: u.count + other.count}
}

var (
	// channelQuotaPending is the usage of this node that is not yet on its way
	// to the database, per channel and per start of the day it was made on,
	// and channelQuotaWriting that which a flush is writing. The snapshot
	// already contains both. They and the timer of the next flush are guarded
	// by channelQuotaLimitMu.
	channelQuotaPending    = map[int]map[int64]channelQuotaUsage{}
	channelQuotaWriting    = map[int]channelQuotaUsage{}
	channelQuotaFlushTimer *time.Timer
	// channelQuotaFlushMu keeps a flush apart from other flushes and from an
	// administrator's change of the same rows. It is taken before
	// channelQuotaLimitMu.
	channelQuotaFlushMu sync.Mutex
)

// addChannelQuotaPendingLocked queues usage for the next flush. The caller
// holds channelQuotaLimitMu.
func addChannelQuotaPendingLocked(channelId int, day int64, usage channelQuotaUsage, delay time.Duration) {
	days := channelQuotaPending[channelId]
	if days == nil {
		days = map[int64]channelQuotaUsage{}
		channelQuotaPending[channelId] = days
	}
	days[day] = days[day].add(usage)
	if channelQuotaFlushTimer == nil {
		channelQuotaFlushTimer = time.AfterFunc(delay, FlushChannelQuotaLimitUsage)
	}
}

// withPendingLocked adds this node's queued usage to a limit read from the
// database. The caller holds channelQuotaLimitMu.
func withPendingLocked(limit ChannelQuotaLimit) ChannelQuotaLimit {
	days, now := channelQuotaPending[limit.ChannelId], time.Now()
	for _, day := range slices.Sorted(maps.Keys(days)) {
		limit = limit.withUsage(day, days[day], now)
	}
	return limit
}

// channelQuotaRow is the usage one flush writes to the limit of a channel, the
// earliest day first. Usually that is one day; around midnight it can be two.
type channelQuotaRow struct {
	channelId int
	days      []channelQuotaDay
}

type channelQuotaDay struct {
	day   int64
	usage channelQuotaUsage
}

// write adds the usage with one statement per day and drops each day it has
// written. The row starts again at the first usage of a new day; usage of a day
// that is over no longer counts then. A row can also be ahead of a day that is
// not over here, when its last writer has another time zone or a clock ahead:
// the usage counts into the period of the row, or a limit would not hold until
// the days meet.
func (r *channelQuotaRow) write(db *gorm.DB) error {
	const newDay, overDay = "daily_reset = ? AND period_start < ?", "? AND daily_reset = ? AND period_start > ?"
	for len(r.days) > 0 {
		day, usage := r.days[0].day, r.days[0].usage
		over := day < channelQuotaPeriodStart(time.Now())
		used := func(column string, delta int64) clause.Assignment {
			return clause.Assignment{Column: clause.Column{Name: column}, Value: gorm.Expr(
				"CASE WHEN "+newDay+" THEN ? WHEN "+overDay+" THEN "+column+" WHEN "+column+" + ? < 0 THEN 0 ELSE "+column+" + ? END",
				true, day, max(delta, 0), over, true, day, delta, delta)}
		}
		if err := db.Model(&ChannelQuotaLimit{}).Where("channel_id = ?", r.channelId).Clauses(clause.Set{
			used("used_quota", usage.quota),
			used("used_count", usage.count),
			{Column: clause.Column{Name: "updated_at"}, Value: common.GetTimestamp()},
			// Last: MySQL evaluates the assignments from left to right, and the
			// ones above need the old value.
			{Column: clause.Column{Name: "period_start"}, Value: gorm.Expr("CASE WHEN "+newDay+" THEN ? ELSE period_start END", true, day, day)},
		}).Updates(map[string]any{}).Error; err != nil {
			return err
		}
		r.days = r.days[1:]
	}
	return nil
}

// FlushChannelQuotaLimitUsage writes the queued usage of limited channels now.
// It runs by itself channelQuotaFlushDelay after the first usage that is not
// written yet; the shutdown calls it too.
func FlushChannelQuotaLimitUsage() {
	channelQuotaFlushMu.Lock()
	defer channelQuotaFlushMu.Unlock()
	channelQuotaLimitMu.Lock()
	if channelQuotaFlushTimer != nil {
		channelQuotaFlushTimer.Stop()
		channelQuotaFlushTimer = nil
	}
	rows := make([]*channelQuotaRow, 0, len(channelQuotaPending))
	for channelId, days := range channelQuotaPending {
		row := &channelQuotaRow{channelId: channelId}
		for _, day := range slices.Sorted(maps.Keys(days)) {
			row.days = append(row.days, channelQuotaDay{day, days[day]})
		}
		rows = append(rows, row)
		channelQuotaWriting[channelId] = totalChannelQuotaUsage(days)
	}
	clear(channelQuotaPending)
	channelQuotaLimitMu.Unlock()
	if len(rows) == 0 {
		return
	}

	// finish puts back what was not written and lets a reload that ran at the
	// same time keep this node's numbers: the rows it read may contain the
	// usage or not.
	finish := func(row *channelQuotaRow) {
		channelQuotaLimitMu.Lock()
		defer channelQuotaLimitMu.Unlock()
		if _, writing := channelQuotaWriting[row.channelId]; !writing {
			return // the exit has logged it
		}
		for _, unwritten := range row.days {
			addChannelQuotaPendingLocked(row.channelId, unwritten.day, unwritten.usage, channelQuotaFlushRetryDelay)
		}
		delete(channelQuotaWriting, row.channelId)
		channelQuotaLimitGeneration++
		channelQuotaLimitWrites[row.channelId] = channelQuotaLimitGeneration
	}
	untried, err := writeEach(rows, func(db *gorm.DB, row *channelQuotaRow) error {
		return row.write(db)
	}, func(row *channelQuotaRow, err error) {
		if err != nil && IsWriteResultUnknown(err) {
			common.SysError(common.LogText("the connection was lost while the usage of limited channel %d was written, it is not known whether it counted: quota %+d, requests %+d: %v",
				row.channelId, row.days[0].usage.quota, row.days[0].usage.count, err))
			row.days = row.days[1:]
		} else if err != nil {
			common.SysError(common.LogText("the usage of limited channel %d was not written and is kept: %v", row.channelId, err))
		}
		finish(row)
	})
	for _, row := range untried {
		finish(row)
	}
	if err != nil {
		common.SysError(common.LogText("the database cannot be reached, the usage of %d limited channels is kept: %v", len(untried), err))
	}
}

func totalChannelQuotaUsage(days map[int64]channelQuotaUsage) (total channelQuotaUsage) {
	for _, usage := range days {
		total = total.add(usage)
	}
	return total
}

// logUnsavedChannelQuotaUsage logs at exit the usage of limited channels that
// did not reach the database, and takes it away.
func logUnsavedChannelQuotaUsage() {
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	describe := func(channelId int, usage channelQuotaUsage) string {
		return common.LogText("limited channel %d: quota %+d, requests %+d", channelId, usage.quota, usage.count)
	}
	for channelId, days := range channelQuotaPending {
		common.SysError(common.LogText("usage at exit: not written, please correct it: %s", describe(channelId, totalChannelQuotaUsage(days))))
	}
	for channelId, usage := range channelQuotaWriting {
		common.SysError(common.LogText("usage at exit: it is not known whether it was written, please check: %s", describe(channelId, usage)))
	}
	clear(channelQuotaPending)
	clear(channelQuotaWriting)
}

func channelQuotaLimits() map[int]ChannelQuotaLimit {
	snapshot := channelQuotaLimitCurrent.Load()
	if snapshot == nil || !snapshot.complete {
		return loadFirstChannelQuotaLimits()
	}
	if time.Since(snapshot.loadedAt) >= channelQuotaLimitRefreshInterval &&
		channelQuotaLimitReloading.CompareAndSwap(false, true) {
		db := DB
		go func() {
			defer channelQuotaLimitReloading.Store(false)
			defer func() {
				if r := recover(); r != nil {
					common.SysError(common.LogText("channel quota limit reload panicked, keeping the previous limits: %v", r))
				}
			}()
			reloadChannelQuotaLimits(db)
		}()
	}
	return snapshot.limits
}

// loadFirstChannelQuotaLimits loads the snapshot while there is none yet;
// concurrent callers wait for the same load.
func loadFirstChannelQuotaLimits() map[int]ChannelQuotaLimit {
	channelQuotaLimitFirstLoad.Lock()
	defer channelQuotaLimitFirstLoad.Unlock()
	if snapshot := channelQuotaLimitCurrent.Load(); snapshot != nil && snapshot.complete {
		return snapshot.limits
	}
	reloadChannelQuotaLimits(DB)
	return channelQuotaLimitCurrent.Load().limits
}

// reloadChannelQuotaLimits replaces the snapshot with the limits in db, keeping
// the local changes made while the query ran. When the query fails, the
// current limits stay in use until the next refresh interval.
func reloadChannelQuotaLimits(db *gorm.DB) {
	channelQuotaLimitMu.Lock()
	since := channelQuotaLimitGeneration
	channelQuotaLimitMu.Unlock()

	var rows []ChannelQuotaLimit
	var err error
	if db != nil {
		err = db.Find(&rows).Error
	}

	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	var current map[int]ChannelQuotaLimit
	if snapshot := channelQuotaLimitCurrent.Load(); snapshot != nil {
		current = snapshot.limits
	}
	limits := current
	if err != nil {
		common.SysLog("failed to load channel quota limits: " + err.Error())
		if limits == nil {
			limits = map[int]ChannelQuotaLimit{}
		}
	} else {
		limits = make(map[int]ChannelQuotaLimit, len(rows))
		for _, row := range rows {
			limits[row.ChannelId] = withPendingLocked(row)
		}
		keepCurrent := func(channelId int) {
			if limit, ok := current[channelId]; ok {
				limits[channelId] = limit
			} else {
				delete(limits, channelId)
			}
		}
		for channelId, generation := range channelQuotaLimitWrites {
			if generation <= since {
				// The query started after this change and has read it.
				delete(channelQuotaLimitWrites, channelId)
				continue
			}
			keepCurrent(channelId)
		}
		for channelId := range channelQuotaWriting {
			// The query may have read the usage or not.
			keepCurrent(channelId)
		}
	}
	channelQuotaLimitCurrent.Store(&channelQuotaLimitSnapshot{limits: limits, loadedAt: time.Now(), complete: true})
}

// storeChannelQuotaLimit installs the row a change of this node left in the
// database (nil: the channel has no limit any more) and returns it with the
// usage of this node that is not in it yet.
func storeChannelQuotaLimit(channelId int, limit *ChannelQuotaLimit) *ChannelQuotaLimit {
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	if limit != nil {
		current := withPendingLocked(*limit)
		limit = &current
	}
	replaceChannelQuotaLimitLocked(channelId, limit)
	channelQuotaLimitGeneration++
	channelQuotaLimitWrites[channelId] = channelQuotaLimitGeneration
	return limit
}

// replaceChannelQuotaLimitLocked replaces one entry of the snapshot (nil
// removes it). The caller holds channelQuotaLimitMu.
func replaceChannelQuotaLimitLocked(channelId int, limit *ChannelQuotaLimit) {
	next := &channelQuotaLimitSnapshot{}
	if current := channelQuotaLimitCurrent.Load(); current != nil {
		*next = *current
	}
	limits := make(map[int]ChannelQuotaLimit, len(next.limits)+1)
	maps.Copy(limits, next.limits)
	if limit == nil {
		delete(limits, channelId)
	} else {
		limits[channelId] = *limit
	}
	next.limits = limits
	channelQuotaLimitCurrent.Store(next)
}

// ChannelQuotaExhaustion reports whether the channel reached its quota limit and
// the custom message to show (empty means the default text).
func ChannelQuotaExhaustion(channelId int) (bool, string) {
	limit, ok := channelQuotaLimits()[channelId]
	if !ok || !limit.Exhausted(time.Now()) {
		return false, ""
	}
	return true, limit.Message
}

// dropQuotaExhaustedChannels removes channels that reached their quota limit.
// When that empties a non-empty list it returns the error to report, carrying
// the first custom message set on those channels.
func dropQuotaExhaustedChannels(ids []int) ([]int, *ChannelQuotaExhaustedError) {
	limits := channelQuotaLimits()
	if len(limits) == 0 || len(ids) == 0 {
		return ids, nil
	}
	now := time.Now()
	kept := make([]int, 0, len(ids))
	var exhausted *ChannelQuotaExhaustedError
	for _, id := range ids {
		if limit, ok := limits[id]; ok && limit.Exhausted(now) {
			// Prefer the first custom message among the exhausted channels.
			if exhausted == nil {
				exhausted = &ChannelQuotaExhaustedError{}
			}
			if exhausted.Message == "" {
				exhausted.Message = limit.Message
			}
			continue
		}
		kept = append(kept, id)
	}
	if len(kept) > 0 {
		return kept, nil
	}
	return kept, exhausted
}

// AddChannelQuotaLimitUsage records consumed (or refunded, when negative)
// quota and billed requests against the channel's limit, if it has one. It
// counts on this node at once and reaches the database, and with it the other
// nodes, with the next flush; the request does not wait for that.
func AddChannelQuotaLimitUsage(channelId int, quota int, requests int) {
	if (quota == 0 && requests == 0) || channelId <= 0 {
		return
	}
	if _, limited := channelQuotaLimits()[channelId]; !limited {
		return
	}
	now := time.Now()
	day := channelQuotaPeriodStart(now)
	usage := channelQuotaUsage{quota: int64(quota), count: int64(requests)}
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	limit, limited := channelQuotaLimitCurrent.Load().limits[channelId]
	if !limited {
		return
	}
	limit = limit.withUsage(day, usage, now)
	replaceChannelQuotaLimitLocked(channelId, &limit)
	addChannelQuotaPendingLocked(channelId, day, usage, channelQuotaFlushDelay)
}

// GetChannelQuotaLimits lists every configured limit from the database, with
// the usage of this node that is not there yet.
func GetChannelQuotaLimits() ([]ChannelQuotaLimit, error) {
	var rows []ChannelQuotaLimit
	if err := DB.Order("channel_id").Find(&rows).Error; err != nil {
		return nil, err
	}
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	for i := range rows {
		rows[i] = withPendingLocked(rows[i])
	}
	return rows, nil
}

// takeChannelQuotaPending removes a channel's queued usage. restore puts it
// back. The caller holds channelQuotaFlushMu.
func takeChannelQuotaPending(channelId int) (restore func()) {
	channelQuotaLimitMu.Lock()
	defer channelQuotaLimitMu.Unlock()
	days := channelQuotaPending[channelId]
	delete(channelQuotaPending, channelId)
	return func() {
		channelQuotaLimitMu.Lock()
		defer channelQuotaLimitMu.Unlock()
		for day, usage := range days {
			addChannelQuotaPendingLocked(channelId, day, usage, channelQuotaFlushDelay)
		}
	}
}

// SetChannelQuotaLimit creates or updates a channel's limits, keeping its usage.
// With both limits at 0 the limit is removed and nil is returned.
func SetChannelQuotaLimit(channelId int, limitQuota int64, limitCount int64, dailyReset bool, message string) (*ChannelQuotaLimit, error) {
	limitQuota, limitCount = max(limitQuota, 0), max(limitCount, 0)
	channelQuotaFlushMu.Lock()
	defer channelQuotaFlushMu.Unlock()
	if limitQuota == 0 && limitCount == 0 {
		restore := takeChannelQuotaPending(channelId)
		if err := DB.Where("channel_id = ?", channelId).Delete(&ChannelQuotaLimit{}).Error; err != nil {
			restore()
			return nil, err
		}
		storeChannelQuotaLimit(channelId, nil)
		return nil, nil
	}
	now := time.Now()
	var saved ChannelQuotaLimit
	err := DB.Transaction(func(tx *gorm.DB) error {
		var rows []ChannelQuotaLimit
		if err := lockForUpdate(tx).Where("channel_id = ?", channelId).Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			saved = ChannelQuotaLimit{
				ChannelId: channelId, LimitQuota: limitQuota, LimitCount: limitCount, DailyReset: dailyReset, Message: message,
				PeriodStart: channelQuotaPeriodStart(now), UpdatedAt: now.Unix(),
			}
			return tx.Create(&saved).Error
		}
		row := rows[0]
		row.LimitQuota, row.LimitCount, row.DailyReset, row.Message, row.UpdatedAt = limitQuota, limitCount, dailyReset, message, now.Unix()
		saved = row
		return tx.Model(&ChannelQuotaLimit{}).Where("channel_id = ?", channelId).Updates(map[string]any{
			"limit_quota": row.LimitQuota,
			"limit_count": row.LimitCount,
			"daily_reset": row.DailyReset,
			"message":     row.Message,
			"updated_at":  row.UpdatedAt,
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return storeChannelQuotaLimit(channelId, &saved), nil
}

// ResetChannelQuotaLimitUsage sets the channel's counted usage and requests back to zero.
func ResetChannelQuotaLimitUsage(channelId int) (*ChannelQuotaLimit, error) {
	channelQuotaFlushMu.Lock()
	defer channelQuotaFlushMu.Unlock()
	restore := takeChannelQuotaPending(channelId)
	now := time.Now()
	var saved ChannelQuotaLimit
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where("channel_id = ?", channelId).First(&saved).Error; err != nil {
			return err
		}
		saved.UsedQuota, saved.UsedCount, saved.PeriodStart, saved.UpdatedAt = 0, 0, channelQuotaPeriodStart(now), now.Unix()
		return tx.Model(&ChannelQuotaLimit{}).Where("channel_id = ?", channelId).Updates(map[string]any{
			"used_quota":   saved.UsedQuota,
			"used_count":   saved.UsedCount,
			"period_start": saved.PeriodStart,
			"updated_at":   saved.UpdatedAt,
		}).Error
	})
	if err != nil {
		restore()
		return nil, err
	}
	return storeChannelQuotaLimit(channelId, &saved), nil
}

// dropQuotaExhaustedAbilities is dropQuotaExhaustedChannels for the
// database (no memory cache) selection path.
func dropQuotaExhaustedAbilities(abilities []Ability) ([]Ability, *ChannelQuotaExhaustedError) {
	ids := make([]int, 0, len(abilities))
	for _, ability := range abilities {
		ids = append(ids, ability.ChannelId)
	}
	keptIds, exhausted := dropQuotaExhaustedChannels(ids)
	if len(keptIds) == len(ids) {
		return abilities, nil
	}
	keep := make(map[int]struct{}, len(keptIds))
	for _, id := range keptIds {
		keep[id] = struct{}{}
	}
	kept := make([]Ability, 0, len(keptIds))
	for _, ability := range abilities {
		if _, ok := keep[ability.ChannelId]; ok {
			kept = append(kept, ability)
		}
	}
	return kept, exhausted
}
