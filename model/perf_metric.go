package model

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// PerfMetric stores aggregated relay performance metrics for the model square.
type PerfMetric struct {
	Id             int    `json:"id" gorm:"primaryKey"`
	ModelName      string `json:"model_name" gorm:"size:128;uniqueIndex:idx_perf_model_group_bucket,priority:1"`
	Group          string `json:"group" gorm:"column:group;size:64;uniqueIndex:idx_perf_model_group_bucket,priority:2"`
	BucketTs       int64  `json:"bucket_ts" gorm:"uniqueIndex:idx_perf_model_group_bucket,priority:3;index:idx_perf_bucket_ts"`
	RequestCount   int64  `json:"-" gorm:"default:0"`
	SuccessCount   int64  `json:"-" gorm:"default:0"`
	TotalLatencyMs int64  `json:"-" gorm:"default:0"`
	TtftSumMs      int64  `json:"-" gorm:"default:0"`
	TtftCount      int64  `json:"-" gorm:"default:0"`
	OutputTokens   int64  `json:"-" gorm:"default:0"`
	GenerationMs   int64  `json:"-" gorm:"default:0"`
}

func (PerfMetric) TableName() string {
	return "perf_metrics"
}

func UpsertPerfMetric(metric *PerfMetric) error {
	if metric == nil || metric.RequestCount == 0 {
		return nil
	}
	return DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "model_name"},
			{Name: "group"},
			{Name: "bucket_ts"},
		},
		DoUpdates: clause.Assignments(map[string]any{
			"request_count":    gorm.Expr("perf_metrics.request_count + ?", metric.RequestCount),
			"success_count":    gorm.Expr("perf_metrics.success_count + ?", metric.SuccessCount),
			"total_latency_ms": gorm.Expr("perf_metrics.total_latency_ms + ?", metric.TotalLatencyMs),
			"ttft_sum_ms":      gorm.Expr("perf_metrics.ttft_sum_ms + ?", metric.TtftSumMs),
			"ttft_count":       gorm.Expr("perf_metrics.ttft_count + ?", metric.TtftCount),
			"output_tokens":    gorm.Expr("perf_metrics.output_tokens + ?", metric.OutputTokens),
			"generation_ms":    gorm.Expr("perf_metrics.generation_ms + ?", metric.GenerationMs),
		}),
	}).Create(metric).Error
}

func GetPerfMetrics(modelName string, group string, startTs int64, endTs int64) ([]PerfMetric, error) {
	var metrics []PerfMetric
	query := DB.Model(&PerfMetric{}).
		Where("model_name = ? AND bucket_ts >= ? AND bucket_ts <= ?", modelName, startTs, endTs)
	if group != "" {
		query = query.Where(commonGroupCol+" = ?", group)
	}
	err := query.Order("bucket_ts ASC").Find(&metrics).Error
	return metrics, err
}

type PerfMetricSummary struct {
	ModelName      string `json:"model_name"`
	RequestCount   int64  `json:"request_count"`
	SuccessCount   int64  `json:"success_count"`
	TotalLatencyMs int64  `json:"total_latency_ms"`
	OutputTokens   int64  `json:"output_tokens"`
	GenerationMs   int64  `json:"generation_ms"`
}

type PerfMetricSummaryBucket struct {
	ModelName      string `json:"model_name"`
	BucketTs       int64  `json:"bucket_ts"`
	RequestCount   int64  `json:"request_count"`
	SuccessCount   int64  `json:"success_count"`
	TotalLatencyMs int64  `json:"total_latency_ms"`
	OutputTokens   int64  `json:"output_tokens"`
	GenerationMs   int64  `json:"generation_ms"`
}

func GetPerfMetricsSummaryAll(startTs int64, endTs int64, groups []string) ([]PerfMetricSummary, error) {
	var summaries []PerfMetricSummary
	query := DB.Model(&PerfMetric{}).
		Select("model_name, SUM(request_count) as request_count, SUM(success_count) as success_count, SUM(total_latency_ms) as total_latency_ms, SUM(output_tokens) as output_tokens, SUM(generation_ms) as generation_ms").
		Where("bucket_ts >= ? AND bucket_ts <= ?", startTs, endTs)
	if groups != nil {
		if len(groups) == 0 {
			return summaries, nil
		}
		query = query.Where(commonGroupCol+" IN ?", groups)
	}
	err := query.
		Group("model_name").
		Having("SUM(request_count) > 0").
		Find(&summaries).Error
	return summaries, err
}

