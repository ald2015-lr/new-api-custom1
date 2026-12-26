package perfmetrics

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// querySummaryAllReference is QuerySummaryAll as it was before the summary
// was read with a fixed number of statements: one history query per
// requested model, then every model's buckets from the earliest bucket any of
// them returned. It is the oracle of TestQuerySummaryAllMatchesReference:
// keep its shape when the live query changes, and give it every new rule of
// what a summary holds (here status points of statusPointGrid, only within
// the status window of windowHours) before the live query.
func querySummaryAllReference(now time.Time, hours int, groups []string, bucketSeconds int64, windowHours int, recentModels ...string) (SummaryAllResult, error) {
	if len(recentModels) > MaxRecentModels {
		return SummaryAllResult{}, common.NewMessage("Invalid parameters")
	}
	startTs, endTs := queryWindow(now, hours)
	pointSeconds, pointCount := statusPointGrid(bucketSeconds, windowHours)
	statusStartTs := statusWindowStart(now, windowHours, bucketSeconds)
	allowedGroups := allowedGroupSet(groups)
	queryStartTs := startTs

	recentBuckets := make(map[string]map[int64]counters, len(recentModels))
	for _, name := range recentModels {
		if name == "" {
			continue
		}
		if _, exists := recentBuckets[name]; exists {
			continue
		}
		recentBuckets[name] = map[int64]counters{}
		buckets, err := referenceRecentSuccessBuckets(name, statusStartTs, endTs, groups, pointSeconds, statusPointLimit)
		if err != nil {
			return SummaryAllResult{}, err
		}
		for _, bucket := range buckets {
			queryStartTs = min(queryStartTs, bucket.BucketTs)
			mergeModelBucket(recentBuckets, name, bucket.BucketTs, counters{
				requestCount: bucket.RequestCount,
				successCount: bucket.SuccessCount,
			})
		}
	}

	rows, err := referenceSummaryBucketsAll(queryStartTs, endTs, groups)
	if err != nil {
		return SummaryAllResult{}, err
	}

	modelBuckets := map[string]map[int64]counters{}
	for _, row := range rows {
		value := counters{
			requestCount:   row.RequestCount,
			successCount:   row.SuccessCount,
			totalLatencyMs: row.TotalLatencyMs,
			outputTokens:   row.OutputTokens,
			generationMs:   row.GenerationMs,
		}
		mergeModelBucket(modelBuckets, row.ModelName, row.BucketTs, value)
	}

	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		if k.bucketTs > endTs {
			return true
		}
		if allowedGroups != nil {
			if _, ok := allowedGroups[k.group]; !ok {
				return true
			}
		}
		snap := value.(*hotBucket).snapshot()
		if snap.requestCount == 0 {
			return true
		}
		if _, requested := recentBuckets[k.model]; requested && k.bucketTs >= statusStartTs {
			mergeModelBucket(recentBuckets, k.model, k.bucketTs, snap)
		}
		if k.bucketTs < queryStartTs {
			return true
		}
		mergeModelBucket(modelBuckets, k.model, k.bucketTs, snap)
		return true
	})

	recentSeries := make(map[string][]SuccessRatePoint, len(recentBuckets))
	for name, buckets := range recentBuckets {
		points := statusSeries(buckets, pointSeconds)
		if len(points) == 0 {
			continue
		}
		recentSeries[name] = points[max(0, len(points)-statusPointLimit):]
	}

	totals := map[string]counters{}
	for name, buckets := range modelBuckets {
		fromTs := startTs
		if _, requested := recentBuckets[name]; requested {
			fromTs = statusStartTs
		}
		if points, ok := recentSeries[name]; ok {
			fromTs = points[0].Ts
		}
		for bucketTs, value := range buckets {
			if bucketTs < fromTs {
				delete(buckets, bucketTs)
				continue
			}
			mergeModelTotals(totals, name, value)
		}
	}

	all := counters{}
	models := make([]ModelSummary, 0, len(totals))
	for name, total := range totals {
		if total.requestCount == 0 {
			continue
		}
		all.requestCount += total.requestCount
		all.successCount += total.successCount
		all.totalLatencyMs += total.totalLatencyMs
		all.outputTokens += total.outputTokens
		all.generationMs += total.generationMs
		avgLatency := total.totalLatencyMs / total.requestCount
		successRate := float64(total.successCount) / float64(total.requestCount) * 100
		avgTps := 0.0
		if total.generationMs > 0 {
			avgTps = float64(total.outputTokens) / (float64(total.generationMs) / 1000.0)
		}
		inWindow := map[int64]counters{}
		for bucketTs, value := range modelBuckets[name] {
			if bucketTs >= statusStartTs {
				inWindow[bucketTs] = value
			}
		}
		models = append(models, ModelSummary{
			ModelName:           name,
			AvgLatencyMs:        avgLatency,
			SuccessRate:         math.Round(successRate*100) / 100,
			AvgTps:              math.Round(avgTps*100) / 100,
			RecentSuccessSeries: statusSeries(inWindow, pointSeconds),
			RequestCount:        total.requestCount,
		})
	}
	sort.Slice(models, func(i, j int) bool {
		return models[i].RequestCount > models[j].RequestCount
	})

	return SummaryAllResult{
		Summary: summarize(all), WindowStart: startTs, WindowEnd: endTs, BucketSeconds: bucketSeconds,
		StatusWindowHours: windowHours, StatusPointSeconds: pointSeconds, StatusPointCount: pointCount,
		Models: models, RecentSuccessSeries: recentSeries,
	}, nil
}

// queryStatusSummaryReference is the oracle of the pricing page's summary for
// a page naming recentModels: every row of the status window is read and
// summed here, by the name it is stored under, or on MySQL by all the names
// equal to that but for case and trailing spaces.
func queryStatusSummaryReference(now time.Time, groups []string, bucketSeconds int64, windowHours int, recentModels ...string) (SummaryAllResult, error) {
	pointSeconds, pointCount := statusPointGrid(bucketSeconds, windowHours)
	startTs, endTs := statusWindowStart(now, windowHours, bucketSeconds), now.Unix()
	mysql := common.UsingMainDatabase(common.DatabaseTypeMySQL)
	sameModel := func(a, b string) bool {
		return a == b || (mysql && strings.EqualFold(strings.TrimRight(a, " "), strings.TrimRight(b, " ")))
	}
	inWindow := func(group string, bucketTs int64, requests int64) bool {
		return requests > 0 && bucketTs >= startTs && bucketTs <= endTs && (groups == nil || slices.Contains(groups, group))
	}
	var stored []model.PerfMetric
	if err := model.DB.Find(&stored).Error; err != nil {
		return SummaryAllResult{}, err
	}
	perModel := map[string]map[int64]counters{}
	anyRow := false
	for _, row := range stored {
		if inWindow(row.Group, row.BucketTs, row.RequestCount) {
			anyRow = true
			mergeModelBucket(perModel, row.ModelName, row.BucketTs, counters{
				requestCount: row.RequestCount, successCount: row.SuccessCount, totalLatencyMs: row.TotalLatencyMs,
				outputTokens: row.OutputTokens, generationMs: row.GenerationMs,
			})
		}
	}
	hotBuckets.Range(func(key, value any) bool {
		k, snap := key.(bucketKey), value.(*hotBucket).snapshot()
		if inWindow(k.group, k.bucketTs, snap.requestCount) {
			mergeModelBucket(perModel, k.model, k.bucketTs, snap)
		}
		return true
	})
	ofModel := func(name string) map[int64]counters {
		merged := map[string]map[int64]counters{}
		for other, buckets := range perModel {
			if sameModel(name, other) {
				for ts, value := range buckets {
					mergeModelBucket(merged, name, ts, value)
				}
			}
		}
		return merged[name]
	}

	totals := map[string]counters{}
	models := make([]ModelSummary, 0, len(perModel))
	for name, buckets := range perModel {
		for _, value := range buckets {
			mergeModelTotals(totals, "", value)
		}
		buckets = ofModel(name)
		for _, value := range buckets {
			mergeModelTotals(totals, name, value)
		}
		total := totals[name]
		tokensPerSecond := 0.0
		if total.generationMs > 0 {
			tokensPerSecond = float64(total.outputTokens) * 1000 / float64(total.generationMs)
		}
		models = append(models, ModelSummary{
			ModelName:           name,
			AvgLatencyMs:        total.totalLatencyMs / total.requestCount,
			SuccessRate:         math.Round(float64(total.successCount)/float64(total.requestCount)*100*100) / 100,
			AvgTps:              math.Round(tokensPerSecond*100) / 100,
			RecentSuccessSeries: statusSeries(buckets, pointSeconds),
			RequestCount:        total.requestCount,
		})
	}
	sortModelTies(models)
	recentSeries := map[string][]SuccessRatePoint{}
	for _, name := range recentModels {
		if points := statusSeries(ofModel(name), pointSeconds); len(points) > 0 {
			recentSeries[name] = points
		}
	}
	return SummaryAllResult{
		Summary: summarize(totals[""]), WindowStart: startTs, WindowEnd: endTs, BucketSeconds: bucketSeconds,
		StatusWindowHours: windowHours, StatusPointSeconds: pointSeconds, StatusPointCount: pointCount,
		ModelNamesIgnoreCase: mysql && anyRow, Models: models, RecentSuccessSeries: recentSeries,
	}, nil
}

func referenceGroupColumn() string {
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		return `"group"`
	}
	return "`group`"
}

// referenceRecentSuccessBuckets is the former model.GetRecentPerfMetricSuccessBuckets,
// grouped by status points of pointSeconds instead of hours.
func referenceRecentSuccessBuckets(modelName string, startTs int64, endTs int64, groups []string, pointSeconds int64, limit int) ([]model.PerfMetricSummaryBucket, error) {
	if modelName == "" || limit <= 0 || (groups != nil && len(groups) == 0) {
		return nil, nil
	}
	bucket := fmt.Sprintf("bucket_ts - (bucket_ts %% %d)", pointSeconds)
	query := model.DB.Model(&model.PerfMetric{}).
		Select("model_name, "+bucket+" AS bucket_ts, SUM(request_count) AS request_count, SUM(success_count) AS success_count").
		Where("model_name = ? AND bucket_ts >= ? AND bucket_ts <= ? AND request_count > 0", modelName, startTs, endTs)
	if groups != nil {
		query = query.Where(referenceGroupColumn()+" IN ?", groups)
	}
	var buckets []model.PerfMetricSummaryBucket
	err := query.Group("model_name, " + bucket).
		Order("bucket_ts DESC").Limit(limit).Find(&buckets).Error
	return buckets, err
}

