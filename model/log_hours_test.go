package model

import (
	"fmt"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSiteStatisticsUseTheLogHours(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useInviteTestDatabase(t, dialect, "", &Log{}, &User{}, &LogHour{}, &LogHourUsage{})
			previousLogDB, previousLogType := LOG_DB, common.LogDatabaseType()
			LOG_DB = db
			common.SetLogDatabaseType(common.MainDatabaseType())
			initCol()
			t.Cleanup(func() {
				LOG_DB = previousLogDB
				common.SetLogDatabaseType(previousLogType)
				initCol()
			})
			sum := func(start, end int64) int {
				stat, err := SumUsedQuota(0, LogFilter{StartTimestamp: start, EndTimestamp: end})
				require.NoError(t, err)
				return stat.Quota
			}
			added, err := FillLogHours(t.Context())
			require.NoError(t, err)
			assert.Zero(t, added, "no logs, no hours")
			assert.Zero(t, sum(0, 0))

			// Every 20 minutes one log for 60 hours, each of another quota, none
			// for some hours, and one of another type at the same times.
			now := common.GetTimestamp()
			thisHour := now - now%3600
			first := thisHour - 60*3600 + 600
			var logs []Log
			for at := first; at <= now; at += 1200 {
				if hour := (at - first) / 3600; hour >= 20 && hour < 23 {
					continue
				}
				logs = append(logs,
					Log{UserId: 1, Type: LogTypeConsume, CreatedAt: at, Quota: int(at-first)/1200 + 1000, ModelName: "m"},
					Log{UserId: 1, Type: LogTypeError, CreatedAt: at, Quota: 1_000_000})
			}
			require.NoError(t, db.CreateInBatches(logs, 100).Error)
			periods := [][2]int64{
				{0, 0}, {first, 0}, {0, now}, {first + 1, now},
				{thisHour - 48*3600, thisHour - 24*3600 - 1},         // whole hours
				{thisHour - 48*3600 + 7, thisHour - 24*3600},         // parts of hours
				{thisHour - 30*3600 + 60, thisHour - 30*3600 + 1800}, // inside one hour
				{thisHour - 2*3600, thisHour + 24*3600 - 1},          // until tonight
				{thisHour + 7200, thisHour + 9000}, {first - 7200, first - 1},
			}
			want := make([]int, len(periods))
			for i, period := range periods {
				for _, log := range logs {
					if log.Type == LogTypeConsume && log.CreatedAt >= period[0] && (period[1] == 0 || log.CreatedAt <= period[1]) {
						want[i] += log.Quota
					}
				}
				assert.Equal(t, want[i], sum(period[0], period[1]), "before the hours are there: %v", period)
			}

			added, err = FillLogHours(t.Context())
			require.NoError(t, err)
			var hours []LogHour
			require.NoError(t, db.Order("started_at").Find(&hours).Error)
			assert.Len(t, hours, added)
			assert.Equal(t, thisHour-59*3600, hours[0].StartedAt, "the hour of the oldest log is left out")
			assert.LessOrEqual(t, hours[len(hours)-1].StartedAt+3600+logHourSettled, common.GetTimestamp())
			assert.GreaterOrEqual(t, len(hours), 57)
			// Hours that are missing in the middle are read from the logs.
			require.NoError(t, db.Where("started_at IN ?", []int64{hours[5].StartedAt, hours[30].StartedAt}).Delete(&LogHour{}).Error)
			for i, period := range periods {
				assert.Equal(t, want[i], sum(period[0], period[1]), "with the hours: %v", period)
			}
			added, err = FillLogHours(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 2, added, "only the missing hours are added")

			// The logs of a stored hour are not read again.
			require.NoError(t, db.Model(&LogHour{}).Where("started_at = ?", hours[40].StartedAt).Update("quota", hours[40].Quota+5).Error)
			assert.Equal(t, want[0]+5, sum(0, 0))
			// A cleanup of old logs takes their hours out of the statistics.
			cut := thisHour - 10*3600 + 1300
			require.NoError(t, db.Where("created_at < ?", cut).Delete(&Log{}).Error)
			left := 0
			for _, log := range logs {
				if log.Type == LogTypeConsume && log.CreatedAt >= cut {
					left += log.Quota
				}
			}
			assert.Equal(t, left, sum(0, 0))
			// A slave node may run before the master has created the table.
			require.NoError(t, db.Migrator().DropTable(&LogHour{}))
			assert.Equal(t, left, sum(0, 0))
			// Other filters read the logs.
			stat, err := SumUsedQuota(0, LogFilter{ModelName: "m"})
			require.NoError(t, err)
			assert.Equal(t, left, stat.Quota)
		})
	}
}

