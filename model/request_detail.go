package model

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Detailed logs: what a user sent and what he got back, for looking into a
// problem of his. They exist only for the users root switched them on for, from
// then on, and for a few days. service.RequestDetailRecorder makes them.

// RequestDetailUser is a user whose requests are recorded.
type RequestDetailUser struct {
	UserId    int   `gorm:"primaryKey;autoIncrement:false"`
	EnabledAt int64 `gorm:"not null"`
}

// RequestDetail is one recorded request. The two texts are compressed; only
// GetRequestDetail reads them.
type RequestDetail struct {
	Id                int64   `json:"id" gorm:"primaryKey;index:idx_request_details_user,priority:2"`
	UserId            int     `json:"user_id" gorm:"not null;index:idx_request_details_user,priority:1"`
	Username          string  `json:"username" gorm:"-"`
	RequestId         string  `json:"request_id" gorm:"type:varchar(64);not null;index"`
	CreatedAt         int64   `json:"created_at" gorm:"not null;index"` // when the answer ended, like that of a usage log
	Method            string  `json:"method" gorm:"type:varchar(16);not null"`
	Path              string  `json:"path" gorm:"type:varchar(255);not null"`
	UserAgent         string  `json:"user_agent" gorm:"type:varchar(120);not null"`
	TokenId           int     `json:"token_id" gorm:"not null"` // 0 is the playground
	TokenName         string  `json:"token_name" gorm:"type:varchar(255);not null"`
	ModelName         string  `json:"model_name" gorm:"type:varchar(255);not null"` // as the client asked for it
	ChannelId         int     `json:"channel_id" gorm:"not null"`                   // the last one used
	ChannelType       int     `json:"channel_type" gorm:"not null"`
	ChannelName       string  `json:"channel_name" gorm:"type:varchar(255);not null"`
	StatusCode        int     `json:"status_code" gorm:"not null"`
	IsStream          bool    `json:"is_stream" gorm:"not null"`
	DurationMs        int64   `json:"duration_ms" gorm:"not null"`
	Quota             int64   `json:"quota" gorm:"not null"`
	PromptTokens      int64   `json:"prompt_tokens" gorm:"not null"`
	CompletionTokens  int64   `json:"completion_tokens" gorm:"not null"`
	Billed            bool    `json:"billed" gorm:"not null"` // the three numbers are those of its consume log
	RequestType       string  `json:"request_type" gorm:"type:varchar(100);not null"`
	ResponseType      string  `json:"response_type" gorm:"type:varchar(100);not null"`
	RequestSize       int64   `json:"request_size" gorm:"not null"` // what really passed, media included
	ResponseSize      int64   `json:"response_size" gorm:"not null"`
	RequestTruncated  bool    `json:"request_truncated" gorm:"not null"`
	ResponseTruncated bool    `json:"response_truncated" gorm:"not null"`
	RequestGzip       []byte  `json:"-" gorm:"column:request"`
	ResponseGzip      []byte  `json:"-" gorm:"column:response"`
	Request           *string `json:"request,omitempty" gorm:"-"`
	Response          *string `json:"response,omitempty" gorm:"-"`
}

// RequestDetailUserState is what the console shows about a user whose requests
// are, or were, recorded.
type RequestDetailUserState struct {
	UserId    int    `json:"user_id"`
	Username  string `json:"username"`
	Enabled   bool   `json:"enabled"`
	EnabledAt int64  `json:"enabled_at"`
	Records   int64  `json:"records"`
	LatestAt  int64  `json:"latest_at"`
}

// RequestDetailFilter is a search in the records of one user.
type RequestDetailFilter struct {
	UserId int
	Before int64 // only records with a smaller id, 0 for all
	Limit  int
	Model  string // a part of the name
	Status string // "ok" for those below 400, "error" for the rest, "" for all
}

const requestDetailDays = 7

// Variables for the tests only.
var (
	// requestDetailsPerUser is how many records of a user stay, the newest.
	requestDetailsPerUser = 2000
	// requestDetailBatch is how many records one statement deletes.
	requestDetailBatch = 50
)

// requestDetailUsers are the users whose requests are recorded. It is nil until
// they were read once.
var requestDetailUsers atomic.Pointer[map[int]struct{}]

