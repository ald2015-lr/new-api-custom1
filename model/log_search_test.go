package model

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// useFormerLogIndexes gives the logs the indexes that versions before made: the
// column of the filter alone.
func useFormerLogIndexes(t *testing.T) {
	t.Helper()
	for _, index := range largeIndexes {
		if index.replaces == 0 {
			continue
		}
		columns, _, _ := strings.Cut(strings.ReplaceAll(index.columns, "#group", logGroupCol), ",")
		switch index.name {
		case "idx_created_at_type":
			columns = "created_at, type"
		case "index_username_model_name":
			columns = "model_name, username"
		}
		require.NoError(t, LOG_DB.Migrator().DropIndex(&Log{}, index.name))
		require.NoError(t, LOG_DB.Exec("CREATE INDEX "+index.name+" ON logs ("+columns+")").Error)
	}
	forgetLogIndexes()
}

func buildLogIndexes(t *testing.T) {
	t.Helper()
	require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, func(string, time.Duration) {}))
}

// searchTestLogs are logs of 100 days: some every second of the last minutes,
// then a few a day, with the same second for several, times that do not follow
// the ids, and a channel, model and group nobody used for months.
func searchTestLogs(now int64) []Log {
	var logs []Log
	add := func(at int64) {
		i := len(logs)
		user := i%3 + 1
		log := Log{
			UserId: user, Username: fmt.Sprintf("user-%d", user), CreatedAt: at - int64(i%5),
			Type: []int{LogTypeConsume, LogTypeConsume, LogTypeError, LogTypeConsume, LogTypeTopup, LogTypeConsume, LogTypeManage}[i%7], ModelName: []string{"chat-1", "chat-2", "image", ""}[i%4],
			TokenName: fmt.Sprintf("token-%d", i%4), ChannelId: i%3 + 1, Group: []string{"default", "vip"}[i/7%2], Quota: i + 1,
			RequestId: fmt.Sprintf("request-%d", i), Content: "content", Other: `{"admin_info":{"use_channel":["1"]}}`,
		}
		if now-at > 80*24*3600 {
			log.ChannelId, log.ModelName, log.Group, log.Username, log.TokenName = 9, "former-model", "former", "former", "former"
		}
		logs = append(logs, log)
	}
	for at := now - 100*24*3600; at < now-3600; at += 9 * 3600 {
		add(at)
	}
	for at := now - 60; at <= now; at += 2 {
		add(at)
		add(at)
		add(at)
	}
	return logs
}

