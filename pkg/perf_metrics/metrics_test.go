package perfmetrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyRelayOutcome(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  *types.NewAPIError
		want Outcome
	}{
		{"success", context.Background(), nil, OutcomeSuccess},
		{"upstream bad request", context.Background(), types.InitOpenAIError("unknown", 400), OutcomeIgnored},
		{"upstream credentials returned as 400", context.Background(), types.InitOpenAIError("invalid_api_key", 400), OutcomeFailure},
		{"wrapped credentials keep their cause", context.Background(), types.NewErrorWithStatusCode(types.InitOpenAIError("invalid_api_key", 400), types.ErrorCodeInvalidRequest, 400), OutcomeFailure},
		{"upstream context limit returned as 500", context.Background(), types.InitOpenAIError("context_length_exceeded", 500), OutcomeIgnored},
		{"local rate limit", context.Background(), types.NewErrorWithStatusCode(errors.New("limited"), types.ErrorCodeInvalidRequest, 429), OutcomeIgnored},
		{"upstream rate limit", context.Background(), types.InitOpenAIError("rate_limit_exceeded", 429), OutcomeFailure},
		{"local quota", context.Background(), types.NewError(errors.New("quota"), types.ErrorCodeInsufficientUserQuota), OutcomeIgnored},
		{"local violation fee", context.Background(), types.NewError(errors.New("csam"), types.ErrorCodeViolationFeeGrokCSAM), OutcomeIgnored},
		{"upstream quota", context.Background(), types.InitOpenAIError("insufficient_quota", 429), OutcomeFailure},
		{"upstream gateway quota", context.Background(), types.InitOpenAIError(types.ErrorCodeInsufficientUserQuota, 403), OutcomeFailure},
		{"unavailable channel", context.Background(), types.NewErrorWithStatusCode(errors.New("disabled"), types.ErrorCodeGetChannelFailed, 403), OutcomeFailure},
		{"empty upstream response", context.Background(), types.NewError(errors.New("empty"), types.ErrorCodeEmptyResponse), OutcomeFailure},
		{"network failure", context.Background(), types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), OutcomeFailure},
		{"connection closed after non-stream response", canceled, nil, OutcomeSuccess},
		{"client cancellation", canceled, types.NewOpenAIError(errors.New("context canceled"), types.ErrorCodeDoRequestFailed, 500), OutcomeIgnored},
		{"upstream deadline", context.Background(), types.NewOpenAIError(context.DeadlineExceeded, types.ErrorCodeDoRequestFailed, 504), OutcomeFailure},
		{"moderation flag", context.Background(), types.NewErrorWithStatusCode(errors.New("flagged"), types.ErrorCodeContentModerationFlagged, 400), OutcomeIgnored},
		{"moderation unavailable", context.Background(), types.NewErrorWithStatusCode(errors.New("unavailable"), types.ErrorCodeContentModerationUnavailable, 503), OutcomeIgnored},
		{"moderation unsupported", context.Background(), types.NewErrorWithStatusCode(errors.New("unsupported"), types.ErrorCodeContentModerationUnsupported, 400), OutcomeIgnored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ClassifyRelayOutcome(tc.ctx, &relaycommon.RelayInfo{}, tc.err))
		})
	}
	assert.Equal(t, OutcomeIgnored, ClassifyRelayOutcome(context.Background(), &relaycommon.RelayInfo{PerformanceBusinessRejection: true}, nil))
}

func TestStreamOutcomeClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(*relaycommon.StreamStatus)
		end  relaycommon.StreamEndReason
		want Outcome
	}{
		{"completed", (*relaycommon.StreamStatus).MarkCompleted, relaycommon.StreamEndReasonEOF, OutcomeSuccess},
		{"business rejection", func(s *relaycommon.StreamStatus) { s.MarkFailed("context_length_exceeded", "", 0) }, relaycommon.StreamEndReasonEOF, OutcomeIgnored},
		{"service error", func(s *relaycommon.StreamStatus) { s.MarkFailed("server_error", "", 0) }, relaycommon.StreamEndReasonEOF, OutcomeFailure},
		{"error after completion", func(s *relaycommon.StreamStatus) { s.MarkCompleted(); s.MarkFailed("", "server_error", 0) }, relaycommon.StreamEndReasonEOF, OutcomeFailure},
		{"output limit", func(s *relaycommon.StreamStatus) { s.MarkIncomplete("max_output_tokens") }, relaycommon.StreamEndReasonEOF, OutcomeSuccess},
		{"content filter", func(s *relaycommon.StreamStatus) { s.MarkIncomplete("content_filter") }, relaycommon.StreamEndReasonEOF, OutcomeIgnored},
		{"client cancel", (*relaycommon.StreamStatus).MarkCancelled, relaycommon.StreamEndReasonEOF, OutcomeIgnored},
		{"client gone", nil, relaycommon.StreamEndReasonClientGone, OutcomeIgnored},
		{"timeout", nil, relaycommon.StreamEndReasonTimeout, OutcomeFailure},
		{"missing terminal", nil, relaycommon.StreamEndReasonEOF, OutcomeFailure},
		{"done marker without terminal", nil, relaycommon.StreamEndReasonDone, OutcomeSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := relaycommon.NewStreamStatus()
			stream.RequireTerminal()
			if tc.mark != nil {
				tc.mark(stream)
			}
			stream.SetEndReason(tc.end, nil)
			assert.Equal(t, tc.want, ClassifyRelayOutcome(context.Background(), &relaycommon.RelayInfo{StreamStatus: stream}, nil))
		})
	}
}

func TestClientCancellationDuringUpstreamRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := relaycommon.NewStreamStatus()
	stream.RequireTerminal()
	stream.SetEndReason(relaycommon.StreamEndReasonScannerErr, errors.New("reader closed"))
	assert.Equal(t, OutcomeIgnored, ClassifyRelayOutcome(ctx, &relaycommon.RelayInfo{StreamStatus: stream}, nil))

	deadline := relaycommon.NewStreamStatus()
	deadline.SetEndReason(relaycommon.StreamEndReasonClientGone, context.DeadlineExceeded)
	assert.Equal(t, OutcomeFailure, ClassifyRelayOutcome(context.Background(), &relaycommon.RelayInfo{StreamStatus: deadline}, nil))
}

func TestPerformanceWindowIncludesCurrentHour(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
	start, end := queryWindow(now, 24)
	assert.Equal(t, time.Date(2026, 9, 13, 13, 0, 0, 0, time.UTC).Unix(), start)
	assert.Equal(t, now.Unix(), end)
}

// A status point weighs the buckets merged into it by their requests, an
// empty bucket is no point, and an unknown size counts as an hour. (The
// sizes, the coarser rows of a switch and the cap are checked on the
// databases in TestQuerySummaryAllStatusPointsFollowTheBucketSize.)
func TestStatusSeriesWeightsMergedBuckets(t *testing.T) {
	buckets := map[int64]counters{
		3600:  {requestCount: 100, successCount: 100},
		3900:  {requestCount: 1},
		7200:  {requestCount: 1, successCount: 1},
		10800: {},
	}
	assert.Equal(t, []SuccessRatePoint{{Ts: 3600, SuccessRate: 99.01}, {Ts: 7200, SuccessRate: 100}}, statusSeries(buckets, 3600))
	assert.Equal(t, []SuccessRatePoint{{Ts: 3600, SuccessRate: 100}, {Ts: 3900, SuccessRate: 0}, {Ts: 7200, SuccessRate: 100}}, statusSeries(buckets, 300))
	assert.Equal(t, statusSeries(buckets, 3600), statusSeries(buckets, 0))
	assert.Nil(t, statusSeries(map[int64]counters{300: {}}, 300))
}

