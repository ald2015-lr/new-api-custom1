package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// useLogPageDatabase makes dialect's database, with these tables only, the main
// and the log database.
func useLogPageDatabase(t *testing.T, dialect string, models ...any) *gorm.DB {
	t.Helper()
	db := useInviteTestDatabase(t, dialect, "", models...)
	previousLogDB, previousLogType, previousMemory := LOG_DB, common.LogDatabaseType(), common.MemoryCacheEnabled
	LOG_DB = db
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
		"many":          {Username: "user-1", Type: LogTypeConsume, ModelName: "chat%", TokenName: "token-1", StartTimestamp: begin + 10, Group: "default"},
	}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useLogPageDatabase(t, dialect, &Log{}, &User{}, &Channel{}, &QuotaData{})
			if dialect != "sqlite" { // every connection to ":memory:" is another database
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
				}
				if i < 30 && user == 2 {
					logs[i].Username = "former"
				}
			}
			require.NoError(t, db.CreateInBatches(&logs, 100).Error)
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
						query, err := selectLogs(db.Model(&Log{}), owner, filter)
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
							require.NoError(t, StreamAllLogs(context.Background(), filter, true, collect))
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
			err := StreamAllLogs(context.Background(), LogFilter{}, true, func(*Log) error {
				seen++
				return stop
			})
			assert.ErrorIs(t, err, stop)
			assert.Equal(t, 1, seen)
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
		return StreamAllLogs(context.Background(), filter, true, func(*Log) error {
			if seen++; seen == logExportPage {
				logPageTimeout = time.Millisecond // the next page takes longer
			}
			return nil
		})
	}
	assert.ErrorIs(t, export(LogFilter{}), ErrLogSearchTooLong, "an export that ends early says so")
	assert.Equal(t, 10_000, seen)
}
