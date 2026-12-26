package model

import (
	"time"

	"gorm.io/gorm"
)

type Midjourney struct {
	Id          int    `json:"id"`
	Code        int    `json:"code"`
	UserId      int    `json:"user_id" gorm:"index"`
	Action      string `json:"action" gorm:"type:varchar(40);index"`
	MjId        string `json:"mj_id" gorm:"index"`
	Prompt      string `json:"prompt"`
	PromptEn    string `json:"prompt_en"`
	Description string `json:"description"`
	State       string `json:"state"`
	SubmitTime  int64  `json:"submit_time" gorm:"index"`
	StartTime   int64  `json:"start_time" gorm:"index"`
	FinishTime  int64  `json:"finish_time" gorm:"index"`
	ImageUrl    string `json:"image_url"`
	VideoUrl    string `json:"video_url"`
	VideoUrls   string `json:"video_urls"`
	Status      string `json:"status" gorm:"type:varchar(20);index"`
	Progress    string `json:"progress" gorm:"type:varchar(30);index"`
	FailReason  string `json:"fail_reason"`
	ChannelId   int    `json:"channel_id"`
	Quota       int    `json:"quota"`
	Buttons     string `json:"buttons"`
	Properties  string `json:"properties"`

	TokenId          int `json:"-" gorm:"default:0"`
	BillingChannelId int `json:"-" gorm:"default:0"`
}

// TaskQueryParams 用于包含所有搜索条件的结构体，可以根据需求添加更多字段
type TaskQueryParams struct {
	ChannelID      string
	MjID           string
	StartTimestamp string
	EndTimestamp   string
}

