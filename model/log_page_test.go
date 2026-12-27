package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// useLogPageDatabase makes dialect's database, with these tables only, the main
// and the log database. With SQLite the logs have a database of their own.
func useLogPageDatabase(t *testing.T, dialect string, models ...any) *gorm.DB {
	t.Helper()
	db := useInviteTestDatabase(t, dialect, "", models...)
	previousLogDB, previousLogType, previousMemory := LOG_DB, common.LogDatabaseType(), common.MemoryCacheEnabled
	LOG_DB = db
	if dialect == "sqlite" {
		// Every connection to ":memory:" is another database, so there is only
		// one, and an export looks up channels while it reads the logs.
		var err error
		LOG_DB, err = gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := LOG_DB.DB()
		require.NoError(t, err)
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { assert.NoError(t, sqlDB.Close()) })
		require.NoError(t, LOG_DB.AutoMigrate(&Log{}))
	}
	common.SetLogDatabaseType(common.DatabaseType(dialect))
	common.MemoryCacheEnabled = false
	initCol()
	t.Cleanup(func() {
		LOG_DB, common.MemoryCacheEnabled = previousLogDB, previousMemory
		common.SetLogDatabaseType(previousLogType)
		initCol()
	})
	return db
}

func logIds(logs []*Log) []int {
	ids := make([]int, 0, len(logs))
	for _, log := range logs {
		ids = append(ids, log.Id)
	}
	return ids
}

