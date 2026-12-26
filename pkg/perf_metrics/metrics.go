package perfmetrics

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/go-redis/redis/v8"
)

var hotBuckets sync.Map

// seriesSchema is a stable client cache/schema marker. Do not change it when
// hiding fields or making response-only privacy hardening changes.
const seriesSchema = "dbcd0a3c01b55203"

// MaxRecentModels bounds the historical lookups made by one summary request.
const MaxRecentModels = 50

// statusPointLimit is the most points a status series holds: six hours of
// five-minute points, the most bars the pricing page draws. Longer windows
// and shorter buckets merge buckets into longer points (statusPointGrid).
const statusPointLimit = 72

func Init() {
	go flushLoop()
}

// RecordRelayResult samples one finished relay exactly once, at the request
// boundary, regardless of how many channel attempts it took.
func RecordRelayResult(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	if info == nil {
		return
	}
	outcome := ClassifyRelayOutcome(ctx, info, apiErr)
	if outcome == OutcomeIgnored {
		return
	}
	now := time.Now()
	hasTtft := info.IsStream && info.HasSendResponse()
	ttftMs := int64(0)
	if hasTtft {
		ttftMs = info.FirstResponseTime.Sub(info.StartTime).Milliseconds()
	}
	latencyMs := now.Sub(info.StartTime).Milliseconds()
	generationMs := latencyMs
	if hasTtft && !info.PerformanceWholeOutput {
		generationMs = now.Sub(info.FirstResponseTime).Milliseconds()
	}
	if generationMs <= 0 {
		generationMs = latencyMs
	}
	Record(Sample{
		Model:        info.OriginModelName,
		Group:        info.UsingGroup,
		LatencyMs:    latencyMs,
		TtftMs:       ttftMs,
		HasTtft:      hasTtft,
		Success:      outcome == OutcomeSuccess,
		OutputTokens: info.PerformanceOutputTokens,
		GenerationMs: generationMs,
	})
}

// RecordTaskResult samples one async task exactly once, at its terminal
// transition, after the polling status CAS is won. Latency is the end-to-end
// task duration (second resolution, unlike the ms-resolution relay samples);
// throughput is only present when the provider reports tokens.
func RecordTaskResult(task *model.Task, result *relaycommon.TaskInfo) {
	if task == nil {
		return
	}
	modelName := task.Properties.OriginModelName
	if bc := task.PrivateData.BillingContext; bc != nil && bc.OriginModelName != "" {
		modelName = bc.OriginModelName
	}
	endTs := task.FinishTime
	if endTs <= 0 {
		endTs = time.Now().Unix()
	}
	sample := Sample{
		Model:   modelName,
		Group:   task.Group,
		Success: task.Status == model.TaskStatusSuccess,
	}
	if task.SubmitTime > 0 && endTs > task.SubmitTime {
		sample.LatencyMs = (endTs - task.SubmitTime) * 1000
	}
	if sample.Success && result != nil {
		tokens := int64(cmp.Or(result.TotalTokens, result.CompletionTokens))
		genStart := cmp.Or(task.StartTime, task.SubmitTime)
		if tokens > 0 && genStart > 0 && endTs > genStart {
			sample.OutputTokens = tokens
			sample.GenerationMs = (endTs - genStart) * 1000
		}
	}
	Record(sample)
}

// Immediate failures are submit failures, which are not health samples.
func RecordImmediateTaskResult(info *relaycommon.RelayInfo, result *relaycommon.TaskInfo) {
	if result == nil || result.Status != model.TaskStatusSuccess {
		return
	}
	sample := Sample{
		Model:     info.OriginModelName,
		Group:     info.UsingGroup,
		LatencyMs: time.Since(info.StartTime).Milliseconds(),
		Success:   true,
	}
	if tokens := int64(cmp.Or(result.TotalTokens, result.CompletionTokens)); tokens > 0 {
		sample.OutputTokens = tokens
		sample.GenerationMs = sample.LatencyMs
	}
	Record(sample)
}