// Page after page, the search shows what one query of all logs shows: with the
// indexes of a new table, of an old one and after BuildLargeIndexes, however far
// each request gets, and also when it begins in the middle.
func TestLogSearchFindsEveryLogOnceDatabaseMatrix(t *testing.T) {
	now := common.GetTimestamp()
	const day = int64(24 * 3600)
	filters := map[string]LogFilter{
		"everything":        {},
		"past period":       {StartTimestamp: now - 90*day, EndTimestamp: now - 20*day},
		"until later":       {StartTimestamp: now - 2*day, EndTimestamp: now + 3600},
		"type":              {Type: LogTypeError},
		"without types":     {ExcludeTypes: RechargeLogTypes},
		"hidden type":       {ExcludeTypes: RechargeLogTypes, Type: LogTypeTopup},
		"model":             {ModelName: "chat-1"},
		"model of the past": {ModelName: "former-model"},
		"no such model":     {ModelName: "nothing"},
		"pattern":           {ModelName: "chat-%"},
		"pattern, past":     {ModelName: "%mer-mod%"},
		"pattern, nothing":  {ModelName: "%nothing%"},
		"channel":           {Channel: 2},
		"channel, past":     {Channel: 9, EndTimestamp: now + 3600},
		"channel and type":  {Channel: 9, Type: LogTypeError},
		"channel and model": {Channel: 9, ModelName: "former-model", ExcludeTypes: RechargeLogTypes},
		"channel, no model": {Channel: 9, ModelName: "chat-1"},
		"group":             {Group: "former"},
		"token":             {TokenName: "former"},
		"username":          {Username: "user-2"},
		"former username":   {Username: "former"},
		"username pattern":  {Username: "%orme%"},
		"user and model":    {Username: "user-1", ModelName: "%mer-mod%"},
		"request id":        {RequestId: "request-77"},
	}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useLogPageDatabase(t, dialect, &Log{}, &User{}, &Channel{}, &QuotaData{})
			if dialect != "sqlite" {
				sqlDB, err := db.DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(4)
			}
			require.NoError(t, db.Create(&[]User{{Id: 1, Username: "user-1", AffCode: "a"}, {Id: 2, Username: "user-2", AffCode: "b"}}).Error)
			require.NoError(t, db.Create(&Channel{Id: 9, Name: "former channel"}).Error)
			logs := searchTestLogs(now)
			require.NoError(t, LOG_DB.CreateInBatches(&logs, 100).Error)
			previousTime, previousRare := logSearchTime, logsOfRareValue
			t.Cleanup(func() { logSearchTime, logsOfRareValue = previousTime, previousRare })

			for _, indexes := range []string{"new", "former", "former, many logs of each value", "built"} {
				switch indexes {
				case "former":
					useFormerLogIndexes(t)
				case "former, many logs of each value":
					logsOfRareValue = 0
				case "built":
					buildLogIndexes(t)
				}
				for name, filter := range filters {
					for _, userId := range []int{0, 2} {
						if userId > 0 && filter.Username != "" {
							continue // a user's own logs have no such filter
						}
						owner := userId
						if userId == 0 {
							var err error
							owner, err = logUserId(filter.Username)
							require.NoError(t, err)
						}
						query, err := selectLogs(LOG_DB.Model(&Log{}), owner, filter)
						require.NoError(t, err)
						var want []string
						require.NoError(t, query.Order("logs.created_at desc, logs.id desc").Pluck("logs.request_id", &want).Error)

						// A request without time gets through one period only.
						for _, searchTime := range []time.Duration{0, time.Minute} {
							logSearchTime = searchTime
							for _, first := range []int{0, 3} {
								message := fmt.Sprintf("%s, user %d, %s indexes, %s, from log %d on", name, userId, indexes, searchTime, first)
								search := LogSearch{Filter: filter, UserId: userId, All: userId == 0, Skip: first, Num: 7}
								got, searchedTo := []string{}, now+7200
								for request := 0; ; request++ {
									require.Less(t, request, 400, message)
									page, err := SearchLogs(t.Context(), search)
									require.NoError(t, err, message)
									require.LessOrEqual(t, len(page.Logs), 7, message)
									for _, log := range page.Logs {
										got = append(got, log.RequestId)
										if userId == 0 && log.ChannelId == 9 {
											assert.Equal(t, "former channel", log.ChannelName)
										}
										if userId != 0 {
											assert.NotContains(t, log.Other, "admin_info", "a user does not see it")
										}
									}
									if page.SearchedTo != 0 {
										// It says how far it came, and always comes further.
										require.Less(t, page.SearchedTo, searchedTo, message)
										searchedTo = page.SearchedTo
									} else if page.Next != "" {
										assert.Len(t, page.Logs, 7, message)
									}
									if page.Next == "" {
										break
									}
									search.Position = page.Next
								}
								require.Equal(t, append([]string{}, want[min(first, len(want)):]...), got, message)
							}
							total, atLeast, err := CountLogs(t.Context(), LogSearch{Filter: filter, UserId: userId, All: userId == 0})
							require.NoError(t, err)
							if atLeast {
								assert.Zero(t, searchTime, name)
								assert.LessOrEqual(t, total, int64(len(want)), name)
							} else {
								assert.EqualValues(t, len(want), total, name)
							}
						}
					}
				}
			}
		})
	}
}

// Logs that arrive while somebody pages do not move the pages behind them, and a
// page that is opened again shows the same logs.
func TestLogPagesStayWhereTheyAre(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useLogPageDatabase(t, dialect, &Log{}, &User{}, &Channel{}, &QuotaData{})
			now := common.GetTimestamp()
			var logs []Log
			for i := range 30 { // ten of each second
				logs = append(logs, Log{UserId: 1, CreatedAt: now - 10 + int64(i/10), RequestId: fmt.Sprint("r", i)})
			}
			require.NoError(t, LOG_DB.Create(&logs).Error)
			ids := func(page LogSearchPage) (found []string) {
				for _, log := range page.Logs {
					found = append(found, log.RequestId)
				}
				return found
			}
			search := LogSearch{All: true, Num: 4}
			first, err := SearchLogs(t.Context(), search)
			require.NoError(t, err)
			assert.Equal(t, []string{"r29", "r28", "r27", "r26"}, ids(first))
			search.Position = first.Next
			second, err := SearchLogs(t.Context(), search)
			require.NoError(t, err)
			assert.Equal(t, []string{"r25", "r24", "r23", "r22"}, ids(second), "a page within one second")

			require.NoError(t, LOG_DB.Create(&[]Log{{UserId: 1, CreatedAt: now, RequestId: "later"}, {UserId: 1, CreatedAt: now - 1, RequestId: "slow clock"}}).Error)
			again, err := SearchLogs(t.Context(), search)
			require.NoError(t, err)
			assert.Equal(t, ids(second), ids(again))
			search.Position = second.Next
			third, err := SearchLogs(t.Context(), search)
			require.NoError(t, err)
			assert.Equal(t, []string{"r21", "r20", "r19", "r18"}, ids(third), "a page across two seconds")
			first, err = SearchLogs(t.Context(), LogSearch{All: true, Num: 4})
			require.NoError(t, err)
			assert.Equal(t, []string{"later", "slow clock", "r29", "r28"}, ids(first))

			for _, position := range []string{"x", "1.2", "1.-1.0", "0.0.0", "1.1.1.1", "1.1.99999999999999999999"} {
				_, err = SearchLogs(t.Context(), LogSearch{All: true, Num: 4, Position: position})
				assert.ErrorIs(t, err, errLogPosition, position)
			}
		})
	}
}

