package perfmetrics

import (
	"strings"
	"sync"
)

type Store interface {
	Record(sample Sample)
	Query(params QueryParams) (QueryResult, error)
}

type Sample struct {
	Model        string
	Group        string
	LatencyMs    int64
	TtftMs       int64
	HasTtft      bool
	Success      bool
	OutputTokens int64
	GenerationMs int64
}

type QueryParams struct {
	Model string
	Group string
	Hours int
	// AllowedGroups restricts both the per-group results and the model summary;
	// nil allows every group.
	AllowedGroups []string
}

// Summary is the request-weighted aggregate over every bucket in the window.
type Summary struct {
	AvgLatencyMs int64   `json:"avg_latency_ms"`
	SuccessRate  float64 `json:"success_rate"`
	AvgTps       float64 `json:"avg_tps"`
}

type BucketPoint struct {
	Ts           int64   `json:"ts"`
	AvgTtftMs    int64   `json:"avg_ttft_ms"`
	AvgLatencyMs int64   `json:"avg_latency_ms"`
	SuccessRate  float64 `json:"success_rate"`
	AvgTps       float64 `json:"avg_tps"`
}

type GroupResult struct {
	Group        string        `json:"group"`
	AvgTtftMs    int64         `json:"avg_ttft_ms"`
	AvgLatencyMs int64         `json:"avg_latency_ms"`
	SuccessRate  float64       `json:"success_rate"`
	AvgTps       float64       `json:"avg_tps"`
	Series       []BucketPoint `json:"series"`
}

type QueryResult struct {
	ModelName    string        `json:"model_name"`
	SeriesSchema string        `json:"series_schema"`
	Summary      *Summary      `json:"summary"`
	Series       []BucketPoint `json:"series"`
	WindowStart  int64         `json:"window_start"`
	WindowEnd    int64         `json:"window_end"`
	// BucketSeconds is the configured bucket size (60, 300 or 3600), so
	// clients can label the points; the series keep their raw buckets.
	BucketSeconds int64 `json:"bucket_seconds"`
	// IdleStatusColor is the colour of the status bars' periods without
	// requests (perf_metrics_setting.GetIdleStatusColor).
	IdleStatusColor string        `json:"idle_status_color,omitempty"`
	Groups          []GroupResult `json:"groups"`
}

// SuccessRatePoint is one status point: the success rate of the requests in
// the point of SummaryAllResult.StatusPointSeconds starting at Ts.
type SuccessRatePoint struct {
	Ts          int64   `json:"ts"`
	SuccessRate float64 `json:"success_rate"`
}

type ModelSummary struct {
	ModelName           string             `json:"model_name"`
	AvgLatencyMs        int64              `json:"avg_latency_ms"`
	SuccessRate         float64            `json:"success_rate"`
	AvgTps              float64            `json:"avg_tps"`
	RecentSuccessSeries []SuccessRatePoint `json:"recent_success_series,omitempty"`
	RequestCount        int64              `json:"-"`
}

type SummaryAllResult struct {
	Summary *Summary `json:"summary"`
	// WindowStart and WindowEnd bound the numbers: on the pricing page the
	// status window, on the dashboard the hours asked for.
	WindowStart int64 `json:"window_start"`
	WindowEnd   int64 `json:"window_end"`
	// BucketSeconds is the configured bucket size (60, 300 or 3600).
	BucketSeconds int64 `json:"bucket_seconds"`
	// StatusWindowHours is the status window the series cover: the last that
	// many hours (perf_metrics_setting.status_window_hours).
	StatusWindowHours int `json:"status_window_hours"`
	// StatusPointSeconds is the length of a status point, a whole number of
	// buckets: every point starts at a multiple of it. StatusPointCount is
	// how many points the status window holds (at most 72); it starts at the
	// point StatusPointCount-1 points before the one WindowEnd falls in.
	StatusPointSeconds int64 `json:"status_point_seconds"`
	StatusPointCount   int   `json:"status_point_count"`
	// IdleStatusColor is the colour of the periods without requests on the
	// pricing page (perf_metrics_setting.GetIdleStatusColor).
	IdleStatusColor string `json:"idle_status_color,omitempty"`
	// ModelNamesIgnoreCase is set on the pricing page's summary when the
	// database takes names that differ only in case (or trailing spaces) for
	// one name. Models then lists the spellings that have rows of their own;
	// any other spelling has the numbers of the entry it equals that way.
	ModelNamesIgnoreCase bool           `json:"model_names_ignore_case,omitempty"`
	Models               []ModelSummary `json:"models"`
	// RecentSuccessSeries contains, for each requested model with traffic in
	// the status window, the points of StatusPointSeconds covering the window,
	// without empty points, also when the model has no traffic in the summary
	// window. Every models[] entry carries the same series for its model.
	RecentSuccessSeries map[string][]SuccessRatePoint `json:"recent_success_series,omitempty"`
}