func Record(sample Sample) {
	setting := perf_metrics_setting.GetSetting()
	if !setting.Enabled || sample.Model == "" {
		return
	}
	if sample.Group == "" {
		sample.Group = "default"
	}
	if sample.LatencyMs < 0 {
		sample.LatencyMs = 0
	}

	key := bucketKey{
		model:    sample.Model,
		group:    sample.Group,
		bucketTs: bucketStart(time.Now().Unix()),
	}
	addHotCounters(key, sampleCounters(sample))
	// The Redis switch and client are read here, before Record returns, and
	// not in the background task. They are set once at startup, but tests
	// switch them between requests, and a late task would read them while
	// the next test changes them. Without Redis there is nothing to send, so
	// no task is started.
	if !common.RedisEnabled || common.RDB == nil {
		return
	}
	rdb := common.RDB
	gopool.Go(func() {
		recordRedis(rdb, key, sample)
	})
}

// addHotCounters adds c to the bucket of key in hotBuckets, creating it when
// there is none. The flush removes an ended, empty bucket under the bucket's
// lock, so an addition that reached it after that is refused and made again
// on the bucket now in the map: no sample lands in a bucket that left it.
func addHotCounters(key bucketKey, c counters) {
	for {
		value, ok := hotBuckets.Load(key)
		if !ok {
			value, _ = hotBuckets.LoadOrStore(key, &hotBucket{})
		}
		if value.(*hotBucket).addCounters(c) {
			return
		}
	}
}

// queryWindow covers the current partial hour plus the preceding complete
// hours, so every reader shares the same hourly buckets.
func queryWindow(now time.Time, hours int) (int64, int64) {
	if hours <= 0 {
		hours = 24
	}
	hours = min(hours, 24*30)
	endTs := now.Unix()
	return endTs - endTs%3600 - int64(hours-1)*3600, endTs
}

func Query(params QueryParams) (QueryResult, error) {
	startTs, endTs := queryWindow(time.Now(), params.Hours)
	allowedGroups := allowedGroupSet(params.AllowedGroups)

	merged := map[bucketKey]counters{}
	rows, err := model.GetPerfMetrics(params.Model, params.Group, startTs, endTs)
	if err != nil {
		return QueryResult{}, err
	}
	for _, row := range rows {
		if allowedGroups != nil {
			if _, ok := allowedGroups[row.Group]; !ok {
				continue
			}
		}
		mergeCounters(merged, bucketKey{
			model:    row.ModelName,
			group:    row.Group,
			bucketTs: row.BucketTs,
		}, counters{
			requestCount:   row.RequestCount,
			successCount:   row.SuccessCount,
			totalLatencyMs: row.TotalLatencyMs,
			ttftSumMs:      row.TtftSumMs,
			ttftCount:      row.TtftCount,
			outputTokens:   row.OutputTokens,
			generationMs:   row.GenerationMs,
		})
	}

	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		if k.model != params.Model || k.bucketTs < startTs || k.bucketTs > endTs {
			return true
		}
		if params.Group != "" && k.group != params.Group {
			return true
		}
		if allowedGroups != nil {
			if _, ok := allowedGroups[k.group]; !ok {
				return true
			}
		}
		mergeCounters(merged, k, value.(*hotBucket).snapshot())
		return true
	})

	result := buildQueryResult(params.Model, merged)
	result.WindowStart, result.WindowEnd = startTs, endTs
	result.BucketSeconds = perf_metrics_setting.GetBucketSeconds()
	result.IdleStatusColor = perf_metrics_setting.GetIdleStatusColor()
	return result, nil
}

// QuerySummaryAll is the summary of named models: every model over the last
// hours, with status points (statusPointGrid) within the configured status
// window. The models in recentModels are summarized over that window.
func QuerySummaryAll(hours int, groups []string, recentModels ...string) (SummaryAllResult, error) {
	return querySummaryAll(time.Now(), hours, groups, recentModels, perf_metrics_setting.GetBucketSeconds(), perf_metrics_setting.GetStatusWindowHours())
}