// slowLogQueries makes the queries of a period longer than longest seconds
// take too long, as on a database that is much slower than that.
func slowLogQueries(t *testing.T, longest int64) *int {
	t.Helper()
	tooLong := 0
	slow := func(tx *gorm.DB) {
		var times []int64
		for _, clause := range []string{"created_at >= ", "created_at <= "} {
			_, after, found := strings.Cut(tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...), clause)
			if !found {
				continue
			}
			var at int64
			if _, err := fmt.Sscan(after, &at); err == nil {
				times = append(times, at)
			}
		}
		if len(times) == 2 && times[1]-times[0] >= longest {
			tooLong++
			_ = tx.AddError(context.DeadlineExceeded)
		}
	}
	require.NoError(t, LOG_DB.Callback().Query().After("gorm:query").Register("test:slow", slow))
	require.NoError(t, LOG_DB.Callback().Row().After("gorm:row").Register("test:slow", slow))
	t.Cleanup(func() {
		_ = LOG_DB.Callback().Query().Remove("test:slow")
		_ = LOG_DB.Callback().Row().Remove("test:slow")
	})
	return &tooLong
}

// A database that is too slow for a period is asked for shorter ones.
func TestLogSearchTakesShorterStepsWhenTheDatabaseIsSlow(t *testing.T) {
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{}, &Channel{}, &QuotaData{})
	now := common.GetTimestamp()
	logs := searchTestLogs(now)
	require.NoError(t, db.CreateInBatches(&logs, 100).Error)
	filter := LogFilter{Channel: 9, StartTimestamp: now - 85*24*3600, EndTimestamp: now - 60}
	var want []string
	query, err := selectLogs(db.Model(&Log{}), 0, filter)
	require.NoError(t, err)
	require.NoError(t, query.Order("created_at DESC, id DESC").Pluck("request_id", &want).Error)
	require.NotEmpty(t, want)

	tooLong := slowLogQueries(t, 5*24*3600)
	var got []string
	search := LogSearch{All: true, Filter: filter, Num: 100}
	for {
		page, err := SearchLogs(t.Context(), search)
		require.NoError(t, err)
		for _, log := range page.Logs {
			got = append(got, log.RequestId)
		}
		if page.Next == "" {
			break
		}
		search.Position = page.Next
	}
	assert.Positive(t, *tooLong)
	assert.Equal(t, want, got)

	require.NoError(t, db.Callback().Query().Remove("test:slow"))
	require.NoError(t, db.Callback().Row().Remove("test:slow"))
	slowLogQueries(t, 0)
	_, err = SearchLogs(t.Context(), LogSearch{All: true, Filter: filter, Num: 100})
	for range 20 {
		if err != nil {
			break
		}
		var page LogSearchPage
		page, err = SearchLogs(t.Context(), LogSearch{All: true, Filter: filter, Num: 100, Position: fmt.Sprintf("%d.0.60", now)})
		assert.Empty(t, page.Logs)
	}
	assert.ErrorIs(t, err, ErrLogSearchTooLong, "one minute is too much already")
}

