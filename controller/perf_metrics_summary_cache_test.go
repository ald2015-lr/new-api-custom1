package controller

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// countingLogger counts the statements gorm runs.
type countingLogger struct {
	logger.Interface
	statements atomic.Int64
}

func (l *countingLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *countingLogger) Trace(context.Context, time.Time, func() (string, int64), error) {
	l.statements.Add(1)
}

// TestPerfMetricsSummaryServesRepeatsFromMemory checks that the pricing
// page's summary answers a request it answered a moment ago for the same
// groups without reading the database again, that visitors with other groups
// get their own summary, and that the dashboard's summary is read every time.
func TestPerfMetricsSummaryServesRepeatsFromMemory(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})
	db := modelManagementDB(t, "sqlite", "")
	// Every visitor may use default; a member of internal may also use internal.
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"internal":2}`))
	require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
	ts := time.Now().Add(-time.Hour).Unix()
	require.NoError(t, db.Create(&[]model.PerfMetric{
		{ModelName: "shared", Group: "default", BucketTs: ts, RequestCount: 2, SuccessCount: 2},
		{ModelName: "shared", Group: "internal", BucketTs: ts, RequestCount: 2},
		{ModelName: "private-only", Group: "internal", BucketTs: ts, RequestCount: 1},
	}).Error)

	counter := &countingLogger{Interface: logger.Discard}
	model.DB = db.Session(&gorm.Session{Logger: counter})
	statementsOf := func(fn func()) int64 {
		before := counter.statements.Load()
		fn()
		return counter.statements.Load() - before
	}
	const summaryPath = "/api/perf-metrics/summary?hours=24&recent_model=shared&recent_model=private-only"

	var first, again perfmetrics.SummaryAllResult
	read := statementsOf(func() {
		first = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "default")
	})
	require.Positive(t, read)
	require.Len(t, first.Models, 1)
	assert.Equal(t, 100.0, first.Models[0].SuccessRate)
	assert.Equal(t, int64(0), statementsOf(func() {
		again = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "default")
	}))
	assert.Equal(t, first, again)

	// A visitor who may use the internal group too sees its traffic.
	var internal perfmetrics.SummaryAllResult
	assert.Equal(t, read, statementsOf(func() {
		internal = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "internal")
	}))
	require.Len(t, internal.Models, 2)
	assert.Contains(t, internal.RecentSuccessSeries, "private-only")
	assert.NotContains(t, first.RecentSuccessSeries, "private-only")

	for range 2 {
		assert.Equal(t, int64(1), statementsOf(func() {
			modelSquareData[perfmetrics.SummaryAllResult](t, GetDashboardPerfMetricsSummary, "/api/data/perf-metrics/summary", "")
		}))
	}
}