// referenceSummaryBucketsAll is the former model.GetPerfMetricsSummaryBucketsAll.
func referenceSummaryBucketsAll(startTs int64, endTs int64, groups []string) ([]model.PerfMetricSummaryBucket, error) {
	var summaries []model.PerfMetricSummaryBucket
	query := model.DB.Model(&model.PerfMetric{}).
		Select("model_name, bucket_ts, SUM(request_count) as request_count, SUM(success_count) as success_count, SUM(total_latency_ms) as total_latency_ms, SUM(output_tokens) as output_tokens, SUM(generation_ms) as generation_ms").
		Where("bucket_ts >= ? AND bucket_ts <= ?", startTs, endTs)
	if groups != nil {
		if len(groups) == 0 {
			return summaries, nil
		}
		query = query.Where(referenceGroupColumn()+" IN ?", groups)
	}
	err := query.
		Group("model_name, bucket_ts").
		Having("SUM(request_count) > 0").
		Order("bucket_ts ASC").
		Find(&summaries).Error
	return summaries, err
}

var perfTestDialects = []struct{ name, env string }{
	{"sqlite", ""}, {"mysql", "TEST_PERF_MYSQL_DSN"}, {"postgres", "TEST_PERF_POSTGRES_DSN"},
}

// usePerfTestDatabase points model.DB at an empty perf_metrics table: a
// temporary SQLite file, or the isolated MySQL/PostgreSQL database named by
// env (the test is skipped when it is unset).
func usePerfTestDatabase(t *testing.T, dialect, env string) {
	t.Helper()
	dsn := ""
	if env != "" {
		dsn = os.Getenv(env)
		if dsn == "" {
			t.Skip("isolated test database DSN is not configured")
		}
	}
	t.Setenv("SQL_DSN", dsn)
	oldDB, oldPath, oldMaster, oldRedis := model.DB, common.SQLitePath, common.IsMasterNode, common.RedisEnabled
	oldType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	common.SQLitePath, common.IsMasterNode, common.RedisEnabled = filepath.Join(t.TempDir(), "perf.db"), false, false
	hotBuckets.Clear()
	t.Cleanup(func() {
		model.DB, common.SQLitePath, common.IsMasterNode, common.RedisEnabled = oldDB, oldPath, oldMaster, oldRedis
		common.SetDatabaseTypes(oldType, oldLogType)
		hotBuckets.Clear()
	})
	require.NoError(t, model.InitDB())
	db := model.DB
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.Migrator().DropTable(&model.PerfMetric{}))
	require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
	versionQuery := "SELECT version()"
	if dialect == "sqlite" {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("database version: %s", version)
}

// usePerfBucketTime sets perf_metrics_setting.bucket_time for one test.
func usePerfBucketTime(t *testing.T, bucketTime string) {
	t.Helper()
	previous := perf_metrics_setting.GetSetting().BucketTime
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.bucket_time": bucketTime}))
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.bucket_time": previous}))
	})
}

// usePerfStatusWindow sets perf_metrics_setting.status_window_hours for one
// test.
func usePerfStatusWindow(t *testing.T, hours int) {
	t.Helper()
	previous := perf_metrics_setting.GetSetting().StatusWindowHours
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.status_window_hours": fmt.Sprint(hours)}))
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.status_window_hours": fmt.Sprint(previous)}))
	})
}

// TestStatusPointGrid checks the status point grid and the window start
// against the vectors shared with the web client (V-GRID and V-START in the
// status strip's spec; web/src/features/pricing/__tests__/status-bars.test.tsx
// checks the same rows).
func TestStatusPointGrid(t *testing.T) {
	for _, tc := range []struct {
		bucketSeconds int64
		windowHours   int
		pointSeconds  int64
		points        int
		extraSeconds  int64
	}{
		{60, 1, 60, 60, 0}, {60, 6, 300, 72, 0}, {60, 8, 420, 69, 180}, {60, 24, 1200, 72, 0}, {60, 168, 8400, 72, 0},
		{300, 1, 300, 12, 0}, {300, 6, 300, 72, 0}, {300, 7, 600, 42, 0}, {300, 24, 1200, 72, 0}, {300, 29, 1500, 70, 600},
		{300, 168, 8400, 72, 0}, {3600, 1, 3600, 1, 0}, {3600, 6, 3600, 6, 0}, {3600, 24, 3600, 24, 0}, {3600, 168, 10800, 56, 0},
	} {
		pointSeconds, points := statusPointGrid(tc.bucketSeconds, tc.windowHours)
		label := fmt.Sprintf("bucket=%d hours=%d", tc.bucketSeconds, tc.windowHours)
		assert.Equal(t, tc.pointSeconds, pointSeconds, label)
		assert.Equal(t, tc.points, points, label)
		assert.Equal(t, tc.extraSeconds, int64(points)*pointSeconds-int64(tc.windowHours)*3600, label)
	}

	// 2026-12-23 04:32:03 UTC.
	now := time.Unix(1798000323, 0)
	for _, tc := range []struct {
		bucketSeconds int64
		windowHours   int
		currentPoint  int64
		windowStart   int64
	}{
		{300, 6, 1798000200, 1797978900}, {60, 6, 1798000200, 1797978900}, {3600, 6, 1797998400, 1797980400},
		{300, 24, 1797999600, 1797914400}, {60, 1, 1798000320, 1797996780}, {60, 8, 1798000260, 1797971700},
		{3600, 168, 1797994800, 1797400800},
	} {
		label := fmt.Sprintf("bucket=%d hours=%d", tc.bucketSeconds, tc.windowHours)
		windowStart := statusWindowStart(now, tc.windowHours, tc.bucketSeconds)
		assert.Equal(t, tc.windowStart, windowStart, label)
		pointSeconds, points := statusPointGrid(tc.bucketSeconds, tc.windowHours)
		assert.Equal(t, tc.currentPoint, windowStart+int64(points-1)*pointSeconds, label)
	}
	// At the first second of a point the window still holds the point count,
	// not one more.
	aligned := time.Unix(1798000200, 0)
	assert.Equal(t, int64(1798000200-71*300), statusWindowStart(aligned, 6, 300))
}

// querySummary is the pricing page's summary, for an older page when
// recentModels names its models, or the dashboard's over the last hours.
func querySummary(pricingPage bool, now time.Time, hours int, groups []string, recentModels []string, bucketSeconds int64, windowHours int) (SummaryAllResult, error) {
	if !pricingPage {
		return querySummaryAll(now, hours, groups, recentModels, bucketSeconds, windowHours)
	}
	result, err := queryStatusSummary(now, groups, bucketSeconds, windowHours)
	return result.withSeriesOf(recentModels), err
}

// TestQuerySummaryAllPipelineVector reads the rows of the V-PIPE vector
// (one-minute buckets over a six-hour window) on every database: five-minute
// points of the window's requests, request-weighted, nothing before the
// window. The web client's tests start from the same six points.
func TestQuerySummaryAllPipelineVector(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Unix(1798000323, 0)
			var rows []model.PerfMetric
			for _, row := range [][3]int64{
				{1798000260, 3, 3}, {1798000200, 1, 0}, {1798000140, 10, 10},
				{1797999360, 1, 0}, {1797999300, 1, 1}, {1797999120, 4, 3},
				{1797978840, 5, 0}, // before the window
				{1797978900, 2, 2}, {1797979140, 2, 1}, {1797979200, 4, 4},
			} {
				rows = append(rows, model.PerfMetric{ModelName: "vector", Group: "default", BucketTs: row[0], RequestCount: row[1], SuccessCount: row[2], TotalLatencyMs: 100 * row[1]})
			}
			require.NoError(t, model.DB.Create(&rows).Error)
			groups := []string{"default"}
			points := []SuccessRatePoint{
				{Ts: 1797978900, SuccessRate: 75}, {Ts: 1797979200, SuccessRate: 100}, {Ts: 1797999000, SuccessRate: 75},
				{Ts: 1797999300, SuccessRate: 50}, {Ts: 1797999900, SuccessRate: 100}, {Ts: 1798000200, SuccessRate: 75},
			}

			for _, tc := range []struct {
				name        string
				recent      []string
				pricingPage bool
				requests    int64
				successRate float64
			}{
				{"pricing page", nil, true, 28, 85.71},
				{"older pricing page naming the model", []string{"vector"}, true, 28, 85.71},
				{"dashboard naming the model", []string{"vector"}, false, 28, 85.71},
				{"dashboard", nil, false, 33, 72.73},
			} {
				t.Run(tc.name, func(t *testing.T) {
					result, err := querySummary(tc.pricingPage, now, 24, groups, tc.recent, 60, 6)
					require.NoError(t, err)
					assert.Equal(t, int64(60), result.BucketSeconds)
					assert.Equal(t, int64(300), result.StatusPointSeconds)
					assert.Equal(t, 72, result.StatusPointCount)
					require.Len(t, result.Models, 1)
					assert.Equal(t, points, result.Models[0].RecentSuccessSeries)
					assert.Equal(t, tc.requests, result.Models[0].RequestCount)
					assert.Equal(t, tc.successRate, result.Models[0].SuccessRate)
					if tc.pricingPage {
						assert.Equal(t, int64(1797978900), result.WindowStart)
					}
					if tc.recent != nil {
						assert.Equal(t, points, result.RecentSuccessSeries["vector"])
					} else {
						assert.Empty(t, result.RecentSuccessSeries)
					}
				})
			}
		})
	}
}