func TestClassifyChannelTestOutcome(t *testing.T) {
	// A channel's status code mapping, applied as service.ResetStatusCode
	// applies {"400":"503","500":"400"}.
	mapping := func(upstream *types.NewAPIError) {
		switch upstream.StatusCode {
		case 400:
			upstream.StatusCode = 503
		case 500:
			upstream.StatusCode = 400
		}
	}
	for _, tc := range []struct {
		name    string
		err     *types.NewAPIError
		mapping func(*types.NewAPIError)
		want    Outcome
	}{
		{"success", nil, nil, OutcomeSuccess},
		{"channel not selectable", types.NewError(errors.New("disabled"), types.ErrorCodeGetChannelFailed), nil, OutcomeIgnored},
		{"every key disabled", types.NewErrorWithStatusCode(errors.New("no enabled keys"), types.ErrorCodeChannelNoAvailableKey, 500), nil, OutcomeIgnored},
		{"relay info", types.NewError(errors.New("bad"), types.ErrorCodeGenRelayInfoFailed), nil, OutcomeIgnored},
		{"marshal", types.NewError(errors.New("bad"), types.ErrorCodeJsonMarshalFailed), nil, OutcomeIgnored},
		{"model mapping", types.NewError(errors.New("bad"), types.ErrorCodeChannelModelMappedError), nil, OutcomeIgnored},
		{"conversion", types.NewErrorWithStatusCode(errors.New("bad"), types.ErrorCodeConvertRequestFailed, 400), nil, OutcomeIgnored},
		{"api type", types.NewError(errors.New("bad"), types.ErrorCodeInvalidApiType), nil, OutcomeIgnored},
		{"token count", types.NewError(errors.New("bad"), types.ErrorCodeCountTokenFailed), nil, OutcomeIgnored},
		{"unpriced model", types.NewError(errors.New("golden-unpriced"), types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(400)), nil, OutcomeIgnored},
		{"parameter override", types.NewError(errors.New("bad"), types.ErrorCodeChannelParamOverrideInvalid), nil, OutcomeIgnored},
		{"NovelAI key busy", types.NewErrorWithStatusCode(errors.New("busy"), types.ErrorCodeNovelAIKeyBusy, 429), nil, OutcomeIgnored},
		{"Gemini free key busy", types.NewErrorWithStatusCode(errors.New("busy"), types.ErrorCodeGeminiFreeKeyBusy, 429), nil, OutcomeIgnored},
		{"upstream 400", types.InitOpenAIError("golden_invalid", 400), nil, OutcomeIgnored},
		{"upstream invalid request", types.WithOpenAIError(types.OpenAIError{Type: "invalid_request_error", Code: "bad"}, 422), nil, OutcomeIgnored},
		{"upstream 401", types.InitOpenAIError("invalid_api_key", 401), nil, OutcomeFailure},
		{"upstream 429", types.InitOpenAIError("rate_limit_exceeded", 429), nil, OutcomeFailure},
		{"upstream 500", types.InitOpenAIError("unknown", 500), nil, OutcomeFailure},
		{"connection failure", types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), nil, OutcomeFailure},
		{"200 with an error member", types.NewOpenAIError(errors.New("upstream error: golden failure"), types.ErrorCodeBadResponseBody, 500), nil, OutcomeFailure},
		{"empty answer", types.NewError(errors.New("empty"), types.ErrorCodeEmptyResponse), nil, OutcomeFailure},
		// The relay classifies an upstream answer after the channel's mapping.
		{"upstream 400 mapped to 503", types.InitOpenAIError("golden_invalid", 400), mapping, OutcomeFailure},
		{"upstream 500 mapped to 400", types.InitOpenAIError("unknown", 500), mapping, OutcomeIgnored},
		{"wrapped upstream 400 mapped to 503", types.NewOpenAIError(types.InitOpenAIError("golden_invalid", 400), types.ErrorCodeBadResponse, 500), mapping, OutcomeFailure},
		{"connection failure is not mapped", types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), mapping, OutcomeFailure},
		{"unmapped status", types.InitOpenAIError("rate_limit_exceeded", 429), mapping, OutcomeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil {
				assert.Equal(t, tc.want, ClassifyChannelTestOutcome(nil, tc.mapping))
				return
			}
			status := rootAPIError(tc.err).StatusCode
			assert.Equal(t, tc.want, ClassifyChannelTestOutcome(tc.err, tc.mapping))
			assert.Equal(t, status, rootAPIError(tc.err).StatusCode, "the test's error keeps its status")
		})
	}
}

