package model

import (
	"context"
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
	ModelName           string `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:255;default:''"` // AbilityModelMaxLength, see migrateQuotaDataModelNameLength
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
	// Others marks what all users together used that GetQuotaDataGroupByUser
	// does not list.
	Others bool `json:"others,omitempty" gorm:"-"`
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

const maxDataExportIntervalMinutes = 24 * 60

// StartQuotaDataUpdater saves the dashboard data every DataExportInterval. When
// the server stops, SaveUsageDuringShutdown saves what is left. A stored
// interval that the settings refuse now is read as the nearest valid one: 0
// would save without a pause, and so would one that overflows.
func StartQuotaDataUpdater() {
	go func() {
		for {
			if common.DataExportEnabled {
				SaveQuotaDataCache()
			}
			time.Sleep(time.Duration(min(max(1, common.DataExportInterval), maxDataExportIntervalMinutes)) * time.Minute)
		}
	}()
}

var CacheQuotaData = make(map[string]*QuotaData)
var CacheQuotaDataLock = sync.Mutex{}

// quotaDataSaveLock 让同一时间只有一次保存在写库（定时保存和停机前的保存）。
// 两次保存同时写同一个键时，可能都没找到行、各插入一行，之后每次保存都会把
// 增量加到这两行上，看板上就多算了。
var quotaDataSaveLock sync.Mutex

const quotaDataKeepSeconds = 24 * 3600

// quotaDataSaving 是正在写库、还没有结果的条目，停机时来不及等的要记日志。
// 由 CacheQuotaDataLock 保护。
var quotaDataSaving = map[*QuotaData]struct{}{}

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
	for _, quotaData := range cache {
		quotaDataSaving[quotaData] = struct{}{}
	}
	CacheQuotaDataLock.Unlock()
	if len(cache) == 0 {
		return
	}
	var kept, lost atomic.Int64
	// 停机时已经记过日志的不再放回
	keep := func(quotaData *QuotaData) {
		kept.Add(1)
		CacheQuotaDataLock.Lock()
		defer CacheQuotaDataLock.Unlock()
		if _, saving := quotaDataSaving[quotaData]; saving {
			delete(quotaDataSaving, quotaData)
			logQuotaDataCache(quotaData)
		}
	}
	finish := func(quotaData *QuotaData) {
		CacheQuotaDataLock.Lock()
		defer CacheQuotaDataLock.Unlock()
		delete(quotaDataSaving, quotaData)
	}
	untried, err := writeEach(slices.Collect(maps.Values(cache)), func(db *gorm.DB, quotaData *QuotaData) error {
		found, err := increaseQuotaData(db, quotaData)
		if err != nil || found {
			return err
		}
		return db.Table("quota_data").Create(quotaData).Error
	}, func(quotaData *QuotaData, err error) {
		if err == nil {
			finish(quotaData)
			return
		}
		if !IsWriteResultUnknown(err) && quotaData.CreatedAt > common.GetTimestamp()-quotaDataKeepSeconds {
			common.SysError(common.LogText("failed to save dashboard data: %v", loggedError(err)))
			keep(quotaData)
			return
		}
		lost.Add(1)
		finish(quotaData)
		quotaData.logLost(err)
	})
	for _, quotaData := range untried {
		keep(quotaData)
	}
	if err != nil {
		common.SysError(common.LogText("the database cannot be reached, dashboard data is kept for the next save: %v", loggedError(err)))
	}
	if kept.Load() > 0 || lost.Load() > 0 {
		common.SysError(common.LogText("dashboard data: %d records are kept for the next save, %d were lost", kept.Load(), lost.Load()))
	}
	if saved := int64(len(cache)) - kept.Load() - lost.Load(); saved > 0 {
		common.SysLog(common.LogText("saved dashboard data, %d records", saved))
	}
}

// logLost 记下看板少了的一条。
func (quotaData *QuotaData) logLost(err error) {
	common.SysError(common.LogText("dashboard data: a record could not be saved, or its write got no answer, and is not written again: user %d, model %s, hour %d, requests %d, quota %d, tokens %d: %v",
		quotaData.UserID, quotaData.ModelName, quotaData.CreatedAt, quotaData.Count, quotaData.Quota, quotaData.TokenUsed, loggedError(err)))
}

// logUnsavedQuotaData 在停机时把没有写进库的看板数据逐条记日志，并从内存里去掉。
func logUnsavedQuotaData() {
	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	for _, quotaData := range CacheQuotaData {
		quotaData.logLost(errStoppedBeforeSave)
	}
	for quotaData := range quotaDataSaving {
		quotaData.logLost(errStoppedBeforeSave)
	}
	clear(CacheQuotaData)
	clear(quotaDataSaving)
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
	return result.RowsAffected > 0, result.Error
}

// quotaDataTimeout bounds what a page of the dashboard, the rankings and the
// order of the model square ask of quota_data, as logPageTimeout does for the
// logs. Tests lower it.
var quotaDataTimeout = 30 * time.Second

// ErrQuotaDataTooLong reports that a read of quota_data hit quotaDataTimeout.
// Asking again would take as long.
var ErrQuotaDataTooLong = common.NewMessage("Reading the usage data took too long. Choose a shorter period.")

// quotaDataDB is DB for the reads of one page, which end after quotaDataTimeout
// in all.
func quotaDataDB() (*gorm.DB, context.CancelFunc) {
	// A little longer than MySQL's own limit (quotaDataColumns): a connection
	// whose context ends is lost.
	ctx, cancel := context.WithTimeout(context.Background(), quotaDataTimeout+time.Second)
	return DB.WithContext(ctx), cancel
}