// TestQuerySummaryAllStatusPointsFollowTheBucketSize reads a day of
// five-minute rows, and hourly rows stored before a switch to five minutes,
// with several bucket sizes and status windows. The points are a whole
// number of buckets, at most statusPointLimit of them cover the whole window,
// and a coarser row falls into the point its start is in. The pricing page
// (no model named) and a requested model are summarized over the window; the
// dashboard keeps totals over the hours asked for.
func TestQuerySummaryAllStatusPointsFollowTheBucketSize(t *testing.T) {
	at := func(day, hour, minute int) int64 { return time.Date(2026, 9, day, hour, minute, 0, 0, time.UTC).Unix() }
	// span is every point of step seconds from first to last, all at rate.
	span := func(first, last, step int64, rate float64) []SuccessRatePoint {
		var points []SuccessRatePoint
		for ts := first; ts <= last; ts += step {
			points = append(points, SuccessRatePoint{Ts: ts, SuccessRate: rate})
		}
		return points
	}
	now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
	currentHour := at(14, 12, 0)
	dayStart, _ := queryWindow(now, 24)
	require.Equal(t, at(13, 13, 0), dayStart)
	fineRows := (now.Unix()-dayStart)/300 + 1
	oldHours := span(currentHour-48*3600, currentHour-46*3600, 3600, 100)
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			var rows []model.PerfMetric
			for ts := dayStart; ts <= now.Unix(); ts += 300 {
				rows = append(rows, model.PerfMetric{ModelName: "fine", Group: "default", BucketTs: ts, RequestCount: 2, SuccessCount: 1, TotalLatencyMs: 200})
			}
			for _, point := range oldHours {
				rows = append(rows, model.PerfMetric{ModelName: "switched", Group: "default", BucketTs: point.Ts, RequestCount: 1, SuccessCount: 1})
			}
			for ts := currentHour; ts <= now.Unix(); ts += 300 {
				rows = append(rows, model.PerfMetric{ModelName: "switched", Group: "default", BucketTs: ts, RequestCount: 1})
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)
			groups := []string{"default"}

			for _, tc := range []struct {
				name             string
				bucketSeconds    int64
				windowHours      int
				pointSeconds     int64
				pointCount       int
				windowStart      int64
				fine             []SuccessRatePoint
				fineRequests     int64
				switched         []SuccessRatePoint
				switchedRequests int64
			}{
				{
					"five-minute points over six hours", 300, 6, 300, 72, at(14, 6, 40),
					span(at(14, 6, 40), at(14, 12, 35), 300, 50), 2 * 72,
					span(currentHour, at(14, 12, 35), 300, 0), 8,
				},
				{
					"hourly points over six hours", 3600, 6, 3600, 6, at(14, 7, 0),
					span(at(14, 7, 0), currentHour, 3600, 50), 2 * (5*12 + 8),
					[]SuccessRatePoint{{Ts: currentHour, SuccessRate: 0}}, 8,
				},
				{
					"twenty-minute points over a day", 300, 24, 1200, 72, at(13, 12, 40),
					span(dayStart, at(14, 12, 20), 1200, 50), 2 * fineRows,
					span(currentHour, at(14, 12, 20), 1200, 0), 8,
				},
				{
					"hourly points over three days", 300, 72, 3600, 72, at(11, 13, 0),
					span(dayStart, currentHour, 3600, 50), 2 * fineRows,
					append(slices.Clone(oldHours), SuccessRatePoint{Ts: currentHour, SuccessRate: 0}), 3 + 8,
				},
				{
					"80-minute points over four days, two hourly rows in one", 300, 96, 4800, 72, at(10, 13, 20),
					span(at(13, 12, 0), currentHour, 4800, 50), 2 * fineRows,
					[]SuccessRatePoint{{Ts: at(12, 12, 0), SuccessRate: 100}, {Ts: at(12, 13, 20), SuccessRate: 100}, {Ts: currentHour, SuccessRate: 0}}, 3 + 8,
				},
				{
					"140-minute points over a week", 300, 168, 8400, 72, at(7, 13, 40),
					span(at(13, 12, 0), at(14, 11, 20), 8400, 50), 2 * fineRows,
					[]SuccessRatePoint{{Ts: at(12, 10, 20), SuccessRate: 100}, {Ts: at(12, 12, 40), SuccessRate: 100}, {Ts: at(14, 11, 20), SuccessRate: 0}}, 3 + 8,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					require.LessOrEqual(t, len(tc.fine), statusPointLimit)

					pricing, err := queryStatusSummary(now, groups, tc.bucketSeconds, tc.windowHours)
					require.NoError(t, err)
					assert.Equal(t, tc.bucketSeconds, pricing.BucketSeconds)
					assert.Equal(t, tc.pointSeconds, pricing.StatusPointSeconds)
					assert.Equal(t, tc.pointCount, pricing.StatusPointCount)
					assert.Equal(t, tc.windowStart, pricing.WindowStart)
					assert.Empty(t, pricing.RecentSuccessSeries)
					models := lo.KeyBy(pricing.Models, func(m ModelSummary) string { return m.ModelName })
					assert.Equal(t, tc.fine, models["fine"].RecentSuccessSeries)
					assert.Equal(t, tc.fineRequests, models["fine"].RequestCount, "every model over the window")
					assert.Equal(t, tc.switched, models["switched"].RecentSuccessSeries)
					assert.Equal(t, tc.switchedRequests, models["switched"].RequestCount)

					requested, err := querySummaryAll(now, 6, groups, []string{"fine", "switched"}, tc.bucketSeconds, tc.windowHours)
					require.NoError(t, err)
					assert.Equal(t, tc.fine, requested.RecentSuccessSeries["fine"])
					assert.Equal(t, tc.switched, requested.RecentSuccessSeries["switched"])
					models = lo.KeyBy(requested.Models, func(m ModelSummary) string { return m.ModelName })
					assert.Equal(t, tc.fineRequests, models["fine"].RequestCount, "a requested model over the window")
					assert.Equal(t, tc.switchedRequests, models["switched"].RequestCount)

					dashboard, err := querySummaryAll(now, 24, groups, nil, tc.bucketSeconds, tc.windowHours)
					require.NoError(t, err)
					assert.Equal(t, dayStart, dashboard.WindowStart)
					assert.Empty(t, dashboard.RecentSuccessSeries)
					models = lo.KeyBy(dashboard.Models, func(m ModelSummary) string { return m.ModelName })
					assert.Equal(t, 2*fineRows, models["fine"].RequestCount, "totals over the hours asked for")
					assert.Equal(t, tc.fine, models["fine"].RecentSuccessSeries)
				})
			}
		})
	}
}

// TestQuerySummaryAllStatusWindow: the status series and the numbers of the
// requested models cover only the buckets that start within the status
// window, the current partial one included. A sparse model's rows a day and
// three days old, which the reproduction showed with hours=6, are left out
// with the default six hours and shown with 96; a requested model without
// traffic in the window has neither a series nor a models[] entry; models
// not requested keep totals over the hours asked for on the dashboard and
// over the window on the pricing page; one-minute buckets over six hours are
// five-minute points over the whole window, with numbers over the window.
func TestQuerySummaryAllStatusWindow(t *testing.T) {
	at := func(day, hour, minute int) int64 { return time.Date(2026, 9, day, hour, minute, 0, 0, time.UTC).Unix() }
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			current := now.Unix() - now.Unix()%300
			windowStart := statusWindowStart(now, 6, 300)
			require.Equal(t, at(14, 6, 40), windowStart)
			row := func(name string, ts, requests, successes int64) model.PerfMetric {
				return model.PerfMetric{ModelName: name, Group: "default", BucketTs: ts, RequestCount: requests, SuccessCount: successes, TotalLatencyMs: 100 * requests}
			}
			rows := []model.PerfMetric{
				row("edge", windowStart-300, 4, 0), row("edge", windowStart, 2, 2), row("edge", current, 1, 1),
				row("sparse", current-72*3600, 4, 1), row("sparse", current-24*3600, 4, 0), row("sparse", current-3600, 2, 2),
				row("stale", current-24*3600, 3, 0),
				row("other", current-12*3600, 5, 0), row("other", current-600, 5, 5),
			}
			minuteStart := statusWindowStart(now, 6, 60)
			require.Equal(t, windowStart, minuteStart)
			for ts := minuteStart - 600; ts <= now.Unix(); ts += 60 {
				// One failure in each five minutes.
				rows = append(rows, row("busy", ts, 1, min(1, ts/60%5)))
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)
			groups := []string{"default"}
			requested := []string{"edge", "sparse", "stale"}

			result, err := querySummaryAll(now, 24, groups, requested, 300, 6)
			require.NoError(t, err)
			assert.Equal(t, 6, result.StatusWindowHours)
			assert.Equal(t, []SuccessRatePoint{{Ts: windowStart, SuccessRate: 100}, {Ts: current, SuccessRate: 100}}, result.RecentSuccessSeries["edge"],
				"the first bucket of the window and the current one, not the bucket before")
			assert.Equal(t, []SuccessRatePoint{{Ts: current - 3600, SuccessRate: 100}}, result.RecentSuccessSeries["sparse"], "no rows from days ago")
			assert.NotContains(t, result.RecentSuccessSeries, "stale")
			models := lo.KeyBy(result.Models, func(m ModelSummary) string { return m.ModelName })
			assert.Equal(t, int64(3), models["edge"].RequestCount)
			assert.Equal(t, 100.0, models["edge"].SuccessRate)
			assert.Equal(t, int64(2), models["sparse"].RequestCount)
			assert.Equal(t, 100.0, models["sparse"].SuccessRate)
			assert.NotContains(t, models, "stale", "nothing before the window counts")
			assert.Equal(t, int64(10), models["other"].RequestCount, "a model not requested is summarized over the hours")
			assert.Equal(t, 50.0, models["other"].SuccessRate)
			assert.Equal(t, []SuccessRatePoint{{Ts: current - 600, SuccessRate: 100}}, models["other"].RecentSuccessSeries)

			pricing, err := queryStatusSummary(now, groups, 300, 6)
			require.NoError(t, err)
			assert.Equal(t, windowStart, pricing.WindowStart)
			pricingModels := lo.KeyBy(pricing.Models, func(m ModelSummary) string { return m.ModelName })
			assert.Equal(t, int64(5), pricingModels["other"].RequestCount, "on the pricing page every model is summarized over the window")
			assert.Equal(t, 100.0, pricingModels["other"].SuccessRate)
			assert.Equal(t, models["edge"], pricingModels["edge"])
			assert.Equal(t, models["sparse"], pricingModels["sparse"])
			assert.NotContains(t, pricingModels, "stale")

			wide, err := querySummaryAll(now, 6, groups, requested, 300, 96)
			require.NoError(t, err)
			assert.Equal(t, 96, wide.StatusWindowHours)
			assert.Equal(t, int64(4800), wide.StatusPointSeconds)
			assert.Equal(t, []SuccessRatePoint{{Ts: at(11, 12, 0), SuccessRate: 25}, {Ts: at(13, 12, 0), SuccessRate: 0}, {Ts: at(14, 10, 40), SuccessRate: 100}},
				wide.RecentSuccessSeries["sparse"])
			assert.Equal(t, []SuccessRatePoint{{Ts: at(13, 12, 0), SuccessRate: 0}}, wide.RecentSuccessSeries["stale"])
			assert.Equal(t, []SuccessRatePoint{{Ts: at(14, 5, 20), SuccessRate: 0}, {Ts: at(14, 6, 40), SuccessRate: 100}, {Ts: at(14, 12, 0), SuccessRate: 100}},
				wide.RecentSuccessSeries["edge"])
			wideModels := lo.KeyBy(wide.Models, func(m ModelSummary) string { return m.ModelName })
			assert.Equal(t, int64(10), wideModels["sparse"].RequestCount)
			assert.Equal(t, 30.0, wideModels["sparse"].SuccessRate)

			minutes, err := querySummaryAll(now, 6, groups, []string{"busy"}, 60, 6)
			require.NoError(t, err)
			assert.Equal(t, int64(300), minutes.StatusPointSeconds)
			series := minutes.RecentSuccessSeries["busy"]
			require.Len(t, series, statusPointLimit, "five-minute points over the whole six hours")
			assert.Equal(t, windowStart, series[0].Ts)
			assert.Equal(t, current, series[len(series)-1].Ts)
			for _, point := range series[:len(series)-1] {
				assert.Equal(t, 80.0, point.SuccessRate, "four of five one-minute requests in %d", point.Ts)
			}
			assert.Equal(t, 66.67, series[len(series)-1].SuccessRate, "12:35 failed, 12:36 and 12:37 succeeded")
			busy := lo.KeyBy(minutes.Models, func(m ModelSummary) string { return m.ModelName })["busy"]
			assert.Equal(t, (now.Unix()-windowStart)/60+1, busy.RequestCount, "every minute of the window, not the newest 72")
			assert.Equal(t, series, busy.RecentSuccessSeries)
		})
	}
}