// The pages and the exports of the usage logs show what one query of whole rows
// showed before, for every filter, without the large indexes and with them.
func TestLogPagesKeepTheirResultsDatabaseMatrix(t *testing.T) {
	const begin = int64(1_800_000_000)
	filters := map[string]LogFilter{
		"everything":    {},
		"period":        {StartTimestamp: begin + 40, EndTimestamp: begin + 90},
		"type":          {Type: LogTypeTopup},
		"without types": {ExcludeTypes: RechargeLogTypes},
		"model":         {ModelName: "chat-1"},
		"model pattern": {ModelName: "chat-%"},
		"no such model": {ModelName: "%other%"},
		"token":         {TokenName: "token-2"},
		"channel":       {Channel: 3},
		"group":         {Group: "vip"},
		"request id":    {RequestId: "request-77"},
		"upstream id":   {UpstreamRequestId: "upstream-30"},
		"username":      {Username: "user-2"},
		"old username":  {Username: "former"},
		"name pattern":  {Username: "%er-1"},
		"user and type": {Username: "user-2", Type: LogTypeError},
		"address":       {Ip: "203.0.113.9"},
		"address, more": {Ip: "2001:db8::5", Type: LogTypeConsume, Username: "user-1"},
		"many":          {Username: "user-1", Type: LogTypeConsume, ModelName: "chat%", TokenName: "token-1", StartTimestamp: begin + 10, Group: "default"},
	}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useLogPageDatabase(t, dialect, &Log{}, &User{}, &Channel{}, &QuotaData{})
			if dialect != "sqlite" {
				sqlDB, err := db.DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(4)
			}
			require.NoError(t, db.Create(&[]User{{Id: 1, Username: "user-1", AffCode: "a"}, {Id: 2, Username: "user-2", AffCode: "b"}, {Id: 3, Username: "user-3", AffCode: "c"}}).Error)
			for id := 1; id <= 5; id++ {
				require.NoError(t, db.Create(&Channel{Id: id, Name: fmt.Sprint("channel-", id)}).Error)
			}
			logs := make([]Log, 240)
			for i := range logs {
				user := i%3 + 1
				logs[i] = Log{
					// Several logs a second, and some with an earlier time than the
					// ones before them, as from a server whose clock is slow.
					UserId: user, Username: fmt.Sprintf("user-%d", user), CreatedAt: begin + int64(i/3) - int64(i%5)*2,
					Type: []int{LogTypeConsume, LogTypeConsume, LogTypeError, LogTypeTopup, LogTypeManage}[i%5], ModelName: []string{"chat-1", "chat-2", "image", ""}[i%4],
					TokenName: fmt.Sprintf("token-%d", i%4), ChannelId: i % 6, Group: []string{"default", "vip"}[i/7%2], Quota: i,
					RequestId: fmt.Sprintf("request-%d", i), UpstreamRequestId: fmt.Sprintf("upstream-%d", i/2), Content: "content", Other: `{"cache_tokens":1}`,
					Ip: []string{"", "203.0.113.9", "2001:db8::5"}[i/4%3],
				}
				if i < 30 && user == 2 {
					logs[i].Username = "former"
				}
			}
			require.NoError(t, LOG_DB.CreateInBatches(&logs, 100).Error)
			previousPage := logExportPage
			logExportPage = 7
			t.Cleanup(func() { logExportPage = previousPage })

			for _, indexed := range []bool{false, true} {
				if indexed {
					require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, func(string, time.Duration) {}))
				}
				for name, filter := range filters {
					for _, userId := range []int{0, 1, 2} {
						if userId > 0 && filter.Username != "" {
							continue // a user's own logs have no such filter
						}
						message := fmt.Sprintf("%s, user %d, indexed %t", name, userId, indexed)
						// Before: one query for the whole rows.
						owner := userId
						if userId == 0 {
							var err error
							owner, err = logUserId(filter.Username)
							require.NoError(t, err)
						}
						var want []*Log
						query, err := selectLogs(LOG_DB.Model(&Log{}), owner, filter)
						require.NoError(t, err)
						require.NoError(t, query.Order("logs.created_at desc, logs.id desc").Find(&want).Error)

						var exported []Log
						collect := func(log *Log) error {
							exported = append(exported, *log)
							return nil
						}
						if userId > 0 {
							require.NoError(t, StreamUserLogs(context.Background(), userId, filter, collect))
						} else {
							require.NoError(t, StreamAllLogs(context.Background(), filter, FormatRootLogs, collect))
						}
						require.Len(t, exported, len(want), message)
						for i, log := range exported {
							assert.Equal(t, want[i].RequestId, log.RequestId, message)
							assert.Equal(t, []any{want[i].Quota, want[i].Content, want[i].CreatedAt}, []any{log.Quota, log.Content, log.CreatedAt}, message)
							if userId > 0 {
								assert.Equal(t, i+1, log.Id, "a user's export numbers the logs")
							} else if log.ChannelId > 0 {
								assert.Equal(t, fmt.Sprint("channel-", log.ChannelId), log.ChannelName, message)
							}
						}

						for _, start := range []int{0, 5, len(want), len(want) + 5} {
							var page []*Log
							var total int64
							if userId > 0 {
								page, total, _, err = GetUserLogs(userId, filter, start, 10)
							} else {
								page, total, _, err = GetAllLogs(filter, start, 10)
							}
							require.NoError(t, err, message)
							require.NotNil(t, page, message)
							assert.EqualValues(t, len(want), total, message)
							wantPage := want[min(start, len(want)):min(start+10, len(want))]
							require.Len(t, page, len(wantPage), message)
							for i, log := range page {
								assert.Equal(t, wantPage[i].RequestId, log.RequestId, message)
								assert.Equal(t, wantPage[i].Content, log.Content, message)
							}
							if userId == 0 {
								assert.Equal(t, logIds(wantPage), logIds(page), message)
							}
						}
					}
				}
			}

			assert.Error(t, StreamUserLogs(context.Background(), 0, LogFilter{}, func(*Log) error { return nil }), "nobody is not everybody")
			stop := errors.New("the page was closed")
			seen := 0
			err := StreamAllLogs(context.Background(), LogFilter{}, FormatRootLogs, func(*Log) error {
				seen++
				return stop
			})
			assert.ErrorIs(t, err, stop)
			assert.Equal(t, 1, seen)

			if dialect == "sqlite" {
				// It would sort all logs of the channel again for each page.
				queries := 0
				count := func(*gorm.DB) { queries++ }
				require.NoError(t, LOG_DB.Callback().Query().Register("test:count", count))
				require.NoError(t, LOG_DB.Callback().Row().Register("test:count", count))
				require.NoError(t, StreamAllLogs(context.Background(), LogFilter{Channel: 3}, FormatRootLogs, func(*Log) error { return nil }))
				assert.Equal(t, 1, queries)
			}
		})
	}
}