func TestRecentHistoryRejectsOversizedModelLists(t *testing.T) {
	_, err := QuerySummaryAll(24, nil, make([]string, 51)...)
	require.EqualError(t, err, "Invalid parameters")
}

// Terminal task sampling: success/failure counts, end-to-end latency, and
// token throughput only for successful tasks that report tokens.
func TestRecordTaskResultSamplesTerminalTasks(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	now := time.Now().Unix()
	RecordTaskResult(&model.Task{
		Status:     model.TaskStatusSuccess,
		Group:      "a",
		SubmitTime: now - 120,
		StartTime:  now - 100,
		FinishTime: now,
		Properties: model.Properties{OriginModelName: "video-model"},
	}, &relaycommon.TaskInfo{TotalTokens: 5000})
	RecordTaskResult(&model.Task{
		Status:     model.TaskStatusFailure,
		Group:      "a",
		SubmitTime: now - 60,
		FinishTime: now,
		Properties: model.Properties{OriginModelName: "video-model"},
	}, relaycommon.FailTaskInfo("boom"))
	RecordTaskResult(&model.Task{Status: model.TaskStatusSuccess, FinishTime: now}, nil)

	assert.Equal(t, map[bucketKey]counters{
		{model: "video-model", group: "a"}: {
			requestCount:   2,
			successCount:   1,
			totalLatencyMs: 180000,
			outputTokens:   5000,
			generationMs:   100000,
		},
	}, mergedHotBuckets())
}

// A stream's throughput counts from its first response. One whose output
// reached the client whole once upstream had made it (a NovelAI image
// relayed as a stream) counts over the whole request, as a non-stream
// response does, not over the moment its write took.
func TestRecordRelayResultThroughputWindow(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	for _, whole := range []bool{false, true} {
		RecordRelayResult(context.Background(), &relaycommon.RelayInfo{
			OriginModelName: "image-model", UsingGroup: fmt.Sprintf("whole-%t", whole), IsStream: true,
			StartTime: time.Now().Add(-10 * time.Second), FirstResponseTime: time.Now().Add(-20 * time.Millisecond),
			PerformanceOutputTokens: 1245, PerformanceWholeOutput: whole,
		}, nil)
	}

	buckets := mergedHotBuckets()
	streamed, whole := buckets[bucketKey{model: "image-model", group: "whole-false"}], buckets[bucketKey{model: "image-model", group: "whole-true"}]
	assert.Equal(t, int64(1245), whole.outputTokens)
	assert.GreaterOrEqual(t, whole.generationMs, int64(10_000), "1245 tokens over the 10 s request, about 124 t/s")
	assert.Less(t, streamed.generationMs, int64(5_000), "a stream generates after its first response")
	assert.Equal(t, int64(1), whole.ttftCount, "the time to the images is still the stream's first response")
}

// Immediate submit results: only successes are sampled, timed from relay start.
func TestRecordImmediateTaskResultSamplesSuccessOnly(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	info := &relaycommon.RelayInfo{OriginModelName: "image-model", UsingGroup: "a", StartTime: time.Now().Add(-2 * time.Second)}
	RecordImmediateTaskResult(info, &relaycommon.TaskInfo{Status: model.TaskStatusSuccess, TotalTokens: 4096})
	RecordImmediateTaskResult(info, relaycommon.FailTaskInfo("boom"))
	RecordImmediateTaskResult(info, &relaycommon.TaskInfo{Status: model.TaskStatusInProgress})
	RecordImmediateTaskResult(info, nil)

	merged := mergedHotBuckets()
	require.Len(t, merged, 1)
	got := merged[bucketKey{model: "image-model", group: "a"}]
	assert.GreaterOrEqual(t, got.totalLatencyMs, int64(2000))
	assert.Equal(t, counters{
		requestCount:   1,
		successCount:   1,
		totalLatencyMs: got.totalLatencyMs,
		outputTokens:   4096,
		generationMs:   got.totalLatencyMs,
	}, got)
}

func mergedHotBuckets() map[bucketKey]counters {
	merged := map[bucketKey]counters{}
	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		k.bucketTs = 0
		mergeCounters(merged, k, value.(*hotBucket).snapshot())
		return true
	})
	return merged
}