var (
	summaryTestSpecialNames = []string{
		"[按次]chat-x", "模型 带空格", "a b", "it's", "50%_off", "[按次]image-1", "what?", "chat-pro",
	}
	// Equal to "chat-pro" under MySQL's case-insensitive or PAD SPACE
	// collations; see storedGroups.
	summaryTestCaseVariants = []string{"Chat-Pro", "chat-pro "}
	summaryTestGroups       = []string{"default", "vip", "auto", "svip", "组A", "inactive"}
	// summaryTestStatusWindows are status windows a site can set: the
	// shortest, the default, a day and the longest.
	summaryTestStatusWindows = []int{1, 6, 24, 7 * 24}
)

type summaryFixture struct {
	rng     *rand.Rand
	dialect string
	now     int64
	// bucketSize gives the bucket length used at a timestamp: one setting for
	// the whole dataset, or hourly before a switch to 5-minute buckets.
	bucketSize func(ts int64) int64
	names      []string
	rows       map[bucketKey]counters
	hot        map[bucketKey]counters
}

func newSummaryFixture(rng *rand.Rand, dialect string) *summaryFixture {
	f := &summaryFixture{rng: rng, dialect: dialect, rows: map[bucketKey]counters{}, hot: map[bucketKey]counters{}}
	base := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC).Unix()
	f.now = base + rng.Int63n(86400)
	switch rng.Intn(4) {
	case 0:
		f.bucketSize = func(int64) int64 { return 60 }
	case 1:
		f.bucketSize = func(int64) int64 { return 300 }
	case 2:
		f.bucketSize = func(int64) int64 { return 3600 }
	default:
		switchTs := f.now - rng.Int63n(10*86400)
		switchTs -= switchTs % 3600
		f.bucketSize = func(ts int64) int64 {
			if ts < switchTs {
				return 3600
			}
			return 300
		}
	}
	if rng.Intn(5) == 0 {
		// The window then ends exactly on a bucket start.
		f.now -= f.now % f.bucketSize(f.now)
	}

	pool := append(append([]string{}, summaryTestSpecialNames...), summaryTestCaseVariants...)
	for i := range 50 {
		pool = append(pool, fmt.Sprintf("model-%02d", i))
	}
	f.names = pool
	active := rng.Perm(len(pool))[:3+rng.Intn(18)]
	for _, i := range active {
		for _, group := range f.storedGroups(pool[i]) {
			f.addActivity(pool[i], group)
		}
	}
	f.addHotBuckets()
	return f
}

// storedGroups are the groups a model has rows in. MySQL's unique index on
// (model_name, group, bucket_ts) takes the spellings of "chat-pro" for one
// name, so there each spelling has two groups of its own. MySQL still sums
// the spellings into one bucket, named after one of them.
func (f *summaryFixture) storedGroups(name string) []string {
	if f.dialect == "mysql" {
		for i, spelling := range append([]string{"chat-pro"}, summaryTestCaseVariants...) {
			if name == spelling {
				return summaryTestGroups[2*i : 2*i+2]
			}
		}
	}
	return summaryTestGroups
}

func (f *summaryFixture) align(ts int64) int64 {
	return ts - ts%f.bucketSize(ts)
}

func (f *summaryFixture) randomCounters() counters {
	rng := f.rng
	if rng.Intn(15) == 0 {
		// A row with no requests. Flushes never write one, but the table
		// allows it and the summary must ignore it the same way.
		c := counters{}
		if rng.Intn(2) == 0 {
			c.successCount = rng.Int63n(3)
			c.totalLatencyMs = rng.Int63n(5000)
			c.outputTokens = rng.Int63n(100)
			c.generationMs = rng.Int63n(1000)
		}
		return c
	}
	requests := 1 + rng.Int63n(40)
	c := counters{
		requestCount:   requests,
		successCount:   rng.Int63n(requests + 1),
		totalLatencyMs: requests * (50 + rng.Int63n(8000)),
	}
	if rng.Intn(3) > 0 {
		c.outputTokens = rng.Int63n(requests*2000 + 1)
		c.generationMs = rng.Int63n(requests*20000 + 1)
	}
	if rng.Intn(2) == 0 {
		c.ttftCount = rng.Int63n(requests + 1)
		c.ttftSumMs = c.ttftCount * rng.Int63n(3000)
	}
	return c
}

func (f *summaryFixture) addEvent(name, group string, ts int64) {
	key := bucketKey{model: name, group: group, bucketTs: f.align(ts)}
	current := f.rows[key]
	value := f.randomCounters()
	current.requestCount += value.requestCount
	current.successCount += value.successCount
	current.totalLatencyMs += value.totalLatencyMs
	current.ttftSumMs += value.ttftSumMs
	current.ttftCount += value.ttftCount
	current.outputTokens += value.outputTokens
	current.generationMs += value.generationMs
	f.rows[key] = current
}

// boundaryTimes are the timestamps around every window start the summary
// can use (the hourly windows and the status windows of every bucket size),
// the end of the window and the bucket after it.
func (f *summaryFixture) boundaryTimes() []int64 {
	now := time.Unix(f.now, 0)
	var times []int64
	for _, hours := range []int{1, 6, 24, 7 * 24, 24 * 30} {
		start, _ := queryWindow(now, hours)
		times = append(times, start-1, start, start+3599)
	}
	for _, windowHours := range summaryTestStatusWindows {
		for _, bucketSeconds := range []int64{60, 300, 3600} {
			start := statusWindowStart(now, windowHours, bucketSeconds)
			times = append(times, start-1, start)
		}
	}
	current := f.align(f.now)
	return append(times, f.now, current, current+f.bucketSize(current))
}

func (f *summaryFixture) addActivity(name, group string) {
	rng := f.rng
	recentStart, _ := queryWindow(time.Unix(f.now, 0), 7*24)
	switch rng.Intn(6) {
	case 0:
		// No traffic in this group.
	case 1:
		// Scattered over the last ten days and the next two hours.
		for range rng.Intn(20) {
			f.addEvent(name, group, f.now+7200-rng.Int63n(10*86400+7200))
		}
	case 2:
		// Most of the recent hours, one or more buckets in each.
		hours := 1 + rng.Intn(60)
		share := 0.3 + 0.7*rng.Float64()
		currentHour := f.now - f.now%3600
		for h := range hours {
			if rng.Float64() >= share {
				continue
			}
			for range 1 + rng.Intn(2) {
				f.addEvent(name, group, currentHour-int64(h)*3600+rng.Int63n(3600))
			}
		}
	case 3:
		for _, ts := range f.boundaryTimes() {
			if rng.Intn(3) == 0 {
				f.addEvent(name, group, ts)
			}
		}
	case 4:
		// Only before the widest status window.
		for range 1 + rng.Intn(5) {
			f.addEvent(name, group, recentStart-1-rng.Int63n(3*86400))
		}
	default:
		// Sparse: a few hours spread over the whole history.
		for range 1 + rng.Intn(4) {
			f.addEvent(name, group, f.now-rng.Int63n(9*86400))
		}
	}
}

func (f *summaryFixture) addHotBuckets() {
	rng := f.rng
	keys := make([]bucketKey, 0, len(f.rows))
	for key := range f.rows {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.model != b.model {
			return a.model < b.model
		}
		if a.group != b.group {
			return a.group < b.group
		}
		return a.bucketTs < b.bucketTs
	})
	boundaries := f.boundaryTimes()
	hotNames := f.names
	for range rng.Intn(30) {
		key := bucketKey{
			model: hotNames[rng.Intn(len(hotNames))],
			group: summaryTestGroups[rng.Intn(len(summaryTestGroups))],
		}
		switch rng.Intn(5) {
		case 0:
			if len(keys) > 0 {
				// Overlaps a bucket that is also in the database.
				key = keys[rng.Intn(len(keys))]
			}
		case 1:
			key.bucketTs = f.align(f.now - rng.Int63n(9*86400))
		case 2:
			key.bucketTs = f.align(boundaries[rng.Intn(len(boundaries))])
		case 3:
			key.model = "hot-only"
			key.bucketTs = f.align(f.now - rng.Int63n(2*86400))
		default:
			current := f.align(f.now)
			key.bucketTs = current + f.bucketSize(current)*rng.Int63n(3)
		}
		if key.bucketTs == 0 {
			key.bucketTs = f.align(f.now)
		}
		f.hot[key] = f.randomCounters()
	}
}