// The ids of a page come from an index alone: opening the logs of a user who
// paused must not walk over those that all others wrote since, nor a rare type
// over every row of the period.
func TestLogPagesFindTheirLogsInAnIndex(t *testing.T) {
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{}, &Channel{}, &QuotaData{})
	logs := make([]Log, 500)
	for i := range logs {
		logs[i] = Log{UserId: i/400 + 1, CreatedAt: int64(i + 1), Type: LogTypeConsume, ModelName: "chat"}
		if i%50 == 0 {
			logs[i].Type = LogTypeTopup
		}
	}
	require.NoError(t, db.CreateInBatches(&logs, 500).Error)
	require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, func(string, time.Duration) {}))
	var page string
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:statement", func(tx *gorm.DB) {
		page = tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...)
	}))
	for _, test := range []struct {
		name   string
		index  string
		userId int
		filter LogFilter
	}{
		{"a user's own logs", "idx_logs_user_usage", 1, LogFilter{EndTimestamp: 1000}},
		{"a user's own logs of a model", "idx_logs_user_usage", 1, LogFilter{EndTimestamp: 1000, ModelName: "%ha%"}},
		{"a rare type", "idx_created_at_type", 0, LogFilter{Type: LogTypeTopup, EndTimestamp: 1000}},
	} {
		var found []*Log
		var err error
		if test.userId > 0 {
			found, _, _, err = GetUserLogs(test.userId, test.filter, 0, 100)
		} else {
			found, _, _, err = GetAllLogs(test.filter, 0, 100)
		}
		require.NoError(t, err, test.name)
		require.NotEmpty(t, found, test.name)
		var steps []struct{ Key, Extra string }
		require.NoError(t, db.Raw("EXPLAIN "+page).Scan(&steps).Error)
		usesIndexAlone := false
		for _, step := range steps {
			usesIndexAlone = usesIndexAlone || step.Key == test.index && strings.Contains(step.Extra, "Using index") && !strings.Contains(step.Extra, "filesort")
		}
		assert.True(t, usesIndexAlone, "%s: %+v", test.name, steps)
	}
}

// A page of a list does not go through the logs that are newer than its period,
// nor each page of an export through those before it: with many logs that takes
// longer than a page may.
func TestLogPagesSkipNewerLogs(t *testing.T) {
	const count = 20_000
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{}, &Channel{}, &QuotaData{})
	logs := make([]Log, count)
	for i := range logs {
		logs[i] = Log{
			UserId: i%2 + 1, Username: fmt.Sprint("user-", i%2+1), CreatedAt: int64(i + 1), Type: LogTypeConsume, ChannelId: i%5 + 1,
			Group: []string{"default", "vip"}[i/5%2], ModelName: fmt.Sprint("chat-", i%3), TokenName: fmt.Sprint("token-", i%4),
			Other: strings.Repeat("x", 300), // the rows are much larger than their entries in an index
		}
		if i%50 == 0 {
			logs[i].Type = LogTypeTopup
		}
	}
	require.NoError(t, db.CreateInBatches(&logs, 2000).Error)
	previousPage := logExportPage
	logExportPage = 100
	t.Cleanup(func() { logExportPage = previousPage })
	rowsRead := func(read func()) (rows int64) {
		var status []struct{ Value int64 }
		require.NoError(t, db.Exec("FLUSH LOCAL STATUS").Error)
		read()
		require.NoError(t, db.Raw("SHOW SESSION STATUS LIKE 'Handler_read%'").Scan(&status).Error)
		for _, counter := range status {
			rows += counter.Value
		}
		return rows
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, func(string, time.Duration) {}))
		}
		require.NoError(t, db.Exec("ANALYZE TABLE logs").Error)
		for name, filter := range map[string]LogFilter{
			"everything":    {},
			"without types": {ExcludeTypes: RechargeLogTypes},
			"type":          {Type: LogTypeTopup},
			"channel":       {Channel: 1},
			"group":         {Group: "vip"},
			"model":         {ModelName: "chat-1"},
			"model pattern": {ModelName: "chat-%"},
			"token":         {TokenName: "token-1"},
			"username":      {Username: "user-1"},
			"user":          {},
		} {
			message := fmt.Sprintf("%s, indexed %t", name, indexed)
			userId, exported := 0, 0
			if name == "user" {
				userId = 1 // as in StreamUserLogs
			}
			filter.StartTimestamp = 1
			rows := rowsRead(func() {
				require.NoError(t, streamLogs(context.Background(), userId, filter, func(*Log) error {
					exported++
					return nil
				}))
			})
			require.NotZero(t, exported, message)
			assert.Less(t, rows, int64(5*count), message)

			filter.StartTimestamp, filter.EndTimestamp = count/10, count/2
			rows = rowsRead(func() {
				tx, err := selectLogs(db, userId, filter)
				require.NoError(t, err)
				page, err := findLogPage(tx, filter.pageIndex(userId), newestLogsFirst(), 0, 20)
				require.NoError(t, err)
				require.Len(t, page, 20, message)
			})
			assert.Less(t, rows, int64(count/4), message)
		}
	}
}

