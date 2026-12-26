package model

import (
	"context"
	"math"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/types"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	logHour = int64(3600)
	// logHourSettled is how long after its end no log is written into an hour
	// any more: a log gets its time just before it is stored.
	logHourSettled = 15 * 60
	// logHoursKept bounds how far back FillLogHours goes.
	logHoursKept = 400 * 24 * logHour
	// timeUsageHint reads the logs of a period from the index alone. MySQL
	// ignores it while that index is missing.
	timeUsageHint = "INDEX(logs idx_logs_time_usage)"
)

// LogHour is what all consumption logs of one hour add up to, so that the
// statistics of a month need not read millions of logs. FillLogHours writes it
// once, after the hour ended.
type LogHour struct {
	StartedAt int64 `gorm:"primaryKey;autoIncrement:false"`
	Quota     int64 `gorm:"bigint"`
}

// FillLogHours adds the missing LogHours, the latest first, and returns how
// many it added. It reads at most a day of logs at a time, less when that takes
// too long, and rests as long as each read took, so that it never keeps the
// database busy.
func FillLogHours(ctx context.Context) (added int, err error) {
	var oldest *int64
	if err := LOG_DB.WithContext(ctx).Model(&Log{}).Select("MIN(created_at)").Scan(&oldest).Error; err != nil || oldest == nil {
		return 0, err
	}
	end := common.GetTimestamp() - logHourSettled
	end -= end % logHour
	// The hour of the oldest log may have lost some to a cleanup.
	begin := max(*oldest+logHour-1, end-logHoursKept)
	begin -= begin % logHour
	var starts []int64
	if err := LOG_DB.WithContext(ctx).Model(&LogHour{}).Where("started_at >= ?", begin).Pluck("started_at", &starts).Error; err != nil {
		return 0, err
	}
	stored := types.NewSet[int64]()
	for _, start := range starts {
		stored.Add(start)
	}
	atOnce := 24 * logHour
	for until := end; until > begin; {
		from := until - logHour
		if stored.Contains(from) {
			until = from
			continue
		}
		for from > begin && until-from < atOnce && !stored.Contains(from-logHour) {
			from -= logHour
		}
		started := time.Now()
		err := addLogHours(ctx, from, until)
		switch {
		case err == nil:
			added += int((until - from) / logHour)
			until = from
		case ctx.Err() == nil && logPageError(err, nil) != nil && until-from > logHour:
			atOnce = (until - from) / logHour / 2 * logHour
		default:
			return added, err
		}
		select {
		case <-ctx.Done():
			return added, ctx.Err()
		case <-time.After(time.Since(started)):
		}
	}
	return added, nil
}

// addLogHours stores every hour between two whole hours.
func addLogHours(ctx context.Context, from int64, until int64) error {
	ctx, cancel := context.WithTimeout(ctx, logPageTimeout+time.Second)
	defer cancel()
	db := LOG_DB.WithContext(ctx)
	var used []LogHour
	err := db.Table("logs").Select(logPageColumns("created_at - created_at % 3600 AS started_at, SUM(quota) AS quota", timeUsageHint)).
		Where("type = ? AND created_at >= ? AND created_at < ?", LogTypeConsume, from, until).
		Group("started_at").Scan(&used).Error
	if err != nil {
		return err
	}
	hours := make([]LogHour, (until-from)/logHour)
	for i := range hours {
		hours[i].StartedAt = from + int64(i)*logHour
	}
	for _, hour := range used {
		hours[(hour.StartedAt-from)/logHour].Quota = hour.Quota
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&hours).Error
}

// sumSiteQuota sums the consumption of all users from start to end, both
// included; 0 leaves that side open. It reads the logs only for the times that
// no LogHour covers: usually the last one or two hours.
func sumSiteQuota(db *gorm.DB, start int64, end int64) (total int64, err error) {
	until := int64(math.MaxInt64)
	if end != 0 {
		until = end + 1
	}
	// A cleanup deletes the oldest logs; the hours before the oldest one left
	// do not count any more.
	var hours []LogHour
	err = db.Where("started_at >= ? AND started_at <= ? AND started_at >= (SELECT MIN(created_at) FROM logs)", start, until-logHour).
		Order("started_at").Find(&hours).Error
	if err != nil {
		if logPageError(err, nil) != nil {
			return 0, err
		}
		// Only a master node creates the table; until then the logs do.
		hours = nil
	}
	next := start
	addLogs := func(before int64) error {
		var quota int64
		err := db.Table("logs").Select(logPageColumns("COALESCE(SUM(quota), 0)", timeUsageHint)).
			Where("type = ? AND created_at >= ? AND created_at < ?", LogTypeConsume, next, before).Scan(&quota).Error
		total += quota
		return err
	}
	for _, hour := range hours {
		if next < hour.StartedAt {
			if err := addLogs(hour.StartedAt); err != nil {
				return 0, err
			}
		}
		total += hour.Quota
		next = hour.StartedAt + logHour
	}
	if next < until {
		err = addLogs(until)
	}
	return total, err
}