func (f *summaryFixture) load(t *testing.T) {
	t.Helper()
	require.NoError(t, model.DB.Exec("DELETE FROM perf_metrics").Error)
	rows := make([]model.PerfMetric, 0, len(f.rows))
	for key, value := range f.rows {
		rows = append(rows, model.PerfMetric{
			ModelName: key.model, Group: key.group, BucketTs: key.bucketTs,
			RequestCount: value.requestCount, SuccessCount: value.successCount,
			TotalLatencyMs: value.totalLatencyMs, TtftSumMs: value.ttftSumMs, TtftCount: value.ttftCount,
			OutputTokens: value.outputTokens, GenerationMs: value.generationMs,
		})
	}
	if len(rows) > 0 {
		require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)
	}
	hotBuckets.Clear()
	for key, value := range f.hot {
		hotBuckets.Store(key, &hotBucket{counts: value})
	}
}

func (f *summaryFixture) randomRequest() (int, []string, []string) {
	rng := f.rng
	hours := []int{1, 6, 24, 24, 24, 168, 720, 0, -1, 1000}[rng.Intn(10)]

	var groups []string
	switch r := rng.Intn(10); {
	case r < 2:
		groups = nil
	case r == 2:
		groups = []string{}
	default:
		groups = []string{}
		for _, group := range append(summaryTestGroups, "unknown-group") {
			if rng.Intn(2) == 0 {
				groups = append(groups, group)
			}
		}
		if len(groups) > 0 && rng.Intn(4) == 0 {
			groups = append(groups, groups[0])
		}
	}

	var recent []string
	count := []int{0, 0, 1, 2, 5, 20, 50, 50, 51}[rng.Intn(9)]
	pool := append(append([]string{}, f.names...), "", "unknown-model", "hot-only")
	for range count {
		recent = append(recent, pool[rng.Intn(len(pool))])
	}
	return hours, groups, recent
}

// sortModelTies orders models with equal request counts by name. The
// reference sorts with sort.Slice, which leaves such ties in map order.
func sortModelTies(models []ModelSummary) {
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].RequestCount != models[j].RequestCount {
			return models[i].RequestCount > models[j].RequestCount
		}
		return models[i].ModelName < models[j].ModelName
	})
}

type summaryCoverage struct {
	calls, rejected, deniedGroups, withModels, withSeries               int
	seriesBeforeWindow, seriesAfterWindowStart, spanningSeries, hotOnly int
	caseVariantSeries, mergedPoints, pricingPage                        int
}

func (c *summaryCoverage) observe(result SummaryAllResult, err error, groups []string, pricingPage bool) {
	c.calls++
	if err != nil {
		c.rejected++
		return
	}
	if groups != nil && len(groups) == 0 {
		c.deniedGroups++
	}
	if len(result.Models) > 0 {
		c.withModels++
		if pricingPage {
			c.pricingPage++
		}
		if result.StatusPointSeconds > result.BucketSeconds {
			c.mergedPoints++
		}
	}
	if len(result.RecentSuccessSeries) > 0 {
		c.withSeries++
	}
	end := time.Unix(result.WindowEnd, 0)
	statusStart := statusWindowStart(end, result.StatusWindowHours, result.BucketSeconds)
	current := result.WindowEnd - result.WindowEnd%result.StatusPointSeconds
	for name, points := range result.RecentSuccessSeries {
		if points[0].Ts < result.WindowStart {
			c.seriesBeforeWindow++
		}
		if points[0].Ts > result.WindowStart {
			c.seriesAfterWindowStart++
		}
		if points[0].Ts == statusStart && points[len(points)-1].Ts == current {
			c.spanningSeries++
		}
		if name == "hot-only" {
			c.hotOnly++
		}
		if name == summaryTestCaseVariants[0] {
			c.caseVariantSeries++
		}
	}
}

// TestQuerySummaryAllMatchesReference compares the summary with the frozen
// reference on random tables, hot buckets and requests.
func TestQuerySummaryAllMatchesReference(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			coverage := summaryCoverage{}
			for seed := int64(1); seed <= 40; seed++ {
				rng := rand.New(rand.NewSource(seed))
				fixture := newSummaryFixture(rng, dialect.name)
				fixture.load(t)
				now := time.Unix(fixture.now, 0)
				for call := range 10 {
					hours, groups, recent := fixture.randomRequest()
					// The configured size, which may differ from the size the
					// rows were stored with.
					bucketSeconds := []int64{60, 300, 3600}[rng.Intn(3)]
					windowHours := summaryTestStatusWindows[rng.Intn(len(summaryTestStatusWindows))]
					for _, pricingPage := range []bool{false, true} {
						label := fmt.Sprintf("seed=%d call=%d bucket=%d window=%d hours=%d pricing=%v groups=%q recent=%q", seed, call, bucketSeconds, windowHours, hours, pricingPage, groups, recent)
						want, wantErr := querySummaryAllReference(now, hours, groups, bucketSeconds, windowHours, recent...)
						if pricingPage {
							want, wantErr = queryStatusSummaryReference(now, groups, bucketSeconds, windowHours, recent...)
						}
						got, gotErr := querySummary(pricingPage, now, hours, groups, recent, bucketSeconds, windowHours)
						coverage.observe(want, wantErr, groups, pricingPage)
						if wantErr != nil {
							require.EqualError(t, gotErr, wantErr.Error(), label)
							continue
						}
						require.NoError(t, gotErr, label)
						// The summary orders tied models by name, one of the
						// orders the reference can return.
						sortModelTies(want.Models)
						require.Equal(t, want, got, label)
						wantJSON, err := common.Marshal(want)
						require.NoError(t, err)
						gotJSON, err := common.Marshal(got)
						require.NoError(t, err)
						require.Equal(t, string(wantJSON), string(gotJSON), label)
					}
				}
				// The dashboard's numbers are the same, without status points.
				// Rows without requests, which are never stored, count there.
				require.NoError(t, model.DB.Where("request_count = 0").Delete(&model.PerfMetric{}).Error)
				for range 3 {
					hours, groups, _ := fixture.randomRequest()
					label := fmt.Sprintf("dashboard: seed=%d hours=%d groups=%q", seed, hours, groups)
					want, err := querySummaryAllReference(now, hours, groups, 300, 6)
					require.NoError(t, err, label)
					want.StatusWindowHours, want.StatusPointSeconds, want.StatusPointCount, want.RecentSuccessSeries = 0, 0, 0, nil
					for i := range want.Models {
						want.Models[i].RecentSuccessSeries = nil
					}
					sortModelTies(want.Models)
					got, err := querySummaryTotals(now, hours, groups, 300)
					require.NoError(t, err, label)
					require.Equal(t, want, got, label)
				}
			}
			t.Logf("coverage: %+v", coverage)
			require.Positive(t, coverage.rejected)
			require.Positive(t, coverage.deniedGroups)
			require.Greater(t, coverage.withModels, coverage.calls/3)
			require.Greater(t, coverage.withSeries, coverage.calls/4)
			require.Positive(t, coverage.seriesBeforeWindow)
			require.Positive(t, coverage.seriesAfterWindowStart)
			require.Positive(t, coverage.spanningSeries)
			require.Positive(t, coverage.hotOnly)
			require.Positive(t, coverage.caseVariantSeries)
			require.Positive(t, coverage.mergedPoints)
			require.Positive(t, coverage.pricingPage)
		})
	}
}

// TestQuerySummaryAllCollationEqualSpellings stores, in the hours before the
// window, spellings of one model that MySQL's case-insensitive collations
// (and the PAD SPACE ones of MySQL 5.7) treat as equal, each in its own group.
// MySQL then sums them into one bucket and names it after one spelling; the
// reference names it after the row stored first, and so must the summary,
// since only a bucket named exactly like a requested model is kept before the
// window. The filler models make MySQL read the requested models through
// idx_perf_model_group_bucket, as on a real table, which visits the rows in
// group order rather than in the order they were stored. On SQLite and
// PostgreSQL the spellings are different models.
func TestQuerySummaryAllCollationEqualSpellings(t *testing.T) {
	spellings := []struct {
		name, group         string
		requests, successes int64
	}{
		{"chat-pro", "vip", 5, 5}, {"Chat-Pro", "default", 3, 0}, {"chat-pro ", "auto", 2, 1},
	}
	requests := [][]string{
		{"chat-pro"}, {"Chat-Pro"}, {"chat-pro "}, {"chat-pro", "Chat-Pro"}, {"Chat-Pro", "chat-pro "},
		{"chat-pro ", "chat-pro", "Chat-Pro"},
	}
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			currentHour := now.Unix() - now.Unix()%3600
			// The order the spellings are stored in, so each one is stored first.
			for _, order := range [][]int{{0, 1, 2}, {1, 0, 2}, {2, 1, 0}} {
				require.NoError(t, model.DB.Exec("DELETE FROM perf_metrics").Error)
				var rows []model.PerfMetric
				for i := range 40 {
					for hour := range int64(48) {
						for _, group := range []string{"default", "vip"} {
							rows = append(rows, model.PerfMetric{
								ModelName: fmt.Sprintf("filler-%02d", i), Group: group, BucketTs: currentHour - hour*3600,
								RequestCount: 1, SuccessCount: 1, TotalLatencyMs: 100,
							})
						}
					}
				}
				for _, i := range order {
					s := spellings[i]
					for hour := int64(1); hour <= 5; hour++ {
						rows = append(rows, model.PerfMetric{
							ModelName: s.name, Group: s.group, BucketTs: currentHour - hour*3600,
							RequestCount: s.requests, SuccessCount: s.successes, TotalLatencyMs: 100 * s.requests,
						})
					}
				}
				rows = append(rows, model.PerfMetric{
					ModelName: "chat-pro", Group: "vip", BucketTs: currentHour,
					RequestCount: 2, SuccessCount: 2, TotalLatencyMs: 200,
				})
				require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)
				switch dialect.name {
				case "mysql":
					require.NoError(t, model.DB.Exec("ANALYZE TABLE perf_metrics").Error)
				case "postgres":
					require.NoError(t, model.DB.Exec("ANALYZE perf_metrics").Error)
				}
				for _, hours := range []int{1, 3} {
					for _, groups := range [][]string{nil, {"default", "vip", "auto"}, {"vip", "auto"}} {
						for _, recent := range requests {
							label := fmt.Sprintf("order=%v hours=%d groups=%q recent=%q", order, hours, groups, recent)
							want, err := querySummaryAllReference(now, hours, groups, 300, 24, recent...)
							require.NoError(t, err, label)
							got, err := querySummaryAll(now, hours, groups, recent, 300, 24)
							require.NoError(t, err, label)
							sortModelTies(want.Models)
							require.Equal(t, want, got, label)
						}
					}
				}
			}
		})
	}
}