// requestDetailUsersLoading makes one load wait for the other: the one that read
// the older list must not be the last to store it.
var requestDetailUsersLoading sync.Mutex

// RequestDetailEnabled reports whether the requests of a user are recorded. Every
// API request asks.
func RequestDetailEnabled(userId int) bool {
	users := requestDetailUsers.Load()
	if users == nil {
		return false
	}
	_, enabled := (*users)[userId]
	return enabled
}

// LoadRequestDetailUsers reads the users whose requests are recorded. A node that
// cannot keeps those it had.
func LoadRequestDetailUsers() error {
	requestDetailUsersLoading.Lock()
	defer requestDetailUsersLoading.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
	defer cancel()
	var ids []int
	if err := unprepared(ctx).Model(&RequestDetailUser{}).Pluck("user_id", &ids).Error; err != nil {
		return err
	}
	users := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		users[id] = struct{}{}
	}
	requestDetailUsers.Store(&users)
	return nil
}

// SetRequestDetail switches the recording of a user on or off, on every node
// within seconds.
func SetRequestDetail(userId int, enabled bool) error {
	err := repeatTransaction(func(tx *gorm.DB) error {
		// A deletion of the user, which ends the recording too, locks this row
		// as well.
		var user User
		err := lockForUpdate(tx).Select("id").First(&user, userId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return common.NewMessage("User does not exist")
		}
		if err != nil {
			return err
		}
		if !enabled {
			return endRequestDetailWithTx(tx, userId)
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&RequestDetailUser{UserId: userId, EnabledAt: common.GetTimestamp()}).Error; err != nil {
			return err
		}
		return bumpSyncTopic(tx, SyncTopicRequestDetails)
	})
	if err != nil {
		return err
	}
	if err := LoadRequestDetailUsers(); err != nil {
		common.SysError(common.LogText("detailed logs: failed to read whose requests are recorded, trying again in a few seconds: %v", err))
	}
	return nil
}

// endRequestDetailWithTx switches the recording of a user off. Call it last.
func endRequestDetailWithTx(tx *gorm.DB, userId int) error {
	result := tx.Where("user_id = ?", userId).Delete(&RequestDetailUser{})
	if result.Error != nil || result.RowsAffected == 0 {
		return result.Error
	}
	return bumpSyncTopic(tx, SyncTopicRequestDetails)
}

// SaveRequestDetail compresses the two texts and adds the record.
func SaveRequestDetail(detail *RequestDetail, request []byte, response []byte) error {
	var err error
	if detail.RequestGzip, err = compressText(request); err != nil {
		return err
	}
	if detail.ResponseGzip, err = compressText(response); err != nil {
		return err
	}
	detail.UserAgent = cleanUserAgent(detail.UserAgent)
	for text, limit := range map[*string]int{&detail.Method: 16, &detail.Path: 255, &detail.TokenName: 255, &detail.ModelName: 255, &detail.ChannelName: 255, &detail.RequestType: 100, &detail.ResponseType: 100} {
		*text = cutColumn(*text, limit)
	}
	return RepeatFailedWrite(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
		defer cancel()
		// The caller logs the error. GORM would log both texts with it.
		return unprepared(ctx).Session(&gorm.Session{Logger: logger.Discard}).Create(detail).Error
	})
}

// cutColumn returns what a text column of limit characters can take of text: the
// client chooses it, and PostgreSQL refuses a NUL.
func cutColumn(text string, limit int) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}

func compressText(text []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(text); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

func decompressText(compressed []byte) (*string, error) {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	text, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	return common.GetPointer(string(text)), nil
}

// requestDetailOwners returns those of the users whose records a viewer of this
// role may see: root those of everybody, others those of users below them.
func requestDetailOwners(ctx context.Context, userIds []int, viewerRole int) (users []User, err error) {
	query := unprepared(ctx).Select("id", "username").Where("id IN ?", userIds)
	if viewerRole < common.RoleRootUser {
		query = query.Where("role < ?", viewerRole)
	}
	err = query.Order("id").Find(&users).Error
	return users, err
}

// GetRequestDetailUsers returns every user who is recorded or still has records,
// as far as the viewer may see them.
func GetRequestDetailUsers(ctx context.Context, viewerRole int) ([]*RequestDetailUserState, error) {
	var enabled, recorded []int
	if err := unprepared(ctx).Model(&RequestDetailUser{}).Pluck("user_id", &enabled).Error; err != nil {
		return nil, err
	}
	if err := unprepared(ctx).Model(&RequestDetail{}).Distinct().Pluck("user_id", &recorded).Error; err != nil {
		return nil, err
	}
	return requestDetailStates(ctx, append(enabled, recorded...), viewerRole)
}

// GetRequestDetailUser returns the state of one user for root.
func GetRequestDetailUser(ctx context.Context, userId int) (*RequestDetailUserState, error) {
	states, err := requestDetailStates(ctx, []int{userId}, common.RoleRootUser)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return nil, common.NewMessage("User does not exist")
	}
	return states[0], nil
}