// TEST_PERF_MYSQL_DSN / TEST_PERF_POSTGRES_DSN optionally run the aggregation
// against isolated real MySQL/PostgreSQL databases.
func TestPerformanceAggregationAndFlush(t *testing.T) {
	usePerfBucketTime(t, "hour")
	for _, dialect := range []struct{ name, env string }{
		{"sqlite", ""}, {"mysql", "TEST_PERF_MYSQL_DSN"}, {"postgres", "TEST_PERF_POSTGRES_DSN"},
	} {
		t.Run(dialect.name, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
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
			if dialect.name == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)

			now := time.Now()
			start, _ := queryWindow(now, 24)
			hour := now.Unix() - now.Unix()%3600 - 3600
			// Historical counters remain usable without reclassification or migration.
			for _, row := range []model.PerfMetric{
				{ModelName: "test-model", Group: "a", BucketTs: hour, RequestCount: 100, SuccessCount: 100, TotalLatencyMs: 100000, TtftCount: 100, TtftSumMs: 10000, OutputTokens: 200, GenerationMs: 40000},
				{ModelName: "test-model", Group: "inactive", BucketTs: hour, RequestCount: 100},
				{ModelName: "test-model", Group: "a", BucketTs: start - 3600, RequestCount: 100},
			} {
				require.NoError(t, model.UpsertPerfMetric(&row))
			}
			groups := []string{"a", "b"}

			RecordRelayResult(context.Background(), &relaycommon.RelayInfo{OriginModelName: "test-model", UsingGroup: "b", StartTime: now}, types.InitOpenAIError("unknown", 400))
			businessRejected, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			require.NotNil(t, businessRejected.Summary)
			assert.Equal(t, 100.0, businessRejected.Summary.SuccessRate)

			failure := &hotBucket{counts: sampleCounters(Sample{LatencyMs: 2000})}
			hotBuckets.Store(bucketKey{model: "test-model", group: "b", bucketTs: hour}, failure)
			before, err := Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			require.NotNil(t, before.Summary)
			assert.Equal(t, Summary{SuccessRate: 99.01, AvgLatencyMs: 1009, AvgTps: 5}, *before.Summary)
			assert.Equal(t, start, before.WindowStart)
			require.Len(t, before.Series, 1)
			assert.Equal(t, hour, before.Series[0].Ts)
			assert.InDelta(t, 99.01, before.Series[0].SuccessRate, 0.01)
			require.Len(t, before.Groups, 2)

			summary, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			assert.Equal(t, before.Summary, summary.Summary)
			require.Len(t, summary.Models, 1)
			assert.Equal(t, 99.01, summary.Models[0].SuccessRate)
			assert.Equal(t, 99.01, summary.Models[0].RecentSuccessSeries[0].SuccessRate)
			encoded, err := common.Marshal(summary)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), "request_count")
			assert.NotContains(t, string(encoded), "success_count")

			flushHotBuckets(time.Now())
			flushHotBuckets(time.Now())
			after, err := Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, before.Summary, after.Summary)
			assert.Equal(t, before.Series, after.Series)

			RecordRelayResult(context.Background(), &relaycommon.RelayInfo{OriginModelName: "test-model", UsingGroup: "a", StartTime: now}, types.InitOpenAIError("context_length_exceeded", 400))
			after, err = Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, before.Summary, after.Summary)
			onlyA, err := Query(QueryParams{Model: "test-model", Group: "a", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, 100.0, onlyA.Summary.SuccessRate)
			empty, err := Query(QueryParams{Model: "missing", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Nil(t, empty.Summary)
			assert.Empty(t, empty.Series)

			require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{ModelName: "second-model", Group: "a", BucketTs: hour, RequestCount: 1}))
			combined, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			assert.Equal(t, 98.04, combined.Summary.SuccessRate)
			assert.Equal(t, 99.01, combined.Models[0].SuccessRate)

			t.Run("recent models are summarized over their status points", func(t *testing.T) {
				for i := range statusPointLimit + 2 {
					require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{
						ModelName: "history-model", Group: "a", BucketTs: hour - int64(i+1)*2*3600,
						RequestCount: 1, SuccessCount: 1,
					}))
				}
				for _, row := range []model.PerfMetric{
					{ModelName: "history-model", Group: "a", BucketTs: hour + 60, RequestCount: 100, SuccessCount: 100},
					{ModelName: "history-model", Group: "inactive", BucketTs: hour + 120, RequestCount: 100},
					{ModelName: "history-model", Group: "a", BucketTs: hour + 2*3600, RequestCount: 1},
					{ModelName: "history-idle", Group: "a", BucketTs: hour - 3*24*3600, RequestCount: 1},
					{ModelName: "history-hidden", Group: "inactive", BucketTs: hour - 3*24*3600, RequestCount: 1},
				} {
					require.NoError(t, model.UpsertPerfMetric(&row))
				}
				require.NoError(t, db.Create(&model.PerfMetric{ModelName: "history-model", Group: "a", BucketTs: hour - 3600}).Error)
				hotBuckets.Store(bucketKey{model: "history-model", group: "b", bucketTs: hour + 120}, &hotBucket{counts: sampleCounters(Sample{})})
				hotBuckets.Store(bucketKey{model: "history-hot", group: "a", bucketTs: hour}, &hotBucket{counts: sampleCounters(Sample{Success: true})})
				hotBuckets.Store(bucketKey{model: "history-hidden", group: "inactive", bucketTs: hour}, &hotBucket{counts: sampleCounters(Sample{})})

				window, err := QuerySummaryAll(24, groups)
				require.NoError(t, err)
				history, err := QuerySummaryAll(24, groups, "history-model", "history-idle", "history-hidden", "history-hot", "missing")
				require.NoError(t, err)
				assert.Equal(t, window.WindowStart, history.WindowStart)
				assert.Equal(t, int64(3600), history.BucketSeconds)
				summaries := lo.KeyBy(history.Models, func(m ModelSummary) string { return m.ModelName })
				// The 71 two-hourly points kept, and the hour with 100 successes
				// and the hot failure.
				assert.Equal(t, int64(172), summaries["history-model"].RequestCount)
				assert.Equal(t, 99.42, summaries["history-model"].SuccessRate)
				assert.Equal(t, int64(1), summaries["history-idle"].RequestCount)
				assert.Equal(t, 0.0, summaries["history-idle"].SuccessRate)
				assert.NotContains(t, summaries, "history-hidden")
				points := history.RecentSuccessSeries["history-model"]
				require.Len(t, points, statusPointLimit)
				expected := make([]SuccessRatePoint, 0, statusPointLimit)
				for i := statusPointLimit - 1; i > 0; i-- {
					expected = append(expected, SuccessRatePoint{Ts: hour - int64(i)*2*3600, SuccessRate: 100})
				}
				expected = append(expected, SuccessRatePoint{Ts: hour, SuccessRate: 99.01})
				assert.Equal(t, expected, points)
				assert.Equal(t, []SuccessRatePoint{{Ts: hour - 3*24*3600, SuccessRate: 0}}, history.RecentSuccessSeries["history-idle"])
				assert.Equal(t, []SuccessRatePoint{{Ts: hour, SuccessRate: 100}}, history.RecentSuccessSeries["history-hot"])
				assert.Empty(t, history.RecentSuccessSeries["history-hidden"])
				assert.Empty(t, history.RecentSuccessSeries["missing"])

				denied, err := QuerySummaryAll(24, []string{}, "history-model", "history-hidden")
				require.NoError(t, err)
				assert.Empty(t, denied.RecentSuccessSeries)
				flushHotBuckets(time.Now())
				persisted, err := QuerySummaryAll(24, groups, "history-model", "history-hot")
				require.NoError(t, err)
				assert.Equal(t, points, persisted.RecentSuccessSeries["history-model"])
				assert.Equal(t, history.RecentSuccessSeries["history-hot"], persisted.RecentSuccessSeries["history-hot"])
			})

			t.Run("recent history stops at the 7 day boundary even with fewer points than the limit", func(t *testing.T) {
				historyStart, _ := queryWindow(now, 7*24)
				for _, row := range []model.PerfMetric{
					{ModelName: "history-boundary", Group: "a", BucketTs: historyStart, RequestCount: 1, SuccessCount: 1},
					{ModelName: "history-boundary", Group: "a", BucketTs: historyStart - 3600, RequestCount: 1},
					{ModelName: "history-expired", Group: "a", BucketTs: historyStart - 3600, RequestCount: 1},
				} {
					require.NoError(t, model.UpsertPerfMetric(&row))
				}
				hotBuckets.Store(bucketKey{model: "history-hot-expired", group: "a", bucketTs: historyStart - 3600}, &hotBucket{counts: sampleCounters(Sample{Success: true})})
				hotBuckets.Store(bucketKey{model: "history-hot-boundary", group: "a", bucketTs: historyStart}, &hotBucket{counts: sampleCounters(Sample{Success: true})})

				history, err := QuerySummaryAll(24, groups, "history-boundary", "history-expired", "history-hot-expired", "history-hot-boundary")
				require.NoError(t, err)
				assert.Equal(t, []SuccessRatePoint{{Ts: historyStart, SuccessRate: 100}}, history.RecentSuccessSeries["history-boundary"])
				assert.Equal(t, []SuccessRatePoint{{Ts: historyStart, SuccessRate: 100}}, history.RecentSuccessSeries["history-hot-boundary"])
				assert.Empty(t, history.RecentSuccessSeries["history-expired"])
				assert.Empty(t, history.RecentSuccessSeries["history-hot-expired"])
			})
		})
	}
}

