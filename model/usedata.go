package model

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// QuotaData 柱状图数据
type QuotaData struct {
	Id                  int    `json:"id"`
	UserID              int    `json:"user_id" gorm:"index"`
	Username            string `json:"username" gorm:"index:idx_qdt_model_user_name,priority:2;size:64;default:''"`
	ModelName           string `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:64;default:''"`
	CreatedAt           int64  `json:"created_at" gorm:"bigint;index:idx_qdt_created_at,priority:2"`
	UseGroup            string `json:"use_group" gorm:"index;size:64;default:''"`
	TokenID             int    `json:"token_id" gorm:"index;default:0"`
	ChannelID           int    `json:"channel_id" gorm:"index;default:0"`
	NodeName            string `json:"node_name" gorm:"index;size:64;default:''"`
	TokenUsed           int    `json:"token_used" gorm:"default:0"`
	Count               int    `json:"count" gorm:"default:0"`
	Quota               int    `json:"quota" gorm:"default:0"`
	CacheReadTokens     int64  `json:"cache_read_tokens" gorm:"default:0"`
	CacheCreationTokens int64  `json:"cache_creation_tokens" gorm:"default:0"`
}

type QuotaDataLogParams struct {
	UserID              int
	Username            string
	ModelName           string
	Quota               int
	CreatedAt           int64
	TokenUsed           int
	CacheReadTokens     int64
	CacheCreationTokens int64
	UseGroup            string
	TokenID             int
	ChannelID           int
	NodeName            string
}

func UpdateQuotaData() {
	for {
		if common.DataExportEnabled {
			common.SysLog(common.LogText("updating dashboard data..."))
			SaveQuotaDataCache()
		}
		time.Sleep(time.Duration(common.DataExportInterval) * time.Minute)
	}
}

var CacheQuotaData = make(map[string]*QuotaData)
var CacheQuotaDataLock = sync.Mutex{}

// quotaDataSaveLock 让同一时间只有一次保存在写库（定时保存和停机前的保存）。
// 两次保存同时写同一个键时，可能都没找到行、各插入一行，之后每次保存都会把
// 增量加到这两行上，看板上就多算了。
var quotaDataSaveLock sync.Mutex

const quotaDataKeepSeconds = 24 * 3600

func logQuotaDataCache(quotaData *QuotaData) {
	key := fmt.Sprintf("%d\x00%s\x00%s\x00%d\x00%s\x00%d\x00%d\x00%s",
		quotaData.UserID,
		quotaData.Username,
		quotaData.ModelName,
		quotaData.CreatedAt,
		quotaData.UseGroup,
		quotaData.TokenID,
		quotaData.ChannelID,
		quotaData.NodeName,
	)
	count := quotaData.Count
	quota := quotaData.Quota
	tokenUsed := quotaData.TokenUsed
	cachedQuotaData, ok := CacheQuotaData[key]
	if ok {
		cachedQuotaData.Count += count
		cachedQuotaData.Quota += quota
		cachedQuotaData.TokenUsed += tokenUsed
		cachedQuotaData.CacheReadTokens += quotaData.CacheReadTokens
		cachedQuotaData.CacheCreationTokens += quotaData.CacheCreationTokens
		quotaData = cachedQuotaData
	}
	CacheQuotaData[key] = quotaData
}

func LogQuotaData(params QuotaDataLogParams) {
	// 只精确到小时
	createdAt := params.CreatedAt - (params.CreatedAt % 3600)
	quotaData := &QuotaData{
		UserID:              params.UserID,
		Username:            params.Username,
		ModelName:           params.ModelName,
		CreatedAt:           createdAt,
		UseGroup:            params.UseGroup,
		TokenID:             params.TokenID,
		ChannelID:           params.ChannelID,
		NodeName:            params.NodeName,
		Count:               1,
		Quota:               params.Quota,
		TokenUsed:           params.TokenUsed,
		CacheReadTokens:     max(0, params.CacheReadTokens),
		CacheCreationTokens: max(0, params.CacheCreationTokens),
	}

	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	logQuotaDataCache(quotaData)
}