// statementCounter counts the statements gorm runs on model.DB and the rows
// they return; gorm traces every statement once, Raw(...).Scan included.
type statementCounter struct {
	logger.Interface
	statements atomic.Int64
	rows       atomic.Int64
}

func (c *statementCounter) LogMode(logger.LogLevel) logger.Interface { return c }

func (c *statementCounter) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	_, rows := fc()
	c.statements.Add(1)
	c.rows.Add(max(rows, 0))
}

func countStatements(fn func()) (statements int64, rows int64) {
	counter := &statementCounter{Interface: logger.Discard}
	db := model.DB
	model.DB = db.Session(&gorm.Session{Logger: counter})
	defer func() { model.DB = db }()
	fn()
	return counter.statements.Load(), counter.rows.Load()
}

// TestQuerySummaryAllStatementCount pins the summary to at most two
// statements however many models ask for their status history.
func TestQuerySummaryAllStatementCount(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			currentHour := now.Unix() - now.Unix()%3600
			rng := rand.New(rand.NewSource(7))
			names := make([]string, 0, MaxRecentModels)
			var rows []model.PerfMetric
			for i := range MaxRecentModels + 10 {
				name := fmt.Sprintf("[按次]model-%02d", i)
				if i < MaxRecentModels {
					names = append(names, name)
				}
				// From one active hour in twenty to nine in ten, over ten days.
				share := 0.05 + 0.85*float64(i)/float64(MaxRecentModels+10)
				for hour := range int64(240) {
					if rng.Float64() >= share {
						continue
					}
					for _, group := range []string{"default", "vip", "inactive"} {
						requests := 1 + rng.Int63n(20)
						rows = append(rows, model.PerfMetric{
							ModelName: name, Group: group, BucketTs: currentHour - hour*3600,
							RequestCount: requests, SuccessCount: rng.Int63n(requests + 1), TotalLatencyMs: requests * 900,
						})
					}
				}
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)
			groups := []string{"default", "vip"}

			for _, tc := range []struct {
				name       string
				groups     []string
				recent     []string
				statements int64
				fewerRows  bool
			}{
				{"dashboard naming models", groups, names, 2, true},
				{"every group", nil, names, 2, true},
				{"dashboard", groups, nil, 1, false},
				{"only empty names", groups, []string{"", ""}, 1, false},
				{"no allowed group", []string{}, names, 0, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var want, got SummaryAllResult
					var wantErr, gotErr error
					wantStatements, wantRows := countStatements(func() {
						want, wantErr = querySummaryAllReference(now, 24, tc.groups, 300, 7*24, tc.recent...)
					})
					gotStatements, gotRows := countStatements(func() {
						got, gotErr = querySummaryAll(now, 24, tc.groups, tc.recent, 300, 7*24)
					})
					require.NoError(t, wantErr)
					require.NoError(t, gotErr)
					sortModelTies(want.Models)
					require.Equal(t, want, got)
					t.Logf("statements %d -> %d, rows %d -> %d", wantStatements, gotStatements, wantRows, gotRows)
					require.Equal(t, tc.statements, gotStatements)
					require.LessOrEqual(t, gotRows, wantRows)
					if tc.fewerRows {
						require.NotEmpty(t, got.RecentSuccessSeries)
						require.Less(t, gotRows, wantRows)
					}
				})
			}
		})
	}
}

// TestQueryStatusSummaryReadsStatusPoints: the pricing page's summary is one
// statement, whatever models an older page names, and the database merges the
// rows into status points before it returns them, so a week of one-minute
// buckets comes back as at most 72 rows a model.
func TestQueryStatusSummaryReadsStatusPoints(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			windowStart := statusWindowStart(now, 7*24, 60)
			names := []string{"model-a", "model-b", "model-c"}
			var rows []model.PerfMetric
			requests := int64(0)
			for ts := windowStart; ts <= now.Unix(); ts += 17 * 60 {
				requests += 2
				for _, name := range names {
					for _, group := range []string{"default", "vip"} {
						rows = append(rows, model.PerfMetric{ModelName: name, Group: group, BucketTs: ts, RequestCount: 1, SuccessCount: 1, TotalLatencyMs: 100})
					}
				}
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)

			for _, groups := range [][]string{{"default", "vip"}, nil} {
				var result SummaryAllResult
				var err error
				statements, read := countStatements(func() {
					result, err = querySummary(true, now, 24, groups, names, 60, 7*24)
				})
				require.NoError(t, err)
				assert.Equal(t, int64(1), statements)
				assert.Equal(t, int64(len(names)*statusPointLimit), read, "%d rows are stored", len(rows))
				require.Len(t, result.Models, len(names))
				for _, summary := range result.Models {
					assert.Equal(t, requests, summary.RequestCount)
					assert.Len(t, summary.RecentSuccessSeries, statusPointLimit)
					assert.Equal(t, summary.RecentSuccessSeries, result.RecentSuccessSeries[summary.ModelName])
				}
			}

			statements, _ := countStatements(func() {
				result, err := queryStatusSummary(now, []string{}, 60, 7*24)
				require.NoError(t, err)
				assert.Empty(t, result.Models)
			})
			assert.Zero(t, statements, "no group allowed")
		})
	}
}

// TestQueryStatusSummaryEqualSpellings: two models of a site whose names
// differ only in case have traffic in every point of the window. MySQL's
// default collations keep both in one row a bucket, under the spelling that
// was written first, here each in turn. Both must still have every point,
// with the numbers of the shared rows, and the summary counts those once. On
// the other databases, and in a case-sensitive MySQL column, they are two
// models.
func TestQueryStatusSummaryEqualSpellings(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
	windowStart := statusWindowStart(now, 6, 300)
	points := func(rate float64) []SuccessRatePoint {
		series := make([]SuccessRatePoint, statusPointLimit)
		for i := range series {
			series[i] = SuccessRatePoint{Ts: windowStart + int64(i)*300, SuccessRate: rate}
		}
		return series
	}
	check := func(t *testing.T, ignoreCase bool) {
		for i := range int64(statusPointLimit) {
			rows := []*model.PerfMetric{
				{ModelName: "Chat-Pro", Group: "default", BucketTs: windowStart + i*300, RequestCount: 2, TotalLatencyMs: 600},
				{ModelName: "chat-pro", Group: "default", BucketTs: windowStart + i*300, RequestCount: 2, SuccessCount: 2, TotalLatencyMs: 200},
			}
			require.NoError(t, model.UpsertPerfMetric(rows[i%2]))
			require.NoError(t, model.UpsertPerfMetric(rows[1-i%2]))
		}

		result, err := querySummary(true, now, 6, []string{"default"}, []string{"chat-pro", "CHAT-PRO"}, 300, 6)
		require.NoError(t, err)

		assert.Equal(t, ignoreCase, result.ModelNamesIgnoreCase)
		assert.Equal(t, &Summary{AvgLatencyMs: 200, SuccessRate: 50}, result.Summary)
		models := lo.KeyBy(result.Models, func(m ModelSummary) string { return m.ModelName })
		require.Len(t, models, 2)
		if ignoreCase {
			for name, summary := range models {
				assert.Equal(t, int64(4*statusPointLimit), summary.RequestCount, name)
				assert.Equal(t, 50.0, summary.SuccessRate, name)
				assert.Equal(t, int64(200), summary.AvgLatencyMs, name)
				assert.Equal(t, points(50), summary.RecentSuccessSeries, name)
			}
			assert.Equal(t, map[string][]SuccessRatePoint{"chat-pro": points(50), "CHAT-PRO": points(50)}, result.RecentSuccessSeries)
			return
		}
		assert.Equal(t, points(100), models["chat-pro"].RecentSuccessSeries)
		assert.Equal(t, points(0), models["Chat-Pro"].RecentSuccessSeries)
		assert.Equal(t, map[string][]SuccessRatePoint{"chat-pro": points(100)}, result.RecentSuccessSeries)
	}
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			check(t, dialect.name == "mysql")
			if dialect.name == "mysql" {
				require.NoError(t, model.DB.Exec("DELETE FROM perf_metrics").Error)
				require.NoError(t, model.DB.Exec("ALTER TABLE perf_metrics MODIFY model_name varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin").Error)
				check(t, false)
			}
		})
	}
}

// recordStatementTexts collects the distinct SQL texts, with placeholders,
// of the queries model.DB runs from now until the test ends: the texts gorm
// prepares a statement for.
func recordStatementTexts(t *testing.T) map[string]struct{} {
	t.Helper()
	var mu sync.Mutex
	texts := map[string]struct{}{}
	record := func(tx *gorm.DB) {
		mu.Lock()
		texts[tx.Statement.SQL.String()] = struct{}{}
		mu.Unlock()
	}
	callbacks := model.DB.Callback()
	require.NoError(t, callbacks.Query().After("gorm:query").Register("test:record_text", record))
	require.NoError(t, callbacks.Row().After("gorm:row").Register("test:record_text", record))
	t.Cleanup(func() {
		require.NoError(t, callbacks.Query().Remove("test:record_text"))
		require.NoError(t, callbacks.Row().Remove("test:record_text"))
	})
	return texts
}

// preparedStatementCount is the number of SQL texts gorm keeps a prepared
// statement for, or -1 when model.DB does not prepare statements
// (PostgreSQL, which runs with the simple protocol).
func preparedStatementCount() int {
	prepared, ok := model.DB.ConnPool.(*gorm.PreparedStmtDB)
	if !ok {
		return -1
	}
	prepared.Mux.RLock()
	defer prepared.Mux.RUnlock()
	return len(prepared.Stmts)
}