// quotaDataColumns selects columns within what is left of the time of db, which
// is from quotaDataDB. hint is among the optimizer hints of the query.
func quotaDataColumns(db *gorm.DB, columns string, hint string) string {
	if !common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return columns
	}
	left := quotaDataTimeout
	if deadline, ok := db.Statement.Context.Deadline(); ok {
		// 0 would be no limit.
		left = max(time.Until(deadline)-time.Second, time.Millisecond)
	}
	return fmt.Sprintf("/*+ MAX_EXECUTION_TIME(%d) %s */ %s", left.Milliseconds(), hint, columns)
}

// quotaDataError returns ErrQuotaDataTooLong when err means that, else err.
func quotaDataError(err error) error {
	if logPageError(err, nil) != nil {
		return ErrQuotaDataTooLong
	}
	return err
}

const quotaDataSums = "sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens"

// The columns to group by stand in the order of idx_quota_data_user_usage or
// idx_quota_data_time_usage (BuildLargeIndexes): MySQL then sums the rows as it
// reads them from the index. In another order it collects them in a temporary
// table first, which takes ten times as long.

// GetQuotaDataByUsername returns the usage of the account that has the username
// now, also what it used under another name. When no account has it, it returns
// what was used under that name.
func GetQuotaDataByUsername(username string, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	userId, err := logUserId(username)
	if err != nil {
		return nil, err
	}
	if userId > 0 {
		return GetQuotaDataByUserId(userId, startTime, endTime)
	}
	return userQuotaData("username = ?", username, startTime, endTime)
}

func GetQuotaDataByUserId(userId int, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	return userQuotaData("user_id = ?", userId, startTime, endTime)
}

func userQuotaData(condition string, user any, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	db, cancel := quotaDataDB()
	defer cancel()
	err = db.Table("quota_data").
		Select(quotaDataColumns(db, "user_id, username, model_name, created_at, "+quotaDataSums, "")).
		Where(condition, user).
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Group("user_id, created_at, model_name, username").
		Find(&quotaData).Error
	return quotaData, quotaDataError(err)
}

// QuotaDataTopUsers is how many users GetQuotaDataGroupByUser tells apart: as
// many as the users tab of the dashboard can show.
const QuotaDataTopUsers = 50

// GetQuotaDataGroupByUser returns what the QuotaDataTopUsers users with the
// highest quota used in each hour, under their present names, and in one row
// per hour marked Others what all other users did.
func GetQuotaDataGroupByUser(startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	db, cancel := quotaDataDB()
	defer cancel()
	inPeriod := db.Table("quota_data").Where("created_at >= ? and created_at <= ?", startTime, endTime)
	inPeriod = inPeriod.Session(&gorm.Session{})

	// Read in the order of this index, every row would be looked up on its own.
	const hint = "NO_INDEX(quota_data idx_quota_data_user_id)"
	var top []struct {
		UserID int `gorm:"column:user_id"`
	}
	err = inPeriod.Select(quotaDataColumns(db, "user_id, sum(quota) as quota", hint)).
		Group("user_id").Order("quota DESC, user_id").Limit(QuotaDataTopUsers).Find(&top).Error
	if err != nil {
		return nil, quotaDataError(err)
	}
	if len(top) == 0 {
		return []*QuotaData{}, nil
	}
	userIds := make([]int, len(top))
	for i, user := range top {
		userIds[i] = user.UserID
	}
	err = inPeriod.Select(quotaDataColumns(db, "user_id, max(username) as username, created_at, "+quotaDataSums, "")).
		Where("user_id IN ?", userIds).
		Group("user_id, created_at").Find(&quotaData).Error
	if err != nil {
		return nil, quotaDataError(err)
	}
	names, err := usernamesByIds(userIds)
	if err != nil {
		return nil, err
	}
	var hours []*QuotaData
	if len(top) == QuotaDataTopUsers {
		err = inPeriod.Select(quotaDataColumns(db, "created_at, "+quotaDataSums, "")).Group("created_at").Find(&hours).Error
		if err != nil {
			return nil, quotaDataError(err)
		}
	}
	others := make(map[int64]*QuotaData, len(hours))
	for _, hour := range hours {
		hour.Others = true
		others[hour.CreatedAt] = hour
	}
	for _, row := range quotaData {
		if name := names[row.UserID]; name != "" {
			row.Username = name
		}
		if hour := others[row.CreatedAt]; hour != nil {
			hour.Count -= row.Count
			hour.Quota -= row.Quota
			hour.TokenUsed -= row.TokenUsed
			hour.CacheReadTokens -= row.CacheReadTokens
			hour.CacheCreationTokens -= row.CacheCreationTokens
		}
	}
	for _, hour := range hours {
		// The hours were summed after the users, so they never hold less.
		if hour.Count > 0 {
			quotaData = append(quotaData, hour)
		}
	}
	return quotaData, nil
}

func GetAllQuotaDates(startTime int64, endTime int64, username string) (quotaData []*QuotaData, err error) {
	if username != "" {
		return GetQuotaDataByUsername(username, startTime, endTime)
	}
	db, cancel := quotaDataDB()
	defer cancel()
	err = db.Table("quota_data").
		Select(quotaDataColumns(db, "model_name, created_at, "+quotaDataSums, "")).
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Group("created_at, model_name").
		Find(&quotaData).Error
	return quotaData, quotaDataError(err)
}