// SaveQuotaDataCache 把缓存的看板数据写入 quota_data。先在 CacheQuotaDataLock 下
// 取走整个缓存、换上空的，再不持有这把锁写库：每个计费请求结束时都要调用
// LogQuotaData，数据库往返慢时一次保存要几十秒，不能让请求等它。取走的条目
// 只在这里用：LogQuotaData 每次新建一个 *QuotaData，只会合并到当前缓存里的条目。
//
// 每个键先执行一次 UPDATE（和原来相同的条件和增量），没有匹配到行才 INSERT，
// 不再先 SELECT；两条语句都是单条语句，不包 gorm 的默认事务，几个键同时写。
// 肯定没有执行的语句，增量放回缓存，下次保存再写（一天前的除外，免得数据库始终
// 不收的行越积越多）；连接在等结果时断掉的，不知道有没有写进去，再写可能多算，
// 所以记日志并丢弃这个键的增量，也不再接着 INSERT，免得行已存在时插入重复的行。
func SaveQuotaDataCache() {
	quotaDataSaveLock.Lock()
	defer quotaDataSaveLock.Unlock()
	CacheQuotaDataLock.Lock()
	cache := CacheQuotaData
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()
	var kept, lost atomic.Int64
	keep := func(quotaData *QuotaData) {
		kept.Add(1)
		CacheQuotaDataLock.Lock()
		defer CacheQuotaDataLock.Unlock()
		logQuotaDataCache(quotaData)
	}
	untried, err := writeEach(slices.Collect(maps.Values(cache)), func(db *gorm.DB, quotaData *QuotaData) error {
		found, err := increaseQuotaData(db, quotaData)
		if err != nil || found {
			return err
		}
		return db.Table("quota_data").Create(quotaData).Error
	}, func(quotaData *QuotaData, err error) {
		if err == nil {
			return
		}
		if !IsWriteResultUnknown(err) && quotaData.CreatedAt > common.GetTimestamp()-quotaDataKeepSeconds {
			keep(quotaData)
			return
		}
		lost.Add(1)
		common.SysError(common.LogText("dashboard data: a record could not be saved, or its write got no answer, and is not written again: user %d, model %s, hour %d, requests %d, quota %d, tokens %d: %v",
			quotaData.UserID, quotaData.ModelName, quotaData.CreatedAt, quotaData.Count, quotaData.Quota, quotaData.TokenUsed, err))
	})
	for _, quotaData := range untried {
		keep(quotaData)
	}
	if err != nil {
		common.SysError(common.LogText("the database cannot be reached, dashboard data is kept for the next save: %v", err))
	}
	if kept.Load() > 0 || lost.Load() > 0 {
		common.SysError(common.LogText("dashboard data: %d records are kept for the next save, %d were lost", kept.Load(), lost.Load()))
	}
	common.SysLog(common.LogText("saved dashboard data, %d records", int64(len(cache))-kept.Load()-lost.Load()))
}

// increaseQuotaData 把 quotaData 加到同一个键的每一行上（一个键有多行时每行都加，
// 和原来一样），返回是否有这样的行。MySQL 驱动默认（没有 clientFoundRows）返回
// 实际改变的行数，PostgreSQL 和 SQLite 返回匹配的行数；缓存条目的 Count 至少是 1，
// count 列每次都会改变，所以三种数据库上都等于匹配的行数。
func increaseQuotaData(db *gorm.DB, quotaData *QuotaData) (bool, error) {
	result := db.Table("quota_data").
		Where("user_id = ? and username = ? and model_name = ? and created_at = ? and use_group = ? and token_id = ? and channel_id = ? and node_name = ?",
			quotaData.UserID, quotaData.Username, quotaData.ModelName, quotaData.CreatedAt, quotaData.UseGroup, quotaData.TokenID, quotaData.ChannelID, quotaData.NodeName).
		Updates(map[string]any{
			"count":                 gorm.Expr("count + ?", quotaData.Count),
			"quota":                 gorm.Expr("quota + ?", quotaData.Quota),
			"token_used":            gorm.Expr("token_used + ?", quotaData.TokenUsed),
			"cache_read_tokens":     gorm.Expr("cache_read_tokens + ?", quotaData.CacheReadTokens),
			"cache_creation_tokens": gorm.Expr("cache_creation_tokens + ?", quotaData.CacheCreationTokens),
		})
	if result.Error != nil {
		common.SysLog(common.LogText("increaseQuotaData error: %s", result.Error))
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func GetQuotaDataByUsername(username string, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	err = DB.Table("quota_data").
		Select("user_id, username, model_name, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("username = ? and created_at >= ? and created_at <= ?", username, startTime, endTime).
		Group("user_id, username, model_name, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataByUserId(userId int, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	err = DB.Table("quota_data").
		Select("user_id, username, model_name, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("user_id = ? and created_at >= ? and created_at <= ?", userId, startTime, endTime).
		Group("user_id, username, model_name, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataGroupByUser(startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	err = DB.Table("quota_data").
		Select("username, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Group("username, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetAllQuotaDates(startTime int64, endTime int64, username string) (quotaData []*QuotaData, err error) {
	if username != "" {
		return GetQuotaDataByUsername(username, startTime, endTime)
	}
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	// only select model_name, sum(count) as count, sum(quota) as quota, model_name, created_at from quota_data group by model_name, created_at;
	//err = DB.Table("quota_data").Where("created_at >= ? and created_at <= ?", startTime, endTime).Find(&quotaDatas).Error
	err = DB.Table("quota_data").Select("model_name, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens, created_at").Where("created_at >= ? and created_at <= ?", startTime, endTime).Group("model_name, created_at").Find(&quotaDatas).Error
	return quotaDatas, err
}