// PerfMetricSince asks for one model's buckets from StartTs up to the start
// of the summary window.
type PerfMetricSince struct {
	ModelName string
	StartTs   int64
}

// perfMetricListSizes are the lengths the per-model lists of the summary
// statements are padded to, with entries that match nothing. MySQL and SQLite
// run with prepared statements: gorm keeps one for every SQL text it has seen
// and MySQL holds it on every connection that ran it, so the summary sticks to
// a few texts rather than one for every number of models.
var perfMetricListSizes = [...]int{10, 25, 50}

func perfMetricListSize(n int) int {
	for _, size := range perfMetricListSizes {
		if n <= size {
			return size
		}
	}
	return n
}

// GetPerfMetricsSummaryBuckets returns the (model, bucket) sums of every model
// within [startTs, endTs], plus those of each model in earlier from its
// StartTs up to startTs, in one statement. The two parts cover different
// buckets, so no (model, bucket) is returned twice.
func GetPerfMetricsSummaryBuckets(startTs int64, endTs int64, groups []string, earlier []PerfMetricSince) ([]PerfMetricSummaryBucket, error) {
	if groups != nil && len(groups) == 0 {
		return nil, nil
	}
	const sums = "SUM(request_count) AS request_count, SUM(success_count) AS success_count, SUM(total_latency_ms) AS total_latency_ms, SUM(output_tokens) AS output_tokens, SUM(generation_ms) AS generation_ms FROM perf_metrics WHERE "
	const grouped = " GROUP BY model_name, bucket_ts HAVING SUM(request_count) > 0"
	groupFilter := ""
	if groups != nil {
		groupFilter = " AND " + commonGroupCol + " IN ?"
	}
	var query strings.Builder
	query.WriteString("SELECT model_name, bucket_ts, " + sums + "bucket_ts >= ? AND bucket_ts <= ?" + groupFilter + grouped)
	args := []any{startTs, endTs}
	if groups != nil {
		args = append(args, groups)
	}
	if len(earlier) > 0 {
		// One OR list, not one part per model: names equal under the column's
		// collation still form one group. MySQL names such a group after
		// whichever row it reads first. The upstream query read these buckets
		// in bucket_ts order (idx_perf_bucket_ts, then id) or in id order, so
		// the name was that of the row stored first; this part reads them
		// through idx_perf_model_group_bucket, in group order, so it takes the
		// name from the row with the smallest id itself.
		query.WriteString(" UNION ALL SELECT first_row.model_name, earlier_sums.bucket_ts, earlier_sums.request_count, earlier_sums.success_count, earlier_sums.total_latency_ms, earlier_sums.output_tokens, earlier_sums.generation_ms FROM (SELECT MIN(id) AS first_id, bucket_ts, " + sums + "(")
		for i := range perfMetricListSize(len(earlier)) {
			if i > 0 {
				query.WriteString(" OR ")
			}
			query.WriteString("(model_name = ? AND bucket_ts >= ? AND bucket_ts < ?)")
			// Padding asks for the empty range [startTs, startTs).
			since := PerfMetricSince{ModelName: earlier[0].ModelName, StartTs: startTs}
			if i < len(earlier) {
				since = earlier[i]
			}
			args = append(args, since.ModelName, since.StartTs, startTs)
		}
		query.WriteString(")" + groupFilter + grouped + ") AS earlier_sums JOIN perf_metrics AS first_row ON first_row.id = earlier_sums.first_id")
		if groups != nil {
			args = append(args, groups)
		}
	}
	var summaries []PerfMetricSummaryBucket
	err := perfMetricSummaryDB().Raw(query.String(), args...).Find(&summaries).Error
	return summaries, err
}

