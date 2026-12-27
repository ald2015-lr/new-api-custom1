package model

import (
	"context"
	"math"
	"strings"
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
	// Detailed tells that LogHourUsage has the hour too. A row of an older
	// version has none, and gets it later.
	Detailed bool
}

// LogHourUsage is what the consumption logs of one hour add up to: by channel,
// model and group together, and by each of them alone. The statistics with one of
// these filters read only the few rows of that kind. Together there may be
// thousands in an hour: two filters find theirs in the index of the channel or
// the model.
type LogHourUsage struct {
	Kind      int    `gorm:"primaryKey;autoIncrement:false;index:idx_log_hour_usages_channel,priority:1;index:idx_log_hour_usages_model,priority:1"`
	StartedAt int64  `gorm:"primaryKey;autoIncrement:false;index:idx_log_hour_usages_channel,priority:3;index:idx_log_hour_usages_model,priority:3"`
	Number    int    `gorm:"primaryKey;autoIncrement:false"` // within the hour and kind
	ChannelId int    `gorm:"bigint;index:idx_log_hour_usages_channel,priority:2;index:idx_log_hour_usages_model,priority:5"`
	ModelName string `gorm:"size:191;index:idx_log_hour_usages_channel,priority:4;index:idx_log_hour_usages_model,priority:2"`
	UseGroup  string `gorm:"size:191;index:idx_log_hour_usages_channel,priority:5;index:idx_log_hour_usages_model,priority:4"`
	Quota     int64  `gorm:"bigint;index:idx_log_hour_usages_channel,priority:6;index:idx_log_hour_usages_model,priority:6"`
}

const (
	logUsageTogether = iota
	logUsageByChannel
	logUsageByModel
	logUsageByGroup
)

// The kinds come first in the primary key, so a condition on the time names them.
var logUsageKinds = []int{logUsageTogether, logUsageByChannel, logUsageByModel, logUsageByGroup}

// FillLogHours adds the missing LogHours, the latest first, and then the
// LogHourUsage of the hours without one, and returns how many hours it completed.
// It reads at most a day of logs at a time, less when that takes too long, and
// rests as long as each read took, so that it never keeps the database busy.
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
	for _, step := range []struct {
		present string
		add     func(ctx context.Context, from int64, until int64) error
	}{
		{"started_at >= ?", addLogHours},
		{"detailed AND started_at >= ?", addLogHourUsages},
	} {
		var starts []int64
		if err := LOG_DB.WithContext(ctx).Model(&LogHour{}).Where(step.present, begin).Pluck("started_at", &starts).Error; err != nil {
			return added, err
		}
		if added, err = fillLogHours(ctx, begin, end, starts, step.add); err != nil {
			return added, err
		}
	}
	// What a cleanup of the logs left behind.
	return added, LOG_DB.WithContext(ctx).Where("kind IN ? AND started_at < ?", logUsageKinds, begin-logHour).Delete(&LogHourUsage{}).Error
}

// fillLogHours calls add for the hours between two whole hours that are not
// among starts, for several in a row at a time.
func fillLogHours(ctx context.Context, begin int64, end int64, starts []int64, add func(ctx context.Context, from int64, until int64) error) (added int, err error) {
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
		err := add(ctx, from, until)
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
	ctx, cancel := context.WithTimeout(ctx, logPageTimeout+logTimeoutMargin)
	defer cancel()
	db := LOG_DB.WithContext(ctx)
	var used []LogHour
	err := db.Table("logs").Select(logPageColumns(db, "created_at - created_at % 3600 AS started_at, SUM(quota) AS quota", timeUsageHint)).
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

// addLogHourUsages stores the LogHourUsage of every hour between two whole
// hours, which have a LogHour already.
func addLogHourUsages(ctx context.Context, from int64, until int64) error {
	ctx, cancel := context.WithTimeout(ctx, logPageTimeout+logTimeoutMargin)
	defer cancel()
	db := LOG_DB.WithContext(ctx)
	var together []LogHourUsage
	err := db.Table("logs").
		Select(logPageColumns(db, "created_at - created_at % 3600 AS started_at, COALESCE(channel_id, 0) AS channel_id, COALESCE(model_name, '') AS model_name, COALESCE("+logGroupCol+", '') AS use_group, SUM(quota) AS quota", "INDEX(logs idx_created_at_id)")).
		Where("type = ? AND created_at >= ? AND created_at < ?", LogTypeConsume, from, until).
		Group("created_at - created_at % 3600, COALESCE(channel_id, 0), COALESCE(model_name, ''), COALESCE(" + logGroupCol + ", '')").
		Scan(&together).Error
	if err != nil {
		return err
	}
	var usages []LogHourUsage
	added := map[LogHourUsage]int{} // where in usages
	for _, usage := range together {
		hour, quota := usage.StartedAt, usage.Quota
		for _, usage := range []LogHourUsage{
			{Kind: logUsageTogether, StartedAt: hour, ChannelId: usage.ChannelId, ModelName: usage.ModelName, UseGroup: usage.UseGroup},
			{Kind: logUsageByChannel, StartedAt: hour, ChannelId: usage.ChannelId},
			{Kind: logUsageByModel, StartedAt: hour, ModelName: usage.ModelName},
			{Kind: logUsageByGroup, StartedAt: hour, UseGroup: usage.UseGroup},
		} {
			at, found := added[usage]
			if !found {
				at = len(usages)
				added[usage] = at
				usages = append(usages, usage)
			}
			usages[at].Quota += quota
		}
	}
	numbers := map[[2]int64]int{}
	for i := range usages {
		hour := [2]int64{int64(usages[i].Kind), usages[i].StartedAt}
		usages[i].Number = numbers[hour]
		numbers[hour]++
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// Those of an hour whose LogHour was deleted to have it added up again.
		if err := tx.Where("kind IN ? AND started_at >= ? AND started_at < ?", logUsageKinds, from, until).Delete(&LogHourUsage{}).Error; err != nil {
			return err
		}
		if len(usages) > 0 {
			if err := tx.CreateInBatches(&usages, 1000).Error; err != nil {
				return err
			}
		}
		return tx.Model(&LogHour{}).Where("started_at >= ? AND started_at < ?", from, until).Update("detailed", true).Error
	})
}