// TestQuerySummaryAllStatementTexts bounds the number of distinct statements
// the summary sends for any number of requested models. MySQL and SQLite run
// with prepared statements: gorm keeps one for every SQL text it has seen and
// never drops it, and MySQL holds it on every connection that ran it, so a
// text for every list length would pile up (MySQL refuses new ones past
// max_prepared_stmt_count).
func TestQuerySummaryAllStatementTexts(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			currentHour := now.Unix() - now.Unix()%3600
			rng := rand.New(rand.NewSource(11))
			names := make([]string, 0, MaxRecentModels)
			var rows []model.PerfMetric
			for i := range MaxRecentModels {
				name := fmt.Sprintf("model-%02d", i)
				names = append(names, name)
				// The last ten models are busy every hour, so their status series
				// starts inside the window and they read nothing before it.
				share := float64(i+1) / float64(MaxRecentModels-10)
				for hour := range int64(240) {
					if rng.Float64() >= share {
						continue
					}
					requests := 1 + rng.Int63n(20)
					rows = append(rows, model.PerfMetric{
						ModelName: name, Group: "default", BucketTs: currentHour - hour*3600,
						RequestCount: requests, SuccessCount: rng.Int63n(requests + 1), TotalLatencyMs: requests * 900,
					})
				}
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)

			preparedBefore := preparedStatementCount()
			texts := recordStatementTexts(t)
			// Every batch size, with all, some and none of the models reading
			// buckets before the window.
			for count := 1; count <= MaxRecentModels; count++ {
				for _, batch := range [][]string{names[:count], names[MaxRecentModels-count:]} {
					_, err := querySummaryAll(now, 24, []string{"default", "vip"}, batch, 300, 7*24)
					require.NoError(t, err)
				}
			}
			preparedAfter := preparedStatementCount()
			t.Logf("distinct statements: %d, prepared statements: %d -> %d", len(texts), preparedBefore, preparedAfter)
			// The status history padded to three lengths, and the buckets
			// without models before the window or padded to the same three.
			require.LessOrEqual(t, len(texts), 7)
			if preparedBefore >= 0 {
				require.LessOrEqual(t, preparedAfter-preparedBefore, 7)
			}
		})
	}
}

// logEntries keeps every line a gorm logger prints.
type logEntries struct {
	mu      sync.Mutex
	entries []string
}

func (l *logEntries) Printf(format string, args ...any) {
	l.mu.Lock()
	l.entries = append(l.entries, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

// TestQuerySummaryAllSlowLogLines checks what the SQL log prints for the
// summary's statements when they are slow: each one cut to about a kilobyte
// (the status history of fifty models is over 20 KB of SQL), and without the
// values, as for every other statement while DEBUG is off.
func TestQuerySummaryAllSlowLogLines(t *testing.T) {
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
			currentHour := now.Unix() - now.Unix()%3600
			names := make([]string, 0, MaxRecentModels)
			var rows []model.PerfMetric
			for i := range MaxRecentModels {
				name := fmt.Sprintf("logged-model-%02d", i)
				names = append(names, name)
				for hour := int64(0); hour < 72; hour += 1 + int64(i%5) {
					rows = append(rows, model.PerfMetric{
						ModelName: name, Group: "default", BucketTs: currentHour - hour*3600,
						RequestCount: 3, SuccessCount: 2, TotalLatencyMs: 900,
					})
				}
			}
			require.NoError(t, model.DB.CreateInBatches(rows, 500).Error)

			// The SQL log as model.InitDB sets it up while DEBUG is off, with
			// every statement counted as slow.
			lines := &logEntries{}
			db := model.DB
			model.DB = db.Session(&gorm.Session{Logger: logger.New(lines, logger.Config{
				SlowThreshold:        time.Nanosecond,
				LogLevel:             logger.Warn,
				ParameterizedQueries: true,
			})})
			defer func() { model.DB = db }()
			_, err := querySummaryAll(now, 24, []string{"default", "vip", "auto"}, names, 300, 72)
			require.NoError(t, err)

			require.Len(t, lines.entries, 2)
			for _, entry := range lines.entries {
				t.Logf("logged %d bytes, values shown: %v: %.120s", len(entry), strings.Contains(entry, "logged-model-"), entry)
				require.LessOrEqual(t, len(entry), 1400)
				require.NotContains(t, entry, "logged-model-")
			}
		})
	}
}

// useSummaryCache empties the summary cache, gives it a clock the test moves,
// and points model.DB, for the rest of the test, at one handle that counts
// statements. The handle stays the same, so the cache can answer from it.
func useSummaryCache(t *testing.T) (counter *statementCounter, clock *time.Time) {
	t.Helper()
	clearSummaryCache := func() {
		summaryCacheMu.Lock()
		clear(summaryCache)
		summaryCacheMu.Unlock()
	}
	clearSummaryCache()
	start := time.Now()
	clock = &start
	previousNow, previousDB := summaryCacheNow, model.DB
	summaryCacheNow = func() time.Time { return *clock }
	counter = &statementCounter{Interface: logger.Discard}
	model.DB = model.DB.Session(&gorm.Session{Logger: counter})
	t.Cleanup(func() {
		summaryCacheNow, model.DB = previousNow, previousDB
		clearSummaryCache()
	})
	return counter, clock
}

func seedSummaryCacheRows(t *testing.T) {
	t.Helper()
	ts := time.Now().Add(-2 * time.Hour).Unix()
	require.NoError(t, model.DB.Create(&[]model.PerfMetric{
		{ModelName: "chat", Group: "default", BucketTs: ts, RequestCount: 4, SuccessCount: 4, TotalLatencyMs: 400},
		{ModelName: "chat", Group: "vip", BucketTs: ts, RequestCount: 4, SuccessCount: 0, TotalLatencyMs: 800},
		{ModelName: "vip-only", Group: "vip", BucketTs: ts, RequestCount: 2, SuccessCount: 1, TotalLatencyMs: 200},
	}).Error)
}

// TestQuerySummaryAllCachedSharesOnlyEqualRequests: requests share a summary
// exactly when they have the same groups, whatever hours and models they ask
// for: neither can make the server read the window again.
func TestQuerySummaryAllCachedSharesOnlyEqualRequests(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)
	statementsOf := func(fn func()) int64 {
		before := counter.statements.Load()
		fn()
		return counter.statements.Load() - before
	}
	query := func(hours int, groups []string, recent ...string) SummaryAllResult {
		t.Helper()
		result, err := QuerySummaryAllCached(hours, groups, recent...)
		require.NoError(t, err)
		return result
	}

	var first SummaryAllResult
	require.Equal(t, int64(1), statementsOf(func() { first = query(6, []string{"default", "vip"}) }))
	require.Len(t, first.Models, 2)
	require.Empty(t, first.RecentSuccessSeries)
	for _, same := range []func() SummaryAllResult{
		func() SummaryAllResult { return query(6, []string{"default", "vip"}) },
		// The same set of groups, in another order and repeated.
		func() SummaryAllResult { return query(6, []string{"vip", "default", "vip"}) },
		// Other hours, which change nothing.
		func() SummaryAllResult { return query(24, []string{"default", "vip"}) },
		func() SummaryAllResult { return query(-5, []string{"default", "vip"}) },
	} {
		var again SummaryAllResult
		require.Equal(t, int64(0), statementsOf(func() { again = same() }))
		require.Equal(t, first, again)
	}
	// An older page names its models: their series come from the same
	// summary, which stays as it was for the others.
	var named SummaryAllResult
	require.Equal(t, int64(0), statementsOf(func() { named = query(6, []string{"default", "vip"}, "", "chat", "unknown", "chat") }))
	require.Equal(t, first.Models, named.Models)
	require.Len(t, named.RecentSuccessSeries, 1)
	require.Len(t, named.RecentSuccessSeries["chat"], 1)
	require.Equal(t, 50.0, named.RecentSuccessSeries["chat"][0].SuccessRate)
	require.Equal(t, first, query(6, []string{"default", "vip"}))

	// Other groups are never answered from a summary of these.
	var defaultOnly, every SummaryAllResult
	require.Equal(t, int64(1), statementsOf(func() { defaultOnly = query(6, []string{"default"}, "chat", "vip-only") }))
	require.Len(t, defaultOnly.Models, 1)
	require.Equal(t, 100.0, defaultOnly.Models[0].SuccessRate)
	require.NotContains(t, defaultOnly.RecentSuccessSeries, "vip-only")
	require.Equal(t, int64(1), statementsOf(func() { every = query(6, nil) }))
	require.Equal(t, first.Models, every.Models)
	// No group allowed: nothing to read, nothing kept.
	var none SummaryAllResult
	require.Equal(t, int64(0), statementsOf(func() { none = query(6, []string{}, "chat", "vip-only") }))
	require.Empty(t, none.Models)

	// A summary read from another database handle is not used.
	model.DB = model.DB.Session(&gorm.Session{Logger: counter})
	require.Equal(t, int64(1), statementsOf(func() { query(6, []string{"default", "vip"}) }))
	// Nor one read with another bucket size.
	usePerfBucketTime(t, "hour")
	var hourly SummaryAllResult
	require.Equal(t, int64(1), statementsOf(func() { hourly = query(6, []string{"default", "vip"}) }))
	require.Equal(t, int64(3600), hourly.BucketSeconds)
	require.Equal(t, 6, hourly.StatusWindowHours)
	// Nor one read with another status window: the rows, two hours old, are
	// outside the last hour.
	usePerfStatusWindow(t, 1)
	var lastHour SummaryAllResult
	require.Equal(t, int64(1), statementsOf(func() { lastHour = query(6, []string{"default", "vip"}, "chat") }))
	require.Equal(t, 1, lastHour.StatusWindowHours)
	require.Empty(t, lastHour.Models)
	require.Empty(t, lastHour.RecentSuccessSeries)
	require.Equal(t, int64(0), statementsOf(func() { query(6, []string{"default", "vip"}) }))
}

// pausingLogger holds the statement numbered pauseAt, once it has run,
// until release is closed.
type pausingLogger struct {
	logger.Interface
	traced  atomic.Int64
	pauseAt int64
	paused  chan struct{}
	release chan struct{}
}

func (l *pausingLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *pausingLogger) Trace(context.Context, time.Time, func() (string, int64), error) {
	if l.traced.Add(1) == l.pauseAt {
		close(l.paused)
		<-l.release
	}
}