// querySummaryTotals is QuerySummaryAll at now without any status points: the
// database returns one row per model instead of one per model and bucket.
func querySummaryTotals(now time.Time, hours int, groups []string, bucketSeconds int64) (SummaryAllResult, error) {
	startTs, endTs := queryWindow(now, hours)
	rows, err := model.GetPerfMetricsSummaryAll(startTs, endTs, groups)
	if err != nil {
		return SummaryAllResult{}, err
	}
	totals := make(map[string]counters, len(rows))
	for _, row := range rows {
		mergeModelTotals(totals, row.ModelName, counters{
			requestCount:   row.RequestCount,
			successCount:   row.SuccessCount,
			totalLatencyMs: row.TotalLatencyMs,
			outputTokens:   row.OutputTokens,
			generationMs:   row.GenerationMs,
		})
	}
	rangeHotBuckets(startTs, endTs, groups, func(key bucketKey, value counters) {
		mergeModelTotals(totals, key.model, value)
	})
	all := counters{}
	models := make([]ModelSummary, 0, len(totals))
	for name, total := range totals {
		if total.requestCount == 0 {
			continue
		}
		all.add(total)
		models = append(models, modelSummary(name, total, nil))
	}
	sortModelSummaries(models)
	return SummaryAllResult{
		Summary: summarize(all), WindowStart: startTs, WindowEnd: endTs, BucketSeconds: bucketSeconds, Models: models,
	}, nil
}

// statusPointGrid is the length of one status point and the number of
// points the status window of windowHours holds: a point is the smallest
// whole number of buckets of bucketSeconds that fits the window into at most
// statusPointLimit points. Points start at multiples of their length, so the
// window is that many whole points ending with the current partial one; for
// lengths that do not divide the window it is at most one point longer.
func statusPointGrid(bucketSeconds int64, windowHours int) (pointSeconds int64, points int) {
	if bucketSeconds <= 0 {
		bucketSeconds = 3600
	}
	window := int64(max(windowHours, 1)) * 3600
	buckets := max(1, (window+statusPointLimit*bucketSeconds-1)/(statusPointLimit*bucketSeconds))
	pointSeconds = buckets * bucketSeconds
	return pointSeconds, int((window + pointSeconds - 1) / pointSeconds)
}

// statusWindowStart is where the status window of windowHours begins at now:
// the start of the oldest of its statusPointGrid points, the newest being the
// one now falls in.
func statusWindowStart(now time.Time, windowHours int, bucketSeconds int64) int64 {
	pointSeconds, points := statusPointGrid(bucketSeconds, windowHours)
	nowTs := now.Unix()
	return nowTs - nowTs%pointSeconds - int64(points-1)*pointSeconds
}

// queryStatusSummary is the pricing page's summary at now: every model over
// the status window of windowHours, numbers and series from the same status
// points (statusPointGrid), which the database merges, so it returns at most
// statusPointLimit rows a model. bucketSeconds and windowHours are read once
// by the caller, so the SQL, the merge and the response use one size and one
// window.
//
// Where the database takes names that differ only in case for one name
// (ModelNamesIgnoreCase), it keeps their samples in one row a bucket, under
// the spelling that was written first. Such spellings are one model here:
// each one read gets the numbers and the series of all of them.
func queryStatusSummary(now time.Time, groups []string, bucketSeconds int64, windowHours int) (SummaryAllResult, error) {
	pointSeconds, pointCount := statusPointGrid(bucketSeconds, windowHours)
	startTs, endTs := statusWindowStart(now, windowHours, bucketSeconds), now.Unix()
	rows, err := model.GetPerfMetricStatusPoints(startTs, endTs, groups, pointSeconds)
	if err != nil {
		return SummaryAllResult{}, err
	}
	result := SummaryAllResult{
		WindowStart: startTs, WindowEnd: endTs, BucketSeconds: bucketSeconds,
		StatusWindowHours: windowHours, StatusPointSeconds: pointSeconds, StatusPointCount: pointCount,
		ModelNamesIgnoreCase: len(rows) > 0 && rows[0].NamesIgnoreCase,
	}

	// The samples by model, and the model each spelling belongs to.
	buckets := map[string]map[int64]counters{}
	modelKeys := map[string]string{}
	for _, row := range rows {
		modelKeys[row.ModelName] = result.modelKey(row.ModelName)
		mergeModelBucket(buckets, modelKeys[row.ModelName], row.BucketTs, counters{
			requestCount:   row.RequestCount,
			successCount:   row.SuccessCount,
			totalLatencyMs: row.TotalLatencyMs,
			outputTokens:   row.OutputTokens,
			generationMs:   row.GenerationMs,
		})
	}
	rangeHotBuckets(startTs, endTs, groups, func(key bucketKey, value counters) {
		modelKeys[key.model] = result.modelKey(key.model)
		mergeModelBucket(buckets, modelKeys[key.model], key.bucketTs, value)
	})

	all := counters{}
	totals := make(map[string]counters, len(buckets))
	for key, values := range buckets {
		for _, value := range values {
			mergeModelTotals(totals, key, value)
		}
		all.add(totals[key])
	}
	result.Summary = summarize(all)
	result.Models = make([]ModelSummary, 0, len(modelKeys))
	for name, key := range modelKeys {
		result.Models = append(result.Models, modelSummary(name, totals[key], statusSeries(buckets[key], pointSeconds)))
	}
	sortModelSummaries(result.Models)
	return result, nil
}