// storedTotals sums the perf_metrics rows of one model and group.
func storedTotals(t *testing.T, modelName, group string) counters {
	t.Helper()
	rows, err := model.GetPerfMetrics(modelName, group, 0, math.MaxInt64)
	require.NoError(t, err)
	total := counters{}
	for _, row := range rows {
		require.LessOrEqual(t, row.SuccessCount, row.RequestCount)
		total.requestCount += row.RequestCount
		total.successCount += row.SuccessCount
		total.totalLatencyMs += row.TotalLatencyMs
	}
	return total
}

// hotTotals sums this node's buckets of one model and group, and whether
// any of them is held in memory.
func hotTotals(modelName, group string) (counters, bool) {
	total, held := counters{}, false
	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		if k.model == modelName && k.group == group {
			held = true
			snap := value.(*hotBucket).snapshot()
			total.requestCount += snap.requestCount
			total.successCount += snap.successCount
			total.totalLatencyMs += snap.totalLatencyMs
		}
		return true
	})
	return total, held
}

// TestFlushWritesEveryHotBucket: a flush writes the current bucket too, adding
// to what is stored, and a reading after it counts the stored part and the
// part recorded since exactly once; a failed write keeps the counters for a
// later flush, which writes them once; an ended bucket with nothing left
// leaves memory, and a writer that still held it lands in a new bucket.
func TestFlushWritesEveryHotBucket(t *testing.T) {
	usePerfBucketTime(t, "5min")
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			groups := []string{"default"}
			// Every flush judges which buckets have ended by the time the test
			// began, so a period that ends while it runs cannot remove the
			// bucket it records in.
			now := time.Now()

			Record(Sample{Model: "active", Group: "default", LatencyMs: 100, Success: true})
			Record(Sample{Model: "active", Group: "default", LatencyMs: 100, Success: true})
			Record(Sample{Model: "active", Group: "default", LatencyMs: 100})
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 3, successCount: 2, totalLatencyMs: 300}, storedTotals(t, "active", "default"))
			remainder, held := hotTotals("active", "default")
			assert.True(t, held, "the current bucket stays in memory")
			assert.Equal(t, counters{}, remainder)

			Record(Sample{Model: "active", Group: "default", LatencyMs: 100})
			for range 2 {
				summary, err := QuerySummaryAll(1, groups, "active")
				require.NoError(t, err)
				require.Len(t, summary.Models, 1)
				assert.Equal(t, int64(4), summary.Models[0].RequestCount)
				assert.Equal(t, 50.0, summary.Models[0].SuccessRate)
				detail, err := Query(QueryParams{Model: "active", Hours: 2, AllowedGroups: groups})
				require.NoError(t, err)
				require.NotNil(t, detail.Summary)
				assert.Equal(t, 50.0, detail.Summary.SuccessRate)
				assert.Equal(t, int64(300), detail.BucketSeconds)
				flushHotBuckets(now)
			}
			assert.Equal(t, counters{requestCount: 4, successCount: 2, totalLatencyMs: 400}, storedTotals(t, "active", "default"))

			// A failed write puts the counters back; the next flush writes them once.
			Record(Sample{Model: "active", Group: "default", LatencyMs: 50, Success: true})
			require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics", "perf_metrics_away"))
			flushHotBuckets(now)
			require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics_away", "perf_metrics"))
			remainder, _ = hotTotals("active", "default")
			assert.Equal(t, counters{requestCount: 1, successCount: 1, totalLatencyMs: 50}, remainder)
			flushHotBuckets(now)
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 5, successCount: 3, totalLatencyMs: 450}, storedTotals(t, "active", "default"))

			// An ended bucket: written, then removed once a flush finds it empty.
			ended := bucketKey{model: "ended", group: "default", bucketTs: bucketStart(now.Unix()) - 600}
			addHotCounters(ended, counters{requestCount: 1, successCount: 1})
			value, ok := hotBuckets.Load(ended)
			require.True(t, ok)
			stale := value.(*hotBucket)
			flushHotBuckets(now)
			_, ok = hotBuckets.Load(ended)
			assert.True(t, ok, "kept until a flush finds it empty")
			flushHotBuckets(now)
			_, ok = hotBuckets.Load(ended)
			assert.False(t, ok, "an ended, empty bucket leaves memory")
			_, held = hotTotals("active", "default")
			assert.True(t, held, "the current bucket stays")
			// A writer that loaded the bucket before it left is refused and
			// lands in a new bucket.
			assert.False(t, stale.addCounters(counters{requestCount: 1}))
			addHotCounters(ended, counters{requestCount: 1})
			value, ok = hotBuckets.Load(ended)
			require.True(t, ok)
			assert.NotSame(t, stale, value.(*hotBucket))
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 2, successCount: 1}, storedTotals(t, "ended", "default"))
		})
	}
}