// summedByHour reports whether LogHour and LogHourUsage know what the
// consumption logs of the filter add up to.
func (f LogFilter) summedByHour(userId int) bool {
	return userId == 0 && f.Username == "" && f.TokenName == "" && f.Ip == "" && !common.UsingLogDatabase(common.DatabaseTypeClickHouse)
}

// storedLogHours returns what the logs of the filter add up to in each hour
// that was stored, of the whole hours from start until, the oldest first.
func storedLogHours(db *gorm.DB, filter LogFilter, start int64, until int64) (hours []LogHour, err error) {
	// A cleanup deletes the oldest logs; the hours before the oldest one left
	// do not count any more.
	const period = "h.started_at >= ? AND h.started_at <= ? AND h.started_at >= (SELECT MIN(created_at) FROM logs)"
	if filter.ModelName == "" && filter.Channel == 0 && filter.Group == "" {
		err = db.Table("log_hours AS h").Select(logPageColumns(db, "h.started_at, h.quota", "")).
			Where(period, start, until-logHour).Order("h.started_at").Find(&hours).Error
		return hours, err
	}
	kind := logUsageTogether
	switch {
	case filter.ModelName == "" && filter.Group == "":
		kind = logUsageByChannel
	case filter.Channel == 0 && filter.Group == "":
		kind = logUsageByModel
	case filter.Channel == 0 && filter.ModelName == "":
		kind = logUsageByGroup
	}
	columns := "u.started_at, SUM(u.quota) AS quota"
	if kind == logUsageTogether && common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// It would rather read all of these hours than those of several models.
		columns = "/*+ INDEX(u idx_log_hour_usages_channel, idx_log_hour_usages_model) */ " + columns
	}
	used := db.Table("log_hour_usages AS u").Select(columns).
		Where("u.kind = ? AND u.started_at >= ? AND u.started_at <= ?", kind, start, until-logHour).Group("u.started_at")
	if filter.Channel != 0 {
		used = used.Where("u.channel_id = ?", filter.Channel)
	}
	if filter.Group != "" {
		used = used.Where("u.use_group = ?", filter.Group)
	}
	names := filter.ModelName
	if kind == logUsageTogether && strings.Contains(names, "%") {
		// The index has those of a model, not of a pattern.
		models, err := applyExplicitLogTextFilter(db.Model(&LogHourUsage{}).Where("kind = ?", logUsageByModel), "model_name", names)
		if err != nil {
			return nil, err
		}
		var matching []string
		if err := models.Distinct(logPageColumns(db, "model_name", "")).Pluck("model_name", &matching).Error; err != nil {
			return nil, err
		}
		if len(matching) <= logNamesMost {
			// Without any it finds nothing.
			used, names = used.Where("u.model_name IN ?", matching), ""
		}
	}
	if used, err = applyExplicitLogTextFilter(used, "u.model_name", names); err != nil {
		return nil, err
	}
	err = db.Table("log_hours AS h").Select(logPageColumns(db, "h.started_at, COALESCE(used.quota, 0) AS quota", "")).
		Joins("LEFT JOIN (?) AS used ON used.started_at = h.started_at", used).
		Where("h.detailed").Where(period, start, until-logHour).Order("h.started_at").Find(&hours).Error
	return hours, err
}

// sumQuota sums the consumption the filter matches, of the user or with userId 0
// of all users. It reads the logs in one of indexes, and only for the times that
// no LogHour covers when the filter allows that: usually the last one or two
// hours.
func sumQuota(db *gorm.DB, userId int, filter LogFilter, indexes string) (total int64, err error) {
	filter.Type, filter.ExcludeTypes = LogTypeConsume, nil
	hint := logIndexHint(indexes)
	if filter.summedByHour(userId) && filter.ModelName == "" && filter.Channel == 0 && filter.Group == "" {
		hint = timeUsageHint
	}
	addLogs := func(filter LogFilter) error {
		var quota int64
		tx, err := selectLogs(db.Table("logs"), userId, filter)
		if err != nil {
			return err
		}
		err = tx.Select(logPageColumns(db, "COALESCE(SUM(quota), 0)", hint)).Scan(&quota).Error
		total += quota
		return err
	}
	if !filter.summedByHour(userId) {
		err = addLogs(filter)
		return total, err
	}
	until := int64(math.MaxInt64)
	if filter.EndTimestamp != 0 {
		until = filter.EndTimestamp + 1
	}
	hours, err := storedLogHours(db, filter, filter.StartTimestamp, until)
	if err != nil {
		if logPageError(err, nil) != nil {
			return 0, err
		}
		// Only a master node creates the tables; until then the logs do.
		hours = nil
	}
	part := filter
	for _, hour := range hours {
		if part.StartTimestamp < hour.StartedAt {
			part.EndTimestamp = hour.StartedAt - 1
			if err := addLogs(part); err != nil {
				return 0, err
			}
		}
		total += hour.Quota
		part.StartTimestamp = hour.StartedAt + logHour
	}
	if part.StartTimestamp < until {
		part.EndTimestamp = filter.EndTimestamp
		err = addLogs(part)
	}
	return total, err
}