// querySummaryAll is QuerySummaryAll at now, with buckets of bucketSeconds
// merged into the status points of windowHours (statusPointGrid), both read
// once by the caller so the SQL, the merge and the response use one size and
// one window. The status series and the numbers of the requested models cover
// that window; hours bounds the totals of the models not requested.
func querySummaryAll(now time.Time, hours int, groups []string, recentModels []string, bucketSeconds int64, windowHours int) (SummaryAllResult, error) {
	if len(recentModels) > MaxRecentModels {
		return SummaryAllResult{}, common.NewMessage("Invalid parameters")
	}
	startTs, endTs := queryWindow(now, hours)
	pointSeconds, pointCount := statusPointGrid(bucketSeconds, windowHours)
	statusStartTs := statusWindowStart(now, windowHours, bucketSeconds)
	queryStartTs := startTs

	recentBuckets := make(map[string]map[int64]counters, len(recentModels))
	names := make([]string, 0, len(recentModels))
	for _, name := range recentModels {
		if name == "" {
			continue
		}
		if _, exists := recentBuckets[name]; exists {
			continue
		}
		recentBuckets[name] = map[int64]counters{}
		names = append(names, name)
	}
	statusRows, err := model.GetRecentPerfMetricStatusBuckets(names, statusStartTs, endTs, groups, pointSeconds, statusPointLimit)
	if err != nil {
		return SummaryAllResult{}, err
	}
	earliestBuckets := make(map[int]int64, len(names))
	for _, bucket := range statusRows {
		if bucket.ModelIndex < 0 || bucket.ModelIndex >= len(names) {
			return SummaryAllResult{}, fmt.Errorf("perf metrics: unexpected model index %d", bucket.ModelIndex)
		}
		queryStartTs = min(queryStartTs, bucket.BucketTs)
		if earliest, ok := earliestBuckets[bucket.ModelIndex]; !ok || bucket.BucketTs < earliest {
			earliestBuckets[bucket.ModelIndex] = bucket.BucketTs
		}
		mergeModelBucket(recentBuckets, names[bucket.ModelIndex], bucket.BucketTs, counters{
			requestCount: bucket.RequestCount,
			successCount: bucket.SuccessCount,
		})
	}

	// Before startTs only a requested model's own buckets are kept, from the
	// first point of its status series on, so only those are read. The window
	// holds at most statusPointLimit points, so every nonempty point of it was
	// read and none of them is before the earliest point read for the model.
	var earlier []model.PerfMetricSince
	for i, name := range names {
		if earliest, ok := earliestBuckets[i]; ok && earliest < startTs {
			earlier = append(earlier, model.PerfMetricSince{ModelName: name, StartTs: earliest})
		}
	}
	rows, err := model.GetPerfMetricsSummaryBuckets(startTs, endTs, groups, earlier)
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

	rangeHotBuckets(min(statusStartTs, queryStartTs), endTs, groups, func(key bucketKey, value counters) {
		if _, requested := recentBuckets[key.model]; requested && key.bucketTs >= statusStartTs {
			mergeModelBucket(recentBuckets, key.model, key.bucketTs, value)
		}
		if key.bucketTs >= queryStartTs {
			mergeModelBucket(modelBuckets, key.model, key.bucketTs, value)
		}
	})

	recentSeries := make(map[string][]SuccessRatePoint, len(recentBuckets))
	for name, buckets := range recentBuckets {
		if points := statusSeries(buckets, pointSeconds); len(points) > 0 {
			recentSeries[name] = points
		}
	}

	// Requested models are summarized over the span of their status points,
	// or over the status window when it has none (nothing then: no older
	// bucket counts). The points cover every nonempty bucket of the window, so
	// that span holds all of its samples.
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
		all.add(total)
		// Every model's status points stay within the status window. A point
		// starts at or after statusStartTs, a multiple of pointSeconds, only
		// when its buckets do, and the window holds at most the
		// statusPointLimit newest points.
		series := statusSeries(modelBuckets[name], pointSeconds)
		for len(series) > 0 && series[0].Ts < statusStartTs {
			series = series[1:]
		}
		if len(series) == 0 {
			series = nil
		}
		models = append(models, modelSummary(name, total, series))
	}
	sortModelSummaries(models)

	return SummaryAllResult{
		Summary: summarize(all), WindowStart: startTs, WindowEnd: endTs, BucketSeconds: bucketSeconds,
		StatusWindowHours: windowHours, StatusPointSeconds: pointSeconds, StatusPointCount: pointCount,
		Models: models, RecentSuccessSeries: recentSeries,
	}, nil
}

