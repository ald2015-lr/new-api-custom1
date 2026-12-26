package model

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

type RankingQuotaTotal struct {
	ModelName   string `json:"model_name"`
	TotalTokens int64  `json:"total_tokens"`
}

type RankingQuotaBucket struct {
	ModelName string `json:"model_name"`
	Bucket    int64  `json:"bucket"`
	Tokens    int64  `json:"tokens"`
}

// RankingQuota is what each model used in a period, in the period before it,
// and in each bucket of the period.
type RankingQuota struct {
	Totals         []RankingQuotaTotal
	PreviousTotals []RankingQuotaTotal
	Buckets        []RankingQuotaBucket
}

type ModelUsageTotal struct {
	ModelName string `json:"model_name"`
	Requests  int64  `json:"requests"`
	Tokens    int64  `json:"tokens"`
}

// modelUsageByHour sums what each model used in each hour between startTime
// and endTime. The rankings and the model square add those sums up: MySQL reads
// them in the order of idx_quota_data_time_usage (BuildLargeIndexes), and
// without that index it does not walk the index of the model names, which
// looks up every row there ever was on its own.
func modelUsageByHour(db *gorm.DB, startTime int64, endTime int64) *gorm.DB {
	return db.Table("quota_data").
		Select("created_at, model_name, sum(count) as hour_requests, sum(token_used) as hour_tokens").
		Where("model_name <> ''").
		Where("created_at >= ? AND created_at <= ?", startTime, endTime).
		Group("created_at, model_name")
}

// GetRankingQuota reads the rankings of the period from startTime to endTime.
// The period before it begins at previousStart; both names of a model that
// differ only in case are one where the database takes them for one.
func GetRankingQuota(previousStart int64, startTime int64, endTime int64, bucketSize int64) (RankingQuota, error) {
	if bucketSize <= 0 {
		bucketSize = 3600
	}
	db, cancel := quotaDataDB()
	defer cancel()
	var totals []struct {
		ModelName string
		Tokens    int64
		Previous  int64
	}
	err := db.Table("(?) AS hours", modelUsageByHour(db, previousStart, endTime)).
		Select(quotaDataColumns(db, fmt.Sprintf(
			"model_name, sum(CASE WHEN created_at >= %d THEN hour_tokens ELSE 0 END) AS tokens, sum(CASE WHEN created_at < %d THEN hour_tokens ELSE 0 END) AS previous", startTime, startTime), "")).
		Group("model_name").
		Find(&totals).Error
	if err != nil {
		return RankingQuota{}, quotaDataError(err)
	}
	var quota RankingQuota
	for _, total := range totals {
		if total.Tokens > 0 {
			quota.Totals = append(quota.Totals, RankingQuotaTotal{ModelName: total.ModelName, TotalTokens: total.Tokens})
		}
		if total.Previous > 0 {
			quota.PreviousTotals = append(quota.PreviousTotals, RankingQuotaTotal{ModelName: total.ModelName, TotalTokens: total.Previous})
		}
	}
	sortRankingTotals(quota.Totals)
	sortRankingTotals(quota.PreviousTotals)

	bucket := fmt.Sprintf("(created_at / %d) * %d", bucketSize, bucketSize)
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		bucket = fmt.Sprintf("FLOOR(created_at / %d) * %d", bucketSize, bucketSize)
	}
	err = db.Table("(?) AS hours", modelUsageByHour(db, startTime, endTime)).
		Select(quotaDataColumns(db, "model_name, "+bucket+" AS bucket, sum(hour_tokens) AS tokens", "")).
		Group("model_name, " + bucket).
		Having("sum(hour_tokens) > 0").
		Order("bucket ASC").
		Find(&quota.Buckets).Error
	return quota, quotaDataError(err)
}

// sortRankingTotals puts the models that used most first, and those that used
// the same in the order of their names.
func sortRankingTotals(totals []RankingQuotaTotal) {
	slices.SortFunc(totals, func(a, b RankingQuotaTotal) int {
		return cmp.Or(cmp.Compare(b.TotalTokens, a.TotalTokens), cmp.Compare(a.ModelName, b.ModelName))
	})
}

// GetModelUsageTotals sums requests and tokens per model, including models
// that used no tokens.
func GetModelUsageTotals(startTime int64, endTime int64) (rows []ModelUsageTotal, err error) {
	db, cancel := quotaDataDB()
	defer cancel()
	err = db.Table("(?) AS hours", modelUsageByHour(db, startTime, endTime)).
		Select(quotaDataColumns(db, "model_name, sum(hour_requests) as requests, sum(hour_tokens) as tokens", "")).
		Group("model_name").
		Find(&rows).Error
	return rows, quotaDataError(err)
}