// modelKey is the same for two names exactly when the summary counts them as
// one model.
func (r SummaryAllResult) modelKey(name string) string {
	if !r.ModelNamesIgnoreCase {
		return name
	}
	return strings.ToLower(strings.TrimRight(name, " "))
}

// withSeriesOf is the pricing page's summary for an older page, which names
// the models it shows and reads their series from RecentSuccessSeries. It
// leaves r, which requests share, as it is.
func (r SummaryAllResult) withSeriesOf(names []string) SummaryAllResult {
	series := make(map[string][]SuccessRatePoint, len(r.Models))
	for _, summary := range r.Models {
		series[r.modelKey(summary.ModelName)] = summary.RecentSuccessSeries
	}
	r.RecentSuccessSeries = make(map[string][]SuccessRatePoint, len(names))
	for _, name := range names {
		if points, ok := series[r.modelKey(name)]; ok {
			r.RecentSuccessSeries[name] = points
		}
	}
	return r
}

type bucketKey struct {
	model    string
	group    string
	bucketTs int64
}

type counters struct {
	requestCount   int64
	successCount   int64
	totalLatencyMs int64
	ttftSumMs      int64
	ttftCount      int64
	outputTokens   int64
	generationMs   int64
}

func (c *counters) add(value counters) {
	c.requestCount += value.requestCount
	c.successCount += value.successCount
	c.totalLatencyMs += value.totalLatencyMs
	c.ttftSumMs += value.ttftSumMs
	c.ttftCount += value.ttftCount
	c.outputTokens += value.outputTokens
	c.generationMs += value.generationMs
}

// hotBucket holds one (model, group, bucket) of this node's samples until a
// flush writes them. One mutex guards all its counters, so every reading and
// every drained batch is a consistent cut: success never exceeds requests in
// a snapshot, a database row or the sum of the two, and a drained batch never
// has other counters without requests. deleted is set, under the same lock,
// when the flush removes the bucket from hotBuckets; a bucket so marked takes
// no more samples, and the writer retries on the bucket now in the map.
type hotBucket struct {
	mu      sync.Mutex
	counts  counters
	deleted bool
}

// sampleCounters is what one sample adds to a bucket.
func sampleCounters(sample Sample) counters {
	c := counters{requestCount: 1}
	if sample.Success {
		c.successCount = 1
	}
	if sample.LatencyMs > 0 {
		c.totalLatencyMs = sample.LatencyMs
	}
	if sample.HasTtft && sample.TtftMs >= 0 {
		c.ttftSumMs = sample.TtftMs
		c.ttftCount = 1
	}
	if sample.OutputTokens > 0 && sample.GenerationMs > 0 {
		c.outputTokens = sample.OutputTokens
		c.generationMs = sample.GenerationMs
	}
	return c
}

// addCounters adds c; false means the bucket left hotBuckets and took nothing.
func (b *hotBucket) addCounters(c counters) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deleted {
		return false
	}
	b.counts.add(c)
	return true
}

func (b *hotBucket) snapshot() counters {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.counts
}

// drain takes the counters out of the bucket stored under key. When it held
// no requests and its period has ended, the bucket also leaves hotBuckets,
// under its lock, so no sample can reach it afterwards.
func (b *hotBucket) drain(key bucketKey, ended bool) counters {
	b.mu.Lock()
	defer b.mu.Unlock()
	drained := b.counts
	b.counts = counters{}
	if drained.requestCount == 0 && ended {
		b.deleted = true
		hotBuckets.CompareAndDelete(key, b)
	}
	return drained
}