func TestLogSearchesTakeTurns(t *testing.T) {
	useLogPageDatabase(t, "sqlite", &Log{}, &User{}, &Channel{}, &QuotaData{})
	now := common.GetTimestamp()
	require.NoError(t, LOG_DB.Create(&Log{UserId: 1, CreatedAt: now - 5, Quota: 7, Type: LogTypeConsume}).Error)
	previousTime, previousPages, previousTotals := logSearchTime, logPageGate, logTotalGate
	logSearchTime = 0
	logPageGate, logTotalGate = &logGate{total: 3, perUser: 2}, &logGate{total: 1, perUser: 1}
	t.Cleanup(func() { logSearchTime, logPageGate, logTotalGate = previousTime, previousPages, previousTotals })

	var leave []func()
	for range 2 {
		done, ok := logPageGate.enter(t.Context(), 1, time.Now())
		require.True(t, ok)
		leave = append(leave, done)
	}
	filter := LogFilter{EndTimestamp: now}
	page, err := SearchLogs(t.Context(), LogSearch{All: true, Viewer: 1, Filter: filter, Num: 10})
	require.NoError(t, err)
	assert.Empty(t, page.Logs)
	assert.Equal(t, now+1, page.SearchedTo, "nothing was searched yet, and the page may ask again")
	page, err = SearchLogs(t.Context(), LogSearch{All: true, Viewer: 2, Filter: filter, Num: 10})
	require.NoError(t, err)
	assert.Len(t, page.Logs, 1, "the searches of one user leave room for others")
	leave[0]()
	page, err = SearchLogs(t.Context(), LogSearch{All: true, Viewer: 1, Filter: filter, Num: 10})
	require.NoError(t, err)
	assert.Len(t, page.Logs, 1)
	leave[1]()
	assert.Empty(t, logPageGate.running)

	done, ok := logTotalGate.enter(t.Context(), 5, time.Now())
	require.True(t, ok)
	total, atLeast, err := CountLogs(t.Context(), LogSearch{All: true, Viewer: 1})
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.True(t, atLeast)
	sum, err := SumLogs(t.Context(), LogSearch{All: true, Viewer: 1, Filter: filter})
	require.NoError(t, err)
	assert.Equal(t, now+1, sum.SearchedTo)
	done()

	_, err = SearchLogs(t.Context(), LogSearch{Viewer: 1, Num: 10})
	assert.ErrorContains(t, err, "no user", "nobody is not everybody")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	_, err = SearchLogs(stopped, LogSearch{All: true, Viewer: 1, Num: 10})
	assert.ErrorIs(t, err, context.Canceled, "nobody waits for the answer")
	assert.Empty(t, logPageGate.running)
}

// The statistics of the console come in parts that add up to all.
func TestLogSumsOfTheConsoleAddUp(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useLogPageDatabase(t, dialect, &Log{}, &User{}, &Channel{}, &QuotaData{}, &LogHour{}, &LogHourUsage{})
			if dialect == "sqlite" {
				require.NoError(t, LOG_DB.AutoMigrate(&LogHour{}, &LogHourUsage{}))
			}
			now := common.GetTimestamp()
			logs := searchTestLogs(now)
			require.NoError(t, LOG_DB.CreateInBatches(&logs, 100).Error)
			filters := []LogFilter{
				{}, {Channel: 9}, {ModelName: "chat-1"}, {ModelName: "%mer-mod%"}, {Group: "vip"}, {Group: "vip", Channel: 2}, {Channel: 1, ModelName: "chat-%"}, {TokenName: "token-1"},
				{Username: "former"}, {Username: "%orm%"}, {Group: "former", StartTimestamp: now - 90*24*3600 + 77, EndTimestamp: now - 81*24*3600 + 5},
			}
			previousTime := logSearchTime
			t.Cleanup(func() { logSearchTime = previousTime })
			for _, filled := range []bool{false, true} {
				if filled {
					added, err := FillLogHours(t.Context())
					require.NoError(t, err)
					assert.Positive(t, added)
					// To have an hour added up again, its row is deleted.
					var hour LogHour
					require.NoError(t, LOG_DB.Where("quota > 0").Order("started_at DESC").First(&hour).Error)
					require.NoError(t, LOG_DB.Delete(&hour).Error)
					added, err = FillLogHours(t.Context())
					require.NoError(t, err)
					assert.Equal(t, 1, added)
					// The hours of an older version have no details.
					require.NoError(t, LOG_DB.Model(&LogHour{}).Where("started_at = ?", hour.StartedAt-logHour).Update("detailed", nil).Error)
					added, err = FillLogHours(t.Context())
					require.NoError(t, err)
					assert.Equal(t, 1, added)
				}
				for _, filter := range filters {
					for _, userId := range []int{0, 2} {
						if userId != 0 && filter.Username != "" {
							continue
						}
						want := int64(0)
						matches := func(value, pattern string) bool {
							return pattern == "" || value == pattern || strings.Contains(pattern, "%") && strings.Contains(value, strings.Trim(pattern, "%"))
						}
						for _, log := range logs {
							if log.Type == LogTypeConsume && matches(log.ModelName, filter.ModelName) && matches(log.Username, filter.Username) &&
								(filter.Channel == 0 || filter.Channel == log.ChannelId) && matches(log.Group, filter.Group) && matches(log.TokenName, filter.TokenName) &&
								(userId == 0 || userId == log.UserId) && log.CreatedAt >= filter.StartTimestamp && (filter.EndTimestamp == 0 || log.CreatedAt <= filter.EndTimestamp) {
								want += int64(log.Quota)
							}
						}
						for _, searchTime := range []time.Duration{0, time.Minute} {
							logSearchTime = searchTime
							message := fmt.Sprintf("%+v, user %d, hours filled %t, %s", filter, userId, filled, searchTime)
							total, search := int64(0), LogSearch{Filter: filter, UserId: userId, All: userId == 0}
							for request := 0; ; request++ {
								require.Less(t, request, 100, message)
								sum, err := SumLogs(t.Context(), search)
								require.NoError(t, err, message)
								total += sum.Quota
								if sum.Next == "" {
									break
								}
								search.Position = sum.Next
							}
							assert.Equal(t, want, total, message)
						}
						stat, err := SumUsedQuota(userId, 0, filter.StartTimestamp, filter.EndTimestamp, filter.ModelName, filter.Username, filter.TokenName, filter.Channel, filter.Group)
						require.NoError(t, err)
						assert.EqualValues(t, want, stat.Quota, "%+v", filter)
					}
				}
			}
		})
	}
}