// TestIdleStatusColorFollowsTheSetting: periods without requests are green
// unless the site chose gray, and have no colour while metrics are off. A
// change shows at once, also in a summary answered from memory, for a visitor
// without any allowed group and for a page that names its models.
func TestIdleStatusColorFollowsTheSetting(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)
	previous := perf_metrics_setting.GetSetting()
	set := func(enabled, gray bool) {
		t.Helper()
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
			"perf_metrics_setting.enabled":          fmt.Sprint(enabled),
			"perf_metrics_setting.idle_status_gray": fmt.Sprint(gray),
		}))
	}
	t.Cleanup(func() { set(previous.Enabled, previous.IdleStatusGray) })
	assert.False(t, previous.IdleStatusGray, "the default is green")

	groups := []string{"default"}
	_, err := QuerySummaryAllCached(6, groups)
	require.NoError(t, err)
	read := counter.statements.Load()
	for _, tc := range []struct {
		enabled, gray bool
		want          string
	}{
		{true, false, "green"},
		{true, true, "gray"},
		{false, true, ""},
		{false, false, ""},
		{true, false, "green"},
	} {
		set(tc.enabled, tc.gray)
		for _, request := range []struct {
			groups []string
			recent []string
		}{{groups: groups}, {groups: groups, recent: []string{"chat"}}, {groups: []string{}}} {
			summary, err := QuerySummaryAllCached(6, request.groups, request.recent...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, summary.IdleStatusColor)
		}
	}
	assert.Equal(t, read, counter.statements.Load(), "a change of the colour reads nothing again")

	set(true, true)
	details, err := Query(QueryParams{Model: "chat", Hours: 24, AllowedGroups: groups})
	require.NoError(t, err)
	assert.Equal(t, "gray", details.IdleStatusColor)
}

// TestClearSummaryCacheDropsReadingsUnderWay: a reading that read the
// database before a clear keeps no result, and a request after the clear
// reads anew instead of waiting for that reading.
func TestClearSummaryCacheDropsReadingsUnderWay(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	useSummaryCache(t)
	pausing := &pausingLogger{Interface: logger.Discard, pauseAt: 1, paused: make(chan struct{}), release: make(chan struct{})}
	model.DB = model.DB.Session(&gorm.Session{Logger: pausing})
	groups := []string{"default", "vip"}

	stale := make(chan SummaryAllResult, 1)
	go func() {
		result, err := QuerySummaryAllCached(24, groups, "chat")
		assert.NoError(t, err)
		stale <- result
	}()
	// Its statement has run.
	<-pausing.paused
	ClearSummaryCache()
	var row model.PerfMetric
	require.NoError(t, model.DB.Where("model_name = ? AND "+referenceGroupColumn()+" = ?", "chat", "default").First(&row).Error)
	require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{ModelName: "chat", Group: "default", BucketTs: row.BucketTs, RequestCount: 1, SuccessCount: 1}))

	fresh, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, int64(9), fresh.Models[0].RequestCount)
	close(pausing.release)
	require.Equal(t, int64(8), (<-stale).Models[0].RequestCount)

	statements := pausing.traced.Load()
	kept, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, statements, pausing.traced.Load(), "answered from the cache")
	require.Equal(t, fresh, kept)
}

// TestQuerySummaryAllCachedExpires: a summary is read again once it has been
// kept for summaryCacheTTL, and sees what was recorded since.
func TestQuerySummaryAllCachedExpires(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, clock := useSummaryCache(t)
	groups := []string{"default", "vip"}

	first, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, int64(8), first.Models[0].RequestCount)
	Record(Sample{Model: "chat", Group: "default", LatencyMs: 100, Success: true})

	*clock = clock.Add(summaryCacheTTL - time.Second)
	cached, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, first, cached)
	require.Equal(t, int64(1), counter.statements.Load())

	*clock = clock.Add(time.Second)
	fresh, err := QuerySummaryAllCached(24, groups, "chat")
	require.NoError(t, err)
	require.Equal(t, int64(2), counter.statements.Load())
	require.Equal(t, int64(9), fresh.Models[0].RequestCount)
}

// slowLogger moves the cache's clock by took at every statement, as if the
// statement had run that long.
type slowLogger struct {
	*statementCounter
	clock *time.Time
	took  time.Duration
}

func (l *slowLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *slowLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	l.statementCounter.Trace(ctx, begin, fc, err)
	*l.clock = l.clock.Add(l.took)
}

// TestQuerySummaryAllCachedKeepsSlowReadings: a summary is kept from the end
// of its reading, twenty times as long as that took but no longer than five
// minutes, so a site whose window is slow to read still answers from memory.
func TestQuerySummaryAllCachedKeepsSlowReadings(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, clock := useSummaryCache(t)

	for _, tc := range []struct{ took, kept time.Duration }{
		{100 * time.Millisecond, 30 * time.Second},
		{3 * time.Second, time.Minute},
		{40 * time.Second, 5 * time.Minute},
	} {
		model.DB = model.DB.Session(&gorm.Session{Logger: &slowLogger{statementCounter: counter, clock: clock, took: tc.took}})
		statements := counter.statements.Load()
		_, err := QuerySummaryAllCached(6, nil)
		require.NoError(t, err)
		*clock = clock.Add(tc.kept - time.Second)
		_, err = QuerySummaryAllCached(6, nil)
		require.NoError(t, err)
		require.Equal(t, statements+1, counter.statements.Load(), "read in %s", tc.took)
		*clock = clock.Add(time.Second)
		_, err = QuerySummaryAllCached(6, nil)
		require.NoError(t, err)
		require.Equal(t, statements+2, counter.statements.Load(), "read in %s", tc.took)
	}
}

// hangingLogger holds back some statements, by their number, until their
// channel is closed, like a connection that hangs.
type hangingLogger struct {
	*statementCounter
	hanging map[int64]chan struct{}
}

func (l *hangingLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *hangingLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	l.statementCounter.Trace(ctx, begin, fc, err)
	if release, ok := l.hanging[l.statements.Load()]; ok {
		<-release
	}
}

// TestQuerySummaryAllCachedOutlastsAHangingReading: a reading that hangs
// keeps no request waiting. Without an earlier summary the second attempt
// answers, and the time the first one hung does not make the summary be kept
// longer; with one, that summary answers.
func TestQuerySummaryAllCachedOutlastsAHangingReading(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, clock := useSummaryCache(t)
	hanging := map[int64]chan struct{}{1: make(chan struct{}), 3: make(chan struct{})}
	model.DB = model.DB.Session(&gorm.Session{Logger: &hangingLogger{statementCounter: counter, hanging: hanging}})

	first, err := QuerySummaryAllCached(6, nil)
	require.NoError(t, err)
	require.Len(t, first.Models, 2)
	require.Equal(t, int64(2), counter.statements.Load())
	close(hanging[1])

	*clock = clock.Add(summaryCacheTTL)
	Record(Sample{Model: "chat", Group: "default", LatencyMs: 100, Success: true})
	stale, err := QuerySummaryAllCached(6, nil)
	require.NoError(t, err)
	require.Equal(t, first, stale)
	require.Equal(t, int64(3), counter.statements.Load(), "read again after its usual time")
	close(hanging[3])
	require.Eventually(t, func() bool {
		result, err := QuerySummaryAllCached(6, nil)
		return err == nil && result.Models[0].RequestCount == 9
	}, 10*time.Second, 10*time.Millisecond, "the reading that hung is kept once it ends")
}

// TestQuerySummaryAllCachedKeepsNoFailure: rejected and failed requests are
// answered as QuerySummaryAll answers them, and not kept; an earlier summary
// answers in place of a failure for a while.
func TestQuerySummaryAllCachedKeepsNoFailure(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	_, clock := useSummaryCache(t)

	_, err := QuerySummaryAllCached(24, nil, make([]string, MaxRecentModels+1)...)
	require.EqualError(t, err, "Invalid parameters")

	require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics", "perf_metrics_away"))
	_, err = QuerySummaryAllCached(24, nil, "chat")
	require.Error(t, err)
	require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics_away", "perf_metrics"))
	result, err := QuerySummaryAllCached(24, nil, "chat")
	require.NoError(t, err)
	require.Len(t, result.Models, 2)

	require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics", "perf_metrics_away"))
	*clock = clock.Add(summaryCacheTTL)
	stale, err := QuerySummaryAllCached(24, nil, "chat")
	require.NoError(t, err)
	require.Equal(t, result, stale)
	*clock = clock.Add(summaryStaleTTL)
	_, err = QuerySummaryAllCached(24, nil, "chat")
	require.Error(t, err)
}

// TestQuerySummaryAllCachedReadsOnceForConcurrentRequests: requests arriving
// together for a summary not yet kept wait for one reading.
func TestQuerySummaryAllCachedReadsOnceForConcurrentRequests(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)

	results := make([]SummaryAllResult, 16)
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = QuerySummaryAllCached(24, []string{"vip", "default"}, "chat", "vip-only")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), counter.statements.Load())
	for _, result := range results[1:] {
		require.Equal(t, results[0], result)
	}
}

// TestQuerySummaryAllCachedHoldsBoundedEntries: the cache holds at most
// summaryCacheMaxEntries summaries.
func TestQuerySummaryAllCachedHoldsBoundedEntries(t *testing.T) {
	usePerfTestDatabase(t, "sqlite", "")
	seedSummaryCacheRows(t)
	counter, _ := useSummaryCache(t)

	for i := range summaryCacheMaxEntries + 10 {
		_, err := QuerySummaryAllCached(24, []string{fmt.Sprintf("group-%d", i)})
		require.NoError(t, err)
		summaryCacheMu.Lock()
		held := len(summaryCache)
		summaryCacheMu.Unlock()
		require.LessOrEqual(t, held, summaryCacheMaxEntries)
	}
	// The latest is still held, the first one gave way.
	before := counter.statements.Load()
	_, err := QuerySummaryAllCached(24, []string{fmt.Sprintf("group-%d", summaryCacheMaxEntries+9)})
	require.NoError(t, err)
	require.Equal(t, before, counter.statements.Load())
	_, err = QuerySummaryAllCached(24, []string{"group-0"})
	require.NoError(t, err)
	require.Greater(t, counter.statements.Load(), before)
}