// TestHotBucketReadingsStayConsistentDuringFlushes records samples from
// several goroutines while flushes drain the buckets and readings add the
// stored rows to what memory holds. No reading shows more successes than
// requests, none counts more requests than were recorded, and in the end the
// database holds every sample exactly once.
func TestHotBucketReadingsStayConsistentDuringFlushes(t *testing.T) {
	usePerfBucketTime(t, "5min")
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			const writers, samplesPerWriter = 4, 5000
			var recorded atomic.Int64
			var writing sync.WaitGroup
			for w := range writers {
				writing.Go(func() {
					for i := range samplesPerWriter {
						recorded.Add(1)
						Record(Sample{Model: "busy", Group: "default", LatencyMs: 10, Success: (w+i)%2 == 0})
					}
				})
			}
			done := make(chan struct{})
			go func() {
				writing.Wait()
				close(done)
			}()
			readings := 0
			for finished := false; !finished; {
				select {
				case <-done:
					finished = true
				default:
				}
				flushHotBuckets(time.Now())
				stored := storedTotals(t, "busy", "default")
				hot, _ := hotTotals("busy", "default")
				require.LessOrEqual(t, hot.successCount, hot.requestCount)
				require.LessOrEqual(t, stored.successCount+hot.successCount, stored.requestCount+hot.requestCount)
				require.LessOrEqual(t, stored.requestCount+hot.requestCount, recorded.Load())
				readings++
			}
			flushHotBuckets(time.Now())
			t.Logf("readings during the writes: %d", readings)
			assert.Equal(t, counters{requestCount: writers * samplesPerWriter, successCount: writers * samplesPerWriter / 2, totalLatencyMs: 10 * writers * samplesPerWriter},
				storedTotals(t, "busy", "default"))
			remainder, _ := hotTotals("busy", "default")
			assert.Equal(t, counters{}, remainder)
		})
	}
}