// What was last used long ago is found in an index: neither the search for it
// nor its total goes through the logs of everybody else since then.
func TestLogSearchDoesNotReadTheLogsOfOthers(t *testing.T) {
	const count = 20_000
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{}, &Channel{}, &QuotaData{})
	now := common.GetTimestamp()
	logs := make([]Log, count)
	for i := range logs {
		logs[i] = Log{
			UserId: i%2 + 1, Username: fmt.Sprint("user-", i%2+1), CreatedAt: now - int64(count-i)*100, Type: LogTypeConsume, ChannelId: i%5 + 1,
			Group: "default", ModelName: fmt.Sprint("chat-", i%3), TokenName: fmt.Sprint("token-", i%4), Other: strings.Repeat("x", 300),
		}
		if i < 200 {
			logs[i].ChannelId, logs[i].Group, logs[i].ModelName, logs[i].TokenName, logs[i].Username, logs[i].Type = 9, "former", "former-model", "former", "former", LogTypeRefund
			if i%2 == 0 {
				logs[i].ChannelId = 1
			}
		}
	}
	require.NoError(t, db.CreateInBatches(&logs, 2000).Error)
	useFormerLogIndexes(t)
	buildLogIndexes(t)
	require.NoError(t, db.Exec("ANALYZE TABLE logs").Error)
	for name, filter := range map[string]LogFilter{
		"channel":          {Channel: 9},
		"model":            {ModelName: "former-model"},
		"model pattern":    {ModelName: "%mer-mod%"},
		"no such pattern":  {ModelName: "%nothing%"},
		"group":            {Group: "former"},
		"token":            {TokenName: "former"},
		"username":         {Username: "former"},
		"username pattern": {Username: "%orme%"},
		"type":             {Type: LogTypeRefund},
		"channel and type": {Channel: 9, Type: LogTypeRefund},
		"rare on channel":  {Channel: 1, ModelName: "former-model"},
		"no recharge":      {Channel: 9, ExcludeTypes: RechargeLogTypes},
	} {
		for _, start := range []int64{0, logs[0].CreatedAt} {
			for what, search := range map[string]func() int{
				"page": func() int {
					page, err := SearchLogs(t.Context(), LogSearch{All: true, Filter: filter, Num: 20})
					require.NoError(t, err)
					return len(page.Logs)
				},
				"total": func() int {
					total, atLeast, err := CountLogs(t.Context(), LogSearch{All: true, Filter: filter})
					require.NoError(t, err)
					assert.False(t, atLeast)
					return min(int(total), 20)
				},
			} {
				filter.StartTimestamp = start
				message := fmt.Sprintf("%s of %s from %d on", what, name, start)
				var rows int64
				require.NoError(t, db.Exec("FLUSH LOCAL STATUS").Error)
				found := search()
				var status []struct{ Value int64 }
				require.NoError(t, db.Raw("SHOW SESSION STATUS LIKE 'Handler_read%'").Scan(&status).Error)
				for _, counter := range status {
					rows += counter.Value
				}
				if name == "no such pattern" {
					assert.Zero(t, found, message)
				} else {
					assert.Equal(t, 20, found, message)
				}
				assert.Less(t, rows, int64(1000), message)
			}
		}
	}
}