// PerfMetricStatusPoint is one model's sums over one status point, which
// starts at BucketTs.
type PerfMetricStatusPoint struct {
	PerfMetricSummaryBucket
	// NamesIgnoreCase: the database takes names that differ only in case for
	// one name. It is the same in every row.
	NamesIgnoreCase bool
}

// perfMetricStatusPointSQL is the start of the status point a row falls in:
// the multiple of pointSeconds at or before its own start (a row stored with
// a coarser size too). The length is written into the SQL, not bound: MySQL
// (ONLY_FULL_GROUP_BY) and PostgreSQL take a select expression for the
// grouped one only when both are the same text, and two placeholders are
// not. It follows from the configured bucket size and status window, so the
// statement texts stay few.
func perfMetricStatusPointSQL(pointSeconds int64) string {
	if pointSeconds <= 0 {
		pointSeconds = 3600
	}
	return fmt.Sprintf("bucket_ts - (bucket_ts %% %d)", pointSeconds)
}

// GetPerfMetricStatusPoints returns the sums of every model's rows with
// requests within [startTs, endTs], merged into status points of
// pointSeconds by the database, in one statement.
//
// Names are told apart as they are stored. MySQL's default collations would
// put spellings that differ only in case into one group and name it after
// whichever row they read first; comparing the bytes instead also takes half
// the time. Those collations still make the spellings share the rows of the
// unique index, which NamesIgnoreCase reports.
func GetPerfMetricStatusPoints(startTs int64, endTs int64, groups []string, pointSeconds int64) ([]PerfMetricStatusPoint, error) {
	if groups != nil && len(groups) == 0 {
		return nil, nil
	}
	name, namesIgnoreCase := "model_name", ""
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		name = "CAST(model_name AS BINARY)"
		namesIgnoreCase = ", (SELECT RIGHT(COLLATION(model_name), 3) = '_ci' FROM perf_metrics LIMIT 1) AS names_ignore_case"
	}
	point := perfMetricStatusPointSQL(pointSeconds)
	groupFilter := ""
	args := []any{startTs, endTs}
	if groups != nil {
		groupFilter = " AND " + commonGroupCol + " IN ?"
		args = append(args, groups)
	}
	query := "SELECT " + name + " AS model_name, " + point + " AS bucket_ts, SUM(request_count) AS request_count, SUM(success_count) AS success_count, SUM(total_latency_ms) AS total_latency_ms, SUM(output_tokens) AS output_tokens, SUM(generation_ms) AS generation_ms" + namesIgnoreCase +
		" FROM perf_metrics WHERE bucket_ts >= ? AND bucket_ts <= ? AND request_count > 0" + groupFilter +
		" GROUP BY " + name + ", " + point
	var points []PerfMetricStatusPoint
	err := perfMetricSummaryDB().Raw(query, args...).Find(&points).Error
	return points, err
}

// PerfMetricRecentBucket is one nonempty status point of a requested
// model's history; ModelIndex is the model's position in the names passed in.
type PerfMetricRecentBucket struct {
	ModelIndex   int
	BucketTs     int64
	RequestCount int64
	SuccessCount int64
}

// GetRecentPerfMetricStatusBuckets reads the latest `limit` nonempty status
// points of pointSeconds of each name within [startTs, endTs] in one
// statement. Each name has its own sub-select, so it matches rows exactly as
// `model_name = ?` does.
func GetRecentPerfMetricStatusBuckets(names []string, startTs int64, endTs int64, groups []string, pointSeconds int64, limit int) ([]PerfMetricRecentBucket, error) {
	if len(names) == 0 || limit <= 0 || (groups != nil && len(groups) == 0) {
		return nil, nil
	}
	bucket := perfMetricStatusPointSQL(pointSeconds)
	groupFilter := ""
	if groups != nil {
		groupFilter = " AND " + commonGroupCol + " IN ?"
	}
	var query strings.Builder
	size := perfMetricListSize(len(names))
	args := make([]any, 0, size*4)
	for i := range size {
		if i > 0 {
			query.WriteString(" UNION ALL ")
		}
		fmt.Fprintf(&query, "SELECT * FROM (SELECT %d AS model_index, %s AS bucket_ts, SUM(request_count) AS request_count, SUM(success_count) AS success_count FROM perf_metrics WHERE model_name = ? AND bucket_ts >= ? AND bucket_ts <= ? AND request_count > 0%s GROUP BY model_name, %s ORDER BY bucket_ts DESC LIMIT %d) AS recent_%d",
			i, bucket, groupFilter, bucket, limit, i)
		if i < len(names) {
			args = append(args, names[i], startTs, endTs)
		} else {
			// Padding asks for the empty range [endTs+1, endTs].
			args = append(args, names[0], endTs+1, endTs)
		}
		if groups != nil {
			args = append(args, groups)
		}
	}
	var buckets []PerfMetricRecentBucket
	err := perfMetricSummaryDB().Raw(query.String(), args...).Find(&buckets).Error
	return buckets, err
}