// One statement for millions of logs locks them all until it ends, and an error
// near the end undoes all of it. PostgreSQL and SQLite ignored the limit.
func TestOldLogsAreDeletedInBatches(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useInviteTestDatabase(t, dialect, "", &Log{})
			previousLogDB, previousLogType := LOG_DB, common.LogDatabaseType()
			LOG_DB = db
			common.SetLogDatabaseType(common.MainDatabaseType())
			t.Cleanup(func() {
				LOG_DB = previousLogDB
				common.SetLogDatabaseType(previousLogType)
			})
			var logs []Log
			for i := range 30 {
				logs = append(logs, Log{UserId: 1, CreatedAt: 1000 + int64(i)})
			}
			require.NoError(t, db.Create(&logs).Error)
			for _, want := range []int64{10, 10, 5, 0} {
				deleted, err := DeleteOldLogBatch(t.Context(), 1025, 10)
				require.NoError(t, err)
				assert.Equal(t, want, deleted)
			}
			var left []int64
			require.NoError(t, db.Model(&Log{}).Order("created_at").Pluck("created_at", &left).Error)
			assert.Equal(t, []int64{1025, 1026, 1027, 1028, 1029}, left)
		})
	}
}

// The statistics with two filters do not go through every combination of channel,
// model and group that was used in each hour.
func TestLogSumsWithTwoFiltersReadTheirCombinationsOnly(t *testing.T) {
	const hours, channels, models, groups = 200, 20, 10, 5
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{}, &Channel{}, &LogHour{}, &LogHourUsage{})
	now := common.GetTimestamp()
	end := now - now%logHour - logHour
	var stored []LogHour
	var usages []LogHourUsage
	for hour := range hours {
		start := end - int64(hour+1)*logHour
		stored = append(stored, LogHour{StartedAt: start, Detailed: true})
		for model := range models {
			usages = append(usages, LogHourUsage{Kind: logUsageByModel, StartedAt: start, Number: model, ModelName: fmt.Sprint("chat-", model)})
		}
		for i := range channels * models * groups {
			usages = append(usages, LogHourUsage{StartedAt: start, Number: i, ChannelId: i%channels + 1, ModelName: fmt.Sprint("chat-", i/channels%models), UseGroup: fmt.Sprint("group-", i/channels/models), Quota: 1})
		}
	}
	require.NoError(t, db.CreateInBatches(&stored, 1000).Error)
	require.NoError(t, db.CreateInBatches(&usages, 5000).Error)
	require.NoError(t, db.Create(&Log{CreatedAt: end - hours*logHour, Type: LogTypeConsume, Username: "x"}).Error)
	require.NoError(t, db.Exec("ANALYZE TABLE log_hour_usages").Error)
	for name, test := range map[string]struct {
		filter LogFilter
		want   int64
	}{
		"channel and model":    {LogFilter{Channel: 3, ModelName: "chat-3"}, hours * groups},
		"channel and group":    {LogFilter{Channel: 3, Group: "group-1"}, hours * models},
		"model and group":      {LogFilter{ModelName: "chat-3", Group: "group-1"}, hours * channels},
		"channel, model group": {LogFilter{Channel: 3, ModelName: "chat-3", Group: "group-1"}, hours},
		"channel and pattern":  {LogFilter{Channel: 3, ModelName: "chat%"}, hours * groups * models},
		"pattern and group":    {LogFilter{ModelName: "%-3%", Group: "group-1"}, hours * channels},
		"unused channel":       {LogFilter{Channel: 90, Group: "group-1"}, 0},
		"no such model":        {LogFilter{ModelName: "%nothing%", Group: "group-1"}, 0},
	} {
		require.NoError(t, db.Exec("FLUSH LOCAL STATUS").Error)
		sum, err := SumLogs(t.Context(), LogSearch{All: true, Filter: test.filter})
		require.NoError(t, err)
		assert.Equal(t, LogSum{Quota: test.want}, sum, name)
		var status []struct{ Value int64 }
		require.NoError(t, db.Raw("SHOW SESSION STATUS LIKE 'Handler_read%'").Scan(&status).Error)
		var rows int64
		for _, counter := range status {
			rows += counter.Value
		}
		// All combinations would be 200,000.
		assert.Less(t, rows, int64(30_000), name)
	}
}
