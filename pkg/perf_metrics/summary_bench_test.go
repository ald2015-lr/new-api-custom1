package perfmetrics

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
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

// statementTimer records how long each statement gorm runs on model.DB takes,
// in the order they run, and the rows they return.
type statementTimer struct {
	logger.Interface
	mu        sync.Mutex
	durations []time.Duration
	rows      int64
}

func (r *statementTimer) LogMode(logger.LogLevel) logger.Interface { return r }

func (r *statementTimer) Trace(_ context.Context, begin time.Time, fc func() (string, int64), _ error) {
	elapsed := time.Since(begin)
	_, rows := fc()
	r.mu.Lock()
	r.durations = append(r.durations, elapsed)
	r.rows += max(rows, 0)
	r.mu.Unlock()
}

// TestQuerySummaryAllBenchmark times the pricing-page summary against the
// reference, and both against the summary without status series (the
// dashboard's call, and the public one without recent_model), on a table
// shaped like the live sites': 215 models with traffic in the last day, a
// quarter of them in every hour and the rest in 1 to 23 hours of it, three
// groups, 30 days of hourly buckets (PERF_SUMMARY_BENCH_BUCKET=300 for
// 5-minute ones). Only the time measured here is reported: the ratio to the
// call without series carries over to a server where only that call can be
// timed, since the pricing call runs it in full and adds the status history.
// It only runs with PERF_SUMMARY_BENCH=1, on SQLite and on the databases named
// by TEST_PERF_MYSQL_DSN / TEST_PERF_POSTGRES_DSN.
func TestQuerySummaryAllBenchmark(t *testing.T) {
	if os.Getenv("PERF_SUMMARY_BENCH") != "1" {
		t.Skip("set PERF_SUMMARY_BENCH=1 to run the summary benchmark")
	}
	const (
		modelCount = 215
		days       = 30
		runs       = 40
	)
	bucketSeconds := int64(3600)
	if raw := os.Getenv("PERF_SUMMARY_BENCH_BUCKET"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		require.NoError(t, err)
		require.True(t, parsed > 0 && 3600%parsed == 0, "the bucket must divide an hour")
		bucketSeconds = parsed
	}
	groupNames := []string{"default", "vip", "svip"}
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			now := time.Now()
			currentBucket := now.Unix() - now.Unix()%bucketSeconds
			rng := rand.New(rand.NewSource(42))
			names := make([]string, 0, modelCount)
			rows := make([]model.PerfMetric, 0, 400_000)
			for i := range modelCount {
				name := fmt.Sprintf("model-%03d", i)
				if i%7 == 0 {
					name = "[按次]" + name
				}
				names = append(names, name)
				// The share of hours a model has traffic in.
				share := 1.0
				if i%4 != 0 {
					share = float64(1+rng.Intn(23)) / 24
				}
				for hour := range int64(days * 24) {
					if rng.Float64() >= share {
						continue
					}
					hourTs := currentBucket - currentBucket%3600 - (hour+1)*3600
					for _, group := range groupNames {
						if rng.Intn(5) < 2 {
							continue
						}
						for bucketTs := hourTs; bucketTs < hourTs+3600; bucketTs += bucketSeconds {
							if bucketSeconds < 3600 && rng.Intn(3) == 0 {
								continue
							}
							requests := 1 + rng.Int63n(60)
							rows = append(rows, model.PerfMetric{
								ModelName: name, Group: group, BucketTs: bucketTs,
								RequestCount: requests, SuccessCount: requests - rng.Int63n(requests/10+1),
								TotalLatencyMs: requests * (300 + rng.Int63n(9000)),
								OutputTokens:   requests * rng.Int63n(800), GenerationMs: requests * (200 + rng.Int63n(20000)),
							})
						}
					}
				}
				// The current bucket is still in memory.
				for _, group := range groupNames {
					if rng.Float64() < share {
						bucket := &atomicBucket{}
						bucket.addCounters(counters{requestCount: 3, successCount: 3, totalLatencyMs: 4000})
						hotBuckets.Store(bucketKey{model: name, group: group, bucketTs: currentBucket}, bucket)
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
			t.Logf("seeded %d rows for %d models, %d-second buckets, in %s", len(rows), modelCount, bucketSeconds, time.Since(seedStart).Round(time.Millisecond))

			// The pricing page asks for the models it shows, busy and rarely
			// used ones mixed, in batches of at most 50 (model-card-grid.tsx):
			// 20 on a page of the flat list, more in the family view.
			shown := append([]string{}, names...)
			rng.Shuffle(len(shown), func(i, j int) { shown[i], shown[j] = shown[j], shown[i] })
			batchesOf := func(size int) [][]string {
				var batches [][]string
				for start := 0; start+size <= len(shown); start += size {
					batches = append(batches, shown[start:start+size])
				}
				return batches
			}
			pricingGroups := []string{"default", "vip", "auto"}
			type call struct {
				name    string
				batches [][]string
			}
			calls := []call{
				{"no series (hours=24, 3 groups)", [][]string{nil}},
				{"pricing (hours=24, 20 models, 3 groups)", batchesOf(20)},
				{"pricing (hours=24, 50 models, 3 groups)", batchesOf(MaxRecentModels)},
			}
			type impl struct {
				name string
				run  func(now time.Time, recent []string) (SummaryAllResult, error)
			}
			impls := []impl{
				{"old", func(now time.Time, recent []string) (SummaryAllResult, error) {
					return querySummaryAllReference(now, 24, pricingGroups, recent...)
				}},
				{"new", func(now time.Time, recent []string) (SummaryAllResult, error) {
					return querySummaryAll(now, 24, pricingGroups, recent)
				}},
			}

			var report strings.Builder
			fmt.Fprintf(&report, "\n%-42s %-4s %9s %9s %6s %7s %10s  %s\n", "call", "impl", "p50", "p95", "stmts", "rows", "x no-series", "p50 of each statement")
			var noSeriesP50 time.Duration
			for _, c := range calls {
				durations := map[string][]time.Duration{}
				perStatement := map[string][][]time.Duration{}
				statements := map[string]int64{}
				rowCounts := map[string]int64{}
				for run := -3; run < runs; run++ {
					recent := c.batches[max(run, 0)%len(c.batches)]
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
						timer := &statementTimer{Interface: logger.Discard}
						db := model.DB
						model.DB = db.Session(&gorm.Session{Logger: timer})
						started := time.Now()
						result, err = im.run(queryNow, recent)
						elapsed := time.Since(started)
						model.DB = db
						require.NoError(t, err)
						results[im.name] = result
						if run >= 0 {
							durations[im.name] = append(durations[im.name], elapsed)
							statements[im.name] = int64(len(timer.durations))
							rowCounts[im.name] = timer.rows
							for i, d := range timer.durations {
								if i >= len(perStatement[im.name]) {
									perStatement[im.name] = append(perStatement[im.name], nil)
								}
								perStatement[im.name][i] = append(perStatement[im.name][i], d)
							}
						}
					}
					want := results["old"]
					sortModelTies(want.Models)
					require.Equal(t, want, results["new"])
				}
				p50s := map[string]time.Duration{}
				for _, im := range impls {
					d := durations[im.name]
					sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
					p50s[im.name] = percentile(d, 0.5)
				}
				if c.batches[0] == nil {
					noSeriesP50 = p50s["new"]
				}
				for _, im := range impls {
					d := durations[im.name]
					each := "-"
					if len(perStatement[im.name]) <= 3 {
						var parts []string
						for _, sd := range perStatement[im.name] {
							sort.Slice(sd, func(i, j int) bool { return sd[i] < sd[j] })
							parts = append(parts, percentile(sd, 0.5).Round(10*time.Microsecond).String())
						}
						each = strings.Join(parts, " + ")
					}
					fmt.Fprintf(&report, "%-42s %-4s %9s %9s %6d %7d %10.2f  %s\n", c.name, im.name,
						p50s[im.name].Round(10*time.Microsecond), percentile(d, 0.95).Round(10*time.Microsecond),
						statements[im.name], rowCounts[im.name], float64(p50s[im.name])/float64(noSeriesP50), each)
				}
			}
			t.Log(report.String())

			// Query plans of the two statements behind one pricing-page call.
			recorder := &sqlRecorder{Interface: logger.Discard}
			db := model.DB
			model.DB = db.Session(&gorm.Session{Logger: recorder})
			_, err := querySummaryAll(time.Now(), 24, pricingGroups, batchesOf(MaxRecentModels)[0])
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