func requestDetailStates(ctx context.Context, userIds []int, viewerRole int) ([]*RequestDetailUserState, error) {
	users, err := requestDetailOwners(ctx, userIds, viewerRole)
	if err != nil {
		return nil, err
	}
	states := make([]*RequestDetailUserState, 0, len(users))
	byId := make(map[int]*RequestDetailUserState, len(users))
	ids := make([]int, 0, len(users))
	for _, user := range users {
		state := &RequestDetailUserState{UserId: user.Id, Username: user.Username}
		states, byId[user.Id], ids = append(states, state), state, append(ids, user.Id)
	}
	var enabled []RequestDetailUser
	if err := unprepared(ctx).Where("user_id IN ?", ids).Find(&enabled).Error; err != nil {
		return nil, err
	}
	for _, user := range enabled {
		byId[user.UserId].Enabled, byId[user.UserId].EnabledAt = true, user.EnabledAt
	}
	// An index has the user and the id. created_at would need each of the
	// records, which are large.
	var counts []struct {
		UserId            int
		Records, LatestId int64
	}
	if err := unprepared(ctx).Model(&RequestDetail{}).Select("user_id, COUNT(*) AS records, MAX(id) AS latest_id").
		Where("user_id IN ?", ids).Group("user_id").Scan(&counts).Error; err != nil {
		return nil, err
	}
	latestIds := make([]int64, 0, len(counts))
	for _, count := range counts {
		byId[count.UserId].Records = count.Records
		latestIds = append(latestIds, count.LatestId)
	}
	var latest []RequestDetail
	if err := unprepared(ctx).Select("user_id", "created_at").Where("id IN ?", latestIds).Find(&latest).Error; err != nil {
		return nil, err
	}
	for _, record := range latest {
		byId[record.UserId].LatestAt = record.CreatedAt
	}
	return states, nil
}

// GetRequestDetails returns the records that filter finds without their texts,
// newest first, and the Before of the next page, 0 at the end. Records the viewer
// may not see are like none.
func GetRequestDetails(ctx context.Context, viewerRole int, filter RequestDetailFilter) (records []*RequestDetail, next int64, err error) {
	records = []*RequestDetail{}
	owners, err := requestDetailOwners(ctx, []int{filter.UserId}, viewerRole)
	if err != nil || len(owners) == 0 {
		return records, 0, err
	}
	query := unprepared(ctx).Omit("request", "response").Where("user_id = ?", filter.UserId)
	if filter.Before > 0 {
		query = query.Where("id < ?", filter.Before)
	}
	if filter.Model != "" {
		query = query.Where("LOWER(model_name) LIKE ? ESCAPE '!'", "%"+escapeLikeLiteral(strings.ToLower(filter.Model), "!")+"%")
	}
	switch filter.Status {
	case "ok":
		query = query.Where("status_code < ?", 400)
	case "error":
		query = query.Where("status_code >= ?", 400)
	}
	if err := query.Order("id DESC").Limit(filter.Limit + 1).Find(&records).Error; err != nil {
		return nil, 0, err
	}
	if len(records) > filter.Limit {
		records = records[:filter.Limit]
		next = records[filter.Limit-1].Id
	}
	for _, record := range records {
		record.Username = owners[0].Username
	}
	return records, next, nil
}