// The lists of tasks and drawings do not go through what is newer than a past
// period either, and count like the usage logs.
func TestTaskListsSkipNewerTasksDatabaseMatrix(t *testing.T) {
	const count = 3000
	begin := time.Now().Unix() - 10*count // submitted one every ten seconds
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useLogPageDatabase(t, dialect, &Task{}, &Midjourney{}, &User{})
			tasks, drawings := make([]Task, count), make([]Midjourney, count)
			for i := range count {
				at := begin + int64(i)*10
				tasks[i] = Task{TaskID: fmt.Sprint("task-", i), UserId: i%3 + 1, ChannelId: i%4 + 1, SubmitTime: at}
				drawings[i] = Midjourney{MjId: fmt.Sprint("task-", i), UserId: i%3 + 1, ChannelId: i%4 + 1, SubmitTime: at * 1000}
			}
			require.NoError(t, db.CreateInBatches(&tasks, 500).Error)
			require.NoError(t, db.CreateInBatches(&drawings, 500).Error)
			previousCap := LogCountCap
			LogCountCap = 100
			t.Cleanup(func() { LogCountCap = previousCap })
			for _, test := range []struct {
				user, channel, until int
				want                 []int
				total                int64
				atLeast              bool
			}{
				{0, 0, 0, []int{2997, 2996, 2995}, 100, true},
				{0, 0, 60, []int{58, 57, 56}, 61, false},
				{0, 2, 60, []int{49, 45, 41}, 15, false},
				{2, 0, 0, []int{2992, 2989, 2986}, 100, true},
				{2, 2, 60, []int{52, 49, 46}, 20, false}, // no channel filter for users
			} {
				want := []string{}
				for _, i := range test.want {
					want = append(want, fmt.Sprint("task-", i))
				}
				params, drawingParams := SyncTaskQueryParams{}, TaskQueryParams{}
				if test.channel != 0 {
					params.ChannelID = fmt.Sprint(test.channel)
				}
				if test.until != 0 {
					params.EndTimestamp = begin + int64(test.until)*10
				}
				drawingParams.ChannelID = params.ChannelID
				if test.until != 0 {
					drawingParams.EndTimestamp = fmt.Sprint(params.EndTimestamp * 1000)
				}
				var listed []*Task
				var drawn []*Midjourney
				var total, drawnTotal int64
				var atLeast, drawnAtLeast bool
				var errs [4]error
				if test.user == 0 {
					listed, errs[0] = TaskGetAllTasks(2, 3, params)
					drawn, errs[1] = GetAllTasks(2, 3, drawingParams)
					total, atLeast, errs[2] = TaskCountAllTasks(params)
					drawnTotal, drawnAtLeast, errs[3] = CountAllTasks(drawingParams)
				} else {
					listed, errs[0] = TaskGetAllUserTask(test.user, 2, 3, params)
					drawn, errs[1] = GetAllUserTask(test.user, 2, 3, drawingParams)
					total, atLeast, errs[2] = TaskCountAllUserTask(test.user, params)
					drawnTotal, drawnAtLeast, errs[3] = CountAllUserTask(test.user, drawingParams)
				}
				require.NoError(t, errors.Join(errs[:]...))
				ids, drawnIds := []string{}, []string{}
				for i := range listed {
					ids, drawnIds = append(ids, listed[i].TaskID), append(drawnIds, drawn[i].MjId)
				}
				assert.Equal(t, want, ids, "%+v", test)
				assert.Equal(t, want, drawnIds, "%+v", test)
				assert.Equal(t, []any{test.total, test.atLeast, test.total, test.atLeast}, []any{total, atLeast, drawnTotal, drawnAtLeast}, "%+v", test)
			}
			if dialect != "mysql" {
				return
			}
			for name, list := range map[string]func() error{
				"tasks": func() error {
					_, err := TaskGetAllTasks(0, 20, SyncTaskQueryParams{EndTimestamp: begin + 500})
					return err
				},
				"drawings": func() error {
					_, err := GetAllTasks(0, 20, TaskQueryParams{EndTimestamp: fmt.Sprint((begin + 500) * 1000)})
					return err
				},
			} {
				var rows int64
				require.NoError(t, db.Exec("FLUSH LOCAL STATUS").Error)
				require.NoError(t, list())
				var status []struct{ Value int64 }
				require.NoError(t, db.Raw("SHOW SESSION STATUS LIKE 'Handler_read%'").Scan(&status).Error)
				for _, counter := range status {
					rows += counter.Value
				}
				assert.Less(t, rows, int64(200), name)
			}
		})
	}
}