// modelSummary is the models[] entry of name with the numbers of total, which
// holds at least one request.
func modelSummary(name string, total counters, series []SuccessRatePoint) ModelSummary {
	summary := summarize(total)
	return ModelSummary{
		ModelName:           name,
		AvgLatencyMs:        summary.AvgLatencyMs,
		SuccessRate:         summary.SuccessRate,
		AvgTps:              summary.AvgTps,
		RecentSuccessSeries: series,
		RequestCount:        total.requestCount,
	}
}

// sortModelSummaries puts the busiest models first. Ties are ordered by name
// so repeated requests list models alike.
func sortModelSummaries(models []ModelSummary) {
	slices.SortFunc(models, func(a, b ModelSummary) int {
		return cmp.Or(cmp.Compare(b.RequestCount, a.RequestCount), cmp.Compare(a.ModelName, b.ModelName))
	})
}

// rangeHotBuckets calls fn for every bucket not yet flushed that holds
// requests of the allowed groups (nil allows every group) and starts within
// [startTs, endTs].
func rangeHotBuckets(startTs int64, endTs int64, groups []string, fn func(key bucketKey, value counters)) {
	allowedGroups := allowedGroupSet(groups)
	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		if k.bucketTs < startTs || k.bucketTs > endTs {
			return true
		}
		if allowedGroups != nil {
			if _, ok := allowedGroups[k.group]; !ok {
				return true
			}
		}
		if snap := value.(*hotBucket).snapshot(); snap.requestCount > 0 {
			fn(k, snap)
		}
		return true
	})
}

func mergeModelTotals(totals map[string]counters, modelName string, value counters) {
	if value.requestCount == 0 {
		return
	}
	current := totals[modelName]
	current.requestCount += value.requestCount
	current.successCount += value.successCount
	current.totalLatencyMs += value.totalLatencyMs
	current.ttftSumMs += value.ttftSumMs
	current.ttftCount += value.ttftCount
	current.outputTokens += value.outputTokens
	current.generationMs += value.generationMs
	totals[modelName] = current
}

func mergeModelBucket(modelBuckets map[string]map[int64]counters, modelName string, bucketTs int64, value counters) {
	if value.requestCount == 0 {
		return
	}
	if _, ok := modelBuckets[modelName]; !ok {
		modelBuckets[modelName] = map[int64]counters{}
	}
	current := modelBuckets[modelName][bucketTs]
	current.requestCount += value.requestCount
	current.successCount += value.successCount
	current.totalLatencyMs += value.totalLatencyMs
	current.ttftSumMs += value.ttftSumMs
	current.ttftCount += value.ttftCount
	current.outputTokens += value.outputTokens
	current.generationMs += value.generationMs
	modelBuckets[modelName][bucketTs] = current
}