// GetRequestDetail returns one record with its texts, by its id or else by the id
// of the request, and nil when there is none or the viewer may not see it.
func GetRequestDetail(ctx context.Context, viewerRole int, id int64, requestId string) (*RequestDetail, error) {
	query := unprepared(ctx).Where("id = ?", id)
	if id == 0 {
		query = unprepared(ctx).Where("request_id = ?", requestId)
	}
	var found []*RequestDetail
	if err := query.Order("id DESC").Limit(1).Find(&found).Error; err != nil || len(found) == 0 {
		return nil, err
	}
	record := found[0]
	owners, err := requestDetailOwners(ctx, []int{record.UserId}, viewerRole)
	if err != nil || len(owners) == 0 {
		return nil, err
	}
	record.Username = owners[0].Username
	if record.Request, err = decompressText(record.RequestGzip); err != nil {
		return nil, err
	}
	record.Response, err = decompressText(record.ResponseGzip)
	return record, err
}

// DeleteRequestDetails deletes the records that a user has now. Whether he is
// recorded stays as it is.
func DeleteRequestDetails(userId int) (deleted int64, err error) {
	var newest int64
	if err := DB.Model(&RequestDetail{}).Where("user_id = ?", userId).Select("COALESCE(MAX(id), 0)").Scan(&newest).Error; err != nil || newest == 0 {
		return 0, err
	}
	return deleteRequestDetails("user_id = ? AND id <= ?", userId, newest)
}

// deleteRequestDetails deletes the matching records a few at a time, so that a
// server that adds new ones does not wait.
func deleteRequestDetails(condition string, args ...any) (deleted int64, err error) {
	for {
		var ids []int64
		err := RepeatFailedWrite(func() error {
			ctx, cancel := context.WithTimeout(context.Background(), saveAnswerLimit)
			defer cancel()
			ids = nil
			if err := unprepared(ctx).Model(&RequestDetail{}).Where(condition, args...).Limit(requestDetailBatch).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
				return err
			}
			result := unprepared(ctx).Where("id IN ?", ids).Delete(&RequestDetail{})
			deleted += result.RowsAffected
			return result.Error
		})
		if err != nil || len(ids) < requestDetailBatch {
			return deleted, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// dropRequestDetailsOfDeletedUser deletes the records of a user whose account was
// just deleted. What fails here, DeleteOldRequestDetails does later.
func dropRequestDetailsOfDeletedUser(userId int) {
	if _, err := DeleteRequestDetails(userId); err != nil {
		common.SysError(common.LogText("detailed logs: failed to delete the records of deleted user %d, trying again in a minute: %v", userId, err))
	}
}

// StartRequestDetailCleanup deletes, on a master node, the records that are too
// old or too many.
func StartRequestDetailCleanup() {
	if !common.IsMasterNode {
		return
	}
	go func() {
		for {
			time.Sleep(time.Minute)
			if err := DeleteOldRequestDetails(); err != nil {
				common.SysError(common.LogText("detailed logs: failed to delete old records: %v", err))
			}
		}
	}()
}

// DeleteOldRequestDetails deletes the records that are older than a week, those of
// a user beyond the newest requestDetailsPerUser, and those that a request saved
// after its user was deleted.
func DeleteOldRequestDetails() error {
	if _, err := deleteRequestDetails("created_at < ?", common.GetTimestamp()-requestDetailDays*24*60*60); err != nil {
		return err
	}
	var counts []struct {
		UserId  int
		Records int64
	}
	if err := DB.Model(&RequestDetail{}).Select("user_id, COUNT(*) AS records").Group("user_id").Scan(&counts).Error; err != nil {
		return err
	}
	userIds := make([]int, 0, len(counts))
	for _, count := range counts {
		userIds = append(userIds, count.UserId)
	}
	var existing []int
	if err := DB.Model(&User{}).Where("id IN ?", userIds).Pluck("id", &existing).Error; err != nil {
		return err
	}
	for _, count := range counts {
		if !slices.Contains(existing, count.UserId) {
			if _, err := DeleteRequestDetails(count.UserId); err != nil {
				return err
			}
			continue
		}
		if count.Records <= int64(requestDetailsPerUser) {
			continue
		}
		var tooMany []int64
		if err := DB.Model(&RequestDetail{}).Where("user_id = ?", count.UserId).Order("id DESC").Offset(requestDetailsPerUser).Limit(1).Pluck("id", &tooMany).Error; err != nil {
			return err
		}
		if len(tooMany) == 0 {
			continue
		}
		if _, err := deleteRequestDetails("user_id = ? AND id <= ?", count.UserId, tooMany[0]); err != nil {
			return err
		}
	}
	return nil
}