func TestLogExportEndsWhenAPageTakesTooLong(t *testing.T) {
	db := useLogPageDatabase(t, "mysql", &Log{}, &User{})
	logs := make([]Log, 20_000)
	for i := range logs {
		logs[i] = Log{UserId: 1, Username: "u", Type: LogTypeConsume, ModelName: "chat-model", CreatedAt: int64(i + 1)}
	}
	require.NoError(t, db.CreateInBatches(logs, 2000).Error)
	previousTimeout, previousPage := logPageTimeout, logExportPage
	logExportPage = 10_000
	t.Cleanup(func() { logPageTimeout, logExportPage = previousTimeout, previousPage })
	seen := 0
	export := func(filter LogFilter) error {
		seen = 0
		return StreamAllLogs(context.Background(), filter, FormatRootLogs, func(*Log) error {
			if seen++; seen == logExportPage {
				logPageTimeout = time.Millisecond // the next page takes longer
			}
			return nil
		})
	}
	assert.ErrorIs(t, export(LogFilter{}), ErrLogSearchTooLong, "an export that ends early says so")
	assert.Equal(t, 10_000, seen)

	// A page that takes too long in the order of the time index is sorted.
	logPageTimeout = previousTimeout
	tooLong := 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:too long", func(tx *gorm.DB) {
		order, _ := tx.Statement.Clauses["ORDER BY"].Expression.(clause.OrderBy)
		if len(order.Columns) > 0 && order.Columns[0].Column.Name == newestLogsFirst() {
			tooLong++
			_ = tx.AddError(context.DeadlineExceeded)
		}
	}))
	var times []int64
	require.NoError(t, StreamAllLogs(context.Background(), LogFilter{ModelName: "chat-model"}, FormatRootLogs, func(log *Log) error {
		times = append(times, log.CreatedAt)
		return nil
	}))
	assert.Equal(t, 3, tooLong)
	require.Len(t, times, 20_000)
	for i, at := range times {
		require.EqualValues(t, 20_000-i, at)
	}
}