// GetEnabledChannelIdsForModel returns the ids of the channels with an
// enabled ability for modelName (matched as `model = ?`), in any group.
func GetEnabledChannelIdsForModel(modelName string) ([]int, error) {
	var ids []int
	err := DB.Model(&Ability{}).Where("model = ? AND enabled = ?", modelName, true).Distinct("channel_id").Pluck("channel_id", &ids).Error
	return ids, err
}

// GetEnabledAbilityGroups returns the groups in which channelId's ability for
// modelName is enabled.
func GetEnabledAbilityGroups(channelId int, modelName string) ([]string, error) {
	var abilities []Ability
	err := DB.Select(commonGroupCol).Where("channel_id = ? AND model = ? AND enabled = ?", channelId, modelName, true).
		Order(commonGroupCol).Find(&abilities).Error
	if err != nil {
		return nil, err
	}
	groups := make([]string, 0, len(abilities))
	for _, ability := range abilities {
		groups = append(groups, ability.Group)
	}
	return groups, nil
}

// maxLoggedPerfMetricSQL bounds how much of a summary statement the SQL log
// prints. The status history has one sub-select per model, over 20 KB of SQL
// for fifty, and a slow statement would be printed whole.
const maxLoggedPerfMetricSQL = 1024

// perfMetricSummaryDB runs the summary statements with their SQL cut to
// maxLoggedPerfMetricSQL bytes in log lines (slow statements and errors).
// They run with Find, not Scan: Scan logs through a recorder that fills the
// values in, whatever the logger's ParameterizedQueries says. With DEBUG on,
// statements are logged whole.
func perfMetricSummaryDB() *gorm.DB {
	if common.DebugEnabled {
		return DB
	}
	return DB.Session(&gorm.Session{Logger: shortSQLLogger{DB.Logger}})
}

// shortSQLLogger hands the wrapped logger each statement cut short. gorm then
// reports the line as coming from this file rather than from the call site.
// It passes ParamsFilter on, so the wrapped logger still decides whether
// values are shown.
type shortSQLLogger struct {
	logger.Interface
}

func (l shortSQLLogger) LogMode(level logger.LogLevel) logger.Interface {
	return shortSQLLogger{l.Interface.LogMode(level)}
}

func (l shortSQLLogger) ParamsFilter(ctx context.Context, sql string, params ...any) (string, []any) {
	if filter, ok := l.Interface.(gorm.ParamsFilter); ok {
		return filter.ParamsFilter(ctx, sql, params...)
	}
	return sql, params
}

func (l shortSQLLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	l.Interface.Trace(ctx, begin, func() (string, int64) {
		sql, rows := fc()
		if len(sql) > maxLoggedPerfMetricSQL {
			cut := maxLoggedPerfMetricSQL
			for cut > 0 && !utf8.RuneStart(sql[cut]) {
				cut--
			}
			sql = fmt.Sprintf("%s … (%d bytes in all)", sql[:cut], len(sql))
		}
		return sql, rows
	}, err)
}

func DeletePerfMetricsBefore(cutoffTs int64) error {
	if cutoffTs <= 0 {
		return nil
	}
	return DB.Where("bucket_ts < ?", cutoffTs).Delete(&PerfMetric{}).Error
}

func PerfMetricStartTime(hours int) int64 {
	if hours <= 0 {
		hours = 24
	}
	return time.Now().Add(-time.Duration(hours) * time.Hour).Unix()
}