// statusSeries merges buckets into status points of pointSeconds, each
// bucket into the point its start falls in (a row stored with a coarser size
// before a switch too), with the success rate of the point's requests. It
// drops the empty points and returns the newest statusPointLimit in time
// order.
func statusSeries(buckets map[int64]counters, pointSeconds int64) []SuccessRatePoint {
	if pointSeconds <= 0 {
		pointSeconds = 3600
	}
	merged := map[int64]counters{}
	for ts, value := range buckets {
		pointTs := ts - ts%pointSeconds
		point := merged[pointTs]
		point.requestCount += value.requestCount
		point.successCount += value.successCount
		merged[pointTs] = point
	}
	timestamps := make([]int64, 0, len(merged))
	for pointTs, value := range merged {
		if value.requestCount > 0 {
			timestamps = append(timestamps, pointTs)
		}
	}
	if len(timestamps) == 0 {
		return nil
	}
	slices.Sort(timestamps)
	timestamps = timestamps[max(0, len(timestamps)-statusPointLimit):]
	points := make([]SuccessRatePoint, 0, len(timestamps))
	for _, pointTs := range timestamps {
		points = append(points, SuccessRatePoint{
			Ts:          pointTs,
			SuccessRate: math.Round(successRate(merged[pointTs])*100) / 100,
		})
	}
	return points
}

func allowedGroupSet(groups []string) map[string]struct{} {
	if groups == nil {
		return nil
	}
	allowed := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		allowed[group] = struct{}{}
	}
	return allowed
}

func bucketStart(ts int64) int64 {
	bucketSeconds := perf_metrics_setting.GetBucketSeconds()
	if bucketSeconds <= 0 {
		bucketSeconds = 3600
	}
	return ts - (ts % bucketSeconds)
}

func mergeCounters(merged map[bucketKey]counters, key bucketKey, value counters) {
	if value.requestCount == 0 {
		return
	}
	current := merged[key]
	current.requestCount += value.requestCount
	current.successCount += value.successCount
	current.totalLatencyMs += value.totalLatencyMs
	current.ttftSumMs += value.ttftSumMs
	current.ttftCount += value.ttftCount
	current.outputTokens += value.outputTokens
	current.generationMs += value.generationMs
	merged[key] = current
}

func buildQueryResult(modelName string, merged map[bucketKey]counters) QueryResult {
	groupBuckets := map[string]map[int64]counters{}
	modelBuckets := map[string]map[int64]counters{}
	for key, value := range merged {
		if value.requestCount == 0 {
			continue
		}
		if _, ok := groupBuckets[key.group]; !ok {
			groupBuckets[key.group] = map[int64]counters{}
		}
		groupBuckets[key.group][key.bucketTs] = value
		mergeModelBucket(modelBuckets, modelName, key.bucketTs, value)
	}

	groups := make([]string, 0, len(groupBuckets))
	for group := range groupBuckets {
		groups = append(groups, group)
	}
	sort.Strings(groups)

	all := counters{}
	results := make([]GroupResult, 0, len(groups))
	for _, group := range groups {
		buckets := groupBuckets[group]
		timestamps := make([]int64, 0, len(buckets))
		for ts := range buckets {
			timestamps = append(timestamps, ts)
		}
		sort.Slice(timestamps, func(i, j int) bool {
			return timestamps[i] < timestamps[j]
		})

		total := counters{}
		series := make([]BucketPoint, 0, len(timestamps))
		for _, ts := range timestamps {
			value := buckets[ts]
			total.requestCount += value.requestCount
			total.successCount += value.successCount
			total.totalLatencyMs += value.totalLatencyMs
			total.ttftSumMs += value.ttftSumMs
			total.ttftCount += value.ttftCount
			total.outputTokens += value.outputTokens
			total.generationMs += value.generationMs
			series = append(series, bucketPoint(ts, value))
		}
		all.requestCount += total.requestCount
		all.successCount += total.successCount
		all.totalLatencyMs += total.totalLatencyMs
		all.outputTokens += total.outputTokens
		all.generationMs += total.generationMs

		results = append(results, GroupResult{
			Group:        group,
			AvgTtftMs:    avg(total.ttftSumMs, total.ttftCount),
			AvgLatencyMs: avg(total.totalLatencyMs, total.requestCount),
			SuccessRate:  successRate(total),
			AvgTps:       avgTps(total),
			Series:       series,
		})
	}

	modelSeries := make([]BucketPoint, 0, len(modelBuckets[modelName]))
	for ts, value := range modelBuckets[modelName] {
		modelSeries = append(modelSeries, bucketPoint(ts, value))
	}
	sort.Slice(modelSeries, func(i, j int) bool {
		return modelSeries[i].Ts < modelSeries[j].Ts
	})

	return QueryResult{
		ModelName:    modelName,
		SeriesSchema: seriesSchema,
		Summary:      summarize(all),
		Series:       modelSeries,
		Groups:       results,
	}
}

