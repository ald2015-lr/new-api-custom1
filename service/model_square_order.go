package service

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"golang.org/x/sync/singleflight"
)

// ModelSquareOrder lists model names for the model square sorts. Models
// missing from a list follow it by name. It holds no usage figures, because
// the model square can be public while the rankings page is off.
type ModelSquareOrder struct {
	Recommended []string `json:"recommended"`
	Requests    []string `json:"requests"`
	Tokens      []string `json:"tokens"`
}

type modelUsageCacheItem struct {
	expiresAt time.Time
	totals    []model.ModelUsageTotal
	err       error // why the last query failed, when the next one waits for expiresAt
}

var (
	modelUsageCacheMu sync.Mutex
	modelUsageCache   = map[int]modelUsageCacheItem{}
	// modelUsageLoads runs one usage query per period at a time, as
	// rankingBuilds does for the rankings.
	modelUsageLoads singleflight.Group
	// loadModelUsageTotals queries the usage; tests replace it.
	loadModelUsageTotals = model.GetModelUsageTotals
)

// GetModelUsageTotals returns each model's usage over the last days, cached
// for rankingCacheTTL; without usable totals the caller waits for the query.
// Without dashboard data there is no usage.
func GetModelUsageTotals(days int) ([]model.ModelUsageTotal, error) {
	if !common.DataExportEnabled {
		return nil, nil
	}
	value, err, _ := modelUsageLoads.Do(strconv.Itoa(days), func() (any, error) { return loadAndCacheModelUsage(days) })
	if err != nil {
		return nil, err
	}
	return value.([]model.ModelUsageTotal), nil
}

// lastModelUsageTotals returns the last totals read, whatever their age, or
// none, and has them read in the background once they expired. The model square
// orders by them: every visit of the public /api/pricing asks, and nobody waits
// for his prices because of their order.
func lastModelUsageTotals(days int) []model.ModelUsageTotal {
	if !common.DataExportEnabled {
		return nil
	}
	modelUsageCacheMu.Lock()
	item := modelUsageCache[days]
	modelUsageCacheMu.Unlock()
	if !time.Now().Before(item.expiresAt) {
		// The result channel is buffered, so nobody needs to read it.
		modelUsageLoads.DoChan(strconv.Itoa(days), func() (any, error) { return loadAndCacheModelUsage(days) })
	}
	return item.totals
}

// WarmModelSquareOrder reads the usage that the model square orders by, so that
// it is there for the first visitor after a start.
func WarmModelSquareOrder() {
	lastModelUsageTotals(operation_setting.GetModelSquareSetting().SortDays)
}

// loadAndCacheModelUsage queries the usage of a period and caches it. After a
// failed query the next request tries again, but after one that took too long
// only once rankingCacheTTL passed: it would keep the database busy all the
// time. A panic is returned as an error: a background query has no request to
// recover it.
func loadAndCacheModelUsage(days int) (totals []model.ModelUsageTotal, err error) {
	defer func() {
		if r := recover(); r != nil {
			totals, err = nil, fmt.Errorf("loading the model usage of %d days panicked: %v", days, r)
		}
		if err != nil {
			common.SysError(common.LogText("failed to load model usage for the model square: %s", err.Error()))
		}
	}()
	now := time.Now()
	modelUsageCacheMu.Lock()
	item := modelUsageCache[days]
	modelUsageCacheMu.Unlock()
	if now.Before(item.expiresAt) {
		return item.totals, item.err
	}
	totals, err = loadModelUsageTotals(now.AddDate(0, 0, -days).Unix(), now.Unix())
	if err != nil && !errors.Is(err, model.ErrQuotaDataTooLong) {
		return nil, err
	}
	item.expiresAt, item.err = time.Now().Add(rankingCacheTTL), err
	if err == nil {
		item.totals = totals
	}
	modelUsageCacheMu.Lock()
	defer modelUsageCacheMu.Unlock()
	modelUsageCache[days] = item
	return totals, err
}

// BuildModelSquareOrder orders the listed models for the model square sorts, by
// the last usage read (lastModelUsageTotals). Names that are not listed are left
// out.
func BuildModelSquareOrder(pricing []model.Pricing) ModelSquareOrder {
	listed := make(map[string]struct{}, len(pricing))
	for _, item := range pricing {
		listed[item.ModelName] = struct{}{}
	}
	setting := operation_setting.GetModelSquareSetting()
	totals := lastModelUsageTotals(setting.SortDays)
	order := ModelSquareOrder{
		Requests: modelNamesByUsage(totals, operation_setting.ModelSquareMetricRequests, listed),
		Tokens:   modelNamesByUsage(totals, operation_setting.ModelSquareMetricTokens, listed),
	}
	byMetric := order.Tokens
	if setting.SortMetric == operation_setting.ModelSquareMetricRequests {
		byMetric = order.Requests
	}
	if setting.SortMode == operation_setting.ModelSquareSortUsage {
		order.Recommended = byMetric
		return order
	}

	order.Recommended = make([]string, 0, len(setting.SortModels))
	for _, name := range setting.SortModels {
		if _, ok := listed[name]; ok && !slices.Contains(order.Recommended, name) {
			order.Recommended = append(order.Recommended, name)
		}
	}
	if setting.SortMode == operation_setting.ModelSquareSortMixed {
		pinned := len(order.Recommended)
		for _, name := range byMetric {
			if !slices.Contains(order.Recommended[:pinned], name) {
				order.Recommended = append(order.Recommended, name)
			}
		}
	}
	return order
}

// modelNamesByUsage lists the listed models that have usage of the metric,
// most used first and equal usage in byte order, as the web console does.
func modelNamesByUsage(totals []model.ModelUsageTotal, metric string, listed map[string]struct{}) []string {
	usage := make(map[string]int64, len(totals))
	names := make([]string, 0, len(totals))
	for _, total := range totals {
		value := total.Tokens
		if metric == operation_setting.ModelSquareMetricRequests {
			value = total.Requests
		}
		if _, ok := listed[total.ModelName]; ok && value > 0 {
			usage[total.ModelName] = value
			names = append(names, total.ModelName)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(usage[b], usage[a]), strings.Compare(a, b))
	})
	return names
}
