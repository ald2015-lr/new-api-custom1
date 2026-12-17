package perfmetrics

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// sqlRecorder keeps the statements gorm runs on model.DB with their
// arguments filled in. It takes them from ParamsFilter, which gorm calls with
// the whole statement: the summary's statements reach Trace cut short.
type sqlRecorder struct {
	logger.Interface
	mu  sync.Mutex
	sql []string
}

func (r *sqlRecorder) LogMode(logger.LogLevel) logger.Interface { return r }

func (r *sqlRecorder) ParamsFilter(_ context.Context, sql string, params ...any) (string, []any) {
	r.mu.Lock()
	r.sql = append(r.sql, model.DB.Dialector.Explain(sql, params...))
	r.mu.Unlock()
	return sql, params
}

func (r *sqlRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	fc()
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p))]
}

// TestQuerySummaryAllBenchmark times the pricing-page and dashboard summaries
// against the reference on a table of about 200k rows. It only runs with
// PERF_SUMMARY_BENCH=1, on SQLite and on the databases named by
// TEST_PERF_MYSQL_DSN / TEST_PERF_POSTGRES_DSN.
func TestQuerySummaryAllBenchmark(t *testing.T) {
	if os.Getenv("PERF_SUMMARY_BENCH") != "1" {
		t.Skip("set PERF_SUMMARY_BENCH=1 to run the summary benchmark")
	}
	const (
		modelCount = 200
		days       = 30
		runs       = 40
	)
	groupNames := []string{"default", "vip", "svip"}
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Now()
			currentHour := now.Unix() - now.Unix()%3600
			rng := rand.New(rand.NewSource(42))
			names := make([]string, 0, modelCount)
			rows := make([]model.PerfMetric, 0, 250_000)
			for i := range modelCount {
				name := fmt.Sprintf("model-%03d", i)
				if i%7 == 0 {
					name = "[按次]" + name
				}
				names = append(names, name)
				share := 0.2 + 0.6*rng.Float64()
				for hour := range int64(days * 24) {
					for _, group := range groupNames {
						if rng.Float64() >= share {
							continue
						}
						requests := 1 + rng.Int63n(60)
						rows = append(rows, model.PerfMetric{
							ModelName: name, Group: group, BucketTs: currentHour - (hour+1)*3600,
							RequestCount: requests, SuccessCount: requests - rng.Int63n(requests/10+1),
							TotalLatencyMs: requests * (300 + rng.Int63n(9000)),
							OutputTokens:   requests * rng.Int63n(800), GenerationMs: requests * (200 + rng.Int63n(20000)),
						})
					}
				}
				// The current hour is still in memory.
				for _, group := range groupNames {
					if rng.Float64() < share {
						bucket := &atomicBucket{}
						bucket.addCounters(counters{requestCount: 3, successCount: 3, totalLatencyMs: 4000})
						hotBuckets.Store(bucketKey{model: name, group: group, bucketTs: currentHour}, bucket)
					}
				}
			}
			seedStart := time.Now()
			require.NoError(t, model.DB.CreateInBatches(rows, 1000).Error)
			if dialect.name == "postgres" {
				require.NoError(t, model.DB.Exec("ANALYZE perf_metrics").Error)
			} else if dialect.name == "mysql" {
				require.NoError(t, model.DB.Exec("ANALYZE TABLE perf_metrics").Error)
			} else {
				require.NoError(t, model.DB.Exec("ANALYZE").Error)
			}
			t.Logf("seeded %d rows for %d models in %s", len(rows), modelCount, time.Since(seedStart).Round(time.Millisecond))

			// The pricing page asks in batches of 50, as model-card-grid.tsx does.
			var batches [][]string
			for start := 0; start < len(names); start += MaxRecentModels {
				batches = append(batches, names[start:min(start+MaxRecentModels, len(names))])
			}
			type call struct {
				name   string
				groups []string
				recent func(run int) []string
			}
			calls := []call{
				{"pricing (hours=24, 50 models, 3 groups)", []string{"default", "vip", "auto"}, func(run int) []string { return batches[run%len(batches)] }},
				{"pricing (hours=24, 50 models, 2 groups)", []string{"default", "auto"}, func(run int) []string { return batches[run%len(batches)] }},
				{"dashboard (hours=24, no models)", []string{"default", "vip", "svip", "auto"}, func(int) []string { return nil }},
			}
			type impl struct {
				name string
				run  func(now time.Time, groups []string, recent []string) (SummaryAllResult, error)
			}
			impls := []impl{
				{"old", func(now time.Time, groups []string, recent []string) (SummaryAllResult, error) {
					return querySummaryAllReference(now, 24, groups, recent...)
				}},
				{"new", func(now time.Time, groups []string, recent []string) (SummaryAllResult, error) {
					return querySummaryAll(now, 24, groups, recent)
				}},
			}

			var report strings.Builder
			fmt.Fprintf(&report, "\n%-42s %-4s %9s %9s %9s %6s %7s %13s %13s\n", "call", "impl", "p50", "p95", "mean", "stmts", "rows", "p50+20ms RTT", "p50+40ms RTT")
			for _, c := range calls {
				durations := map[string][]time.Duration{}
				statements := map[string]int64{}
				rowCounts := map[string]int64{}
				for run := -3; run < runs; run++ {
					recent := c.recent(max(run, 0))
					queryNow := time.Now()
					results := map[string]SummaryAllResult{}
					// Alternate the order so neither side always runs on a warm cache.
					order := impls
					if run%2 != 0 {
						order = []impl{impls[1], impls[0]}
					}
					for _, im := range order {
						var result SummaryAllResult
						var err error
						started := time.Now()
						stmts, rowsRead := countStatements(func() {
							result, err = im.run(queryNow, c.groups, recent)
						})
						elapsed := time.Since(started)
						require.NoError(t, err)
						results[im.name] = result
						if run >= 0 {
							durations[im.name] = append(durations[im.name], elapsed)
							statements[im.name] = stmts
							rowCounts[im.name] = rowsRead
						}
					}
					want := results["old"]
					sortModelTies(want.Models)
					require.Equal(t, want, results["new"])
				}
				for _, im := range impls {
					d := durations[im.name]
					sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
					var total time.Duration
					for _, v := range d {
						total += v
					}
					p50 := percentile(d, 0.5)
					stmts := statements[im.name]
					fmt.Fprintf(&report, "%-42s %-4s %9s %9s %9s %6d %7d %13s %13s\n", c.name, im.name,
						p50.Round(10*time.Microsecond), percentile(d, 0.95).Round(10*time.Microsecond),
						(total / time.Duration(len(d))).Round(10*time.Microsecond), stmts, rowCounts[im.name],
						(p50 + time.Duration(stmts)*20*time.Millisecond).Round(time.Millisecond),
						(p50 + time.Duration(stmts)*40*time.Millisecond).Round(time.Millisecond))
				}
			}
			t.Log(report.String())

			// Query plans of the two statements behind one pricing-page call.
			recorder := &sqlRecorder{Interface: logger.Discard}
			db := model.DB
			model.DB = db.Session(&gorm.Session{Logger: recorder})
			_, err := querySummaryAll(time.Now(), 24, []string{"default", "vip", "auto"}, batches[0])
			model.DB = db
			require.NoError(t, err)
			for _, statement := range recorder.sql {
				explain := "EXPLAIN ANALYZE "
				switch dialect.name {
				case "sqlite":
					explain = "EXPLAIN QUERY PLAN "
				case "postgres":
					explain = "EXPLAIN (ANALYZE, BUFFERS) "
				}
				plan, err := db.Raw(explain + statement).Rows()
				require.NoError(t, err)
				columns, err := plan.Columns()
				require.NoError(t, err)
				var lines []string
				for plan.Next() {
					values := make([]any, len(columns))
					pointers := make([]any, len(columns))
					for i := range values {
						pointers[i] = &values[i]
					}
					require.NoError(t, plan.Scan(pointers...))
					parts := make([]string, 0, len(values))
					for _, v := range values {
						if b, ok := v.([]byte); ok {
							v = string(b)
						}
						parts = append(parts, fmt.Sprint(v))
					}
					lines = append(lines, strings.Join(parts, " | "))
				}
				require.NoError(t, plan.Close())
				shown := statement
				if len(shown) > 400 {
					shown = shown[:400] + " …"
				}
				t.Logf("plan for %s\n%s", shown, strings.Join(lines, "\n"))
			}
		})
	}
}