// summarize returns nil when nothing was sampled, so clients can show
// "no data" instead of a fabricated 0% success rate.
func summarize(total counters) *Summary {
	if total.requestCount <= 0 {
		return nil
	}
	return &Summary{
		AvgLatencyMs: avg(total.totalLatencyMs, total.requestCount),
		SuccessRate:  math.Round(successRate(total)*100) / 100,
		AvgTps:       math.Round(avgTps(total)*100) / 100,
	}
}

func bucketPoint(ts int64, value counters) BucketPoint {
	return BucketPoint{
		Ts:           ts,
		AvgTtftMs:    avg(value.ttftSumMs, value.ttftCount),
		AvgLatencyMs: avg(value.totalLatencyMs, value.requestCount),
		SuccessRate:  successRate(value),
		AvgTps:       avgTps(value),
	}
}

func avg(sum int64, count int64) int64 {
	if count <= 0 {
		return 0
	}
	return sum / count
}

func successRate(value counters) float64 {
	if value.requestCount <= 0 {
		return 0
	}
	return float64(value.successCount) / float64(value.requestCount) * 100
}

func avgTps(value counters) float64 {
	if value.outputTokens <= 0 || value.generationMs <= 0 {
		return 0
	}
	return float64(value.outputTokens) / (float64(value.generationMs) / 1000)
}

func recordRedis(rdb *redis.Client, key bucketKey, sample Sample) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	redisKey := redisBucketKey(key)
	pipe := rdb.TxPipeline()
	pipe.HIncrBy(ctx, redisKey, "req", 1)
	if sample.Success {
		pipe.HIncrBy(ctx, redisKey, "ok", 1)
	}
	if sample.LatencyMs > 0 {
		pipe.HIncrBy(ctx, redisKey, "lat", sample.LatencyMs)
	}
	if sample.HasTtft && sample.TtftMs >= 0 {
		pipe.HIncrBy(ctx, redisKey, "ttft", sample.TtftMs)
		pipe.HIncrBy(ctx, redisKey, "ttft_n", 1)
	}
	if sample.OutputTokens > 0 && sample.GenerationMs > 0 {
		pipe.HIncrBy(ctx, redisKey, "out", sample.OutputTokens)
		pipe.HIncrBy(ctx, redisKey, "gen_ms", sample.GenerationMs)
	}
	pipe.Expire(ctx, redisKey, time.Hour)
	_, _ = pipe.Exec(ctx)
}

func mergeRedisActiveBuckets(merged map[bucketKey]counters, params QueryParams, startTs int64, endTs int64) {
	if !common.RedisEnabled || common.RDB == nil || params.Model == "" || params.Group == "" {
		return
	}
	active := bucketStart(time.Now().Unix())
	if active < startTs || active > endTs {
		return
	}
	key := bucketKey{model: params.Model, group: params.Group, bucketTs: active}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	values, err := common.RDB.HGetAll(ctx, redisBucketKey(key)).Result()
	if err != nil || len(values) == 0 {
		return
	}
	mergeCounters(merged, key, redisCounters(values))
}

func redisBucketKey(key bucketKey) string {
	return fmt.Sprintf("perf:%s:%s:%d", key.model, key.group, key.bucketTs)
}