func GetAllUserTask(userId int, startIdx int, num int, queryParams TaskQueryParams) ([]*Midjourney, error) {
	var tasks []*Midjourney

	// 初始化查询构建器
	query := DB.Where("user_id = ?", userId)

	if queryParams.MjID != "" {
		query = query.Where("mj_id = ?", queryParams.MjID)
	}
	if queryParams.StartTimestamp != "" {
		// 假设您已将前端传来的时间戳转换为数据库所需的时间格式，并处理了时间戳的验证和解析
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != "" {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}

	// 获取数据
	err := query.Order("id desc").Limit(num).Offset(startIdx).Find(&tasks).Error
	return tasks, err
}

func GetAllTasks(startIdx int, num int, queryParams TaskQueryParams) ([]*Midjourney, error) {
	var tasks []*Midjourney

	// 初始化查询构建器
	query := DB

	// 添加过滤条件
	if queryParams.ChannelID != "" {
		query = query.Where("channel_id = ?", queryParams.ChannelID)
	}
	if queryParams.MjID != "" {
		query = query.Where("mj_id = ?", queryParams.MjID)
	}
	if queryParams.StartTimestamp != "" {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != "" {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}

	// 获取数据
	err := query.Order("id desc").Limit(num).Offset(startIdx).Find(&tasks).Error
	return tasks, err
}

func GetAllUnFinishTasks() []*Midjourney {
	var tasks []*Midjourney
	var err error
	// get all tasks progress is not 100%
	err = DB.Where("progress != ?", "100%").Find(&tasks).Error
	if err != nil {
		return nil
	}
	return tasks
}

// HasUnfinishedMidjourneyTasks reports whether at least one Midjourney task is
// still in progress. It is a cheap existence check (LIMIT 1) used to decide
// whether the midjourney_poll system task needs to run; when no task is pending
// the scheduler skips creating a row entirely.
func HasUnfinishedMidjourneyTasks() bool {
	var id int
	err := DB.Model(&Midjourney{}).
		Where("progress != ?", "100%").
		Limit(1).
		Pluck("id", &id).Error
	return err == nil && id != 0
}

func GetByOnlyMJId(mjId string) *Midjourney {
	var mj *Midjourney
	var err error
	err = DB.Where("mj_id = ?", mjId).First(&mj).Error
	if err != nil {
		return nil
	}
	return mj
}

func GetByMJId(userId int, mjId string) *Midjourney {
	var mj *Midjourney
	var err error
	err = DB.Where("user_id = ? and mj_id = ?", userId, mjId).First(&mj).Error
	if err != nil {
		return nil
	}
	return mj
}

func GetByMJIds(userId int, mjIds []string) []*Midjourney {
	var mj []*Midjourney
	var err error
	err = DB.Where("user_id = ? and mj_id in (?)", userId, mjIds).Find(&mj).Error
	if err != nil {
		return nil
	}
	return mj
}

func GetMjByuId(id int) *Midjourney {
	var mj *Midjourney
	var err error
	err = DB.Where("id = ?", id).First(&mj).Error
	if err != nil {
		return nil
	}
	return mj
}

func UpdateProgress(id int, progress string) error {
	return DB.Model(&Midjourney{}).Where("id = ?", id).Update("progress", progress).Error
}

// Insert stores a submitted task. The error matters for the money as that of
// Task.InsertWithContext: a task that is stored after all gets its quota back
// when it fails.
func (midjourney *Midjourney) Insert() error {
	err := repeatTransaction(func(tx *gorm.DB) error { return tx.Create(midjourney).Error })
	if IsWriteResultUnknown(err) {
		return findInsertedRow(err, midjourney.find)
	}
	return err
}

// find looks for the row of the task; nobody else submitted it in the same
// millisecond.
func (midjourney *Midjourney) find() error {
	var stored struct{ Id int }
	err := DB.Model(midjourney).Select("id").Where("mj_id = ? AND user_id = ? AND submit_time = ?", midjourney.MjId, midjourney.UserId, midjourney.SubmitTime).Take(&stored).Error
	if err == nil {
		midjourney.Id = stored.Id
	}
	return err
}

// AwaitInsertResult is Task.AwaitInsertResult for Insert.
func (midjourney *Midjourney) AwaitInsertResult(insertErr error) error {
	return awaitInsertedRow(insertErr, midjourney.find)
}

func (midjourney *Midjourney) Update() error {
	var err error
	err = DB.Save(midjourney).Error
	return err
}

// UpdateBillingState stores what the task was charged. Written twice it says the
// same, so it runs again even when its result is unknown.
func (midjourney *Midjourney) UpdateBillingState() error {
	for attempt := 1; ; attempt++ {
		err := transact(func(tx *gorm.DB) error {
			return tx.Model(midjourney).Select(midjourneyBillingColumns).Updates(midjourney).Error
		})
		if err == nil || attempt == writeAttempts || !writeMayBeRepeated(err) && !IsWriteResultUnknown(err) {
			return err
		}
		time.Sleep(time.Duration(attempt) * writeRepeatPause)
	}
}

func (midjourney *Midjourney) GetBillingChannelId() int {
	if midjourney.BillingChannelId > 0 {
		return midjourney.BillingChannelId
	}
	return midjourney.ChannelId
}

// midjourneyBillingColumns change only together with the money: the request that
// submitted a task stores them, FailWithRefund clears the quota.
var midjourneyBillingColumns = []string{"quota", "token_id", "billing_channel_id"}

// UpdateWithStatus performs a conditional UPDATE guarded by fromStatus (CAS).
// Returns (true, nil) if this caller won the update, (false, nil) if
// another process already moved the task out of fromStatus.
// Uses Model().Select("*").Updates() to avoid GORM Save()'s INSERT fallback. The
// billing columns are not written: the task may have been read before them.
func (midjourney *Midjourney) UpdateWithStatus(fromStatus string) (bool, error) {
	result := DB.Model(midjourney).Where("status = ?", fromStatus).Select("*").Omit(midjourneyBillingColumns...).Updates(midjourney)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// FailWithRefund is UpdateWithStatus for a task that has failed. In the same
// transaction it gives back what the task cost, to the wallet and the token, and
// takes that off its quota. So the refund counts once however often it is tried,
// and a task whose refund did not go through is still unfinished: the next
// polling pass ends it again. refunded is what was given back.
func (midjourney *Midjourney) FailWithRefund(fromStatus string) (ended bool, refunded int, err error) {
	err = transact(func(tx *gorm.DB) error {
		ended, refunded = false, 0
		var stored Midjourney
		if err := lockForUpdate(tx).Select(append([]string{"status", "progress"}, midjourneyBillingColumns...)).Where("id = ?", midjourney.Id).Take(&stored).Error; err != nil {
			return err
		}
		if stored.Status != fromStatus || stored.Progress == "100%" {
			return errNothingToCommit
		}
		midjourney.Quota, midjourney.TokenId, midjourney.BillingChannelId = 0, stored.TokenId, stored.BillingChannelId
		if err := tx.Model(midjourney).Select("*").Updates(midjourney).Error; err != nil {
			return err
		}
		ended, refunded = true, stored.Quota
		if refunded == 0 {
			return nil
		}
		// The charge time of a legacy task is not reliably known, so the refund
		// stays paid balance (never offsets later bonus usage).
		if err := increaseUserQuotaTx(tx, midjourney.UserId, refunded); err != nil {
			return err
		}
		if midjourney.TokenId > 0 {
			return changeTokenQuotaTx(tx, midjourney.TokenId, refunded)
		}
		return nil
	})
	if IsWriteResultUnknown(err) {
		// The status changes only together with the refund, so the stored one
		// tells whether it went through.
		var stored Midjourney
		if readErr := DB.Select("status", "progress", "quota").Where("id = ?", midjourney.Id).Take(&stored).Error; readErr == nil &&
			stored.Status == midjourney.Status && stored.Progress == "100%" && stored.Quota == 0 {
			err = nil
		}
	}
	if err != nil {
		return false, refunded, err
	}
	if refunded > 0 {
		creditCachedQuota(midjourney.UserId, midjourney.TokenId, refunded)
	}
	return ended, refunded, nil
}

func MjBulkUpdateByTaskIds(taskIDs []int, params map[string]any) error {
	return DB.Model(&Midjourney{}).
		Where("id in (?)", taskIDs).
		Updates(params).Error
}

// CountAllTasks returns total midjourney tasks for admin query
func CountAllTasks(queryParams TaskQueryParams) (int64, error) {
	var total int64
	query := DB.Model(&Midjourney{})
	if queryParams.ChannelID != "" {
		query = query.Where("channel_id = ?", queryParams.ChannelID)
	}
	if queryParams.MjID != "" {
		query = query.Where("mj_id = ?", queryParams.MjID)
	}
	if queryParams.StartTimestamp != "" {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != "" {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}
	err := query.Count(&total).Error
	return total, err
}

// CountAllUserTask returns total midjourney tasks for user
func CountAllUserTask(userId int, queryParams TaskQueryParams) (int64, error) {
	var total int64
	query := DB.Model(&Midjourney{}).Where("user_id = ?", userId)
	if queryParams.MjID != "" {
		query = query.Where("mj_id = ?", queryParams.MjID)
	}
	if queryParams.StartTimestamp != "" {
		query = query.Where("submit_time >= ?", queryParams.StartTimestamp)
	}
	if queryParams.EndTimestamp != "" {
		query = query.Where("submit_time <= ?", queryParams.EndTimestamp)
	}
	err := query.Count(&total).Error
	return total, err
}
